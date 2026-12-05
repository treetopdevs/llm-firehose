package cli

import (
	"errors"
	"fmt"
	"io"

	"agentfirehose/internal/config"
	"agentfirehose/internal/install"
)

const installUsage = "usage: firehose install <claude-code|claude-otel [--forward|--replace]|codex|opencode|antigravity>"

// Install runs `firehose install <adapter>` and prints what it did and what
// the user does next. bin is the executable the installed hooks call back
// into; environ is the process environment claude-otel checks.
func Install(cfg config.Config, home, bin string, environ, args []string, w io.Writer) error {
	var replace, forward bool
	if len(args) == 2 && args[0] == "claude-otel" {
		replace, forward = args[1] == "--replace", args[1] == "--forward"
	}
	if len(args) != 1 && !replace && !forward {
		return errors.New(installUsage)
	}
	out, err := install.Run(home, args[0], install.Options{
		Bin: bin, DaemonAddr: cfg.DaemonAddr, Environ: environ,
		Replace: replace, Forward: forward,
	})
	if errors.Is(err, install.ErrUnknownAdapter) {
		return fmt.Errorf("unknown adapter %q (want claude-code, claude-otel, codex, opencode, or antigravity)", args[0])
	}
	if err != nil {
		return err
	}
	switch args[0] {
	case "claude-code":
		fmt.Fprintln(w, "✓ hooks merged into ~/.claude/settings.json (backup: settings.json.bak)")
		fmt.Fprintln(w, "  restart running Claude Code sessions to pick them up")
	case "claude-otel":
		fmt.Fprintln(w, "✓ supplemental Claude OTLP/HTTP JSON enabled for the local daemon")
		if out.ForwardKept {
			fmt.Fprintln(w, "  your existing collector keeps receiving telemetry through Firehose (undo: firehose uninstall claude-otel)")
		}
		if out.Backup != "" {
			fmt.Fprintf(w, "  previous settings backed up to %s\n", out.Backup)
		}
		fmt.Fprintln(w, "  restart running Claude Code sessions to pick it up")
	case "opencode":
		fmt.Fprintf(w, "✓ plugin written to %s\n", out.Path)
		fmt.Fprintln(w, "  restart OpenCode to load it")
	case "codex":
		fmt.Fprintln(w, "✓ Codex hooks configured in ~/.codex/hooks.json (backup: hooks.json.bak)")
		fmt.Fprintln(w, "  open /hooks in Codex to review and trust them, then start a fresh task")
	case "antigravity":
		fmt.Fprintln(w, "✓ Antigravity hooks merged into ~/.gemini/config/hooks.json (backup: hooks.json.bak)")
		fmt.Fprintln(w, "  post-only events (PostToolUse, PostInvocation, Stop); start a fresh agy conversation")
	}
	return nil
}
