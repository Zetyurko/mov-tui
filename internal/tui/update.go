package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

var clipboardWrite = clipboard.WriteAll

func (m *Model) View() string {
	return buildLayoutFrame(m).content
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.sp, cmd = m.sp.Update(msg)
		return m, cmd

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.syncViewports()
		return m, nil

	case statusClearMsg:
		if msg.seq == m.statusSeq && !m.loading && !m.quitArmed {
			m.statusMsg = ""
		}
		return m, nil

	case quitConfirmExpireMsg:
		if msg.seq == m.quitSeq && m.quitArmed {
			m.quitArmed = false
			m.statusMsg = ""
		}
		return m, nil

	case reposSyncedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Repo sync failed: ", "Gagal sinkron repo: ") + msg.err.Error())
		}
		m.repos = msg.repos
		m.pluginStates = msg.plugins
		m.clearPreviewCache()
		m.clampRepoCursor()
		if m.deps.Plugins != nil {
			m.providers = m.deps.Plugins.List()
		}
		prevID := m.activeProviderID
		matchedIdx := -1
		for i, p := range m.providers {
			if p.Manifest().ID == prevID {
				matchedIdx = i
				break
			}
		}
		if matchedIdx >= 0 {
			m.providerCursor = matchedIdx
		} else {
			if len(m.providers) > 0 {
				if prevID == "" {
					for i, p := range m.providers {
						if p.Manifest().Capabilities.Home {
							m.providerCursor = i
							break
						}
					}
				}
				if m.providerCursor >= len(m.providers) {
					m.providerCursor = len(m.providers) - 1
				}
				if m.providerCursor < 0 {
					m.providerCursor = 0
				}
				m.activeProviderID = m.providers[m.providerCursor].Manifest().ID
			} else {
				m.providerCursor = 0
				m.activeProviderID = ""
			}
			m.homeItems = nil
			m.homeNextPage = ""
			m.homeCursor = 0
		}
		var statusCmd tea.Cmd
		if msg.summary != "" && len(msg.warnings) > 0 {
			statusCmd = m.setStatus(msg.summary + " | " + strings.Join(msg.warnings, " | "))
		} else if len(msg.warnings) > 0 {
			statusCmd = m.setStatus(strings.Join(msg.warnings, " | "))
		} else if msg.summary != "" {
			statusCmd = m.setStatus(msg.summary)
		}
		if len(m.providers) > 0 && len(m.homeItems) == 0 && m.providers[m.providerCursor].Manifest().Capabilities.Home {
			m.homeSeq++
			m.loading = true
			return m, tea.Batch(statusCmd, m.cmdLoadHome(m.activeProviderID, "1", false, m.homeSeq))
		}
		m.syncViewports()
		return m, statusCmd

	case repoAddedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Add repo/addon failed: ", "Gagal tambah repo/addon: ") + msg.err.Error())
		}
		if msg.kind == "stremio" {
			return m, tea.Batch(
				m.setStatus(fmt.Sprintf(m.tr("Stremio addon %q v%s active", "Addon Stremio %q v%s aktif"), msg.stremioPlugin.Name, msg.stremioPlugin.Version)),
				m.cmdSyncRepos(),
			)
		}
		if msg.kind == "plugin" {
			return m, tea.Batch(
				m.setStatus(fmt.Sprintf(m.tr("Plugin %q v%s installed", "Plugin %q v%s terpasang"), msg.stremioPlugin.Name, msg.stremioPlugin.Version)),
				m.cmdSyncRepos(),
			)
		}
		m.pendingRepoMF = &msg.manifest
		m.pendingRepoURL = strings.TrimSpace(m.repoInput.Value())
		m.repoPlgCursor = 0
		m.modalVP.offset = 0
		m.modal = modalRepoPlugins
		return m, tea.Batch(
			m.setStatus(fmt.Sprintf(m.tr("Loaded repo %q (%d plugins)", "Repo %q berhasil dimuat (%d plugin)"), msg.manifest.Name, len(msg.manifest.Plugins))),
			m.cmdSyncRepos(),
		)

	case ipcReadyMsg:
		m.activeIPC = msg.ipc
		if m.modal == modalPlayLoading && m.playing && !m.playLoad.started {
			m.playLoad.stageStep = 3
			m.playLoad.stageLabel = m.tr("mpv connected, buffering video...", "mpv terhubung, menunggu buffer video...")
		} else {
			m.loading = false
		}
		return m, nil

	case playStageMsg:
		if msg.seq != m.playSeq || !m.playing {
			return m, nil
		}
		if msg.step > 0 {
			m.playLoad.stageStep = msg.step
		}
		if msg.total > 0 {
			m.playLoad.stageTotal = msg.total
		}
		if msg.label != "" {
			m.playLoad.stageLabel = msg.label
		}
		if msg.detail != "" {
			m.playLoad.detailLine = msg.detail
		} else if msg.step == 2 && msg.fileName == "" {
			m.playLoad.detailLine = ""
		}
		if msg.fileName != "" {
			m.playLoad.fileName = msg.fileName
		}
		if msg.server != "" {
			m.playLoad.server = msg.server
			m.playLoad.isTorrent = msg.isTorrent
		}
		if msg.quality != "" {
			m.playLoad.quality = msg.quality
		}
		if msg.attempt > 0 {
			m.playLoad.attempt = msg.attempt
		}
		if msg.totalAttempts > 0 {
			m.playLoad.totalAttempts = msg.totalAttempts
		}
		return m, nil

	case playStartedMsg:
		if msg.seq != m.playSeq || !m.playing {
			return m, nil
		}
		m.playLoad.started = true
		m.loading = false
		if m.modal == modalPlayLoading {
			m.modal = modalNone
		}
		srv := sanitizeLine(m.playLoad.server)
		if srv == "" {
			srv = "mpv"
		}
		return m, m.setStatus(fmt.Sprintf(m.tr("Now playing: %s (%s)", "Sedang memutar: %s (%s)"), sanitizeLine(m.playLoad.title), srv))

	case streamProgressMsg:
		if msg.seq != 0 && msg.seq != m.loadSeq {
			return m, nil
		}
		if msg.total > 0 {
			m.streamAggTotal = msg.total
		}
		if msg.completed > m.streamAggDone {
			m.streamAggDone = msg.completed
		}
		if msg.providerName != "" {
			m.streamAggLastSrc = msg.providerName
		}
		if msg.err != nil {
			m.streamAggFailed++
		}
		if len(msg.streams) > 0 {
			wasEmpty := len(m.streamAllSources) == 0
			prevQuality := -1
			prevKey := ""
			if m.streamTierCursor >= 0 && m.streamTierCursor < len(m.streamGroups) {
				prevQuality = m.streamGroups[m.streamTierCursor].quality
				if m.streamServerCursor >= 0 && m.streamServerCursor < len(m.streamGroups[m.streamTierCursor].sources) {
					prevKey = streamIdentityKey(m.streamGroups[m.streamTierCursor].sources[m.streamServerCursor])
				}
			}

			m.streamAllSources = append(m.streamAllSources, msg.streams...)
			prefQ := m.deps.Config.Player.PreferredQuality
			if !m.deps.Config.Privacy.Incognito && m.deps.Store != nil && isEpisodicMedia(m.streamDetails, m.episodes) {
				pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
				pref, ok, pErr := m.deps.Store.GetPlaybackPreference(pCtx, m.streamProvider, m.streamDetails.ID)
				pCancel()
				if pErr == nil && ok {
					m.streamAllSources = RankStreamsByPreference(m.streamAllSources, pref)
					if pref.Quality > 0 {
						prefQ = pref.Quality
					}
				}
			}
			filtered := filterSources(m.streamAllSources, m.streamMode, m.streamAudioMode)
			groups, defTier := groupStreamsByQuality(filtered, prefQ)
			m.streamGroups = groups

			if wasEmpty {
				m.streamTierCursor = defTier
				m.streamServerCursor = 0
				m.streamServerExpanded = true
				m.modalVP.offset = 0
			} else {
				restoredTier := defTier
				if prevQuality >= 0 {
					for i, g := range groups {
						if g.quality == prevQuality {
							restoredTier = i
							break
						}
					}
				}
				m.streamTierCursor = clampInt(restoredTier, 0, max(0, len(groups)-1))
				restoredSrv := 0
				if prevKey != "" && m.streamTierCursor < len(groups) {
					for j, s := range groups[m.streamTierCursor].sources {
						if streamIdentityKey(s) == prevKey {
							restoredSrv = j
							break
						}
					}
				}
				m.streamServerCursor = restoredSrv
			}
		}
		if msg.done {
			m.streamAggregating = false
			m.loading = false
			m.loadCancel = nil
			if len(m.streamAllSources) == 0 {
				m.modal = modalNone
				m.streamServerExpanded = false
				if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
					return m, m.setStatus("Stream error: " + msg.err.Error())
				}
				return m, m.setStatus(m.tr("No playable streams available", "Tidak ada stream playable yang tersedia"))
			}
		}
		return m, nil

	case subtitlesLoadedMsg:
		m.subLoading = false
		if m.subCacheKey == "" || msg.cacheKey == m.subCacheKey {
			m.subCacheKey = msg.cacheKey
			m.subTracks = msg.tracks
			if m.subCursor >= len(m.subTracks) {
				m.subCursor = max(0, len(m.subTracks)-1)
			}
			if m.modal == modalSubtitles {
				m.syncModalViewport(len(m.subTracks), m.subCursor)
			}
		}
		return m, nil

	case subtitleInjectedMsg:
		m.subLoading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Failed to load subtitle: ", "Gagal memuat subtitle: ") + msg.err.Error())
		}
		if msg.localPath != "" {
			keyTarget := subtitleTrackKey(msg.track)
			for i := range m.subTracks {
				if subtitleTrackKey(m.subTracks[i]) == keyTarget {
					m.subTracks[i].LocalPath = msg.localPath
				}
			}
		}
		lbl := sanitizeLine(msg.track.Label)
		if msg.live {
			return m, m.setStatus(m.tr("Live subtitle in mpv: ", "Subtitle live di mpv: ") + lbl)
		}
		return m, m.setStatus(m.tr("Subtitle selected: ", "Subtitle dipilih: ") + lbl)

	case pluginInstalledMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Install plugin failed: ", "Gagal install plugin: ") + msg.err.Error())
		}
		return m, tea.Batch(
			m.setStatus(fmt.Sprintf(m.tr("Plugin %q v%s installed", "Plugin %q v%s terpasang"), msg.state.Name, msg.state.Version)),
			m.cmdSyncRepos(),
		)

	case pluginToggledMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Toggle plugin failed: ", "Gagal toggle plugin: ") + msg.err.Error())
		}
		st := m.tr("disabled", "dinonaktifkan")
		if msg.enabled {
			st = m.tr("enabled", "diaktifkan")
		}
		return m, tea.Batch(m.setStatus(fmt.Sprintf("Plugin %q %s", msg.pluginID, st)), m.cmdSyncRepos())

	case repoDeletedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Delete failed: ", "Gagal menghapus: ") + msg.err.Error())
		}
		prefix := "Repository "
		if msg.kind == "plugin" {
			prefix = "Plugin/Addon "
		}
		return m, tea.Batch(m.setStatus(fmt.Sprintf(m.tr("Removed %s%s", "%s%s dihapus"), prefix, sanitizeLine(msg.label))), m.cmdSyncRepos())

	case homeLoadedMsg:
		if msg.providerID != m.activeProviderID || msg.seq != m.homeSeq {
			return m, nil
		}
		m.loadCancel = nil
		m.loading = false
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				return m, nil
			}
			return m, m.setStatus("Home error: " + msg.err.Error())
		}
		if msg.append {
			m.homeItems = append(m.homeItems, msg.res.Items...)
		} else {
			m.homeItems = msg.res.Items
			m.homeCursor = 0
			m.homeVP.offset = 0
		}
		m.homeNextPage = msg.res.NextPage
		m.clampHomeCursor()
		m.syncViewports()
		var previewCmd tea.Cmd
		if m.activeTab == TabHome {
			previewCmd = m.scheduleMasterPreview(false)
		}
		return m, tea.Batch(m.setStatus(fmt.Sprintf(m.tr("Loaded %d items", "%d item dimuat"), len(m.homeItems))), previewCmd)

	case globalSearchMsg:
		if msg.seq != m.searchSeq {
			return m, nil
		}
		m.loadCancel = nil
		m.loading = false
		m.searchGroups = msg.groups
		m.flatSearchItems = nil
		for gi, grp := range msg.groups {
			for _, it := range grp.Items {
				m.flatSearchItems = append(m.flatSearchItems, searchRow{groupIdx: gi, item: it})
			}
		}
		m.searchCursor = 0
		m.searchVP.offset = 0
		m.syncViewports()
		var previewCmd tea.Cmd
		if m.activeTab == TabSearch {
			previewCmd = m.scheduleMasterPreview(false)
		}
		return m, tea.Batch(
			m.setStatus(fmt.Sprintf(m.tr("Search %q: %d results from %d providers", "Pencarian %q: %d hasil dari %d provider"), msg.query, len(m.flatSearchItems), len(msg.groups))),
			previewCmd,
		)

	case previewDebounceMsg:
		if msg.seq != m.previewSeq {
			return m, nil
		}
		curProv, curMedia, _, selOK := m.selectedMasterSummary()
		if !selOK || curProv != msg.providerID || curMedia != msg.mediaID {
			return m, nil
		}
		if cached, ok := m.getPreviewCache(msg.providerID, msg.mediaID); ok {
			m.hydrateDetail(msg.providerID, cached)
			return m, nil
		}
		if m.deps.Plugins == nil {
			return m, nil
		}
		if _, ok := m.deps.Plugins.Get(msg.providerID); !ok {
			return m, nil
		}
		return m, m.cmdLoadDetails(msg.providerID, msg.mediaID, msg.seq, false)

	case detailsLoadedMsg:
		if msg.err == nil {
			prog := msg.progress
			if prog == nil {
				prog = make(map[string]domain.ProgressEntry)
			}
			m.putPreviewCache(msg.providerID, msg.mediaID, previewEntry{
				details:    msg.details,
				episodes:   msg.episodes,
				epNextPage: msg.epNextPage,
				progress:   prog,
				inWatch:    msg.inWatch,
			})
		}

		if m.pendingOpen.active && m.pendingOpen.providerID == msg.providerID && m.pendingOpen.mediaID == msg.mediaID {
			m.pendingOpen = pendingOpenState{}
			m.loadCancel = nil
			m.loading = false
			if msg.err != nil {
				if errors.Is(msg.err, context.Canceled) {
					return m, nil
				}
				m.focus = focusDetail
				return m, m.setStatus("Detail error: " + msg.err.Error())
			}
			entry, _ := m.getPreviewCache(msg.providerID, msg.mediaID)
			m.hydrateDetail(msg.providerID, entry)
			return m, m.openFromLoadedDetails()
		}

		if msg.seq != m.previewSeq {
			return m, nil
		}
		m.previewCancel = nil
		if !m.streamAggregating && !m.streamLoading && m.loadCancel == nil {
			m.loading = false
		}
		curProv, curMedia, _, selOK := m.selectedMasterSummary()
		if !selOK || curProv != msg.providerID || curMedia != msg.mediaID {
			return m, nil
		}
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				return m, nil
			}
			return m, m.setStatus("Detail error: " + msg.err.Error())
		}
		entry, _ := m.getPreviewCache(msg.providerID, msg.mediaID)
		var preservedEp *domain.ProgressEntry
		if m.modal == modalStreams && m.streamEp.EpisodeKey != "" {
			if curP, ok := m.epProgress[m.streamEp.EpisodeKey]; ok {
				if _, exists := entry.progress[m.streamEp.EpisodeKey]; !exists {
					cp := curP
					preservedEp = &cp
				}
			}
		}
		m.hydrateDetail(msg.providerID, entry)
		if preservedEp != nil {
			m.epProgress[preservedEp.EpisodeID] = *preservedEp
		}
		if m.modal == modalStreams && m.streamProvider == msg.providerID && m.streamDetails.ID == msg.mediaID {
			m.streamDetails = entry.details
		}
		return m, nil

	case episodesLoadedMsg:
		if msg.providerID != m.detProvider || msg.mediaID != m.details.ID {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus("Episode error: " + msg.err.Error())
		}
		m.episodes = append(m.episodes, msg.res.Items...)
		m.epNextPage = msg.res.NextPage
		m.nextEpisode = findNextEpisodeFromProgress(m.episodes, m.epProgress)
		if entry, ok := m.getPreviewCache(msg.providerID, msg.mediaID); ok {
			entry.episodes = append([]domain.Episode(nil), m.episodes...)
			entry.epNextPage = m.epNextPage
			m.putPreviewCache(msg.providerID, msg.mediaID, entry)
		}
		m.syncViewports()
		return m, nil

	case streamsLoadedMsg:
		if msg.seq != 0 && msg.seq != m.loadSeq {
			return m, nil
		}
		if msg.providerID != m.streamProvider || msg.details.ID != m.streamDetails.ID {
			return m, nil
		}
		m.loadCancel = nil
		m.loading = false
		m.streamLoading = false
		if msg.err != nil {
			if m.modal == modalStreams && len(m.streamAllSources) == 0 {
				m.modal = modalNone
				m.streamServerExpanded = false
			}
			if errors.Is(msg.err, context.Canceled) {
				return m, nil
			}
			return m, m.setStatus("Stream error: " + msg.err.Error())
		}
		if len(msg.streams) == 0 {
			if m.modal == modalStreams && len(m.streamAllSources) == 0 {
				m.modal = modalNone
				m.streamServerExpanded = false
			}
			return m, m.setStatus(m.tr("No playable streams available", "Tidak ada stream playable yang tersedia"))
		}
		prefQ := m.deps.Config.Player.PreferredQuality
		streams := append([]domain.StreamSource(nil), msg.streams...)
		if !m.deps.Config.Privacy.Incognito && m.deps.Store != nil && isEpisodicMedia(msg.details, m.episodes) {
			pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
			pref, ok, pErr := m.deps.Store.GetPlaybackPreference(pCtx, msg.providerID, msg.details.ID)
			pCancel()
			if pErr == nil && ok {
				streams = RankStreamsByPreference(streams, pref)
				if pref.Quality > 0 {
					prefQ = pref.Quality
				}
			}
		}
		m.streamAllSources = streams
		m.streamMode = streamModeAll
		m.streamAudioMode = audioFilterAll
		groups, defTier := groupStreamsByQuality(m.streamAllSources, prefQ)
		m.streamEp = msg.episode
		m.streamGroups = groups
		m.streamTierCursor = defTier
		m.streamServerExpanded = false
		m.streamServerCursor = 0
		m.modalVP.offset = 0
		if m.deps.Config.Player.AutoPick {
			return m.confirmStreamSelection()
		}
		m.modal = modalStreams
		if len(msg.warnings) > 0 {
			return m, m.setStatus(msg.warnings[0])
		}
		if m.statusMsg == "Mengambil daftar stream..." || m.statusMsg == "Fetching streams..." {
			m.statusMsg = ""
		}
		return m, nil

	case streamAttemptMsg:
		m.playingHardsub = msg.src.Hardsub
		if m.playingHardsub && m.modal == modalSubtitles {
			m.modal = modalNone
		}
		srv := sanitizeLine(msg.src.Server)
		if srv == "" {
			srv = "Server"
		}
		lbl := sanitizeLine(msg.src.QualityLabel)
		if lbl == "" && msg.src.Quality > 0 {
			lbl = fmt.Sprintf("%dp", msg.src.Quality)
		}
		if torrent.IsTorrentSource(msg.src) {
			return m, m.setStatus(fmt.Sprintf(m.tr("Buffering torrent %d/%d (%s %s)...", "Buffering torrent %d/%d (%s %s)..."), msg.idx, msg.total, lbl, srv))
		}
		return m, m.setStatus(fmt.Sprintf(m.tr("Trying stream %d/%d (%s %s)...", "Mencoba stream %d/%d (%s %s)..."), msg.idx, msg.total, lbl, srv))

	case episodeSwitchedMsg:
		if msg.seq != 0 && msg.seq != m.playSeq {
			return m, nil
		}
		m.playingEp = msg.episode
		m.playingHardsub = msg.hardsub
		if m.playingHardsub && m.modal == modalSubtitles {
			m.modal = modalNone
		}
		if msg.providerID == m.detProvider && msg.mediaID == m.details.ID {
			m.nextEpisode = findNextEpisode(m.episodes, msg.episode)
		}
		return m, tea.Batch(m.cmdLoadLibrary(), m.cmdRefreshProgress(msg.providerID, msg.mediaID))

	case playFinishedMsg:
		if msg.seq != 0 && msg.seq != m.playSeq {
			return m, nil
		}
		m.playCancel = nil
		m.playing = false
		m.playingHardsub = false
		m.activeIPC = nil
		m.loading = false
		if m.modal == modalPlayLoading {
			m.modal = modalNone
		}
		m.playLoad = playLoadState{}
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				return m, m.setStatus(m.tr("Stopped stream loading", "Loading stream dihentikan"))
			}
			return m, m.setStatus(m.tr("Playback failed: ", "Pemutaran gagal: ") + msg.err.Error())
		}
		var nxt *domain.Episode
		if msg.result.Completed {
			eps := msg.episodes
			if len(eps) == 0 && msg.providerID == m.detProvider && msg.details.ID == m.details.ID {
				eps = m.episodes
			}
			nxt = findNextEpisode(eps, msg.episode)
		}
		if msg.providerID == m.detProvider && msg.details.ID == m.details.ID {
			m.nextEpisode = nxt
		}

		autoNextMode := strings.ToLower(strings.TrimSpace(m.deps.Config.Player.AutoNextEpisode))
		if !msg.result.SeamlessHandled && msg.result.Completed && nxt != nil {
			switch autoNextMode {
			case "auto":
				m.detProvider = msg.providerID
				m.details = msg.details
				m.episodes = msg.episodes
				return m, tea.Batch(
					m.setStatus(m.tr("Auto-playing next episode: ", "Memutar otomatis episode berikutnya: ")+sanitizeLine(nxt.Title)),
					m.cmdLoadLibrary(),
					m.cmdRefreshProgress(msg.providerID, msg.details.ID),
					m.startStreamLoad(*nxt),
				)
			case "ask":
				m.detProvider = msg.providerID
				m.details = msg.details
				m.episodes = msg.episodes
				m.confirmState = confirmPromptState{
					kind:     confirmAutoNext,
					provider: msg.providerID,
					details:  msg.details,
					episodes: append([]domain.Episode(nil), msg.episodes...),
					ep:       *nxt,
				}
				m.modal = modalConfirm
				return m, tea.Batch(m.cmdLoadLibrary(), m.cmdRefreshProgress(msg.providerID, msg.details.ID))
			}
		}

		var statusTxt string
		if msg.result.Completed {
			if nxt != nil {
				statusTxt = fmt.Sprintf(m.tr("Finished! Press 'n' for next episode: %s", "Selesai! Tekan 'n' untuk episode berikutnya: %s"), sanitizeLine(nxt.Title))
			} else if msg.incognito {
				statusTxt = m.tr("Playback finished (Incognito: not saved)", "Pemutaran selesai (Incognito: tidak disimpan)")
			} else {
				statusTxt = m.tr("Playback finished", "Pemutaran selesai")
			}
		} else if msg.incognito {
			statusTxt = m.tr("Stopped (Incognito: not saved)", "Berhenti (Incognito: tidak disimpan)")
		} else {
			statusTxt = fmt.Sprintf(m.tr("Saved at %s", "Tersimpan di %s"), formatDuration(msg.result.PositionSec))
		}
		return m, tea.Batch(m.setStatus(statusTxt), m.cmdLoadLibrary(), m.cmdRefreshProgress(msg.providerID, msg.details.ID))

	case mpvProbeMsg:
		if msg.seq == m.mpvProbeSeq {
			m.mpvProbing = false
			m.mpvProbe = msg.probe
		}
		return m, nil

	case diagReportMsg:
		m.diagLoading = false
		m.diagLoaded = true
		m.diagReport = msg.report
		return m, nil

	case cacheClearedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Clear cache failed: ", "Gagal bersihkan cache: ") + msg.err.Error())
		}
		m.clearPreviewCache()
		m.subTracks = nil
		m.subCacheKey = ""
		m.diagLoaded = false
		var diagCmd tea.Cmd
		if m.activeTab == TabSettings && settingsCategoryID(m.settingsCatCursor) == catAboutDiag {
			m.diagLoading = true
			diagCmd = m.cmdRunDiagnostics()
		}
		return m, tea.Batch(m.setStatus(fmt.Sprintf(m.tr("Cache cleared (%s freed)", "Cache dibersihkan (%s dibebaskan)"), formatByteSize(msg.bytes))), diagCmd)

	case historyClearedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Clear history failed: ", "Gagal hapus history: ") + msg.err.Error())
		}
		m.clearPreviewCache()
		m.epProgress = make(map[string]domain.ProgressEntry)
		m.nextEpisode = nil
		return m, tea.Batch(m.setStatus(m.tr("Watch history cleared", "History tontonan dihapus")), m.cmdLoadLibrary())

	case libraryClearedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Clear library failed: ", "Gagal hapus library: ") + msg.err.Error())
		}
		m.clearPreviewCache()
		m.epProgress = make(map[string]domain.ProgressEntry)
		m.inWatchlist = false
		m.nextEpisode = nil
		return m, tea.Batch(m.setStatus(m.tr("Entire library cleared", "Seluruh library dihapus")), m.cmdLoadLibrary())

	case libraryExportedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Export failed: ", "Export gagal: ") + msg.err.Error())
		}
		return m, m.setStatus(fmt.Sprintf(m.tr("Exported %d records to %s", "Berhasil export %d entri ke %s"), msg.count, sanitizeLine(msg.path)))

	case libraryImportedMsg:
		m.loading = false
		if msg.err != nil {
			return m, m.setStatus(m.tr("Import failed: ", "Import gagal: ") + msg.err.Error())
		}
		m.clearPreviewCache()
		return m, tea.Batch(
			m.setStatus(fmt.Sprintf(m.tr("Imported %d history, %d progress, %d watchlist", "Berhasil import %d history, %d progres, %d watchlist"), msg.stats.History, msg.stats.Progress, msg.stats.Watchlist)),
			m.cmdLoadLibrary(),
		)

	case configEditedMsg:
		if msg.err != nil {
			return m, m.setStatus(m.tr("Editor/config reload failed: ", "Gagal muat ulang config: ") + msg.err.Error())
		}
		m.deps.Config = msg.cfg
		m.mouseEnabled = !msg.cfg.UI.DisableMouse && !m.deps.NoMouse
		m.theme = NewTheme(msg.cfg.UI.Theme)
		m.refreshInputPlaceholders()
		if m.deps.Plugins != nil {
			m.deps.Plugins.SetConcurrency(msg.cfg.Plugin.SearchConcurrency)
			m.deps.Plugins.SetLanguageFilter(msg.cfg.Plugin.LanguageFilter)
			m.refreshProvidersFromPluginManager()
		}
		m.mpvProbeSeq++
		m.mpvProbing = true
		m.diagLoading = true
		return m, tea.Batch(m.setStatus(m.tr("Reloaded config.toml", "config.toml dimuat ulang")), m.cmdProbeMpv(m.mpvProbeSeq), m.cmdRunDiagnostics())

	case progressRefreshedMsg:
		if entry, ok := m.getPreviewCache(msg.providerID, msg.mediaID); ok {
			if msg.progress != nil {
				entry.progress = msg.progress
			}
			entry.inWatch = msg.inWatch
			m.putPreviewCache(msg.providerID, msg.mediaID, entry)
		}
		if msg.providerID != m.detProvider || msg.mediaID != m.details.ID {
			return m, nil
		}
		if msg.progress != nil {
			m.epProgress = msg.progress
		}
		m.inWatchlist = msg.inWatch
		if computed := findNextEpisodeFromProgress(m.episodes, m.epProgress); computed != nil {
			m.nextEpisode = computed
		}
		return m, nil

	case watchlistToggledMsg:
		if msg.err != nil {
			return m, m.setStatus("Watchlist error: " + msg.err.Error())
		}
		if entry, ok := m.getPreviewCache(msg.providerID, msg.mediaID); ok {
			entry.inWatch = msg.inWatch
			m.putPreviewCache(msg.providerID, msg.mediaID, entry)
		}
		if msg.providerID == m.detProvider && msg.mediaID == m.details.ID {
			m.inWatchlist = msg.inWatch
		}
		msgTxt := m.tr("Removed from Watchlist", "Dihapus dari Watchlist")
		if msg.inWatch {
			msgTxt = m.tr("Added to Watchlist", "Ditambahkan ke Watchlist")
		}
		return m, tea.Batch(m.setStatus(msgTxt), m.cmdLoadLibrary())

	case libraryDeletedMsg:
		if msg.err != nil {
			return m, m.setStatus(m.tr("Failed to remove item: ", "Gagal hapus item: ") + msg.err.Error())
		}
		if msg.subTab == libWatchlist {
			if entry, ok := m.getPreviewCache(msg.providerID, msg.mediaID); ok {
				entry.inWatch = false
				m.putPreviewCache(msg.providerID, msg.mediaID, entry)
			}
			if msg.providerID == m.detProvider && msg.mediaID == m.details.ID {
				m.inWatchlist = false
			}
		} else if msg.subTab == libHistory {
			delete(m.previewCache, previewCacheKey(msg.providerID, msg.mediaID))
		}
		return m, tea.Batch(m.setStatus(m.tr("Removed from ", "Dihapus dari ")+msg.label), m.cmdLoadLibrary())

	case libraryLoadedMsg:
		if msg.err != nil {
			return m, m.setStatus("Library error: " + msg.err.Error())
		}
		m.historyItems = mergeWatchHistory(msg.continueWatching, msg.history)
		m.watchlist = msg.watchlist
		if cnt := m.currentLibCount(); cnt == 0 {
			m.libCursor = 0
		} else if m.libCursor >= cnt {
			m.libCursor = cnt - 1
		}
		m.syncViewports()
		if m.activeTab == TabLibrary {
			return m, m.scheduleMasterPreview(false)
		}
		return m, nil

	case tea.MouseMsg:
		if msg.Action == tea.MouseActionMotion {
			return m, nil
		}
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) canForceStop() bool {
	return m.loading || m.loadCancel != nil || (m.playing && m.activeIPC == nil)
}

func (m *Model) forceStopLoading() tea.Cmd {
	hadOp := m.canForceStop() || m.playCancel != nil || m.pendingOpen.active
	wasStreamModalLoading := m.streamAggregating || m.streamLoading
	if m.loadCancel != nil {
		m.loadCancel()
		m.loadCancel = nil
	}
	m.loadSeq++
	if m.playCancel != nil {
		m.playCancel()
		m.playCancel = nil
	}
	m.playSeq++
	m.loading = false
	m.playing = false
	m.playingHardsub = false
	m.activeIPC = nil
	m.streamAggregating = false
	m.streamLoading = false
	m.playLoad = playLoadState{}
	if m.modal == modalPlayLoading || (m.modal == modalStreams && (wasStreamModalLoading || len(m.streamAllSources) == 0)) {
		m.modal = modalNone
		m.streamServerExpanded = false
	}
	m.pendingOpen = pendingOpenState{}
	m.homeSeq++
	m.searchSeq++
	m.previewSeq++
	if !hadOp {
		return nil
	}
	return m.setStatus(m.tr("Stopped stream loading", "Loading stream dihentikan"))
}

func (m *Model) cancelPlayLoading() tea.Cmd {
	if m.playCancel != nil {
		m.playCancel()
		m.playCancel = nil
	}
	m.playSeq++
	m.playing = false
	m.playingHardsub = false
	m.loading = false
	m.activeIPC = nil
	m.playLoad = playLoadState{}
	if m.modal == modalPlayLoading {
		m.modal = modalNone
	}
	return m.setStatus(m.tr("Playback cancelled", "Pemutaran dibatalkan"))
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if key.Matches(msg, m.keys.Quit) {
		if m.quitArmed {
			return m, tea.Quit
		}
		m.quitArmed = true
		m.quitSeq++
		return m, tea.Batch(
			m.setStatus(m.tr("Press Ctrl+C again to quit", "Tekan Ctrl+C lagi untuk keluar")),
			m.cmdExpireQuitConfirm(m.quitSeq, 3*time.Second),
		)
	}
	if m.quitArmed {
		m.quitArmed = false
	}

	if m.modal != modalNone {
		return m.handleModalKey(msg)
	}
	if m.searchEditing {
		return m.handleSearchInputKey(msg)
	}

	switch {
	case key.Matches(msg, m.keys.ForceStop):
		if m.canForceStop() {
			return m, m.forceStopLoading()
		}
		return m, nil
	case key.Matches(msg, m.keys.Help):
		m.modalVP.offset = 0
		m.modal = modalHelp
		return m, nil
	case key.Matches(msg, m.keys.Subtitles), msg.String() == "s" && m.activeTab != TabRepos && m.activeTab != TabSettings:
		if m.subtitlesHidden() {
			return m, nil
		}
		return m, m.openSubtitlesModal(modalNone, false)
	case key.Matches(msg, m.keys.Logs):
		m.logs = collectLogs(m.deps.Plugins)
		m.modalVP.offset = 0
		m.modal = modalLogs
		return m, nil
	case key.Matches(msg, m.keys.MouseToggle):
		return m, m.toggleMousePreference()
	case key.Matches(msg, m.keys.Copy):
		return m, m.copyFocusedText()
	case key.Matches(msg, m.keys.Back):
		if m.canForceStop() {
			return m, m.forceStopLoading()
		}
		m.pendingOpen = pendingOpenState{}
		if m.focus == focusDetail {
			m.focus = focusMaster
			return m, nil
		}
		if m.activeTab != TabHome {
			return m, m.switchTab(TabHome)
		}
		return m, m.setStatus(m.tr("At Home (Ctrl+C twice to quit)", "Di Home (tekan Ctrl+C 2x untuk keluar)"))
	case key.Matches(msg, m.keys.TabHome):
		return m, m.switchTab(TabHome)
	case key.Matches(msg, m.keys.TabSearch):
		return m, m.switchTab(TabSearch)
	case key.Matches(msg, m.keys.TabLibrary):
		return m, m.switchTab(TabLibrary)
	case key.Matches(msg, m.keys.TabRepos):
		return m, m.switchTab(TabRepos)
	case key.Matches(msg, m.keys.TabSettings):
		return m, m.switchTab(TabSettings)
	case key.Matches(msg, m.keys.Search):
		m.pendingOpen = pendingOpenState{}
		m.activeTab = TabSearch
		m.focus = focusMaster
		m.searchEditing = true
		m.searchInput.Focus()
		return m, tea.Batch(textinput.Blink, m.scheduleMasterPreview(false))
	case key.Matches(msg, m.keys.NextPane):
		if m.focus == focusMaster {
			m.focus = focusDetail
		} else {
			m.focus = focusMaster
		}
		return m, nil
	case key.Matches(msg, m.keys.PrevPane):
		if m.focus == focusDetail {
			m.focus = focusMaster
		} else {
			m.focus = focusDetail
		}
		return m, nil
	}

	if m.focus == focusDetail {
		return m.handleDetailKey(msg)
	}

	switch m.activeTab {
	case TabHome:
		return m.handleHomeKey(msg)
	case TabSearch:
		return m.handleSearchKey(msg)
	case TabLibrary:
		return m.handleLibraryKey(msg)
	case TabRepos:
		return m.handleReposKey(msg)
	case TabSettings:
		return m.handleSettingsMasterKey(msg)
	}
	return m, nil
}

func (m *Model) switchTab(tab Tab) tea.Cmd {
	m.pendingOpen = pendingOpenState{}
	m.activeTab = tab
	m.focus = focusMaster
	switch tab {
	case TabLibrary:
		return tea.Batch(m.cmdLoadLibrary(), m.scheduleMasterPreview(false))
	case TabRepos:
		m.clearDetail()
		return m.cmdSyncRepos()
	case TabSettings:
		m.clearDetail()
		var cmds []tea.Cmd
		if !m.mpvProbing {
			m.mpvProbeSeq++
			m.mpvProbing = true
			cmds = append(cmds, m.cmdProbeMpv(m.mpvProbeSeq))
		}
		if settingsCategoryID(m.settingsCatCursor) == catAboutDiag && !m.diagLoading {
			m.diagLoading = true
			cmds = append(cmds, m.cmdRunDiagnostics())
		}
		return tea.Batch(cmds...)
	default:
		return m.scheduleMasterPreview(false)
	}
}

func (m *Model) handleModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.modal == modalPlayLoading {
		switch msg.String() {
		case "esc", "backspace", "enter", "x", "c":
			return m, m.cancelPlayLoading()
		}
		return m, nil
	}
	if key.Matches(msg, m.keys.Copy) && m.modal == modalStreams {
		return m, m.copyFocusedText()
	}
	if m.modal == modalAddRepo {
		switch msg.String() {
		case "esc":
			m.modal = modalNone
			m.repoInput.Blur()
			return m, nil
		case "enter":
			url := strings.TrimSpace(m.repoInput.Value())
			m.modal = modalNone
			m.repoInput.Blur()
			if url == "" {
				return m, nil
			}
			m.loading = true
			return m, tea.Batch(m.setStatus(m.tr("Fetching repo/addon...", "Mengambil repo/addon...")), m.cmdAddRepo(url))
		}
		var cmd tea.Cmd
		m.repoInput, cmd = m.repoInput.Update(msg)
		return m, cmd
	}

	if m.modal == modalLocalSub {
		switch msg.String() {
		case "esc":
			m.modal = modalSubtitles
			m.subInput.Blur()
			return m, nil
		case "enter":
			rawPath := strings.TrimSpace(m.subInput.Value())
			rawPath = strings.Trim(rawPath, `"'`)
			m.subInput.Blur()
			m.modal = modalSubtitles
			if rawPath == "" {
				return m, nil
			}
			tr := domain.SubtitleTrack{
				URL:       rawPath,
				LocalPath: rawPath,
				Lang:      "id",
				Label:     filepath.Base(rawPath),
				Source:    "Local",
			}
			m.subTracks = append([]domain.SubtitleTrack{tr}, m.subTracks...)
			m.subCursor = 0
			m.subSelectedKey = subtitleTrackKey(tr)
			m.syncModalViewport(len(m.subTracks), m.subCursor)
			if m.activeIPC != nil {
				m.subLoading = true
				return m, tea.Batch(m.setStatus(m.tr("Injecting local subtitle into mpv...", "Menyuntikkan subtitle lokal ke mpv...")), m.cmdPrepareAndInjectSubtitle(tr, m.activeIPC))
			}
			return m, m.setStatus(m.tr("Local subtitle added: ", "Subtitle lokal ditambahkan: ") + sanitizeLine(tr.Label))
		}
		var cmd tea.Cmd
		m.subInput, cmd = m.subInput.Update(msg)
		return m, cmd
	}

	if m.modal == modalStreams {
		return m.handleStreamModalKey(msg)
	}
	if m.modal == modalSettingEdit {
		return m.handleSettingEditModalKey(msg)
	}
	if m.modal == modalConfirm {
		return m.handleConfirmModalKey(msg)
	}

	if m.modal == modalSubtitles {
		switch {
		case key.Matches(msg, m.keys.Back):
			m.modal = m.subReturnModal
			return m, nil
		case key.Matches(msg, m.keys.Up):
			if m.subCursor > 0 {
				m.subCursor--
				m.syncModalViewport(len(m.subTracks), m.subCursor)
			}
		case key.Matches(msg, m.keys.Down):
			if m.subCursor < len(m.subTracks)-1 {
				m.subCursor++
				m.syncModalViewport(len(m.subTracks), m.subCursor)
			}
		case msg.String() == "r":
			return m, m.openSubtitlesModal(m.subReturnModal, true)
		case msg.String() == "l":
			m.subInput.SetValue("")
			m.subInput.Focus()
			m.modal = modalLocalSub
			return m, textinput.Blink
		case key.Matches(msg, m.keys.Select):
			return m, m.applySelectedSubtitle()
		}
		return m, nil
	}

	if key.Matches(msg, m.keys.Back) {
		m.modal = modalNone
		return m, nil
	}

	switch m.modal {
	case modalRepoPlugins:
		if m.pendingRepoMF == nil {
			m.modal = modalNone
			return m, nil
		}
		switch {
		case key.Matches(msg, m.keys.Up):
			if m.repoPlgCursor > 0 {
				m.repoPlgCursor--
				m.syncModalViewport(len(m.pendingRepoMF.Plugins), m.repoPlgCursor)
			}
		case key.Matches(msg, m.keys.Down):
			if m.repoPlgCursor < len(m.pendingRepoMF.Plugins)-1 {
				m.repoPlgCursor++
				m.syncModalViewport(len(m.pendingRepoMF.Plugins), m.repoPlgCursor)
			}
		case key.Matches(msg, m.keys.Select):
			if m.repoPlgCursor >= 0 && m.repoPlgCursor < len(m.pendingRepoMF.Plugins) {
				entry := m.pendingRepoMF.Plugins[m.repoPlgCursor]
				m.loading = true
				return m, tea.Batch(m.setStatus(m.tr("Installing ", "Menginstall ")+sanitizeLine(entry.Name)+"..."), m.cmdInstallPlugin(m.pendingRepoURL, entry))
			}
		}
	case modalLogs:
		listH := max(1, min(m.height, max(6, m.height-4))-6)
		switch {
		case key.Matches(msg, m.keys.Up), key.Matches(msg, m.keys.PageUp):
			m.modalVP.ScrollBy(-1, len(m.logs), listH)
		case key.Matches(msg, m.keys.Down), key.Matches(msg, m.keys.PageDown):
			m.modalVP.ScrollBy(1, len(m.logs), listH)
		}
	case modalHelp:
		listH := max(1, min(m.height, max(6, m.height-4))-6)
		switch {
		case key.Matches(msg, m.keys.Up), key.Matches(msg, m.keys.PageUp):
			m.modalVP.ScrollBy(-1, 6, listH)
		case key.Matches(msg, m.keys.Down), key.Matches(msg, m.keys.PageDown):
			m.modalVP.ScrollBy(1, 6, listH)
		}
	}
	return m, nil
}

func (m *Model) handleSearchInputKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.searchEditing = false
		m.searchInput.Blur()
		return m, nil
	case "enter":
		q := strings.TrimSpace(m.searchInput.Value())
		m.searchEditing = false
		m.searchInput.Blur()
		if q == "" {
			return m, nil
		}
		m.searchSeq++
		m.loading = true
		return m, tea.Batch(m.setStatus(m.tr("Searching across active plugins...", "Mencari paralel ke seluruh plugin aktif...")), m.cmdGlobalSearch(q, m.searchSeq))
	}
	var cmd tea.Cmd
	m.searchInput, cmd = m.searchInput.Update(msg)
	return m, cmd
}

func (m *Model) switchProvider(delta int) tea.Cmd {
	if len(m.providers) == 0 {
		return nil
	}
	n := len(m.providers)
	m.providerCursor = ((m.providerCursor+delta)%n + n) % n
	p := m.providers[m.providerCursor]
	m.activeProviderID = p.Manifest().ID
	m.homeItems = nil
	m.homeNextPage = ""
	m.homeCursor = 0
	m.homeVP.offset = 0
	m.clearDetail()
	if !p.Manifest().Capabilities.Home {
		m.loading = false
		return m.setStatus(sanitizeLine(p.Manifest().Name) + m.tr(" supports Search (/) only", " hanya mendukung Search (/)"))
	}
	m.homeSeq++
	m.loading = true
	return m.cmdLoadHome(m.activeProviderID, "1", false, m.homeSeq)
}

func (m *Model) handleHomeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.SwitchProviderPrev):
		return m, m.switchProvider(-1)
	case key.Matches(msg, m.keys.SwitchProviderNext):
		return m, m.switchProvider(1)
	case key.Matches(msg, m.keys.Right):
		m.focus = focusDetail
		return m, nil
	case key.Matches(msg, m.keys.Up):
		if m.homeCursor > 0 {
			m.homeCursor--
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.Down):
		maxIdx := len(m.homeItems) - 1
		if m.homeNextPage != "" {
			maxIdx = len(m.homeItems)
		}
		if m.homeCursor < maxIdx {
			m.homeCursor++
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.NextPage), key.Matches(msg, m.keys.NextEp):
		if len(m.providers) > 0 && m.homeNextPage != "" {
			m.homeSeq++
			m.loading = true
			return m, m.cmdLoadHome(m.activeProviderID, m.homeNextPage, true, m.homeSeq)
		}
	case key.Matches(msg, m.keys.Select):
		if len(m.providers) == 0 {
			m.activeTab = TabRepos
			m.clearDetail()
			return m, m.cmdSyncRepos()
		}
		if m.homeNextPage != "" && m.homeCursor == len(m.homeItems) {
			m.homeSeq++
			m.loading = true
			return m, m.cmdLoadHome(m.activeProviderID, m.homeNextPage, true, m.homeSeq)
		}
		if m.homeCursor >= 0 && m.homeCursor < len(m.homeItems) {
			it := m.homeItems[m.homeCursor]
			return m, m.openCatalogItem(it.ProviderID, it.ID, summaryToDetails(it))
		}
	}
	return m, nil
}

func (m *Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Right):
		m.focus = focusDetail
		return m, nil
	case key.Matches(msg, m.keys.Up):
		if m.searchCursor > 0 {
			m.searchCursor--
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.Down):
		if m.searchCursor < len(m.flatSearchItems)-1 {
			m.searchCursor++
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.Select):
		if m.searchCursor >= 0 && m.searchCursor < len(m.flatSearchItems) {
			row := m.flatSearchItems[m.searchCursor]
			return m, m.openCatalogItem(row.item.ProviderID, row.item.ID, summaryToDetails(row.item))
		}
	}
	return m, nil
}

func (m *Model) handleLibraryKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Left), key.Matches(msg, m.keys.Right):
		m.libTab = (m.libTab + 1) % 2
		m.libCursor = 0
		m.libVP.offset = 0
		return m, m.scheduleMasterPreview(true)
	case key.Matches(msg, m.keys.Up):
		if m.libCursor > 0 {
			m.libCursor--
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.Down):
		maxIdx := m.currentLibCount() - 1
		if m.libCursor < maxIdx {
			m.libCursor++
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		}
	case key.Matches(msg, m.keys.Delete):
		return m, m.triggerDeleteLibraryItem()
	case key.Matches(msg, m.keys.Select):
		return m, m.handleLibraryEnter()
	}
	return m, nil
}

func (m *Model) handleLibraryEnter() tea.Cmd {
	switch m.libTab {
	case libHistory:
		if m.libCursor >= len(m.historyItems) {
			return nil
		}
		h := m.historyItems[m.libCursor]
		var seed *domain.ProgressEntry
		if h.PositionSec > 0 && (h.DurationSec <= 0 || h.PositionSec/h.DurationSec < 0.90) {
			seed = &domain.ProgressEntry{
				ProviderID:   h.ProviderID,
				MediaID:      h.MediaID,
				EpisodeID:    h.EpisodeID,
				EpisodeTitle: h.EpisodeTitle,
				SeasonNum:    h.SeasonNum,
				EpisodeNum:   h.EpisodeNum,
				PositionSec:  h.PositionSec,
				DurationSec:  h.DurationSec,
				Item:         h.Item,
			}
		}
		return m.openLibraryEpisode(h.ProviderID, h.MediaID, h.EpisodeID, h.EpisodeTitle, h.SeasonNum, h.EpisodeNum, h.Item, seed)

	case libWatchlist:
		if m.libCursor >= len(m.watchlist) {
			return nil
		}
		w := m.watchlist[m.libCursor]
		if !m.hasProvider(w.ProviderID) {
			return m.setStatus(fmt.Sprintf(m.tr("Source %q is inactive or missing", "Sumber %q tidak aktif atau hilang"), w.ProviderID))
		}
		return m.openCatalogItem(w.ProviderID, w.MediaID, snapshotToDetails(w.Item))
	}
	return nil
}

func (m *Model) openLibraryEpisode(providerID, mediaID, epID, epTitle string, seasonNum, epNum int, item domain.ItemSnapshot, seed *domain.ProgressEntry) tea.Cmd {
	if !m.hasProvider(providerID) {
		return m.setStatus(fmt.Sprintf(m.tr("Source %q is inactive or missing", "Sumber %q tidak aktif atau hilang"), providerID))
	}
	if m.playing {
		return m.setStatus(m.tr("Playback is still active; wait or close mpv first", "Pemutaran masih aktif; tunggu atau tutup mpv lebih dulu"))
	}
	cached, hasCache := m.getPreviewCache(providerID, mediaID)
	if hasCache {
		m.hydrateDetail(providerID, cached)
		copied := make(map[string]domain.ProgressEntry, len(m.epProgress)+1)
		for k, v := range m.epProgress {
			copied[k] = v
		}
		m.epProgress = copied
	} else if m.detProvider != providerID || m.details.ID != mediaID {
		m.detProvider = providerID
		m.details = snapshotToDetails(item)
		m.episodes = nil
		m.epNextPage = ""
		m.nextEpisode = nil
		m.epProgress = make(map[string]domain.ProgressEntry)
	} else if m.epProgress == nil {
		m.epProgress = make(map[string]domain.ProgressEntry)
	}
	if seed != nil {
		m.epProgress[epID] = *seed
	}
	ep := domain.Episode{
		EpisodeKey: epID,
		Title:      epTitle,
		SeasonNum:  seasonNum,
		EpisodeNum: epNum,
	}
	for _, existing := range m.episodes {
		if existing.EpisodeKey == epID {
			ep = existing
			break
		}
	}
	streamCmd := m.startStreamLoad(ep)
	if !hasCache {
		return tea.Batch(streamCmd, m.cmdLoadDetails(providerID, mediaID, m.previewSeq, false))
	}
	return streamCmd
}

func (m *Model) triggerDeleteLibraryItem() tea.Cmd {
	switch m.libTab {
	case libHistory:
		if m.libCursor >= 0 && m.libCursor < len(m.historyItems) {
			h := m.historyItems[m.libCursor]
			return m.cmdDeleteWatchEntry(h.ProviderID, h.MediaID, h.EpisodeID)
		}
	case libWatchlist:
		if m.libCursor >= 0 && m.libCursor < len(m.watchlist) {
			w := m.watchlist[m.libCursor]
			return m.cmdRemoveWatchlist(w.ProviderID, w.MediaID)
		}
	}
	return nil
}

func (m *Model) handleReposKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rows := m.reposRows()
	switch {
	case key.Matches(msg, m.keys.Right):
		m.focus = focusDetail
	case key.Matches(msg, m.keys.AddRepo):
		m.repoInput.SetValue("")
		m.repoInput.Focus()
		m.modal = modalAddRepo
		return m, textinput.Blink
	case key.Matches(msg, m.keys.UpdateAll):
		m.loading = true
		return m, tea.Batch(m.setStatus(m.tr("Syncing repos & addons...", "Menyinkronkan repo & addon...")), m.cmdSyncRemoteRepos())
	case key.Matches(msg, m.keys.Up):
		if m.repoCursor > 0 {
			m.repoCursor--
			m.repoDetailCursor = 0
			m.repoDetailVP.offset = 0
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Down):
		if m.repoCursor < len(rows)-1 {
			m.repoCursor++
			m.repoDetailCursor = 0
			m.repoDetailVP.offset = 0
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Toggle):
		return m, m.triggerRepoRowAction(true)
	case key.Matches(msg, m.keys.Delete):
		return m, m.triggerDeleteRepoRow()
	case key.Matches(msg, m.keys.Select):
		return m, m.triggerRepoRowAction(false)
	}
	return m, nil
}

func (m *Model) triggerDeleteRepoRow() tea.Cmd {
	rows := m.reposRows()
	if m.repoCursor < 0 || m.repoCursor >= len(rows) {
		return nil
	}
	r := rows[m.repoCursor]
	if r.isRepo && r.repoIdx < len(m.repos) {
		rep := m.repos[r.repoIdx]
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Removing repository...", "Menghapus repository...")), m.cmdDeleteRepo(rep.URL, rep.Name))
	}
	if !r.isRepo && r.pluginIdx < len(m.pluginStates) {
		st := m.pluginStates[r.pluginIdx]
		if st.IsLocal {
			return m.setStatus(m.tr("Local plugins can only be deleted from folder plugins/local", "Plugin lokal hanya bisa dihapus dari folder plugins/local"))
		}
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Removing plugin/addon...", "Menghapus plugin/addon...")), m.cmdRemovePlugin(st.ID, st.Name))
	}
	return nil
}

func (m *Model) triggerRepoRowAction(fromToggle bool) tea.Cmd {
	rows := m.reposRows()
	if m.repoCursor < 0 || m.repoCursor >= len(rows) {
		return nil
	}
	r := rows[m.repoCursor]
	if r.isRepo {
		m.focus = focusDetail
		m.syncViewports()
		if fromToggle {
			return m.setStatus(m.tr("Select a plugin on the right to install or toggle", "Pilih plugin di panel kanan untuk pasang atau toggle"))
		}
		return nil
	}
	st := m.pluginStates[r.pluginIdx]
	if st.IsLocal {
		return m.setStatus(m.tr("Local plugin is auto-enabled from the local folder", "Plugin lokal diaktifkan otomatis dari folder local"))
	}
	m.loading = true
	return m.cmdSetPluginEnabled(st.ID, !st.Enabled)
}

func (m *Model) triggerRepoDetailPluginAction(fromToggle bool) tea.Cmd {
	r := m.selectedRepoRecord()
	if r == nil {
		return m.triggerRepoRowAction(fromToggle)
	}
	items := m.repoDetailPlugins(*r)
	if len(items) == 0 || m.repoDetailCursor < 0 || m.repoDetailCursor >= len(items) {
		return nil
	}
	it := items[m.repoDetailCursor]
	if !it.installed || (!fromToggle && it.updateAvail) {
		m.loading = true
		verb := m.tr("Installing ", "Memasang ")
		if it.updateAvail {
			verb = m.tr("Updating ", "Memperbarui ")
		}
		return tea.Batch(m.setStatus(verb+sanitizeLine(it.entry.Name)+"..."), m.cmdInstallPlugin(r.URL, it.entry))
	}
	if it.state.IsLocal {
		return m.setStatus(m.tr("Local plugin is auto-enabled from the local folder", "Plugin lokal diaktifkan otomatis dari folder local"))
	}
	m.loading = true
	return m.cmdSetPluginEnabled(it.state.ID, !it.state.Enabled)
}

func (m *Model) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.activeTab == TabSettings {
		return m.handleSettingsDetailKey(msg)
	}
	if key.Matches(msg, m.keys.Left) {
		m.focus = focusMaster
		return m, nil
	}
	if m.activeTab == TabRepos {
		repoSel := m.selectedRepoRecord()
		switch {
		case key.Matches(msg, m.keys.Up):
			if repoSel != nil && m.repoDetailCursor > 0 {
				m.repoDetailCursor--
				m.syncViewports()
			}
		case key.Matches(msg, m.keys.Down):
			if repoSel != nil {
				items := m.repoDetailPlugins(*repoSel)
				if m.repoDetailCursor < len(items)-1 {
					m.repoDetailCursor++
					m.syncViewports()
				}
			}
		case key.Matches(msg, m.keys.AddRepo):
			m.repoInput.SetValue("")
			m.repoInput.Focus()
			m.modal = modalAddRepo
			return m, textinput.Blink
		case key.Matches(msg, m.keys.UpdateAll):
			m.loading = true
			return m, tea.Batch(m.setStatus(m.tr("Syncing repos & addons...", "Menyinkronkan repo & addon...")), m.cmdSyncRemoteRepos())
		case key.Matches(msg, m.keys.Toggle):
			if repoSel != nil {
				return m, m.triggerRepoDetailPluginAction(true)
			}
			return m, m.triggerRepoRowAction(true)
		case key.Matches(msg, m.keys.Delete):
			if repoSel != nil {
				return m, m.setStatus(m.tr("Repository plugins can only be enabled/disabled; delete the repository on the left to remove them", "Plugin dalam repo hanya bisa aktif/nonaktif; hapus repo di panel kiri untuk menghapusnya"))
			}
			return m, m.triggerDeleteRepoRow()
		case key.Matches(msg, m.keys.Select):
			if repoSel != nil {
				return m, m.triggerRepoDetailPluginAction(false)
			}
			return m, m.triggerRepoRowAction(false)
		}
		return m, nil
	}

	switch {
	case key.Matches(msg, m.keys.PageUp):
		if m.synopsisOffset > 0 {
			m.synopsisOffset--
		}
	case key.Matches(msg, m.keys.PageDown):
		m.synopsisOffset++
	case key.Matches(msg, m.keys.Up):
		if m.epCursor > 0 {
			m.epCursor--
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Down):
		if m.epCursor < len(m.episodes)-1 {
			m.epCursor++
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Watchlist):
		return m, m.triggerToggleWatchlist()
	case key.Matches(msg, m.keys.Delete):
		if m.activeTab == TabLibrary {
			return m, m.triggerDeleteLibraryItem()
		}
	case key.Matches(msg, m.keys.NextPage):
		if m.epNextPage != "" && m.detProvider != "" && m.details.ID != "" {
			m.loading = true
			return m, m.cmdLoadMoreEpisodes(m.detProvider, m.details.ID, m.epNextPage)
		}
	case key.Matches(msg, m.keys.NextEp):
		if m.nextEpisode != nil {
			ep := *m.nextEpisode
			return m, m.startStreamLoad(ep)
		}
		if m.epNextPage != "" && m.detProvider != "" && m.details.ID != "" {
			m.loading = true
			return m, m.cmdLoadMoreEpisodes(m.detProvider, m.details.ID, m.epNextPage)
		}
	case key.Matches(msg, m.keys.Select):
		return m, m.triggerDetailPlay()
	}
	return m, nil
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	frame := buildLayoutFrame(m)

	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		delta := -1
		if msg.Button == tea.MouseButtonWheelDown {
			delta = 1
		}
		return m, m.handleMouseWheel(frame, msg.X, msg.Y, delta)
	}

	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}

	if m.modal != modalNone {
		for _, h := range frame.hits {
			if h.kind == hitStreamModeTab && m.modal == modalStreams && h.bounds.contains(msg.X, msg.Y) {
				m.setStreamMode(streamFilterMode(h.index))
				return m, nil
			}
			if h.kind == hitStreamAudioTab && m.modal == modalStreams && h.bounds.contains(msg.X, msg.Y) {
				m.setStreamAudioMode(streamAudioFilter(h.index))
				return m, nil
			}
			if m.modal == modalPlayLoading && h.kind == hitPlayCancel && h.bounds.contains(msg.X, msg.Y) {
				return m, m.cancelPlayLoading()
			}
			if m.modal == modalConfirm && h.bounds.contains(msg.X, msg.Y) {
				switch h.kind {
				case hitConfirmPrimary:
					return m, m.executeConfirmAction(false)
				case hitConfirmSecondary:
					return m, m.executeConfirmAction(true)
				case hitConfirmCancel:
					m.modal = modalNone
					m.confirmState = confirmPromptState{}
					return m, nil
				}
			}
			if h.kind == hitModalRow && h.bounds.contains(msg.X, msg.Y) {
				switch m.modal {
				case modalStreams:
					if m.streamServerExpanded {
						m.streamServerCursor = h.index
					} else {
						m.streamTierCursor = h.index
						m.streamServerCursor = 0
					}
					return m.confirmStreamSelection()
				case modalSubtitles:
					if h.index >= 0 && h.index < len(m.subTracks) {
						m.subCursor = h.index
						return m, m.applySelectedSubtitle()
					}
				case modalRepoPlugins:
					if m.pendingRepoMF != nil && h.index >= 0 && h.index < len(m.pendingRepoMF.Plugins) {
						m.repoPlgCursor = h.index
						entry := m.pendingRepoMF.Plugins[h.index]
						m.loading = true
						return m, tea.Batch(m.setStatus(m.tr("Installing ", "Menginstall ")+sanitizeLine(entry.Name)+"..."), m.cmdInstallPlugin(m.pendingRepoURL, entry))
					}
				}
				return m, nil
			}
		}
		if !frame.modalRect.contains(msg.X, msg.Y) {
			if m.modal == modalPlayLoading {
				return m, nil
			}
			if m.modal == modalStreams && (m.streamAggregating || m.streamLoading || m.loadCancel != nil) {
				if m.loadCancel != nil {
					m.loadCancel()
					m.loadCancel = nil
				}
				m.loadSeq++
				m.streamAggregating = false
				m.streamLoading = false
				m.loading = false
			}
			m.modal = modalNone
			m.streamServerExpanded = false
			m.repoInput.Blur()
		}
		return m, nil
	}

	// Hit-test specific targets before falling back to hitDetailPane.
	for _, h := range frame.hits {
		if h.kind == hitDetailPane || !h.bounds.contains(msg.X, msg.Y) {
			continue
		}
		switch h.kind {
		case hitTab:
			m.searchEditing = false
			m.searchInput.Blur()
			return m, m.switchTab(Tab(h.index))
		case hitProviderPrev:
			return m, m.switchProvider(-1)
		case hitProviderNext:
			return m, m.switchProvider(1)
		case hitSearchInput:
			m.activeTab = TabSearch
			m.focus = focusMaster
			m.searchEditing = true
			m.searchInput.Focus()
			return m, tea.Batch(textinput.Blink, m.scheduleMasterPreview(false))
		case hitLibSubTab:
			if h.index >= 0 && h.index <= int(libWatchlist) {
				m.focus = focusMaster
				m.libTab = librarySubTab(h.index)
				m.libCursor = 0
				m.libVP.offset = 0
				return m, m.scheduleMasterPreview(true)
			}
		case hitMasterNextPage:
			if m.activeTab == TabHome && len(m.providers) > 0 && m.homeNextPage != "" {
				m.homeSeq++
				m.loading = true
				return m, m.cmdLoadHome(m.activeProviderID, m.homeNextPage, true, m.homeSeq)
			}
		case hitMasterRow:
			m.focus = focusMaster
			m.setMasterCursor(h.index)
			m.syncViewports()
			return m, m.scheduleMasterPreview(true)
		case hitDetailBtnPlay:
			m.focus = focusDetail
			return m, m.triggerDetailPlay()
		case hitDetailBtnWatchlist:
			m.focus = focusDetail
			return m, m.triggerToggleWatchlist()
		case hitDetailBtnNextEp:
			m.focus = focusDetail
			if m.nextEpisode != nil {
				return m, m.startStreamLoad(*m.nextEpisode)
			}
		case hitDetailBtnMoreEps:
			m.focus = focusDetail
			if m.epNextPage != "" && m.detProvider != "" && m.details.ID != "" {
				m.loading = true
				return m, m.cmdLoadMoreEpisodes(m.detProvider, m.details.ID, m.epNextPage)
			}
		case hitDetailBtnDelete:
			if m.activeTab == TabLibrary {
				return m, m.triggerDeleteLibraryItem()
			}
		case hitDetailBtnSubtitles:
			if m.subtitlesHidden() {
				return m, nil
			}
			m.focus = focusDetail
			return m, m.openSubtitlesModal(modalNone, false)
		case hitDetailBtnRepoAdd:
			m.repoInput.SetValue("")
			m.repoInput.Focus()
			m.modal = modalAddRepo
			return m, textinput.Blink
		case hitDetailBtnRepoSync:
			m.loading = true
			return m, tea.Batch(m.setStatus(m.tr("Syncing repos & addons...", "Menyinkronkan repo & addon...")), m.cmdSyncRemoteRepos())
		case hitDetailBtnRepoLogs:
			m.logs = collectLogs(m.deps.Plugins)
			m.modalVP.offset = 0
			m.modal = modalLogs
			return m, nil
		case hitDetailBtnRepoToggle:
			return m, m.triggerRepoRowAction(true)
		case hitDetailBtnRepoDelete:
			return m, m.triggerDeleteRepoRow()
		case hitDetailRepoPlugin:
			if m.focus == focusDetail && m.repoDetailCursor == h.index {
				return m, m.triggerRepoDetailPluginAction(false)
			}
			m.focus = focusDetail
			m.repoDetailCursor = h.index
			m.syncViewports()
			return m, nil
		case hitSettingItem:
			m.focus = focusDetail
			m.settingsItemCursor = h.index
			m.syncViewports()
			return m, m.activateSelectedSetting()
		case hitDetailEpisode:
			m.focus = focusDetail
			if h.index >= 0 && h.index < len(m.episodes) {
				m.epCursor = h.index
				m.syncViewports()
			}
			return m, nil
		}
	}

	if frame.detailRect.contains(msg.X, msg.Y) {
		m.focus = focusDetail
	}
	return m, nil
}

func (m *Model) handleMouseWheel(frame layoutFrame, x, y, delta int) tea.Cmd {
	if m.modal != modalNone && frame.modalRect.contains(x, y) {
		listH := max(1, min(m.height, max(6, m.height-4))-6)
		switch m.modal {
		case modalStreams:
			m.modalVP.ScrollBy(delta, m.streamModalRowsCount(), max(1, listH-1))
		case modalSubtitles:
			m.modalVP.ScrollBy(delta, len(m.subTracks), listH)
		case modalRepoPlugins:
			if m.pendingRepoMF != nil {
				m.modalVP.ScrollBy(delta, len(m.pendingRepoMF.Plugins), listH)
			}
		case modalLogs:
			m.modalVP.ScrollBy(delta, len(m.logs), listH)
		case modalHelp:
			m.modalVP.ScrollBy(delta, 6, listH)
		}
		return nil
	}

	if frame.masterRect.contains(x, y) {
		listH := max(1, frame.masterRect.h-3)
		switch m.activeTab {
		case TabHome:
			total := len(m.homeItems)
			if m.homeNextPage != "" {
				total++
			}
			m.homeVP.ScrollBy(delta, total, listH)
		case TabSearch:
			vRows, _, _ := m.buildSearchVisualRows(max(1, frame.masterRect.w-4))
			m.searchVP.ScrollBy(delta, len(vRows), listH)
		case TabLibrary:
			m.libVP.ScrollBy(delta, m.currentLibCount(), listH)
		case TabRepos:
			total := len(m.reposRows()) + 2
			m.reposVP.ScrollBy(delta, total, max(1, frame.masterRect.h-2))
		case TabSettings:
			m.settingsCatVP.ScrollBy(delta, len(m.settingsCategories()), max(1, frame.masterRect.h-2))
		}
		return nil
	}

	if frame.detailRect.contains(x, y) && m.activeTab == TabSettings {
		items := m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))
		m.settingsItemVP.ScrollBy(delta, len(items), max(1, frame.detailRect.h-3))
		return nil
	}
	if frame.detailRect.contains(x, y) && m.activeTab == TabRepos {
		if r := m.selectedRepoRecord(); r != nil {
			items := m.repoDetailPlugins(*r)
			m.repoDetailVP.ScrollBy(delta, len(items), max(1, frame.detailRect.h-7))
		}
		return nil
	}
	if frame.detailRect.contains(x, y) && m.activeTab != TabRepos {
		epH := max(1, frame.detailRect.h-7)
		m.epVP.ScrollBy(delta, len(m.episodes), epH)
	}
	return nil
}

func (m *Model) openCatalogItem(providerID, mediaID string, fallback domain.MediaDetails) tea.Cmd {
	m.cancelPreviewLoad()
	m.previewSeq++
	if cached, ok := m.getPreviewCache(providerID, mediaID); ok {
		m.hydrateDetail(providerID, cached)
		return m.openFromLoadedDetails()
	}
	m.detProvider = providerID
	m.details = fallback
	m.episodes = nil
	m.epNextPage = ""
	m.nextEpisode = nil
	m.pendingOpen = pendingOpenState{active: true, providerID: providerID, mediaID: mediaID}
	m.loading = true
	return tea.Batch(m.setStatus(m.tr("Loading details...", "Memuat detail...")), m.cmdLoadDetails(providerID, mediaID, m.previewSeq, true))
}

func (m *Model) openFromLoadedDetails() tea.Cmd {
	if len(m.episodes) == 1 && m.epNextPage == "" {
		return m.startStreamLoad(m.episodes[0])
	}
	m.focus = focusDetail
	if len(m.episodes) == 0 {
		return m.setStatus(m.tr("No episodes available for this title", "Tidak ada episode tersedia untuk item ini"))
	}
	if m.statusMsg == "Memuat detail..." || m.statusMsg == "Loading details..." {
		m.statusMsg = ""
	}
	return nil
}

func (m *Model) triggerDetailPlay() tea.Cmd {
	if len(m.episodes) == 0 {
		return m.setStatus(m.tr("No episode available to play yet", "Belum ada episode tersedia untuk diputar"))
	}
	idx := m.epCursor
	if idx < 0 || idx >= len(m.episodes) {
		idx = 0
	}
	return m.startStreamLoad(m.episodes[idx])
}

func (m *Model) startStreamLoad(ep domain.Episode) tea.Cmd {
	if m.playing {
		return m.setStatus(m.tr("Playback is still active; wait or close mpv first", "Pemutaran masih aktif; tunggu atau tutup mpv lebih dulu"))
	}
	if m.detProvider == "" || m.details.ID == "" {
		return nil
	}
	m.streamProvider = m.detProvider
	m.streamDetails = m.details
	m.streamEp = ep
	m.streamAggregating = false
	m.streamLoading = false
	m.streamAggDone = 0
	m.streamAggTotal = 0
	m.streamAggFailed = 0
	m.streamAggLastSrc = ""
	m.streamAllSources = nil
	m.streamGroups = nil
	m.streamMode = streamModeAll
	m.streamAudioMode = audioFilterAll
	m.streamTierCursor = 0
	m.streamServerCursor = 0
	m.modalVP.offset = 0
	if m.deps.Plugins != nil && m.deps.Plugins.IsAggregator(m.detProvider) {
		m.streamServerExpanded = true
		m.streamAggregating = true
		m.loading = true
		m.modal = modalStreams
		return m.cmdLoadStreamsProgressive(m.detProvider, m.details, ep)
	}
	m.streamServerExpanded = false
	m.streamLoading = true
	m.loading = true
	m.modal = modalStreams
	return tea.Batch(m.setStatus(m.tr("Fetching streams...", "Mengambil daftar stream...")), m.cmdLoadStreams(m.detProvider, m.details, ep))
}

func (m *Model) triggerToggleWatchlist() tea.Cmd {
	if m.detProvider == "" || m.details.ID == "" {
		return nil
	}
	snap := domain.ItemSnapshot{
		ProviderID: m.detProvider,
		MediaID:    m.details.ID,
		Title:      m.details.Title,
		PosterURL:  m.details.PosterURL,
		Year:       m.details.Year,
		MediaType:  m.details.MediaType,
		Synopsis:   m.details.Synopsis,
	}
	return m.cmdToggleWatchlist(snap)
}

func (m *Model) setStatus(msg string) tea.Cmd {
	m.statusSeq++
	m.statusMsg = msg
	if msg == "" {
		return nil
	}
	d := 3 * time.Second
	if m.hasErrorStyle() {
		d = 5 * time.Second
	}
	return m.cmdClearStatus(m.statusSeq, d)
}

func (m *Model) clearDetail() {
	m.cancelPreviewLoad()
	m.previewSeq++
	m.detProvider = ""
	m.details = domain.MediaDetails{}
	m.episodes = nil
	m.epNextPage = ""
	m.epCursor = 0
	m.epVP.offset = 0
	m.synopsisOffset = 0
	m.epProgress = make(map[string]domain.ProgressEntry)
	m.inWatchlist = false
	m.nextEpisode = nil
}

func (m *Model) scheduleMasterPreview(debounce bool) tea.Cmd {
	m.pendingOpen = pendingOpenState{}
	m.cancelPreviewLoad()
	m.previewSeq++
	if m.activeTab == TabSettings {
		if settingsCategoryID(m.settingsCatCursor) == catAboutDiag && !m.diagLoaded && !m.diagLoading {
			m.diagLoading = true
			return m.cmdRunDiagnostics()
		}
		return nil
	}
	providerID, mediaID, snapDet, ok := m.selectedMasterSummary()
	if !ok {
		m.clearDetail()
		return nil
	}
	if cached, hit := m.getPreviewCache(providerID, mediaID); hit {
		m.hydrateDetail(providerID, cached)
		return nil
	}
	// Tier-0 synchronous preview from in-memory metadata only (zero SQLite calls).
	m.detProvider = providerID
	m.details = snapDet
	m.episodes = nil
	m.epNextPage = ""
	m.epCursor = 0
	m.synopsisOffset = 0
	m.epProgress = make(map[string]domain.ProgressEntry)
	m.inWatchlist = false
	m.nextEpisode = nil

	if !m.hasProvider(providerID) {
		return nil
	}
	if debounce {
		return m.cmdPreviewDebounce(m.previewSeq, providerID, mediaID)
	}
	return m.cmdLoadDetails(providerID, mediaID, m.previewSeq, false)
}

func (m *Model) hydrateDetail(providerID string, entry previewEntry) {
	m.detProvider = providerID
	m.details = entry.details
	m.episodes = append([]domain.Episode(nil), entry.episodes...)
	m.epNextPage = entry.epNextPage
	if entry.progress != nil {
		m.epProgress = entry.progress
	} else {
		m.epProgress = make(map[string]domain.ProgressEntry)
	}
	m.inWatchlist = entry.inWatch
	m.epCursor = 0
	m.epVP.offset = 0
	m.synopsisOffset = 0
	m.nextEpisode = findNextEpisodeFromProgress(m.episodes, m.epProgress)
}

func (m *Model) selectedMasterSummary() (string, string, domain.MediaDetails, bool) {
	switch m.activeTab {
	case TabHome:
		if m.homeCursor >= 0 && m.homeCursor < len(m.homeItems) {
			it := m.homeItems[m.homeCursor]
			return it.ProviderID, it.ID, summaryToDetails(it), true
		}
	case TabSearch:
		if m.searchCursor >= 0 && m.searchCursor < len(m.flatSearchItems) {
			it := m.flatSearchItems[m.searchCursor].item
			return it.ProviderID, it.ID, summaryToDetails(it), true
		}
	case TabLibrary:
		switch m.libTab {
		case libHistory:
			if m.libCursor >= 0 && m.libCursor < len(m.historyItems) {
				h := m.historyItems[m.libCursor]
				return h.ProviderID, h.MediaID, snapshotToDetails(h.Item), true
			}
		case libWatchlist:
			if m.libCursor >= 0 && m.libCursor < len(m.watchlist) {
				w := m.watchlist[m.libCursor]
				return w.ProviderID, w.MediaID, snapshotToDetails(w.Item), true
			}
		}
	}
	return "", "", domain.MediaDetails{}, false
}

func (m *Model) clampHomeCursor() {
	maxIdx := len(m.homeItems) - 1
	if m.homeNextPage != "" {
		maxIdx = len(m.homeItems)
	}
	if maxIdx < 0 {
		m.homeCursor = 0
		return
	}
	if m.homeCursor > maxIdx {
		m.homeCursor = maxIdx
	}
	if m.homeCursor < 0 {
		m.homeCursor = 0
	}
}

func (m *Model) homeScrollCursor(listH int) int {
	if m.homeNextPage != "" && len(m.homeItems) > 0 && listH >= 2 && m.homeCursor >= len(m.homeItems)-1 {
		return len(m.homeItems)
	}
	return m.homeCursor
}

func (m *Model) setMasterCursor(idx int) {
	switch m.activeTab {
	case TabHome:
		maxIdx := len(m.homeItems) - 1
		if m.homeNextPage != "" {
			maxIdx = len(m.homeItems)
		}
		if idx >= 0 && idx <= maxIdx {
			m.homeCursor = idx
		}
	case TabSearch:
		if idx >= 0 && idx < len(m.flatSearchItems) {
			m.searchCursor = idx
		}
	case TabLibrary:
		if idx >= 0 && idx < m.currentLibCount() {
			m.libCursor = idx
		}
	case TabRepos:
		if rows := m.reposRows(); idx >= 0 && idx < len(rows) {
			if m.repoCursor != idx {
				m.repoDetailCursor = 0
				m.repoDetailVP.offset = 0
			}
			m.repoCursor = idx
		}
	case TabSettings:
		cats := m.settingsCategories()
		if idx >= 0 && idx < len(cats) {
			m.settingsCatCursor = idx
			m.settingsItemCursor = 0
			m.settingsItemVP.offset = 0
		}
	}
}

func (m *Model) syncViewports() {
	bodyH := bodyHeightForTerm(m.height)
	masterH := bodyH
	detailH := bodyH
	if classifyLayoutTier(m.width, m.height) == layoutStacked {
		masterH = max(8, bodyH*55/100)
		detailH = bodyH - masterH
	}
	listH := max(1, masterH-3)

	homeTotal := len(m.homeItems)
	if m.homeNextPage != "" {
		homeTotal++
	}
	m.homeVP.EnsureVisible(m.homeScrollCursor(listH), homeTotal, listH)

	vRows, selVis, firstHdr := m.buildSearchVisualRows(max(1, m.width-4))
	if selVis >= 0 {
		m.searchVP.EnsureVisibleWithAnchor(selVis, len(vRows), listH, firstHdr)
	}
	m.libVP.EnsureVisible(m.libCursor, m.currentLibCount(), listH)
	m.reposVP.EnsureVisible(m.repoCursor, len(m.reposRows()), max(1, masterH-2))
	if r := m.selectedRepoRecord(); r != nil {
		items := m.repoDetailPlugins(*r)
		m.repoDetailVP.EnsureVisible(m.repoDetailCursor, len(items), max(1, detailH-7))
	}
	m.settingsCatVP.EnsureVisible(m.settingsCatCursor, len(m.settingsCategories()), max(1, masterH-2))
	m.settingsItemVP.EnsureVisible(m.settingsItemCursor, len(m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))), max(1, detailH-3))
	m.epVP.EnsureVisible(m.epCursor, len(m.episodes), max(1, detailH-7))
}

func (m *Model) syncModalViewport(total, cursor int) {
	listH := max(1, min(m.height, max(6, m.height-4))-6)
	m.modalVP.EnsureVisible(cursor, total, listH)
}

func (m *Model) clampRepoCursor() {
	total := len(m.reposRows())
	if total == 0 {
		m.repoCursor = 0
		m.repoDetailCursor = 0
		return
	}
	if m.repoCursor >= total {
		m.repoCursor = total - 1
	}
	if m.repoCursor < 0 {
		m.repoCursor = 0
	}
	if r := m.selectedRepoRecord(); r != nil {
		items := m.repoDetailPlugins(*r)
		if len(items) == 0 {
			m.repoDetailCursor = 0
		} else {
			m.repoDetailCursor = clampInt(m.repoDetailCursor, 0, len(items)-1)
		}
	} else {
		m.repoDetailCursor = 0
	}
}

func (m *Model) currentLibCount() int {
	switch m.libTab {
	case libHistory:
		return len(m.historyItems)
	case libWatchlist:
		return len(m.watchlist)
	}
	return 0
}

// mergeWatchHistory unifies unfinished Continue Watching entries and playback History sessions
// per episode, keeping the latest watch timestamp and progress state newest-first.
func mergeWatchHistory(cw []domain.ProgressEntry, hist []domain.HistoryEntry) []domain.HistoryEntry {
	type epKey struct {
		providerID string
		mediaID    string
		episodeID  string
	}
	byEp := make(map[epKey]domain.HistoryEntry, len(cw)+len(hist))
	prefer := func(cur, cand domain.HistoryEntry) bool {
		if cand.WatchedAt.After(cur.WatchedAt) {
			return true
		}
		if cand.WatchedAt.Equal(cur.WatchedAt) {
			if cand.PositionSec > cur.PositionSec {
				return true
			}
			if cand.PositionSec == cur.PositionSec && cand.ID > cur.ID {
				return true
			}
		}
		return false
	}

	for _, h := range hist {
		k := epKey{providerID: h.ProviderID, mediaID: h.MediaID, episodeID: h.EpisodeID}
		if cur, ok := byEp[k]; !ok || prefer(cur, h) {
			byEp[k] = h
		}
	}
	for _, c := range cw {
		k := epKey{providerID: c.ProviderID, mediaID: c.MediaID, episodeID: c.EpisodeID}
		cand := domain.HistoryEntry{
			ProviderID:   c.ProviderID,
			MediaID:      c.MediaID,
			EpisodeID:    c.EpisodeID,
			EpisodeTitle: c.EpisodeTitle,
			SeasonNum:    c.SeasonNum,
			EpisodeNum:   c.EpisodeNum,
			PositionSec:  c.PositionSec,
			DurationSec:  c.DurationSec,
			WatchedAt:    c.UpdatedAt,
			Item:         c.Item,
		}
		if cur, ok := byEp[k]; !ok || prefer(cur, cand) {
			byEp[k] = cand
		}
	}

	merged := make([]domain.HistoryEntry, 0, len(byEp))
	for _, h := range byEp {
		merged = append(merged, h)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		if !merged[i].WatchedAt.Equal(merged[j].WatchedAt) {
			return merged[i].WatchedAt.After(merged[j].WatchedAt)
		}
		if merged[i].ID != merged[j].ID {
			return merged[i].ID > merged[j].ID
		}
		if merged[i].ProviderID != merged[j].ProviderID {
			return merged[i].ProviderID < merged[j].ProviderID
		}
		if merged[i].MediaID != merged[j].MediaID {
			return merged[i].MediaID < merged[j].MediaID
		}
		return merged[i].EpisodeID < merged[j].EpisodeID
	})
	return merged
}

func (m *Model) hasProvider(providerID string) bool {
	if m.deps.Plugins == nil || providerID == "" {
		return false
	}
	_, ok := m.deps.Plugins.Get(providerID)
	return ok
}

func (m *Model) copyFocusedText() tea.Cmd {
	txt := ""
	switch {
	case m.modal == modalStreams && m.streamTierCursor >= 0 && m.streamTierCursor < len(m.streamGroups):
		grp := m.streamGroups[m.streamTierCursor]
		if len(grp.sources) > 0 {
			idx := 0
			if m.streamServerExpanded && m.streamServerCursor >= 0 && m.streamServerCursor < len(grp.sources) {
				idx = m.streamServerCursor
			}
			txt = sanitizeLine(grp.sources[idx].URL)
		}
	case m.hasErrorStyle() && m.statusMsg != "":
		txt = sanitizeLine(m.statusMsg)
	case m.activeTab == TabSettings && m.focus == focusDetail:
		items := m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))
		if m.settingsItemCursor >= 0 && m.settingsItemCursor < len(items) {
			it := items[m.settingsItemCursor]
			txt = sanitizeLine(it.value)
			if txt == "" {
				txt = sanitizeLine(it.label)
			}
		}
	case m.focus == focusDetail && m.details.Title != "":
		txt = sanitizeLine(m.details.Title)
	default:
		if _, _, det, ok := m.selectedMasterSummary(); ok && det.Title != "" {
			txt = sanitizeLine(det.Title)
		} else if m.details.Title != "" {
			txt = sanitizeLine(m.details.Title)
		} else {
			rows := m.reposRows()
			if m.activeTab == TabRepos && m.repoCursor >= 0 && m.repoCursor < len(rows) {
				r := rows[m.repoCursor]
				if r.isRepo && r.repoIdx < len(m.repos) {
					if m.focus == focusDetail {
						items := m.repoDetailPlugins(m.repos[r.repoIdx])
						if m.repoDetailCursor >= 0 && m.repoDetailCursor < len(items) {
							txt = sanitizeLine(items[m.repoDetailCursor].entry.URL)
							if txt == "" {
								txt = sanitizeLine(items[m.repoDetailCursor].entry.Name)
							}
						}
					}
					if txt == "" {
						txt = sanitizeLine(m.repos[r.repoIdx].URL)
					}
				} else if !r.isRepo && r.pluginIdx < len(m.pluginStates) {
					txt = sanitizeLine(m.pluginStates[r.pluginIdx].Name)
				}
			}
		}
	}
	if txt == "" {
		return m.setStatus(m.tr("Nothing to copy", "Tidak ada teks untuk disalin"))
	}
	if err := clipboardWrite(txt); err != nil {
		return m.setStatus(m.tr("Clipboard copy failed: ", "Gagal salin clipboard: ") + err.Error())
	}
	return m.setStatus(m.tr("Copied: ", "Tersalin: ") + truncateLine(txt, 28))
}

func summaryToDetails(s domain.MediaSummary) domain.MediaDetails {
	return domain.MediaDetails{
		ProviderID: s.ProviderID,
		ID:         s.ID,
		Title:      s.Title,
		MediaType:  s.MediaType,
		Year:       s.Year,
		PosterURL:  s.PosterURL,
	}
}

func (m *Model) openSubtitlesModal(returnModal modalKind, forceRefresh bool) tea.Cmd {
	if m.subtitlesHidden() {
		return nil
	}
	var (
		provID string
		det    domain.MediaDetails
		ep     domain.Episode
		base   []domain.SubtitleTrack
	)
	switch {
	case m.playing && m.playingDetails.ID != "":
		provID = m.playingDetails.ProviderID
		det = m.playingDetails
		ep = m.playingEp
		base = m.collectModalStreamSubs()
	case returnModal == modalStreams && m.streamDetails.ID != "":
		provID = m.streamProvider
		det = m.streamDetails
		ep = m.streamEp
		base = m.collectModalStreamSubs()
	case m.details.ID != "":
		provID = m.detProvider
		det = m.details
		if m.epCursor >= 0 && m.epCursor < len(m.episodes) {
			ep = m.episodes[m.epCursor]
		} else {
			ep = domain.Episode{EpisodeKey: "main", SeasonNum: 1, EpisodeNum: 1}
		}
	default:
		return m.setStatus(m.tr("Select a title first to browse subtitles", "Pilih judul terlebih dahulu untuk melihat subtitle"))
	}

	m.subReturnModal = returnModal
	m.modalVP.offset = 0
	m.modal = modalSubtitles

	cacheKey := subtitleCacheKey(provID, det.ID, ep.EpisodeKey)
	if !forceRefresh && m.subCacheKey == cacheKey && len(m.subTracks) > 0 {
		m.subLoading = false
		m.syncModalViewport(len(m.subTracks), m.subCursor)
		return nil
	}
	m.subCacheKey = cacheKey
	m.subCursor = 0
	m.subTracks = base
	m.subLoading = true
	q := subtitles.Query{
		IMDbID:         inferIMDbID(det),
		Title:          det.Title,
		Year:           det.Year,
		MediaType:      det.MediaType,
		SeasonNum:      ep.SeasonNum,
		EpisodeNum:     ep.EpisodeNum,
		EpisodeID:      ep.EpisodeKey,
		EpisodeTitle:   ep.Title,
		PreferredLangs: m.deps.Config.Subtitles.Languages,
	}
	return m.cmdFetchSubtitles(cacheKey, q, base)
}

func (m *Model) collectModalStreamSubs() []domain.SubtitleTrack {
	all := m.allModalSources()
	if len(all) == 0 {
		return nil
	}
	var out []domain.SubtitleTrack
	for _, src := range all {
		out = append(out, src.Subtitles...)
	}
	return out
}

func (m *Model) applySelectedSubtitle() tea.Cmd {
	if m.subCursor < 0 || m.subCursor >= len(m.subTracks) {
		return nil
	}
	tr := m.subTracks[m.subCursor]
	m.subSelectedKey = subtitleTrackKey(tr)
	m.modal = m.subReturnModal
	if m.activeIPC != nil {
		m.subLoading = true
		return tea.Batch(
			m.setStatus(m.tr("Loading subtitle into mpv...", "Memuat subtitle ke mpv...")),
			m.cmdPrepareAndInjectSubtitle(tr, m.activeIPC),
		)
	}
	return m.setStatus(m.tr("Subtitle selected: ", "Subtitle dipilih: ") + sanitizeLine(tr.Label))
}

func snapshotToDetails(s domain.ItemSnapshot) domain.MediaDetails {
	return domain.MediaDetails{
		ProviderID: s.ProviderID,
		ID:         s.MediaID,
		Title:      s.Title,
		MediaType:  s.MediaType,
		Year:       s.Year,
		PosterURL:  s.PosterURL,
		Synopsis:   s.Synopsis,
	}
}
