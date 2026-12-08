package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestVersionAndDoctorJSONCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "cfg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))

	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("version --json failed: %v", err)
	}
	if !strings.Contains(out.String(), `"pluginApiVersion": 1`) {
		t.Fatalf("unexpected version output: %s", out.String())
	}

	out.Reset()
	cmd2 := newRootCmd()
	cmd2.SetOut(&out)
	cmd2.SetArgs([]string{"doctor", "--json"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("doctor --json failed: %v", err)
	}
	if !strings.Contains(out.String(), `"dbHealthy": true`) {
		t.Fatalf("expected healthy DB in doctor output: %s", out.String())
	}
}

func TestPluginTestJSONAgainstMockServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			_ = json.NewEncoder(w).Encode(domain.PageResult[domain.MediaSummary]{
				Items: []domain.MediaSummary{{ID: "m1", Title: "Demo", MediaType: domain.MediaMovie}},
			})
		case "/details":
			_ = json.NewEncoder(w).Encode(domain.MediaDetails{ID: "m1", Title: "Demo", MediaType: domain.MediaMovie})
		case "/episodes":
			_ = json.NewEncoder(w).Encode(domain.PageResult[domain.Episode]{
				Items: []domain.Episode{{EpisodeKey: "main", Title: "Full Movie"}},
			})
		case "/streams":
			_ = json.NewEncoder(w).Encode([]domain.StreamSource{
				{URL: "https://cdn.example.com/demo.mp4", Quality: 720, Server: "Main", Format: "mp4"},
			})
		}
	}))
	defer srv.Close()

	fixture, err := os.ReadFile(filepath.Join("..", "..", "internal", "plugin", "testdata", "mock_provider.js"))
	if err != nil {
		t.Fatalf("read mock_provider.js: %v", err)
	}
	jsPath := filepath.Join(t.TempDir(), "mock.js")
	if err := os.WriteFile(jsPath, []byte("globalThis.__MOCK_BASE_URL = \""+srv.URL+"\";\n"+string(fixture)), 0o644); err != nil {
		t.Fatalf("write temp plugin: %v", err)
	}

	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"plugin", "test", jsPath, "--search", "demo", "--details", "m1", "--streams", "m1", "--episode", "main", "--allow-private", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("plugin test --json failed: %v", err)
	}
	if !strings.Contains(out.String(), `"Demo"`) || !strings.Contains(out.String(), "demo.mp4") {
		t.Fatalf("unexpected plugin test output: %s", out.String())
	}
}

func TestNoMousePersistentFlagParsing(t *testing.T) {
	root := newRootCmd()
	if err := root.ParseFlags([]string{"--no-mouse"}); err != nil {
		t.Fatalf("root --no-mouse ParseFlags failed: %v", err)
	}
	val, err := root.Flags().GetBool("no-mouse")
	if err != nil || !val {
		t.Fatalf("expected root --no-mouse=true, got val=%v err=%v", val, err)
	}

	root2 := newRootCmd()
	searchCmd, _, err := root2.Find([]string{"search"})
	if err != nil {
		t.Fatalf("find search subcommand: %v", err)
	}
	if err := searchCmd.ParseFlags([]string{"--no-mouse"}); err != nil {
		t.Fatalf("parse search --no-mouse failed: %v", err)
	}
	subVal, err := searchCmd.Flags().GetBool("no-mouse")
	if err != nil || !subVal {
		t.Fatalf("expected search inherited --no-mouse=true, got val=%v err=%v", subVal, err)
	}
}
