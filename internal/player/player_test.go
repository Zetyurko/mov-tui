package player

import (
	"bufio"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

type mockProc struct {
	done chan struct{}
	once sync.Once
}

func (m *mockProc) Wait() error {
	<-m.done
	return nil
}

func (m *mockProc) Kill() error {
	m.once.Do(func() { close(m.done) })
	return nil
}

func (m *mockProc) Stderr() string { return "" }

func extractIPCArg(args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "--input-ipc-server=") {
			return strings.TrimPrefix(a, "--input-ipc-server=")
		}
	}
	return ""
}

func TestBuildMpvArgsUsesDetachedTerminalAndAbsoluteStart(t *testing.T) {
	args := BuildMpvArgs(domain.StreamSource{
		URL: "https://cdn.example.com/v.mp4",
		Headers: map[string]string{
			"User-Agent": "CustomUA/1.0",
			"Referer":    "https://example.com/",
		},
		Subtitles: []domain.SubtitleTrack{{URL: "https://cdn.example.com/en.vtt"}},
	}, "/tmp/s.sock", PlayOptions{
		Title:       "Movie",
		ResumeAtSec: 125.5,
	})

	for _, want := range []string{
		"--no-terminal",
		"--input-ipc-server=/tmp/s.sock",
		"--force-media-title=Movie",
		"--start=125.5",
		"--user-agent=CustomUA/1.0",
		"--http-header-fields=Referer: https://example.com/",
		"--sub-file=https://cdn.example.com/en.vtt",
		"https://cdn.example.com/v.mp4",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected %q in args %v", want, args)
		}
	}
}

func TestPlayWithFallbackOnEndFileError(t *testing.T) {
	var attempts []string
	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		ipcPath := extractIPCArg(args)
		streamURL := args[len(args)-1]
		attempts = append(attempts, streamURL)

		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}

		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()

			// Drain observe commands
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()

			if strings.Contains(streamURL, "bad") {
				_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"error"}`)
			} else {
				_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
				_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"duration","data":600}`)
				_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":550}`)
				_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
			}
			_ = proc.Kill()
		}()
		return proc, nil
	})

	streams := []domain.StreamSource{
		{URL: "https://cdn.example.com/bad.mp4", Quality: 1080, Server: "S1"},
		{URL: "https://cdn.example.com/good.mp4", Quality: 720, Server: "S2"},
	}

	res, err := p.PlayWithFallback(context.Background(), streams, PlayOptions{HandshakeTimeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("PlayWithFallback failed: %v", err)
	}
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts (error -> fallback), got %d", len(attempts))
	}
	if res.UsedStream.Server != "S2" || !res.Completed || res.EndReason != EndReasonEOF {
		t.Fatalf("unexpected PlayResult: %+v", res)
	}
}

func TestPlayDoesNotFallbackWhenUserQuits(t *testing.T) {
	var attempts int
	var lastPos float64
	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		attempts++
		ipcPath := extractIPCArg(args)
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"duration","data":1200}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":321.5}`)
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"quit"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	streams := []domain.StreamSource{
		{URL: "https://cdn.example.com/first.mp4", Quality: 1080, Server: "S1"},
		{URL: "https://cdn.example.com/second.mp4", Quality: 720, Server: "S2"},
	}
	res, err := p.PlayWithFallback(context.Background(), streams, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		OnProgress:       func(pos, dur float64) { lastPos = pos },
	})
	if err != nil {
		t.Fatalf("expected clean exit on user quit, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("user quit must NOT trigger fallback; attempts=%d", attempts)
	}
	if res.EndReason != EndReasonQuit || res.PositionSec != 321.5 || lastPos != 321.5 || res.Completed {
		t.Fatalf("unexpected quit state: res=%+v lastPos=%v", res, lastPos)
	}
}

func TestPlayFallsBackOnHandshakeTimeout(t *testing.T) {
	var attempts int
	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		attempts++
		attempt := attempts
		ipcPath := extractIPCArg(args)
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()
			if attempt == 1 {
				// Hang forever without sending playback-restart -> handshake timeout.
				<-proc.done
				return
			}
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	streams := []domain.StreamSource{
		{URL: "https://cdn.example.com/hung.mp4", Server: "Hung"},
		{URL: "https://cdn.example.com/ok.mp4", Server: "OK"},
	}
	res, err := p.PlayWithFallback(context.Background(), streams, PlayOptions{HandshakeTimeout: 250 * time.Millisecond})
	if err != nil {
		t.Fatalf("expected fallback after timeout, got %v", err)
	}
	if attempts != 2 || res.UsedStream.Server != "OK" {
		t.Fatalf("unexpected fallback result: attempts=%d res=%+v", attempts, res)
	}
}

func TestBuildMpvArgsSubtitlePreferencesAndLiveIPCSubAdd(t *testing.T) {
	args := BuildMpvArgs(domain.StreamSource{
		URL: "https://cdn.example.com/v.mp4",
		Subtitles: []domain.SubtitleTrack{
			{URL: "https://sub.example.com/raw.srt", LocalPath: "/tmp/cached.srt"},
		},
	}, "/tmp/s.sock", PlayOptions{
		SubLangs: []string{"id", "en"},
		SubScale: 1.25,
		SubDelay: -0.5,
	})
	for _, want := range []string{
		"--slang=id,en",
		"--sub-scale=1.25",
		"--sub-delay=-0.50",
		"--sub-file=/tmp/cached.srt",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected %q in args %v", want, args)
		}
	}

	subAdded := make(chan string, 1)
	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		ipcPath := extractIPCArg(args)
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			sc := bufio.NewScanner(conn)
			for sc.Scan() {
				line := sc.Text()
				if strings.Contains(line, `"sub-add"`) {
					subAdded <- line
					break
				}
			}
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	_, err := p.PlayWithFallback(context.Background(), []domain.StreamSource{{URL: "https://cdn.example.com/v.mp4"}}, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		OnIPCReady: func(ipc *IPCController) {
			_ = ipc.AddSubtitle("/tmp/live.srt", "select", "Indonesian BluRay", "id")
		},
	})
	if err != nil {
		t.Fatalf("PlayWithFallback failed: %v", err)
	}
	select {
	case cmd := <-subAdded:
		if !strings.Contains(cmd, "/tmp/live.srt") || !strings.Contains(cmd, "Indonesian BluRay") {
			t.Fatalf("unexpected sub-add payload: %s", cmd)
		}
	default:
		t.Fatalf("expected sub-add IPC command to be delivered")
	}
}

func TestPlayResolveSourceFallbackAndCleanup(t *testing.T) {
	var cleanups []string
	var launchedURLs []string
	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		launchedURLs = append(launchedURLs, args[len(args)-1])
		ipcPath := extractIPCArg(args)
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	streams := []domain.StreamSource{
		{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Format: "torrent", Server: "DeadTorrent"},
		{URL: "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98", Format: "torrent", Server: "LiveTorrent"},
	}
	res, err := p.PlayWithFallback(context.Background(), streams, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		ResolveSource: func(_ context.Context, src domain.StreamSource) (domain.StreamSource, func(), error) {
			if src.Server == "DeadTorrent" {
				return src, nil, fmt.Errorf("metadata timeout")
			}
			out := src
			out.URL = "http://127.0.0.1:45678/stream/movie.mkv"
			return out, func() { cleanups = append(cleanups, src.Server) }, nil
		},
	})
	if err != nil {
		t.Fatalf("expected fallback to LiveTorrent, got %v", err)
	}
	if len(launchedURLs) != 1 || launchedURLs[0] != "http://127.0.0.1:45678/stream/movie.mkv" {
		t.Fatalf("expected mpv to launch local HTTP URL, got %v", launchedURLs)
	}
	if len(cleanups) != 1 || cleanups[0] != "LiveTorrent" {
		t.Fatalf("expected cleanup func to run after playback exit, got %v", cleanups)
	}
	if !res.Completed {
		t.Fatalf("expected completed=true on EOF")
	}
}

func TestExtraArgsVersionParsingAndWatchedThreshold(t *testing.T) {
	if got := ParseMpvVersion("mpv v0.38.0-12-gabc Copyright © 2000-2024\n"); got != "0.38" {
		t.Fatalf("expected version 0.38, got %q", got)
	}
	if got := ParseMpvVersion("mpv 0.37.1 Copyright"); got != "0.37.1" {
		t.Fatalf("expected version 0.37.1, got %q", got)
	}
	extra := SplitArgs(`--hwdec=auto --vf="eq=gamma=1.1" '--msg-level=all=warn'`)
	if len(extra) != 3 || extra[0] != "--hwdec=auto" || extra[1] != "--vf=eq=gamma=1.1" || extra[2] != "--msg-level=all=warn" {
		t.Fatalf("unexpected SplitArgs result: %#v", extra)
	}
	args := BuildMpvArgs(domain.StreamSource{URL: "https://cdn/v.mp4"}, `\\.\pipe\test`, PlayOptions{
		ExtraArgs: extra,
	})
	if args[len(args)-1] != "https://cdn/v.mp4" || args[2] != "--hwdec=auto" {
		t.Fatalf("unexpected BuildMpvArgs with ExtraArgs: %#v", args)
	}

	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		ipcPath := extractIPCArg(args)
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"duration","data":100.0}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":92.0}`)
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"quit"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	// With 95% threshold, watching 92% must NOT mark Completed.
	res, err := p.PlayWithFallback(context.Background(), []domain.StreamSource{{URL: "https://cdn/v.mp4"}}, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		WatchedThreshold: 0.95,
	})
	if err != nil {
		t.Fatalf("playback failed: %v", err)
	}
	if res.Completed {
		t.Fatalf("expected Completed=false at 92%% when threshold is 95%%")
	}
}

func TestOnPlaybackStartTimingAndSingleFire(t *testing.T) {
	var mu sync.Mutex
	var events []string
	startCalls := 0

	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		ipcPath := extractIPCArg(args)
		streamURL := args[len(args)-1]
		ln, err := listenMockIPC(ipcPath)
		if err != nil {
			return nil, err
		}
		proc := &mockProc{done: make(chan struct{})}
		go func() {
			defer ln.Close()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
				}
			}()
			if strings.Contains(streamURL, "fail-early") {
				time.Sleep(30 * time.Millisecond)
				_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"error"}`)
				_ = proc.Kill()
				return
			}
			time.Sleep(40 * time.Millisecond)
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":1.5}`)
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
			_ = proc.Kill()
		}()
		return proc, nil
	})

	// Case 1: IPC connects then fails before playback starts -> OnIPCReady fires, OnPlaybackStart must NOT fire.
	_, err := p.PlayWithFallback(context.Background(), []domain.StreamSource{{URL: "https://cdn/fail-early.mp4"}}, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		OnIPCReady: func(*IPCController) {
			mu.Lock()
			events = append(events, "ipc-fail")
			mu.Unlock()
		},
		OnPlaybackStart: func() {
			mu.Lock()
			events = append(events, "start-fail")
			startCalls++
			mu.Unlock()
		},
	})
	if err == nil {
		t.Fatalf("expected error on fail-early stream")
	}
	mu.Lock()
	if startCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected OnPlaybackStart not to fire on pre-start failure, got %d", startCalls)
	}
	mu.Unlock()

	// Case 2: Normal playback -> OnIPCReady fires first, then OnPlaybackStart fires exactly once.
	_, err = p.PlayWithFallback(context.Background(), []domain.StreamSource{{URL: "https://cdn/ok.mp4"}}, PlayOptions{
		HandshakeTimeout: 2 * time.Second,
		OnIPCReady: func(*IPCController) {
			mu.Lock()
			events = append(events, "ipc-ok")
			mu.Unlock()
		},
		OnPlaybackStart: func() {
			mu.Lock()
			events = append(events, "start-ok")
			startCalls++
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("expected ok stream to succeed, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if startCalls != 1 {
		t.Fatalf("expected OnPlaybackStart to fire exactly once, got %d", startCalls)
	}
	ipcIdx := slices.Index(events, "ipc-ok")
	startIdx := slices.Index(events, "start-ok")
	if ipcIdx < 0 || startIdx < 0 || ipcIdx >= startIdx {
		t.Fatalf("expected ipc-ok before start-ok, got %v", events)
	}
}

func TestBuildMpvArgsIncludesAudioLangs(t *testing.T) {
	args := BuildMpvArgs(domain.StreamSource{URL: "https://cdn.example/video.mkv"}, `\\.\pipe\test`, PlayOptions{
		AudioLangs: []string{"eng", "en", "jpn", "ja"},
		SubLangs:   []string{"id", "en"},
	})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--alang=eng,en,jpn,ja") {
		t.Fatalf("expected --alang flag in mpv args, got: %v", args)
	}
	if !strings.Contains(joined, "--slang=id,en") {
		t.Fatalf("expected --slang flag in mpv args, got: %v", args)
	}
}

func TestBuildMpvArgsHardsubAndHLSExtensions(t *testing.T) {
	hardsubArgs := BuildMpvArgs(domain.StreamSource{
		URL:     "https://cdn.example/master.m3u8",
		Format:  "hls",
		Hardsub: true,
		Subtitles: []domain.SubtitleTrack{
			{URL: "https://cdn.example/sub.vtt", Lang: "en"},
		},
	}, `\\.\pipe\test`, PlayOptions{
		SubLangs: []string{"en", "id"},
		SubScale: 1.2,
		SubDelay: 0.5,
	})
	joinedHard := strings.Join(hardsubArgs, " ")
	if !strings.Contains(joinedHard, "--demuxer-lavf-o=allowed_extensions=ALL") {
		t.Fatalf("expected HLS demuxer allowed_extensions=ALL, got: %v", hardsubArgs)
	}
	if !strings.Contains(joinedHard, "--sid=no") {
		t.Fatalf("expected --sid=no for hardsub stream, got: %v", hardsubArgs)
	}
	if strings.Contains(joinedHard, "--slang=") || strings.Contains(joinedHard, "--sub-file=") || strings.Contains(joinedHard, "--sub-scale=") || strings.Contains(joinedHard, "--sub-delay=") {
		t.Fatalf("expected no subtitle flags for hardsub stream, got: %v", hardsubArgs)
	}

	softsubArgs := BuildMpvArgs(domain.StreamSource{
		URL:     "https://cdn.example/video.mp4",
		Format:  "mp4",
		Hardsub: false,
		Subtitles: []domain.SubtitleTrack{
			{URL: "https://cdn.example/sub.vtt", Lang: "en"},
		},
	}, `\\.\pipe\test`, PlayOptions{
		SubLangs: []string{"en"},
	})
	joinedSoft := strings.Join(softsubArgs, " ")
	if strings.Contains(joinedSoft, "--sid=no") {
		t.Fatalf("did not expect --sid=no on softsub stream, got: %v", softsubArgs)
	}
	if !strings.Contains(joinedSoft, "--slang=en") || !strings.Contains(joinedSoft, "--sub-file=https://cdn.example/sub.vtt") {
		t.Fatalf("expected softsub flags to be preserved, got: %v", softsubArgs)
	}
}
