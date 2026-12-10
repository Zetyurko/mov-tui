package subtitles

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/plugin"
)

func TestAggregatorMergesMultipleVariantsPerLangAndRanksPreferred(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/subtitles/series/tt0944947:1:2.json":
			_, _ = w.Write([]byte(`{"subtitles":[
				{"id":"id-webdl","url":"https://s.example/os-id-web.srt","lang":"ind"},
				{"id":"id-bluray","url":"https://s.example/os-id-br.srt","lang":"ind"},
				{"id":"es-sub","url":"https://s.example/os-es.srt","lang":"spa"}
			]}`))
		case r.URL.Path == "/search":
			_, _ = w.Write([]byte(`[
				{"id":"w1","url":"https://s.example/w-id.srt","language":"id","media":"Show.S01E02.1080p.WEB-DL","source":"opensub"},
				{"id":"w2","url":"https://s.example/w-en.srt","language":"en","media":"Show.S01E02.BluRay","isHearingImpaired":true,"source":"subdl"}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := srv.Client()
	mgr := NewManagerWithSources(
		t.TempDir(),
		client,
		3*time.Second,
		&OpenSubtitlesV3Source{BaseURL: srv.URL, Client: client},
		&WyzieSource{BaseURL: srv.URL, Client: client},
	)

	res := mgr.Aggregate(context.Background(), Query{
		IMDbID:         "tt0944947",
		Title:          "Game of Thrones",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     2,
		PreferredLangs: []string{"id", "en"},
	}, []domain.SubtitleTrack{
		{URL: "https://cdn.example/stream-en.vtt", Lang: "en", Label: "Stream English"},
	}, nil)

	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected aggregator warnings: %v", res.Warnings)
	}
	if len(res.Tracks) != 6 {
		t.Fatalf("expected 6 combined tracks (preserving multiple Indonesian options), got %d: %+v", len(res.Tracks), res.Tracks)
	}
	// First 3 should all be Indonesian ("id"), sorted before English ("en"), with Spanish ("es") last.
	for i := 0; i < 3; i++ {
		if res.Tracks[i].Lang != "id" {
			t.Fatalf("expected index %d to be 'id', got %+v", i, res.Tracks[i])
		}
	}
	if res.Tracks[3].Source != "Stream" || res.Tracks[3].Lang != "en" {
		t.Fatalf("expected stream English before remote English, got %+v", res.Tracks[3])
	}
	if !strings.Contains(res.Tracks[4].Label, "[HI]") || res.Tracks[4].Source != "Wyzie/subdl" {
		t.Fatalf("expected Wyzie HI label & source, got %+v", res.Tracks[4])
	}
	if res.Tracks[5].Lang != "es" {
		t.Fatalf("expected Spanish last, got %+v", res.Tracks[5])
	}
}

func TestPrepareFileDownloadsExtractsZipAndCaches(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("Movie.2024.ID.ass")
	if err != nil {
		t.Fatalf("zip create failed: %v", err)
	}
	_, _ = f.Write([]byte("[Script Info]\nTitle: Test\n"))
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close failed: %v", err)
	}

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Referer") != "https://subhost.example/" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_, _ = w.Write(zipBuf.Bytes())
	}))
	defer srv.Close()

	mgr := NewManagerWithSources(t.TempDir(), srv.Client(), 3*time.Second)
	tr := domain.SubtitleTrack{
		URL:     srv.URL + "/download/123",
		Lang:    "id",
		Headers: map[string]string{"Referer": "https://subhost.example/"},
	}

	p1, err := mgr.PrepareFile(context.Background(), tr)
	if err != nil {
		t.Fatalf("PrepareFile failed: %v", err)
	}
	if !strings.HasSuffix(p1, ".ass") {
		t.Fatalf("expected extracted .ass extension, got %q", p1)
	}
	raw, err := os.ReadFile(p1)
	if err != nil || !strings.Contains(string(raw), "[Script Info]") {
		t.Fatalf("unexpected extracted content: %q err=%v", string(raw), err)
	}

	// Second call must hit local cache without HTTP request.
	p2, err := mgr.PrepareFile(context.Background(), tr)
	if err != nil || p2 != p1 || hits != 1 {
		t.Fatalf("expected cache hit on second PrepareFile call: p2=%q hits=%d err=%v", p2, hits, err)
	}
}

func TestAggregateHandlesStremioSubtitleAddonAndBrokenSourceGracefully(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subtitles/movie/tt0133093.json":
			_, _ = w.Write([]byte(`{"subtitles":[{"id":"AddonID","url":"https://s.example/addon-id.srt","lang":"id"}]}`))
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	sp, err := plugin.NewStremioProvider(plugin.StremioManifest{
		ID:        "sub.addon",
		Name:      "Sub Addon",
		Version:   "1.0.0",
		Types:     []string{"movie"},
		Resources: []plugin.StremioResource{{Name: "subtitles"}},
	}, srv.URL+"/manifest.json", 3*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider failed: %v", err)
	}

	broken := &WyzieSource{BaseURL: srv.URL, Client: srv.Client()}
	mgr := NewManagerWithSources(t.TempDir(), srv.Client(), 3*time.Second, broken)

	res := mgr.Aggregate(context.Background(), Query{
		IMDbID:         "tt0133093",
		Title:          "The Matrix",
		MediaType:      domain.MediaMovie,
		PreferredLangs: []string{"id"},
	}, nil, []plugin.StremioSubtitleFetcher{sp})

	if len(res.Tracks) != 1 || res.Tracks[0].Source != "Sub Addon" {
		t.Fatalf("expected Stremio subtitle addon track despite broken peer, got %+v", res.Tracks)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("expected 1 warning from broken peer, got %v", res.Warnings)
	}
}

func TestAggregateResolvesMissingIMDbIDViaCinemetaAndUsesSubtitleFileName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog/series/top/search=Frieren.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt22248376","imdb_id":"tt22248376","type":"series","name":"Frieren: Beyond Journey's End"}]}`))
		case "/subtitles/series/tt22248376:1:1.json":
			_, _ = w.Write([]byte(`{"subtitles":[{"id":"1952160592","url":"https://s.example/frieren-id.srt","lang":"ind","subtitleFileName":"Frieren.S01E01.ID.srt"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := srv.Client()
	mgr := NewManagerWithSources(
		t.TempDir(),
		client,
		3*time.Second,
		&OpenSubtitlesV3Source{BaseURL: srv.URL, Client: client},
	)
	mgr.SetIMDbResolverBaseURL(srv.URL)

	res := mgr.Aggregate(context.Background(), Query{
		Title:          "Frieren",
		MediaType:      domain.MediaAnime,
		SeasonNum:      0,
		EpisodeNum:     1,
		PreferredLangs: []string{"id", "en"},
	}, nil, nil)

	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}
	if len(res.Tracks) != 1 {
		t.Fatalf("expected 1 resolved subtitle track, got %d: %+v", len(res.Tracks), res.Tracks)
	}
	if res.Tracks[0].Lang != "id" || res.Tracks[0].Label != "Frieren.S01E01.ID.srt" {
		t.Fatalf("unexpected track metadata: %+v", res.Tracks[0])
	}
}

func TestWyzieUnauthorizedSkipsWithoutWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	wyzie := &WyzieSource{BaseURL: srv.URL, Client: srv.Client()}
	mgr := NewManagerWithSources(t.TempDir(), srv.Client(), 3*time.Second, wyzie)

	res := mgr.Aggregate(context.Background(), Query{
		IMDbID:         "tt0133093",
		Title:          "The Matrix",
		MediaType:      domain.MediaMovie,
		PreferredLangs: []string{"id"},
	}, nil, nil)

	if len(res.Tracks) != 0 {
		t.Fatalf("expected 0 tracks on 401, got %+v", res.Tracks)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected HTTP 401 on Wyzie to skip silently without warnings, got %v", res.Warnings)
	}
}

func TestOpenSubtitlesPlusSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/id|en/ai-translated=true|from=all|auto-adjustment=true/subtitles/series/tt0903747:1:1.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"subtitles":[
			{"id":"s1","url":"https://subs.example/1.vtt","lang":"ind","lang_code":"id","title":"Breaking.Bad.S01E01.ID"},
			{"id":"s2","url":"https://subs.example/2.vtt","lang":"eng","lang_code":"en","title":"Breaking.Bad.S01E01.EN"}
		]}`))
	}))
	defer srv.Close()

	src := &OpenSubtitlesPlusSource{BaseURL: srv.URL, Client: srv.Client()}
	tracks, err := src.Search(context.Background(), Query{
		IMDbID:         "tt0903747",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     1,
		PreferredLangs: []string{"id", "ind", "en", "eng"},
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(tracks) != 2 || tracks[0].Lang != "id" || tracks[0].Label != "Breaking.Bad.S01E01.ID" {
		t.Fatalf("unexpected tracks: %+v", tracks)
	}
}

func TestOpenSubtitlesRestSourceAndGzipPrepareFile(t *testing.T) {
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte("1\n00:00:01,000 --> 00:00:03,000\nHalo dunia\n"))
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/episode-1/imdbid-0903747/season-1/sublanguageid-ind":
			if r.Header.Get("User-Agent") != "TemporaryUserAgent" {
				http.Error(w, "bad ua", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`[{"SubFileName":"BB.S01E01.ID.srt","SubDownloadLink":"` + srvURL + `/dl/1959234519.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"1441"}]`))
		case "/dl/1959234519.gz":
			_, _ = w.Write(gzBuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	src := &OpenSubtitlesRestSource{BaseURL: srv.URL, Client: srv.Client()}
	mgr := NewManagerWithSources(t.TempDir(), srv.Client(), 3*time.Second, src)
	tracks, err := src.Search(context.Background(), Query{
		IMDbID:         "tt0903747",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     1,
		PreferredLangs: []string{"id"},
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Lang != "id" {
		t.Fatalf("unexpected REST tracks: %+v", tracks)
	}
	localPath, err := mgr.PrepareFile(context.Background(), tracks[0])
	if err != nil {
		t.Fatalf("PrepareFile gzip failed: %v", err)
	}
	if !strings.HasSuffix(localPath, ".srt") {
		t.Fatalf("expected .srt extension after gunzip, got %s", localPath)
	}
	raw, err := os.ReadFile(localPath)
	if err != nil || !strings.Contains(string(raw), "Halo dunia") {
		t.Fatalf("unexpected gunzipped subtitle content: %q (%v)", string(raw), err)
	}
}

func TestNormalizeLangAliases(t *testing.T) {
	cases := map[string]string{
		"in_id":            "id",
		"ind":              "id",
		"Bahasa Indonesia": "id",
		"pob":              "pt",
	}
	for in, want := range cases {
		if got := NormalizeLang(in); got != want {
			t.Fatalf("NormalizeLang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrimaryLangAndEnglishFallback(t *testing.T) {
	if got := PrimaryLang(nil); got != "en" {
		t.Fatalf("PrimaryLang(nil) = %q, want en", got)
	}
	if got := PrimaryLang([]string{"en", "eng"}); got != "en" {
		t.Fatalf("PrimaryLang([en eng]) = %q, want en", got)
	}
	if got := PrimaryLang([]string{"id", "ind", "en", "eng"}); got != "id" {
		t.Fatalf("PrimaryLang([id ind en eng]) = %q, want id", got)
	}
	if got := PrimaryLang([]string{"ja", "jpn", "en", "eng"}); got != "ja" {
		t.Fatalf("PrimaryLang([ja jpn en eng]) = %q, want ja", got)
	}

	tracksWithBoth := []domain.SubtitleTrack{
		{URL: "https://sub.example/id.srt", Lang: "id", Label: "Indo"},
		{URL: "https://sub.example/en.srt", Lang: "en", Label: "English"},
	}
	idCurated := CurateTracksForPreferred(tracksWithBoth, []string{"id", "ind", "en", "eng"})
	if len(idCurated) != 1 || idCurated[0].Lang != "id" {
		t.Fatalf("expected only id track when id exists, got %+v", idCurated)
	}

	tracksEnOnly := []domain.SubtitleTrack{
		{URL: "https://sub.example/en.srt", Lang: "en", Label: "English"},
		{URL: "https://sub.example/fr.srt", Lang: "fr", Label: "French"},
	}
	idFallback := CurateTracksForPreferred(tracksEnOnly, []string{"id", "ind", "en", "eng"})
	if len(idFallback) != 1 || idFallback[0].Lang != "en" {
		t.Fatalf("expected non-English primary to fall back to English, got %+v", idFallback)
	}

	enCurated := CurateTracksForPreferred(tracksWithBoth, []string{"en", "eng"})
	if len(enCurated) != 1 || enCurated[0].Lang != "en" {
		t.Fatalf("expected English primary to keep only en track, got %+v", enCurated)
	}

	tracksIdOnly := []domain.SubtitleTrack{
		{URL: "https://sub.example/id.srt", Lang: "id", Label: "Indo"},
		{URL: "https://sub.example/fr.srt", Lang: "fr", Label: "French"},
	}
	enNoIdFallback := CurateTracksForPreferred(tracksIdOnly, []string{"en", "eng"})
	if len(enNoIdFallback) != 2 {
		t.Fatalf("expected English primary not to fall back specifically to id, got %+v", enNoIdFallback)
	}
}

func TestLiveIndonesianSubtitlesSmoke(t *testing.T) {
	if os.Getenv("MOV_TUI_LIVE_AGG") == "" {
		t.Skip("set MOV_TUI_LIVE_AGG=1 to run live subtitle smoke test")
	}
	mgr := NewManager(t.TempDir(), 12*time.Second, false, []string{"opensubtitles-plus", "opensubtitles-rest", "opensubtitles-v3"})
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name string
		q    Query
	}{
		{
			name: "Breaking Bad S01E01",
			q:    Query{IMDbID: "tt0903747", Title: "Breaking Bad", MediaType: domain.MediaSeries, SeasonNum: 1, EpisodeNum: 1, PreferredLangs: []string{"id", "en"}},
		},
		{
			name: "Oppenheimer",
			q:    Query{IMDbID: "tt15398776", Title: "Oppenheimer", MediaType: domain.MediaMovie, PreferredLangs: []string{"id", "en"}},
		},
	} {
		res := mgr.Aggregate(ctx, tc.q, nil, nil)
		var idTrack *domain.SubtitleTrack
		for i := range res.Tracks {
			if NormalizeLang(res.Tracks[i].Lang) == "id" {
				idTrack = &res.Tracks[i]
				break
			}
		}
		if idTrack == nil {
			t.Fatalf("%s: expected at least 1 Indonesian subtitle, got %d tracks (warnings=%v)", tc.name, len(res.Tracks), res.Warnings)
		}
		lp, err := mgr.PrepareFile(ctx, *idTrack)
		if err != nil {
			t.Fatalf("%s: PrepareFile(%s) failed: %v", tc.name, idTrack.URL, err)
		}
		info, err := os.Stat(lp)
		if err != nil || info.Size() == 0 {
			t.Fatalf("%s: prepared file %s invalid: err=%v", tc.name, lp, err)
		}
		t.Logf("%s: total=%d, picked=%s (%s) -> %s (%d bytes)", tc.name, len(res.Tracks), idTrack.Label, idTrack.Source, lp, info.Size())
	}
}
