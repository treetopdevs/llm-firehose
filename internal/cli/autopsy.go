package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
)

// autopsyTimeout bounds the daemon request, which reads whole day files.
const autopsyTimeout = 2 * time.Minute

// autopsyRetryDelay is how long to wait before asking the daemon again about a
// session it does not know: several times the interval at which it indexes what
// one-shot writers append to recent days. Older days can take 10 seconds.
const autopsyRetryDelay = time.Second

const autopsyUsage = "usage: firehose autopsy [--source S] [--json] SESSION_ID"

// Autopsy prints one session's autopsy as Markdown, or as JSON with --json. A
// loopback daemon answers when it can; otherwise the spool is read here.
func Autopsy(cfg config.Config, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("autopsy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	source := fs.String("source", "", "source, when several share the session id")
	asJSON := fs.Bool("json", false, "print JSON instead of Markdown")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		return errors.New(autopsyUsage)
	}
	id := fs.Arg(0)
	report, answered, err := daemonAutopsy(cfg, id, *source)
	if !answered {
		fmt.Fprintln(stderr, "autopsy: reading the whole spool; this can take a while on a large history")
		report, err = capture.AutopsyOnce(context.Background(), cfg.SpoolDir, id, *source)
		if errors.Is(err, capture.ErrNotFound) {
			err = fmt.Errorf("no events for session %q", id)
		}
	}
	if err != nil {
		// The message can name captured sources.
		return errors.New(autopsyLine(err.Error()))
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	_, err = io.WriteString(stdout, autopsyMarkdown(report))
	return err
}

// daemonAutopsy asks the daemon. answered is false when the spool must be read
// instead: no loopback daemon, a transport or server error, a redirect, or a
// daemon that predates the route. The route's own 404 is an answer once it is
// repeated, so a mistyped id does not start a full scan.
func daemonAutopsy(cfg config.Config, id, source string) (report capture.Autopsy, answered bool, err error) {
	if !daemonRouteAllowed(cfg.DaemonAddr) {
		return report, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), autopsyTimeout)
	defer cancel()
	daemon := client.New("http://" + cfg.DaemonAddr)
	raw, err := daemon.Autopsy(ctx, id, source)
	var status *client.HTTPError
	if errors.As(err, &status) && unknownSession(status) {
		time.Sleep(autopsyRetryDelay)
		raw, err = daemon.Autopsy(ctx, id, source)
	}
	switch {
	case err == nil:
		return report, true, json.Unmarshal(raw, &report)
	case !errors.As(err, &status), status.StatusCode >= http.StatusInternalServerError,
		status.StatusCode >= http.StatusMultipleChoices && status.StatusCode < http.StatusBadRequest,
		status.StatusCode == http.StatusNotFound && !unknownSession(status):
		return report, false, nil
	}
	if unknownSession(status) {
		return report, true, errors.New(status.Body + "; if it was written just now, try again in 10 seconds")
	}
	return report, true, errors.New(status.Body)
}

// unknownSession reports whether the autopsy route itself answered that it has
// no such session, as opposed to a daemon without the route.
func unknownSession(status *client.HTTPError) bool {
	return status.StatusCode == http.StatusNotFound && strings.HasPrefix(status.Body, "no events for session")
}

var autopsyEscapes = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)?|\x1b.")

// autopsyLine makes captured text safe to print: no terminal escapes, control
// or format characters, and one line, so it cannot forge a heading.
func autopsyLine(s string) string {
	s = autopsyEscapes.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func autopsyMarkdown(a capture.Autopsy) string {
	var b strings.Builder
	line := func(format string, args ...any) {
		for i, arg := range args {
			if s, ok := arg.(string); ok {
				args[i] = autopsyLine(s)
			}
		}
		fmt.Fprintf(&b, format+"\n", args...)
	}
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05Z") }

	turns := a.Turns
	if a.Outside != nil {
		turns = append(append([]capture.AutopsyTurn{}, turns...), *a.Outside)
	}
	label := func(t capture.AutopsyTurn) string {
		if t.Index == 0 {
			return "Unassigned"
		}
		return "Turn " + strconv.Itoa(t.Index)
	}

	line("# Session autopsy")
	line("")
	line("- Session: %s", a.SessionID)
	if a.Title != "" {
		line("- Title: %s", a.Title)
	}
	line("- Source: %s", strings.Join(a.Sources, ", "))
	line("- Captured: %s to %s, %d events, turn grouping: %s", stamp(a.FirstTime), stamp(a.LastTime), a.Events, a.Grouping)

	line("\n## What could not be captured\n")
	for _, u := range a.Unknowns {
		if u.Count > 0 {
			line("- %s: %d (%s)", u.Detail, u.Count, u.Code)
		} else {
			line("- %s (%s)", u.Detail, u.Code)
		}
	}

	line("\n## Asked\n")
	text := func(prefix string, t capture.AutopsyText) {
		switch {
		case t.Text == "":
			line("- %s: %s", prefix, strings.ReplaceAll(t.Status, "_", " "))
		case t.Status == "captured":
			line("- %s: %s", prefix, t.Text)
		default:
			line("- %s (%s): %s", prefix, t.Status, t.Text)
		}
	}
	asked := 0
	for _, turn := range turns {
		for _, t := range turn.Asked {
			asked++
			text(label(turn), t)
		}
	}
	if asked == 0 {
		line("No prompt record was captured.")
	}

	line("\n## Turns")
	for _, turn := range turns {
		line("\n### %s (%s)\n", label(turn), strings.ReplaceAll(turn.State, "_", " "))
		line("- %s to %s, %d events", stamp(turn.FirstTime), stamp(turn.LastTime), turn.Events)
		if turn.ID != "" {
			line("- %s: %s", turn.IDField, turn.ID)
		}
		if turn.Bracketed > 0 {
			line("- %d events placed by file order", turn.Bracketed)
		}
		if turn.Reply != nil {
			text("Reply", *turn.Reply)
		}
		for _, tool := range turn.Tools {
			line("- Tool %s: calls %d, failed %d, no result %d", tool.Name, tool.Calls, tool.Failed, tool.NoResult)
		}
		for _, step := range turn.Steps {
			if step.Outcome == "" {
				line("- %s %s: %s", stamp(step.Time), step.Category, step.Summary)
				continue
			}
			line("- %s %s [%s]: %s", stamp(step.Time), step.Category, strings.ReplaceAll(step.Outcome, "_", " "), step.Summary)
		}
		if turn.Omitted > 0 {
			line("- %d more steps are not listed", turn.Omitted)
		}
	}

	line("\n## Files\n")
	line("Paths file tools touched, which can include reads. Not a diff.\n")
	for _, f := range a.Files {
		if len(f.Turns) == 0 {
			line("- %s: calls %d, failed %d", f.Path, f.Calls, f.Failed)
			continue
		}
		line("- %s: calls %d, failed %d, turns %s", f.Path, f.Calls, f.Failed, autopsyTurns(f.Turns))
	}
	if len(a.Files) == 0 {
		line("No file path was captured.")
	}

	line("\n## Errors\n")
	for _, e := range a.Errors {
		if len(e.Turns) == 0 {
			line("- %dx: %s", e.Count, e.Summary)
			continue
		}
		line("- %dx in turns %s: %s", e.Count, autopsyTurns(e.Turns), e.Summary)
	}
	if len(a.Errors) == 0 {
		line("No error record was captured.")
	}
	heading := false
	for _, turn := range turns {
		for _, tool := range turn.Tools {
			if tool.Failed == 0 {
				continue
			}
			if !heading {
				heading = true
				line("\nFailures, not established as the same error:\n")
			}
			line("- %s, %s: %d", label(turn), tool.Name, tool.Failed)
		}
	}

	line("\n## End\n")
	line("- %s", strings.ReplaceAll(a.End.State, "_", " "))
	if a.End.Name != "" {
		line("- Last event: %s %s: %s", stamp(a.End.Time), a.End.Name, a.End.Summary)
	}
	line("- Calls without a result: %d", a.End.OpenCalls)

	line("\n---\n")
	line("Built from captured events only. A call marked ended has a captured result, which does not say the command worked. " +
		"Titles and step and error text are stored summaries, which no privacy mode redacts; " +
		"Codex summaries can carry command text and message excerpts.")
	return b.String()
}

func autopsyTurns(turns []int) string {
	parts := make([]string, len(turns))
	for i, n := range turns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}
