package player

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// SessionOptions configures a single-window multi-episode seamless mpv playback session.
type SessionOptions struct {
	InitialResumeSec    float64
	HandshakeTimeout    time.Duration
	WatchedThreshold    float64
	ExtraArgs           []string
	SubLangs            []string
	SubScale            float64
	SubDelay            float64
	UILanguage          string // "en" | "id"
	SkipMode            string // "ask" | "auto" | "off"
	AutoNextMode        string // "ask" | "auto" | "off"
	CountdownSec        int
	BuildTitle          func(ep domain.Episode) string
	AudioLangs          func(streams []domain.StreamSource) []string
	FindAdjacentEpisode func(cur domain.Episode, delta int) *domain.Episode
	FetchEpisodeStreams func(ctx context.Context, ep domain.Episode, forceFresh bool) ([]domain.StreamSource, error)
	ResolveSource       func(ctx context.Context, ep domain.Episode, src domain.StreamSource, attemptIdx, total int) (domain.StreamSource, int64, func(), error)
	OnAttempt           func(ep domain.Episode, idx, total int, src domain.StreamSource)
	OnEpisodeStarted    func(epCtx context.Context, ipc *IPCController, ep domain.Episode, resolved domain.StreamSource, fileSize int64, isInitial bool)
	OnProgress          func(ep domain.Episode, posSec, durSec float64)
	OnEpisodeFinished   func(ep domain.Episode, src domain.StreamSource, posSec, durSec float64, completed bool, reason EndReason, audioLang, subLang string)
	OnPlaybackStart     func()
	OnIPCReady          func(ipc *IPCController)
}

// SessionResult summarizes the final state when a seamless mpv session exits.
type SessionResult struct {
	FinalEpisode domain.Episode
	UsedStream   domain.StreamSource
	PositionSec  float64
	DurationSec  float64
	Completed    bool
	EndReason    EndReason
	Attempts     int
}

// ToPlayResult converts SessionResult to a PlayResult for unified TUI completion handling.
func (r SessionResult) ToPlayResult() PlayResult {
	return PlayResult{
		UsedStream:      r.UsedStream,
		PositionSec:     r.PositionSec,
		DurationSec:     r.DurationSec,
		Completed:       r.Completed,
		EndReason:       r.EndReason,
		Attempts:        r.Attempts,
		FinalEpisodeKey: r.FinalEpisode.EpisodeKey,
		SeamlessHandled: true,
	}
}

// PlaySession launches mpv once with --keep-open=yes and an embedded Lua OSD helper script,
// supporting seamless Shift+N / Shift+P episode switching, cancelable EOF countdowns, skip OP/ED,
// background >=80% prefetch, and in-window stream auto-fallback.
func (p *Player) PlaySession(
	ctx context.Context,
	initialEp domain.Episode,
	initialStreams []domain.StreamSource,
	opts SessionOptions,
) (SessionResult, error) {
	var res SessionResult
	res.FinalEpisode = initialEp
	if len(initialStreams) == 0 {
		return res, errors.New("no playable stream sources provided")
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 10 * time.Second
	}
	threshold := opts.WatchedThreshold
	if threshold <= 0 || threshold > 1 {
		threshold = 0.90
	}
	if opts.CountdownSec <= 0 {
		opts.CountdownSec = 5
	}
	tr := func(en, id string) string {
		if strings.EqualFold(strings.TrimSpace(opts.UILanguage), "id") {
			return id
		}
		return en
	}
	buildTitle := opts.BuildTitle
	if buildTitle == nil {
		buildTitle = func(ep domain.Episode) string { return ep.Title }
	}
	audioLangsFn := opts.AudioLangs
	if audioLangsFn == nil {
		audioLangsFn = func([]domain.StreamSource) []string { return nil }
	}

	scriptDir, scriptPath, err := WriteHelperScript(HelperScriptConfig{
		Language: opts.UILanguage,
		SkipMode: opts.SkipMode,
		Episodic: true,
	})
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(scriptDir)

	// 1. Launch initial mpv process, trying initial fallback candidates if handshake/start fails.
	var (
		proc       ProcessHandle
		waitCh     chan error
		ipcPath    string
		ctrl       *IPCController
		msgCh      chan sessionReadMsg
		curCleanup func()
		curStream  domain.StreamSource
		curSize    int64
		curIdx     int
		lastErr    error
		started    bool
		firstEvs   []ipcEvent
	)

	cleanupCurrent := func() {
		if curCleanup != nil {
			curCleanup()
			curCleanup = nil
		}
	}
	defer cleanupCurrent()

	for i, cand := range initialStreams {
		res.Attempts = i + 1
		if opts.OnAttempt != nil {
			opts.OnAttempt(initialEp, i, len(initialStreams), cand)
		}
		resolved := cand
		var size int64
		var cfn func()
		if opts.ResolveSource != nil {
			resolved, size, cfn, err = opts.ResolveSource(ctx, initialEp, cand, i, len(initialStreams))
			if err != nil {
				if errors.Is(err, context.Canceled) || ctx.Err() != nil {
					return res, ctx.Err()
				}
				lastErr = err
				continue
			}
		}

		curCleanup = cfn
		curStream = resolved
		curSize = size
		curIdx = i

		ipcPath, err = allocateIPCPath()
		if err != nil {
			cleanupCurrent()
			return res, fmt.Errorf("allocate mpv ipc path: %w", err)
		}

		timeout := opts.HandshakeTimeout
		if strings.EqualFold(cand.Format, "torrent") && timeout < 25*time.Second {
			timeout = 25 * time.Second
		}

		args := BuildMpvArgs(resolved, ipcPath, PlayOptions{
			Title:       buildTitle(initialEp),
			ResumeAtSec: opts.InitialResumeSec,
			ExtraArgs:   opts.ExtraArgs,
			AudioLangs:  audioLangsFn(initialStreams),
			SubLangs:    opts.SubLangs,
			SubScale:    opts.SubScale,
			SubDelay:    opts.SubDelay,
			KeepOpen:    true,
			ScriptPath:  scriptPath,
		})
		proc, err = p.launcher(ctx, p.mpvPath, args)
		if err != nil {
			cleanupIPC(ipcPath)
			cleanupCurrent()
			lastErr = err
			continue
		}

		waitCh = make(chan error, 1)
		go func(pr ProcessHandle) { waitCh <- pr.Wait() }(proc)

		conn, dialErr := dialWithRetry(ctx, ipcPath, timeout)
		if dialErr != nil {
			_ = proc.Kill()
			<-waitCh
			cleanupIPC(ipcPath)
			cleanupCurrent()
			if errors.Is(dialErr, context.Canceled) || ctx.Err() != nil {
				return res, ctx.Err()
			}
			lastErr = dialErr
			continue
		}

		ctrl = &IPCController{conn: conn}
		msgCh = make(chan sessionReadMsg, 32)
		go readSessionIPC(conn, msgCh)

		if err := sendSessionObservers(ctrl); err != nil {
			ctrl.closeHandle()
			_ = conn.Close()
			_ = proc.Kill()
			<-waitCh
			cleanupIPC(ipcPath)
			cleanupCurrent()
			lastErr = err
			continue
		}

		if opts.OnIPCReady != nil {
			opts.OnIPCReady(ctrl)
		}

		var earlyErr error
		started, firstEvs, earlyErr = waitInitialSessionStart(ctx, timeout, msgCh)
		if earlyErr != nil {
			ctrl.closeHandle()
			_ = conn.Close()
			_ = proc.Kill()
			<-waitCh
			cleanupIPC(ipcPath)
			cleanupCurrent()
			if errors.Is(earlyErr, context.Canceled) || ctx.Err() != nil {
				return res, ctx.Err()
			}
			lastErr = earlyErr
			continue
		}
		break
	}

	if !started || ctrl == nil {
		if lastErr == nil {
			lastErr = errors.New("playback failed")
		}
		return res, fmt.Errorf("all %d stream source(s) failed: %w", len(initialStreams), lastErr)
	}

	defer func() {
		ctrl.closeHandle()
		cleanupIPC(ipcPath)
	}()

	// 2. Single-window multi-episode session state.
	curEp := initialEp
	curStreams := append([]domain.StreamSource(nil), initialStreams...)
	var (
		curPos           float64
		curDur           float64
		curAudioLang     string
		curSubLang       string
		epStarted        = true
		epCompletedSaved bool
		awaitingLoad     bool
		refetchedOnce    bool
		switching        bool
		pendingSwitchSeq int
		switchSeq        int
		isInitialEp      = true
		playbackNotified bool
		lastEmit         time.Time
		epCtx            context.Context
		epCancel         context.CancelFunc

		prefetchMu      sync.Mutex
		prefetchStarted bool
		prefetchEpKey   string
		prefetchStreams []domain.StreamSource
		prefetchUsed    bool
	)

	startEpSubContext := func() {
		if epCancel != nil {
			epCancel()
		}
		epCtx, epCancel = context.WithCancel(ctx)
	}
	defer func() {
		if epCancel != nil {
			epCancel()
		}
	}()

	if opts.OnPlaybackStart != nil {
		playbackNotified = true
		opts.OnPlaybackStart()
	}
	startEpSubContext()
	if opts.OnEpisodeStarted != nil {
		opts.OnEpisodeStarted(epCtx, ctrl, curEp, curStream, curSize, true)
	}
	isInitialEp = false

	emitProgress := func(force bool) {
		if opts.OnProgress == nil || curPos <= 0 {
			return
		}
		if force || time.Since(lastEmit) >= 5*time.Second {
			lastEmit = time.Now()
			opts.OnProgress(curEp, curPos, curDur)
		}
	}

	isCompleted := func(reason EndReason) bool {
		return reason == EndReasonEOF || (curDur > 0 && curPos/curDur >= threshold)
	}

	type switchOutcome struct {
		seq      int
		targetEp domain.Episode
		streams  []domain.StreamSource
		idx      int
		resolved domain.StreamSource
		fileSize int64
		cleanup  func()
		usedPref bool
		err      error
	}
	switchDoneCh := make(chan switchOutcome, 4)

	launchEpisodeCandidate := func(targetEp domain.Episode, streams []domain.StreamSource, startIdx int, usedPref bool, toastMsg string) {
		if switching {
			return
		}
		switching = true
		switchSeq++
		seq := switchSeq
		pendingSwitchSeq = seq
		if toastMsg != "" {
			_ = ctrl.ShowToast(toastMsg, 4)
		}
		go func() {
			var out switchOutcome
			out.seq = seq
			out.targetEp = targetEp
			out.usedPref = usedPref
			if len(streams) == 0 && opts.FetchEpisodeStreams != nil {
				_ = ctrl.ShowToast(tr("Fetching streams: ", "Mengambil stream: ")+targetEp.Title, 15)
				fetched, fErr := opts.FetchEpisodeStreams(ctx, targetEp, false)
				if fErr != nil {
					out.err = fErr
					switchDoneCh <- out
					return
				}
				streams = fetched
				startIdx = 0
			}
			if startIdx >= len(streams) {
				out.err = errors.New("no more fallback streams")
				switchDoneCh <- out
				return
			}
			out.streams = streams

			for idx := startIdx; idx < len(streams); idx++ {
				if ctx.Err() != nil {
					out.err = ctx.Err()
					switchDoneCh <- out
					return
				}
				cand := streams[idx]
				if opts.OnAttempt != nil {
					opts.OnAttempt(targetEp, idx, len(streams), cand)
				}
				if opts.ResolveSource == nil {
					out.idx = idx
					out.resolved = cand
					switchDoneCh <- out
					return
				}
				rSrc, rSize, rClean, rErr := opts.ResolveSource(ctx, targetEp, cand, idx, len(streams))
				if rErr == nil {
					out.idx = idx
					out.resolved = rSrc
					out.fileSize = rSize
					out.cleanup = rClean
					switchDoneCh <- out
					return
				}
				if errors.Is(rErr, context.Canceled) || ctx.Err() != nil {
					out.err = ctx.Err()
					switchDoneCh <- out
					return
				}
				out.err = rErr
			}
			switchDoneCh <- out
		}()
	}

	beginSwitch := func(delta int) {
		if switching || opts.FindAdjacentEpisode == nil {
			return
		}
		target := opts.FindAdjacentEpisode(curEp, delta)
		if target == nil {
			if delta > 0 {
				_ = ctrl.ShowToast(tr("Already at the last episode", "Sudah di episode terakhir"), 3)
			} else {
				_ = ctrl.ShowToast(tr("Already at the first episode", "Sudah di episode pertama"), 3)
			}
			return
		}

		// Save current episode progress before leaving it.
		if opts.OnEpisodeFinished != nil && curPos > 0 && !epCompletedSaved {
			opts.OnEpisodeFinished(curEp, curStream, curPos, curDur, isCompleted(EndReasonStop), EndReasonStop, curAudioLang, curSubLang)
		}

		var preStreams []domain.StreamSource
		usedPref := false
		prefetchMu.Lock()
		if prefetchEpKey == target.EpisodeKey && len(prefetchStreams) > 0 {
			preStreams = append([]domain.StreamSource(nil), prefetchStreams...)
			usedPref = true
		}
		prefetchMu.Unlock()

		label := tr("Next: ", "Berikutnya: ") + target.Title
		if delta < 0 {
			label = tr("Previous: ", "Sebelumnya: ") + target.Title
		}
		launchEpisodeCandidate(*target, preStreams, 0, usedPref, label)
	}

	handleFallbackInWindow := func() {
		if switching {
			return
		}
		if curIdx+1 < len(curStreams) {
			nextIdx := curIdx + 1
			msg := fmt.Sprintf(tr("Server failed, trying fallback (%d/%d)...", "Server gagal, mencoba fallback (%d/%d)..."), nextIdx+1, len(curStreams))
			launchEpisodeCandidate(curEp, curStreams, nextIdx, prefetchUsed, msg)
			return
		}
		if prefetchUsed && !refetchedOnce && opts.FetchEpisodeStreams != nil {
			refetchedOnce = true
			msg := tr("Stream expired, refreshing URLs...", "Stream kedaluwarsa, memperbarui URL...")
			launchEpisodeCandidate(curEp, nil, 0, false, msg)
			return
		}
		_ = ctrl.ShowToast(tr("All servers failed for this episode", "Semua server gagal untuk episode ini"), 4)
	}

	processEvent := func(ev ipcEvent) (done bool, endReason EndReason) {
		switch ev.Event {
		case "file-loaded", "playback-restart":
			if awaitingLoad || !epStarted {
				epStarted = true
				awaitingLoad = false
				if !playbackNotified && opts.OnPlaybackStart != nil {
					playbackNotified = true
					opts.OnPlaybackStart()
				}
				startEpSubContext()
				if opts.OnEpisodeStarted != nil {
					opts.OnEpisodeStarted(epCtx, ctrl, curEp, curStream, curSize, isInitialEp)
				}
				isInitialEp = false
			}
		case "property-change":
			switch ev.Name {
			case "time-pos":
				if f, ok := toFloat(ev.Data); ok {
					curPos = f
					emitProgress(false)
					if curDur > 0 && curPos/curDur >= 0.80 {
						prefetchMu.Lock()
						already := prefetchStarted
						if !already {
							prefetchStarted = true
						}
						prefetchMu.Unlock()
						if !already && opts.FindAdjacentEpisode != nil && opts.FetchEpisodeStreams != nil {
							if nextEp := opts.FindAdjacentEpisode(curEp, +1); nextEp != nil {
								go func(ep domain.Episode) {
									pCtx, pCancel := context.WithTimeout(ctx, 25*time.Second)
									defer pCancel()
									streams, fErr := opts.FetchEpisodeStreams(pCtx, ep, false)
									if fErr == nil && len(streams) > 0 {
										prefetchMu.Lock()
										prefetchEpKey = ep.EpisodeKey
										prefetchStreams = streams
										prefetchMu.Unlock()
									}
								}(*nextEp)
							}
						}
					}
				}
			case "duration":
				if f, ok := toFloat(ev.Data); ok && f > 0 {
					curDur = f
				}
			case "pause":
				if b, ok := ev.Data.(bool); ok && b {
					emitProgress(true)
				}
			case "eof-reached":
				if b, ok := ev.Data.(bool); ok && b && !awaitingLoad && !switching {
					if !epCompletedSaved {
						epCompletedSaved = true
						if curDur > 0 && curPos < curDur {
							curPos = curDur
						}
						if opts.OnEpisodeFinished != nil {
							opts.OnEpisodeFinished(curEp, curStream, curPos, curDur, true, EndReasonEOF, curAudioLang, curSubLang)
						}
					}
					if opts.FindAdjacentEpisode != nil {
						if nextEp := opts.FindAdjacentEpisode(curEp, +1); nextEp != nil {
							if !strings.EqualFold(strings.TrimSpace(opts.AutoNextMode), "off") {
								_ = ctrl.StartCountdown(opts.CountdownSec, nextEp.Title)
							}
						} else {
							_ = ctrl.ShowToast(tr("Last episode finished", "Episode terakhir selesai"), 3)
						}
					}
				}
			case "current-tracks/audio/lang":
				if s, ok := ev.Data.(string); ok {
					curAudioLang = strings.TrimSpace(s)
				}
			case "current-tracks/sub/lang":
				if s, ok := ev.Data.(string); ok {
					curSubLang = strings.TrimSpace(s)
				}
			}
		case "client-message":
			if len(ev.Args) >= 2 && ev.Args[0] == "mov-tui-ev" {
				switch ev.Args[1] {
				case "next":
					beginSwitch(+1)
				case "prev":
					beginSwitch(-1)
				}
			}
		case "end-file":
			rawReason := strings.ToLower(strings.TrimSpace(ev.Reason))
			reason := normalizeEndReason(ev.Reason)
			if awaitingLoad && (rawReason == "replace" || rawReason == "redirect" || rawReason == "stop" || rawReason == "eof") {
				return false, ""
			}
			if reason == EndReasonError {
				handleFallbackInWindow()
				return false, ""
			}
			return true, reason
		}
		return false, ""
	}

	for _, ev := range firstEvs {
		if done, reason := processEvent(ev); done {
			res.FinalEpisode = curEp
			res.UsedStream = curStream
			res.PositionSec = curPos
			res.DurationSec = curDur
			res.EndReason = reason
			res.Completed = epCompletedSaved || isCompleted(reason)
			<-waitCh
			return res, nil
		}
	}

	var finalReason EndReason
	for {
		select {
		case <-ctx.Done():
			emitProgress(true)
			_ = ctrl.Quit()
			_ = proc.Kill()
			<-waitCh
			return res, ctx.Err()

		case out := <-switchDoneCh:
			if out.seq != pendingSwitchSeq {
				if out.cleanup != nil {
					out.cleanup()
				}
				continue
			}
			switching = false
			if out.err != nil {
				if out.cleanup != nil {
					out.cleanup()
				}
				_ = ctrl.ShowToast(tr("Failed: ", "Gagal: ")+out.err.Error(), 4)
				continue
			}
			_ = ctrl.ResetEpisodeOSD()
			cleanupCurrent()
			prevEpKey := curEp.EpisodeKey
			curEp = out.targetEp
			curStreams = out.streams
			curIdx = out.idx
			curStream = out.resolved
			curSize = out.fileSize
			curCleanup = out.cleanup
			prefetchUsed = out.usedPref
			if prevEpKey != out.targetEp.EpisodeKey {
				refetchedOnce = false
			}
			curPos = 0
			curDur = 0
			epStarted = false
			epCompletedSaved = false
			awaitingLoad = true

			prefetchMu.Lock()
			prefetchStarted = false
			prefetchEpKey = ""
			prefetchStreams = nil
			prefetchMu.Unlock()

			if err := ctrl.LoadFile(curStream, LoadFileOptions{
				Title:      buildTitle(curEp),
				Headers:    curStream.Headers,
				AudioLangs: audioLangsFn(curStreams),
				SubLangs:   opts.SubLangs,
				SubDelay:   opts.SubDelay,
			}); err != nil {
				_ = ctrl.ShowToast(tr("Load error: ", "Gagal memuat: ")+err.Error(), 4)
				awaitingLoad = false
			}

		case msg := <-msgCh:
			if msg.err != nil {
				emitProgress(true)
				if finalReason == "" {
					finalReason = EndReasonQuit
				}
				goto finished
			}
			if done, reason := processEvent(msg.ev); done {
				finalReason = reason
				goto finished
			}
		}
	}

finished:
	if !epCompletedSaved && opts.OnEpisodeFinished != nil {
		opts.OnEpisodeFinished(curEp, curStream, curPos, curDur, isCompleted(finalReason), finalReason, curAudioLang, curSubLang)
	}
	res.FinalEpisode = curEp
	res.UsedStream = curStream
	res.PositionSec = curPos
	res.DurationSec = curDur
	res.EndReason = finalReason
	res.Completed = epCompletedSaved || isCompleted(finalReason)

	select {
	case <-waitCh:
	case <-time.After(2 * time.Second):
		_ = proc.Kill()
		<-waitCh
	}
	return res, nil
}

type sessionReadMsg struct {
	ev  ipcEvent
	err error
}

func readSessionIPC(conn ioReadCloser, ch chan<- sessionReadMsg) {
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		var ev ipcEvent
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			continue
		}
		ch <- sessionReadMsg{ev: ev}
	}
	if err := scanner.Err(); err != nil {
		ch <- sessionReadMsg{err: err}
	} else {
		ch <- sessionReadMsg{err: errors.New("eof")}
	}
}

type ioReadCloser interface {
	Read(p []byte) (int, error)
}

func sendSessionObservers(ctrl *IPCController) error {
	cmds := [][]any{
		{"observe_property", 1, "time-pos"},
		{"observe_property", 2, "duration"},
		{"observe_property", 3, "pause"},
		{"observe_property", 4, "eof-reached"},
		{"observe_property", 5, "current-tracks/audio/lang"},
		{"observe_property", 6, "current-tracks/sub/lang"},
	}
	for _, c := range cmds {
		if err := ctrl.SendCommand(c...); err != nil {
			return fmt.Errorf("write mpv ipc observe: %w", err)
		}
	}
	return nil
}

func waitInitialSessionStart(ctx context.Context, timeout time.Duration, msgCh <-chan sessionReadMsg) (bool, []ipcEvent, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var buffered []ipcEvent
	for {
		select {
		case <-ctx.Done():
			return false, buffered, ctx.Err()
		case <-timer.C:
			return false, buffered, fmt.Errorf("mpv playback handshake timed out after %s", timeout)
		case m := <-msgCh:
			if m.err != nil {
				return false, buffered, errStreamFailed
			}
			buffered = append(buffered, m.ev)
			switch m.ev.Event {
			case "playback-restart":
				return true, buffered, nil
			case "property-change":
				if m.ev.Name == "time-pos" {
					if f, ok := toFloat(m.ev.Data); ok && f > 0 {
						return true, buffered, nil
					}
				}
			case "end-file":
				if normalizeEndReason(m.ev.Reason) == EndReasonError {
					return false, buffered, fmt.Errorf("%w: mpv reported end-file reason=error", errStreamFailed)
				}
				return false, buffered, m.err
			}
		}
	}
}
