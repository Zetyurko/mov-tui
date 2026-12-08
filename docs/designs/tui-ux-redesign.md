# `mov-tui` UI/UX Redesign

*   **Author:** Zetyurko
*   **Status:** Proposed
*   **Date:** 2026-12-01

--------------------------------------------------------------------------------

## Overview

`mov-tui` is a cross-platform terminal streaming orchestrator built with Go, Bubble Tea, and Lipgloss, using `mpv` over JSON IPC for external video playback. This design covers a complete redesign of the terminal interface (`internal/tui`, startup options in `cmd/mov-tui`, `UIConfig` in `internal/config`, direct dependency declarations in `go.mod`, and mutex serialization in `internal/repo`) so users can browse providers, search titles, preview metadata, manage their library, and launch playback across Windows CMD/PowerShell (`80x24`), Windows Terminal (`120x30+`), narrower panes (`<72` cols or `<22` rows), and wider Unix terminals using keyboard or mouse.

User-facing interactive controls and status notices follow the application's existing Indonesian copy convention (e.g., `cari`, `bantuan`, `kembali`, `Putar`, `Muat Lagi`, `Sumber hilang`), while primary domain and tab names (`Home`, `Search`, `Library`, `Repos`, `Continue Watching`, `History`, `Watchlist`) remain English.

## The Problem

In the current interface (`internal/tui/app.go`), five structural defects disrupt navigation from startup through playback:

1. **Vertical overflow and unbounded rendering:** `Model.View()` ignores terminal height (`m.height`) and renders complete lists without scroll windowing. Returning 20 items from Home or Search pushes the tab bar off the top of the screen, lets the footer float arbitrarily, and wraps long titles across multiple lines.
2. **Focus traps and 4-step movie playback:** The application starts with focus trapped on the `Providers` pane (often containing 1 item) rather than the catalog. `TabSearch` does not visually distinguish typing vs. navigation mode, and playing a 1-episode film requires entering a full-screen `inDetails` view, selecting `"Full Movie"`, opening a stream popup, and confirming playback.
3. **Destructive modal replacement:** Opening streams, help, repo input, or plugin logs discards the background view (`renderModal(_ string)`) and draws an uncentered box in the top-left corner, erasing screen context.
4. **Missing mouse support and minimal keyhint bar:** `Update` ignores `tea.MouseMsg` events, so clicking tabs, rows, buttons, or scrolling with the mouse wheel does nothing. The bottom bar prints only `"Tekan '?' untuk bantuan | 'q' keluar"` without active-mode hints or cursor position counters.
5. **Upward quality jumps and async/locking defects:** `handleModalKey` rotates a flat stream slice (`m.streams[m.streamCursor:] + ...`), allowing a chosen `720p` stream to fall back upward to `1080p`. `cmdRefreshProgress` reuses `detailsLoadedMsg`, resetting `epCursor` and clearing `nextEpisode` after playback finishes. Synchronous SQLite calls run inside `Update()`, `totalW := max(44, m.width-4)` overflows terminals narrower than 48 columns, and the `⏳` glyph breaks column alignment in legacy Windows CMD (`conhost.exe`).

The proposed solution clamps every frame to `(m.width, m.height)`, replaces `inDetails` screen-swaps with a text-only master-detail layout, adds debounced cached previews off the SQLite lock, enables pure-layout mouse click/wheel input with a runtime toggle and clean clipboard copy, preserves `/` and `Esc` search workflows, overlays viewport-clamped centered modals, renders contextual keyhints, and groups stream selection by quality with strict downward fallback.

## Goals

*   **Strict terminal viewport bounds:** Fit header, body, and footer within `m.width x m.height` across Compact (`<72` cols or `<22` rows), Stacked (`72–99` cols, `>=22` rows, including `80x24` CMD/PowerShell), and Wide (`>=100` cols) terminals using virtualized scrolling and single-line row truncation.
*   **Text-only master-detail browsing without context switching:** Display live text previews (title, year, type, watchlist status, synopsis, progress/episode summary) alongside the active list across `Home`, `Search`, `Library`, and `Repos`, adapting side-by-side (`Wide`), top/bottom (`Stacked`), or single active pane (`Compact`).
*   **Predictable primary-action `Enter` behavior:** In `Home`, `Search`, and `Watchlist`, pressing `Enter` on a single-episode movie (`len(episodes) == 1 && epNextPage == ""`) opens the quality picker directly; pressing `Enter` on a multi-episode series (or paginated list) moves focus to the Detail episode list. In `Continue Watching` and `History`, pressing `Enter` opens the quality picker directly for the recorded `EpisodeKey`.
*   **Keyboard and mouse parity with clipboard fallbacks:** Enable `tea.WithMouseCellMotion()` by default (`--no-mouse` / config opt-out supported), ignore pure cursor-motion events (`MouseActionMotion`), provide an `m` runtime toggle (`tea.DisableMouse()` / `tea.EnableMouseCellMotion()`), keep `Shift+drag` copy available, and add `[c]` border-free clipboard copy for titles/URLs/errors.
*   **Preserved `/` and `Esc` search flow:** `/` activates the search input from any non-modal view, `Enter` executes search and blurs the input, and `Esc` exits typing mode back to list/tab navigation while keeping results intact.
*   **Viewport-clamped centered modals and contextual footer:** Render scrollable modals centered over preserved underlying panes (`charmbracelet/x/ansi`), trap modal input, and display a 1-row dynamic footer with active keyhints, cursor counts, mouse state, and printable ASCII spinner tokens (`|`, `/`, `-`, `\`).
*   **Manual quality choice with strict downward server fallback:** Group streams by integer quality tier (default highlight from `cfg.Player.PreferredQuality`), cascading across servers in that tier and strictly lower explicit numeric tiers—never jumping upward to a higher resolution or into unparsed adaptive `"Auto"` streams.
*   **Async correctness and lock-free `Update()`:** Isolate post-playback updates in `progressRefreshedMsg`, key updates by `(providerID, mediaID)`, keep synchronous SQLite I/O out of `Update()`, guard concurrent `mpv` launches, and synchronize `repo.Manager` state writes.

## Non-Goals

*   No ASCII-art, Sixel, Kitty, or iTerm2 image/poster rendering; the interface stays text-only.
*   No changes to the JS Plugin API v1 contract (`domain.Provider` in `internal/domain/types.go`), sandbox bridges, or existing plugin files.
*   No built-in video playback inside the terminal; `mpv` remains an external detached player via JSON IPC.
*   No upgrade to `lipgloss` v2 alpha APIs (`go.mod` stays on `lipgloss v1.0.0`, promoting direct import of already-pinned `charmbracelet/x/ansi v0.8.0`).
*   No built-in `ffmpeg` media downloader implementation.

## Domain Terms & Existing Collaborators

*   **Provider:** A streaming media source exposed by an enabled JS plugin implementing `domain.Provider` (`Search`, `GetHome`, `GetDetails`, `GetEpisodes`, `GetStreams`).
*   **Plugin:** A JavaScript module managed by `Plugin Manager` (`internal/plugin`) — either installed from a Repo or placed locally — that provides one `Provider` and/or stream extractors.
*   **Repo (Repository):** A remote or local plugin index (`manifest`) managed by `Repos` (`internal/repo.Manager`) that installs, updates, and persists enable/disable state (`plugins-state.json`).
*   **`AppDeps`:** Dependency container passed into `NewModel(deps AppDeps)` containing `Store` (SQLite persistence in `internal/storage`), `Repos` (`repo.Manager`), `Plugins` (`Plugin Manager`), `Player` (`mpv` launcher), and `Cfg` (`cfg.Player.PreferredQuality` and UI/mouse preferences).
*   **Preserved Existing Keys (`KeyMap`):** Tab switches (`1–4`), `/` search, `j`/`k`/`h`/`l` (alias for `←`/`→`), `w` toggle watchlist, `a` add repository modal, `u` sync/update repos, `Space` toggle plugin active state in `Repos`, `L` view plugin logs modal, `n` play next episode, `N` load next page (`[Muat Lagi N]`), `?` help modal, and `q` quit.

## Critical User Journeys (CUJs)

### CUJ 1: Browsing Home and Watching a Movie (1-Episode Item)

*   **Given:** The user launches `mov-tui` in an `80x24` CMD window or `120x30` Windows Terminal with at least one enabled provider (such as `internet-archive`).
*   **When:** Initial home loading finishes (`Home` catalog receives initial focus), the user moves down the list via `j`/`↓` or mouse wheel/click, pauses `>=200ms` so the debounced preview loads into the Detail pane, reads the preview, and presses `Enter` on a 1-episode movie.
*   **Then:** The terminal frame keeps the top tab bar visible without line wrapping or overflow, the preview updates without blocking keystrokes, the centered Quality Picker modal opens directly over the preserved Home screen, choosing a quality (e.g., `480p`) launches `mpv` with auto-fallback across servers at that tier and strictly lower explicit tiers, and exiting `mpv` returns to the preserved state with updated progress and watchlist flags.

### CUJ 2: Browsing a Multi-Episode Series and Advancing to Next Episode

*   **Given:** The user selects a series with multiple episodes in `Home`, `Search`, or `Library`.
*   **When:** The user presses `Enter` on the series in the Master pane, navigates the episode list in the Detail pane using `j`/`k` or mouse click/wheel, selects an episode, picks a quality, reaches playback completion (`>=90%` watched position or natural EOF, recorded via `mpv` IPC), and closes `mpv`.
*   **Then:** Pressing `Enter` shifts focus to the Detail episode list without replacing the Master pane (at `>=72x22`), progress refreshes via `progressRefreshedMsg` without resetting `epCursor` or clearing `nextEpisode` (the episode immediately following the latest `>=90%`-completed episode), `[Next Ep n]` appears in Detail, and pressing `n` launches the next episode using the same quality-locked fallback rules.

### CUJ 3: Global Search with `/`, `Esc`, and Mouse

*   **Given:** The user is on any tab outside an active modal.
*   **When:** The user presses `/` (or clicks the Search input bar on `TabSearch`), types `"Robin Hood"`, presses `Enter`, presses `Esc` to exit text input, and uses `j`/`k`, mouse scroll, or clicks a result row.
*   **Then:** While `searchEditing == true`, keys including `q` and `1–4` enter the text field rather than triggering global shortcuts; `Enter` executes parallel provider search and blurs the input while preserving results; `Esc` exits typing without clearing results; and non-selectable provider group headers stay aligned with selectable item indices and mouse hit targets.

### CUJ 4: Quality Choice with Strict Downward Server Fallback

*   **Given:** An episode returns `1080p` (1 server), `720p` (2 servers), `480p` (1 server), and `Auto` (`Quality == 0`, 1 adaptive HLS server), where both `720p` servers fail and `480p` works.
*   **When:** The user manually selects `720p` in the Quality Picker modal.
*   **Then:** `mov-tui` attempts `720p` server #1, falls back to `720p` server #2, cascades strictly downward to `480p`, and never attempts `1080p` or unparsed `Auto` (`0`) adaptive streams.

### CUJ 5: Standard `80x24` CMD/PowerShell Usage, Clipboard Copy, and Mouse Toggle

*   **Given:** The user runs `mov-tui` inside an `80x24` Windows CMD/PowerShell window and wants to copy a title, stream URL, or error notice.
*   **When:** The user inspects the `80x24` stacked layout, presses `c` for clean clipboard copy or presses `m` to toggle mouse capture off, drags to copy text in CMD, and presses `m` again to re-enable mouse clicks/wheel.
*   **Then:** All borders, tabs, master rows, detail preview, and contextual footer fit inside `80x24` without line wrapping, `m` invokes `tea.DisableMouse()` / `tea.EnableMouseCellMotion()` with footer status (`mouse:OFF` / `mouse:ON`), `c` copies raw text free of box-drawing borders (`│`), and `Shift+drag` remains available while mouse capture is on.

## Technical Plan (Architecture)

### 1. Package & File Structure

`internal/tui/app.go` (1,123 lines) will be replaced by cohesive, single-responsibility files within `internal/tui`, keeping existing public signatures (`AppDeps`, `Model`, `NewModel`, `Tab`, `DefaultTheme`, `DefaultKeyMap`) compatible with `cmd/mov-tui/main.go`:

*   `model.go`: `Model` state machine, `paneFocus`, `activeProviderID`, `playing` session lock, `pendingOpen` intent, bounded `previewCache`, and `NewModel` (including `initialQuery` support).
*   `update.go`: Top-level `Update`, keyboard routing (`handleKey`, `/` + `Esc` search transitions, `c` copy, `m` toggle), mouse hit-dispatch (`handleMouse` skipping `MouseActionMotion`), and async message handlers keyed by `(providerID, mediaID)`.
*   `layout.go`: Pure `layoutFrame` calculator across all 3 responsive tiers (`headerRect`, `masterRect`, `detailRect`, `modalRect`, `hitRegions`), `listViewport` virtual scrolling + single-line `ansi.Truncate` + string control/ANSI sanitization, and `overlayCenter` ANSI-preserving modal compositor.
*   `streams_modal.go`: Quality-tier grouping (`QualityLabel` normalization), `cfg.Player.PreferredQuality` pre-selection, strict downward fallback chain builder (isolating `"Auto"`), and `→`/`s` server expansion.
*   `views.go`: Bounded Master pane renderers for `Home`, `Search` (`rowMapping` for non-selectable headers), `Library` (sub-tabs + `[Sumber hilang]`), and `Repos` (repos + plugins list).
*   `views_detail.go`: Shared Detail/Preview pane renderer (metadata, clickable action buttons `[Putar]`, `[Watchlist w]`, `[Next Ep n]`, `[Muat Lagi N]`, bounded/scrollable synopsis, and virtualized episodes) across media tabs and `Repos` metadata/actions.
*   `styles.go`, `keymap.go`, `messages.go`: Printable ASCII spinner tokens (`spinner.Line`), active/inactive selection styles, `MouseToggle` (`m`), `Copy` (`c`), `SwitchProviderPrev`/`Next` (`[`/`]`), `progressRefreshedMsg`, unified `detailsLoadedMsg` (`seq`, `openOnLoad`), and async SQLite/repo commands.
*   `cmd/mov-tui/main.go`: Enable `tea.WithMouseCellMotion()` unless `--no-mouse` or `cfg.UI.DisableMouse` disables mouse capture, plus panic-safe terminal restore.
*   `internal/config/config.go` & `go.mod`: Add `UIConfig.DisableMouse` (`disable_mouse` in `config.toml`, default `false`) and promote `charmbracelet/x/ansi` + `github.com/atotto/clipboard` from `// indirect` to direct `require`.
*   `internal/repo/manager.go`: Mutex guard around `plugins-state.json` mutations (`SetPluginEnabled`, `SyncAndLoad`).

```text
  tea.KeyMsg / tea.MouseMsg (hit-tested via pure layoutFrame)
              │
              ▼
      ┌───────────────┐   debounce 200ms (seq)   ┌───────────────────┐
      │  Model.Update ├─────────────────────────►│   previewCache    │
      │  (update.go)  │   miss / pendingOpen     │ (64-entry map)    │
      └───┬───────▲───┘                          └─────────┬─────────┘
          │       │ detailsLoadedMsg(seq, openOnLoad)      │ async miss
          │       └────────────────────────┐               ▼
          │                                │     ┌───────────────────┐
          │ focusMaster / focusDetail      └─────┤  Plugin + Store   │
          │ / modal state                        │ (GetDetails/Eps + │
          ▼                                      │  Progress/Watch)  │
      ┌───────────────┐                          └───────────────────┘
      │  layoutFrame  │ computes rects + hitRegions purely from Model
      │ (m.width x H) │ renders Master + Detail panes (body buffer)
      └───────┬───────┘
              │
              ├──── modal == none ──────────────────────────────────┐
              │                                                     ▼
              └──── modal != none ──► overlayCenter (x/ansi) ──► Assemble Frame
                                      (SGR-safe splice)         (header+body+footer,
                                                                 clamped to m.height)
```

### 2. Responsive Layout & Full-Height Frame (`layout.go`)

Every rendered frame computes exact character-cell bounds from `(m.width, m.height)` and clamps line count `<= m.height` and line width `<= m.width`:

*   **Too-Small Guard (`m.height < 8 || m.width < 20`):** Renders a clamped single-message notice (`<= m.height` rows, `<= m.width` cells) so small terminals never overflow `m.height`.
*   **Header (1 row):** Brand (`mov-tui`), clickable tabs (`[1:Home] [2:Search] [3:Library] [4:Repos]`), and right-aligned printable ASCII spinner (`|`, `/`, `-`, `\`) while `m.loading` is active.
*   **Footer (1 row):** Left-aligned contextual keyhints for active mode (e.g., `Home: [Tab] panel  [/] cari  [Enter] buka  [m] mouse:ON  [?] bantuan`) plus right-aligned `statusMsg` or cursor position (`3/20`).
*   **Body (`bodyH = m.height - 2` rows):**
    *   **Wide (`m.width >= 100`):** Side-by-side split with `masterW = max(36, m.width*42/100)` and `detailW = m.width - masterW`, both fixed to `bodyH` lines.
    *   **Stacked CMD/PowerShell (`72 <= m.width < 100` and `m.height >= 22`):** Top/bottom split with `masterH = max(8, bodyH*55/100)` and `detailH = bodyH - masterH`, keeping live preview visible at `80x24`.
    *   **Compact (`m.width < 72` or `m.height < 22`):** Single active pane (`focusMaster` or `focusDetail`) sized to `m.width x bodyH`, with footer hint `[Enter] putar/ep  [→] detail  [Esc/←] kembali`.
*   **List Virtualization & Text Sanitization:** Each scrollable list tracks `(cursor, offset, visibleH)` over visual rows (anchoring non-selectable Search group headers so row 0 header stays visible when selecting item 0). All plugin-derived strings strip C0 controls, newlines, and raw ANSI CSI/OSC sequences prior to single-line `ansi.Truncate(..., innerW, "…")` truncation and height padding.

### 3. Master-Detail Focus & Navigation (`model.go`, `update.go`, `views.go`, `views_detail.go`)

*   **Startup Focus & Provider Selector (`Home`):** Initial focus lands on the **Home Catalog** (`focusMaster`). Enabled providers sit in a 1-row clickable bar at the top of Master (`< Provider 1/N >`), cycled via `[`/`]` or clicking `<`/`>`. Active selection is tracked by `providerID` (`activeProviderID`) and clamped on `reposSyncedMsg`.
*   **Master vs. Detail Focus (`paneFocus`):** Full-screen `inDetails` is removed (except `Compact` single-pane switching).
    *   In `focusMaster`, `j`/`k`/`↑`/`↓` or wheel scrolling moves the cursor and triggers preview updates.
    *   `→`/`l`/`Tab` or clicking inside `detailRect` moves focus to `focusDetail`: synopsis occupies a capped header block (scrollable via `PgUp`/`PgDn`), `[Putar]` / `[Watchlist w]` / `[Next Ep n]` / `[Muat Lagi N]` buttons sit in a single action row, and `j`/`k`/`↑`/`↓` browse/scroll the episode list directly. `←`/`h`/`Shift+Tab`/`Esc` return focus to `focusMaster`.
*   **Primary `Enter` Behavior (`Master`):**
    *   **Movie (`len(episodes) == 1 && epNextPage == ""`):** `Enter` ensures details/episodes are loaded (promoting an in-flight preview fetch if matching `(providerID, mediaID)`, or dispatching with `pendingOpen` so moving the cursor before load cancels safely only on `Esc`/tab switch/cursor change) and opens the Quality Picker modal directly.
    *   **Series (`len(episodes) > 1 || epNextPage != ""`):** `Enter` shifts focus to `focusDetail` with the episode list active; `Enter` on an episode opens the Quality Picker.
    *   **Empty or failed details (`len(episodes) == 0` or fetch error):** Focus shifts to `focusDetail` (or stays in Master) displaying the diagnostic `statusMsg` without launching an empty Quality Picker.
    *   **Library rows:** `Continue Watching` and `History` hold `(MediaID, EpisodeKey)` plus cached `ItemSnapshot` metadata. Pressing `Enter` validates `Plugins.Get(providerID) != nil` (otherwise showing `[Sumber hilang]` notice), seeds snapshot metadata if uncached, fetches episodes in parallel if needed for `nextEpisode` resolution, and opens the Quality Picker directly for that `EpisodeKey`. `Watchlist` follows the movie vs. series rule.
*   **Episode Pagination & Next Episode:** `[Muat Lagi N]` appends subsequent `GetEpisodes` pages into both `m.episodes` and the matching `previewCache` entry (triggered via clicking `[Muat Lagi N]` or selecting it at the end of the episode list). `nextEpisode` selects the episode immediately following the latest episode with watch progress `>=90%` or EOF.
*   **`Repos` Tab (`[4:Repos]`):** Uses the same `Master | Detail` frame contract: Master renders repositories and installed/local plugins (`rowMapping`), preserving `a`, `u`, `Space`, and `L`; Detail displays the selected repository URL or plugin manifest/API version/status along with clickable `[+] Tambah Repo`, `[Sync]`, `[Log]`, and `[Aktif/Nonaktif]` controls.
*   **Search Input Flow (`/` and `Esc`):** Switching to `TabSearch` keeps existing `searchGroups` intact. Non-empty `initialQuery` starts on `TabSearch` with `searchEditing = false` and runs the initial search immediately. Pressing `/` (or clicking the search input) activates `searchEditing = true`; `Enter` runs parallel search and sets `searchEditing = false`; `Esc` exits typing without clearing results. Search `rowMapping` maps visual row indices directly to selectable results while skipping provider group headers.

### 4. Debounced Preview Pipeline (`model.go`, `messages.go`)

*   **Tier 0 (0ms Synchronous, No SQLite):** Moving the cursor immediately composes previews solely from in-memory data: the row's `MediaSummary` (or Library `ItemSnapshot`), in-memory `previewCache` (`capacity = 64`, bounded map reset/pruned at cap, keyed by `providerID + ":" + mediaID`), and any cached progress/watchlist state—executing zero SQLite queries inside `Update()`.
*   **Tier 1 (200ms Debounced Async):** Cursor movement increments `m.previewSeq` and schedules `tea.Tick(200ms, ...)`. On tick match (`seq == m.previewSeq`), if `previewCache` misses and `Plugins.Get(providerID) != nil`, `cmdLoadDetails` runs `GetDetails` + `GetEpisodes` + read-only SQLite `ListProgressForMedia` + `IsInWatchlist` inside `tea.Cmd`, returning `detailsLoadedMsg{seq, openOnLoad}`. If `Plugins.Get(providerID) == nil` (e.g., disabled `[Sumber hilang]` Library rows), Tier-1 RPCs are skipped and Detail shows a static local-snapshot notice.
*   **Cache Population vs. Active View Update:** Non-error `detailsLoadedMsg` results are always inserted into `previewCache` in `Update()`, even if `seq != m.previewSeq`, before checking whether `seq == m.previewSeq` (or matching `pendingOpen`) to update visible Detail fields. Passive hover never writes to `items` (`UpsertItemSnapshot`) or `catalog_cache`; `Store.ToggleWatchlist`, `UpsertProgress`, and `AppendHistory` already persist `UpsertItemSnapshot` internally on explicit watchlist or playback actions. `previewCache` clears/invalidates affected entries on `reposSyncedMsg` and watchlist/progress updates.

### 5. Mouse Hit-Testing, Clipboard Copy & Runtime Toggle (`update.go`, `layout.go`)

*   **Startup & Runtime Toggle:** `cmd/mov-tui/main.go` passes `tea.WithMouseCellMotion()` unless `--no-mouse` or config disables mouse reporting, and uses Bubble Tea's alt-screen cleanup plus panic recovery to disable mouse reporting on abnormal exit. Pressing `m` (only when `m.modal == modalNone` and `!m.searchEditing`) toggles `m.mouseEnabled`, returning `tea.DisableMouse()` or `tea.EnableMouseCellMotion()` and updating footer text (`mouse:ON` / `mouse:OFF`). `Shift+drag` remains available when active; pressing `c` outside text input copies the focused title, active error, or stream URL without box borders to clipboard (`github.com/atotto/clipboard`).
*   **Pure Layout Hit Registry:** Every `buildLayoutFrame(m)` call produces deterministic `rect`s (`masterRect`, `detailRect`, `modalRect`) and `hitRegion{rect, kind, index}` targets for tabs, sub-tabs, provider `<`/`>` buttons, Search input, Master selectable rows (`rowMapping`), Detail action buttons/episode rows, and modal controls. `View()` reads that frame without mutating `Model`, guaranteeing `MouseMsg` hit-tests in `Update()` match current state.
*   **Mouse Dispatch Rules:** `Update()` ignores `tea.MouseActionMotion` events immediately. When `m.modal != modalNone`, background hit targets are masked: clicks inside `modalRect` select/trigger modal controls, wheel events scroll modal viewport rows, and clicks outside `modalRect` close the modal (blurring `repoInput` if open). Single left-click on a Master row selects and previews only; actions require `Enter` or clicking Detail controls (`[Putar]`, episode row, `[Watchlist w]`, `[Next Ep n]`, `[Muat Lagi N]`). Mouse wheel scrolls whichever region (`masterRect`, `detailRect`, or `modalRect`) contains `(msg.X, msg.Y)`.

### 6. Quality-First Stream Modal & Strict Downward Fallback (`streams_modal.go`)

*   `groupStreamsByQuality(streams, preferredQuality)` parses numeric resolutions from `QualityLabel` (e.g., `"720p HD"`) whenever `Quality == 0`, groups all positive integer tiers descending, and places unparsed `"Auto"` (`Quality == 0`) in an isolated bucket at the bottom.
*   Default selection highlights `preferredQuality` if present, else the highest explicit tier below `preferredQuality`, else the lowest available explicit tier if all tiers exceed `preferredQuality` (or `"Auto"` if only `"Auto"` exists).
*   Confirming an explicit resolution tier builds the fallback slice strictly from:
    1. All servers in the selected quality tier (in provider/extractor stability order, or chosen server first if `→`/`s` server expansion was used).
    2. All servers in strictly lower explicit numeric tiers descending (`chosenQuality > tier > 0`).
    3. Never higher tiers and never unparsed `"Auto"` (`0`) when an explicit tier was picked (preventing adaptive HLS upscaling past the user's selected resolution cap). Selecting `"Auto"` manually tries `"Auto"` sources only.
*   Fallback progression uses `player.PlayOptions.OnAttempt` to surface server/tier retry status in the footer (`statusMsg`).

### 7. Centered Viewport-Clamped Modal Overlays (`layout.go`)

*   Variable-height modals (`modalStreams`, `modalRepoPlugins`, `modalLogs`, `modalHelp`, `modalAddRepo`) clamp content height to `maxModalH = max(6, m.height-4)` using `listViewport` scrolling and wheel support so tall logs (up to 200 lines) or server lists never exceed terminal height.
*   `overlayCenter(bg, fg string, width, height int)` computes centered `(startX, startY)` clipped to `(width, height)`, slices left and right background segments per overlapped line with `ansi.Cut` (`github.com/charmbracelet/x/ansi`), preserves/reapplies terminal SGR state across the right-hand background segment so background row highlights stay intact, and clamps output to `m.height`.

### 8. Async Correctness & Concurrency Fixes (`messages.go`, `update.go`, `internal/repo`)

*   Add `progressRefreshedMsg{providerID, mediaID, progress, inWatch}` so post-playback refreshes update `m.epProgress`, `m.inWatchlist`, and `m.nextEpisode` only when `(providerID, mediaID)` still matches the displayed Detail target (never resetting `epCursor` or corrupting another item's preview if the user browsed while `mpv` played), while capturing playback episode snapshots independently for `nextEpisode` calculation.
*   Track `m.playing` separately from `m.loading` to reject/guard overlapping `mpv` playback launches until active playback completes.
*   Move `Store.ToggleWatchlist` and `Repos.SetPluginEnabled` into async `tea.Cmd`s (`watchlistToggledMsg`, `pluginToggledMsg`) updating UI state upon confirmation and surfacing errors in `statusMsg`. Synchronize `repo.Manager` `plugins-state.json` mutations with a mutex.
*   Key `streamsLoadedMsg` (carrying `providerID` and snapshot `details`), `episodesLoadedMsg` (`providerID`, `mediaID`), and `watchlistToggledMsg` (`providerID`, `mediaID`) on `(providerID, mediaID)` so live Master navigation while RPCs are in flight never cross-contaminates `modalStreams`, `m.episodes`, or `m.inWatchlist`.

--------------------------------------------------------------------------------

## Alternatives Considered

### Alternative A: Binary `<100` Column Split Cutoff (Existing `isSplitPane()`)

*   **Pros:** Simple boolean check (`m.width >= 100`) with only two layout paths to maintain.
*   **Cons:** Drops the preview pane at `80x24` (standard Windows CMD/PowerShell size), forcing users back into full-screen swaps; forcing side-by-side below `100` columns creates ~34-column panes that truncate titles and wrap synopses across 5+ narrow lines.
*   **Reason for Rejection:** Rejected: standard CMD/PowerShell defaults require master-detail preview without switching screens, which the `72–99` column stacked top/bottom tier satisfies.

### Alternative B: Three-Column Home View (`Providers | Catalog | Preview`)

*   **Pros:** Keeps every enabled provider visible simultaneously alongside the catalog and live preview.
*   **Cons:** Leaves insufficient horizontal budget at `80x24` and `120x30` (3 vertical borders consume 6+ columns alone) and makes `Home` behave inconsistently compared to `Search`, `Library`, and `Repos`.
*   **Reason for Rejection:** Rejected: a 1-row clickable provider bar (`< Provider 1/N >`) keeps all browsing tabs consistently two-pane (`Master | Detail`).

### Alternative C: Upgrade to `lipgloss` v2 Alpha (`Canvas` / `Layer`)

*   **Pros:** Built-in layer compositing and coordinate positioning primitives.
*   **Cons:** Introduces pre-release API churn across `styles.go`, `bubbles`, and existing tests when `go.mod` already pins stable `lipgloss v1.0.0` and `charmbracelet/x/ansi v0.8.0`.
*   **Reason for Rejection:** Rejected: implementing a small `overlayCenter` helper on top of `charmbracelet/x/ansi` requires zero new dependencies and stays within `lipgloss v1.0.0`.

### Alternative D: Static Y-Coordinate Arithmetic for Mouse Clicks

*   **Pros:** No hit-box slice generated during layout.
*   **Cons:** Breaks whenever synopses wrap, Search provider headers appear between rows, scroll offsets shift, or breakpoints swap between side-by-side and stacked splits.
*   **Reason for Rejection:** Rejected: deriving `hitRegion`s inside pure `layoutFrame` calculation guarantees click targets always match current layout state without side effects in `View()`.

### Alternative E: Flat Stream List Rotation (`m.streams[idx:] + m.streams[:idx]`)

*   **Pros:** Reuses a single flat list and simple index slice.
*   **Cons:** Selecting `720p` and encountering a broken server wraps around to `m.streams[0]` (`1080p`), violating user bandwidth/quality selection.
*   **Reason for Rejection:** Rejected: quality must be chosen manually with automatic fallback allowed only across servers in that tier and strictly downward to lower explicit qualities.

### Alternative F: Second-Click or Double-Click Playback Trigger on Master Rows

*   **Pros:** Allows mouse-only users to launch movies directly from the Master row without moving to a Detail button.
*   **Cons:** Second-click triggers unintended modals when clicking the terminal window to regain focus; double-click (`<=400ms`) depends on terminal/OS click timing and introduces missed clicks over high-latency sessions.
*   **Reason for Rejection:** Rejected: single-click selects rows only, while `Enter` or clicking explicit Detail controls (`[Putar]`, episode rows, `[Watchlist w]`) triggers actions.

### Alternative G: Persist Debounced Previews in SQLite `catalog_cache`

*   **Pros:** Persists full `GetDetails` and `GetEpisodes` JSON across app restarts using `Store.SetCache`/`GetCache`.
*   **Cons:** Adds periodic SQLite write transactions and JSON marshaling during cursor browsing, contending with `MaxOpenConns(1)`, and risks showing stale episode lists until TTL expiration.
*   **Reason for Rejection:** Rejected: an in-memory bounded preview cache combined with existing `ItemSnapshot` rows fetched during explicit Library queries avoids background browsing DB writes.

### Alternative H: Synchronous SQLite Reads in `Update()` for Tier-0 Previews

*   **Pros:** Eliminates waiting on async commands when browsing uncached items.
*   **Cons:** `internal/storage/sqlite.go` opens SQLite with `SetMaxOpenConns(1)`, so background playback progress writes (`UpsertProgress`) block synchronous reads directly on Bubble Tea's UI loop past `5ms`.
*   **Reason for Rejection:** Rejected: composing Tier-0 from in-memory state and running `ListProgressForMedia`/`IsInWatchlist` asynchronously in `tea.Cmd` prevents UI input stalls.

### Alternative I: `context.CancelFunc` Request Cancellation vs. `previewSeq` Token

*   **Pros:** Attempts to abort in-flight HTTP/JS work immediately when the cursor moves again.
*   **Cons:** Cancelling mid-flight prevents populating `previewCache` for items the user briefly passes and then returns to, and requires threading cancel handles into JS plugin invocations.
*   **Reason for Rejection:** Rejected: lightweight `previewSeq` gating discards stale Detail renders while still letting completed responses warm the in-memory session cache.

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Terminal Compatibility (Windows CMD / PowerShell / Unix):** Output must fit within `m.width x m.height` character cells, use printable ASCII spinner tokens and single-width glyphs verified in Windows `conhost.exe` (replacing `⏳`), and preserve `CGO_ENABLED=0` across Windows, Linux, and macOS.
*   **Latency & Rate-Limit Protection:** Cursor navigation targets `<5ms` Tier-0 in-memory preview updates while debouncing network `GetDetails`/`GetEpisodes` calls by `200ms`, gating stale renders via `previewSeq`, and isolating `"Auto"` fallback chains to enforce manual resolution caps.
*   **UI Loop Responsiveness:** All SQLite reads/writes (`ListProgressForMedia`, `IsInWatchlist`, `ToggleWatchlist`, `UpsertProgress`, `AppendHistory`) and repo/plugin state writes (`SetPluginEnabled`) execute asynchronously via `tea.Cmd` rather than inside `Model.Update()`.

## Risks & Mitigations

*   **Terminal Mouse-Capture Leak & Windows `conhost.exe` Compatibility:** Enabling VT mouse reporting risks leaving raw escape sequences active on panic or suppressing QuickEdit drag selection in legacy `conhost.exe`. *Mitigation:* Wrap Bubble Tea startup with panic recovery ensuring alt-screen/mouse cleanup, expose `--no-mouse` / config opt-out plus the `m` runtime toggle, keep `Shift+drag`, and provide single-key `[c]` clipboard copy.
*   **Untrusted Plugin ANSI / Control-Sequence Injection:** Third-party JS plugins supply titles, synopses, servers, and logs that could contain embedded newlines, C0 control bytes, or CSI/OSC escape sequences capable of breaking single-line rows or altering terminal state. *Mitigation:* Sanitize all plugin-sourced strings before `ansi.Truncate` and `overlayCenter` rendering.
*   **SQLite `SetMaxOpenConns(1)` Lock Contention:** Concurrent progress updates during `mpv` playback share one serialized SQLite connection with Library/Watchlist operations. *Mitigation:* Prohibit SQLite I/O in `Update()`, skip passive hover DB writes, and execute all DB queries inside async `tea.Cmd`s.
*   **Concurrent `mpv` Playback Races:** Because `mpv` runs detached while the TUI remains interactive, launching a second stream mid-playback would race on progress updates and IPC cleanup. *Mitigation:* Guard `cmdPlayStreams` with an explicit `m.playing` lock state and display a status notice until the active session exits.
*   **Memory & Bounds Growth:** Browsing large catalogs or chatty plugins can accumulate unbounded cache or log slices. *Mitigation:* Bound `previewCache` to 64 entries, cap plugin runtime logs (200 entries per plugin in sandbox), clamp modal viewports to `max(6, m.height-4)`, and virtualize all list slices.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

Changes are partitioned into four ordered, buildable phases with verification gates after each build boundary. All Stage 9 readiness specifications preserve source compatibility with existing `NewModel(deps AppDeps)` call sites via zero-valued fields (`NoMouse`, `Send`) on `AppDeps`.

### Phase 1: Dependencies, Config Opt-Out, Repo Mutex & CLI Flags

#### 1. `go.mod` & `internal/config/config.go` (Modify)

*   **Type / Scope:** Dependency Manifest & Mouse Opt-Out Configuration
*   **Proposed Changes:**
    *   In `go.mod`, promote `github.com/charmbracelet/x/ansi` (`v0.8.0`) and `github.com/atotto/clipboard` (`v0.1.4`) from `// indirect` to the direct `require` block without upgrading pinned versions; verify consistency via `go mod tidy` and `go mod verify`.
    *   In `internal/config/config.go`, add ``DisableMouse bool `toml:"disable_mouse"` `` to `UIConfig` (defaulting to `false` in `Default()`, keeping existing `config.toml` files mouse-enabled unless opted out).

#### 2. `internal/repo/manager.go` (Modify)

*   **Type / Scope:** Concurrent Repo/Plugin State Synchronization
*   **Proposed Changes:** Add `mu sync.Mutex` to `Manager` and extract unexported `loadStateLocked()` and `listReposLocked()` helpers to avoid self-deadlock. Guard all `plugins-state.json` and `repos.json` readers/writers (`LoadState`, `ListRepos`, `AddRepo` list-update-write, `RollbackPlugin`, `SetPluginEnabled`, `SyncAndLoad`, and the state read-modify-write sections of `InstallPlugin` and `InstallExtractor`, keeping network downloads unlocked).

#### 3. `cmd/mov-tui/main.go` (Modify)

*   **Type / Scope:** CLI Entrypoint, `--no-mouse` Flag & Terminal Cleanup
*   **Proposed Changes:**
    *   Add `var noMouseFlag bool` via `rootCmd.PersistentFlags().BoolVar(&noMouseFlag, "no-mouse", false, "Disable terminal mouse capture")` on `newRootCmd()` (applying to both `mov-tui` and `mov-tui search`).
    *   Update signature to `runTUI(initialQuery string, noMouse bool) error` and pass `noMouseFlag` at both call sites (`newRootCmd` and `newSearchCmd`).
    *   Declare `var prog *tea.Program` before `NewModel`, populate `AppDeps{..., NoMouse: noMouse, Send: func(msg tea.Msg) { if prog != nil { prog.Send(msg) } }}`, initialize `NewModel` on `TabSearch` (`searchEditing = false`, executing immediate search) when `initialQuery != ""`, pass `tea.WithMouseCellMotion()` alongside `tea.WithAltScreen()` when `!cfg.UI.DisableMouse && !noMouse`, and add `defer func() { if r := recover(); r != nil { _, _ = os.Stdout.WriteString("\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1049l"); panic(r) } }()`.

#### 4. `internal/config/config_test.go`, `internal/repo/manager_test.go`, `cmd/mov-tui/main_test.go` (Create/Modify)

*   **Type / Scope:** Phase 1 Unit Tests
*   **Proposed Changes:** Add unit tests covering `UIConfig.DisableMouse` TOML defaults (`false` when omitted, `true` when set), concurrent `SetPluginEnabled` + `SyncAndLoad` + `ListRepos` race safety on `repo.Manager`, and persistent `--no-mouse` flag parsing on `newRootCmd()`/`newSearchCmd()`.
*   **Phase 1 Checkpoint:** `CGO_ENABLED=0 go test -count=1 ./internal/config ./internal/repo ./cmd/mov-tui` must pass.

---

### Phase 2: TUI KeyMap, Theme, Async Messages, Pure Layout & Stream Modal

#### 5. `internal/tui/keymap.go` (Modify)

*   **Type / Scope:** Centralized Key Bindings
*   **Proposed Changes:** Add `MouseToggle` (`m`), `Copy` (`c`), `NextPane` (`Tab`), `PrevPane` (`Shift+Tab`), `SwitchProviderPrev` (`[`), `SwitchProviderNext` (`]`), `ServerMode` (`s`), `PageUp` (`pgup`), and `PageDown` (`pgdown`) to `KeyMap` and `DefaultKeyMap()`. Preserve `1–4` (`TabRepos` retains `"4"`/`"R"`), `Back` (`"esc"`/`"backspace"`), `/`, `j/k`, `h/l`, `w`, `a`, `u`, `Space`, `L`, `n`, `N`, `?`, and `q`.

#### 6. `internal/tui/styles.go` (Modify)

*   **Type / Scope:** Adaptive Theme & UI Element Styles
*   **Proposed Changes:** Keep `Theme` and `DefaultTheme()` using `lipgloss.AdaptiveColor` (`accent`, `surface`, `textMain`, `textMuted`, `borderDim`):
    *   Add list selection styles `RowSelectedActive` (`Bold(true)`, `Foreground(#FFFFFF)`, `Background(accent)`, `Padding(0, 1)`) and `RowSelectedInactive` (`Foreground(textMain)`, `Background(surface)`, `Padding(0, 1)`) preserving light/dark and 16-color CMD contrast.
    *   Add bar/footer/action tokens `ProviderBar` (`Foreground(accent)`, `Bold(true)`), `FooterKey` (`Foreground(accent)`, `Bold(true)`), `FooterDesc` (`Foreground(textMuted)`), `Button` (`Border(NormalBorder)`, `BorderForeground(borderDim)`, `Padding(0, 1)`), and `ButtonFocused` (`Border(NormalBorder)`, `BorderForeground(accent)`, `Bold(true)`, `Padding(0, 1)`).

#### 7. `internal/tui/messages.go` (Modify)

*   **Type / Scope:** Bubble Tea Messages & Async Commands
*   **Proposed Changes:**
    *   Define package messages: `detailsLoadedMsg{providerID, mediaID string, seq uint64, openOnLoad bool, details domain.MediaDetails, episodes []domain.Episode, epNextPage string, progress map[string]domain.ProgressEntry, inWatch bool, err error}`, `episodesLoadedMsg{providerID, mediaID string, res domain.PageResult[domain.Episode], err error}`, `streamsLoadedMsg{providerID string, details domain.MediaDetails, episode domain.Episode, streams []domain.StreamSource, warnings []string, err error}`, `progressRefreshedMsg{providerID, mediaID string, progress map[string]domain.ProgressEntry, inWatch bool}`, `watchlistToggledMsg{providerID, mediaID string, inWatch bool, err error}`, `pluginToggledMsg{pluginID string, enabled bool, err error}`, `previewDebounceMsg{seq uint64, providerID, mediaID string}`, `streamAttemptMsg{idx, total int, src domain.StreamSource}`.
    *   Remove `Store.UpsertItemSnapshot` from `cmdLoadDetails` (no passive hover DB writes or synchronous SQLite reads in `Update()`). Pass `seq` and `openOnLoad` cleanly in `cmdLoadDetails`.
    *   Update `cmdLoadStreams(providerID string, det domain.MediaDetails, ep domain.Episode)` to carry `det`, update `cmdPlayStreams` / `playFinishedMsg` to snapshot `(providerID, details, episodes)` independently of active preview, and forward `player.PlayOptions.OnAttempt` via `m.deps.Send(streamAttemptMsg{...})` (nil-safe in tests).
    *   Add async `cmdToggleWatchlist` and `cmdSetPluginEnabled`; run passive Tier-1 `previewDebounceMsg` fetches without toggling `m.loading = true` to avoid cursor spinner flicker.

#### 8. `internal/tui/layout.go` (Create)

*   **Type / Scope:** Canonical Pure Layout, Viewports, Sanitization, Next-Episode & Overlay Compositor
*   **Proposed Changes:**
    *   **Pure Frame Geometry:** Define `layoutTier` (`layoutCompact`, `layoutStacked`, `layoutWide`), evaluating `layoutCompact` (`width < 72 || height < 22`) first, then `layoutWide` (`width >= 100`), else `layoutStacked` (`72 <= width < 100 && height >= 22`). Define `rect{x, y, w, h int}`, `hitKind`, `hitRegion{bounds rect, kind hitKind, index int}`, and `layoutFrame{tier layoutTier, headerRect, masterRect, detailRect, modalRect rect, hits []hitRegion, content string}` built by pure `buildLayoutFrame(m *Model) layoutFrame` (read by both `handleMouse` and `View()` without mutating `Model` in `View()`).
    *   **Viewport & Sanitization Helpers:** Define `listViewport` (`EnsureVisible(cursor, total, visibleH int)`, `ScrollBy(delta, total, visibleH int)`, visual-row anchor keeping Search group headers visible on item `0`), `sanitizeLine(s string) string` (`ansi.Strip(s)` plus stripping/replacing C0/C1 control runes including `\r`, `\n`, `\t`), `truncatePad(text string, width int) string` (`ansi.Truncate` + padding), `formatMediaRow(summary domain.MediaSummary, width int) string` (suppressing `year == 0`), `formatDuration`, and `findNextEpisodeFromProgress(eps []domain.Episode, progress map[string]domain.ProgressEntry) *domain.Episode` (selecting the episode immediately after the highest-index completed/`>=90%` episode on latest `UpdatedAt`, used by `detailsLoadedMsg` and `progressRefreshedMsg`).
    *   **Small-Terminal Clamp & Overlay:** When `m.height < 8 || m.width < 20`, suppress modals and return a notice clamped `<= m.height` lines and `<= m.width` cells. Compute `maxModalH = min(m.height, max(1, m.height-4))` to clamp modal viewports (`modalVP`). Implement `overlayCenter(bg, fg string, width, height int) (string, rect)` slicing left/right background segments with `ansi.Cut`, preserving SGR state on the right-hand background segment, and clamping output lines to `m.height`.

#### 9. `internal/tui/streams_modal.go` (Create)

*   **Type / Scope:** Quality-Grouped Stream Picker & Strict Downward Fallback
*   **Proposed Changes:**
    *   Define `qualityGroup{quality int, label string, sources []domain.StreamSource}` and `groupStreamsByQuality(streams []domain.StreamSource, preferredQuality int) (groups []qualityGroup, defaultTier int)`: when `src.Quality == 0`, parse `src.QualityLabel` (`"4k"`/`"uhd"` -> `2160`, else `\b(\d{3,4})p\b` avoiding `"Server 2"` false positives); sort positive integer tiers descending and isolate unparsed `"Auto"` (`0`) last; select `preferredQuality`, else highest tier `< preferredQuality`, else lowest explicit tier, else `"Auto"`.
    *   Define `buildFallbackChain(groups []qualityGroup, tierIdx, serverIdx int, serverExpanded bool) []domain.StreamSource`: emit chosen-tier servers (`serverIdx` first when `serverExpanded`), then explicit lower tiers (`0 < tier && tier < chosenQuality`) descending; direct `"Auto"` (`0`) selection returns `"Auto"` sources only.
    *   Handle `modalStreams` key/mouse navigation (`↑`/`↓`, `→`/`s` expand `serverExpanded`, `←`/`h` collapse `serverExpanded` without closing modal, `Esc` closes modal, `Enter` launches playback).

#### 10. `internal/tui/model.go` (Create)

*   **Type / Scope:** Core TUI State Machine & Initialization
*   **Proposed Changes:**
    *   Define package types `Tab`, `paneFocus` (`focusMaster`, `focusDetail`), `modalKind`, `librarySubTab`, `AppDeps` (adding `NoMouse bool`, `Send func(tea.Msg)`), `pendingOpenState{active bool, providerID, mediaID string}`, `previewEntry{details domain.MediaDetails, episodes []domain.Episode, epNextPage string, progress map[string]domain.ProgressEntry, inWatch bool}`, and `NewModel(deps AppDeps) Model`.
    *   Declare explicit `Model` state fields: `mouseEnabled bool` (`!deps.Config.UI.DisableMouse && !deps.NoMouse`), `playing bool`, `activeProviderID string`, `homeSeq`/`searchSeq`/`previewSeq uint64`, `pendingOpen pendingOpenState`, `previewCache map[string]previewEntry` + `previewOrder []string` (FIFO eviction of oldest key when `len >= 64`), per-tab viewports `homeVP`, `searchVP`, `libVP`, `epVP`, `reposVP`, `modalVP listViewport`, `synopsisOffset int`, stream modal state (`streamProvider string`, `streamDetails domain.MediaDetails`, `streamGroups []qualityGroup`, `streamTierCursor int`, `streamServerExpanded bool`, `streamServerCursor int`), `spinner.Model` (`spinner.Line`), and input models (`searchInput`, `repoInput`).

---

### Phase 3: TUI Views, Update Loop & Legacy `app.go` Removal

#### 11. `internal/tui/views.go` & `internal/tui/views_detail.go` (Create)

*   **Type / Scope:** Pure Master Tab Renderers & Shared Detail Renderer
*   **Proposed Changes:**
    *   `internal/tui/views.go`:
        *   `Home`: onboarding prompt (`"Selamat datang di mov-tui"`), clickable `< Provider 1/N >` bar, virtualized catalog rows + `N` / `[Muat Lagi N]` pagination notice when `homeNextPage != ""`.
        *   `Search`: persistent `/` input bar, non-selectable provider group headers, `searchRow` `rowMapping` alignment, and empty/error states.
        *   `Library`: clickable sub-tabs (`[Continue Watching] [History] [Watchlist]`) + `[Sumber hilang]` badge.
        *   `Repos`: Master pane repo and plugin list with `rowMapping` indexing both repos and installed/local plugins (`a`, `u`, `Space`, `L`; empty state rendered cleanly when both lists are empty).
    *   `internal/tui/views_detail.go`: shared Detail pane rendering sanitized metadata, `"Next Episode: " + m.nextEpisode.Title` banner + clickable `[Putar]`, `[Watchlist w]`, `[Next Ep n]`, `[Muat Lagi N]`, bounded synopsis (`PgUp`/`PgDn` offset), virtualized episode list, and `Repos` Detail view (`repo` URL/sync hint or `plugin` version/API/status + `[+] Tambah Repo`, `[Sync]`, `[Log]`, `[Aktif/Nonaktif]`).

#### 12. `internal/tui/update.go` (Create)

*   **Type / Scope:** Input Dispatch, Async Guards & Playback Flow
*   **Proposed Changes:**
    *   **Async & Staleness Guards:** Gate `homeLoadedMsg` on `providerID == m.activeProviderID && seq == m.homeSeq`, `globalSearchMsg` on `seq == m.searchSeq`, `episodesLoadedMsg` and `watchlistToggledMsg` on `(providerID, mediaID)`, `streamsLoadedMsg` via snapshot `streamProvider`/`streamDetails`, `detailsLoadedMsg` (always populate `previewCache` on non-error response; render if `seq == m.previewSeq` or open modal if matching `pendingOpen`), `progressRefreshedMsg` on `(providerID, mediaID)` (updating `previewCache`, `m.epProgress`, `m.inWatchlist`, `m.nextEpisode` without resetting `m.epCursor`), and `playFinishedMsg` clearing `m.playing = false` unconditionally while recomputing `nextEpisode` from captured snapshot episodes. `watchlistToggledMsg` updates `previewCache` and dispatches `cmdLoadLibrary()`.
    *   **Preview Cache Hit Hydration:** Because `previewEntry` caches both `progress` and `inWatch` (kept synced by `watchlistToggledMsg` and `progressRefreshedMsg`, cleared on `reposSyncedMsg`), cursor hits hydrate Detail synchronously with zero SQLite queries in `Update()`.
    *   **Input & Action Flows:** Ignore `tea.MouseActionMotion`; dispatch pure `buildLayoutFrame(&m)` hit-tests (single-click selects only on Master rows, Detail buttons/episodes, hovered wheel scroll, modal dismiss outside `modalRect`); re-resolve provider selection by `activeProviderID` (clamping index when absent, clearing `homeItems`, guarding `!Capabilities.Home`) on `[`/`]` / `<`/`>` / `reposSyncedMsg`; handle `Home` `N` pagination; apply `c` clipboard copy precedence (`modalStreams` selected stream URL -> active error `statusMsg` -> Detail title -> Master row title) with `statusMsg` success/error feedback; scope `m` mouse toggle strictly to `m.modal == modalNone && !m.searchEditing`; lock playback via `m.playing`; seed `m.epProgress[c.EpisodeID] = c` + `m.details` on `Continue Watching` direct `Enter`; toggle non-local plugins (or sync repo when repo row focused) on `Space`/`Enter` in `Repos`; handle `Len(episodes) == 1 && epNextPage == ""` -> Quality Picker, `>1 || epNextPage != ""` -> `focusDetail`, `0` or error -> `focusDetail` + `statusMsg`.

#### 13. `internal/tui/app.go` (Delete)

*   **Type / Scope:** Monolithic TUI Removal
*   **Proposed Changes:** Delete `internal/tui/app.go` once all types, helpers, views, and update handlers are migrated to files `5–12`.
*   **Phase 3 Checkpoint:** `CGO_ENABLED=0 go build ./cmd/mov-tui` must exit with code 0.

---

### Phase 4: Test Suite & Full Verification

#### 14. `internal/tui/app_test.go` (Modify)

*   **Type / Scope:** TUI Unit & Interaction Tests
*   **Proposed Changes:**
    *   Update `TestAdaptiveLayoutAndFirstRunOnboarding` (`buildLayoutFrame(&m).tier` returning `layoutCompact` at `70x24`, `layoutStacked` at `80x24`, `layoutWide` at `120x30`; preserving `"Selamat datang di mov-tui"`).
    *   Update `TestNextEpisodeBannerAndLibraryMissingSourceBadge` (set `m.focus = focusDetail` at `120x30`, preserving `"Next Episode: Ep 2"`, `[Next Ep n]`, and `"Sumber hilang"`).
    *   Add unit tests verifying:
        *   `lipgloss.Height(m.View()) <= m.height` and every rendered line satisfies `ansi.StringWidth(line) <= m.width` across `60x18`, `80x24`, `95x26`, `120x30`, `<8` rows, and 30-item virtualized lists.
        *   `overlayCenter` SGR/background preservation and `maxModalH` viewport clamping on `modalLogs`/`modalStreams`.
        *   `sanitizeLine` stripping C0/C1 controls and CSI/OSC escape sequences from plugin metadata.
        *   Search `/` -> type -> `Enter` -> `Esc` + header `rowMapping` + `initialQuery` startup.
        *   Mouse single-click selects only, Detail button/tab/provider clicks, wheel scrolling, `MouseActionMotion` ignore, `[c]` clipboard copy precedence, and `m` toggle.
        *   Cache insertion on non-error `detailsLoadedMsg`, `previewSeq` stale-render drop, cache hit progress/watchlist hydration, `[Muat Lagi]` merge, `pendingOpen`, `Continue Watching` resume seeding, `streamAttemptMsg` (`nil`-safe `Send`), and `(providerID, mediaID)`-guarded `progressRefreshedMsg`.
        *   `buildFallbackChain` strict downward isolation (excluding `"Auto"` when picking `720p`, `"Server 2"` non-collision).

### Verification Plan

*   **Compilation & Static Checks:** `CGO_ENABLED=0 go build ./cmd/mov-tui` and `go vet ./...` must exit with code 0.
*   **Unit & Race Tests:** `go test -count=1 -timeout 30s ./...` must pass all tests across all packages without skipped assertions; existing Linux CI workflow (`.github/workflows/ci.yml`) must pass `go test -v -race ./...`.
*   **Automated Dimension & Rendering Checks:** Phase 4 Bubble Tea tests must assert viewport bounds at `60x18`, `70x24`, `80x24`, `95x26`, `120x30`, and `<8` rows, mouse hit-dispatch, and strict downward stream fallback.
*   **Manual E2E Interactive Verification (Windows CMD / PowerShell + `mpv` + `internet-archive`):**
    1. Run `mov-tui` in an `80x24` CMD/PowerShell window and a `120x30` Windows Terminal window; verify header/tabs stay visible, cursor navigation responds immediately while preview updates after the `200ms` debounce in stacked vs. side-by-side mode, and an item with missing/zero year does not print `[movie 0]`.
    2. Test `/` search -> type `"Robin Hood"` -> `Enter` -> `Esc` -> browse results via keyboard and mouse click/wheel.
    3. Press `Enter` on a 1-episode Archive.org movie to confirm direct Quality Picker launch, pick `240p`/`480p`, confirm `mpv` launches detached, exit mid-playback, and verify Library `Continue Watching` progress updates without losing focus.
    4. Press `c` on a selected item, paste from clipboard, and verify the copied title contains no box-drawing borders; press `m` to toggle mouse off (`mouse:OFF`), drag-select text, press `m` back on (`mouse:ON`), and verify `Shift+drag` works while mouse capture is active.
