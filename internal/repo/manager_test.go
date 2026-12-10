package repo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zetyurko/mov-tui/internal/config"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"github.com/Zetyurko/mov-tui/internal/plugin"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestInstallVerifySHA256AndAtomicRollback(t *testing.T) {
	tmp := t.TempDir()
	paths := config.ResolvePaths(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"), filepath.Join(tmp, "cache"))
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}

	v1Code := `plugin.register({
		apiVersion: 1, id: "demo", name: "Demo", version: "1.0.0", capabilities: {home: false},
		search(q,p){ return {items:[]}; }, getDetails(id){ return {id:id, title:"v1"}; },
		getEpisodes(id,p){ return {items:[{episodeKey:"main", title:"v1"}]}; }, getStreams(id,ep){ return []; }
	});`
	v2Code := `plugin.register({
		apiVersion: 1, id: "demo", name: "Demo", version: "2.0.0", capabilities: {home: false},
		search(q,p){ return {items:[]}; }, getDetails(id){ return {id:id, title:"v2"}; },
		getEpisodes(id,p){ return {items:[{episodeKey:"main", title:"v2"}]}; }, getStreams(id,ep){ return []; }
	});`

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.js", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(v1Code)) })
	mux.HandleFunc("/v2.js", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(v2Code)) })
	mux.HandleFunc("/repo.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(domain.RepoManifest{
			Name:            "Test Repo",
			ManifestVersion: 1,
			Plugins: []domain.RepoPluginEntry{
				{
					APIVersion: 1, ID: "demo", Name: "Demo", Version: "1.0.0",
					URL: srv.URL + "/v1.js", SHA256: sha256Hex(v1Code),
				},
			},
		})
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	mgr := NewManager(paths, 5*time.Second, true)
	ctx := context.Background()

	mf, err := mgr.AddRepo(ctx, srv.URL+"/repo.json")
	if err != nil || len(mf.Plugins) != 1 {
		t.Fatalf("AddRepo failed: %v", err)
	}

	// Missing SHA-256 rejected by default
	_, err = mgr.InstallPlugin(ctx, srv.URL+"/repo.json", domain.RepoPluginEntry{
		APIVersion: 1, ID: "demo", Name: "Demo", Version: "1.0.0", URL: srv.URL + "/v1.js",
	}, false)
	if err == nil {
		t.Fatalf("expected error when sha256 is empty")
	}

	// Install v1
	st1, err := mgr.InstallPlugin(ctx, srv.URL+"/repo.json", mf.Plugins[0], false)
	if err != nil {
		t.Fatalf("Install v1 failed: %v", err)
	}

	// Upgrade to v2 -> v1 must be preserved in .prev
	_, err = mgr.InstallPlugin(ctx, srv.URL+"/repo.json", domain.RepoPluginEntry{
		APIVersion: 1, ID: "demo", Name: "Demo", Version: "2.0.0",
		URL: srv.URL + "/v2.js", SHA256: sha256Hex(v2Code),
	}, false)
	if err != nil {
		t.Fatalf("Install v2 failed: %v", err)
	}

	// Rollback back to v1
	if err := mgr.RollbackPlugin("demo"); err != nil {
		t.Fatalf("RollbackPlugin failed: %v", err)
	}
	rolled, err := os.ReadFile(st1.FilePath)
	if err != nil || string(rolled) != v1Code {
		t.Fatalf("expected rolled back v1 code, got %q err=%v", string(rolled), err)
	}

	// Verify SyncAndLoad picks up local drop-in + installed plugin.
	localCode := fmt.Sprintf(`plugin.register({
		apiVersion: 1, id: "local-test", name: "Local Test", version: "1.0.0", capabilities: {home: false},
		search(q,p){ return {items:[]}; }, getDetails(id){ return {id:id, title:"L"}; },
		getEpisodes(id,p){ return {items:[{episodeKey:"main", title:"L"}]}; }, getStreams(id,ep){ return []; }
	});`)
	if err := os.WriteFile(filepath.Join(paths.LocalPluginsDir, "local_test.js"), []byte(localCode), 0o644); err != nil {
		t.Fatalf("write local plugin failed: %v", err)
	}

	pm := plugin.NewManager(5*time.Second, 10*time.Second, 2, true)
	all, warnings, err := mgr.SyncAndLoad(pm, config.Default())
	if err != nil || len(warnings) != 0 {
		t.Fatalf("SyncAndLoad failed: err=%v warnings=%v", err, warnings)
	}
	if len(all) != 2 || len(pm.List()) != 2 {
		t.Fatalf("expected 2 loaded plugins (demo + local-test), got %d / %d", len(all), len(pm.List()))
	}
}

func TestManagerConcurrentStateAndRepoAccess(t *testing.T) {
	tmp := t.TempDir()
	paths := config.ResolvePaths(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"), filepath.Join(tmp, "cache"))
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}

	code := `plugin.register({
		apiVersion: 1, id: "demo", name: "Demo", version: "1.0.0", capabilities: {home: false},
		search(q,p){ return {items:[]}; }, getDetails(id){ return {id:id, title:"D"}; },
		getEpisodes(id,p){ return {items:[{episodeKey:"main", title:"D"}]}; }, getStreams(id,ep){ return []; }
	});`
	pluginPath := filepath.Join(paths.InstalledPluginsDir, "demo.js")
	if err := os.WriteFile(pluginPath, []byte(code), 0o644); err != nil {
		t.Fatalf("write plugin failed: %v", err)
	}
	if err := writeJSONAtomic(paths.PluginsStateFile, PluginsStateFile{
		Plugins: []domain.PluginState{{
			ID: "demo", Name: "Demo", Version: "1.0.0", APIVersion: 1, Enabled: true, FilePath: pluginPath,
		}},
	}); err != nil {
		t.Fatalf("seed plugins-state failed: %v", err)
	}
	if err := writeJSONAtomic(paths.ReposFile, []domain.RepoRecord{{
		URL: "https://example.com/repo.json", Name: "Example",
	}}); err != nil {
		t.Fatalf("seed repos failed: %v", err)
	}

	mgr := NewManager(paths, 5*time.Second, true)
	pm := plugin.NewManager(5*time.Second, 10*time.Second, 2, true)
	cfg := config.Default()

	var wg sync.WaitGroup
	errs := make(chan error, 30)
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func(idx int) {
			defer wg.Done()
			if err := mgr.SetPluginEnabled("demo", idx%2 == 0); err != nil {
				errs <- err
			}
		}(i)
		go func() {
			defer wg.Done()
			if _, _, err := mgr.SyncAndLoad(pm, cfg); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			repos, err := mgr.ListRepos()
			if err != nil {
				errs <- err
				return
			}
			if len(repos) != 1 {
				errs <- fmt.Errorf("expected 1 repo, got %d", len(repos))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent repo manager error: %v", err)
	}
}

func TestAddSourceSupportsStremioManifestAndSync(t *testing.T) {
	version := "1.0.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = fmt.Fprintf(w, `{"id":"stremio.test","name":"Stremio Test","version":%q,"types":["movie"],"resources":["catalog","stream"],"catalogs":[{"type":"movie","id":"top"}]}`, version)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	paths := config.ResolvePaths(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"), filepath.Join(tmp, "cache"))
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}

	mgr := NewManager(paths, 5*time.Second, true)
	res, err := mgr.AddSource(context.Background(), srv.URL+"/manifest.json")
	if err != nil {
		t.Fatalf("AddSource failed: %v", err)
	}
	if res.Kind != "stremio" || res.Plugin.Kind != "stremio" || res.Plugin.ID != "stremio.test" {
		t.Fatalf("unexpected AddSource result: %+v", res)
	}

	pm := plugin.NewManager(5*time.Second, 10*time.Second, 2, true)
	all, warnings, err := mgr.SyncAndLoad(pm, config.Default())
	_, hasStremio := pm.Get("stremio.test")
	if err != nil || len(warnings) != 0 || len(all) != 1 || !hasStremio || !pm.IsAggregator("media-aggregator") || len(pm.List()) != 2 {
		t.Fatalf("SyncAndLoad failed: all=%+v warnings=%v list=%d err=%v", all, warnings, len(pm.List()), err)
	}

	version = "1.1.0"
	if warns := mgr.SyncStremioAddons(context.Background()); len(warns) != 0 {
		t.Fatalf("SyncStremioAddons warnings: %v", warns)
	}
	st, err := mgr.LoadState()
	if err != nil || len(st.Plugins) != 1 || st.Plugins[0].Version != "1.1.0" {
		t.Fatalf("expected updated Stremio version 1.1.0 after sync, got %+v err=%v", st.Plugins, err)
	}

	// Fallback when user pastes configure or root addon URL instead of /manifest.json
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configure":
			_, _ = w.Write([]byte(`<!doctype html><html><body>Configure Addon</body></html>`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"id":"stremio.configure.test","name":"Configure Fallback","version":"2.0.0","types":["movie"],"resources":["stream"]}`))
		case "/cs-repo.json":
			_, _ = w.Write([]byte(`{"name":"CS Repo","manifestVersion":1,"pluginLists":["https://example.com/plugins.json"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv2.Close()

	res2, err := mgr.AddSource(context.Background(), srv2.URL+"/configure")
	if err != nil || res2.Kind != "stremio" || res2.Plugin.ID != "stremio.configure.test" {
		t.Fatalf("expected /configure URL to auto-resolve /manifest.json, got res=%+v err=%v", res2, err)
	}
	if _, err := mgr.AddSource(context.Background(), srv2.URL+"/cs-repo.json"); err == nil || !strings.Contains(err.Error(), "CloudStream") {
		t.Fatalf("expected explicit CloudStream incompatibility error, got %v", err)
	}

	// Verify RemovePlugin deletes installed Stremio addon & file, and DeleteRepo removes repos.
	if err := mgr.RemovePlugin("stremio.configure.test"); err != nil {
		t.Fatalf("RemovePlugin failed: %v", err)
	}
	stAfter, err := mgr.LoadState()
	if err != nil || len(stAfter.Plugins) != 1 || stAfter.Plugins[0].ID != "stremio.test" {
		t.Fatalf("expected stremio.configure.test removed, got %+v err=%v", stAfter.Plugins, err)
	}
	if _, err := mgr.AddSource(context.Background(), srv2.URL+"/cs-repo.json"); err == nil {
		// Seed a regular repo and delete it.
		srvRepo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"name":"Delete Me Repo","manifestVersion":1,"plugins":[]}`))
		}))
		defer srvRepo.Close()
		if _, err := mgr.AddRepo(context.Background(), srvRepo.URL); err != nil {
			t.Fatalf("AddRepo failed: %v", err)
		}
		if err := mgr.DeleteRepo(srvRepo.URL); err != nil {
			t.Fatalf("DeleteRepo failed: %v", err)
		}
		repos, err := mgr.ListRepos()
		if err != nil || len(repos) != 0 {
			t.Fatalf("expected empty repos after DeleteRepo, got %+v err=%v", repos, err)
		}
	}

	// Verify standalone local .js plugin can be added manually via AddSource and disabled/deleted like Stremio.
	jsPath := filepath.Join(t.TempDir(), "custom_provider.js")
	jsBody := `plugin.register({
  id: "manual.js",
  name: "Manual JS",
  version: "1.0.0",
  apiVersion: 1,
  lang: "en",
  getHome(page) { return { items: [] }; },
  search(q, page) { return { items: [] }; },
  getDetails(id) { return { id: id, title: "Demo" }; },
  getEpisodes(id, page) { return { items: [] }; },
  getStreams(id, ep) { return []; }
});`
	if err := os.WriteFile(jsPath, []byte(jsBody), 0o644); err != nil {
		t.Fatalf("write manual js plugin failed: %v", err)
	}
	jsRes, err := mgr.AddSource(context.Background(), jsPath)
	if err != nil || jsRes.Kind != "plugin" || jsRes.Plugin.ID != "manual.js" || jsRes.Plugin.IsLocal {
		t.Fatalf("expected manual JS plugin added as non-local managed plugin, got res=%+v err=%v", jsRes, err)
	}
}

func TestSyncAllUpdatesRepoPluginsAndDeleteRepoCascade(t *testing.T) {
	paths := config.ResolvePaths(t.TempDir(), t.TempDir(), t.TempDir())
	mgr := NewManager(paths, 5*time.Second, true)

	jsV1 := `plugin.register({
  id: "demo.sync",
  name: "Demo Sync",
  version: "1.0.0",
  apiVersion: 1,
  lang: "en",
  getHome(page) { return { items: [] }; },
  search(q, page) { return { items: [] }; },
  getDetails(id) { return { id: id, title: "Demo v1" }; },
  getEpisodes(id, page) { return { items: [] }; },
  getStreams(id, ep) { return []; }
});`
	jsV2 := strings.ReplaceAll(jsV1, "1.0.0", "1.1.0")
	jsV2 = strings.ReplaceAll(jsV2, "Demo v1", "Demo v2")

	shaV1 := sha256Hex(jsV1)
	shaV2 := sha256Hex(jsV2)

	var useV2 bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plugin.js":
			if useV2 {
				_, _ = w.Write([]byte(jsV2))
			} else {
				_, _ = w.Write([]byte(jsV1))
			}
		case "/repo.json":
			ver, sha := "1.0.0", shaV1
			if useV2 {
				ver, sha = "1.1.0", shaV2
			}
			mf := domain.RepoManifest{
				Name:            "Sync Test Repo",
				ManifestVersion: 1,
				Plugins: []domain.RepoPluginEntry{{
					APIVersion: 1,
					ID:         "demo.sync",
					Name:       "Demo Sync",
					Version:    ver,
					Lang:       "en",
					Categories: []string{"movie"},
					URL:        srv.URL + "/plugin.js",
					SHA256:     sha,
				}},
			}
			_ = json.NewEncoder(w).Encode(mf)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	repoURL := srv.URL + "/repo.json"
	mf, err := mgr.AddRepo(context.Background(), repoURL)
	if err != nil {
		t.Fatalf("AddRepo failed: %v", err)
	}
	repos, err := mgr.ListRepos()
	if err != nil || len(repos) != 1 || len(repos[0].Plugins) != 1 {
		t.Fatalf("expected persisted repo plugins in RepoRecord, got %+v err=%v", repos, err)
	}

	if _, err := mgr.InstallPlugin(context.Background(), repoURL, mf.Plugins[0], false); err != nil {
		t.Fatalf("InstallPlugin failed: %v", err)
	}
	// Disable the plugin before syncing to verify SyncAll preserves Enabled=false.
	if err := mgr.SetPluginEnabled("demo.sync", false); err != nil {
		t.Fatalf("SetPluginEnabled failed: %v", err)
	}

	// Repo-owned plugins cannot be deleted individually.
	if err := mgr.RemovePlugin("demo.sync"); err == nil || !strings.Contains(err.Error(), "belongs to repository") {
		t.Fatalf("expected RemovePlugin to reject repo-owned plugin, got %v", err)
	}

	// Publish v2 on server and run SyncAll.
	useV2 = true
	syncRes, err := mgr.SyncAll(context.Background())
	if err != nil || syncRes.ReposSynced != 1 || syncRes.PluginsUpdated != 1 || len(syncRes.Warnings) != 0 {
		t.Fatalf("expected SyncAll to update 1 plugin cleanly, got res=%+v err=%v", syncRes, err)
	}
	st, err := mgr.LoadState()
	if err != nil || len(st.Plugins) != 1 {
		t.Fatalf("expected 1 plugin in state after SyncAll, got %+v err=%v", st.Plugins, err)
	}
	if st.Plugins[0].Version != "1.1.0" || st.Plugins[0].SHA256 != shaV2 || st.Plugins[0].Enabled {
		t.Fatalf("expected updated v1.1.0 with Enabled=false preserved, got %+v", st.Plugins[0])
	}

	// DeleteRepo removes the repo and cascades deletion to plugins owned by it.
	if err := mgr.DeleteRepo(repoURL); err != nil {
		t.Fatalf("DeleteRepo failed: %v", err)
	}
	stAfter, err := mgr.LoadState()
	if err != nil || len(stAfter.Plugins) != 0 {
		t.Fatalf("expected repo-owned plugin uninstalled on DeleteRepo, got %+v err=%v", stAfter.Plugins, err)
	}
}
