package daemon

import (
	"io"
	"net/http"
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
	opencodePath := filepath.Join(home, ".config", "opencode", "plugin", "agent-firehose.js")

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
