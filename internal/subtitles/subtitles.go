package subtitles

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/plugin"
)

const (
	defaultOpenSubV3BaseURL   = "https://opensubtitles-v3.strem.io"
	defaultOpenSubPlusBaseURL = "https://opensubtitles.stremio.homes"
	defaultOpenSubRestBaseURL = "https://rest.opensubtitles.org"
	defaultWyzieBaseURL       = "https://sub.wyzie.ru"
	defaultCinemetaBaseURL    = "https://v3-cinemeta.strem.io"
	maxSubtitleBytes          = 10 << 20 // 10 MiB
)

// Query describes the media identity used to search across subtitle providers.
type Query struct {
	IMDbID         string
	Title          string
	Year           int
	MediaType      domain.MediaType
	SeasonNum      int
	EpisodeNum     int
	EpisodeID      string
	PreferredLangs []string
	FileName       string
	Server         string
	FileSize       int64
	VideoHash      string
	EpisodeTitle   string
}

// StreamHint extracts stream-level file metadata for release/hash ranking.
func (q Query) StreamHint() StreamHint {
	return StreamHint{
		FileName:     q.FileName,
		Server:       q.Server,
		FileSize:     q.FileSize,
		VideoHash:    q.VideoHash,
		EpisodeTitle: q.EpisodeTitle,
		SeasonNum:    q.SeasonNum,
		EpisodeNum:   q.EpisodeNum,
	}
}

// StremioVideoID computes a Stremio-compatible video identifier (e.g. tt123:1:2 or tt123).
func (q Query) StremioVideoID() string {
	imdb := strings.TrimSpace(q.IMDbID)
	if imdb == "" {
		return ""
	}
	if q.MediaType != domain.MediaMovie {
		if q.SeasonNum > 0 && q.EpisodeNum > 0 {
			return fmt.Sprintf("%s:%d:%d", imdb, q.SeasonNum, q.EpisodeNum)
		}
		if q.SeasonNum == 0 && q.EpisodeNum > 0 {
			if epID := strings.TrimSpace(q.EpisodeID); strings.HasPrefix(epID, imdb+":") {
				return epID
			}
			return fmt.Sprintf("%s:1:%d", imdb, q.EpisodeNum)
		}
	}
	return imdb
}

// Source fetches matching subtitle candidates for a Query.
type Source interface {
	Name() string
	Search(ctx context.Context, q Query) ([]domain.SubtitleTrack, error)
}

// Manager aggregates online subtitle providers concurrently and caches downloaded/extracted files.
type Manager struct {
	cacheDir            string
	client              *http.Client
	sources             []Source
	requestTimeout      time.Duration
	imdbResolverBaseURL string
	imdbCacheMu         sync.RWMutex
	imdbCache           map[string]string
}

// NewManager creates a subtitle Manager configured from source names ("opensubtitles-v3", "wyzie", or custom URLs).
func NewManager(cacheDir string, httpTimeout time.Duration, allowPrivate bool, enabledSources []string) *Manager {
	if httpTimeout <= 0 {
		httpTimeout = 10 * time.Second
	}
	client := plugin.NewGuardedHTTPClient(httpTimeout, allowPrivate)
	var srcs []Source
	hasPlus := false
	hasRest := false
	hasLegacyOpenSub := false
	for _, raw := range enabledSources {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "opensubtitles-plus", "opensubtitles+":
			hasPlus = true
		case "opensubtitles-rest", "opensubtitles.org":
			hasRest = true
		case "opensubtitles", "opensubtitles-v3":
			hasLegacyOpenSub = true
		}
	}
	if hasLegacyOpenSub && !hasPlus {
		srcs = append(srcs, &OpenSubtitlesPlusSource{BaseURL: defaultOpenSubPlusBaseURL, Client: client})
	}
	if hasLegacyOpenSub && !hasRest {
		srcs = append(srcs, &OpenSubtitlesRestSource{BaseURL: defaultOpenSubRestBaseURL, Client: client})
	}
	for _, raw := range enabledSources {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "opensubtitles-plus", "opensubtitles+":
			srcs = append(srcs, &OpenSubtitlesPlusSource{BaseURL: defaultOpenSubPlusBaseURL, Client: client})
		case "opensubtitles-rest", "opensubtitles.org":
			srcs = append(srcs, &OpenSubtitlesRestSource{BaseURL: defaultOpenSubRestBaseURL, Client: client})
		case "opensubtitles", "opensubtitles-v3":
			srcs = append(srcs, &OpenSubtitlesV3Source{BaseURL: defaultOpenSubV3BaseURL, Client: client})
		case "wyzie":
			srcs = append(srcs, &WyzieSource{BaseURL: defaultWyzieBaseURL, Client: client})
		default:
			if strings.HasPrefix(strings.ToLower(key), "http://") || strings.HasPrefix(strings.ToLower(key), "https://") {
				base := plugin.StremioBaseURL(key)
				srcs = append(srcs, &OpenSubtitlesV3Source{NameOverride: base, BaseURL: base, Client: client})
			}
		}
	}
	return &Manager{
		cacheDir:            cacheDir,
		client:              client,
		sources:             srcs,
		requestTimeout:      httpTimeout,
		imdbResolverBaseURL: defaultCinemetaBaseURL,
		imdbCache:           make(map[string]string),
	}
}

// NewManagerWithSources constructs a Manager with explicit custom sources (useful for testing).
func NewManagerWithSources(cacheDir string, client *http.Client, timeout time.Duration, sources ...Source) *Manager {
	if client == nil {
		client = plugin.NewGuardedHTTPClient(5*time.Second, true)
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Manager{
		cacheDir:       cacheDir,
		client:         client,
		sources:        sources,
		requestTimeout: timeout,
		imdbCache:      make(map[string]string),
	}
}

// SetIMDbResolverBaseURL configures a custom Cinemeta-compatible catalog base URL for resolving missing IMDb IDs.
func (m *Manager) SetIMDbResolverBaseURL(base string) {
	if m != nil {
		m.imdbResolverBaseURL = strings.TrimRight(strings.TrimSpace(base), "/")
	}
}

// AggregateResult bundles merged, ranked subtitles along with non-fatal source warnings.
type AggregateResult struct {
	Tracks   []domain.SubtitleTrack
	Warnings []string
}

// Aggregate queries all configured subtitle sources plus any Stremio subtitle addons in parallel,
// combines them with stream-bundled tracks, deduplicates by URL, and ranks by PreferredLangs.
func (m *Manager) Aggregate(
	ctx context.Context,
	q Query,
	streamTracks []domain.SubtitleTrack,
	stremioAddons []plugin.StremioSubtitleFetcher,
) AggregateResult {
	if m == nil {
		tracks := append([]domain.SubtitleTrack(nil), streamTracks...)
		SortTracks(tracks, q.PreferredLangs)
		return AggregateResult{Tracks: tracks}
	}

	reqCtx, cancel := context.WithTimeout(ctx, m.requestTimeout)
	defer cancel()

	if strings.TrimSpace(q.IMDbID) == "" && strings.TrimSpace(q.Title) != "" {
		if resolved := m.resolveIMDbID(reqCtx, q); resolved != "" {
			q.IMDbID = resolved
		}
	}

	type sourceOut struct {
		tracks []domain.SubtitleTrack
		warn   string
	}
	totalJobs := len(m.sources) + len(stremioAddons)
	ch := make(chan sourceOut, max(1, totalJobs))
	var wg sync.WaitGroup

	for _, src := range m.sources {
		src := src
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := src.Search(reqCtx, q)
			if err != nil {
				ch <- sourceOut{warn: fmt.Sprintf("%s: %v", src.Name(), err)}
				return
			}
			ch <- sourceOut{tracks: items}
		}()
	}

	videoID := q.StremioVideoID()
	stType := "movie"
	if q.MediaType != domain.MediaMovie {
		stType = "series"
	}
	for _, addon := range stremioAddons {
		addon := addon
		if videoID == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := addon.FetchSubtitles(reqCtx, stType, videoID)
			if err != nil {
				ch <- sourceOut{warn: fmt.Sprintf("%s: %v", addon.Manifest().Name, err)}
				return
			}
			ch <- sourceOut{tracks: items}
		}()
	}

	wg.Wait()
	close(ch)

	seen := make(map[string]domain.SubtitleTrack)
	var order []string
	addTrack := func(tr domain.SubtitleTrack, defaultSrc string) {
		key := strings.TrimSpace(tr.LocalPath)
		if key == "" {
			key = strings.TrimSpace(tr.URL)
		}
		if key == "" {
			return
		}
		if tr.Source == "" {
			tr.Source = defaultSrc
		}
		if tr.Lang == "" {
			tr.Lang = "und"
		}
		if tr.Label == "" {
			tr.Label = CanonicalLangDisplay(tr.Lang)
		}
		if existing, ok := seen[key]; ok {
			if existing.Label == "" && tr.Label != "" {
				seen[key] = tr
			}
			return
		}
		seen[key] = tr
		order = append(order, key)
	}

	for _, tr := range streamTracks {
		addTrack(tr, "Stream")
	}
	var warnings []string
	for res := range ch {
		if res.warn != "" {
			warnings = append(warnings, res.warn)
		}
		for _, tr := range res.tracks {
			addTrack(tr, "Online")
		}
	}

	merged := make([]domain.SubtitleTrack, 0, len(order))
	for _, k := range order {
		merged = append(merged, seen[k])
	}
	SortTracksForStream(merged, q.PreferredLangs, q.StreamHint())
	return AggregateResult{Tracks: merged, Warnings: warnings}
}

// PrepareFile ensures track is available as a local subtitle file (extracting .zip if needed).
func (m *Manager) PrepareFile(ctx context.Context, track domain.SubtitleTrack) (string, error) {
	if lp := strings.TrimSpace(track.LocalPath); lp != "" {
		if _, err := os.Stat(lp); err == nil {
			return lp, nil
		}
	}
	u := strings.TrimSpace(track.URL)
	if u == "" {
		return "", errors.New("subtitle track missing path or URL")
	}
	lowerU := strings.ToLower(u)
	if !strings.HasPrefix(lowerU, "http://") && !strings.HasPrefix(lowerU, "https://") {
		if _, err := os.Stat(u); err != nil {
			return "", fmt.Errorf("local subtitle not found: %w", err)
		}
		return u, nil
	}
	if m == nil || m.cacheDir == "" {
		return "", errors.New("subtitle cache directory not configured")
	}

	sum := sha256.Sum256([]byte(u))
	hashHex := hex.EncodeToString(sum[:])
	for _, ext := range []string{".ass", ".ssa", ".vtt", ".srt"} {
		candidate := filepath.Join(m.cacheDir, hashHex+ext)
		if info, err := os.Stat(candidate); err == nil && info.Size() > 0 {
			return candidate, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	for k, v := range track.Headers {
		req.Header.Set(k, v)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("download subtitle HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return "", err
	}

	ext := detectSubtitleExt(u, resp.Header.Get("Content-Type"), raw)
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		decompressed, err := extractSubtitleFromGzip(raw)
		if err != nil {
			return "", err
		}
		raw = decompressed
		ext = detectSubtitleExt(strings.TrimSuffix(u, ".gz"), "", raw)
	} else if len(raw) >= 4 && bytes.Equal(raw[:4], []byte{'P', 'K', 0x03, 0x04}) {
		extracted, zipExt, err := extractSubtitleFromZip(raw)
		if err != nil {
			return "", err
		}
		raw = extracted
		ext = zipExt
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", errors.New("downloaded subtitle file is empty")
	}
	if err := os.MkdirAll(m.cacheDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(m.cacheDir, hashHex+ext)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	return target, nil
}

func extractSubtitleFromZip(data []byte) ([]byte, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", fmt.Errorf("invalid subtitle zip: %w", err)
	}
	priority := []string{".ass", ".ssa", ".srt", ".vtt"}
	var best *zip.File
	bestRank := 99
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f.Name))
		for rank, want := range priority {
			if ext == want && rank < bestRank {
				best = f
				bestRank = rank
			}
		}
	}
	if best == nil {
		return nil, "", errors.New("subtitle zip contains no .srt/.ass/.ssa/.vtt file")
	}
	rc, err := best.Open()
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	out, err := io.ReadAll(io.LimitReader(rc, maxSubtitleBytes))
	if err != nil {
		return nil, "", err
	}
	return out, strings.ToLower(filepath.Ext(best.Name)), nil
}

func extractSubtitleFromGzip(data []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip subtitle: %w", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(io.LimitReader(gr, maxSubtitleBytes))
	if err != nil {
		return nil, fmt.Errorf("decompress gzip subtitle: %w", err)
	}
	return out, nil
}

func detectSubtitleExt(rawURL, contentType string, body []byte) string {
	if u, err := url.Parse(rawURL); err == nil {
		switch strings.ToLower(filepath.Ext(u.Path)) {
		case ".ass", ".ssa", ".vtt", ".srt":
			return strings.ToLower(filepath.Ext(u.Path))
		}
	}
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "vtt"):
		return ".vtt"
	case strings.Contains(ct, "ass"), strings.Contains(ct, "ssa"):
		return ".ass"
	}
	trim := strings.TrimSpace(string(body[:min(len(body), 128)]))
	switch {
	case strings.HasPrefix(trim, "WEBVTT"):
		return ".vtt"
	case strings.Contains(trim, "[Script Info]"):
		return ".ass"
	default:
		return ".srt"
	}
}

// OpenSubtitlesPlusSource queries opensubtitles.stremio.homes with language filtering (including Indonesian).
type OpenSubtitlesPlusSource struct {
	BaseURL string
	Client  *http.Client
}

func (s *OpenSubtitlesPlusSource) Name() string { return "OpenSubtitles+" }

func (s *OpenSubtitlesPlusSource) Search(ctx context.Context, q Query) ([]domain.SubtitleTrack, error) {
	videoID := q.StremioVideoID()
	if videoID == "" {
		return nil, nil
	}
	stType := "movie"
	if q.MediaType != domain.MediaMovie {
		stType = "series"
	}
	langCodes := make([]string, 0, 4)
	seenLang := make(map[string]struct{}, 4)
	for _, raw := range q.PreferredLangs {
		norm := NormalizeLang(raw)
		if len(norm) == 2 && isLowerASCIIAlpha(norm) {
			if _, ok := seenLang[norm]; !ok {
				seenLang[norm] = struct{}{}
				langCodes = append(langCodes, norm)
			}
		}
	}
	if len(langCodes) == 0 {
		langCodes = []string{"id", "en"}
	}
	langsSeg := strings.Join(langCodes, "|")

	base := strings.TrimRight(s.BaseURL, "/")
	endpoint := fmt.Sprintf("%s/%s/ai-translated=true|from=all|auto-adjustment=true/subtitles/%s/%s.json",
		base, langsSeg, url.PathEscape(stType), url.PathEscape(videoID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Subtitles []struct {
			ID               string `json:"id"`
			URL              string `json:"url"`
			Lang             string `json:"lang"`
			LangCode         string `json:"lang_code"`
			Title            string `json:"title"`
			SubtitleFileName string `json:"subtitleFileName"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := make([]domain.SubtitleTrack, 0, len(payload.Subtitles))
	for i, item := range payload.Subtitles {
		u := strings.TrimSpace(item.URL)
		if u == "" {
			continue
		}
		rawLang := strings.TrimSpace(item.LangCode)
		if rawLang == "" {
			rawLang = item.Lang
		}
		lang := NormalizeLang(rawLang)
		lbl := strings.TrimSpace(item.SubtitleFileName)
		if lbl == "" {
			lbl = strings.TrimSpace(item.Title)
		}
		if lbl == "" {
			idTrim := strings.TrimSpace(item.ID)
			if idTrim != "" && !isAllDigits(idTrim) && !strings.EqualFold(idTrim, lang) && !strings.HasPrefix(idTrim, "http") {
				lbl = idTrim
			}
		}
		if lbl == "" {
			lbl = fmt.Sprintf("%s #%d", CanonicalLangDisplay(lang), i+1)
		}
		relName := strings.TrimSpace(item.SubtitleFileName)
		if relName == "" {
			relName = strings.TrimSpace(item.Title)
		}
		out = append(out, domain.SubtitleTrack{
			URL:         u,
			Lang:        lang,
			Label:       lbl,
			Source:      s.Name(),
			ReleaseName: relName,
		})
	}
	return out, nil
}

func isLowerASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return len(s) > 0
}

// OpenSubtitlesRestSource queries rest.opensubtitles.org using IMDb ID and ISO-639-2B language codes.
type OpenSubtitlesRestSource struct {
	BaseURL string
	Client  *http.Client
}

func (s *OpenSubtitlesRestSource) Name() string { return "OpenSubtitles.org" }

func (s *OpenSubtitlesRestSource) Search(ctx context.Context, q Query) ([]domain.SubtitleTrack, error) {
	imdb := strings.TrimSpace(strings.ToLower(q.IMDbID))
	if !strings.HasPrefix(imdb, "tt") {
		return nil, nil
	}
	imdbNum := strings.TrimPrefix(imdb, "tt")
	if imdbNum == "" || !isAllDigits(imdbNum) {
		return nil, nil
	}

	lang3List := make([]string, 0, 2)
	seen3 := make(map[string]struct{}, 2)
	for _, raw := range q.PreferredLangs {
		code3 := toISO6392B(raw)
		if code3 == "" {
			continue
		}
		if _, ok := seen3[code3]; ok {
			continue
		}
		seen3[code3] = struct{}{}
		lang3List = append(lang3List, code3)
		if len(lang3List) >= 2 {
			break
		}
	}
	if len(lang3List) == 0 {
		lang3List = []string{"ind", "eng"}
	}

	base := strings.TrimRight(s.BaseURL, "/")
	wantSeason, wantEp := 0, 0
	if q.MediaType != domain.MediaMovie && q.EpisodeNum > 0 {
		wantSeason = q.SeasonNum
		if wantSeason == 0 && !strings.Contains(q.EpisodeID, ":0:") {
			wantSeason = 1
		}
		wantEp = q.EpisodeNum
	}
	var out []domain.SubtitleTrack
	var firstErr error
	for _, lang3 := range lang3List {
		// Exact hash + size lookup first when available (alphabetical: moviebytesize, moviehash, sublanguageid).
		if hash := strings.TrimSpace(strings.ToLower(q.VideoHash)); hash != "" && q.FileSize > 0 {
			hashEndpoint := fmt.Sprintf("%s/search/moviebytesize-%d/moviehash-%s/sublanguageid-%s",
				base, q.FileSize, hash, lang3)
			if hashed, err := s.fetchLang(ctx, hashEndpoint, true, hash, wantSeason, wantEp); err == nil && len(hashed) > 0 {
				out = append(out, hashed...)
			}
		}
		// rest.opensubtitles.org requires path segments in strict alphabetical order.
		var endpoint string
		if wantSeason > 0 && wantEp > 0 {
			endpoint = fmt.Sprintf("%s/search/episode-%d/imdbid-%s/season-%d/sublanguageid-%s",
				base, wantEp, imdbNum, wantSeason, lang3)
		} else {
			endpoint = fmt.Sprintf("%s/search/imdbid-%s/sublanguageid-%s", base, imdbNum, lang3)
		}
		items, err := s.fetchLang(ctx, endpoint, false, strings.TrimSpace(strings.ToLower(q.VideoHash)), wantSeason, wantEp)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, items...)
		if wantSeason > 0 && wantEp > 0 && len(items) < 2 {
			fallbackEndpoint := fmt.Sprintf("%s/search/imdbid-%s/sublanguageid-%s", base, imdbNum, lang3)
			if fbItems, fbErr := s.fetchLangWithFilter(ctx, fallbackEndpoint, false, strings.TrimSpace(strings.ToLower(q.VideoHash)), wantSeason, wantEp, true); fbErr == nil && len(fbItems) > 0 {
				seenURL := make(map[string]struct{}, len(out))
				for _, tr := range out {
					seenURL[tr.URL] = struct{}{}
				}
				for _, tr := range fbItems {
					if _, exists := seenURL[tr.URL]; exists {
						continue
					}
					seenURL[tr.URL] = struct{}{}
					out = append(out, tr)
				}
			}
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (s *OpenSubtitlesRestSource) fetchLang(ctx context.Context, endpoint string, forceHashMatch bool, targetHash string, wantSeason, wantEp int) ([]domain.SubtitleTrack, error) {
	return s.fetchLangWithFilter(ctx, endpoint, forceHashMatch, targetHash, wantSeason, wantEp, false)
}

func (s *OpenSubtitlesRestSource) fetchLangWithFilter(ctx context.Context, endpoint string, forceHashMatch bool, targetHash string, wantSeason, wantEp int, allowS0E0FilenameMatch bool) ([]domain.SubtitleTrack, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TemporaryUserAgent")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return nil, err
	}
	var items []struct {
		SubFileName      string `json:"SubFileName"`
		MovieReleaseName string `json:"MovieReleaseName"`
		SubDownloadLink  string `json:"SubDownloadLink"`
		ISO639           string `json:"ISO639"`
		SubLanguageID    string `json:"SubLanguageID"`
		SubDownloadsCnt  string `json:"SubDownloadsCnt"`
		MovieFPS         string `json:"MovieFPS"`
		MovieHash        string `json:"MovieHash"`
		SeriesSeason     string `json:"SeriesSeason"`
		SeriesEpisode    string `json:"SeriesEpisode"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	sort.SliceStable(items, func(i, j int) bool {
		di, _ := strconv.Atoi(strings.TrimSpace(items[i].SubDownloadsCnt))
		dj, _ := strconv.Atoi(strings.TrimSpace(items[j].SubDownloadsCnt))
		return di > dj
	})
	limit := min(15, len(items))
	out := make([]domain.SubtitleTrack, 0, limit)
	for i := 0; i < len(items) && len(out) < limit; i++ {
		it := items[i]
		if wantSeason > 0 && wantEp > 0 {
			ss, _ := strconv.Atoi(strings.TrimSpace(it.SeriesSeason))
			se, _ := strconv.Atoi(strings.TrimSpace(it.SeriesEpisode))
			if allowS0E0FilenameMatch {
				if ss > 0 || se > 0 {
					if (ss > 0 && ss != wantSeason) || se != wantEp {
						continue
					}
				} else if !MatchesEpisodeFromFilename(it.SubFileName, it.MovieReleaseName, wantSeason, wantEp) {
					continue
				}
			} else if (ss > 0 && ss != wantSeason) || (se > 0 && se != wantEp) {
				continue
			}
		}
		dl := strings.TrimSpace(it.SubDownloadLink)
		if dl == "" {
			continue
		}
		rawLang := strings.TrimSpace(it.ISO639)
		if rawLang == "" {
			rawLang = it.SubLanguageID
		}
		lang := NormalizeLang(rawLang)
		lbl := strings.TrimSpace(it.SubFileName)
		if lbl == "" {
			lbl = strings.TrimSpace(it.MovieReleaseName)
		}
		if lbl == "" {
			lbl = fmt.Sprintf("%s #%d", CanonicalLangDisplay(lang), i+1)
		}
		dlCount, _ := strconv.Atoi(strings.TrimSpace(it.SubDownloadsCnt))
		fps, _ := strconv.ParseFloat(strings.TrimSpace(it.MovieFPS), 64)
		relName := strings.TrimSpace(it.MovieReleaseName)
		if relName == "" {
			relName = strings.TrimSpace(it.SubFileName)
		}
		hashMatched := forceHashMatch || (targetHash != "" && strings.EqualFold(strings.TrimSpace(it.MovieHash), targetHash))
		out = append(out, domain.SubtitleTrack{
			URL:         dl,
			Lang:        lang,
			Label:       lbl,
			Source:      s.Name(),
			Headers:     map[string]string{"User-Agent": "TemporaryUserAgent"},
			ReleaseName: relName,
			Downloads:   dlCount,
			FPS:         fps,
			HashMatched: hashMatched,
		})
	}
	return out, nil
}

func toISO6392B(raw string) string {
	switch NormalizeLang(raw) {
	case "id":
		return "ind"
	case "en":
		return "eng"
	case "ms":
		return "may"
	case "ja":
		return "jpn"
	case "ko":
		return "kor"
	case "zh":
		return "chi"
	case "es":
		return "spa"
	case "fr":
		return "fre"
	case "de":
		return "ger"
	case "ar":
		return "ara"
	case "vi":
		return "vie"
	case "th":
		return "tha"
	default:
		return ""
	}
}

// OpenSubtitlesV3Source queries Stremio's public OpenSubtitles v3 endpoint.
type OpenSubtitlesV3Source struct {
	NameOverride string
	BaseURL      string
	Client       *http.Client
}

func (s *OpenSubtitlesV3Source) Name() string {
	if s.NameOverride != "" {
		return s.NameOverride
	}
	return "OpenSubtitles"
}

func (s *OpenSubtitlesV3Source) Search(ctx context.Context, q Query) ([]domain.SubtitleTrack, error) {
	videoID := q.StremioVideoID()
	if videoID == "" {
		return nil, nil
	}
	stType := "movie"
	if q.MediaType != domain.MediaMovie {
		stType = "series"
	}
	base := strings.TrimRight(s.BaseURL, "/")
	endpoint := fmt.Sprintf("%s/subtitles/%s/%s.json", base, url.PathEscape(stType), url.PathEscape(videoID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Subtitles []struct {
			ID               string `json:"id"`
			URL              string `json:"url"`
			Lang             string `json:"lang"`
			SubtitleFileName string `json:"subtitleFileName,omitempty"`
			SubEncoding      string `json:"SubEncoding,omitempty"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := make([]domain.SubtitleTrack, 0, len(payload.Subtitles))
	for i, item := range payload.Subtitles {
		u := strings.TrimSpace(item.URL)
		if u == "" {
			continue
		}
		lang := NormalizeLang(item.Lang)
		lbl := strings.TrimSpace(item.SubtitleFileName)
		if lbl == "" {
			idTrim := strings.TrimSpace(item.ID)
			if idTrim != "" && !isAllDigits(idTrim) && !strings.EqualFold(idTrim, lang) && !strings.HasPrefix(idTrim, "http") {
				lbl = idTrim
			}
		}
		if lbl == "" {
			lbl = fmt.Sprintf("%s #%d", CanonicalLangDisplay(lang), i+1)
		}
		out = append(out, domain.SubtitleTrack{
			URL:         u,
			Lang:        lang,
			Label:       lbl,
			Source:      s.Name(),
			ReleaseName: strings.TrimSpace(item.SubtitleFileName),
		})
	}
	return out, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (m *Manager) resolveIMDbID(ctx context.Context, q Query) string {
	base := strings.TrimRight(strings.TrimSpace(m.imdbResolverBaseURL), "/")
	rawTitle := strings.TrimSpace(q.Title)
	if base == "" || rawTitle == "" {
		return ""
	}
	primaryType := "series"
	fallbackType := "movie"
	if q.MediaType == domain.MediaMovie {
		primaryType = "movie"
		fallbackType = ""
	}
	cacheKey := fmt.Sprintf("%s|%s|%d", primaryType, strings.ToLower(rawTitle), q.Year)
	m.imdbCacheMu.RLock()
	if cached, ok := m.imdbCache[cacheKey]; ok {
		m.imdbCacheMu.RUnlock()
		return cached
	}
	m.imdbCacheMu.RUnlock()

	searchTypes := []string{primaryType}
	if fallbackType != "" {
		searchTypes = append(searchTypes, fallbackType)
	}
	queries := []string{rawTitle}
	if cleaned := stripSeasonSuffix(rawTitle); cleaned != "" && !strings.EqualFold(cleaned, rawTitle) {
		queries = append(queries, cleaned)
	}

	var resolved string
	var hadNetErr bool
	for _, qt := range queries {
		for _, stType := range searchTypes {
			id, netErr := m.queryCinemetaIMDb(ctx, base, stType, qt, q.Year)
			if netErr {
				hadNetErr = true
			}
			if id != "" {
				resolved = id
				break
			}
		}
		if resolved != "" {
			break
		}
	}
	if resolved != "" || !hadNetErr {
		m.imdbCacheMu.Lock()
		if m.imdbCache == nil {
			m.imdbCache = make(map[string]string)
		}
		m.imdbCache[cacheKey] = resolved
		m.imdbCacheMu.Unlock()
	}
	return resolved
}

func stripSeasonSuffix(title string) string {
	low := strings.ToLower(title)
	for _, marker := range []string{" season ", " 2nd season", " 3rd season", " 4th season", " part "} {
		if idx := strings.Index(low, marker); idx > 2 {
			return strings.TrimSpace(title[:idx])
		}
	}
	return title
}

func (m *Manager) queryCinemetaIMDb(ctx context.Context, base, stType, title string, year int) (string, bool) {
	timeout := min(4*time.Second, m.requestTimeout)
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/catalog/%s/top/search=%s.json", base, url.PathEscape(stType), url.PathEscape(title))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", true
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", true
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", true
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return "", true
	}
	var payload struct {
		Metas []struct {
			ID          string `json:"id"`
			IMDbID      string `json:"imdb_id"`
			Name        string `json:"name"`
			ReleaseInfo string `json:"releaseInfo"`
		} `json:"metas"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", false
	}
	wantNorm := strings.ToLower(strings.TrimSpace(title))
	firstTT := ""
	for _, meta := range payload.Metas {
		id := strings.TrimSpace(meta.IMDbID)
		if !strings.HasPrefix(id, "tt") {
			id = strings.TrimSpace(meta.ID)
		}
		if !strings.HasPrefix(id, "tt") {
			continue
		}
		if firstTT == "" {
			firstTT = id
		}
		nameNorm := strings.ToLower(strings.TrimSpace(meta.Name))
		if nameNorm == wantNorm {
			if year <= 0 || strings.Contains(meta.ReleaseInfo, strconv.Itoa(year)) {
				return id, false
			}
			return id, false
		}
	}
	return firstTT, false
}

// WyzieSource queries sub.wyzie.ru JSON subtitle aggregator (supports IMDb ID and title fallback).
type WyzieSource struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

func (s *WyzieSource) Name() string { return "Wyzie" }

func (s *WyzieSource) Search(ctx context.Context, q Query) ([]domain.SubtitleTrack, error) {
	params := url.Values{}
	if key := strings.TrimSpace(s.APIKey); key != "" {
		params.Set("key", key)
	} else if envKey := strings.TrimSpace(os.Getenv("WYZIE_API_KEY")); envKey != "" {
		params.Set("key", envKey)
	}
	if imdb := strings.TrimSpace(q.IMDbID); imdb != "" {
		params.Set("id", imdb)
	} else if title := strings.TrimSpace(q.Title); title != "" {
		params.Set("query", title)
		if q.Year > 0 {
			params.Set("year", strconv.Itoa(q.Year))
		}
	} else {
		return nil, nil
	}
	if q.MediaType != domain.MediaMovie && q.SeasonNum > 0 && q.EpisodeNum > 0 {
		params.Set("season", strconv.Itoa(q.SeasonNum))
		params.Set("episode", strconv.Itoa(q.EpisodeNum))
	}

	endpoint := strings.TrimRight(s.BaseURL, "/") + "/search?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID                string `json:"id"`
		URL               string `json:"url"`
		Display           string `json:"display"`
		Language          string `json:"language"`
		Media             string `json:"media"`
		Format            string `json:"format"`
		Source            string `json:"source"`
		IsHearingImpaired bool   `json:"isHearingImpaired"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]domain.SubtitleTrack, 0, len(items))
	for _, item := range items {
		u := strings.TrimSpace(item.URL)
		if u == "" {
			continue
		}
		lang := NormalizeLang(item.Language)
		lbl := strings.TrimSpace(item.Media)
		if lbl == "" {
			lbl = strings.TrimSpace(item.Display)
		}
		if lbl == "" {
			lbl = CanonicalLangDisplay(lang)
		}
		if item.IsHearingImpaired {
			lbl += " [HI]"
		}
		src := s.Name()
		if subSrc := strings.TrimSpace(item.Source); subSrc != "" {
			src = "Wyzie/" + subSrc
		}
		out = append(out, domain.SubtitleTrack{
			URL:    u,
			Lang:   lang,
			Label:  lbl,
			Source: src,
		})
	}
	return out, nil
}

var langAliases = map[string]string{
	"id": "id", "ind": "id", "in": "id", "in_id": "id", "id_id": "id", "indonesian": "id", "indonesia": "id", "bahasa indonesia": "id",
	"en": "en", "eng": "en", "english": "en",
	"ms": "ms", "msa": "ms", "may": "ms", "malay": "ms", "melayu": "ms",
	"ja": "ja", "jpn": "ja", "japanese": "ja",
	"ko": "ko", "kor": "ko", "korean": "ko",
	"zh": "zh", "zho": "zh", "chi": "zh", "chinese": "zh",
	"es": "es", "spa": "es", "spanish": "es",
	"fr": "fr", "fre": "fr", "fra": "fr", "french": "fr",
	"de": "de", "deu": "de", "ger": "de", "german": "de",
	"ar": "ar", "ara": "ar", "arabic": "ar",
	"vi": "vi", "vie": "vi", "vietnamese": "vi",
	"th": "th", "tha": "th", "thai": "th",
	"pt": "pt", "por": "pt", "pob": "pt", "portuguese": "pt",
	"ru": "ru", "rus": "ru", "russian": "ru",
	"it": "it", "ita": "it", "italian": "it",
	"pl": "pl", "pol": "pl", "polish": "pl",
	"hi": "hi", "hin": "hi", "hindi": "hi",
	"tr": "tr", "tur": "tr", "turkish": "tr",
}

// NormalizeLang maps 2-letter/3-letter/full language names to a compact lowercase ISO-639-1 code when known.
func NormalizeLang(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return "und"
	}
	if mapped, ok := langAliases[clean]; ok {
		return mapped
	}
	if base, _, ok := strings.Cut(clean, "-"); ok {
		clean = base
	}
	if base, _, ok := strings.Cut(clean, "_"); ok {
		clean = base
	}
	if mapped, ok := langAliases[clean]; ok {
		return mapped
	}
	return clean
}

// CanonicalLangDisplay returns a short readable language label.
func CanonicalLangDisplay(lang string) string {
	switch NormalizeLang(lang) {
	case "id":
		return "Indonesian"
	case "en":
		return "English"
	case "ms":
		return "Malay"
	case "ja":
		return "Japanese"
	case "ko":
		return "Korean"
	case "zh":
		return "Chinese"
	case "es":
		return "Spanish"
	case "fr":
		return "French"
	case "de":
		return "German"
	case "ar":
		return "Arabic"
	case "vi":
		return "Vietnamese"
	case "th":
		return "Thai"
	default:
		return strings.ToUpper(NormalizeLang(lang))
	}
}

// PrimaryLang returns the primary subtitle language code ("id", "en", etc.) from preferredLangs,
// defaulting to "id" if empty.
func PrimaryLang(preferredLangs []string) string {
	for _, raw := range preferredLangs {
		norm := NormalizeLang(raw)
		if norm == "id" || norm == "en" {
			return norm
		}
	}
	for _, raw := range preferredLangs {
		norm := NormalizeLang(raw)
		if norm != "" && norm != "und" {
			return norm
		}
	}
	return "id"
}

// CurateTracksForPreferred filters tracks to the user's primary subtitle language,
// with a mandatory fallback to English ("en") if the primary language has zero matches.
// Local tracks (Source == "Local") are always preserved.
func CurateTracksForPreferred(tracks []domain.SubtitleTrack, preferredLangs []string) []domain.SubtitleTrack {
	if len(tracks) == 0 {
		return nil
	}
	primary := PrimaryLang(preferredLangs)
	var locals, primaryMatches, enMatches []domain.SubtitleTrack
	for _, tr := range tracks {
		if strings.EqualFold(strings.TrimSpace(tr.Source), "Local") {
			locals = append(locals, tr)
			continue
		}
		norm := NormalizeLang(tr.Lang)
		if norm == primary {
			primaryMatches = append(primaryMatches, tr)
		} else if norm == "en" {
			enMatches = append(enMatches, tr)
		}
	}
	if len(primaryMatches) > 0 {
		out := make([]domain.SubtitleTrack, 0, len(locals)+len(primaryMatches))
		out = append(out, locals...)
		out = append(out, primaryMatches...)
		return out
	}
	if primary != "en" && len(enMatches) > 0 {
		out := make([]domain.SubtitleTrack, 0, len(locals)+len(enMatches))
		out = append(out, locals...)
		out = append(out, enMatches...)
		return out
	}
	return append([]domain.SubtitleTrack(nil), tracks...)
}

// SortTracks orders subtitle tracks by preferred language rank first, preserving multiple variants per language.
func SortTracks(tracks []domain.SubtitleTrack, preferred []string) {
	SortTracksForStream(tracks, preferred, StreamHint{})
}
