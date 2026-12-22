package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/cli"
	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/daemon"
	"agentfirehose/internal/event"
)

// startLateDaemon serves a running daemon that stores every /emit and then
// drops the connection, which is what a hook sees when its client times out
// before the daemon answers: both sides write the payload.
func startLateDaemon(t *testing.T) (config.Config, *capture.Engine) {
	t.Helper()
	cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: "full"}
	engine := testCaptureEngine(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()
	handler := daemon.New(engine, cfg, t.TempDir(), "test").Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emit" {
			handler.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("engine run: %v", err)
		}
		ts.Close()
	})
	cfg.DaemonAddr = strings.TrimPrefix(ts.URL, "http://")
	return cfg, engine
}

// spoolLines decodes every physical record; history queries would hide
// duplicate ids.
func spoolLines(t *testing.T, spoolDir string) []event.Event {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(spoolDir, "*.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Event
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			var ev event.Event
			if err := json.Unmarshal(line, &ev); err != nil {
				t.Fatal(err)
			}
			out = append(out, ev)
		}
	}
	return out
}

func adapterFixture(t *testing.T, adapter, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "adapters", adapter, "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestEmitTimeoutFallbackSharesOneID(t *testing.T) {
	for _, tc := range []struct {
		source, eventName string
		raw               []byte
	}{
		{"claude-code", "", adapterFixture(t, "claudecode", "user_prompt_submit.json")},
		{"codex-hook", "", adapterFixture(t, "codexhook", "user_prompt_submit.json")},
		{"opencode", "", adapterFixture(t, "opencode", "message_updated_user.json")},
		{"antigravity", "PreInvocation", adapterFixture(t, "antigravity", "pre_invocation.json")},
		{"generic", "", []byte(`{"note":"placeholder"}`)},
		{"generic", "", []byte(`{"time":"2026-07-02T10:00:00Z","source":"my-tool","category":"shell","summary":"no id"}`)},
	} {
		t.Run(tc.source, func(t *testing.T) {
			cfg, _ := startLateDaemon(t)
			if err := cli.EmitNamed(cfg, tc.source, tc.eventName, bytes.NewReader(tc.raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			lines := spoolLines(t, cfg.SpoolDir)
			if len(lines) != 2 {
				t.Fatalf("spool holds %d records, want the daemon's and the fallback's", len(lines))
			}
			if lines[0].ID != lines[1].ID || !event.ValidID(lines[0].ID) {
				t.Fatalf("ids = %q and %q, want one shared generated id", lines[0].ID, lines[1].ID)
			}
		})
	}
}

// Every derived reader must show the two physical records as one event.
func TestEmitDoubleWriteIsOneEventToReaders(t *testing.T) {
	cfg, engine := startLateDaemon(t)
	c := client.New("http://" + cfg.DaemonAddr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := c.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw := adapterFixture(t, "claudecode", "user_prompt_submit.json")
	if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(raw)); err != nil {
		t.Fatalf("EmitNamed: %v", err)
	}
	// A record appended after both copies, to the same day file, shows the
	// tailer has passed them. It carries no time, so it is stamped now.
	marker := []byte(`{"id":"marker","source":"my-tool","category":"meta","summary":"marker"}`)
	if err := cli.EmitLocalNamed(cfg, "generic", "", marker); err != nil {
		t.Fatal(err)
	}
	streamed := 0
	for ev := range stream {
		if ev.ID == "marker" {
			break
		}
		if ev.Name == "UserPromptSubmit" {
			streamed++
		}
	}
	if streamed != 1 {
		t.Errorf("live stream delivered the prompt %d times", streamed)
	}

	recent, err := c.Recent(ctx, 100)
	if err != nil || len(recent) != 2 {
		t.Errorf("/events = %d events, %v; want prompt and marker", len(recent), err)
	}
	sessions, err := c.Sessions(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("/sessions = %+v, %v", sessions, err)
	}
	if projected := engine.Sessions(); projected[0].Events != 1 {
		t.Errorf("session event count = %d", projected[0].Events)
	}
	if history, err := engine.Session("session-fixture"); err != nil || len(history) != 1 {
		t.Errorf("session history = %d events, %v", len(history), err)
	}
	page, err := engine.Timeline(ctx, capture.TimelineQuery{Source: "claude-code", SessionID: "session-fixture"})
	if err != nil || len(page.Events) != 1 {
		t.Errorf("timeline = %d events, %v", len(page.Events), err)
	}
	report, err := engine.Autopsy(ctx, "session-fixture", "")
	if err != nil || report.Events != 1 {
		t.Errorf("autopsy events = %d, %v", report.Events, err)
	}
	// Export keeps observations as written (docs/contracts.md, Spool format).
	var exported bytes.Buffer
	if n, err := engine.Export(&exported); err != nil || n != 3 {
		t.Errorf("export = %d records, %v; want both copies and the marker", n, err)
	}
}

// A daemon that is merely slow: it holds /emit until the hook client has timed
// out and written the payload itself, then handles the request. The fallback is
// therefore first on disk, the opposite order to startLateDaemon.
func TestEmitAnsweredAfterTimeoutIsOneEvent(t *testing.T) {
	// A file error, so file, worktree, trace and error readers all count it.
	raw := []byte(`{"source":"my-tool","session_id":"slow-session","trace_id":"slow-trace","repo_id":"repo-placeholder","worktree_id":"worktree-placeholder","category":"file","name":"edit","severity":"error","summary":"edit failed","payload":{"file_path":"placeholder.txt"}}`)
	for name, waitForFallback := range map[string]bool{
		"after_the_fallback_was_read": true,
		"straight_after_the_fallback": false,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: "full"}
			engine := testCaptureEngine(t, cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			done := make(chan error, 1)
			go func() { done <- engine.Run(ctx) }()
			handler := daemon.New(engine, cfg, t.TempDir(), "test").Handler()
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			answered := make(chan int, 1)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/emit" {
					handler.ServeHTTP(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				<-release
				late := r.Clone(r.Context()) // cancelled by now, as in production
				late.Body = io.NopCloser(bytes.NewReader(body))
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, late)
				answered <- rec.Code
			}))
			t.Cleanup(func() {
				releaseOnce()
				cancel()
				if err := <-done; err != nil {
					t.Errorf("engine run: %v", err)
				}
				ts.Close()
			})
			cfg.DaemonAddr = strings.TrimPrefix(ts.URL, "http://")
			c := client.New(ts.URL)
			stream, err := c.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if err := cli.EmitNamed(cfg, "generic", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			if n := len(spoolLines(t, cfg.SpoolDir)); n != 1 {
				t.Fatalf("spool holds %d records after the timeout, want the fallback alone", n)
			}
			streamed := 0
			// until counts the deliveries of the call up to the named record.
			until := func(stop string) {
				t.Helper()
				for ev := range stream {
					if ev.Name == "edit" {
						streamed++
					}
					if ev.Name == stop {
						return
					}
				}
				t.Fatalf("stream closed before %q", stop)
			}
			if waitForFallback {
				until("edit")
			}
			releaseOnce()
			if code := <-answered; code != http.StatusNoContent {
				t.Fatalf("late /emit status = %d", code)
			}
			if err := cli.EmitLocalNamed(cfg, "generic", "", []byte(`{"source":"my-tool","category":"meta","name":"marker","summary":"marker"}`)); err != nil {
				t.Fatal(err)
			}
			until("marker")
			if streamed != 1 {
				t.Errorf("live stream delivered the call %d times", streamed)
			}
			if n := len(spoolLines(t, cfg.SpoolDir)); n != 3 {
				t.Errorf("spool holds %d records, want both copies and the marker", n)
			}
			assertOneCall(t, engine)

			// A restart rebuilds the projection from both physical records.
			restarted := testCaptureEngine(t, config.Config{SpoolDir: cfg.SpoolDir, PrivacyMode: "full"})
			assertOneCall(t, restarted)
		})
	}
}

// assertOneCall checks every derived reader over the slow-daemon spool: the
// call, stored twice, and one marker.
func assertOneCall(t *testing.T, engine *capture.Engine) {
	t.Helper()
	ctx := context.Background()
	counts := map[string]int{}
	if recent, err := engine.Recent(100); err == nil {
		counts["recent, less the marker"] = len(recent) - 1
	}
	for _, s := range engine.Sessions() {
		counts["session"] += s.Events
	}
	history, err := engine.Session("slow-session")
	if err != nil {
		t.Fatal(err)
	}
	counts["session history"] = len(history)
	trace, err := engine.Trace("slow-trace")
	if err != nil {
		t.Fatal(err)
	}
	counts["trace history"] = len(trace)
	for _, f := range engine.Files() {
		counts["file"] += f.Events
	}
	for _, f := range engine.FileSessions() {
		counts["file session"] += f.Events
	}
	for _, w := range engine.Worktrees() {
		counts["worktree signal"] += w.SignalEvents
	}
	for _, s := range engine.ErrorSignatures("") {
		counts["error signature"] += s.Count
	}
	page, err := engine.Timeline(ctx, capture.TimelineQuery{Source: "my-tool", SessionID: "slow-session"})
	if err != nil {
		t.Fatal(err)
	}
	counts["timeline"] = len(page.Events)
	report, err := engine.Autopsy(ctx, "slow-session", "")
	if err != nil {
		t.Fatal(err)
	}
	counts["autopsy"] = report.Events
	activity, err := engine.Activity(ctx, capture.ActivityQuery{RepoID: "repo-placeholder", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	counts["activity"] = activity.FileEvents
	for _, reader := range []string{"recent, less the marker", "session", "session history", "trace history", "file", "file session", "worktree signal", "error signature", "timeline", "autopsy", "activity"} {
		if counts[reader] != 1 {
			t.Errorf("%s counts the call %d times", reader, counts[reader])
		}
	}
}

func TestEmitEndpointSharedIDParameter(t *testing.T) {
	prompt := adapterFixture(t, "claudecode", "user_prompt_submit.json")
	const id = "0123456789abcdef0123456789abcdef"
	post := func(t *testing.T, query string, body []byte) []event.Event {
		t.Helper()
		addr, spoolDir := startDaemon(t)
		resp, err := http.Post("http://"+addr+"/emit?"+query, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		msg, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("status = %d: %s", resp.StatusCode, msg)
		}
		return spoolLines(t, spoolDir)
	}
	only := func(t *testing.T, query string, body []byte) event.Event {
		t.Helper()
		lines := post(t, query, body)
		if len(lines) != 1 {
			t.Fatalf("spool holds %d records, want 1", len(lines))
		}
		return lines[0]
	}

	t.Run("valid", func(t *testing.T) {
		if got := only(t, "source=claude-code&id="+id, prompt).ID; got != id {
			t.Fatalf("id = %q", got)
		}
	})
	// A bad id is dropped rather than refused: the client treats a 4xx as
	// final, so refusing it would lose the capture.
	for name, bad := range map[string]string{
		"empty":     "",
		"short":     id[1:],
		"long":      id + "0",
		"uppercase": strings.ToUpper(id),
		"non_hex":   "g" + id[1:],
		"reserved":  "unknown-" + id,
	} {
		t.Run(name, func(t *testing.T) {
			if got := only(t, "source=claude-code&id="+bad, prompt).ID; got == bad || !event.ValidID(got) {
				t.Fatalf("id = %q, want a generated one", got)
			}
		})
	}
	// The captured prompt hook under another event name.
	renamed := func(hook string) []byte {
		return bytes.Replace(prompt, []byte(`"UserPromptSubmit"`), []byte(`"`+hook+`"`), 1)
	}
	t.Run("skipped_payload", func(t *testing.T) {
		if lines := post(t, "source=claude-code&id="+id, renamed("FileChanged")); len(lines) != 0 {
			t.Fatalf("spool = %+v", lines)
		}
	})
	t.Run("envelope_id_wins", func(t *testing.T) {
		envelope := []byte(`{"id":"my-own-id","time":"2026-07-02T10:00:00Z","source":"my-tool","category":"shell","summary":"own id"}`)
		if got := only(t, "source=generic&id="+id, envelope).ID; got != "my-own-id" {
			t.Fatalf("id = %q", got)
		}
	})
	// The daily unknown-event warning is deduplicated by its own id.
	t.Run("unknown_event_id_wins", func(t *testing.T) {
		got := only(t, "source=claude-code&id="+id, renamed("PlaceholderHook")).ID
		if !strings.HasPrefix(got, "unknown-") {
			t.Fatalf("id = %q", got)
		}
	})
}
