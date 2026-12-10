package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
)

type settingsCategoryID int

const (
	catPlayer settingsCategoryID = iota
	catPlayback
	catPlugins
	catDisplay
	catLibraryPrivacy
	catLanguage
	catAboutDiag
	catCount
)

type settingItemKind int

const (
	settingKindToggle settingItemKind = iota
	settingKindCycle
	settingKindText
	settingKindNumber
	settingKindAction
	settingKindInfo
)

type settingBadgeTone int

const (
	badgeNone settingBadgeTone = iota
	badgeOK
	badgeWarn
	badgeErr
)

type settingRow struct {
	id        string
	label     string
	value     string
	badgeText string
	badgeTone settingBadgeTone
	kind      settingItemKind
	target    settingEditTarget
}

func (m *Model) subLanguageCode() string {
	return subtitles.PrimaryLang(m.deps.Config.Subtitles.Languages)
}

func (m *Model) subLanguageLabel() string {
	code := m.subLanguageCode()
	switch code {
	case "en":
		return "English"
	case "id":
		return m.tr("Indonesian (fallback: English)", "Indonesia (fallback: English)")
	default:
		return fmt.Sprintf("%s (fallback: English)", strings.ToUpper(code))
	}
}

func (m *Model) pluginLangFilterLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return m.tr("All languages", "Semua bahasa")
	case "en,multi":
		return "English + Multi (en,multi)"
	case "id,multi":
		return m.tr("Indonesian + Multi (id,multi)", "Indonesia + Multi (id,multi)")
	case "en":
		return m.tr("English only (en)", "Khusus English (en)")
	case "id":
		return m.tr("Indonesian only (id)", "Khusus Indonesia (id)")
	case "multi":
		return m.tr("Multi-language (multi)", "Multi-bahasa (multi)")
	case "de,multi":
		return m.tr("German + Multi (de,multi)", "Jerman + Multi (de,multi)")
	default:
		return strings.TrimSpace(raw)
	}
}

func (m *Model) settingsCategories() []string {
	return []string{
		m.tr("Player", "Player"),
		m.tr("Playback", "Playback"),
		m.tr("Plugin & Search", "Plugin & Search"),
		m.tr("Display", "Tampilan"),
		m.tr("Library & Privacy", "Library & Privasi"),
		m.tr("Language", "Bahasa"),
		m.tr("About & Diagnostics", "Tentang & Diagnostik"),
	}
}

func (m *Model) settingsItemsForCat(cat settingsCategoryID) []settingRow {
	cfg := m.deps.Config
	switch cat {
	case catPlayer:
		mpvVal := strings.TrimSpace(cfg.Player.MpvPath)
		if mpvVal == "" || mpvVal == "mpv" {
			mpvVal = m.tr("(PATH lookup)", "(cari di PATH)")
		}
		mpvBadge := m.tr("checking...", "memeriksa...")
		mpvTone := badgeWarn
		if !m.mpvProbing {
			if m.mpvProbe.Found {
				if m.mpvProbe.Version != "" {
					mpvBadge = m.tr(
						fmt.Sprintf("✓ mpv %s detected", m.mpvProbe.Version),
						fmt.Sprintf("✓ mpv %s terdeteksi", m.mpvProbe.Version),
					)
				} else {
					mpvBadge = m.tr("✓ mpv detected", "✓ mpv terdeteksi")
				}
				mpvTone = badgeOK
			} else {
				mpvBadge = m.tr("✗ not found", "✗ tidak ditemukan")
				mpvTone = badgeErr
			}
		}
		extra := strings.TrimSpace(cfg.Player.ExtraArgs)
		if extra == "" {
			extra = m.tr("(none)", "(kosong)")
		}
		return []settingRow{
			{
				id:        "mpv_path",
				label:     m.tr("mpv path", "Path mpv"),
				value:     mpvVal,
				badgeText: mpvBadge,
				badgeTone: mpvTone,
				kind:      settingKindText,
				target:    editMpvPath,
			},
			{
				id:     "mpv_extra_args",
				label:  m.tr("mpv extra args", "Argumen tambahan mpv"),
				value:  extra,
				kind:   settingKindText,
				target: editMpvExtraArgs,
			},
			{
				id:     "handshake_timeout",
				label:  m.tr("Handshake timeout", "Timeout handshake"),
				value:  fmt.Sprintf("%ds", cfg.Player.HandshakeTimeoutSec),
				kind:   settingKindNumber,
				target: editHandshakeTimeout,
			},
		}

	case catPlayback:
		qualLbl := "Auto"
		if cfg.Player.PreferredQuality > 0 {
			qualLbl = fmt.Sprintf("%dp", cfg.Player.PreferredQuality)
		}
		return []settingRow{
			{
				id:    "default_quality",
				label: m.tr("Default quality", "Kualitas default"),
				value: qualLbl,
				kind:  settingKindCycle,
			},
			{
				id:    "auto_fallback",
				label: m.tr("Auto-fallback", "Auto-fallback"),
				value: m.onOffLabel(cfg.Player.AutoFallback),
				kind:  settingKindToggle,
			},
			{
				id:    "auto_pick",
				label: m.tr("Auto-pick best stream", "Auto-pick (lewati picker)"),
				value: m.onOffLabel(cfg.Player.AutoPick),
				kind:  settingKindToggle,
			},
			{
				id:     "watched_threshold",
				label:  m.tr("Watched threshold", "Ambang sudah ditonton"),
				value:  fmt.Sprintf("%d%%", cfg.Player.WatchedThresholdPct),
				kind:   settingKindNumber,
				target: editWatchedThreshold,
			},
			{
				id:    "auto_next_episode",
				label: m.tr("Auto next episode", "Auto next episode"),
				value: m.autoNextLabel(cfg.Player.AutoNextEpisode),
				kind:  settingKindCycle,
			},
			{
				id:    "resume_behavior",
				label: m.tr("Resume behavior", "Perilaku resume"),
				value: m.resumeBehaviorLabel(cfg.Player.ResumeBehavior),
				kind:  settingKindCycle,
			},
			{
				id:    "seamless_next",
				label: m.tr("In-mpv seamless next", "Next episode langsung di mpv"),
				value: m.onOffLabel(cfg.Player.SeamlessNext),
				kind:  settingKindToggle,
			},
			{
				id:    "skip_intro",
				label: m.tr("Skip opening/ending", "Lewati opening/ending"),
				value: m.skipIntroLabel(cfg.Player.SkipIntro),
				kind:  settingKindCycle,
			},
		}

	case catPlugins:
		langFilter := m.pluginLangFilterLabel(cfg.Plugin.LanguageFilter)
		return []settingRow{
			{
				id:     "plugin_timeout",
				label:  m.tr("Timeout per plugin", "Timeout per plugin"),
				value:  fmt.Sprintf("%ds", cfg.Plugin.TimeoutSec),
				kind:   settingKindNumber,
				target: editPluginTimeout,
			},
			{
				id:     "search_concurrency",
				label:  m.tr("Parallel searches", "Jumlah pencarian paralel"),
				value:  fmt.Sprintf("%d", cfg.Plugin.SearchConcurrency),
				kind:   settingKindNumber,
				target: editSearchConcurrency,
			},
			{
				id:    "auto_update_startup",
				label: m.tr("Check plugin updates on startup", "Cek update plugin saat startup"),
				value: m.onOffLabel(cfg.Plugin.AutoUpdateOnStartup),
				kind:  settingKindToggle,
			},
			{
				id:    "plugin_lang_filter",
				label: m.tr("Plugin language filter", "Filter bahasa plugin"),
				value: langFilter,
				kind:  settingKindCycle,
			},
			{
				id:    "clear_cache",
				label: m.tr("Clear cache", "Bersihkan cache"),
				value: m.tr("[Run]", "[Jalankan]"),
				kind:  settingKindAction,
			},
		}

	case catDisplay:
		themeLbl := map[string]string{
			"auto":  m.tr("Auto", "Auto"),
			"dark":  m.tr("Dark", "Gelap"),
			"light": m.tr("Light (soft)", "Terang (lembut)"),
		}[cfg.UI.Theme]
		if themeLbl == "" {
			themeLbl = "Auto"
		}
		return []settingRow{
			{
				id:    "theme",
				label: m.tr("Theme", "Tema"),
				value: themeLbl,
				kind:  settingKindCycle,
			},
			{
				id:    "mouse_toggle",
				label: m.tr("Mouse (same as F2/m)", "Mouse (sama dengan F2/m)"),
				value: m.onOffLabel(m.mouseEnabled),
				kind:  settingKindToggle,
			},
		}

	case catLibraryPrivacy:
		rowsVal := fmt.Sprintf("%d", cfg.Privacy.HistoryMaxRows)
		if cfg.Privacy.HistoryMaxRows == 0 {
			rowsVal = m.tr("Unlimited", "Tanpa batas")
		}
		daysVal := m.tr(fmt.Sprintf("%d days", cfg.Privacy.HistoryMaxDays), fmt.Sprintf("%d hari", cfg.Privacy.HistoryMaxDays))
		if cfg.Privacy.HistoryMaxDays == 0 {
			daysVal = m.tr("Unlimited", "Tanpa batas")
		}
		incBadge := ""
		incTone := badgeNone
		if cfg.Privacy.Incognito {
			incBadge = m.tr("NO HISTORY WRITTEN", "TIDAK MENCATAT RIWAYAT")
			incTone = badgeWarn
		}
		return []settingRow{
			{
				id:        "incognito",
				label:     m.tr("Incognito mode", "Mode incognito"),
				value:     m.onOffLabel(cfg.Privacy.Incognito),
				badgeText: incBadge,
				badgeTone: incTone,
				kind:      settingKindToggle,
			},
			{
				id:     "history_max_rows",
				label:  m.tr("History retention (rows)", "Retensi history (baris)"),
				value:  rowsVal,
				kind:   settingKindNumber,
				target: editHistoryMaxRows,
			},
			{
				id:     "history_max_days",
				label:  m.tr("History retention (days)", "Retensi history (hari)"),
				value:  daysVal,
				kind:   settingKindNumber,
				target: editHistoryMaxDays,
			},
			{
				id:    "export_library",
				label: m.tr("Export library to JSON", "Export library ke JSON"),
				value: "[JSON]",
				kind:  settingKindAction,
			},
			{
				id:    "import_library",
				label: m.tr("Import library from JSON", "Import library dari JSON"),
				value: "[JSON]",
				kind:  settingKindAction,
			},
			{
				id:    "clear_history",
				label: m.tr("Clear watch history", "Hapus history"),
				value: m.tr("[Confirm]", "[Konfirmasi]"),
				kind:  settingKindAction,
			},
			{
				id:    "clear_library",
				label: m.tr("Clear entire library", "Hapus seluruh library"),
				value: m.tr("[Confirm]", "[Konfirmasi]"),
				kind:  settingKindAction,
			},
		}

	case catLanguage:
		uiLangVal := "English"
		if m.isID() {
			uiLangVal = "Bahasa Indonesia"
		}
		return []settingRow{
			{
				id:    "ui_language",
				label: m.tr("Language System", "Bahasa Sistem"),
				value: uiLangVal,
				kind:  settingKindCycle,
			},
			{
				id:    "sub_language",
				label: m.tr("Subtitle language", "Bahasa subtitle"),
				value: m.subLanguageLabel(),
				kind:  settingKindCycle,
			},
		}

	case catAboutDiag:
		ver := strings.TrimSpace(m.deps.Version)
		if ver == "" {
			ver = "0.1.0-dev"
		}
		com := strings.TrimSpace(m.deps.Commit)
		if com != "" && com != "none" {
			ver = ver + " (" + com + ")"
		}
		rep := m.diagReport
		mpvLine := m.tr("running check...", "memeriksa...")
		mpvTone := badgeWarn
		dbLine := m.tr("running check...", "memeriksa...")
		dbTone := badgeWarn
		cfgLine := m.tr("ok", "ok")
		cfgTone := badgeOK
		ffLine := m.tr("not checked", "belum dicek")
		ffTone := badgeNone
		cacheSz := "-"
		if m.diagLoaded {
			if rep.MpvFound {
				vStr := ""
				if rep.MpvVersion != "" {
					vStr = " v" + rep.MpvVersion
				}
				mpvLine = fmt.Sprintf("✓ mpv%s (%s)", vStr, rep.MpvPath)
				mpvTone = badgeOK
			} else {
				mpvLine = m.tr("✗ missing — ", "✗ tidak ditemukan — ") + rep.MpvHint
				mpvTone = badgeErr
			}
			if rep.DBHealthy {
				dbLine = "✓ SQLite OK"
				dbTone = badgeOK
			} else {
				dbLine = "✗ " + rep.DBErr
				dbTone = badgeErr
			}
			if rep.ConfigHealthy {
				cfgLine = "✓ config.toml OK"
				cfgTone = badgeOK
			} else if rep.ConfigErr != "" {
				cfgLine = "✗ " + rep.ConfigErr
				cfgTone = badgeErr
			}
			if rep.FfmpegOptional {
				ffLine = fmt.Sprintf("✓ %s (%s)", m.tr("optional", "opsional"), rep.FfmpegPath)
				ffTone = badgeOK
			} else {
				ffLine = m.tr("not found (optional)", "tidak ditemukan (opsional)")
				ffTone = badgeWarn
			}
			cacheSz = formatByteSize(rep.CacheBytes)
		}
		return []settingRow{
			{
				id:    "open_editor",
				label: m.tr("Open config.toml in editor ($EDITOR)", "Buka config.toml di editor ($EDITOR)"),
				value: m.tr("[Open]", "[Buka]"),
				kind:  settingKindAction,
			},
			{
				id:    "refresh_diag",
				label: m.tr("Refresh diagnostics (doctor)", "Muat ulang diagnostik (doctor)"),
				value: m.tr("[Run]", "[Cek]"),
				kind:  settingKindAction,
			},
			{
				id:    "info_version",
				label: m.tr("Version / OS", "Versi / OS"),
				value: fmt.Sprintf("mov-tui %s | %s/%s | API v%d", ver, runtime.GOOS, runtime.GOARCH, domain.CurrentPluginAPIVersion),
				kind:  settingKindInfo,
			},
			{
				id:        "info_config_dir",
				label:     m.tr("Config Dir", "Config Dir"),
				value:     m.deps.Paths.ConfigDir,
				badgeText: cfgLine,
				badgeTone: cfgTone,
				kind:      settingKindInfo,
			},
			{
				id:        "info_data_dir",
				label:     m.tr("Data Dir", "Data Dir"),
				value:     m.deps.Paths.DataDir,
				badgeText: dbLine,
				badgeTone: dbTone,
				kind:      settingKindInfo,
			},
			{
				id:    "info_cache_dir",
				label: m.tr("Cache Dir", "Cache Dir"),
				value: fmt.Sprintf("%s (%s)", m.deps.Paths.CacheDir, cacheSz),
				kind:  settingKindInfo,
			},
			{
				id:        "diag_mpv",
				label:     "Doctor: mpv",
				value:     mpvLine,
				badgeTone: mpvTone,
				kind:      settingKindInfo,
			},
			{
				id:        "diag_ffmpeg",
				label:     "Doctor: ffmpeg",
				value:     ffLine,
				badgeTone: ffTone,
				kind:      settingKindInfo,
			},
		}
	}
	return nil
}

func (m *Model) onOffLabel(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func (m *Model) autoNextLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "auto":
		return m.tr("Auto", "Otomatis")
	case "off":
		return m.tr("Off", "Mati")
	default:
		return m.tr("Ask", "Tanya")
	}
}

func (m *Model) skipIntroLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "auto":
		return m.tr("Auto", "Otomatis")
	case "off":
		return m.tr("Off", "Mati")
	default:
		return m.tr("Prompt [Tab]", "Tanya [Tab]")
	}
}

func (m *Model) resumeBehaviorLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "resume":
		return m.tr("Auto resume", "Otomatis lanjut")
	case "restart":
		return m.tr("Always start over", "Selalu dari awal")
	default:
		return m.tr("Ask", "Tanya")
	}
}

func formatByteSize(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func (m *Model) saveConfigAndApply(reprobeMpv bool) tea.Cmd {
	m.theme = NewTheme(m.deps.Config.UI.Theme)
	m.refreshInputPlaceholders()
	if m.deps.Plugins != nil {
		m.deps.Plugins.SetConcurrency(m.deps.Config.Plugin.SearchConcurrency)
		m.deps.Plugins.SetLanguageFilter(m.deps.Config.Plugin.LanguageFilter)
		m.refreshProvidersFromPluginManager()
	}
	if m.deps.Player != nil {
		m.deps.Player = player.New(m.deps.Config.Player.MpvPath)
	}
	if strings.TrimSpace(m.deps.Paths.ConfigFile) != "" {
		if err := config.Save(m.deps.Paths.ConfigFile, m.deps.Config); err != nil {
			return m.setStatus(m.tr("Failed to save config.toml: ", "Gagal menyimpan config.toml: ") + err.Error())
		}
	}
	if reprobeMpv {
		m.mpvProbeSeq++
		m.mpvProbing = true
		return m.cmdProbeMpv(m.mpvProbeSeq)
	}
	return nil
}

func (m *Model) refreshProvidersFromPluginManager() {
	if m.deps.Plugins == nil {
		return
	}
	prevID := m.activeProviderID
	m.providers = m.deps.Plugins.List()
	m.providerCursor = 0
	if len(m.providers) == 0 {
		m.activeProviderID = ""
		m.homeItems = nil
		m.homeNextPage = ""
		return
	}
	for i, p := range m.providers {
		if p.Manifest().ID == prevID {
			m.providerCursor = i
			return
		}
	}
	m.activeProviderID = m.providers[0].Manifest().ID
	for i, p := range m.providers {
		if p.Manifest().Capabilities.Home {
			m.providerCursor = i
			m.activeProviderID = p.Manifest().ID
			break
		}
	}
}

func (m *Model) handleSettingsMasterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	cats := m.settingsCategories()
	switch {
	case key.Matches(msg, m.keys.Up):
		if m.settingsCatCursor > 0 {
			m.settingsCatCursor--
			m.settingsItemCursor = 0
			m.settingsItemVP.offset = 0
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Down):
		if m.settingsCatCursor < len(cats)-1 {
			m.settingsCatCursor++
			m.settingsItemCursor = 0
			m.settingsItemVP.offset = 0
			m.syncViewports()
		}
	case key.Matches(msg, m.keys.Right), key.Matches(msg, m.keys.Select):
		m.focus = focusDetail
		m.settingsItemCursor = 0
		m.syncViewports()
		if settingsCategoryID(m.settingsCatCursor) == catAboutDiag && !m.diagLoaded && !m.diagLoading {
			m.diagLoading = true
			return m, m.cmdRunDiagnostics()
		}
	}
	return m, nil
}

func (m *Model) handleSettingsDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	items := m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))
	switch {
	case key.Matches(msg, m.keys.Left):
		m.focus = focusMaster
		return m, nil
	case key.Matches(msg, m.keys.Up):
		if m.settingsItemCursor > 0 {
			m.settingsItemCursor--
			m.syncViewports()
		}
		return m, nil
	case key.Matches(msg, m.keys.Down):
		if m.settingsItemCursor < len(items)-1 {
			m.settingsItemCursor++
			m.syncViewports()
		}
		return m, nil
	case msg.String() == "-" || key.Matches(msg, m.keys.SwitchProviderPrev):
		return m, m.stepSelectedSetting(-1)
	case msg.String() == "+" || msg.String() == "=" || key.Matches(msg, m.keys.SwitchProviderNext):
		return m, m.stepSelectedSetting(1)
	case key.Matches(msg, m.keys.Right):
		return m, m.stepSelectedSetting(1)
	case key.Matches(msg, m.keys.Toggle), key.Matches(msg, m.keys.Select):
		return m, m.activateSelectedSetting()
	}
	return m, nil
}

func (m *Model) stepSelectedSetting(delta int) tea.Cmd {
	items := m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))
	if m.settingsItemCursor < 0 || m.settingsItemCursor >= len(items) {
		return nil
	}
	item := items[m.settingsItemCursor]
	switch item.id {
	case "default_quality":
		quals := []int{0, 1080, 720, 480}
		cur := 1
		for i, q := range quals {
			if q == m.deps.Config.Player.PreferredQuality {
				cur = i
				break
			}
		}
		next := ((cur+delta)%len(quals) + len(quals)) % len(quals)
		m.deps.Config.Player.PreferredQuality = quals[next]
		return m.saveConfigAndApply(false)
	case "auto_next_episode":
		opts := []string{"ask", "auto", "off"}
		m.deps.Config.Player.AutoNextEpisode = cycleStringOption(opts, m.deps.Config.Player.AutoNextEpisode, delta)
		return m.saveConfigAndApply(false)
	case "resume_behavior":
		opts := []string{"ask", "resume", "restart"}
		m.deps.Config.Player.ResumeBehavior = cycleStringOption(opts, m.deps.Config.Player.ResumeBehavior, delta)
		return m.saveConfigAndApply(false)
	case "skip_intro":
		opts := []string{"ask", "auto", "off"}
		m.deps.Config.Player.SkipIntro = cycleStringOption(opts, m.deps.Config.Player.SkipIntro, delta)
		return m.saveConfigAndApply(false)
	case "theme":
		opts := []string{"auto", "dark", "light"}
		m.deps.Config.UI.Theme = cycleStringOption(opts, m.deps.Config.UI.Theme, delta)
		return m.saveConfigAndApply(false)
	case "plugin_lang_filter":
		opts := []string{"", "en,multi", "id,multi", "en", "id", "multi", "de,multi"}
		m.deps.Config.Plugin.LanguageFilter = cycleStringOption(opts, m.deps.Config.Plugin.LanguageFilter, delta)
		return m.saveConfigAndApply(false)
	case "ui_language":
		opts := []string{"en", "id"}
		next := cycleStringOption(opts, m.deps.Config.UI.Language, delta)
		m.deps.Config.UI.Language = next
		status := "Language System set to English"
		if next == "id" {
			status = "Bahasa Sistem diubah ke Indonesia"
		}
		return tea.Batch(m.saveConfigAndApply(false), m.setStatus(status))
	case "sub_language":
		opts := []string{"en", "id"}
		next := cycleStringOption(opts, m.subLanguageCode(), delta)
		var status string
		if next == "en" {
			m.deps.Config.Subtitles.Languages = []string{"en", "eng"}
			status = m.tr("Subtitle language set to English", "Bahasa subtitle diubah ke English")
		} else {
			m.deps.Config.Subtitles.Languages = []string{"id", "ind", "en", "eng"}
			status = m.tr("Subtitle language set to Indonesian (fallback: English)", "Bahasa subtitle diubah ke Indonesia (fallback: English)")
		}
		m.subCacheKey = ""
		m.subTracks = nil
		m.subSelectedKey = ""
		return tea.Batch(m.saveConfigAndApply(false), m.setStatus(status))
	case "handshake_timeout":
		m.deps.Config.Player.HandshakeTimeoutSec = clampInt(m.deps.Config.Player.HandshakeTimeoutSec+delta, 1, 120)
		return m.saveConfigAndApply(false)
	case "watched_threshold":
		m.deps.Config.Player.WatchedThresholdPct = clampInt(m.deps.Config.Player.WatchedThresholdPct+delta*5, 50, 100)
		return m.saveConfigAndApply(false)
	case "plugin_timeout":
		m.deps.Config.Plugin.TimeoutSec = clampInt(m.deps.Config.Plugin.TimeoutSec+delta, 3, 120)
		m.deps.Config.Plugin.HTTPTimeoutSec = max(1, m.deps.Config.Plugin.TimeoutSec-3)
		return m.saveConfigAndApply(false)
	case "search_concurrency":
		m.deps.Config.Plugin.SearchConcurrency = clampInt(m.deps.Config.Plugin.SearchConcurrency+delta, 1, 16)
		return m.saveConfigAndApply(false)
	case "history_max_rows":
		m.deps.Config.Privacy.HistoryMaxRows = max(0, m.deps.Config.Privacy.HistoryMaxRows+delta*100)
		return tea.Batch(m.saveConfigAndApply(false), m.cmdPruneHistory())
	case "history_max_days":
		m.deps.Config.Privacy.HistoryMaxDays = max(0, m.deps.Config.Privacy.HistoryMaxDays+delta*30)
		return tea.Batch(m.saveConfigAndApply(false), m.cmdPruneHistory())
	default:
		if item.kind == settingKindToggle {
			return m.activateSelectedSetting()
		}
	}
	return nil
}

func (m *Model) activateSelectedSetting() tea.Cmd {
	items := m.settingsItemsForCat(settingsCategoryID(m.settingsCatCursor))
	if m.settingsItemCursor < 0 || m.settingsItemCursor >= len(items) {
		return nil
	}
	item := items[m.settingsItemCursor]
	switch item.id {
	case "auto_fallback":
		m.deps.Config.Player.AutoFallback = !m.deps.Config.Player.AutoFallback
		return m.saveConfigAndApply(false)
	case "auto_pick":
		m.deps.Config.Player.AutoPick = !m.deps.Config.Player.AutoPick
		return m.saveConfigAndApply(false)
	case "seamless_next":
		m.deps.Config.Player.SeamlessNext = !m.deps.Config.Player.SeamlessNext
		return m.saveConfigAndApply(false)
	case "auto_update_startup":
		m.deps.Config.Plugin.AutoUpdateOnStartup = !m.deps.Config.Plugin.AutoUpdateOnStartup
		return m.saveConfigAndApply(false)
	case "mouse_toggle":
		return m.toggleMousePreference()
	case "incognito":
		m.deps.Config.Privacy.Incognito = !m.deps.Config.Privacy.Incognito
		status := m.tr("Incognito mode OFF", "Mode incognito NONAKTIF")
		if m.deps.Config.Privacy.Incognito {
			status = m.tr("Incognito mode ON (history/progress paused)", "Mode incognito AKTIF (riwayat/progres dijeda)")
		}
		return tea.Batch(m.saveConfigAndApply(false), m.setStatus(status))
	case "clear_cache":
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Clearing cache...", "Membersihkan cache...")), m.cmdClearCache())
	case "export_library":
		defPath := m.defaultBackupPath(true)
		return m.openSettingEditModal(editExportPath, m.tr("Export Library JSON path", "Path Export Library JSON"), defPath)
	case "import_library":
		defPath := m.defaultBackupPath(false)
		return m.openSettingEditModal(editImportPath, m.tr("Import Library JSON path", "Path Import Library JSON"), defPath)
	case "clear_history":
		m.confirmState = confirmPromptState{kind: confirmClearHistory}
		m.modal = modalConfirm
		return nil
	case "clear_library":
		m.confirmState = confirmPromptState{kind: confirmClearLibrary}
		m.modal = modalConfirm
		return nil
	case "open_editor":
		return m.cmdOpenConfigEditor()
	case "refresh_diag":
		m.diagLoading = true
		return tea.Batch(m.setStatus(m.tr("Running diagnostics...", "Menjalankan diagnostik...")), m.cmdRunDiagnostics())
	}

	switch item.kind {
	case settingKindCycle:
		return m.stepSelectedSetting(1)
	case settingKindText, settingKindNumber:
		return m.openSettingEditModal(item.target, item.label, m.currentSettingEditValue(item.target))
	}
	return nil
}

func (m *Model) toggleMousePreference() tea.Cmd {
	m.mouseEnabled = !m.mouseEnabled
	m.deps.Config.UI.DisableMouse = !m.mouseEnabled
	saveCmd := m.saveConfigAndApply(false)
	if m.mouseEnabled {
		return tea.Batch(saveCmd, m.setStatus(m.tr("Mouse enabled (mouse:ON)", "Mouse aktif (mouse:ON)")), tea.EnableMouseCellMotion)
	}
	return tea.Batch(saveCmd, m.setStatus(m.tr("Mouse disabled for text selection (mouse:OFF)", "Mouse nonaktif untuk seleksi teks (mouse:OFF)")), tea.DisableMouse)
}

func (m *Model) defaultBackupPath(stamped bool) string {
	dir := m.deps.Paths.DataDir
	if dir == "" {
		dir = "."
	}
	if stamped {
		return filepath.Join(dir, fmt.Sprintf("mov-tui-library-%s.json", time.Now().Format("20060102-150405")))
	}
	return filepath.Join(dir, "mov-tui-library.json")
}

func (m *Model) currentSettingEditValue(target settingEditTarget) string {
	cfg := m.deps.Config
	switch target {
	case editMpvPath:
		if cfg.Player.MpvPath == "mpv" {
			return ""
		}
		return cfg.Player.MpvPath
	case editMpvExtraArgs:
		return cfg.Player.ExtraArgs
	case editHandshakeTimeout:
		return strconv.Itoa(cfg.Player.HandshakeTimeoutSec)
	case editWatchedThreshold:
		return strconv.Itoa(cfg.Player.WatchedThresholdPct)
	case editPluginTimeout:
		return strconv.Itoa(cfg.Plugin.TimeoutSec)
	case editSearchConcurrency:
		return strconv.Itoa(cfg.Plugin.SearchConcurrency)
	case editPluginLangFilter:
		return cfg.Plugin.LanguageFilter
	case editHistoryMaxRows:
		return strconv.Itoa(cfg.Privacy.HistoryMaxRows)
	case editHistoryMaxDays:
		return strconv.Itoa(cfg.Privacy.HistoryMaxDays)
	default:
		return ""
	}
}

func (m *Model) openSettingEditModal(target settingEditTarget, title, initial string) tea.Cmd {
	m.settingEditKind = target
	m.settingEditTitle = title
	m.settingInput.SetValue(initial)
	m.settingInput.CursorEnd()
	m.settingInput.Focus()
	m.modal = modalSettingEdit
	return textinput.Blink
}

func (m *Model) handleSettingEditModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.modal = modalNone
		m.settingInput.Blur()
		return m, nil
	case "enter":
		val := strings.TrimSpace(m.settingInput.Value())
		m.modal = modalNone
		m.settingInput.Blur()
		return m, m.commitSettingEdit(m.settingEditKind, val)
	}
	var cmd tea.Cmd
	m.settingInput, cmd = m.settingInput.Update(msg)
	return m, cmd
}

func (m *Model) commitSettingEdit(target settingEditTarget, raw string) tea.Cmd {
	switch target {
	case editMpvPath:
		if raw == "" {
			raw = "mpv"
		}
		m.deps.Config.Player.MpvPath = raw
		return m.saveConfigAndApply(true)
	case editMpvExtraArgs:
		m.deps.Config.Player.ExtraArgs = raw
		return m.saveConfigAndApply(false)
	case editHandshakeTimeout:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return m.setStatus(m.tr("Invalid timeout number", "Angka timeout tidak valid"))
		}
		m.deps.Config.Player.HandshakeTimeoutSec = clampInt(n, 1, 120)
		return m.saveConfigAndApply(false)
	case editWatchedThreshold:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			return m.setStatus(m.tr("Threshold must be 1..100", "Ambang harus antara 1..100"))
		}
		m.deps.Config.Player.WatchedThresholdPct = n
		return m.saveConfigAndApply(false)
	case editPluginTimeout:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 2 {
			return m.setStatus(m.tr("Plugin timeout must be >= 2", "Timeout plugin minimal 2 detik"))
		}
		m.deps.Config.Plugin.TimeoutSec = clampInt(n, 2, 120)
		m.deps.Config.Plugin.HTTPTimeoutSec = max(1, m.deps.Config.Plugin.TimeoutSec-3)
		return m.saveConfigAndApply(false)
	case editSearchConcurrency:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return m.setStatus(m.tr("Concurrency must be >= 1", "Jumlah paralel minimal 1"))
		}
		m.deps.Config.Plugin.SearchConcurrency = clampInt(n, 1, 16)
		return m.saveConfigAndApply(false)
	case editPluginLangFilter:
		m.deps.Config.Plugin.LanguageFilter = raw
		return m.saveConfigAndApply(false)
	case editHistoryMaxRows:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return m.setStatus(m.tr("Rows must be >= 0 (0 = unlimited)", "Jumlah baris minimal 0 (0 = tanpa batas)"))
		}
		m.deps.Config.Privacy.HistoryMaxRows = n
		return tea.Batch(m.saveConfigAndApply(false), m.cmdPruneHistory())
	case editHistoryMaxDays:
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return m.setStatus(m.tr("Days must be >= 0 (0 = unlimited)", "Jumlah hari minimal 0 (0 = tanpa batas)"))
		}
		m.deps.Config.Privacy.HistoryMaxDays = n
		return tea.Batch(m.saveConfigAndApply(false), m.cmdPruneHistory())
	case editExportPath:
		if raw == "" {
			return nil
		}
		raw = strings.Trim(raw, `"'`)
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Exporting library...", "Mengexport library...")), m.cmdExportLibrary(raw))
	case editImportPath:
		if raw == "" {
			return nil
		}
		raw = strings.Trim(raw, `"'`)
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Importing library...", "Mengimport library...")), m.cmdImportLibrary(raw))
	}
	return nil
}

func (m *Model) handleConfirmModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch strings.ToLower(msg.String()) {
	case "esc", "n", "q":
		m.modal = modalNone
		m.confirmState = confirmPromptState{}
		return m, nil
	case "enter", "y":
		return m, m.executeConfirmAction(false)
	case "s", "r":
		if m.confirmState.kind == confirmResume {
			return m, m.executeConfirmAction(true)
		}
	}
	return m, nil
}

func (m *Model) executeConfirmAction(startOver bool) tea.Cmd {
	st := m.confirmState
	m.modal = modalNone
	m.confirmState = confirmPromptState{}
	switch st.kind {
	case confirmResume:
		resumeAt := st.resumeAt
		if startOver {
			resumeAt = 0
		}
		return m.launchPlayChain(st.provider, st.details, st.episodes, st.ep, st.streams, resumeAt)
	case confirmAutoNext:
		return m.startStreamLoad(st.ep)
	case confirmClearHistory:
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Clearing watch history...", "Menghapus history...")), m.cmdClearHistory())
	case confirmClearLibrary:
		m.loading = true
		return tea.Batch(m.setStatus(m.tr("Clearing library...", "Menghapus seluruh library...")), m.cmdClearLibrary())
	}
	return nil
}

func (m *Model) launchPlayChain(providerID string, det domain.MediaDetails, episodes []domain.Episode, ep domain.Episode, ordered []domain.StreamSource, resumeAt float64) tea.Cmd {
	if !m.deps.Config.Privacy.Incognito && m.deps.Store != nil && isEpisodicMedia(det, episodes) && len(ordered) > 0 {
		pref := BuildPlaybackPreference(providerID, det.ID, ordered[0], "", "", "")
		pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.deps.Store.UpsertPlaybackPreference(pCtx, pref)
		pCancel()
	}
	m.streamServerExpanded = false
	m.playing = true
	m.playingHardsub = len(ordered) > 0 && ordered[0].Hardsub
	m.playingDetails = det
	m.playingEp = ep
	m.loading = true

	playCmd := m.cmdPlayStreams(providerID, det, episodes, ep, ordered, resumeAt)
	var firstSrv, firstQ string
	var firstTor bool
	if len(ordered) > 0 {
		firstSrv = ordered[0].Server
		firstQ = strings.TrimSpace(ordered[0].QualityLabel)
		if firstQ == "" && ordered[0].Quality > 0 {
			firstQ = fmt.Sprintf("%dp", ordered[0].Quality)
		}
		firstTor = torrent.IsTorrentSource(ordered[0])
	}
	m.playLoad = playLoadState{
		seq:           m.playSeq,
		title:         det.Title,
		episodeTitle:  ep.Title,
		server:        firstSrv,
		quality:       firstQ,
		isTorrent:     firstTor,
		attempt:       1,
		totalAttempts: len(ordered),
		stageStep:     1,
		stageTotal:    3,
		stageLabel:    m.tr("Preparing playback...", "Menyiapkan pemutaran..."),
		startedAt:     time.Now(),
	}
	m.modal = modalPlayLoading
	return tea.Batch(
		m.setStatus(m.tr("Opening mpv...", "Membuka mpv...")),
		playCmd,
	)
}

func cycleStringOption(opts []string, cur string, delta int) string {
	idx := 0
	for i, o := range opts {
		if strings.EqualFold(o, strings.TrimSpace(cur)) {
			idx = i
			break
		}
	}
	next := ((idx+delta)%len(opts) + len(opts)) % len(opts)
	return opts[next]
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (m *Model) renderSettingsMasterInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	contentX := bounds.x + 2
	contentY := bounds.y + 1
	cats := m.settingsCategories()

	lines := []string{
		m.theme.Title.Render(truncateLine(m.tr("Settings", "Pengaturan"), innerW)),
	}
	listH := max(1, innerH-1)
	effOff := effectiveOffset(m.settingsCatVP.offset, m.settingsCatCursor, len(cats), listH, -1)
	for r := 0; r < listH; r++ {
		idx := effOff + r
		if idx >= len(cats) {
			break
		}
		rowY := contentY + len(lines)
		sel := idx == m.settingsCatCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		rowText := truncatePad(prefix+cats[idx], innerW)
		if sel {
			rowText = selectedRowStyle(focused, m.theme).Render(rowText)
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitMasterRow,
			index:  idx,
		})
	}
	return lines
}

func (m *Model) renderSettingsDetailInner(bounds rect, innerW, innerH int, focused bool, hits *[]hitRegion) []string {
	contentX := bounds.x + 2
	contentY := bounds.y + 1
	cats := m.settingsCategories()
	catIdx := clampInt(m.settingsCatCursor, 0, len(cats)-1)
	items := m.settingsItemsForCat(settingsCategoryID(catIdx))

	lines := []string{
		m.theme.Title.Render(truncateLine(cats[catIdx], innerW)),
	}
	hintText := m.tr("Enter/Space: edit or toggle | +/-: step | Esc: categories", "Enter/Space: ubah/toggle | +/-: atur | Esc: kategori")
	listH := max(1, innerH-2)
	effOff := effectiveOffset(m.settingsItemVP.offset, m.settingsItemCursor, len(items), listH, -1)
	for r := 0; r < listH; r++ {
		idx := effOff + r
		if idx >= len(items) {
			break
		}
		it := items[idx]
		rowY := contentY + len(lines)
		sel := idx == m.settingsItemCursor
		prefix := "  "
		if sel {
			prefix = "> "
		}
		var raw string
		if it.kind == settingKindAction {
			raw = fmt.Sprintf("%s%s  %s", prefix, it.label, it.value)
		} else {
			raw = fmt.Sprintf("%s%s: %s", prefix, it.label, it.value)
		}
		if it.badgeText != "" {
			raw += "  " + it.badgeText
		}
		rowText := truncatePad(raw, innerW)
		if sel {
			if focused {
				rowText = m.theme.RowSelectedActive.Padding(0, 0).Render(rowText)
			} else {
				rowText = m.theme.RowSelectedInactive.Padding(0, 0).Render(rowText)
			}
		} else {
			if it.badgeText != "" {
				styledBadge := m.applyBadgeTone(it.badgeText, it.badgeTone)
				rowText = strings.Replace(rowText, it.badgeText, styledBadge, 1)
			} else if it.badgeTone != badgeNone && it.value != "" {
				styledVal := m.applyBadgeTone(it.value, it.badgeTone)
				rowText = strings.Replace(rowText, it.value, styledVal, 1)
			}
		}
		lines = append(lines, rowText)
		*hits = append(*hits, hitRegion{
			bounds: rect{x: contentX, y: rowY, w: innerW, h: 1},
			kind:   hitSettingItem,
			index:  idx,
		})
	}
	if len(lines) < innerH {
		lines = append(lines, m.theme.Muted.Render(truncateLine(hintText, innerW)))
	}
	return lines
}

func (m *Model) applyBadgeTone(txt string, tone settingBadgeTone) string {
	switch tone {
	case badgeOK:
		return m.theme.BadgeOK.Render(txt)
	case badgeWarn:
		return m.theme.BadgeWarn.Render(txt)
	case badgeErr:
		return m.theme.BadgeErr.Render(txt)
	default:
		return txt
	}
}

func (m *Model) confirmModalContent() (title, body, primaryBtn, secondaryBtn, cancelBtn string) {
	switch m.confirmState.kind {
	case confirmResume:
		title = m.tr("Resume Playback?", "Lanjutkan Pemutaran?")
		body = fmt.Sprintf("%s — %s", sanitizeLine(m.confirmState.details.Title), formatDuration(m.confirmState.resumeAt))
		primaryBtn = m.tr("[Enter/Y: Resume]", "[Enter/Y: Lanjut]")
		secondaryBtn = m.tr("[S: Start Over]", "[S: Dari Awal]")
		cancelBtn = m.tr("[Esc: Cancel]", "[Esc: Batal]")
	case confirmAutoNext:
		title = m.tr("Play Next Episode?", "Putar Episode Berikutnya?")
		body = sanitizeLine(m.confirmState.ep.Title)
		primaryBtn = m.tr("[Enter/Y: Play Next]", "[Enter/Y: Putar]")
		cancelBtn = m.tr("[Esc: Cancel]", "[Esc: Batal]")
	case confirmClearHistory:
		title = m.tr("Clear Watch History?", "Hapus History Tontonan?")
		body = m.tr("Deletes all watch history and episode progress (Watchlist stays intact).", "Menghapus semua riwayat & progres tontonan (Watchlist tetap aman).")
		primaryBtn = m.tr("[Enter/Y: Clear History]", "[Enter/Y: Hapus History]")
		cancelBtn = m.tr("[Esc: Cancel]", "[Esc: Batal]")
	case confirmClearLibrary:
		title = m.tr("Clear Entire Library?", "Hapus Seluruh Library?")
		body = m.tr("Deletes ALL history, progress, watchlist, and cached snapshots!", "Menghapus SEMUA history, progres, watchlist, dan metadata tersimpan!")
		primaryBtn = m.tr("[Enter/Y: Clear All]", "[Enter/Y: Hapus Semua]")
		cancelBtn = m.tr("[Esc: Cancel]", "[Esc: Batal]")
	}
	return title, body, primaryBtn, secondaryBtn, cancelBtn
}

