package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

const maxStremioResponseBytes = 8 << 20 // 8 MiB

var (
	reStremioYear    = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reStremioQualP   = regexp.MustCompile(`(?i)\b(\d{3,4})p\b`)
	reStremioQual4K  = regexp.MustCompile(`(?i)\b(4k|2160p|uhd)\b`)
	reIMDbIdentifier = regexp.MustCompile(`^tt\d{5,}$`)
	reStremioDualAud = regexp.MustCompile(`(?i)\b(dual[\s._-]?audio|multi[\s._-]?audio|multi[\s._-]?dub)\b`)
	reStremioMultiKw = regexp.MustCompile(`(?i)(?:^|[\s.\-_\[(|])(dual|multi)(?:$|[\s.\-_\]|)])`)
	reStremioDubID   = regexp.MustCompile(`(?i)\b(id[\s._-]?dub|indo[\s._-]?dub|dub[\s._-]?id|dub[\s._-]?indo|sulih[\s._-]?suara)\b`)
	reStremioDubEN   = regexp.MustCompile(`(?i)\b(eng(?:lish)?[\s._-]?dub|dub[\s._-]?eng(?:lish)?|en[\s._-]?dub)\b`)
	reStremioDubJP   = regexp.MustCompile(`(?i)\b(jpn?[\s._-]?dub|japanese[\s._-]?dub|dub[\s._-]?jpn?)\b`)
	reStremioDubPT   = regexp.MustCompile(`(?i)\b(dublado|pt[\s._-]?br|ptbr|nacional|bludv|comando|micoleaodublado|portuguese)\b`)
	reStremioDubES   = regexp.MustCompile(`(?i)\b(audio[\s._-]?latino|latino|castellano|espanol|español|cinecalidad|mejortorrent|wolfmax4k)\b`)
	reStremioDubRU   = regexp.MustCompile(`(?i)\b(rus|mvo|avo|lostfilm|rutracker|rutor)\b`)
	reStremioDubFR   = regexp.MustCompile(`(?i)\b(truefrench|vff|vfq|torrent9)\b`)
	reStremioDubIT   = regexp.MustCompile(`(?i)\b(ita|italian|ilcorsaronero)\b`)
	reStremioDubDE   = regexp.MustCompile(`(?i)\b(german|deutsch)\b`)
	reStremioDubHI   = regexp.MustCompile(`(?i)\b(hindi)\b`)
	reStremioDubPL   = regexp.MustCompile(`(?i)\b(lektor|besttorrents)\b`)
	reStremioDubTR   = regexp.MustCompile(`(?i)\b(turkce|türkçe)\b`)
	reStremioOrigEN  = regexp.MustCompile(`(?i)\b(original|orig|eng|english)\b`)
	reStremioDubGen  = regexp.MustCompile(`(?i)(?:\b(dubbed|dublado|dub)\b|[\[(]\s*dub\s*[\])])`)
	reStremioSubTag  = regexp.MustCompile(`(?i)(?:\b(subbed|softsub|hardsub)\b|[\[(]\s*sub\s*[\])])`)
	reStremioSeedsIc = regexp.MustCompile(`(?:👤|👥|🌱)\s*(\d+)`)
	reStremioSeedsTx = regexp.MustCompile(`(?i)\bseed(?:er)?s?[:\s]+(\d+)`)
)

// StremioResource describes a capability declared in a Stremio addon manifest.
type StremioResource struct {
	Name       string   `json:"name"`
	Types      []string `json:"types,omitempty"`
	IDPrefixes []string `json:"idPrefixes,omitempty"`
}

func (r *StremioResource) UnmarshalJSON(data []byte) error {
	var asStr string
	if err := json.Unmarshal(data, &asStr); err == nil {
		r.Name = asStr
		return nil
	}
	type rawResource StremioResource
	var obj rawResource
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*r = StremioResource(obj)
	return nil
}

// StremioCatalogExtra describes a filter/search/pagination extra parameter on a catalog.
type StremioCatalogExtra struct {
	Name       string `json:"name"`
	IsRequired bool   `json:"isRequired,omitempty"`
}

func (e *StremioCatalogExtra) UnmarshalJSON(data []byte) error {
	var asStr string
	if err := json.Unmarshal(data, &asStr); err == nil {
		e.Name = asStr
		return nil
	}
	type rawExtra StremioCatalogExtra
	var obj rawExtra
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*e = StremioCatalogExtra(obj)
	return nil
}

// StremioCatalog describes a catalog endpoint declared by a Stremio addon.
type StremioCatalog struct {
	Type           string                `json:"type"`
	ID             string                `json:"id"`
	Name           string                `json:"name,omitempty"`
	Extra          []StremioCatalogExtra `json:"extra,omitempty"`
	ExtraSupported []string              `json:"extraSupported,omitempty"`
	ExtraRequired  []string              `json:"extraRequired,omitempty"`
}

func (c StremioCatalog) normalizedExtras() []StremioCatalogExtra {
	if len(c.Extra) > 0 {
		return c.Extra
	}
	req := make(map[string]bool, len(c.ExtraRequired))
	for _, r := range c.ExtraRequired {
		req[strings.ToLower(strings.TrimSpace(r))] = true
	}
	out := make([]StremioCatalogExtra, 0, len(c.ExtraSupported)+len(c.ExtraRequired))
	seen := make(map[string]bool)
	for _, name := range c.ExtraSupported {
		k := strings.ToLower(strings.TrimSpace(name))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, StremioCatalogExtra{Name: name, IsRequired: req[k]})
	}
	for _, name := range c.ExtraRequired {
		k := strings.ToLower(strings.TrimSpace(name))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, StremioCatalogExtra{Name: name, IsRequired: true})
	}
	return out
}

type flexInt int

func (f *flexInt) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = 0
		return nil
	}
	var n int
	if err := json.Unmarshal(data, &n); err == nil {
		*f = flexInt(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(data, &fl); err == nil {
		*f = flexInt(int(fl))
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		if y := parseStremioYear(s); y > 0 {
			*f = flexInt(y)
			return nil
		}
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			*f = flexInt(v)
			return nil
		}
		*f = 0
		return nil
	}
	return fmt.Errorf("invalid integer value %s", trimmed)
}

// StremioManifest models the remote Stremio addon manifest.json payload.
type StremioManifest struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description,omitempty"`
	Resources   []StremioResource `json:"resources"`
	Types       []string          `json:"types"`
	Catalogs    []StremioCatalog  `json:"catalogs,omitempty"`
	IDPrefixes  []string          `json:"idPrefixes,omitempty"`
}

// HasResource reports whether the addon advertises the named Stremio resource.
func (m StremioManifest) HasResource(name string) bool {
	for _, r := range m.Resources {
		if strings.EqualFold(r.Name, name) {
			return true
		}
	}
	return false
}

// LooksLikeStremioManifest distinguishes a Stremio addon manifest.json from a mov-tui repo.json.
func LooksLikeStremioManifest(raw []byte) (StremioManifest, bool) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	var probe struct {
		ManifestVersion int               `json:"manifestVersion"`
		Plugins         []json.RawMessage `json:"plugins"`
		ID              string            `json:"id"`
		Name            string            `json:"name"`
		Version         string            `json:"version"`
		Description     string            `json:"description"`
		Resources       []StremioResource `json:"resources"`
		Types           []string          `json:"types"`
		Catalogs        []StremioCatalog  `json:"catalogs"`
		IDPrefixes      []string          `json:"idPrefixes"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return StremioManifest{}, false
	}
	if probe.ManifestVersion > 0 || probe.Plugins != nil {
		return StremioManifest{}, false
	}
	if strings.TrimSpace(probe.ID) == "" || strings.TrimSpace(probe.Name) == "" {
		return StremioManifest{}, false
	}
	if len(probe.Resources) == 0 && len(probe.Catalogs) == 0 && len(probe.Types) == 0 {
		return StremioManifest{}, false
	}
	return StremioManifest{
		ID:          probe.ID,
		Name:        probe.Name,
		Version:     probe.Version,
		Description: probe.Description,
		Resources:   probe.Resources,
		Types:       probe.Types,
		Catalogs:    probe.Catalogs,
		IDPrefixes:  probe.IDPrefixes,
	}, true
}

// NormalizeStremioManifestURL converts stremio:// URLs to https://, trims quotes/spaces,
// and ensures an HTTP/HTTPS scheme when omitted.
func NormalizeStremioManifestURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.Trim(u, "\"'`")
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(u), "stremio://") {
		u = "https://" + u[len("stremio://"):]
	} else if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	return u
}

// CandidateStremioManifestURLs returns the normalized URL followed by an automatic
// /manifest.json fallback when the user pastes an addon root or /configure URL.
func CandidateStremioManifestURLs(raw string) []string {
	norm := NormalizeStremioManifestURL(raw)
	if norm == "" {
		return nil
	}
	out := []string{norm}
	parsed, err := url.Parse(norm)
	if err != nil {
		return out
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	lowerPath := strings.ToLower(cleanPath)
	if strings.HasSuffix(lowerPath, "/configure") {
		cp := *parsed
		cp.Path = strings.TrimSuffix(cleanPath[:len(cleanPath)-len("/configure")], "/") + "/manifest.json"
		out = append(out, cp.String())
		return out
	}
	if !strings.HasSuffix(lowerPath, ".json") {
		cp := *parsed
		cp.Path = cleanPath + "/manifest.json"
		out = append(out, cp.String())
	}
	return out
}

// StremioBaseURL strips trailing /manifest.json (and query) from a manifest URL.
func StremioBaseURL(manifestURL string) string {
	norm := NormalizeStremioManifestURL(manifestURL)
	parsed, err := url.Parse(norm)
	if err != nil {
		return strings.TrimSuffix(strings.TrimRight(norm, "/"), "/manifest.json")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.Path = strings.TrimSuffix(parsed.Path, "/manifest.json")
	return strings.TrimRight(parsed.String(), "/")
}

// StremioSubtitleFetcher exposes Stremio subtitle queries for the multi-subtitle aggregator.
type StremioSubtitleFetcher interface {
	Manifest() domain.PluginManifest
	FetchSubtitles(ctx context.Context, mediaType, videoID string) ([]domain.SubtitleTrack, error)
}

// StremioProvider adapts an HTTP JSON Stremio Addon into mov-tui's domain.Provider contract.
type StremioProvider struct {
	manifest     domain.PluginManifest
	rawManifest  StremioManifest
	manifestURL  string
	baseURL      string
	client       *http.Client
}

// NewStremioProvider builds a domain.Provider backed by an existing Stremio addon manifest.
func NewStremioProvider(mf StremioManifest, manifestURL string, httpTimeout time.Duration, allowPrivate bool) (*StremioProvider, error) {
	if strings.TrimSpace(mf.ID) == "" || strings.TrimSpace(mf.Name) == "" {
		return nil, errors.New("stremio manifest missing id or name")
	}
	if httpTimeout <= 0 {
		httpTimeout = 12 * time.Second
	}
	version := strings.TrimSpace(mf.Version)
	if version == "" {
		version = "1.0.0"
	}
	base := StremioBaseURL(manifestURL)
	if base == "" {
		return nil, errors.New("stremio manifest URL is empty")
	}

	p := &StremioProvider{
		rawManifest: mf,
		manifestURL: NormalizeStremioManifestURL(manifestURL),
		baseURL:     base,
		client:      NewGuardedHTTPClient(httpTimeout, allowPrivate),
	}
	hasHome := p.firstBrowsableCatalog() != nil
	p.manifest = domain.PluginManifest{
		APIVersion:   domain.CurrentPluginAPIVersion,
		ID:           mf.ID,
		Name:         mf.Name,
		Version:      version,
		Lang:         "multi",
		Categories:   append([]string(nil), mf.Types...),
		Capabilities: domain.PluginCapabilities{Home: hasHome, Subtitles: mf.HasResource("subtitles")},
		AllowPrivate: allowPrivate,
	}
	return p, nil
}

func (s *StremioProvider) Manifest() domain.PluginManifest { return s.manifest }

func (s *StremioProvider) firstBrowsableCatalog() *StremioCatalog {
	for i := range s.rawManifest.Catalogs {
		cat := &s.rawManifest.Catalogs[i]
		requiresSearch := false
		for _, ex := range cat.normalizedExtras() {
			if ex.IsRequired && strings.EqualFold(ex.Name, "search") {
				requiresSearch = true
				break
			}
		}
		if !requiresSearch {
			return cat
		}
	}
	return nil
}

func (s *StremioProvider) searchCatalogs() []StremioCatalog {
	var withSearch []StremioCatalog
	for _, cat := range s.rawManifest.Catalogs {
		for _, ex := range cat.normalizedExtras() {
			if strings.EqualFold(ex.Name, "search") {
				withSearch = append(withSearch, cat)
				break
			}
		}
	}
	if len(withSearch) > 0 {
		return withSearch
	}
	return nil
}

func (s *StremioProvider) GetHome(ctx context.Context, page string) (domain.PageResult[domain.MediaSummary], error) {
	cat := s.firstBrowsableCatalog()
	if cat == nil {
		return domain.PageResult[domain.MediaSummary]{}, nil
	}
	skip := parseStremioSkip(page)
	endpoint := fmt.Sprintf("%s/catalog/%s/%s.json", s.baseURL, url.PathEscape(cat.Type), url.PathEscape(cat.ID))
	if skip > 0 {
		endpoint = fmt.Sprintf("%s/catalog/%s/%s/skip=%d.json", s.baseURL, url.PathEscape(cat.Type), url.PathEscape(cat.ID), skip)
	}
	var payload struct {
		Metas []stremioMetaPreview `json:"metas"`
	}
	if err := s.getJSON(ctx, endpoint, &payload); err != nil {
		return domain.PageResult[domain.MediaSummary]{}, err
	}
	items := make([]domain.MediaSummary, 0, len(payload.Metas))
	for _, m := range payload.Metas {
		items = append(items, m.toMediaSummary(s.manifest.ID, cat.Type))
	}
	next := ""
	if len(items) > 0 && stremioCatalogSupportsExtra(*cat, "skip") {
		next = fmt.Sprintf("skip:%d", skip+len(items))
	}
	return domain.PageResult[domain.MediaSummary]{Items: items, NextPage: next}, nil
}

func (s *StremioProvider) Search(ctx context.Context, query string, page string) (domain.PageResult[domain.MediaSummary], error) {
	if strings.TrimSpace(query) == "" {
		return domain.PageResult[domain.MediaSummary]{}, nil
	}
	cats := s.searchCatalogs()
	if len(cats) == 0 {
		return domain.PageResult[domain.MediaSummary]{}, nil
	}
	seen := make(map[string]struct{})
	var items []domain.MediaSummary
	var firstErr error
	escapedQ := url.PathEscape(query)
	for _, cat := range cats {
		endpoint := fmt.Sprintf("%s/catalog/%s/%s/search=%s.json", s.baseURL, url.PathEscape(cat.Type), url.PathEscape(cat.ID), escapedQ)
		var payload struct {
			Metas []stremioMetaPreview `json:"metas"`
		}
		if err := s.getJSON(ctx, endpoint, &payload); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, m := range payload.Metas {
			sum := m.toMediaSummary(s.manifest.ID, cat.Type)
			if _, ok := seen[sum.ID]; ok {
				continue
			}
			seen[sum.ID] = struct{}{}
			items = append(items, sum)
		}
	}
	if len(items) == 0 && firstErr != nil {
		return domain.PageResult[domain.MediaSummary]{}, firstErr
	}
	return domain.PageResult[domain.MediaSummary]{Items: items}, nil
}

func (s *StremioProvider) GetDetails(ctx context.Context, mediaID string) (domain.MediaDetails, error) {
	mType, rawID := splitStremioID(mediaID, s.rawManifest.Types)
	if !s.rawManifest.HasResource("meta") {
		return domain.MediaDetails{
			ProviderID: s.manifest.ID,
			ID:         encodeStremioID(mType, rawID),
			IMDbID:     extractIMDbFromID(rawID),
			Title:      rawID,
			MediaType:  mapStremioMediaType(mType),
		}, nil
	}
	meta, err := s.fetchMeta(ctx, mType, rawID)
	if err != nil {
		return domain.MediaDetails{}, err
	}
	det := meta.toMediaDetails(s.manifest.ID, mType, rawID)
	return det, nil
}

func (s *StremioProvider) GetEpisodes(ctx context.Context, mediaID string, page string) (domain.PageResult[domain.Episode], error) {
	mType, rawID := splitStremioID(mediaID, s.rawManifest.Types)
	if !s.rawManifest.HasResource("meta") {
		title := "Main Stream"
		if strings.EqualFold(mType, "movie") {
			title = "Full Movie"
		}
		return domain.PageResult[domain.Episode]{
			Items: []domain.Episode{{EpisodeKey: rawID, Title: title, SeasonNum: 0, EpisodeNum: 0}},
		}, nil
	}
	meta, err := s.fetchMeta(ctx, mType, rawID)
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
			return si > 0 // regular seasons (1, 2, ...) before specials (0)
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

// SupportsStream reports whether this Stremio addon declares the "stream" resource.
func (s *StremioProvider) SupportsStream() bool {
	return s.rawManifest.HasResource("stream")
}

// SupportsStreamTarget checks whether this Stremio addon declares support for mediaType and videoID.
func (s *StremioProvider) SupportsStreamTarget(mediaType, videoID string) bool {
	if !s.SupportsStream() {
		return false
	}
	var allowedTypes []string
	var idPrefixes []string
	for _, r := range s.rawManifest.Resources {
		if strings.EqualFold(r.Name, "stream") {
			allowedTypes = r.Types
			idPrefixes = r.IDPrefixes
			break
		}
	}
	if len(allowedTypes) == 0 {
		allowedTypes = s.rawManifest.Types
	}
	if len(idPrefixes) == 0 {
		idPrefixes = s.rawManifest.IDPrefixes
	}
	if len(allowedTypes) > 0 && strings.TrimSpace(mediaType) != "" {
		typeMatch := false
		for _, t := range allowedTypes {
			if strings.EqualFold(strings.TrimSpace(t), strings.TrimSpace(mediaType)) {
				typeMatch = true
				break
			}
		}
		if !typeMatch {
			return false
		}
	}
	if len(idPrefixes) > 0 && strings.TrimSpace(videoID) != "" {
		prefixMatch := false
		for _, pref := range idPrefixes {
			if pref != "" && strings.HasPrefix(videoID, pref) {
				prefixMatch = true
				break
			}
		}
		if !prefixMatch {
			return false
		}
	}
	return true
}

func (s *StremioProvider) GetStreams(ctx context.Context, mediaID, episodeKey string) ([]domain.StreamSource, error) {
	if !s.rawManifest.HasResource("stream") {
		return nil, &domain.PluginError{
			Code:    domain.ErrNotFound,
			Message: fmt.Sprintf("addon %q hanya menyediakan katalog/metadata (tanpa stream); tambahkan Stremio stream addon di tab Repos", s.manifest.Name),
		}
	}
	mType, rawID := splitStremioID(mediaID, s.rawManifest.Types)
	videoID := rawID
	if k := strings.TrimSpace(episodeKey); k != "" && k != "main" {
		_, epRaw := splitStremioID(k, s.rawManifest.Types)
		videoID = epRaw
	}
	endpoint := fmt.Sprintf("%s/stream/%s/%s.json", s.baseURL, url.PathEscape(mType), url.PathEscape(videoID))
	var payload struct {
		Streams []stremioStreamEntry `json:"streams"`
	}
	if err := s.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}
	var out []domain.StreamSource
	invalidP2P := 0
	for _, st := range payload.Streams {
		if isStremioPaywallTeaser(st) {
			continue
		}
		u := strings.TrimSpace(st.URL)
		if u == "" {
			ih := strings.TrimSpace(st.InfoHash)
			if ih == "" {
				continue
			}
			if !torrent.IsValidInfoHash(ih) {
				invalidP2P++
				continue
			}
			out = append(out, st.toStreamSource(s.manifest.Name))
			continue
		}
		lowerU := strings.ToLower(u)
		if !strings.HasPrefix(lowerU, "http://") && !strings.HasPrefix(lowerU, "https://") && !strings.HasPrefix(lowerU, "magnet:") {
			continue
		}
		out = append(out, st.toStreamSource(s.manifest.Name))
	}
	if len(out) == 0 && invalidP2P > 0 {
		return nil, &domain.PluginError{
			Code:    domain.ErrNotFound,
			Message: fmt.Sprintf("addon returned %d torrent stream(s) with invalid infoHash", invalidP2P),
		}
	}
	return out, nil
}

// FetchSubtitles queries the Stremio /subtitles/{type}/{videoID}.json endpoint if supported.
func (s *StremioProvider) FetchSubtitles(ctx context.Context, mediaType, videoID string) ([]domain.SubtitleTrack, error) {
	if !s.rawManifest.HasResource("subtitles") {
		return nil, nil
	}
	if strings.TrimSpace(videoID) == "" {
		return nil, nil
	}
	stType := mapToStremioType(mediaType)
	endpoint := fmt.Sprintf("%s/subtitles/%s/%s.json", s.baseURL, url.PathEscape(stType), url.PathEscape(videoID))
	var payload struct {
		Subtitles []stremioSubtitleEntry `json:"subtitles"`
	}
	if err := s.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}
	return convertStremioSubtitles(payload.Subtitles, s.manifest.Name), nil
}

func (s *StremioProvider) fetchMeta(ctx context.Context, mType, rawID string) (stremioMetaDetail, error) {
	var tryTypes []string
	if mType != "" {
		tryTypes = append(tryTypes, mType)
	}
	for _, t := range s.rawManifest.Types {
		if t != mType {
			tryTypes = append(tryTypes, t)
		}
	}
	if len(tryTypes) == 0 {
		tryTypes = []string{"movie", "series"}
	}
	var lastErr error
	for _, t := range tryTypes {
		endpoint := fmt.Sprintf("%s/meta/%s/%s.json", s.baseURL, url.PathEscape(t), url.PathEscape(rawID))
		var payload struct {
			Meta stremioMetaDetail `json:"meta"`
		}
		if err := s.getJSON(ctx, endpoint, &payload); err != nil {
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

func (s *StremioProvider) getJSON(ctx context.Context, endpoint string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return &domain.PluginError{Code: domain.ErrRateLimited, Message: fmt.Sprintf("HTTP %d from %s", resp.StatusCode, endpoint)}
	}
	if resp.StatusCode == http.StatusNotFound {
		return &domain.PluginError{Code: domain.ErrNotFound, Message: fmt.Sprintf("HTTP 404 from %s", endpoint)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: fmt.Sprintf("HTTP %d from %s", resp.StatusCode, endpoint)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStremioResponseBytes))
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return &domain.PluginError{Code: domain.ErrParseFailed, Message: fmt.Sprintf("invalid stremio json: %v", err), Cause: err}
	}
	return nil
}

type stremioMetaPreview struct {
	ID          string  `json:"id"`
	Type        string  `json:"type"`
	Name        string  `json:"name"`
	Poster      string  `json:"poster"`
	Year        flexInt `json:"year"`
	ReleaseInfo string  `json:"releaseInfo"`
}

func (m stremioMetaPreview) toMediaSummary(providerID, fallbackType string) domain.MediaSummary {
	mType := m.Type
	if mType == "" {
		mType = fallbackType
	}
	yr := int(m.Year)
	if yr == 0 {
		yr = parseStremioYear(m.ReleaseInfo)
	}
	return domain.MediaSummary{
		ProviderID: providerID,
		ID:         encodeStremioID(mType, m.ID),
		Title:      m.Name,
		MediaType:  mapStremioMediaType(mType),
		Year:       yr,
		PosterURL:  m.Poster,
	}
}

type stremioVideo struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Name     string  `json:"name"`
	Season   flexInt `json:"season"`
	Episode  flexInt `json:"episode"`
	Number   flexInt `json:"number"`
	Overview string  `json:"overview"`
}

type stremioMetaDetail struct {
	ID          string         `json:"id"`
	IMDBID      string         `json:"imdb_id"`
	MovieDBID   flexInt        `json:"moviedb_id"`
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Poster      string         `json:"poster"`
	Description string         `json:"description"`
	Country     string         `json:"country"`
	Language    string         `json:"language"`
	Genres      []string       `json:"genres"`
	Year        flexInt        `json:"year"`
	ReleaseInfo string         `json:"releaseInfo"`
	Videos      []stremioVideo `json:"videos"`
}

func (m stremioMetaDetail) toMediaDetails(providerID, fallbackType, fallbackRawID string) domain.MediaDetails {
	mType := m.Type
	if mType == "" {
		mType = fallbackType
	}
	rawID := m.ID
	if rawID == "" {
		rawID = fallbackRawID
	}
	imdb := strings.TrimSpace(m.IMDBID)
	if imdb == "" {
		imdb = extractIMDbFromID(rawID)
	}
	yr := int(m.Year)
	if yr == 0 {
		yr = parseStremioYear(m.ReleaseInfo)
	}
	return domain.MediaDetails{
		ProviderID:   providerID,
		ID:           encodeStremioID(mType, rawID),
		IMDbID:       imdb,
		TMDBID:       int(m.MovieDBID),
		OriginalLang: inferOriginalLang(m.Language, m.Country),
		Title:        m.Name,
		MediaType:    mapStremioMediaType(mType),
		Year:         yr,
		PosterURL:    m.Poster,
		Synopsis:     m.Description,
		Genres:       m.Genres,
	}
}

func inferOriginalLang(language, country string) string {
	firstToken := func(s string) string {
		first, _, _ := strings.Cut(s, ",")
		return strings.ToLower(strings.TrimSpace(first))
	}
	if tok := firstToken(language); tok != "" {
		switch {
		case strings.Contains(tok, "english"):
			return "en"
		case strings.Contains(tok, "korean"):
			return "ko"
		case strings.Contains(tok, "japanese"):
			return "ja"
		case strings.Contains(tok, "chinese"), strings.Contains(tok, "mandarin"), strings.Contains(tok, "cantonese"):
			return "zh"
		case strings.Contains(tok, "indonesian"):
			return "id"
		case strings.Contains(tok, "thai"):
			return "th"
		case strings.Contains(tok, "spanish"):
			return "es"
		case strings.Contains(tok, "french"):
			return "fr"
		case strings.Contains(tok, "german"):
			return "de"
		case strings.Contains(tok, "italian"):
			return "it"
		case strings.Contains(tok, "hindi"):
			return "hi"
		case strings.Contains(tok, "russian"):
			return "ru"
		case strings.Contains(tok, "portuguese"):
			return "pt"
		}
	}
	if tok := firstToken(country); tok != "" {
		switch tok {
		case "united states", "usa", "united kingdom", "uk", "canada", "australia", "new zealand", "ireland":
			return "en"
		case "south korea", "korea", "republic of korea":
			return "ko"
		case "japan":
			return "ja"
		case "china", "taiwan", "hong kong":
			return "zh"
		case "indonesia":
			return "id"
		case "thailand":
			return "th"
		case "spain", "mexico", "colombia", "argentina":
			return "es"
		case "france":
			return "fr"
		case "germany":
			return "de"
		case "italy":
			return "it"
		case "india":
			return "hi"
		case "russia":
			return "ru"
		case "brazil", "portugal":
			return "pt"
		case "turkey":
			return "tr"
		}
	}
	return ""
}

type stremioSubtitleEntry struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Lang  string `json:"lang"`
	Label string `json:"label,omitempty"`
}

type stremioStreamEntry struct {
	Name          string                 `json:"name"`
	Title         string                 `json:"title"`
	Description   string                 `json:"description"`
	URL           string                 `json:"url"`
	InfoHash      string                 `json:"infoHash"`
	FileIdx       *int                   `json:"fileIdx,omitempty"`
	Sources       []string               `json:"sources,omitempty"`
	Subtitles     []stremioSubtitleEntry `json:"subtitles"`
	BehaviorHints struct {
		Filename     string `json:"filename,omitempty"`
		ProxyHeaders struct {
			Request map[string]string `json:"request"`
		} `json:"proxyHeaders"`
	} `json:"behaviorHints"`
}

func (s stremioStreamEntry) toStreamSource(fallbackServer string) domain.StreamSource {
	desc := strings.TrimSpace(s.Description)
	if desc == "" {
		desc = strings.TrimSpace(s.Title)
	}
	combined := strings.TrimSpace(s.Name + " " + s.Title + " " + s.Description + " " + s.BehaviorHints.Filename)
	q := parseStremioQuality(combined)
	qLabel := ""
	if q > 0 {
		qLabel = fmt.Sprintf("%dp", q)
	}
	server := strings.TrimSpace(s.Name)
	lines := strings.Split(desc, "\n")
	firstLine := strings.TrimSpace(lines[0])
	if firstLine != "" && !strings.EqualFold(server, firstLine) {
		if server == "" {
			server = firstLine
		} else {
			server = server + " - " + firstLine
		}
	}
	if len(lines) > 1 {
		metaLine := strings.TrimSpace(strings.Join(lines[1:], " "))
		if metaLine != "" && (strings.Contains(metaLine, "👤") || strings.Contains(metaLine, "💾") || strings.Contains(metaLine, "⚙")) {
			if len([]rune(metaLine)) > 64 {
				metaLine = string([]rune(metaLine)[:61]) + "..."
			}
			server = server + " | " + metaLine
		}
	}
	if server == "" {
		server = strings.TrimSpace(fallbackServer)
	}
	if server == "" {
		server = "Stremio"
	}

	rawURL := strings.TrimSpace(s.URL)
	ih := strings.TrimSpace(s.InfoHash)
	fileName := strings.TrimSpace(s.BehaviorHints.Filename)
	if fileName == "" && firstLine != "" && !strings.Contains(firstLine, " ") {
		fileName = firstLine
	}
	trackers := extractStremioTrackers(s.Sources)
	if rawURL == "" && torrent.IsValidInfoHash(ih) {
		rawURL = torrent.BuildMagnetURI(ih, fileName, trackers)
	}

	lowerU := strings.ToLower(rawURL)
	format := "mp4"
	switch {
	case strings.HasPrefix(lowerU, "magnet:") || torrent.IsValidInfoHash(ih):
		format = "torrent"
	case strings.Contains(lowerU, ".m3u8"):
		format = "hls"
	case strings.Contains(lowerU, ".mpd"):
		format = "dash"
	}

	var fileIdxCopy *int
	if s.FileIdx != nil {
		v := *s.FileIdx
		fileIdxCopy = &v
	}

	return domain.StreamSource{
		URL:          rawURL,
		Quality:      q,
		QualityLabel: qLabel,
		Server:       server,
		Format:       format,
		Audio:        detectStremioAudioLabel(combined),
		Headers:      s.BehaviorHints.ProxyHeaders.Request,
		Subtitles:    convertStremioSubtitles(s.Subtitles, server),
		InfoHash:     ih,
		FileIdx:      fileIdxCopy,
		FileName:     fileName,
		Trackers:     trackers,
		Seeders:      parseStremioSeeders(combined),
	}
}

func extractStremioTrackers(sources []string) []string {
	if len(sources) == 0 {
		return nil
	}
	var out []string
	for _, src := range sources {
		s := strings.TrimSpace(src)
		if s == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(s, "tracker:"); ok {
			s = strings.TrimSpace(rest)
		} else {
			lower := strings.ToLower(s)
			if !strings.HasPrefix(lower, "udp://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "wss://") {
				continue
			}
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func convertStremioSubtitles(entries []stremioSubtitleEntry, sourceName string) []domain.SubtitleTrack {
	out := make([]domain.SubtitleTrack, 0, len(entries))
	for _, sub := range entries {
		u := strings.TrimSpace(sub.URL)
		if u == "" {
			continue
		}
		lang := strings.TrimSpace(sub.Lang)
		if lang == "" {
			lang = "und"
		}
		lbl := strings.TrimSpace(sub.Label)
		if lbl == "" {
			lbl = strings.TrimSpace(sub.ID)
		}
		if lbl == "" {
			lbl = lang
		}
		out = append(out, domain.SubtitleTrack{
			URL:    u,
			Lang:   lang,
			Label:  lbl,
			Source: sourceName,
		})
	}
	return out
}

func encodeStremioID(mType, rawID string) string {
	if strings.Contains(rawID, "|") || mType == "" {
		return rawID
	}
	return mType + "|" + rawID
}

func splitStremioID(id string, supportedTypes []string) (string, string) {
	if mType, raw, ok := strings.Cut(id, "|"); ok && mType != "" && raw != "" {
		return mType, raw
	}
	fallback := "movie"
	if len(supportedTypes) > 0 && supportedTypes[0] != "" {
		fallback = supportedTypes[0]
	}
	return fallback, id
}

func extractIMDbFromID(rawID string) string {
	base, _, _ := strings.Cut(strings.TrimSpace(rawID), ":")
	if reIMDbIdentifier.MatchString(base) {
		return base
	}
	return ""
}

func mapStremioMediaType(t string) domain.MediaType {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "movie":
		return domain.MediaMovie
	case "series", "tv":
		return domain.MediaSeries
	case "anime":
		return domain.MediaAnime
	default:
		return domain.MediaOther
	}
}

func mapToStremioType(mt string) string {
	switch domain.MediaType(strings.ToLower(strings.TrimSpace(mt))) {
	case domain.MediaSeries:
		return "series"
	case domain.MediaAnime:
		return "series"
	default:
		return "movie"
	}
}

func parseStremioYear(s string) int {
	if m := reStremioYear.FindString(s); m != "" {
		y, _ := strconv.Atoi(m)
		return y
	}
	return 0
}

func parseStremioSeeders(text string) int {
	if m := reStremioSeedsIc.FindStringSubmatch(text); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		return max(0, n)
	}
	if m := reStremioSeedsTx.FindStringSubmatch(text); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		return max(0, n)
	}
	return 0
}

func parseStremioQuality(text string) int {
	if reStremioQual4K.MatchString(text) {
		return 2160
	}
	if m := reStremioQualP.FindStringSubmatch(text); len(m) == 2 {
		q, _ := strconv.Atoi(m[1])
		if q >= 144 && q <= 4320 {
			return q
		}
	}
	return 0
}

func parseStremioSkip(page string) int {
	p := strings.TrimSpace(page)
	if p == "" || p == "1" {
		return 0
	}
	if strings.HasPrefix(p, "skip:") {
		n, _ := strconv.Atoi(strings.TrimPrefix(p, "skip:"))
		return max(0, n)
	}
	n, err := strconv.Atoi(p)
	if err == nil && n > 1 {
		return (n - 1) * 20
	}
	return 0
}

func stremioCatalogSupportsExtra(cat StremioCatalog, name string) bool {
	for _, ex := range cat.normalizedExtras() {
		if strings.EqualFold(ex.Name, name) {
			return true
		}
	}
	return false
}

func isStremioPaywallTeaser(st stremioStreamEntry) bool {
	if strings.Contains(st.Name, "🔒") {
		return true
	}
	lowDesc := strings.ToLower(st.Description + " " + st.Title)
	if strings.Contains(lowDesc, "premium streams available") {
		return true
	}
	return false
}

func detectStremioAudioLabel(text string) string {
	clean := strings.TrimSpace(text)
	if clean == "" {
		return ""
	}
	hasPT := strings.Contains(clean, "🇧🇷") || strings.Contains(clean, "🇵🇹") || reStremioDubPT.MatchString(clean)
	hasES := strings.Contains(clean, "🇪🇸") || strings.Contains(clean, "🇲🇽") || reStremioDubES.MatchString(clean)
	hasRU := strings.Contains(clean, "🇷🇺") || strings.Contains(clean, "🇺🇦") || reStremioDubRU.MatchString(clean)
	hasFR := strings.Contains(clean, "🇫🇷") || reStremioDubFR.MatchString(clean)
	hasIT := strings.Contains(clean, "🇮🇹") || reStremioDubIT.MatchString(clean)
	hasDE := strings.Contains(clean, "🇩🇪") || reStremioDubDE.MatchString(clean)
	hasHI := strings.Contains(clean, "🇮🇳") || reStremioDubHI.MatchString(clean)
	hasPL := strings.Contains(clean, "🇵🇱") || reStremioDubPL.MatchString(clean)
	hasTR := strings.Contains(clean, "🇹🇷") || reStremioDubTR.MatchString(clean)
	hasEN := strings.Contains(clean, "🇬🇧") || strings.Contains(clean, "🇺🇸") || reStremioOrigEN.MatchString(clean)

	foreignCount := 0
	for _, b := range []bool{hasPT, hasES, hasRU, hasFR, hasIT, hasDE, hasHI, hasPL, hasTR} {
		if b {
			foreignCount++
		}
	}
	switch {
	case reStremioDualAud.MatchString(clean) || reStremioMultiKw.MatchString(clean):
		return "Dual-Audio"
	case foreignCount >= 1 && hasEN:
		return "Dual-Audio"
	case foreignCount >= 2:
		return "Dual-Audio"
	case reStremioDubID.MatchString(clean):
		return "Dub:ID"
	case reStremioDubEN.MatchString(clean):
		return "Dub:EN"
	case reStremioDubJP.MatchString(clean):
		return "Dub:JP"
	case hasPT:
		return "Dub:PT"
	case hasES:
		return "Dub:ES"
	case hasRU:
		return "Dub:RU"
	case hasFR:
		return "Dub:FR"
	case hasIT:
		return "Dub:IT"
	case hasDE:
		return "Dub:DE"
	case hasHI:
		return "Dub:HI"
	case hasPL:
		return "Dub:PL"
	case hasTR:
		return "Dub:TR"
	case reStremioDubGen.MatchString(clean):
		return "Dub"
	case reStremioSubTag.MatchString(clean):
		return "Sub"
	default:
		return ""
	}
}
