package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/Zetyurko/mov-tui/internal/domain"
)

type searchVisualRow struct {
	isHeader bool
	groupIdx int
	flatIdx  int
	text     string
	hasErr   bool
}

type repoMasterRow struct {
	isRepo    bool
	repoIdx   int
	pluginIdx int
}

type repoDetailItem struct {
	entry       domain.RepoPluginEntry
	installed   bool
	state       domain.PluginState
	updateAvail bool
}

func (m *Model) isRepoOwnedPlugin(p domain.PluginState) bool {
	if p.IsLocal || strings.TrimSpace(p.RepoURL) == "" {
		return false
	}
	return slices.ContainsFunc(m.repos, func(r domain.RepoRecord) bool {
		return r.URL == p.RepoURL
	})
}

func (m *Model) reposRows() []repoMasterRow {
	rows := make([]repoMasterRow, 0, len(m.repos)+len(m.pluginStates))
	for i := range m.repos {
		rows = append(rows, repoMasterRow{isRepo: true, repoIdx: i})
	}
	for i, p := range m.pluginStates {
		if m.isRepoOwnedPlugin(p) {
			continue
		}
		rows = append(rows, repoMasterRow{isRepo: false, pluginIdx: i})
	}
	return rows
}

func (m *Model) selectedRepoRecord() *domain.RepoRecord {
	rows := m.reposRows()
	if m.repoCursor < 0 || m.repoCursor >= len(rows) {
		return nil
	}
	row := rows[m.repoCursor]
	if !row.isRepo || row.repoIdx < 0 || row.repoIdx >= len(m.repos) {
		return nil
	}
	return &m.repos[row.repoIdx]
}

func (m *Model) repoDetailPlugins(r domain.RepoRecord) []repoDetailItem {
	byID := make(map[string]domain.PluginState, len(m.pluginStates))
	for _, p := range m.pluginStates {
		byID[p.ID] = p
	}
	seen := make(map[string]bool, len(r.Plugins))
	items := make([]repoDetailItem, 0, len(r.Plugins))
	for _, entry := range r.Plugins {
		seen[entry.ID] = true
		st, ok := byID[entry.ID]
		upd := false
		if ok && !st.IsLocal {
			if entry.SHA256 != "" && st.SHA256 != "" && !strings.EqualFold(entry.SHA256, st.SHA256) {
				upd = true
			} else if entry.Version != "" && st.Version != "" && entry.Version != st.Version {
				upd = true
			}
		}
		items = append(items, repoDetailItem{
			entry:       entry,
			installed:   ok,
			state:       st,
			updateAvail: upd,
		})
	}
	for _, p := range m.pluginStates {
		if p.IsLocal || p.RepoURL != r.URL || seen[p.ID] {
			continue
		}
		items = append(items, repoDetailItem{
			entry: domain.RepoPluginEntry{
				APIVersion: p.APIVersion,
				Kind:       p.Kind,
				ID:         p.ID,
				Name:       p.Name,
				Version:    p.Version,
				Categories: p.Categories,
				URL:        p.SourceURL,
				SHA256:     p.SHA256,
			},
			installed: true,
			state:     p,
		})
	}
	return items
}

func (m *Model) buildSearchVisualRows(innerW int) ([]searchVisualRow, int, int) {
	if len(m.searchGroups) == 0 {
		return nil, -1, -1
	}
	var rows []searchVisualRow
	flatIdx := 0
	selectedVisual := -1
	firstHeader := -1

	for gi, grp := range m.searchGroups {
		headerRowIdx := len(rows)
		if firstHeader < 0 && len(grp.Items) > 0 {
			firstHeader = headerRowIdx
		}
		pName := sanitizeLine(grp.ProviderName)
		if pName == "" {
			pName = sanitizeLine(grp.ProviderID)
		}
		var headerText string
		hasErr := false
		if grp.Error != nil {
			hasErr = true
			headerText = fmt.Sprintf("%s — %s: %s", pName, sanitizeLine(string(grp.Error.Code)), sanitizeLine(grp.Error.Message))
		} else {
			headerText = fmt.Sprintf(m.tr("%s — %d results", "%s — %d hasil"), pName, len(grp.Items))
		}
		rows = append(rows, searchVisualRow{
			isHeader: true,
			groupIdx: gi,
			flatIdx:  -1,
			text:     truncateLine(headerText, innerW),
			hasErr:   hasErr,
		})
		for _, it := range grp.Items {
			if flatIdx == m.searchCursor {
				selectedVisual = len(rows)
			}
			rows = append(rows, searchVisualRow{
				isHeader: false,
				groupIdx: gi,
				flatIdx:  flatIdx,
				text:     formatMediaRow(it, max(1, innerW-2)),
			})
			flatIdx++
		}
	}
	return rows, selectedVisual, firstHeader
}

func (m *Model) renderMasterPane(bounds rect, hits *[]hitRegion) string {
	focused := m.focus == focusMaster
	innerW := max(1, bounds.w-4)
	innerH := max(1, bounds.h-2)
	title := "Master"
	var lines []string

	switch m.activeTab {
	case TabHome:
		title = "Home"
		lines = m.renderHomeInner(bounds, innerW, innerH, focused, hits)
	case TabSearch:
		title = "Search"
		lines = m.renderSearchInner(bounds, innerW, innerH, focused, hits)
	case TabLibrary:
		title = "Library"
		lines = m.renderLibraryInner(bounds, innerW, innerH, focused, hits)
	case TabRepos:
		title = "Repos/Plugins"
		lines = m.renderReposInner(bounds, innerW, innerH, focused, hits)
	case TabSettings:
		title = m.tr("Settings", "Pengaturan")
		lines = m.renderSettingsMasterInner(bounds, innerW, innerH, focused, hits)
	}

	return renderPaneBox(title, focused, bounds, lines, m.theme)
}

func (m *Model) renderHomeInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	var lines []string
	contentX := bounds.x + 2
	contentY := bounds.y + 1

	if len(m.providers) == 0 {
		onboard := []string{
			m.theme.Title.Render(truncateLine(m.tr("Welcome to mov-tui!", "Selamat datang di mov-tui!"), innerW)),
			"",
			truncateLine(m.tr("No active provider plugins yet.", "Belum ada plugin provider yang aktif."), innerW),
			truncateLine(m.tr("1. Press '4'/'R' -> 'a' to add a repo.json, Stremio addon, or .js plugin.", "1. Tekan '4'/'R' -> 'a' untuk tambah repo.json, addon Stremio, atau plugin .js."), innerW),
			truncateLine(m.tr("2. Or copy .js files to: ", "2. Atau salin file .js ke: ")+sanitizeLine(m.deps.Paths.LocalPluginsDir), innerW),
			"",
			m.theme.Muted.Render(truncateLine(m.tr("Press Enter to open Repos/Plugins.", "Tekan Enter untuk membuka Repos/Plugins."), innerW)),
		}
		return onboard
	}

	// Row 0: Provider selector bar: < [P] Name (i/N) [p] >
	p := m.providers[min(max(0, m.providerCursor), len(m.providers)-1)]
	pName := sanitizeLine(p.Manifest().Name)
	prevLbl := "< "
	nextLbl := " >"
	if len(m.providers) > 1 {
		prevLbl = "< [P] "
		nextLbl = " [p] >"
	}
	labelMid := fmt.Sprintf("%s (%d/%d)", pName, m.providerCursor+1, len(m.providers))
	maxMid := max(1, innerW-len(prevLbl)-len(nextLbl))
	labelMid = truncateLine(labelMid, maxMid)
	barText := prevLbl + labelMid + nextLbl

	*hits = append(*hits,
		hitRegion{bounds: rect{x: contentX, y: contentY, w: len(prevLbl), h: 1}, kind: hitProviderPrev},
		hitRegion{bounds: rect{x: contentX + len(prevLbl) + utf8.RuneCountInString(labelMid), y: contentY, w: len(nextLbl), h: 1}, kind: hitProviderNext},
	)
	lines = append(lines, m.theme.ProviderBar.Render(truncatePad(barText, innerW)))

	listH := max(1, innerH-1)
	if len(m.homeItems) == 0 {
		if !p.Manifest().Capabilities.Home {
			lines = append(lines, m.theme.Muted.Render(truncateLine(pName+m.tr(" supports Search (/) only", " hanya mendukung Search (/)"), innerW)))
		} else if m.loading {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Loading catalog ", "Memuat katalog ")+pName+"...", innerW)))
		} else {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Catalog is empty. Press '/' to Search.", "Katalog kosong. Tekan '/' untuk Search."), innerW)))
		}
		return lines
	}

	totalRows := len(m.homeItems)
	hasMore := m.homeNextPage != ""
	if hasMore {
		totalRows++
	}
	effOffset := effectiveOffset(m.homeVP.offset, m.homeScrollCursor(listH), totalRows, listH, -1)

	for r := 0; r < listH; r++ {
		idx := effOffset + r
		if idx >= totalRows {
			break
		}
		rowY := contentY + len(lines)
		if hasMore && idx == len(m.homeItems) {
			sel := m.homeCursor == len(m.homeItems)
			prefix := "  "
			if sel {
				prefix = "> "
			}
			moreLine := prefix + m.tr("[Load More n]", "[Muat Lagi n]")
			if sel {
				lines = append(lines, selectedRowStyle(focused, m.theme).Render(truncatePad(moreLine, innerW)))
			} else {
				lines = append(lines, m.theme.Muted.Render(truncatePad(moreLine, innerW)))
			}
			*hits = append(*hits, hitRegion{bounds: rect{x: contentX, y: rowY, w: innerW, h: 1}, kind: hitMasterNextPage})
			continue
		}
		it := m.homeItems[idx]
		sel := idx == m.homeCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		rowText := truncatePad(prefix+formatMediaRow(it, max(1, innerW-2)), innerW)
		if sel {
			rowText = selectedRowStyle(focused, m.theme).Render(rowText)
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitMasterRow,
			index:  idx,
		})
	}
	return lines
}

func (m *Model) renderSearchInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	var lines []string
	contentX := bounds.x + 2
	contentY := bounds.y + 1

	modeHint := "[/] "
	if m.searchEditing {
		modeHint = "[EDIT] "
	}
	inputStr := modeHint + m.searchInput.View()
	lines = append(lines, truncatePad(inputStr, innerW))
	*hits = append(*hits, hitRegion{
		bounds: rect{x: contentX, y: contentY, w: innerW, h: 1},
		kind:   hitSearchInput,
	})

	listH := max(1, innerH-1)
	if len(m.searchGroups) == 0 {
		lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Press '/' to type then Enter to search.", "Tekan '/' untuk mengetik lalu Enter untuk mencari."), innerW)))
		return lines
	}

	vRows, selVis, firstHdr := m.buildSearchVisualRows(innerW)
	cursorForScroll := max(0, selVis)
	effOffset := effectiveOffset(m.searchVP.offset, cursorForScroll, len(vRows), listH, firstHdr)

	for r := 0; r < listH; r++ {
		vi := effOffset + r
		if vi >= len(vRows) {
			break
		}
		row := vRows[vi]
		rowY := contentY + len(lines)
		if row.isHeader {
			hdr := truncateLine(row.text, innerW)
			if row.hasErr {
				hdr = m.theme.BadgeErr.Render(hdr)
			} else {
				hdr = m.theme.Title.Render(hdr)
			}
			lines = append(lines, hdr)
			continue
		}
		sel := row.flatIdx == m.searchCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		rowText := truncatePad(prefix+row.text, innerW)
		if sel {
			rowText = selectedRowStyle(focused, m.theme).Render(rowText)
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitMasterRow,
			index:  row.flatIdx,
		})
	}
	return lines
}

func (m *Model) renderLibraryInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	var lines []string
	contentX := bounds.x + 2
	contentY := bounds.y + 1

	subNames := []string{"History", "Watchlist"}
	var barParts []string
	curX := contentX
	for i, name := range subNames {
		raw := "[" + name + "]"
		segW := len(raw)
		if librarySubTab(i) == m.libTab {
			barParts = append(barParts, m.theme.TabActive.Padding(0, 0).Render(raw))
		} else {
			barParts = append(barParts, m.theme.TabInactive.Padding(0, 0).Render(raw))
		}
		if curX < contentX+innerW {
			*hits = append(*hits, hitRegion{
				bounds: rect{x: curX, y: contentY, w: min(segW, contentX+innerW-curX), h: 1},
				kind:   hitLibSubTab,
				index:  i,
			})
		}
		curX += segW + 1
	}
	lines = append(lines, truncatePad(strings.Join(barParts, " "), innerW))

	sourceTag := func(providerID string) string {
		missingLbl := m.tr(" [Missing source]", " [Sumber hilang]")
		if m.deps.Plugins == nil {
			return missingLbl
		}
		if _, ok := m.deps.Plugins.Get(providerID); !ok {
			return missingLbl
		}
		return ""
	}

	var rawRows []string
	switch m.libTab {
	case libHistory:
		for _, h := range m.historyItems {
			prog := ""
			if h.DurationSec > 0 {
				if h.PositionSec/h.DurationSec >= m.watchedThresholdFraction() {
					prog = " [v]"
				} else if h.PositionSec > 0 {
					prog = fmt.Sprintf(" [%s/%s]", formatDuration(h.PositionSec), formatDuration(h.DurationSec))
				}
			}
			ts := ""
			if !h.WatchedAt.IsZero() {
				ts = fmt.Sprintf(" (%s)", h.WatchedAt.Local().Format("02 Jan 15:04"))
			}
			rawRows = append(rawRows, fmt.Sprintf("%s - %s%s%s%s",
				sanitizeLine(h.Item.Title), sanitizeLine(h.EpisodeTitle),
				prog, ts, sourceTag(h.ProviderID)))
		}
	case libWatchlist:
		for _, w := range m.watchlist {
			yr := ""
			if w.Item.Year > 0 {
				yr = fmt.Sprintf(" (%d)", w.Item.Year)
			}
			rawRows = append(rawRows, fmt.Sprintf("%s%s%s", sanitizeLine(w.Item.Title), yr, sourceTag(w.ProviderID)))
		}
	}

	if len(rawRows) == 0 {
		lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("No items in this list yet.", "Belum ada item di daftar ini."), innerW)))
		return lines
	}

	listH := max(1, innerH-1)
	effOffset := effectiveOffset(m.libVP.offset, m.libCursor, len(rawRows), listH, -1)
	for r := 0; r < listH; r++ {
		idx := effOffset + r
		if idx >= len(rawRows) {
			break
		}
		rowY := contentY + len(lines)
		sel := idx == m.libCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		rowText := truncatePad(prefix+rawRows[idx], innerW)
		if sel {
			rowText = selectedRowStyle(focused, m.theme).Render(rowText)
		} else if tag := m.tr("[Missing source]", "[Sumber hilang]"); strings.Contains(rawRows[idx], tag) {
			rowText = strings.Replace(rowText, tag, m.theme.BadgeWarn.Render(tag), 1)
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitMasterRow,
			index:  idx,
		})
	}
	return lines
}

func (m *Model) renderReposInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	contentX := bounds.x + 2
	contentY := bounds.y + 1
	unified := m.reposRows()

	if len(unified) == 0 {
		return []string{
			m.theme.Muted.Render(truncateLine(m.tr("No repositories or plugins yet.", "Belum ada repository atau plugin."), innerW)),
			m.theme.Muted.Render(truncateLine(m.tr("Press 'a' to add a repo.json, Stremio addon, or .js plugin.", "Tekan 'a' untuk menambah repo.json, addon Stremio, atau plugin .js."), innerW)),
		}
	}

	type repoVisRow struct {
		isHeader bool
		rowIdx   int
		text     string
	}
	var vRows []repoVisRow
	selVis := -1
	vRows = append(vRows, repoVisRow{isHeader: true, text: fmt.Sprintf("Repositories (%d):", len(m.repos))})
	uIdx := 0
	for _, r := range m.repos {
		if uIdx == m.repoCursor {
			selVis = len(vRows)
		}
		items := m.repoDetailPlugins(r)
		installedCnt := 0
		for _, it := range items {
			if it.installed {
				installedCnt++
			}
		}
		summary := fmt.Sprintf("%d %s", installedCnt, m.tr("installed", "terpasang"))
		if len(r.Plugins) > 0 {
			summary = fmt.Sprintf("%d/%d", installedCnt, len(r.Plugins))
		}
		vRows = append(vRows, repoVisRow{
			rowIdx: uIdx,
			text:   fmt.Sprintf("%s (%s)", sanitizeLine(r.Name), summary),
		})
		uIdx++
	}
	directCount := len(unified) - len(m.repos)
	vRows = append(vRows, repoVisRow{isHeader: true, text: fmt.Sprintf(m.tr("Direct Plugins (%d):", "Plugin Langsung (%d):"), directCount)})
	for _, row := range unified {
		if row.isRepo {
			continue
		}
		p := m.pluginStates[row.pluginIdx]
		if uIdx == m.repoCursor {
			selVis = len(vRows)
		}
		st := m.tr("enabled", "aktif")
		if !p.Enabled {
			st = m.tr("disabled", "nonaktif")
		}
		origin := "remote"
		if p.IsLocal {
			origin = "local"
		}
		tag := fmt.Sprintf("api:%d", p.APIVersion)
		if p.Kind == "stremio" {
			tag = "stremio"
		}
		vRows = append(vRows, repoVisRow{
			rowIdx: uIdx,
			text:   fmt.Sprintf("%s v%s [%s,%s] - %s", sanitizeLine(p.Name), sanitizeLine(p.Version), tag, origin, st),
		})
		uIdx++
	}

	effOffset := effectiveOffset(m.reposVP.offset, max(0, selVis), len(vRows), innerH, 0)
	var lines []string
	for r := 0; r < innerH; r++ {
		vi := effOffset + r
		if vi >= len(vRows) {
			break
		}
		vr := vRows[vi]
		rowY := contentY + len(lines)
		if vr.isHeader {
			lines = append(lines, m.theme.Title.Render(truncateLine(vr.text, innerW)))
			continue
		}
		sel := vr.rowIdx == m.repoCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		rowText := truncatePad(prefix+vr.text, innerW)
		if sel {
			rowText = selectedRowStyle(focused, m.theme).Render(rowText)
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitMasterRow,
			index:  vr.rowIdx,
		})
	}
	return lines
}

func selectedRowStyle(focused bool, theme Theme) lipgloss.Style {
	if focused {
		return theme.RowSelectedActive.Padding(0, 0)
	}
	return theme.RowSelectedInactive.Padding(0, 0)
}
