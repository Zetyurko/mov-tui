package player

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestWriteHelperScriptCreatesDeterministicLuaFile(t *testing.T) {
	dir, scriptPath, err := WriteHelperScript(HelperScriptConfig{
		Language: "id",
		SkipMode: "ask",
		Episodic: true,
	})
	if err != nil {
		t.Fatalf("WriteHelperScript failed: %v", err)
	}
	defer os.RemoveAll(dir)

	if filepath.Base(scriptPath) != HelperScriptName {
		t.Fatalf("expected filename %q, got %q", HelperScriptName, filepath.Base(scriptPath))
	}
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read helper script failed: %v", err)
	}
	txt := string(raw)
	for _, want := range []string{`local LANG = "id"`, `local SKIP_MODE = "ask"`, `local EPISODIC = true`, `Lewati Opening`, `"mov-tui-ev"`} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q in generated lua script", want)
		}
	}
}

func TestPlaySessionSeamlessNextAndInWindowFallback(t *testing.T) {
	eps := []domain.Episode{
		{EpisodeKey: "1", Title: "Episode 1", SeasonNum: 1, EpisodeNum: 1},
		{EpisodeKey: "2", Title: "Episode 2", SeasonNum: 1, EpisodeNum: 2},
	}

	var mu sync.Mutex
	var cmds []string
	var startedEps []string
	var finishedEps []string

	p := NewWithLauncher("mpv", func(ctx context.Context, _ string, args []string) (ProcessHandle, error) {
		ipcPath := extractIPCArg(args)
		if !stringsContainsPrefix(args, "--keep-open=yes") || !stringsContainsPrefix(args, "--script=") {
			return nil, fmt.Errorf("expected --keep-open=yes and --script= in args: %v", args)
		}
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

			loadCount := 0
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
					line := sc.Text()
					var msg struct {
						Command []any `json:"command"`
					}
					if err := json.Unmarshal([]byte(line), &msg); err != nil || len(msg.Command) == 0 {
						continue
					}
					mu.Lock()
					cmds = append(cmds, line)
					mu.Unlock()

					if msg.Command[0] == "loadfile" && len(msg.Command) >= 2 {
						u, _ := msg.Command[1].(string)
						loadCount++
						if strings.Contains(u, "bad-ep2") {
							_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"error"}`)
						} else {
							if loadCount == 2 {
								// Simulate stray end-file reason=eof during awaitingLoad before file-loaded arrives.
								_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"eof"}`)
							}
							_, _ = fmt.Fprintln(conn, `{"event":"file-loaded"}`)
							_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
							_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"duration","data":1200}`)
							_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":100}`)
							time.Sleep(30 * time.Millisecond)
							_, _ = fmt.Fprintln(conn, `{"event":"end-file","reason":"quit"}`)
							_ = proc.Kill()
						}
					} else if len(msg.Command) >= 3 && msg.Command[0] == "script-message-to" && msg.Command[2] == "countdown-start" {
						_, _ = fmt.Fprintln(conn, `{"event":"client-message","args":["mov-tui-ev","next"]}`)
					}
				}
			}()

			// Start Episode 1 -> hit 85% -> reach EOF -> trigger countdown -> client-message next.
			_, _ = fmt.Fprintln(conn, `{"event":"playback-restart"}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"duration","data":1000}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"time-pos","data":850}`)
			_, _ = fmt.Fprintln(conn, `{"event":"property-change","name":"eof-reached","data":true}`)
			<-proc.done
		}()
		return proc, nil
	})

	res, err := p.PlaySession(context.Background(), eps[0], []domain.StreamSource{
		{URL: "https://cdn.example/ep1.mp4", Server: "Good"},
	}, SessionOptions{
		HandshakeTimeout: 2 * time.Second,
		UILanguage:       "en",
		SkipMode:         "ask",
		AutoNextMode:     "ask",
		CountdownSec:     5,
		FindAdjacentEpisode: func(cur domain.Episode, delta int) *domain.Episode {
			if cur.EpisodeKey == "1" && delta == 1 {
				return &eps[1]
			}
			if cur.EpisodeKey == "2" && delta == -1 {
				return &eps[0]
			}
			return nil
		},
		FetchEpisodeStreams: func(ctx context.Context, ep domain.Episode, forceFresh bool) ([]domain.StreamSource, error) {
			return []domain.StreamSource{
				{URL: "https://cdn.example/bad-ep2.mp4", Server: "Broken"},
				{URL: "https://cdn.example/good-ep2.mp4", Server: "Fallback"},
			}, nil
		},
		OnEpisodeStarted: func(_ context.Context, _ *IPCController, ep domain.Episode, src domain.StreamSource, _ int64, _ bool) {
			mu.Lock()
			startedEps = append(startedEps, ep.EpisodeKey+":"+src.URL)
			mu.Unlock()
		},
		OnEpisodeFinished: func(ep domain.Episode, _ domain.StreamSource, _, _ float64, completed bool, reason EndReason, _, _ string) {
			mu.Lock()
			finishedEps = append(finishedEps, fmt.Sprintf("%s:%v:%s", ep.EpisodeKey, completed, reason))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("PlaySession failed: %v", err)
	}
	if res.FinalEpisode.EpisodeKey != "2" || res.UsedStream.URL != "https://cdn.example/good-ep2.mp4" {
		t.Fatalf("unexpected final session result: %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	joinedCmds := strings.Join(cmds, "\n")
	if !strings.Contains(joinedCmds, `"countdown-start"`) {
		t.Fatalf("expected countdown-start IPC command, got:\n%s", joinedCmds)
	}
	if !strings.Contains(joinedCmds, `"start","none"`) || !strings.Contains(joinedCmds, `"pause",false`) {
		t.Fatalf("expected LoadFile to reset start=none and pause=false, got:\n%s", joinedCmds)
	}
	if !strings.Contains(joinedCmds, `"user-agent","libmpv"`) {
		t.Fatalf("expected LoadFile to set user-agent=libmpv when no custom UA header is given, got:\n%s", joinedCmds)
	}
	if !strings.Contains(joinedCmds, `"sub-files",[]`) {
		t.Fatalf("expected LoadFile to clear sub-files before loadfile, got:\n%s", joinedCmds)
	}
	if len(startedEps) < 2 || startedEps[0] != "1:https://cdn.example/ep1.mp4" || startedEps[1] != "2:https://cdn.example/good-ep2.mp4" {
		t.Fatalf("unexpected started episodes: %v", startedEps)
	}
	if len(finishedEps) < 2 {
		t.Fatalf("expected both Ep 1 and Ep 2 finished callbacks, got %v", finishedEps)
	}
}

func stringsContainsPrefix(items []string, prefix string) bool {
	for _, s := range items {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
