package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/claudecode"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
	"agentfirehose/internal/testsupport/capturehistory"
)

func TestSessionTranscript(t *testing.T) {
	cfg := testConfig(t)
	w := capturehistory.NewAdmitter(cfg.SpoolDir)
	n := 0
	appendEvent := func(e event.Event) {
		t.Helper()
		n++
		e.Time = time.Unix(int64(n), 0)
		e.SessionID = "same"
		if _, err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"user_prompt_submit", "stop", "subagent_stop"} {
		raw, err := os.ReadFile("../adapters/claudecode/testdata/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		e, err := claudecode.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		e.ID = name
		appendEvent(*e)
		e.ID += "-redacted"
		appendEvent(privacy.Redact(*e, privacy.ModeBalanced))
	}
	long := strings.Repeat("字", 300)
	prompt := event.Event{ID: "p", Source: "codex", Category: event.CategoryMeta, Name: "item_completed", TurnID: "1", Payload: map[string]any{"item_type": "UserMessage", "message": long}}
	appendEvent(privacy.Redact(prompt, privacy.ModeBalanced))
	appendEvent(event.Event{ID: "c", Source: "codex", Category: event.CategoryMeta, Name: "item_completed", TurnID: "1", Payload: map[string]any{"item_type": "AgentMessage", "message": "progress", "phase": "commentary"}})
	appendEvent(event.Event{ID: "a", Source: "codex", Category: event.CategoryMessage, Name: "agent_message", Payload: map[string]any{"message": "answer", "phase": "final_answer"}})
	end := event.Event{ID: "end", Source: "codex", Category: event.CategorySession, Name: "task_complete", TurnID: "1", Payload: map[string]any{"output": "answer"}}
	appendEvent(end)
	end.ID, end.TurnID = "again", "2"
	appendEvent(end)
	appendEvent(event.Event{ID: "tool", Source: "codex", Category: event.CategoryTool, Name: "PostToolUse", Payload: map[string]any{"output": "secret"}})
	prompt.ID, prompt.Summary = "minimal", "secret"
	appendEvent(privacy.Redact(prompt, privacy.ModeMinimal))
	ts := testServer(t, cfg)
	read := func(source string, want int) string {
		t.Helper()
		resp, err := http.Get(ts.URL + "/sessions/same?view=transcript&source=" + source)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("response %d: %s, %v", resp.StatusCode, b, err)
		}
		var compact strings.Builder
		if want == 200 {
			var rows []map[string]any
			if err := json.Unmarshal(b, &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if len(row) != 4 || row["time"] == nil {
					t.Fatalf("unexpected fields %v", row)
				}
				compact.WriteString(row["id"].(string) + " " + row["role"].(string) + " " + row["text"].(string) + "\n")
			}
		}
		return compact.String()
	}
	read("", 400)
	if got := read("claude-code", 200); got != "user_prompt_submit user SECRET-PROMPT-MARKER\nstop assistant SECRET-ASSISTANT-MARKER\n" {
		t.Errorf("Claude: %q", got)
	}
	if got := read("codex", 200); got != "p user "+strings.Repeat("字", 240)+"…\nc commentary progress\na assistant answer\nagain assistant answer\n" {
		t.Errorf("Codex: %q", got)
	}
	if got := read("opencode", 200); got != "" {
		t.Errorf("unexpected chat %q", got)
	}
}
