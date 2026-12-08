package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

const (
	mediaAggID            = "media-aggregator"
	defaultCinemetaAggURL = "https://v3-cinemeta.strem.io"
)

// MediaAggregator implements AggregateProvider for movies, TV series, and Asian dramas
// using Cinemeta as the unified metadata/episode catalog.
type MediaAggregator struct {
	cinemetaURL string
	client      *http.Client

	mu        sync.RWMutex
	altTitles map[string][]string
}

// NewMediaAggregator creates a MediaAggregator backed by Cinemeta.
func NewMediaAggregator(httpTimeout time.Duration) *MediaAggregator {
	return NewMediaAggregatorWithEndpoint(httpTimeout, defaultCinemetaAggURL)
}

// NewMediaAggregatorWithEndpoint creates a MediaAggregator with a custom Cinemeta base URL (for testing).
func NewMediaAggregatorWithEndpoint(httpTimeout time.Duration, cinemetaURL string) *MediaAggregator {
	if httpTimeout <= 0 {
		httpTimeout = 10 * time.Second
	}
	if strings.TrimSpace(cinemetaURL) == "" {
		cinemetaURL = defaultCinemetaAggURL
	}
	return &MediaAggregator{
		cinemetaURL: strings.TrimRight(cinemetaURL, "/"),
		client:      &http.Client{Timeout: httpTimeout},
		altTitles:   make(map[string][]string),
	}
}

func (m *MediaAggregator) Manifest() domain.PluginManifest {
	return domain.PluginManifest{
		APIVersion: domain.CurrentPluginAPIVersion,
		ID:         mediaAggID,
		Name:       "Movies, Series & Drama (All)",
		Version:    "1.0.0",
		Lang:       "all",
		Categories: []string{"movie", "series", "drama"},
		Capabilities: domain.PluginCapabilities{
			Home: true,
		},
	}
}

func (m *MediaAggregator) AggregatorSpec() AggregatorSpec {
	return AggregatorSpec{
		Category:   "movie",
		Categories: []string{"movie", "series", "drama"},
	}
}

func (m *MediaAggregator) AltTitles(mediaID string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.altTitles[strings.TrimSpace(mediaID)]...)
}

func (m *MediaAggregator) cacheAltTitles(mediaID string, titles ...string) {
	id := strings.TrimSpace(mediaID)
	if id == "" {
		return
	}
	seen := make(map[string]struct{}, len(titles))
	out := make([]string, 0, len(titles))
	for _, t := range titles {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	if len(out) == 0 {
		return
	}
	m.mu.Lock()
	m.altTitles[id] = out
	m.mu.Unlock()
}

func (m *MediaAggregator) GetHome(ctx context.Context, page string) (domain.PageResult[domain.MediaSummary], error) {
	skip := parseStremioSkip(page)
	moviePath := fmt.Sprintf("%s/catalog/movie/top.json", m.cinemetaURL)
	seriesPath := fmt.Sprintf("%s/catalog/series/top.json", m.cinemetaURL)
	if skip > 0 {
		moviePath = fmt.Sprintf("%s/catalog/movie/top/skip=%d.json", m.cinemetaURL, skip)
		seriesPath = fmt.Sprintf("%s/catalog/series/top/skip=%d.json", m.cinemetaURL, skip)
	}
	items, err := m.fetchDualCatalog(ctx, moviePath, seriesPath)
	if err != nil {
		return domain.PageResult[domain.MediaSummary]{}, err
	}
	next := ""
	if len(items) > 0 {
		next = fmt.Sprintf("skip:%d", skip+20)
	}
	return domain.PageResult[domain.MediaSummary]{Items: items, NextPage: next}, nil
}

func (m *MediaAggregator) Search(ctx context.Context, query string, page string) (domain.PageResult[domain.MediaSummary], error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return domain.PageResult[domain.MediaSummary]{}, nil
	}
	esc := url.PathEscape(q)
	moviePath := fmt.Sprintf("%s/catalog/movie/top/search=%s.json", m.cinemetaURL, esc)
	seriesPath := fmt.Sprintf("%s/catalog/series/top/search=%s.json", m.cinemetaURL, esc)
	items, err := m.fetchDualCatalog(ctx, moviePath, seriesPath)
	if err != nil {
		return domain.PageResult[domain.MediaSummary]{}, err
	}
	qLow := strings.ToLower(q)
	sort.SliceStable(items, func(i, j int) bool {
		ti := strings.ToLower(strings.TrimSpace(items[i].Title))
		tj := strings.ToLower(strings.TrimSpace(items[j].Title))
		ei, ej := ti == qLow, tj == qLow
		if ei != ej {
			return ei
		}
		pi, pj := strings.HasPrefix(ti, qLow), strings.HasPrefix(tj, qLow)
		if pi != pj {
			return pi
		}
		return false
	})
	return domain.PageResult[domain.MediaSummary]{Items: items}, nil
}

func (m *MediaAggregator) fetchDualCatalog(ctx context.Context, movieURL, seriesURL string) ([]domain.MediaSummary, error) {
	type catRes struct {
		items []domain.MediaSummary
		err   error
	}
	ch := make([]catRes, 2)
	var wg sync.WaitGroup
	fetchOne := func(idx int, endpoint, fallbackType string) {
		defer wg.Done()
		var payload struct {
			Metas []stremioMetaPreview `json:"metas"`
		}
		if err := m.getJSON(ctx, endpoint, &payload); err != nil {
			ch[idx].err = err
			return
		}
		out := make([]domain.MediaSummary, 0, len(payload.Metas))
		for _, meta := range payload.Metas {
			out = append(out, meta.toMediaSummary(mediaAggID, fallbackType))
		}
		ch[idx].items = out
	}
	wg.Add(2)
	go fetchOne(0, movieURL, "movie")
	go fetchOne(1, seriesURL, "series")
	wg.Wait()

	if len(ch[0].items) == 0 && len(ch[1].items) == 0 {
		if ch[0].err != nil {
			return nil, ch[0].err
		}
		if ch[1].err != nil {
			return nil, ch[1].err
		}
	}

	seen := make(map[string]struct{}, len(ch[0].items)+len(ch[1].items))
	merged := make([]domain.MediaSummary, 0, len(ch[0].items)+len(ch[1].items))
	maxLen := max(len(ch[0].items), len(ch[1].items))
	for i := 0; i < maxLen; i++ {
		for k := 0; k < 2; k++ {
			if i >= len(ch[k].items) {
				continue
			}
			it := ch[k].items[i]
			if _, dup := seen[it.ID]; dup {
				continue
			}
			seen[it.ID] = struct{}{}
			merged = append(merged, it)
		}
	}
	return merged, nil
}

func (m *MediaAggregator) GetDetails(ctx context.Context, mediaID string) (domain.MediaDetails, error) {
	mType, rawID := splitStremioID(mediaID, []string{"movie", "series"})
	meta, err := m.fetchMeta(ctx, mType, rawID)
	if err != nil {
		return domain.MediaDetails{}, err
	}
	det := meta.toMediaDetails(mediaAggID, mType, rawID)
	m.cacheAltTitles(det.ID, det.Title)
	return det, nil
}

func (m *MediaAggregator) GetEpisodes(ctx context.Context, mediaID string, page string) (domain.PageResult[domain.Episode], error) {
	mType, rawID := splitStremioID(mediaID, []string{"movie", "series"})
	meta, err := m.fetchMeta(ctx, mType, rawID)
	if err != nil {
		return domain.PageResult[domain.Episode]{}, err
	}
	if len(meta.Videos) == 0 || (strings.EqualFold(mType, "movie") && len(meta.Videos) == 1) {
		epKey := rawID
		if len(meta.Videos) == 1 && meta.Videos[0].ID != "" {
			epKey = meta.Videos[0].ID
		}
		return domain.PageResult[domain.Episode]{
			Items: []domain.Episode{{EpisodeKey: epKey, Title: "Full Movie", SeasonNum: 0, EpisodeNum: 0}},
		}, nil
	}
	eps := make([]domain.Episode, 0, len(meta.Videos))
	for i, v := range meta.Videos {
		title := strings.TrimSpace(v.Title)
		if title == "" {
			title = strings.TrimSpace(v.Name)
		}
		if title == "" {
			title = fmt.Sprintf("Episode %d", i+1)
		}
		seasonNum := int(v.Season)
		epNum := int(v.Episode)
		if epNum == 0 {
			epNum = int(v.Number)
		}
		if seasonNum == 0 && !strings.Contains(strings.ToLower(title), "special") {
			title = "[Special] " + title
		}
		epKey := strings.TrimSpace(v.ID)
		if epKey == "" {
			epKey = fmt.Sprintf("%s:%d:%d", rawID, max(0, seasonNum), max(1, epNum))
		}
		eps = append(eps, domain.Episode{
			EpisodeKey: epKey,
			Title:      title,
			SeasonNum:  seasonNum,
			EpisodeNum: epNum,
			Overview:   v.Overview,
		})
	}
	sort.SliceStable(eps, func(i, j int) bool {
		si, sj := eps[i].SeasonNum, eps[j].SeasonNum
		if (si > 0) != (sj > 0) {
			return si > 0
		}
		if si != sj {
			return si < sj
		}
		if eps[i].EpisodeNum != eps[j].EpisodeNum {
			return eps[i].EpisodeNum < eps[j].EpisodeNum
		}
		return i < j
	})
	return domain.PageResult[domain.Episode]{Items: eps}, nil
}

func (m *MediaAggregator) GetStreams(ctx context.Context, mediaID string, episodeKey string) ([]domain.StreamSource, error) {
	return nil, &domain.PluginError{
		Code:    domain.ErrNotFound,
		Message: "Movies, Series & Drama Aggregator resolves streams across active plugins via ResolveStreamsProgressive",
	}
}

func (m *MediaAggregator) fetchMeta(ctx context.Context, mType, rawID string) (stremioMetaDetail, error) {
	tryTypes := []string{"movie", "series"}
	if strings.EqualFold(mType, "series") {
		tryTypes = []string{"series", "movie"}
	}
	var lastErr error
	for _, t := range tryTypes {
		endpoint := fmt.Sprintf("%s/meta/%s/%s.json", m.cinemetaURL, url.PathEscape(t), url.PathEscape(rawID))
		var payload struct {
			Meta stremioMetaDetail `json:"meta"`
		}
		if err := m.getJSON(ctx, endpoint, &payload); err != nil {
			lastErr = err
			continue
		}
		if payload.Meta.ID != "" || payload.Meta.Name != "" {
			return payload.Meta, nil
		}
	}
	if lastErr != nil {
		return stremioMetaDetail{}, lastErr
	}
	return stremioMetaDetail{}, &domain.PluginError{Code: domain.ErrNotFound, Message: fmt.Sprintf("meta not found for %s", rawID)}
}

func (m *MediaAggregator) getJSON(ctx context.Context, endpoint string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return &domain.PluginError{Code: domain.ErrNotFound, Message: fmt.Sprintf("HTTP 404 from %s", endpoint)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: fmt.Sprintf("HTTP %d from %s", resp.StatusCode, endpoint)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxStremioResponseBytes))
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return &domain.PluginError{Code: domain.ErrParseFailed, Message: fmt.Sprintf("invalid json: %v", err), Cause: err}
	}
	return nil
}

func usesDirectTMDBID(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "vidlink", "cinejoy", "meowtv":
		return true
	default:
		return false
	}
}

func usesDirectMediaMeta(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "yts", "eztv", "knaben", "apibay", "torrentscsv":
		return true
	default:
		return false
	}
}

func formatDirectMediaMetaTarget(providerID string, det domain.MediaDetails, ep domain.Episode) (mediaID, epKey string, ok, skip bool) {
	id := strings.ToLower(strings.TrimSpace(providerID))
	if id == "yts" && det.MediaType != domain.MediaMovie {
		return "", "", false, true
	}
	if id == "eztv" && det.MediaType == domain.MediaMovie {
		return "", "", false, true
	}
	title := strings.TrimSpace(det.Title)
	imdb := strings.TrimSpace(det.IMDbID)
	if title == "" && imdb == "" {
		return "", "", false, false
	}
	mType := "series"
	epKey = fmt.Sprintf("%d:%d", max(1, ep.SeasonNum), max(1, ep.EpisodeNum))
	if det.MediaType == domain.MediaMovie {
		mType = "movie"
		epKey = "main"
	}
	mediaID = fmt.Sprintf("agg|%s|%s|%d|%s", mType, imdb, det.Year, title)
	return mediaID, epKey, true, false
}

func formatTMDBAggTarget(det domain.MediaDetails, ep domain.Episode) (string, string, bool) {
	if det.TMDBID <= 0 {
		return "", "", false
	}
	if det.MediaType == domain.MediaMovie {
		return fmt.Sprintf("movie:%d", det.TMDBID), "main", true
	}
	se := max(1, ep.SeasonNum)
	epNum := max(1, ep.EpisodeNum)
	return fmt.Sprintf("tv:%d", det.TMDBID), fmt.Sprintf("%d:%d", se, epNum), true
}

func isAsianDramaLang(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ko", "zh", "ja", "th", "id", "":
		return true
	default:
		return false
	}
}

func isDramaOnlyCategories(cats []string) bool {
	hasDrama := false
	for _, c := range cats {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "drama":
			hasDrama = true
		case "movie", "series":
			return false
		}
	}
	return hasDrama
}

func (s AggregatorSpec) matchesCategories(cats []string) bool {
	if len(s.Categories) > 0 {
		for _, want := range s.Categories {
			if providerMatchesCategory(cats, want) {
				return true
			}
		}
		return false
	}
	return providerMatchesCategory(cats, s.Category)
}

func stremioTargetVideoIDs(det domain.MediaDetails, ep domain.Episode) (string, []string) {
	mType := "movie"
	if det.MediaType != domain.MediaMovie {
		mType = "series"
	}
	var ids []string
	seen := make(map[string]struct{}, 4)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if ek := strings.TrimSpace(ep.EpisodeKey); ek != "" && ek != "main" {
		_, rawEp := splitStremioID(ek, nil)
		if strings.HasPrefix(rawEp, "tt") {
			add(rawEp)
		}
	}
	if imdb := strings.TrimSpace(det.IMDbID); imdb != "" {
		if mType == "series" {
			if ep.SeasonNum == 0 && ep.EpisodeNum > 0 {
				add(fmt.Sprintf("%s:0:%d", imdb, ep.EpisodeNum))
			} else {
				add(fmt.Sprintf("%s:%d:%d", imdb, max(1, ep.SeasonNum), max(1, ep.EpisodeNum)))
			}
		} else {
			add(imdb)
		}
	}
	_, rawMedia := splitStremioID(det.ID, nil)
	if strings.HasPrefix(rawMedia, "tt") && mType == "movie" {
		add(rawMedia)
	}
	return mType, ids
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var _ = strconv.Itoa
var _ = minInt
