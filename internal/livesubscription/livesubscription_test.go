package livesubscription

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfirehose/internal/event"
	"agentfirehose/internal/transition"
)

func TestOpenReturnsCatchupHistoryAndSessionSnapshot(t *testing.T) {
	gap := event.Event{ID: "between-history-and-stream", Time: time.Unix(10, 0).UTC(), Source: "generic"}
	src := &script{recent: func(call int) []event.Event {
		if call == 1 {
			return nil
		}
		return []event.Event{gap}
	}}
	src.sessions = []Session{{ID: "s1", State: "needs_input", StateSince: time.Unix(10, 0).UTC()}}

	sub, err := Open(context.Background(), src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.History) != 1 || sub.History[0].ID != gap.ID {
		t.Fatalf("history = %+v", sub.History)
	}
	if len(sub.Sessions) != 1 || sub.Sessions[0].ID != "s1" || sub.Sessions[0].State != "needs_input" {
		t.Fatalf("sessions = %+v", sub.Sessions)
	}
}

func TestOpenSuppressesLiveDuplicatesOfHistory(t *testing.T) {
	seen := event.Event{ID: "already", Time: time.Unix(1, 0).UTC()}
	fresh := event.Event{ID: "fresh", Time: time.Unix(2, 0).UTC()}
	src := &script{recent: func(int) []event.Event { return []event.Event{seen} }}

	sub, err := Open(context.Background(), src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	src.emit(seen)
	src.emit(fresh)

	got := recv(t, sub.Events)
	if got.ID != fresh.ID {
		t.Fatalf("live event = %+v, want %s", got, fresh.ID)
	}
}

func TestOpenFailsAndCancelsWhenSessionSnapshotFails(t *testing.T) {
	src := &script{sessionFails: 1}
	_, err := Open(context.Background(), src, 500, 10000)
	if err == nil {
		t.Fatal("expected session snapshot failure")
	}
	waitUntil(t, func() bool { return src.cancelled() >= 1 })
}

func TestReconnectWaitsForSessionSnapshot(t *testing.T) {
	recovered := event.Event{ID: "recovered", Time: time.Unix(3, 0).UTC(), Source: "generic"}
	last := time.Unix(4, 0).UTC()
	since := time.Unix(5, 0).UTC()
	src := &script{recent: func(int) []event.Event { return nil }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}

	src.mu.Lock()
	src.sessionFails = 1
	src.recent = func(int) []event.Event { return []event.Event{recovered} }
	src.sessions = []Session{{
		ID: "attention", State: "working", StateSince: since, LastTime: last, HasError: true,
		Source: "claude-code", Agent: "claude", Repo: "org/repo", CWD: "/home/me/dev/repo",
		StateReason: "tool running",
	}}
	src.mu.Unlock()
	src.drop()

	waitUntil(t, func() bool { return src.failures.Load() >= 1 })
	quiet := time.After(40 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case ev := <-sub.Events:
			if _, status := ConnectionFrom(ev); !status {
				t.Fatalf("emitted before session snapshot succeeded: %+v", ev)
			}
		case <-quiet:
			waiting = false
		}
	}

	got := recv(t, sub.Events)
	if got.ID != recovered.ID {
		t.Fatalf("recovered event = %+v", got)
	}
	snapshot := recv(t, sub.Events)
	frames, ok := transition.Batch(snapshot)
	if !ok || len(frames) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	state := frames[0]
	if state.Source != "firehose" || state.Name != "state.transition" || state.SessionID != "attention" {
		t.Fatalf("transition = %+v", state)
	}
	if state.Agent != "claude" || state.Repo != "org/repo" || state.CWD != "/home/me/dev/repo" {
		t.Fatalf("transition identity = %+v", state)
	}
	if state.Time != since || state.Payload["state"] != "working" || state.Payload["reason"] != "tool running" {
		t.Fatalf("transition state = %+v", state)
	}
	if state.Payload["has_error"] != true || state.Payload["last_time"] != last || state.Payload["source"] != "claude-code" || state.Payload["reconciled"] != true {
		t.Fatalf("transition payload = %+v", state.Payload)
	}
}

// A lost stream is announced at once, retries back off to a cap, and "live"
// follows everything recovered, so a viewer never sits on a stale status.
func TestLostStreamReportsReconnectingAndBacksOff(t *testing.T) {
	recovered := event.Event{ID: "recovered"}
	src := &script{sessions: []Session{{ID: "s1", State: "idle"}}}
	var delays []time.Duration // written by pump, read after its frames arrive

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var clock time.Time // every stream outlives the backoff cap
	sub, err := open(ctx, src, 500, 10000, func(_ context.Context, d time.Duration) bool {
		delays = append(delays, d)
		return true
	}, func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	})
	if err != nil {
		t.Fatal(err)
	}

	status := func(want Connection) {
		t.Helper()
		got, ok := ConnectionFrom(recvAny(t, sub.Events))
		if !ok || got != want {
			t.Fatalf("status = %+v (%v), want %+v", got, ok, want)
		}
	}
	for outage := range 2 {
		src.mu.Lock()
		src.sessionFails = 7
		if outage == 1 {
			src.sessionFails = 1
		}
		failures := src.sessionFails
		src.recent = func(int) []event.Event { return []event.Event{recovered} }
		src.mu.Unlock()
		src.drop()

		for n := range failures + 1 {
			status(Connection{Reconnecting: true, Failures: n})
		}
		if outage == 0 {
			if got := recvAny(t, sub.Events); got.ID != recovered.ID {
				t.Fatalf("recovered = %+v", got)
			}
		}
		if _, ok := transition.Batch(recvAny(t, sub.Events)); !ok {
			t.Fatal("missing session snapshot")
		}
		status(Connection{})
	}

	ms := time.Millisecond
	want := []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2000 * ms, 4000 * ms, 5000 * ms, 5000 * ms, 250 * ms}
	if !slices.Equal(delays, want) {
		t.Fatalf("delays = %v, want %v", delays, want)
	}
}

// A daemon that accepts a stream and drops it at once passes every read, so
// success alone must not reset the backoff.
func TestStreamThatDropsAtOnceIsBackedOff(t *testing.T) {
	src := &script{}
	var delays []time.Duration
	var elapsed atomic.Int64

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := open(ctx, src, 500, 10000, func(_ context.Context, d time.Duration) bool {
		delays = append(delays, d)
		return true
	}, func() time.Time { return time.Unix(0, elapsed.Load()) })
	if err != nil {
		t.Fatal(err)
	}

	outage := func(failures int) {
		t.Helper()
		src.drop()
		for _, want := range []Connection{{Reconnecting: true, Failures: failures}, {}} {
			if got, ok := ConnectionFrom(recvAny(t, sub.Events)); !ok || got != want {
				t.Fatalf("status = %+v (%v), want %+v", got, ok, want)
			}
		}
	}
	outage(0) // the stream opened with the history is retried at once
	outage(1)
	outage(2)

	src.emit(event.Event{ID: "heard"})
	recv(t, sub.Events)
	outage(0) // a stream that delivered was working

	src.emit(event.Event{ID: "heard"}) // suppressed, so it shows nothing works
	outage(1)

	elapsed.Add(int64(time.Minute))
	outage(0) // so was one that stayed open

	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, 250 * time.Millisecond}
	if !slices.Equal(delays, want) {
		t.Fatalf("delays = %v, want %v", delays, want)
	}
}

func numbered(n int) []event.Event {
	events := make([]event.Event, n)
	for i := range events {
		events[i] = event.Event{ID: fmt.Sprintf("e%04d", i), Time: time.Unix(int64(1000+i), 0).UTC()}
	}
	return events
}

// Reconnect reads a window far wider than the initial history. What was already
// in the spool at Open is not news, wherever a late record lands in the window.
func TestReconnectDeliversOnlyWhatArrivedAfterOpen(t *testing.T) {
	spool := numbered(3000)
	src := &script{recent: func(int) []event.Event { return spool }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.History) != 500 || sub.History[0].ID != "e2500" || sub.History[499].ID != "e2999" {
		t.Fatalf("history = %d events", len(sub.History))
	}

	late := event.Event{ID: "late", Time: time.Unix(5, 0).UTC()}
	tail := event.Event{ID: "tail", Time: time.Unix(9000, 0).UTC()}
	src.mu.Lock()
	grown := append(append(append([]event.Event{}, spool[:1000]...), late), spool[1000:]...)
	spool = append(grown, tail)
	src.mu.Unlock()
	src.drop()

	for _, want := range []string{"late", "tail"} {
		if got := recv(t, sub.Events); got.ID != want {
			t.Fatalf("recovered %s, want %s", got.ID, want)
		}
	}
	src.emit(event.Event{ID: "sentinel"})
	if got := recv(t, sub.Events); got.ID != "sentinel" {
		t.Fatalf("after recovery %s, want the sentinel", got.ID)
	}
}

// Bubble Tea redraws once per frame, so a reload must not cost one frame per
// session the daemon knows about.
func TestReconnectSendsSessionSnapshotAsOneFrame(t *testing.T) {
	src := &script{}
	for i := range 1000 {
		src.sessions = append(src.sessions, Session{ID: fmt.Sprintf("s%04d", i), State: "idle"})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	src.drop()

	snapshot := recv(t, sub.Events)
	src.emit(event.Event{ID: "sentinel"})
	frames := 1
	for recv(t, sub.Events).ID != "sentinel" {
		frames++
	}
	if frames != 1 {
		t.Fatalf("session snapshot took %d frames, want 1", frames)
	}
	if !transition.IsReconciled(snapshot) {
		t.Fatalf("snapshot frame = %+v", snapshot)
	}
	sessions, ok := transition.Batch(snapshot)
	if !ok || len(sessions) != len(src.sessions) {
		t.Fatalf("snapshot holds %d sessions, want %d", len(sessions), len(src.sessions))
	}
	for i, want := range src.sessions {
		if sessions[i].SessionID != want.ID {
			t.Fatalf("snapshot session %d = %q, want %q", i, sessions[i].SessionID, want.ID)
		}
	}
}

// The wide read is a refinement of Open, not a new way for it to fail.
func TestOpenSurvivesAFailingWideRead(t *testing.T) {
	src := &script{wideFails: 500, recent: func(int) []event.Event { return numbered(20) }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.History) != 20 {
		t.Fatalf("history = %d events", len(sub.History))
	}
}

// Without the wide read the older IDs are unknown, so capture time has to tell
// old history from what arrived since.
func TestReconnectAfterFailedWideReadDoesNotReplayOldHistory(t *testing.T) {
	before := time.Now().Add(-time.Hour)
	spool := numbered(3000)
	for i := range spool {
		spool[i].CaptureTime = &before
	}
	src := &script{wideFails: 500, recent: func(int) []event.Event { return spool }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}

	after := time.Now().Add(time.Hour)
	src.mu.Lock()
	src.wideFails = 0
	spool = append(spool, event.Event{ID: "gap", CaptureTime: &after})
	src.mu.Unlock()
	src.drop()

	if got := recv(t, sub.Events); got.ID != "gap" {
		t.Fatalf("recovered %s, want gap", got.ID)
	}
}

// Late arrivals can outnumber the dedupe cache without moving the reload window.
func TestHistoryStaysSuppressedAfterTheDedupeCacheTurnsOver(t *testing.T) {
	spool := numbered(3000)
	src := &script{recent: func(int) []event.Event { return spool }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for i := range seenCapacity + 1 {
		src.emit(event.Event{ID: fmt.Sprintf("live%d", i)})
		recv(t, sub.Events)
	}
	src.mu.Lock()
	spool = append(spool, event.Event{ID: "gap"})
	src.mu.Unlock()
	src.drop()
	if got := recv(t, sub.Events); got.ID != "gap" {
		t.Fatalf("recovered %s, want gap", got.ID)
	}
}

// Attention transitions are never in a reload, so they must not push durable
// IDs out of the dedupe cache while those are still inside the reload window.
func TestTransitionsDoNotCrowdOutDurableIDs(t *testing.T) {
	var spool []event.Event
	src := &script{recent: func(int) []event.Event { return spool }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := Open(ctx, src, 500, 10000)
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(ev event.Event) {
		src.emit(ev)
		recv(t, sub.Events)
	}
	durable := event.Event{ID: "durable"}
	deliver(durable)
	for i := range seenCapacity + 1 {
		deliver(event.Event{ID: fmt.Sprintf("t%d", i), Source: transition.Source, Name: transition.Name})
	}
	src.mu.Lock()
	spool = []event.Event{durable, {ID: "gap"}}
	src.mu.Unlock()
	src.drop()
	if got := recv(t, sub.Events); got.ID != "gap" {
		t.Fatalf("recovered %s, want gap", got.ID)
	}
}

// recv returns the next frame that is not a connection status.
func recv(t *testing.T, events <-chan event.Event) event.Event {
	t.Helper()
	for {
		ev := recvAny(t, events)
		if _, status := ConnectionFrom(ev); !status {
			return ev
		}
	}
}

func recvAny(t *testing.T, events <-chan event.Event) event.Event {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("subscription closed")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for event")
		return event.Event{}
	}
}

func waitUntil(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type script struct {
	mu           sync.Mutex
	recent       func(call int) []event.Event
	calls        int
	wideFails    int // reads above this limit fail when set
	sessions     []Session
	sessionFails int
	failures     atomic.Int32
	current      *pipe
	cancels      atomic.Int32
}

func (s *script) Recent(ctx context.Context, limit int) ([]event.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.wideFails > 0 && limit > s.wideFails {
		return nil, errors.New("read too wide")
	}
	if s.recent == nil {
		return nil, nil
	}
	events := s.recent(s.calls)
	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

func (s *script) Subscribe(ctx context.Context) (<-chan event.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pipe := newPipe()
	s.mu.Lock()
	s.current = pipe
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		s.cancels.Add(1)
		pipe.close()
	}()
	return pipe.events, nil
}

func (s *script) Sessions(ctx context.Context) ([]Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionFails > 0 {
		s.sessionFails--
		s.failures.Add(1)
		return nil, errors.New("sessions unavailable")
	}
	out := make([]Session, len(s.sessions))
	copy(out, s.sessions)
	return out, nil
}

func (s *script) emit(ev event.Event) {
	s.mu.Lock()
	pipe := s.current
	s.mu.Unlock()
	pipe.events <- ev
}

func (s *script) drop() {
	s.mu.Lock()
	pipe := s.current
	s.mu.Unlock()
	pipe.close()
}

func (s *script) cancelled() int { return int(s.cancels.Load()) }

type pipe struct {
	events chan event.Event
	once   sync.Once
}

func newPipe() *pipe { return &pipe{events: make(chan event.Event, 4)} }

func (p *pipe) close() { p.once.Do(func() { close(p.events) }) }
