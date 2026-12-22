// Package privacy applies capture-mode redaction to events before they are
// persisted or displayed.
package privacy

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"unicode/utf8"

	"agentfirehose/internal/event"
)

// Mode controls how much captured content is retained.
type Mode string

const (
	// ModeMinimal keeps metadata only: payload values become {sha256, len} digests.
	ModeMinimal Mode = "minimal"
	// ModeBalanced keeps bounded excerpts: string payload values truncated, raw dropped.
	ModeBalanced Mode = "balanced"
	// ModeFull keeps everything including raw source payloads.
	ModeFull Mode = "full"
)

const balancedMaxRunes = 240

// ParseMode converts a config string into a Mode.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case ModeMinimal, ModeBalanced, ModeFull:
		return Mode(s), nil
	}
	return "", fmt.Errorf("privacy: unknown mode %q (want minimal, balanced, or full)", s)
}

// Redact returns a copy of ev with content reduced according to mode.
// The input event is never mutated.
func Redact(ev event.Event, mode Mode) event.Event {
	// Only minimal reads the adapter's content-free line, and a Captured Event
	// never carries it, so it matches the same event read back from the spool.
	if mode == ModeMinimal && ev.MinimalSummary != "" {
		ev.Summary = ev.MinimalSummary
	}
	ev.MinimalSummary = ""
	if mode == ModeFull {
		return ev
	}
	out := ev
	out.Raw = ""
	out.Payload = make(map[string]any, len(ev.Payload))
	for k, v := range ev.Payload {
		switch mode {
		case ModeBalanced:
			out.Payload[k] = truncateValue(v)
		case ModeMinimal:
			out.Payload[k] = digestValue(v)
		}
	}
	// Path-valued identity must not persist absolute filesystem locations
	// outside full mode; digests keep correlation without leaking CWD paths.
	out.CWD = digestPath(out.CWD)
	out.RepoID = digestPath(out.RepoID)
	out.WorktreeID = digestPath(out.WorktreeID)
	out.JJRepoID = digestPath(out.JJRepoID)
	out.JJWorkspaceID = digestPath(out.JJWorkspaceID)
	// The alias stays readable in balanced mode, because digesting it would
	// remove the only thing it is for. A truncated prefix would match the wrong
	// paths, so one over the limit is dropped. Minimal mode has no readable paths
	// to match it against.
	if mode == ModeMinimal || utf8.RuneCountInString(out.RootAlias) > balancedMaxRunes {
		out.RootAlias = ""
	}
	return out
}

// HashIdentity is the SHA-256 hex digest Capture stores for a path-valued
// identity outside full mode. It hashes every input, including "", because
// workspace-graph and worktree identities have always done so.
func HashIdentity(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Identity returns a path-valued identity as Capture stores it under mode m:
// raw in full mode, HashIdentity otherwise. Graph and worktree IDs must use this
// so they keep matching the identities on Captured Events.
func Identity(s string, m Mode) string {
	if m == ModeFull {
		return s
	}
	return HashIdentity(s)
}

// ModeOrDefault parses s, returning ModeBalanced (the default mode) when s is
// empty or unknown. Use it where a stored config value must not stop a host;
// validate user input with ParseMode instead.
func ModeOrDefault(s string) Mode {
	if m, err := ParseMode(s); err == nil {
		return m
	}
	return ModeBalanced
}

func digestPath(s string) string {
	if s == "" {
		return ""
	}
	return HashIdentity(s)
}

func truncateValue(v any) any {
	switch value := v.(type) {
	case string:
		r := []rune(value)
		if len(r) <= balancedMaxRunes {
			return value
		}
		return string(r[:balancedMaxRunes]) + "…"
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, nested := range value {
			out[key] = truncateValue(nested)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, nested := range value {
			out[i] = truncateValue(nested)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(value))
		for key, nested := range value {
			out[key] = truncateValue(nested).(string)
		}
		return out
	case []string:
		out := make([]string, len(value))
		for i, nested := range value {
			out[i] = truncateValue(nested).(string)
		}
		return out
	default:
		return v
	}
}

func digestValue(v any) any {
	s := fmt.Sprintf("%v", v)
	sum := sha256.Sum256([]byte(s))
	return map[string]any{
		"sha256": hex.EncodeToString(sum[:]),
		"len":    len(s),
	}
}
