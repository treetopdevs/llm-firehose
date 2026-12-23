package capture_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/capturemeta"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

func observation() event.Event {
	return event.Event{
		Time:     time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC),
		Source:   "generic",
		Category: event.CategoryPrompt,
		Summary:  "capture me",
		Payload:  map[string]any{"prompt": "private value"},
	}
}

func TestOversizedOneShotEventStoresWarning(t *testing.T) {
	opts := capture.OneShotOptions{SpoolDir: t.TempDir(), Policy: privacy.ModeFull}
	ev := observation()
	ev.ID = "large"
	ev.Raw = strings.Repeat("x", 8<<20)
	stored, err := capture.AdmitOnce(t.Context(), opts, ev)
	if err != nil || stored.ID == ev.ID || stored.ID == "" || stored.Category != event.CategoryMeta || stored.Severity != event.SeverityWarn || stored.Raw != "" {
		t.Fatalf("expected a bounded warning, err=%v", err)
	}
	// Even the warning must fit if an identifier itself is too large.
	ev.ID, ev.SessionID, ev.Raw = "large-session", ev.Raw, ""
	stored, err = capture.AdmitOnce(t.Context(), opts, ev)
	if err != nil || stored.ID == ev.ID || stored.ID == "" || stored.Severity != event.SeverityWarn || len(stored.SessionID) >= len(ev.SessionID) {
		t.Fatalf("expected an oversized identifier not to block admission, err=%v", err)
	}
}

func TestOversizeRetryDoesNotHideCorrectedEvent(t *testing.T) {
	opts := capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull}
	engine, err := capture.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ev := observation()
	ev.SessionID, ev.ID = "session", "original"
	ev.Raw = strings.Repeat("x", 8<<20)
	first, err := engine.Admit(t.Context(), ev)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := engine.Admit(t.Context(), ev)
	if err != nil || retry.ID != first.ID {
		t.Fatalf("warning ID changed on retry: %q, %q, %v", first.ID, retry.ID, err)
	}
	ev.Raw = "corrected"
	if _, err := engine.Admit(t.Context(), ev); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := capture.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer rebuilt.Close()
	for _, e := range []*capture.Engine{engine, rebuilt} {
		history, err := e.Session(ev.SessionID)
		if err != nil || len(history) != 2 || history[0].Name != "capture.oversized_record" || history[1].ID != ev.ID || history[1].Raw != "corrected" {
			t.Fatalf("want one warning and the correction, got %d events, %v", len(history), err)
		}
		got, err := e.Event(t.Context(), ev.ID)
		if err != nil || got.Raw != "corrected" {
			t.Fatalf("original ID did not resolve to the correction: %v", err)
		}
	}
}

func TestAdmissionReturnsTheCapturedEvent(t *testing.T) {
	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeBalanced})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	got, err := engine.Admit(context.Background(), observation())
	if err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if got.ID == "" || got.SchemaVersion != event.CurrentSchemaVersion || got.CaptureTime == nil {
		t.Fatalf("captured event is incomplete: %+v", got)
	}
	if got.Raw != "" || got.Payload["prompt"] != "private value" {
		t.Fatalf("balanced policy result = %+v", got)
	}

	history, err := engine.Recent(1)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(history) != 1 || !reflect.DeepEqual(history[0], got) {
		t.Fatalf("history = %+v, want captured event %+v", history, got)
	}
}

func TestAdmissionAppliesEveryCapturePolicy(t *testing.T) {
	tests := []struct {
		name      string
		policy    privacy.Mode
		wantRaw   string
		wantValue any
	}{
		{name: "minimal", policy: privacy.ModeMinimal, wantValue: map[string]any{"sha256": "3889abc195887d2ed1f1bbb05eb25761fca526d8d2167438228ac5077c27aae7", "len": 13}},
		{name: "balanced", policy: privacy.ModeBalanced, wantValue: "private value"},
		{name: "full", policy: privacy.ModeFull, wantRaw: "native private value", wantValue: "private value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: tt.policy})
			if err != nil {
				t.Fatal(err)
			}
			ev := observation()
			ev.Raw = "native private value"
			got, err := engine.Admit(context.Background(), ev)
			if err != nil {
				t.Fatal(err)
			}
			if got.Raw != tt.wantRaw || !reflect.DeepEqual(got.Payload["prompt"], tt.wantValue) {
				t.Fatalf("policy result raw=%q payload=%#v", got.Raw, got.Payload["prompt"])
			}
		})
	}
}

func TestSetPolicyAppliesAtomicallyToLaterAdmissions(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	engine.SetPolicy(privacy.ModeMinimal)
	got, err := engine.Admit(context.Background(), observation())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Payload["prompt"].(map[string]any); !ok {
		t.Fatalf("updated policy was not applied: %+v", got.Payload)
	}
}

func TestPolicyReflectsActiveCapturePolicy(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeBalanced})
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.Policy(); got != privacy.ModeBalanced {
		t.Fatalf("Policy() = %q, want %q", got, privacy.ModeBalanced)
	}
	engine.SetPolicy(privacy.ModeFull)
	if got := engine.Policy(); got != privacy.ModeFull {
		t.Fatalf("Policy() after SetPolicy = %q, want %q", got, privacy.ModeFull)
	}
}

func TestAdmissionEnrichesWorkspaceBeforeCapturePolicy(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	cwd := filepath.Join(repo, "nested")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	engine, err := capture.New(capture.Options{
		SpoolDir: filepath.Join(root, "spool"),
		Policy:   privacy.ModeMinimal,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := observation()
	ev.CWD = cwd
	got, err := engine.Admit(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	if got.RepoID == "" || got.WorktreeID == "" {
		t.Fatalf("minimal policy did not retain enriched identity as digests: %+v", got)
	}
	if got.RepoID == filepath.Join(repo, ".git") || got.WorktreeID == repo {
		t.Fatalf("identity was enriched after policy and leaked paths: %+v", got)
	}
	if _, ok := got.Payload["prompt"].(map[string]any); !ok {
		t.Fatalf("minimal payload was not digested: %+v", got.Payload)
	}
}

func TestAdmissionRootAliasFollowsPolicy(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for mode, want := range map[privacy.Mode]string{
		privacy.ModeFull:     link,
		privacy.ModeBalanced: link,
		privacy.ModeMinimal:  "",
	} {
		engine, err := capture.New(capture.Options{SpoolDir: filepath.Join(root, "spool-"+string(mode)), Policy: mode})
		if err != nil {
			t.Fatal(err)
		}
		ev := observation()
		ev.CWD = link
		got, err := engine.Admit(context.Background(), ev)
		if err != nil {
			t.Fatal(err)
		}
		if got.RootAlias != want {
			t.Fatalf("%s: root alias %q, want %q", mode, got.RootAlias, want)
		}
		if mode != privacy.ModeFull && (got.CWD == link || got.WorktreeID == repo) {
			t.Fatalf("%s: path identity must stay a digest: %+v", mode, got)
		}
	}
}

func TestOneShotAdmissionSharesCaptureSemantics(t *testing.T) {
	dir := t.TempDir()
	got, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{
		SpoolDir: dir,
		Policy:   privacy.ModeMinimal,
	}, observation())
	if err != nil {
		t.Fatalf("AdmitOnce: %v", err)
	}
	if got.ID == "" || got.CaptureTime == nil {
		t.Fatalf("one-shot result is incomplete: %+v", got)
	}
	if _, ok := got.Payload["prompt"].(map[string]any); !ok {
		t.Fatalf("one-shot did not apply policy: %+v", got.Payload)
	}
}

func TestAdmissionHonorsCancellationBeforeCommit(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeBalanced})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := engine.Admit(ctx, observation()); err == nil {
		t.Fatal("Admit succeeded with a canceled context")
	}
	history, err := engine.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("canceled observation reached history: %+v", history)
	}
}

func TestAdmissionImmediatelyProjectsCapturedEvent(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ev := observation()
	ev.ID = "projected-1"
	ev.SessionID = "session-1"
	ev.TraceID = "trace-1"
	ev.Category = event.CategoryFile
	ev.Payload = map[string]any{"file_path": "/repo/main.go"}
	if _, err := engine.Admit(context.Background(), ev); err != nil {
		t.Fatal(err)
	}

	sessions := engine.Sessions()
	if len(sessions) != 1 || sessions[0].ID != "session-1" || sessions[0].Events != 1 {
		t.Fatalf("sessions = %+v", sessions)
	}
	sessionEvents, err := engine.Session("session-1")
	if err != nil || len(sessionEvents) != 1 || sessionEvents[0].ID != ev.ID {
		t.Fatalf("Session = %+v, %v", sessionEvents, err)
	}
	traceEvents, err := engine.Trace("trace-1")
	if err != nil || len(traceEvents) != 1 || traceEvents[0].ID != ev.ID {
		t.Fatalf("Trace = %+v, %v", traceEvents, err)
	}
	files := engine.Files()
	if len(files) != 1 || files[0].Path != "/repo/main.go" || files[0].Events != 1 {
		t.Fatalf("files = %+v", files)
	}
}

func TestPresentationDeduplicatesStableIDsWhileExportPreservesObservations(t *testing.T) {
	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ev := observation()
	ev.ID = "stable-replay"
	ev.SessionID = "session-replay"
	for range 2 {
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}

	history, err := engine.Recent(10)
	if err != nil || len(history) != 1 {
		t.Fatalf("Recent = %+v, %v", history, err)
	}
	sessions := engine.Sessions()
	if len(sessions) != 1 || sessions[0].Events != 1 {
		t.Fatalf("sessions = %+v", sessions)
	}
	var exported bytes.Buffer
	count, err := engine.Export(&exported)
	if err != nil || count != 2 {
		t.Fatalf("Export count=%d err=%v", count, err)
	}
	dec := json.NewDecoder(&exported)
	for i := range 2 {
		var got event.Event
		if err := dec.Decode(&got); err != nil || got.ID != ev.ID {
			t.Fatalf("export record %d = %+v, %v", i, got, err)
		}
	}
}

func TestNewRebuildsAllDerivedStateFromSpool(t *testing.T) {
	dir := t.TempDir()
	first, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ev := observation()
	ev.ID = "restart-1"
	ev.SessionID = "session-restart"
	if _, err := first.Admit(context.Background(), ev); err != nil {
		t.Fatal(err)
	}

	restarted, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeMinimal})
	if err != nil {
		t.Fatal(err)
	}
	sessions := restarted.Sessions()
	if len(sessions) != 1 || sessions[0].ID != ev.SessionID || sessions[0].Events != 1 {
		t.Fatalf("rebuilt sessions = %+v", sessions)
	}
}

func TestOneShotWriteReconcilesExactlyOnceIntoRunningEngine(t *testing.T) {
	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()

	ev := observation()
	ev.ID = "one-shot-running"
	ev.SessionID = "session-one-shot"
	if _, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{
		SpoolDir: dir,
		Policy:   privacy.ModeFull,
	}, ev); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		sessions := engine.Sessions()
		if len(sessions) == 1 && sessions[0].Events == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("one-shot event was not reconciled once: %+v", sessions)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestLiveSubscriptionReceivesSerializedAdmissionsInOrder(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	subscription := engine.Subscribe(ctx)
	for _, id := range []string{"ordered-1", "ordered-2", "ordered-3"} {
		ev := observation()
		ev.ID = id
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"ordered-1", "ordered-2", "ordered-3"} {
		select {
		case got := <-subscription.Events:
			if got.ID != id {
				t.Fatalf("live order got %q, want %q", got.ID, id)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscription did not receive %q", id)
		}
	}
}

// TestInlineIdleCrossingPublishesLiveTransition is the regression test for
// Codex review round-4 finding F1 (on top of round-3's f9eb2bc): when a
// session-scoped, non-activity event arrives more than IdleAfter after the
// session's last activity, projection.ApplyResult moves the session to idle
// in-line (so replay and incremental projection agree, per round 3) but
// Transition itself reports no further change for that event (a meta event
// does not restart the idle clock), so no transition event used to be
// returned at all. Engine.Run is never started in this test, so the
// periodic AdvanceIdle sweep never runs and cannot paper over a missing
// in-line transition by publishing its own moments later — only the in-line
// crossing can ever report this live. history.go documents that a derived
// attention transition is announced on the subscription before the Captured
// Event that caused it; this asserts against that published frame, not a
// /sessions snapshot, so a live subscriber (e.g. the TUI or the daemon's SSE
// stream) is proven to actually observe the crossing.
func TestInlineIdleCrossingPublishesLiveTransition(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	subscription := engine.Subscribe(ctx)

	base := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	activity := event.Event{
		ID: "activity", Time: base, Source: "claude-code", SessionID: "s1",
		Category: event.CategoryTool, Summary: "ran a tool",
	}
	if _, err := engine.Admit(context.Background(), activity); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-subscription.Events:
		if got.ID != "activity" {
			t.Fatalf("want the activity event first, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("activity event never arrived")
	}

	// More than IdleAfter (90s) after the session's last activity, but the
	// event itself is not activity, an error, a permission, or a session
	// end — nothing that would independently move the primary state.
	meta := event.Event{
		ID: "meta", Time: base.Add(91 * time.Second), Source: "claude-code", SessionID: "s1",
		Category: event.CategoryMeta, Name: "token_count", Summary: "usage",
	}
	if _, err := engine.Admit(context.Background(), meta); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-subscription.Events:
		if got.Source != "firehose" || got.Name != "state.transition" || got.Payload["state"] != "idle" {
			t.Fatalf("want the idle transition published live before the meta event, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no idle transition was published for the in-line crossing: a live subscriber never learns the session went idle")
	}

	select {
	case got := <-subscription.Events:
		if got.ID != "meta" {
			t.Fatalf("want the meta event next, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("meta event never arrived")
	}

	sessions := engine.Sessions()
	if len(sessions) != 1 || sessions[0].State != "idle" {
		t.Fatalf("want session s1 idle, got %+v", sessions)
	}
}

// TestInlineIdleCrossingThenResumePublishesBothTransitions covers the case
// where the event that reveals an idle crossing also changes state itself:
// activity arriving after IdleAfter must publish the idle crossing and then
// the resume, in that order, so a live subscriber sees the idle interval
// instead of a working → working frame.
func TestInlineIdleCrossingThenResumePublishesBothTransitions(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	subscription := engine.Subscribe(ctx)

	base := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	first := event.Event{
		ID: "first", Time: base, Source: "claude-code", SessionID: "s1",
		Category: event.CategoryTool, Summary: "ran a tool",
	}
	resume := event.Event{
		ID: "resume", Time: base.Add(91 * time.Second), Source: "claude-code", SessionID: "s1",
		Category: event.CategoryTool, Summary: "ran another tool",
	}
	for _, ev := range []event.Event{first, resume} {
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}

	var got []string
	for len(got) < 4 {
		select {
		case ev := <-subscription.Events:
			if ev.Name == "state.transition" {
				got = append(got, "transition:"+fmt.Sprint(ev.Payload["state"]))
			} else {
				got = append(got, ev.ID)
			}
		case <-time.After(time.Second):
			t.Fatalf("stream stalled after %v", got)
		}
	}
	want := []string{"first", "transition:idle", "transition:working", "resume"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("published %v, want %v", got, want)
	}
}

func TestConcurrentAdmissionsSerializeWholeCommitAndProjection(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	const total = 100
	start := make(chan struct{})
	errs := make(chan error, total)
	var workers sync.WaitGroup
	for i := range total {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			ev := observation()
			ev.ID = fmt.Sprintf("concurrent-admission-%03d", i)
			ev.SessionID = "concurrent-session"
			_, err := engine.Admit(context.Background(), ev)
			errs <- err
		}()
	}
	close(start)
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	history, err := engine.Recent(total)
	if err != nil || len(history) != total {
		t.Fatalf("concurrent history = %d, %v", len(history), err)
	}
	sessions := engine.Sessions()
	if len(sessions) != 1 || sessions[0].Events != total {
		t.Fatalf("concurrent Projection = %+v", sessions)
	}
}

func TestSlowSubscriptionTerminatesWithoutBlockingCapture(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	slow := engine.Subscribe(context.Background())
	healthy := engine.Subscribe(context.Background())
	for i := range 300 {
		ev := observation()
		ev.ID = fmt.Sprintf("overflow-%03d", i)
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatalf("Admit %d: %v", i, err)
		}
		select {
		case <-healthy.Events:
		case <-time.After(time.Second):
			t.Fatalf("healthy subscriber blocked at %d", i)
		}
	}
	select {
	case err := <-slow.Done:
		if !errors.Is(err, capture.ErrSubscriptionOverflow) {
			t.Fatalf("slow subscription ended with %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("slow subscription was not terminated on overflow")
	}

	ev := observation()
	ev.ID = "after-overflow"
	if _, err := engine.Admit(context.Background(), ev); err != nil {
		t.Fatalf("capture unhealthy after overflow: %v", err)
	}
}

func TestLiveSubscriptionSuppressesStableIDReplay(t *testing.T) {
	engine, err := capture.New(capture.Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	subscription := engine.Subscribe(context.Background())
	ev := observation()
	ev.ID = "live-replay"
	for range 2 {
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	if got := <-subscription.Events; got.ID != ev.ID {
		t.Fatalf("first live event = %+v", got)
	}
	select {
	case duplicate := <-subscription.Events:
		t.Fatalf("stable replay was projected twice: %+v", duplicate)
	case <-time.After(100 * time.Millisecond):
	}
}

type testSource struct {
	name     string
	attempts atomic.Int32
	failOnce bool
	event    event.Event
}

func (s *testSource) Name() string { return s.name }

func (s *testSource) Run(ctx context.Context, sink capture.Sink) error {
	if s.attempts.Add(1) == 1 && s.failOnce {
		return errors.New("source unavailable")
	}
	if _, err := sink.Admit(ctx, s.event); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func TestOneFailingSourceDoesNotStopOtherCapturePaths(t *testing.T) {
	healthyEvent := observation()
	healthyEvent.ID = "healthy-source-event"
	retriedEvent := observation()
	retriedEvent.ID = "retried-source-event"
	healthy := &testSource{name: "healthy", event: healthyEvent}
	retrying := &testSource{name: "retrying", failOnce: true, event: retriedEvent}
	engine, err := capture.New(capture.Options{
		SpoolDir: t.TempDir(),
		Policy:   privacy.ModeFull,
		Sources:  []capture.Source{retrying, healthy},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		history, err := engine.Recent(20)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		seen := map[string]bool{}
		var warning *event.Event
		for _, ev := range history {
			seen[ev.ID] = true
			if ev.Source == "firehose" && ev.Name == "source_capture_error" {
				copy := ev
				warning = &copy
			}
		}
		if seen[healthyEvent.ID] && seen[retriedEvent.ID] {
			if warning == nil || strings.Contains(warning.Summary, "source unavailable") || warning.Payload["error"] != "source unavailable" {
				cancel()
				t.Fatalf("unsafe or missing Capture Warning: %+v", warning)
			}
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("sources did not remain isolated: attempts=%d history=%+v", retrying.attempts.Load(), history)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if retrying.attempts.Load() < 2 {
		t.Fatalf("failed source was not retried: %d attempts", retrying.attempts.Load())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestAdmissionSuppressesDuplicateDailyUnknownEvents(t *testing.T) {
	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeMinimal})
	if err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

	u1 := capturemeta.UnknownEvent("claude-code", "otel-http", "assistant_response", "2.1.218", "unmapped", day1)
	u1.CWD = "/secret/path"
	u1.Raw = "raw-secret"
	u2 := capturemeta.UnknownEvent("claude-code", "otel-http", "assistant_response", "2.1.218", "unmapped", day1.Add(time.Minute))
	u2.CWD = "/secret/path"
	u2.Raw = "raw-secret"
	u2.CaptureTime = nil
	u2.SchemaVersion = 0
	u3 := capturemeta.UnknownEvent("claude-code", "otel-http", "assistant_response", "2.1.218", "unmapped", day2)

	// Non-synthetic custom ID with Name == "adapter.unknown_event" must NOT be suppressed.
	custom := event.Event{
		ID:       "custom-non-unknown-prefix",
		Time:     day1,
		Source:   "generic",
		Category: event.CategoryMeta,
		Name:     "adapter.unknown_event",
		Summary:  "user-ingested",
	}

	if _, err := engine.Admit(context.Background(), u1); err != nil {
		t.Fatal(err)
	}
	suppressed, err := engine.Admit(context.Background(), u2)
	if err != nil {
		t.Fatal(err)
	}
	if suppressed.SchemaVersion != event.CurrentSchemaVersion || suppressed.CaptureTime == nil {
		t.Fatalf("suppressed event incomplete: schema=%d capture_time=%v", suppressed.SchemaVersion, suppressed.CaptureTime)
	}
	if suppressed.Raw != "" || suppressed.CWD == "/secret/path" {
		t.Fatalf("suppressed event was not redacted in minimal mode: cwd=%q raw=%q", suppressed.CWD, suppressed.Raw)
	}
	if _, _, ok := func() (any, any, bool) {
		v, ok := suppressed.Payload["native_event_name"].(map[string]any)
		return v, nil, ok
	}(); !ok {
		t.Fatalf("suppressed payload not digested in minimal mode: %+v", suppressed.Payload)
	}
	for _, ev := range []event.Event{u2, u3, custom, custom} {
		if _, err := engine.Admit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}

	// Physical export must contain 1 day1 unknown + 1 day2 unknown + 2 custom = 4 records.
	var exported bytes.Buffer
	count, err := engine.Export(&exported)
	if err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("Export count = %d, want 4 (1/day for unknown-* + 2 physical custom records)", count)
	}
}
