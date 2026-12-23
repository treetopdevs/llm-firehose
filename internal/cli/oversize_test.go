package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfirehose/internal/cli"
	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/daemon"
	"agentfirehose/internal/event"
	"agentfirehose/internal/testsupport/capturehistory"
)

// daemonEmitLimit is what POST /emit accepts today. It is spelled out here, and
// TestEmitLimitMatchesDaemon holds the CLI's mirror to the real handler.
const daemonEmitLimit = 1 << 20

// bashHook returns the captured Claude Code Bash PostToolUse payload with the
// given call id and its tool output padded so the payload is exactly size bytes.
// size 0 keeps a short output.
func bashHook(t *testing.T, callID string, size int) []byte {
	t.Helper()
	data, err := os.ReadFile("../adapters/claudecode/testdata/post_tool_use_bash.json")
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	payload["tool_use_id"] = callID
	response := payload["tool_response"].(map[string]any)
	encode := func(stdout string) []byte {
		response["stdout"] = stdout
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if size == 0 {
		return encode("short")
	}
	raw := encode(strings.Repeat("x", size-len(encode(""))))
	if len(raw) != size {
		t.Fatalf("payload is %d bytes, want %d", len(raw), size)
	}
	return raw
}

// startRunningDaemon serves a daemon whose engine is running, so it reconciles
// records that other processes append to its spool. No Sources are configured.
func startRunningDaemon(t *testing.T, mode string) (addr, spoolDir string) {
	t.Helper()
	addr, spoolDir, _ = startCountingDaemon(t, mode)
	return addr, spoolDir
}

// startCountingDaemon is startRunningDaemon that also counts the POST /emit
// requests reaching the daemon.
func startCountingDaemon(t *testing.T, mode string) (addr, spoolDir string, posts *atomic.Int32) {
	t.Helper()
	cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: mode}
	engine := testCaptureEngine(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()
	posts = new(atomic.Int32)
	handler := daemon.New(engine, cfg, t.TempDir(), "test").Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emit" {
			posts.Add(1)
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
	return strings.TrimPrefix(ts.URL, "http://"), cfg.SpoolDir, posts
}

// streamCalls subscribes to the daemon's live feed and returns a func that
// waits for callID, then reports how many events carried it.
func streamCalls(t *testing.T, addr string) func(callID string) int {
	t.Helper()
	// Covers subscribing as well as the wait below.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	events, err := client.New("http://" + addr).Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return func(callID string) int {
		count := 0
		deadline := time.After(20 * time.Second)
		var settled <-chan time.Time
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					t.Fatal("live stream closed")
				}
				if ev.CallID == callID {
					count++
					settled = time.After(time.Second)
				}
			case <-settled:
				return count
			case <-deadline:
				return count
			}
		}
	}
}

// spooled returns the single stored record for callID and fails on any capture
// error warning.
func spooled(t *testing.T, spoolDir, callID string) event.Event {
	t.Helper()
	events, err := capturehistory.Recent(spoolDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	var found []event.Event
	for _, ev := range events {
		if ev.Name == "hook_capture_error" {
			t.Fatalf("capture error recorded: %s", ev.Summary)
		}
		if ev.CallID == callID {
			found = append(found, ev)
		}
	}
	// History hides duplicate IDs, so count the physical records too.
	files, err := filepath.Glob(filepath.Join(spoolDir, "*.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines += strings.Count(string(data), `"call_id":"`+callID+`"`)
	}
	if len(found) != 1 || lines != 1 {
		t.Fatalf("spool holds %d records (%d lines) for %s, want 1", len(found), lines, callID)
	}
	return found[0]
}

func TestEmitCapturesPayloadsAroundTheDaemonLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		size  int
		posts int32
	}{
		"below": {daemonEmitLimit - 1, 1},
		"at":    {daemonEmitLimit, 1},
		"above": {daemonEmitLimit + 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			addr, spoolDir, posts := startCountingDaemon(t, "full")
			wait := streamCalls(t, addr)
			// Daemon and CLI share one spool, as they do on a real machine.
			cfg := config.Config{SpoolDir: spoolDir, PrivacyMode: "full", DaemonAddr: addr}
			raw := bashHook(t, "call-"+name, tc.size)
			if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			if got := spooled(t, spoolDir, "call-"+name); got.Raw != string(raw) {
				t.Fatalf("stored raw is %d bytes, want %d", len(got.Raw), len(raw))
			}
			if n := wait("call-" + name); n != 1 {
				t.Fatalf("daemon published %d events, want 1", n)
			}
			if got := posts.Load(); got != tc.posts {
				t.Fatalf("POST /emit requests = %d, want %d", got, tc.posts)
			}
		})
	}
}

func TestHookForwardCapturesOversizePayloadWithDaemonRunning(t *testing.T) {
	addr, spoolDir := startRunningDaemon(t, "balanced")
	wait := streamCalls(t, addr)
	cfg := config.Config{SpoolDir: spoolDir, PrivacyMode: "balanced", DaemonAddr: addr}
	var out bytes.Buffer
	raw := bashHook(t, "call-hook", 2*daemonEmitLimit)
	if err := cli.HookForward(cfg, "claude-code", "", bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{}\n" {
		t.Fatalf("hook stdout = %q", out.String())
	}
	spooled(t, spoolDir, "call-hook")
	if n := wait("call-hook"); n != 1 {
		t.Fatalf("daemon published %d events, want 1", n)
	}
}

// The daemon's runtime mode can differ from config.json (hand edit, or a
// config write the daemon never saw). An oversize payload must be redacted the
// way the daemon redacts a small one.
func TestEmitOversizePayloadUsesDaemonPrivacyMode(t *testing.T) {
	for _, tc := range []struct{ daemon, file string }{
		{"minimal", "full"},
		{"balanced", "full"},
		{"minimal", "balanced"},
	} {
		t.Run("daemon_"+tc.daemon+"_config_"+tc.file, func(t *testing.T) {
			addr, spoolDir := startRunningDaemon(t, tc.daemon)
			cfg := config.Config{SpoolDir: spoolDir, PrivacyMode: tc.file, DaemonAddr: addr}
			for id, size := range map[string]int{"call-small": 0, "call-big": daemonEmitLimit + 1} {
				if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(bashHook(t, id, size))); err != nil {
					t.Fatalf("EmitNamed %s: %v", id, err)
				}
			}
			small, big := spooled(t, spoolDir, "call-small"), spooled(t, spoolDir, "call-big")
			if (big.Raw != "") != (small.Raw != "") {
				t.Errorf("raw kept = %t for oversize, %t for small", big.Raw != "", small.Raw != "")
			}
			// Everything but identity and content must be stored alike.
			for _, ev := range []*event.Event{&small, &big} {
				ev.ID, ev.CallID, ev.Raw = "", "", ""
				ev.Time, ev.CaptureTime = time.Time{}, nil
			}
			if !reflect.DeepEqual(big, small) {
				t.Errorf("oversize record = %+v\nsmall record = %+v", big, small)
			}
		})
	}
}

// Whatever holds the port answers GET /config, so the answer may only make
// privacy stricter than config.json and never chooses where to write.
func TestEmitOversizePayloadDoesNotTrustDaemonForPathOrLooserPrivacy(t *testing.T) {
	for _, tc := range []struct{ reported, file string }{
		{"full", "minimal"}, {"full", "balanced"}, {"balanced", "minimal"},
	} {
		t.Run("reported_"+tc.reported+"_config_"+tc.file, func(t *testing.T) {
			elsewhere := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(config.Config{PrivacyMode: tc.reported, SpoolDir: elsewhere})
			}))
			t.Cleanup(server.Close)
			cfg := config.Config{
				SpoolDir:    filepath.Join(t.TempDir(), "spool"),
				PrivacyMode: tc.file,
				DaemonAddr:  strings.TrimPrefix(server.URL, "http://"),
			}
			raw := bashHook(t, "call-big", daemonEmitLimit+1)
			if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			if files, err := os.ReadDir(elsewhere); err != nil || len(files) != 0 {
				t.Errorf("wrote %v where the daemon said (err %v)", files, err)
			}
			got := spooled(t, cfg.SpoolDir, "call-big")
			want := t.TempDir()
			local := cfg
			local.SpoolDir, local.DaemonAddr = want, ""
			if err := cli.EmitNamed(local, "claude-code", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed without a daemon: %v", err)
			}
			plain := spooled(t, want, "call-big")
			if got.Raw != plain.Raw || !reflect.DeepEqual(got.Payload, plain.Payload) {
				t.Error("stored under a looser mode than config.json")
			}
		})
	}
}

// Without a usable answer from GET /config the local write follows config.json.
func TestEmitOversizePayloadFallsBackToConfigFile(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"error": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "broken", http.StatusInternalServerError)
		},
		"empty": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) },
		"unknown_mode": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"privacy_mode":"not-a-mode"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(answer)
			t.Cleanup(server.Close)
			cfg := config.Config{
				SpoolDir:    filepath.Join(t.TempDir(), "spool"),
				PrivacyMode: "full",
				DaemonAddr:  strings.TrimPrefix(server.URL, "http://"),
			}
			raw := bashHook(t, "call-"+name, daemonEmitLimit+1)
			if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			if got := spooled(t, cfg.SpoolDir, "call-"+name); got.Raw != string(raw) {
				t.Fatalf("stored raw is %d bytes, want %d", len(got.Raw), len(raw))
			}
		})
	}
}

func TestEmitReportsSpoolSubstitutionWithoutRetryingOrInterruptingHooks(t *testing.T) {
	// The generic wrapper serializes both the parsed payload and the raw
	// input. JSON escaping takes the record over 8 MiB after normalization.
	raw := `{"body":"` + strings.Repeat("<", 750000) + `"}`
	for _, route := range []string{"daemon", "local"} {
		t.Run(route, func(t *testing.T) {
			cfg := config.Config{SpoolDir: t.TempDir(), PrivacyMode: "full"}
			if route == "daemon" {
				cfg.DaemonAddr, cfg.SpoolDir = startRunningDaemon(t, "full")
			}
			err := cli.Emit(cfg, "generic", strings.NewReader(raw))
			if err == nil || !strings.Contains(err.Error(), "8 MiB") {
				t.Fatalf("manual emit should report the oversized record, got %v", err)
			}
			if route == "daemon" {
				var response *client.HTTPError
				if !errors.As(err, &response) || response.StatusCode != http.StatusRequestEntityTooLarge {
					t.Fatalf("want HTTP 413, got %v", err)
				}
			}
			var out bytes.Buffer
			if err := cli.HookForward(cfg, "generic", "", strings.NewReader(raw), &out); err != nil || out.String() != "{}\n" {
				t.Fatalf("hook must stay neutral, got %q, %v", out.String(), err)
			}
			events, err := capturehistory.Recent(cfg.SpoolDir, 10)
			if err != nil || len(events) != 2 || events[0].Name != "capture.oversized_record" || events[1].Name != "capture.oversized_record" {
				t.Fatalf("want exactly one warning per call, got %d, %v", len(events), err)
			}
		})
	}
}

func TestHookForwardWarnsWhenServerRejectsWithoutStoring(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
	}))
	defer server.Close()
	cfg := config.Config{SpoolDir: t.TempDir(), PrivacyMode: "balanced", DaemonAddr: strings.TrimPrefix(server.URL, "http://")}
	var out bytes.Buffer
	if err := cli.HookForward(cfg, "generic", "", strings.NewReader("{}"), &out); err != nil || out.String() != "{}\n" {
		t.Fatalf("hook must stay neutral, got %q, %v", out.String(), err)
	}
	events, err := capturehistory.Recent(cfg.SpoolDir, 10)
	if err != nil || len(events) != 1 || events[0].Name != "hook_capture_error" {
		t.Fatalf("want hook warning for plain HTTP 413, got %d events, %v", len(events), err)
	}
}

// Fails if the daemon's /emit cap and the CLI's mirror of it drift apart in
// either direction.
func TestEmitLimitMatchesDaemon(t *testing.T) {
	addr, _ := startDaemon(t)
	for size, want := range map[int]int{
		cli.MaxDaemonEmitBytes:     http.StatusNoContent,
		cli.MaxDaemonEmitBytes + 1: http.StatusBadRequest,
	} {
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Post("http://"+addr+"/emit?source=claude-code", "application/json",
			bytes.NewReader(bashHook(t, "call-limit", size)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("POST /emit with %d bytes = %d, want %d", size, resp.StatusCode, want)
		}
	}
}
