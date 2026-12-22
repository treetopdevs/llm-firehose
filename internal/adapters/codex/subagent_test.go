package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/event"
)

const (
	childID  = "00000000-0000-7000-8000-000000000003"
	parentID = "00000000-0000-7000-8000-000000000002"
	childCWD = "/tmp/agent-firehose-codex-fixture/work"
)

// subagentLines returns the captured child rollout: its own session_meta, the
// parent's session_meta, then task_started, thread_settings_applied and
// turn_context. The parent's cwd is changed so a leak is visible.
func subagentLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("testdata/rollout_subagent_granular_sanitized.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	lines[1] = strings.Replace(lines[1], `"cwd":"`+childCWD+`"`, `"cwd":"/tmp/parent-elsewhere"`, 1)
	return lines
}

func parseRollout(t *testing.T, p *FileParser, line string) *event.Event {
	t.Helper()
	ev, err := p.ParseLine([]byte(line))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return ev
}

func TestSubagentRolloutKeepsItsOwnIdentity(t *testing.T) {
	lines := subagentLines(t)
	p := NewFileParser()
	meta := parseRollout(t, p, lines[0])
	if meta == nil || meta.SessionID != childID || meta.CWD != childCWD || meta.ParentID != parentID {
		t.Fatalf("child session_meta = %+v", meta)
	}
	if meta.Payload["session_source"] != "subagent" {
		t.Fatalf("session_source = %#v", meta.Payload["session_source"])
	}
	// The identity must survive a checkpoint taken between the two metas.
	checkpoint, err := json.Marshal(p.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var state ParserState
	if err := json.Unmarshal(checkpoint, &state); err != nil {
		t.Fatal(err)
	}
	p = NewFileParserFrom(state)
	if ev := parseRollout(t, p, lines[1]); ev != nil {
		t.Fatalf("parent session_meta must be skipped, got %+v", ev)
	}
	started := parseRollout(t, p, lines[2])
	if started.SessionID != childID || started.CWD != childCWD || started.ParentID != "" {
		t.Fatalf("later event = %+v", started)
	}
}

func TestRepeatedSessionMetaWithSameIDStillMaps(t *testing.T) {
	p := newParser(t) // already saw sessionMetaLine
	again := parseRollout(t, p, sessionMetaLine)
	if again == nil || again.SessionID != "sess-codex-1" {
		t.Fatalf("resumed session_meta = %+v", again)
	}
}

func TestUnfamiliarSessionSourceShapesKeepIdentity(t *testing.T) {
	for source, want := range map[string]string{
		`{"subagent":"review"}`: "subagent",
		`{"future":{"x":1}}`:    "future",
		`{"a":1,"b":2}`:         "",
		`[1]`:                   "",
		`null`:                  "",
	} {
		ev := parseRollout(t, NewFileParser(), `{"type":"session_meta","payload":{"id":"s","cwd":"/tmp/w","source":`+source+`}}`)
		if ev.SessionID != "s" || ev.ParentID != "" || ev.Payload["session_source"] != want {
			t.Errorf("source %s: session=%q parent=%q session_source=%#v", source, ev.SessionID, ev.ParentID, ev.Payload["session_source"])
		}
	}
}

func TestGranularApprovalPolicyKeepsTurnMetadata(t *testing.T) {
	lines := subagentLines(t)
	for _, line := range lines[3:] {
		ev := parseRollout(t, NewFileParser(), line)
		if ev.Payload["approval_policy"] != "granular" || !strings.Contains(ev.Summary, "granular approvals") {
			t.Fatalf("%s: approval_policy=%#v summary=%q", ev.Name, ev.Payload["approval_policy"], ev.Summary)
		}
		if ev.Payload["model"] != "gpt-6.3-astra" || ev.Payload["effort"] != "high" || ev.Payload["permission_mode"] != "disabled" {
			t.Fatalf("%s lost metadata: %+v", ev.Name, ev.Payload)
		}
	}
}

func TestDurableWatcherAttributesSubagentRolloutToChild(t *testing.T) {
	lines := subagentLines(t)
	// primed is how many lines already exist when the watcher baselines.
	for _, primed := range []int{0, 2} {
		t.Run(fmt.Sprintf("primed_%d", primed), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "rollout-child.jsonl")
			write := func(part []string) {
				f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if _, err := f.WriteString(strings.Join(part, "\n") + "\n"); err != nil {
					t.Fatal(err)
				}
			}
			if primed > 0 {
				write(lines[:primed])
			}
			var got []event.Event
			w := NewDurableWatcher(root, filepath.Join(t.TempDir(), "codex-cursors.json"), time.Second, func(ev event.Event) error {
				got = append(got, ev)
				return nil
			})
			if err := w.Initialize(); err != nil {
				t.Fatal(err)
			}
			write(lines[primed:])
			if err := w.Poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			_ = w.Close()
			wantEvents := 4
			if primed > 0 {
				wantEvents = 3
			}
			if len(got) != wantEvents {
				t.Fatalf("primed %d: got %d events: %+v", primed, len(got), got)
			}
			for _, ev := range got {
				if ev.SessionID != childID || ev.Name == "rollout_parse_error" {
					t.Fatalf("primed %d: %s recorded under %q: %s", primed, ev.Name, ev.SessionID, ev.Summary)
				}
			}
		})
	}
}
