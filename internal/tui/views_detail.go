package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func (m *Model) renderDetailPane(bounds rect, hits *[]hitRegion) string {
	focused := m.focus == focusDetail
	innerW := max(1, bounds.w-4)
	innerH := max(1, bounds.h-2)
	contentX := bounds.x + 2
	contentY := bounds.y + 1

	*hits = append(*hits, hitRegion{
		bounds: bounds,
		kind:   hitDetailPane,
	})

	if m.activeTab == TabRepos {
		lines := m.renderReposDetailInner(bounds, innerW, innerH, hits)
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}
	if m.activeTab == TabSettings {
		lines := m.renderSettingsDetailInner(bounds, innerW, innerH, focused, hits)
		return renderPaneBox(m.tr("Settings", "Pengaturan"), focused, bounds, lines, m.theme)
	}

	if m.details.ID == "" {
		lines := m.renderDetailEmptyInner(innerW)
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}

	var lines []string

	// Row 0: Title (optional Year) [MediaType]
	titleLine := formatDetailsHeader(m.details, innerW)
	lines = append(lines, m.theme.Title.Render(truncateLine(titleLine, innerW)))

	// Missing source badge notice when provider is disabled/removed.
	if m.detProvider != "" && (m.deps.Plugins == nil || func() bool { _, ok := m.deps.Plugins.Get(m.detProvider); return !ok }()) {
		lines = append(lines, m.theme.BadgeWarn.Render(truncateLine(fmt.Sprintf(m.tr("[Missing source] Provider %s is inactive.", "[Sumber hilang] Provider %s tidak aktif."), sanitizeLine(m.detProvider)), innerW)))
	}

	// Next Episode banner when available.
	if m.nextEpisode != nil && len(lines) < innerH {
		nextLine := "Next Episode: " + sanitizeLine(m.nextEpisode.Title)
		lines = append(lines, m.theme.BadgeOK.Render(truncateLine(nextLine, innerW)))
	}

	// Single clickable action button row: [Putar] [Watchlist w] [Next Ep n] [Muat Lagi N]
	if len(lines) < innerH {
		actionY := contentY + len(lines)
		lines = append(lines, m.renderDetailActionsRow(contentX, actionY, innerW, hits))
	}

	// Bounded scrollable synopsis block (reserve at least 2 rows for Playback/Episodes when space permits).
	isMovie := isSingleMovieDetail(m.details, m.episodes, m.epNextPage)
	epReserve := 2
	if !isMovie && len(m.episodes) > 0 {
		epReserve = min(4, 1+len(m.episodes))
	}
	availSynH := max(0, min(3, innerH-len(lines)-epReserve))
	if availSynH > 0 {
		synLines := wrapText(sanitizeLine(m.details.Synopsis), innerW)
		if len(synLines) == 0 {
			synLines = []string{m.tr("No synopsis.", "Tidak ada sinopsis.")}
		}
		maxOff := max(0, len(synLines)-availSynH)
		off := min(max(0, m.synopsisOffset), maxOff)
		for i := 0; i < availSynH && off+i < len(synLines); i++ {
			lines = append(lines, m.theme.Muted.Render(truncateLine(synLines[off+i], innerW)))
		}
	}

	remH := innerH - len(lines)
	if remH <= 0 {
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}
	if isMovie {
		rowY := contentY + len(lines)
		progTag := ""
		if len(m.episodes) == 1 {
			if p, ok := m.epProgress[m.episodes[0].EpisodeKey]; ok {
				if p.Completed || (p.DurationSec > 0 && p.PositionSec/p.DurationSec >= m.watchedThresholdFraction()) {
					progTag = " [v]"
				} else if p.PositionSec > 0 {
					progTag = fmt.Sprintf(" [%s/%s]", formatDuration(p.PositionSec), formatDuration(p.DurationSec))
				}
			}
		}
		playLine := truncatePad("> "+m.tr("Play Movie [Enter]", "Putar Film [Enter]")+progTag, innerW)
		if focused {
			playLine = m.theme.RowSelectedActive.Padding(0, 0).Render(playLine)
		} else {
			playLine = m.theme.Title.Render(playLine)
		}
		lines = append(lines, playLine)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitDetailEpisode,
			index:  0,
		})
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}

	// Virtualized episode list for series/anime/multi-part media.
	epHeader := fmt.Sprintf("Episodes (%d):", len(m.episodes))
	lines = append(lines, m.theme.Title.Render(truncateLine(epHeader, innerW)))
	epListH := max(0, remH-1)
	if epListH == 0 {
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}
	if len(m.episodes) == 0 {
		lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("No episodes loaded yet.", "Belum ada episode dimuat."), innerW)))
		return renderPaneBox("Detail", focused, bounds, lines, m.theme)
	}

	effOffset := effectiveOffset(m.epVP.offset, m.epCursor, len(m.episodes), epListH, -1)
	for r := 0; r < epListH; r++ {
		idx := effOffset + r
		if idx >= len(m.episodes) {
			break
		}
		ep := m.episodes[idx]
		rowY := contentY + len(lines)
		sel := focused && idx == m.epCursor
		prefix := "  "
		if idx == m.epCursor {
			prefix = "> "
		}
		progTag := ""
		if p, ok := m.epProgress[ep.EpisodeKey]; ok {
			if p.Completed || (p.DurationSec > 0 && p.PositionSec/p.DurationSec >= m.watchedThresholdFraction()) {
				progTag = " [v]"
			} else if p.PositionSec > 0 {
				progTag = fmt.Sprintf(" [%s/%s]", formatDuration(p.PositionSec), formatDuration(p.DurationSec))
			}
		}
		epText := formatEpisodeRow(ep, progTag)
		rowText := truncatePad(prefix+epText, innerW)
		if idx == m.epCursor {
			if sel {
				rowText = m.theme.RowSelectedActive.Padding(0, 0).Render(rowText)
			} else {
				rowText = m.theme.RowSelectedInactive.Padding(0, 0).Render(rowText)
			}
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitDetailEpisode,
			index:  idx,
		})
	}
	return renderPaneBox("Detail", focused, bounds, lines, m.theme)
}

func (m *Model) renderDetailEmptyInner(innerW int) []string {
	return []string{
		m.theme.Muted.Render(truncateLine(m.tr("Select an item on the left to preview.", "Pilih item di panel kiri untuk preview."), innerW)),
		m.theme.Muted.Render(truncateLine(m.tr("Enter: play movie / open episode list.", "Enter: putar film / buka daftar episode."), innerW)),
	}
}

func (m *Model) renderDetailActionsRow(contentX, rowY, innerW int, hits *[]hitRegion) string {
	type btnSpec struct {
		label string
		kind  hitKind
	}
	watchLabel := "[Watchlist w]"
	if m.inWatchlist {
		watchLabel = "[v Watchlist w]"
	}
	btns := []btnSpec{
		{label: m.tr("[Play]", "[Putar]"), kind: hitDetailBtnPlay},
		{label: watchLabel, kind: hitDetailBtnWatchlist},
	}
	if !(m.playing && m.playingHardsub) {
		btns = append(btns, btnSpec{label: "[Sub s]", kind: hitDetailBtnSubtitles})
	}
	if m.nextEpisode != nil {
		btns = append(btns, btnSpec{label: "[Next Ep n]", kind: hitDetailBtnNextEp})
	}
	if m.epNextPage != "" {
		moreLbl := m.tr("[More n]", "[Muat Lagi n]")
		if m.nextEpisode != nil {
			moreLbl = m.tr("[More N]", "[Muat Lagi N]")
		}
		btns = append(btns, btnSpec{label: moreLbl, kind: hitDetailBtnMoreEps})
	}
	if m.activeTab == TabLibrary {
		btns = append(btns, btnSpec{label: m.tr("[Delete d]", "[Hapus d]"), kind: hitDetailBtnDelete})
	}

	var parts []string
	curX := contentX
	for _, b := range btns {
		w := utf8.RuneCountInString(b.label)
		if curX < contentX+innerW {
			*hits = append(*hits, hitRegion{
				bounds: rect{x: curX, y: rowY, w: min(w, contentX+innerW-curX), h: 1},
				kind:   b.kind,
			})
		}
		styled := m.theme.Selected.Render(b.label)
		if b.kind == hitDetailBtnWatchlist && m.inWatchlist {
			styled = m.theme.BadgeOK.Render(b.label)
		}
		parts = append(parts, styled)
		curX += w + 1
	}
	return truncatePad(strings.Join(parts, " "), innerW)
}

func (m *Model) renderReposDetailInner(bounds rect, innerW, innerH int, hits *[]hitRegion) []string {
	contentX := bounds.x + 2
	contentY := bounds.y + 1
	rows := m.reposRows()

	var lines []string
	type btnSpec struct {
		label string
		kind  hitKind
	}
	appendBtns := func(btns []btnSpec) {
		if len(lines) >= innerH {
			return
		}
		rowY := contentY + len(lines)
		curX := contentX
		var parts []string
		for _, b := range btns {
			w := utf8.RuneCountInString(b.label)
			if curX < contentX+innerW {
				*hits = append(*hits, hitRegion{
					bounds: rect{x: curX, y: rowY, w: min(w, contentX+innerW-curX), h: 1},
					kind:   b.kind,
				})
			}
			parts = append(parts, m.theme.Selected.Render(b.label))
			curX += w + 1
		}
		lines = append(lines, truncatePad(strings.Join(parts, " "), innerW))
	}

	if len(rows) == 0 || m.repoCursor < 0 || m.repoCursor >= len(rows) {
		lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Select a repo or direct plugin on the left.", "Pilih repo atau plugin langsung di panel kiri."), innerW)))
		appendBtns([]btnSpec{
			{label: m.tr("[+] Add", "[+] Tambah"), kind: hitDetailBtnRepoAdd},
			{label: "[u] Sync", kind: hitDetailBtnRepoSync},
			{label: "[L] Log", kind: hitDetailBtnRepoLogs},
		})
		return lines
	}

	row := rows[m.repoCursor]
	if row.isRepo && row.repoIdx < len(m.repos) {
		r := m.repos[row.repoIdx]
		lines = append(lines,
			m.theme.Title.Render(truncateLine("Repository: "+sanitizeLine(r.Name), innerW)),
			m.theme.Muted.Render(truncateLine("URL: "+sanitizeLine(r.URL), innerW)),
		)
		if r.Description != "" && innerH >= 8 {
			lines = append(lines, m.theme.Muted.Render(truncateLine(sanitizeLine(r.Description), innerW)))
		}
		appendBtns([]btnSpec{
			{label: m.tr("[+] Add", "[+] Tambah"), kind: hitDetailBtnRepoAdd},
			{label: "[u] Sync", kind: hitDetailBtnRepoSync},
			{label: "[L] Log", kind: hitDetailBtnRepoLogs},
			{label: m.tr("[d] Delete Repo", "[d] Hapus Repo"), kind: hitDetailBtnRepoDelete},
		})

		items := m.repoDetailPlugins(r)
		if len(lines) < innerH {
			installedCnt, enabledCnt := 0, 0
			for _, it := range items {
				if it.installed {
					installedCnt++
					if it.state.Enabled {
						enabledCnt++
					}
				}
			}
			hdr := fmt.Sprintf(
				m.tr("Plugins (%d/%d installed, %d enabled):", "Plugin (%d/%d terpasang, %d aktif):"),
				installedCnt, len(items), enabledCnt,
			)
			lines = append(lines, m.theme.Title.Render(truncateLine(hdr, innerW)))
		}
		if len(items) == 0 {
			if len(lines) < innerH {
				lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("No plugins cached yet. Press [u] Sync to fetch repository catalog.", "Belum ada daftar plugin tersimpan. Tekan [u] Sync untuk memuat katalog repo."), innerW)))
			}
			return lines
		}
		listH := max(1, innerH-len(lines))
		cursor := clampInt(m.repoDetailCursor, 0, len(items)-1)
		effOffset := effectiveOffset(m.repoDetailVP.offset, cursor, len(items), listH, 0)
		focused := m.focus == focusDetail
		for i := 0; i < listH; i++ {
			idx := effOffset + i
			if idx >= len(items) {
				break
			}
			it := items[idx]
			rowY := contentY + len(lines)
			marker := "[+]"
			statusTxt := m.tr("install", "pasang")
			if it.installed {
				if it.updateAvail {
					marker = "[↑]"
					statusTxt = m.tr("update", "update")
				} else if it.state.Enabled {
					marker = "[✓]"
					statusTxt = m.tr("enabled", "aktif")
				} else {
					marker = "[ ]"
					statusTxt = m.tr("disabled", "nonaktif")
				}
			}
			metaParts := make([]string, 0, 2)
			if strings.TrimSpace(it.entry.Lang) != "" {
				metaParts = append(metaParts, sanitizeLine(it.entry.Lang))
			}
			if len(it.entry.Categories) > 0 {
				metaParts = append(metaParts, sanitizeLine(strings.Join(it.entry.Categories, "/")))
			}
			meta := ""
			if len(metaParts) > 0 {
				meta = " [" + strings.Join(metaParts, ",") + "]"
			}
			selPrefix := "  "
			if idx == cursor && focused {
				selPrefix = "> "
			}
			lineTxt := fmt.Sprintf("%s%s %s v%s%s - %s",
				selPrefix, marker, sanitizeLine(it.entry.Name), sanitizeLine(it.entry.Version), meta, statusTxt)
			rendered := truncatePad(lineTxt, innerW)
			if idx == cursor {
				rendered = selectedRowStyle(focused, m.theme).Render(rendered)
			}
			lines = append(lines, rendered)
			*hits = append(*hits, hitRegion{
				bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
				kind:   hitDetailRepoPlugin,
				index:  idx,
			})
		}
		return lines
	}

	if !row.isRepo && row.pluginIdx < len(m.pluginStates) {
		p := m.pluginStates[row.pluginIdx]
		st := m.tr("disabled", "nonaktif")
		if p.Enabled {
			st = m.tr("enabled", "aktif")
		}
		origin := "remote"
		showPluginToggle := false
		showRepoDelete := false
		if p.IsLocal {
			origin = "local"
		} else {
			showPluginToggle = true
			showRepoDelete = true
		}
		kindLbl := fmt.Sprintf("API v%d", p.APIVersion)
		pathLbl := "Path: " + sanitizeLine(p.FilePath)
		if p.Kind == "stremio" {
			kindLbl = "Stremio"
			if p.SourceURL != "" {
				pathLbl = "URL: " + sanitizeLine(p.SourceURL)
			}
		} else if p.SourceURL != "" {
			pathLbl = "URL: " + sanitizeLine(p.SourceURL)
		}
		lines = append(lines,
			m.theme.Title.Render(truncateLine(fmt.Sprintf("Plugin: %s v%s", sanitizeLine(p.Name), sanitizeLine(p.Version)), innerW)),
			truncateLine(fmt.Sprintf("ID: %s | %s | %s | %s", sanitizeLine(p.ID), kindLbl, origin, st), innerW),
			m.theme.Muted.Render(truncateLine(pathLbl, innerW)),
		)
		if p.IsLocal {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Local plugins auto-enable from the local folder.", "Plugin lokal selalu aktif otomatis dari folder local."), innerW)))
		} else if p.Kind == "stremio" {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Stremio addon (catalog/stream/subtitles). [Space] toggle, [u] sync, [d] delete.", "Addon Stremio (catalog/stream/subtitles). [Space] toggle, [u] sync, [d] hapus."), innerW)))
		} else {
			lines = append(lines, m.theme.Muted.Render(truncateLine(m.tr("Standalone JS provider. [Space] toggle, [u] sync, [d] delete.", "Provider JS langsung. [Space] aktif/nonaktif, [u] sync, [d] hapus."), innerW)))
		}
		btns := []btnSpec{
			{label: m.tr("[+] Add", "[+] Tambah"), kind: hitDetailBtnRepoAdd},
			{label: "[u] Sync", kind: hitDetailBtnRepoSync},
			{label: "[L] Log", kind: hitDetailBtnRepoLogs},
		}
		if showPluginToggle {
			btns = append(btns, btnSpec{label: "[Space] Toggle", kind: hitDetailBtnRepoToggle})
		}
		if showRepoDelete {
			btns = append(btns, btnSpec{label: m.tr("[d] Delete", "[d] Hapus"), kind: hitDetailBtnRepoDelete})
		}
		appendBtns(btns)
	}
	return lines
}

func isSingleMovieDetail(det domain.MediaDetails, eps []domain.Episode, epNextPage string) bool {
	return det.MediaType == domain.MediaMovie && len(eps) <= 1 && epNextPage == ""
}

func formatDetailsHeader(det domain.MediaDetails, width int) string {
	title := sanitizeLine(det.Title)
	mt := sanitizeLine(string(det.MediaType))
	var out string
	switch {
	case det.Year > 0 && mt != "":
		out = fmt.Sprintf("%s (%d) [%s]", title, det.Year, mt)
	case det.Year > 0:
		out = fmt.Sprintf("%s (%d)", title, det.Year)
	case mt != "":
		out = fmt.Sprintf("%s [%s]", title, mt)
	default:
		out = title
	}
	return truncateLine(out, width)
}

func formatEpisodeRow(ep domain.Episode, progTag string) string {
	title := sanitizeLine(ep.Title)
	switch {
	case ep.SeasonNum > 0 && ep.EpisodeNum > 0:
		return fmt.Sprintf("S%02dE%02d %s%s", ep.SeasonNum, ep.EpisodeNum, title, progTag)
	case ep.SeasonNum == 0 && ep.EpisodeNum > 0:
		return fmt.Sprintf("Special E%02d %s%s", ep.EpisodeNum, title, progTag)
	case ep.SeasonNum > 0:
		return fmt.Sprintf("S%02d %s%s", ep.SeasonNum, title, progTag)
	default:
		return fmt.Sprintf("%s%s", title, progTag)
	}
}

func wrapText(text string, width int) []string {
	if width <= 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	var out []string
	cur := ""
	for _, w := range words {
		if cur == "" {
			if utf8.RuneCountInString(w) > width {
				out = append(out, truncateLine(w, width))
			} else {
				cur = w
			}
			continue
		}
		if utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) <= width {
			cur += " " + w
		} else {
			out = append(out, cur)
			if utf8.RuneCountInString(w) > width {
				out = append(out, truncateLine(w, width))
				cur = ""
			} else {
				cur = w
			}
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
