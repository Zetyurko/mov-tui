package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
)

const latestSchemaVersion = 2

var migrations = []string{
	// Version 1: initial library schema (items snapshot, progress upsert, history log, watchlist, cache).
	`CREATE TABLE IF NOT EXISTS items (
		provider_id TEXT NOT NULL,
		media_id    TEXT NOT NULL,
		title       TEXT NOT NULL,
		poster_url  TEXT NOT NULL DEFAULT '',
		year        INTEGER NOT NULL DEFAULT 0,
		media_type  TEXT NOT NULL DEFAULT 'other',
		synopsis    TEXT NOT NULL DEFAULT '',
		updated_at  INTEGER NOT NULL,
		PRIMARY KEY (provider_id, media_id)
	);

	CREATE TABLE IF NOT EXISTS progress (
		provider_id   TEXT NOT NULL,
		media_id      TEXT NOT NULL,
		episode_id    TEXT NOT NULL,
		episode_title TEXT NOT NULL DEFAULT '',
		season_num    INTEGER NOT NULL DEFAULT 0,
		episode_num   INTEGER NOT NULL DEFAULT 0,
		position_sec  REAL NOT NULL DEFAULT 0,
		duration_sec  REAL NOT NULL DEFAULT 0,
		completed     INTEGER NOT NULL DEFAULT 0,
		updated_at    INTEGER NOT NULL,
		PRIMARY KEY (provider_id, media_id, episode_id),
		FOREIGN KEY (provider_id, media_id) REFERENCES items(provider_id, media_id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_progress_updated ON progress(updated_at DESC);

	CREATE TABLE IF NOT EXISTS history (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		provider_id   TEXT NOT NULL,
		media_id      TEXT NOT NULL,
		episode_id    TEXT NOT NULL,
		episode_title TEXT NOT NULL DEFAULT '',
		season_num    INTEGER NOT NULL DEFAULT 0,
		episode_num   INTEGER NOT NULL DEFAULT 0,
		position_sec  REAL NOT NULL DEFAULT 0,
		duration_sec  REAL NOT NULL DEFAULT 0,
		watched_at    INTEGER NOT NULL,
		FOREIGN KEY (provider_id, media_id) REFERENCES items(provider_id, media_id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_history_watched ON history(watched_at DESC, id DESC);

	CREATE TABLE IF NOT EXISTS watchlist (
		provider_id TEXT NOT NULL,
		media_id    TEXT NOT NULL,
		status      TEXT NOT NULL DEFAULT 'plan_to_watch',
		added_at    INTEGER NOT NULL,
		PRIMARY KEY (provider_id, media_id),
		FOREIGN KEY (provider_id, media_id) REFERENCES items(provider_id, media_id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_watchlist_added ON watchlist(added_at DESC);

	CREATE TABLE IF NOT EXISTS catalog_cache (
		cache_key    TEXT PRIMARY KEY,
		payload_json TEXT NOT NULL,
		expires_at   INTEGER NOT NULL
	);`,
	// Version 2: per-title sticky playback preferences for episodic media.
	`CREATE TABLE IF NOT EXISTS playback_prefs (
		provider_id TEXT NOT NULL,
		media_id    TEXT NOT NULL,
		server_sig  TEXT NOT NULL DEFAULT '',
		server_raw  TEXT NOT NULL DEFAULT '',
		quality     INTEGER NOT NULL DEFAULT 0,
		stream_mode TEXT NOT NULL DEFAULT '',
		audio_mode  TEXT NOT NULL DEFAULT '',
		audio_lang  TEXT NOT NULL DEFAULT '',
		sub_lang    TEXT NOT NULL DEFAULT '',
		sub_source  TEXT NOT NULL DEFAULT '',
		updated_at  INTEGER NOT NULL,
		PRIMARY KEY (provider_id, media_id)
	);`,
}

func (s *Store) migrate(ctx context.Context) error {
	var currentVersion int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&currentVersion); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if currentVersion >= latestSchemaVersion {
		return nil
	}

	// Create a consistent single-file snapshot backup before upgrading an existing schema.
	if currentVersion > 0 {
		bakPath := fmt.Sprintf("%s.v%d.bak", s.dbPath, currentVersion)
		if err := backupSQLite(ctx, s.db, bakPath); err != nil {
			return fmt.Errorf("backup before migration: %w", err)
		}
	}

	for v := currentVersion; v < latestSchemaVersion; v++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration v%d: %w", v+1, err)
		}
		// PRAGMA user_version does not support bound parameters in SQLite.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("set user_version=%d: %w", v+1, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func backupSQLite(ctx context.Context, db *sql.DB, bakPath string) error {
	_ = os.Remove(bakPath)
	escaped := strings.ReplaceAll(bakPath, "'", "''")
	_, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped))
	return err
}
