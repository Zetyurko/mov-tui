package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

const (
	defaultAniListAPI = "https://graphql.anilist.co"
	defaultAniZipAPI  = "https://api.ani.zip"
	animeAggID        = "anime-aggregator"
	aggMatchCacheTTL  = 15 * time.Minute
	aggTargetTimeout  = 14 * time.Second
)

// AggregatorSpec declares which catalog category an AggregateProvider fans out to.
type AggregatorSpec struct {
	Category   string
	Categories []string
}

// AggregateProvider is implemented by built-in meta-providers (e.g. Anime Aggregator)
// that provide unified metadata/episodes and fan out stream lookup across active plugins.
type AggregateProvider interface {
	domain.Provider
	AggregatorSpec() AggregatorSpec
	AltTitles(mediaID string) []string
}

// StreamProgressEvent reports incremental provider completion during ResolveStreamsProgressive.
type StreamProgressEvent struct {
	ProviderID   string
	ProviderName string
	Completed    int
	Total        int
	Streams      []domain.StreamSource
	Err          error
	Done         bool
}

type aggMatchKey struct {
	targetProviderID string
	aggMediaID       string
}

type aggMatchEntry struct {
	matchedID string
	episodes  []domain.Episode
	fetchedAt time.Time
}

// AnimeAggregator implements AggregateProvider for anime using AniList + api.ani.zip metadata.
type AnimeAggregator struct {
	anilistURL string
	anizipURL  string
	client     *http.Client

	mu        sync.RWMutex
	altTitles map[string][]string
	epMeta    map[string][]domain.Episode
	imdbCache map[string]string
	malCache  map[string]int
}

// NewAnimeAggregator creates an AnimeAggregator using public AniList and api.ani.zip endpoints.
func NewAnimeAggregator(httpTimeout time.Duration) *AnimeAggregator {
	return NewAnimeAggregatorWithEndpoints(httpTimeout, defaultAniListAPI, defaultAniZipAPI)
}

// NewAnimeAggregatorWithEndpoints creates an AnimeAggregator with custom API base URLs (for testing).
func NewAnimeAggregatorWithEndpoints(httpTimeout time.Duration, anilistURL, anizipURL string) *AnimeAggregator {
	if httpTimeout <= 0 {
		httpTimeout = 10 * time.Second
	}
	if strings.TrimSpace(anilistURL) == "" {
		anilistURL = defaultAniListAPI
	}
	if strings.TrimSpace(anizipURL) == "" {
		anizipURL = defaultAniZipAPI
	}
	return &AnimeAggregator{
		anilistURL: strings.TrimRight(anilistURL, "/"),
		anizipURL:  strings.TrimRight(anizipURL, "/"),
		client:     &http.Client{Timeout: httpTimeout},
		altTitles:  make(map[string][]string),
		epMeta:     make(map[string][]domain.Episode),
		imdbCache:  make(map[string]string),
		malCache:   make(map[string]int),
	}
}

func (a *AnimeAggregator) Manifest() domain.PluginManifest {
	return domain.PluginManifest{
		APIVersion: domain.CurrentPluginAPIVersion,
		ID:         animeAggID,
		Name:       "Anime Aggregator (All)",
		Version:    "1.0.0",
		Lang:       "all",
		Categories: []string{"anime"},
		Capabilities: domain.PluginCapabilities{
			Home: true,
		},
	}
}

func (a *AnimeAggregator) AggregatorSpec() AggregatorSpec {
	return AggregatorSpec{Category: "anime"}
}

func (a *AnimeAggregator) AltTitles(mediaID string) []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]string(nil), a.altTitles[strings.TrimSpace(mediaID)]...)
}

func (a *AnimeAggregator) cacheAltTitles(mediaID string, titles ...string) {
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
		key := strings.ToLower(t)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}
	if len(out) == 0 {
		return
	}
	a.mu.Lock()
	a.altTitles[id] = out
	a.mu.Unlock()
}

type anilistTitle struct {
	Romaji  string `json:"romaji"`
	English string `json:"english"`
	Native  string `json:"native"`
}

type anilistMedia struct {
	ID         int          `json:"id"`
	IDMal      int          `json:"idMal"`
	Title      anilistTitle `json:"title"`
	Synonyms   []string     `json:"synonyms"`
	SeasonYear int          `json:"seasonYear"`
	StartDate  struct {
		Year int `json:"year"`
	} `json:"startDate"`
	Format            string   `json:"format"`
	Episodes          int      `json:"episodes"`
	Description       string   `json:"description"`
	Genres            []string `json:"genres"`
	NextAiringEpisode *struct {
		Episode int `json:"episode"`
	} `json:"nextAiringEpisode"`
	CoverImage struct {
		Large      string `json:"large"`
		ExtraLarge string `json:"extraLarge"`
	} `json:"coverImage"`
}

type anilistPageResp struct {
	Data struct {
		Page struct {
			PageInfo struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
			Media []anilistMedia `json:"media"`
		} `json:"Page"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type anilistMediaResp struct {
	Data struct {
		Media *anilistMedia `json:"Media"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (a *AnimeAggregator) postAniList(ctx context.Context, query string, vars map[string]any, dst any) error {
	payload, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": vars,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.anilistURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mov-tui/1.0")

	resp, err := a.client.Do(req)
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return &domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &domain.PluginError{Code: domain.ErrRateLimited, Message: "AniList rate limited (HTTP 429)"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &domain.PluginError{Code: domain.ErrInvalidResponse, Message: fmt.Sprintf("AniList HTTP %d", resp.StatusCode)}
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return &domain.PluginError{Code: domain.ErrParseFailed, Message: err.Error(), Cause: err}
	}
	return nil
}

func pickAniListTitle(t anilistTitle) string {
	if s := strings.TrimSpace(t.English); s != "" {
		return s
	}
	if s := strings.TrimSpace(t.Romaji); s != "" {
		return s
	}
	return strings.TrimSpace(t.Native)
}

func pickAniListYear(m anilistMedia) int {
	if m.SeasonYear > 0 {
		return m.SeasonYear
	}
	return m.StartDate.Year
}

func (a *AnimeAggregator) mapMediaSummaries(list []anilistMedia) []domain.MediaSummary {
	out := make([]domain.MediaSummary, 0, len(list))
	for _, m := range list {
		if m.ID <= 0 {
			continue
		}
		idStr := strconv.Itoa(m.ID)
		title := pickAniListTitle(m.Title)
		if title == "" {
			continue
		}
		allTitles := make([]string, 0, 3+len(m.Synonyms))
		allTitles = append(allTitles, m.Title.English, m.Title.Romaji, m.Title.Native)
		allTitles = append(allTitles, m.Synonyms...)
		a.cacheAltTitles(idStr, allTitles...)

		poster := strings.TrimSpace(m.CoverImage.Large)
		if poster == "" {
			poster = strings.TrimSpace(m.CoverImage.ExtraLarge)
		}
		out = append(out, domain.MediaSummary{
			ProviderID: animeAggID,
			ID:         idStr,
			Title:      title,
			MediaType:  domain.MediaAnime,
			Year:       pickAniListYear(m),
			PosterURL:  poster,
		})
	}
	return out
}

func (a *AnimeAggregator) GetHome(ctx context.Context, page string) (domain.PageResult[domain.MediaSummary], error) {
	p, err := strconv.Atoi(strings.TrimSpace(page))
	if err != nil || p < 1 {
		p = 1
	}
	const q = `query ($page: Int) {
		Page(page: $page, perPage: 25) {
			pageInfo { hasNextPage }
			media(type: ANIME, sort: TRENDING_DESC, isAdult: false) {
				id
				title { romaji english native }
				synonyms
				seasonYear
				startDate { year }
				coverImage { large extraLarge }
			}
		}
	}`
	var resp anilistPageResp
	if err := a.postAniList(ctx, q, map[string]any{"page": p}, &resp); err != nil {
		return domain.PageResult[domain.MediaSummary]{}, err
	}
	if len(resp.Errors) > 0 {
		return domain.PageResult[domain.MediaSummary]{}, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: resp.Errors[0].Message}
	}
	next := ""
	if resp.Data.Page.PageInfo.HasNextPage {
		next = strconv.Itoa(p + 1)
	}
	return domain.PageResult[domain.MediaSummary]{
		Items:    a.mapMediaSummaries(resp.Data.Page.Media),
		NextPage: next,
	}, nil
}

func (a *AnimeAggregator) Search(ctx context.Context, query string, page string) (domain.PageResult[domain.MediaSummary], error) {
	qStr := strings.TrimSpace(query)
	if qStr == "" {
		return domain.PageResult[domain.MediaSummary]{}, nil
	}
	p, err := strconv.Atoi(strings.TrimSpace(page))
	if err != nil || p < 1 {
		p = 1
	}
	const q = `query ($search: String, $page: Int) {
		Page(page: $page, perPage: 25) {
			pageInfo { hasNextPage }
			media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC], isAdult: false) {
				id
				title { romaji english native }
				synonyms
				seasonYear
				startDate { year }
				coverImage { large extraLarge }
			}
		}
	}`
	var resp anilistPageResp
	if err := a.postAniList(ctx, q, map[string]any{"search": qStr, "page": p}, &resp); err != nil {
		return domain.PageResult[domain.MediaSummary]{}, err
	}
	if len(resp.Errors) > 0 {
		return domain.PageResult[domain.MediaSummary]{}, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: resp.Errors[0].Message}
	}
	next := ""
	if resp.Data.Page.PageInfo.HasNextPage {
		next = strconv.Itoa(p + 1)
	}
	return domain.PageResult[domain.MediaSummary]{
		Items:    a.mapMediaSummaries(resp.Data.Page.Media),
		NextPage: next,
	}, nil
}

var reHTMLTags = regexp.MustCompile(`<[^>]+>`)

func cleanSynopsis(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = reHTMLTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

type anizipResp struct {
	Mappings struct {
		ImdbID string `json:"imdb_id"`
		MalID  int    `json:"mal_id"`
	} `json:"mappings"`
	Episodes map[string]struct {
		Episode string `json:"episode"`
		Title   struct {
			En string `json:"en"`
		} `json:"title"`
	} `json:"episodes"`
}

func (a *AnimeAggregator) fetchAniZip(ctx context.Context, mediaID string) (string, []domain.Episode) {
	id := strings.TrimSpace(mediaID)
	if id == "" {
		return "", nil
	}
	a.mu.RLock()
	cachedImdb, okImdb := a.imdbCache[id]
	cachedEps, okEps := a.epMeta[id]
	a.mu.RUnlock()
	if okImdb || okEps {
		return cachedImdb, append([]domain.Episode(nil), cachedEps...)
	}

	azCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	u := fmt.Sprintf("%s/mappings?anilist_id=%s", a.anizipURL, url.QueryEscape(id))
	req, err := http.NewRequestWithContext(azCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mov-tui/1.0")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", nil
	}
	var parsed anizipResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", nil
	}
	imdb := strings.TrimSpace(parsed.Mappings.ImdbID)
	malID := parsed.Mappings.MalID
	var eps []domain.Episode
	for k, v := range parsed.Episodes {
		n, err := strconv.Atoi(strings.TrimSpace(k))
		if err != nil || n <= 0 {
			continue
		}
		epTitle := fmt.Sprintf("Episode %d", n)
		if t := strings.TrimSpace(v.Title.En); t != "" {
			epTitle = fmt.Sprintf("Episode %d - %s", n, t)
		}
		eps = append(eps, domain.Episode{
			EpisodeKey: strconv.Itoa(n),
			Title:      epTitle,
			SeasonNum:  1,
			EpisodeNum: n,
		})
	}
	slices.SortFunc(eps, func(x, y domain.Episode) int {
		return x.EpisodeNum - y.EpisodeNum
	})

	a.mu.Lock()
	a.imdbCache[id] = imdb
	if malID > 0 {
		a.malCache[id] = malID
	}
	if len(eps) > 0 {
		a.epMeta[id] = eps
	}
	a.mu.Unlock()
	return imdb, append([]domain.Episode(nil), eps...)
}

func (a *AnimeAggregator) fetchAniListDetails(ctx context.Context, mediaID string) (anilistMedia, error) {
	idNum, err := strconv.Atoi(strings.TrimSpace(mediaID))
	if err != nil || idNum <= 0 {
		return anilistMedia{}, &domain.PluginError{Code: domain.ErrNotFound, Message: "invalid AniList ID: " + mediaID}
	}
	const q = `query ($id: Int) {
		Media(id: $id, type: ANIME) {
			id
			idMal
			title { romaji english native }
			synonyms
			seasonYear
			startDate { year }
			format
			episodes
			description
			genres
			nextAiringEpisode { episode }
			coverImage { large extraLarge }
		}
	}`
	var resp anilistMediaResp
	if err := a.postAniList(ctx, q, map[string]any{"id": idNum}, &resp); err != nil {
		return anilistMedia{}, err
	}
	if len(resp.Errors) > 0 {
		return anilistMedia{}, &domain.PluginError{Code: domain.ErrNotFound, Message: resp.Errors[0].Message}
	}
	if resp.Data.Media == nil || resp.Data.Media.ID <= 0 {
		return anilistMedia{}, &domain.PluginError{Code: domain.ErrNotFound, Message: "anime not found on AniList"}
	}
	m := *resp.Data.Media
	allTitles := make([]string, 0, 3+len(m.Synonyms))
	allTitles = append(allTitles, m.Title.English, m.Title.Romaji, m.Title.Native)
	allTitles = append(allTitles, m.Synonyms...)
	a.cacheAltTitles(strconv.Itoa(m.ID), allTitles...)
	return m, nil
}

func (a *AnimeAggregator) GetDetails(ctx context.Context, mediaID string) (domain.MediaDetails, error) {
	m, err := a.fetchAniListDetails(ctx, mediaID)
	if err != nil {
		return domain.MediaDetails{}, err
	}
	idStr := strconv.Itoa(m.ID)
	imdbID, _ := a.fetchAniZip(ctx, idStr)
	malID := m.IDMal
	if malID <= 0 {
		a.mu.RLock()
		malID = a.malCache[idStr]
		a.mu.RUnlock()
	}

	poster := strings.TrimSpace(m.CoverImage.ExtraLarge)
	if poster == "" {
		poster = strings.TrimSpace(m.CoverImage.Large)
	}
	return domain.MediaDetails{
		ProviderID:   animeAggID,
		ID:           idStr,
		IMDbID:       imdbID,
		MALID:        malID,
		OriginalLang: "ja",
		Title:        pickAniListTitle(m.Title),
		MediaType:    domain.MediaAnime,
		Year:         pickAniListYear(m),
		PosterURL:    poster,
		Synopsis:     cleanSynopsis(m.Description),
		Genres:       m.Genres,
	}, nil
}

func (a *AnimeAggregator) GetEpisodes(ctx context.Context, mediaID string, _ string) (domain.PageResult[domain.Episode], error) {
	m, err := a.fetchAniListDetails(ctx, mediaID)
	if err != nil {
		return domain.PageResult[domain.Episode]{}, err
	}
	idStr := strconv.Itoa(m.ID)
	_, azEps := a.fetchAniZip(ctx, idStr)

	titleByNum := make(map[int]string, len(azEps))
	for _, ep := range azEps {
		titleByNum[ep.EpisodeNum] = ep.Title
	}

	epCount := m.Episodes
	if m.NextAiringEpisode != nil && m.NextAiringEpisode.Episode > 1 {
		aired := m.NextAiringEpisode.Episode - 1
		if epCount <= 0 || aired < epCount {
			epCount = aired
		}
	}
	if epCount <= 0 && len(azEps) > 0 {
		epCount = azEps[len(azEps)-1].EpisodeNum
	}
	if epCount <= 0 {
		epCount = 1
	}

	items := make([]domain.Episode, 0, epCount)
	for n := 1; n <= epCount; n++ {
		epTitle := titleByNum[n]
		if epTitle == "" {
			epTitle = fmt.Sprintf("Episode %d", n)
		}
		items = append(items, domain.Episode{
			EpisodeKey: strconv.Itoa(n),
			Title:      epTitle,
			SeasonNum:  1,
			EpisodeNum: n,
		})
	}
	return domain.PageResult[domain.Episode]{Items: items}, nil
}

func (a *AnimeAggregator) GetStreams(_ context.Context, _ string, _ string) ([]domain.StreamSource, error) {
	return nil, &domain.PluginError{
		Code:    domain.ErrNotFound,
		Message: "Anime Aggregator mengumpulkan stream secara progresif via Manager.ResolveStreamsProgressive",
	}
}

// shortProviderName extracts the concise brand name by dropping parenthetical qualifiers
// (e.g. "4Animo (Soft-Sub)" -> "4Animo", "TsukiHime (Nyaa/nekoBT/TT)" -> "TsukiHime").
func shortProviderName(name string) string {
	s := strings.TrimSpace(name)
	if idx := strings.Index(s, "("); idx > 0 {
		if trimmed := strings.TrimSpace(s[:idx]); trimmed != "" {
			return trimmed
		}
	}
	return s
}

func tagAggregatedStreams(providerName string, ep domain.Episode, streams []domain.StreamSource) []domain.StreamSource {
	if len(streams) == 0 {
		return nil
	}
	short := shortProviderName(providerName)
	badge := "[" + short + "]"
	out := make([]domain.StreamSource, len(streams))
	for i, s := range streams {
		srv := strings.TrimSpace(s.Server)
		if short != "" {
			if srv == "" {
				srv = badge
			} else if !strings.HasPrefix(strings.ToLower(srv), strings.ToLower(badge)) {
				srv = badge + " " + srv
			}
		}
		s.Server = srv
		if s.EpisodeNum <= 0 && ep.EpisodeNum > 0 {
			s.EpisodeNum = ep.EpisodeNum
		}
		if s.SeasonNum <= 0 && ep.SeasonNum > 0 {
			s.SeasonNum = ep.SeasonNum
		}
		out[i] = s
	}
	return out
}

func usesDirectAniListID(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "animo", "megaplay", "reanime", "seadex", "tsukihime":
		return true
	default:
		return false
	}
}

func isNumericID(s string) bool {
	s = strings.TrimSpace(s)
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

func normalizeMatchTokens(s string) []string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.Fields(b.String())
}

var (
	reSeasonTag1 = regexp.MustCompile(`(?i)\b(?:season|s|part|cour)\s*0*(\d+)\b`)
	reSeasonTag2 = regexp.MustCompile(`(?i)\b(\d+)(?:st|nd|rd|th)\s+season\b`)
	reMovieTag   = regexp.MustCompile(`(?i)\bmovie\b`)
)

func extractTitleSeason(s string) int {
	if m := reSeasonTag1.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	if m := reSeasonTag2.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	toks := normalizeMatchTokens(s)
	if len(toks) > 0 {
		last := toks[len(toks)-1]
		switch last {
		case "ii":
			return 2
		case "iii":
			return 3
		case "iv":
			return 4
		case "2", "3", "4":
			if n, err := strconv.Atoi(last); err == nil {
				return n
			}
		}
	}
	return 1
}

func scoreSingleTitlePair(query string, queryYear int, cand domain.MediaSummary) float64 {
	qt := normalizeMatchTokens(query)
	ct := normalizeMatchTokens(cand.Title)
	if len(qt) == 0 || len(ct) == 0 {
		return 0
	}
	qn := strings.Join(qt, " ")
	cn := strings.Join(ct, " ")

	var score float64
	if qn == cn {
		score = 1.0
	} else {
		qSet := make(map[string]struct{}, len(qt))
		for _, tok := range qt {
			qSet[tok] = struct{}{}
		}
		cSet := make(map[string]struct{}, len(ct))
		for _, tok := range ct {
			cSet[tok] = struct{}{}
		}
		inter := 0
		for tok := range qSet {
			if _, ok := cSet[tok]; ok {
				inter++
			}
		}
		if inter == 0 {
			return 0
		}
		union := len(qSet) + len(cSet) - inter
		jaccard := float64(inter) / float64(union)
		contain := float64(inter) / float64(min(len(qSet), len(cSet)))
		score = 0.6*jaccard + 0.4*contain
	}

	if extractTitleSeason(query) != extractTitleSeason(cand.Title) {
		score -= 0.45
	}
	if reMovieTag.MatchString(query) != reMovieTag.MatchString(cand.Title) {
		score -= 0.35
	}
	if queryYear > 0 && cand.Year > 0 {
		diff := queryYear - cand.Year
		if diff < 0 {
			diff = -diff
		}
		if diff == 0 {
			score += 0.15
		} else if diff >= 2 {
			score -= 0.20
		}
	}
	if score < 0 {
		return 0
	}
	if score > 1.0 {
		return 1.0
	}
	return score
}

func scoreTitleMatch(queryTitles []string, queryYear int, cand domain.MediaSummary) float64 {
	best := 0.0
	for _, qt := range queryTitles {
		if sc := scoreSingleTitlePair(qt, queryYear, cand); sc > best {
			best = sc
		}
	}
	return best
}

var reTrailingNum = regexp.MustCompile(`\d+`)

func matchEpisode(episodes []domain.Episode, target domain.Episode) (domain.Episode, bool) {
	if len(episodes) == 0 {
		return domain.Episode{}, false
	}
	// 0. Single-entry movie fallback (target has no season/episode number).
	if target.SeasonNum == 0 && target.EpisodeNum == 0 && len(episodes) == 1 {
		return episodes[0], true
	}
	targetNum := target.EpisodeNum
	if targetNum <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(target.EpisodeKey)); err == nil && n > 0 {
			targetNum = n
		}
	}

	// 1. Exact EpisodeNum match (prefer matching SeasonNum if target has one).
	if targetNum > 0 {
		var fallback *domain.Episode
		for i := range episodes {
			ep := episodes[i]
			if ep.EpisodeNum == targetNum {
				if target.SeasonNum <= 0 || ep.SeasonNum <= 0 || ep.SeasonNum == target.SeasonNum {
					return ep, true
				}
				if fallback == nil {
					copyEp := ep
					fallback = &copyEp
				}
			}
		}
		if fallback != nil {
			return *fallback, true
		}
	}

	// 2. Exact EpisodeKey match.
	targetKey := strings.TrimSpace(target.EpisodeKey)
	targetNumKey := ""
	if targetNum > 0 {
		targetNumKey = strconv.Itoa(targetNum)
	}
	for _, ep := range episodes {
		k := strings.TrimSpace(ep.EpisodeKey)
		if (targetKey != "" && k == targetKey) || (targetNumKey != "" && k == targetNumKey) {
			return ep, true
		}
	}

	// 3. Fallback: extract trailing number from Title or EpisodeKey.
	if targetNum > 0 {
		for _, ep := range episodes {
			for _, field := range []string{ep.Title, ep.EpisodeKey} {
				if matches := reTrailingNum.FindAllString(field, -1); len(matches) > 0 {
					if n, err := strconv.Atoi(matches[len(matches)-1]); err == nil && n == targetNum {
						return ep, true
					}
				}
			}
		}
	}
	return domain.Episode{}, false
}
