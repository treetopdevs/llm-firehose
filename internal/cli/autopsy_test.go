package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/push"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/cli"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

// autopsyFixture parses a real Claude hook payload. Rewrites change values of
// existing fields only, never the payload shape.
func autopsyFixture(t *testing.T, name string, rewrites ...string) event.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adapters", "claudecode", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	ev, err := push.Parse("claude-code", "", []byte(strings.NewReplacer(rewrites...).Replace(string(raw))))
	if err != nil {
		t.Fatal(err)
	}
	return *ev
}

func autopsyConfig(t *testing.T, events ...event.Event) config.Config {
	t.Helper()
	cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: "full"}
	for _, ev := range events {
		autopsyStore(t, cfg, ev)
	}
	return cfg
}

func autopsyStore(t *testing.T, cfg config.Config, ev event.Event) {
	t.Helper()
	if _, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{SpoolDir: cfg.SpoolDir, Policy: privacy.ModeFull}, ev); err != nil {
		t.Fatal(err)
	}
}

func autopsyRun(t *testing.T, cfg config.Config, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := cli.Autopsy(cfg, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func TestAutopsyCommandWorksWithoutDaemon(t *testing.T) {
	cfg := autopsyConfig(t, autopsyFixture(t, "user_prompt_submit"))
	out, notice, err := autopsyRun(t, cfg, "session-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "# Session autopsy") || !strings.Contains(notice, "spool") {
		t.Errorf("stdout %q\nstderr %q", out, notice)
	}
	out, _, err = autopsyRun(t, cfg, "--source", "claude-code", "--json", "session-fixture")
	if err != nil {
		t.Fatal(err)
	}
	var report capture.Autopsy
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(report)
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(out)); err != nil || compact.String() != string(again) {
		t.Errorf("--json does not round trip: %s", out)
	}
	for _, args := range [][]string{{}, {"session-fixture", "extra"}, {"no-such"}, {"--source", "codex", "session-fixture"}} {
		if _, _, err := autopsyRun(t, cfg, args...); err == nil {
			t.Errorf("%v: want error", args)
		}
	}
}

func TestAutopsyCommandFallsBackOnlyWhenRouteIsMissing(t *testing.T) {
	cfg := autopsyConfig(t, autopsyFixture(t, "user_prompt_submit"))
	remote := `{"session_id":"session-fixture","sources":["from-daemon"]}`
	cases := []struct {
		name         string
		status       int
		body         string
		want, errMsg string
	}{
		{"daemon answer", 200, remote, "from-daemon", ""},
		{"older daemon", 404, "404 page not found", `"claude-code"`, ""},
		{"server error", 500, "boom", `"claude-code"`, ""},
		{"unknown session", 404, `no events for session "session-fixture"`, "", "no events for session"},
		{"ambiguous", 400, "name one", "", "name one"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/sessions/session-fixture/autopsy" {
					t.Errorf("path %q", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			cfg := cfg
			cfg.DaemonAddr = strings.TrimPrefix(server.URL, "http://")
			out, _, err := autopsyRun(t, cfg, "--json", "session-fixture")
			if tc.errMsg != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errMsg) || out != "" {
					t.Errorf("err %v, out %q", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(out, tc.want) {
				t.Errorf("err %v, out %q", err, out)
			}
		})
	}
	// Nothing listening: the transport error falls back too.
	server := httptest.NewServer(http.NotFoundHandler())
	cfg.DaemonAddr = strings.TrimPrefix(server.URL, "http://")
	server.Close()
	if out, _, err := autopsyRun(t, cfg, "--json", "session-fixture"); err != nil || !strings.Contains(out, `"claude-code"`) {
		t.Errorf("no daemon: err %v, out %q", err, out)
	}
}

func TestAutopsyMarkdownLeadsWithUnknownsAndStripsControlCharacters(t *testing.T) {
	// JSON-escaped control characters in the real prompt and session_title fields.
	hostile := []string{
		"SECRET-PROMPT-MARKER", `do it\n## Forged \u001b[31mred\u001b[0m\u001b]0;title\u0007 \u202eend`,
		"Fixture session title", `Title\r\n# Also forged\u0000`,
	}
	cfg := autopsyConfig(t,
		autopsyFixture(t, "user_prompt_submit", hostile...),
		autopsyFixture(t, "pre_tool_use_bash"),
		autopsyFixture(t, "post_tool_use_bash"),
		autopsyFixture(t, "pre_tool_use_edit"),
		// The same failures under this session and prompt.
		autopsyFixture(t, "post_tool_use_failure", "claude-fixture-session", "session-fixture",
			"550e8400-e29b-41d4-a716-446655440000", "prompt-fixture"),
		autopsyFixture(t, "stop_failure", "claude-fixture-session", "session-fixture",
			"550e8400-e29b-41d4-a716-446655440000", "prompt-fixture"),
	)

	out, _, err := autopsyRun(t, cfg, "session-fixture")
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, heading := range []string{"## What could not be captured", "## Asked", "## Turns", "## Files", "## Errors", "## End"} {
		at := strings.Index(out, "\n"+heading+"\n")
		if at <= last {
			t.Fatalf("heading %q out of order in:\n%s", heading, out)
		}
		last = at
	}
	for _, r := range out {
		if r != '\n' && (r < 0x20 || r == 0x7f || r == 0x202e) {
			t.Fatalf("control character %U in:\n%q", r, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "#") && strings.Contains(line, "orged") {
			t.Errorf("forged heading: %q", line)
		}
	}
	for _, want := range []string{
		"- Title: Title # Also forged",
		"- Turn 1: do it ## Forged red end",
		" shell [ended]: ran shell tool",
		"- /tmp/agent-firehose-fixture/work/main.go: calls 1, failed 0, turns 1",
		"- 1x in turns 1: agent response failed",
		"not established as the same error",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if word := regexp.MustCompile(`(?i)\b(succeeded|abandoned|fixed|retried)\b`).FindString(out); word != "" {
		t.Errorf("report claims %q:\n%s", word, out)
	}
}

// A redirecting listener is not the daemon, and following it could leave
// loopback.
func TestAutopsyCommandDoesNotFollowRedirects(t *testing.T) {
	cfg := autopsyConfig(t, autopsyFixture(t, "user_prompt_submit"))
	followed := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed = true
		w.Write([]byte(`{"session_id":"session-fixture","sources":["from-redirect"]}`))
	}))
	defer target.Close()
	server := httptest.NewServer(http.RedirectHandler(target.URL+"/elsewhere", http.StatusFound))
	defer server.Close()
	cfg.DaemonAddr = strings.TrimPrefix(server.URL, "http://")
	out, _, err := autopsyRun(t, cfg, "--json", "session-fixture")
	if err != nil || followed || !strings.Contains(out, `"claude-code"`) {
		t.Errorf("followed %v, err %v, out %q", followed, err, out)
	}
}

// The daemon indexes a one-shot writer's events a moment after they are written.
func TestAutopsyCommandAsksAgainWhenSessionIsNotIndexedYet(t *testing.T) {
	for name, tc := range map[string]struct {
		misses, wantRequests int
		wantErr              string
	}{
		"indexed by the second request": {1, 2, ""},
		"never indexed":                 {99, 2, "try again in 10 seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if requests <= tc.misses {
					http.Error(w, "no events for session \"late\"", http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(`{"session_id":"late","sources":["codex"]}`))
			}))
			defer server.Close()
			cfg := autopsyConfig(t)
			cfg.DaemonAddr = strings.TrimPrefix(server.URL, "http://")
			out, stderr, err := autopsyRun(t, cfg, "late")
			if requests != tc.wantRequests || strings.Contains(stderr, "whole spool") {
				t.Fatalf("requests = %d, want %d; stderr %q", requests, tc.wantRequests, stderr)
			}
			if tc.wantErr == "" && (err != nil || !strings.Contains(out, "Session: late")) || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("out %q, err %v", out, err)
			}
		})
	}
}

// Source names are captured text and reach the terminal through this error.
func TestAutopsyCommandStripsControlCharactersFromErrors(t *testing.T) {
	const hostile = "evil\x1b]0;owned\x07\x1b[2J"
	events := []event.Event{
		{ID: "a", Time: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC), Source: "codex", Category: event.CategoryPrompt, SessionID: "shared"},
		{ID: "b", Time: time.Date(2026, 12, 22, 10, 0, 1, 0, time.UTC), Source: hostile, Category: event.CategoryPrompt, SessionID: "shared"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "several sources: codex, "+hostile, http.StatusBadRequest)
	}))
	defer server.Close()
	for name, addr := range map[string]string{"spool": "", "daemon": strings.TrimPrefix(server.URL, "http://")} {
		cfg := autopsyConfig(t, events...)
		if addr != "" {
			cfg.DaemonAddr = addr
		}
		_, _, err := autopsyRun(t, cfg, "shared")
		if err == nil || !strings.Contains(err.Error(), "evil") || strings.ContainsAny(err.Error(), "\x1b\x07") {
			t.Errorf("%s: err = %q", name, err)
		}
	}
}
