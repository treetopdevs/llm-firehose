package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/workspacegraph"
)

const blameUsage = "usage: firehose blame [--json] PATH[:LINE[-LINE]]"

var blameTarget = regexp.MustCompile(`^(.+?):([0-9]{1,9})(?:-([0-9]{1,9}))?$`)

// blamePasteable matches a word that a shell and autopsy both take literally.
var blamePasteable = regexp.MustCompile(`^[A-Za-z0-9][\w.:-]*$`)

// blameReport is what --json prints. Its shape is not a frozen contract.
type blameReport struct {
	Path        string        `json:"path"`
	Commits     []blameCommit `json:"commits"`
	Uncommitted [][2]int      `json:"uncommitted"` // line ranges
}

type blameCommit struct {
	capture.BlameLink
	AuthorTime time.Time `json:"author_time"`
	Subject    string    `json:"subject"`
	Path       string    `json:"path"`
	Lines      [][2]int  `json:"lines"`
}

// Blame says which captured session committed lines of a file. It always reads
// the spool itself: only the days around each commit are needed.
func Blame(cfg config.Config, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("blame", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON (unstable shape)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		return errors.New(blameUsage)
	}
	path, first, last, err := blameArg(fs.Arg(0))
	if err != nil {
		return err
	}
	ctx := context.Background()
	repo, lines, err := workspacegraph.BlameFile(ctx, path, first, last)
	if err != nil {
		return errors.New(autopsyLine(err.Error()))
	}

	report := blameReport{Path: path, Commits: []blameCommit{}, Uncommitted: [][2]int{}}
	at := map[string]int{}
	var ask []capture.BlameCommit
	for _, l := range lines {
		if l.SHA == "" {
			report.Uncommitted = blameExtend(report.Uncommitted, l.Line)
			continue
		}
		i, ok := at[l.SHA]
		if !ok {
			i = len(ask)
			at[l.SHA] = i
			ask = append(ask, capture.BlameCommit{SHA: l.SHA, AuthorTime: l.AuthorTime, Subject: l.Subject, Path: l.Path})
			report.Commits = append(report.Commits, blameCommit{AuthorTime: l.AuthorTime, Subject: l.Subject, Path: l.Path})
		}
		report.Commits[i].Lines = blameExtend(report.Commits[i].Lines, l.Line)
	}
	if len(ask) > 0 {
		links, err := capture.BlameOnce(ctx, cfg.SpoolDir, repo, ask, func(done, total int) {
			if total > 2 && done%5 == 0 {
				fmt.Fprintf(stderr, "blame: reading captured day %d of %d\n", done+1, total)
			}
		})
		if err != nil {
			return errors.New(autopsyLine(err.Error()))
		}
		for i := range links {
			report.Commits[i].BlameLink = links[i]
		}
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	_, err = io.WriteString(stdout, blameText(report, first > 0))
	return err
}

// blameArg splits PATH[:LINE[-LINE]]. A file whose own name ends that way wins.
func blameArg(arg string) (path string, first, last int, err error) {
	m := blameTarget.FindStringSubmatch(arg)
	if m == nil {
		return arg, 0, 0, nil
	}
	if _, statErr := os.Lstat(arg); statErr == nil {
		return arg, 0, 0, nil
	}
	first, _ = strconv.Atoi(m[2])
	last = first
	if m[3] != "" {
		last, _ = strconv.Atoi(m[3])
	}
	if first < 1 || last < first {
		return "", 0, 0, errors.New("blame: lines count from 1, and a range runs forward")
	}
	return m[1], first, last, nil
}

func blameExtend(ranges [][2]int, line int) [][2]int {
	if n := len(ranges); n > 0 && ranges[n-1][1] == line-1 {
		ranges[n-1][1] = line
		return ranges
	}
	return append(ranges, [2]int{line, line})
}

func blameRanges(ranges [][2]int) string {
	parts := make([]string, 0, len(ranges))
	for _, r := range ranges {
		if r[0] == r[1] {
			parts = append(parts, strconv.Itoa(r[0]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", r[0], r[1]))
		}
	}
	return strings.Join(parts, ", ")
}

// blameWhy explains a link in words. It never says who wrote a line.
func blameWhy(l capture.BlameLink) string {
	switch l.Link {
	case "printed":
		return "certain: the session's command printed this commit"
	case "message":
		return "strong: the session ran a commit with this message at or just before that time"
	case "during":
		return "inferred from time alone: the session was running git when this commit was made"
	case "ambiguous":
		return "unclear: several sessions fit"
	}
	if l.Reason == "no_capture" {
		return "none: nothing was captured in this repository that day"
	}
	return "none: no captured git call fits this commit"
}

func blameText(r blameReport, detailed bool) string {
	var b strings.Builder
	row := func(label, text string) { fmt.Fprintf(&b, "  %-9s%s\n", label, autopsyLine(text)) }
	for _, c := range r.Commits {
		when := c.AuthorTime.UTC().Format("2006-01-02 15:04Z")
		if !detailed {
			who := "-"
			if len(c.Sessions) == 1 {
				who = c.Sessions[0].Source + " " + c.Sessions[0].SessionID
			}
			n := 0
			for _, l := range c.Lines {
				n += l[1] - l[0] + 1
			}
			fmt.Fprintf(&b, "%s  %s  %4d lines  %-9s  %s  %s\n", c.SHA[:10], when, n, c.Link, autopsyLine(who), autopsyLine(c.Subject))
			continue
		}
		fmt.Fprintf(&b, "%s  %s  %s\n", c.SHA[:10], when, autopsyLine(c.Subject))
		row("lines", blameRanges(c.Lines))
		row("link", blameWhy(c.BlameLink))
		if c.Unreadable > 0 {
			row("", fmt.Sprintf("%d unreadable records were skipped on the days read", c.Unreadable))
		}
		for _, s := range c.Sessions {
			row("session", s.Source+" "+s.SessionID)
			row("asked", blameAsked(s.Prompt))
			if s.FileTool {
				row("file", "a file tool in this session named this file before the commit")
			} else {
				row("file", "no file tool call on this file was captured before the commit")
			}
			if blamePasteable.MatchString(s.Source) && blamePasteable.MatchString(s.SessionID) {
				row("more", "firehose autopsy --source "+s.Source+" "+s.SessionID)
			}
		}
	}
	if len(r.Uncommitted) > 0 {
		fmt.Fprintf(&b, "not committed yet: %s\n", blameRanges(r.Uncommitted))
	}
	if slices.ContainsFunc(r.Commits, func(c blameCommit) bool { return len(c.Sessions) > 0 }) {
		b.WriteString("\nA linked session committed these lines. It may not have written them.\n")
	}
	return b.String()
}

const blamePromptRunes = 200

// blameAsked shows the prompt before the commit, which may only be "commit this".
func blameAsked(p *capture.AutopsyText) string {
	switch {
	case p == nil:
		return "no prompt was captured on the days read"
	case p.Text == "":
		return "the prompt before the commit was " + strings.ReplaceAll(p.Status, "_", " ")
	}
	text := []rune(autopsyLine(p.Text))
	if len(text) > blamePromptRunes {
		text = append(text[:blamePromptRunes-1], '…')
	}
	return "\"" + string(text) + "\" (prompt before the commit)"
}
