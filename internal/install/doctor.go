package install

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"agentfirehose/internal/adapters/antigravity"
	"agentfirehose/internal/adapters/claudecode"
	"agentfirehose/internal/adapters/claudeotel"
	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/adapters/opencode"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/capturemeta"
	"agentfirehose/internal/config"
)

// Check is one doctor validation result.
type Check struct {
	Name            string `json:"name"`
	OK              bool   `json:"ok"`
	Detail          string `json:"detail"`
	Transport       string `json:"transport,omitempty"`
	Fidelity        string `json:"fidelity,omitempty"`
	SupportedEvents int    `json:"supported_events,omitempty"`
	FilteredEvents  int    `json:"filtered_events,omitempty"`
}

// Doctor validates that capture paths are wired correctly.
func Doctor(cfg config.Config, home string) []Check {
	var checks []Check

	// spool writable
	err := os.MkdirAll(cfg.SpoolDir, 0o700)
	if err == nil {
		probe := filepath.Join(cfg.SpoolDir, ".doctor-probe")
		err = os.WriteFile(probe, []byte("ok"), 0o644)
		os.Remove(probe)
	}
	checks = append(checks, Check{
		Name: "spool writable", OK: err == nil,
		Detail: detailOr(err, cfg.SpoolDir),
	})

	// privacy mode valid
	_, perr := parseMode(cfg.PrivacyMode)
	checks = append(checks, Check{
		Name: "privacy mode", OK: perr == nil,
		Detail: detailOr(perr, cfg.PrivacyMode),
	})

	// claude-code hooks present
	hookOK := ClaudeHooksConfigured(home)
	checks = append(checks, Check{
		Name: "claude-code hooks", OK: hookOK,
		Detail:          pick(hookOK, "wired in ~/.claude/settings.json", "run: firehose install claude-code"),
		Transport:       "hook",
		Fidelity:        string(capturemeta.SupportedInBandHook),
		SupportedEvents: len(claudecode.Manifest.Mapped),
		FilteredEvents:  len(claudecode.Manifest.Filtered),
	})

	otelAddr := cfg.DaemonAddr
	if otelAddr == "" {
		otelAddr = config.DefaultDaemonAddr
	}
	otelOK := ClaudeOTelConfigured(home, otelAddr)
	checks = append(checks, Check{
		Name:            "claude-code otel",
		OK:              otelOK,
		Detail:          pick(otelOK, "supplemental local OTLP/HTTP JSON enabled"+forwardDetail(home), "optional: firehose install claude-otel"),
		Transport:       claudeotel.Transport,
		Fidelity:        string(claudeotel.Manifest.Fidelity),
		SupportedEvents: len(claudeotel.Manifest.Mapped),
		FilteredEvents:  len(claudeotel.Manifest.Filtered),
	})

	checks = append(checks, codexHooksCheck(cfg, home, time.Now()))

	// antigravity hooks present (the three installed post-only events of the
	// five mapped families; pre-events stay uninstalled by design)
	agOK := AntigravityHooksConfigured(home)
	checks = append(checks, Check{
		Name:            "antigravity hooks",
		OK:              agOK,
		Detail:          pick(agOK, "configured in ~/.gemini/config/hooks.json (post-only events)", "run: firehose install antigravity"),
		Transport:       antigravity.Manifest.Transport,
		Fidelity:        string(antigravity.Manifest.Fidelity),
		SupportedEvents: len(antigravity.Manifest.Mapped),
		FilteredEvents:  len(antigravity.Manifest.Filtered),
	})

	// opencode plugin present
	pluginPath := filepath.Join(home, ".config", "opencode", "plugin", opencode.PluginFileName)
	_, operr := os.Stat(pluginPath)
	checks = append(checks, Check{
		Name: "opencode plugin", OK: operr == nil,
		Detail:          pick(operr == nil, pluginPath, "run: firehose install opencode"),
		Transport:       "plugin",
		Fidelity:        string(capturemeta.SupportedPassiveStream),
		SupportedEvents: len(opencode.Manifest.Mapped),
		FilteredEvents:  len(opencode.Manifest.Filtered),
	})

	// Rollout tailing is independent of hooks and remains the assistant-message
	// transport.
	_, cerr := os.Stat(cfg.CodexDir)
	checks = append(checks, Check{
		Name:            "codex sessions",
		OK:              cerr == nil,
		Detail:          pick(cerr == nil, cfg.CodexDir, "no Codex session directory found (start Codex once)"),
		Transport:       "durable-jsonl",
		Fidelity:        string(capturemeta.PassiveInternalFile),
		SupportedEvents: len(codex.DurableManifest.Mapped),
		FilteredEvents:  len(codex.DurableManifest.Filtered),
	})

	return checks
}

// codexHookWindow is how long Codex may run without a hook event before doctor
// says so. codexHookSettle leaves a session that just began time to send one.
const (
	codexHookWindow = 24 * time.Hour
	codexHookSettle = time.Minute
	codexHookScan   = 5 * time.Second
)

// codexHooksCheck reports whether Codex hooks are configured and, when Codex
// has been used since, whether they run. Session files keep arriving when hooks
// stop, so nothing else shows the loss.
func codexHooksCheck(cfg config.Config, home string, now time.Time) Check {
	c := Check{
		Name:            "codex hooks",
		OK:              CodexHooksConfigured(home),
		Transport:       "hook",
		Fidelity:        string(capturemeta.SupportedInBandHook),
		SupportedEvents: len(CodexHookEvents),
	}
	if !c.OK {
		c.Detail = "run: firehose install codex"
		return c
	}
	c.Detail = "configured in ~/.codex/hooks.json; review trust in Codex /hooks"

	// A session that began before the hooks were installed never had them.
	since := now.Add(-codexHookWindow)
	after := since
	if info, err := os.Stat(filepath.Join(home, ".codex", "hooks.json")); err == nil && info.ModTime().After(after) {
		after = info.ModTime()
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexHookScan)
	defer cancel()
	seen, err := capture.CodexHooksOnce(ctx, cfg.SpoolDir, CodexHookEvents, since, after, now, codexHookSettle)
	switch {
	case err != nil:
		c.Detail += "; could not check whether they run"
	case !seen.HookSeen && seen.SessionsStarted > 0:
		c.OK = false
		c.Detail = fmt.Sprintf("configured, but no hook event in the last 24 h while %d Codex %s started; open /hooks in Codex and check that the Firehose hooks are trusted",
			seen.SessionsStarted, pick(seen.SessionsStarted == 1, "session", "sessions"))
	}
	return c
}

func parseMode(s string) (string, error) {
	switch s {
	case "minimal", "balanced", "full":
		return s, nil
	}
	return "", fmt.Errorf("invalid privacy mode %q", s)
}

func detailOr(err error, ok string) string {
	if err != nil {
		return err.Error()
	}
	return ok
}

func pick(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

// forwardDetail describes a configured collector relay and whether it answers.
func forwardDetail(home string) string {
	targets, err := LoadOTelForward(home)
	if err != nil || (targets.Logs == "" && targets.Metrics == "") {
		return ""
	}
	target := targets.Logs
	if target == "" {
		target = targets.Metrics
	}
	state := "reachable"
	if u, err := url.Parse(target); err != nil || u.Host == "" {
		state = "invalid target"
	} else {
		host := u.Host
		if u.Port() == "" {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
		conn, err := net.DialTimeout("tcp", host, 300*time.Millisecond)
		if err != nil {
			state = "NOT reachable"
		} else {
			conn.Close()
		}
	}
	return "; forwarding to " + redactURL(target) + " (" + state + ")"
}
