package tui

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

var (
	reQualityP    = regexp.MustCompile(`(?i)\b(\d{3,4})p\b`)
	reQuality4K   = regexp.MustCompile(`(?i)\b(4k|uhd)\b`)
	reAudioDual   = regexp.MustCompile(`(?i)\b(dual[\s._-]?audio|multi[\s._-]?audio|multi[\s._-]?dub)\b`)
	reAudioDubID  = regexp.MustCompile(`(?i)\b(id[\s._-]?dub|indo[\s._-]?dub|dub[\s._-]?id|dub[\s._-]?indo|sulih[\s._-]?suara)\b`)
	reAudioDubEN  = regexp.MustCompile(`(?i)\b(eng(?:lish)?[\s._-]?dub|dub[\s._-]?eng(?:lish)?|en[\s._-]?dub)\b`)
	reAudioDubJP  = regexp.MustCompile(`(?i)\b(jpn?[\s._-]?dub|japanese[\s._-]?dub|dub[\s._-]?jpn?)\b`)
	reAudioDubGen = regexp.MustCompile(`(?i)(?:\b(dubbed|dublado|dub|audio[\s._-]?latino|latino|castellano|pt[\s._-]?br|nacional|truefrench|vff|vfq)\b|[\[(]\s*dub\s*[\])])`)
	reAudioSubTag = regexp.MustCompile(`(?i)(?:\b(subbed|softsub|hardsub)\b|[\[(]\s*sub\s*[\])])`)
)

type qualityGroup struct {
	quality int
	label   string
	sources []domain.StreamSource
}

func parseQualityFromLabel(label string) int {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return 0
	}
	if reQuality4K.MatchString(trimmed) {
		return 2160
	}
	m := reQualityP.FindStringSubmatch(trimmed)
	if len(m) == 2 {
		val, err := strconv.Atoi(m[1])
		if err == nil && val >= 144 && val <= 4320 {
			return val
		}
	}
	return 0
}

// groupStreamsByQuality buckets streams by explicit integer resolution descending and
// places unparsed "Auto" (0) sources in an isolated trailing group.
func groupStreamsByQuality(streams []domain.StreamSource, preferredQuality int) ([]qualityGroup, int) {
	if len(streams) == 0 {
		return nil, 0
	}
	byTier := make(map[int][]domain.StreamSource)
	var tiers []int
	for _, src := range streams {
		q := src.Quality
		if q <= 0 {
			q = parseQualityFromLabel(src.QualityLabel)
		}
		if q < 0 {
			q = 0
		}
		if _, exists := byTier[q]; !exists {
			tiers = append(tiers, q)
		}
		byTier[q] = append(byTier[q], src)
	}

	sort.Slice(tiers, func(i, j int) bool {
		if tiers[i] == 0 {
			return false
		}
		if tiers[j] == 0 {
			return true
		}
		return tiers[i] > tiers[j]
	})

	groups := make([]qualityGroup, 0, len(tiers))
	for _, q := range tiers {
		lbl := "Auto"
		if q > 0 {
			lbl = fmt.Sprintf("%dp", q)
		}
		groups = append(groups, qualityGroup{
			quality: q,
			label:   lbl,
			sources: stablePartitionDirectFirst(byTier[q]),
		})
	}

	defaultTier := selectDefaultQualityTier(groups, preferredQuality)
	return groups, defaultTier
}

func stablePartitionDirectFirst(streams []domain.StreamSource) []domain.StreamSource {
	if len(streams) <= 1 {
		return append([]domain.StreamSource(nil), streams...)
	}
	direct := make([]domain.StreamSource, 0, len(streams))
	torrents := make([]domain.StreamSource, 0)
	for _, s := range streams {
		if torrent.IsTorrentSource(s) {
			torrents = append(torrents, s)
		} else {
			direct = append(direct, s)
		}
	}
	torrents = dedupeAndSortTorrents(torrents)
	return append(direct, torrents...)
}

func dedupeAndSortTorrents(torrents []domain.StreamSource) []domain.StreamSource {
	if len(torrents) <= 1 {
		return torrents
	}
	byHash := make(map[string]int, len(torrents))
	deduped := make([]domain.StreamSource, 0, len(torrents))
	for _, s := range torrents {
		ih := torrent.ExtractInfoHash(s)
		if ih == "" {
			deduped = append(deduped, s)
			continue
		}
		if idx, exists := byHash[ih]; exists {
			deduped[idx] = mergeTorrentStream(deduped[idx], s)
			continue
		}
		byHash[ih] = len(deduped)
		deduped = append(deduped, s)
	}
	sort.SliceStable(deduped, func(i, j int) bool {
		return deduped[i].Seeders > deduped[j].Seeders
	})
	return deduped
}

func mergeTorrentStream(a, b domain.StreamSource) domain.StreamSource {
	primary, secondary := a, b
	if b.Seeders > a.Seeders || (b.Seeders == a.Seeders && a.FileIdx == nil && b.FileIdx != nil) {
		primary, secondary = b, a
	}
	if secondary.Seeders > primary.Seeders {
		primary.Seeders = secondary.Seeders
	}
	if primary.FileIdx == nil && secondary.FileIdx != nil {
		v := *secondary.FileIdx
		primary.FileIdx = &v
	}
	if strings.TrimSpace(primary.FileName) == "" {
		primary.FileName = secondary.FileName
	}
	if strings.TrimSpace(primary.Audio) == "" {
		primary.Audio = secondary.Audio
	}
	if primary.SeasonNum <= 0 && secondary.SeasonNum > 0 {
		primary.SeasonNum = secondary.SeasonNum
	}
	if primary.EpisodeNum <= 0 && secondary.EpisodeNum > 0 {
		primary.EpisodeNum = secondary.EpisodeNum
	}
	if len(primary.Subtitles) == 0 && len(secondary.Subtitles) > 0 {
		primary.Subtitles = append([]domain.SubtitleTrack(nil), secondary.Subtitles...)
	}
	if primary.Hardsub && !secondary.Hardsub && len(secondary.Subtitles) > 0 {
		primary.Hardsub = false
	}
	if len(secondary.Trackers) > 0 {
		seen := make(map[string]struct{}, len(primary.Trackers)+len(secondary.Trackers))
		merged := make([]string, 0, len(primary.Trackers)+len(secondary.Trackers))
		for _, tr := range primary.Trackers {
			if _, ok := seen[tr]; !ok && strings.TrimSpace(tr) != "" {
				seen[tr] = struct{}{}
				merged = append(merged, tr)
			}
		}
		for _, tr := range secondary.Trackers {
			if _, ok := seen[tr]; !ok && strings.TrimSpace(tr) != "" {
				seen[tr] = struct{}{}
				merged = append(merged, tr)
			}
		}
		primary.Trackers = merged
	}
	return primary
}

func countStreamKinds(streams []domain.StreamSource) (directCnt, torrentCnt int) {
	for _, s := range streams {
		if torrent.IsTorrentSource(s) {
			torrentCnt++
		} else {
			directCnt++
		}
	}
	return directCnt, torrentCnt
}

func filterSourcesByMode(streams []domain.StreamSource, mode streamFilterMode) []domain.StreamSource {
	return filterSources(streams, mode, audioFilterAll)
}

func classifyStreamAudio(src domain.StreamSource) (streamAudioFilter, string) {
	explicit := strings.TrimSpace(src.Audio)
	if explicit != "" {
		low := strings.ToLower(explicit)
		switch {
		case strings.Contains(low, "dual") || strings.Contains(low, "multi"):
			return audioFilterDub, "[" + explicit + "]"
		case strings.Contains(low, "dub") || strings.Contains(low, "sulih"):
			return audioFilterDub, "[" + explicit + "]"
		case strings.Contains(low, "sub"):
			return audioFilterSub, "[" + explicit + "]"
		}
	}
	probe := strings.TrimSpace(src.Server + " " + src.QualityLabel + " " + src.FileName)
	switch {
	case reAudioDual.MatchString(probe):
		return audioFilterDub, "[Dual-Audio]"
	case reAudioDubID.MatchString(probe):
		return audioFilterDub, "[Dub:ID]"
	case reAudioDubEN.MatchString(probe):
		return audioFilterDub, "[Dub:EN]"
	case reAudioDubJP.MatchString(probe):
		return audioFilterDub, "[Dub:JP]"
	case reAudioDubGen.MatchString(probe):
		return audioFilterDub, "[Dub]"
	case reAudioSubTag.MatchString(probe):
		return audioFilterSub, "[Sub]"
	default:
		return audioFilterSub, ""
	}
}

func countStreamAudio(streams []domain.StreamSource) (dubCnt, subCnt int) {
	for _, s := range streams {
		kind, _ := classifyStreamAudio(s)
		if kind == audioFilterDub {
			dubCnt++
		} else {
			subCnt++
		}
	}
	return dubCnt, subCnt
}

func filterSources(streams []domain.StreamSource, mode streamFilterMode, audio streamAudioFilter) []domain.StreamSource {
	if mode == streamModeAll && audio == audioFilterAll {
		return append([]domain.StreamSource(nil), streams...)
	}
	wantTorrent := mode == streamModeTorrent
	out := make([]domain.StreamSource, 0, len(streams))
	for _, s := range streams {
		if mode != streamModeAll && torrent.IsTorrentSource(s) != wantTorrent {
			continue
		}
		if audio != audioFilterAll {
			ak, _ := classifyStreamAudio(s)
			if ak != audio {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

func (m *Model) allModalSources() []domain.StreamSource {
	if len(m.streamAllSources) > 0 {
		return m.streamAllSources
	}
	var flat []domain.StreamSource
	for _, g := range m.streamGroups {
		flat = append(flat, g.sources...)
	}
	return flat
}

func (m *Model) setStreamMode(mode streamFilterMode) {
	m.setStreamFilter(mode, m.streamAudioMode)
}

func (m *Model) setStreamAudioMode(audio streamAudioFilter) {
	m.setStreamFilter(m.streamMode, audio)
}

func (m *Model) setStreamFilter(mode streamFilterMode, audio streamAudioFilter) {
	if len(m.streamAllSources) == 0 {
		m.streamAllSources = m.allModalSources()
	}
	prevQuality := -1
	if m.streamTierCursor >= 0 && m.streamTierCursor < len(m.streamGroups) {
		prevQuality = m.streamGroups[m.streamTierCursor].quality
	}
	m.streamMode = mode
	m.streamAudioMode = audio
	filtered := filterSources(m.streamAllSources, mode, audio)
	groups, tierIdx := groupStreamsByQuality(filtered, m.deps.Config.Player.PreferredQuality)
	if prevQuality >= 0 {
		for i, g := range groups {
			if g.quality == prevQuality {
				tierIdx = i
				break
			}
		}
	}
	m.streamGroups = groups
	m.streamTierCursor = tierIdx
	m.streamServerCursor = 0
	m.modalVP.offset = 0
	if len(groups) == 0 {
		m.streamServerExpanded = false
	}
}

func selectDefaultQualityTier(groups []qualityGroup, preferredQuality int) int {
	if len(groups) == 0 {
		return 0
	}
	if preferredQuality <= 0 {
		return 0
	}
	// 1. Exact preferred tier match.
	for i, g := range groups {
		if g.quality == preferredQuality {
			return i
		}
	}
	// 2. Highest explicit tier strictly below preferredQuality (groups are descending).
	for i, g := range groups {
		if g.quality > 0 && g.quality < preferredQuality {
			return i
		}
	}
	// 3. Lowest available explicit tier if all explicit tiers exceed preferredQuality.
	lowestExplicit := -1
	for i, g := range groups {
		if g.quality > 0 {
			lowestExplicit = i
		}
	}
	if lowestExplicit >= 0 {
		return lowestExplicit
	}
	// 4. Fallback to Auto only when no explicit tiers exist.
	return 0
}

// buildFallbackChain constructs a strict downward fallback chain starting with the chosen tier's
// servers (chosen server first if expanded) followed by strictly lower explicit numeric tiers.
func buildFallbackChain(groups []qualityGroup, tierIdx, serverIdx int, serverExpanded bool) []domain.StreamSource {
	if tierIdx < 0 || tierIdx >= len(groups) {
		return nil
	}
	chosen := groups[tierIdx]
	orderedTier := make([]domain.StreamSource, 0, len(chosen.sources))
	if serverExpanded && serverIdx >= 0 && serverIdx < len(chosen.sources) {
		orderedTier = append(orderedTier, chosen.sources[serverIdx])
		for i, src := range chosen.sources {
			if i != serverIdx {
				orderedTier = append(orderedTier, src)
			}
		}
	} else {
		orderedTier = append(orderedTier, chosen.sources...)
	}

	if chosen.quality == 0 {
		return orderedTier
	}

	chain := make([]domain.StreamSource, 0, len(orderedTier))
	chain = append(chain, orderedTier...)
	for i := tierIdx + 1; i < len(groups); i++ {
		if groups[i].quality > 0 && groups[i].quality < chosen.quality {
			chain = append(chain, groups[i].sources...)
		}
	}
	return chain
}

func streamIdentityKey(s domain.StreamSource) string {
	return s.URL + "|" + s.InfoHash + "|" + s.Server + "|" + s.QualityLabel
}

func (m *Model) streamModalRowsCount() int {
	if m.streamServerExpanded && m.streamTierCursor >= 0 && m.streamTierCursor < len(m.streamGroups) {
		return len(m.streamGroups[m.streamTierCursor].sources)
	}
	return len(m.streamGroups)
}

func (m *Model) handleStreamModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.ForceStop):
		if m.streamAggregating || m.streamLoading || m.loadCancel != nil {
			return m, m.forceStopLoading()
		}
		return m, nil

	case key.Matches(msg, m.keys.Back):
		if m.streamServerExpanded && msg.String() == "backspace" {
			m.streamServerExpanded = false
			m.streamServerCursor = 0
			return m, nil
		}
		m.modal = modalNone
		m.streamServerExpanded = false
		if m.streamAggregating || m.streamLoading || m.loadCancel != nil {
			if m.loadCancel != nil {
				m.loadCancel()
				m.loadCancel = nil
			}
			m.loadSeq++
			m.streamAggregating = false
			m.streamLoading = false
			m.loading = false
		}
		return m, nil

	case key.Matches(msg, m.keys.Left):
		if m.streamServerExpanded {
			m.streamServerExpanded = false
			m.streamServerCursor = 0
		}
		return m, nil

	case key.Matches(msg, m.keys.Right), key.Matches(msg, m.keys.ServerMode):
		if m.streamTierCursor >= 0 && m.streamTierCursor < len(m.streamGroups) {
			m.streamServerExpanded = true
			m.streamServerCursor = 0
			m.modalVP.offset = 0
		}
		return m, nil

	case key.Matches(msg, m.keys.NextPane), key.Matches(msg, m.keys.SwitchProviderNext):
		m.setStreamMode((m.streamMode + 1) % 3)
		return m, nil

	case key.Matches(msg, m.keys.PrevPane), key.Matches(msg, m.keys.SwitchProviderPrev):
		m.setStreamMode((m.streamMode + 2) % 3)
		return m, nil

	case msg.String() == "1":
		m.setStreamMode(streamModeAll)
		return m, nil

	case msg.String() == "2":
		m.setStreamMode(streamModeDirect)
		return m, nil

	case msg.String() == "3":
		m.setStreamMode(streamModeTorrent)
		return m, nil

	case key.Matches(msg, m.keys.Up):
		if m.streamServerExpanded {
			if m.streamServerCursor > 0 {
				m.streamServerCursor--
			}
		} else if m.streamTierCursor > 0 {
			m.streamTierCursor--
			m.streamServerCursor = 0
		}
		return m, nil

	case key.Matches(msg, m.keys.Down):
		if m.streamServerExpanded {
			if m.streamTierCursor < len(m.streamGroups) && m.streamServerCursor < len(m.streamGroups[m.streamTierCursor].sources)-1 {
				m.streamServerCursor++
			}
		} else if m.streamTierCursor < len(m.streamGroups)-1 {
			m.streamTierCursor++
			m.streamServerCursor = 0
		}
		return m, nil

	case key.Matches(msg, m.keys.StreamAudio):
		m.setStreamAudioMode((m.streamAudioMode + 1) % 3)
		return m, nil

	case key.Matches(msg, m.keys.Subtitles):
		if m.focusedStreamIsHardsub() {
			return m, nil
		}
		return m, m.openSubtitlesModal(modalStreams, false)

	case key.Matches(msg, m.keys.Select):
		return m.confirmStreamSelection()
	}
	return m, nil
}

func (m *Model) confirmStreamSelection() (tea.Model, tea.Cmd) {
	ordered := buildFallbackChain(m.streamGroups, m.streamTierCursor, m.streamServerCursor, m.streamServerExpanded)
	if len(ordered) == 0 {
		if m.streamAggregating || m.streamLoading {
			return m, nil
		}
		if len(m.allModalSources()) > 0 {
			return m, m.setStatus(m.tr("No streams match this filter (press Tab/1-3 or a to switch)", "Tidak ada stream di filter ini (tekan Tab/1-3 atau a untuk ganti)"))
		}
		m.modal = modalNone
		return m, m.setStatus(m.tr("No playable streams available", "Tidak ada stream playable yang tersedia"))
	}
	if !m.deps.Config.Player.AutoFallback && len(ordered) > 1 {
		ordered = ordered[:1]
	}
	if m.playing {
		return m, m.setStatus(m.tr("Playback is still active; wait or close mpv first", "Pemutaran masih aktif; tunggu atau tutup mpv lebih dulu"))
	}
	resumeAt := 0.0
	if p, ok := m.epProgress[m.streamEp.EpisodeKey]; ok && !p.Completed && p.PositionSec > 0 {
		resumeAt = p.PositionSec
	}
	behavior := strings.ToLower(strings.TrimSpace(m.deps.Config.Player.ResumeBehavior))
	switch behavior {
	case "restart":
		resumeAt = 0
	case "ask":
		if resumeAt >= 5 {
			m.streamServerExpanded = false
			m.confirmState = confirmPromptState{
				kind:     confirmResume,
				provider: m.streamProvider,
				details:  m.streamDetails,
				episodes: append([]domain.Episode(nil), m.episodes...),
				ep:       m.streamEp,
				streams:  ordered,
				resumeAt: resumeAt,
			}
			m.modal = modalConfirm
			return m, nil
		}
		resumeAt = 0
	}
	if m.streamAggregating || m.streamLoading || m.loadCancel != nil {
		if m.loadCancel != nil {
			m.loadCancel()
			m.loadCancel = nil
		}
		m.loadSeq++
		m.streamAggregating = false
		m.streamLoading = false
		m.loading = false
	}
	if !m.deps.Config.Privacy.Incognito && m.deps.Store != nil && isEpisodicMedia(m.streamDetails, m.episodes) && len(ordered) > 0 {
		pref := BuildPlaybackPreference(m.streamProvider, m.streamDetails.ID, ordered[0], "", "", "")
		pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.deps.Store.UpsertPlaybackPreference(pCtx, pref)
		pCancel()
	}
	m.modal = modalNone
	return m, m.launchPlayChain(m.streamProvider, m.streamDetails, append([]domain.Episode(nil), m.episodes...), m.streamEp, ordered, resumeAt)
}

func (m *Model) focusedStreamIsHardsub() bool {
	if m.modal != modalStreams || m.streamTierCursor < 0 || m.streamTierCursor >= len(m.streamGroups) {
		return false
	}
	sources := m.streamGroups[m.streamTierCursor].sources
	if len(sources) == 0 {
		return false
	}
	if m.streamServerExpanded {
		if m.streamServerCursor >= 0 && m.streamServerCursor < len(sources) {
			return sources[m.streamServerCursor].Hardsub
		}
		return false
	}
	for _, s := range sources {
		if !s.Hardsub {
			return false
		}
	}
	return true
}

func (m *Model) subtitlesHidden() bool {
	if m.playing {
		return m.playingHardsub
	}
	if m.modal == modalStreams {
		return m.focusedStreamIsHardsub()
	}
	return false
}
