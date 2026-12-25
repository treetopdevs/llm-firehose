package capture_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

const (
	blameRepo = "/work/proj/.git"
	blameSHA  = "0123456789abcdef0123456789abcdef01234567"
)

var blameAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// blamePlace puts a parsed fixture event at a time in a repository. Only the
// envelope the workspace observer would fill changes.
func blamePlace(ev event.Event, repo string, at time.Time) event.Event {
	ev.Time, ev.RepoID, ev.WorktreeID = at, repo, strings.TrimSuffix(repo, "/.git")
	return ev
}

// blameCall is a real Claude Bash Pre/Post pair with other values.
func blameCall(t *testing.T, session, command, stdout string, start, end time.Time) []event.Event {
	t.Helper()
	rewrites := []string{
		"session-fixture", session, "tool-fixture", "tool-" + session,
		"printf SECRET-TOOL-INPUT-MARKER", command, "SECRET-TOOL-OUTPUT-MARKER", stdout,
	}
	return []event.Event{
		blamePlace(autopsyClaude(t, "pre_tool_use_bash", rewrites...), blameRepo, start),
		blamePlace(autopsyClaude(t, "post_tool_use_bash", rewrites...), blameRepo, end),
	}
}

func blameLink(t *testing.T, mode privacy.Mode, commit capture.BlameCommit, events ...event.Event) capture.BlameLink {
	t.Helper()
	dir, _ := autopsyAdmit(t, mode, events)
	return blameIn(t, dir, commit)
}

func blameIn(t *testing.T, dir string, commit capture.BlameCommit) capture.BlameLink {
	t.Helper()
	links, err := capture.BlameOnce(context.Background(), dir, blameRepo, []capture.BlameCommit{commit}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].SHA != commit.SHA {
		t.Fatalf("links = %+v", links)
	}
	return links[0]
}

func blameWant(t *testing.T, got capture.BlameLink, link string, sessions ...string) {
	t.Helper()
	var ids []string
	for _, s := range got.Sessions {
		ids = append(ids, s.SessionID)
	}
	if got.Link != link || strings.Join(ids, ",") != strings.Join(sessions, ",") {
		t.Fatalf("link = %q sessions = %v, want %q %v", got.Link, ids, link, sessions)
	}
}

func TestBlameLinksAQuietCommitByTime(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	got := blameLink(t, privacy.ModeFull, c, blameCall(t, "a", "git add x && git commit -q -F msg", "", blameAt.Add(-2*time.Second), blameAt.Add(time.Second))...)
	blameWant(t, got, "during", "a")
}

func TestBlamePrefersThePrintedCommit(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	events := append(
		blameCall(t, "a", "git commit -m wip", "[feat/x 0123456] wip", blameAt.Add(-time.Second), blameAt.Add(time.Second)),
		blameCall(t, "b", "git commit -m other", "[feat/y fffffff] other", blameAt.Add(-time.Second), blameAt.Add(time.Second))...)
	blameWant(t, blameLink(t, privacy.ModeFull, c, events...), "printed", "a")
}

func TestBlameUsesTheCommitSubject(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: "fix(tui): keep the user's row"}
	before, after := blameAt.Add(-time.Second), blameAt.Add(time.Second)
	named := blameCall(t, "a", `git commit -qm \"fix(tui): keep the user's row\"`, "", before, after)
	silent := blameCall(t, "b", "git commit -qF msg.txt", "", before, after)
	other := blameCall(t, "b", `git commit -qm \"docs: something else\"`, "", before, after)
	mixed := blameCall(t, "b", `git commit -qm \"docs: something else\"; git commit -qF msg.txt`, "", before, after)
	bare := blameCall(t, "b", `git commit -qm wip-base && echo ok`, "", before, after)
	heredoc := blameCall(t, "b", `git commit -qF - <<'EOF'\ndocs: something else\nEOF`, "", before, after)
	printf := blameCall(t, "b", `git commit -qF <(printf 'docs: something else')`, "", before, after)
	variable := blameCall(t, "b", `git commit -qm \"$MESSAGE\"`, "", before, after)
	for _, tc := range []struct {
		name, link string
		events     []event.Event
		sessions   []string
	}{
		{"names it", "message", named, []string{"a"}},
		{"beats time alone", "message", append(append([]event.Event{}, silent...), named...), []string{"a"}},
		{"another message", "none", other, nil},
		{"another message and an unnamed commit", "during", mixed, []string{"b"}},
		{"another unquoted message", "none", bare, nil},
		{"another message in a here-document", "none", heredoc, nil},
		{"another message through printf", "none", printf, nil},
		{"a message we cannot read", "during", variable, []string{"b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blameWant(t, blameLink(t, privacy.ModeFull, c, tc.events...), tc.link, tc.sessions...)
		})
	}
}

func TestBlameDoesNotMatchShortSubjectsByAccident(t *testing.T) {
	for command, link := range map[string]string{
		"git commit -qm wip":                                                  "message",
		`git commit -qm \"wip\"`:                                              "message",
		"git commit -qm wip-base":                                             "none",
		"git add wip.go; git commit -qF msg":                                  "during",
		`git commit -m \"$(cat <<'EOF'\nwip\n\nbody\nEOF\n)\"`:                "message",
		`git add wip.go && git commit -m \"$(cat <<'EOF'\nfix typo\nEOF\n)\"`: "none",
		`git commit -m \"$(cat <<'EOF'\nfix typo\n\nwip\nEOF\n)\"`:            "none",
		`git commit -qF <(printf 'wip')`:                                      "message",
		`git commit -qF <(printf '%s\\n' 'wip')`:                              "message",
		`git add wip.go && git commit -qF <(printf 'fix typo')`:               "none",
		`git commit -qF - <<'EOF'\nwip\nEOF`:                                  "message",
		`git commit -qF <(printf '%s' \"wip\")`:                               "message",
		`git commit -qF <(printf 'wip\\n\\nbody')`:                            "message",
		// Only part of the message, or not the message at all.
		`git commit -qF <(printf 'wip \"parser\"')`:                   "none",
		`git commit -qF - <<'EOF'\nwip\\parser\nEOF`:                  "none",
		`git commit -qm 'fix typo' <<'EOF'\nwip\nEOF`:                 "none",
		`git commit -qm 'fix typo' -m \"$(cat <<'EOF'\nwip\nEOF\n)\"`: "none",
		`git commit -qm 'fix typo' <(printf 'wip')`:                   "none",
		`git commit -qm \"wip $REST\"`:                                "none",
		`git commit -qm 'wip; more'`:                                  "none",
	} {
		c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: "wip"}
		got := blameLink(t, privacy.ModeFull, c, blameCall(t, "a", command, "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...)
		if got.Link != link {
			t.Errorf("%s: link = %q, want %q", command, got.Link, link)
		}
	}
	for command, link := range map[string]string{
		`git commit -qF - <<'EOF'\\nwip\\nEOF`:        "message",
		`git commit -qF - <<'EOF'\\nwip\\\\new\\nEOF`: "none",
		`git commit -qm \\\"wip\\\"\\ngit status`:     "message",
	} {
		c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: "wip"}
		got := blameLink(t, privacy.ModeFull, c, blameCall(t, "a", command, "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...)
		if got.Link != link {
			t.Errorf("escaped %s: link = %q, want %q", command, got.Link, link)
		}
	}
	// A longer subject must match whole words.
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: "fix the parser"}
	blameWant(t, blameLink(t, privacy.ModeFull, c, blameCall(t, "a", `git commit -qm \"fix the parsers\"`, "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...), "none")
}

func TestBlameFollowsAScriptThatOutlivesItsResult(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: "feat: slow one"}
	call := func(ago time.Duration, message string) []event.Event {
		return blameCall(t, "a", `go test ./... && git commit -qm \"`+message+`\"`, "", blameAt.Add(-ago), blameAt.Add(-ago+10*time.Second))
	}
	blameWant(t, blameLink(t, privacy.ModeFull, c, call(2*time.Minute, "feat: slow one")...), "message", "a")
	blameWant(t, blameLink(t, privacy.ModeFull, c, call(2*time.Minute, "feat: other")...), "none")
	blameWant(t, blameLink(t, privacy.ModeFull, c, call(11*time.Minute, "feat: slow one")...), "none")
}

// Rebasing keeps the author time and prints the new commit, so the session that
// rebased must not displace the one that made it.
func TestBlameCreditsTheAuthorNotTheRebase(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	events := append(
		blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second)),
		blameCall(t, "b", "git rebase main", "[detached HEAD 0123456] wip", blameAt.Add(5*time.Minute), blameAt.Add(6*time.Minute))...)
	blameWant(t, blameLink(t, privacy.ModeFull, c, events...), "during", "a")
}

func TestBlameLinksMergesAndReverts(t *testing.T) {
	for subject, command := range map[string]string{
		"Merge branch 'topic'": "git merge topic",
		"Revert \"fix: x\"":    "git revert --no-edit abc",
	} {
		c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Subject: subject}
		call := blameCall(t, "a", command, "", blameAt.Add(-time.Second), blameAt.Add(time.Second))
		blameWant(t, blameLink(t, privacy.ModeFull, c, call...), "during", "a")
	}
}

func TestBlameNamesNobodyWhenTwoSessionsFit(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	events := append(
		blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second)),
		blameCall(t, "b", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...)
	blameWant(t, blameLink(t, privacy.ModeFull, c, events...), "ambiguous", "a", "b")
}

func TestBlameRejectsCallsThatCannotBeTheCommit(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	before, after := blameAt.Add(-time.Second), blameAt.Add(time.Second)
	other := blameCall(t, "a", "git commit -qF msg", "", before, after)
	unknown := blameCall(t, "a", "git commit -qF msg", "", before, after)
	for i := range other {
		other[i].RepoID, unknown[i].RepoID = "/work/other/.git", ""
	}
	cases := []struct {
		name, reason string
		events       []event.Event
	}{
		{"another repo", "no_capture", other},
		{"no repo", "no_capture", unknown},
		{"merge-base", "no_matching_call", blameCall(t, "a", "git merge-base HEAD main", "", before, after)},
		{"commit-graph", "no_matching_call", blameCall(t, "a", "git commit-graph write", "", before, after)},
		{"log of commit", "no_matching_call", blameCall(t, "a", "git log --grep commit", "", before, after)},
		{"verb only in output", "no_matching_call", blameCall(t, "a", "cat notes", "run git commit", before, after)},
		{"rebase keeps the author time", "no_matching_call", blameCall(t, "a", "git rebase --continue", "", before, after)},
		{"cherry-pick keeps the author time", "no_matching_call", blameCall(t, "a", "git cherry-pick x", "", before, after)},
		{"amend keeps the author time", "no_matching_call", blameCall(t, "a", "git commit -q --amend --no-edit", "", before, after)},
		{"merge makes a merge commit", "no_matching_call", blameCall(t, "a", "git merge --no-edit main", "", before, after)},
		{"finished earlier", "no_matching_call", blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-9*time.Second), blameAt.Add(-5*time.Second))},
		{"over ten minutes", "no_matching_call", blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-11*time.Minute), after)},
		{"no end", "no_matching_call", blameCall(t, "a", "git commit -qF msg", "", before, after)[:1]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := blameLink(t, privacy.ModeFull, c, tc.events...)
			blameWant(t, got, "none")
			if got.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", got.Reason, tc.reason)
			}
		})
	}
}

func TestBlameReadsHowAgentsWriteCommitCommands(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	for _, command := range []string{
		"cd /x && git -C /work/proj commit -qF msg",
		"git -c user.name='A B' commit -qF msg",
		"set -e\\ngit commit -qF msg",
		"/usr/bin/git --no-pager commit",
		"git commit -q -F - <<EOF\\nwip; more\\nEOF",
	} {
		blameWant(t, blameLink(t, privacy.ModeFull, c, blameCall(t, "a", command, "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...), "during", "a")
	}
}

func TestBlameReadsBothDaysAroundMidnight(t *testing.T) {
	midnight := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: midnight}
	blameWant(t, blameLink(t, privacy.ModeFull, c, blameCall(t, "a", "git commit -qF msg", "", midnight.Add(-3*time.Second), midnight.Add(3*time.Second))...), "during", "a")
}

func TestBlameSurvivesRepeatsAndUnreadableRecords(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	dir, _ := autopsyAdmit(t, privacy.ModeFull, blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second)))
	day := filepath.Join(dir, "2026-12-01.ndjson")
	raw, err := os.ReadFile(day)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(day, []byte(string(raw)+`{"repo_id":"`+blameRepo+"\", broken\n"+string(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	got := blameIn(t, dir, c)
	blameWant(t, got, "during", "a")
	if got.Unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1", got.Unreadable)
	}
}

// Balanced mode keeps no raw payload, so only the adapter's allowlisted summary
// phrase and the digested repository identity are left.
func TestBlameLinksBalancedCaptureThroughTheSummaryPhrase(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	got := blameLink(t, privacy.ModeBalanced, c, blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second))...)
	blameWant(t, got, "during", "a")
}

func TestBlameReadsCodexExecScripts(t *testing.T) {
	events := autopsyRollout(t, `\"cmd\":\"pwd\"`, `\"cmd\":\"cd x\\ngit commit -qF msg\"`)
	var at time.Time
	for i := range events {
		events[i] = blamePlace(events[i], blameRepo, events[i].Time)
		if events[i].Name == "custom_tool_call:exec" {
			at = events[i].Time
		}
	}
	got := blameLink(t, privacy.ModeFull, capture.BlameCommit{SHA: blameSHA, AuthorTime: at}, events...)
	blameWant(t, got, "during", autopsyCodexSession)
	if p := got.Sessions[0].Prompt; p == nil || p.Text == "" {
		t.Fatalf("prompt = %+v", p)
	}
}

func TestBlameReadsPromptsFromCompletedCodexItems(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "adapters", "codex", "testdata", "completed_messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	prompt, err := codex.NewFileParser().ParseLine([]byte(line))
	if err != nil || prompt == nil {
		t.Fatal(err)
	}
	pre := autopsyHook(t, "pre_tool_use", `"cmd":"pwd"`, `"cmd":"git commit -qF msg"`)
	post := autopsyHook(t, "post_tool_use_bash", "3:error: boom", "[main 0123456] wip")
	events := []event.Event{blamePlace(*prompt, blameRepo, blameAt.Add(-time.Minute))}
	// The fixtures come from different runs: give them one session, turn and call.
	for i, ev := range []event.Event{pre, post} {
		ev.SessionID, ev.TurnID, ev.CallID = prompt.SessionID, prompt.TurnID, post.CallID
		events = append(events, blamePlace(ev, blameRepo, blameAt.Add(time.Duration(2*i-1)*time.Second)))
	}
	got := blameLink(t, privacy.ModeFull, capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}, events...)
	if got.Link != "printed" || len(got.Sessions) != 1 || got.Sessions[0].Prompt == nil || got.Sessions[0].Prompt.Text != "fixture prompt" {
		t.Fatalf("link = %+v", got)
	}
}

func TestBlameShowsThePromptOfTheTurnThatCommitted(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt}
	prompt := func(id, text string, at time.Time) event.Event {
		return blamePlace(autopsyClaude(t, "user_prompt_submit", "session-fixture", "a", "prompt-fixture", id, "SECRET-PROMPT-MARKER", text), blameRepo, at)
	}
	call := blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second))
	events := append([]event.Event{
		prompt("prompt-fixture", "commit this", blameAt.Add(-time.Minute)),
		prompt("prompt-later", "next thing", blameAt.Add(-30*time.Second)),
	}, call...)
	p := blameLink(t, privacy.ModeFull, c, events...).Sessions[0].Prompt
	if p == nil || p.Text != "commit this" || p.Status != "captured" {
		t.Fatalf("prompt = %+v", p)
	}
	if p := blameLink(t, privacy.ModeBalanced, c, events...).Sessions[0].Prompt; p == nil || p.Status != "not_captured" || p.Text != "" {
		t.Fatalf("balanced prompt = %+v", p)
	}
}

func TestBlameReportsAFileToolOnTheSamePath(t *testing.T) {
	c := capture.BlameCommit{SHA: blameSHA, AuthorTime: blameAt, Path: "a.go"}
	call := blameCall(t, "a", "git commit -qF msg", "", blameAt.Add(-time.Second), blameAt.Add(time.Second))
	touch := func(path string, at time.Time) event.Event {
		ev := blamePlace(autopsyClaude(t, "pre_tool_use_edit", "session-fixture", "a"), blameRepo, at)
		ev.Payload["file_path"] = path
		return ev
	}
	for _, tc := range []struct {
		path string
		at   time.Time
		want bool
	}{
		{"/work/proj/a.go", blameAt.Add(-time.Minute), true},
		{"/work/proj/sub/a.go", blameAt.Add(-time.Minute), false},
		{"/work/proj/a.go", blameAt.Add(time.Minute), false},
	} {
		got := blameLink(t, privacy.ModeFull, c, append(call, touch(tc.path, tc.at))...)
		if got.Sessions[0].FileTool != tc.want {
			t.Errorf("%s at %s: file tool = %v, want %v", tc.path, tc.at, got.Sessions[0].FileTool, tc.want)
		}
	}
}
