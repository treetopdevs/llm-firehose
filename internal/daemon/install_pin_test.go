package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The /install/{adapter} route is frozen local API: pin each adapter's exact
// status and body so the shared installer dispatch cannot drift it.
func TestInstallEndpointBodiesArePinned(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	ts := httptestNewServerWithHome(t, cfg, home)
	opencodePath := jsonText(t, filepath.Join(home, ".config", "opencode", "plugin", "agent-firehose.js"))

	cases := []struct {
		adapter, body string
		status        int
		want          string
	}{
		{"claude-code", "", 200, `{"detail":"hooks merged into ~/.claude/settings.json (backup: settings.json.bak); restart running Claude Code sessions","ok":true}`},
		{"claude-otel", "", 200, `{"detail":"supplemental Claude OTLP/HTTP JSON enabled for the local daemon; restart running Claude Code sessions","ok":true}`},
		{"claude-otel", `{"forward":true,"replace":true}`, 400, "replace and forward are mutually exclusive\n"},
		{"opencode", "", 200, `{"detail":"plugin written to ` + opencodePath + `; restart OpenCode to load it","ok":true}`},
		{"codex", "", 200, `{"detail":"Codex hooks configured in ~/.codex/hooks.json (backup: hooks.json.bak); review and trust them in Codex /hooks, then start a fresh task","ok":true}`},
		{"antigravity", "", 200, `{"detail":"Antigravity hooks merged into ~/.gemini/config/hooks.json (backup: hooks.json.bak); start a fresh agy conversation to pick them up","ok":true}`},
		{"emacs", "", 404, `unknown adapter "emacs" (want antigravity, claude-code, claude-otel, codex, or opencode)` + "\n"},
	}
	for _, c := range cases {
		resp, err := http.Post(ts.URL+"/install/"+c.adapter, "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatalf("POST /install/%s: %v", c.adapter, err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status || strings.TrimSuffix(string(got), "\n") != strings.TrimSuffix(c.want, "\n") {
			t.Errorf("/install/%s %s = %d %q, want %d %q", c.adapter, c.body, resp.StatusCode, got, c.status, c.want)
		}
	}
}

func TestInstallEndpointForwardBodyIsPinned(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:1738","OTEL_EXPORTER_OTLP_PROTOCOL":"http/json","OTEL_LOGS_EXPORTER":"otlp","OTEL_METRICS_EXPORTER":"otlp"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := New(testEngine(t, cfg), cfg, home, "test-version")
	srv.Environ = []string{"PATH=/usr/bin"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/install/claude-otel", "application/json", strings.NewReader(`{"forward":true}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	prefix := `{"detail":"supplemental Claude OTLP/HTTP JSON enabled for the local daemon; restart running Claude Code sessions; your existing collector keeps receiving telemetry through Firehose (backup: ` + jsonText(t, filepath.Join(home, ".claude"))
	if resp.StatusCode != 200 || !strings.HasPrefix(string(got), prefix) || !strings.HasSuffix(strings.TrimSpace(string(got)), `)","ok":true}`) {
		t.Fatalf("forward install = %d %s", resp.StatusCode, got)
	}
}

func TestInstallEndpointConflictBodyIsPinned(t *testing.T) {
	cfg := testConfig(t)
	srv := New(testEngine(t, cfg), cfg, t.TempDir(), "test-version")
	srv.Environ = []string{"PATH=/usr/bin", "OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/install/claude-otel", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || string(got) != "process environment already configures OTEL_EXPORTER_OTLP_ENDPOINT; refusing to override (unset it, or install from a shell without it): existing telemetry configuration conflict\n" {
		t.Fatalf("conflict install = %d %q", resp.StatusCode, got)
	}
}

// jsonText is s as it appears inside a JSON string, so Windows path
// separators are escaped in expectations exactly as writeJSON escapes them.
func jsonText(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b[1 : len(b)-1])
}
