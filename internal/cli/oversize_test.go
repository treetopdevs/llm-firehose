package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
// TestEmitLimitMatchesDaemon holds the CLI\x27s mirror to the real handler.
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
	cfg := config.Config{SpoolDir: filepath.Join(t.TempDir(), "spool"), PrivacyMode: mode}
	engine := testCaptureEngine(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()
	ts := httptest.NewServer(daemon.New(engine, cfg, t.TempDir(), "test").Handler())
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("engine run: %v", err)
		}
		ts.Close()
	})
	return strings.TrimPrefix(ts.URL, "http://"), cfg.SpoolDir
}

// streamCalls subscribes to the daemon\x27s live feed and returns a func that
// waits for callID, then reports how many events carried it.
func streamCalls(t *testing.T, addr string) func(callID string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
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
	if len(found) != 1 {
		t.Fatalf("spool holds %d records for %s, want 1", len(found), callID)
	}
	return found[0]
}

func TestEmitCapturesPayloadsAroundTheDaemonLimit(t *testing.T) {
	sizes := map[string]int{
		"below": daemonEmitLimit - 1,
		"at":    daemonEmitLimit,
		"above": daemonEmitLimit + 1,
	}
	for name, size := range sizes {
		t.Run(name, func(t *testing.T) {
			addr, spoolDir := startRunningDaemon(t, "full")
			wait := streamCalls(t, addr)
			// Daemon and CLI share one spool, as they do on a real machine.
			cfg := config.Config{SpoolDir: spoolDir, PrivacyMode: "full", DaemonAddr: addr}
			raw := bashHook(t, "call-"+name, size)
			if err := cli.EmitNamed(cfg, "claude-code", "", bytes.NewReader(raw)); err != nil {
				t.Fatalf("EmitNamed: %v", err)
			}
			if got := spooled(t, spoolDir, "call-"+name); got.Raw != string(raw) {
				t.Fatalf("stored raw is %d bytes, want %d", len(got.Raw), len(raw))
			}
			if n := wait("call-" + name); n != 1 {
				t.Fatalf("daemon published %d events, want 1", n)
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

// The daemon\x27s runtime mode can differ from config.json (hand edit, or a
// config write the daemon never saw). An oversize payload must be redacted the
// way the daemon redacts a small one.
func TestEmitOversizePayloadUsesDaemonPrivacyMode(t *testing.T) {
	for _, tc := range []struct{ daemon, file string }{
		{"minimal", "full"},
		{"balanced", "full"},
		{"full", "minimal"},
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
			if big.CWD != small.CWD {
				t.Errorf("cwd = %q for oversize, %q for small", big.CWD, small.CWD)
			}
			if !reflect.DeepEqual(big.Payload, small.Payload) {
				t.Errorf("payload = %v for oversize, %v for small", big.Payload, small.Payload)
			}
		})
	}
}

// Fails if the daemon\x27s /emit cap and the CLI\x27s mirror of it drift apart in
// either direction.
func TestEmitLimitMatchesDaemon(t *testing.T) {
	addr, _ := startDaemon(t)
	for size, want := range map[int]int{
		cli.MaxDaemonEmitBytes:     http.StatusNoContent,
		cli.MaxDaemonEmitBytes + 1: http.StatusBadRequest,
	} {
		resp, err := http.Post("http://"+addr+"/emit?source=claude-code", "application/json",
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
