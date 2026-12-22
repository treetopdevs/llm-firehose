// Tests run the real daemon handler so the client is verified against the
// actual API, not a hand-rolled fake.
package client_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/daemon"
	"agentfirehose/internal/event"
	"agentfirehose/internal/livesubscription"
	"agentfirehose/internal/privacy"
	"agentfirehose/internal/testsupport/capturehistory"
	"agentfirehose/internal/transition"
)

// pastStatus drops connection status frames, which carry no captured evidence.
func pastStatus(feed <-chan event.Event) <-chan event.Event {
	out := make(chan event.Event, 16)
	go func() {
		defer close(out)
		for ev := range feed {
			if _, status := livesubscription.ConnectionFrom(ev); !status {
				out <- ev
			}
		}
	}()
	return out
}

func testDaemon(t *testing.T) (*httptest.Server, config.Config) {
	t.Helper()
	cfg := config.Config{
		SpoolDir:    filepath.Join(t.TempDir(), "spool"),
		PrivacyMode: "balanced",
	}
	engine, err := capture.New(capture.Options{SpoolDir: cfg.SpoolDir, Policy: privacy.ModeBalanced})
	if err != nil {
		t.Fatal(err)
	}
	s := daemon.New(engine, cfg, t.TempDir(), "test-version")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, cfg
}

func TestHealth(t *testing.T) {
	ts, _ := testDaemon(t)
	c := client.New(ts.URL)
	h, err := c.Health(t.Context())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if h.Status != "ok" || h.Version != "test-version" || h.SchemaVersion != event.CurrentSchemaVersion {
		t.Errorf("health = %+v", h)
	}
}

func TestHealthDaemonDown(t *testing.T) {
	c := client.New("http://127.0.0.1:1")
	if _, err := c.Health(t.Context()); err == nil {
		t.Fatal("Health must fail when no daemon is listening")
	}
}

func TestRecent(t *testing.T) {
	ts, cfg := testDaemon(t)
	w := capturehistory.NewAdmitter(cfg.SpoolDir)
	base := time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"e0", "e1", "e2"} {
		ev := event.Event{ID: id, Time: base.Add(time.Duration(i) * time.Second),
			Source: "generic", Category: event.CategoryMeta}
		if _, err := w.Append(ev); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	c := client.New(ts.URL)
	evs, err := c.Recent(t.Context(), 2)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(evs) != 2 || evs[0].ID != "e1" || evs[1].ID != "e2" {
		t.Fatalf("recent = %+v", evs)
	}
}

func TestSessionsReturnsProjectedAttention(t *testing.T) {
	ts, _ := testDaemon(t)
	c := client.New(ts.URL)
	payload := `{"id":"permission-1","time":"2026-08-17T12:00:00Z","source":"claude-code","category":"permission","session_id":"waiting","summary":"approve Bash"}`
	if err := c.Emit(t.Context(), "generic", strings.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	errPayload := `{"id":"error-1","time":"2026-08-17T12:00:05Z","source":"claude-code","category":"error","session_id":"waiting","summary":"boom"}`
	if err := c.Emit(t.Context(), "generic", strings.NewReader(errPayload)); err != nil {
		t.Fatal(err)
	}
	sessions, err := c.Sessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "waiting" || sessions[0].State != "needs_input" {
		t.Fatalf("sessions = %+v", sessions)
	}
	wantLast := time.Date(2026, 8, 17, 12, 0, 5, 0, time.UTC)
	if !sessions[0].LastTime.Equal(wantLast) {
		t.Fatalf("last_time = %v, want %v (was silently dropped)", sessions[0].LastTime, wantLast)
	}
	if !sessions[0].HasError {
		t.Fatalf("has_error = %v, want true (was silently dropped)", sessions[0].HasError)
	}
}

func TestEmitNormalizesThroughDaemon(t *testing.T) {
	ts, cfg := testDaemon(t)
	c := client.New(ts.URL)
	payload := `{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/repo","prompt":"hi"}`
	if err := c.Emit(t.Context(), "claude-code", strings.NewReader(payload)); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	evs, _ := capturehistory.Recent(cfg.SpoolDir, 10)
	if len(evs) != 1 || evs[0].Source != "claude-code" || evs[0].Category != event.CategoryPrompt {
		t.Fatalf("emitted event wrong: %+v", evs)
	}
}

func TestStreamDeliversLiveEvents(t *testing.T) {
	ts, _ := testDaemon(t)
	c := client.New(ts.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := c.Stream(ctx)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	// Stream returns only after the daemon has registered the subscription,
	// so an event emitted now must be delivered; no readiness probe needed.
	line := `{"time":"2026-07-02T10:00:00Z","source":"my-tool","category":"shell","summary":"via client"}`
	if err := c.Emit(t.Context(), "generic", strings.NewReader(line)); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("stream closed before delivering event")
			}
			if ev.Summary == "via client" {
				if ev.Source != "my-tool" {
					t.Errorf("event mangled: %+v", ev)
				}
				return
			}
		case <-deadline:
			t.Fatal("no event delivered through client stream")
		}
	}
}

func TestStreamClosesOnCancel(t *testing.T) {
	ts, _ := testDaemon(t)
	c := client.New(ts.URL)
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := c.Stream(ctx)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	cancel()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("stream channel not closed after cancel")
		}
	}
}

// A hung daemon keeps the socket open; without a header deadline the viewer
// would wait on it forever and never count the attempt as failed.
func TestStreamFailsWhenTheDaemonNeverAnswers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.New(server.URL).Stream(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("stream err = %v, context err = %v", err, ctx.Err())
	}
}

func TestFeedReconcilesHistoryBeforeReplacingClosedStream(t *testing.T) {
	var histories, streams atomic.Int32
	e1 := event.Event{ID: "history-1", Time: time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC), Source: "generic", Category: event.CategoryMeta}
	e2 := event.Event{ID: "gap-2", Time: e1.Time.Add(time.Second), Source: "generic", Category: event.CategoryMeta}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			call := histories.Add(1)
			if call <= 2 {
				_ = json.NewEncoder(w).Encode([]event.Event{e1})
				return
			}
			_ = json.NewEncoder(w).Encode([]event.Event{e1, e2})
		case "/sessions":
			_ = json.NewEncoder(w).Encode([]client.Session{})
		case "/events/stream":
			call := streams.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			if call == 1 {
				data, _ := json.Marshal(e2)
				fmt.Fprintf(w, "data: %s\n\n", data)
				return
			}
			<-r.Context().Done()
		}
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	feed, history, _, err := client.New(server.URL).Feed(ctx, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != e1.ID {
		t.Fatalf("initial history = %+v", history)
	}
	select {
	case got := <-feed:
		if got.ID != e2.ID {
			t.Fatalf("live event = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first stream event missing")
	}
	deadline := time.Now().Add(3 * time.Second)
	for histories.Load() < 4 || streams.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("feed did not reconcile and resubscribe: histories=%d streams=%d", histories.Load(), streams.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case duplicate := <-pastStatus(feed):
		t.Fatalf("reconciliation duplicated a buffered id: %+v", duplicate)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestFeedRefreshesSessionAttentionAfterStreamInterruption(t *testing.T) {
	var streams atomic.Int32
	stateSince := time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			_ = json.NewEncoder(w).Encode([]event.Event{})
		case "/sessions":
			_ = json.NewEncoder(w).Encode([]client.Session{{
				ID: "attention", State: "working", StateSince: stateSince,
				Source: "claude-code", Agent: "claude", Repo: "org/repo", CWD: "/home/me/dev/repo",
			}})
		case "/events/stream":
			call := streams.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			if call > 1 {
				<-r.Context().Done()
			}
		}
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	feed, _, _, err := client.New(server.URL).Feed(ctx, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-pastStatus(feed):
		if frames, ok := transition.Batch(ev); ok && len(frames) == 1 {
			ev = frames[0]
		}
		if ev.Source != "firehose" || ev.Name != "state.transition" ||
			ev.SessionID != "attention" || ev.Payload["state"] != "working" {
			t.Fatalf("attention reconciliation = %+v", ev)
		}
		// Codex review finding F3: a reconciliation snapshot must carry the
		// session's real identity, not leave the TUI to fall back to an
		// empty one when no prior attention entry exists to carry it
		// forward from.
		if ev.Agent != "claude" || ev.Repo != "org/repo" || ev.CWD != "/home/me/dev/repo" {
			t.Fatalf("reconciled transition dropped identity: %+v", ev)
		}
		if ev.Payload["source"] != "claude-code" {
			t.Fatalf("reconciled transition dropped source: %+v", ev.Payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session attention was not refreshed")
	}
}

func TestFeedPostSubscriptionSnapshotClosesHistoryLiveRace(t *testing.T) {
	var histories atomic.Int32
	gap := event.Event{
		ID: "between-history-and-stream", Time: time.Date(2026, 8, 17, 11, 30, 0, 0, time.UTC),
		Source: "generic", Category: event.CategoryMeta,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			if histories.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode([]event.Event{})
			} else {
				_ = json.NewEncoder(w).Encode([]event.Event{gap})
			}
		case "/sessions":
			_ = json.NewEncoder(w).Encode([]client.Session{})
		case "/events/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, history, _, err := client.New(server.URL).Feed(ctx, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != gap.ID {
		t.Fatalf("initial catchup = %+v", history)
	}
}
