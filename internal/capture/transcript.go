package capture

import (
	"encoding/json"
	"strings"
	"time"

	"agentfirehose/internal/event"
)

// TranscriptLine includes the clock for standalone reading. Score still
// uses the event ID to seek when several events share a timestamp.
type TranscriptLine struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Role    string    `json:"role"`
	Text    string    `json:"text"`
	Omitted string    `json:"omitted,omitempty"`
}

// Transcript projects one source from chronological SessionContext history.
// Never read native files or substitute unredacted summaries for missing text.
func Transcript(events []event.Event, source string) []TranscriptLine {
	lines := []TranscriptLine{}
	var previousName, previousTurn string
	for _, ev := range events {
		if ev.Source != source {
			continue
		}
		role, text := chatText(ev)
		if strings.TrimSpace(text) == "" {
			// Only an explicit capture warning marks a gap. Older metadata
			// and privacy digests must never be interpreted as missing chat.
			if source == "codex" && ev.Name == "item_completed" && role != "" &&
				ev.Severity == event.SeverityWarn && ev.Payload["message_omitted"] == "size_limit" {
				lines = append(lines, TranscriptLine{ID: ev.ID, Time: ev.Time, Role: role, Omitted: "size_limit"})
			}
			continue
		}
		// Codex may repeat a rollout message in a hook or turn completion.
		// Only fold adjacent echoes across event families. Keep deliberate
		// repetitions within one family and across known turn boundaries.
		if source == "codex" && len(lines) > 0 && previousName != ev.Name &&
			(previousTurn == "" || ev.TurnID == "" || ev.TurnID == previousTurn) {
			last := lines[len(lines)-1]
			if last.Role == role && last.Text == text {
				previousName = ev.Name
				if previousTurn == "" {
					previousTurn = ev.TurnID
				}
				continue
			}
		}
		lines = append(lines, TranscriptLine{ID: ev.ID, Time: ev.Time, Role: role, Text: text})
		previousName, previousTurn = ev.Name, ev.TurnID
	}
	return lines
}

func chatText(ev event.Event) (string, string) {
	switch ev.Source {
	case "claude-code":
		if ev.Name != "UserPromptSubmit" && ev.Name != "Stop" {
			return "", ""
		}
		var hook struct {
			Prompt string `json:"prompt"`
			Last   string `json:"last_assistant_message"`
		}
		if ev.Raw == "" || json.Unmarshal([]byte(ev.Raw), &hook) != nil {
			return "", ""
		}
		if ev.Name == "UserPromptSubmit" {
			return "user", hook.Prompt
		}
		return "assistant", hook.Last
	case "codex":
		message, _ := ev.Payload["message"].(string)
		switch ev.Name {
		case "user_message", "UserPromptSubmit":
			return "user", message
		case "Stop", "task_complete":
			output, _ := ev.Payload["output"].(string)
			return "assistant", output
		case "item_completed":
			switch ev.Payload["item_type"] {
			case "UserMessage":
				return "user", message
			case "AgentMessage":
				// Same phases as legacy agent_message.
			default:
				return "", ""
			}
			fallthrough
		case "agent_message":
			if ev.Payload["phase"] == "commentary" {
				return "commentary", message
			}
			return "assistant", message
		}
	}
	return "", ""
}
