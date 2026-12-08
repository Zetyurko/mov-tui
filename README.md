# mov-tui

An extensible terminal-based media catalog orchestrator and plugin runner built with Go, Bubble Tea, Lipgloss, and `mpv`.

## Features

- **Adaptive Terminal UI:** Full keyboard and mouse-enabled TUI with Home, Search, Library, and Repos tabs.
- **Extensible Plugin & Addon Runtime:** Runs sandboxed JavaScript plugins (`apiVersion: 1`) via Goja as well as Stremio-protocol addon manifests.
- **External Playback via `mpv`:** Launches and controls `mpv` over JSON IPC for progress tracking, resume prompts, and seamless next-episode transitions.
- **Local Library & History:** Persists watch history, bookmarks, and playback progress locally using SQLite.
- **Subtitle Aggregation:** Fetches and matches external subtitle tracks with automatic timing options.
- **Torrent-to-HTTP Engine:** Built-in pure-Go BitTorrent streaming bridge for local playback of user-provided torrent sources.

## Prerequisites

- [Go](https://go.dev/) (see `go.mod` for toolchain version)
- [`mpv`](https://mpv.io/) available on `PATH` (or configured in `config.toml`)

## Installation

```bash
go install github.com/Zetyurko/mov-tui/cmd/mov-tui@latest
```

Or build from source:

```bash
git clone https://github.com/Zetyurko/mov-tui.git
cd mov-tui
CGO_ENABLED=0 go build ./cmd/mov-tui
```

## Basic Usage

```bash
# Launch the interactive TUI
mov-tui

# Add a remote plugin repository (repo.json) or Stremio manifest URL
mov-tui repo add <url>

# Test a local plugin script
mov-tui plugin test <path>

# Check environment, mpv, and storage diagnostics
mov-tui doctor
```

## Plugin Development

See [docs/plugin-api.md](docs/plugin-api.md) for the `apiVersion: 1` contract and [examples/](examples/) for reference templates, including the public-domain [examples/plugins/internet_archive.js](examples/plugins/internet_archive.js) example.

## Legal Disclaimer

`mov-tui` is a generic media catalog orchestrator and plugin runtime. It **does not** host, bundle, index, or distribute any media content, streams, or third-party scraping plugins. Users are solely responsible for any external repositories, addons, plugins, or media streams they choose to configure and access.
