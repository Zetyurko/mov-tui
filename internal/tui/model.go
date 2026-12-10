package tui

import (
	"context"
	"fmt"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/diag"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/downloader"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/plugin"
	"github.com/Zetyurko/mov-tui/internal/repo"
	"github.com/Zetyurko/mov-tui/internal/storage"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

// Tab selects the top-level TUI section.
type Tab int

const (
	TabHome Tab = iota
	TabSearch
	TabLibrary
	TabRepos
	TabSettings
)

type paneFocus int

const (
	focusMaster paneFocus = iota
	focusDetail
)

type modalKind int

const (
	modalNone modalKind = iota
	modalStreams
	modalSubtitles
	modalLocalSub
	modalAddRepo
	modalRepoPlugins
	modalLogs
	modalHelp
	modalSettingEdit
	modalConfirm
	modalPlayLoading
)

type librarySubTab int

const (
	libHistory librarySubTab = iota
	libWatchlist
)

type streamFilterMode int

const (
	streamModeAll streamFilterMode = iota
	streamModeDirect
	streamModeTorrent
)

type streamAudioFilter int

const (
	audioFilterAll streamAudioFilter = iota
	audioFilterDub
	audioFilterSub
)

type confirmKind int

const (
	confirmNone confirmKind = iota
	confirmResume
	confirmAutoNext
	confirmClearHistory
	confirmClearLibrary
)

type settingEditTarget int

const (
	editNone settingEditTarget = iota
	editMpvPath
	editMpvExtraArgs
	editHandshakeTimeout
	editWatchedThreshold
	editPluginTimeout
	editSearchConcurrency
	editPluginLangFilter
	editHistoryMaxRows
	editHistoryMaxDays
	editExportPath
	editImportPath
)

type confirmPromptState struct {
	kind     confirmKind
	provider string
	details  domain.MediaDetails
	episodes []domain.Episode
	ep       domain.Episode
	streams  []domain.StreamSource
	resumeAt float64
}

type playLoadState struct {
	seq           uint64
	title         string
	episodeTitle  string
	server        string
	quality       string
	isTorrent     bool
	attempt       int
	totalAttempts int
	stageStep     int
	stageTotal    int
	stageLabel    string
	detailLine    string
	fileName      string
	startedAt     time.Time
	started       bool
}

const previewCacheCap = 64

// AppDeps bundles all runtime dependencies injected into the TUI model.
type AppDeps struct {
	Config       config.Config
	Paths        config.Paths
	Store        *storage.Store
	Plugins      *plugin.Manager
	Repos        *repo.Manager
	Player       *player.Player
	Subtitles    *subtitles.Manager
	Torrent      *torrent.Engine
	Downloader   downloader.Downloader
	Version      string
	Commit       string
	InitialQuery string
	NoMouse      bool
	Send         func(tea.Msg)
}

type pendingOpenState struct {
	active     bool
	providerID string
	mediaID    string
}

type previewEntry struct {
	details    domain.MediaDetails
	episodes   []domain.Episode
	epNextPage string
	progress   map[string]domain.ProgressEntry
	inWatch    bool
}

type searchRow struct {
	groupIdx int
	item     domain.MediaSummary
}

// Model is the root Bubble Tea state machine.
type Model struct {
	deps         AppDeps
	theme        Theme
	keys         KeyMap
	width        int
	height       int
	activeTab    Tab
	focus        paneFocus
	modal        modalKind
	statusMsg    string
	statusSeq    uint64
	loading      bool
	playing      bool
	mouseEnabled bool
	sp           spinner.Model
	loadSeq      uint64
	loadCancel   context.CancelFunc
	playSeq      uint64
	playCancel   context.CancelFunc
	quitArmed    bool
	quitSeq      uint64

	// Providers & Home catalog state
	providers        []domain.Provider
	providerCursor   int
	activeProviderID string
	homeItems        []domain.MediaSummary
	homeNextPage     string
	homeCursor       int
	homeSeq          uint64
	homeVP           listViewport

	// Global Search state
	searchInput     textinput.Model
	searchEditing   bool
	searchGroups    []domain.SearchGroup
	flatSearchItems []searchRow
	searchCursor    int
	searchSeq       uint64
	searchVP        listViewport

	// Debounced Preview Cache & Request Tokens
	previewSeq    uint64
	previewCancel context.CancelFunc
	pendingOpen   pendingOpenState
	previewCache  map[string]previewEntry
	previewOrder  []string

	// Detail & Episode state
	detProvider    string
	details        domain.MediaDetails
	episodes       []domain.Episode
	epNextPage     string
	epCursor       int
	epVP           listViewport
	synopsisOffset int
	epProgress     map[string]domain.ProgressEntry
	inWatchlist    bool
	nextEpisode    *domain.Episode

	// Library state
	libTab       librarySubTab
	historyItems []domain.HistoryEntry
	watchlist    []domain.WatchlistEntry
	libCursor    int
	libVP        listViewport

	// Repos & Plugins state
	repos            []domain.RepoRecord
	pluginStates     []domain.PluginState
	repoCursor       int
	reposVP          listViewport
	repoDetailCursor int
	repoDetailVP     listViewport
	repoInput      textinput.Model
	pendingRepoMF  *domain.RepoManifest
	pendingRepoURL string
	repoPlgCursor  int
	logs           []string

	// Stream quality/server modal state
	streamProvider       string
	streamDetails        domain.MediaDetails
	streamEp             domain.Episode
	streamAllSources     []domain.StreamSource
	streamMode           streamFilterMode
	streamAudioMode      streamAudioFilter
	streamGroups         []qualityGroup
	streamTierCursor     int
	streamServerExpanded bool
	streamServerCursor   int
	modalVP              listViewport
	streamAggregating    bool
	streamLoading        bool
	streamAggDone        int
	streamAggTotal       int
	streamAggFailed      int
	streamAggLastSrc     string

	// Subtitle aggregator, modal & live IPC state
	subInput       textinput.Model
	subCacheKey    string
	subReturnModal modalKind
	subTracks      []domain.SubtitleTrack
	subCursor      int
	subSelectedKey string
	subLoading     bool
	activeIPC      *player.IPCController
	playingEp      domain.Episode
	playingDetails domain.MediaDetails
	playingHardsub bool
	playLoad       playLoadState

	// Settings tab, diagnostics, edit & confirm modals
	settingsCatCursor  int
	settingsItemCursor int
	settingsCatVP      listViewport
	settingsItemVP     listViewport
	settingInput       textinput.Model
	settingEditKind    settingEditTarget
	settingEditTitle   string
	confirmState       confirmPromptState
	mpvProbeSeq        uint64
	mpvProbe           player.ProbeResult
	mpvProbing         bool
	diagReport         diag.Report
	diagLoaded         bool
	diagLoading        bool
}

// NewModel initializes the TUI model.
func NewModel(deps AppDeps) *Model {
	si := textinput.New()
	si.CharLimit = 120

	ri := textinput.New()
	ri.CharLimit = 2048

	subIn := textinput.New()
	subIn.CharLimit = 512

	setIn := textinput.New()
	setIn.CharLimit = 1024

	sp := spinner.New(spinner.WithSpinner(spinner.Line))

	m := &Model{
		deps:         deps,
		theme:        NewTheme(deps.Config.UI.Theme),
		keys:         DefaultKeyMap(),
		width:        110,
		height:       34,
		activeTab:    TabHome,
		focus:        focusMaster,
		mouseEnabled: !deps.Config.UI.DisableMouse && !deps.NoMouse,
		sp:           sp,
		searchInput:  si,
		repoInput:    ri,
		subInput:     subIn,
		settingInput: setIn,
		previewCache: make(map[string]previewEntry),
		epProgress:   make(map[string]domain.ProgressEntry),
	}
	m.refreshInputPlaceholders()

	if deps.Plugins != nil {
		m.providers = deps.Plugins.List()
		if len(m.providers) > 0 {
			m.activeProviderID = m.providers[0].Manifest().ID
			for i, p := range m.providers {
				if p.Manifest().Capabilities.Home {
					m.providerCursor = i
					m.activeProviderID = p.Manifest().ID
					break
				}
			}
		}
	}
	if deps.InitialQuery != "" {
		m.activeTab = TabSearch
		m.searchEditing = false
		m.searchInput.SetValue(deps.InitialQuery)
		m.statusMsg = m.tr("Searching: ", "Mencari: ") + deps.InitialQuery
	}
	return m
}

func (m *Model) refreshInputPlaceholders() {
	m.searchInput.Placeholder = m.tr("Type movie or series title...", "Ketik judul film atau serial...")
	m.repoInput.Placeholder = m.tr("https://.../repo.json or Stremio manifest.json", "https://.../repo.json atau Stremio manifest.json")
	m.subInput.Placeholder = m.tr("Local subtitle file path (.srt/.ass/.vtt)", "Path file subtitle lokal (.srt/.ass/.vtt)")
}

func (m *Model) Init() tea.Cmd {
	syncCmd := m.cmdSyncRepos()
	if m.deps.Config.Plugin.AutoUpdateOnStartup && m.deps.Repos != nil {
		syncCmd = m.cmdSyncRemoteRepos()
	}
	m.mpvProbeSeq++
	m.mpvProbing = true
	cmds := []tea.Cmd{
		syncCmd,
		m.cmdLoadLibrary(),
		m.cmdPruneHistory(),
		m.cmdProbeMpv(m.mpvProbeSeq),
		m.sp.Tick,
	}
	if m.deps.InitialQuery != "" {
		m.searchSeq++
		m.loading = true
		cmds = append(cmds, m.cmdGlobalSearch(m.deps.InitialQuery, m.searchSeq))
	} else if len(m.providers) > 0 && m.providers[0].Manifest().Capabilities.Home {
		m.homeSeq++
		m.loading = true
		cmds = append(cmds, m.cmdLoadHome(m.activeProviderID, "1", false, m.homeSeq))
	}
	return tea.Batch(cmds...)
}

func previewCacheKey(providerID, mediaID string) string {
	return providerID + "\x00" + mediaID
}

func (m *Model) getPreviewCache(providerID, mediaID string) (previewEntry, bool) {
	if m.previewCache == nil {
		return previewEntry{}, false
	}
	e, ok := m.previewCache[previewCacheKey(providerID, mediaID)]
	return e, ok
}

func (m *Model) putPreviewCache(providerID, mediaID string, entry previewEntry) {
	if m.previewCache == nil {
		m.previewCache = make(map[string]previewEntry)
	}
	k := previewCacheKey(providerID, mediaID)
	if _, exists := m.previewCache[k]; !exists {
		if len(m.previewOrder) >= previewCacheCap {
			oldest := m.previewOrder[0]
			m.previewOrder = m.previewOrder[1:]
			delete(m.previewCache, oldest)
		}
		m.previewOrder = append(m.previewOrder, k)
	}
	m.previewCache[k] = entry
}

func (m *Model) clearPreviewCache() {
	m.previewCache = make(map[string]previewEntry)
	m.previewOrder = nil
}

func (m *Model) activeTabName() string {
	switch m.activeTab {
	case TabHome:
		return "Home"
	case TabSearch:
		return m.tr("Search", "Cari")
	case TabLibrary:
		return "Library"
	case TabRepos:
		return "Repos"
	case TabSettings:
		return m.tr("Settings", "Pengaturan")
	default:
		return fmt.Sprintf("Tab(%d)", int(m.activeTab))
	}
}
