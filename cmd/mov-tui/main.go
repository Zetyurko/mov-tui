package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"
	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/diag"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/downloader"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/plugin"
	"github.com/Zetyurko/mov-tui/internal/repo"
	"github.com/Zetyurko/mov-tui/internal/storage"
	"github.com/Zetyurko/mov-tui/internal/subtitles"
	"github.com/Zetyurko/mov-tui/internal/torrent"
	"github.com/Zetyurko/mov-tui/internal/tui"
	"golang.org/x/term"
)

var (
	version = "0.1.0-dev"
	commit  = "none"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var queryFlag string
	var noMouseFlag bool

	rootCmd := &cobra.Command{
		Use:   "mov-tui",
		Short: "Modular CloudStream-style TUI streaming orchestrator",
		Args:  cobra.NoArgs, // Avoid positional collisions with subcommands; use -q or 'search'.
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTUI(queryFlag, noMouseFlag)
		},
	}
	rootCmd.Flags().StringVarP(&queryFlag, "query", "q", "", "Launch TUI directly into Global Search with query")
	rootCmd.PersistentFlags().BoolVar(&noMouseFlag, "no-mouse", false, "Disable terminal mouse capture")

	rootCmd.AddCommand(
		newSearchCmd(),
		newPluginCmd(),
		newRepoCmd(),
		newDoctorCmd(),
		newVersionCmd(),
	)
	return rootCmd
}

func initRuntime() (config.Paths, config.Config, *storage.Store, *plugin.Manager, *repo.Manager, *player.Player, error) {
	paths := config.ResolvePaths("", "", "")
	if err := paths.EnsureDirs(); err != nil {
		return paths, config.Config{}, nil, nil, nil, nil, err
	}
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		return paths, cfg, nil, nil, nil, nil, err
	}
	store, err := storage.Open(context.Background(), paths.DBFile)
	if err != nil {
		return paths, cfg, nil, nil, nil, nil, err
	}
	httpT := time.Duration(cfg.Plugin.HTTPTimeoutSec) * time.Second
	execT := time.Duration(cfg.Plugin.TimeoutSec) * time.Second
	pm := plugin.NewManager(httpT, execT, cfg.Plugin.SearchConcurrency, false)
	pm.SetLanguageFilter(cfg.Plugin.LanguageFilter)
	rm := repo.NewManager(paths, httpT, false)
	pl := player.New(cfg.Player.MpvPath)
	_, _ = store.PruneHistory(context.Background(), cfg.Privacy.HistoryMaxRows, cfg.Privacy.HistoryMaxDays)
	return paths, cfg, store, pm, rm, pl, nil
}

func runTUI(initialQuery string, noMouse bool) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("mov-tui interactive mode requires a TTY on stdin and stdout (use subcommands with --json when piping)")
	}

	paths, cfg, store, pm, rm, pl, err := initRuntime()
	if err != nil {
		return err
	}
	defer store.Close()

	defer func() {
		if r := recover(); r != nil {
			_, _ = os.Stdout.WriteString("\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1049l")
			panic(r)
		}
	}()

	subMgr := subtitles.NewManager(
		filepath.Join(paths.CacheDir, "subtitles"),
		time.Duration(cfg.Plugin.HTTPTimeoutSec)*time.Second,
		false,
		cfg.Subtitles.Sources,
	)

	torEng := torrent.NewEngine(torrent.Config{
		CacheDir:             filepath.Join(paths.CacheDir, "torrent"),
		MaxCacheBytes:        int64(cfg.Torrent.MaxCacheMB) * 1024 * 1024,
		MaxUploadBytesPerSec: int64(cfg.Torrent.MaxUploadKB) * 1024,
		MetadataTimeout:      time.Duration(cfg.Torrent.MetadataTimeoutSec) * time.Second,
	})
	_ = torEng.SweepStale()
	defer torEng.Close()

	var prog *tea.Program
	model := tui.NewModel(tui.AppDeps{
		Config:       cfg,
		Paths:        paths,
		Store:        store,
		Plugins:      pm,
		Repos:        rm,
		Player:       pl,
		Subtitles:    subMgr,
		Torrent:      torEng,
		Downloader:   downloader.NewStub(),
		Version:      version,
		Commit:       commit,
		InitialQuery: initialQuery,
		NoMouse:      noMouse,
		Send: func(msg tea.Msg) {
			if prog != nil {
				prog.Send(msg)
			}
		},
	})
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if !cfg.UI.DisableMouse && !noMouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	prog = tea.NewProgram(model, opts...)
	_, err = prog.Run()
	return err
}

func newSearchCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Run parallel Global Search across active plugins",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !asJSON {
				noMouse, _ := cmd.Flags().GetBool("no-mouse")
				return runTUI(args[0], noMouse)
			}
			_, cfg, store, pm, rm, _, err := initRuntime()
			if err != nil {
				return err
			}
			defer store.Close()
			if _, _, err := rm.SyncAndLoad(pm, cfg); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			groups := pm.GlobalSearch(ctx, args[0], "1")
			return writeJSONOut(cmd, groups)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output Global Search results as JSON without launching TUI")
	return cmd
}

func newPluginCmd() *cobra.Command {
	pluginCmd := &cobra.Command{
		Use:   "plugin",
		Short: "Inspect and test JS plugins",
	}

	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List installed and local plugins",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, cfg, store, pm, rm, _, err := initRuntime()
			if err != nil {
				return err
			}
			defer store.Close()
			all, warnings, err := rm.SyncAndLoad(pm, cfg)
			if err != nil {
				return err
			}
			if listJSON {
				return writeJSONOut(cmd, map[string]any{"plugins": all, "warnings": warnings})
			}
			for _, p := range all {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\tv%s\tapi:%d\tenabled:%v\tlocal:%v\t%s\n",
					p.ID, p.Version, p.APIVersion, p.Enabled, p.IsLocal, p.FilePath)
			}
			for _, w := range warnings {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "Output JSON")

	var (
		runHome      bool
		searchQ      string
		detailsID    string
		streamsMedia string
		episodeKey   string
		allowPrivate bool
		testJSON     bool
	)
	testCmd := &cobra.Command{
		Use:   "test <file.js>",
		Short: "Execute and validate a JS plugin against apiVersion 1",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPluginTest(cmd, args[0], runHome, searchQ, detailsID, streamsMedia, episodeKey, allowPrivate, testJSON)
		},
	}
	testCmd.Flags().BoolVar(&runHome, "home", false, "Invoke getHome('1')")
	testCmd.Flags().StringVar(&searchQ, "search", "", "Invoke search(query, '1')")
	testCmd.Flags().StringVar(&detailsID, "details", "", "Invoke getDetails(mediaId) and getEpisodes(mediaId, '1')")
	testCmd.Flags().StringVar(&streamsMedia, "streams", "", "Invoke getStreams(mediaId, episodeKey)")
	testCmd.Flags().StringVar(&episodeKey, "episode", "main", "Episode key used with --streams")
	testCmd.Flags().BoolVar(&allowPrivate, "allow-private", false, "Permit loopback/private IPs in SSRF guard for local testing")
	testCmd.Flags().BoolVar(&testJSON, "json", false, "Output structured JSON report")

	pluginCmd.AddCommand(listCmd, testCmd)
	return pluginCmd
}

func runPluginTest(cmd *cobra.Command, filePath string, runHome bool, searchQ, detailsID, streamsMedia, episodeKey string, allowPrivate, asJSON bool) error {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	opts := plugin.SandboxOptions{
		ExecTimeout:  20 * time.Second,
		HTTPTimeout:  12 * time.Second,
		AllowPrivate: allowPrivate,
	}
	prov, err := plugin.CompileJSProvider(filePath, string(raw), opts)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	report := map[string]any{
		"manifest": prov.Manifest(),
	}

	if runHome {
		res, err := prov.GetHome(ctx, "1")
		if err != nil {
			return err
		}
		report["home"] = res
	}
	if searchQ != "" {
		res, err := prov.Search(ctx, searchQ, "1")
		if err != nil {
			return err
		}
		report["search"] = res
	}
	if detailsID != "" {
		det, err := prov.GetDetails(ctx, detailsID)
		if err != nil {
			return err
		}
		eps, err := prov.GetEpisodes(ctx, detailsID, "1")
		if err != nil {
			return err
		}
		report["details"] = det
		report["episodes"] = eps
	}
	if streamsMedia != "" {
		mgr := plugin.NewManager(opts.HTTPTimeout, opts.ExecTimeout, 2, allowPrivate)
		mgr.RegisterProvider(prov)
		streams, warnings, err := mgr.ResolveStreams(ctx, prov.Manifest().ID, streamsMedia, episodeKey)
		if err != nil {
			return err
		}
		report["streams"] = streams
		if len(warnings) > 0 {
			report["streamWarnings"] = warnings
		}
	}
	report["logs"] = prov.RecentLogs()

	if asJSON {
		return writeJSONOut(cmd, report)
	}
	mf := prov.Manifest()
	fmt.Fprintf(cmd.OutOrStdout(), "Manifest OK: %s (%s v%s, apiVersion=%d)\n", mf.Name, mf.ID, mf.Version, mf.APIVersion)
	pretty, _ := json.MarshalIndent(report, "", "  ")
	fmt.Fprintln(cmd.OutOrStdout(), string(pretty))
	return nil
}

func newRepoCmd() *cobra.Command {
	repoCmd := &cobra.Command{
		Use:   "repo",
		Short: "Manage remote plugin repositories",
	}

	addCmd := &cobra.Command{
		Use:   "add <repo.json-or-stremio-manifest-url>",
		Short: "Fetch and register a remote repo.json or Stremio addon manifest.json",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, store, _, rm, _, err := initRuntime()
			if err != nil {
				return err
			}
			defer store.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			res, err := rm.AddSource(ctx, args[0])
			if err != nil {
				return err
			}
			if res.Kind == "stremio" {
				fmt.Fprintf(cmd.OutOrStdout(), "Added Stremio addon %q (%s)\n", res.Plugin.Name, res.Plugin.ID)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Added repository %q (%d plugins, %d extractors)\n", res.Repo.Name, len(res.Repo.Plugins), len(res.Repo.Extractors))
			return nil
		},
	}

	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List registered repositories",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, store, _, rm, _, err := initRuntime()
			if err != nil {
				return err
			}
			defer store.Close()
			repos, err := rm.ListRepos()
			if err != nil {
				return err
			}
			if listJSON {
				return writeJSONOut(cmd, repos)
			}
			for _, r := range repos {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", r.Name, r.URL)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "Output JSON")

	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Refresh registered repo manifests",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, store, _, rm, _, err := initRuntime()
			if err != nil {
				return err
			}
			defer store.Close()
			repos, err := rm.ListRepos()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			for _, r := range repos {
				mf, err := rm.AddRepo(ctx, r.URL)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "failed %s: %v\n", r.URL, err)
					continue
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Refreshed %s (%d plugins)\n", mf.Name, len(mf.Plugins))
			}
			for _, w := range rm.SyncStremioAddons(ctx) {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
			}
			return nil
		},
	}

	repoCmd.AddCommand(addCmd, listCmd, updateCmd)
	return repoCmd
}

func newDoctorCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check environment dependencies (mpv, XDG paths, SQLite)",
		RunE: func(cmd *cobra.Command, args []string) error {
			paths := config.ResolvePaths("", "", "")
			_ = paths.EnsureDirs()
			cfg, _ := config.Load(paths.ConfigFile)
			rep := diag.Run(context.Background(), paths, cfg, nil)

			report := map[string]any{
				"os":              rep.OS,
				"mpvFound":        rep.MpvFound,
				"mpvVersion":      rep.MpvVersion,
				"mpvPath":         rep.MpvPath,
				"mpvInstallHint":  rep.MpvHint,
				"ffmpegOptional":  rep.FfmpegOptional,
				"ffmpegPath":      rep.FfmpegPath,
				"configDir":       rep.ConfigDir,
				"dataDir":         rep.DataDir,
				"dbFile":          rep.DBFile,
				"dbHealthy":       rep.DBHealthy,
				"configHealthy":   rep.ConfigHealthy,
				"cacheBytes":      rep.CacheBytes,
			}

			if asJSON {
				return writeJSONOut(cmd, report)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OS/Arch:    %s\n", rep.OS)
			fmt.Fprintf(cmd.OutOrStdout(), "Config Dir: %s (healthy=%v)\n", rep.ConfigDir, rep.ConfigHealthy)
			fmt.Fprintf(cmd.OutOrStdout(), "Data Dir:   %s\n", rep.DataDir)
			fmt.Fprintf(cmd.OutOrStdout(), "SQLite DB:  %s (healthy=%v)\n", rep.DBFile, rep.DBHealthy)
			if rep.MpvFound {
				ver := ""
				if rep.MpvVersion != "" {
					ver = " v" + rep.MpvVersion
				}
				fmt.Fprintf(cmd.OutOrStdout(), "mpv:        OK%s (%s)\n", ver, rep.MpvPath)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "mpv:        MISSING (required) — %s\n", rep.MpvHint)
			}
			if rep.FfmpegOptional {
				fmt.Fprintf(cmd.OutOrStdout(), "ffmpeg:     OK (%s, optional)\n", rep.FfmpegPath)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "ffmpeg:     not found (optional)\n")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output JSON")
	return cmd
}

func newVersionCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print mov-tui version and build metadata",
		RunE: func(cmd *cobra.Command, args []string) error {
			info := map[string]any{
				"version":          version,
				"commit":           commit,
				"goos":             runtime.GOOS,
				"goarch":           runtime.GOARCH,
				"pluginApiVersion": domain.CurrentPluginAPIVersion,
			}
			if asJSON {
				return writeJSONOut(cmd, info)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "mov-tui %s (%s) %s/%s plugin-api=v%d\n",
				version, commit, runtime.GOOS, runtime.GOARCH, domain.CurrentPluginAPIVersion)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output JSON")
	return cmd
}

func writeJSONOut(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
