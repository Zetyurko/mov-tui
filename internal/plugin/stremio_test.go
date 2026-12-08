package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestStremioProviderCatalogMetaStreamAndSubtitles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/catalog/movie/top.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt0133093","type":"movie","name":"The Matrix","releaseInfo":"1999","poster":"https://img/m.jpg"}]}`))
		case "/catalog/movie/top/skip=1.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt0234215","type":"movie","name":"The Matrix Reloaded","releaseInfo":"2003"}]}`))
		case "/catalog/series/top/search=matrix.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt999","type":"series","name":"Matrix Series","year":2021}]}`))
		case "/meta/series/tt999.json":
			_, _ = w.Write([]byte(`{"meta":{"id":"tt999","imdb_id":"tt999","type":"series","name":"Matrix Series","year":2021,"description":"Sci-fi show","genres":["Sci-Fi"],"videos":[{"id":"tt999:1:2","title":"Episode Two","season":1,"episode":2}]}}`))
		case "/stream/series/tt999:1:2.json":
			_, _ = w.Write([]byte(`{"streams":[
				{"infoHash":"deadbeef","name":"P2P"},
				{"name":"Addon\n1080p","title":"Show.S01E02.1080p.WEB-DL.mkv","url":"https://cdn.example.com/e2.mp4","behaviorHints":{"proxyHeaders":{"request":{"Referer":"https://addon.example/"}}},"subtitles":[{"id":"s1","url":"https://sub.example.com/id.srt","lang":"id"}]}
			]}`))
		case "/subtitles/series/tt999:1:2.json":
			_, _ = w.Write([]byte(`{"subtitles":[{"id":"OpenSub-ID-WEB","url":"https://sub.example.com/os-id.srt","lang":"ind"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifestJSON := []byte(`{
		"id": "com.example.addon",
		"name": "Example Stremio",
		"version": "1.2.3",
		"types": ["movie", "series"],
		"resources": ["catalog", {"name": "meta", "types": ["movie", "series"]}, "stream", "subtitles"],
		"catalogs": [
			{"type": "movie", "id": "top", "extra": [{"name": "skip"}]},
			{"type": "series", "id": "top", "extra": [{"name": "search", "isRequired": true}]}
		]
	}`)
	mf, ok := LooksLikeStremioManifest(manifestJSON)
	if !ok {
		t.Fatalf("expected manifest to be recognized as Stremio manifest")
	}

	prov, err := NewStremioProvider(mf, srv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider failed: %v", err)
	}
	if !prov.Manifest().Capabilities.Home || !prov.Manifest().Capabilities.Subtitles {
		t.Fatalf("unexpected capabilities: %+v", prov.Manifest().Capabilities)
	}

	ctx := context.Background()
	home1, err := prov.GetHome(ctx, "1")
	if err != nil || len(home1.Items) != 1 || home1.Items[0].Title != "The Matrix" || home1.Items[0].Year != 1999 || home1.NextPage != "skip:1" {
		t.Fatalf("unexpected GetHome page 1: items=%+v next=%q err=%v", home1.Items, home1.NextPage, err)
	}
	home2, err := prov.GetHome(ctx, home1.NextPage)
	if err != nil || len(home2.Items) != 1 || home2.Items[0].Title != "The Matrix Reloaded" {
		t.Fatalf("unexpected GetHome page 2: items=%+v err=%v", home2.Items, err)
	}

	sr, err := prov.Search(ctx, "matrix", "1")
	if err != nil || len(sr.Items) != 1 || sr.Items[0].ID != "series|tt999" {
		t.Fatalf("unexpected Search result: items=%+v err=%v", sr.Items, err)
	}

	det, err := prov.GetDetails(ctx, sr.Items[0].ID)
	if err != nil || det.IMDbID != "tt999" || det.Title != "Matrix Series" {
		t.Fatalf("unexpected GetDetails: det=%+v err=%v", det, err)
	}
	eps, err := prov.GetEpisodes(ctx, sr.Items[0].ID, "1")
	if err != nil || len(eps.Items) != 1 || eps.Items[0].EpisodeKey != "tt999:1:2" {
		t.Fatalf("unexpected GetEpisodes: eps=%+v err=%v", eps.Items, err)
	}

	streams, err := prov.GetStreams(ctx, sr.Items[0].ID, eps.Items[0].EpisodeKey)
	if err != nil || len(streams) != 1 || streams[0].Quality != 1080 || streams[0].Headers["Referer"] != "https://addon.example/" || len(streams[0].Subtitles) != 1 {
		t.Fatalf("unexpected GetStreams: streams=%+v err=%v", streams, err)
	}

	subs, err := prov.FetchSubtitles(ctx, "series", "tt999:1:2")
	if err != nil || len(subs) != 1 || subs[0].Lang != "ind" || !strings.Contains(subs[0].Source, "Example Stremio") {
		t.Fatalf("unexpected FetchSubtitles: subs=%+v err=%v", subs, err)
	}
}

func TestStremioLegacyManifestExtraAndStringYears(t *testing.T) {
	manifestJSON := []byte("\xef\xbb\xbf" + `{
		"id": "org.legacy.stremio",
		"name": "Legacy Addon",
		"version": "0.9.0",
		"types": ["movie", "series"],
		"resources": ["catalog", "meta", "stream"],
		"catalogs": [
			{"type": "movie", "id": "popular", "extra": ["search", "skip"]},
			{"type": "series", "id": "tv", "extraSupported": ["search"], "extraRequired": ["search"]}
		]
	}`)
	mf, ok := LooksLikeStremioManifest(manifestJSON)
	if !ok {
		t.Fatalf("expected legacy manifest with string extra + BOM to be recognized")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog/movie/popular.json":
			_, _ = w.Write([]byte(`{"metas":[{"id":"tt0001","type":"movie","name":"String Year Movie","year":"2022-2024"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prov, err := NewStremioProvider(mf, srv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider failed: %v", err)
	}
	home, err := prov.GetHome(context.Background(), "1")
	if err != nil || len(home.Items) != 1 || home.Items[0].Year != 2022 {
		t.Fatalf("expected parsed year 2022 from string range, got items=%+v err=%v", home.Items, err)
	}

	cands := CandidateStremioManifestURLs("stremio://addon.example.com/opt=1/configure")
	if len(cands) != 2 || cands[1] != "https://addon.example.com/opt=1/manifest.json" {
		t.Fatalf("unexpected candidate URLs: %v", cands)
	}
}

func TestResolveStreamsRoutesFromCatalogAddonToStreamAddons(t *testing.T) {
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer catSrv.Close()

	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream/movie/tt0137523.json":
			_, _ = w.Write([]byte(`{"streams":[{"name":"StreamAddon 1080p","url":"https://cdn.example.com/fightclub.mp4"}]}`))
		case "/stream/series/tt0944947:1:2.json":
			_, _ = w.Write([]byte(`{"streams":[{"name":"StreamAddon 720p","url":"https://cdn.example.com/s01e02.mp4"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer streamSrv.Close()

	catProv, err := NewStremioProvider(StremioManifest{
		ID:        "com.example.cinemeta",
		Name:      "Cinemeta Test",
		Version:   "1.0.0",
		Types:     []string{"movie", "series"},
		Resources: []StremioResource{{Name: "catalog"}, {Name: "meta"}},
		Catalogs:  []StremioCatalog{{Type: "movie", ID: "top"}},
	}, catSrv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(catalog) failed: %v", err)
	}

	mgr := NewManager(5*time.Second, 5*time.Second, 4, true)
	mgr.RegisterProvider(catProv)

	ctx := context.Background()
	// 1. Catalog-only addon alone returns an actionable guidance error instead of bare "addon does not support streams".
	_, _, err = mgr.ResolveStreamsForMedia(ctx, catProv.Manifest().ID, domain.MediaDetails{
		ProviderID: catProv.Manifest().ID,
		ID:         "movie|tt0137523",
		IMDbID:     "tt0137523",
		MediaType:  domain.MediaMovie,
	}, domain.Episode{EpisodeKey: "tt0137523"})
	if err == nil || !strings.Contains(err.Error(), "katalog/metadata") {
		t.Fatalf("expected catalog-only guidance error when no stream addon is active, got %v", err)
	}

	// 2. Register stream-only addon; catalog addon automatically routes streams across to it.
	streamProv, err := NewStremioProvider(StremioManifest{
		ID:         "com.example.streams",
		Name:       "Stream Addon",
		Version:    "1.0.0",
		Types:      []string{"movie", "series"},
		Resources:  []StremioResource{{Name: "stream"}},
		IDPrefixes: []string{"tt"},
	}, streamSrv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(stream) failed: %v", err)
	}
	mgr.RegisterProvider(streamProv)

	// Movie routed via IMDbID even if catalog uses non-IMDb ID (tmdb:550).
	streams, _, err := mgr.ResolveStreamsForMedia(ctx, catProv.Manifest().ID, domain.MediaDetails{
		ProviderID: catProv.Manifest().ID,
		ID:         "movie|tmdb:550",
		IMDbID:     "tt0137523",
		MediaType:  domain.MediaMovie,
	}, domain.Episode{EpisodeKey: "tmdb:550"})
	if err != nil || len(streams) != 1 || streams[0].Quality != 1080 {
		t.Fatalf("expected routed movie stream via IMDbID, got streams=%+v err=%v", streams, err)
	}

	// Series episode routed via tt...:season:episode.
	epStreams, _, err := mgr.ResolveStreamsForMedia(ctx, catProv.Manifest().ID, domain.MediaDetails{
		ProviderID: catProv.Manifest().ID,
		ID:         "series|tt0944947",
		IMDbID:     "tt0944947",
		MediaType:  domain.MediaSeries,
	}, domain.Episode{EpisodeKey: "tt0944947:1:2", SeasonNum: 1, EpisodeNum: 2})
	if err != nil || len(epStreams) != 1 || epStreams[0].Quality != 720 {
		t.Fatalf("expected routed series stream, got streams=%+v err=%v", epStreams, err)
	}
}

func TestStremioTorrentInfoHashAndMagnetStreams(t *testing.T) {
	validHash := "0123456789abcdef0123456789abcdef01234567"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream/movie/tt0133093.json":
			_, _ = w.Write([]byte(`{"streams":[
				{"infoHash":"deadbeef","name":"Broken"},
				{"infoHash":"` + validHash + `","fileIdx":0,"name":"Torrentio\n1080p","title":"The.Matrix.1999.1080p.mkv","sources":["tracker:udp://tracker.opentrackr.org:1337/announce"],"behaviorHints":{"filename":"The.Matrix.1999.1080p.mkv"}},
				{"name":"Magnet Direct 720p","url":"magnet:?xt=urn:btih:` + validHash + `&dn=Matrix"}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prov, err := NewStremioProvider(StremioManifest{
		ID:        "com.example.torrent",
		Name:      "Torrent Addon",
		Version:   "1.0.0",
		Types:     []string{"movie"},
		Resources: []StremioResource{{Name: "stream"}},
	}, srv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider failed: %v", err)
	}

	streams, err := prov.GetStreams(context.Background(), "movie|tt0133093", "tt0133093")
	if err != nil {
		t.Fatalf("GetStreams failed: %v", err)
	}
	if len(streams) != 2 {
		t.Fatalf("expected 2 valid torrent/magnet streams (ignoring invalid deadbeef), got %+v", streams)
	}
	s0 := streams[0]
	if s0.Format != "torrent" || s0.InfoHash != validHash || s0.FileIdx == nil || *s0.FileIdx != 0 || s0.Quality != 1080 {
		t.Fatalf("unexpected infoHash stream: %+v", s0)
	}
	if len(s0.Trackers) != 1 || s0.Trackers[0] != "udp://tracker.opentrackr.org:1337/announce" {
		t.Fatalf("expected tracker parsed from sources, got %+v", s0.Trackers)
	}
	if !strings.HasPrefix(s0.URL, "magnet:?xt=urn:btih:"+validHash) {
		t.Fatalf("expected synthesized magnet URI, got %q", s0.URL)
	}
	if streams[1].Format != "torrent" || streams[1].Quality != 720 {
		t.Fatalf("unexpected direct magnet stream: %+v", streams[1])
	}
}

func TestStremioSeasonOrderingAndSpecialRouting(t *testing.T) {
	var requestedPaths []string
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meta/series/tt999.json":
			_, _ = w.Write([]byte(`{"meta":{"id":"tt999","imdb_id":"tt999","type":"series","name":"Test Anime","videos":[
				{"id":"tt999:0:1","name":"Mini Anime Vol 1","season":0,"episode":1},
				{"id":"tt999:2:1","name":"Season 2 Ep 1","season":2,"episode":1},
				{"id":"tt999:1:1","name":"Real Episode 1","season":1,"episode":1}
			]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer catSrv.Close()

	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		switch r.URL.Path {
		case "/stream/series/tt999:0:1.json":
			_, _ = w.Write([]byte(`{"streams":[{"name":"Special Stream","url":"https://cdn.example.com/special.mp4"}]}`))
		case "/stream/series/tt999:1:1.json":
			_, _ = w.Write([]byte(`{"streams":[{"name":"S01E01 Stream","url":"https://cdn.example.com/s01e01.mp4"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer streamSrv.Close()

	catProv, err := NewStremioProvider(StremioManifest{
		ID:        "com.example.cinemeta.order",
		Name:      "Cinemeta",
		Version:   "1.0.0",
		Types:     []string{"series"},
		Resources: []StremioResource{{Name: "meta"}},
	}, catSrv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(cat) failed: %v", err)
	}
	streamProv, err := NewStremioProvider(StremioManifest{
		ID:        "com.example.stream.order",
		Name:      "StreamAddon",
		Version:   "1.0.0",
		Types:     []string{"series"},
		Resources: []StremioResource{{Name: "stream"}},
	}, streamSrv.URL+"/manifest.json", 5*time.Second, true)
	if err != nil {
		t.Fatalf("NewStremioProvider(stream) failed: %v", err)
	}

	ctx := context.Background()
	eps, err := catProv.GetEpisodes(ctx, "series|tt999", "1")
	if err != nil {
		t.Fatalf("GetEpisodes failed: %v", err)
	}
	if len(eps.Items) != 3 {
		t.Fatalf("expected 3 episodes, got %d", len(eps.Items))
	}
	// Regular seasons (S01, S02) MUST precede Season 0 Specials.
	if eps.Items[0].EpisodeKey != "tt999:1:1" || eps.Items[1].EpisodeKey != "tt999:2:1" || eps.Items[2].EpisodeKey != "tt999:0:1" {
		t.Fatalf("unexpected episode order: %+v", eps.Items)
	}

	mgr := NewManager(5*time.Second, 5*time.Second, 4, true)
	mgr.RegisterProvider(catProv)
	mgr.RegisterProvider(streamProv)

	det := domain.MediaDetails{
		ProviderID: catProv.Manifest().ID,
		ID:         "series|tt999",
		IMDbID:     "tt999",
		MediaType:  domain.MediaSeries,
	}
	// Clicking Special (Season 0 Ep 1) must route to tt999:0:1, NOT tt999:1:1!
	spStreams, _, err := mgr.ResolveStreamsForMedia(ctx, catProv.Manifest().ID, det, eps.Items[2])
	if err != nil || len(spStreams) != 1 || spStreams[0].URL != "https://cdn.example.com/special.mp4" {
		t.Fatalf("expected special stream, got streams=%+v err=%v paths=%v", spStreams, err, requestedPaths)
	}
	// Clicking S01E01 must route to tt999:1:1.
	s1Streams, _, err := mgr.ResolveStreamsForMedia(ctx, catProv.Manifest().ID, det, eps.Items[0])
	if err != nil || len(s1Streams) != 1 || s1Streams[0].URL != "https://cdn.example.com/s01e01.mp4" {
		t.Fatalf("expected s01e01 stream, got streams=%+v err=%v paths=%v", s1Streams, err, requestedPaths)
	}
}

func TestDetectStremioAudioAndPaywallFilter(t *testing.T) {
	cases := map[string]string{
		"Torrentio 1080p Oppenheimer 2023 PT-BR Dublado BluDV":                 "Dub:PT",
		"🇲🇽 720p - MPV Player Audio Latino [FREE]":                             "Dub:ES",
		"Torrentio 4k Rutracker 🇬🇧 / 🇷🇺 / 🇺🇦":                                  "Dual-Audio",
		"Torrentio 4k MULTi VFF 2160p 🇫🇷":                                      "Dual-Audio",
		"Torrentio 4k It Eng x265-NAHOM 🇬🇧 / 🇮🇹":                               "Dual-Audio",
		"🌐 1080p - MPV Player Original Audio [FREE TRIAL]":                     "",
		"Torrentio 1080p Oppenheimer.2023.1080p.BluRay.x264-SPARKS ⚙️ 1337x": "",
	}
	for input, want := range cases {
		if got := detectStremioAudioLabel(input); got != want {
			t.Fatalf("detectStremioAudioLabel(%q) = %q, want %q", input, got, want)
		}
	}

	if !isStremioPaywallTeaser(stremioStreamEntry{Name: "🔒 4K/1080p", Description: "16 Premium Streams Available"}) {
		t.Fatalf("expected paywall teaser to be filtered")
	}
	if isStremioPaywallTeaser(stremioStreamEntry{Name: "🌐 1080p", Description: "Original Audio [FREE TRIAL]"}) {
		t.Fatalf("expected free stream not to be filtered")
	}

	det := (stremioMetaDetail{
		ID:        "tt10919420",
		MovieDBID: flexInt(93405),
		Type:      "series",
		Name:      "Squid Game",
		Country:   "South Korea",
	}).toMediaDetails("com.linvo.cinemeta", "series", "tt10919420")
	if det.TMDBID != 93405 || det.OriginalLang != "ko" {
		t.Fatalf("expected TMDBID=93405 & OriginalLang=ko, got %+v", det)
	}
}

func TestParseStremioSeeders(t *testing.T) {
	cases := []struct {
		entry stremioStreamEntry
		want  int
	}{
		{
			entry: stremioStreamEntry{
				Name:        "Torrentio\n1080p",
				Description: "Fight Club (1999) 1080p BrRip x264 - YIFY\n👤 671 💾 1.85 GB ⚙️ ThePirateBay",
				InfoHash:    "0123456789abcdef0123456789abcdef01234567",
			},
			want: 671,
		},
		{
			entry: stremioStreamEntry{
				Name:        "Peerflix 1080p",
				Description: "Release 👥 42 • 1.9 GB",
				InfoHash:    "0123456789abcdef0123456789abcdef01234567",
			},
			want: 42,
		},
		{
			entry: stremioStreamEntry{
				Name:        "Addon",
				Description: "Release 🌱 15 Seeders: 15",
				InfoHash:    "0123456789abcdef0123456789abcdef01234567",
			},
			want: 15,
		},
		{
			entry: stremioStreamEntry{
				Name:        "Direct",
				Description: "1080p MP4",
				URL:         "https://cdn.example/v.mp4",
			},
			want: 0,
		},
	}
	for i, tc := range cases {
		got := tc.entry.toStreamSource("Fallback")
		if got.Seeders != tc.want {
			t.Fatalf("case %d: expected Seeders=%d, got %d (%+v)", i, tc.want, got.Seeders, got)
		}
	}
}
