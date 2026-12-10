package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

type layoutTier int

const (
	layoutCompact layoutTier = iota
	layoutStacked
	layoutWide
)

type rect struct {
	x int
	y int
	w int
	h int
}

func (r rect) contains(x, y int) bool {
	return r.w > 0 && r.h > 0 && x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

type hitKind int

const (
	hitNone hitKind = iota
	hitTab
	hitProviderPrev
	hitProviderNext
	hitSearchInput
	hitLibSubTab
	hitMasterRow
	hitMasterNextPage
	hitDetailPane
	hitDetailBtnPlay
	hitDetailBtnWatchlist
	hitDetailBtnNextEp
	hitDetailBtnMoreEps
	hitDetailBtnDelete
	hitDetailBtnSubtitles
	hitDetailBtnRepoAdd
	hitDetailBtnRepoSync
	hitDetailBtnRepoLogs
	hitDetailBtnRepoToggle
	hitDetailBtnRepoDelete
	hitDetailRepoPlugin
	hitDetailEpisode
	hitSettingItem
	hitModalRow
	hitStreamModeTab
	hitStreamAudioTab
	hitConfirmPrimary
	hitConfirmSecondary
	hitConfirmCancel
	hitPlayCancel
	hitModalBody
)

type hitRegion struct {
	bounds rect
	kind   hitKind
	index  int
}

type layoutFrame struct {
	tier       layoutTier
	headerRect rect
	masterRect rect
	detailRect rect
	modalRect  rect
	hits       []hitRegion
	content    string
}

type listViewport struct {
	offset int
}

func effectiveOffset(curOffset, cursor, total, visibleH, anchorHeader int) int {
	if visibleH <= 0 || total <= visibleH {
		return 0
	}
	if cursor < 0 {
		cursor = 0
	}
	if cursor >= total {
		cursor = total - 1
	}
	maxOff := total - visibleH
	off := curOffset
	if off < 0 {
		off = 0
	}
	if off > maxOff {
		off = maxOff
	}
	if cursor < off {
		off = cursor
	}
	if cursor >= off+visibleH {
		off = cursor - visibleH + 1
	}
	// Keep the first provider group header visible when item 0 is selected.
	if anchorHeader >= 0 && cursor == anchorHeader+1 && off > anchorHeader && cursor-anchorHeader < visibleH {
		off = anchorHeader
	}
	if off < 0 {
		off = 0
	}
	if off > maxOff {
		off = maxOff
	}
	return off
}

func (v *listViewport) EnsureVisible(cursor, total, visibleH int) {
	v.offset = effectiveOffset(v.offset, cursor, total, visibleH, -1)
}

func (v *listViewport) EnsureVisibleWithAnchor(cursor, total, visibleH, anchorHeader int) {
	v.offset = effectiveOffset(v.offset, cursor, total, visibleH, anchorHeader)
}

func (v *listViewport) ScrollBy(delta, total, visibleH int) {
	if visibleH <= 0 || total <= visibleH {
		v.offset = 0
		return
	}
	maxOff := total - visibleH
	next := v.offset + delta
	if next < 0 {
		next = 0
	}
	if next > maxOff {
		next = maxOff
	}
	v.offset = next
}

func classifyLayoutTier(width, height int) layoutTier {
	if width < 72 || height < 22 {
		return layoutCompact
	}
	if width >= 100 {
		return layoutWide
	}
	return layoutStacked
}

func sanitizeLine(s string) string {
	stripped := ansi.Strip(s)
	var b strings.Builder
	b.Grow(len(stripped))
	for _, r := range stripped {
		switch r {
		case '\r', '\n', '\t':
			b.WriteByte(' ')
		default:
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsControl(r) {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

func truncateLine(text string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(text, width, "…")
}

func truncatePad(text string, width int) string {
	if width <= 0 {
		return ""
	}
	trunc := ansi.Truncate(text, width, "…")
	w := ansi.StringWidth(trunc)
	if w < width {
		return trunc + strings.Repeat(" ", width-w)
	}
	return trunc
}

func formatMediaRow(summary domain.MediaSummary, width int) string {
	title := sanitizeLine(summary.Title)
	mt := sanitizeLine(string(summary.MediaType))
	var out string
	switch {
	case summary.Year > 0 && mt != "":
		out = fmt.Sprintf("%s [%s %d]", title, mt, summary.Year)
	case summary.Year > 0:
		out = fmt.Sprintf("%s [%d]", title, summary.Year)
	case mt != "":
		out = fmt.Sprintf("%s [%s]", title, mt)
	default:
		out = title
	}
	if width > 0 {
		return truncateLine(out, width)
	}
	return out
}

func formatDuration(sec float64) string {
	if sec <= 0 {
		return "00:00"
	}
	total := int(sec)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func sortEpisodesStable(eps []domain.Episode) []domain.Episode {
	sorted := append([]domain.Episode(nil), eps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		si, sj := sorted[i].SeasonNum, sorted[j].SeasonNum
		if (si > 0) != (sj > 0) {
			return si > 0 // regular seasons (1, 2, ...) before specials (0)
		}
		if si != sj {
			return si < sj
		}
		if sorted[i].EpisodeNum != sorted[j].EpisodeNum {
			return sorted[i].EpisodeNum < sorted[j].EpisodeNum
		}
		return false
	})
	return sorted
}

func findNextEpisode(eps []domain.Episode, current domain.Episode) *domain.Episode {
	if len(eps) <= 1 {
		return nil
	}
	sorted := sortEpisodesStable(eps)
	for i, ep := range sorted {
		if ep.EpisodeKey == current.EpisodeKey && i+1 < len(sorted) {
			next := sorted[i+1]
			return &next
		}
	}
	return nil
}

// findNextEpisodeFromProgress picks the episode immediately following the latest
// completed (>=90% or Completed) episode, breaking equal timestamps by highest index.
func findNextEpisodeFromProgress(eps []domain.Episode, progress map[string]domain.ProgressEntry) *domain.Episode {
	if len(eps) <= 1 || len(progress) == 0 {
		return nil
	}
	sorted := sortEpisodesStable(eps)
	bestIdx := -1
	var bestProg domain.ProgressEntry
	for i, ep := range sorted {
		p, ok := progress[ep.EpisodeKey]
		if !ok {
			continue
		}
		completed := p.Completed || (p.DurationSec > 0 && p.PositionSec/p.DurationSec >= 0.90)
		if !completed {
			continue
		}
		if bestIdx < 0 || p.UpdatedAt.After(bestProg.UpdatedAt) || (p.UpdatedAt.Equal(bestProg.UpdatedAt) && i > bestIdx) {
			bestIdx = i
			bestProg = p
		}
	}
	if bestIdx >= 0 && bestIdx+1 < len(sorted) {
		next := sorted[bestIdx+1]
		return &next
	}
	return nil
}

func footerLineCount(h int) int {
	if h >= 16 {
		return 2
	}
	return 1
}

func bodyHeightForTerm(h int) int {
	return max(1, h-1-footerLineCount(h))
}

func buildLayoutFrame(m *Model) layoutFrame {
	w := m.width
	h := m.height
	if h <= 0 || w <= 0 {
		return layoutFrame{tier: layoutCompact}
	}
	if h < 8 || w < 20 {
		notice := clampNotice(w, h, m.tr("Terminal too small (min 20x8)", "Terminal terlalu kecil (min 20x8)"))
		return layoutFrame{
			tier:    layoutCompact,
			content: notice,
		}
	}

	tier := classifyLayoutTier(w, h)
	var hits []hitRegion
	headerRect := rect{x: 0, y: 0, w: w, h: 1}
	header := m.renderHeaderLine(w, &hits)

	footerH := footerLineCount(h)
	bodyH := max(1, h-1-footerH)
	var masterRect, detailRect rect
	var bodyStr string

	switch tier {
	case layoutWide:
		masterW := max(36, w*42/100)
		if masterW >= w-20 {
			masterW = w / 2
		}
		detailW := w - masterW
		masterRect = rect{x: 0, y: 1, w: masterW, h: bodyH}
		detailRect = rect{x: masterW, y: 1, w: detailW, h: bodyH}
		left := m.renderMasterPane(masterRect, &hits)
		right := m.renderDetailPane(detailRect, &hits)
		bodyStr = joinSideBySide(left, right, masterW, detailW, bodyH)

	case layoutStacked:
		masterH := max(8, bodyH*55/100)
		if masterH >= bodyH-4 {
			masterH = max(1, bodyH-4)
		}
		detailH := bodyH - masterH
		masterRect = rect{x: 0, y: 1, w: w, h: masterH}
		detailRect = rect{x: 0, y: 1 + masterH, w: w, h: detailH}
		top := m.renderMasterPane(masterRect, &hits)
		bottom := m.renderDetailPane(detailRect, &hits)
		bodyStr = clampFrameString(top+"\n"+bottom, w, bodyH)

	case layoutCompact:
		if m.focus == focusMaster {
			masterRect = rect{x: 0, y: 1, w: w, h: bodyH}
			bodyStr = clampFrameString(m.renderMasterPane(masterRect, &hits), w, bodyH)
		} else {
			detailRect = rect{x: 0, y: 1, w: w, h: bodyH}
			bodyStr = clampFrameString(m.renderDetailPane(detailRect, &hits), w, bodyH)
		}
	}

	footer := m.renderFooterLines(w, footerH)
	bg := clampFrameString(header+"\n"+bodyStr+"\n"+footer, w, h)

	var modalRect rect
	out := bg
	if m.modal != modalNone {
		fg, modalHits := m.renderModalOverlay(w, h)
		var comp string
		comp, modalRect = overlayCenter(bg, fg, w, h)
		out = clampFrameString(comp, w, h)

		// Remap modal-local hit coordinates to terminal screen coordinates.
		remapped := make([]hitRegion, 0, len(modalHits)+1)
		for _, mh := range modalHits {
			mh.bounds.x += modalRect.x
			mh.bounds.y += modalRect.y
			remapped = append(remapped, mh)
		}
		remapped = append(remapped, hitRegion{bounds: modalRect, kind: hitModalBody})
		hits = remapped
	}

	return layoutFrame{
		tier:       tier,
		headerRect: headerRect,
		masterRect: masterRect,
		detailRect: detailRect,
		modalRect:  modalRect,
		hits:       hits,
		content:    out,
	}
}

func (m *Model) renderHeaderLine(w int, hits *[]hitRegion) string {
	brand := "mov-tui "
	curX := utf8.RuneCountInString(brand)
	styledBrand := m.theme.Header.Padding(0, 0).Render(brand)

	tabLabels := []string{
		"[1:Home]",
		"[2:Search]",
		"[3:Library]",
		"[4:Repos]",
		m.tr("[5:Settings]", "[5:Pengaturan]"),
	}
	parts := []string{styledBrand}
	for i, lbl := range tabLabels {
		lw := utf8.RuneCountInString(lbl)
		if curX < w {
			*hits = append(*hits, hitRegion{
				bounds: rect{x: curX, y: 0, w: min(lw, w-curX), h: 1},
				kind:   hitTab,
				index:  i,
			})
		}
		if Tab(i) == m.activeTab {
			parts = append(parts, m.theme.TabActive.Padding(0, 0).Render(lbl))
		} else {
			parts = append(parts, m.theme.TabInactive.Padding(0, 0).Render(lbl))
		}
		curX += lw + 1
	}

	left := strings.Join(parts, " ")
	var rightParts []string
	if m.deps.Config.Privacy.Incognito {
		rightParts = append(rightParts, m.theme.BadgeWarn.Render("[INCOGNITO]"))
	}
	if m.loading {
		rightParts = append(rightParts, m.theme.Selected.Render("["+sanitizeLine(m.sp.View())+"]"))
	}
	if len(rightParts) == 0 {
		return truncatePad(left, w)
	}
	right := strings.Join(rightParts, " ")
	rw := ansi.StringWidth(right)
	lw := ansi.StringWidth(left)
	if lw+rw+1 <= w {
		return truncatePad(left+strings.Repeat(" ", w-lw-rw)+right, w)
	}
	return truncatePad(left, w)
}

func (m *Model) renderFooterLines(w, linesCount int) string {
	mouseState := "OFF"
	if m.mouseEnabled {
		mouseState = "ON"
	}

	hints := m.contextualHints(mouseState)
	rightInfo := m.footerRightInfo()

	var line1 string
	if rightInfo == "" {
		line1 = truncatePad(m.theme.StatusBar.Padding(0, 0).Render(hints), w)
	} else {
		rw := ansi.StringWidth(rightInfo)
		maxHints := max(0, w-rw-2)
		trimmedHints := truncateLine(hints, maxHints)
		hw := ansi.StringWidth(trimmedHints)
		gap := max(1, w-hw-rw)
		line1 = truncatePad(m.theme.FooterDesc.Render(trimmedHints)+strings.Repeat(" ", gap)+rightInfo, w)
	}

	if linesCount <= 1 {
		return line1
	}
	line2 := truncatePad(m.theme.FooterDesc.Render(truncateLine(m.universalHints(mouseState), w)), w)
	return line1 + "\n" + line2
}

func (m *Model) universalHints(mouseState string) string {
	return m.tr(
		"Nav: [Tab] switch pane  [1-5] tabs  [q/Esc] back/close  [Ctrl+C 2x] quit  [m/F2] mouse:"+mouseState+"  [?] help",
		"Nav: [Tab] pindah panel  [1-5] tab  [q/Esc] kembali/tutup  [Ctrl+C 2x] keluar  [m/F2] mouse:"+mouseState+"  [?] bantuan",
	)
}

func (m *Model) contextualHints(mouseState string) string {
	stopPrefix := ""
	if m.canForceStop() {
		stopPrefix = m.tr("[x/Esc] FORCE STOP  |  ", "[x/Esc] STOP PAKSA  |  ")
	}
	if m.modal == modalStreams {
		hideSub := m.focusedStreamIsHardsub()
		if m.streamServerExpanded {
			if hideSub {
				return stopPrefix + m.tr(
					"Server: [Enter] play  [<-/h] tiers  [a] dub/audio  [Tab/1-3] direct/torrent  [c] copy  [q/Esc] close",
					"Server: [Enter] putar  [<-/h] kualitas  [a] dub/audio  [Tab/1-3] direct/torrent  [c] salin  [q/Esc] tutup",
				)
			}
			return stopPrefix + m.tr(
				"Server: [Enter] play  [<-/h] tiers  [a] dub/audio  [Tab/1-3] direct/torrent  [S] sub  [c] copy  [q/Esc] close",
				"Server: [Enter] putar  [<-/h] kualitas  [a] dub/audio  [Tab/1-3] direct/torrent  [S] sub  [c] salin  [q/Esc] tutup",
			)
		}
		if hideSub {
			return stopPrefix + m.tr(
				"Quality: [Enter] play  [->/s] servers  [a] dub/audio  [Tab/1-3] direct/torrent  [q/Esc] close",
				"Kualitas: [Enter] putar  [->/s] pilih server  [a] dub/audio  [Tab/1-3] direct/torrent  [q/Esc] tutup",
			)
		}
		return stopPrefix + m.tr(
			"Quality: [Enter] play  [->/s] servers  [a] dub/audio  [Tab/1-3] direct/torrent  [S] sub  [q/Esc] close",
			"Kualitas: [Enter] putar  [->/s] pilih server  [a] dub/audio  [Tab/1-3] direct/torrent  [S] sub  [q/Esc] tutup",
		)
	}
	if m.modal == modalSubtitles {
		return stopPrefix + m.tr(
			"Subtitles: [Enter] apply  [r] refresh  [l] local file  [q/Esc] close",
			"Subtitle: [Enter] pakai  [r] cari ulang  [l] file lokal  [q/Esc] tutup",
		)
	}
	if m.searchEditing {
		return stopPrefix + m.tr(
			"Typing: [Enter] run search  [Esc] finish typing  [Ctrl+C 2x] quit",
			"Mengetik: [Enter] cari  [Esc] selesai ketik  [Ctrl+C 2x] keluar",
		)
	}
	if classifyLayoutTier(m.width, m.height) == layoutCompact {
		return stopPrefix + m.tr(
			"[Enter] open/play  [Tab/->] detail  [q/Esc] back  [m/F2] mouse:"+mouseState+"  [?] help",
			"[Enter] buka/putar  [Tab/->] detail  [q/Esc] kembali  [m/F2] mouse:"+mouseState+"  [?] bantuan",
		)
	}
	if m.focus == focusDetail {
		switch m.activeTab {
		case TabLibrary:
			return stopPrefix + m.tr(
				"Library Detail: [Enter] play  [w] watchlist  [s] sub  [d/Del] remove  [c] copy  [q/Esc/<-] left",
				"Detail Library: [Enter] putar  [w] watchlist  [s] sub  [d/Del] hapus  [c] salin  [q/Esc/<-] kiri",
			)
		case TabRepos:
			if m.selectedRepoRecord() != nil {
				return stopPrefix + m.tr(
					"Repo Plugins: [Enter/Space] install/toggle  [u] sync  [<-/Esc] back  [L] logs",
					"Plugin Repo: [Enter/Space] pasang/toggle  [u] sync  [<-/Esc] kembali  [L] log",
				)
			}
			return stopPrefix + m.tr(
				"Plugin Detail: [Space] toggle  [u] sync  [d/Del] delete  [L] logs  [q/Esc/<-] left",
				"Detail Plugin: [Space] toggle  [u] sync  [d/Del] hapus  [L] log  [q/Esc/<-] kiri",
			)
		case TabSettings:
			return stopPrefix + m.tr(
				"Settings: [Enter/Space] edit/toggle  [+/-] step  [c] copy value  [q/Esc/<-] categories",
				"Pengaturan: [Enter/Space] ubah/toggle  [+/-] atur  [c] salin nilai  [q/Esc/<-] kategori",
			)
		default:
			return stopPrefix + m.tr(
				"Detail: [Enter] play  [w] watchlist  [s] sub  [n] next ep  [N] more eps  [PgUp/PgDn] synopsis  [q/Esc/<-] left",
				"Detail: [Enter] putar  [w] watchlist  [s] sub  [n] next ep  [N] ep lain  [PgUp/PgDn] sinopsis  [q/Esc/<-] kiri",
			)
		}
	}
	switch m.activeTab {
	case TabHome:
		moreHint := ""
		if m.homeNextPage != "" {
			moreHint = m.tr("  [n] more", "  [n] muat lagi")
		}
		return stopPrefix + m.tr(
			"Home: [p/P] switch provider"+moreHint+"  [Enter] open  [/] search  [s] sub  [c] copy",
			"Home: [p/P] ganti provider"+moreHint+"  [Enter] buka  [/] cari  [s] sub  [c] salin",
		)
	case TabSearch:
		return stopPrefix + m.tr(
			"Search: [/] type query  [Enter] open  [Tab/->] detail  [s] sub  [c] copy",
			"Search: [/] ketik query  [Enter] buka  [Tab/->] detail  [s] sub  [c] salin",
		)
	case TabLibrary:
		return stopPrefix + m.tr(
			"Library: [<-/->] History/Watchlist  [Enter] open/play  [d/Del] remove  [s] sub  [c] copy",
			"Library: [<-/->] History/Watchlist  [Enter] buka/putar  [d/Del] hapus  [s] sub  [c] salin",
		)
	case TabRepos:
		return stopPrefix + m.tr(
			"Repos: [a] add repo/addon/.js  [u] sync  [Enter/->] open  [d/Del] delete  [L] logs  [c] copy",
			"Repos: [a] tambah repo/addon/.js  [u] sync  [Enter/->] buka  [d/Del] hapus  [L] log  [c] salin",
		)
	case TabSettings:
		return stopPrefix + m.tr(
			"Settings: [Up/Down] category  [Enter/Tab/->] edit items  [q] back to Home",
			"Pengaturan: [Up/Down] kategori  [Enter/Tab/->] buka item  [q] kembali ke Home",
		)
	default:
		return stopPrefix + m.universalHints(mouseState)
	}
}

func (m *Model) footerRightInfo() string {
	counter := m.cursorCounter()
	if m.quitArmed {
		warn := m.tr("Press Ctrl+C again to quit", "Tekan Ctrl+C lagi untuk keluar")
		if counter != "" {
			return m.theme.BadgeWarn.Render(warn) + " " + m.theme.FooterKey.Render(counter)
		}
		return m.theme.BadgeWarn.Render(warn)
	}
	msg := sanitizeLine(m.statusMsg)
	switch {
	case msg != "" && counter != "":
		txt := msg + " | " + counter
		if m.hasErrorStyle() {
			return m.theme.BadgeErr.Render(txt)
		}
		if m.canForceStop() {
			return m.theme.BadgeWarn.Render(txt)
		}
		return m.theme.StatusBar.Padding(0, 0).Render(txt)
	case msg != "":
		if m.hasErrorStyle() {
			return m.theme.BadgeErr.Render(msg)
		}
		if m.canForceStop() {
			return m.theme.BadgeWarn.Render(msg)
		}
		return m.theme.StatusBar.Padding(0, 0).Render(msg)
	case counter != "":
		return m.theme.FooterKey.Render(counter)
	default:
		return ""
	}
}

func (m *Model) hasErrorStyle() bool {
	if m.statusMsg == "" {
		return false
	}
	lower := strings.ToLower(m.statusMsg)
	return strings.Contains(lower, "gagal") ||
		strings.Contains(lower, "failed") ||
		strings.Contains(lower, "error") ||
		strings.Contains(lower, "tidak ") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(lower, "unavailable")
}

func (m *Model) cursorCounter() string {
	if m.focus == focusDetail && m.activeTab != TabRepos && len(m.episodes) > 0 && !isSingleMovieDetail(m.details, m.episodes, m.epNextPage) {
		return fmt.Sprintf("%d/%d", min(m.epCursor+1, len(m.episodes)), len(m.episodes))
	}
	switch m.activeTab {
	case TabHome:
		if len(m.homeItems) > 0 {
			return fmt.Sprintf("%d/%d", min(m.homeCursor+1, len(m.homeItems)), len(m.homeItems))
		}
	case TabSearch:
		if len(m.flatSearchItems) > 0 {
			return fmt.Sprintf("%d/%d", min(m.searchCursor+1, len(m.flatSearchItems)), len(m.flatSearchItems))
		}
	case TabLibrary:
		if cnt := m.currentLibCount(); cnt > 0 {
			return fmt.Sprintf("%d/%d", min(m.libCursor+1, cnt), cnt)
		}
	case TabRepos:
		if m.focus == focusDetail {
			if r := m.selectedRepoRecord(); r != nil {
				items := m.repoDetailPlugins(*r)
				if len(items) > 0 {
					return fmt.Sprintf("%d/%d", min(m.repoDetailCursor+1, len(items)), len(items))
				}
			}
		}
		rows := m.reposRows()
		if len(rows) > 0 {
			return fmt.Sprintf("%d/%d", min(m.repoCursor+1, len(rows)), len(rows))
		}
	}
	return ""
}

func (m *Model) renderModalOverlay(screenW, screenH int) (string, []hitRegion) {
	maxModalH := min(screenH, max(6, screenH-4))
	modalW := min(screenW, max(24, min(78, screenW-6)))
	innerW := max(10, modalW-6) // DoubleBorder (2) + Padding(1, 2) (4)
	innerH := max(1, maxModalH-4)

	var lines []string
	var hits []hitRegion
	const topPad = 2 // 1 border + 1 padding(1,2)
	const leftPad = 3

	switch m.modal {
	case modalStreams:
		hdr := m.tr("Choose Quality (Auto-Fallback)", "Pilih Kualitas (Auto-Fallback)")
		if m.streamServerExpanded && m.streamTierCursor < len(m.streamGroups) {
			hdr = fmt.Sprintf(m.tr("Choose Server - %s (<-/h back)", "Pilih Server - %s (<-/h kembali)"), m.streamGroups[m.streamTierCursor].label)
		} else if m.streamServerExpanded && m.streamAggregating {
			hdr = m.tr("Choose Server (Loading...)", "Pilih Server (Memuat...)")
		} else if m.streamLoading && len(m.streamGroups) == 0 {
			hdr = m.tr("Choose Quality (Loading...)", "Pilih Kualitas (Memuat...)")
		}
		if !m.streamAggregating && m.streamAggTotal > 0 {
			hdr = fmt.Sprintf("%s (%d/%d)", hdr, max(0, m.streamAggDone-m.streamAggFailed), m.streamAggTotal)
		}
		lines = append(lines, m.theme.Title.Render(truncateLine(hdr, innerW)))
		if m.streamAggregating {
			aggProg := fmt.Sprintf("%s %s", m.sp.View(), fmt.Sprintf(m.tr("Loading servers: %d/%d done...", "Memuat server: %d/%d selesai..."), m.streamAggDone, m.streamAggTotal))
			if m.streamAggLastSrc != "" {
				aggProg += " (" + sanitizeLine(m.streamAggLastSrc) + ")"
			}
			lines = append(lines, m.theme.BadgeOK.Render(truncateLine(aggProg, innerW)))
		} else if m.streamLoading {
			loadProg := fmt.Sprintf("%s %s", m.sp.View(), m.tr("Fetching streams...", "Mengambil daftar stream..."))
			lines = append(lines, m.theme.BadgeOK.Render(truncateLine(loadProg, innerW)))
		}

		allSources := m.allModalSources()
		directCnt, torrentCnt := countStreamKinds(allSources)
		modeLabels := []string{
			fmt.Sprintf("[%s (%d)]", m.tr("All", "Semua"), directCnt+torrentCnt),
			fmt.Sprintf("[Direct (%d)]", directCnt),
			fmt.Sprintf("[Torrent (%d)]", torrentCnt),
		}
		modeBarY := topPad + len(lines)
		curX := leftPad
		var barParts []string
		for i, lbl := range modeLabels {
			segW := utf8.RuneCountInString(lbl)
			if streamFilterMode(i) == m.streamMode {
				barParts = append(barParts, m.theme.TabActive.Padding(0, 0).Render(lbl))
			} else {
				barParts = append(barParts, m.theme.TabInactive.Padding(0, 0).Render(lbl))
			}
			if curX < leftPad+innerW {
				hits = append(hits, hitRegion{
					bounds: rect{x: curX, y: modeBarY, w: min(segW, leftPad+innerW-curX), h: 1},
					kind:   hitStreamModeTab,
					index:  i,
				})
			}
			curX += segW + 1
		}
		lines = append(lines, truncatePad(strings.Join(barParts, " "), innerW))

		// Second filter bar: Dub / Sub audio track selector (always accessible with 'a' or mouse click).
		modeFiltered := filterSources(allSources, m.streamMode, audioFilterAll)
		dubCnt, subCnt := countStreamAudio(modeFiltered)
		audioLabels := []string{
			fmt.Sprintf("[Audio: %s (%d)]", m.tr("All", "Semua"), dubCnt+subCnt),
			fmt.Sprintf("[Dub/Dual (%d)]", dubCnt),
			fmt.Sprintf("[Sub/Orig (%d)]", subCnt),
		}
		audioBarY := topPad + len(lines)
		curAudioX := leftPad
		var audioParts []string
		for i, lbl := range audioLabels {
			segW := utf8.RuneCountInString(lbl)
			if streamAudioFilter(i) == m.streamAudioMode {
				audioParts = append(audioParts, m.theme.TabActive.Padding(0, 0).Render(lbl))
			} else {
				audioParts = append(audioParts, m.theme.TabInactive.Padding(0, 0).Render(lbl))
			}
			if curAudioX < leftPad+innerW {
				hits = append(hits, hitRegion{
					bounds: rect{x: curAudioX, y: audioBarY, w: min(segW, leftPad+innerW-curAudioX), h: 1},
					kind:   hitStreamAudioTab,
					index:  i,
				})
			}
			curAudioX += segW + 1
		}
		lines = append(lines, truncatePad(strings.Join(audioParts, " "), innerW))

		reserveRows := 3
		if innerH >= 6 {
			reserveRows = 4
		}
		if m.streamAggregating || m.streamLoading {
			reserveRows++
		}
		listH := max(1, innerH-reserveRows)
		total := m.streamModalRowsCount()
		cursor := m.streamTierCursor
		if m.streamServerExpanded {
			cursor = m.streamServerCursor
		}
		if total == 0 {
			emptyModeMsg := m.tr("No streams match this filter; press Tab/1-3 or 'a' to switch.", "Tidak ada stream di filter ini; tekan Tab/1-3 atau 'a' untuk ganti.")
			switch {
			case len(allSources) == 0 && m.streamAggregating:
				emptyModeMsg = fmt.Sprintf(m.tr("Collecting servers from %d sources (%d/%d)... (Esc to cancel)", "Mengumpulkan server dari %d sumber (%d/%d)... (Esc untuk batal)"), m.streamAggTotal, m.streamAggDone, m.streamAggTotal)
			case len(allSources) == 0 && m.streamLoading:
				emptyModeMsg = m.tr("Fetching stream servers... (Esc to cancel)", "Mengambil daftar server stream... (Esc untuk batal)")
			case len(allSources) == 0:
				emptyModeMsg = m.tr("No playable streams available.", "Tidak ada stream playable yang tersedia.")
			case m.streamAudioMode == audioFilterDub && dubCnt == 0:
				emptyModeMsg = m.tr("No Dub/Dual-Audio sources; press 'a' for Sub/Orig or All.", "Tidak ada sumber Dub/Dual-Audio; tekan 'a' untuk Sub/Asli atau Semua.")
			case m.streamMode == streamModeDirect && directCnt == 0:
				emptyModeMsg = m.tr("No Direct sources; press Tab/3/Torrent for other sources.", "Tidak ada sumber Direct; tekan Tab/3/Torrent untuk sumber lain.")
			case m.streamMode == streamModeTorrent && torrentCnt == 0:
				emptyModeMsg = m.tr("No Torrent sources; press Tab/2/Direct for other sources.", "Tidak ada sumber Torrent; tekan Tab/2/Direct untuk sumber lain.")
			}
			lines = append(lines, m.theme.Muted.Render(truncateLine(emptyModeMsg, innerW)))
		} else {
			effOff := effectiveOffset(m.modalVP.offset, cursor, total, listH, -1)
			for r := 0; r < listH; r++ {
				idx := effOff + r
				if idx >= total {
					break
				}
				rowY := topPad + len(lines)
				sel := idx == cursor
				prefix := "  "
				if sel {
					prefix = "> "
				}
				var raw string
				if m.streamServerExpanded && m.streamTierCursor < len(m.streamGroups) {
					s := m.streamGroups[m.streamTierCursor].sources[idx]
					srv := sanitizeLine(s.Server)
					if srv == "" {
						srv = fmt.Sprintf("Server %d", idx+1)
					}
					kindTag := "[Direct]"
					if torrent.IsTorrentSource(s) {
						kindTag = "[Torrent]"
					}
					if s.Hardsub {
						kindTag += " [Hardsub]"
					}
					_, audioBadge := classifyStreamAudio(s)
					if s.Hardsub {
						if audioBadge != "" {
							raw = fmt.Sprintf("%s%s %s %s [%s] (%s)", prefix, kindTag, audioBadge, srv, sanitizeLine(s.QualityLabel), sanitizeLine(s.Format))
						} else {
							raw = fmt.Sprintf("%s%s %s [%s] (%s)", prefix, kindTag, srv, sanitizeLine(s.QualityLabel), sanitizeLine(s.Format))
						}
					} else if audioBadge != "" {
						raw = fmt.Sprintf("%s%s %s %s [%s] (%s, %d sub)", prefix, kindTag, audioBadge, srv, sanitizeLine(s.QualityLabel), sanitizeLine(s.Format), len(s.Subtitles))
					} else {
						raw = fmt.Sprintf("%s%s %s [%s] (%s, %d sub)", prefix, kindTag, srv, sanitizeLine(s.QualityLabel), sanitizeLine(s.Format), len(s.Subtitles))
					}
				} else {
					g := m.streamGroups[idx]
					dCnt, tCnt := countStreamKinds(g.sources)
					tierDub, _ := countStreamAudio(g.sources)
					summary := fmt.Sprintf("%d server", len(g.sources))
					switch {
					case dCnt > 0 && tCnt > 0:
						summary = fmt.Sprintf("%d direct, %d torrent", dCnt, tCnt)
					case tCnt > 0:
						summary = fmt.Sprintf("%d torrent", tCnt)
					}
					if tierDub > 0 {
						summary += fmt.Sprintf(" | %d dub", tierDub)
					}
					raw = fmt.Sprintf("%s%s (%s)", prefix, g.label, summary)
				}
				rowText := truncatePad(raw, innerW)
				if sel {
					rowText = m.theme.RowSelectedActive.Padding(0, 0).Render(rowText)
				}
				lines = append(lines, rowText)
				hits = append(hits, hitRegion{bounds: rect{x: leftPad, y: rowY, w: innerW, h: 1}, kind: hitModalRow, index: idx})
			}
		}
		if len(lines) < innerH {
			hideSub := m.focusedStreamIsHardsub()
			var hint string
			if hideSub {
				hint = m.tr("Tab/1-3: All/Direct/Torrent | a: Dub/Audio | Enter: play | ->/s: servers", "Tab/1-3: Semua/Direct/Torrent | a: Dub/Audio | Enter: putar | ->/s: server")
				if m.streamServerExpanded {
					hint = m.tr("Tab/1-3: All/Direct/Torrent | a: Dub/Audio | Enter: play | <-/h: tiers", "Tab/1-3: Semua/Direct/Torrent | a: Dub/Audio | Enter: putar | <-/h: kualitas")
				}
			} else {
				hint = m.tr("Tab/1-3: All/Direct/Torrent | a: Dub/Audio | Enter: play | ->/s: servers | S: sub", "Tab/1-3: Semua/Direct/Torrent | a: Dub/Audio | Enter: putar | ->/s: server | S: sub")
				if m.streamServerExpanded {
					hint = m.tr("Tab/1-3: All/Direct/Torrent | a: Dub/Audio | Enter: play | <-/h: tiers | S: sub", "Tab/1-3: Semua/Direct/Torrent | a: Dub/Audio | Enter: putar | <-/h: kualitas | S: sub")
				}
			}
			lines = append(lines, m.theme.Muted.Render(truncateLine(hint, innerW)))
		}

	case modalPlayLoading:
		pl := m.playLoad
		headerTitle := sanitizeLine(pl.title)
		if pl.episodeTitle != "" && !strings.EqualFold(pl.episodeTitle, "main") {
			headerTitle += " - " + sanitizeLine(pl.episodeTitle)
		}
		if headerTitle == "" {
			headerTitle = m.tr("Preparing playback", "Menyiapkan pemutaran")
		}
		lines = append(lines, m.theme.Title.Render(truncateLine(fmt.Sprintf("%s %s", m.sp.View(), headerTitle), innerW)))

		kindLabel := m.tr("Stream", "Stream")
		if pl.isTorrent {
			kindLabel = "Torrent"
		}
		srvPart := sanitizeLine(pl.server)
		if srvPart == "" {
			srvPart = "Server"
		}
		qPart := sanitizeLine(pl.quality)
		if qPart != "" {
			srvPart += " • " + qPart
		}
		attemptInfo := ""
		if pl.totalAttempts > 0 {
			attemptInfo = fmt.Sprintf(" %d/%d", max(1, pl.attempt), pl.totalAttempts)
		}
		lines = append(lines, truncateLine(fmt.Sprintf("%s%s: %s", kindLabel, attemptInfo, srvPart), innerW))

		elapsedSec := 0
		if !pl.startedAt.IsZero() {
			elapsedSec = max(0, int(time.Since(pl.startedAt).Seconds()))
		}
		step := max(1, pl.stageStep)
		totSteps := max(step, pl.stageTotal)
		stageLbl := sanitizeLine(pl.stageLabel)
		if stageLbl == "" {
			stageLbl = m.tr("Connecting...", "Menghubungkan...")
		}
		lines = append(lines, m.theme.BadgeOK.Render(truncateLine(fmt.Sprintf(m.tr("Step %d/%d: %s (%ds)", "Tahap %d/%d: %s (%ds)"), step, totSteps, stageLbl, elapsedSec), innerW)))

		if pl.fileName != "" && len(lines) < innerH-2 {
			lines = append(lines, m.theme.Muted.Render(truncateLine("File: "+sanitizeLine(filepath.Base(pl.fileName)), innerW)))
		}
		if pl.detailLine != "" && len(lines) < innerH-2 {
			lines = append(lines, truncateLine(sanitizeLine(pl.detailLine), innerW))
		}
		if len(lines) < innerH-2 {
			lines = append(lines, "")
		}
		if len(lines) < innerH {
			btnLbl := m.tr("[ Cancel (Esc) ]", "[ Batal (Esc) ]")
			btnY := topPad + len(lines)
			btnW := min(innerW, utf8.RuneCountInString(btnLbl))
			hits = append(hits, hitRegion{
				bounds: rect{x: leftPad, y: btnY, w: btnW, h: 1},
				kind:   hitPlayCancel,
			})
			lines = append(lines, m.theme.RowSelectedActive.Padding(0, 0).Render(btnLbl))
		}
		if len(lines) < innerH {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Press Esc to cancel playback loading anytime", "Tekan Esc untuk membatalkan loading pemutaran kapan saja"), innerW)))
		}

	case modalSubtitles:
		title := fmt.Sprintf(m.tr("Select Subtitle (%d options)", "Pilih Subtitle (%d opsi)"), len(m.subTracks))
		if m.subLoading {
			title = m.tr("Select Subtitle (loading online sources...)", "Pilih Subtitle (memuat sumber online...)")
		} else if m.activeIPC != nil {
			title += " [Live mpv]"
		}
		lines = append(lines, m.theme.Title.Render(truncateLine(title, innerW)))
		if len(m.subTracks) == 0 {
			emptyMsg := m.tr("No subtitles found yet. Press 'r' to retry or 'l' to load a local file.", "Belum ada subtitle ditemukan. Tekan 'r' cari ulang atau 'l' muat file lokal.")
			if m.subLoading {
				emptyMsg = m.tr("Searching subtitles on OpenSubtitles & active addons...", "Mencari subtitle di OpenSubtitles & addon aktif...")
			}
			lines = append(lines, m.theme.Muted.Render(truncateLine(emptyMsg, innerW)))
		} else {
			listH := max(1, innerH-2)
			effOff := effectiveOffset(m.modalVP.offset, m.subCursor, len(m.subTracks), listH, -1)
			for r := 0; r < listH; r++ {
				idx := effOff + r
				if idx >= len(m.subTracks) {
					break
				}
				tr := m.subTracks[idx]
				rowY := topPad + len(lines)
				sel := idx == m.subCursor
				prefix := "  "
				if sel {
					prefix = "> "
				}
				pin := ""
				if m.subSelectedKey != "" && subtitleTrackKey(tr) == m.subSelectedKey {
					pin = "* "
				}
				src := sanitizeLine(tr.Source)
				if src == "" {
					src = "Online"
				}
				badge := ""
				if tr.HashMatched {
					badge = "[Exact] "
				} else if tr.MatchScore >= subtitles.HighConfidenceMatchScore {
					badge = "[Match] "
				}
				raw := fmt.Sprintf("%s%s[%s] %s%s (%s)", prefix, pin, sanitizeLine(tr.Lang), badge, sanitizeLine(tr.Label), src)
				rowText := truncatePad(raw, innerW)
				if sel {
					rowText = m.theme.RowSelectedActive.Padding(0, 0).Render(rowText)
				}
				lines = append(lines, rowText)
				hits = append(hits, hitRegion{bounds: rect{x: leftPad, y: rowY, w: innerW, h: 1}, kind: hitModalRow, index: idx})
			}
		}
		if len(lines) < innerH {
			hint := m.tr("Enter: select | r: retry | l: local file | q/Esc: close", "Enter: pilih | r: cari ulang | l: file lokal | q/Esc: tutup")
			if m.activeIPC != nil {
				hint = m.tr("Enter: apply live in mpv | r: retry | l: local file | q/Esc: close", "Enter: pakai di mpv sekarang | r: cari ulang | l: file lokal | q/Esc: tutup")
			}
			lines = append(lines, m.theme.Muted.Render(truncateLine(hint, innerW)))
		}

	case modalLocalSub:
		lines = append(lines,
			m.theme.Title.Render(truncateLine(m.tr("Load Local Subtitle (.srt / .ass / .vtt)", "Muat Subtitle Lokal (.srt / .ass / .vtt)"), innerW)),
			"",
			truncateLine(m.subInput.View(), innerW),
			"",
			m.theme.Muted.Render(truncateLine(m.tr("Enter: load | Esc: cancel", "Enter: muat | Esc: batal"), innerW)),
		)

	case modalAddRepo:
		lines = append(lines,
			m.theme.Title.Render(truncateLine(m.tr("Add repo.json / Stremio manifest.json / .js plugin", "Tambah URL repo.json / Stremio manifest.json / plugin .js"), innerW)),
			"",
			truncateLine(m.repoInput.View(), innerW),
			"",
			m.theme.Muted.Render(truncateLine(m.tr("Enter: save | Esc: cancel", "Enter: simpan | Esc: batal"), innerW)),
		)

	case modalRepoPlugins:
		if m.pendingRepoMF == nil {
			lines = append(lines, m.theme.Muted.Render(m.tr("No repo manifest loaded.", "Tidak ada manifest repo.")))
			break
		}
		lines = append(lines, m.theme.Title.Render(truncateLine(m.tr("Install Plugin from ", "Install Plugin dari ")+sanitizeLine(m.pendingRepoMF.Name), innerW)))
		listH := max(1, innerH-2)
		total := len(m.pendingRepoMF.Plugins)
		effOff := effectiveOffset(m.modalVP.offset, m.repoPlgCursor, total, listH, -1)
		for r := 0; r < listH; r++ {
			idx := effOff + r
			if idx >= total {
				break
			}
			p := m.pendingRepoMF.Plugins[idx]
			rowY := topPad + len(lines)
			sel := idx == m.repoPlgCursor
			prefix := "  "
			if sel {
				prefix = "> "
			}
			compat := fmt.Sprintf("api v%d", p.APIVersion)
			if p.APIVersion != domain.CurrentPluginAPIVersion {
				compat = fmt.Sprintf("incompat api v%d", p.APIVersion)
			}
			rowText := truncatePad(fmt.Sprintf("%s%s v%s [%s]", prefix, sanitizeLine(p.Name), sanitizeLine(p.Version), compat), innerW)
			if sel {
				rowText = m.theme.RowSelectedActive.Padding(0, 0).Render(rowText)
			}
			lines = append(lines, rowText)
			hits = append(hits, hitRegion{bounds: rect{x: leftPad, y: rowY, w: innerW, h: 1}, kind: hitModalRow, index: idx})
		}
		if len(lines) < innerH {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Enter: install | q/Esc: close", "Enter: install | q/Esc: tutup"), innerW)))
		}

	case modalLogs:
		lines = append(lines, m.theme.Title.Render(truncateLine("Plugin Console Logs", innerW)))
		if len(m.logs) == 0 {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("No console.log output from plugins yet.", "Belum ada console.log dari plugin."), innerW)))
		} else {
			listH := max(1, innerH-2)
			effOff := min(max(0, m.modalVP.offset), max(0, len(m.logs)-listH))
			for r := 0; r < listH; r++ {
				idx := effOff + r
				if idx >= len(m.logs) {
					break
				}
				lines = append(lines, truncateLine(sanitizeLine(m.logs[idx]), innerW))
			}
		}
		if len(lines) < innerH {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Up/Down/Wheel: scroll | q/Esc: close", "Up/Down/Wheel: scroll | q/Esc: tutup"), innerW)))
		}

	case modalHelp:
		helpLines := []string{
			m.tr("1-5: Switch Tabs | Tab/Shift+Tab: Switch Pane | q/Esc: Back / Close", "1-5: Pindah Tab | Tab/Shift+Tab: Pindah Panel | q/Esc: Kembali / Tutup"),
			m.tr("Ctrl+C (2x): Quit App | x / Esc (while loading): Force Stop Stream", "Ctrl+C (2x): Keluar Aplikasi | x / Esc (saat loading): Stop Paksa Stream"),
			m.tr("Home: p/P (or [/]) Switch Provider | /: Global Search | Enter: Open / Play", "Home: p/P (atau [/]) Ganti Provider | /: Global Search | Enter: Buka / Putar"),
			m.tr("Streams: Tab/1-3: All/Direct/Torrent | a: Dub/Dual/Sub | ->/s: Servers | S: Subtitles", "Streams: Tab/1-3: Semua/Direct/Torrent | a: Dub/Dual/Sub | ->/s: Server | S: Subtitle"),
			m.tr("Detail & Library: w: Watchlist | n/N: Next Ep / More | d/Del: Delete | c: Copy | m/F2: Mouse", "Detail & Library: w: Watchlist | n/N: Next Ep / Muat Lagi | d/Del: Hapus | c: Salin | m/F2: Mouse"),
			m.tr("Repos: a: Add Repo/Stremio/.js | u: Sync | Space: Toggle | d/Del: Delete | L: Logs", "Repos: a: Tambah Repo/Stremio/.js | u: Sync | Space: Toggle | d/Del: Hapus | L: Log"),
		}
		lines = append(lines, m.theme.Title.Render(truncateLine(m.tr("mov-tui Keyboard Shortcuts", "Pintasan Keyboard mov-tui"), innerW)))
		listH := max(1, innerH-2)
		effOff := min(max(0, m.modalVP.offset), max(0, len(helpLines)-listH))
		for r := 0; r < listH; r++ {
			idx := effOff + r
			if idx >= len(helpLines) {
				break
			}
			lines = append(lines, truncateLine(helpLines[idx], innerW))
		}
		if len(lines) < innerH {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("q/Esc: close", "q/Esc: tutup"), innerW)))
		}

	case modalSettingEdit:
		lines = append(lines,
			m.theme.Title.Render(truncateLine(m.settingEditTitle, innerW)),
			truncateLine(m.settingInput.View(), innerW),
			m.theme.Muted.Render(truncateLine(m.tr("Enter: save | Esc: cancel", "Enter: simpan | Esc: batal"), innerW)),
		)

	case modalConfirm:
		title, body, primaryBtn, secondaryBtn, cancelBtn := m.confirmModalContent()
		lines = append(lines, m.theme.Title.Render(truncateLine(title, innerW)))
		for _, bl := range wrapText(body, innerW) {
			if len(lines) >= innerH-2 {
				break
			}
			lines = append(lines, truncateLine(bl, innerW))
		}
		btnY := topPad + len(lines)
		curX := leftPad
		var bParts []string
		addBtn := func(lbl string, kind hitKind, styleFn func(string) string) {
			if lbl == "" {
				return
			}
			bw := utf8.RuneCountInString(lbl)
			if curX < leftPad+innerW {
				hits = append(hits, hitRegion{bounds: rect{x: curX, y: btnY, w: min(bw, leftPad+innerW-curX), h: 1}, kind: kind})
			}
			bParts = append(bParts, styleFn(lbl))
			curX += bw + 2
		}
		addBtn(primaryBtn, hitConfirmPrimary, func(s string) string { return m.theme.BadgeOK.Render(s) })
		addBtn(secondaryBtn, hitConfirmSecondary, func(s string) string { return m.theme.Selected.Render(s) })
		addBtn(cancelBtn, hitConfirmCancel, func(s string) string { return m.theme.Muted.Render(s) })
		lines = append(lines, truncatePad(strings.Join(bParts, "  "), innerW))
	}

	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	modalStyle := m.theme.Modal.Width(modalW - 2)
	rendered := modalStyle.Render(strings.Join(lines, "\n"))
	clamped := clampFrameString(rendered, modalW, maxModalH)
	return clamped, hits
}

func renderPaneBox(title string, focused bool, bounds rect, innerLines []string, theme Theme) string {
	if bounds.w <= 0 || bounds.h <= 0 {
		return ""
	}
	innerW := max(1, bounds.w-4)
	innerH := max(1, bounds.h-2)

	padded := make([]string, innerH)
	for i := 0; i < innerH; i++ {
		if i < len(innerLines) {
			padded[i] = truncatePad(innerLines[i], innerW)
		} else {
			padded[i] = strings.Repeat(" ", innerW)
		}
	}

	style := theme.PaneInactive
	if focused {
		style = theme.PaneActive
	}
	rendered := style.Width(max(1, bounds.w-2)).Height(innerH).Render(strings.Join(padded, "\n"))
	_ = title // Border renders cleanly; title fits inside inner header or pane chrome.
	return clampBoxExact(rendered, bounds.w, bounds.h)
}

func joinSideBySide(left, right string, leftW, rightW, height int) string {
	lLines := normalizeLines(left, leftW, height)
	rLines := normalizeLines(right, rightW, height)
	out := make([]string, height)
	for i := 0; i < height; i++ {
		out[i] = lLines[i] + rLines[i]
	}
	return strings.Join(out, "\n")
}

func overlayCenter(bg, fg string, width, height int) (string, rect) {
	if width <= 0 || height <= 0 {
		return "", rect{}
	}
	bgLines := normalizeLines(bg, width, height)
	rawFg := strings.Split(strings.TrimRight(fg, "\r\n"), "\n")
	if len(rawFg) > height {
		rawFg = rawFg[:height]
	}
	fgH := len(rawFg)
	fgW := 0
	for _, l := range rawFg {
		if lw := ansi.StringWidth(l); lw > fgW {
			fgW = lw
		}
	}
	if fgW > width {
		fgW = width
	}
	startX := max(0, (width-fgW)/2)
	startY := max(0, (height-fgH)/2)

	out := append([]string(nil), bgLines...)
	for i := 0; i < fgH && startY+i < height; i++ {
		y := startY + i
		bgLine := out[y]
		left := ansi.Cut(bgLine, 0, startX)
		right := ansi.Cut(bgLine, startX+fgW, width)
		fgLine := truncatePad(rawFg[i], fgW)
		out[y] = truncatePad(left+"\x1b[0m"+fgLine+"\x1b[0m"+right, width)
	}
	return strings.Join(out, "\n"), rect{x: startX, y: startY, w: fgW, h: fgH}
}

func normalizeLines(s string, width, height int) []string {
	raw := strings.Split(s, "\n")
	out := make([]string, height)
	for i := 0; i < height; i++ {
		if i < len(raw) {
			out[i] = truncatePad(raw[i], width)
		} else {
			out[i] = strings.Repeat(" ", max(0, width))
		}
	}
	return out
}

func clampBoxExact(s string, width, height int) string {
	return strings.Join(normalizeLines(s, width, height), "\n")
}

func clampFrameString(s string, maxW, maxH int) string {
	if maxH <= 0 || maxW <= 0 {
		return ""
	}
	raw := strings.Split(s, "\n")
	if len(raw) > maxH {
		raw = raw[:maxH]
	}
	for i, l := range raw {
		if ansi.StringWidth(l) > maxW {
			raw[i] = ansi.Truncate(l, maxW, "")
		}
	}
	return strings.Join(raw, "\n")
}

func clampNotice(w, h int, msg string) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	line := ansi.Truncate(msg, w, "")
	return lipgloss.NewStyle().MaxWidth(w).Render(line)
}
