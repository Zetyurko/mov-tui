package player

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// EndReason classifies how mpv finished playing a file via the JSON IPC "end-file" event.
type EndReason string

const (
	EndReasonEOF     EndReason = "eof"
	EndReasonQuit    EndReason = "quit"
	EndReasonStop    EndReason = "stop"
	EndReasonError   EndReason = "error"
	EndReasonUnknown EndReason = "unknown"
)

// PlaybackState summarizes the final or live playback state reported by mpv.
type PlaybackState struct {
	Started     bool
	PositionSec float64
	DurationSec float64
	EndReason   EndReason
}

type ipcEvent struct {
	Event  string   `json:"event"`
	Reason string   `json:"reason,omitempty"`
	Name   string   `json:"name,omitempty"`
	Data   any      `json:"data,omitempty"`
	Args   []string `json:"args,omitempty"`
	ID     int      `json:"id,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// LoadFileOptions configures mpv properties when switching media files inside an active mpv window.
type LoadFileOptions struct {
	Title       string
	ResumeAtSec float64
	Headers     map[string]string
	AudioLangs  []string
	SubLangs    []string
	SubDelay    float64
}

// IPCController provides thread-safe live command dispatch (e.g. sub-add) to a running mpv process.
type IPCController struct {
	mu     sync.Mutex
	conn   net.Conn
	closed bool
}

func (c *IPCController) SendCommand(args ...any) error {
	if c == nil || len(args) == 0 {
		return errors.New("empty mpv ipc command")
	}
	payload, err := json.Marshal(struct {
		Command []any `json:"command"`
	}{Command: args})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.conn == nil {
		return errors.New("mpv ipc connection closed")
	}
	_, err = c.conn.Write(payload)
	return err
}

// AddSubtitle dynamically loads a subtitle path or URL into the active mpv session.
// flag may be "select", "auto", or "cached".
func (c *IPCController) AddSubtitle(pathOrURL, flag, title, lang string) error {
	if strings.TrimSpace(pathOrURL) == "" {
		return errors.New("empty subtitle path")
	}
	if flag == "" {
		flag = "auto"
	}
	cmd := []any{"sub-add", pathOrURL, flag}
	if title != "" || lang != "" {
		cmd = append(cmd, title)
	}
	if lang != "" {
		cmd = append(cmd, lang)
	}
	return c.SendCommand(cmd...)
}

// SetProperty updates an mpv property at runtime via JSON IPC.
func (c *IPCController) SetProperty(name string, value any) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("empty mpv property name")
	}
	return c.SendCommand("set_property", name, value)
}

// SendScriptMessage sends a targeted message to an mpv Lua script client.
func (c *IPCController) SendScriptMessage(target string, args ...string) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("empty mpv script target")
	}
	cmd := make([]any, 0, 2+len(args))
	cmd = append(cmd, "script-message-to", target)
	for _, a := range args {
		cmd = append(cmd, a)
	}
	return c.SendCommand(cmd...)
}

// ShowToast displays a non-intrusive ASS pill toast via mov_tui_osd.lua.
func (c *IPCController) ShowToast(msg string, durationSec int) error {
	if durationSec <= 0 {
		durationSec = 3
	}
	return c.SendScriptMessage("mov_tui_osd", "toast", msg, strconv.Itoa(durationSec))
}

// SetSkipSegments pushes serialized opening/ending/recap timestamps to mov_tui_osd.lua.
func (c *IPCController) SetSkipSegments(serialized string) error {
	return c.SendScriptMessage("mov_tui_osd", "set-segments", serialized)
}

// StartCountdown triggers the cancelable EOF next-episode OSD countdown in mpv.
func (c *IPCController) StartCountdown(seconds int, nextTitle string) error {
	if seconds <= 0 {
		seconds = 5
	}
	return c.SendScriptMessage("mov_tui_osd", "countdown-start", strconv.Itoa(seconds), nextTitle)
}

// CancelCountdown hides any active next-episode countdown in mpv.
func (c *IPCController) CancelCountdown() error {
	return c.SendScriptMessage("mov_tui_osd", "countdown-cancel")
}

// ResetEpisodeOSD clears skip segments and countdown state before switching episodes.
func (c *IPCController) ResetEpisodeOSD() error {
	return c.SendScriptMessage("mov_tui_osd", "reset-episode")
}

// LoadFile resets per-stream mpv properties and replaces the active media in the existing mpv window.
func (c *IPCController) LoadFile(src domain.StreamSource, opts LoadFileOptions) error {
	if strings.TrimSpace(src.URL) == "" {
		return errors.New("empty stream url")
	}
	if err := c.SetProperty("force-media-title", opts.Title); err != nil {
		return err
	}
	if opts.ResumeAtSec >= 1 {
		_ = c.SetProperty("start", strconv.FormatFloat(opts.ResumeAtSec, 'f', 1, 64))
	} else {
		_ = c.SetProperty("start", "none")
	}
	_ = c.SetProperty("sub-delay", opts.SubDelay)
	if len(opts.AudioLangs) > 0 {
		_ = c.SetProperty("alang", opts.AudioLangs)
	} else {
		_ = c.SetProperty("alang", []string{})
	}
	if len(opts.SubLangs) > 0 {
		_ = c.SetProperty("slang", opts.SubLangs)
	} else {
		_ = c.SetProperty("slang", []string{})
	}

	userAgent := "libmpv"
	var headerFields []string
	if len(opts.Headers) > 0 {
		keys := make([]string, 0, len(opts.Headers))
		for k := range opts.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.EqualFold(k, "user-agent") {
				if ua := strings.TrimSpace(opts.Headers[k]); ua != "" {
					userAgent = ua
				}
				continue
			}
			headerFields = append(headerFields, fmt.Sprintf("%s: %s", k, opts.Headers[k]))
		}
	}
	_ = c.SetProperty("user-agent", userAgent)
	if headerFields == nil {
		headerFields = []string{}
	}
	_ = c.SetProperty("http-header-fields", headerFields)
	_ = c.SetProperty("sub-files", []string{})
	if strings.EqualFold(src.Format, "hls") || strings.Contains(strings.ToLower(src.URL), ".m3u8") {
		_ = c.SetProperty("demuxer-lavf-o", "allowed_extensions=ALL")
	}
	if src.Hardsub {
		_ = c.SetProperty("sid", "no")
	} else {
		_ = c.SetProperty("sid", "auto")
	}

	if err := c.SendCommand("loadfile", src.URL, "replace"); err != nil {
		return err
	}
	// --keep-open=yes pauses mpv at EOF; ensure playback resumes immediately for the new episode.
	_ = c.SetProperty("pause", false)
	return nil
}

// Quit asks mpv to exit cleanly via IPC.
func (c *IPCController) Quit() error {
	return c.SendCommand("quit")
}

func (c *IPCController) closeHandle() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.conn = nil
	c.mu.Unlock()
}

func connectAndObserve(
	ctx context.Context,
	ipcPath string,
	handshakeTimeout time.Duration,
	onProgress func(posSec, durSec float64),
	onIPCReady func(*IPCController),
	onStarted func(),
) (PlaybackState, error) {
	var state PlaybackState
	startedNotified := false
	markStarted := func() {
		state.Started = true
		if !startedNotified {
			startedNotified = true
			if onStarted != nil {
				onStarted()
			}
		}
	}

	conn, err := dialWithRetry(ctx, ipcPath, handshakeTimeout)
	if err != nil {
		return state, err
	}
	defer conn.Close()

	ctrl := &IPCController{conn: conn}
	defer ctrl.closeHandle()

	handshakeTimer := time.NewTimer(handshakeTimeout)
	defer handshakeTimer.Stop()

	type readMsg struct {
		ev  ipcEvent
		eof bool
		err error
	}
	msgCh := make(chan readMsg, 16)
	go func() {
		scanner := bufio.NewScanner(conn)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for scanner.Scan() {
			var ev ipcEvent
			if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
				continue
			}
			msgCh <- readMsg{ev: ev}
		}
		msgCh <- readMsg{eof: true, err: scanner.Err()}
	}()

	// Subscribe to time-pos, duration, and pause changes asynchronously so a synchronous
	// pipe write cannot block reading incoming IPC events.
	writeErrCh := make(chan error, 1)
	go func() {
		cmds := [][]any{
			{"observe_property", 1, "time-pos"},
			{"observe_property", 2, "duration"},
			{"observe_property", 3, "pause"},
		}
		for _, c := range cmds {
			if err := ctrl.SendCommand(c...); err != nil {
				writeErrCh <- fmt.Errorf("write mpv ipc observe: %w", err)
				return
			}
		}
		if onIPCReady != nil {
			onIPCReady(ctrl)
		}
	}()

	var lastEmit time.Time
	var mu sync.Mutex
	emit := func(force bool) {
		if onProgress == nil || state.PositionSec <= 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if force || time.Since(lastEmit) >= 5*time.Second {
			lastEmit = time.Now()
			onProgress(state.PositionSec, state.DurationSec)
		}
	}

	var observeWriteErr error

	for {
		var timeoutCh <-chan time.Time
		if !state.Started {
			timeoutCh = handshakeTimer.C
		}
		select {
		case <-ctx.Done():
			emit(true)
			return state, ctx.Err()
		case wErr := <-writeErrCh:
			observeWriteErr = wErr
			writeErrCh = nil
		case <-timeoutCh:
			return state, fmt.Errorf("mpv playback handshake timed out after %s", handshakeTimeout)
		case msg := <-msgCh:
			if msg.eof || msg.err != nil {
				emit(true)
				if !state.Started && state.EndReason == "" && observeWriteErr != nil {
					return state, observeWriteErr
				}
				if state.EndReason == "" {
					if state.Started {
						state.EndReason = EndReasonQuit
					} else {
						state.EndReason = EndReasonError
					}
				}
				return state, nil
			}
			ev := msg.ev
			switch ev.Event {
			case "playback-restart":
				markStarted()
			case "property-change":
				switch ev.Name {
				case "time-pos":
					if f, ok := toFloat(ev.Data); ok {
						state.PositionSec = f
						if f > 0 {
							markStarted()
						}
						emit(false)
					}
				case "duration":
					if f, ok := toFloat(ev.Data); ok && f > 0 {
						state.DurationSec = f
					}
				case "pause":
					if b, ok := ev.Data.(bool); ok && b {
						emit(true)
					}
				}
			case "end-file":
				emit(true)
				state.EndReason = normalizeEndReason(ev.Reason)
				return state, nil
			}
		}
	}
}

func dialWithRetry(ctx context.Context, ipcPath string, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for {
		dialCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		conn, err := dialIPC(dialCtx, ipcPath)
		cancel()
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("connect mpv ipc %s: %w", ipcPath, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func normalizeEndReason(r string) EndReason {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "eof":
		return EndReasonEOF
	case "quit":
		return EndReasonQuit
	case "stop":
		return EndReasonStop
	case "error":
		return EndReasonError
	default:
		return EndReasonUnknown
	}
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

var errStreamFailed = errors.New("stream playback failed")
