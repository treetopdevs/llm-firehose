// Package cli implements the firehose subcommands (emit, ingest, export,
// install, doctor) as testable functions; cmd/firehose only parses flags.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"time"

	"agentfirehose/internal/adapters/codexhook"
	"agentfirehose/internal/adapters/generic"
	"agentfirehose/internal/adapters/push"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

// maxDaemonEmitBytes mirrors the daemon's POST /emit body limit. The daemon
// package imports this one, so the value cannot be shared; a test holds the two
// together.
const maxDaemonEmitBytes = 1 << 20

// Emit reads one raw payload from r and hands it to the running daemon so the
// engine owns all spool writes. When no daemon is reachable it falls back to
// appending locally, so capture never depends on the daemon being up.
func Emit(cfg config.Config, source string, r io.Reader) error {
	return EmitNamed(cfg, source, "", r)
}

// EmitNamed is Emit carrying an explicit native event name for sources whose
// payloads do not name their own event (Antigravity hook payloads carry no
// event-name field). Other sources ignore eventName.
func EmitNamed(cfg config.Config, source, eventName string, r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	// One random id for this hook call. The daemon can finish its write after
	// the client has given up, and readers collapse the two records by id. Not
	// a content hash: ids are never redacted.
	id := event.NewID()
	switch {
	case !daemonRouteAllowed(cfg.DaemonAddr):
	case len(raw) > maxDaemonEmitBytes:
		// The daemon would refuse this body, so write it here. It may be
		// running a stricter privacy mode than config.json.
		if live, err := client.New("http://" + cfg.DaemonAddr).Config(context.Background()); err == nil {
			cfg.PrivacyMode = stricterMode(cfg.PrivacyMode, live.PrivacyMode)
		}
	default:
		err := client.New("http://"+cfg.DaemonAddr).EmitAs(context.Background(), source, eventName, id, bytes.NewReader(raw))
		var transport *url.Error
		var response *client.HTTPError
		if err == nil {
			return nil
		}
		if !errors.As(err, &transport) && !(errors.As(err, &response) && response.StatusCode >= 500) {
			return err // daemon parse/validation rejections never trigger a second write
		}
	}
	return emitLocal(cfg, source, eventName, id, raw)
}

// stricterMode returns the mode that keeps less, or configured when reported is
// not a mode. Any local process can hold the daemon's port, so its answer never
// loosens privacy, and its spool directory is not used at all.
func stricterMode(configured, reported string) string {
	switch privacy.Mode(reported) {
	case privacy.ModeMinimal:
		return reported
	case privacy.ModeBalanced:
		if privacy.Mode(configured) == privacy.ModeFull {
			return reported
		}
	}
	return configured
}

// daemonRouteAllowed reports whether the configured daemon address may
// receive raw pre-redaction payloads. Only loopback qualifies: the daemon
// speaks unauthenticated cleartext HTTP, so a remote daemon_addr — however it
// got into config.json — must never see hook payloads. Rejected addresses
// fall back to direct local spool writes, so capture is preserved.
func daemonRouteAllowed(addr string) bool {
	if addr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// EmitLocalNamed normalizes one raw payload for source (with the explicit
// native event name required by sources whose payloads carry none, see
// EmitNamed) and records it through One-shot Admission under the configured
// privacy mode. A payload the adapter deliberately skips is
// not an error. It is EmitNamed's fallback when no loopback daemon accepts
// the payload; everything else should call Emit or EmitNamed.
func EmitLocalNamed(cfg config.Config, source, eventName string, raw []byte) error {
	return emitLocal(cfg, source, eventName, "", raw)
}

var errEmitSubstituted = errors.New("record exceeded 8 MiB. Firehose stored a warning instead. Keep the original input")

func emitLocal(cfg config.Config, source, eventName, id string, raw []byte) error {
	ev, err := push.ParseAs(source, eventName, id, raw)
	if err != nil {
		return err
	}
	if ev == nil {
		return nil
	}
	result, err := capture.AdmitOnceWithResult(context.Background(), capture.OneShotOptions{
		SpoolDir: cfg.SpoolDir,
		Policy:   cfg.Mode(),
	}, *ev)
	if result.Substituted {
		return errEmitSubstituted
	}
	return err
}

// HookForward captures a hook observation without ever influencing the agent
// session. It always writes the neutral hook response and returns success,
// even when parsing, daemon delivery, or fallback persistence fails.
// eventName is required for sources whose payloads carry no event-name field
// (antigravity) and ignored by every other source.
func HookForward(cfg config.Config, source, eventName string, r io.Reader, w io.Writer) error {
	if err := EmitNamed(cfg, source, eventName, r); err != nil {
		// Avoid a second warning when capture already committed one.
		var response *client.HTTPError
		if !errors.Is(err, errEmitSubstituted) && !(errors.As(err, &response) && response.Substituted) {
			reportHookCaptureError(cfg, source, err)
		}
	}
	_, _ = io.WriteString(w, "{}\n")
	return nil
}

// RunHookForwardCommand parses the shared hook command and keeps every
// failure—including invalid flags, config errors, and malformed payloads—
// observational. Both distributed binaries use this exact entrypoint.
func RunHookForwardCommand(home string, args []string, r io.Reader, w io.Writer) {
	if home == "" {
		_, _ = io.WriteString(w, "{}\n")
		return
	}
	fs := flag.NewFlagSet("hook-forward", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("source", codexhook.Source, "source adapter")
	eventName := fs.String("event", "", "native hook event name (required for --source antigravity, ignored otherwise)")
	flagErr := fs.Parse(args)
	cfg, configErr := config.Load(home)
	if configErr != nil {
		// A malformed config still returns safe path defaults. Avoid routing
		// through an address we could not successfully load and persist both
		// the warning and hook locally instead.
		cfg.DaemonAddr = ""
		reportHookCaptureError(cfg, *source, fmt.Errorf("load config: %w", configErr))
	}
	if flagErr != nil {
		// Do not normalize with the default --source (codex-hook): an unknown
		// flag left the source unset by the caller, so treating the payload as
		// Codex would invent the wrong adapter mapping. Record the warning and
		// return the neutral hook response without forwarding.
		reportHookCaptureError(cfg, *source, fmt.Errorf("hook flags: %w", flagErr))
		_, _ = io.WriteString(w, "{}\n")
		return
	}
	// A missing --event for antigravity fails inside Parse and is captured as
	// a safe hook_capture_error warning; the neutral "{}" is still written.
	_ = HookForward(cfg, *source, *eventName, r, w)
}

func reportHookCaptureError(cfg config.Config, source string, captureErr error) {
	ev := event.Event{
		ID:       event.NewID(),
		Time:     time.Now().UTC(),
		Source:   "firehose",
		Category: event.CategoryMeta,
		Name:     "hook_capture_error",
		Severity: event.SeverityWarn,
		Summary:  source + " adapter hook capture warning",
		Payload: map[string]any{
			"adapter_source": source,
			"status":         "error",
			"error":          captureErr.Error(),
		},
	}
	_, _ = capture.AdmitOnce(context.Background(), capture.OneShotOptions{
		SpoolDir: cfg.SpoolDir,
		Policy:   cfg.Mode(),
	}, ev)
}

// Ingest records NDJSON lines from r through One-shot Admission, returning
// how many events were recorded. A line holding a valid envelope passes through and any
// other JSON object is wrapped as a generic meta event; a line that is not
// JSON at all is skipped and not counted. Oversized records replaced with
// warnings are excluded from the count and reported after the stream ends.
func Ingest(cfg config.Config, r io.Reader) (int, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var n, lineNumber, substituted, first int
	finish := func(err error) (int, error) {
		if substituted == 0 {
			return n, err
		}
		report := fmt.Errorf("incomplete import (%d recorded, %d oversized, first at line %d). Firehose stored warnings in place of oversized records. Keep the original input", n, substituted, first)
		return n, errors.Join(report, err)
	}
	for sc.Scan() {
		lineNumber++
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		ev, err := generic.Parse(line)
		if err != nil {
			continue
		}
		result, err := capture.AdmitOnceWithResult(context.Background(), capture.OneShotOptions{
			SpoolDir: cfg.SpoolDir,
			Policy:   cfg.Mode(),
		}, ev)
		if err != nil {
			return finish(err)
		}
		if result.Substituted {
			if substituted == 0 {
				first = lineNumber
			}
			substituted++
			continue
		}
		n++
	}
	return finish(sc.Err())
}

// Export writes all spooled events to w as NDJSON, returning the count.
func Export(cfg config.Config, w io.Writer) (int, error) {
	return capture.ExportOnce(cfg.SpoolDir, w)
}
