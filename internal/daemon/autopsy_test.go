package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agentfirehose/internal/adapters/push"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/privacy"
)

// autopsyDaemonConfig spools Claude fixtures; an OpenCode record with its
// session id rewritten makes "claude-fixture-session" ambiguous.
func autopsyDaemonConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := testConfig(t)
	admit := func(source, adapter, name string, rewrites ...string) {
		raw, err := os.ReadFile(filepath.Join("..", "adapters", adapter, "testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		ev, err := push.Parse(source, "", []byte(strings.NewReplacer(rewrites...).Replace(string(raw))))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{SpoolDir: cfg.SpoolDir, Policy: privacy.ModeBalanced}, *ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"session_start", "user_prompt_submit", "pre_tool_use_bash", "post_tool_use_bash", "stop"} {
		admit("claude-code", "claudecode", name)
	}
	admit("claude-code", "claudecode", "stop_failure")
	admit("opencode", "opencode", "session_idle", "ses_fixture01", "claude-fixture-session")
	return cfg
}

func autopsyGET(t *testing.T, url, origin string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestAutopsyRoute(t *testing.T) {
	cfg := autopsyDaemonConfig(t)
	ts := testServer(t, cfg)
	status, body := autopsyGET(t, ts.URL+"/sessions/session-fixture/autopsy", "")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	if strings.Contains(body, ":null") || !strings.Contains(body, `"errors":[]`) {
		t.Errorf("empty slices must be []: %s", body)
	}
	var got, want capture.Autopsy
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	scan, err := capture.AutopsyOnce(context.Background(), cfg.SpoolDir, "session-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(scan)
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if got.Events != 5 || !reflect.DeepEqual(got, want) {
		t.Errorf("route %+v\nscan %+v", got, want)
	}
}

func TestAutopsyRouteNotFoundAndAmbiguous(t *testing.T) {
	ts := testServer(t, autopsyDaemonConfig(t))
	for _, path := range []string{"/sessions/no-such/autopsy", "/sessions/session-fixture/autopsy?source=codex"} {
		status, body := autopsyGET(t, ts.URL+path, "")
		if status != http.StatusNotFound || !strings.HasPrefix(body, "no events for session") {
			t.Errorf("%s: %d %q", path, status, body)
		}
	}
	status, body := autopsyGET(t, ts.URL+"/sessions/claude-fixture-session/autopsy", "")
	if status != http.StatusBadRequest || !strings.Contains(body, "claude-code, opencode") {
		t.Errorf("ambiguous: %d %q", status, body)
	}
	if status, _ := autopsyGET(t, ts.URL+"/sessions/claude-fixture-session/autopsy?source=opencode", ""); status != http.StatusOK {
		t.Errorf("named source: %d", status)
	}
}

func TestAutopsyRouteRejectsForeignOrigin(t *testing.T) {
	ts := testServer(t, autopsyDaemonConfig(t))
	url := ts.URL + "/sessions/session-fixture/autopsy"
	// The origin guard is global, so the allowed origin proves the route exists.
	if status, _ := autopsyGET(t, url, "tauri://localhost"); status != http.StatusOK {
		t.Errorf("allowed origin: %d", status)
	}
	if status, _ := autopsyGET(t, url, "https://evil.example"); status != http.StatusForbidden {
		t.Errorf("foreign origin: %d", status)
	}
}
