package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/adrg/xdg"
	"github.com/pelletier/go-toml/v2"
)

const appName = "mov-tui"

// Paths holds OS-idiomatic directory and file locations resolved via adrg/xdg.
type Paths struct {
	ConfigDir            string
	ConfigFile           string
	LocalPluginsDir      string
	LocalExtractorsDir   string
	DataDir              string
	DBFile               string
	ReposFile            string
	PluginsStateFile     string
	InstalledPluginsDir  string
	InstalledExtractDir  string
	CacheDir             string
}

// Config holds user-configurable settings persisted in config.toml.
type Config struct {
	Player    PlayerConfig   `toml:"player"`
	Plugin    PluginConfig   `toml:"plugin"`
	Subtitles SubtitleConfig `toml:"subtitles"`
	Torrent   TorrentConfig  `toml:"torrent"`
	UI        UIConfig       `toml:"ui"`
	Privacy   PrivacyConfig  `toml:"privacy"`
}

// PrivacyConfig controls incognito mode and local watch-history retention.
type PrivacyConfig struct {
	Incognito      bool `toml:"incognito"`
	HistoryMaxRows int  `toml:"history_max_rows"`
	HistoryMaxDays int  `toml:"history_max_days"`
}

// TorrentConfig configures the built-in pure-Go Torrent-to-HTTP streaming engine.
type TorrentConfig struct {
	MaxCacheMB         int `toml:"max_cache_mb"`
	MaxUploadKB        int `toml:"max_upload_kb"`
	MetadataTimeoutSec int `toml:"metadata_timeout_sec"`
}

// SubtitleConfig controls automatic online subtitle aggregation and mpv styling.
type SubtitleConfig struct {
	Languages []string `toml:"languages"`
	AutoFetch bool     `toml:"auto_fetch"`
	AutoSync  string   `toml:"auto_sync"` // "auto" | "always" | "off"
	Sources   []string `toml:"sources"`
	FontScale float64  `toml:"font_scale"`
	DelaySec  float64  `toml:"delay_sec"`
}

// PlayerConfig configures external mpv playback.
type PlayerConfig struct {
	MpvPath              string `toml:"mpv_path"`
	ExtraArgs            string `toml:"extra_args"`
	PreferredQuality     int    `toml:"preferred_quality"`
	HandshakeTimeoutSec  int    `toml:"handshake_timeout_sec"`
	AutoFallback         bool   `toml:"auto_fallback"`
	AutoPick             bool   `toml:"auto_pick"`
	WatchedThresholdPct  int    `toml:"watched_threshold_pct"`
	AutoNextEpisode      string `toml:"auto_next_episode"`
	ResumeBehavior       string `toml:"resume_behavior"`
	SeamlessNext         bool   `toml:"seamless_next"`
	AutoNextCountdownSec int    `toml:"auto_next_countdown_sec"`
	SkipIntro            string `toml:"skip_intro"` // "ask" | "auto" | "off"
}

// PluginConfig configures sandboxed JS execution and SSRF opt-ins.
type PluginConfig struct {
	TimeoutSec          int      `toml:"timeout_sec"`
	HTTPTimeoutSec      int      `toml:"http_timeout_sec"`
	SearchConcurrency   int      `toml:"search_concurrency"`
	AutoUpdateOnStartup bool     `toml:"auto_update_on_startup"`
	LanguageFilter      string   `toml:"language_filter"`
	AllowPrivate        []string `toml:"allow_private"`
}

// UIConfig configures terminal visual preferences.
type UIConfig struct {
	Theme        string `toml:"theme"`
	DisableMouse bool   `toml:"disable_mouse"`
	Language     string `toml:"language"`
}

// Default returns sane baseline settings.
func Default() Config {
	return Config{
		Player: PlayerConfig{
			MpvPath:              "mpv",
			ExtraArgs:            "--hwdec=auto",
			PreferredQuality:     1080,
			HandshakeTimeoutSec:  10,
			AutoFallback:         true,
			AutoPick:             false,
			WatchedThresholdPct:  90,
			AutoNextEpisode:      "ask",
			ResumeBehavior:       "ask",
			SeamlessNext:         true,
			AutoNextCountdownSec: 5,
			SkipIntro:            "ask",
		},
		Plugin: PluginConfig{
			TimeoutSec:          20,
			HTTPTimeoutSec:      12,
			SearchConcurrency:   4,
			AutoUpdateOnStartup: true,
			LanguageFilter:      "",
			AllowPrivate:        []string{},
		},
		Subtitles: SubtitleConfig{
			Languages: []string{"id", "ind", "en", "eng"},
			AutoFetch: true,
			AutoSync:  "auto",
			Sources:   []string{"opensubtitles-plus", "opensubtitles-rest", "opensubtitles-v3"},
			FontScale: 1.0,
			DelaySec:  0,
		},
		Torrent: TorrentConfig{
			MaxCacheMB:         1024,
			MaxUploadKB:        0,
			MetadataTimeoutSec: 30,
		},
		UI: UIConfig{
			Theme:    "auto",
			Language: "en",
		},
		Privacy: PrivacyConfig{
			Incognito:      false,
			HistoryMaxRows: 1000,
			HistoryMaxDays: 365,
		},
	}
}

// ResolvePaths computes XDG paths anchored to the provided roots (or env/xdg defaults).
func ResolvePaths(configRoot, dataRoot, cacheRoot string) Paths {
	if configRoot == "" {
		if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
			configRoot = v
		} else {
			configRoot = xdg.ConfigHome
		}
	}
	if dataRoot == "" {
		if v := os.Getenv("XDG_DATA_HOME"); v != "" {
			dataRoot = v
		} else {
			dataRoot = xdg.DataHome
		}
	}
	if cacheRoot == "" {
		if v := os.Getenv("XDG_CACHE_HOME"); v != "" {
			cacheRoot = v
		} else {
			cacheRoot = xdg.CacheHome
		}
	}

	cfgDir := filepath.Join(configRoot, appName)
	dataDir := filepath.Join(dataRoot, appName)
	cacheDir := filepath.Join(cacheRoot, appName)

	return Paths{
		ConfigDir:           cfgDir,
		ConfigFile:          filepath.Join(cfgDir, "config.toml"),
		LocalPluginsDir:     filepath.Join(cfgDir, "plugins", "local"),
		LocalExtractorsDir:  filepath.Join(cfgDir, "extractors", "local"),
		DataDir:             dataDir,
		DBFile:              filepath.Join(dataDir, "mov-tui.db"),
		ReposFile:           filepath.Join(dataDir, "repos.json"),
		PluginsStateFile:    filepath.Join(dataDir, "plugins-state.json"),
		InstalledPluginsDir: filepath.Join(dataDir, "plugins", "installed"),
		InstalledExtractDir: filepath.Join(dataDir, "extractors", "installed"),
		CacheDir:            cacheDir,
	}
}

// EnsureDirs creates all required config, data, and cache directories.
func (p Paths) EnsureDirs() error {
	dirs := []string{
		p.ConfigDir,
		p.LocalPluginsDir,
		p.LocalExtractorsDir,
		p.DataDir,
		p.InstalledPluginsDir,
		p.InstalledExtractDir,
		p.CacheDir,
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Load reads config.toml, creating it with defaults if missing.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if err := Save(path, cfg); err != nil {
				return cfg, err
			}
			return cfg, nil
		}
		return cfg, err
	}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return Default(), err
	}
	applyDefaults(&cfg)
	return cfg, nil
}

// Save writes cfg to path atomically via a temp file rename.
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := toml.Marshal(cfg)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func applyDefaults(cfg *Config) {
	def := Default()
	if cfg.Player.MpvPath == "" {
		cfg.Player.MpvPath = def.Player.MpvPath
	}
	if cfg.Player.HandshakeTimeoutSec <= 0 {
		cfg.Player.HandshakeTimeoutSec = def.Player.HandshakeTimeoutSec
	}
	if cfg.Player.WatchedThresholdPct <= 0 || cfg.Player.WatchedThresholdPct > 100 {
		if cfg.Player.WatchedThresholdPct > 100 {
			cfg.Player.WatchedThresholdPct = 100
		} else {
			cfg.Player.WatchedThresholdPct = def.Player.WatchedThresholdPct
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Player.AutoNextEpisode)) {
	case "ask", "auto", "off":
		cfg.Player.AutoNextEpisode = strings.ToLower(strings.TrimSpace(cfg.Player.AutoNextEpisode))
	default:
		cfg.Player.AutoNextEpisode = def.Player.AutoNextEpisode
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Player.ResumeBehavior)) {
	case "ask", "resume", "restart":
		cfg.Player.ResumeBehavior = strings.ToLower(strings.TrimSpace(cfg.Player.ResumeBehavior))
	default:
		cfg.Player.ResumeBehavior = def.Player.ResumeBehavior
	}
	if cfg.Player.AutoNextCountdownSec <= 0 {
		cfg.Player.AutoNextCountdownSec = def.Player.AutoNextCountdownSec
	} else if cfg.Player.AutoNextCountdownSec > 30 {
		cfg.Player.AutoNextCountdownSec = 30
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Player.SkipIntro)) {
	case "ask", "auto", "off":
		cfg.Player.SkipIntro = strings.ToLower(strings.TrimSpace(cfg.Player.SkipIntro))
	default:
		cfg.Player.SkipIntro = def.Player.SkipIntro
	}
	if cfg.Plugin.TimeoutSec <= 0 {
		cfg.Plugin.TimeoutSec = def.Plugin.TimeoutSec
	}
	if cfg.Plugin.HTTPTimeoutSec <= 0 || cfg.Plugin.HTTPTimeoutSec >= cfg.Plugin.TimeoutSec {
		// HTTP timeout must stay shorter than plugin execution timeout so ctx cancels cleanly.
		cfg.Plugin.HTTPTimeoutSec = max(1, cfg.Plugin.TimeoutSec-3)
	}
	if cfg.Plugin.SearchConcurrency <= 0 {
		cfg.Plugin.SearchConcurrency = def.Plugin.SearchConcurrency
	}
	if len(cfg.Subtitles.Languages) == 0 {
		cfg.Subtitles.Languages = append([]string(nil), def.Subtitles.Languages...)
	}
	if cfg.Subtitles.Sources == nil {
		cfg.Subtitles.Sources = append([]string(nil), def.Subtitles.Sources...)
	}
	if cfg.Subtitles.FontScale <= 0 {
		cfg.Subtitles.FontScale = def.Subtitles.FontScale
	}
	if cfg.Torrent.MaxCacheMB <= 0 {
		cfg.Torrent.MaxCacheMB = def.Torrent.MaxCacheMB
	}
	if cfg.Torrent.MaxUploadKB < 0 {
		cfg.Torrent.MaxUploadKB = def.Torrent.MaxUploadKB
	}
	if cfg.Torrent.MetadataTimeoutSec <= 0 {
		cfg.Torrent.MetadataTimeoutSec = def.Torrent.MetadataTimeoutSec
	}
	switch strings.ToLower(strings.TrimSpace(cfg.UI.Theme)) {
	case "auto", "dark", "light":
		cfg.UI.Theme = strings.ToLower(strings.TrimSpace(cfg.UI.Theme))
	default:
		cfg.UI.Theme = def.UI.Theme
	}
	switch strings.ToLower(strings.TrimSpace(cfg.UI.Language)) {
	case "en", "id":
		cfg.UI.Language = strings.ToLower(strings.TrimSpace(cfg.UI.Language))
	default:
		cfg.UI.Language = def.UI.Language
	}
	if cfg.Privacy.HistoryMaxRows < 0 {
		cfg.Privacy.HistoryMaxRows = def.Privacy.HistoryMaxRows
	}
	if cfg.Privacy.HistoryMaxDays < 0 {
		cfg.Privacy.HistoryMaxDays = def.Privacy.HistoryMaxDays
	}
}
