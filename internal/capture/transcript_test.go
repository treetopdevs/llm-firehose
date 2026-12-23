package capture

import (
	"bufio"
	"bytes"
	"os"
	"strings"
	"testing"

	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

func TestTranscriptRepeatedCommentaryAfterEcho(t *testing.T) {
	first := event.Event{ID: "1", Source: "codex", Name: "agent_message", TurnID: "turn", Payload: map[string]any{"phase": "commentary", "message": "checking"}}
	echo := event.Event{ID: "2", Source: "codex", Name: "item_completed", TurnID: "turn", Payload: map[string]any{"item_type": "AgentMessage", "phase": "commentary", "message": "checking"}}
	repeat := echo
	repeat.ID = "3"
	got := Transcript([]event.Event{first, echo, repeat}, "codex")
	if len(got) != 2 || got[0].ID != first.ID || got[1].ID != repeat.ID {
		t.Fatalf("want the original and the same-family repeat, got %+v", got)
	}
}

func TestOversizedCompletedMessageSurvivesRebuildAsWarning(t *testing.T) {
	raw, err := os.ReadFile("../adapters/codex/testdata/completed_messages.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(raw, []byte{'\n'})
	// '<' expands to six bytes in the JSON envelope. The source fits easily.
	body := strings.Repeat("<", 1500000)
	lines[0] = bytes.Replace(lines[0], []byte("fixture prompt"), []byte(body), 1)
	parser := codex.NewFileParser()
	parser.SetSkipEnrich(true)
	opts := Options{SpoolDir: t.TempDir(), Policy: privacy.ModeFull}
	engine, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for i, line := range lines[:2] {
		ev, err := parser.ParseLine(line)
		if err != nil || ev == nil {
			t.Fatalf("parse message %d: %v", i, err)
		}
		ev.SessionID = "session"
		stored, err := engine.Admit(t.Context(), *ev)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (stored.ID == ev.ID || stored.ID == "" || stored.Severity != event.SeverityWarn || stored.Payload["message"] != nil ||
			stored.Payload["item_id"] != ev.Payload["item_id"] || ev.Payload["message"] != body) {
			t.Fatal("expected a separate warning retaining the native item ID without mutating the input")
		}
	}
	rebuilt, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer rebuilt.Close()
	events, err := rebuilt.Session("session")
	if err != nil || len(events) != 2 || events[0].Severity != event.SeverityWarn {
		t.Fatalf("rebuilt history has %d events, want warning and next message: %v", len(events), err)
	}
	got := Transcript(events, "codex")
	if len(got) != 2 || got[0].ID != events[0].ID || got[0].Role != "user" || got[0].Text != "" || got[0].Omitted != "size_limit" || got[1].Text != "fixture commentary" {
		t.Fatal("expected an omission marker at the original event followed by the next message")
	}
}

func TestTranscriptFromCapturedRollouts(t *testing.T) {
	for _, name := range []string{"rollout_current_sanitized.jsonl", "completed_messages.jsonl"} {
		t.Run(name, func(t *testing.T) {
			f, err := os.Open("../adapters/codex/testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			parser := codex.NewFileParser()
			parser.SetSkipEnrich(true)
			var full, minimal []event.Event
			s := bufio.NewScanner(f)
			for s.Scan() {
				ev, err := parser.ParseLine(s.Bytes())
				if err != nil {
					t.Fatal(err)
				}
				if ev != nil {
					full = append(full, *ev)
					minimal = append(minimal, privacy.Redact(*ev, privacy.ModeMinimal))
				}
			}
			if err := s.Err(); err != nil {
				t.Fatal(err)
			}
			got := Transcript(full, "codex")
			if len(got) != 3 || got[0].Role != "user" || got[1].Role != "commentary" || got[2].Role != "assistant" {
				t.Fatalf("expected one prompt, update and answer, got %+v", got)
			}
			if got := Transcript(minimal, "codex"); len(got) != 0 {
				t.Fatalf("minimal transcript should be empty, got %+v", got)
			}
		})
	}
}
