// Package event defines the normalized envelope every capture source is
// mapped into before display, persistence, or export.
package event

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// CurrentSchemaVersion is stamped into every event at spool-append time.
// Version 0 means a pre-versioning spool line; readers treat it as v1.
const CurrentSchemaVersion = 1

// Category classifies an event for display grouping and filtering.
type Category string

const (
	CategorySession    Category = "session"
	CategoryPrompt     Category = "prompt"
	CategoryMessage    Category = "message"
	CategoryTool       Category = "tool"
	CategoryFile       Category = "file"
	CategoryPermission Category = "permission"
	CategoryShell      Category = "shell"
	CategoryError      Category = "error"
	CategoryMeta       Category = "meta"
)

// Severity ranks how prominently an event should surface.
type Severity string

const (
	SeverityInfo   Severity = "info"
	SeverityNotice Severity = "notice"
	SeverityWarn   Severity = "warn"
	SeverityError  Severity = "error"
)

var validCategories = map[Category]bool{
	CategorySession: true, CategoryPrompt: true, CategoryMessage: true,
	CategoryTool: true, CategoryFile: true, CategoryPermission: true,
	CategoryShell: true, CategoryError: true, CategoryMeta: true,
}

var validSeverities = map[Severity]bool{
	SeverityInfo: true, SeverityNotice: true, SeverityWarn: true, SeverityError: true,
}

// Event is the common envelope for all agent activity.
type Event struct {
	SchemaVersion   int            `json:"schema_version,omitempty"`
	ID              string         `json:"id"`
	Time            time.Time      `json:"time"`
	SourceTime      *time.Time     `json:"source_time,omitempty"`  // source-supplied timestamp, when observable
	CaptureTime     *time.Time     `json:"capture_time,omitempty"` // when Firehose observed the event
	Source          string         `json:"source"`                 // agent family: claude-code, codex, opencode, generic, procwatch
	Agent           string         `json:"agent,omitempty"`        // specific agent/binary name
	SessionID       string         `json:"session_id,omitempty"`
	TraceID         string         `json:"trace_id,omitempty"`          // groups causally related events across sessions, when the source supplies one
	TurnID          string         `json:"turn_id,omitempty"`           // source-native turn identifier, when the source supplies one
	CallID          string         `json:"call_id,omitempty"`           // source-native tool/command correlation id, when the source supplies one (added additively within schema v1)
	UpstreamEventID string         `json:"upstream_event_id,omitempty"` // stable identifier assigned by the native source
	PromptID        string         `json:"prompt_id,omitempty"`         // source-native prompt or interaction identifier
	MessageID       string         `json:"message_id,omitempty"`        // source-native user or assistant message identifier
	ParentID        string         `json:"parent_id,omitempty"`         // source-native parent record, message, or session identifier
	RequestID       string         `json:"request_id,omitempty"`        // source-native model or API request identifier
	Sequence        *int64         `json:"sequence,omitempty"`          // native ordering value within the source's documented scope
	Transport       string         `json:"transport,omitempty"`         // capture transport used for this observation
	SourceVersion   string         `json:"source_version,omitempty"`    // upstream version actually supplied or observed
	Category        Category       `json:"category"`
	Name            string         `json:"name,omitempty"` // source-specific event name
	Severity        Severity       `json:"severity,omitempty"`
	Summary         string         `json:"summary,omitempty"`
	Repo            string         `json:"repo,omitempty"`
	CWD             string         `json:"cwd,omitempty"`
	RepoID          string         `json:"repo_id,omitempty"`         // canonical local Git common-directory path, when observable
	WorktreeID      string         `json:"worktree_id,omitempty"`     // canonical local Git worktree-root path, when observable
	JJRepoID        string         `json:"jj_repo_id,omitempty"`      // jj: + canonical shared JJ repo directory; separate from Git identity
	JJWorkspaceID   string         `json:"jj_workspace_id,omitempty"` // jj: + canonical containing JJ workspace root
	RootAlias       string         `json:"root_alias,omitempty"`      // workspace root as spelled through cwd, only when a symlink makes it differ from the canonical root
	Payload         map[string]any `json:"payload,omitempty"`
	Raw             string         `json:"raw,omitempty"` // original source payload, privacy mode permitting

	// MinimalSummary is the content-free line an adapter supplies when Summary
	// copies source content. Capture Policy stores it as Summary in minimal
	// mode. It is never serialized, so it is set only in the admitting process.
	MinimalSummary string `json:"-"`
}

// Validate reports whether the event has the minimum required shape.
func (e *Event) Validate() error {
	if e.Source == "" {
		return fmt.Errorf("event: source is required")
	}
	if e.Time.IsZero() {
		return fmt.Errorf("event: time is required")
	}
	if !validCategories[e.Category] {
		return fmt.Errorf("event: invalid category %q", e.Category)
	}
	if e.Severity != "" && !validSeverities[e.Severity] {
		return fmt.Errorf("event: invalid severity %q", e.Severity)
	}
	return nil
}

// NewID returns a random 16-byte hex identifier.
func NewID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ValidID reports whether id has the form NewID returns: 32 lowercase hex
// characters.
func ValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
