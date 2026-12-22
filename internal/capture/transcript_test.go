package capture

import (
	"bufio"
	"os"
	"testing"

	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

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
