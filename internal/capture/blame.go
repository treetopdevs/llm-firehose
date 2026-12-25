package capture

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"agentfirehose/internal/capture/internal/projection"
	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
	"agentfirehose/internal/shellverbs"
	"agentfirehose/internal/workspace"
)

// BlameCommit is one Git commit to link to the session that made it.
type BlameCommit struct {
	SHA        string
	AuthorTime time.Time
	Subject    string // first line of its message
	Path       string // the blamed file as this commit names it, optional
}

// BlameLink says which captured session made a commit and how that is known.
type BlameLink struct {
	SHA        string         `json:"sha"`
	Link       string         `json:"link"`             // printed | message | during | ambiguous | none
	Reason     string         `json:"reason,omitempty"` // none only: no_capture | no_matching_call
	Sessions   []BlameSession `json:"sessions"`
	Unreadable int            `json:"unreadable,omitempty"` // records skipped on the days read
}

// BlameSession is a session whose captured Git call fits the commit.
type BlameSession struct {
	Source    string       `json:"source"`
	SessionID string       `json:"session_id"`
	EventID   string       `json:"event_id"` // an event of the call
	Prompt    *AutopsyText `json:"prompt,omitempty"`
	FileTool  bool         `json:"file_tool"` // a file tool named the path before the commit, on the days read
}

const (
	// blameMaxCall bounds a call that can vouch for a commit. A longer one
	// spans too many commits to say anything about one of them.
	blameMaxCall = 10 * time.Minute
	// blameSlack covers Git's whole-second times and hook start-up.
	blameSlack = time.Second
)

// blameVerb finds a Git subcommand that creates a commit with a new author time,
// and the rest of its line. rebase, cherry-pick and am keep the author time of the
// commit they copy, so they cannot vouch for one. Options may stand between git
// and the subcommand, and git may follow an escaped newline, because Codex exec
// scripts hold the command inside a string literal.
var blameVerb = regexp.MustCompile(`(?:^|[^\w-]|\\[nt])git(?:\s+-[cC]\s+(?:"[^"]*"|'[^']*'|[^\s"'])+|\s+--?[A-Za-z](?:"[^"]*"|'[^']*'|[^\s"'])*)*\s+(commit|merge|revert)((?:[^\w\n;&|-][^\n;&|]*)?)(?:[\n;&|]|$)`)

// blamePrinted finds the "[branch sha]" line git commit prints.
var blamePrinted = regexp.MustCompile(`\[[^\]\n]{1,200} ([0-9a-f]{7,64})\]`)

// blameMessage finds a literal message among the arguments of git commit: a -m
// value, a quoted here-document or an inline printf. It captures a -m value.
var blameMessage = regexp.MustCompile(`(?:^|\s)-[A-Za-z]*m\s*\\?(?:"([^"$\\` + "`" + `]{3,})|'([^'\\]{3,})|([\w.:/-]{3,}))|<<-?\s*\\?["']|<\(\s*printf\s+["']`)

// blameInline captures the first line of a message that git commit reads from a
// quoted here-document or an inline printf, through the -m or -F that starts the
// match's second half. The first group is what stands before that option. Each
// form must be complete: part of a message is evidence for another subject.
var blameInline = regexp.MustCompile(`^([^\n;&|]*?)\s(?:` +
	`(?:-[A-Za-z]*m|--message)[\s=]*\\?"\$\(\s*cat\s*` + blameHeredoc +
	`|(?:-[A-Za-z]*F|--file)[\s=]*(?:-[^\n;&|<]*|<\(\s*cat\s*)` + blameHeredoc +
	`|(?:-[A-Za-z]*F|--file)[\s=]*<\(\s*printf\s+(?:\\?["']%s(?:\\{1,2}n)?\\?["']\s+)?` +
	`(?:'([^'\\]*)(?:\\{1,2}n[^']*)?'|\\?"([^"\\$` + "`" + `]*)(?:\\{1,2}n[^"]*)?\\?")\s*\))`)

// blameHeredoc captures the first body line of a quoted here-document, whose
// newlines are real or, inside a string literal, escaped.
const blameHeredoc = `<<-?\s*\\?["'][^"'\n]+["'][^\n\\]*(?:\n([^\n]*)\n|\\n((?:[^\n\\]|\\[^n])*)\\n)`

// blameMessageOption finds an option that already gave git commit its subject.
var blameMessageOption = regexp.MustCompile(`(?:^|\s)(?:-[A-Za-z]*[mF]|--message|--file)`)

// blameShortSubject is the length below which a subject such as "wip" can sit in
// a command by accident, so it must equal a whole message or its first line.
const blameShortSubject = 12

type blameKey struct{ source, session string }

type blameCall struct {
	key        blameKey
	eventID    string
	start, end time.Time
	ended      bool
	command    string   // normalized text of a command that writes commits
	commits    bool     // it ran git commit with a new author time
	literal    bool     // every such commit has a literal message
	messages   []string // normalized literal -m values
	merges     bool
	reverts    bool
	printed    []string // abbreviated commits its output announced
	turn       string
	before     *AutopsyText // the session's latest prompt when the call began
}

// BlameOnce links commits of one repository, named by its Git common directory,
// to captured sessions. It reads only the day files around the commits, each
// once, and calls progress before each when it is not nil. Links are returned
// in the order of commits.
func BlameOnce(ctx context.Context, spoolDir, repoID string, commits []BlameCommit, progress func(done, total int)) ([]BlameLink, error) {
	if spoolDir == "" || repoID == "" {
		return nil, fmt.Errorf("capture: blame needs a spool directory and a repository")
	}
	fold := newBlameFold(repoID, commits)
	var filter spool.Prefilter
	if needles, ok := spool.IdentityNeedles([]string{repoID, privacy.HashIdentity(repoID)}); ok {
		filter = spool.Prefilter{needles}
	}
	daySet := map[string]bool{}
	for _, c := range commits {
		for _, day := range blameDays(c) {
			daySet[day] = true
		}
	}
	days := make([]string, 0, len(daySet))
	for day := range daySet {
		days = append(days, day)
	}
	slices.Sort(days)
	for i, day := range days {
		if progress != nil {
			progress(i, len(days))
		}
		err := spool.ScanDay(ctx, spoolDir, day, filter, func() { fold.gaps[day]++ }, func(ev event.Event) { fold.add(day, ev) })
		if err != nil {
			return nil, err
		}
	}
	links := make([]BlameLink, len(commits))
	for i, c := range commits {
		links[i] = fold.link(c)
	}
	return links, nil
}

// blameDays names the UTC day files that can hold a call spanning the commit.
func blameDays(c BlameCommit) []string {
	reach := blameMaxCall + blameSlack
	first := c.AuthorTime.Add(-reach).UTC().Format("2006-01-02")
	last := c.AuthorTime.Add(reach).UTC().Format("2006-01-02")
	if first == last {
		return []string{first}
	}
	return []string{first, last}
}

type blameTouch struct {
	key blameKey
	at  time.Time
}

type blameFold struct {
	repo, repoDigest string
	paths            map[string]bool
	gaps, events     map[string]int // by day
	calls            map[string]*blameCall
	order            []*blameCall
	turnPrompts      map[string]AutopsyText
	lastPrompt       map[blameKey]*AutopsyText
	touches          map[string][]blameTouch
	roots            map[string]bool // directory -> is a checkout of the repository
}

func newBlameFold(repoID string, commits []BlameCommit) *blameFold {
	f := &blameFold{
		repo: repoID, repoDigest: privacy.HashIdentity(repoID),
		paths: map[string]bool{}, gaps: map[string]int{}, events: map[string]int{},
		calls: map[string]*blameCall{}, turnPrompts: map[string]AutopsyText{},
		lastPrompt: map[blameKey]*AutopsyText{}, touches: map[string][]blameTouch{}, roots: map[string]bool{},
	}
	for _, c := range commits {
		if c.Path != "" {
			f.paths[c.Path] = true
		}
	}
	return f
}

func (f *blameFold) add(day string, ev event.Event) {
	if ev.RepoID != f.repo && ev.RepoID != f.repoDigest {
		return
	}
	f.events[day]++
	key := blameKey{ev.Source, ev.SessionID}
	turn := ""
	if ev.TurnID != "" {
		turn = ev.Source + "\x00" + ev.SessionID + "\x00t" + ev.TurnID
	} else if ev.PromptID != "" {
		turn = ev.Source + "\x00" + ev.SessionID + "\x00p" + ev.PromptID
	}
	// Newer Codex rollouts carry prompts as completed chat items.
	if ev.Category == event.CategoryPrompt || ev.Name == "item_completed" && ev.Payload["item_type"] == "UserMessage" {
		f.addPrompt(key, turn, ev)
		return
	}
	switch ev.Category {
	case event.CategoryFile:
		f.addTouch(key, ev)
	case event.CategoryTool, event.CategoryShell:
		f.addCall(key, turn, ev)
	}
}

func (f *blameFold) addPrompt(key blameKey, turn string, ev event.Event) {
	var value any
	if ev.Source == "claude-code" {
		value = autopsyRawField(ev, "prompt")
	}
	if value == nil {
		value = ev.Payload["message"]
	}
	if value == nil {
		value = ev.Payload["prompt"]
	}
	text := autopsyTextOf(ev, value).AutopsyText
	f.lastPrompt[key] = &text
	// One prompt can arrive from two feeds; keep the one that kept its text.
	if have, ok := f.turnPrompts[turn]; turn != "" && (!ok || have.Text == "") {
		f.turnPrompts[turn] = text
	}
}

func (f *blameFold) addCall(key blameKey, turn string, ev event.Event) {
	if ev.CallID == "" {
		return
	}
	id := key.source + "\x00" + key.session + "\x00" + ev.CallID
	call := f.calls[id]
	if call == nil {
		call = &blameCall{key: key, eventID: ev.ID, start: ev.Time, end: ev.Time, before: f.lastPrompt[key]}
		f.calls[id] = call
		f.order = append(f.order, call)
	}
	if turn != "" {
		call.turn = turn
	}
	if ev.Time.Before(call.start) {
		call.start = ev.Time
	}
	if ev.Time.After(call.end) {
		call.end = ev.Time
	}
	command, output := blameCommand(ev)
	if autopsyTerminal(ev) {
		call.ended = true
		// A lone result still says when its call began.
		if ms, ok := ev.Payload["duration_ms"].(float64); ok && ms > 0 {
			if start := ev.Time.Add(-time.Duration(ms) * time.Millisecond); start.Before(call.start) {
				call.start = start
			}
		}
		for _, m := range blamePrinted.FindAllStringSubmatch(output, -1) {
			call.printed = append(call.printed, m[1])
		}
	}
	if verbs := blameVerb.FindAllStringSubmatchIndex(command, -1); len(verbs) > 0 && call.command == "" {
		call.command, call.literal = blameWords(command), true
		for _, m := range verbs {
			verb, args := command[m[2]:m[3]], command[m[4]:m[5]]
			switch {
			case verb == "merge":
				call.merges = true
			case verb == "revert":
				call.reverts = true
			case !strings.Contains(args, "--no-edit"): // amends, or concludes a merge
				call.commits = true
				if v := blameInline.FindStringSubmatch(command[m[4]:]); v != nil && !blameMessageOption.MatchString(v[1]) {
					call.messages = append(call.messages, blameWords(strings.Join(v[2:], "")))
				}
				found := blameMessage.FindAllStringSubmatchIndex(args, -1)
				call.literal = call.literal && len(found) > 0
				for _, v := range found {
					for g := 2; g < len(v); g += 2 {
						if v[g] >= 0 && blameValueEnds(args[v[g]-1], args[v[g+1]:]) {
							call.messages = append(call.messages, blameWords(args[v[g]:v[g+1]]))
						}
					}
				}
			}
		}
	} else if slices.Contains(shellverbs.KindsFromSummary(ev.Summary), shellverbs.KindCommit) && command == "" {
		call.commits = true
	}
}

// blameValueEnds reports whether a -m value opened by the byte before it ends
// where rest begins, rather than at an escape, a variable or a cut-off line.
func blameValueEnds(open byte, rest string) bool {
	switch open {
	case '"':
		rest = strings.TrimPrefix(rest, `\`)
		if !strings.HasPrefix(rest, `"`) {
			return false
		}
		rest = rest[1:]
	case '\'':
		if !strings.HasPrefix(rest, "'") {
			return false
		}
		rest = rest[1:]
	}
	return rest == "" || strings.ContainsRune(" \t\r\n)\\\"'`", rune(rest[0]))
}

// names reports whether the call's command holds a normalized commit subject.
func (c *blameCall) names(subject string) bool {
	if len(subject) < blameShortSubject {
		return subject != "" && slices.Contains(c.messages, subject)
	}
	return strings.Contains(" "+c.command+" ", " "+subject+" ")
}

var blameEscapes = strings.NewReplacer(`\n`, " ", `\t`, " ")

// blameWords reduces text to its letters and digits, so quoting, escaping and
// wrapping cannot hide a commit subject inside a command.
func blameWords(s string) string {
	s = blameEscapes.Replace(s)
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// blameCommand returns the command text and result text an event holds. Only
// fields that carry a command are read: a description or an output that
// mentions git ran nothing.
func blameCommand(ev event.Event) (command, output string) {
	if ev.Source == "claude-code" {
		if !strings.Contains(ev.Raw, "git") {
			return "", ""
		}
		var hook struct {
			ToolName  string `json:"tool_name"`
			ToolInput struct {
				Command string `json:"command"`
			} `json:"tool_input"`
			ToolResponse json.RawMessage `json:"tool_response"`
		}
		if json.Unmarshal([]byte(ev.Raw), &hook) != nil || hook.ToolName != "Bash" {
			return "", ""
		}
		var response struct {
			Stdout string `json:"stdout"`
		}
		_ = json.Unmarshal(hook.ToolResponse, &response) // other shapes print no commit
		return hook.ToolInput.Command, response.Stdout
	}
	if in, ok := ev.Payload["tool_input"].(map[string]any); ok {
		if command, _ = in["command"].(string); command == "" {
			command, _ = in["cmd"].(string) // Codex exec_command
		}
	}
	if command == "" {
		// Codex rollouts: only the tools that run commands, not an agent message
		// that happens to say git commit.
		switch ev.Payload["tool_name"] {
		case "exec", "exec_command", "shell", "shell_command", "local_shell":
			for _, field := range []string{"input", "arguments", "command"} {
				if s, ok := ev.Payload[field].(string); ok && s != "" {
					command = s
					break
				}
			}
		}
	}
	output, _ = ev.Payload["output"].(string)
	return command, output
}

func (f *blameFold) addTouch(key blameKey, ev event.Event) {
	if len(f.paths) == 0 {
		return
	}
	for _, p := range projection.EventActivityPaths(ev) {
		for rel := range f.paths {
			if f.isPath(p, rel, ev.WorktreeID) {
				f.touches[rel] = append(f.touches[rel], blameTouch{key, ev.Time})
			}
		}
	}
}

// isPath reports whether a captured path is rel in some checkout of the
// repository. A session often edits a checkout other than its own.
func (f *blameFold) isPath(p, rel, worktree string) bool {
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(filepath.Clean(p)) == rel
	}
	root, ok := strings.CutSuffix(filepath.ToSlash(p), "/"+rel)
	if !ok {
		return false
	}
	if root == filepath.ToSlash(worktree) {
		return true
	}
	known, seen := f.roots[root]
	if !seen {
		repo, top := workspace.Observe(filepath.FromSlash(root))
		resolved, err := filepath.EvalSymlinks(filepath.FromSlash(root))
		known = err == nil && repo == f.repo && top == resolved
		f.roots[root] = known
	}
	return known
}

func (f *blameFold) link(c BlameCommit) BlameLink {
	out := BlameLink{SHA: c.SHA, Link: "none", Sessions: []BlameSession{}}
	events := 0
	for _, day := range blameDays(c) {
		out.Unreadable += f.gaps[day]
		events += f.events[day]
	}
	subject := blameWords(c.Subject)
	// Only calls running at the author time count. A call that printed the
	// commit at another time rebased or picked it for whoever made it.
	var printed, message, late, during []*blameCall
	for _, call := range f.order {
		if !call.ended || call.end.Sub(call.start) > blameMaxCall ||
			c.AuthorTime.Before(call.start.Add(-blameSlack)) || c.AuthorTime.After(call.start.Add(blameMaxCall)) {
			continue
		}
		named := call.commits && call.names(subject)
		if c.AuthorTime.After(call.end.Add(blameSlack)) {
			// Codex answers a slow script while it still runs, so its commit can
			// follow the result. Only the message can vouch for that.
			if named {
				late = append(late, call)
			}
			continue
		}
		switch {
		case call.commits && slices.ContainsFunc(call.printed, func(s string) bool { return strings.HasPrefix(c.SHA, s) }):
			printed = append(printed, call)
		case named:
			message = append(message, call)
		case call.commits && !call.literal,
			call.merges && strings.HasPrefix(c.Subject, "Merge "),
			call.reverts && strings.HasPrefix(c.Subject, "Revert "):
			during = append(during, call)
			// Left out: a call whose every commit carries another message.
		}
	}
	var calls []*blameCall
	switch {
	case len(printed) > 0:
		calls, out.Link = printed, "printed"
	case len(message) > 0:
		calls, out.Link = message, "message"
	case len(late) > 0:
		calls, out.Link = late, "message"
	case len(during) > 0:
		calls, out.Link = during, "during"
	}
	seen := map[blameKey]bool{}
	for _, call := range calls {
		if seen[call.key] {
			continue
		}
		seen[call.key] = true
		s := BlameSession{Source: call.key.source, SessionID: call.key.session, EventID: call.eventID, Prompt: call.before}
		if p, ok := f.turnPrompts[call.turn]; ok && call.turn != "" {
			s.Prompt = &p
		}
		s.FileTool = slices.ContainsFunc(f.touches[c.Path], func(t blameTouch) bool {
			return t.key == call.key && !t.at.After(c.AuthorTime.Add(blameSlack))
		})
		out.Sessions = append(out.Sessions, s)
	}
	slices.SortFunc(out.Sessions, func(a, b BlameSession) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.SessionID, b.SessionID))
	})
	switch {
	case len(out.Sessions) > 1:
		out.Link = "ambiguous"
	case len(out.Sessions) == 0 && events == 0:
		out.Reason = "no_capture"
	case len(out.Sessions) == 0:
		out.Reason = "no_matching_call"
	}
	return out
}
