package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `firehose install` output is pinned per adapter so the shared installer
// dispatch cannot drift the CLI's wording.
func TestInstallPrintsAdapterGuidance(t *testing.T) {
	home := t.TempDir()
	cfg := testConfig(t)
	opencodePath := filepath.Join(home, ".config", "opencode", "plugin", "agent-firehose.js")
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"claude-code"}, "✓ hooks merged into ~/.claude/settings.json (backup: settings.json.bak)\n  restart running Claude Code sessions to pick them up\n"},
		{[]string{"claude-otel"}, "✓ supplemental Claude OTLP/HTTP JSON enabled for the local daemon\n  restart running Claude Code sessions to pick it up\n"},
		{[]string{"opencode"}, "✓ plugin written to " + opencodePath + "\n  restart OpenCode to load it\n"},
		{[]string{"codex"}, "✓ Codex hooks configured in ~/.codex/hooks.json (backup: hooks.json.bak)\n  open /hooks in Codex to review and trust them, then start a fresh task\n"},
		{[]string{"antigravity"}, "✓ Antigravity hooks merged into ~/.gemini/config/hooks.json (backup: hooks.json.bak)\n  post-only events (PostToolUse, PostInvocation, Stop); start a fresh agy conversation\n"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		if err := Install(cfg, home, "firehose", []string{}, c.args, &out); err != nil {
			t.Fatalf("Install %v: %v", c.args, err)
		}
		if out.String() != c.want {
			t.Errorf("Install %v printed %q, want %q", c.args, out.String(), c.want)
		}
	}
}

func TestInstallErrorsKeepTheirWording(t *testing.T) {
	cfg := testConfig(t)
	usage := "usage: firehose install <claude-code|claude-otel [--forward|--replace]|codex|opencode|antigravity>"
	cases := []struct {
		args []string
		want string
	}{
		{nil, usage},
		{[]string{"codex", "--forward"}, usage},
		{[]string{"emacs"}, `unknown adapter "emacs" (want claude-code, claude-otel, codex, opencode, or antigravity)`},
	}
	for _, c := range cases {
		var out bytes.Buffer
		err := Install(cfg, t.TempDir(), "firehose", []string{}, c.args, &out)
		if err == nil || err.Error() != c.want {
			t.Errorf("Install %v err = %v, want %q", c.args, err, c.want)
		}
		if out.Len() != 0 {
			t.Errorf("Install %v printed %q on error", c.args, out.String())
		}
	}
}

func TestInstallClaudeOTelForwardPrintsKeptCollectorAndBackup(t *testing.T) {
	home := t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:1738","OTEL_EXPORTER_OTLP_PROTOCOL":"http/json","OTEL_LOGS_EXPORTER":"otlp","OTEL_METRICS_EXPORTER":"otlp"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Install(testConfig(t), home, "firehose", []string{"PATH=/usr/bin"}, []string{"claude-otel", "--forward"}, &out); err != nil {
		t.Fatalf("Install --forward: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 ||
		lines[0] != "✓ supplemental Claude OTLP/HTTP JSON enabled for the local daemon" ||
		lines[1] != "  your existing collector keeps receiving telemetry through Firehose (undo: firehose uninstall claude-otel)" ||
		!strings.HasPrefix(lines[2], "  previous settings backed up to "+filepath.Join(home, ".claude")) ||
		lines[3] != "  restart running Claude Code sessions to pick it up" {
		t.Fatalf("Install --forward printed %q", out.String())
	}
}
