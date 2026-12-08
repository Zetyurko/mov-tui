package diag

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/player"
	"github.com/Zetyurko/mov-tui/internal/storage"
)

// Report holds unified environment, binary, storage, and cache diagnostics shared
// between `mov-tui doctor` and the in-app Settings -> About & Diagnostics panel.
type Report struct {
	OS             string
	GoVersion      string
	ConfigDir      string
	ConfigFile     string
	DataDir        string
	DBFile         string
	CacheDir       string
	CacheBytes     int64
	ConfigHealthy  bool
	ConfigErr      string
	DBHealthy      bool
	DBErr          string
	MpvFound       bool
	MpvPath        string
	MpvVersion     string
	MpvHint        string
	FfmpegOptional bool
	FfmpegPath     string
}

// Run collects all diagnostic checks using paths, cfg, and an optional open Store.
// When store is nil, it opens DBFile transiently to verify SQLite health.
func Run(ctx context.Context, paths config.Paths, cfg config.Config, store *storage.Store) Report {
	rep := Report{
		OS:         runtime.GOOS + "/" + runtime.GOARCH,
		GoVersion:  runtime.Version(),
		ConfigDir:  paths.ConfigDir,
		ConfigFile: paths.ConfigFile,
		DataDir:    paths.DataDir,
		DBFile:     paths.DBFile,
		CacheDir:   paths.CacheDir,
		MpvHint:    MpvInstallHint(),
	}

	if _, err := config.Load(paths.ConfigFile); err != nil {
		rep.ConfigErr = err.Error()
	} else {
		rep.ConfigHealthy = true
	}

	probe := player.ProbeMpv(ctx, cfg.Player.MpvPath)
	rep.MpvFound = probe.Found
	rep.MpvPath = probe.Path
	rep.MpvVersion = probe.Version

	if fp, err := exec.LookPath("ffmpeg"); err == nil {
		rep.FfmpegOptional = true
		rep.FfmpegPath = fp
	}

	if store != nil {
		if err := store.CheckHealth(ctx); err != nil {
			rep.DBErr = err.Error()
		} else {
			rep.DBHealthy = true
		}
	} else if paths.DBFile != "" {
		if s, err := storage.Open(ctx, paths.DBFile); err != nil {
			rep.DBErr = err.Error()
		} else {
			if err := s.CheckHealth(ctx); err != nil {
				rep.DBErr = err.Error()
			} else {
				rep.DBHealthy = true
			}
			_ = s.Close()
		}
	}

	rep.CacheBytes = DirSize(paths.CacheDir)
	return rep
}

// MpvInstallHint returns an OS-appropriate mpv installation command hint.
func MpvInstallHint() string {
	switch runtime.GOOS {
	case "windows":
		return "winget install shinchiro.mpv  (or scoop install mpv)"
	case "darwin":
		return "brew install mpv"
	default:
		return "Install mpv via your distro package manager (e.g. apt/pacman/dnf)"
	}
}

// DirSize sums file sizes under root, returning 0 if root does not exist.
func DirSize(root string) int64 {
	if root == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
