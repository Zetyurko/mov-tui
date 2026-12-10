package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/diag"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/plugin"
	"github.com/Zetyurko/mov-tui/internal/skip"
	"github.com/Zetyurko/mov-tui/internal/storage"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

type homeLoadedMsg struct {
	providerID string
	page       string
	append     bool
	seq        uint64
	res        domain.PageResult[domain.MediaSummary]
	err        error
}

type globalSearchMsg struct {
	query  string
	seq    uint64
	groups []domain.SearchGroup
}

type detailsLoadedMsg struct {
	providerID string
	mediaID    string
	seq        uint64
	openOnLoad bool
	details    domain.MediaDetails
	episodes   []domain.Episode
	epNextPage string
	progress   map[string]domain.ProgressEntry
	inWatch    bool
	err        error
}

type episodesLoadedMsg struct {
	providerID string
	mediaID    string
	res        domain.PageResult[domain.Episode]
	err        error
}

type streamsLoadedMsg struct {
	seq        uint64
	providerID string
	details    domain.MediaDetails
	episode    domain.Episode
	streams    []domain.StreamSource
	warnings   []string
	err        error
}

type playFinishedMsg struct {
	seq        uint64
	providerID string
	details    domain.MediaDetails
	episodes   []domain.Episode
	episode    domain.Episode
	result     player.PlayResult
	incognito  bool
	err        error
}

type episodeSwitchedMsg struct {
	seq        uint64
	providerID string
	mediaID    string
	episode    domain.Episode
	hardsub    bool
}

type quitConfirmExpireMsg struct {
	seq uint64
}

type progressRefreshedMsg struct {
	providerID string
	mediaID    string
	progress   map[string]domain.ProgressEntry
	inWatch    bool
}

type watchlistToggledMsg struct {
	providerID string
	mediaID    string
	inWatch    bool
	err        error
}

type pluginToggledMsg struct {
	pluginID string
	enabled  bool
	err      error
}

type statusClearMsg struct {
	seq uint64
}

type libraryDeletedMsg struct {
	subTab     librarySubTab
	providerID string
	mediaID    string
	label      string
	err        error
}

type previewDebounceMsg struct {
	seq        uint64
	providerID string
	mediaID    string
}

type streamAttemptMsg struct {
	idx   int
	total int
	src   domain.StreamSource
}

type libraryLoadedMsg struct {
	continueWatching []domain.ProgressEntry
	history          []domain.HistoryEntry
	watchlist        []domain.WatchlistEntry
	err              error
}

type reposSyncedMsg struct {
	repos    []domain.RepoRecord
	plugins  []domain.PluginState
	warnings []string
	summary  string
	err      error
}

type repoAddedMsg struct {
	kind          string // "repo" | "stremio"
	manifest      domain.RepoManifest
	stremioPlugin domain.PluginState
	err           error
}

type repoDeletedMsg struct {
	kind  string // "repo" | "plugin"
	label string
	err   error
}

type ipcReadyMsg struct {
	ipc *player.IPCController
}

type playStageMsg struct {
	seq           uint64
	step          int
	total         int
	label         string
	detail        string
	fileName      string
	isTorrent     bool
	server        string
	quality       string
	attempt       int
	totalAttempts int
}

type playStartedMsg struct {
	seq uint64
}

type streamProgressMsg struct {
	seq          uint64
	providerID   string
	providerName string
	completed    int
	total        int
	streams      []domain.StreamSource
	err          error
	done         bool
}

type subtitlesLoadedMsg struct {
	cacheKey string
	tracks   []domain.SubtitleTrack
	warnings []string
}

type subtitleInjectedMsg struct {
	track     domain.SubtitleTrack
	localPath string
	live      bool
	err       error
}

type pluginInstalledMsg struct {
	state domain.PluginState
	err   error
}

type mpvProbeMsg struct {
	seq   uint64
	probe player.ProbeResult
}

type diagReportMsg struct {
	report diag.Report
}

type cacheClearedMsg struct {
	bytes int64
	err   error
}

type historyClearedMsg struct {
	err error
}

type libraryClearedMsg struct {
	err error
}

type libraryExportedMsg struct {
	path  string
	count int
	err   error
}

type libraryImportedMsg struct {
	path  string
	stats storage.ImportStats
	err   error
}

type configEditedMsg struct {
	cfg config.Config
	err error
}

func (m *Model) beginLoadContext() (context.Context, uint64) {
	if m.loadCancel != nil {
		m.loadCancel()
		m.loadCancel = nil
	}
	m.loadSeq++
	ctx, cancel := context.WithCancel(context.Background())
	m.loadCancel = cancel
	return ctx, m.loadSeq
}

func (m *Model) beginPlayContext() (context.Context, uint64) {
	if m.playCancel != nil {
		m.playCancel()
		m.playCancel = nil
	}
	m.playSeq++
	ctx, cancel := context.WithCancel(context.Background())
	m.playCancel = cancel
	return ctx, m.playSeq
}

func (m *Model) cancelPreviewLoad() {
	if m.previewCancel != nil {
		m.previewCancel()
		m.previewCancel = nil
	}
}

func (m *Model) cmdExpireQuitConfirm(seq uint64, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return quitConfirmExpireMsg{seq: seq}
	})
}

func (m *Model) cmdLoadHome(providerID, page string, appendPage bool, seq uint64) tea.Cmd {
	plugins := m.deps.Plugins
	baseCtx, _ := m.beginLoadContext()
	return func() tea.Msg {
		if plugins == nil {
			return homeLoadedMsg{providerID: providerID, page: page, append: appendPage, seq: seq, err: context.Canceled}
		}
		p, ok := plugins.Get(providerID)
		if !ok {
			return homeLoadedMsg{providerID: providerID, page: page, append: appendPage, seq: seq, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(baseCtx, 20*time.Second)
		defer cancel()
		res, err := p.GetHome(ctx, page)
		return homeLoadedMsg{providerID: providerID, page: page, append: appendPage, seq: seq, res: res, err: err}
	}
}

func (m *Model) cmdGlobalSearch(query string, seq uint64) tea.Cmd {
	plugins := m.deps.Plugins
	baseCtx, _ := m.beginLoadContext()
	return func() tea.Msg {
		if plugins == nil {
			return globalSearchMsg{query: query, seq: seq}
		}
		ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()
		groups := plugins.GlobalSearch(ctx, query, "1")
		return globalSearchMsg{query: query, seq: seq, groups: groups}
	}
}

func (m *Model) cmdPreviewDebounce(seq uint64, providerID, mediaID string) tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg {
		return previewDebounceMsg{
			seq:        seq,
			providerID: providerID,
			mediaID:    mediaID,
		}
	})
}

func (m *Model) cmdLoadDetails(providerID, mediaID string, seq uint64, openOnLoad bool) tea.Cmd {
	plugins := m.deps.Plugins
	store := m.deps.Store
	m.cancelPreviewLoad()
	var baseCtx context.Context
	if openOnLoad {
		baseCtx, _ = m.beginLoadContext()
	} else {
		baseCtx, m.previewCancel = context.WithCancel(context.Background())
	}
	return func() tea.Msg {
		if plugins == nil {
			return detailsLoadedMsg{providerID: providerID, mediaID: mediaID, seq: seq, openOnLoad: openOnLoad, err: context.Canceled}
		}
		p, ok := plugins.Get(providerID)
		if !ok {
			return detailsLoadedMsg{providerID: providerID, mediaID: mediaID, seq: seq, openOnLoad: openOnLoad, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()
		det, err := p.GetDetails(ctx, mediaID)
		if err != nil {
			return detailsLoadedMsg{providerID: providerID, mediaID: mediaID, seq: seq, openOnLoad: openOnLoad, err: err}
		}
		eps, err := p.GetEpisodes(ctx, mediaID, "1")
		if err != nil {
			return detailsLoadedMsg{providerID: providerID, mediaID: mediaID, seq: seq, openOnLoad: openOnLoad, err: err}
		}
		var prog map[string]domain.ProgressEntry
		var inWatch bool
		if store != nil {
			prog, _ = store.ListProgressForMedia(ctx, providerID, det.ID)
			inWatch, _ = store.IsInWatchlist(ctx, providerID, det.ID)
		}
		return detailsLoadedMsg{
			providerID: providerID,
			mediaID:    mediaID,
			seq:        seq,
			openOnLoad: openOnLoad,
			details:    det,
			episodes:   eps.Items,
			epNextPage: eps.NextPage,
			progress:   prog,
			inWatch:    inWatch,
		}
	}
}

func (m *Model) cmdLoadMoreEpisodes(providerID, mediaID, page string) tea.Cmd {
	plugins := m.deps.Plugins
	return func() tea.Msg {
		if plugins == nil {
			return episodesLoadedMsg{providerID: providerID, mediaID: mediaID, err: context.Canceled}
		}
		p, ok := plugins.Get(providerID)
		if !ok {
			return episodesLoadedMsg{providerID: providerID, mediaID: mediaID, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := p.GetEpisodes(ctx, mediaID, page)
		return episodesLoadedMsg{providerID: providerID, mediaID: mediaID, res: res, err: err}
	}
}

func (m *Model) cmdLoadStreams(providerID string, det domain.MediaDetails, ep domain.Episode) tea.Cmd {
	plugins := m.deps.Plugins
	baseCtx, seq := m.beginLoadContext()
	return func() tea.Msg {
		if plugins == nil {
			return streamsLoadedMsg{seq: seq, providerID: providerID, details: det, episode: ep, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()
		streams, warnings, err := plugins.ResolveStreamsForMedia(ctx, providerID, det, ep)
		return streamsLoadedMsg{seq: seq, providerID: providerID, details: det, episode: ep, streams: streams, warnings: warnings, err: err}
	}
}

func (m *Model) cmdLoadStreamsProgressive(providerID string, det domain.MediaDetails, ep domain.Episode) tea.Cmd {
	plugins := m.deps.Plugins
	send := m.deps.Send
	baseCtx, seq := m.beginLoadContext()
	return func() tea.Msg {
		if plugins == nil {
			return streamProgressMsg{seq: seq, done: true, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(baseCtx, 35*time.Second)
		defer cancel()

		var lastDone, lastTotal int
		all, _, err := plugins.ResolveStreamsProgressive(ctx, providerID, det, ep, func(ev plugin.StreamProgressEvent) {
			lastDone = ev.Completed
			lastTotal = ev.Total
			if send != nil && !ev.Done {
				send(streamProgressMsg{
					seq:          seq,
					providerID:   ev.ProviderID,
					providerName: ev.ProviderName,
					completed:    ev.Completed,
					total:        ev.Total,
					streams:      ev.Streams,
					err:          ev.Err,
					done:         false,
				})
			}
		})
		if send != nil {
			return streamProgressMsg{
				seq:       seq,
				completed: lastDone,
				total:     lastTotal,
				err:       err,
				done:      true,
			}
		}
		return streamProgressMsg{
			seq:       seq,
			completed: lastDone,
			total:     lastTotal,
			streams:   all,
			err:       err,
			done:      true,
		}
	}
}

func (m *Model) cmdPlayStreams(providerID string, det domain.MediaDetails, episodes []domain.Episode, ep domain.Episode, streams []domain.StreamSource, resumeAt float64) tea.Cmd {
	pl := m.deps.Player
	store := m.deps.Store
	subMgr := m.deps.Subtitles
	subCfg := m.deps.Config.Subtitles
	torEng := m.deps.Torrent
	torCfg := m.deps.Config.Torrent
	cacheDir := m.deps.Paths.CacheDir
	pluginsMgr := m.deps.Plugins
	playerCfg := m.deps.Config.Player
	privacyCfg := m.deps.Config.Privacy
	handshakeSec := playerCfg.HandshakeTimeoutSec
	thresholdPct := playerCfg.WatchedThresholdPct
	if thresholdPct <= 0 || thresholdPct > 100 {
		thresholdPct = 90
	}
	extraArgs := player.SplitArgs(playerCfg.ExtraArgs)
	incognito := privacyCfg.Incognito
	send := m.deps.Send
	epSnap := append([]domain.Episode(nil), episodes...)
	pinnedKey := m.subSelectedKey
	cacheKey := subtitleCacheKey(providerID, det.ID, ep.EpisodeKey)
	var preloadedSubs []domain.SubtitleTrack
	if m.subCacheKey == cacheKey && len(m.subTracks) > 0 {
		preloadedSubs = append([]domain.SubtitleTrack(nil), m.subTracks...)
	}
	ctx, playSeq := m.beginPlayContext()
	uiLang := m.deps.Config.UI.Language
	trMsg := func(en, id string) string {
		if strings.EqualFold(strings.TrimSpace(uiLang), "en") {
			return en
		}
		return id
	}

	return func() tea.Msg {
		if pl == nil {
			return playFinishedMsg{seq: playSeq, providerID: providerID, details: det, episodes: epSnap, episode: ep, err: context.Canceled}
		}

		if send != nil {
			send(playStageMsg{
				seq:   playSeq,
				step:  1,
				total: 3,
				label: trMsg("Preparing subtitles...", "Menyiapkan subtitle..."),
			})
		}

		// Prepare pinned subtitle + bundled subtitles upfront ONLY for the primary stream candidate;
		// fallback streams are prepared lazily in ResolveSource if needed.
		preparedStreams := append([]domain.StreamSource(nil), streams...)
		var pinnedTrack *domain.SubtitleTrack
		for _, tr := range preloadedSubs {
			if subtitleTrackKey(tr) == pinnedKey {
				copyTr := tr
				pinnedTrack = &copyTr
				break
			}
		}
		if len(preparedStreams) > 0 {
			preparedStreams[0].Subtitles = prepareStreamSubtitles(ctx, subMgr, subCfg, preparedStreams[0], pinnedTrack, pinnedKey)
		}

		title := det.Title
		if ep.Title != "" && ep.EpisodeKey != "main" {
			title = det.Title + " - " + ep.Title
		}
		snap := domain.ItemSnapshot{
			ProviderID: providerID,
			MediaID:    det.ID,
			Title:      det.Title,
			PosterURL:  det.PosterURL,
			Year:       det.Year,
			MediaType:  det.MediaType,
			Synopsis:   det.Synopsis,
		}

		var pollMu sync.Mutex
		var stopPollFn func()
		stopTorrentPoll := func() {
			pollMu.Lock()
			fn := stopPollFn
			stopPollFn = nil
			pollMu.Unlock()
			if fn != nil {
				fn()
			}
		}
		defer stopTorrentPoll()

		var resolvedMu sync.Mutex
		var resolvedStream domain.StreamSource
		var resolvedFileSize int64
		var currentAttemptIdx int
		if len(preparedStreams) > 0 {
			resolvedStream = preparedStreams[0]
		}

		var streamBaseSubs []domain.SubtitleTrack
		if len(preparedStreams) > 0 {
			streamBaseSubs = preparedStreams[0].Subtitles
		}

		resolveSourceFn := func(rCtx context.Context, curEp domain.Episode, src domain.StreamSource, attIdx int) (domain.StreamSource, int64, func(), error) {
			if attIdx > 0 {
				if curEp.EpisodeKey == ep.EpisodeKey {
					if len(src.Subtitles) > 0 || pinnedTrack != nil {
						src.Subtitles = prepareStreamSubtitles(rCtx, subMgr, subCfg, src, pinnedTrack, pinnedKey)
					}
				} else if len(src.Subtitles) > 0 {
					src.Subtitles = prepareStreamSubtitles(rCtx, subMgr, subCfg, src, nil, "")
				}
			}
			if !torrent.IsTorrentSource(src) {
				if send != nil {
					send(playStageMsg{
						seq:   playSeq,
						step:  3,
						total: 3,
						label: trMsg("Launching mpv & buffering video...", "Membuka mpv & menunggu buffer video..."),
					})
				}
				return src, 0, nil, nil
			}
			if src.EpisodeNum <= 0 && curEp.EpisodeNum > 0 {
				src.EpisodeNum = curEp.EpisodeNum
				if src.SeasonNum <= 0 && curEp.SeasonNum > 0 {
					src.SeasonNum = curEp.SeasonNum
				}
			}
			eng := torEng
			ownEngine := false
			if eng == nil {
				torRoot := ""
				if strings.TrimSpace(cacheDir) != "" {
					torRoot = filepath.Join(cacheDir, "torrent")
				}
				eng = torrent.NewEngine(torrent.Config{
					CacheDir:             torRoot,
					MaxCacheBytes:        int64(torCfg.MaxCacheMB) * 1024 * 1024,
					MaxUploadBytesPerSec: int64(torCfg.MaxUploadKB) * 1024,
					MetadataTimeout:      time.Duration(torCfg.MetadataTimeoutSec) * time.Second,
				})
				ownEngine = true
			}
			sess, err := eng.StartWithProgress(rCtx, src, func(pr torrent.Progress) {
				if send == nil {
					return
				}
				var detail string
				lbl := trMsg("Connecting to trackers & DHT...", "Menghubungi tracker & DHT...")
				if pr.Stage == "metadata" {
					lbl = trMsg("Fetching torrent metadata & peers...", "Mengambil metadata torrent & peer...")
					detail = fmt.Sprintf(trMsg("Peers: %d active (%d connected, %d known)", "Peers: %d aktif (%d terkoneksi, %d dikenal)"), pr.ActivePeers, pr.ConnectedPeers, pr.TotalPeers)
				} else if pr.Stage == "ready" {
					lbl = trMsg("Torrent ready, launching mpv...", "Torrent siap, membuka mpv...")
					detail = fmt.Sprintf(trMsg("Peers: %d active (%d connected) | Buffer: %s / %s", "Peers: %d aktif (%d terkoneksi) | Buffer: %s / %s"), pr.ActivePeers, pr.ConnectedPeers, formatBytes(pr.BytesCompleted), formatBytes(pr.FileSize))
				}
				send(playStageMsg{
					seq:      playSeq,
					step:     2,
					total:    3,
					label:    lbl,
					detail:   detail,
					fileName: pr.FileName,
				})
			})
			if err != nil {
				if ownEngine {
					_ = eng.Close()
				}
				return src, 0, nil, err
			}
			out := src
			out.URL = sess.URL()
			out.Headers = nil
			if out.FileName == "" {
				out.FileName = sess.FileName()
			}
			stInit := sess.Stats()
			if send != nil {
				st := sess.Stats()
				send(playStageMsg{
					seq:      playSeq,
					step:     3,
					total:    3,
					label:    trMsg("Buffering video & launching mpv...", "Buffering awal & membuka mpv..."),
					detail:   fmt.Sprintf(trMsg("Peers: %d active (%d connected) | Buffer: %s / %s", "Peers: %d aktif (%d terkoneksi) | Buffer: %s / %s"), st.ActivePeers, st.ConnectedPeers, formatBytes(st.BytesCompleted), formatBytes(st.FileSize)),
					fileName: out.FileName,
				})
				pollCtx, cancelPoll := context.WithCancel(ctx)
				pollMu.Lock()
				stopPollFn = cancelPoll
				pollMu.Unlock()
				go func() {
					tk := time.NewTicker(400 * time.Millisecond)
					defer tk.Stop()
					for {
						select {
						case <-pollCtx.Done():
							return
						case <-tk.C:
							st := sess.Stats()
							send(playStageMsg{
								seq:      playSeq,
								step:     3,
								total:    3,
								label:    trMsg("Buffering video & waiting for mpv...", "Buffering awal & menunggu mpv..."),
								detail:   fmt.Sprintf(trMsg("Peers: %d active (%d connected) | Buffer: %s / %s", "Peers: %d aktif (%d terkoneksi) | Buffer: %s / %s"), st.ActivePeers, st.ConnectedPeers, formatBytes(st.BytesCompleted), formatBytes(st.FileSize)),
								fileName: out.FileName,
							})
						}
					}
				}()
			}
			cleanup := func() {
				stopTorrentPoll()
				_ = sess.Close()
				if ownEngine {
					_ = eng.Close()
				}
			}
			return out, stInit.FileSize, cleanup, nil
		}

		saveEpisodeProgress := func(curEp domain.Episode, pos, dur float64, completed bool) {
			if store == nil || incognito {
				return
			}
			saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = store.UpsertProgressWithThreshold(saveCtx, domain.ProgressEntry{
				ProviderID:   providerID,
				MediaID:      det.ID,
				EpisodeID:    curEp.EpisodeKey,
				EpisodeTitle: curEp.Title,
				SeasonNum:    curEp.SeasonNum,
				EpisodeNum:   curEp.EpisodeNum,
				PositionSec:  pos,
				DurationSec:  dur,
				Completed:    completed,
				Item:         snap,
			}, thresholdPct)
		}

		saveEpisodeHistory := func(curEp domain.Episode, pos, dur float64, completed bool) {
			if store == nil || incognito {
				return
			}
			saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = store.UpsertProgressWithThreshold(saveCtx, domain.ProgressEntry{
				ProviderID:   providerID,
				MediaID:      det.ID,
				EpisodeID:    curEp.EpisodeKey,
				EpisodeTitle: curEp.Title,
				SeasonNum:    curEp.SeasonNum,
				EpisodeNum:   curEp.EpisodeNum,
				PositionSec:  pos,
				DurationSec:  dur,
				Completed:    completed,
				Item:         snap,
			}, thresholdPct)
			_ = store.AppendHistory(saveCtx, domain.HistoryEntry{
				ProviderID:   providerID,
				MediaID:      det.ID,
				EpisodeID:    curEp.EpisodeKey,
				EpisodeTitle: curEp.Title,
				SeasonNum:    curEp.SeasonNum,
				EpisodeNum:   curEp.EpisodeNum,
				PositionSec:  pos,
				DurationSec:  dur,
				WatchedAt:    time.Now().UTC(),
				Item:         snap,
			})
			if privacyCfg.HistoryMaxRows > 0 || privacyCfg.HistoryMaxDays > 0 {
				_, _ = store.PruneHistory(saveCtx, privacyCfg.HistoryMaxRows, privacyCfg.HistoryMaxDays)
			}
		}

		if isEpisodicMedia(det, epSnap) && playerCfg.SeamlessNext {
			var skipClient *skip.Client
			if !strings.EqualFold(strings.TrimSpace(playerCfg.SkipIntro), "off") {
				skipClient = skip.NewClient(4 * time.Second)
			}
			sessRes, sessErr := pl.PlaySession(ctx, ep, preparedStreams, player.SessionOptions{
				InitialResumeSec: resumeAt,
				HandshakeTimeout: time.Duration(handshakeSec) * time.Second,
				WatchedThreshold: float64(thresholdPct) / 100.0,
				ExtraArgs:        extraArgs,
				SubLangs:         subCfg.Languages,
				SubScale:         subCfg.FontScale,
				SubDelay:         subCfg.DelaySec,
				UILanguage:       uiLang,
				SkipMode:         playerCfg.SkipIntro,
				AutoNextMode:     playerCfg.AutoNextEpisode,
				CountdownSec:     playerCfg.AutoNextCountdownSec,
				BuildTitle: func(curEp domain.Episode) string {
					if curEp.Title != "" && curEp.EpisodeKey != "main" {
						return det.Title + " - " + curEp.Title
					}
					return det.Title
				},
				AudioLangs: func(s []domain.StreamSource) []string {
					return preferredAudioLangs(det.OriginalLang, s)
				},
				FindAdjacentEpisode: func(curEp domain.Episode, delta int) *domain.Episode {
					if delta < 0 {
						return findPrevEpisode(epSnap, curEp)
					}
					return findNextEpisode(epSnap, curEp)
				},
				FetchEpisodeStreams: func(fCtx context.Context, targetEp domain.Episode, _ bool) ([]domain.StreamSource, error) {
					if pluginsMgr == nil {
						return nil, errors.New("no plugin manager available")
					}
					var pref domain.PlaybackPreference
					hasPref := false
					if store != nil && !incognito {
						pCtx, pCancel := context.WithTimeout(fCtx, 2*time.Second)
						p, ok, pErr := store.GetPlaybackPreference(pCtx, providerID, det.ID)
						pCancel()
						if pErr == nil && ok {
							pref = p
							hasPref = true
						}
					}

					fetchCtx, fetchCancel := context.WithTimeout(fCtx, 30*time.Second)
					defer fetchCancel()

					wantSig := strings.ToLower(strings.TrimSpace(pref.ServerSig))
					wantPrefix := ""
					if strings.HasPrefix(wantSig, "[") {
						if idx := strings.Index(wantSig, "]"); idx > 1 {
							wantPrefix = strings.TrimSpace(wantSig[1:idx])
						}
					}

					var earlyOnce sync.Once
					var earlyMu sync.Mutex
					var earlyTimer *time.Timer
					defer func() {
						earlyMu.Lock()
						if earlyTimer != nil {
							earlyTimer.Stop()
						}
						earlyMu.Unlock()
					}()

					raw, _, fErr := pluginsMgr.ResolveStreamsProgressive(fetchCtx, providerID, det, targetEp, func(ev plugin.StreamProgressEvent) {
						if !hasPref || wantSig == "" || len(ev.Streams) == 0 {
							return
						}
						for _, s := range ev.Streams {
							sig := NormalizeServerSignature(s)
							matched := sig == wantSig
							if !matched && wantPrefix != "" && strings.HasPrefix(sig, "[") {
								if idx := strings.Index(sig, "]"); idx > 1 {
									matched = strings.TrimSpace(sig[1:idx]) == wantPrefix
								}
							}
							if matched {
								earlyOnce.Do(func() {
									earlyMu.Lock()
									earlyTimer = time.AfterFunc(2500*time.Millisecond, fetchCancel)
									earlyMu.Unlock()
								})
								break
							}
						}
					})
					if len(raw) == 0 {
						if fErr != nil {
							return nil, fErr
						}
						return nil, errors.New("no playable streams available")
					}
					if hasPref {
						raw = RankStreamsByPreference(raw, pref)
					}
					return raw, nil
				},
				OnAttempt: func(curEp domain.Episode, idx, total int, src domain.StreamSource) {
					stopTorrentPoll()
					if send != nil {
						send(streamAttemptMsg{idx: idx + 1, total: total, src: src})
						qLbl := strings.TrimSpace(src.QualityLabel)
						if qLbl == "" && src.Quality > 0 {
							qLbl = fmt.Sprintf("%dp", src.Quality)
						}
						isTor := torrent.IsTorrentSource(src)
						lbl := trMsg("Connecting to stream server...", "Menghubungkan ke server stream...")
						if isTor {
							lbl = trMsg("Fetching torrent metadata & finding peers...", "Mengambil metadata torrent & mencari peer...")
						}
						send(playStageMsg{
							seq:           playSeq,
							step:          2,
							total:         3,
							label:         lbl,
							isTorrent:     isTor,
							server:        src.Server,
							quality:       qLbl,
							attempt:       idx + 1,
							totalAttempts: total,
						})
					}
				},
				ResolveSource: func(rCtx context.Context, curEp domain.Episode, src domain.StreamSource, attIdx, _ int) (domain.StreamSource, int64, func(), error) {
					return resolveSourceFn(rCtx, curEp, src, attIdx)
				},
				OnPlaybackStart: func() {
					stopTorrentPoll()
					if send != nil {
						send(playStartedMsg{seq: playSeq})
					}
				},
				OnIPCReady: func(ipc *player.IPCController) {
					if send != nil {
						send(ipcReadyMsg{ipc: ipc})
					}
				},
				OnEpisodeStarted: func(epCtx context.Context, ipc *player.IPCController, curEp domain.Episode, rSrc domain.StreamSource, rSize int64, isInitial bool) {
					if !isInitial && send != nil {
						send(episodeSwitchedMsg{seq: playSeq, providerID: providerID, mediaID: det.ID, episode: curEp, hardsub: rSrc.Hardsub})
					}
					if rSrc.Hardsub {
						return
					}
					var baseSubs []domain.SubtitleTrack
					if isInitial {
						baseSubs = rSrc.Subtitles
					} else if len(rSrc.Subtitles) > 0 {
						baseSubs = prepareStreamSubtitles(epCtx, subMgr, subCfg, rSrc, nil, "")
						for i, st := range baseSubs {
							lp := strings.TrimSpace(st.LocalPath)
							if lp == "" {
								lp = strings.TrimSpace(st.URL)
							}
							if lp == "" {
								continue
							}
							flag := "auto"
							if i == 0 && !subCfg.AutoFetch {
								flag = "select"
							}
							lbl := sanitizeLine(st.Label)
							if st.Source != "" {
								lbl += " (" + sanitizeLine(st.Source) + ")"
							}
							_ = ipc.AddSubtitle(lp, flag, lbl, st.Lang)
						}
					}

					var epPreloaded []domain.SubtitleTrack
					epPinnedKey := ""
					var epPinnedTrack *domain.SubtitleTrack
					epResume := 0.0
					if isInitial {
						epPreloaded = preloadedSubs
						epPinnedKey = pinnedKey
						epPinnedTrack = pinnedTrack
						epResume = resumeAt
					}
					if subCfg.AutoFetch && subMgr != nil {
						go runEpisodeSubtitlePipeline(epCtx, ipc, send, subMgr, pluginsMgr, subCfg, det, curEp, rSrc, rSize, baseSubs, epPreloaded, epPinnedTrack, epPinnedKey, subtitleCacheKey(providerID, det.ID, curEp.EpisodeKey), epResume)
					}
					if skipClient != nil {
						go func() {
							segs := skipClient.Fetch(epCtx, skip.Query{
								Title:      det.Title,
								MediaType:  det.MediaType,
								IMDbID:     inferIMDbID(det),
								MALID:      det.MALID,
								SeasonNum:  curEp.SeasonNum,
								EpisodeNum: curEp.EpisodeNum,
							})
							if len(segs) > 0 && epCtx.Err() == nil {
								_ = ipc.SetSkipSegments(skip.FormatSegmentsForScript(segs))
							}
						}()
					}
				},
				OnProgress: func(curEp domain.Episode, pos, dur float64) {
					completed := dur > 0 && pos/dur >= float64(thresholdPct)/100.0
					saveEpisodeProgress(curEp, pos, dur, completed)
				},
				OnEpisodeFinished: func(curEp domain.Episode, usedSrc domain.StreamSource, pos, dur float64, completed bool, _ player.EndReason, audioLang, subLang string) {
					saveEpisodeHistory(curEp, pos, dur, completed)
					if store != nil && !incognito && usedSrc.URL != "" {
						saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
						defer cancel()
						_ = store.UpsertPlaybackPreference(saveCtx, BuildPlaybackPreference(providerID, det.ID, usedSrc, audioLang, subLang, ""))
					}
				},
			})
			if errors.Is(sessErr, context.Canceled) {
				sessErr = context.Canceled
			}
			return playFinishedMsg{
				seq:        playSeq,
				providerID: providerID,
				details:    det,
				episodes:   epSnap,
				episode:    sessRes.FinalEpisode,
				result:     sessRes.ToPlayResult(),
				incognito:  incognito,
				err:        sessErr,
			}
		}

		res, err := pl.PlayWithFallback(ctx, preparedStreams, player.PlayOptions{
			Title:            title,
			ResumeAtSec:      resumeAt,
			HandshakeTimeout: time.Duration(handshakeSec) * time.Second,
			WatchedThreshold: float64(thresholdPct) / 100.0,
			ExtraArgs:        extraArgs,
			AudioLangs:       preferredAudioLangs(det.OriginalLang, preparedStreams),
			SubLangs:         subCfg.Languages,
			SubScale:         subCfg.FontScale,
			SubDelay:         subCfg.DelaySec,
			OnAttempt: func(idx, total int, src domain.StreamSource) {
				stopTorrentPoll()
				resolvedMu.Lock()
				currentAttemptIdx = idx
				resolvedMu.Unlock()
				streamBaseSubs = src.Subtitles
				if send != nil {
					send(streamAttemptMsg{idx: idx + 1, total: total, src: src})
					qLbl := strings.TrimSpace(src.QualityLabel)
					if qLbl == "" && src.Quality > 0 {
						qLbl = fmt.Sprintf("%dp", src.Quality)
					}
					isTor := torrent.IsTorrentSource(src)
					lbl := trMsg("Connecting to stream server...", "Menghubungkan ke server stream...")
					if isTor {
						lbl = trMsg("Fetching torrent metadata & finding peers...", "Mengambil metadata torrent & mencari peer...")
					}
					send(playStageMsg{
						seq:           playSeq,
						step:          2,
						total:         3,
						label:         lbl,
						isTorrent:     isTor,
						server:        src.Server,
						quality:       qLbl,
						attempt:       idx + 1,
						totalAttempts: total,
					})
				}
			},
			ResolveSource: func(rCtx context.Context, src domain.StreamSource) (domain.StreamSource, func(), error) {
				resolvedMu.Lock()
				attIdx := currentAttemptIdx
				resolvedMu.Unlock()
				out, fSize, cleanup, rErr := resolveSourceFn(rCtx, ep, src, attIdx)
				if rErr != nil {
					return src, nil, rErr
				}
				if attIdx > 0 && (len(out.Subtitles) > 0 || pinnedTrack != nil) {
					streamBaseSubs = out.Subtitles
				}
				resolvedMu.Lock()
				resolvedStream = out
				resolvedFileSize = fSize
				resolvedMu.Unlock()
				return out, cleanup, nil
			},
			OnPlaybackStart: func() {
				stopTorrentPoll()
				if send != nil {
					send(playStartedMsg{seq: playSeq})
				}
			},
			OnIPCReady: func(ipc *player.IPCController) {
				if send != nil {
					send(ipcReadyMsg{ipc: ipc})
				}
				if !subCfg.AutoFetch || subMgr == nil {
					return
				}
				resolvedMu.Lock()
				rStream := resolvedStream
				rSize := resolvedFileSize
				baseSubs := append([]domain.SubtitleTrack(nil), streamBaseSubs...)
				resolvedMu.Unlock()
				if rStream.Hardsub {
					return
				}
				go runEpisodeSubtitlePipeline(ctx, ipc, send, subMgr, pluginsMgr, subCfg, det, ep, rStream, rSize, baseSubs, preloadedSubs, pinnedTrack, pinnedKey, cacheKey, resumeAt)
			},
			OnProgress: func(pos, dur float64) {
				completed := dur > 0 && pos/dur >= float64(thresholdPct)/100.0
				saveEpisodeProgress(ep, pos, dur, completed)
			},
		})
		if err == nil {
			saveEpisodeHistory(ep, res.PositionSec, res.DurationSec, res.Completed)
		}
		if errors.Is(err, context.Canceled) {
			err = context.Canceled
		}
		return playFinishedMsg{seq: playSeq, providerID: providerID, details: det, episodes: epSnap, episode: ep, result: res, incognito: incognito, err: err}
	}
}

func runEpisodeSubtitlePipeline(
	ctx context.Context,
	ipc *player.IPCController,
	send func(tea.Msg),
	subMgr *subtitles.Manager,
	pluginsMgr *plugin.Manager,
	subCfg config.SubtitleConfig,
	det domain.MediaDetails,
	ep domain.Episode,
	rStream domain.StreamSource,
	rSize int64,
	streamBaseSubs []domain.SubtitleTrack,
	preloadedSubs []domain.SubtitleTrack,
	pinnedTrack *domain.SubtitleTrack,
	pinnedKey string,
	cacheKey string,
	resumeAt float64,
) {
	if rStream.Hardsub || !subCfg.AutoFetch || subMgr == nil || ipc == nil || ctx.Err() != nil {
		return
	}
	hint := subtitles.StreamHint{
		FileName:     rStream.FileName,
		Server:       rStream.Server,
		FileSize:     rSize,
		EpisodeTitle: ep.Title,
		SeasonNum:    ep.SeasonNum,
		EpisodeNum:   ep.EpisodeNum,
	}

	hasOnlinePreloaded := false
	for _, tr := range preloadedSubs {
		if !strings.EqualFold(tr.Source, "Stream") && !strings.EqualFold(tr.Source, "Local") {
			hasOnlinePreloaded = true
			break
		}
	}
	rawTracks := append([]domain.SubtitleTrack(nil), preloadedSubs...)
	var warnings []string
	if !hasOnlinePreloaded {
		agg := subMgr.Aggregate(ctx, subtitles.Query{
			IMDbID:         inferIMDbID(det),
			Title:          det.Title,
			Year:           det.Year,
			MediaType:      det.MediaType,
			SeasonNum:      ep.SeasonNum,
			EpisodeNum:     ep.EpisodeNum,
			EpisodeID:      ep.EpisodeKey,
			EpisodeTitle:   ep.Title,
			PreferredLangs: subCfg.Languages,
			FileName:       hint.FileName,
			Server:         hint.Server,
			FileSize:       hint.FileSize,
		}, streamBaseSubs, collectStremioSubAddons(pluginsMgr))
		rawTracks = agg.Tracks
		warnings = agg.Warnings
	} else {
		subtitles.SortTracksForStream(rawTracks, subCfg.Languages, hint)
	}
	curatedTracks := subtitles.CurateTracksForPreferred(rawTracks, subCfg.Languages)
	if send != nil {
		send(subtitlesLoadedMsg{cacheKey: cacheKey, tracks: curatedTracks, warnings: warnings})
	}

	bestBundledRank := 999
	if pinnedTrack != nil {
		bestBundledRank = -1
	} else {
		for _, st := range streamBaseSubs {
			if r := preferredLangRank(st.Lang, subCfg.Languages); r < bestBundledRank {
				bestBundledRank = r
			}
		}
	}

	// 1. Inject up to 6 curated online tracks immediately into mpv (non-blocking).
	injectedKeys := make(map[string]struct{}, 8)
	var primaryTrack domain.SubtitleTrack
	var primaryLocalPath string
	if len(curatedTracks) > 0 {
		candidates := selectOnlineTracksForInjection(curatedTracks, subCfg.Languages, pinnedKey, 6)
		injected := 0
		for _, tr := range candidates {
			if ctx.Err() != nil {
				break
			}
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			lp, err := subMgr.PrepareFile(pCtx, tr)
			cancel()
			if err != nil {
				continue
			}
			flag := "auto"
			if injected == 0 {
				trRank := preferredLangRank(tr.Lang, subCfg.Languages)
				if trRank < bestBundledRank {
					flag = "select"
					primaryTrack = tr
					primaryLocalPath = lp
					bestBundledRank = trRank
				}
			}
			lbl := fmt.Sprintf("%s (%s)", sanitizeLine(tr.Label), sanitizeLine(tr.Source))
			_ = ipc.AddSubtitle(lp, flag, lbl, tr.Lang)
			injectedKeys[subtitleTrackKey(tr)] = struct{}{}
			injected++
		}
	}
	if ctx.Err() != nil {
		return
	}

	// 2. Background exact OpenSubtitles hash lookup (does not block initial mpv tracks).
	if rStream.URL != "" && (rSize > 0 || strings.HasPrefix(rStream.URL, "http://127.0.0.1") || strings.HasPrefix(rStream.URL, "http://localhost")) {
		hCtx, hCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		vHash, vSize, err := subtitles.ComputeHTTPVideoHash(hCtx, nil, rStream.URL, rSize)
		hCancel()
		if err == nil && vHash != "" && ctx.Err() == nil {
			hint.VideoHash = vHash
			if vSize > 0 {
				hint.FileSize = vSize
			}
			agg := subMgr.Aggregate(ctx, subtitles.Query{
				IMDbID:         inferIMDbID(det),
				Title:          det.Title,
				Year:           det.Year,
				MediaType:      det.MediaType,
				SeasonNum:      ep.SeasonNum,
				EpisodeNum:     ep.EpisodeNum,
				EpisodeID:      ep.EpisodeKey,
				EpisodeTitle:   ep.Title,
				PreferredLangs: subCfg.Languages,
				FileName:       hint.FileName,
				Server:         hint.Server,
				FileSize:       hint.FileSize,
				VideoHash:      hint.VideoHash,
			}, streamBaseSubs, collectStremioSubAddons(pluginsMgr))
			if len(agg.Tracks) > 0 {
				rawTracks = agg.Tracks
				curatedTracks = subtitles.CurateTracksForPreferred(rawTracks, subCfg.Languages)
				if send != nil {
					send(subtitlesLoadedMsg{cacheKey: cacheKey, tracks: curatedTracks, warnings: agg.Warnings})
				}
				for _, tr := range curatedTracks {
					if ctx.Err() != nil {
						break
					}
					if !tr.HashMatched || !isPreferredLang(tr.Lang, subCfg.Languages) || strings.EqualFold(tr.Source, "Stream") {
						continue
					}
					k := subtitleTrackKey(tr)
					if _, seen := injectedKeys[k]; seen {
						continue
					}
					pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
					lp, err := subMgr.PrepareFile(pCtx, tr)
					cancel()
					if err != nil {
						continue
					}
					flag := "auto"
					if trRank := preferredLangRank(tr.Lang, subCfg.Languages); trRank <= bestBundledRank {
						flag = "select"
						primaryTrack = tr
						primaryLocalPath = lp
						bestBundledRank = trRank
					}
					lbl := fmt.Sprintf("[Exact] %s (%s)", sanitizeLine(tr.Label), sanitizeLine(tr.Source))
					_ = ipc.AddSubtitle(lp, flag, lbl, tr.Lang)
					injectedKeys[k] = struct{}{}
					break
				}
			}
		}
	}

	// 3. Background non-destructive sync (Layer 2A: Cue-to-cue against high-confidence reference;
	// Layer 2B: opt-in ffmpeg audio sync when auto_sync = "audio" | "always").
	syncMode := strings.ToLower(strings.TrimSpace(subCfg.AutoSync))
	if syncMode == "" {
		syncMode = "auto"
	}
	if syncMode == "off" || pinnedTrack != nil || primaryLocalPath == "" || ctx.Err() != nil {
		return
	}
	if primaryTrack.HashMatched || primaryTrack.MatchScore >= subtitles.HighConfidenceMatchScore {
		return
	}

	cueSynced := false
	for _, refTr := range rawTracks {
		if ctx.Err() != nil {
			break
		}
		if subtitleTrackKey(refTr) == subtitleTrackKey(primaryTrack) {
			continue
		}
		if !refTr.HashMatched && refTr.MatchScore < subtitles.HighConfidenceMatchScore {
			continue
		}
		pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		refPath, err := subMgr.PrepareFile(pCtx, refTr)
		cancel()
		if err != nil || refPath == "" {
			continue
		}
		if syncedPath, offsetSec, err := subtitles.SyncSubtitleToReferenceFile(refPath, primaryLocalPath); err == nil && offsetSec != 0 && syncedPath != "" {
			lbl := fmt.Sprintf("[Sync %+.1fs] %s (%s)", offsetSec, sanitizeLine(primaryTrack.Label), sanitizeLine(primaryTrack.Source))
			_ = ipc.AddSubtitle(syncedPath, "select", lbl, primaryTrack.Lang)
			cueSynced = true
		}
		break
	}

	if !cueSynced && (syncMode == "audio" || syncMode == "always") && rStream.URL != "" && ctx.Err() == nil {
		if syncedPath, offsetSec, err := subtitles.AutoSyncSubtitleFile(ctx, "", rStream.URL, rStream.Headers, primaryLocalPath, resumeAt); err == nil && offsetSec != 0 && syncedPath != "" {
			lbl := fmt.Sprintf("[AudioSync %+.1fs] %s (%s)", offsetSec, sanitizeLine(primaryTrack.Label), sanitizeLine(primaryTrack.Source))
			_ = ipc.AddSubtitle(syncedPath, "select", lbl, primaryTrack.Lang)
		}
	}
}

func (m *Model) cmdRefreshProgress(providerID, mediaID string) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return progressRefreshedMsg{providerID: providerID, mediaID: mediaID}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		prog, _ := store.ListProgressForMedia(ctx, providerID, mediaID)
		inWatch, _ := store.IsInWatchlist(ctx, providerID, mediaID)
		return progressRefreshedMsg{
			providerID: providerID,
			mediaID:    mediaID,
			progress:   prog,
			inWatch:    inWatch,
		}
	}
}

func (m *Model) cmdToggleWatchlist(snap domain.ItemSnapshot) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return watchlistToggledMsg{providerID: snap.ProviderID, mediaID: snap.MediaID, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		added, err := store.ToggleWatchlist(ctx, snap, "plan_to_watch")
		return watchlistToggledMsg{
			providerID: snap.ProviderID,
			mediaID:    snap.MediaID,
			inWatch:    added,
			err:        err,
		}
	}
}

func (m *Model) cmdSetPluginEnabled(pluginID string, enabled bool) tea.Cmd {
	repos := m.deps.Repos
	return func() tea.Msg {
		if repos == nil {
			return pluginToggledMsg{pluginID: pluginID, enabled: enabled, err: context.Canceled}
		}
		err := repos.SetPluginEnabled(pluginID, enabled)
		return pluginToggledMsg{pluginID: pluginID, enabled: enabled, err: err}
	}
}

func (m *Model) cmdDeleteRepo(repoURL, name string) tea.Cmd {
	repos := m.deps.Repos
	return func() tea.Msg {
		if repos == nil {
			return repoDeletedMsg{kind: "repo", label: name, err: context.Canceled}
		}
		err := repos.DeleteRepo(repoURL)
		return repoDeletedMsg{kind: "repo", label: name, err: err}
	}
}

func (m *Model) cmdRemovePlugin(pluginID, name string) tea.Cmd {
	repos := m.deps.Repos
	return func() tea.Msg {
		if repos == nil {
			return repoDeletedMsg{kind: "plugin", label: name, err: context.Canceled}
		}
		err := repos.RemovePlugin(pluginID)
		return repoDeletedMsg{kind: "plugin", label: name, err: err}
	}
}

func (m *Model) cmdClearStatus(seq uint64, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return statusClearMsg{seq: seq}
	})
}

func (m *Model) cmdDeleteWatchEntry(providerID, mediaID, episodeID string) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryDeletedMsg{subTab: libHistory, providerID: providerID, mediaID: mediaID, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := store.DeleteWatchEntry(ctx, providerID, mediaID, episodeID)
		return libraryDeletedMsg{subTab: libHistory, providerID: providerID, mediaID: mediaID, label: "History", err: err}
	}
}

func (m *Model) cmdRemoveWatchlist(providerID, mediaID string) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryDeletedMsg{subTab: libWatchlist, providerID: providerID, mediaID: mediaID, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := store.RemoveWatchlist(ctx, providerID, mediaID)
		return libraryDeletedMsg{subTab: libWatchlist, providerID: providerID, mediaID: mediaID, label: "Watchlist", err: err}
	}
}

func (m *Model) cmdLoadLibrary() tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryLoadedMsg{}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cw, err := store.ListContinueWatching(ctx, 50)
		if err != nil {
			return libraryLoadedMsg{err: err}
		}
		hist, err := store.ListHistory(ctx, 100)
		if err != nil {
			return libraryLoadedMsg{err: err}
		}
		wl, err := store.ListWatchlist(ctx, 100)
		return libraryLoadedMsg{continueWatching: cw, history: hist, watchlist: wl, err: err}
	}
}

func (m *Model) cmdSyncRepos() tea.Cmd {
	repos := m.deps.Repos
	plugins := m.deps.Plugins
	cfg := m.deps.Config
	return func() tea.Msg {
		if repos == nil || plugins == nil {
			return reposSyncedMsg{}
		}
		repoList, err := repos.ListRepos()
		if err != nil {
			return reposSyncedMsg{err: err}
		}
		plgs, warnings, err := repos.SyncAndLoad(plugins, cfg)
		return reposSyncedMsg{repos: repoList, plugins: plgs, warnings: warnings, err: err}
	}
}

func (m *Model) cmdSyncRemoteRepos() tea.Cmd {
	repos := m.deps.Repos
	plugins := m.deps.Plugins
	cfg := m.deps.Config
	isID := m.isID()
	return func() tea.Msg {
		if repos == nil || plugins == nil {
			return reposSyncedMsg{}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		syncRes, err := repos.SyncAll(ctx)
		if err != nil {
			return reposSyncedMsg{err: err}
		}
		repoList, err := repos.ListRepos()
		if err != nil {
			return reposSyncedMsg{err: err}
		}
		plgs, warnings, err := repos.SyncAndLoad(plugins, cfg)
		warnings = append(syncRes.Warnings, warnings...)
		var summary string
		if syncRes.PluginsUpdated > 0 || syncRes.ExtractorsUpdated > 0 {
			if isID {
				summary = fmt.Sprintf("Sync selesai: %d repo, %d plugin diperbarui", syncRes.ReposSynced, syncRes.PluginsUpdated)
			} else {
				summary = fmt.Sprintf("Synced %d repo(s), updated %d plugin(s)", syncRes.ReposSynced, syncRes.PluginsUpdated)
			}
		} else {
			if isID {
				summary = fmt.Sprintf("Sync selesai: %d repo, %d addon (semua terbaru)", syncRes.ReposSynced, syncRes.AddonsSynced)
			} else {
				summary = fmt.Sprintf("Synced %d repo(s), %d addon(s) (up to date)", syncRes.ReposSynced, syncRes.AddonsSynced)
			}
		}
		return reposSyncedMsg{repos: repoList, plugins: plgs, warnings: warnings, summary: summary, err: err}
	}
}

func (m *Model) cmdAddRepo(url string) tea.Cmd {
	repos := m.deps.Repos
	return func() tea.Msg {
		if repos == nil {
			return repoAddedMsg{err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := repos.AddSource(ctx, url)
		return repoAddedMsg{kind: res.Kind, manifest: res.Repo, stremioPlugin: res.Plugin, err: err}
	}
}

func (m *Model) cmdFetchSubtitles(cacheKey string, q subtitles.Query, base []domain.SubtitleTrack) tea.Cmd {
	subMgr := m.deps.Subtitles
	pluginsMgr := m.deps.Plugins
	return func() tea.Msg {
		if subMgr == nil {
			tracks := append([]domain.SubtitleTrack(nil), base...)
			subtitles.SortTracks(tracks, q.PreferredLangs)
			tracks = subtitles.CurateTracksForPreferred(tracks, q.PreferredLangs)
			return subtitlesLoadedMsg{cacheKey: cacheKey, tracks: tracks}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		res := subMgr.Aggregate(ctx, q, base, collectStremioSubAddons(pluginsMgr))
		curated := subtitles.CurateTracksForPreferred(res.Tracks, q.PreferredLangs)
		return subtitlesLoadedMsg{cacheKey: cacheKey, tracks: curated, warnings: res.Warnings}
	}
}

func (m *Model) cmdPrepareAndInjectSubtitle(tr domain.SubtitleTrack, ipc *player.IPCController) tea.Cmd {
	subMgr := m.deps.Subtitles
	return func() tea.Msg {
		lp := tr.LocalPath
		var err error
		if subMgr != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			lp, err = subMgr.PrepareFile(ctx, tr)
			cancel()
		} else if lp == "" {
			lp = tr.URL
		}
		if err != nil {
			return subtitleInjectedMsg{track: tr, err: err}
		}
		tr.LocalPath = lp
		live := false
		if ipc != nil {
			lbl := sanitizeLine(tr.Label)
			if tr.Source != "" {
				lbl += " (" + sanitizeLine(tr.Source) + ")"
			}
			if err := ipc.AddSubtitle(lp, "select", lbl, tr.Lang); err != nil {
				return subtitleInjectedMsg{track: tr, localPath: lp, err: err}
			}
			live = true
		}
		return subtitleInjectedMsg{track: tr, localPath: lp, live: live}
	}
}

func collectStremioSubAddons(pm *plugin.Manager) []plugin.StremioSubtitleFetcher {
	if pm == nil {
		return nil
	}
	var out []plugin.StremioSubtitleFetcher
	for _, p := range pm.List() {
		if p.Manifest().Capabilities.Subtitles {
			if sf, ok := p.(plugin.StremioSubtitleFetcher); ok {
				out = append(out, sf)
			}
		}
	}
	return out
}

func subtitleCacheKey(providerID, mediaID, episodeKey string) string {
	return providerID + "|" + mediaID + "|" + episodeKey
}

func subtitleTrackKey(tr domain.SubtitleTrack) string {
	if tr.LocalPath != "" {
		return tr.LocalPath
	}
	return tr.URL
}

func isPreferredLang(lang string, preferred []string) bool {
	return preferredLangRank(lang, preferred) < 999
}

func preferredLangRank(lang string, preferred []string) int {
	norm := subtitles.NormalizeLang(lang)
	if norm == "" || norm == "und" {
		return 999
	}
	rank := 0
	seen := make(map[string]struct{}, len(preferred))
	for _, p := range preferred {
		np := subtitles.NormalizeLang(p)
		if np == "" || np == "und" {
			continue
		}
		if _, ok := seen[np]; ok {
			continue
		}
		seen[np] = struct{}{}
		if np == norm {
			return rank
		}
		rank++
	}
	return 999
}

func prepareStreamSubtitles(ctx context.Context, subMgr *subtitles.Manager, subCfg config.SubtitleConfig, src domain.StreamSource, pinnedTrack *domain.SubtitleTrack, pinnedKey string) []domain.SubtitleTrack {
	if src.Hardsub {
		return nil
	}
	sortedOrig := make([]domain.SubtitleTrack, 0, len(src.Subtitles))
	for _, tr := range src.Subtitles {
		if strings.TrimSpace(tr.Source) == "" {
			tr.Source = "Stream"
		}
		sortedOrig = append(sortedOrig, tr)
	}
	subtitles.SortTracksForStream(sortedOrig, subCfg.Languages, subtitles.StreamHint{
		FileName: src.FileName,
		Server:   src.Server,
	})
	sortedOrig = subtitles.CurateTracksForPreferred(sortedOrig, subCfg.Languages)

	combined := make([]domain.SubtitleTrack, 0, min(8, len(sortedOrig)+1))
	if pinnedTrack != nil {
		pt := *pinnedTrack
		if subMgr != nil {
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if lp, err := subMgr.PrepareFile(pCtx, pt); err == nil {
				pt.LocalPath = lp
			}
			cancel()
		}
		combined = append(combined, pt)
	}
	prefetched := 0
	for _, tr := range sortedOrig {
		if len(combined) >= 8 {
			break
		}
		if pinnedTrack != nil && subtitleTrackKey(tr) == pinnedKey {
			continue
		}
		if subMgr != nil && prefetched < 4 {
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			if lp, err := subMgr.PrepareFile(pCtx, tr); err == nil {
				tr.LocalPath = lp
			}
			cancel()
			prefetched++
		}
		if tr.LocalPath == "" && len(tr.Headers) > 0 {
			continue
		}
		combined = append(combined, tr)
	}
	return combined
}

func selectOnlineTracksForInjection(tracks []domain.SubtitleTrack, preferredLangs []string, pinnedKey string, maxTracks int) []domain.SubtitleTrack {
	if maxTracks <= 0 {
		maxTracks = 6
	}
	var nonStream []domain.SubtitleTrack
	for _, tr := range tracks {
		if strings.EqualFold(tr.Source, "Stream") {
			continue
		}
		if pinnedKey != "" && subtitleTrackKey(tr) == pinnedKey {
			continue
		}
		nonStream = append(nonStream, tr)
	}
	curated := subtitles.CurateTracksForPreferred(nonStream, preferredLangs)
	var filtered []domain.SubtitleTrack
	for _, tr := range curated {
		if !isPreferredLang(tr.Lang, preferredLangs) {
			continue
		}
		filtered = append(filtered, tr)
	}
	if len(filtered) <= maxTracks {
		return filtered
	}

	primaryLang := ""
	if len(preferredLangs) > 0 {
		primaryLang = subtitles.NormalizeLang(preferredLangs[0])
	}
	var primaryTier, secondaryTier []domain.SubtitleTrack
	for _, tr := range filtered {
		if primaryLang != "" && subtitles.NormalizeLang(tr.Lang) == primaryLang {
			primaryTier = append(primaryTier, tr)
		} else {
			secondaryTier = append(secondaryTier, tr)
		}
	}

	pickDiverse := func(pool []domain.SubtitleTrack, capN int) []domain.SubtitleTrack {
		if capN <= 0 || len(pool) == 0 {
			return nil
		}
		out := make([]domain.SubtitleTrack, 0, min(capN, len(pool)))
		used := make([]bool, len(pool))
		srcCount := make(map[string]int)
		// First pass: at most 2 per source so all providers are represented.
		for i, tr := range pool {
			if len(out) >= capN {
				break
			}
			srcKey := strings.ToLower(strings.TrimSpace(tr.Source))
			if srcCount[srcKey] >= 2 {
				continue
			}
			used[i] = true
			srcCount[srcKey]++
			out = append(out, tr)
		}
		// Second pass: fill remaining slots in rank order.
		for i, tr := range pool {
			if len(out) >= capN {
				break
			}
			if used[i] {
				continue
			}
			used[i] = true
			out = append(out, tr)
		}
		return out
	}

	primaryCap := max(1, maxTracks-2)
	if len(secondaryTier) == 0 {
		primaryCap = maxTracks
	}
	chosen := pickDiverse(primaryTier, primaryCap)
	rem := maxTracks - len(chosen)
	if rem > 0 {
		chosen = append(chosen, pickDiverse(secondaryTier, rem)...)
	}
	if len(chosen) < maxTracks && len(primaryTier) > len(chosen) {
		seen := make(map[string]struct{}, len(chosen))
		for _, tr := range chosen {
			seen[subtitleTrackKey(tr)] = struct{}{}
		}
		for _, tr := range primaryTier {
			if len(chosen) >= maxTracks {
				break
			}
			k := subtitleTrackKey(tr)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			chosen = append(chosen, tr)
		}
	}
	return chosen
}

func (m *Model) cmdInstallPlugin(repoURL string, entry domain.RepoPluginEntry) tea.Cmd {
	repos := m.deps.Repos
	return func() tea.Msg {
		if repos == nil {
			return pluginInstalledMsg{err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		st, err := repos.InstallPlugin(ctx, repoURL, entry, false)
		return pluginInstalledMsg{state: st, err: err}
	}
}

func inferIMDbID(det domain.MediaDetails) string {
	if imdb := strings.TrimSpace(det.IMDbID); imdb != "" {
		return imdb
	}
	_, raw, found := strings.Cut(det.ID, "|")
	if !found || raw == "" {
		raw = det.ID
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "tt") {
		imdb, _, _ := strings.Cut(raw, ":")
		return imdb
	}
	return ""
}

func collectLogs(pm *plugin.Manager) []string {
	if pm == nil {
		return nil
	}
	var out []string
	for _, p := range pm.List() {
		if jsp, ok := p.(*plugin.JSProvider); ok {
			for _, l := range jsp.RecentLogs() {
				out = append(out, "["+p.Manifest().ID+"] "+l.Level+": "+l.Message)
			}
		}
	}
	return out
}

func (m *Model) cmdProbeMpv(seq uint64) tea.Cmd {
	mpvPath := m.deps.Config.Player.MpvPath
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return mpvProbeMsg{seq: seq, probe: player.ProbeMpv(ctx, mpvPath)}
	}
}

func (m *Model) cmdRunDiagnostics() tea.Cmd {
	paths := m.deps.Paths
	cfg := m.deps.Config
	store := m.deps.Store
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return diagReportMsg{report: diag.Run(ctx, paths, cfg, store)}
	}
}

func (m *Model) cmdPruneHistory() tea.Cmd {
	store := m.deps.Store
	maxRows := m.deps.Config.Privacy.HistoryMaxRows
	maxDays := m.deps.Config.Privacy.HistoryMaxDays
	return func() tea.Msg {
		if store == nil || (maxRows <= 0 && maxDays <= 0) {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_, _ = store.PruneHistory(ctx, maxRows, maxDays)
		return nil
	}
}

func (m *Model) cmdClearCache() tea.Cmd {
	cacheDir := m.deps.Paths.CacheDir
	store := m.deps.Store
	torEng := m.deps.Torrent
	playing := m.playing
	return func() tea.Msg {
		if store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = store.ClearCatalogCache(ctx)
			cancel()
		}
		if torEng != nil && !playing {
			_ = torEng.SweepStale()
		}
		var freed int64
		if strings.TrimSpace(cacheDir) != "" {
			entries, err := os.ReadDir(cacheDir)
			if err != nil && !os.IsNotExist(err) {
				return cacheClearedMsg{bytes: freed, err: err}
			}
			for _, ent := range entries {
				if playing && strings.EqualFold(ent.Name(), "torrent") {
					continue
				}
				full := filepath.Join(cacheDir, ent.Name())
				freed += diag.DirSize(full)
				if err := os.RemoveAll(full); err != nil {
					return cacheClearedMsg{bytes: freed, err: err}
				}
			}
			_ = os.MkdirAll(cacheDir, 0o755)
		}
		return cacheClearedMsg{bytes: freed}
	}
}

func (m *Model) cmdClearHistory() tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return historyClearedMsg{err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return historyClearedMsg{err: store.ClearHistory(ctx)}
	}
}

func (m *Model) cmdClearLibrary() tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryClearedMsg{err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return libraryClearedMsg{err: store.ClearLibrary(ctx)}
	}
}

func (m *Model) cmdExportLibrary(targetPath string) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryExportedMsg{path: targetPath, err: context.Canceled}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		exp, err := store.ExportLibrary(ctx)
		if err != nil {
			return libraryExportedMsg{path: targetPath, err: err}
		}
		raw, err := json.MarshalIndent(exp, "", "  ")
		if err != nil {
			return libraryExportedMsg{path: targetPath, err: err}
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return libraryExportedMsg{path: targetPath, err: err}
		}
		if err := os.WriteFile(targetPath, raw, 0o644); err != nil {
			return libraryExportedMsg{path: targetPath, err: err}
		}
		total := len(exp.Items) + len(exp.History) + len(exp.Watchlist) + len(exp.Progress)
		return libraryExportedMsg{path: targetPath, count: total}
	}
}

func (m *Model) cmdImportLibrary(sourcePath string) tea.Cmd {
	store := m.deps.Store
	return func() tea.Msg {
		if store == nil {
			return libraryImportedMsg{path: sourcePath, err: context.Canceled}
		}
		raw, err := os.ReadFile(sourcePath)
		if err != nil {
			return libraryImportedMsg{path: sourcePath, err: err}
		}
		var exp storage.LibraryExport
		if err := json.Unmarshal(raw, &exp); err != nil {
			return libraryImportedMsg{path: sourcePath, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stats, err := store.ImportLibrary(ctx, exp)
		return libraryImportedMsg{path: sourcePath, stats: stats, err: err}
	}
}

func resolveEditorCommand(targetFile string) (string, []string, error) {
	ed := strings.TrimSpace(os.Getenv("VISUAL"))
	if ed == "" {
		ed = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if ed != "" {
		parts := player.SplitArgs(ed)
		if len(parts) > 0 {
			return parts[0], append(parts[1:], targetFile), nil
		}
	}
	if runtime.GOOS == "windows" {
		return "notepad.exe", []string{targetFile}, nil
	}
	for _, cand := range []string{"nano", "vim", "vi"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p, []string{targetFile}, nil
		}
	}
	return "", nil, fmt.Errorf("$EDITOR not set")
}

func (m *Model) cmdOpenConfigEditor() tea.Cmd {
	cfgPath := m.deps.Paths.ConfigFile
	if strings.TrimSpace(cfgPath) == "" {
		return m.setStatus(m.tr("Config path unavailable", "Path config tidak tersedia"))
	}
	_ = config.Save(cfgPath, m.deps.Config)
	bin, args, err := resolveEditorCommand(cfgPath)
	if err != nil {
		return m.setStatus(err.Error())
	}
	c := exec.Command(bin, args...)
	return tea.ExecProcess(c, func(execErr error) tea.Msg {
		if execErr != nil {
			return configEditedMsg{err: execErr}
		}
		loaded, loadErr := config.Load(cfgPath)
		return configEditedMsg{cfg: loaded, err: loadErr}
	})
}

func formatBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KB", "MB", "GB", "TB"}
	if exp >= len(suffixes) {
		exp = len(suffixes) - 1
	}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), suffixes[exp])
}

func preferredAudioLangs(origLang string, streams []domain.StreamSource) []string {
	var out []string
	seen := make(map[string]struct{}, 12)
	addPair := func(codes ...string) {
		for _, c := range codes {
			c = strings.ToLower(strings.TrimSpace(c))
			if c == "" {
				continue
			}
			if _, ok := seen[c]; ok {
				continue
			}
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	if len(streams) > 0 && strings.EqualFold(strings.TrimSpace(streams[0].Audio), "Dub:ID") {
		addPair("ind", "id")
	}
	switch strings.ToLower(strings.TrimSpace(origLang)) {
	case "en":
		addPair("eng", "en")
	case "ko":
		addPair("kor", "ko")
	case "ja":
		addPair("jpn", "ja")
	case "zh":
		addPair("zho", "chi", "zh")
	case "id":
		addPair("ind", "id")
	case "es":
		addPair("spa", "es")
	case "fr":
		addPair("fre", "fra", "fr")
	case "de":
		addPair("ger", "deu", "de")
	case "th":
		addPair("tha", "th")
	case "it":
		addPair("ita", "it")
	case "hi":
		addPair("hin", "hi")
	case "ru":
		addPair("rus", "ru")
	case "pt":
		addPair("por", "pt")
	}
	addPair("eng", "en", "jpn", "ja", "kor", "ko", "ind", "id")
	return out
}
