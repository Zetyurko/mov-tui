package storage

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mov-tui.db")
	s, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dbPath
}

func TestOpenEnablesForeignKeysAndProgressHistoryCascade(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	if err := s.CheckHealth(ctx); err != nil {
		t.Fatalf("CheckHealth failed: %v", err)
	}

	item := domain.ItemSnapshot{
		ProviderID: "archive",
		MediaID:    "chaplin-01",
		Title:      "The Kid",
		Year:       1921,
		MediaType:  domain.MediaMovie,
		Synopsis:   "Classic silent comedy.",
	}
	added, err := s.ToggleWatchlist(ctx, item, "plan_to_watch")
	if err != nil || !added {
		t.Fatalf("ToggleWatchlist add failed: added=%v err=%v", added, err)
	}

	if err := s.UpsertProgress(ctx, domain.ProgressEntry{
		ProviderID:   "archive",
		MediaID:      "chaplin-01",
		EpisodeID:    "main",
		EpisodeTitle: "Full Movie",
		SeasonNum:    1,
		EpisodeNum:   1,
		PositionSec:  120,
		DurationSec:  3000,
		Item:         item,
	}); err != nil {
		t.Fatalf("UpsertProgress failed: %v", err)
	}

	// Upsert same episode again; progress remains 1 row, history records 2 sessions.
	if err := s.AppendHistory(ctx, domain.HistoryEntry{
		ProviderID:   "archive",
		MediaID:      "chaplin-01",
		EpisodeID:    "main",
		EpisodeTitle: "Full Movie",
		PositionSec:  120,
		DurationSec:  3000,
		WatchedAt:    time.Now().UTC().Add(-time.Minute),
		Item:         item,
	}); err != nil {
		t.Fatalf("AppendHistory 1 failed: %v", err)
	}
	if err := s.AppendHistory(ctx, domain.HistoryEntry{
		ProviderID:   "archive",
		MediaID:      "chaplin-01",
		EpisodeID:    "main",
		EpisodeTitle: "Full Movie",
		PositionSec:  450,
		DurationSec:  3000,
		WatchedAt:    time.Now().UTC(),
		Item:         item,
	}); err != nil {
		t.Fatalf("AppendHistory 2 failed: %v", err)
	}

	cw, err := s.ListContinueWatching(ctx, 10)
	if err != nil || len(cw) != 1 || cw[0].PositionSec != 120 {
		t.Fatalf("unexpected ContinueWatching: %+v err=%v", cw, err)
	}
	hist, err := s.ListHistory(ctx, 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("expected 2 history rows, got %d err=%v", len(hist), err)
	}

	// Deleting item snapshot must cascade to progress, history, and watchlist.
	if err := s.DeleteItem(ctx, "archive", "chaplin-01"); err != nil {
		t.Fatalf("DeleteItem failed: %v", err)
	}
	wl, err := s.ListWatchlist(ctx, 10)
	if err != nil || len(wl) != 0 {
		t.Fatalf("expected empty watchlist after cascade, got %d err=%v", len(wl), err)
	}
	histAfter, err := s.ListHistory(ctx, 10)
	if err != nil || len(histAfter) != 0 {
		t.Fatalf("expected empty history after cascade, got %d err=%v", len(histAfter), err)
	}
}

func TestMigrationCreatesBackupBeforeUpgrade(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")

	// Simulate an older v0/v1-like DB by bumping user_version=1 manually? Test v1 backup helper directly.
	raw, err := sql.Open("sqlite", buildDSN(dbPath))
	if err != nil {
		t.Fatalf("open raw failed: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE legacy(id INT); PRAGMA user_version = 1;`); err != nil {
		t.Fatalf("seed legacy failed: %v", err)
	}
	bakPath := dbPath + ".v1.bak"
	if err := backupSQLite(ctx, raw, bakPath); err != nil {
		t.Fatalf("backupSQLite failed: %v", err)
	}
	_ = raw.Close()

	if _, err := os.Stat(bakPath); err != nil {
		t.Fatalf("expected backup file at %s: %v", bakPath, err)
	}
}

func TestSelectiveLibraryDeletes(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	item := domain.ItemSnapshot{
		ProviderID: "archive",
		MediaID:    "del-01",
		Title:      "Delete Test",
		Year:       2020,
		MediaType:  domain.MediaMovie,
	}
	if _, err := s.ToggleWatchlist(ctx, item, "plan_to_watch"); err != nil {
		t.Fatalf("ToggleWatchlist failed: %v", err)
	}
	if err := s.UpsertProgress(ctx, domain.ProgressEntry{
		ProviderID: "archive", MediaID: "del-01", EpisodeID: "e1", EpisodeTitle: "Ep 1",
		PositionSec: 30, DurationSec: 300, Item: item,
	}); err != nil {
		t.Fatalf("UpsertProgress failed: %v", err)
	}
	if err := s.AppendHistory(ctx, domain.HistoryEntry{
		ProviderID: "archive", MediaID: "del-01", EpisodeID: "e1", EpisodeTitle: "Ep 1",
		PositionSec: 30, DurationSec: 300, WatchedAt: time.Now().UTC(), Item: item,
	}); err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	if err := s.DeleteProgress(ctx, "archive", "del-01", "e1"); err != nil {
		t.Fatalf("DeleteProgress failed: %v", err)
	}
	cw, err := s.ListContinueWatching(ctx, 10)
	if err != nil || len(cw) != 0 {
		t.Fatalf("expected empty ContinueWatching after DeleteProgress, got %d err=%v", len(cw), err)
	}

	hist, err := s.ListHistory(ctx, 10)
	if err != nil || len(hist) != 1 {
		t.Fatalf("expected history still present (1 row), got %d err=%v", len(hist), err)
	}
	if err := s.DeleteHistoryEntry(ctx, hist[0].ID); err != nil {
		t.Fatalf("DeleteHistoryEntry failed: %v", err)
	}
	histAfter, err := s.ListHistory(ctx, 10)
	if err != nil || len(histAfter) != 0 {
		t.Fatalf("expected empty history after DeleteHistoryEntry, got %d err=%v", len(histAfter), err)
	}

	if err := s.RemoveWatchlist(ctx, "archive", "del-01"); err != nil {
		t.Fatalf("RemoveWatchlist failed: %v", err)
	}
	wl, err := s.ListWatchlist(ctx, 10)
	if err != nil || len(wl) != 0 {
		t.Fatalf("expected empty watchlist after RemoveWatchlist, got %d err=%v", len(wl), err)
	}

	// DeleteWatchEntry removes both progress and all history sessions for a single episode.
	for _, ts := range []int64{100, 200} {
		if err := s.AppendHistory(ctx, domain.HistoryEntry{
			ProviderID: "archive", MediaID: "del-01", EpisodeID: "e2", EpisodeTitle: "Ep 2",
			PositionSec: float64(ts), DurationSec: 600, WatchedAt: time.Unix(ts, 0).UTC(), Item: item,
		}); err != nil {
			t.Fatalf("AppendHistory e2 failed: %v", err)
		}
	}
	if err := s.UpsertProgress(ctx, domain.ProgressEntry{
		ProviderID: "archive", MediaID: "del-01", EpisodeID: "e2", EpisodeTitle: "Ep 2",
		PositionSec: 200, DurationSec: 600, Item: item,
	}); err != nil {
		t.Fatalf("UpsertProgress e2 failed: %v", err)
	}
	if err := s.DeleteWatchEntry(ctx, "archive", "del-01", "e2"); err != nil {
		t.Fatalf("DeleteWatchEntry failed: %v", err)
	}
	cw2, err := s.ListContinueWatching(ctx, 10)
	if err != nil || len(cw2) != 0 {
		t.Fatalf("expected empty ContinueWatching after DeleteWatchEntry, got %d err=%v", len(cw2), err)
	}
	hist2, err := s.ListHistory(ctx, 10)
	if err != nil || len(hist2) != 0 {
		t.Fatalf("expected empty History after DeleteWatchEntry, got %d err=%v", len(hist2), err)
	}
}

func TestRetentionClearAndLibraryJSONBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	src, _ := openTestStore(t)

	now := time.Now().UTC()
	item := domain.ItemSnapshot{
		ProviderID: "cinemeta",
		MediaID:    "tt0133093",
		Title:      "The Matrix",
		Year:       1999,
		MediaType:  domain.MediaMovie,
		Synopsis:   "Follow the white rabbit.",
	}
	if _, err := src.ToggleWatchlist(ctx, item, "plan_to_watch"); err != nil {
		t.Fatalf("ToggleWatchlist failed: %v", err)
	}
	if err := src.UpsertProgressWithThreshold(ctx, domain.ProgressEntry{
		ProviderID:   "cinemeta",
		MediaID:      "tt0133093",
		EpisodeID:    "tt0133093",
		EpisodeTitle: "Full Movie",
		PositionSec:  92,
		DurationSec:  100,
		Item:         item,
	}, 95); err != nil {
		t.Fatalf("UpsertProgressWithThreshold failed: %v", err)
	}
	prog, err := src.GetProgress(ctx, "cinemeta", "tt0133093", "tt0133093")
	if err != nil || prog == nil || prog.Completed {
		t.Fatalf("expected uncompleted progress at 92%% with threshold 95%%, got %+v err=%v", prog, err)
	}

	// Seed 4 history rows: 1 older than 400 days, 3 recent.
	times := []time.Time{
		now.Add(-400 * 24 * time.Hour),
		now.Add(-3 * time.Hour),
		now.Add(-2 * time.Hour),
		now.Add(-1 * time.Hour),
	}
	for i, ts := range times {
		if err := src.AppendHistory(ctx, domain.HistoryEntry{
			ProviderID:   "cinemeta",
			MediaID:      "tt0133093",
			EpisodeID:    "tt0133093",
			EpisodeTitle: "Full Movie",
			PositionSec:  float64((i + 1) * 10),
			DurationSec:  100,
			WatchedAt:    ts,
			Item:         item,
		}); err != nil {
			t.Fatalf("AppendHistory %d failed: %v", i, err)
		}
	}

	deleted, err := src.PruneHistory(ctx, 2, 365)
	if err != nil {
		t.Fatalf("PruneHistory failed: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 pruned rows (1 old + 1 excess), got %d", deleted)
	}
	keptHist, err := src.ListHistory(ctx, 10)
	if err != nil || len(keptHist) != 2 {
		t.Fatalf("expected 2 remaining history rows, got %d err=%v", len(keptHist), err)
	}

	// Export -> Import into a fresh Store and verify deduplication on repeat import.
	backup, err := src.ExportLibrary(ctx)
	if err != nil {
		t.Fatalf("ExportLibrary failed: %v", err)
	}
	dst, _ := openTestStore(t)
	stats, err := dst.ImportLibrary(ctx, backup)
	if err != nil {
		t.Fatalf("ImportLibrary failed: %v", err)
	}
	if stats.Items != 1 || stats.Progress != 1 || stats.History != 2 || stats.Watchlist != 1 {
		t.Fatalf("unexpected ImportStats: %+v", stats)
	}
	stats2, err := dst.ImportLibrary(ctx, backup)
	if err != nil || stats2.History != 0 {
		t.Fatalf("expected repeat import to deduplicate history, got %+v err=%v", stats2, err)
	}

	// ClearHistory preserves Watchlist while wiping history & progress.
	if err := src.ClearHistory(ctx); err != nil {
		t.Fatalf("ClearHistory failed: %v", err)
	}
	if h, _ := src.ListHistory(ctx, 10); len(h) != 0 {
		t.Fatalf("expected empty history after ClearHistory, got %d", len(h))
	}
	if cw, _ := src.ListContinueWatching(ctx, 10); len(cw) != 0 {
		t.Fatalf("expected empty continue watching after ClearHistory, got %d", len(cw))
	}
	if wl, _ := src.ListWatchlist(ctx, 10); len(wl) != 1 {
		t.Fatalf("expected Watchlist preserved after ClearHistory, got %d", len(wl))
	}

	// ClearLibrary wipes Watchlist too.
	if err := src.ClearLibrary(ctx); err != nil {
		t.Fatalf("ClearLibrary failed: %v", err)
	}
	if wl, _ := src.ListWatchlist(ctx, 10); len(wl) != 0 {
		t.Fatalf("expected empty Watchlist after ClearLibrary, got %d", len(wl))
	}
}

func TestPlaybackPreferenceCRUDAndMigrationV2(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "v1_to_v2.db")

	// Seed a v1 database manually and verify Store.Open migrates it to v2 with .v1.bak backup.
	raw, err := sql.Open("sqlite", buildDSN(dbPath))
	if err != nil {
		t.Fatalf("open raw failed: %v", err)
	}
	if _, err := raw.ExecContext(ctx, migrations[0]+"; PRAGMA user_version = 1;"); err != nil {
		t.Fatalf("seed v1 failed: %v", err)
	}
	_ = raw.Close()

	s, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open v1->v2 migration failed: %v", err)
	}
	defer s.Close()

	if _, err := os.Stat(dbPath + ".v1.bak"); err != nil {
		t.Fatalf("expected v1->v2 migration backup file: %v", err)
	}

	if _, ok, err := s.GetPlaybackPreference(ctx, "anime-agg", "154587"); err != nil || ok {
		t.Fatalf("expected no initial playback pref, got ok=%v err=%v", ok, err)
	}

	err = s.UpsertPlaybackPreference(ctx, domain.PlaybackPreference{
		ProviderID: "anime-agg",
		MediaID:    "154587",
		ServerSig:  "[otakudesu] ondesuhd",
		ServerRaw:  "[Otakudesu] ondesuhd 720p (Sub Indo)",
		Quality:    720,
		StreamMode: "direct",
		AudioMode:  "sub",
	})
	if err != nil {
		t.Fatalf("UpsertPlaybackPreference failed: %v", err)
	}

	// Partial update of AudioLang / SubLang preserves ServerSig & Quality.
	err = s.UpsertPlaybackPreference(ctx, domain.PlaybackPreference{
		ProviderID: "anime-agg",
		MediaID:    "154587",
		AudioLang:  "jpn",
		SubLang:    "id",
	})
	if err != nil {
		t.Fatalf("partial UpsertPlaybackPreference failed: %v", err)
	}

	got, ok, err := s.GetPlaybackPreference(ctx, "anime-agg", "154587")
	if err != nil || !ok {
		t.Fatalf("GetPlaybackPreference failed: ok=%v err=%v", ok, err)
	}
	if got.ServerSig != "[otakudesu] ondesuhd" || got.Quality != 720 || got.AudioLang != "jpn" || got.SubLang != "id" {
		t.Fatalf("unexpected playback preference: %+v", got)
	}

	if err := s.ClearLibrary(ctx); err != nil {
		t.Fatalf("ClearLibrary failed: %v", err)
	}
	if _, ok, err := s.GetPlaybackPreference(ctx, "anime-agg", "154587"); err != nil || ok {
		t.Fatalf("expected ClearLibrary to wipe playback_prefs, got ok=%v err=%v", ok, err)
	}
}
