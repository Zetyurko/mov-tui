package skip

import (
	"bytes"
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
	defaultAniSkipURL = "https://api.aniskip.com"
	defaultIntroDBURL = "https://api.introdb.app"
	defaultAniListURL = "https://graphql.anilist.co"
)

// SegmentType classifies a skippable opening, ending, or recap interval.
type SegmentType string

const (
	SegmentOpening SegmentType = "op"
	SegmentEnding  SegmentType = "ed"
	SegmentRecap   SegmentType = "recap"
)

// Segment describes a skippable time range in seconds.
type Segment struct {
	Type     SegmentType `json:"type"`
	StartSec float64     `json:"startSec"`
	EndSec   float64     `json:"endSec"`
	Label    string      `json:"label"`
	Source   string      `json:"source"` // "AniSkip" | "IntroDB"
}

// Query specifies metadata used to look up skippable intervals for an episode.
type Query struct {
	Title       string
	MediaType   domain.MediaType
	IMDbID      string
	MALID       int
	SeasonNum   int
	EpisodeNum  int
	DurationSec float64
}

// Client queries AniSkip (anime) and IntroDB (TV series) for intro/outro/recap timestamps.
type Client struct {
	aniskipURL string
	introdbURL string
	anilistURL string
	httpClient *http.Client

	mu       sync.RWMutex
	malCache map[string]int
}

// NewClient constructs a Client using public AniSkip, IntroDB, and AniList endpoints.
func NewClient(timeout time.Duration) *Client {
	return NewClientWithEndpoints(timeout, defaultAniSkipURL, defaultIntroDBURL, defaultAniListURL)
}

// NewClientWithEndpoints constructs a Client with custom base URLs (for testing).
func NewClientWithEndpoints(timeout time.Duration, aniskipURL, introdbURL, anilistURL string) *Client {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	if strings.TrimSpace(aniskipURL) == "" {
		aniskipURL = defaultAniSkipURL
	}
	if strings.TrimSpace(introdbURL) == "" {
		introdbURL = defaultIntroDBURL
	}
	if strings.TrimSpace(anilistURL) == "" {
		anilistURL = defaultAniListURL
	}
	return &Client{
		aniskipURL: strings.TrimRight(aniskipURL, "/"),
		introdbURL: strings.TrimRight(introdbURL, "/"),
		anilistURL: strings.TrimRight(anilistURL, "/"),
		httpClient: &http.Client{Timeout: timeout},
		malCache:   make(map[string]int),
	}
}

// Fetch retrieves, validates, deduplicates, and sorts skippable segments for an episode.
func (c *Client) Fetch(ctx context.Context, q Query) []Segment {
	if c == nil || q.EpisodeNum <= 0 {
		return nil
	}

	wantAniSkip := q.MALID > 0 || q.MediaType == domain.MediaAnime
	wantIntroDB := strings.TrimSpace(q.IMDbID) != ""
	if !wantAniSkip && !wantIntroDB {
		return nil
	}

	var wg sync.WaitGroup
	var aniSegs, introSegs []Segment

	if wantAniSkip {
		wg.Add(1)
		go func() {
			defer wg.Done()
			malID := q.MALID
			if malID <= 0 && strings.TrimSpace(q.Title) != "" {
				malID = c.resolveMALID(ctx, q.Title)
			}
			if malID > 0 {
				aniSegs = c.fetchAniSkip(ctx, malID, q.EpisodeNum, q.DurationSec)
			}
		}()
	}

	if wantIntroDB {
		wg.Add(1)
		go func() {
			defer wg.Done()
			introSegs = c.fetchIntroDB(ctx, q.IMDbID, q.SeasonNum, q.EpisodeNum)
		}()
	}

	wg.Wait()

	var combined []Segment
	if q.MediaType == domain.MediaAnime {
		combined = append(combined, aniSegs...)
		combined = append(combined, introSegs...)
	} else {
		combined = append(combined, introSegs...)
		combined = append(combined, aniSegs...)
	}

	return sanitizeAndDeduplicateSegments(combined)
}

func (c *Client) resolveMALID(ctx context.Context, title string) int {
	key := strings.ToLower(strings.TrimSpace(title))
	if key == "" {
		return 0
	}
	c.mu.RLock()
	if id, ok := c.malCache[key]; ok {
		c.mu.RUnlock()
		return id
	}
	c.mu.RUnlock()

	const gql = `query ($search: String) {
		Page(page: 1, perPage: 1) {
			media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC]) {
				idMal
			}
		}
	}`
	payload, err := json.Marshal(map[string]any{
		"query":     gql,
		"variables": map[string]any{"search": strings.TrimSpace(title)},
	})
	if err != nil {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.anilistURL, bytes.NewReader(payload))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mov-tui/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return 0
	}
	var parsed struct {
		Data struct {
			Page struct {
				Media []struct {
					IDMal int `json:"idMal"`
				} `json:"media"`
			} `json:"Page"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Data.Page.Media) == 0 {
		return 0
	}
	malID := parsed.Data.Page.Media[0].IDMal
	if malID > 0 {
		c.mu.Lock()
		c.malCache[key] = malID
		c.mu.Unlock()
	}
	return malID
}

func (c *Client) fetchAniSkip(ctx context.Context, malID, episode int, durationSec float64) []Segment {
	epLen := "0"
	if durationSec > 0 {
		epLen = strconv.FormatFloat(durationSec, 'f', 3, 64)
	}
	u := fmt.Sprintf(
		"%s/v2/skip-times/%d/%d?types[]=op&types[]=mixed-op&types[]=ed&types[]=mixed-ed&types[]=recap&episodeLength=%s",
		c.aniskipURL, malID, episode, url.QueryEscape(epLen),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mov-tui/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	var parsed struct {
		Found   bool `json:"found"`
		Results []struct {
			Interval struct {
				StartTime float64 `json:"startTime"`
				EndTime   float64 `json:"endTime"`
			} `json:"interval"`
			SkipType string `json:"skipType"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || !parsed.Found {
		return nil
	}

	out := make([]Segment, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		var st SegmentType
		var lbl string
		switch strings.ToLower(strings.TrimSpace(r.SkipType)) {
		case "op", "mixed-op":
			st = SegmentOpening
			lbl = "Opening"
		case "ed", "mixed-ed":
			st = SegmentEnding
			lbl = "Ending"
		case "recap":
			st = SegmentRecap
			lbl = "Recap"
		default:
			continue
		}
		out = append(out, Segment{
			Type:     st,
			StartSec: r.Interval.StartTime,
			EndSec:   r.Interval.EndTime,
			Label:    lbl,
			Source:   "AniSkip",
		})
	}
	return out
}

func (c *Client) fetchIntroDB(ctx context.Context, imdbID string, season, episode int) []Segment {
	imdb := strings.TrimSpace(imdbID)
	if imdb == "" || episode <= 0 {
		return nil
	}
	if season <= 0 {
		season = 1
	}
	u := fmt.Sprintf("%s/segments?imdb_id=%s&season=%d&episode=%d",
		c.introdbURL, url.QueryEscape(imdb), season, episode)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mov-tui/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	type introSeg struct {
		StartSec float64 `json:"start_sec"`
		EndSec   float64 `json:"end_sec"`
	}
	var parsed struct {
		Intro *introSeg `json:"intro"`
		Recap *introSeg `json:"recap"`
		Outro *introSeg `json:"outro"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	var out []Segment
	if parsed.Intro != nil {
		out = append(out, Segment{
			Type:     SegmentOpening,
			StartSec: parsed.Intro.StartSec,
			EndSec:   parsed.Intro.EndSec,
			Label:    "Opening",
			Source:   "IntroDB",
		})
	}
	if parsed.Recap != nil {
		out = append(out, Segment{
			Type:     SegmentRecap,
			StartSec: parsed.Recap.StartSec,
			EndSec:   parsed.Recap.EndSec,
			Label:    "Recap",
			Source:   "IntroDB",
		})
	}
	if parsed.Outro != nil {
		out = append(out, Segment{
			Type:     SegmentEnding,
			StartSec: parsed.Outro.StartSec,
			EndSec:   parsed.Outro.EndSec,
			Label:    "Ending",
			Source:   "IntroDB",
		})
	}
	return out
}

func sanitizeAndDeduplicateSegments(raw []Segment) []Segment {
	var kept []Segment
	for _, s := range raw {
		if s.StartSec < 0 || s.EndSec-s.StartSec < 5.0 {
			continue
		}
		dup := false
		for _, prev := range kept {
			if prev.Type == s.Type && segmentsOverlap(prev.StartSec, prev.EndSec, s.StartSec, s.EndSec) {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, s)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].StartSec != kept[j].StartSec {
			return kept[i].StartSec < kept[j].StartSec
		}
		return kept[i].EndSec < kept[j].EndSec
	})
	return kept
}

func segmentsOverlap(aStart, aEnd, bStart, bEnd float64) bool {
	return aStart < bEnd && bStart < aEnd
}

// FormatSegmentsForScript encodes segments as `op|3.22|93.22;ed|1417.13|1507.13` for the mpv Lua OSD script.
func FormatSegmentsForScript(segs []Segment) string {
	if len(segs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		if s.StartSec < 0 || s.EndSec-s.StartSec < 5.0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s|%.2f|%.2f", s.Type, s.StartSec, s.EndSec))
	}
	return strings.Join(parts, ";")
}
