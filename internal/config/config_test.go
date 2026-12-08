package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePathsUsesDataDirForDB(t *testing.T) {
	tmp := t.TempDir()
	cfgRoot := filepath.Join(tmp, "cfg")
	dataRoot := filepath.Join(tmp, "data")
	cacheRoot := filepath.Join(tmp, "cache")

	p := ResolvePaths(cfgRoot, dataRoot, cacheRoot)
	if !strings.HasPrefix(p.DBFile, dataRoot) {
		t.Fatalf("expected DBFile in dataRoot (%s), got %s", dataRoot, p.DBFile)
	}
	if strings.HasPrefix(p.DBFile, cacheRoot) {
		t.Fatalf("DBFile must never live in cacheRoot: %s", p.DBFile)
	}
	if !strings.HasPrefix(p.ConfigFile, cfgRoot) {
		t.Fatalf("expected ConfigFile in cfgRoot (%s), got %s", cfgRoot, p.ConfigFile)
	}
	if err := p.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}
}

func TestLoadSaveRoundTripAndHTTPTimeoutBound(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "mov-tui", "config.toml")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("initial Load failed: %v", err)
	}
	if cfg.Player.MpvPath != "mpv" {
		t.Fatalf("expected default mpv path, got %q", cfg.Player.MpvPath)
	}

	cfg.Plugin.TimeoutSec = 10
	cfg.Plugin.HTTPTimeoutSec = 25 // Invalid: exceeds plugin timeout; Load must clamp it.
	cfg.Plugin.AllowPrivate = []string{"local-jellyfin"}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if loaded.Plugin.HTTPTimeoutSec >= loaded.Plugin.TimeoutSec {
		t.Fatalf("expected HTTPTimeoutSec (%d) < TimeoutSec (%d)", loaded.Plugin.HTTPTimeoutSec, loaded.Plugin.TimeoutSec)
	}
	if len(loaded.Plugin.AllowPrivate) != 1 || loaded.Plugin.AllowPrivate[0] != "local-jellyfin" {
		t.Fatalf("unexpected AllowPrivate: %#v", loaded.Plugin.AllowPrivate)
	}
}

func TestUIConfigDisableMouseDefaultsAndOverride(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "mov-tui", "config.toml")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.UI.DisableMouse {
		t.Fatalf("expected default UI.DisableMouse=false")
	}

	if err := os.WriteFile(cfgPath, []byte("[ui]\ndisable_mouse = true\n"), 0o644); err != nil {
		t.Fatalf("write config failed: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load override failed: %v", err)
	}
	if !loaded.UI.DisableMouse {
		t.Fatalf("expected UI.DisableMouse=true when disable_mouse = true")
	}
}

func TestTorrentConfigDefaultsAndOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "mov-tui", "config.toml")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.Torrent.MaxCacheMB != 1024 || cfg.Torrent.MetadataTimeoutSec != 30 {
		t.Fatalf("unexpected default torrent config: %+v", cfg.Torrent)
	}

	if err := os.WriteFile(cfgPath, []byte("[torrent]\nmax_cache_mb = 512\nmax_upload_kb = 250\nmetadata_timeout_sec = 0\n"), 0o644); err != nil {
		t.Fatalf("write config failed: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load override failed: %v", err)
	}
	if loaded.Torrent.MaxCacheMB != 512 || loaded.Torrent.MaxUploadKB != 250 || loaded.Torrent.MetadataTimeoutSec != 30 {
		t.Fatalf("unexpected overridden torrent config: %+v", loaded.Torrent)
	}
}

func TestSettingsConfigDefaultsNormalizationAndExplicitOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "mov-tui", "config.toml")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.Player.ExtraArgs != "--hwdec=auto" || !cfg.Player.AutoFallback || cfg.Player.AutoPick || cfg.Player.WatchedThresholdPct != 90 || cfg.Player.AutoNextEpisode != "ask" || cfg.Player.ResumeBehavior != "ask" {
		t.Fatalf("unexpected default player settings: %+v", cfg.Player)
	}
	if !cfg.Plugin.AutoUpdateOnStartup || cfg.Plugin.LanguageFilter != "" {
		t.Fatalf("unexpected default plugin settings: %+v", cfg.Plugin)
	}
	if cfg.UI.Language != "en" || cfg.UI.Theme != "auto" {
		t.Fatalf("unexpected default UI settings: %+v", cfg.UI)
	}
	if cfg.Privacy.Incognito || cfg.Privacy.HistoryMaxRows != 1000 || cfg.Privacy.HistoryMaxDays != 365 {
		t.Fatalf("unexpected default privacy settings: %+v", cfg.Privacy)
	}

	raw := `
[player]
extra_args = ""
auto_fallback = false
auto_pick = true
watched_threshold_pct = 120
auto_next_episode = "AUTO"
resume_behavior = "restart"

[plugin]
auto_update_on_startup = false
language_filter = "id,multi"

[ui]
theme = "LIGHT"
language = "id"

[privacy]
incognito = true
history_max_rows = 0
history_max_days = -5
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
		t.Fatalf("write overrides failed: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load override failed: %v", err)
	}
	if loaded.Player.ExtraArgs != "" || loaded.Player.AutoFallback || !loaded.Player.AutoPick || loaded.Player.WatchedThresholdPct != 100 || loaded.Player.AutoNextEpisode != "auto" || loaded.Player.ResumeBehavior != "restart" {
		t.Fatalf("unexpected normalized player overrides: %+v", loaded.Player)
	}
	if loaded.Plugin.AutoUpdateOnStartup || loaded.Plugin.LanguageFilter != "id,multi" {
		t.Fatalf("unexpected plugin overrides: %+v", loaded.Plugin)
	}
	if loaded.UI.Theme != "light" || loaded.UI.Language != "id" {
		t.Fatalf("unexpected UI overrides: %+v", loaded.UI)
	}
	if !loaded.Privacy.Incognito || loaded.Privacy.HistoryMaxRows != 0 || loaded.Privacy.HistoryMaxDays != 365 {
		t.Fatalf("unexpected privacy overrides: %+v", loaded.Privacy)
	}
}
