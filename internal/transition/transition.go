// Package transition owns the stream-only attention-state frame
// (source=firehose, name=state.transition): the engine's live frame on
// /events/stream and the viewer's reconciliation snapshot after a Live
// Subscription reconnects. It is a neutral leaf so the Capture Engine and its
// clients build and recognize the frame from one place without the clients
// importing the engine.
package transition

import (
	"time"

	"agentfirehose/internal/event"
)

// Source is the synthetic source for stream-only derived frames.
const Source = "firehose"

// Name is the event name for attention-state frames.
const Name = "state.transition"

// Change is one attention-state change the engine observed.
type Change struct {
	SessionID string
	State     string
	Prev      string
	Reason    string
	HasError  bool
	// Since is when the state actually began; it travels in the payload.
	Since time.Time
	// At is the publication instant and becomes the frame's Time.
	At time.Time
}

// Live builds the engine's frame for /events/stream (a frozen local API
// surface, docs/contracts.md). Since is carried as an RFC3339Nano string,
// separate from Time, so it survives the SSE JSON transport unchanged and a
// viewer can tell "when observed" from "when the state began": collapsing
// them made an error-only transition look like it reset the dwell clock and
// gave a restart's idle sweep a stale Time in a live timeline.
func Live(c Change) event.Event {
	summary := c.State
	if c.Reason != "" {
		summary = c.State + ": " + c.Reason
	}
	return event.Event{
		SchemaVersion: event.CurrentSchemaVersion,
		ID:            event.NewID(),
		Time:          c.At,
		Source:        Source,
		SessionID:     c.SessionID,
		Category:      event.CategoryMeta,
		Name:          Name,
		Severity:      event.SeverityInfo,
		Summary:       summary,
		Payload: map[string]any{
			"state":     c.State,
			"prev":      c.Prev,
			"reason":    c.Reason,
			"has_error": c.HasError,
			"since":     c.Since.UTC().Format(time.RFC3339Nano),
		},
	}
}

// Snapshot is one session's attention as a reconciling viewer reloaded it.
type Snapshot struct {
	SessionID string
	// Source is the originating adapter; the frame's own Source stays
	// "firehose", so this travels in Payload["source"].
	Source   string
	Agent    string
	Repo     string
	CWD      string
	State    string
	Reason   string
	HasError bool
	Since    time.Time
	LastTime time.Time
}

// Reconciled builds the client-local snapshot frame a Live Subscription
// replays after reconnecting. It never crosses the wire, so last_time stays a
// time.Time. It carries the session's workspace identity because the session's
// own events may have scrolled out of the bounded recovery window. It has no
// ID (exact-ID dedupe must never drop it) and no since key (viewers use Time,
// which is the state's start).
func Reconciled(s Snapshot) event.Event {
	return event.Event{
		Time: s.Since, Source: Source, SessionID: s.SessionID,
		Agent: s.Agent, Repo: s.Repo, CWD: s.CWD,
		Category: event.CategoryMeta, Name: Name,
		Payload: map[string]any{
			"state": s.State, "reason": s.Reason, "reconciled": true,
			"has_error": s.HasError, "last_time": s.LastTime,
			"source": s.Source,
		},
	}
}

// ReconciledBatch is the whole session snapshot as one reconciliation frame, so
// a viewer applies and redraws it once however many sessions there are. Like
// Reconciled it never crosses the wire.
func ReconciledBatch(snapshots []Snapshot) event.Event {
	frames := make([]event.Event, len(snapshots))
	for i, s := range snapshots {
		frames[i] = Reconciled(s)
	}
	return event.Event{
		Source: Source, Category: event.CategoryMeta, Name: Name,
		Payload: map[string]any{"reconciled": true, "sessions": frames},
	}
}

// Batch returns the per-session frames of a ReconciledBatch. No decoded event
// can pass for one: JSON never yields a []event.Event payload value.
func Batch(ev event.Event) ([]event.Event, bool) {
	if !Is(ev) {
		return nil, false
	}
	frames, ok := ev.Payload["sessions"].([]event.Event)
	return frames, ok
}

// Is reports whether ev is an attention-state frame.
func Is(ev event.Event) bool {
	return ev.Source == Source && ev.Name == Name
}

// IsReconciled reports whether ev is a reconciliation snapshot frame.
func IsReconciled(ev event.Event) bool {
	if !Is(ev) {
		return false
	}
	reconciled, _ := ev.Payload["reconciled"].(bool)
	return reconciled
}
