package tui

import (
	"regexp"
	"sort"
	"strings"

	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

var (
	reSigResolution = regexp.MustCompile(`(?i)\b(\d{3,4}p|4k|uhd|fhd|hd|sd)\b`)
	reSigSize       = regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?\s*(gb|mb|gib|mib|kb|kib)\b`)
	reSigEpisode    = regexp.MustCompile(`(?i)\b(?:s\d{1,2}e\d{1,3}|e\d{1,3}|ep(?:isode)?\s*\d{1,3})\b`)
	reSigSubDubTag  = regexp.MustCompile(`(?i)[\[(]\s*(?:sub\s*indo|sub\s*en|subbed|softsub|hardsub|dubbed|dub|dual[\s._-]*audio|multi[\s._-]*audio)\s*[\])]`)
	reSigPeerEmoji  = regexp.MustCompile(`[👤💾⚙️🎬🔥⚡\x{1F300}-\x{1FAFF}]+`)
	reMultiSpace    = regexp.MustCompile(`\s+`)
)

// isEpisodicMedia returns true for multi-episode / episodic media (series, anime, drama)
// and false for movies or single "main" standalone entries.
func isEpisodicMedia(det domain.MediaDetails, episodes []domain.Episode) bool {
	if len(episodes) > 1 {
		return true
	}
	if len(episodes) == 1 && strings.EqualFold(strings.TrimSpace(episodes[0].EpisodeKey), "main") {
		return false
	}
	switch det.MediaType {
	case domain.MediaSeries, domain.MediaAnime:
		return true
	case domain.MediaMovie:
		return false
	default:
		return len(episodes) > 0 && !strings.EqualFold(strings.TrimSpace(episodes[0].EpisodeKey), "main")
	}
}

// NormalizeServerSignature normalizes a StreamSource's Server label so per-episode variations
// (resolution, file size, episode numbers, sub/dub tags, emoji counters) collapse to one stable server ID.
func NormalizeServerSignature(src domain.StreamSource) string {
	raw := strings.TrimSpace(src.Server)
	if raw == "" {
		raw = strings.TrimSpace(src.QualityLabel)
	}
	if raw == "" {
		return ""
	}
	s := reSigPeerEmoji.ReplaceAllString(raw, " ")
	s = reSigSubDubTag.ReplaceAllString(s, " ")
	s = reSigResolution.ReplaceAllString(s, " ")
	s = reSigSize.ReplaceAllString(s, " ")
	s = reSigEpisode.ReplaceAllString(s, " ")
	s = strings.Trim(s, " |-_•·:")
	s = reMultiSpace.ReplaceAllString(s, " ")
	return strings.ToLower(strings.TrimSpace(s))
}

func extractProviderPrefix(sig string) string {
	if strings.HasPrefix(sig, "[") {
		if idx := strings.Index(sig, "]"); idx > 1 {
			return strings.TrimSpace(sig[1:idx])
		}
	}
	return ""
}

func streamQualityValue(src domain.StreamSource) int {
	if src.Quality > 0 {
		return src.Quality
	}
	return parseQualityFromLabel(src.QualityLabel)
}

func streamModeName(src domain.StreamSource) string {
	if torrent.IsTorrentSource(src) {
		return "torrent"
	}
	return "direct"
}

func streamAudioModeName(src domain.StreamSource) string {
	ak, _ := classifyStreamAudio(src)
	if ak == audioFilterDub {
		return "dub"
	}
	return "sub"
}

// BuildPlaybackPreference constructs a PlaybackPreference snapshot from a chosen StreamSource.
func BuildPlaybackPreference(providerID, mediaID string, src domain.StreamSource, audioLang, subLang, subSource string) domain.PlaybackPreference {
	return domain.PlaybackPreference{
		ProviderID: providerID,
		MediaID:    mediaID,
		ServerSig:  NormalizeServerSignature(src),
		ServerRaw:  strings.TrimSpace(src.Server),
		Quality:    streamQualityValue(src),
		StreamMode: streamModeName(src),
		AudioMode:  streamAudioModeName(src),
		AudioLang:  strings.TrimSpace(audioLang),
		SubLang:    strings.TrimSpace(subLang),
		SubSource:  strings.TrimSpace(subSource),
	}
}

// RankStreamsByPreference stably sorts candidate streams so the user's saved server, quality,
// stream mode, and audio mode come first while preserving all other streams as automatic fallbacks.
func RankStreamsByPreference(streams []domain.StreamSource, pref domain.PlaybackPreference) []domain.StreamSource {
	if len(streams) <= 1 {
		return append([]domain.StreamSource(nil), streams...)
	}
	wantSig := strings.ToLower(strings.TrimSpace(pref.ServerSig))
	wantPrefix := extractProviderPrefix(wantSig)
	wantQual := pref.Quality
	wantMode := strings.ToLower(strings.TrimSpace(pref.StreamMode))
	wantAudio := strings.ToLower(strings.TrimSpace(pref.AudioMode))

	type scored struct {
		src   domain.StreamSource
		score int
		idx   int
	}
	items := make([]scored, len(streams))
	for i, s := range streams {
		sc := 0
		sig := NormalizeServerSignature(s)
		if wantSig != "" {
			if sig == wantSig {
				sc += 1000
			} else if wantPrefix != "" && extractProviderPrefix(sig) == wantPrefix {
				sc += 400
			}
		}
		q := streamQualityValue(s)
		if wantQual > 0 && q > 0 {
			if q == wantQual {
				sc += 300
			} else {
				diff := q - wantQual
				if diff < 0 {
					diff = -diff
				}
				if diff < 250 {
					sc += 250 - diff
				}
			}
		}
		if wantMode != "" && streamModeName(s) == wantMode {
			sc += 200
		}
		if wantAudio != "" && streamAudioModeName(s) == wantAudio {
			sc += 150
		}
		items[i] = scored{src: s, score: sc, idx: i}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].idx < items[j].idx
	})

	out := make([]domain.StreamSource, len(items))
	for i, it := range items {
		out[i] = it.src
	}
	return out
}

func findPrevEpisode(eps []domain.Episode, current domain.Episode) *domain.Episode {
	if len(eps) <= 1 {
		return nil
	}
	sorted := sortEpisodesStable(eps)
	for i, ep := range sorted {
		if ep.EpisodeKey == current.EpisodeKey && i > 0 {
			prev := sorted[i-1]
			return &prev
		}
	}
	return nil
}
