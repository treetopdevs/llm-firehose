package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/cli"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

func autopsyConfig(t *testing.T, events ...event.Event) config.Config {
	t.Helper()
	cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: "full"}
	for i, ev := range events {
		ev.Time = time.Date(2026, 12, 22, 10, 0, i, 0, time.UTC)
		if _, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{SpoolDir: cfg.SpoolDir, Policy: privacy.ModeFull}, ev); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func autopsyEvent(category event.Category, name, summary string) event.Event {
	return event.Event{Source: "generic", SessionID: "s-1", TurnID: "t-1", Category: category, Name: name, Summary: summary}
}

func autopsyRun(t *testing.T, cfg config.Config, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := cli.Autopsy(cfg, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func TestAutopsyCommandWorksWithoutDaemon(t *testing.T) {
	cfg := autopsyConfig(t, autopsyEvent(event.CategoryPrompt, "ask", "asked"))
	out, notice, err := autopsyRun(t, cfg, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "# Session autopsy") || !strings.Contains(notice, "spool") {
		t.Errorf("stdout %q\nstderr %q", out, notice)
	}
	out, _, err = autopsyRun(t, cfg, "--source", "generic", "--json", "s-1")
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
	for _, args := range [][]string{{}, {"s-1", "extra"}, {"no-such"}, {"--source", "codex", "s-1"}} {
		if _, _, err := autopsyRun(t, cfg, args...); err == nil {
			t.Errorf("%v: want error", args)
		}
	}
}

func TestAutopsyCommandFallsBackOnlyWhenRouteIsMissing(t *testing.T) {
	cfg := autopsyConfig(t, autopsyEvent(event.CategoryPrompt, "ask", "asked"))
	remote := `{"session_id":"s-1","sources":["from-daemon"]}`
	cases := []struct {
		name         string
		status       int
		body         string
		want, errMsg string
	}{
		{"daemon answer", 200, remote, "from-daemon", ""},
		{"older daemon", 404, "404 page not found", `"generic"`, ""},
		{"server error", 500, "boom", `"generic"`, ""},
		{"unknown session", 404, `no events for session "s-1"`, "", "no events for session"},
		{"ambiguous", 400, "name one", "", "name one"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/sessions/s-1/autopsy" {
					t.Errorf("path %q", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			cfg := cfg
			cfg.DaemonAddr = strings.TrimPrefix(server.URL, "http://")
			out, _, err := autopsyRun(t, cfg, "--json", "s-1")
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
	if out, _, err := autopsyRun(t, cfg, "--json", "s-1"); err != nil || !strings.Contains(out, `"generic"`) {
		t.Errorf("no daemon: err %v, out %q", err, out)
	}
}

func TestAutopsyMarkdownLeadsWithUnknownsAndStripsControlCharacters(t *testing.T) {
	prompt := autopsyEvent(event.CategoryPrompt, "ask", "asked")
	prompt.Payload = map[string]any{"message": "do it\n## Forged \x1b[31mred\x1b[0m\x1b]0;title\x07 \u202eend"}
	call := autopsyEvent(event.CategoryShell, "PostToolUse:Bash", "ran\r\n# Also forged\x00")
	call.CallID, call.Severity = "c-1", event.SeverityWarn
	file := autopsyEvent(event.CategoryFile, "PostToolUse:Edit", "edit")
	file.CallID, file.Payload = "c-2", map[string]any{"file_path": "/work/proj/main.go"}
	failure := autopsyEvent(event.CategoryError, "boom", "it broke")
	cfg := autopsyConfig(t, prompt, call, file, failure)

	out, _, err := autopsyRun(t, cfg, "s-1")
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
	for _, want := range []string{"do it ## Forged red end", "/work/proj/main.go", "not established as the same error", "it broke"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if word := regexp.MustCompile(`(?i)\b(succeeded|abandoned|fixed|retried)\b`).FindString(out); word != "" {
		t.Errorf("report claims %q:\n%s", word, out)
	}
}
