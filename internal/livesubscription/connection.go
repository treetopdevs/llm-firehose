package livesubscription

import "agentfirehose/internal/event"

// Connection is the state of a Live Subscription. It says nothing about capture,
// which continues whether or not a viewer can reach the feed.
type Connection struct {
	Reconnecting bool
	Failures     int // reconnect attempts that have failed since the stream was lost
}

const connectionName = "subscription.connection"

// ConnectionFrame carries a status change in-band, so it is ordered with the
// events around it. It is made in this process and never persisted or sent.
func ConnectionFrame(c Connection) event.Event {
	return event.Event{
		Source: "firehose", Category: event.CategoryMeta, Name: connectionName,
		Payload: map[string]any{"connection": c},
	}
}

// ConnectionFrom reports whether ev is a status frame. No decoded event can pass
// for one: JSON never yields a Connection payload value.
func ConnectionFrom(ev event.Event) (Connection, bool) {
	c, ok := ev.Payload["connection"].(Connection)
	return c, ok && ev.Name == connectionName
}
