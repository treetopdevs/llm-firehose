// Package livesubscription is the viewer's Live Subscription: durable history,
// one live channel, and the session Projection, reconciled together after
// interruption.
package livesubscription

import (
	"context"
	"time"

	"agentfirehose/internal/event"
	"agentfirehose/internal/transition"
)

const (
	seenCapacity     = 20000
	retryInterval    = 250 * time.Millisecond
	maxRetryInterval = 5 * time.Second
)

// Session is the session Projection a Live Subscription reconciles.
type Session struct {
	ID          string
	Source      string
	Agent       string
	Repo        string
	CWD         string
	State       string
	StateSince  time.Time
	StateReason string
	LastTime    time.Time
	HasError    bool
}

// Source supplies the three reads a Live Subscription reconciles. The
// daemonless host and the HTTP client are the adapters.
type Source interface {
	Recent(ctx context.Context, limit int) ([]event.Event, error)
	Subscribe(ctx context.Context) (<-chan event.Event, error)
	Sessions(ctx context.Context) ([]Session, error)
}

// Subscription is a Live Subscription opened against one Source.
type Subscription struct {
	Events   <-chan event.Event
	History  []event.Event
	Sessions []Session
}

type live struct {
	events <-chan event.Event
	cancel context.CancelFunc
}

// Open returns history, the session snapshot, and a live channel together.
// A replacement channel is adopted only after history, the subscription, and
// the session snapshot have all succeeded.
//
// Open reads the whole reconcile window and remembers every ID in it, returning
// only the newest initialLimit as History. A later reload therefore recovers
// what arrived since, not the older history the viewer chose not to show.
func Open(ctx context.Context, source Source, initialLimit, reconcileLimit int) (Subscription, error) {
	return open(ctx, source, initialLimit, reconcileLimit, sleep, time.Now)
}

// waitFunc pauses between reconnect attempts and reports false once ctx ends.
type waitFunc func(context.Context, time.Duration) bool

func open(ctx context.Context, source Source, initialLimit, reconcileLimit int, wait waitFunc, now func() time.Time) (Subscription, error) {
	seen := newSeen(seenCapacity)
	started := time.Now()
	opened, pending, sessions, err := openBracket(ctx, source, max(initialLimit, reconcileLimit), initialLimit, seen)
	if err != nil {
		return Subscription{}, err
	}
	for _, ev := range pending {
		seen.pin(ev.ID)
	}
	if seen.partial {
		seen.cutoff = started
	}
	out := make(chan event.Event, 256)
	go pump(ctx, source, opened, reconcileLimit, seen, out, wait, now)
	return Subscription{Events: out, History: pending, Sessions: sessions}, nil
}

// openBracket reads history, subscribes, and reads history again. Events of the
// first read older than its newest limit are marked seen rather than returned.
func openBracket(ctx context.Context, source Source, firstLimit, limit int, seen *seenIDs) (live, []event.Event, []Session, error) {
	recovered, err := source.Recent(ctx, firstLimit)
	if err != nil && firstLimit > limit && ctx.Err() == nil {
		// A daemon or spool too slow for the wide read must not stop the viewer
		// from starting.
		recovered, err = source.Recent(ctx, limit)
		seen.partial = true
	}
	if err != nil {
		return live{}, nil, nil, err
	}
	if older := len(recovered) - limit; older > 0 {
		for _, ev := range recovered[:older] {
			seen.pin(ev.ID)
		}
		recovered = recovered[older:]
	}
	subCtx, cancel := context.WithCancel(ctx)
	events, err := source.Subscribe(subCtx)
	if err != nil {
		cancel()
		return live{}, nil, nil, err
	}
	catchup, err := source.Recent(ctx, limit)
	if err != nil {
		cancel()
		return live{}, nil, nil, err
	}
	sessions, err := source.Sessions(ctx)
	if err != nil {
		cancel()
		return live{}, nil, nil, err
	}
	combined := make([]event.Event, 0, len(recovered)+len(catchup))
	combined = append(combined, recovered...)
	combined = append(combined, catchup...)
	return live{events: events, cancel: cancel}, novel(combined, seen), sessions, nil
}

func pump(ctx context.Context, source Source, current live, reconcileLimit int, seen *seenIDs, out chan<- event.Event, wait waitFunc, now func() time.Time) {
	defer close(out)
	defer func() { current.cancel() }()
	delay, failures := retryInterval, 0
	var adopted time.Time // when the current stream replaced a lost one
	heard := false        // whether it has delivered anything
	for {
		for current.events != nil {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-current.events:
				if !ok {
					current.events = nil
					continue
				}
				heard = heard || !seen.has(ev.ID)
				if !forward(ctx, out, ev, seen) {
					return
				}
			}
		}
		current.cancel()
		// A replacement that died at once and said nothing counts as one more
		// failed attempt: every read succeeding would otherwise reconnect in a
		// tight loop.
		dropped := !adopted.IsZero() && !heard && now().Sub(adopted) < maxRetryInterval
		if dropped {
			failures++
		} else {
			delay, failures = retryInterval, 0
		}
		if !send(ctx, out, ConnectionFrame(Connection{Reconnecting: true, Failures: failures})) {
			return
		}
		if dropped {
			if !wait(ctx, delay) {
				return
			}
			delay = min(2*delay, maxRetryInterval)
		}
		for {
			if ctx.Err() != nil {
				return
			}
			next, pending, sessions, err := openBracket(ctx, source, reconcileLimit, reconcileLimit, seen)
			if err != nil {
				failures++
				if ctx.Err() != nil ||
					!send(ctx, out, ConnectionFrame(Connection{Reconnecting: true, Failures: failures})) ||
					!wait(ctx, delay) {
					return
				}
				delay = min(2*delay, maxRetryInterval)
				continue
			}
			delivered := true
			for _, ev := range pending {
				if !forward(ctx, out, ev, seen) {
					delivered = false
					break
				}
			}
			if delivered && len(sessions) > 0 {
				delivered = send(ctx, out, sessionSnapshot(sessions))
			}
			if delivered {
				delivered = send(ctx, out, ConnectionFrame(Connection{}))
			}
			if !delivered {
				next.cancel()
				return
			}
			current, adopted, heard = next, now(), false
			break
		}
	}
}

func novel(events []event.Event, seen *seenIDs) []event.Event {
	out := make([]event.Event, 0, len(events))
	batch := make(map[string]bool, len(events))
	for _, ev := range events {
		if seen.predates(ev) || (ev.ID != "" && (seen.has(ev.ID) || batch[ev.ID])) {
			continue
		}
		if ev.ID != "" {
			batch[ev.ID] = true
		}
		out = append(out, ev)
	}
	return out
}

func forward(ctx context.Context, out chan<- event.Event, ev event.Event, seen *seenIDs) bool {
	if ev.ID != "" && seen.has(ev.ID) {
		return true
	}
	if !send(ctx, out, ev) {
		return false
	}
	// A transition is never reloaded, so remembering it would only crowd out
	// IDs that are.
	if !transition.Is(ev) {
		seen.add(ev.ID)
	}
	return true
}

func send(ctx context.Context, out chan<- event.Event, ev event.Event) bool {
	select {
	case out <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func sessionSnapshot(sessions []Session) event.Event {
	out := make([]transition.Snapshot, len(sessions))
	for i, session := range sessions {
		out[i] = transition.Snapshot{
			SessionID: session.ID, Source: session.Source,
			Agent: session.Agent, Repo: session.Repo, CWD: session.CWD,
			State: session.State, Reason: session.StateReason, HasError: session.HasError,
			Since: session.StateSince, LastTime: session.LastTime,
		}
	}
	return transition.ReconciledBatch(out)
}

type seenIDs struct {
	capacity int
	set      map[string]bool
	order    []string
	// partial means Open could not read the whole reload window, leaving older
	// IDs unknown. A reload then takes anything captured before cutoff as
	// history.
	partial bool
	cutoff  time.Time
}

func (s *seenIDs) predates(ev event.Event) bool {
	return !s.cutoff.IsZero() && (ev.CaptureTime == nil || ev.CaptureTime.Before(s.cutoff))
}

// pin remembers an ID that was in the spool at Open for as long as the
// subscription lasts: it can stay inside the reload window however many later
// IDs pass through.
func (s *seenIDs) pin(id string) {
	if id != "" {
		s.set[id] = true
	}
}

func newSeen(capacity int) *seenIDs {
	return &seenIDs{capacity: capacity, set: make(map[string]bool)}
}

func (s *seenIDs) has(id string) bool { return s.set[id] }

func (s *seenIDs) add(id string) {
	if id == "" || s.has(id) {
		return
	}
	s.set[id] = true
	s.order = append(s.order, id)
	if len(s.order) > s.capacity {
		delete(s.set, s.order[0])
		s.order = s.order[1:]
	}
}
