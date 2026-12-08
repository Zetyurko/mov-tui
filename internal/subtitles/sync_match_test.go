package subtitles

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestComputeOSDBHashAndHTTPVideoHash(t *testing.T) {
	data := make([]byte, 200*1024)
	for i := range data {
		data[i] = byte((i*31 + 7) & 0xff)
	}
	directHash, err := ComputeOSDBHash(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("ComputeOSDBHash error: %v", err)
	}
	if len(directHash) != 16 {
		t.Fatalf("expected 16-char hash, got %q", directHash)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		parts := strings.Split(rng, "-")
		if len(parts) != 2 {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
	}))
	defer srv.Close()

	httpHash, size, err := ComputeHTTPVideoHash(context.Background(), srv.Client(), srv.URL+"/video.mkv", 0)
	if err != nil {
		t.Fatalf("ComputeHTTPVideoHash error: %v", err)
	}
	if size != int64(len(data)) {
		t.Fatalf("expected size %d, got %d", len(data), size)
	}
	if httpHash != directHash {
		t.Fatalf("hash mismatch: http=%q direct=%q", httpHash, directHash)
	}
}

func TestSortTracksForStreamReleaseAndHashMatching(t *testing.T) {
	hint := StreamHint{
		FileName: "Breaking.Bad.S01E01.1080p.BluRay.x264-REWARD.mkv",
		Server:   "[Torrentio] 1080p • BluRay",
	}
	tracks := []domain.SubtitleTrack{
		{URL: "https://s/hdtv", Lang: "id", Label: "Breaking.Bad.S01E01.HDTV.XviD-XOR.srt", Downloads: 5000},
		{URL: "https://s/web", Lang: "id", Label: "Breaking.Bad.S01E01.1080p.NF.WEB-DL-NTb.srt", Downloads: 3000},
		{URL: "https://s/bd-other", Lang: "id", Label: "Breaking.Bad.S01E01.720p.BluRay.x264-DEMAND.srt", Downloads: 100},
		{URL: "https://s/bd-exact", Lang: "id", Label: "Breaking.Bad.S01E01.1080p.BluRay.x264-REWARD.srt", Downloads: 50},
		{URL: "https://s/hash", Lang: "id", Label: "Generic.srt", HashMatched: true, Downloads: 10},
	}

	SortTracksForStream(tracks, []string{"id", "en"}, hint)

	gotOrder := []string{tracks[0].URL, tracks[1].URL, tracks[2].URL, tracks[3].URL, tracks[4].URL}
	wantOrder := []string{"https://s/hash", "https://s/bd-exact", "https://s/bd-other", "https://s/web", "https://s/hdtv"}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("order mismatch at %d: got %v, want %v", i, gotOrder, wantOrder)
		}
	}
	if tracks[1].MatchScore < HighConfidenceMatchScore {
		t.Fatalf("expected exact release match score >= %d, got %d", HighConfidenceMatchScore, tracks[1].MatchScore)
	}
}

func TestOpenSubtitlesRestHashEndpoint(t *testing.T) {
	var seenHashReq bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/search/moviebytesize-123456789/moviehash-0123456789abcdef/sublanguageid-ind") {
			seenHashReq = true
			_, _ = w.Write([]byte(`[{"SubFileName":"Exact.Match.ID.srt","SubDownloadLink":"https://dl/exact.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"12","MovieHash":"0123456789abcdef"}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	src := &OpenSubtitlesRestSource{BaseURL: srv.URL, Client: srv.Client()}
	tracks, err := src.Search(context.Background(), Query{
		IMDbID:         "tt0903747",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     1,
		PreferredLangs: []string{"id"},
		FileSize:       123456789,
		VideoHash:      "0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if !seenHashReq {
		t.Fatalf("expected hash lookup request to OpenSubtitlesRestSource")
	}
	if len(tracks) != 1 || !tracks[0].HashMatched {
		t.Fatalf("expected 1 HashMatched track, got %+v", tracks)
	}
}

func TestShiftSubtitleContentSRTAndVTT(t *testing.T) {
	srt := "1\n00:00:02,000 --> 00:00:04,500\nHalo\n\n2\n00:01:00,000 --> 00:01:02,000\nDunia\n"
	shifted, n := ShiftSubtitleContent(srt, 2500)
	if n != 2 {
		t.Fatalf("expected 2 cues shifted, got %d", n)
	}
	if !strings.Contains(shifted, "00:00:04,500 --> 00:00:07,000") || !strings.Contains(shifted, "00:01:02,500 --> 00:01:04,500") {
		t.Fatalf("unexpected shifted SRT:\n%s", shifted)
	}

	vtt := "WEBVTT\n\n00:01.000 --> 00:03.000\nEarly\n"
	shiftedVTT, n2 := ShiftSubtitleContent(vtt, -2000)
	if n2 != 1 || !strings.Contains(shiftedVTT, "00:00:00.000 --> 00:00:01.000") {
		t.Fatalf("unexpected shifted VTT (n=%d):\n%s", n2, shiftedVTT)
	}
}

func TestEstimateAudioSubtitleOffset(t *testing.T) {
	windowStart := 60.0
	binSec := 0.05
	numBins := int(180.0 / binSec) // 3600 bins (60s..240s)
	rms := make([]float64, numBins)
	for i := range rms {
		rms[i] = 0.002 // silence floor
	}

	// True speech intervals inside [60s, 240s]
	speechWindows := [][2]float64{
		{70, 74}, {82, 86}, {95, 100}, {115, 119}, {132, 137}, {155, 160}, {180, 184}, {205, 210},
	}
	for _, w := range speechWindows {
		b0 := int((w[0] - windowStart) / binSec)
		b1 := int((w[1] - windowStart) / binSec)
		for b := b0; b <= b1 && b < numBins; b++ {
			if b >= 0 {
				rms[b] = 0.25
			}
		}
	}

	// Subtitle cues appear 4.5s too early -> optimal shift to add is +4.5s
	trueOffset := 4.5
	cues := make([]Cue, 0, len(speechWindows))
	for _, w := range speechWindows {
		cues = append(cues, Cue{
			StartMs: int64((w[0] - trueOffset) * 1000),
			EndMs:   int64((w[1] - trueOffset) * 1000),
		})
	}

	gotOffset, conf := EstimateAudioSubtitleOffset(rms, binSec, windowStart, cues)
	if math.Abs(gotOffset-trueOffset) > 0.2 {
		t.Fatalf("expected offset ~%.2fs, got %.2fs (conf=%.2f)", trueOffset, gotOffset, conf)
	}
	if conf < 1.5 {
		t.Fatalf("expected confidence >= 1.5, got %.2f", conf)
	}
}

func TestEstimateCueToCueOffsetExactAndRejectWrongEpisode(t *testing.T) {
	baseStarts := []int64{68150, 70195, 74990, 92000, 110500, 145000, 180200, 225000, 270000, 315000, 360000, 410000}
	refCues := make([]Cue, 0, len(baseStarts))
	tgtCues := make([]Cue, 0, len(baseStarts))
	for _, s := range baseStarts {
		refCues = append(refCues, Cue{StartMs: s, EndMs: s + 2200})
		// Target appears 1.20s too late (+1200ms), so optimal shift is -1.20s.
		tgtCues = append(tgtCues, Cue{StartMs: s + 1200, EndMs: s + 3400})
	}

	off, z, overlap := EstimateCueToCueOffset(refCues, tgtCues)
	if math.Abs(off-(-1.20)) > 0.10 || z < 3.0 || overlap < 0.65 {
		t.Fatalf("expected offset ~-1.20s (z>=3, overlap>=0.65), got %.2fs z=%.2f overlap=%.2f", off, z, overlap)
	}

	// Unrelated/wrong-episode cues must be rejected (returns 0 offset).
	wrongCues := make([]Cue, 0, len(baseStarts))
	for i := range baseStarts {
		s := int64(25000 + i*41000)
		wrongCues = append(wrongCues, Cue{StartMs: s, EndMs: s + 1500})
	}
	offWrong, _, _ := EstimateCueToCueOffset(refCues, wrongCues)
	if offWrong != 0 {
		t.Fatalf("expected 0 offset for unrelated cues, got %.2fs", offWrong)
	}
}

func TestSyncSubtitleToReferenceFile(t *testing.T) {
	dir := t.TempDir()
	refPath := filepath.Join(dir, "ref.srt")
	tgtPath := filepath.Join(dir, "tgt.srt")

	var refBuf, tgtBuf strings.Builder
	for i := 0; i < 10; i++ {
		s := int64(60000 + i*25000)
		fmt.Fprintf(&refBuf, "%d\n%s --> %s\nLine %d\n\n", i+1, formatTimestampMs(s, ','), formatTimestampMs(s+2500, ','), i+1)
		// Target is 2.00s early -> should shift by +2.00s.
		fmt.Fprintf(&tgtBuf, "%d\n%s --> %s\nBaris %d\n\n", i+1, formatTimestampMs(s-2000, ','), formatTimestampMs(s+500, ','), i+1)
	}
	if err := os.WriteFile(refPath, []byte(refBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tgtPath, []byte(tgtBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	syncedPath, off, err := SyncSubtitleToReferenceFile(refPath, tgtPath)
	if err != nil {
		t.Fatalf("SyncSubtitleToReferenceFile error: %v", err)
	}
	if math.Abs(off-2.0) > 0.15 {
		t.Fatalf("expected +2.00s shift, got %.2fs", off)
	}
	if !strings.HasSuffix(syncedPath, ".refsync.srt") {
		t.Fatalf("expected .refsync.srt path, got %q", syncedPath)
	}
	rawSynced, err := os.ReadFile(syncedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSynced), "00:01:00,000 --> 00:01:02,500") {
		t.Fatalf("expected first cue shifted back to 00:01:00,000, got:\n%s", string(rawSynced))
	}
}

func TestScoreTrackEpisodeTitleAndWrongSeasonPenalty(t *testing.T) {
	hint := StreamHint{
		FileName:     "Breaking.Bad.S01E01.1080p.BluRay.x264-REWARD.mkv",
		EpisodeTitle: "Pilot",
		SeasonNum:    1,
		EpisodeNum:   1,
	}
	rightEp := domain.SubtitleTrack{Label: "01-Pilot_.almondciblak.srt", Downloads: 500}
	wrongEp := domain.SubtitleTrack{Label: "Breaking.Bad.S01E02.1080p.BluRay.x264-REWARD.srt", Downloads: 50000}

	scRight := ScoreTrackForStream(rightEp, hint)
	scWrong := ScoreTrackForStream(wrongEp, hint)
	if scRight < 60 {
		t.Fatalf("expected episode title match bonus >= 60, got %d", scRight)
	}
	if scWrong >= scRight {
		t.Fatalf("expected wrong episode penalty to rank below right episode: wrong=%d right=%d", scWrong, scRight)
	}
}

func TestOpenSubtitlesRestFiltersWrongSeasonEpisode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"SubFileName":"Wrong.Ep.S01E02.srt","SubDownloadLink":"https://dl/ep2.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"99999","SeriesSeason":"1","SeriesEpisode":"2"},
			{"SubFileName":"Right.Ep.S01E01.srt","SubDownloadLink":"https://dl/ep1.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"100","SeriesSeason":"1","SeriesEpisode":"1"}
		]`))
	}))
	defer srv.Close()

	src := &OpenSubtitlesRestSource{BaseURL: srv.URL, Client: srv.Client()}
	tracks, err := src.Search(context.Background(), Query{
		IMDbID:         "tt0903747",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     1,
		PreferredLangs: []string{"id"},
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Label != "Right.Ep.S01E01.srt" {
		t.Fatalf("expected only S01E01 track, got %+v", tracks)
	}
}

func TestMatchesEpisodeFromFilename(t *testing.T) {
	cases := []struct {
		file string
		rel  string
		s, e int
		want bool
	}{
		{"01. Bunuh Kegelapan.ass", "", 1, 1, true},
		{"01. Bunuh Kegelapan.ass", "", 1, 2, false},
		{"01. Bunuh Kegelapan.ass", "", 2, 1, false},
		{"Akame ga Kill. - 01.ass", "", 1, 1, true},
		{"Akame ga Kill. - 01.ass", "", 1, 2, false},
		{"Akame ga Kill. - 24 (end).ass", "", 1, 24, true},
		{"Akame ga Kill. - 24 (end).ass", "", 1, 1, false},
		{"22.ass", "Akame Ga Kill! Eps.22 - Bunuh Sang Adik", 1, 22, true},
		{"22.ass", "", 1, 2, false},
		{"[Vivid-Asenshi] Akame ga Kill - 01 [85196310].ass", "", 1, 1, true},
		{"[Vivid-Asenshi] Akame ga Kill - 01 [85196310].ass", "", 1, 85196310, false},
		{"Show.S02E03.1080p.WEB-DL.srt", "", 2, 3, true},
		{"Show.S02E03.1080p.WEB-DL.srt", "", 1, 3, false},
	}
	for _, tc := range cases {
		if got := MatchesEpisodeFromFilename(tc.file, tc.rel, tc.s, tc.e); got != tc.want {
			t.Fatalf("MatchesEpisodeFromFilename(%q, %q, S%dE%d) = %v, want %v", tc.file, tc.rel, tc.s, tc.e, got, tc.want)
		}
	}
}

func TestOpenSubtitlesRestS0E0SeriesFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/episode-1/imdbid-3742982/season-1/") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if strings.Contains(r.URL.Path, "/search/imdbid-3742982/sublanguageid-ind") {
			_, _ = w.Write([]byte(`[
				{"SubFileName":"01. Bunuh Kegelapan.ass","MovieReleaseName":"01. Bunuh Kegelapan","SubDownloadLink":"https://dl/ep1a.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"50","SeriesSeason":"0","SeriesEpisode":"0"},
				{"SubFileName":"Akame ga Kill. - 01.ass","MovieReleaseName":"Akame ga Kill! - 01","SubDownloadLink":"https://dl/ep1b.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"20","SeriesSeason":"0","SeriesEpisode":"0"},
				{"SubFileName":"02. Bunuh Kekuasaan.ass","MovieReleaseName":"02. Bunuh Kekuasaan","SubDownloadLink":"https://dl/ep2.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"100","SeriesSeason":"0","SeriesEpisode":"0"},
				{"SubFileName":"22.ass","MovieReleaseName":"Akame Ga Kill! Eps.22","SubDownloadLink":"https://dl/ep22.gz","ISO639":"id","SubLanguageID":"ind","SubDownloadsCnt":"200","SeriesSeason":"1","SeriesEpisode":"22"}
			]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	src := &OpenSubtitlesRestSource{BaseURL: srv.URL, Client: srv.Client()}
	tracks, err := src.Search(context.Background(), Query{
		IMDbID:         "tt3742982",
		MediaType:      domain.MediaSeries,
		SeasonNum:      1,
		EpisodeNum:     1,
		PreferredLangs: []string{"id"},
	})
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("expected 2 ep1 tracks from S0E0 fallback, got %d (%+v)", len(tracks), tracks)
	}
	for _, tr := range tracks {
		if tr.URL != "https://dl/ep1a.gz" && tr.URL != "https://dl/ep1b.gz" {
			t.Fatalf("unexpected track in S0E0 fallback: %+v", tr)
		}
	}
}

func TestCurateTracksForPreferred(t *testing.T) {
	mixed := []domain.SubtitleTrack{
		{URL: "local.srt", Lang: "id", Source: "Local"},
		{URL: "https://a/id.srt", Lang: "id", Source: "OpenSubtitles+"},
		{URL: "https://a/en.srt", Lang: "en", Source: "OpenSubtitles+"},
		{URL: "https://a/pt.srt", Lang: "pt", Source: "Stream"},
		{URL: "https://a/es.srt", Lang: "es", Source: "Stream"},
	}

	gotID := CurateTracksForPreferred(mixed, []string{"id", "ind", "en", "eng"})
	if len(gotID) != 2 || gotID[0].Source != "Local" || gotID[1].Lang != "id" {
		t.Fatalf("expected [Local, id] when id exists, got %+v", gotID)
	}

	noID := []domain.SubtitleTrack{
		{URL: "https://a/en.srt", Lang: "en", Source: "Stream"},
		{URL: "https://a/pt.srt", Lang: "pt", Source: "Stream"},
		{URL: "https://a/es.srt", Lang: "es", Source: "Stream"},
	}
	gotFallback := CurateTracksForPreferred(noID, []string{"id", "ind", "en", "eng"})
	if len(gotFallback) != 1 || gotFallback[0].Lang != "en" {
		t.Fatalf("expected mandatory fallback to [en] when id missing, got %+v", gotFallback)
	}

	gotEN := CurateTracksForPreferred(mixed, []string{"en", "eng"})
	if len(gotEN) != 2 || gotEN[0].Source != "Local" || gotEN[1].Lang != "en" {
		t.Fatalf("expected [Local, en] when en selected, got %+v", gotEN)
	}
}
