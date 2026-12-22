// Package push dispatches pushed native payloads to their Source Adapter.
// It owns parsing only; Capture Policy and durability belong to capture.
package push

import (
	"strings"

	"agentfirehose/internal/adapters/antigravity"
	"agentfirehose/internal/adapters/claudecode"
	"agentfirehose/internal/adapters/codexhook"
	"agentfirehose/internal/adapters/generic"
	"agentfirehose/internal/adapters/opencode"
	"agentfirehose/internal/event"
)

// Parse maps one pushed native payload into zero or one normalized
// Observation. A nil Observation is a deliberate Source Adapter filter.
func Parse(source, eventName string, raw []byte) (*event.Event, error) {
	return ParseAs(source, eventName, "", raw)
}

// ParseAs is Parse with the id one hook call shares between its daemon write
// and its local fallback, so readers collapse the two. It replaces only an id
// the adapter would have drawn at random: an envelope keeps its own id, as
// does the daily unknown-event warning. An empty id changes nothing.
func ParseAs(source, eventName, id string, raw []byte) (*event.Event, error) {
	var parsed *event.Event
	var err error
	switch source {
	case antigravity.Source:
		parsed, err = antigravity.Parse(eventName, raw)
	case claudecode.Source:
		parsed, err = claudecode.Parse(raw)
	case opencode.Source:
		parsed, err = opencode.Parse(raw)
	case codexhook.Source:
		var ev event.Event
		ev, err = codexhook.Parse(raw)
		parsed = &ev
	default:
		ev, err := generic.ParseAs(id, raw)
		return &ev, err
	}
	if err == nil && parsed != nil && id != "" && !strings.HasPrefix(parsed.ID, "unknown-") {
		parsed.ID = id
	}
	return parsed, err
}
