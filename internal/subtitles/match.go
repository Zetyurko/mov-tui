package subtitles

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// HighConfidenceMatchScore is the threshold at or above which a subtitle track
// is considered an exact or strong release match for the active video stream.
const HighConfidenceMatchScore = 180

const osdbHashChunkSize = 65536

// StreamHint carries video file metadata used to find and rank matching subtitles.
type StreamHint struct {
	FileName     string
	Server       string
	FileSize     int64
	VideoHash    string
	EpisodeTitle string
	SeasonNum    int
	EpisodeNum   int
}

// ComputeOSDBHash computes the 64-bit OpenSubtitles moviehash (16 hex chars)
// from a random-access reader of the given total file size.
func ComputeOSDBHash(r io.ReaderAt, size int64) (string, error) {
	if r == nil {
		return "", fmt.Errorf("nil reader")
	}
	if size < osdbHashChunkSize {
		return "", fmt.Errorf("file size %d too small for OpenSubtitles hash", size)
	}
	buf := make([]byte, osdbHashChunkSize)
	hash := uint64(size)

	readChunk := func(off int64) error {
		n, err := r.ReadAt(buf, off)
		if err != nil && err != io.EOF {
			return err
		}
		if n < osdbHashChunkSize {
			return fmt.Errorf("short read at offset %d: got %d", off, n)
		}
		for i := 0; i+8 <= osdbHashChunkSize; i += 8 {
			hash += binary.LittleEndian.Uint64(buf[i : i+8])
		}
		return nil
	}

	if err := readChunk(0); err != nil {
		return "", err
	}
	if err := readChunk(size - osdbHashChunkSize); err != nil {
		return "", err
	}
	return fmt.Sprintf("%016x", hash), nil
}

// ComputeHTTPVideoHash computes the OpenSubtitles hash over HTTP Range requests
// (used for local torrent HTTP streams or direct HTTP video URLs).
func ComputeHTTPVideoHash(ctx context.Context, client *http.Client, videoURL string, knownSize int64) (string, int64, error) {
	if strings.TrimSpace(videoURL) == "" {
		return "", knownSize, fmt.Errorf("empty video URL")
	}
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	fetchRange := func(start, end int64) ([]byte, int64, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, videoURL, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent {
			return nil, 0, fmt.Errorf("range not supported (HTTP %d)", resp.StatusCode)
		}
		totalSize := knownSize
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			if _, totalStr, ok := strings.Cut(cr, "/"); ok {
				if parsed, err := strconv.ParseInt(strings.TrimSpace(totalStr), 10, 64); err == nil && parsed > 0 {
					totalSize = parsed
				}
			}
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, osdbHashChunkSize+64))
		if err != nil {
			return nil, totalSize, err
		}
		if len(data) < osdbHashChunkSize {
			return nil, totalSize, fmt.Errorf("short range response: %d bytes", len(data))
		}
		return data[:osdbHashChunkSize], totalSize, nil
	}

	head, totalSize, err := fetchRange(0, osdbHashChunkSize-1)
	if err != nil {
		return "", totalSize, err
	}
	if totalSize < osdbHashChunkSize {
		return "", totalSize, fmt.Errorf("video size %d unknown or too small", totalSize)
	}
	tail, _, err := fetchRange(totalSize-osdbHashChunkSize, totalSize-1)
	if err != nil {
		return "", totalSize, err
	}

	hash := uint64(totalSize)
	for i := 0; i+8 <= osdbHashChunkSize; i += 8 {
		hash += binary.LittleEndian.Uint64(head[i : i+8])
		hash += binary.LittleEndian.Uint64(tail[i : i+8])
	}
	return fmt.Sprintf("%016x", hash), totalSize, nil
}

type releaseProfile struct {
	source      string
	distributor string
	group       string
	resolution  string
	codec       string
	edition     string
	tokens      map[string]struct{}
}

var (
	reTrailingGroup = regexp.MustCompile(`-([a-zA-Z0-9]{2,16})(?:\s*(?:\[[^\]]*\]|\([^)]*\)))*$`)
	reTokenSplit    = regexp.MustCompile(`[^a-z0-9]+`)
	reSubSeasonEp   = regexp.MustCompile(`(?i)\b(?:s(\d{1,2})e(\d{1,2})|(\d{1,2})x(\d{1,2}))\b`)
	reGenericEpName = regexp.MustCompile(`(?i)^(?:episode\s*\d+|full\s*movie|part\s*\d+)$`)
	reSubExt        = regexp.MustCompile(`(?i)\.(?:ass|ssa|srt|vtt)$`)
	reHexCRC        = regexp.MustCompile(`\[[0-9a-fA-F]{8}\]`)
	reNoiseTokens   = regexp.MustCompile(`(?i)\b(?:2160p|1080p|1080i|720p|480p|360p|4k|10bit|8bit|x264|x265|h\.?264|h\.?265|hevc|avc|aac|flac|19\d{2}|20\d{2})\b`)
	reEpKeyword     = regexp.MustCompile(`(?i)\b(?:episode|eps|ep)\.?\s*0*(\d{1,3})\b`)
	reSeasonOnly    = regexp.MustCompile(`(?i)\b(?:season|s)\s*0*(\d{1,2})\b`)
	reLeadingEp     = regexp.MustCompile(`^\s*0*(\d{1,3})\s*(?:[\.\-_–:]|\s+-\s+)`)
	reDashEp        = regexp.MustCompile(`(?i)(?:^|[\s\._])[-–]\s*0*(\d{1,3})(?:\s*(?:v\d|\[|\(|end|\b|$))`)
	reBareEp        = regexp.MustCompile(`^\s*0*(\d{1,3})\s*$`)
	stopTokens      = map[string]struct{}{
		"mkv": {}, "mp4": {}, "avi": {}, "srt": {}, "vtt": {}, "ass": {}, "ssa": {},
		"sub": {}, "idx": {}, "aac": {}, "ac3": {}, "dts": {}, "ddp": {}, "ddp5": {},
		"eac3": {}, "atmos": {}, "truehd": {}, "10bit": {}, "8bit": {}, "hdr10": {},
		"ind": {}, "eng": {}, "id": {}, "en": {}, "subtitles": {}, "subtitle": {},
		"the": {}, "and": {}, "for": {}, "with": {},
	}
	ignoredGroups = map[string]struct{}{
		"dl": {}, "rip": {}, "x264": {}, "x265": {}, "h264": {}, "h265": {},
		"1080p": {}, "720p": {}, "2160p": {}, "480p": {}, "web": {}, "bluray": {},
		"hdtv": {}, "ind": {}, "eng": {}, "id": {}, "en": {}, "hi": {}, "sdh": {},
	}
)

func parseReleaseProfile(raw string) releaseProfile {
	prof := releaseProfile{
		tokens: make(map[string]struct{}),
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return prof
	}
	base := strings.TrimSuffix(filepath.Base(s), filepath.Ext(filepath.Base(s)))
	if m := reTrailingGroup.FindStringSubmatch(base); len(m) == 2 {
		grp := strings.ToLower(m[1])
		if _, skip := ignoredGroups[grp]; !skip {
			prof.group = grp
		}
	}

	lower := strings.ToLower(s)
	parts := reTokenSplit.Split(lower, -1)
	for i, tok := range parts {
		if tok == "" {
			continue
		}
		switch tok {
		case "bluray", "bdrip", "brrip", "remux", "bdremux", "blu":
			if tok == "blu" && i+1 < len(parts) && parts[i+1] == "ray" {
				prof.source = "bluray"
			} else if tok != "blu" {
				prof.source = "bluray"
			}
		case "webdl", "webrip", "web", "hdrip":
			if prof.source == "" || prof.source == "web" {
				prof.source = "web"
			}
		case "hdtv", "pdtv", "tvrip", "dsr":
			if prof.source == "" {
				prof.source = "hdtv"
			}
		case "cam", "hdcam", "telesync", "dvdscr", "screener":
			if prof.source == "" {
				prof.source = "cam"
			}
		case "nf", "netflix":
			prof.distributor = "nf"
		case "amzn", "amazon":
			prof.distributor = "amzn"
		case "dsnp", "disney", "disneyplus":
			prof.distributor = "dsnp"
		case "atvp", "apple":
			prof.distributor = "atvp"
		case "hmax", "hbom":
			prof.distributor = "hmax"
		case "hulu":
			prof.distributor = "hulu"
		case "pcok", "peacock":
			prof.distributor = "pcok"
		case "2160p", "4k", "uhd":
			prof.resolution = "2160p"
		case "1080p", "1080i":
			prof.resolution = "1080p"
		case "720p":
			prof.resolution = "720p"
		case "480p":
			prof.resolution = "480p"
		case "x265", "h265", "hevc":
			prof.codec = "x265"
		case "x264", "h264", "avc":
			prof.codec = "x264"
		case "extended", "unrated", "imax", "remastered":
			prof.edition = tok
		case "directors":
			if i+1 < len(parts) && parts[i+1] == "cut" {
				prof.edition = "directors_cut"
			}
		case "proper", "repack":
			if prof.edition == "" {
				prof.edition = tok
			}
		}
		if len(tok) >= 3 {
			if _, stop := stopTokens[tok]; !stop {
				prof.tokens[tok] = struct{}{}
			}
		}
	}
	return prof
}

// ScoreTrackForStream computes a release-compatibility score between a subtitle track and a video stream.
func ScoreTrackForStream(tr domain.SubtitleTrack, hint StreamHint) int {
	score := 0
	if tr.HashMatched {
		score += 1000
	}

	if tr.Downloads >= 1000 {
		score += 10
	} else if tr.Downloads >= 200 {
		score += 6
	} else if tr.Downloads >= 50 {
		score += 3
	}

	videoRaw := strings.TrimSpace(hint.FileName + " " + hint.Server)
	subRaw := strings.TrimSpace(tr.ReleaseName + " " + tr.Label)
	if subRaw == "" {
		return score
	}

	if hint.SeasonNum > 0 && hint.EpisodeNum > 0 {
		matchedSeasonEp := false
		if m := reSubSeasonEp.FindStringSubmatch(subRaw); len(m) == 5 {
			matchedSeasonEp = true
			var subS, subE int
			if m[1] != "" {
				subS, _ = strconv.Atoi(m[1])
				subE, _ = strconv.Atoi(m[2])
			} else if m[3] != "" {
				subS, _ = strconv.Atoi(m[3])
				subE, _ = strconv.Atoi(m[4])
			}
			if (subS > 0 && subS != hint.SeasonNum) || (subE > 0 && subE != hint.EpisodeNum) {
				score -= 500
			}
		}
		if !matchedSeasonEp && MatchesEpisodeFromFilename(tr.Label, tr.ReleaseName, hint.SeasonNum, hint.EpisodeNum) {
			score += 20
		}
	}

	if epTitle := strings.TrimSpace(hint.EpisodeTitle); epTitle != "" && !reGenericEpName.MatchString(epTitle) {
		normEp := strings.Join(reTokenSplit.Split(strings.ToLower(epTitle), -1), " ")
		normEp = strings.TrimSpace(normEp)
		if len(normEp) >= 4 {
			normSub := strings.Join(reTokenSplit.Split(strings.ToLower(subRaw), -1), " ")
			if strings.Contains(" "+normSub+" ", " "+normEp+" ") {
				score += 60
			}
		}
	}

	if videoRaw == "" {
		return score
	}

	vp := parseReleaseProfile(hint.FileName)
	if vp.source == "" || vp.distributor == "" || vp.resolution == "" {
		spFallback := parseReleaseProfile(videoRaw)
		if vp.source == "" {
			vp.source = spFallback.source
		}
		if vp.distributor == "" {
			vp.distributor = spFallback.distributor
		}
		if vp.resolution == "" {
			vp.resolution = spFallback.resolution
		}
		if vp.codec == "" {
			vp.codec = spFallback.codec
		}
		if vp.edition == "" {
			vp.edition = spFallback.edition
		}
		for tok := range spFallback.tokens {
			vp.tokens[tok] = struct{}{}
		}
	}
	sp := parseReleaseProfile(subRaw)

	if vp.group != "" && sp.group != "" {
		if vp.group == sp.group {
			score += 200
		}
	}

	if vp.source != "" && sp.source != "" {
		if vp.source == sp.source {
			score += 120
		} else {
			score -= 60
		}
	}

	if vp.distributor != "" && sp.distributor != "" {
		if vp.distributor == sp.distributor {
			score += 90
		} else {
			score -= 40
		}
	}

	if vp.resolution != "" && sp.resolution != "" {
		if vp.resolution == sp.resolution {
			score += 25
		}
	}

	if vp.codec != "" && sp.codec != "" {
		if vp.codec == sp.codec {
			score += 15
		}
	}

	if vp.edition != "" || sp.edition != "" {
		if vp.edition != "" && sp.edition == vp.edition {
			score += 80
		} else if (vp.edition == "extended" || sp.edition == "extended") ||
			(vp.edition == "directors_cut" || sp.edition == "directors_cut") ||
			(vp.edition == "unrated" || sp.edition == "unrated") {
			score -= 50
		}
	}

	overlap := 0
	for tok := range sp.tokens {
		if _, ok := vp.tokens[tok]; ok {
			overlap += 10
			if overlap >= 60 {
				break
			}
		}
	}
	score += overlap
	return score
}

// SortTracksForStream orders subtitle tracks by preferred language rank first,
// then by release/hash compatibility with the active stream.
func SortTracksForStream(tracks []domain.SubtitleTrack, preferred []string, hint StreamHint) {
	prefRank := make(map[string]int, len(preferred))
	for i, p := range preferred {
		norm := NormalizeLang(p)
		if _, exists := prefRank[norm]; !exists {
			prefRank[norm] = i
		}
	}
	rankOf := func(tr domain.SubtitleTrack) int {
		if r, ok := prefRank[NormalizeLang(tr.Lang)]; ok {
			return r
		}
		return len(prefRank) + 100
	}

	hasVideoHint := strings.TrimSpace(hint.FileName) != "" || strings.TrimSpace(hint.VideoHash) != ""
	for i := range tracks {
		tracks[i].MatchScore = ScoreTrackForStream(tracks[i], hint)
	}

	effectiveScore := func(tr domain.SubtitleTrack) int {
		s := tr.MatchScore
		if strings.EqualFold(tr.Source, "Local") {
			s += 2000
		} else if strings.EqualFold(tr.Source, "Stream") {
			if hasVideoHint {
				s += 150
			} else {
				s += 250
			}
		}
		return s
	}

	sort.SliceStable(tracks, func(i, j int) bool {
		ri, rj := rankOf(tracks[i]), rankOf(tracks[j])
		if ri != rj {
			return ri < rj
		}
		li, lj := NormalizeLang(tracks[i].Lang), NormalizeLang(tracks[j].Lang)
		if li != lj {
			return li < lj
		}
		si, sj := effectiveScore(tracks[i]), effectiveScore(tracks[j])
		if si != sj {
			return si > sj
		}
		if tracks[i].Downloads != tracks[j].Downloads {
			return tracks[i].Downloads > tracks[j].Downloads
		}
		return false
	})
}

// MatchesEpisodeFromFilename checks whether a subtitle filename or release name matches wantSeason/wantEp
// when OpenSubtitles metadata is tagged S0E0.
func MatchesEpisodeFromFilename(fileName, releaseName string, wantSeason, wantEp int) bool {
	if wantEp <= 0 {
		return true
	}
	matchSingleName := func(raw string) (matched bool, decided bool) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return false, false
		}
		s = reSubExt.ReplaceAllString(s, "")
		s = reHexCRC.ReplaceAllString(s, " ")
		s = reNoiseTokens.ReplaceAllString(s, " ")
		s = strings.TrimSpace(s)
		if s == "" {
			return false, false
		}

		// Rule 1: SxxExx / SxEE
		if m := reSubSeasonEp.FindStringSubmatch(s); len(m) == 5 {
			var subS, subE int
			if m[1] != "" {
				subS, _ = strconv.Atoi(m[1])
				subE, _ = strconv.Atoi(m[2])
			} else if m[3] != "" {
				subS, _ = strconv.Atoi(m[3])
				subE, _ = strconv.Atoi(m[4])
			}
			return (wantSeason <= 0 || subS == wantSeason) && subE == wantEp, true
		}

		explicitSeason := 0
		hasExplicitSeason := false
		if sm := reSeasonOnly.FindStringSubmatch(s); len(sm) == 2 {
			if n, err := strconv.Atoi(sm[1]); err == nil && n > 0 {
				explicitSeason = n
				hasExplicitSeason = true
			}
		}

		// Rule 2: Explicit Ep / Eps / Episode keyword
		if m := reEpKeyword.FindStringSubmatch(s); len(m) == 2 {
			if hasExplicitSeason && wantSeason > 0 && explicitSeason != wantSeason {
				return false, true
			}
			e, _ := strconv.Atoi(m[1])
			return e == wantEp, true
		}

		// Rule 3: Leading episode number (e.g. "01. Bunuh Kegelapan.ass")
		if m := reLeadingEp.FindStringSubmatch(s); len(m) == 2 {
			if wantSeason > 1 && (!hasExplicitSeason || explicitSeason != wantSeason) {
				return false, true
			}
			e, _ := strconv.Atoi(m[1])
			return e == wantEp, true
		}

		// Rule 4: Dash-separated anime episode number (e.g. "Akame ga Kill. - 01")
		if m := reDashEp.FindStringSubmatch(s); len(m) == 2 {
			if hasExplicitSeason {
				if wantSeason > 0 && explicitSeason != wantSeason {
					return false, true
				}
			} else if wantSeason > 1 {
				return false, true
			}
			e, _ := strconv.Atoi(m[1])
			return e == wantEp, true
		}

		// Rule 5: Bare episode number filename (e.g. "22.ass")
		if m := reBareEp.FindStringSubmatch(s); len(m) == 2 {
			e, _ := strconv.Atoi(m[1])
			return wantSeason <= 1 && e == wantEp, true
		}

		return false, false
	}

	if m, decided := matchSingleName(fileName); decided {
		return m
	}
	m, _ := matchSingleName(releaseName)
	return m
}
