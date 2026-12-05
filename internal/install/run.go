package install

import (
	"errors"
	"fmt"

	"agentfirehose/internal/config"
)

// Adapters lists every adapter Run can install, in `firehose install` order.
var Adapters = []string{"claude-code", "claude-otel", "codex", "opencode", "antigravity"}

// ErrUnknownAdapter reports an adapter name Run does not know.
var ErrUnknownAdapter = errors.New("unknown adapter")

// Options are the caller-specific inputs to Run.
type Options struct {
	// Bin is the executable the installed hooks call back into.
	Bin string
	// DaemonAddr is the configured daemon address; empty means the default.
	DaemonAddr string
	// Environ is the process environment claude-otel checks for existing
	// telemetry settings.
	Environ []string
	// Replace and Forward are claude-otel's conflict modes.
	Replace, Forward bool
}

// Outcome is what Run wrote, for the caller to describe in its own words.
type Outcome struct {
	// Path is the OpenCode plugin file.
	Path string
	// Backup is the claude-otel settings backup, when one was made.
	Backup string
	// ForwardKept reports that claude-otel --forward kept an existing
	// collector receiving telemetry through Firehose.
	ForwardKept bool
}

// Run installs one adapter. It is the single dispatch behind both
// `firehose install` and the daemon's /install/{adapter} route.
func Run(home, adapter string, opts Options) (Outcome, error) {
	var out Outcome
	switch adapter {
	case "claude-code":
		return out, InstallClaudeCode(home, opts.Bin)
	case "claude-otel":
		addr := opts.DaemonAddr
		if addr == "" {
			addr = config.DefaultDaemonAddr
		}
		backup, err := InstallClaudeOTelWith(home, addr, opts.Environ, ClaudeOTelOptions{Replace: opts.Replace, Forward: opts.Forward})
		if err != nil {
			return out, err
		}
		out.Backup = backup
		if kept, err := LoadOTelForward(home); opts.Forward && err == nil && (kept.Logs != "" || kept.Metrics != "") {
			out.ForwardKept = true
		}
		return out, nil
	case "opencode":
		path, err := InstallOpenCode(home, opts.Bin)
		out.Path = path
		return out, err
	case "codex":
		return out, InstallCodex(home, opts.Bin)
	case "antigravity":
		return out, InstallAntigravity(home, opts.Bin)
	default:
		return out, fmt.Errorf("%w %q", ErrUnknownAdapter, adapter)
	}
}
