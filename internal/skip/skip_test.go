package skip

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestClientAniSkipAndMALResolution(t *testing.T) {
	var anilistHits atomic.Int32
	anilistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anilistHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"Page": map[string]any{
					"media": []map[string]any{{"idMal": 52991}},
				},
			},
		})
	}))
	defer anilistSrv.Close()

	aniskipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/skip-times/52991/1" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"found": true,
			"results": [
				{"interval": {"startTime": 1417.135, "endTime": 1507.135}, "skipType": "ed"},
				{"interval": {"startTime": 3.221, "endTime": 93.221}, "skipType": "op"},
				{"interval": {"startTime": 10.0, "endTime": 12.0}, "skipType": "recap"}
			]
		}`))
	}))
	defer aniskipSrv.Close()

	introSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"intro": {"start_sec": 4.0, "end_sec": 92.0},
			"recap": {"start_sec": 95.0, "end_sec": 120.0}
		}`))
	}))
	defer introSrv.Close()

	c := NewClientWithEndpoints(3*time.Second, aniskipSrv.URL, introSrv.URL, anilistSrv.URL)
	segs := c.Fetch(context.Background(), Query{
		Title:      "Sousou no Frieren",
		MediaType:  domain.MediaAnime,
		IMDbID:     "tt22248376",
		SeasonNum:  1,
		EpisodeNum: 1,
	})
	if len(segs) != 3 {
		t.Fatalf("expected 3 segments (op from AniSkip, recap from IntroDB, ed from AniSkip), got %+v", segs)
	}
	// Overlapping "op" from IntroDB must be deduplicated in favor of AniSkip, and short 2s recap filtered out.
	if segs[0].Type != SegmentOpening || segs[0].Source != "AniSkip" {
		t.Fatalf("expected first segment op from AniSkip, got %+v", segs[0])
	}
	if segs[1].Type != SegmentRecap || segs[1].Source != "IntroDB" {
		t.Fatalf("expected second segment recap from IntroDB, got %+v", segs[1])
	}
	if segs[2].Type != SegmentEnding || segs[2].Source != "AniSkip" {
		t.Fatalf("expected third segment ed from AniSkip, got %+v", segs[2])
	}

	// Second lookup for same title uses cached MAL ID without hitting AniList again.
	_ = c.Fetch(context.Background(), Query{
		Title:      "Sousou no Frieren",
		MediaType:  domain.MediaAnime,
		EpisodeNum: 1,
	})
	if got := anilistHits.Load(); got != 1 {
		t.Fatalf("expected cached MAL ID after first lookup, got %d AniList requests", got)
	}

	encoded := FormatSegmentsForScript(segs)
	want := "op|3.22|93.22;recap|95.00|120.00;ed|1417.13|1507.13"
	if encoded != want {
		t.Fatalf("unexpected encoded segments: got %q, want %q", encoded, want)
	}
}

func TestClientIntroDBSeries(t *testing.T) {
	introSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("imdb_id") != "tt0903747" || r.URL.Query().Get("season") != "2" || r.URL.Query().Get("episode") != "3" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"intro": {"start_sec": 12.5, "end_sec": 70.0},
			"outro": {"start_sec": 2650.0, "end_sec": 2740.0}
		}`))
	}))
	defer introSrv.Close()

	c := NewClientWithEndpoints(3*time.Second, "", introSrv.URL, "")
	segs := c.Fetch(context.Background(), Query{
		Title:      "Breaking Bad",
		MediaType:  domain.MediaSeries,
		IMDbID:     "tt0903747",
		SeasonNum:  2,
		EpisodeNum: 3,
	})
	if len(segs) != 2 || segs[0].Type != SegmentOpening || segs[1].Type != SegmentEnding {
		t.Fatalf("expected IntroDB op+ed segments, got %+v", segs)
	}
}
