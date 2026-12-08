package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

type stubAggTarget struct {
	manifest     domain.PluginManifest
	delay        time.Duration
	searchItems  []domain.MediaSummary
	episodes     []domain.Episode
	streams      []domain.StreamSource
	err          error
	searchCalls  atomic.Int32
	episodeCalls atomic.Int32
	streamCalls  atomic.Int32
	lastMediaID  string
	lastEpKey    string
	mu           sync.Mutex
}

func (s *stubAggTarget) Manifest() domain.PluginManifest { return s.manifest }
func (s *stubAggTarget) GetHome(context.Context, string) (domain.PageResult[domain.MediaSummary], error) {
	return domain.PageResult[domain.MediaSummary]{}, nil
}
func (s *stubAggTarget) Search(ctx context.Context, _ string, _ string) (domain.PageResult[domain.MediaSummary], error) {
	s.searchCalls.Add(1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return domain.PageResult[domain.MediaSummary]{}, ctx.Err()
		}
	}
	if s.err != nil {
		return domain.PageResult[domain.MediaSummary]{}, s.err
	}
	return domain.PageResult[domain.MediaSummary]{Items: s.searchItems}, nil
}
func (s *stubAggTarget) GetDetails(context.Context, string) (domain.MediaDetails, error) {
	return domain.MediaDetails{}, nil
}
func (s *stubAggTarget) GetEpisodes(_ context.Context, _ string, _ string) (domain.PageResult[domain.Episode], error) {
	s.episodeCalls.Add(1)
	return domain.PageResult[domain.Episode]{Items: s.episodes}, nil
}
func (s *stubAggTarget) GetStreams(ctx context.Context, mediaID, epKey string) ([]domain.StreamSource, error) {
	s.streamCalls.Add(1)
	s.mu.Lock()
	s.lastMediaID = mediaID
	s.lastEpKey = epKey
	s.mu.Unlock()
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	return append([]domain.StreamSource(nil), s.streams...), nil
}

func TestAnimeAggregatorMetadataAndEpisodes(t *testing.T) {
	anilistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Query, "Media(id:") {
			_, _ = w.Write([]byte(`{
				"data": {
					"Media": {
						"id": 154587,
						"idMal": 52991,
						"title": { "romaji": "Sousou no Frieren", "english": "Frieren: Beyond Journey's End", "native": "葬送のフリーレン" },
						"synonyms": ["Frieren at the Funeral"],
						"seasonYear": 2023,
						"episodes": 3,
						"description": "Elf mage.<br><i>Journey</i> &amp; memories.",
						"genres": ["Adventure", "Fantasy"],
						"coverImage": { "extraLarge": "https://img.example/frieren.jpg" }
					}
				}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"data": {
				"Page": {
					"pageInfo": { "hasNextPage": false },
					"media": [{
						"id": 154587,
						"title": { "romaji": "Sousou no Frieren", "english": "Frieren: Beyond Journey's End", "native": "葬送のフリーレン" },
						"synonyms": ["Frieren at the Funeral"],
						"seasonYear": 2023,
						"coverImage": { "large": "https://img.example/frieren_sm.jpg" }
					}]
				}
			}
		}`))
	}))
	defer anilistSrv.Close()

	anizipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"mappings": { "imdb_id": "tt22248376", "mal_id": 52991 },
			"episodes": {
				"1": { "episode": "1", "title": { "en": "The Journey's End" } },
				"2": { "episode": "2", "title": { "en": "It Didn't Have to Be Magic..." } }
			}
		}`))
	}))
	defer anizipSrv.Close()

	agg := NewAnimeAggregatorWithEndpoints(5*time.Second, anilistSrv.URL, anizipSrv.URL)
	ctx := context.Background()

	home, err := agg.GetHome(ctx, "1")
	if err != nil || len(home.Items) != 1 || home.Items[0].ID != "154587" {
		t.Fatalf("unexpected GetHome result: items=%+v err=%v", home.Items, err)
	}
	alts := agg.AltTitles("154587")
	if len(alts) < 3 {
		t.Fatalf("expected cached altTitles, got %v", alts)
	}

	det, err := agg.GetDetails(ctx, "154587")
	if err != nil {
		t.Fatalf("GetDetails failed: %v", err)
	}
	if det.IMDbID != "tt22248376" || det.MALID != 52991 || strings.Contains(det.Synopsis, "<br>") || !strings.Contains(det.Synopsis, "Journey & memories.") {
		t.Fatalf("unexpected details: %+v", det)
	}

	eps, err := agg.GetEpisodes(ctx, "154587", "1")
	if err != nil || len(eps.Items) != 3 {
		t.Fatalf("unexpected episodes: %+v err=%v", eps.Items, err)
	}
	if eps.Items[0].Title != "Episode 1 - The Journey's End" || eps.Items[2].Title != "Episode 3" {
		t.Fatalf("unexpected episode titles: %+v", eps.Items)
	}
}

func TestScoreTitleMatch(t *testing.T) {
	queries := []string{"Frieren: Beyond Journey's End", "Sousou no Frieren"}
	if sc := scoreTitleMatch(queries, 2023, domain.MediaSummary{Title: "Sousou no Frieren", Year: 2023}); sc < 0.99 {
		t.Fatalf("expected exact Romaji match >=0.99, got %.2f", sc)
	}
	if sc := scoreTitleMatch([]string{"Jujutsu Kaisen"}, 2020, domain.MediaSummary{Title: "Jujutsu Kaisen Season 2", Year: 2023}); sc >= 0.60 {
		t.Fatalf("expected Season 2 mismatch to score < 0.60, got %.2f", sc)
	}
	if sc := scoreTitleMatch([]string{"Demon Slayer"}, 2019, domain.MediaSummary{Title: "Demon Slayer Movie: Mugen Train", Year: 2020}); sc >= 0.60 {
		t.Fatalf("expected Movie mismatch to score < 0.60, got %.2f", sc)
	}
}

func TestResolveStreamsProgressiveFanOutAndCache(t *testing.T) {
	pm := NewManager(2*time.Second, 2*time.Second, 4, false)

	// 1. Direct AniList ID fast plugin (4Animo)
	direct := &stubAggTarget{
		manifest: domain.PluginManifest{
			APIVersion: domain.CurrentPluginAPIVersion,
			ID:         "animo",
			Name:       "4Animo (Soft-Sub)",
			Categories: []string{"anime"},
		},
		delay: 15 * time.Millisecond,
		streams: []domain.StreamSource{
			{URL: "https://cdn.example/animo.m3u8", Format: "hls", Quality: 1080, QualityLabel: "1080p", Server: "HD-1"},
		},
	}

	// 2. Search-matched plugin (AniKage) using Romaji alt title
	searchBased := &stubAggTarget{
		manifest: domain.PluginManifest{
			APIVersion: domain.CurrentPluginAPIVersion,
			ID:         "anikage",
			Name:       "AniKage (Multi-Sub)",
			Categories: []string{"anime"},
		},
		delay: 50 * time.Millisecond,
		searchItems: []domain.MediaSummary{
			{ID: "slug-frieren", Title: "Sousou no Frieren", Year: 2023, MediaType: domain.MediaAnime},
		},
		episodes: []domain.Episode{
			{EpisodeKey: "1", EpisodeNum: 1, SeasonNum: 1, Title: "Ep 1"},
			{EpisodeKey: "2", EpisodeNum: 2, SeasonNum: 1, Title: "Ep 2"},
		},
		streams: []domain.StreamSource{
			{URL: "https://cdn.example/kage.m3u8", Format: "hls", Quality: 1080, QualityLabel: "1080p", Server: "Rai Sub"},
		},
	}

	// 3. Failing plugin (must not block others)
	failing := &stubAggTarget{
		manifest: domain.PluginManifest{
			APIVersion: domain.CurrentPluginAPIVersion,
			ID:         "broken-anime",
			Name:       "BrokenAnime",
			Categories: []string{"anime"},
		},
		err: errors.New("upstream 503"),
	}

	// 4. Non-anime plugin (must NOT be queried by Anime Aggregator)
	movieOnly := &stubAggTarget{
		manifest: domain.PluginManifest{
			APIVersion: domain.CurrentPluginAPIVersion,
			ID:         "movie-only",
			Name:       "MovieOnly",
			Categories: []string{"movie"},
		},
		streams: []domain.StreamSource{{URL: "https://cdn.example/movie.mp4", Format: "mp4"}},
	}

	pm.RegisterProvider(direct)
	pm.RegisterProvider(searchBased)
	pm.RegisterProvider(failing)
	pm.RegisterProvider(movieOnly)
	pm.SyncBuiltinAggregators(2 * time.Second)

	// Verify aggregator appears first in Manager.List().
	listed := pm.List()
	if len(listed) == 0 || listed[0].Manifest().ID != animeAggID {
		t.Fatalf("expected %q first in Manager.List(), got %v", animeAggID, listed)
	}
	agg := listed[0].(*AnimeAggregator)
	agg.cacheAltTitles("154587", "Frieren: Beyond Journey's End", "Sousou no Frieren")

	det := domain.MediaDetails{ID: "154587", Title: "Frieren: Beyond Journey's End", Year: 2023, MediaType: domain.MediaAnime}
	ep1 := domain.Episode{EpisodeKey: "1", EpisodeNum: 1, SeasonNum: 1, Title: "Episode 1"}

	var mu sync.Mutex
	var events []StreamProgressEvent
	streams, warnings, err := pm.ResolveStreamsProgressive(context.Background(), animeAggID, det, ep1, func(ev StreamProgressEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("ResolveStreamsProgressive failed: %v", err)
	}
	if len(streams) != 2 {
		t.Fatalf("expected 2 streams (4Animo + AniKage), got %d (%+v)", len(streams), streams)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "BrokenAnime") {
		t.Fatalf("expected 1 warning for BrokenAnime, got %v", warnings)
	}
	if movieOnly.searchCalls.Load() != 0 || movieOnly.streamCalls.Load() != 0 {
		t.Fatalf("expected movie-only plugin not to be called by anime aggregator")
	}
	var gotAnimoTag, gotKageTag bool
	for _, s := range streams {
		if s.Server == "[4Animo] HD-1" {
			gotAnimoTag = true
		}
		if s.Server == "[AniKage] Rai Sub" {
			gotKageTag = true
		}
	}
	if !gotAnimoTag || !gotKageTag {
		t.Fatalf("expected [4Animo] and [AniKage] server tags, got %+v", streams)
	}
	mu.Lock()
	lastEv := events[len(events)-1]
	mu.Unlock()
	if !lastEv.Done || lastEv.Total != 3 || lastEv.Completed != 3 {
		t.Fatalf("expected final Done event 3/3, got %+v", lastEv)
	}

	// Second episode must reuse match cache for searchBased (no additional Search/GetEpisodes calls).
	prevSearch := searchBased.searchCalls.Load()
	prevEps := searchBased.episodeCalls.Load()
	ep2 := domain.Episode{EpisodeKey: "2", EpisodeNum: 2, SeasonNum: 1, Title: "Episode 2"}
	_, _, err = pm.ResolveStreamsProgressive(context.Background(), animeAggID, det, ep2, nil)
	if err != nil {
		t.Fatalf("second episode ResolveStreamsProgressive failed: %v", err)
	}
	if searchBased.searchCalls.Load() != prevSearch || searchBased.episodeCalls.Load() != prevEps {
		t.Fatalf("expected ep2 to hit match cache; search=%d->%d eps=%d->%d", prevSearch, searchBased.searchCalls.Load(), prevEps, searchBased.episodeCalls.Load())
	}
	searchBased.mu.Lock()
	if searchBased.lastMediaID != "slug-frieren" || searchBased.lastEpKey != "2" {
		t.Fatalf("unexpected cached target call: media=%q ep=%q", searchBased.lastMediaID, searchBased.lastEpKey)
	}
	searchBased.mu.Unlock()

	// ResolveStreamsForMedia must also route AggregateProvider through ResolveStreamsProgressive.
	directAggStreams, directWarnings, err := pm.ResolveStreamsForMedia(context.Background(), animeAggID, det, ep1)
	if err != nil {
		t.Fatalf("ResolveStreamsForMedia on AnimeAggregator failed: %v", err)
	}
	if len(directAggStreams) != 2 {
		t.Fatalf("expected 2 streams from ResolveStreamsForMedia on AnimeAggregator, got %d (warnings=%v)", len(directAggStreams), directWarnings)
	}
}

func TestLiveAnimeAggregatorSmoke(t *testing.T) {
	if os.Getenv("MOV_TUI_LIVE_AGG") != "1" {
		t.Skip("set MOV_TUI_LIVE_AGG=1 to run live aggregator smoke test")
	}
	localDir := `C:\Users\ADVAN\AppData\Local\mov-tui\plugins\local`
	files, err := filepath.Glob(filepath.Join(localDir, "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no local plugins found in %s: err=%v", localDir, err)
	}

	pm := NewManager(12*time.Second, 20*time.Second, 6, false)
	for _, f := range files {
		if _, err := pm.LoadPluginFile(f, SandboxOptions{
			ExecTimeout: 20 * time.Second,
			HTTPTimeout: 12 * time.Second,
		}); err != nil {
			t.Logf("skip plugin %s: %v", filepath.Base(f), err)
		}
	}
	pm.SyncBuiltinAggregators(12 * time.Second)
	if !pm.IsAggregator(animeAggID) {
		t.Fatalf("expected %q to be registered", animeAggID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	agg, _ := pm.Get(animeAggID)
	searchRes, err := agg.Search(ctx, "Frieren", "1")
	if err != nil || len(searchRes.Items) == 0 {
		t.Fatalf("AnimeAggregator Search failed: err=%v items=%d", err, len(searchRes.Items))
	}
	target := searchRes.Items[0]
	t.Logf("Picked AniList item: %s (ID=%s, Year=%d)", target.Title, target.ID, target.Year)

	det, err := agg.GetDetails(ctx, target.ID)
	if err != nil {
		t.Fatalf("AnimeAggregator GetDetails failed: %v", err)
	}
	eps, err := agg.GetEpisodes(ctx, target.ID, "1")
	if err != nil || len(eps.Items) == 0 {
		t.Fatalf("AnimeAggregator GetEpisodes failed: err=%v", err)
	}
	t.Logf("Details IMDb=%s, Episodes=%d, FirstEp=%s", det.IMDbID, len(eps.Items), eps.Items[0].Title)

	start := time.Now()
	streams, warnings, err := pm.ResolveStreamsProgressive(ctx, animeAggID, det, eps.Items[0], func(ev StreamProgressEvent) {
		if !ev.Done && ev.Total > 0 {
			t.Logf("[%s] %d/%d (%s): %d streams, err=%v", time.Since(start).Round(time.Millisecond), ev.Completed, ev.Total, ev.ProviderName, len(ev.Streams), ev.Err)
		}
	})
	t.Logf("Total streams=%d, warnings=%v, err=%v", len(streams), warnings, err)
	if len(streams) == 0 {
		t.Fatalf("expected at least 1 stream from live anime plugins")
	}
}

func TestMediaAggregatorSearchDetailsEpisodesAndFanOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog/movie/top.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt15398776","type":"movie","name":"Oppenheimer","year":2023}]}`))
		case "/catalog/series/top.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt0903747","type":"series","name":"Breaking Bad","releaseInfo":"2008-2013"}]}`))
		case "/catalog/movie/top/search=Breaking Bad.json":
			_, _ = w.Write([]byte(`{"metas":[]}`))
		case "/catalog/series/top/search=Breaking Bad.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt0903747","type":"series","name":"Breaking Bad","releaseInfo":"2008-2013"}]}`))
		case "/meta/series/tt0903747.json":
			_, _ = w.Write([]byte(`{"meta":{
				"id":"tt0903747","imdb_id":"tt0903747","moviedb_id":1396,"type":"series","name":"Breaking Bad",
				"country":"United States","releaseInfo":"2008-2013",
				"videos":[
					{"id":"tt0903747:0:1","title":"Mini Clip","season":0,"episode":1},
					{"id":"tt0903747:1:1","title":"Pilot","season":1,"episode":1}
				]
			}}`))
		case "/stream/series/tt0903747:1:1.json":
			_, _ = w.Write([]byte(`{"streams":[{"name":"Torrentio\n1080p","description":"Breaking.Bad.S01E01.1080p","url":"https://cdn.example/bb.mp4"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	pm := NewManager(5*time.Second, 10*time.Second, 4, true)
	mediaAgg := NewMediaAggregatorWithEndpoint(5*time.Second, srv.URL)
	pm.RegisterProvider(mediaAgg)

	// Catalog-only Stremio addon (like Cinemeta) must be skipped by stream fan-out.
	catOnly, err := NewStremioProvider(StremioManifest{
		ID:        "com.linvo.cinemeta.test",
		Name:      "Cinemeta",
		Version:   "1.0.0",
		Types:     []string{"movie", "series"},
		Resources: []StremioResource{{Name: "catalog"}, {Name: "meta"}},
	}, srv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(catOnly) failed: %v", err)
	}
	pm.RegisterProvider(catOnly)

	// Stream Stremio addon (like Torrentio).
	streamAddon, err := NewStremioProvider(StremioManifest{
		ID:        "com.stremio.torrentio.test",
		Name:      "Torrentio",
		Version:   "1.0.0",
		Types:     []string{"movie", "series"},
		Resources: []StremioResource{{Name: "stream", Types: []string{"movie", "series"}, IDPrefixes: []string{"tt"}}},
	}, srv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(streamAddon) failed: %v", err)
	}
	pm.RegisterProvider(streamAddon)

	// Direct TMDB-ID JS-style provider ("vidlink").
	vl := &stubAggTarget{
		manifest: domain.PluginManifest{ID: "vidlink", Name: "VidLink", Categories: []string{"movie", "series", "drama"}},
		streams:  []domain.StreamSource{{URL: "https://cdn.example/vl-1080.mp4", Quality: 1080, Server: "VidLink"}},
	}
	pm.RegisterProvider(vl)

	ctx := context.Background()
	home, err := mediaAgg.GetHome(ctx, "1")
	if err != nil || len(home.Items) != 2 {
		t.Fatalf("MediaAggregator GetHome failed: items=%d err=%v", len(home.Items), err)
	}
	search, err := mediaAgg.Search(ctx, "Breaking Bad", "1")
	if err != nil || len(search.Items) != 1 || search.Items[0].ID != "series|tt0903747" {
		t.Fatalf("MediaAggregator Search failed: items=%+v err=%v", search.Items, err)
	}
	det, err := mediaAgg.GetDetails(ctx, search.Items[0].ID)
	if err != nil || det.TMDBID != 1396 || det.OriginalLang != "en" {
		t.Fatalf("MediaAggregator GetDetails unexpected: %+v err=%v", det, err)
	}
	eps, err := mediaAgg.GetEpisodes(ctx, search.Items[0].ID, "1")
	if err != nil || len(eps.Items) != 2 || eps.Items[0].SeasonNum != 1 || !strings.HasPrefix(eps.Items[1].Title, "[Special]") {
		t.Fatalf("MediaAggregator GetEpisodes unexpected: %+v err=%v", eps.Items, err)
	}

	var events []StreamProgressEvent
	all, warnings, err := pm.ResolveStreamsProgressive(ctx, mediaAggID, det, eps.Items[0], func(ev StreamProgressEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("ResolveStreamsProgressive failed: %v (warnings=%v)", err, warnings)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 streams (Torrentio + VidLink), got %d: %+v (warnings=%v)", len(all), all, warnings)
	}
	vl.mu.Lock()
	gotID, gotEp := vl.lastMediaID, vl.lastEpKey
	vl.mu.Unlock()
	if gotID != "tv:1396" || gotEp != "1:1" {
		t.Fatalf("expected direct TMDB fast-path tv:1396 ep 1:1, got id=%q ep=%q", gotID, gotEp)
	}
	for _, ev := range events {
		if ev.ProviderID == "com.linvo.cinemeta.test" {
			t.Fatalf("catalog-only Stremio addon should have been skipped in fan-out")
		}
	}
}

func TestLiveMediaAggregatorSmoke(t *testing.T) {
	if os.Getenv("MOV_TUI_LIVE_AGG") == "" {
		t.Skip("set MOV_TUI_LIVE_AGG=1 to run live network smoke test")
	}
	localDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "mov-tui", "plugins", "local")
	installedDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "mov-tui", "plugins", "installed")
	pm := NewManager(12*time.Second, 20*time.Second, 6, false)
	if entries, err := os.ReadDir(localDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".js") {
				if _, err := pm.LoadPluginFile(filepath.Join(localDir, e.Name()), SandboxOptions{ExecTimeout: 20 * time.Second, HTTPTimeout: 12 * time.Second}); err != nil {
					t.Logf("load local %s warning: %v", e.Name(), err)
				}
			}
		}
	}
	if entries, err := os.ReadDir(installedDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".stremio.json") {
				raw, err := os.ReadFile(filepath.Join(installedDir, e.Name()))
				if err != nil {
					continue
				}
				var mf StremioManifest
				if json.Unmarshal(raw, &mf) != nil {
					continue
				}
				srcURL := ""
				switch mf.ID {
				case "com.linvo.cinemeta":
					srcURL = "https://v3-cinemeta.strem.io/manifest.json"
				case "com.stremio.torrentio.addon":
					srcURL = "https://torrentio.strem.fun/manifest.json"
				case "com.notorrent.addon":
					srcURL = "https://addon.notorrent2.workers.dev/manifest.json"
				}
				if srcURL != "" {
					if sp, err := NewStremioProvider(mf, srcURL, 12*time.Second, false); err == nil {
						pm.RegisterProvider(sp)
					}
				}
			}
		}
	}
	pm.SyncBuiltinAggregators(12 * time.Second)
	agg, ok := pm.Get(mediaAggID)
	if !ok {
		t.Fatalf("expected %s to be registered", mediaAggID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	sr, err := agg.Search(ctx, "Breaking Bad", "1")
	if err != nil || len(sr.Items) == 0 {
		t.Fatalf("Search Breaking Bad failed: err=%v items=%d", err, len(sr.Items))
	}
	det, err := agg.GetDetails(ctx, sr.Items[0].ID)
	if err != nil {
		t.Fatalf("GetDetails failed: %v", err)
	}
	eps, err := agg.GetEpisodes(ctx, sr.Items[0].ID, "1")
	if err != nil || len(eps.Items) == 0 {
		t.Fatalf("GetEpisodes failed: %v", err)
	}
	t.Logf("Picked %s (IMDb=%s, TMDB=%d, OrigLang=%s, FirstEp=%s)", det.Title, det.IMDbID, det.TMDBID, det.OriginalLang, eps.Items[0].Title)

	start := time.Now()
	streams, warnings, err := pm.ResolveStreamsProgressive(ctx, mediaAggID, det, eps.Items[0], func(ev StreamProgressEvent) {
		if !ev.Done && ev.Total > 0 {
			t.Logf("[%s] %d/%d (%s): %d streams, err=%v", time.Since(start).Round(time.Millisecond), ev.Completed, ev.Total, ev.ProviderName, len(ev.Streams), ev.Err)
		}
	})
	t.Logf("Total streams=%d, warnings=%v, err=%v", len(streams), warnings, err)
	if len(streams) == 0 {
		t.Fatalf("expected at least 1 stream from live media aggregator")
	}
}

func TestDirectIDProviderRouting(t *testing.T) {
	if !usesDirectAniListID("megaplay") {
		t.Fatalf("expected usesDirectAniListID(\"megaplay\") == true")
	}
	if !usesDirectTMDBID("cinejoy") {
		t.Fatalf("expected usesDirectTMDBID(\"cinejoy\") == true")
	}
	if !usesDirectTMDBID("meowtv") {
		t.Fatalf("expected usesDirectTMDBID(\"meowtv\") == true")
	}
	for _, id := range []string{"yts", "eztv", "knaben", "apibay", "torrentscsv"} {
		if !usesDirectMediaMeta(id) {
			t.Fatalf("expected usesDirectMediaMeta(%q) == true", id)
		}
	}
	movieDet := domain.MediaDetails{ID: "movie|tt0137523", IMDbID: "tt0137523", Title: "Fight Club", Year: 1999, MediaType: domain.MediaMovie}
	seriesDet := domain.MediaDetails{ID: "series|tt0903747", IMDbID: "tt0903747", Title: "Breaking Bad", Year: 2008, MediaType: domain.MediaSeries}
	ep := domain.Episode{EpisodeKey: "tt0903747:2:3", SeasonNum: 2, EpisodeNum: 3}

	if mid, epk, ok, skip := formatDirectMediaMetaTarget("yts", movieDet, domain.Episode{}); !ok || skip || mid != "agg|movie|tt0137523|1999|Fight Club" || epk != "main" {
		t.Fatalf("unexpected yts movie target: mid=%q epk=%q ok=%v skip=%v", mid, epk, ok, skip)
	}
	if _, _, _, skip := formatDirectMediaMetaTarget("yts", seriesDet, ep); !skip {
		t.Fatalf("expected yts to skip series media")
	}
	if _, _, _, skip := formatDirectMediaMetaTarget("eztv", movieDet, domain.Episode{}); !skip {
		t.Fatalf("expected eztv to skip movie media")
	}
	if mid, epk, ok, skip := formatDirectMediaMetaTarget("knaben", seriesDet, ep); !ok || skip || mid != "agg|series|tt0903747|2008|Breaking Bad" || epk != "2:3" {
		t.Fatalf("unexpected knaben series target: mid=%q epk=%q ok=%v skip=%v", mid, epk, ok, skip)
	}
}
