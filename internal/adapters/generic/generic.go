// Package generic accepts NDJSON from any tool. A line that already looks
// like a valid envelope passes through (with defaults filled in); any other
// JSON object is wrapped as a meta event. A line that is not JSON is an error.
package generic

import (
	"encoding/json"
	"fmt"
	"time"

	"agentfirehose/internal/event"
)

// Source is the agent family identifier for wrapped generic events.
const Source = "generic"

// Parse converts one NDJSON line into a normalized event.
func Parse(raw []byte) (event.Event, error) {
	return ParseAs("", raw)
}

// ParseAs is Parse giving a line that carries no id of its own the supplied one
// instead of a random one.
func ParseAs(id string, raw []byte) (event.Event, error) {
	if id == "" {
		id = event.NewID()
	}
	var ev event.Event
	if err := json.Unmarshal(raw, &ev); err == nil {
		fill(&ev, id, !ev.Time.IsZero())
		if ev.Validate() == nil {
			return ev, nil
		}
	}
	// Not an envelope: wrap arbitrary JSON.
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return event.Event{}, fmt.Errorf("generic: not valid JSON: %w", err)
	}
	captured := time.Now().UTC()
	ev = event.Event{
		ID:          id,
		Time:        captured,
		CaptureTime: &captured,
		Source:      Source,
		Category:    event.CategoryMeta,
		Name:        "ingest",
		Severity:    event.SeverityInfo,
		Summary:     fmt.Sprintf("ingested event (%d keys)", len(payload)),
		Payload:     payload,
		Raw:         string(raw),
	}
	return ev, nil
}

func fill(ev *event.Event, id string, suppliedTime bool) {
	if ev.ID == "" {
		ev.ID = id
	}
	if suppliedTime && ev.SourceTime == nil && ev.CaptureTime == nil {
		sourceTime := ev.Time
		ev.SourceTime = &sourceTime
	}
	if ev.CaptureTime == nil {
		captured := time.Now().UTC()
		ev.CaptureTime = &captured
	}
	if ev.Time.IsZero() {
		ev.Time = *ev.CaptureTime
	}
	if ev.Severity == "" {
		ev.Severity = event.SeverityInfo
	}
}
