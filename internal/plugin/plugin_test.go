package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func loadFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func startMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	masterM3U8 := loadFixture(t, "master.m3u8")

	mux := http.NewServeMux()
	var srv *httptest.Server

	mux.HandleFunc("/home", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(domain.PageResult[domain.MediaSummary]{
			Items:    []domain.MediaSummary{{ID: "m1", Title: "Public Film", MediaType: domain.MediaMovie, Year: 1925}},
			NextPage: "2",
		})
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		_ = json.NewEncoder(w).Encode(domain.PageResult[domain.MediaSummary]{
			Items:    []domain.MediaSummary{{ID: "m1", Title: "Result: " + q, MediaType: domain.MediaSeries}},
			NextPage: "",
		})
	})
	mux.HandleFunc("/details", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(domain.MediaDetails{
			ID:        r.URL.Query().Get("id"),
			Title:     "Public Film",
			MediaType: domain.MediaSeries,
			Year:      1925,
			Synopsis:  "Test synopsis",
		})
	})
	mux.HandleFunc("/episodes", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(domain.PageResult[domain.Episode]{
			Items: []domain.Episode{{EpisodeKey: "s01e01", Title: "Episode 1", SeasonNum: 1, EpisodeNum: 1}},
		})
	})
	mux.HandleFunc("/streams", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		ep := r.URL.Query().Get("ep")
		_ = json.NewEncoder(w).Encode([]domain.StreamSource{
			{
				URL:    fmt.Sprintf("%s/embed/good?id=%s&ep=%s", srv.URL, id, ep),
				Server: "GoodEmbed",
				Format: "embed",
			},
			{
				URL:    fmt.Sprintf("%s/embed/broken", srv.URL),
				Server: "BrokenEmbed",
				Format: "embed",
			},
		})
	})
	mux.HandleFunc("/embed/good", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `<html><body><div id="resolved-stream" data-src="%s/master.m3u8"></div></body></html>`, srv.URL)
	})
	mux.HandleFunc("/embed/broken", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	})
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(masterM3U8))
	})
	mux.HandleFunc("/forbidden", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	mux.HandleFunc("/malformed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{not valid json`))
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
			_, _ = w.Write([]byte(`{"items":[]}`))
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/redirect-private", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:9/secret", http.StatusFound)
	})

	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestSandboxRejectsUnsupportedAPIVersionAndMissingGlobals(t *testing.T) {
	_, err := CompileJSProvider("old.js", `plugin.register({ apiVersion: 99, id: "old", name: "Old" });`, SandboxOptions{})
	var pErr *domain.PluginError
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrUnsupportedAPI {
		t.Fatalf("expected UNSUPPORTED_API_VERSION, got %v", err)
	}

	// Verify Node globals like require/process do not exist in sandbox.
	_, err = CompileJSProvider("evil.js", `
		if (typeof require !== "undefined" || typeof process !== "undefined") {
			throw new Error("sandbox leaked node globals");
		}
		plugin.register({
			apiVersion: 1, id: "clean", name: "Clean", capabilities: {home: false},
			search(q,p){ return {items:[]}; },
			getDetails(id){ return {id:id, title:"T"}; },
			getEpisodes(id,p){ return {items:[{episodeKey:"main", title:"Movie"}]}; },
			getStreams(id,ep){ return []; }
		});
	`, SandboxOptions{})
	if err != nil {
		t.Fatalf("sandbox check failed: %v", err)
	}
}

func TestProviderContractErrorsTimeoutsAndSSRF(t *testing.T) {
	srv := startMockServer(t)
	src := fmt.Sprintf("globalThis.__MOCK_BASE_URL = %q;\n%s", srv.URL, loadFixture(t, "mock_provider.js"))

	// 1. Default allowPrivate=false must block 127.0.0.1 test server via Dialer.Control.
	guarded, err := CompileJSProvider("mock_provider.js", src, SandboxOptions{
		ExecTimeout:  2 * time.Second,
		HTTPTimeout:  1 * time.Second,
		AllowPrivate: false,
	})
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	_, err = guarded.Search(context.Background(), "hello", "1")
	if err == nil || !strings.Contains(err.Error(), "SSRF") {
		t.Fatalf("expected SSRF block error for 127.0.0.1, got %v", err)
	}

	// 2. allowPrivate=true permits test server and tests full flow + errors.
	prov, err := CompileJSProvider("mock_provider.js", src, SandboxOptions{
		ExecTimeout:  1500 * time.Millisecond,
		HTTPTimeout:  600 * time.Millisecond,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("compile allowPrivate failed: %v", err)
	}

	home, err := prov.GetHome(context.Background(), "1")
	if err != nil || len(home.Items) != 1 || home.NextPage != "2" {
		t.Fatalf("unexpected GetHome: %+v err=%v", home, err)
	}
	if len(prov.RecentLogs()) == 0 {
		t.Fatalf("expected console.log captured in RecentLogs")
	}

	// PluginError RATE_LIMITED on 403
	_, err = prov.Search(context.Background(), "forbidden", "1")
	var pErr *domain.PluginError
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrRateLimited {
		t.Fatalf("expected RATE_LIMITED, got %v", err)
	}

	// Malformed JSON -> PARSE_FAILED
	_, err = prov.Search(context.Background(), "malformed", "1")
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrParseFailed {
		t.Fatalf("expected PARSE_FAILED, got %v", err)
	}

	// Invalid JS return shape -> INVALID_RESPONSE
	_, err = prov.Search(context.Background(), "invalid-shape", "1")
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrInvalidResponse {
		t.Fatalf("expected INVALID_RESPONSE, got %v", err)
	}

	// Infinite loop interrupted by ctx
	_, err = prov.Search(context.Background(), "infinite", "1")
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrTimeout {
		t.Fatalf("expected TIMEOUT on infinite loop, got %v", err)
	}

	// Blocking http.get aborted by ctx deadline
	_, err = prov.Search(context.Background(), "slow-http", "1")
	if !errors.As(err, &pErr) || pErr.Code != domain.ErrTimeout {
		t.Fatalf("expected TIMEOUT on slow http, got %v", err)
	}

	// Parallel safety test (no data race across fresh VMs per call)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := prov.Search(context.Background(), fmt.Sprintf("q%d", idx), "1")
			if err != nil || len(res.Items) != 1 {
				t.Errorf("concurrent search %d failed: %+v err=%v", idx, res, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestResolveStreamsDropsBrokenEmbedsAndExpandsHLS(t *testing.T) {
	srv := startMockServer(t)
	provSrc := fmt.Sprintf("globalThis.__MOCK_BASE_URL = %q;\n%s", srv.URL, loadFixture(t, "mock_provider.js"))
	extSrc := loadFixture(t, "mock_extractor.js")

	mgr := NewManager(2*time.Second, 3*time.Second, 4, true)
	prov, err := CompileJSProvider("mock_provider.js", provSrc, SandboxOptions{
		ExecTimeout:  3 * time.Second,
		HTTPTimeout:  2 * time.Second,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("compile provider failed: %v", err)
	}
	mgr.RegisterProvider(prov)

	if _, err := mgr.extractors.AddJSExtractor(extSrc, true); err != nil {
		t.Fatalf("AddJSExtractor failed: %v", err)
	}

	streams, warnings, err := mgr.ResolveStreams(context.Background(), "mock-provider", "m1", "s01e01")
	if err != nil {
		t.Fatalf("ResolveStreams failed: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("expected 1 dropped embed warning, got %v", warnings)
	}
	if len(streams) != 3 {
		t.Fatalf("expected 3 expanded HLS streams (1080/720/480), got %d", len(streams))
	}
	if streams[0].Quality != 1080 || streams[1].Quality != 720 || streams[2].Quality != 480 {
		t.Fatalf("expected descending quality sort, got %+v", streams)
	}
	if len(streams[0].Subtitles) != 1 || streams[0].Subtitles[0].Lang != "en" {
		t.Fatalf("expected subtitle from master.m3u8, got %+v", streams[0].Subtitles)
	}
}

func TestLanguageFilterMatchingAndManagerList(t *testing.T) {
	if !MatchesLanguage("id", "") || !MatchesLanguage("en", "all") || !MatchesLanguage("id-ID", "id,multi") || MatchesLanguage("jp", "en,id") {
		t.Fatalf("unexpected MatchesLanguage behavior")
	}

	mgr := NewManager(time.Second, time.Second, 2, false)
	mgr.RegisterProvider(&stubLangProvider{id: "p-en", name: "English", lang: "en"})
	mgr.RegisterProvider(&stubLangProvider{id: "p-id", name: "Indo", lang: "id"})
	mgr.RegisterProvider(&stubLangProvider{id: "p-multi", name: "Stremio", lang: "multi"})

	if got := len(mgr.List()); got != 3 {
		t.Fatalf("expected 3 providers with empty filter, got %d", got)
	}
	mgr.SetLanguageFilter("id,multi")
	list := mgr.List()
	if len(list) != 2 || list[0].Manifest().ID != "p-id" || list[1].Manifest().ID != "p-multi" {
		t.Fatalf("unexpected filtered providers: %+v", list)
	}
	mgr.SetConcurrency(8)
}

type stubLangProvider struct {
	id, name, lang string
}

func (s *stubLangProvider) Manifest() domain.PluginManifest {
	return domain.PluginManifest{ID: s.id, Name: s.name, Lang: s.lang, APIVersion: 1}
}
func (s *stubLangProvider) GetHome(context.Context, string) (domain.PageResult[domain.MediaSummary], error) {
	return domain.PageResult[domain.MediaSummary]{}, nil
}
func (s *stubLangProvider) Search(context.Context, string, string) (domain.PageResult[domain.MediaSummary], error) {
	return domain.PageResult[domain.MediaSummary]{}, nil
}
func (s *stubLangProvider) GetDetails(context.Context, string) (domain.MediaDetails, error) {
	return domain.MediaDetails{}, nil
}
func (s *stubLangProvider) GetEpisodes(context.Context, string, string) (domain.PageResult[domain.Episode], error) {
	return domain.PageResult[domain.Episode]{}, nil
}
func (s *stubLangProvider) GetStreams(context.Context, string, string) ([]domain.StreamSource, error) {
	return nil, nil
}

func TestStremioStreamAudioLabelDetection(t *testing.T) {
	cases := []struct {
		entry stremioStreamEntry
		want  string
	}{
		{
			entry: stremioStreamEntry{
				Name:        "Torrentio\n1080p",
				Description: "Movie.2024.1080p.WEB-DL.Dual-Audio.mkv",
				InfoHash:    "0123456789abcdef0123456789abcdef01234567",
			},
			want: "Dual-Audio",
		},
		{
			entry: stremioStreamEntry{
				Name:        "AnimeAddon",
				Description: "1080p\nEnglish Dub - Server 1",
				URL:         "https://cdn.example/ep1-dub.m3u8",
			},
			want: "Dub:EN",
		},
		{
			entry: stremioStreamEntry{
				Name:        "AnimeAddon",
				Description: "720p\nIndo Dub",
				URL:         "https://cdn.example/ep1-id.mp4",
			},
			want: "Dub:ID",
		},
		{
			entry: stremioStreamEntry{
				Name:        "AnimeAddon",
				Description: "1080p\nSoftsub",
				URL:         "https://cdn.example/ep1-sub.m3u8",
			},
			want: "Sub",
		},
	}
	for i, tc := range cases {
		got := tc.entry.toStreamSource("Fallback")
		if got.Audio != tc.want {
			t.Fatalf("case %d: expected Audio=%q, got %q (%+v)", i, tc.want, got.Audio, got)
		}
	}
}

func TestMaybeExpandHLSKeepsMasterForDemuxedAudio(t *testing.T) {
	master := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",LANGUAGE="jpn",NAME="Native",DEFAULT=YES,AUTOSELECT=YES,URI="audio.m3u8"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",LANGUAGE="en",NAME="English",URI="subs/en.vtt"
#EXT-X-STREAM-INF:BANDWIDTH=5184000,RESOLUTION=1920x1080,AUDIO="audio",CODECS="avc1.64001f,mp4a.40.2"
video-1080.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=1024000,RESOLUTION=854x480,AUDIO="audio",CODECS="avc1.64001f,mp4a.40.2"
video-480.m3u8
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(master))
	}))
	defer srv.Close()

	reg := NewExtractorRegistry(2*time.Second, 2*time.Second, true)
	masterURL := srv.URL + "/master.m3u8"
	streams, warnings := reg.ResolveStreams(context.Background(), []domain.StreamSource{
		{
			URL:    masterURL,
			Server: "4Animo HD-1 (Sub)",
			Format: "hls",
			Audio:  "Sub",
		},
	})
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", warnings)
	}
	if len(streams) != 1 {
		t.Fatalf("expected 1 stream keeping master URL for demuxed audio, got %d (%+v)", len(streams), streams)
	}
	got := streams[0]
	if got.URL != masterURL {
		t.Fatalf("expected master URL %q to be preserved, got %q", masterURL, got.URL)
	}
	if got.Quality != 1080 || got.QualityLabel != "1080p" {
		t.Fatalf("expected highest variant quality 1080/1080p, got %d/%q", got.Quality, got.QualityLabel)
	}
	if got.Audio != "Sub" {
		t.Fatalf("expected Audio=%q, got %q", "Sub", got.Audio)
	}
	if len(got.Subtitles) != 1 || got.Subtitles[0].Lang != "en" || got.Subtitles[0].URL != srv.URL+"/subs/en.vtt" {
		t.Fatalf("expected parsed subtitle track, got %+v", got.Subtitles)
	}
}

func TestHTTPBridgeBodyBase64RoundTrip(t *testing.T) {
	wantReq := []byte{0x00, 0x80, 0xff, 0xfe, 0x7f, 0x01}
	wantResp := []byte{0x01, 0x7f, 0xfe, 0xff, 0x80, 0x00}
	var gotReq []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		gotReq = buf.Bytes()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wantResp)
	}))
	defer srv.Close()

	jsSrc := fmt.Sprintf(`
plugin.register({
	apiVersion: 1,
	id: "b64-test",
	name: "Base64 Test",
	version: "1.0.0",
	lang: "en",
	categories: ["movie"],
	capabilities: { home: false },
	search: function() { return { items: [], nextPage: "" }; },
	getDetails: function(id) { return { id: id, title: "T", mediaType: "movie" }; },
	getEpisodes: function() { return { items: [], nextPage: "" }; },
	getStreams: function() {
		var res = http.post(%q, {
			bodyBase64: %q
		});
		return [{ url: "https://example.com/" + res.bodyBase64(), format: "mp4", quality: 1080 }];
	}
});`, srv.URL, base64.RawURLEncoding.EncodeToString(wantReq))

	p, err := CompileJSProvider("b64-test.js", jsSrc, SandboxOptions{
		ExecTimeout:  3 * time.Second,
		HTTPTimeout:  3 * time.Second,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("CompileJSProvider failed: %v", err)
	}
	streams, err := p.GetStreams(context.Background(), "1", "1")
	if err != nil {
		t.Fatalf("GetStreams failed: %v", err)
	}
	if !bytes.Equal(gotReq, wantReq) {
		t.Fatalf("server received %x, want %x", gotReq, wantReq)
	}
	wantURL := "https://example.com/" + base64.StdEncoding.EncodeToString(wantResp)
	if len(streams) != 1 || streams[0].URL != wantURL {
		t.Fatalf("got streams %+v, want URL %q", streams, wantURL)
	}
}

func TestJSProviderHardsubFlagAndSetCookiesBridge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "XSRF-TOKEN=abc123; Path=/")
		w.Header().Add("Set-Cookie", "kurama_session=xyz789; Path=/")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	jsSrc := fmt.Sprintf(`
plugin.register({
	apiVersion: 1,
	id: "hardsub-cookie-test",
	name: "Hardsub Cookie Test",
	version: "1.0.0",
	lang: "id",
	categories: ["anime"],
	capabilities: { home: false },
	search: function() { return { items: [], nextPage: "" }; },
	getDetails: function(id) { return { id: id, title: "T", mediaType: "anime" }; },
	getEpisodes: function() { return { items: [], nextPage: "" }; },
	getStreams: function() {
		var res = http.get(%q);
		var cookies = res.setCookies || [];
		return [{
			url: "https://cdn.example/hardsub.mp4",
			format: "mp4",
			quality: 1080,
			hardsub: true,
			server: "Cookies:" + cookies.length
		}];
	}
});`, srv.URL)

	p, err := CompileJSProvider("hardsub-cookie-test.js", jsSrc, SandboxOptions{
		ExecTimeout:  3 * time.Second,
		HTTPTimeout:  3 * time.Second,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("CompileJSProvider failed: %v", err)
	}
	streams, err := p.GetStreams(context.Background(), "1", "1")
	if err != nil {
		t.Fatalf("GetStreams failed: %v", err)
	}
	if len(streams) != 1 || !streams[0].Hardsub || streams[0].Server != "Cookies:2" {
		t.Fatalf("unexpected hardsub/setCookies stream result: %+v", streams)
	}
}
