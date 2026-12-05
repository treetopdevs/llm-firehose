package transition

import (
	"reflect"
	"sort"
	"testing"
	"time"

	"agentfirehose/internal/event"
)

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The live frame is a frozen /events/stream surface (docs/contracts.md): its
// envelope fields and payload keys and Go value types must not drift.
func TestLivePinsTheStreamFrameShape(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	since := time.Date(2026, 12, 5, 9, 0, 0, 123, time.FixedZone("x", 3600))
	ev := Live(Change{
		SessionID: "s1", State: "needs_input", Prev: "active",
		Reason: "permission", HasError: true, Since: since, At: at,
	})

	if ev.SchemaVersion != event.CurrentSchemaVersion || ev.ID == "" || !ev.Time.Equal(at) ||
		ev.Source != "firehose" || ev.SessionID != "s1" || ev.Category != event.CategoryMeta ||
		ev.Name != "state.transition" || ev.Severity != event.SeverityInfo ||
		ev.Summary != "needs_input: permission" {
		t.Fatalf("envelope = %+v", ev)
	}
	if ev.Agent != "" || ev.Repo != "" || ev.CWD != "" {
		t.Fatalf("live frame must carry no workspace identity: %+v", ev)
	}
	want := map[string]any{
		"state": "needs_input", "prev": "active", "reason": "permission",
		"has_error": true, "since": since.UTC().Format(time.RFC3339Nano),
	}
	if !reflect.DeepEqual(ev.Payload, want) {
		t.Fatalf("payload = %#v, want %#v", ev.Payload, want)
	}
	if !Is(ev) || IsReconciled(ev) {
		t.Fatalf("Is/IsReconciled = %v/%v", Is(ev), IsReconciled(ev))
	}
}

func TestLiveSummaryWithoutReasonIsTheState(t *testing.T) {
	ev := Live(Change{SessionID: "s1", State: "idle", At: time.Now()})
	if ev.Summary != "idle" {
		t.Fatalf("summary = %q", ev.Summary)
	}
	if got := keys(ev.Payload); !reflect.DeepEqual(got, []string{"has_error", "prev", "reason", "since", "state"}) {
		t.Fatalf("keys = %v (prev and reason stay present when empty)", got)
	}
}

// The reconciled frame is client-local (never on the wire); the TUI
// type-asserts last_time as time.Time and branches on the absence of since,
// so its shape is pinned exactly too.
func TestReconciledPinsTheSnapshotFrameShape(t *testing.T) {
	stateSince := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	last := time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC)
	ev := Reconciled(Snapshot{
		SessionID: "s1", Source: "codex", Agent: "codex", Repo: "github.com/a/b", CWD: "/w",
		State: "active", Reason: "tool", HasError: false, Since: stateSince, LastTime: last,
	})

	want := event.Event{
		Time: stateSince, Source: "firehose", SessionID: "s1",
		Agent: "codex", Repo: "github.com/a/b", CWD: "/w",
		Category: event.CategoryMeta, Name: "state.transition",
		Payload: map[string]any{
			"state": "active", "reason": "tool", "reconciled": true,
			"has_error": false, "last_time": last, "source": "codex",
		},
	}
	if !reflect.DeepEqual(ev, want) {
		t.Fatalf("reconciled = %#v\nwant %#v", ev, want)
	}
	if !Is(ev) || !IsReconciled(ev) {
		t.Fatalf("Is/IsReconciled = %v/%v", Is(ev), IsReconciled(ev))
	}
}

func TestIsRequiresTheFirehoseSource(t *testing.T) {
	if Is(event.Event{Source: "codex", Name: Name}) {
		t.Fatal("an adapter event named state.transition is not a transition frame")
	}
	if IsReconciled(event.Event{Source: "codex", Name: Name, Payload: map[string]any{"reconciled": true}}) {
		t.Fatal("reconciled requires a transition frame")
	}
}
