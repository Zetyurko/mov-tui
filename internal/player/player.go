package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// ErrMpvNotFound is returned when the mandatory mpv binary is not installed.
var ErrMpvNotFound = errors.New("mpv binary not found; run 'mov-tui doctor' for install instructions")

// PlayOptions configures a single playback attempt or auto-fallback chain.
type PlayOptions struct {
	Title            string
	ResumeAtSec      float64
	HandshakeTimeout time.Duration
	WatchedThreshold float64 // fraction 0..1 (defaults to 0.90)
	ExtraArgs        []string
	AudioLangs       []string
	SubLangs         []string
	SubScale         float64
	SubDelay         float64
	KeepOpen         bool
	ScriptPath       string
	OnProgress       func(posSec, durSec float64)
	OnAttempt        func(idx, total int, src domain.StreamSource)
	OnIPCReady       func(ipc *IPCController)
	OnPlaybackStart  func()
	// ResolveSource optionally transforms a StreamSource immediately before launching mpv
	// (e.g. starting a Torrent-to-HTTP bridge) and returns a cleanup func run on attempt exit.
	ResolveSource func(ctx context.Context, src domain.StreamSource) (domain.StreamSource, func(), error)
}

// ProbeResult captures mpv binary availability and detected version.
type ProbeResult struct {
	Found   bool
	Path    string
	Version string
	Err     error
}

// PlayResult reports the outcome after mpv finishes or exhausts fallback sources.
type PlayResult struct {
	UsedStream      domain.StreamSource
	PositionSec     float64
	DurationSec     float64
	Completed       bool // true when end-file reason == "eof" or >= 90% watched
	EndReason       EndReason
	Attempts        int
	FinalEpisodeKey string
	SeamlessHandled bool
}

// ProcessHandle abstracts a spawned player process so unit tests can mock mpv.
type ProcessHandle interface {
	Wait() error
	Kill() error
	Stderr() string
}

// Launcher spawns mpv with built arguments and an IPC path.
type Launcher func(ctx context.Context, mpvPath string, args []string) (ProcessHandle, error)

// Player manages mandatory mpv execution via JSON IPC and stream auto-fallback.
type Player struct {
	mpvPath  string
	launcher Launcher
}

// New creates a Player bound to mpvPath (defaults to "mpv").
func New(mpvPath string) *Player {
	if strings.TrimSpace(mpvPath) == "" {
		mpvPath = "mpv"
	}
	return &Player{
		mpvPath:  mpvPath,
		launcher: defaultLauncher,
	}
}

// NewWithLauncher constructs a Player with a custom process launcher (for tests).
func NewWithLauncher(mpvPath string, launcher Launcher) *Player {
	p := New(mpvPath)
	if launcher != nil {
		p.launcher = launcher
	}
	return p
}

// CheckAvailable verifies that mpv exists on PATH or at the configured path.
func (p *Player) CheckAvailable() (string, error) {
	resolved, err := resolveMpvBinary(p.mpvPath)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrMpvNotFound, err)
	}
	return resolved, nil
}

// Probe checks whether mpv is reachable and extracts its version string via `mpv --version`.
func (p *Player) Probe(ctx context.Context) ProbeResult {
	return ProbeMpv(ctx, p.mpvPath)
}

// ProbeMpv checks mpv binary availability and parses the version reported by `--version`.
func ProbeMpv(ctx context.Context, configuredPath string) ProbeResult {
	target := strings.TrimSpace(configuredPath)
	if target == "" {
		target = "mpv"
	}
	resolved, err := resolveMpvBinary(target)
	if err != nil {
		return ProbeResult{Found: false, Err: fmt.Errorf("%w: %v", ErrMpvNotFound, err)}
	}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, resolved, "--version").Output()
	if err != nil {
		return ProbeResult{Found: true, Path: resolved}
	}
	return ProbeResult{
		Found:   true,
		Path:    resolved,
		Version: ParseMpvVersion(string(out)),
	}
}

// ParseMpvVersion extracts the short version (e.g. "0.38" from "mpv v0.38.0 ...") from `mpv --version`.
func ParseMpvVersion(raw string) string {
	line := strings.TrimSpace(strings.SplitN(raw, "\n", 2)[0])
	fields := strings.Fields(line)
	for i, f := range fields {
		if strings.EqualFold(f, "mpv") && i+1 < len(fields) {
			return cleanMpvVersionToken(fields[i+1])
		}
	}
	return ""
}

func cleanMpvVersionToken(tok string) string {
	tok = strings.TrimPrefix(strings.TrimSpace(tok), "v")
	if tok == "" {
		return ""
	}
	// Strip git suffix like "0.38.0-12-gabc" -> "0.38.0", then trim trailing ".0" to "0.38" if minor exists.
	if head, _, ok := strings.Cut(tok, "-"); ok && head != "" {
		tok = head
	}
	parts := strings.Split(tok, ".")
	if len(parts) >= 3 && parts[2] == "0" {
		return parts[0] + "." + parts[1]
	}
	return tok
}

// SplitArgs splits an extra-arguments string respecting single and double quotes.
func SplitArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	inTok := false
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inTok = true
		case r == ' ' || r == '\t' || r == '\r' || r == '\n':
			if inTok {
				args = append(args, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteRune(r)
			inTok = true
		}
	}
	if inTok {
		args = append(args, cur.String())
	}
	return args
}

func resolveMpvBinary(configured string) (string, error) {
	if runtime.GOOS == "windows" {
		base := filepath.Base(configured)
		if strings.EqualFold(base, "mpv") || strings.EqualFold(base, "mpv.com") {
			exeCandidate := configured[:len(configured)-len(base)] + "mpv.exe"
			if resolved, err := exec.LookPath(exeCandidate); err == nil {
				return resolved, nil
			}
		}
	}
	return exec.LookPath(configured)
}

// PlayWithFallback tries each StreamSource in order. It advances to the next candidate
// only on handshake timeout or IPC end-file reason == "error"; user quit/stop halts fallback.
func (p *Player) PlayWithFallback(ctx context.Context, streams []domain.StreamSource, opts PlayOptions) (PlayResult, error) {
	var res PlayResult
	if len(streams) == 0 {
		return res, errors.New("no playable stream sources provided")
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 10 * time.Second
	}
	threshold := opts.WatchedThreshold
	if threshold <= 0 || threshold > 1 {
		threshold = 0.90
	}

	var lastErr error
	for i, src := range streams {
		res.Attempts = i + 1
		if opts.OnAttempt != nil {
			opts.OnAttempt(i, len(streams), src)
		}

		state, err := p.playSingle(ctx, src, opts)
		if err == nil {
			res.UsedStream = src
			res.PositionSec = state.PositionSec
			res.DurationSec = state.DurationSec
			res.EndReason = state.EndReason
			res.Completed = state.EndReason == EndReasonEOF || (state.DurationSec > 0 && state.PositionSec/state.DurationSec >= threshold)
			return res, nil
		}

		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return res, ctx.Err()
		}
		lastErr = err
	}

	return res, fmt.Errorf("all %d stream source(s) failed: %w", len(streams), lastErr)
}

func (p *Player) playSingle(ctx context.Context, src domain.StreamSource, opts PlayOptions) (PlaybackState, error) {
	handshakeTimeout := opts.HandshakeTimeout
	if opts.ResolveSource != nil {
		if strings.EqualFold(src.Format, "torrent") && handshakeTimeout < 25*time.Second {
			handshakeTimeout = 25 * time.Second
		}
		resolved, cleanup, err := opts.ResolveSource(ctx, src)
		if err != nil {
			return PlaybackState{}, err
		}
		if cleanup != nil {
			defer cleanup()
		}
		src = resolved
	}

	ipcPath, err := allocateIPCPath()
	if err != nil {
		return PlaybackState{}, fmt.Errorf("allocate mpv ipc path: %w", err)
	}
	defer cleanupIPC(ipcPath)

	args := BuildMpvArgs(src, ipcPath, opts)
	proc, err := p.launcher(ctx, p.mpvPath, args)
	if err != nil {
		return PlaybackState{}, err
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- proc.Wait() }()

	ipcCtx, cancelIPC := context.WithCancel(ctx)
	defer cancelIPC()

	state, ipcErr := connectAndObserve(ipcCtx, ipcPath, handshakeTimeout, opts.OnProgress, opts.OnIPCReady, opts.OnPlaybackStart)
	if ipcErr != nil {
		_ = proc.Kill()
		<-waitCh
		stderrMsg := strings.TrimSpace(proc.Stderr())
		if stderrMsg != "" {
			return state, fmt.Errorf("%w (%s)", ipcErr, stderrMsg)
		}
		return state, ipcErr
	}

	if state.EndReason == EndReasonError {
		_ = proc.Kill()
		<-waitCh
		return state, fmt.Errorf("%w: mpv reported end-file reason=error", errStreamFailed)
	}

	// Wait briefly for mpv to exit cleanly if it hasn't already after end-file.
	select {
	case <-waitCh:
	case <-time.After(2 * time.Second):
		_ = proc.Kill()
		<-waitCh
	}
	return state, nil
}

// BuildMpvArgs constructs mpv CLI flags detached from the TUI terminal (--no-terminal).
func BuildMpvArgs(src domain.StreamSource, ipcPath string, opts PlayOptions) []string {
	args := []string{
		"--no-terminal",
		"--input-ipc-server=" + ipcPath,
	}
	if opts.KeepOpen {
		args = append(args, "--keep-open=yes")
	}
	if strings.TrimSpace(opts.ScriptPath) != "" {
		args = append(args, "--script="+opts.ScriptPath)
	}
	for _, extra := range opts.ExtraArgs {
		if trimmed := strings.TrimSpace(extra); trimmed != "" {
			args = append(args, trimmed)
		}
	}
	if opts.Title != "" {
		args = append(args, "--force-media-title="+opts.Title)
	}
	if opts.ResumeAtSec >= 1 {
		args = append(args, "--start="+strconv.FormatFloat(opts.ResumeAtSec, 'f', 1, 64))
	}
	if len(src.Headers) > 0 {
		keys := make([]string, 0, len(src.Headers))
		for k := range src.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fields := make([]string, 0, len(keys))
		for _, k := range keys {
			if strings.EqualFold(k, "user-agent") {
				args = append(args, "--user-agent="+src.Headers[k])
				continue
			}
			fields = append(fields, fmt.Sprintf("%s: %s", k, src.Headers[k]))
		}
		if len(fields) > 0 {
			args = append(args, "--http-header-fields="+strings.Join(fields, ","))
		}
	}
	if strings.EqualFold(src.Format, "hls") || strings.Contains(strings.ToLower(src.URL), ".m3u8") {
		args = append(args, "--demuxer-lavf-o=allowed_extensions=ALL")
	}
	if len(opts.AudioLangs) > 0 {
		args = append(args, "--alang="+strings.Join(opts.AudioLangs, ","))
	}
	if src.Hardsub {
		args = append(args, "--sid=no")
	} else {
		if len(opts.SubLangs) > 0 {
			args = append(args, "--slang="+strings.Join(opts.SubLangs, ","))
		}
		if opts.SubScale > 0 && opts.SubScale != 1.0 {
			args = append(args, "--sub-scale="+strconv.FormatFloat(opts.SubScale, 'f', 2, 64))
		}
		if opts.SubDelay != 0 {
			args = append(args, "--sub-delay="+strconv.FormatFloat(opts.SubDelay, 'f', 2, 64))
		}
		for _, sub := range src.Subtitles {
			target := strings.TrimSpace(sub.LocalPath)
			if target == "" {
				target = strings.TrimSpace(sub.URL)
			}
			if target != "" {
				args = append(args, "--sub-file="+target)
			}
		}
	}
	args = append(args, src.URL)
	return args
}

func defaultLauncher(_ context.Context, mpvPath string, args []string) (ProcessHandle, error) {
	if resolved, err := resolveMpvBinary(mpvPath); err == nil {
		mpvPath = resolved
	}
	cmd := exec.Command(mpvPath, args...)
	// Keep Stdin/Stdout nil so mpv never competes with Bubble Tea's terminal.
	cmd.Stdin = nil
	cmd.Stdout = nil
	buf := &boundedBuffer{max: 64 * 1024}
	cmd.Stderr = buf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start mpv: %w", err)
	}
	return &osProcessHandle{cmd: cmd, stderr: buf}, nil
}

type osProcessHandle struct {
	cmd    *exec.Cmd
	stderr *boundedBuffer
}

func (h *osProcessHandle) Wait() error { return h.cmd.Wait() }
func (h *osProcessHandle) Kill() error {
	if h.cmd.Process == nil {
		return nil
	}
	return h.cmd.Process.Kill()
}
func (h *osProcessHandle) Stderr() string { return h.stderr.String() }

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() >= b.max {
		return len(p), nil
	}
	remain := b.max - b.buf.Len()
	if len(p) > remain {
		b.buf.Write(p[:remain])
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
