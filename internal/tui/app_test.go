package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/plugin"
)

type stubProvider struct {
	manifest domain.PluginManifest
}

func (s *stubProvider) Manifest() domain.PluginManifest { return s.manifest }
func (s *stubProvider) GetHome(_ context.Context, _ string) (domain.PageResult[domain.MediaSummary], error) {
	return domain.PageResult[domain.MediaSummary]{}, nil
}
func (s *stubProvider) Search(_ context.Context, _ string, _ string) (domain.PageResult[domain.MediaSummary], error) {
	return domain.PageResult[domain.MediaSummary]{}, nil
}
func (s *stubProvider) GetDetails(_ context.Context, id string) (domain.MediaDetails, error) {
	return domain.MediaDetails{ID: id, Title: "Stub " + id, MediaType: domain.MediaMovie}, nil
}
func (s *stubProvider) GetEpisodes(_ context.Context, _ string, _ string) (domain.PageResult[domain.Episode], error) {
	return domain.PageResult[domain.Episode]{Items: []domain.Episode{{EpisodeKey: "main", Title: "Full"}}}, nil
}
func (s *stubProvider) GetStreams(_ context.Context, _ string, _ string) ([]domain.StreamSource, error) {
	return nil, nil
}

func registerStubProvider(pm *plugin.Manager, id, name string, hasHome bool) {
	pm.RegisterProvider(&stubProvider{
		manifest: domain.PluginManifest{
			APIVersion:   1,
			ID:           id,
			Name:         name,
			Version:      "1.0.0",
			Capabilities: domain.PluginCapabilities{Home: hasHome},
		},
	})
}

func TestAdaptiveLayoutAndFirstRunOnboarding(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{
		Config:  config.Default(),
		Paths:   config.ResolvePaths(t.TempDir(), t.TempDir(), t.TempDir()),
		Plugins: pm,
	})

	view := m.View()
	if !strings.Contains(view, "Welcome to mov-tui!") {
		t.Fatalf("expected onboarding message, got:\n%s", view)
	}

	m.Update(tea.WindowSizeMsg{Width: 70, Height: 24})
	if tier := buildLayoutFrame(m).tier; tier != layoutCompact {
		t.Fatalf("expected layoutCompact at 70x24, got %v", tier)
	}

	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if tier := buildLayoutFrame(m).tier; tier != layoutStacked {
		t.Fatalf("expected layoutStacked at 80x24, got %v", tier)
	}

	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if tier := buildLayoutFrame(m).tier; tier != layoutWide {
		t.Fatalf("expected layoutWide at 120x30, got %v", tier)
	}
}

func TestNextEpisodeBannerAndLibraryMissingSourceBadge(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{
		Config:  config.Default(),
		Plugins: pm,
	})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.focus = focusDetail
	m.detProvider = "deleted-plugin"
	m.details = domain.MediaDetails{ID: "s1", Title: "Series"}
	m.episodes = []domain.Episode{
		{EpisodeKey: "e1", Title: "Ep 1", SeasonNum: 1, EpisodeNum: 1},
		{EpisodeKey: "e2", Title: "Ep 2", SeasonNum: 1, EpisodeNum: 2},
	}

	m.Update(playFinishedMsg{
		providerID: "deleted-plugin",
		details:    m.details,
		episodes:   m.episodes,
		episode:    m.episodes[0],
		result:     player.PlayResult{Completed: true, EndReason: player.EndReasonEOF},
	})
	if m.nextEpisode == nil || m.nextEpisode.EpisodeKey != "e2" {
		t.Fatalf("expected nextEpisode e2, got %+v", m.nextEpisode)
	}
	if m.modal != modalConfirm {
		t.Fatalf("expected AutoNextEpisode=ask to open confirmation modal, got %v", m.modal)
	}
	// Dismiss prompt with Esc so the Detail banner is unobstructed.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	view := m.View()
	if !strings.Contains(view, "Next Episode: Ep 2") || !strings.Contains(view, "[Next Ep n]") {
		t.Fatalf("expected next episode banner and button in details view, got:\n%s", view)
	}

	m.focus = focusMaster
	m.activeTab = TabLibrary
	m.Update(libraryLoadedMsg{
		continueWatching: []domain.ProgressEntry{
			{
				ProviderID:   "deleted-plugin",
				MediaID:      "s1",
				EpisodeID:    "e1",
				EpisodeTitle: "Ep 1",
				PositionSec:  45,
				DurationSec:  600,
				Item:         domain.ItemSnapshot{ProviderID: "deleted-plugin", MediaID: "s1", Title: "Series"},
			},
		},
	})
	if !strings.Contains(m.View(), "Missing source") {
		t.Fatalf("expected Missing source badge in Library view:\n%s", m.View())
	}
}

func TestViewportDimensionsAndLineWidthsAcrossBreakpoints(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Archive", true)
	m := NewModel(AppDeps{
		Config:  config.Default(),
		Plugins: pm,
	})

	var items []domain.MediaSummary
	var eps []domain.Episode
	for i := 1; i <= 30; i++ {
		items = append(items, domain.MediaSummary{
			ProviderID: "p1",
			ID:         fmt.Sprintf("id-%d", i),
			Title:      fmt.Sprintf("Very Long Movie Title Number %d With Extra Suffix Text", i),
			MediaType:  domain.MediaMovie,
			Year:       0,
		})
		eps = append(eps, domain.Episode{
			EpisodeKey: fmt.Sprintf("ep-%d", i),
			Title:      fmt.Sprintf("Episode %d Extended Title For Wrapping Check", i),
			SeasonNum:  1,
			EpisodeNum: i,
		})
	}
	m.homeSeq = 1
	m.Update(homeLoadedMsg{providerID: "p1", seq: 1, res: domain.PageResult[domain.MediaSummary]{Items: items, NextPage: "2"}})
	m.details = domain.MediaDetails{ID: "id-1", Title: items[0].Title, MediaType: domain.MediaMovie, Synopsis: strings.Repeat("Long synopsis for text wrapping tests. ", 6)}
	m.episodes = eps
	m.detProvider = "p1"

	sizes := []struct{ w, h int }{
		{60, 18},
		{70, 24},
		{80, 24},
		{95, 26},
		{120, 30},
		{25, 6}, // <8 rows guard
	}
	for _, sz := range sizes {
		m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		view := m.View()
		if gotH := lipgloss.Height(view); gotH > sz.h {
			t.Fatalf("%dx%d: lipgloss.Height=%d exceeds m.height=%d", sz.w, sz.h, gotH, sz.h)
		}
		for li, line := range strings.Split(view, "\n") {
			if lw := ansi.StringWidth(line); lw > sz.w {
				t.Fatalf("%dx%d line %d width=%d exceeds m.width=%d: %q", sz.w, sz.h, li, lw, sz.w, ansi.Strip(line))
			}
		}
		if sz.h >= 22 && strings.Contains(view, "[movie 0]") {
			t.Fatalf("%dx%d printed [movie 0] when year == 0", sz.w, sz.h)
		}
	}
}

func TestOverlayCenterSGRPreservationAndModalClamping(t *testing.T) {
	// Styled background spanning 80x24 with ANSI background color on row 12.
	bgStyle := lipgloss.NewStyle().Background(lipgloss.Color("4")).Foreground(lipgloss.Color("15"))
	bgRows := make([]string, 24)
	for i := range bgRows {
		rowText := fmt.Sprintf("ROW-%02d ", i) + strings.Repeat("x", 73)
		bgRows[i] = bgStyle.Render(rowText)
	}
	bg := strings.Join(bgRows, "\n")
	fg := lipgloss.NewStyle().Border(lipgloss.NormalBorder()).Width(20).Render("MODAL BODY")

	comp, modalRect := overlayCenter(bg, fg, 80, 24)
	if modalRect.w == 0 || modalRect.h == 0 || modalRect.x <= 0 || modalRect.y <= 0 {
		t.Fatalf("expected centered modalRect, got %+v", modalRect)
	}
	compLines := strings.Split(comp, "\n")
	if len(compLines) != 24 {
		t.Fatalf("expected 24 lines after overlayCenter, got %d", len(compLines))
	}
	midLine := compLines[modalRect.y+1]
	rightPartIdx := strings.Index(midLine, "MODAL BODY")
	if rightPartIdx < 0 {
		t.Fatalf("expected MODAL BODY in overlaid line: %q", ansi.Strip(midLine))
	}
	afterModal := midLine[rightPartIdx:]
	if !strings.Contains(afterModal, "\x1b[") {
		t.Fatalf("expected SGR sequence preserved/restored on right background segment, got %q", afterModal)
	}

	// Verify tall logs & stream lists clamp inside maxModalH.
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	for i := 0; i < 200; i++ {
		m.logs = append(m.logs, fmt.Sprintf("[p1] info: log entry line %d", i))
	}
	m.modal = modalLogs
	view := m.View()
	if gotH := lipgloss.Height(view); gotH > 24 {
		t.Fatalf("modalLogs overflowed 24 rows: %d", gotH)
	}

	var manyStreams []domain.StreamSource
	for q := 100; q <= 3000; q += 100 {
		manyStreams = append(manyStreams, domain.StreamSource{URL: fmt.Sprintf("https://cdn/%d.mp4", q), Quality: q, Server: "S"})
	}
	m.streamGroups, m.streamTierCursor = groupStreamsByQuality(manyStreams, 720)
	m.modal = modalStreams
	streamView := m.View()
	if gotH := lipgloss.Height(streamView); gotH > 24 {
		t.Fatalf("modalStreams overflowed 24 rows: %d", gotH)
	}
}

func TestSanitizeLineStripsControlAndANSI(t *testing.T) {
	dirty := "Title\x1b[31mRed\x1b[0m\x1b]0;xterm\x07\r\nLine\tNext\x00\x7fEnd"
	clean := sanitizeLine(dirty)
	if strings.ContainsAny(clean, "\x1b\r\n\t\x00\x7f\x07") {
		t.Fatalf("sanitizeLine left control/ANSI characters: %q", clean)
	}
	if !strings.Contains(clean, "TitleRed") || !strings.Contains(clean, "Line Next") {
		t.Fatalf("unexpected sanitized output: %q", clean)
	}
}

func TestSearchWorkflowHeadersAndInitialQuery(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{
		Config:       config.Default(),
		Plugins:      pm,
		InitialQuery: "Robin Hood",
	})
	if m.activeTab != TabSearch || m.searchEditing {
		t.Fatalf("expected InitialQuery to land on TabSearch with searchEditing=false, got tab=%v editing=%v", m.activeTab, m.searchEditing)
	}
	if m.searchInput.Value() != "Robin Hood" {
		t.Fatalf("expected searchInput value Robin Hood, got %q", m.searchInput.Value())
	}

	// '/' activates searchEditing; typing 'q' stays inside input rather than quitting.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if !m.searchEditing {
		t.Fatalf("expected searchEditing=true after '/'")
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.activeTab != TabSearch || !m.searchEditing {
		t.Fatalf("expected 'q' during searchEditing not to quit")
	}
	_ = cmd

	// Simulate Enter -> searchSeq=2, followed by search results with multiple groups.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.searchEditing {
		t.Fatalf("expected searchEditing=false after Enter")
	}
	m.Update(globalSearchMsg{
		query: "Robin Hood",
		seq:   m.searchSeq,
		groups: []domain.SearchGroup{
			{
				ProviderID:   "p1",
				ProviderName: "Archive",
				Items: []domain.MediaSummary{
					{ProviderID: "p1", ID: "r1", Title: "Robin Hood 1938", MediaType: domain.MediaMovie, Year: 1938},
				},
			},
			{
				ProviderID:   "p2",
				ProviderName: "Other",
				Items: []domain.MediaSummary{
					{ProviderID: "p2", ID: "r2", Title: "Robin Hood 1973", MediaType: domain.MediaMovie, Year: 1973},
				},
			},
		},
	})
	vRows, selVis, firstHdr := m.buildSearchVisualRows(60)
	if len(vRows) != 4 || firstHdr != 0 || selVis != 1 {
		t.Fatalf("unexpected search visual rows: len=%d firstHdr=%d selVis=%d", len(vRows), firstHdr, selVis)
	}

	// '/' -> Esc preserves results without clearing.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.searchEditing || len(m.flatSearchItems) != 2 {
		t.Fatalf("expected Esc to exit editing while preserving 2 search results")
	}
}

func TestMouseHitDispatchClipboardCopyAndToggle(t *testing.T) {
	origClipboard := clipboardWrite
	var copied string
	clipboardWrite = func(text string) error {
		copied = text
		return nil
	}
	defer func() { clipboardWrite = origClipboard }()

	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Archive", true)
	registerStubProvider(pm, "p2", "Second", false)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.homeSeq = 1
	m.Update(homeLoadedMsg{
		providerID: "p1",
		seq:        1,
		res: domain.PageResult[domain.MediaSummary]{
			Items: []domain.MediaSummary{
				{ProviderID: "p1", ID: "m1", Title: "First Film", MediaType: domain.MediaMovie, Year: 1999},
				{ProviderID: "p1", ID: "m2", Title: "Second Film", MediaType: domain.MediaMovie, Year: 2001},
			},
		},
	})

	// Motion events must be ignored immediately.
	_, cmd := m.Update(tea.MouseMsg{X: 10, Y: 5, Action: tea.MouseActionMotion})
	if cmd != nil {
		t.Fatalf("expected MouseActionMotion to produce nil cmd")
	}

	// Single left-click on second Home row selects row 1 ONLY (does not open streams modal).
	frame := buildLayoutFrame(m)
	var secondRowRect, nextProvRect, searchTabRect rect
	for _, h := range frame.hits {
		if h.kind == hitMasterRow && h.index == 1 {
			secondRowRect = h.bounds
		}
		if h.kind == hitProviderNext {
			nextProvRect = h.bounds
		}
		if h.kind == hitTab && h.index == int(TabSearch) {
			searchTabRect = h.bounds
		}
	}
	m.Update(tea.MouseMsg{X: secondRowRect.x + 1, Y: secondRowRect.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.homeCursor != 1 || m.modal != modalNone || m.focus != focusMaster {
		t.Fatalf("expected single click to select row 1 only, cursor=%d modal=%v focus=%v", m.homeCursor, m.modal, m.focus)
	}

	// Clipboard copy [c] copies Master title cleanly without box borders.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if copied != "Second Film" || strings.ContainsRune(copied, '│') {
		t.Fatalf("expected 'Second Film' copied without borders, got %q", copied)
	}

	// Detail focus + [c] copies Detail title; error status takes higher precedence; stream modal takes highest precedence.
	m.details = domain.MediaDetails{ID: "m2", Title: "Detail Film"}
	m.focus = focusDetail
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if copied != "Detail Film" {
		t.Fatalf("expected Detail title copy precedence, got %q", copied)
	}
	m.statusMsg = "Stream error: connection failed"
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if copied != "Stream error: connection failed" {
		t.Fatalf("expected error status copy precedence, got %q", copied)
	}
	m.streamGroups = []qualityGroup{{quality: 720, label: "720p", sources: []domain.StreamSource{{URL: "https://cdn/720.mp4", Quality: 720}}}}
	m.streamTierCursor = 0
	m.modal = modalStreams
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if copied != "https://cdn/720.mp4" {
		t.Fatalf("expected stream URL copy precedence, got %q", copied)
	}
	m.modal = modalNone

	// Toggle mouse capture with 'm' outside modal & searchEditing.
	if !m.mouseEnabled {
		t.Fatalf("expected mouseEnabled=true initially")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if m.mouseEnabled || cmd == nil {
		t.Fatalf("expected mouseEnabled=false and DisableMouse cmd")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if !m.mouseEnabled || cmd == nil {
		t.Fatalf("expected mouseEnabled=true and EnableMouseCellMotion cmd")
	}

	// Click provider '>' button switches activeProviderID to p2.
	m.Update(tea.MouseMsg{X: nextProvRect.x, Y: nextProvRect.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.activeProviderID != "p2" {
		t.Fatalf("expected provider switch to p2 on '>' click, got %q", m.activeProviderID)
	}

	// Click [2:Search] tab switches activeTab.
	m.Update(tea.MouseMsg{X: searchTabRect.x + 1, Y: searchTabRect.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.activeTab != TabSearch {
		t.Fatalf("expected TabSearch on header tab click, got %v", m.activeTab)
	}

	// Wheel scroll inside masterRect shifts viewport offset and outside modalRect closes modal.
	m.activeTab = TabHome
	m.homeItems = nil
	for i := 0; i < 30; i++ {
		m.homeItems = append(m.homeItems, domain.MediaSummary{ProviderID: "p1", ID: fmt.Sprintf("h-%d", i), Title: fmt.Sprintf("Movie %d", i)})
	}
	m.homeCursor = 0
	m.homeVP.offset = 0
	frame = buildLayoutFrame(m)
	m.Update(tea.MouseMsg{X: frame.masterRect.x + 2, Y: frame.masterRect.y + 3, Button: tea.MouseButtonWheelDown})
	if m.homeVP.offset == 0 {
		t.Fatalf("expected wheel down inside masterRect to advance homeVP.offset")
	}

	m.modal = modalHelp
	frame = buildLayoutFrame(m)
	outsideX := 0
	if frame.modalRect.x == 0 {
		outsideX = m.width - 1
	}
	m.Update(tea.MouseMsg{X: outsideX, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.modal != modalNone {
		t.Fatalf("expected click outside modalRect to close modal")
	}
}

func TestAsyncCacheStalenessHydrationAndStreamingFlow(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Archive", true)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm}) // Store intentionally nil to prove zero SQLite I/O in Update!
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// 1. Stale seq populates previewCache without mutating currently visible Detail, then fresh cache hit hydrates synchronously with Store==nil.
	m.previewSeq = 5
	m.details = domain.MediaDetails{ID: "current", Title: "Current"}
	staleProg := map[string]domain.ProgressEntry{"e1": {EpisodeID: "e1", Completed: true}}
	m.Update(detailsLoadedMsg{
		providerID: "p1",
		mediaID:    "old-item",
		seq:        2,
		details:    domain.MediaDetails{ID: "old-item", Title: "Old Item"},
		episodes:   []domain.Episode{{EpisodeKey: "e1", Title: "Ep 1", SeasonNum: 1, EpisodeNum: 1}, {EpisodeKey: "e2", Title: "Ep 2", SeasonNum: 1, EpisodeNum: 2}},
		progress:   staleProg,
		inWatch:    true,
	})
	if m.details.ID != "current" {
		t.Fatalf("stale seq overwrote active Detail: %+v", m.details)
	}
	cached, ok := m.getPreviewCache("p1", "old-item")
	if !ok || !cached.inWatch || cached.nextEpCheck() != "e2" {
		t.Fatalf("expected old-item populated in previewCache with inWatch=true")
	}

	// Select old-item in Home and trigger scheduleMasterPreview -> synchronous cache hit hydrates inWatch, progress, nextEpisode with Store==nil.
	m.homeItems = []domain.MediaSummary{{ProviderID: "p1", ID: "old-item", Title: "Old Item"}}
	m.homeCursor = 0
	cmd := m.scheduleMasterPreview(true)
	if cmd != nil || !m.inWatchlist || m.nextEpisode == nil || m.nextEpisode.EpisodeKey != "e2" {
		t.Fatalf("expected synchronous cache hit hydration without RPC cmd, got cmd=%v inWatch=%v next=%+v", cmd != nil, m.inWatchlist, m.nextEpisode)
	}

	// 2. [Muat Lagi] merges episodes into both m.episodes and previewCache.
	m.Update(episodesLoadedMsg{
		providerID: "p1",
		mediaID:    "old-item",
		res:        domain.PageResult[domain.Episode]{Items: []domain.Episode{{EpisodeKey: "e3", Title: "Ep 3", SeasonNum: 1, EpisodeNum: 3}}, NextPage: ""},
	})
	if len(m.episodes) != 3 {
		t.Fatalf("expected 3 episodes after merge, got %d", len(m.episodes))
	}
	if ce, _ := m.getPreviewCache("p1", "old-item"); len(ce.episodes) != 3 {
		t.Fatalf("expected previewCache episodes synced to 3, got %d", len(ce.episodes))
	}

	// 3. pendingOpen opens stream load when 1-episode movie arrives.
	m.pendingOpen = pendingOpenState{active: true, providerID: "p1", mediaID: "mov-1"}
	_, openCmd := m.Update(detailsLoadedMsg{
		providerID: "p1",
		mediaID:    "mov-1",
		seq:        6,
		openOnLoad: true,
		details:    domain.MediaDetails{ID: "mov-1", Title: "Movie One", MediaType: domain.MediaMovie},
		episodes:   []domain.Episode{{EpisodeKey: "main", Title: "Full Movie"}},
	})
	if openCmd == nil || m.pendingOpen.active || m.streamProvider != "p1" || m.streamDetails.ID != "mov-1" {
		t.Fatalf("expected pendingOpen to dispatch cmdLoadStreams directly for 1-ep movie")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 4. Unified Library History Enter seeds epProgress[EpisodeID] for unfinished items.
	m.activeTab = TabLibrary
	m.libTab = libHistory
	m.Update(libraryLoadedMsg{
		continueWatching: []domain.ProgressEntry{{
			ProviderID: "p1", MediaID: "cw-1", EpisodeID: "e9", EpisodeTitle: "Ep 9",
			PositionSec: 120, DurationSec: 600, UpdatedAt: time.Now().UTC(),
			Item: domain.ItemSnapshot{ProviderID: "p1", MediaID: "cw-1", Title: "CW Show"},
		}},
	})
	m.libCursor = 0
	m.epProgress = nil
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got, ok := m.epProgress["e9"]; !ok || got.PositionSec != 120 {
		t.Fatalf("expected History Enter to seed epProgress['e9'], got %+v", m.epProgress)
	}

	// 5. progressRefreshedMsg guards on (providerID, mediaID) and preserves epCursor while recomputing nextEpisode.
	m.detProvider = "p1"
	m.details = domain.MediaDetails{ID: "series-x", Title: "Series X"}
	m.episodes = []domain.Episode{
		{EpisodeKey: "e1", Title: "Ep 1", SeasonNum: 1, EpisodeNum: 1},
		{EpisodeKey: "e2", Title: "Ep 2", SeasonNum: 1, EpisodeNum: 2},
		{EpisodeKey: "e3", Title: "Ep 3", SeasonNum: 1, EpisodeNum: 3},
	}
	m.epCursor = 2
	now := time.Now()
	m.Update(progressRefreshedMsg{
		providerID: "p1",
		mediaID:    "other-series",
		inWatch:    true,
		progress:   map[string]domain.ProgressEntry{"e1": {EpisodeID: "e1", Completed: true}},
	})
	if m.inWatchlist || m.nextEpisode != nil {
		t.Fatalf("mismatched progressRefreshedMsg mutated active Detail")
	}
	m.Update(progressRefreshedMsg{
		providerID: "p1",
		mediaID:    "series-x",
		inWatch:    true,
		progress: map[string]domain.ProgressEntry{
			"e1": {EpisodeID: "e1", Completed: true, UpdatedAt: now},
			"e2": {EpisodeID: "e2", PositionSec: 550, DurationSec: 600, UpdatedAt: now}, // exact tie broken by highest index
		},
	})
	if m.epCursor != 2 || !m.inWatchlist || m.nextEpisode == nil || m.nextEpisode.EpisodeKey != "e3" {
		t.Fatalf("expected epCursor=2 preserved and nextEpisode=e3 on progressRefreshedMsg, got epCursor=%d next=%+v", m.epCursor, m.nextEpisode)
	}

	// 6. streamAttemptMsg updates statusMsg and nil-safe Send inside cmdPlayStreams works cleanly.
	m.Update(streamAttemptMsg{idx: 2, total: 3, src: domain.StreamSource{Quality: 480, QualityLabel: "480p", Server: "Mirror"}})
	if !strings.Contains(m.statusMsg, "2/3") || !strings.Contains(m.statusMsg, "Mirror") {
		t.Fatalf("expected streamAttemptMsg status update, got %q", m.statusMsg)
	}
	playCmd := m.cmdPlayStreams("p1", m.details, m.episodes, m.episodes[0], nil, 0)
	if msg := playCmd(); msg == nil {
		t.Fatalf("expected playFinishedMsg from nil-player cmdPlayStreams")
	}

	// 7. previewCache caps at 64 entries via FIFO eviction.
	m.clearPreviewCache()
	for i := 0; i < 70; i++ {
		m.putPreviewCache("p1", fmt.Sprintf("item-%d", i), previewEntry{details: domain.MediaDetails{ID: fmt.Sprintf("item-%d", i)}})
	}
	if len(m.previewCache) != previewCacheCap {
		t.Fatalf("expected previewCache cap=%d, got %d", previewCacheCap, len(m.previewCache))
	}
	if _, stillHasOldest := m.getPreviewCache("p1", "item-0"); stillHasOldest {
		t.Fatalf("expected item-0 evicted by FIFO cache")
	}
}

func (e previewEntry) nextEpCheck() string {
	n := findNextEpisodeFromProgress(e.episodes, e.progress)
	if n == nil {
		return ""
	}
	return n.EpisodeKey
}

func TestStreamQualityGroupingAndStrictDownwardFallback(t *testing.T) {
	streams := []domain.StreamSource{
		{URL: "https://cdn/1080.mp4", Quality: 1080, QualityLabel: "1080p", Server: "Alpha"},
		{URL: "https://cdn/720-a.mp4", Quality: 720, QualityLabel: "720p HD", Server: "Server 2"},
		{URL: "https://cdn/720-b.mp4", Quality: 0, QualityLabel: "720p Backup", Server: "Beta"},
		{URL: "https://cdn/480.mp4", Quality: 0, QualityLabel: "480p Server 2", Server: "Gamma"},
		{URL: "https://cdn/auto.m3u8", Quality: 0, QualityLabel: "Server 2 Auto", Server: "Adaptive"},
	}

	groups, defIdx := groupStreamsByQuality(streams, 720)
	if len(groups) != 4 {
		t.Fatalf("expected 4 quality tiers (1080, 720, 480, Auto), got %d: %+v", len(groups), groups)
	}
	if groups[0].quality != 1080 || groups[1].quality != 720 || groups[2].quality != 480 || groups[3].quality != 0 {
		t.Fatalf("unexpected tier order: %+v", groups)
	}
	if defIdx != 1 {
		t.Fatalf("expected preferredQuality=720 to select tier index 1, got %d", defIdx)
	}

	// Picking 720p cascades 720p servers -> 480p; never 1080p, never Auto.
	chain := buildFallbackChain(groups, 1, 1, true)
	if len(chain) != 3 {
		t.Fatalf("expected 3 downward sources for 720p, got %d", len(chain))
	}
	if chain[0].URL != "https://cdn/720-b.mp4" || chain[1].URL != "https://cdn/720-a.mp4" || chain[2].URL != "https://cdn/480.mp4" {
		t.Fatalf("unexpected expanded strict downward chain: %+v", chain)
	}
	for _, s := range chain {
		if strings.Contains(s.URL, "1080") || strings.Contains(s.URL, "auto.m3u8") {
			t.Fatalf("fallback chain escaped upward or into Auto: %+v", s)
		}
	}

	// Picking Auto tries Auto only.
	autoChain := buildFallbackChain(groups, 3, 0, false)
	if len(autoChain) != 1 || autoChain[0].URL != "https://cdn/auto.m3u8" {
		t.Fatalf("expected Auto-only chain, got %+v", autoChain)
	}
}

func TestUXFeedbackFixesTabSyncStatusTimerPaginationAndLibraryDelete(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Archive", true)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// 1. Switching from Home to empty Search or empty Library clears stale Detail pane.
	var items []domain.MediaSummary
	for i := 1; i <= 30; i++ {
		items = append(items, domain.MediaSummary{
			ProviderID: "p1",
			ID:         fmt.Sprintf("id-%d", i),
			Title:      fmt.Sprintf("Film %02d", i),
			MediaType:  domain.MediaMovie,
		})
	}
	m.homeSeq = 1
	m.Update(homeLoadedMsg{providerID: "p1", seq: 1, res: domain.PageResult[domain.MediaSummary]{Items: items, NextPage: "2"}})
	if m.details.ID != "id-1" {
		t.Fatalf("expected Home detail hydrated to id-1, got %q", m.details.ID)
	}

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if m.activeTab != TabSearch || m.details.ID != "" {
		t.Fatalf("expected Search tab with no results to clear Home detail, got details.ID=%q", m.details.ID)
	}
	if !strings.Contains(m.View(), "Select an item on the left to preview.") {
		t.Fatalf("expected empty detail prompt in Search tab, got:\n%s", m.View())
	}

	// Switch back to Home, test statusClearMsg timer sequence & loading guard.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	_, toastCmd := m.Update(watchlistToggledMsg{providerID: "p1", mediaID: "id-1", inWatch: false})
	if m.statusMsg != "Removed from Watchlist" || toastCmd == nil {
		t.Fatalf("expected watchlist status toast and clear cmd, got %q cmd=%v", m.statusMsg, toastCmd != nil)
	}
	seq := m.statusSeq
	m.Update(statusClearMsg{seq: seq - 1})
	if m.statusMsg == "" {
		t.Fatalf("stale statusClearMsg cleared active status prematurely")
	}
	m.loading = true
	m.Update(statusClearMsg{seq: seq})
	if m.statusMsg == "" {
		t.Fatalf("statusClearMsg cleared status while still loading")
	}
	m.loading = false
	m.Update(statusClearMsg{seq: seq})
	if m.statusMsg != "" {
		t.Fatalf("expected matching statusClearMsg to auto-clear statusMsg, got %q", m.statusMsg)
	}

	// 2. [Load More n] keeps bottom row visible after scrolling to end of >viewport list and supports lowercase 'n' & Enter.
	m.homeCursor = len(m.homeItems) - 1
	m.syncViewports()
	if !strings.Contains(m.View(), "[Load More n]") {
		t.Fatalf("expected [Load More n] visible when at bottom item of 30-item list:\n%s", m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.homeCursor != len(m.homeItems) {
		t.Fatalf("expected Down from last item to select [Load More n] row (%d), got %d", len(m.homeItems), m.homeCursor)
	}
	_, loadMoreCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if !m.loading || loadMoreCmd == nil {
		t.Fatalf("expected lowercase 'n' on Home to trigger load more")
	}
	var more []domain.MediaSummary
	for i := 31; i <= 60; i++ {
		more = append(more, domain.MediaSummary{ProviderID: "p1", ID: fmt.Sprintf("id-%d", i), Title: fmt.Sprintf("Film %02d", i)})
	}
	m.Update(homeLoadedMsg{providerID: "p1", seq: m.homeSeq, append: true, res: domain.PageResult[domain.MediaSummary]{Items: more, NextPage: "3"}})
	m.homeCursor = len(m.homeItems) - 1
	m.syncViewports()
	if !strings.Contains(m.View(), "[Load More n]") {
		t.Fatalf("expected [Load More n] STILL visible at bottom after loading page 2 (60 items):\n%s", m.View())
	}

	// 3. Unified History merges Continue Watching + History newest-first, seeds unfinished progress on Enter, cycles cleanly with Watchlist, and dispatches delete on 'd'.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	tOlder := time.Now().Add(-10 * time.Minute)
	tNewer := time.Now().Add(-2 * time.Minute)
	m.Update(libraryLoadedMsg{
		continueWatching: []domain.ProgressEntry{
			{
				ProviderID: "p1", MediaID: "h1", EpisodeID: "ep-1", EpisodeTitle: "Ep 1",
				PositionSec: 185, DurationSec: 600, UpdatedAt: tNewer,
				Item: domain.ItemSnapshot{ProviderID: "p1", MediaID: "h1", Title: "History Film"},
			},
		},
		history: []domain.HistoryEntry{
			{
				ID: 42, ProviderID: "p1", MediaID: "h1", EpisodeID: "ep-1", EpisodeTitle: "Ep 1",
				PositionSec: 95, DurationSec: 600, WatchedAt: tOlder,
				Item: domain.ItemSnapshot{ProviderID: "p1", MediaID: "h1", Title: "History Film"},
			},
		},
	})
	if m.libTab != libHistory || len(m.historyItems) != 1 || !strings.Contains(m.View(), "[03:05/10:00]") || m.details.ID != "h1" {
		t.Fatalf("expected merged History row with newest progress tag and synced Detail preview, libTab=%v len=%d details=%q view:\n%s", m.libTab, len(m.historyItems), m.details.ID, m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got, ok := m.epProgress["ep-1"]; !ok || got.PositionSec != 185 {
		t.Fatalf("expected History Enter to seed unfinished epProgress from merged latest position, got %+v", m.epProgress)
	}
	m.loading = false
	m.modal = modalNone
	_, delCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if delCmd == nil {
		t.Fatalf("expected 'd' key in Library to return delete command")
	}
	// Right toggles between the 2 sub-tabs: History <-> Watchlist.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.libTab != libWatchlist {
		t.Fatalf("expected Right to switch to libWatchlist, got %v", m.libTab)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.libTab != libHistory {
		t.Fatalf("expected second Right to wrap back to libHistory, got %v", m.libTab)
	}
}

func TestStremioAddonAndSubtitleModalWorkflows(t *testing.T) {
	pm := plugin.NewManager(2*time.Second, 2*time.Second, 2, false)
	registerStubProvider(pm, "p1", "Provider One", true)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	homeItem := domain.MediaSummary{ProviderID: "p1", ID: "movie|tt0133093", Title: "The Matrix", Year: 1999, MediaType: domain.MediaMovie}
	eps := []domain.Episode{{EpisodeKey: "tt0133093", Title: "Full Movie"}}
	streams := []domain.StreamSource{{URL: "https://cdn.example.com/matrix.mp4", Quality: 1080, Server: "Main"}}

	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	m.Update(homeLoadedMsg{providerID: "p1", seq: m.homeSeq, res: domain.PageResult[domain.MediaSummary]{Items: []domain.MediaSummary{homeItem}}})
	m.detProvider = "p1"
	m.details = domain.MediaDetails{ProviderID: "p1", ID: "movie|tt0133093", IMDbID: "tt0133093", Title: "The Matrix", Year: 1999, MediaType: domain.MediaMovie}
	m.episodes = eps

	// 1. Stremio addon repoAddedMsg stays out of modalRepoPlugins and renders [stremio] in Repos.
	_, _ = m.Update(repoAddedMsg{
		kind: "stremio",
		stremioPlugin: domain.PluginState{
			ID: "stremio.os", Kind: "stremio", Name: "OpenSubtitles", Version: "1.0.0", Enabled: true, SourceURL: "https://os.example/manifest.json",
		},
	})
	if m.modal != modalNone || !strings.Contains(m.statusMsg, "Stremio addon") {
		t.Fatalf("expected stremio repoAddedMsg to keep modal closed and show active status, modal=%v status=%q", m.modal, m.statusMsg)
	}
	m.activeTab = TabRepos
	m.Update(reposSyncedMsg{
		plugins: []domain.PluginState{{
			ID: "stremio.os", Kind: "stremio", Name: "OpenSubtitles", Version: "1.0.0", Enabled: true, SourceURL: "https://os.example/manifest.json",
		}},
	})
	if !strings.Contains(m.View(), "[stremio,remote]") {
		t.Fatalf("expected [stremio,remote] badge in Repos view:\n%s", m.View())
	}

	// 2. Open modalSubtitles via 'S' from modalStreams and receive multiple variants per language.
	m.activeTab = TabHome
	m.streamProvider = "p1"
	m.streamDetails = m.details
	m.streamEp = m.episodes[0]
	m.streamGroups = []qualityGroup{{quality: 1080, label: "1080p", sources: streams}}
	m.modal = modalStreams
	_, fetchCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	if m.modal != modalSubtitles || fetchCmd == nil || !m.subLoading {
		t.Fatalf("expected 'S' in modalStreams to open modalSubtitles and trigger fetch, modal=%v loading=%v", m.modal, m.subLoading)
	}
	m.Update(subtitlesLoadedMsg{
		cacheKey: subtitleCacheKey("p1", "movie|tt0133093", "tt0133093"),
		tracks: []domain.SubtitleTrack{
			{URL: "https://sub.example/id1.srt", Lang: "id", Label: "Matrix.1999.WEB-DL", Source: "OpenSubtitles"},
			{URL: "https://sub.example/id2.srt", Lang: "id", Label: "Matrix.1999.BluRay", Source: "Wyzie"},
			{URL: "https://sub.example/en1.srt", Lang: "en", Label: "Matrix.1999.EN [HI]", Source: "Wyzie"},
		},
	})
	v := m.View()
	if !strings.Contains(v, "Select Subtitle (3 options)") || !strings.Contains(v, "WEB-DL") || !strings.Contains(v, "BluRay") {
		t.Fatalf("expected multiple Indonesian subtitle variants rendered in modalSubtitles:\n%s", v)
	}

	// 3. Move down to BluRay variant, pin it via Enter (returns to modalStreams with status).
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.subSelectedKey != "https://sub.example/id2.srt" || m.modal != modalStreams {
		t.Fatalf("expected Enter in modalSubtitles to pin track and return to modalStreams, key=%q modal=%v", m.subSelectedKey, m.modal)
	}

	// 4. Local subtitle input ('s' -> 'l' -> enter path) prepends Local track.
	m.modal = modalNone
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if m.modal != modalLocalSub {
		t.Fatalf("expected 'l' inside modalSubtitles to open modalLocalSub, got %v", m.modal)
	}
	m.subInput.SetValue(`"C:\subs\matrix.id.srt"`)
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalSubtitles || len(m.subTracks) != 4 || m.subTracks[0].Source != "Local" || m.subSelectedKey != `C:\subs\matrix.id.srt` {
		t.Fatalf("expected local subtitle prepended and pinned without quotes, modal=%v tracks=%+v key=%q", m.modal, m.subTracks, m.subSelectedKey)
	}
}

func TestMovieDetailOmitsEpisodeListAndReposSupportsDelete(t *testing.T) {
	pm := plugin.NewManager(2*time.Second, 2*time.Second, 2, false)
	registerStubProvider(pm, "p1", "Provider One", true)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})

	// 1. Movie detail pane should render playback action instead of "Episodes (1)" / "S01E01".
	m.activeTab = TabHome
	m.detProvider = "p1"
	m.details = domain.MediaDetails{
		ProviderID: "p1",
		ID:         "movie|tt0133093",
		Title:      "The Matrix",
		Year:       1999,
		MediaType:  domain.MediaMovie,
		Synopsis:   "A computer hacker learns about the true nature of reality.",
	}
	m.episodes = []domain.Episode{{EpisodeKey: "tt0133093", Title: "Full Movie", SeasonNum: 1, EpisodeNum: 1}}
	movieView := m.View()
	if strings.Contains(movieView, "Episodes (") || strings.Contains(movieView, "S01E01") {
		t.Fatalf("expected Movie detail pane to omit Episode/S01E01 labels, got:\n%s", movieView)
	}
	if !strings.Contains(movieView, "Play Movie [Enter]") {
		t.Fatalf("expected Movie detail pane to show Play Movie [Enter], got:\n%s", movieView)
	}

	// Series should still display Episodes (N) and S01E01.
	m.details.MediaType = domain.MediaSeries
	seriesView := m.View()
	if !strings.Contains(seriesView, "Episodes (1):") || !strings.Contains(seriesView, "S01E01") {
		t.Fatalf("expected Series detail pane to show Episodes and S01E01, got:\n%s", seriesView)
	}

	// 2. Repos detail shows [d] Delete and pressing 'd' blocks local plugin deletion,
	// while dispatching delete command for repos/remote plugins/Stremio addons.
	m.activeTab = TabRepos
	m.repos = []domain.RepoRecord{{Name: "Demo Repo", URL: "https://example.com/repo.json"}}
	m.pluginStates = []domain.PluginState{
		{ID: "local.js", Name: "Local JS", Version: "1.0.0", IsLocal: true, Enabled: true},
		{ID: "stremio.os", Kind: "stremio", Name: "OpenSubtitles", Version: "1.0.0", Enabled: true, SourceURL: "https://os.example/manifest.json"},
	}
	m.repoCursor = 0
	if !strings.Contains(m.View(), "[d] Delete") {
		t.Fatalf("expected [d] Delete button in Repos detail view:\n%s", m.View())
	}
	_, delRepoCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if delRepoCmd == nil {
		t.Fatalf("expected 'd' on repo row to dispatch delete command")
	}

	// Local plugin cannot be deleted via TUI.
	m.repoCursor = 1
	_, localCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if localCmd == nil && !strings.Contains(m.statusMsg, "folder plugins/local") {
		t.Fatalf("expected local plugin delete notice, got status=%q", m.statusMsg)
	}

	// Remote/Stremio plugin dispatches delete command.
	m.repoCursor = 2
	_, delPluginCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if delPluginCmd == nil {
		t.Fatalf("expected 'd' on remote/stremio plugin row to dispatch delete command")
	}
}

func TestStreamModalDirectAndTorrentSeparation(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	mixed := []domain.StreamSource{
		{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "Torrentio"},
		{URL: "https://cdn.example/1080.mp4", Quality: 1080, QualityLabel: "1080p", Format: "mp4", Server: "DirectHTTP"},
		{URL: "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98", Quality: 720, QualityLabel: "720p", Format: "torrent", Server: "KnightCrawler"},
	}

	det := domain.MediaDetails{ID: "tt0133093", Title: "The Matrix", MediaType: domain.MediaMovie}
	m.streamProvider = "cinemeta"
	m.streamDetails = det
	m.Update(streamsLoadedMsg{
		providerID: "cinemeta",
		details:    det,
		episode:    domain.Episode{EpisodeKey: "tt0133093", Title: "Full Movie"},
		streams:    mixed,
	})

	if m.modal != modalStreams || m.streamMode != streamModeAll {
		t.Fatalf("expected modalStreams in streamModeAll, got modal=%v mode=%v", m.modal, m.streamMode)
	}
	allView := m.View()
	if !strings.Contains(allView, "[All (3)]") || !strings.Contains(allView, "[Direct (1)]") || !strings.Contains(allView, "[Torrent (2)]") {
		t.Fatalf("expected All/Direct/Torrent counts in modal view:\n%s", allView)
	}
	if !strings.Contains(allView, "1080p (1 direct, 1 torrent)") {
		t.Fatalf("expected tier summary with direct/torrent split, got:\n%s", allView)
	}
	if gotH := lipgloss.Height(allView); gotH > 24 {
		t.Fatalf("modalStreams overflowed 24 rows: %d", gotH)
	}

	// Expand 1080p tier: Direct must be partitioned before Torrent and labeled explicitly.
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	srvView := m.View()
	if !strings.Contains(srvView, "[Direct] DirectHTTP") || !strings.Contains(srvView, "[Torrent] Torrentio") {
		t.Fatalf("expected [Direct] and [Torrent] server prefixes, got:\n%s", srvView)
	}
	if m.streamGroups[m.streamTierCursor].sources[0].Server != "DirectHTTP" {
		t.Fatalf("expected DirectHTTP first inside tier, got %+v", m.streamGroups[m.streamTierCursor].sources)
	}

	// Switch to Torrent mode via '3': only torrent sources and downward torrent fallback remain.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if m.streamMode != streamModeTorrent {
		t.Fatalf("expected streamModeTorrent, got %v", m.streamMode)
	}
	torChain := buildFallbackChain(m.streamGroups, m.streamTierCursor, m.streamServerCursor, m.streamServerExpanded)
	if len(torChain) != 2 || torChain[0].Server != "Torrentio" || torChain[1].Server != "KnightCrawler" {
		t.Fatalf("expected Torrent-only fallback chain, got %+v", torChain)
	}

	// Switch to Direct mode via Tab twice (Torrent -> Semua -> Direct): only DirectHTTP remains.
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.streamMode != streamModeAll {
		t.Fatalf("expected Tab from Torrent to wrap to Semua, got %v", m.streamMode)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.streamMode != streamModeDirect {
		t.Fatalf("expected second Tab to switch to Direct, got %v", m.streamMode)
	}
	dirChain := buildFallbackChain(m.streamGroups, m.streamTierCursor, m.streamServerCursor, m.streamServerExpanded)
	if len(dirChain) != 1 || dirChain[0].Server != "DirectHTTP" {
		t.Fatalf("expected Direct-only fallback chain, got %+v", dirChain)
	}

	// Clicking [Torrent (2)] hit region via mouse switches back to Torrent mode.
	frame := buildLayoutFrame(m)
	var torTabRect rect
	for _, h := range frame.hits {
		if h.kind == hitStreamModeTab && h.index == int(streamModeTorrent) {
			torTabRect = h.bounds
			break
		}
	}
	if torTabRect.w == 0 {
		t.Fatalf("expected hitStreamModeTab region for Torrent")
	}
	m.Update(tea.MouseMsg{X: torTabRect.x + 1, Y: torTabRect.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.streamMode != streamModeTorrent {
		t.Fatalf("expected clicking [Torrent] tab to switch to streamModeTorrent, got %v", m.streamMode)
	}

	// Empty mode guard: switching to Direct when 0 direct sources exist keeps modal open safely.
	m.Update(streamsLoadedMsg{
		providerID: "cinemeta",
		details:    domain.MediaDetails{ID: "tt0133093", Title: "The Matrix", MediaType: domain.MediaMovie},
		episode:    domain.Episode{EpisodeKey: "tt0133093", Title: "Full Movie"},
		streams:    mixed[:1], // torrent-only
	})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if m.streamMode != streamModeDirect || !strings.Contains(m.View(), "No Direct sources") {
		t.Fatalf("expected empty Direct mode notice, got:\n%s", m.View())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalStreams {
		t.Fatalf("expected Enter in empty filtered mode to keep modal open for mode switching")
	}
}

func TestSettingsTabAllCategoriesPersistenceLanguageThemeAndDiagnostics(t *testing.T) {
	tmp := t.TempDir()
	paths := config.ResolvePaths(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"), filepath.Join(tmp, "cache"))
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}
	cfg := config.Default()
	if err := config.Save(paths.ConfigFile, cfg); err != nil {
		t.Fatalf("Save initial config failed: %v", err)
	}

	// Seed cache file to verify Clear Cache.
	subCache := filepath.Join(paths.CacheDir, "subtitles", "demo.srt")
	if err := os.MkdirAll(filepath.Dir(subCache), 0o755); err != nil {
		t.Fatalf("mkdir subCache failed: %v", err)
	}
	if err := os.WriteFile(subCache, []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644); err != nil {
		t.Fatalf("write subCache failed: %v", err)
	}

	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p-en", "EnglishSource", true)
	m := NewModel(AppDeps{
		Config:  cfg,
		Paths:   paths,
		Plugins: pm,
		Version: "1.2.3",
		Commit:  "abc123",
	})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})

	// Press '5' to switch to Settings tab (default language: English).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'5'}})
	if m.activeTab != TabSettings {
		t.Fatalf("expected TabSettings, got %v", m.activeTab)
	}
	view := m.View()
	if !strings.Contains(view, "[5:Settings]") || !strings.Contains(view, "Library & Privacy") || !strings.Contains(view, "Language") {
		t.Fatalf("expected English Settings categories, got:\n%s", view)
	}

	// Switch Language System to Bahasa Indonesia (category 5, item 0) and Subtitle language to Indonesian (item 1).
	m.settingsCatCursor = int(catLanguage)
	m.focus = focusDetail
	m.settingsItemCursor = 0
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.deps.Config.UI.Language != "id" {
		t.Fatalf("expected UI.Language=id, got %q", m.deps.Config.UI.Language)
	}
	idView := m.View()
	if !strings.Contains(idView, "[5:Pengaturan]") || !strings.Contains(idView, "Bahasa Sistem") || !strings.Contains(idView, "Bahasa subtitle") {
		t.Fatalf("expected Indonesian Settings UI with Language System & Subtitle language, got:\n%s", idView)
	}

	// Default Subtitles.Languages starts at English; first Enter switches to Indonesian (fallback: English).
	m.settingsItemCursor = 1
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.deps.Config.Subtitles.Languages) < 3 || m.deps.Config.Subtitles.Languages[0] != "id" {
		t.Fatalf("expected Subtitles.Languages=[id ind en eng] after first toggle, got %v", m.deps.Config.Subtitles.Languages)
	}

	// Reload config.toml from disk to ensure persistence.
	reloaded, err := config.Load(paths.ConfigFile)
	if err != nil || reloaded.UI.Language != "id" || len(reloaded.Subtitles.Languages) < 3 || reloaded.Subtitles.Languages[0] != "id" {
		t.Fatalf("expected persisted UI.Language=id and Subtitles.Languages=id, got ui=%+v subs=%+v err=%v", reloaded.UI, reloaded.Subtitles, err)
	}

	// Toggle Subtitle language back to English.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.deps.Config.Subtitles.Languages) == 0 || m.deps.Config.Subtitles.Languages[0] != "en" {
		t.Fatalf("expected Subtitles.Languages restored to [en eng], got %v", m.deps.Config.Subtitles.Languages)
	}

	// Cycle Plugin language filter through preset options (category 2, item 3).
	m.settingsCatCursor = int(catPlugins)
	m.settingsItemCursor = 3
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.deps.Config.Plugin.LanguageFilter != "en,multi" {
		t.Fatalf("expected Plugin.LanguageFilter=en,multi after cycling once, got %q", m.deps.Config.Plugin.LanguageFilter)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.deps.Config.Plugin.LanguageFilter != "id,multi" {
		t.Fatalf("expected Plugin.LanguageFilter=id,multi after cycling twice, got %q", m.deps.Config.Plugin.LanguageFilter)
	}

	// Toggle Mouse via F2 and verify config persistence.
	_, f2Cmd := m.Update(tea.KeyMsg{Type: tea.KeyF2})
	if m.mouseEnabled || f2Cmd == nil {
		t.Fatalf("expected F2 to disable mouse and emit DisableMouse cmd")
	}
	reloaded2, _ := config.Load(paths.ConfigFile)
	if !reloaded2.UI.DisableMouse {
		t.Fatalf("expected DisableMouse=true persisted after F2")
	}

	// Switch Theme to "light" and verify theme builds cleanly.
	m.settingsCatCursor = int(catDisplay)
	m.focus = focusDetail
	m.settingsItemCursor = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // auto -> dark
	m.Update(tea.KeyMsg{Type: tea.KeyRight}) // dark -> light
	if m.deps.Config.UI.Theme != "light" {
		t.Fatalf("expected UI.Theme=light, got %q", m.deps.Config.UI.Theme)
	}

	// Toggle Incognito ON and verify [INCOGNITO] header badge renders.
	m.settingsCatCursor = int(catLibraryPrivacy)
	m.settingsItemCursor = 0
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !m.deps.Config.Privacy.Incognito || !strings.Contains(m.View(), "[INCOGNITO]") {
		t.Fatalf("expected [INCOGNITO] badge when incognito active, view:\n%s", m.View())
	}

	// Confirm dialog on Clear History.
	m.settingsItemCursor = 5 // clear_history
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalConfirm || m.confirmState.kind != confirmClearHistory {
		t.Fatalf("expected modalConfirm confirmClearHistory, got modal=%v kind=%v", m.modal, m.confirmState.kind)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Verify AutoPick skips modalStreams cleanly on streamsLoadedMsg.
	m.deps.Config.Player.AutoPick = true
	det := domain.MediaDetails{ID: "m1", Title: "AutoPick Movie", MediaType: domain.MediaMovie}
	m.streamProvider = "p-en"
	m.streamDetails = det
	m.Update(streamsLoadedMsg{
		providerID: "p-en",
		details:    det,
		episode:    domain.Episode{EpisodeKey: "main", Title: "Full Movie"},
		streams:    []domain.StreamSource{{URL: "https://cdn.example/1080.mp4", Quality: 1080, Server: "Main"}},
	})
	if m.modal == modalStreams {
		t.Fatalf("expected AutoPick=true to skip modalStreams")
	}
	// Dismiss modalPlayLoading triggered by launchPlayChain before continuing TabSettings test.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Clear Cache removes subtitle cache file.
	clearMsg := m.cmdClearCache()()
	m.Update(clearMsg)
	if _, err := os.Stat(subCache); !os.IsNotExist(err) {
		t.Fatalf("expected cmdClearCache to remove %s", subCache)
	}

	// About & Diagnostics runs inline report cleanly.
	m.settingsCatCursor = int(catAboutDiag)
	m.focus = focusMaster
	_, diagCmd := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if diagCmd == nil {
		t.Fatalf("expected entering About & Diagnostics to trigger diag command")
	}
	m.Update(diagCmd())
	diagView := m.View()
	if !strings.Contains(diagView, "mov-tui 1.2.3 (abc123)") || !strings.Contains(diagView, "Doctor: mpv") {
		t.Fatalf("expected inline About & Diagnostics info and doctor lines, got:\n%s", diagView)
	}
}

func TestStreamModalDubAndAudioSelection(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 26})

	streams := []domain.StreamSource{
		{URL: "https://cdn.example/sub-1080.m3u8", Quality: 1080, QualityLabel: "1080p", Format: "hls", Server: "AnimeSub"},
		{URL: "https://cdn.example/dub-1080.m3u8", Quality: 1080, QualityLabel: "1080p", Format: "hls", Server: "AnimeDub English Dub", Audio: "Dub:EN"},
		{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Quality: 720, QualityLabel: "720p", Format: "torrent", Server: "Torrentio", FileName: "Show.Dual.Audio.mkv"},
	}

	det := domain.MediaDetails{ID: "anime-1", Title: "Demo Anime", MediaType: domain.MediaSeries}
	m.streamProvider = "p1"
	m.streamDetails = det
	m.Update(streamsLoadedMsg{
		providerID: "p1",
		details:    det,
		episode:    domain.Episode{EpisodeKey: "ep1", Title: "Episode 1"},
		streams:    streams,
	})

	view := m.View()
	if !strings.Contains(view, "[Audio: All (3)]") || !strings.Contains(view, "[Dub/Dual (2)]") || !strings.Contains(view, "[Sub/Orig (1)]") {
		t.Fatalf("expected audio/dub filter tabs with counts, got:\n%s", view)
	}
	if !strings.Contains(view, "1080p (2 server | 1 dub)") {
		t.Fatalf("expected tier dub summary in modalStreams, got:\n%s", view)
	}

	// Expand 1080p tier and verify [Dub:EN] badge displays explicitly alongside [Direct].
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	srvView := m.View()
	if !strings.Contains(srvView, "[Direct] [Dub:EN] AnimeDub English Dub") {
		t.Fatalf("expected [Dub:EN] server tag, got:\n%s", srvView)
	}

	// Press 'a' to switch Audio filter to Dub/Dual: only Dub & Dual-Audio sources remain.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if m.streamAudioMode != audioFilterDub {
		t.Fatalf("expected streamAudioMode=audioFilterDub after 'a', got %v", m.streamAudioMode)
	}
	dubChain := buildFallbackChain(m.streamGroups, m.streamTierCursor, m.streamServerCursor, m.streamServerExpanded)
	if len(dubChain) != 2 || dubChain[0].Server != "AnimeDub English Dub" {
		t.Fatalf("expected Dub/Dual fallback chain, got %+v", dubChain)
	}

	// Mouse click [Sub/Orig (1)] switches to Sub/Orig filter cleanly.
	frame := buildLayoutFrame(m)
	var subTabRect rect
	for _, h := range frame.hits {
		if h.kind == hitStreamAudioTab && h.index == int(audioFilterSub) {
			subTabRect = h.bounds
			break
		}
	}
	if subTabRect.w == 0 {
		t.Fatalf("expected hitStreamAudioTab region for Sub/Orig")
	}
	m.Update(tea.MouseMsg{X: subTabRect.x + 1, Y: subTabRect.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.streamAudioMode != audioFilterSub {
		t.Fatalf("expected clicking Sub/Orig tab to set audioFilterSub, got %v", m.streamAudioMode)
	}
	subChain := buildFallbackChain(m.streamGroups, m.streamTierCursor, m.streamServerCursor, m.streamServerExpanded)
	if len(subChain) != 1 || subChain[0].Server != "AnimeSub" {
		t.Fatalf("expected AnimeSub only in Sub/Orig mode, got %+v", subChain)
	}
}

func TestQuitConfirmationQBackProviderKeysAndForceStop(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Provider Alpha", true)
	registerStubProvider(pm, "p2", "Provider Beta", false)

	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 115, Height: 28})

	// 1. All 5 tabs display universal Tab / Ctrl+C 2x / q navigation bar and English default UI.
	for i, keyRune := range []rune{'1', '2', '3', '4', '5'} {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{keyRune}})
		v := m.View()
		if !strings.Contains(v, "[Tab] switch pane") || !strings.Contains(v, "[Ctrl+C 2x] quit") {
			t.Fatalf("tab %d missing universal nav hints:\n%s", i+1, v)
		}
	}

	// 2. Pressing 'q' navigates back cleanly without quitting: Detail -> Master -> Home (staying alive on Home).
	m.focus = focusDetail
	_, qCmd1 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.focus != focusMaster || qCmd1 != nil {
		t.Fatalf("expected 'q' in Detail to focus Master without quit, focus=%v cmd=%v", m.focus, qCmd1)
	}
	_, qCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.activeTab != TabHome || qCmd2 != nil {
		t.Fatalf("expected 'q' on Settings master to return to Home without quit, tab=%v cmd=%v", m.activeTab, qCmd2)
	}
	_, qCmd3 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if qCmd3 != nil {
		// On Home, 'q' sets a non-quit status clear timer cmd (not tea.Quit).
		if _, isQuit := qCmd3().(tea.QuitMsg); isQuit {
			t.Fatalf("expected 'q' on Home NOT to quit app")
		}
	}

	// 3. Ctrl+C requires 2 presses to quit; another key disarms.
	_, cCmd1 := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !m.quitArmed {
		t.Fatalf("expected 1st Ctrl+C to arm quit confirmation")
	}
	if _, isQuit := cCmd1().(tea.QuitMsg); isQuit {
		t.Fatalf("expected 1st Ctrl+C NOT to emit tea.Quit")
	}
	if !strings.Contains(m.View(), "Press Ctrl+C again to quit") {
		t.Fatalf("expected quit confirmation notice in view:\n%s", m.View())
	}
	// Non-quit key disarms quit confirmation.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.quitArmed {
		t.Fatalf("expected Down key to disarm quitArmed")
	}
	// Pressing Ctrl+C twice in succession triggers tea.Quit.
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	_, cCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cCmd2 == nil {
		t.Fatalf("expected 2nd Ctrl+C to return tea.Quit cmd")
	}
	if _, isQuit := cCmd2().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected 2nd Ctrl+C cmd to produce tea.QuitMsg, got %T", cCmd2())
	}

	// 4. Home provider selector renders [P] / [p] labels and switches provider on 'p'/'P'.
	m.quitArmed = false
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	homeView := m.View()
	if !strings.Contains(homeView, "< [P] Provider Alpha (1/2) [p] >") {
		t.Fatalf("expected explicit [P]/[p] provider bar in Home, got:\n%s", homeView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if m.activeProviderID != "p2" {
		t.Fatalf("expected 'p' to switch Home provider to p2, got %q", m.activeProviderID)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'P'}})
	if m.activeProviderID != "p1" {
		t.Fatalf("expected 'P' to switch Home provider back to p1, got %q", m.activeProviderID)
	}

	// 5. Force stop ('x' / Esc) while loading/trying streams cancels active context and clears loading/playing state.
	det := domain.MediaDetails{ID: "m1", Title: "Slow Movie", MediaType: domain.MediaMovie}
	ep := domain.Episode{EpisodeKey: "main", Title: "Full Movie"}
	m.detProvider = "p1"
	m.details = det
	_ = m.startStreamLoad(ep)
	if !m.loading || m.loadCancel == nil {
		t.Fatalf("expected active cancellable stream load")
	}
	staleSeq := m.loadSeq
	if !strings.Contains(m.View(), "FORCE STOP") {
		t.Fatalf("expected FORCE STOP hint during stream loading, got:\n%s", m.View())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if m.loading || m.loadCancel != nil {
		t.Fatalf("expected 'x' force stop to cancel active loading")
	}
	// Late stream result from stopped seq must be ignored cleanly.
	m.Update(streamsLoadedMsg{
		seq:        staleSeq,
		providerID: "p1",
		details:    det,
		episode:    ep,
		streams:    []domain.StreamSource{{URL: "https://late.example/1.mp4", Quality: 1080}},
	})
	if m.modal == modalStreams {
		t.Fatalf("expected stale streamsLoadedMsg after force stop to be ignored")
	}

	// Force stop during stream playback trying/buffering cancels playCtx too.
	playCtx, playSeq := m.beginPlayContext()
	m.playing = true
	m.loading = true
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if playCtx.Err() == nil || m.playing || m.loading {
		t.Fatalf("expected Esc during active stream launch to cancel playCtx and stop playing/loading")
	}
	m.Update(playFinishedMsg{seq: playSeq, providerID: "p1", details: det, episode: ep, err: context.Canceled})
}

func TestFormatEpisodeRowAndSorting(t *testing.T) {
	sp := domain.Episode{EpisodeKey: "tt999:0:1", Title: "Mini Special", SeasonNum: 0, EpisodeNum: 1}
	s1 := domain.Episode{EpisodeKey: "tt999:1:1", Title: "Pilot", SeasonNum: 1, EpisodeNum: 1}
	s2 := domain.Episode{EpisodeKey: "tt999:2:1", Title: "Second", SeasonNum: 2, EpisodeNum: 1}
	raw := domain.Episode{EpisodeKey: "batch", Title: "Batch Torrents", SeasonNum: 0, EpisodeNum: 0}

	if got := formatEpisodeRow(sp, ""); got != "Special E01 Mini Special" {
		t.Fatalf("expected 'Special E01 Mini Special' (never S00E01), got %q", got)
	}
	if got := formatEpisodeRow(s1, ""); got != "S01E01 Pilot" {
		t.Fatalf("expected 'S01E01 Pilot', got %q", got)
	}
	if got := formatEpisodeRow(raw, ""); got != "Batch Torrents" {
		t.Fatalf("expected 'Batch Torrents', got %q", got)
	}

	sorted := sortEpisodesStable([]domain.Episode{sp, s2, s1})
	if sorted[0].EpisodeKey != "tt999:1:1" || sorted[1].EpisodeKey != "tt999:2:1" || sorted[2].EpisodeKey != "tt999:0:1" {
		t.Fatalf("expected regular seasons before specials, got %+v", sorted)
	}
}

func TestFastScrollCacheHitInvalidatesInFlightPreview(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	registerStubProvider(pm, "p1", "Archive", true)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	m.homeItems = []domain.MediaSummary{
		{ProviderID: "p1", ID: "item-a", Title: "Item A"},
		{ProviderID: "p1", ID: "item-b", Title: "Item B"},
	}
	m.putPreviewCache("p1", "item-b", previewEntry{
		details:  domain.MediaDetails{ID: "item-b", Title: "Item B", Synopsis: "Cached B"},
		episodes: []domain.Episode{{EpisodeKey: "1", Title: "Ep 1 B", SeasonNum: 1, EpisodeNum: 1}},
	})

	// 1. Focus item-a (uncached), start preview load.
	m.homeCursor = 0
	_ = m.scheduleMasterPreview(false)
	seqA := m.previewSeq

	// 2. Rapidly move to item-b (cached) -> must increment previewSeq and hydrate item-b.
	m.homeCursor = 1
	cmdB := m.scheduleMasterPreview(true)
	if cmdB != nil {
		t.Fatalf("expected cache hit to return nil cmd")
	}
	if m.previewSeq <= seqA {
		t.Fatalf("expected previewSeq (%d) to advance past seqA (%d) on cache hit", m.previewSeq, seqA)
	}
	if m.details.ID != "item-b" || len(m.episodes) != 1 {
		t.Fatalf("expected item-b hydrated with 1 episode, got id=%q eps=%d", m.details.ID, len(m.episodes))
	}

	// 3. Late detailsLoadedMsg for item-a with seqA must NOT overwrite item-b, though it caches item-a.
	m.Update(detailsLoadedMsg{
		providerID: "p1",
		mediaID:    "item-a",
		seq:        seqA,
		details:    domain.MediaDetails{ID: "item-a", Title: "Item A Full"},
		episodes:   []domain.Episode{{EpisodeKey: "1", Title: "Ep 1 A", SeasonNum: 1, EpisodeNum: 1}},
	})
	if m.details.ID != "item-b" {
		t.Fatalf("late item-a response overwrote cached item-b: %+v", m.details)
	}
	if _, ok := m.getPreviewCache("p1", "item-a"); !ok {
		t.Fatalf("expected late item-a response to still populate previewCache")
	}

	// 4. Even if seq matched current previewSeq, mismatched selected item must not overwrite right panel.
	m.Update(detailsLoadedMsg{
		providerID: "p1",
		mediaID:    "item-other",
		seq:        m.previewSeq,
		details:    domain.MediaDetails{ID: "item-other", Title: "Item Other Mismatched"},
	})
	if m.details.ID != "item-b" {
		t.Fatalf("mismatched item-other response overwrote selected item-b: %+v", m.details)
	}

	// 5. previewDebounceMsg for a now-cached item hydrates full details instead of leaving Tier-0 summary.
	m.homeCursor = 0
	_ = m.scheduleMasterPreview(true)
	// Simulate item-a cleared from cache temporarily, then cached during debounce window.
	m.details = domain.MediaDetails{ID: "item-a", Title: "Item A"}
	m.episodes = nil
	m.Update(previewDebounceMsg{
		seq:        m.previewSeq,
		providerID: "p1",
		mediaID:    "item-a",
	})
	if m.details.Title != "Item A Full" || len(m.episodes) != 1 {
		t.Fatalf("expected previewDebounceMsg cache hit to hydrate full item-a, got title=%q eps=%d", m.details.Title, len(m.episodes))
	}
}

func TestPlayLoadingModalLifecycleAndCancel(t *testing.T) {
	m := NewModel(AppDeps{Config: config.Default()})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	det := domain.MediaDetails{ID: "154587", Title: "Frieren", MediaType: domain.MediaAnime}
	ep := domain.Episode{EpisodeKey: "1", Title: "Episode 1", EpisodeNum: 1, SeasonNum: 1}
	streams := []domain.StreamSource{
		{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Format: "torrent", Quality: 1080, QualityLabel: "1080p", Server: "[SubsPlease] Torrent"},
	}

	_ = m.launchPlayChain("anime-aggregator", det, []domain.Episode{ep}, ep, streams, 0)
	if m.modal != modalPlayLoading || !m.playing || !m.loading {
		t.Fatalf("expected launchPlayChain to open modalPlayLoading, modal=%v playing=%v loading=%v", m.modal, m.playing, m.loading)
	}
	view := m.View()
	if gotH := len(strings.Split(view, "\n")); gotH > 24 {
		t.Fatalf("modalPlayLoading overflowed 24 rows: %d", gotH)
	}
	if !strings.Contains(view, "Frieren") || !strings.Contains(view, "[ Cancel (Esc) ]") {
		t.Fatalf("expected modalPlayLoading to render title and cancel button, got:\n%s", view)
	}

	// Stage update + fileName + torrent stats.
	m.Update(playStageMsg{
		seq:      m.playSeq,
		step:     3,
		total:    3,
		label:    "Buffering video & waiting for mpv...",
		detail:   "Peers: 5 active (12 connected) | Buffer: 4.2 MB / 1.2 GB",
		fileName: "[SubsPlease] Sousou no Frieren - 01 (1080p).mkv",
	})
	view = m.View()
	if !strings.Contains(view, "Step 3/3") || !strings.Contains(view, "Peers: 5 active") || !strings.Contains(view, "Sousou no Frieren - 01") {
		t.Fatalf("expected updated stage/detail/filename in modalPlayLoading, got:\n%s", view)
	}

	// ipcReadyMsg alone MUST keep modalPlayLoading open until playback actually starts (2A).
	m.Update(ipcReadyMsg{ipc: nil})
	if m.modal != modalPlayLoading || !m.loading {
		t.Fatalf("expected ipcReadyMsg before playback start to keep modalPlayLoading open, modal=%v loading=%v", m.modal, m.loading)
	}

	// playStartedMsg dismisses modalPlayLoading and updates status.
	m.Update(playStartedMsg{seq: m.playSeq})
	if m.modal != modalNone || m.loading || !strings.Contains(m.statusMsg, "Frieren") {
		t.Fatalf("expected playStartedMsg to dismiss modalPlayLoading, modal=%v loading=%v status=%q", m.modal, m.loading, m.statusMsg)
	}

	// Re-open to test Esc + outside click behavior + hitPlayCancel.
	m.playing = false
	_ = m.launchPlayChain("anime-aggregator", det, []domain.Episode{ep}, ep, streams, 0)
	frame := buildLayoutFrame(m)
	outsideX := 0
	if frame.modalRect.x == 0 {
		outsideX = m.width - 1
	}
	m.Update(tea.MouseMsg{X: outsideX, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.modal != modalPlayLoading {
		t.Fatalf("expected outside click NOT to dismiss modalPlayLoading")
	}

	// Click [ Cancel (Esc) ] button.
	var cancelHit *hitRegion
	for i := range frame.hits {
		if frame.hits[i].kind == hitPlayCancel {
			cancelHit = &frame.hits[i]
			break
		}
	}
	if cancelHit == nil {
		t.Fatalf("expected hitPlayCancel region in modalPlayLoading")
	}
	m.Update(tea.MouseMsg{X: cancelHit.bounds.x, Y: cancelHit.bounds.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.modal != modalNone || m.playing || m.loading {
		t.Fatalf("expected hitPlayCancel click to cancel playback loading, modal=%v playing=%v loading=%v", m.modal, m.playing, m.loading)
	}

	// Re-open and test Esc key cancel.
	_ = m.launchPlayChain("anime-aggregator", det, []domain.Episode{ep}, ep, streams, 0)
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != modalNone || m.playing || m.loading {
		t.Fatalf("expected Esc to cancel playback loading, modal=%v playing=%v loading=%v", m.modal, m.playing, m.loading)
	}
}

type mockAggProvider struct {
	stubProvider
}

func (m *mockAggProvider) AggregatorSpec() plugin.AggregatorSpec {
	return plugin.AggregatorSpec{Category: "anime"}
}
func (m *mockAggProvider) AltTitles(string) []string { return nil }

func TestAggregatorProgressiveStreamsModal(t *testing.T) {
	pm := plugin.NewManager(2, 3, 2, false)
	pm.RegisterProvider(&mockAggProvider{
		stubProvider: stubProvider{
			manifest: domain.PluginManifest{
				APIVersion:   domain.CurrentPluginAPIVersion,
				ID:           "anime-aggregator",
				Name:         "Anime Aggregator (All)",
				Categories:   []string{"anime"},
				Capabilities: domain.PluginCapabilities{Home: true},
			},
		},
	})

	cfg := config.Default()
	cfg.Player.AutoPick = true // Aggregator must still wait for user server pick!
	cfg.Player.PreferredQuality = 1080
	m := NewModel(AppDeps{Config: cfg, Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 24})

	m.detProvider = "anime-aggregator"
	m.details = domain.MediaDetails{ID: "154587", Title: "Frieren", MediaType: domain.MediaAnime}
	ep := domain.Episode{EpisodeKey: "1", EpisodeNum: 1, SeasonNum: 1, Title: "Episode 1"}
	m.episodes = []domain.Episode{ep}

	_ = m.startStreamLoad(ep)
	if m.modal != modalStreams || !m.streamAggregating || !m.streamServerExpanded {
		t.Fatalf("expected startStreamLoad on aggregator to open expanded modalStreams immediately, modal=%v agg=%v expanded=%v", m.modal, m.streamAggregating, m.streamServerExpanded)
	}

	// Batch 1 arrives -> must stay expanded (Option A) and NOT auto-play despite AutoPick=true.
	m.Update(streamProgressMsg{
		seq:          m.loadSeq,
		providerID:   "animo",
		providerName: "4Animo",
		completed:    1,
		total:        3,
		streams: []domain.StreamSource{
			{URL: "https://cdn.example/animo1080.m3u8", Quality: 1080, QualityLabel: "1080p", Format: "hls", Server: "[4Animo] HD-1"},
			{URL: "https://cdn.example/animo720.m3u8", Quality: 720, QualityLabel: "720p", Format: "hls", Server: "[4Animo] HD-2"},
		},
	})
	if m.modal != modalStreams || !m.streamServerExpanded {
		t.Fatalf("expected modalStreams to remain open & expanded after batch 1, modal=%v exp=%v", m.modal, m.streamServerExpanded)
	}

	// Batch 2 adds another 1080p server ahead/around; cursor on [4Animo] HD-1 must stay anchored!
	m.Update(streamProgressMsg{
		seq:          m.loadSeq,
		providerID:   "subsplease",
		providerName: "SubsPlease",
		completed:    2,
		total:        3,
		streams: []domain.StreamSource{
			{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "[SubsPlease] Torrent"},
		},
	})
	if gotH := len(strings.Split(m.View(), "\n")); gotH > 24 {
		t.Fatalf("aggregating modalStreams overflowed 24 rows: %d", gotH)
	}
	curSrc := m.streamGroups[m.streamTierCursor].sources[m.streamServerCursor]
	if curSrc.Server != "[4Animo] HD-1" {
		t.Fatalf("expected cursor to remain anchored on [4Animo] HD-1, got %q", curSrc.Server)
	}

	// User presses Enter while 3rd source is still loading -> cancels aggregation & opens modalPlayLoading.
	loadSeqBefore := m.loadSeq
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.streamAggregating || m.loadSeq == loadSeqBefore || m.modal != modalPlayLoading {
		t.Fatalf("expected Enter to stop aggregation and transition to modalPlayLoading, agg=%v modal=%v", m.streamAggregating, m.modal)
	}
}

func TestSelectOnlineTracksForInjectionAndPrepareStreamSubtitles(t *testing.T) {
	tracks := []domain.SubtitleTrack{
		{URL: "https://a/stream.srt", Lang: "id", Label: "StreamSub", Source: "Stream"},
		{URL: "https://a/id1.srt", Lang: "id", Label: "ID1", Source: "OpenSubtitles.org"},
		{URL: "https://a/id2.srt", Lang: "id", Label: "ID2", Source: "OpenSubtitles.org"},
		{URL: "https://a/id3.srt", Lang: "id", Label: "ID3", Source: "OpenSubtitles.org"},
		{URL: "https://a/id4.srt", Lang: "id", Label: "ID4", Source: "OpenSubtitles+"},
		{URL: "https://a/en1.srt", Lang: "en", Label: "EN1", Source: "OpenSubtitles+"},
		{URL: "https://a/en2.srt", Lang: "en", Label: "EN2", Source: "OpenSubtitles"},
		{URL: "https://a/fr1.srt", Lang: "fr", Label: "FR1", Source: "OpenSubtitles+"},
	}

	picked := selectOnlineTracksForInjection(tracks, []string{"id", "ind", "en", "eng"}, "", 6)
	if len(picked) != 4 {
		t.Fatalf("expected 4 curated id tracks when id exists, got %d (%+v)", len(picked), picked)
	}
	hasID4 := false
	for _, tr := range picked {
		if tr.Source == "Stream" || tr.Lang != "id" {
			t.Fatalf("unexpected non-id or stream track in curated injection: %+v", tr)
		}
		if tr.URL == "https://a/id4.srt" {
			hasID4 = true
		}
	}
	if !hasID4 {
		t.Fatalf("expected multi-source diversity including OpenSubtitles+, got %+v", picked)
	}

	fallbackPicked := selectOnlineTracksForInjection([]domain.SubtitleTrack{
		{URL: "https://a/en1.srt", Lang: "en", Label: "EN1", Source: "OpenSubtitles+"},
		{URL: "https://a/fr1.srt", Lang: "fr", Label: "FR1", Source: "OpenSubtitles+"},
	}, []string{"id", "ind", "en", "eng"}, "", 6)
	if len(fallbackPicked) != 1 || fallbackPicked[0].Lang != "en" {
		t.Fatalf("expected mandatory fallback to en when id missing, got %+v", fallbackPicked)
	}

	if rID, rEN := preferredLangRank("id", []string{"id", "ind", "en", "eng"}), preferredLangRank("en", []string{"id", "ind", "en", "eng"}); !(rID < rEN) {
		t.Fatalf("expected id rank (%d) < en rank (%d) so online id overrides bundled en", rID, rEN)
	}

	prepared := prepareStreamSubtitles(context.Background(), nil, config.Default().Subtitles, domain.StreamSource{
		Subtitles: []domain.SubtitleTrack{
			{URL: "https://cdn.example/en.srt", Lang: "en", Label: "English"},
			{URL: "https://cdn.example/pt.srt", Lang: "pt", Label: "Portuguese"},
			{URL: "https://cdn.example/id.srt", Lang: "id", Label: "Indonesian"},
		},
	}, nil, "")
	if len(prepared) != 1 || prepared[0].Lang != "en" || prepared[0].Source != "Stream" {
		t.Fatalf("expected default curated stream subtitle [en] only, got %+v", prepared)
	}

	idSubCfg := config.Default().Subtitles
	idSubCfg.Languages = []string{"id", "ind", "en", "eng"}
	preparedID := prepareStreamSubtitles(context.Background(), nil, idSubCfg, domain.StreamSource{
		Subtitles: []domain.SubtitleTrack{
			{URL: "https://cdn.example/en.srt", Lang: "en", Label: "English"},
			{URL: "https://cdn.example/pt.srt", Lang: "pt", Label: "Portuguese"},
			{URL: "https://cdn.example/id.srt", Lang: "id", Label: "Indonesian"},
		},
	}, nil, "")
	if len(preparedID) != 1 || preparedID[0].Lang != "id" || preparedID[0].Source != "Stream" {
		t.Fatalf("expected Indonesian-configured curated stream subtitle [id] only, got %+v", preparedID)
	}
}

func TestStickyPlaybackPreferencesAndSeamlessFinished(t *testing.T) {
	sig1 := NormalizeServerSignature(domain.StreamSource{Server: "[Otakudesu] ondesuhd 720p Ep 01 (Sub Indo)"})
	sig2 := NormalizeServerSignature(domain.StreamSource{Server: "[Otakudesu] ondesuhd 1080p Ep 12 (Sub Indo)"})
	if sig1 == "" || sig1 != sig2 {
		t.Fatalf("expected normalized server signature match across episodes/resolutions, got %q vs %q", sig1, sig2)
	}

	if isEpisodicMedia(domain.MediaDetails{MediaType: domain.MediaMovie}, []domain.Episode{{EpisodeKey: "main"}}) {
		t.Fatalf("expected movie not to be treated as episodic")
	}
	if !isEpisodicMedia(domain.MediaDetails{MediaType: domain.MediaAnime}, []domain.Episode{{EpisodeKey: "1"}}) {
		t.Fatalf("expected anime to be treated as episodic")
	}

	pref := domain.PlaybackPreference{
		ServerSig:  "[otakudesu] ondesuhd",
		Quality:    720,
		StreamMode: "direct",
		AudioMode:  "sub",
	}
	candidates := []domain.StreamSource{
		{URL: "https://a/1080.mp4", Server: "[4Animo] HD 1080p", Quality: 1080},
		{URL: "https://b/720.mp4", Server: "[Otakudesu] ondesuhd 720p (Sub Indo)", Quality: 720},
		{URL: "https://c/480.mp4", Server: "[Otakudesu] desuplay 480p (Sub Indo)", Quality: 480},
	}
	ranked := RankStreamsByPreference(candidates, pref)
	if len(ranked) != 3 || ranked[0].URL != "https://b/720.mp4" {
		t.Fatalf("expected saved server+quality ranked first with all fallbacks preserved, got %+v", ranked)
	}
	if ranked[1].URL != "https://c/480.mp4" {
		t.Fatalf("expected same provider fallback ranked second, got %+v", ranked)
	}

	eps := []domain.Episode{
		{EpisodeKey: "1", Title: "Ep 1", SeasonNum: 1, EpisodeNum: 1},
		{EpisodeKey: "2", Title: "Ep 2", SeasonNum: 1, EpisodeNum: 2},
	}
	if prev := findPrevEpisode(eps, eps[1]); prev == nil || prev.EpisodeKey != "1" {
		t.Fatalf("expected findPrevEpisode(Ep 2) -> Ep 1, got %+v", prev)
	}
	if prev := findPrevEpisode(eps, eps[0]); prev != nil {
		t.Fatalf("expected findPrevEpisode(Ep 1) -> nil, got %+v", prev)
	}

	m := NewModel(AppDeps{Config: config.Default()})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.detProvider = "anime-agg"
	m.details = domain.MediaDetails{ID: "154587", Title: "Frieren", MediaType: domain.MediaAnime}
	m.episodes = eps
	m.Update(playFinishedMsg{
		providerID: "anime-agg",
		details:    m.details,
		episodes:   eps,
		episode:    eps[0],
		result: player.PlayResult{
			Completed:       true,
			EndReason:       player.EndReasonQuit,
			SeamlessHandled: true,
		},
	})
	if m.modal == modalConfirm {
		t.Fatalf("expected SeamlessHandled playFinishedMsg NOT to reopen AutoNext confirmation modal")
	}
	if m.nextEpisode == nil || m.nextEpisode.EpisodeKey != "2" {
		t.Fatalf("expected nextEpisode banner updated to Ep 2, got %+v", m.nextEpisode)
	}
}

func TestLibraryContinueOpensStreamsModalImmediately(t *testing.T) {
	mgr := plugin.NewManager(2*time.Second, 3*time.Second, 2, false)
	mgr.RegisterProvider(&mockAggProvider{
		stubProvider: stubProvider{
			manifest: domain.PluginManifest{
				APIVersion:   domain.CurrentPluginAPIVersion,
				ID:           "anime-aggregator",
				Name:         "Anime Aggregator (All)",
				Categories:   []string{"anime"},
				Capabilities: domain.PluginCapabilities{Home: true},
			},
		},
	})
	registerStubProvider(mgr, "p1", "Single Provider", true)

	cfg := config.Default()
	cfg.UI.Language = "en"
	m := NewModel(AppDeps{Plugins: mgr, Config: cfg})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 24})
	m.activeTab = TabLibrary
	m.libTab = libHistory

	now := time.Now().UTC()
	m.Update(libraryLoadedMsg{
		continueWatching: []domain.ProgressEntry{
			{
				ProviderID:   "anime-aggregator",
				MediaID:      "154587",
				EpisodeID:    "2",
				EpisodeTitle: "Ep 2",
				SeasonNum:    1,
				EpisodeNum:   2,
				PositionSec:  120,
				DurationSec:  1400,
				UpdatedAt:    now,
				Item:         domain.ItemSnapshot{ProviderID: "anime-aggregator", MediaID: "154587", Title: "Frieren", MediaType: domain.MediaAnime},
			},
			{
				ProviderID:   "p1",
				MediaID:      "bb-1",
				EpisodeID:    "e3",
				EpisodeTitle: "Ep 3",
				SeasonNum:    1,
				EpisodeNum:   3,
				PositionSec:  95,
				DurationSec:  2800,
				UpdatedAt:    now.Add(-time.Minute),
				Item:         domain.ItemSnapshot{ProviderID: "p1", MediaID: "bb-1", Title: "Breaking Bad", MediaType: domain.MediaSeries},
			},
		},
	})

	// 1. Aggregator item in Library immediately opens expanded modalStreams with streamAggregating=true and seeds epProgress.
	m.libCursor = 0
	_, cmd1 := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd1 == nil || m.modal != modalStreams || !m.streamAggregating || !m.streamServerExpanded {
		t.Fatalf("expected Library Enter on aggregator to open expanded modalStreams immediately, modal=%v agg=%v exp=%v", m.modal, m.streamAggregating, m.streamServerExpanded)
	}
	if p, ok := m.epProgress["2"]; !ok || p.PositionSec != 120 {
		t.Fatalf("expected epProgress['2'] seeded with PositionSec=120, got %+v", m.epProgress)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != modalNone || m.streamAggregating {
		t.Fatalf("expected Esc to cancel aggregator stream modal, modal=%v agg=%v", m.modal, m.streamAggregating)
	}

	// 2. Non-aggregator item in Library immediately opens modalStreams with streamLoading=true and loading view.
	m.libCursor = 1
	_, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd2 == nil || m.modal != modalStreams || !m.streamLoading || m.streamAggregating {
		t.Fatalf("expected Library Enter on single provider to open modalStreams with streamLoading=true, modal=%v loading=%v agg=%v", m.modal, m.streamLoading, m.streamAggregating)
	}
	loadingView := m.View()
	if !strings.Contains(loadingView, "Fetching streams...") || !strings.Contains(loadingView, "Choose Quality (Loading...)") {
		t.Fatalf("expected modalStreams loading UI in View(), got:\n%s", loadingView)
	}

	// Premature Enter while loading must NOT close modal with an error.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != modalStreams {
		t.Fatalf("expected premature Enter while streamLoading to keep modalStreams open, got %v", m.modal)
	}

	// Receiving streamsLoadedMsg populates tiers and clears streamLoading.
	m.Update(streamsLoadedMsg{
		seq:        m.loadSeq,
		providerID: "p1",
		details:    domain.MediaDetails{ID: "bb-1", Title: "Breaking Bad", MediaType: domain.MediaSeries},
		episode:    domain.Episode{EpisodeKey: "e3", Title: "Ep 3"},
		streams:    []domain.StreamSource{{URL: "https://cdn.example/bb3.m3u8", Quality: 1080, QualityLabel: "1080p", Server: "Main"}},
	})
	if m.streamLoading || m.loading || m.modal != modalStreams || len(m.streamGroups) != 1 {
		t.Fatalf("expected streamsLoadedMsg to clear streamLoading and populate groups, streamLoading=%v modal=%v groups=%d", m.streamLoading, m.modal, len(m.streamGroups))
	}

	// 3. Re-open and verify empty/error streamsLoadedMsg closes modalStreams, and 'x' cancels cleanly.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m.libCursor = 1
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(streamsLoadedMsg{
		seq:        m.loadSeq,
		providerID: "p1",
		details:    domain.MediaDetails{ID: "bb-1"},
		episode:    domain.Episode{EpisodeKey: "e3"},
		streams:    nil,
	})
	if m.modal != modalNone || m.streamLoading {
		t.Fatalf("expected empty streamsLoadedMsg to close modalStreams and clear streamLoading, modal=%v loading=%v", m.modal, m.streamLoading)
	}

	m.libCursor = 1
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if m.modal != modalNone || m.streamLoading || m.loading {
		t.Fatalf("expected 'x' while streamLoading to close modalStreams and clear loading, modal=%v streamLoading=%v loading=%v", m.modal, m.streamLoading, m.loading)
	}
}

func TestGroupStreamsByQualityTorrentDedupeAndSeedersSort(t *testing.T) {
	fileIdx := 2
	sharedHash := "0123456789abcdef0123456789abcdef01234567"
	highHash := "fedcba9876543210fedcba9876543210fedcba98"
	lowHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	streams := []domain.StreamSource{
		{URL: "magnet:?xt=urn:btih:" + lowHash, InfoHash: lowHash, Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "LowSeed", Seeders: 3},
		{URL: "magnet:?xt=urn:btih:" + sharedHash, InfoHash: sharedHash, Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "Torrentio", Seeders: 50, FileIdx: &fileIdx, Trackers: []string{"udp://t1:1337/announce"}},
		{URL: "https://cdn.example/direct.m3u8", Quality: 1080, QualityLabel: "1080p", Format: "hls", Server: "DirectCDN"},
		{URL: "magnet:?xt=urn:btih:" + sharedHash, InfoHash: sharedHash, Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "Knaben", Seeders: 120, Trackers: []string{"udp://t1:1337/announce", "udp://t2:6969/announce"}},
		{URL: "magnet:?xt=urn:btih:" + highHash, InfoHash: highHash, Quality: 1080, QualityLabel: "1080p", Format: "torrent", Server: "YTS", Seeders: 500},
	}

	groups, _ := groupStreamsByQuality(streams, 1080)
	if len(groups) != 1 || len(groups[0].sources) != 4 {
		t.Fatalf("expected 1 group with 4 deduplicated sources (1 direct + 3 unique torrents), got %+v", groups)
	}
	got := groups[0].sources
	if got[0].Server != "DirectCDN" {
		t.Fatalf("expected DirectCDN first, got %q", got[0].Server)
	}
	if got[1].Server != "YTS" || got[1].Seeders != 500 {
		t.Fatalf("expected highest seeder torrent (500) second, got %+v", got[1])
	}
	if got[2].Seeders != 120 || got[2].FileIdx == nil || *got[2].FileIdx != 2 || len(got[2].Trackers) != 2 {
		t.Fatalf("expected merged duplicate with Seeders=120, preserved FileIdx=2, and 2 trackers, got %+v", got[2])
	}
	if got[3].Server != "LowSeed" || got[3].Seeders != 3 {
		t.Fatalf("expected lowest seeder torrent last, got %+v", got[3])
	}
}

func TestReposTabShowsRepoPluginsAndBlocksIndividualDelete(t *testing.T) {
	pm := plugin.NewManager(2*time.Second, 2*time.Second, 2, false)
	m := NewModel(AppDeps{Config: config.Default(), Plugins: pm})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.activeTab = TabRepos

	repoURL := "https://example.com/repo.json"
	m.repos = []domain.RepoRecord{{
		URL:  repoURL,
		Name: "Community Repo",
		Plugins: []domain.RepoPluginEntry{
			{ID: "repo.p1", Name: "Repo Plugin One", Version: "1.0.0", Lang: "en", Categories: []string{"movie"}, URL: "https://example.com/p1.js", SHA256: "abc"},
			{ID: "repo.p2", Name: "Repo Plugin Two", Version: "1.2.0", Lang: "multi", Categories: []string{"anime"}, URL: "https://example.com/p2.js", SHA256: "def"},
		},
	}}
	m.pluginStates = []domain.PluginState{
		{ID: "repo.p1", Name: "Repo Plugin One", Version: "1.0.0", Enabled: true, RepoURL: repoURL, SHA256: "abc"},
		{ID: "stremio.direct", Kind: "stremio", Name: "Direct Stremio", Version: "1.0.0", Enabled: true, SourceURL: "https://stremio.example/manifest.json"},
	}
	m.repoCursor = 0

	rows := m.reposRows()
	if len(rows) != 2 || !rows[0].isRepo || rows[1].isRepo {
		t.Fatalf("expected left pane to list 1 repo + 1 direct plugin only, got %+v", rows)
	}

	view := m.View()
	if !strings.Contains(view, "Direct Plugins (1):") || !strings.Contains(view, "Direct Stremio") {
		t.Fatalf("expected Direct Plugins section with Direct Stremio, got:\n%s", view)
	}
	if !strings.Contains(view, "Repo Plugin One") || !strings.Contains(view, "Repo Plugin Two") {
		t.Fatalf("expected right pane to list both plugins from selected repository, got:\n%s", view)
	}

	// Press Enter on the repository row to focus the right pane plugin list.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.focus != focusDetail {
		t.Fatalf("expected Enter on repo row to focus detail pane, got focus=%v", m.focus)
	}

	// Pressing 'd' on a repo plugin must NOT delete it and should explain enable/disable-only rule.
	_, delBlockedCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if !strings.Contains(m.statusMsg, "enabled/disabled") {
		t.Fatalf("expected repo plugin delete blocked notice, got status=%q (cmd=%v)", m.statusMsg, delBlockedCmd)
	}

	// Pressing Space on installed Repo Plugin One dispatches toggle command.
	_, toggleCmd := m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if toggleCmd == nil {
		t.Fatalf("expected Space on installed repo plugin to dispatch toggle command")
	}

	// Move down to uninstalled Repo Plugin Two and press Enter to install.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.repoDetailCursor != 1 {
		t.Fatalf("expected repoDetailCursor=1, got %d", m.repoDetailCursor)
	}
	_, installCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if installCmd == nil {
		t.Fatalf("expected Enter on uninstalled repo plugin to dispatch install command")
	}

	// Move back left and press 'd' on the Repository row to dispatch DeleteRepo.
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if m.focus != focusMaster {
		t.Fatalf("expected Left arrow to return focus to master pane")
	}
	_, delRepoCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if delRepoCmd == nil {
		t.Fatalf("expected 'd' on repo row to dispatch DeleteRepo command")
	}
}

func TestHardsubAutoHidesSubtitleControlsAndSkipsInjection(t *testing.T) {
	// 1. prepareStreamSubtitles returns nil for Hardsub streams.
	pinned := domain.SubtitleTrack{URL: "https://sub.example/id.srt", Lang: "id", Label: "ID"}
	if got := prepareStreamSubtitles(context.Background(), nil, config.Default().Subtitles, domain.StreamSource{
		URL:       "https://cdn.example/hardsub.m3u8",
		Hardsub:   true,
		Subtitles: []domain.SubtitleTrack{pinned},
	}, &pinned, subtitleTrackKey(pinned)); len(got) != 0 {
		t.Fatalf("expected prepareStreamSubtitles to return nil for hardsub stream, got %+v", got)
	}

	// 2. Detail view hides [Sub s] and blocks s/S while playingHardsub is true, and restores for softsub.
	m := NewModel(AppDeps{Config: config.Default()})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.activeTab = TabHome
	m.details = domain.MediaDetails{ID: "lk21-1", Title: "Hardsub Movie", MediaType: domain.MediaMovie}
	m.detProvider = "lk21"

	m.playing = true
	m.playingHardsub = true
	var hits []hitRegion
	detHard := m.renderDetailPane(rect{x: 0, y: 0, w: 56, h: 20}, &hits)
	if strings.Contains(detHard, "[Sub s]") {
		t.Fatalf("expected [Sub s] to be hidden during hardsub playback, got:\n%s", detHard)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.modal == modalSubtitles {
		t.Fatalf("expected 's' not to open modalSubtitles during hardsub playback")
	}

	m.playingHardsub = false
	hits = nil
	detSoft := m.renderDetailPane(rect{x: 0, y: 0, w: 56, h: 20}, &hits)
	if !strings.Contains(detSoft, "[Sub s]") {
		t.Fatalf("expected [Sub s] to be shown during softsub playback, got:\n%s", detSoft)
	}
	m.playing = false

	// 3. Stream modal hides S: sub and blocks 'S' on hardsub tiers, while allowing 'S' on softsub tiers.
	m.modal = modalStreams
	m.streamProvider = "lk21"
	m.streamDetails = m.details
	m.streamEp = domain.Episode{EpisodeKey: "main", Title: "Movie"}
	m.streamAllSources = []domain.StreamSource{
		{URL: "https://cdn.example/hs.m3u8", Quality: 1080, QualityLabel: "1080p", Format: "hls", Server: "LK21 P2P", Hardsub: true},
		{URL: "https://cdn.example/ss.m3u8", Quality: 720, QualityLabel: "720p", Format: "hls", Server: "SoftCDN", Hardsub: false},
	}
	m.streamGroups, _ = groupStreamsByQuality(m.streamAllSources, 0)
	m.streamTierCursor = 0 // 1080p (hardsub only)
	m.streamServerExpanded = true
	m.streamServerCursor = 0

	modalHardView, _ := m.renderModalOverlay(120, 34)
	if !strings.Contains(modalHardView, "[Hardsub]") {
		t.Fatalf("expected [Hardsub] badge in stream modal, got:\n%s", modalHardView)
	}
	if strings.Contains(m.contextualHints("on"), "[S] sub") || strings.Contains(modalHardView, "S: sub") {
		t.Fatalf("expected subtitle hint to be hidden on hardsub stream, footer=%q modal=\n%s", m.contextualHints("on"), modalHardView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	if m.modal != modalStreams {
		t.Fatalf("expected 'S' on hardsub stream not to leave modalStreams, got modal=%v", m.modal)
	}

	// Switch to 720p softsub tier -> [S] sub returns in footer hints and 'S' opens modalSubtitles.
	m.streamServerExpanded = false
	m.streamTierCursor = 1
	if !strings.Contains(m.contextualHints("on"), "[S] sub") {
		t.Fatalf("expected '[S] sub' hint on softsub tier, got footer=%q", m.contextualHints("on"))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	if m.modal != modalSubtitles {
		t.Fatalf("expected 'S' on softsub tier to open modalSubtitles, got modal=%v", m.modal)
	}
}
