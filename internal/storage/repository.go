package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// UpsertItemSnapshot stores or refreshes cached item metadata so Library entries survive plugin removal.
func (s *Store) UpsertItemSnapshot(ctx context.Context, item domain.ItemSnapshot) error {
	now := item.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	mediaType := string(item.MediaType)
	if mediaType == "" {
		mediaType = string(domain.MediaOther)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO items (provider_id, media_id, title, poster_url, year, media_type, synopsis, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider_id, media_id) DO UPDATE SET
			title      = excluded.title,
			poster_url = CASE WHEN excluded.poster_url != '' THEN excluded.poster_url ELSE items.poster_url END,
			year       = CASE WHEN excluded.year > 0 THEN excluded.year ELSE items.year END,
			media_type = excluded.media_type,
			synopsis   = CASE WHEN excluded.synopsis != '' THEN excluded.synopsis ELSE items.synopsis END,
			updated_at = excluded.updated_at
	`, item.ProviderID, item.MediaID, item.Title, item.PosterURL, item.Year, mediaType, item.Synopsis, now.Unix())
	return err
}

// DeleteItem removes an item snapshot and cascades to progress, history, and watchlist.
func (s *Store) DeleteItem(ctx context.Context, providerID, mediaID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM items WHERE provider_id = ? AND media_id = ?`, providerID, mediaID)
	return err
}

// DeleteProgress removes a single episode progress record (e.g. from Continue Watching).
func (s *Store) DeleteProgress(ctx context.Context, providerID, mediaID, episodeID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM progress WHERE provider_id = ? AND media_id = ? AND episode_id = ?
	`, providerID, mediaID, episodeID)
	return err
}

// DeleteHistoryEntry removes a single playback history session by ID.
func (s *Store) DeleteHistoryEntry(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM history WHERE id = ?`, id)
	return err
}

// DeleteWatchEntry removes both progress and history records for a single episode.
func (s *Store) DeleteWatchEntry(ctx context.Context, providerID, mediaID, episodeID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM progress WHERE provider_id = ? AND media_id = ? AND episode_id = ?
	`, providerID, mediaID, episodeID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM history WHERE provider_id = ? AND media_id = ? AND episode_id = ?
	`, providerID, mediaID, episodeID); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveWatchlist removes an item from the watchlist.
func (s *Store) RemoveWatchlist(ctx context.Context, providerID, mediaID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM watchlist WHERE provider_id = ? AND media_id = ?
	`, providerID, mediaID)
	return err
}

// UpsertProgress records the latest playback position using the default 90% completion threshold.
func (s *Store) UpsertProgress(ctx context.Context, p domain.ProgressEntry) error {
	return s.UpsertProgressWithThreshold(ctx, p, 90)
}

// UpsertProgressWithThreshold records the latest playback position using thresholdPct (1..100).
func (s *Store) UpsertProgressWithThreshold(ctx context.Context, p domain.ProgressEntry, thresholdPct int) error {
	if p.Item.ProviderID == "" {
		p.Item.ProviderID = p.ProviderID
	}
	if p.Item.MediaID == "" {
		p.Item.MediaID = p.MediaID
	}
	if p.Item.Title != "" {
		if err := s.UpsertItemSnapshot(ctx, p.Item); err != nil {
			return err
		}
	}

	if thresholdPct <= 0 || thresholdPct > 100 {
		thresholdPct = 90
	}
	frac := float64(thresholdPct) / 100.0

	now := p.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	completed := 0
	if p.Completed || (p.DurationSec > 0 && p.PositionSec/p.DurationSec >= frac) {
		completed = 1
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO progress (
			provider_id, media_id, episode_id, episode_title,
			season_num, episode_num, position_sec, duration_sec, completed, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider_id, media_id, episode_id) DO UPDATE SET
			episode_title = excluded.episode_title,
			season_num    = excluded.season_num,
			episode_num   = excluded.episode_num,
			position_sec  = excluded.position_sec,
			duration_sec  = excluded.duration_sec,
			completed     = excluded.completed,
			updated_at    = excluded.updated_at
	`, p.ProviderID, p.MediaID, p.EpisodeID, p.EpisodeTitle, p.SeasonNum, p.EpisodeNum, p.PositionSec, p.DurationSec, completed, now.Unix())
	return err
}

// GetProgress fetches saved playback progress for a specific episode.
func (s *Store) GetProgress(ctx context.Context, providerID, mediaID, episodeID string) (*domain.ProgressEntry, error) {
	var p domain.ProgressEntry
	var completed int
	var updatedUnix int64
	var itemUpdatedUnix int64
	var mediaType string
	err := s.db.QueryRowContext(ctx, `
		SELECT p.provider_id, p.media_id, p.episode_id, p.episode_title, p.season_num, p.episode_num,
		       p.position_sec, p.duration_sec, p.completed, p.updated_at,
		       i.title, i.poster_url, i.year, i.media_type, i.synopsis, i.updated_at
		FROM progress p
		JOIN items i ON i.provider_id = p.provider_id AND i.media_id = p.media_id
		WHERE p.provider_id = ? AND p.media_id = ? AND p.episode_id = ?
	`, providerID, mediaID, episodeID).Scan(
		&p.ProviderID, &p.MediaID, &p.EpisodeID, &p.EpisodeTitle, &p.SeasonNum, &p.EpisodeNum,
		&p.PositionSec, &p.DurationSec, &completed, &updatedUnix,
		&p.Item.Title, &p.Item.PosterURL, &p.Item.Year, &mediaType, &p.Item.Synopsis, &itemUpdatedUnix,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Completed = completed == 1
	p.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
	p.Item.ProviderID = p.ProviderID
	p.Item.MediaID = p.MediaID
	p.Item.MediaType = domain.MediaType(mediaType)
	p.Item.UpdatedAt = time.Unix(itemUpdatedUnix, 0).UTC()
	return &p, nil
}

// ListProgressForMedia returns all saved episode progress records for a given media item.
func (s *Store) ListProgressForMedia(ctx context.Context, providerID, mediaID string) (map[string]domain.ProgressEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT episode_id, episode_title, season_num, episode_num, position_sec, duration_sec, completed, updated_at
		FROM progress
		WHERE provider_id = ? AND media_id = ?
	`, providerID, mediaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]domain.ProgressEntry)
	for rows.Next() {
		var p domain.ProgressEntry
		var completed int
		var updatedUnix int64
		if err := rows.Scan(&p.EpisodeID, &p.EpisodeTitle, &p.SeasonNum, &p.EpisodeNum, &p.PositionSec, &p.DurationSec, &completed, &updatedUnix); err != nil {
			return nil, err
		}
		p.ProviderID = providerID
		p.MediaID = mediaID
		p.Completed = completed == 1
		p.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
		out[p.EpisodeID] = p
	}
	return out, rows.Err()
}

// ListContinueWatching returns unfinished episodes ordered by most recently watched.
func (s *Store) ListContinueWatching(ctx context.Context, limit int) ([]domain.ProgressEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.provider_id, p.media_id, p.episode_id, p.episode_title, p.season_num, p.episode_num,
		       p.position_sec, p.duration_sec, p.completed, p.updated_at,
		       i.title, i.poster_url, i.year, i.media_type, i.synopsis, i.updated_at
		FROM progress p
		JOIN items i ON i.provider_id = p.provider_id AND i.media_id = p.media_id
		WHERE p.completed = 0 AND p.position_sec > 0
		ORDER BY p.updated_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []domain.ProgressEntry
	for rows.Next() {
		var p domain.ProgressEntry
		var completed int
		var updatedUnix, itemUpdatedUnix int64
		var mediaType string
		if err := rows.Scan(
			&p.ProviderID, &p.MediaID, &p.EpisodeID, &p.EpisodeTitle, &p.SeasonNum, &p.EpisodeNum,
			&p.PositionSec, &p.DurationSec, &completed, &updatedUnix,
			&p.Item.Title, &p.Item.PosterURL, &p.Item.Year, &mediaType, &p.Item.Synopsis, &itemUpdatedUnix,
		); err != nil {
			return nil, err
		}
		p.Completed = completed == 1
		p.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
		p.Item.ProviderID = p.ProviderID
		p.Item.MediaID = p.MediaID
		p.Item.MediaType = domain.MediaType(mediaType)
		p.Item.UpdatedAt = time.Unix(itemUpdatedUnix, 0).UTC()
		result = append(result, p)
	}
	return result, rows.Err()
}

// AppendHistory inserts an append-only playback session record.
func (s *Store) AppendHistory(ctx context.Context, h domain.HistoryEntry) error {
	if h.Item.ProviderID == "" {
		h.Item.ProviderID = h.ProviderID
	}
	if h.Item.MediaID == "" {
		h.Item.MediaID = h.MediaID
	}
	if h.Item.Title != "" {
		if err := s.UpsertItemSnapshot(ctx, h.Item); err != nil {
			return err
		}
	}
	now := h.WatchedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO history (
			provider_id, media_id, episode_id, episode_title,
			season_num, episode_num, position_sec, duration_sec, watched_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, h.ProviderID, h.MediaID, h.EpisodeID, h.EpisodeTitle, h.SeasonNum, h.EpisodeNum, h.PositionSec, h.DurationSec, now.Unix())
	return err
}

// ListHistory returns chronological playback sessions newest-first.
func (s *Store) ListHistory(ctx context.Context, limit int) ([]domain.HistoryEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT h.id, h.provider_id, h.media_id, h.episode_id, h.episode_title,
		       h.season_num, h.episode_num, h.position_sec, h.duration_sec, h.watched_at,
		       i.title, i.poster_url, i.year, i.media_type, i.synopsis, i.updated_at
		FROM history h
		JOIN items i ON i.provider_id = h.provider_id AND i.media_id = h.media_id
		ORDER BY h.watched_at DESC, h.id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []domain.HistoryEntry
	for rows.Next() {
		var h domain.HistoryEntry
		var watchedUnix, itemUpdatedUnix int64
		var mediaType string
		if err := rows.Scan(
			&h.ID, &h.ProviderID, &h.MediaID, &h.EpisodeID, &h.EpisodeTitle,
			&h.SeasonNum, &h.EpisodeNum, &h.PositionSec, &h.DurationSec, &watchedUnix,
			&h.Item.Title, &h.Item.PosterURL, &h.Item.Year, &mediaType, &h.Item.Synopsis, &itemUpdatedUnix,
		); err != nil {
			return nil, err
		}
		h.WatchedAt = time.Unix(watchedUnix, 0).UTC()
		h.Item.ProviderID = h.ProviderID
		h.Item.MediaID = h.MediaID
		h.Item.MediaType = domain.MediaType(mediaType)
		h.Item.UpdatedAt = time.Unix(itemUpdatedUnix, 0).UTC()
		result = append(result, h)
	}
	return result, rows.Err()
}

// ToggleWatchlist adds or removes an item from the watchlist, returning true if now present.
func (s *Store) ToggleWatchlist(ctx context.Context, item domain.ItemSnapshot, status string) (bool, error) {
	if status == "" {
		status = "plan_to_watch"
	}
	if err := s.UpsertItemSnapshot(ctx, item); err != nil {
		return false, err
	}

	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM watchlist WHERE provider_id = ? AND media_id = ?
	`, item.ProviderID, item.MediaID).Scan(&exists)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if exists == 1 {
		_, err := s.db.ExecContext(ctx, `
			DELETE FROM watchlist WHERE provider_id = ? AND media_id = ?
		`, item.ProviderID, item.MediaID)
		return false, err
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO watchlist (provider_id, media_id, status, added_at)
		VALUES (?, ?, ?, ?)
	`, item.ProviderID, item.MediaID, status, time.Now().UTC().Unix())
	return true, err
}

// IsInWatchlist reports whether the given item is bookmarked.
func (s *Store) IsInWatchlist(ctx context.Context, providerID, mediaID string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM watchlist WHERE provider_id = ? AND media_id = ?
	`, providerID, mediaID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists == 1, err
}

// ListWatchlist returns bookmarked items along with their cached metadata snapshots.
func (s *Store) ListWatchlist(ctx context.Context, limit int) ([]domain.WatchlistEntry, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.provider_id, w.media_id, w.status, w.added_at,
		       i.title, i.poster_url, i.year, i.media_type, i.synopsis, i.updated_at
		FROM watchlist w
		JOIN items i ON i.provider_id = w.provider_id AND i.media_id = w.media_id
		ORDER BY w.added_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []domain.WatchlistEntry
	for rows.Next() {
		var w domain.WatchlistEntry
		var addedUnix, itemUpdatedUnix int64
		var mediaType string
		if err := rows.Scan(
			&w.ProviderID, &w.MediaID, &w.Status, &addedUnix,
			&w.Item.Title, &w.Item.PosterURL, &w.Item.Year, &mediaType, &w.Item.Synopsis, &itemUpdatedUnix,
		); err != nil {
			return nil, err
		}
		w.AddedAt = time.Unix(addedUnix, 0).UTC()
		w.Item.ProviderID = w.ProviderID
		w.Item.MediaID = w.MediaID
		w.Item.MediaType = domain.MediaType(mediaType)
		w.Item.UpdatedAt = time.Unix(itemUpdatedUnix, 0).UTC()
		result = append(result, w)
	}
	return result, rows.Err()
}

// SetCache stores a JSON payload with a TTL.
func (s *Store) SetCache(ctx context.Context, key, payload string, ttl time.Duration) error {
	expires := time.Now().UTC().Add(ttl).Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO catalog_cache (cache_key, payload_json, expires_at)
		VALUES (?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			payload_json = excluded.payload_json,
			expires_at   = excluded.expires_at
	`, key, payload, expires)
	return err
}

// GetCache retrieves a non-expired JSON payload by key.
func (s *Store) GetCache(ctx context.Context, key string) (string, bool, error) {
	var payload string
	var expires int64
	err := s.db.QueryRowContext(ctx, `
		SELECT payload_json, expires_at FROM catalog_cache WHERE cache_key = ?
	`, key).Scan(&payload, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if time.Now().UTC().Unix() > expires {
		return "", false, nil
	}
	return payload, true, nil
}

// ClearCatalogCache deletes all cached catalog payloads from SQLite.
func (s *Store) ClearCatalogCache(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM catalog_cache`)
	return err
}

// PruneHistory deletes history rows older than maxDays and keeps at most maxRows newest rows.
// Passing <= 0 disables that specific bound.
func (s *Store) PruneHistory(ctx context.Context, maxRows, maxDays int) (int64, error) {
	var totalDeleted int64
	if maxDays > 0 {
		cutoff := time.Now().UTC().Add(-time.Duration(maxDays) * 24 * time.Hour).Unix()
		res, err := s.db.ExecContext(ctx, `DELETE FROM history WHERE watched_at < ?`, cutoff)
		if err != nil {
			return totalDeleted, err
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}
	if maxRows > 0 {
		res, err := s.db.ExecContext(ctx, `
			DELETE FROM history
			WHERE id IN (
				SELECT id FROM history
				ORDER BY watched_at DESC, id DESC
				LIMIT -1 OFFSET ?
			)
		`, maxRows)
		if err != nil {
			return totalDeleted, err
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}
	return totalDeleted, nil
}

// ClearHistory deletes all watch history and playback progress while preserving the Watchlist.
func (s *Store) ClearHistory(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM history`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM items
		WHERE NOT EXISTS (
			SELECT 1 FROM watchlist w
			WHERE w.provider_id = items.provider_id AND w.media_id = items.media_id
		)
	`); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearLibrary deletes all history, progress, watchlist entries, and cached item snapshots.
func (s *Store) ClearLibrary(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM history`,
		`DELETE FROM progress`,
		`DELETE FROM watchlist`,
		`DELETE FROM playback_prefs`,
		`DELETE FROM items`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LibraryExport represents a portable JSON backup of items, progress, history, and watchlist.
type LibraryExport struct {
	Version    int                    `json:"version"`
	ExportedAt time.Time              `json:"exportedAt"`
	Items      []domain.ItemSnapshot  `json:"items"`
	Progress   []domain.ProgressEntry `json:"progress"`
	History    []domain.HistoryEntry  `json:"history"`
	Watchlist  []domain.WatchlistEntry `json:"watchlist"`
}

// ImportStats summarizes counts merged from a LibraryExport JSON backup.
type ImportStats struct {
	Items     int
	Progress  int
	History   int
	Watchlist int
}

// ExportLibrary extracts all items, progress, history, and watchlist rows into a portable struct.
func (s *Store) ExportLibrary(ctx context.Context) (LibraryExport, error) {
	out := LibraryExport{
		Version:    1,
		ExportedAt: time.Now().UTC(),
	}

	itemRows, err := s.db.QueryContext(ctx, `
		SELECT provider_id, media_id, title, poster_url, year, media_type, synopsis, updated_at
		FROM items
	`)
	if err != nil {
		return out, err
	}
	for itemRows.Next() {
		var it domain.ItemSnapshot
		var mt string
		var ts int64
		if err := itemRows.Scan(&it.ProviderID, &it.MediaID, &it.Title, &it.PosterURL, &it.Year, &mt, &it.Synopsis, &ts); err != nil {
			_ = itemRows.Close()
			return out, err
		}
		it.MediaType = domain.MediaType(mt)
		it.UpdatedAt = time.Unix(ts, 0).UTC()
		out.Items = append(out.Items, it)
	}
	if err := itemRows.Err(); err != nil {
		_ = itemRows.Close()
		return out, err
	}
	_ = itemRows.Close()

	progRows, err := s.db.QueryContext(ctx, `
		SELECT provider_id, media_id, episode_id, episode_title, season_num, episode_num, position_sec, duration_sec, completed, updated_at
		FROM progress
	`)
	if err != nil {
		return out, err
	}
	for progRows.Next() {
		var p domain.ProgressEntry
		var comp int
		var ts int64
		if err := progRows.Scan(&p.ProviderID, &p.MediaID, &p.EpisodeID, &p.EpisodeTitle, &p.SeasonNum, &p.EpisodeNum, &p.PositionSec, &p.DurationSec, &comp, &ts); err != nil {
			_ = progRows.Close()
			return out, err
		}
		p.Completed = comp == 1
		p.UpdatedAt = time.Unix(ts, 0).UTC()
		out.Progress = append(out.Progress, p)
	}
	if err := progRows.Err(); err != nil {
		_ = progRows.Close()
		return out, err
	}
	_ = progRows.Close()

	histRows, err := s.db.QueryContext(ctx, `
		SELECT id, provider_id, media_id, episode_id, episode_title, season_num, episode_num, position_sec, duration_sec, watched_at
		FROM history
		ORDER BY watched_at DESC, id DESC
	`)
	if err != nil {
		return out, err
	}
	for histRows.Next() {
		var h domain.HistoryEntry
		var ts int64
		if err := histRows.Scan(&h.ID, &h.ProviderID, &h.MediaID, &h.EpisodeID, &h.EpisodeTitle, &h.SeasonNum, &h.EpisodeNum, &h.PositionSec, &h.DurationSec, &ts); err != nil {
			_ = histRows.Close()
			return out, err
		}
		h.WatchedAt = time.Unix(ts, 0).UTC()
		out.History = append(out.History, h)
	}
	if err := histRows.Err(); err != nil {
		_ = histRows.Close()
		return out, err
	}
	_ = histRows.Close()

	wlRows, err := s.db.QueryContext(ctx, `
		SELECT provider_id, media_id, status, added_at
		FROM watchlist
	`)
	if err != nil {
		return out, err
	}
	for wlRows.Next() {
		var w domain.WatchlistEntry
		var ts int64
		if err := wlRows.Scan(&w.ProviderID, &w.MediaID, &w.Status, &ts); err != nil {
			_ = wlRows.Close()
			return out, err
		}
		w.AddedAt = time.Unix(ts, 0).UTC()
		out.Watchlist = append(out.Watchlist, w)
	}
	if err := wlRows.Err(); err != nil {
		_ = wlRows.Close()
		return out, err
	}
	_ = wlRows.Close()

	return out, nil
}

// ImportLibrary merges a portable JSON backup into SQLite inside a single transaction.
func (s *Store) ImportLibrary(ctx context.Context, exp LibraryExport) (ImportStats, error) {
	var stats ImportStats
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	ensureItem := func(it domain.ItemSnapshot) error {
		if it.ProviderID == "" || it.MediaID == "" {
			return nil
		}
		title := it.Title
		if title == "" {
			title = it.MediaID
		}
		mt := string(it.MediaType)
		if mt == "" {
			mt = string(domain.MediaOther)
		}
		ts := it.UpdatedAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO items (provider_id, media_id, title, poster_url, year, media_type, synopsis, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(provider_id, media_id) DO UPDATE SET
				title      = CASE WHEN excluded.title != '' AND excluded.title != excluded.media_id THEN excluded.title ELSE items.title END,
				poster_url = CASE WHEN excluded.poster_url != '' THEN excluded.poster_url ELSE items.poster_url END,
				year       = CASE WHEN excluded.year > 0 THEN excluded.year ELSE items.year END,
				media_type = CASE WHEN excluded.media_type != 'other' THEN excluded.media_type ELSE items.media_type END,
				synopsis   = CASE WHEN excluded.synopsis != '' THEN excluded.synopsis ELSE items.synopsis END,
				updated_at = MAX(items.updated_at, excluded.updated_at)
		`, it.ProviderID, it.MediaID, title, it.PosterURL, it.Year, mt, it.Synopsis, ts.Unix())
		return err
	}

	for _, it := range exp.Items {
		if it.ProviderID == "" || it.MediaID == "" {
			continue
		}
		if err := ensureItem(it); err != nil {
			return stats, err
		}
		stats.Items++
	}

	for _, p := range exp.Progress {
		if p.ProviderID == "" || p.MediaID == "" || p.EpisodeID == "" {
			continue
		}
		snap := p.Item
		snap.ProviderID = p.ProviderID
		snap.MediaID = p.MediaID
		if err := ensureItem(snap); err != nil {
			return stats, err
		}
		comp := 0
		if p.Completed {
			comp = 1
		}
		ts := p.UpdatedAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO progress (
				provider_id, media_id, episode_id, episode_title,
				season_num, episode_num, position_sec, duration_sec, completed, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(provider_id, media_id, episode_id) DO UPDATE SET
				episode_title = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.episode_title ELSE progress.episode_title END,
				season_num    = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.season_num ELSE progress.season_num END,
				episode_num   = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.episode_num ELSE progress.episode_num END,
				position_sec  = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.position_sec ELSE progress.position_sec END,
				duration_sec  = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.duration_sec ELSE progress.duration_sec END,
				completed     = CASE WHEN excluded.updated_at >= progress.updated_at THEN excluded.completed ELSE progress.completed END,
				updated_at    = MAX(progress.updated_at, excluded.updated_at)
		`, p.ProviderID, p.MediaID, p.EpisodeID, p.EpisodeTitle, p.SeasonNum, p.EpisodeNum, p.PositionSec, p.DurationSec, comp, ts.Unix()); err != nil {
			return stats, err
		}
		stats.Progress++
	}

	for _, h := range exp.History {
		if h.ProviderID == "" || h.MediaID == "" || h.EpisodeID == "" {
			continue
		}
		snap := h.Item
		snap.ProviderID = h.ProviderID
		snap.MediaID = h.MediaID
		if err := ensureItem(snap); err != nil {
			return stats, err
		}
		ts := h.WatchedAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM history
			WHERE provider_id = ? AND media_id = ? AND episode_id = ? AND watched_at = ?
			LIMIT 1
		`, h.ProviderID, h.MediaID, h.EpisodeID, ts.Unix()).Scan(&exists)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return stats, err
		}
		if exists == 1 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO history (
				provider_id, media_id, episode_id, episode_title,
				season_num, episode_num, position_sec, duration_sec, watched_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, h.ProviderID, h.MediaID, h.EpisodeID, h.EpisodeTitle, h.SeasonNum, h.EpisodeNum, h.PositionSec, h.DurationSec, ts.Unix()); err != nil {
			return stats, err
		}
		stats.History++
	}

	for _, w := range exp.Watchlist {
		if w.ProviderID == "" || w.MediaID == "" {
			continue
		}
		snap := w.Item
		snap.ProviderID = w.ProviderID
		snap.MediaID = w.MediaID
		if err := ensureItem(snap); err != nil {
			return stats, err
		}
		st := w.Status
		if st == "" {
			st = "plan_to_watch"
		}
		ts := w.AddedAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO watchlist (provider_id, media_id, status, added_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(provider_id, media_id) DO UPDATE SET
				status   = excluded.status,
				added_at = MAX(watchlist.added_at, excluded.added_at)
		`, w.ProviderID, w.MediaID, st, ts.Unix()); err != nil {
			return stats, err
		}
		stats.Watchlist++
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

// UpsertPlaybackPreference saves or updates per-title sticky stream/audio/subtitle preferences.
func (s *Store) UpsertPlaybackPreference(ctx context.Context, pref domain.PlaybackPreference) error {
	if strings.TrimSpace(pref.ProviderID) == "" || strings.TrimSpace(pref.MediaID) == "" {
		return nil
	}
	ts := pref.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO playback_prefs (
			provider_id, media_id, server_sig, server_raw, quality,
			stream_mode, audio_mode, audio_lang, sub_lang, sub_source, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider_id, media_id) DO UPDATE SET
			server_sig = COALESCE(NULLIF(excluded.server_sig, ''), playback_prefs.server_sig),
			server_raw = COALESCE(NULLIF(excluded.server_raw, ''), playback_prefs.server_raw),
			quality    = CASE WHEN excluded.quality > 0 THEN excluded.quality ELSE playback_prefs.quality END,
			stream_mode = COALESCE(NULLIF(excluded.stream_mode, ''), playback_prefs.stream_mode),
			audio_mode  = COALESCE(NULLIF(excluded.audio_mode, ''), playback_prefs.audio_mode),
			audio_lang  = COALESCE(NULLIF(excluded.audio_lang, ''), playback_prefs.audio_lang),
			sub_lang    = COALESCE(NULLIF(excluded.sub_lang, ''), playback_prefs.sub_lang),
			sub_source  = COALESCE(NULLIF(excluded.sub_source, ''), playback_prefs.sub_source),
			updated_at  = excluded.updated_at
	`, pref.ProviderID, pref.MediaID, pref.ServerSig, pref.ServerRaw, pref.Quality,
		pref.StreamMode, pref.AudioMode, pref.AudioLang, pref.SubLang, pref.SubSource, ts.Unix())
	return err
}

// GetPlaybackPreference retrieves per-title sticky playback preferences if present.
func (s *Store) GetPlaybackPreference(ctx context.Context, providerID, mediaID string) (domain.PlaybackPreference, bool, error) {
	var pref domain.PlaybackPreference
	var updatedUnix int64
	err := s.db.QueryRowContext(ctx, `
		SELECT provider_id, media_id, server_sig, server_raw, quality,
		       stream_mode, audio_mode, audio_lang, sub_lang, sub_source, updated_at
		FROM playback_prefs
		WHERE provider_id = ? AND media_id = ?
	`, providerID, mediaID).Scan(
		&pref.ProviderID, &pref.MediaID, &pref.ServerSig, &pref.ServerRaw, &pref.Quality,
		&pref.StreamMode, &pref.AudioMode, &pref.AudioLang, &pref.SubLang, &pref.SubSource, &updatedUnix,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return pref, false, nil
	}
	if err != nil {
		return pref, false, err
	}
	pref.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
	return pref, true, nil
}
