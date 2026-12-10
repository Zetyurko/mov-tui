package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/plugin"
)

const maxManifestBytes = 4 << 20 // 4 MiB

// PluginsStateFile is the disk-backed state persisted at DataDir/plugins-state.json.
type PluginsStateFile struct {
	Plugins    []domain.PluginState    `json:"plugins"`
	Extractors []domain.ExtractorState `json:"extractors"`
}

// Manager manages repos.json, plugins-state.json, installed scripts, and local drop-ins
// using the filesystem as the single source of truth.
type Manager struct {
	mu           sync.Mutex
	paths        config.Paths
	client       *http.Client
	allowPrivate bool
}

// NewManager creates a file-backed repo and plugin manager.
func NewManager(paths config.Paths, httpTimeout time.Duration, allowPrivate bool) *Manager {
	if httpTimeout <= 0 {
		httpTimeout = 15 * time.Second
	}
	return &Manager{
		paths:        paths,
		client:       plugin.NewGuardedHTTPClient(httpTimeout, allowPrivate),
		allowPrivate: allowPrivate,
	}
}

// ListRepos reads DataDir/repos.json.
func (m *Manager) ListRepos() ([]domain.RepoRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listReposLocked()
}

func (m *Manager) listReposLocked() ([]domain.RepoRecord, error) {
	data, err := os.ReadFile(m.paths.ReposFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var repos []domain.RepoRecord
	if err := json.Unmarshal(data, &repos); err != nil {
		return nil, err
	}
	return repos, nil
}

// AddSourceResult identifies whether an added URL resolved to a mov-tui repo.json, a Stremio addon manifest.json, or a standalone JS plugin.
type AddSourceResult struct {
	Kind   string // "repo" | "stremio" | "plugin"
	Repo   domain.RepoManifest
	Plugin domain.PluginState
}

// AddSource fetches either a mov-tui repo.json, Stremio addon manifest.json, or standalone JS plugin and registers it.
func (m *Manager) AddSource(ctx context.Context, rawURL string) (AddSourceResult, error) {
	var res AddSourceResult
	trimmed := strings.Trim(strings.TrimSpace(rawURL), `"'`)
	if strings.HasPrefix(strings.ToLower(trimmed), "cloudstreamrepo://") {
		return res, errors.New("CloudStream repositories (cloudstreamrepo:// / .cs3) require an Android/Kotlin runtime and are not compatible; use a Stremio manifest.json or JS repo.json")
	}
	if strings.HasSuffix(strings.ToLower(trimmed), ".js") {
		return m.addStandaloneJSPlugin(ctx, trimmed)
	}
	candidates := plugin.CandidateStremioManifestURLs(trimmed)
	if len(candidates) == 0 {
		return res, errors.New("repository or addon URL is empty")
	}

	var firstErr error
	for i, targetURL := range candidates {
		raw, actualHash, err := m.downloadAndVerify(ctx, targetURL, "")
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		cleanRaw := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
		if stMF, ok := plugin.LooksLikeStremioManifest(cleanRaw); ok {
			st, err := m.saveStremioPlugin(targetURL, "", stMF, cleanRaw, actualHash, m.allowPrivate)
			if err != nil {
				return res, err
			}
			return AddSourceResult{Kind: "stremio", Plugin: st}, nil
		}

		// If the primary URL returned HTML (e.g. addon landing /configure page) and we have
		// a /manifest.json fallback candidate, try that next before failing.
		if looksLikeHTML(cleanRaw) && i < len(candidates)-1 {
			continue
		}
		if reason := detectUnsupportedRepoReason(cleanRaw); reason != "" {
			return res, errors.New(reason)
		}

		var mf domain.RepoManifest
		if err := json.Unmarshal(cleanRaw, &mf); err != nil {
			if i < len(candidates)-1 {
				if firstErr == nil {
					firstErr = fmt.Errorf("invalid repo.json / manifest.json: %w", err)
				}
				continue
			}
			return res, fmt.Errorf("invalid repo.json / manifest.json: %w", err)
		}
		if mf.Name == "" {
			if i < len(candidates)-1 {
				continue
			}
			return res, errors.New("repo.json missing name")
		}
		if err := m.saveRepoRecord(targetURL, mf); err != nil {
			return res, err
		}
		return AddSourceResult{Kind: "repo", Repo: mf}, nil
	}
	if firstErr != nil {
		return res, firstErr
	}
	return res, errors.New("invalid repo.json / manifest.json")
}

func looksLikeHTML(raw []byte) bool {
	head := strings.ToLower(strings.TrimSpace(string(raw[:min(len(raw), 64)])))
	return strings.HasPrefix(head, "<!doctype html") || strings.HasPrefix(head, "<html") || strings.HasPrefix(head, "<head") || strings.HasPrefix(head, "<body")
}

func detectUnsupportedRepoReason(raw []byte) string {
	if looksLikeHTML(raw) {
		return "URL returned an HTML page instead of a repo.json or Stremio manifest.json"
	}
	var csProbe struct {
		PluginLists []json.RawMessage `json:"pluginLists"`
	}
	if err := json.Unmarshal(raw, &csProbe); err == nil && len(csProbe.PluginLists) > 0 {
		return "this URL is a CloudStream repository (pluginLists/.cs3) requiring an Android/Kotlin runtime; use a Stremio addon manifest.json or JS repo.json"
	}
	if bytes.HasPrefix(raw, []byte("[")) && bytes.Contains(raw, []byte(".cs3")) {
		return "this URL is a CloudStream plugin list (.cs3) requiring an Android/Kotlin runtime; use a Stremio addon manifest.json or JS repo.json"
	}
	return ""
}

// FetchManifest downloads and validates a remote repo.json.
func (m *Manager) FetchManifest(ctx context.Context, repoURL string) (domain.RepoManifest, error) {
	var mf domain.RepoManifest
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL, nil)
	if err != nil {
		return mf, err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := m.client.Do(req)
	if err != nil {
		return mf, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mf, fmt.Errorf("repo fetch %s returned HTTP %d", repoURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return mf, err
	}
	if err := json.Unmarshal(body, &mf); err != nil {
		return mf, fmt.Errorf("invalid repo.json: %w", err)
	}
	if mf.Name == "" {
		return mf, errors.New("repo.json missing name")
	}
	return mf, nil
}

// AddRepo fetches repo.json and persists it to DataDir/repos.json.
func (m *Manager) AddRepo(ctx context.Context, repoURL string) (domain.RepoManifest, error) {
	mf, err := m.FetchManifest(ctx, repoURL)
	if err != nil {
		return mf, err
	}
	if err := m.saveRepoRecord(repoURL, mf); err != nil {
		return mf, err
	}
	return mf, nil
}

func (m *Manager) saveRepoRecord(repoURL string, mf domain.RepoManifest) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	repos, err := m.listReposLocked()
	if err != nil {
		return err
	}
	rec := domain.RepoRecord{
		URL:         repoURL,
		Name:        mf.Name,
		Description: mf.Description,
		Plugins:     append([]domain.RepoPluginEntry(nil), mf.Plugins...),
		Extractors:  append([]domain.RepoExtractorEntry(nil), mf.Extractors...),
		UpdatedAt:   time.Now().UTC(),
	}
	idx := slices.IndexFunc(repos, func(r domain.RepoRecord) bool { return r.URL == repoURL })
	if idx >= 0 {
		repos[idx] = rec
	} else {
		repos = append(repos, rec)
	}
	return writeJSONAtomic(m.paths.ReposFile, repos)
}

func (m *Manager) saveStremioPlugin(sourceURL, repoURL string, mf plugin.StremioManifest, raw []byte, actualHash string, allowPrivate bool) (domain.PluginState, error) {
	var state domain.PluginState
	if _, err := plugin.NewStremioProvider(mf, sourceURL, 10*time.Second, allowPrivate); err != nil {
		return state, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	targetPath := filepath.Join(m.paths.InstalledPluginsDir, sanitizeID(mf.ID)+".stremio.json")
	if err := atomicWriteWithBackup(targetPath, raw); err != nil {
		return state, err
	}
	st, err := m.loadStateLocked()
	if err != nil {
		return state, err
	}
	version := mf.Version
	if version == "" {
		version = "1.0.0"
	}
	state = domain.PluginState{
		ID:           mf.ID,
		Kind:         "stremio",
		Name:         mf.Name,
		Version:      version,
		APIVersion:   domain.CurrentPluginAPIVersion,
		Categories:   append([]string(nil), mf.Types...),
		Enabled:      true,
		AllowPrivate: allowPrivate,
		IsLocal:      false,
		RepoURL:      repoURL,
		SourceURL:    sourceURL,
		SHA256:       actualHash,
		FilePath:     targetPath,
		UpdatedAt:    time.Now().UTC(),
	}
	idx := slices.IndexFunc(st.Plugins, func(p domain.PluginState) bool { return p.ID == state.ID })
	if idx >= 0 {
		state.Enabled = st.Plugins[idx].Enabled
		if st.Plugins[idx].AllowPrivate {
			state.AllowPrivate = true
		}
		if st.Plugins[idx].RepoURL != "" && state.RepoURL == "" {
			state.RepoURL = st.Plugins[idx].RepoURL
		}
		st.Plugins[idx] = state
	} else {
		st.Plugins = append(st.Plugins, state)
	}
	return state, writeJSONAtomic(m.paths.PluginsStateFile, st)
}

// SyncStremioAddons refreshes installed Stremio manifests from their SourceURL.
func (m *Manager) SyncStremioAddons(ctx context.Context) []string {
	st, err := m.LoadState()
	if err != nil {
		return []string{err.Error()}
	}
	var warnings []string
	for _, p := range st.Plugins {
		if p.Kind != "stremio" || strings.TrimSpace(p.SourceURL) == "" {
			continue
		}
		raw, actualHash, err := m.downloadAndVerify(ctx, p.SourceURL, "")
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("stremio %s: %v", p.ID, err))
			continue
		}
		mf, ok := plugin.LooksLikeStremioManifest(raw)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("stremio %s: invalid manifest.json", p.ID))
			continue
		}
		if _, err := m.saveStremioPlugin(p.SourceURL, p.RepoURL, mf, raw, actualHash, p.AllowPrivate || m.allowPrivate); err != nil {
			warnings = append(warnings, fmt.Sprintf("stremio %s: %v", p.ID, err))
		}
	}
	return warnings
}

// SyncResult summarizes a full remote repository, JS plugin, extractor, and Stremio addon sync.
type SyncResult struct {
	ReposSynced       int
	PluginsUpdated    int
	ExtractorsUpdated int
	AddonsSynced      int
	Warnings          []string
}

// SyncAll refreshes all registered repositories, updates installed repo-owned plugins and extractors
// when their manifest hash/version/URL changes, updates standalone remote JS plugins, and refreshes
// installed Stremio addons.
func (m *Manager) SyncAll(ctx context.Context) (SyncResult, error) {
	var res SyncResult
	repos, err := m.ListRepos()
	if err != nil {
		return res, err
	}

	for _, r := range repos {
		mf, err := m.AddRepo(ctx, r.URL)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("repo %s: %v", r.Name, err))
			continue
		}
		res.ReposSynced++

		pluginByID := make(map[string]domain.RepoPluginEntry, len(mf.Plugins))
		for _, entry := range mf.Plugins {
			pluginByID[entry.ID] = entry
		}
		extByID := make(map[string]domain.RepoExtractorEntry, len(mf.Extractors))
		for _, entry := range mf.Extractors {
			extByID[entry.ID] = entry
		}

		st, err := m.LoadState()
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("state %s: %v", r.Name, err))
			continue
		}
		for _, p := range st.Plugins {
			if p.IsLocal || p.RepoURL != r.URL {
				continue
			}
			entry, ok := pluginByID[p.ID]
			if !ok {
				continue
			}
			hashChanged := entry.SHA256 != "" && !strings.EqualFold(entry.SHA256, p.SHA256)
			if !hashChanged && entry.Version == p.Version && entry.URL == p.SourceURL {
				continue
			}
			if _, err := m.InstallPlugin(ctx, r.URL, entry, false); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s: %v", p.ID, err))
				continue
			}
			res.PluginsUpdated++
		}
		for _, e := range st.Extractors {
			if e.IsLocal || e.RepoURL != r.URL {
				continue
			}
			entry, ok := extByID[e.ID]
			if !ok {
				continue
			}
			hashChanged := entry.SHA256 != "" && !strings.EqualFold(entry.SHA256, e.SHA256)
			if !hashChanged && entry.Version == e.Version {
				continue
			}
			if _, err := m.InstallExtractor(ctx, r.URL, entry, false); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("extractor %s: %v", e.ID, err))
				continue
			}
			res.ExtractorsUpdated++
		}
	}

	st, err := m.LoadState()
	if err != nil {
		return res, err
	}
	for _, p := range st.Plugins {
		if p.IsLocal || p.Kind == "stremio" || p.RepoURL != "" {
			continue
		}
		lowerURL := strings.ToLower(strings.TrimSpace(p.SourceURL))
		if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
			continue
		}
		raw, actualHash, err := m.downloadAndVerify(ctx, p.SourceURL, "")
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s: %v", p.ID, err))
			continue
		}
		if strings.EqualFold(actualHash, p.SHA256) {
			continue
		}
		jp, err := plugin.CompileJSProvider(p.ID+".js", string(raw), plugin.SandboxOptions{
			ExecTimeout:  10 * time.Second,
			HTTPTimeout:  5 * time.Second,
			AllowPrivate: p.AllowPrivate || m.allowPrivate,
		})
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s: %v", p.ID, err))
			continue
		}
		mf := jp.Manifest()
		if mf.APIVersion != domain.CurrentPluginAPIVersion {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s: unsupported apiVersion %d", p.ID, mf.APIVersion))
			continue
		}
		if _, err := m.saveJSPlugin("", domain.RepoPluginEntry{
			ID:           mf.ID,
			Name:         mf.Name,
			Version:      mf.Version,
			APIVersion:   mf.APIVersion,
			Categories:   append([]string(nil), mf.Categories...),
			URL:          p.SourceURL,
			AllowPrivate: p.AllowPrivate || m.allowPrivate,
		}, raw, actualHash); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s: %v", p.ID, err))
			continue
		}
		res.PluginsUpdated++
	}

	for _, p := range st.Plugins {
		if p.Kind == "stremio" && strings.TrimSpace(p.SourceURL) != "" {
			res.AddonsSynced++
		}
	}
	if res.AddonsSynced > 0 {
		res.Warnings = append(res.Warnings, m.SyncStremioAddons(ctx)...)
	}
	return res, nil
}

// InstallPlugin downloads a remote plugin, enforces sha256 + apiVersion + compilation,
// backs up the previous version to .prev, and atomically swaps the file into place.
func (m *Manager) InstallPlugin(ctx context.Context, repoURL string, entry domain.RepoPluginEntry, allowMissingSHA256 bool) (domain.PluginState, error) {
	var state domain.PluginState
	if entry.APIVersion != domain.CurrentPluginAPIVersion {
		return state, fmt.Errorf("plugin %q has apiVersion %d (supported: %d)", entry.ID, entry.APIVersion, domain.CurrentPluginAPIVersion)
	}
	if strings.TrimSpace(entry.SHA256) == "" && !allowMissingSHA256 {
		return state, fmt.Errorf("plugin %q missing required sha256 digest", entry.ID)
	}

	raw, actualHash, err := m.downloadAndVerify(ctx, entry.URL, entry.SHA256)
	if err != nil {
		return state, err
	}

	if strings.EqualFold(entry.Kind, "stremio") {
		mf, ok := plugin.LooksLikeStremioManifest(raw)
		if !ok {
			return state, fmt.Errorf("plugin %q URL is not a valid Stremio manifest.json", entry.ID)
		}
		if entry.Name != "" {
			mf.Name = entry.Name
		}
		return m.saveStremioPlugin(plugin.NormalizeStremioManifestURL(entry.URL), repoURL, mf, raw, actualHash, m.allowPrivate || entry.AllowPrivate)
	}

	if _, err := plugin.CompileJSProvider(entry.ID+".js", string(raw), plugin.SandboxOptions{
		ExecTimeout:  10 * time.Second,
		HTTPTimeout:  5 * time.Second,
		AllowPrivate: m.allowPrivate || entry.AllowPrivate,
	}); err != nil {
		return state, fmt.Errorf("validate downloaded plugin %q: %w", entry.ID, err)
	}
	return m.saveJSPlugin(repoURL, entry, raw, actualHash)
}

func (m *Manager) addStandaloneJSPlugin(ctx context.Context, source string) (AddSourceResult, error) {
	var res AddSourceResult
	var (
		raw        []byte
		actualHash string
		err        error
		sourceURL  string
	)
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		raw, actualHash, err = m.downloadAndVerify(ctx, source, "")
		if err != nil {
			return res, err
		}
		sourceURL = source
	} else {
		f, err := os.Open(source)
		if err != nil {
			return res, fmt.Errorf("open plugin file: %w", err)
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
		if err != nil {
			return res, err
		}
		if len(raw) > maxManifestBytes {
			return res, fmt.Errorf("plugin file exceeds %d bytes", maxManifestBytes)
		}
		sum := sha256.Sum256(raw)
		actualHash = hex.EncodeToString(sum[:])
	}

	jp, err := plugin.CompileJSProvider(filepath.Base(source), string(raw), plugin.SandboxOptions{
		ExecTimeout:  10 * time.Second,
		HTTPTimeout:  5 * time.Second,
		AllowPrivate: m.allowPrivate,
	})
	if err != nil {
		return res, fmt.Errorf("validate JS plugin: %w", err)
	}
	mf := jp.Manifest()
	if mf.APIVersion != domain.CurrentPluginAPIVersion {
		return res, fmt.Errorf("plugin %q has apiVersion %d (supported: %d)", mf.ID, mf.APIVersion, domain.CurrentPluginAPIVersion)
	}
	st, err := m.saveJSPlugin("", domain.RepoPluginEntry{
		ID:           mf.ID,
		Name:         mf.Name,
		Version:      mf.Version,
		APIVersion:   mf.APIVersion,
		Categories:   append([]string(nil), mf.Categories...),
		URL:          sourceURL,
		AllowPrivate: m.allowPrivate,
	}, raw, actualHash)
	if err != nil {
		return res, err
	}
	return AddSourceResult{Kind: "plugin", Plugin: st}, nil
}

func (m *Manager) saveJSPlugin(repoURL string, entry domain.RepoPluginEntry, raw []byte, actualHash string) (domain.PluginState, error) {
	var state domain.PluginState
	m.mu.Lock()
	defer m.mu.Unlock()

	targetPath := filepath.Join(m.paths.InstalledPluginsDir, sanitizeID(entry.ID)+".js")
	if err := atomicWriteWithBackup(targetPath, raw); err != nil {
		return state, err
	}

	st, err := m.loadStateLocked()
	if err != nil {
		return state, err
	}
	state = domain.PluginState{
		ID:           entry.ID,
		Name:         entry.Name,
		Version:      entry.Version,
		APIVersion:   entry.APIVersion,
		Categories:   append([]string(nil), entry.Categories...),
		Enabled:      true,
		AllowPrivate: entry.AllowPrivate,
		IsLocal:      false,
		RepoURL:      repoURL,
		SourceURL:    entry.URL,
		SHA256:       actualHash,
		FilePath:     targetPath,
		UpdatedAt:    time.Now().UTC(),
	}
	idx := slices.IndexFunc(st.Plugins, func(p domain.PluginState) bool { return p.ID == entry.ID })
	if idx >= 0 {
		state.Enabled = st.Plugins[idx].Enabled
		if st.Plugins[idx].AllowPrivate {
			state.AllowPrivate = true
		}
		st.Plugins[idx] = state
	} else {
		st.Plugins = append(st.Plugins, state)
	}
	return state, writeJSONAtomic(m.paths.PluginsStateFile, st)
}

// InstallExtractor downloads and installs a JS extractor with atomic swap + .prev backup.
func (m *Manager) InstallExtractor(ctx context.Context, repoURL string, entry domain.RepoExtractorEntry, allowMissingSHA256 bool) (domain.ExtractorState, error) {
	var state domain.ExtractorState
	if entry.APIVersion != domain.CurrentPluginAPIVersion {
		return state, fmt.Errorf("extractor %q has apiVersion %d (supported: %d)", entry.ID, entry.APIVersion, domain.CurrentPluginAPIVersion)
	}
	if strings.TrimSpace(entry.SHA256) == "" && !allowMissingSHA256 {
		return state, fmt.Errorf("extractor %q missing required sha256 digest", entry.ID)
	}

	raw, actualHash, err := m.downloadAndVerify(ctx, entry.URL, entry.SHA256)
	if err != nil {
		return state, err
	}
	if _, err := plugin.CompileJSExtractor(string(raw), 5*time.Second, 10*time.Second, m.allowPrivate); err != nil {
		return state, fmt.Errorf("validate extractor %q: %w", entry.ID, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	targetPath := filepath.Join(m.paths.InstalledExtractDir, sanitizeID(entry.ID)+".js")
	if err := atomicWriteWithBackup(targetPath, raw); err != nil {
		return state, err
	}

	st, err := m.loadStateLocked()
	if err != nil {
		return state, err
	}
	state = domain.ExtractorState{
		ID:         entry.ID,
		Name:       entry.Name,
		Version:    entry.Version,
		APIVersion: entry.APIVersion,
		Enabled:    true,
		IsLocal:    false,
		RepoURL:    repoURL,
		SHA256:     actualHash,
		FilePath:   targetPath,
		UpdatedAt:  time.Now().UTC(),
	}
	idx := slices.IndexFunc(st.Extractors, func(e domain.ExtractorState) bool { return e.ID == entry.ID })
	if idx >= 0 {
		st.Extractors[idx] = state
	} else {
		st.Extractors = append(st.Extractors, state)
	}
	return state, writeJSONAtomic(m.paths.PluginsStateFile, st)
}

// RollbackPlugin restores the previous .js.prev version of an installed plugin.
func (m *Manager) RollbackPlugin(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	targetPath := filepath.Join(m.paths.InstalledPluginsDir, sanitizeID(id)+".js")
	prevPath := targetPath + ".prev"
	raw, err := os.ReadFile(prevPath)
	if err != nil {
		return fmt.Errorf("no previous version available for %q: %w", id, err)
	}
	return atomicWriteWithBackup(targetPath, raw)
}

// DeleteRepo removes a repository record from DataDir/repos.json by URL and uninstalls
// all non-local plugins and extractors belonging to that repository.
func (m *Manager) DeleteRepo(repoURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	repos, err := m.listReposLocked()
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(repos, func(r domain.RepoRecord) bool { return r.URL == repoURL })
	if idx < 0 {
		return fmt.Errorf("repository %q not found", repoURL)
	}
	repos = append(repos[:idx], repos[idx+1:]...)
	if err := writeJSONAtomic(m.paths.ReposFile, repos); err != nil {
		return err
	}

	st, err := m.loadStateLocked()
	if err != nil {
		return err
	}
	var removedPaths []string
	keptPlugins := make([]domain.PluginState, 0, len(st.Plugins))
	for _, p := range st.Plugins {
		if !p.IsLocal && p.RepoURL == repoURL {
			if strings.TrimSpace(p.FilePath) != "" {
				removedPaths = append(removedPaths, p.FilePath)
			}
			continue
		}
		keptPlugins = append(keptPlugins, p)
	}
	keptExtractors := make([]domain.ExtractorState, 0, len(st.Extractors))
	for _, e := range st.Extractors {
		if !e.IsLocal && e.RepoURL == repoURL {
			if strings.TrimSpace(e.FilePath) != "" {
				removedPaths = append(removedPaths, e.FilePath)
			}
			continue
		}
		keptExtractors = append(keptExtractors, e)
	}
	if len(keptPlugins) != len(st.Plugins) || len(keptExtractors) != len(st.Extractors) {
		st.Plugins = keptPlugins
		st.Extractors = keptExtractors
		if err := writeJSONAtomic(m.paths.PluginsStateFile, st); err != nil {
			return err
		}
		for _, fp := range removedPaths {
			if err := os.Remove(fp); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			_ = os.Remove(fp + ".prev")
		}
	}
	return nil
}

// RemovePlugin uninstalls a direct JS plugin or Stremio addon from state and removes its cached file.
// Plugins belonging to an active registered repository cannot be deleted individually.
func (m *Manager) RemovePlugin(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	st, err := m.loadStateLocked()
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(st.Plugins, func(p domain.PluginState) bool { return p.ID == id })
	if idx < 0 {
		return fmt.Errorf("plugin %q not found in state", id)
	}
	target := st.Plugins[idx]
	if target.IsLocal {
		return fmt.Errorf("local plugin %q can only be removed from the local folder", id)
	}
	if target.RepoURL != "" {
		repos, err := m.listReposLocked()
		if err != nil {
			return err
		}
		if slices.ContainsFunc(repos, func(r domain.RepoRecord) bool { return r.URL == target.RepoURL }) {
			return fmt.Errorf("plugin %q belongs to repository %q; disable it or delete the repository instead", id, target.RepoURL)
		}
	}
	st.Plugins = append(st.Plugins[:idx], st.Plugins[idx+1:]...)
	if err := writeJSONAtomic(m.paths.PluginsStateFile, st); err != nil {
		return err
	}
	if strings.TrimSpace(target.FilePath) != "" {
		if err := os.Remove(target.FilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = os.Remove(target.FilePath + ".prev")
	}
	return nil
}

// SetPluginEnabled toggles whether a plugin is loaded into the active runtime.
func (m *Manager) SetPluginEnabled(id string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	st, err := m.loadStateLocked()
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(st.Plugins, func(p domain.PluginState) bool { return p.ID == id })
	if idx < 0 {
		return fmt.Errorf("plugin %q not found in state", id)
	}
	st.Plugins[idx].Enabled = enabled
	st.Plugins[idx].UpdatedAt = time.Now().UTC()
	return writeJSONAtomic(m.paths.PluginsStateFile, st)
}

// LoadState reads DataDir/plugins-state.json.
func (m *Manager) LoadState() (PluginsStateFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadStateLocked()
}

func (m *Manager) loadStateLocked() (PluginsStateFile, error) {
	var st PluginsStateFile
	data, err := os.ReadFile(m.paths.PluginsStateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, err
	}
	return st, nil
}

// SyncAndLoad reconciles installed + local plugins/extractors on disk and loads enabled ones
// into pluginMgr, returning the full plugin list and any non-fatal load warnings.
func (m *Manager) SyncAndLoad(pluginMgr *plugin.Manager, cfg config.Config) ([]domain.PluginState, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	execTimeout := time.Duration(cfg.Plugin.TimeoutSec) * time.Second
	httpTimeout := time.Duration(cfg.Plugin.HTTPTimeoutSec) * time.Second
	pluginMgr.Reset(httpTimeout, execTimeout, m.allowPrivate)
	pluginMgr.SetConcurrency(cfg.Plugin.SearchConcurrency)
	pluginMgr.SetLanguageFilter(cfg.Plugin.LanguageFilter)

	st, err := m.loadStateLocked()
	if err != nil {
		return nil, nil, err
	}

	var warnings []string
	seenPlugins := make(map[string]domain.PluginState)
	for _, p := range st.Plugins {
		if _, err := os.Stat(p.FilePath); err == nil {
			seenPlugins[p.ID] = p
		}
	}

	// Scan ConfigDir/plugins/local/*.js automatically.
	localFiles, _ := filepath.Glob(filepath.Join(m.paths.LocalPluginsDir, "*.js"))
	for _, file := range localFiles {
		opts := plugin.SandboxOptions{
			ExecTimeout:  execTimeout,
			HTTPTimeout:  httpTimeout,
			AllowPrivate: m.allowPrivate,
		}
		compiled, err := pluginMgr.LoadPluginFile(file, opts)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("local plugin %s: %v", filepath.Base(file), err))
			continue
		}
		mf := compiled.Manifest()
		allowPriv := m.allowPrivate || slices.Contains(cfg.Plugin.AllowPrivate, mf.ID)
		if allowPriv && !opts.AllowPrivate {
			opts.AllowPrivate = true
			compiled, _ = pluginMgr.LoadPluginFile(file, opts)
		}
		seenPlugins[mf.ID] = domain.PluginState{
			ID:           mf.ID,
			Name:         mf.Name,
			Version:      mf.Version,
			APIVersion:   mf.APIVersion,
			Enabled:      true,
			AllowPrivate: allowPriv,
			IsLocal:      true,
			FilePath:     file,
			UpdatedAt:    time.Now().UTC(),
		}
	}

	// Load enabled installed plugins (JS + Stremio).
	for id, p := range seenPlugins {
		if p.IsLocal || !p.Enabled {
			continue
		}
		allowPriv := m.allowPrivate || p.AllowPrivate || slices.Contains(cfg.Plugin.AllowPrivate, id)
		if p.Kind == "stremio" {
			raw, err := os.ReadFile(p.FilePath)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("stremio %s: %v", id, err))
				continue
			}
			var mf plugin.StremioManifest
			if err := json.Unmarshal(raw, &mf); err != nil {
				warnings = append(warnings, fmt.Sprintf("stremio %s: %v", id, err))
				continue
			}
			sp, err := plugin.NewStremioProvider(mf, p.SourceURL, httpTimeout, allowPriv)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("stremio %s: %v", id, err))
				continue
			}
			pluginMgr.RegisterProvider(sp)
			continue
		}
		if _, err := pluginMgr.LoadPluginFile(p.FilePath, plugin.SandboxOptions{
			ExecTimeout:  execTimeout,
			HTTPTimeout:  httpTimeout,
			AllowPrivate: allowPriv,
		}); err != nil {
			warnings = append(warnings, fmt.Sprintf("plugin %s: %v", id, err))
		}
	}

	// Load installed + local JS extractors.
	for _, ext := range st.Extractors {
		if !ext.Enabled {
			continue
		}
		if _, err := pluginMgr.LoadExtractorFile(ext.FilePath, m.allowPrivate); err != nil {
			warnings = append(warnings, fmt.Sprintf("extractor %s: %v", ext.ID, err))
		}
	}
	localExts, _ := filepath.Glob(filepath.Join(m.paths.LocalExtractorsDir, "*.js"))
	for _, file := range localExts {
		if _, err := pluginMgr.LoadExtractorFile(file, m.allowPrivate); err != nil {
			warnings = append(warnings, fmt.Sprintf("local extractor %s: %v", filepath.Base(file), err))
		}
	}

	pluginMgr.SyncBuiltinAggregators(httpTimeout)

	all := make([]domain.PluginState, 0, len(seenPlugins))
	for _, p := range seenPlugins {
		all = append(all, p)
	}
	slices.SortFunc(all, func(a, b domain.PluginState) int {
		return strings.Compare(a.Name, b.Name)
	})
	return all, warnings, nil
}

func (m *Manager) downloadAndVerify(ctx context.Context, rawURL, expectedSHA256 string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("download %s returned HTTP %d", rawURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	actual := hex.EncodeToString(sum[:])
	if expectedSHA256 != "" && !strings.EqualFold(actual, strings.TrimSpace(expectedSHA256)) {
		return nil, "", fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedSHA256, actual)
	}
	return raw, actual, nil
}

func atomicWriteWithBackup(targetPath string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return err
	}
	tmpPath := targetPath + ".tmp"
	if err := os.WriteFile(tmpPath, content, 0o644); err != nil {
		return err
	}
	if old, err := os.ReadFile(targetPath); err == nil {
		_ = os.WriteFile(targetPath+".prev", old, 0o644)
	}
	return os.Rename(tmpPath, targetPath)
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "plugin"
	}
	return b.String()
}
