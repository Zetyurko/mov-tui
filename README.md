<div align="center">

# mov-tui

**A cross-platform, extensible terminal media catalog orchestrator & plugin runner**

[![CI](https://github.com/Zetyurko/mov-tui/actions/workflows/ci.yml/badge.svg)](https://github.com/Zetyurko/mov-tui/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20Linux%20%7C%20macOS-informational)](#prerequisites--installation)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

</div>

---

## Overview

`mov-tui` is a lightweight, keyboard-first terminal streaming orchestrator built in pure Go (`CGO_ENABLED=0`) using [Bubble Tea](https://github.com/charmbracelet/bubbletea), [Lipgloss](https://github.com/charmbracelet/lipgloss), SQLite, and [`mpv`](https://mpv.io/).

Instead of hardcoding media sources, `mov-tui` acts as a neutral client runtime that executes sandboxed JavaScript provider plugins (`apiVersion: 1`) and Stremio-protocol addon manifests, manages playback over `mpv` JSON IPC, and tracks local watch history.

---

## Features

- **Adaptive Terminal UI:** Five-tab interface (`Home`, `Search`, `Library`, `Repos`, `Settings`) with responsive compact, stacked, and wide layouts, Vim/arrow navigation, toggleable mouse support, and English/Indonesian localization.
- **Sandboxed Plugin & Addon Runtime:** Executes user-supplied JavaScript plugins (`apiVersion: 1`) inside a Goja VM with SSRF network guards, plus native support for Stremio-protocol `manifest.json` addons.
- **`mpv` JSON IPC Orchestration:** Controls external `mpv` over Windows Named Pipes or Unix domain sockets for automatic quality selection and downward fallback, resume prompts, watch-progress tracking, seamless next-episode transitions, and skip-intro OSD hooks.
- **Pure-Go BitTorrent Streaming Bridge:** Built-in Torrent-to-HTTP loopback streaming engine (`CGO_ENABLED=0`) for playing user-configured torrent sources without external torrent daemons.
- **Subtitle Aggregation & Live Injection:** Fetches and ranks external subtitle tracks and injects them into active `mpv` sessions via `sub-add` IPC commands.
- **Local-First Library & Scripting CLI:** Persists watch history, bookmarks, and preferences locally in SQLite with incognito mode, retention pruning, and `--json` output for CLI automation.

---

## Prerequisites & Installation

### 1. Install `mpv` (Required)

`mpv` must be available on your `PATH` (or configured via `mpv_path` in `config.toml`):

```bash
# Windows (winget or scoop)
winget install mpv.net   # or: scoop install mpv

# Debian / Ubuntu
sudo apt update && sudo apt install -y mpv

# Arch Linux
sudo pacman -S mpv

# macOS (Homebrew)
brew install mpv
```

### 2. Install `mov-tui`

Requires [Go](https://go.dev/dl/) matching the version in [`go.mod`](go.mod):

```bash
go install github.com/Zetyurko/mov-tui/cmd/mov-tui@latest
```

Or build from source:

```bash
git clone https://github.com/Zetyurko/mov-tui.git
cd mov-tui
CGO_ENABLED=0 go build ./cmd/mov-tui
```

---

## Quick Start & CLI Commands

Run `mov-tui` in any terminal to open the interactive TUI, or use the CLI subcommands:

| Command | Description |
| :--- | :--- |
| `mov-tui` | Launch the interactive TUI |
| `mov-tui -q "<query>"` | Launch the TUI directly into Global Search |
| `mov-tui --no-mouse` | Disable terminal mouse capture |
| `mov-tui search "<query>" [--json]` | Run parallel Global Search across active plugins |
| `mov-tui repo add <url>` | Register a remote `repo.json`, Stremio `manifest.json`, or standalone `.js` plugin |
| `mov-tui repo list [--json]` | List registered repositories |
| `mov-tui repo update` | Refresh registered repo manifests and Stremio addons |
| `mov-tui plugin list [--json]` | List installed and local plugins |
| `mov-tui plugin test <file.js>` | Validate and test a JS plugin (`--home`, `--search`, `--details`, `--streams`, `--allow-private`, `--json`) |
| `mov-tui doctor [--json]` | Inspect `mpv`, `ffmpeg` (optional), XDG directories, config, and SQLite health |
| `mov-tui version [--json]` | Print version, commit, OS/Arch, and plugin API version |

### Plugin Repositories

`mov-tui` ships without bundled providers. To install community plugins (from [`Zetyurko-2/mov-tui-plugins`](https://github.com/Zetyurko-2/mov-tui-plugins)), register the repository manifest and sync it:

```bash
mov-tui repo add https://raw.githubusercontent.com/Zetyurko-2/mov-tui-plugins/main/repo.json
mov-tui repo update
```

You can also add or toggle repositories and individual plugins directly inside the TUI under the **Repos** tab (`4`).

---

## Keyboard Shortcuts

| Key | Action |
| :--- | :--- |
| `1` – `5` | Switch tabs (`Home`, `Search`, `Library`, `Repos`, `Settings`) |
| `↑/k`, `↓/j` | Move cursor up / down |
| `←/h`, `→/l`, `Tab` | Switch panes |
| `Enter` | Open details / select stream / play |
| `/` | Focus search |
| `p` / `]` and `P` / `[` | Next / previous provider |
| `n` / `N` | Next episode / load next page |
| `s` / `a` / `S` | Choose server / audio or dub / subtitles |
| `w` / `d` / `Del` | Toggle watchlist / delete item |
| `c` / `x` | Copy focused URL or title / force stop playback |
| `m` / `F2` | Toggle mouse capture |
| `q` / `Esc` | Back / close modal |
| `?` | Toggle help overlay |
| `Ctrl+C` (2x) | Quit |

---

## Configuration & Data Directories

`mov-tui` stores configuration, plugins, and SQLite state in standard XDG locations. Run `mov-tui doctor` to print the exact paths for your system (`config.toml`, `mov-tui.db`, `repos.json`).

`config.toml` is organized into six sections:

- `[player]` — `mpv_path`, `extra_args`, `preferred_quality`, `auto_fallback`, `auto_pick`, `watched_threshold_pct`, `auto_next_episode`, `seamless_next`, `skip_intro`
- `[plugin]` — `timeout_sec`, `http_timeout_sec`, `search_concurrency`, `auto_update_on_startup`, `language_filter`, `allow_private`
- `[subtitles]` — `languages`, `auto_fetch`, `auto_sync`, `sources`, `font_scale`, `delay_sec`
- `[torrent]` — `max_cache_mb`, `max_upload_kb`, `metadata_timeout_sec`
- `[ui]` — `theme`, `disable_mouse`, `language` (`en` / `id`)
- `[privacy]` — `incognito`, `history_max_rows`, `history_max_days`

---

## Plugin Development

`mov-tui` supports custom JavaScript plugins following the `apiVersion: 1` contract:

- Contract & lifecycle reference: [`docs/plugin-api.md`](docs/plugin-api.md)
- Example repository manifest: [`examples/repo.json`](examples/repo.json)
- Public-domain reference plugin: [`examples/plugins/internet_archive.js`](examples/plugins/internet_archive.js)
- Blank starter template: [`examples/plugins/template_plugin.js`](examples/plugins/template_plugin.js)

Test a plugin locally before registering it:

```bash
mov-tui plugin test examples/plugins/internet_archive.js --home --search "night"
```

---

## Project Structure

```text
.
├── cmd/mov-tui/         # CLI entrypoint & Cobra subcommands
├── docs/                # Plugin API specification & design docs
├── examples/            # Reference plugin templates & example repo.json
└── internal/
    ├── config/          # XDG path resolution & TOML config loader
    ├── diag/            # System diagnostics (mpv, storage, cache)
    ├── domain/          # Core shared models & plugin contracts
    ├── downloader/      # Download abstraction
    ├── player/          # Cross-platform mpv launcher & JSON IPC controller
    ├── plugin/          # Goja JS sandbox, Stremio client & stream aggregator
    ├── repo/            # Remote repo.json & plugin state manager
    ├── skip/            # Intro/outro skip segment helpers
    ├── storage/         # Pure-Go SQLite persistence & migrations
    ├── subtitles/       # Multi-source subtitle fetching & matching
    ├── torrent/         # Pure-Go BitTorrent-to-HTTP streaming engine
    └── tui/             # Bubble Tea models, layouts, modals & keybindings
```

---

## Legal Disclaimer

`mov-tui` is a generic terminal media catalog orchestrator and plugin runtime. It **does not** host, bundle, index, or distribute any media content, streams, or third-party scraping plugins. Users are solely responsible for any external repositories, addons, plugins, or media streams they choose to configure and access.

## License

Licensed under the [MIT License](LICENSE).
