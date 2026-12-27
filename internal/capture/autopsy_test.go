package capture_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/claudeotel"
	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/adapters/push"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

const (
	autopsyClaudeSession = "session-fixture"
	autopsyClaudeOther   = "claude-fixture-session"
	autopsyCodexSession  = "019f944c-e8a2-7092-b9e2-1bdfe7ec4ded"
	autopsyCodexTurn     = "019f944c-e92a-7921-b7a7-ab164cd9bc24"
	autopsyHookSession   = "019f9488-fixture"
	autopsyOpenSession   = "ses_fixture01"
)

var autopsyClaudeBatch = []string{
	"session_start", "user_prompt_submit", "pre_tool_use_bash", "post_tool_use_bash",
	"pre_tool_use_edit", "notification", "subagent_stop", "stop", "session_end",
}

var autopsyCodexHooks = []string{"session_start", "user_prompt_submit", "pre_tool_use", "post_tool_use", "stop"}

// autopsyRaw reads one adapter fixture. Replacements rewrite ID values only,
// where a test needs a second turn, a shared session or a repeat.
func autopsyRaw(t *testing.T, adapter, name string, rewrites ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adapters", adapter, "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.NewReplacer(rewrites...).Replace(string(raw)))
}

func autopsyPushed(t *testing.T, source, adapter, name string, rewrites ...string) event.Event {
	t.Helper()
	ev, err := push.Parse(source, "", autopsyRaw(t, adapter, name, rewrites...))
	if err != nil || ev == nil {
		t.Fatalf("%s/%s: %v", adapter, name, err)
	}
	return *ev
}

func autopsyClaude(t *testing.T, name string, rewrites ...string) event.Event {
	t.Helper()
	return autopsyPushed(t, "claude-code", "claudecode", name, rewrites...)
}

func autopsyHook(t *testing.T, name string, rewrites ...string) event.Event {
	t.Helper()
	return autopsyPushed(t, "codex-hook", "codexhook", name, rewrites...)
}

func autopsyOpenCode(t *testing.T, name string, rewrites ...string) event.Event {
	t.Helper()
	return autopsyPushed(t, "opencode", "opencode", name, rewrites...)
}

func autopsyClaudeAll(t *testing.T) []event.Event {
	t.Helper()
	var out []event.Event
	for _, name := range autopsyClaudeBatch {
		out = append(out, autopsyClaude(t, name))
	}
	return out
}

func autopsyRollout(t *testing.T, rewrites ...string) []event.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adapters", "codex", "testdata", "rollout_current_sanitized.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	parser := codex.NewFileParser()
	var out []event.Event
	for _, line := range bytes.Split([]byte(strings.NewReplacer(rewrites...).Replace(string(raw))), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		ev, err := parser.ParseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if ev != nil {
			out = append(out, *ev)
		}
	}
	return out
}

// autopsyAdmit stores observations under one privacy mode in a fresh spool.
func autopsyAdmit(t *testing.T, mode privacy.Mode, observations []event.Event) (string, []event.Event) {
	t.Helper()
	dir := t.TempDir()
	stored := make([]event.Event, 0, len(observations))
	for _, obs := range observations {
		ev, err := capture.AdmitOnce(context.Background(), capture.OneShotOptions{SpoolDir: dir, Policy: mode}, obs)
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, ev)
	}
	return dir, stored
}

func autopsyOf(t *testing.T, mode privacy.Mode, id string, observations []event.Event) capture.Autopsy {
	t.Helper()
	dir, _ := autopsyAdmit(t, mode, observations)
	report, err := capture.AutopsyOnce(context.Background(), dir, id, "")
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func autopsyStored(t *testing.T, name string) []event.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Event
	if strings.HasSuffix(name, ".json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	for sc.Scan() {
		var ev event.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func autopsyUnknownCount(report capture.Autopsy, code string) (int, bool) {
	for _, u := range report.Unknowns {
		if u.Code == code {
			return u.Count, true
		}
	}
	return 0, false
}

func autopsyWantUnknown(t *testing.T, report capture.Autopsy, code string, want bool) {
	t.Helper()
	if _, got := autopsyUnknownCount(report, code); got != want {
		t.Errorf("unknown %q present = %v, want %v (%+v)", code, got, want, report.Unknowns)
	}
}

// autopsyCalls totals the calls of every turn and of the unassigned events.
func autopsyCalls(report capture.Autopsy) (calls, failed, noResult int) {
	turns := slices.Clone(report.Turns)
	if report.Outside != nil {
		turns = append(turns, *report.Outside)
	}
	for _, turn := range turns {
		for _, tool := range turn.Tools {
			calls += tool.Calls
			failed += tool.Failed
			noResult += tool.NoResult
		}
	}
	return calls, failed, noResult
}

func autopsyJSON(t *testing.T, report capture.Autopsy) string {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAutopsyCommandEvidence(t *testing.T) {
	at := time.Unix(1700000000, 0)
	run := func(id, command string, exit int) event.Event {
		return event.Event{
			Time: at, ID: id, SessionID: autopsyCodexSession, Source: "codex",
			TurnID: autopsyCodexTurn, CallID: id, Category: event.CategoryShell,
			Name: "exec_command_end", Summary: "ran shell tool", CWD: "/work",
			Payload: map[string]any{"command": command, "exit_code": exit},
		}
	}
	fail := run("fail", "go test", 1)
	fail.Severity = event.SeverityWarn
	other := run("other", "go test", 0)
	other.CWD = "/elsewhere"
	unknown := run("unknown", "go test", 0)
	delete(unknown.Payload, "exit_code")
	report := autopsyOf(t, privacy.ModeBalanced, autopsyCodexSession, []event.Event{fail, other, run("build", "go build", 0), run("retry", "go test", 0), unknown})
	steps := report.Turns[0].Steps
	if len(steps) != 5 || steps[1].PreviousEventID != "" || steps[2].PreviousEventID != "" ||
		steps[3].PreviousEventID != steps[0].EventID || steps[3].ExitCode == nil ||
		*steps[3].ExitCode != 0 || steps[4].ExitCode != nil {
		t.Fatalf("command evidence = %+v", steps)
	}
	start := run("inflight", "go test", 0)
	start.Name, start.Payload = "function_call:exec_command", nil
	end := run("inflight", "go test", 0)
	end.ID = "end"
	overlap := autopsyBuild(t, autopsyCodexSession, start, fail, end)
	if overlap.Turns[0].Steps[1].PreviousEventID != "" {
		t.Fatal("overlapping calls are not retries")
	}
	private := autopsyOf(t, privacy.ModeMinimal, autopsyCodexSession, []event.Event{fail, run("again", "go test", 0)})
	for _, step := range private.Turns[0].Steps {
		if step.PreviousEventID != "" || step.ExitCode != nil {
			t.Fatalf("inferred evidence from a digest: %+v", step)
		}
	}
}

func TestAutopsyGroupsClaudeByPromptID(t *testing.T) {
	events := autopsyClaudeAll(t)[:8] // through stop
	// A second turn: the same payloads under a second prompt and call id.
	second := []string{"prompt-fixture", "prompt-two", "tool-fixture", "tool-two"}
	for _, name := range []string{"user_prompt_submit", "pre_tool_use_bash", "post_tool_use_bash", "subagent_stop"} {
		events = append(events, autopsyClaude(t, name, second...))
	}
	report := autopsyOf(t, privacy.ModeFull, autopsyClaudeSession, events)
	if report.Grouping != "turns" || len(report.Turns) != 2 {
		t.Fatalf("grouping %q, %d turns", report.Grouping, len(report.Turns))
	}
	first, next := report.Turns[0], report.Turns[1]
	if first.Index != 1 || first.ID != "prompt-fixture" || first.IDField != "prompt_id" || first.State != "ended" {
		t.Errorf("first turn = %+v", first)
	}
	if next.Index != 2 || next.ID != "prompt-two" || next.State != "no_end_captured" {
		t.Errorf("second turn: SubagentStop must not end it: %+v", next)
	}
	if strings.Contains(autopsyJSON(t, report), ":null") {
		t.Error("report contains null")
	}
}

func TestAutopsyBracketsCodexRolloutPromptIntoItsTurn(t *testing.T) {
	report := autopsyOf(t, privacy.ModeBalanced, autopsyCodexSession, autopsyRollout(t))
	if len(report.Turns) != 1 {
		t.Fatalf("turns = %+v", report.Turns)
	}
	turn := report.Turns[0]
	if turn.ID != autopsyCodexTurn || turn.IDField != "turn_id" || turn.State != "ended" || turn.Bracketed == 0 {
		t.Errorf("turn = %+v", turn)
	}
	if len(turn.Asked) != 1 || !strings.HasPrefix(turn.Asked[0].Text, "Use the shell tool to run pwd") {
		t.Errorf("asked = %+v", turn.Asked)
	}
	if turn.Reply == nil || turn.Reply.Text != "fixture complete" {
		t.Errorf("reply = %+v", turn.Reply)
	}
	if calls, _, open := autopsyCalls(report); calls != 2 || open != 0 {
		t.Errorf("calls = %d, open = %d; want one per call_id", calls, open)
	}
	autopsyWantUnknown(t, report, "call_outcome_unverified", true)
	autopsyWantUnknown(t, report, "bracketed_turns", true)
}

// A hook PreToolUse sharing the id says nothing about the result, so the
// rollout output record stays the only one.
func TestAutopsyOutputOnlyResultStaysUnverifiedBesideAPreHook(t *testing.T) {
	events := []event.Event{autopsyHook(t, "pre_tool_use", autopsyHookSession, autopsyCodexSession,
		"call_xYz123", "call_mzb3w08qwqXmd2wsdauIzQ3p")}
	report := autopsyOf(t, privacy.ModeBalanced, autopsyCodexSession, append(events, autopsyRollout(t)...))
	if n, _ := autopsyUnknownCount(report, "call_outcome_unverified"); n != 2 {
		t.Errorf("call_outcome_unverified = %d, want 2", n)
	}
}

// This tests the merge rule, not that real hook and rollout ids match.
func TestAutopsyMergesCallsOnlyByCallID(t *testing.T) {
	var hooks []event.Event
	for _, name := range autopsyCodexHooks {
		hooks = append(hooks, autopsyHook(t, name))
	}
	alone := autopsyOf(t, privacy.ModeBalanced, autopsyHookSession, hooks)
	if calls, _, _ := autopsyCalls(alone); calls != 1 {
		t.Fatalf("hook pre and post are one call, got %d", calls)
	}
	autopsyWantUnknown(t, alone, "codex_calls_may_overlap", false)
	autopsyWantUnknown(t, alone, "call_outcome_unverified", false)

	shared := []string{autopsyCodexSession, autopsyHookSession, "call_mzb3w08qwqXmd2wsdauIzQ3p", "call_xYz123"}
	one := autopsyOf(t, privacy.ModeBalanced, autopsyHookSession, append(slices.Clone(hooks), autopsyRollout(t, shared...)...))
	if calls, _, _ := autopsyCalls(one); calls != 2 { // the shared exec call and tool_search
		t.Errorf("shared id: calls = %d, want 2", calls)
	}

	apart := autopsyOf(t, privacy.ModeBalanced, autopsyHookSession,
		append(slices.Clone(hooks), autopsyRollout(t, autopsyCodexSession, autopsyHookSession)...))
	if calls, _, _ := autopsyCalls(apart); calls != 3 {
		t.Errorf("differing ids: calls = %d, want 3", calls)
	}
	autopsyWantUnknown(t, apart, "codex_calls_may_overlap", true)
}

func TestAutopsyMergesClaudeOTelWithHooks(t *testing.T) {
	otel := claudeotel.ParseLogs(autopsyRaw(t, "claudeotel", "logs"), autopsyClaude(t, "stop").Time)
	for _, mode := range []privacy.Mode{privacy.ModeFull, privacy.ModeBalanced} {
		report := autopsyOf(t, mode, autopsyClaudeSession, append(autopsyClaudeAll(t)[:4], otel...))
		if len(report.Sources) != 1 || len(report.Turns) != 1 {
			t.Fatalf("%s: sources %v, turns %d", mode, report.Sources, len(report.Turns))
		}
		if asked := report.Turns[0].Asked; len(asked) != 1 {
			t.Errorf("%s: asked = %+v", mode, asked)
		}
		if mode == privacy.ModeBalanced {
			// The OTel allowlist carries no prompt or result text.
			if raw := autopsyJSON(t, report); report.Turns[0].Asked[0].Status != "not_captured" || strings.Contains(raw, "SECRET-") {
				t.Errorf("leak: %s", raw)
			}
		}
		if calls, _, _ := autopsyCalls(report); calls != 1 {
			t.Errorf("%s: calls = %d, want the hook and OTel records merged", mode, calls)
		}
	}
}

func TestAutopsyOpenCodeCallsHaveOutcomes(t *testing.T) {
	for _, mode := range []privacy.Mode{privacy.ModeMinimal, privacy.ModeBalanced, privacy.ModeFull} {
		report := autopsyOf(t, mode, autopsyOpenSession, []event.Event{
			autopsyOpenCode(t, "tool_completed_bash"), autopsyOpenCode(t, "tool_completed_edit"),
		})
		calls, failed, open := autopsyCalls(report)
		if calls != 2 || failed != 0 || open != 0 {
			t.Errorf("%s: calls %d failed %d no_result %d", mode, calls, failed, open)
		}
	}
}

func TestAutopsyWithoutTurnIDsDoesNotInventTurns(t *testing.T) {
	report := autopsyOf(t, privacy.ModeBalanced, autopsyOpenSession, []event.Event{
		autopsyOpenCode(t, "message_updated_user"),
		autopsyOpenCode(t, "message_updated_user"), // OpenCode updates one message repeatedly
		autopsyOpenCode(t, "tool_completed_bash"),
		autopsyOpenCode(t, "session_idle"),
	})
	if report.Grouping != "none" || report.Turns == nil || len(report.Turns) != 0 {
		t.Fatalf("grouping %q turns %+v", report.Grouping, report.Turns)
	}
	if report.Outside == nil || len(report.Outside.Asked) != 1 || len(report.Outside.Steps) != 1 || report.Outside.Index != 0 {
		t.Fatalf("unassigned = %+v", report.Outside)
	}
	autopsyWantUnknown(t, report, "no_turn_ids", true)
	autopsyWantUnknown(t, report, "prompt_not_captured", true)
	if report.End.State != "turn_end_captured" {
		t.Errorf("end = %+v", report.End)
	}
}

func TestAutopsyPrivacyModes(t *testing.T) {
	cases := []struct {
		mode                     privacy.Mode
		claudeStatus, codexState string
	}{
		{privacy.ModeFull, "captured", "captured"},
		{privacy.ModeBalanced, "not_captured", "captured"},
		{privacy.ModeMinimal, "not_captured", "digested"},
	}
	check := func(t *testing.T, report capture.Autopsy, want string) {
		t.Helper()
		if len(report.Turns) != 1 || len(report.Turns[0].Asked) != 1 || report.Turns[0].Reply == nil {
			t.Fatalf("turns = %+v", report.Turns)
		}
		asked, reply := report.Turns[0].Asked[0], *report.Turns[0].Reply
		for _, text := range []capture.AutopsyText{asked, reply} {
			if text.Status != want {
				t.Errorf("status = %q, want %q", text.Status, want)
			}
			if (text.Text != "") != (want == "captured" || want == "truncated") {
				t.Errorf("status %q with text %q", want, text.Text)
			}
		}
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			claude := autopsyOf(t, tc.mode, autopsyClaudeSession, autopsyClaudeAll(t))
			check(t, claude, tc.claudeStatus)
			codexReport := autopsyOf(t, tc.mode, autopsyCodexSession, autopsyRollout(t))
			check(t, codexReport, tc.codexState)
			if tc.mode == privacy.ModeFull {
				if got := claude.Turns[0].Asked[0].Text; got != "SECRET-PROMPT-MARKER" {
					t.Errorf("full mode prompt = %q", got)
				}
				return
			}
			for _, report := range []capture.Autopsy{claude, codexReport} {
				raw := autopsyJSON(t, report)
				if strings.Contains(raw, "sha256") || strings.Contains(raw, "SECRET-") {
					t.Errorf("leak: %s", raw)
				}
			}
			if tc.mode == privacy.ModeMinimal {
				autopsyWantUnknown(t, codexReport, "prompt_digested", true)
			}
		})
	}

	long := strings.Repeat("a", 300)
	report := autopsyOf(t, privacy.ModeBalanced, autopsyHookSession, []event.Event{
		autopsyHook(t, "user_prompt_submit"), autopsyHook(t, "stop"),
	})
	if report.Turns[0].Asked[0].Status != "captured" {
		t.Fatalf("asked = %+v", report.Turns[0].Asked)
	}
	cut := autopsyHook(t, "user_prompt_submit")
	cut.Payload["message"] = long // a longer value of the same field
	report = autopsyOf(t, privacy.ModeBalanced, autopsyHookSession, []event.Event{cut})
	if got := report.Turns[0].Asked[0]; got.Status != "truncated" {
		t.Errorf("status = %q, want truncated", got.Status)
	}
	autopsyWantUnknown(t, report, "prompt_truncated", true)
}

func TestAutopsyFailedCallAndRecurringError(t *testing.T) {
	// Repeats: the same failures under a second prompt and call id.
	again := []string{"550e8400-e29b-41d4-a716-446655440000", "prompt-two", "toolu_fixture_failure_01", "toolu_two"}
	report := autopsyOf(t, privacy.ModeBalanced, autopsyClaudeOther, []event.Event{
		autopsyClaude(t, "post_tool_use_failure"), autopsyClaude(t, "stop_failure"),
		autopsyClaude(t, "post_tool_use_failure", again...), autopsyClaude(t, "stop_failure", again...),
	})
	if len(report.Errors) != 1 || report.Errors[0].Count != 2 || !report.Errors[0].Recurred {
		t.Fatalf("errors = %+v", report.Errors)
	}
	if !slices.Equal(report.Errors[0].Turns, []int{1, 2}) || len(report.Errors[0].EventIDs) != 2 {
		t.Errorf("error = %+v", report.Errors[0])
	}
	for _, turn := range report.Turns {
		if turn.State != "failed" || len(turn.Tools) != 1 || turn.Tools[0].Failed != 1 || turn.Tools[0].Name != "Read" {
			t.Errorf("turn = %+v", turn)
		}
	}
}

func TestAutopsyFilesFromRealShapes(t *testing.T) {
	// The stored records come from several real sessions; only ids are rewritten.
	merge := func(events []event.Event) []event.Event {
		for i := range events {
			events[i].SessionID, events[i].Source = "one", "codex"
		}
		return events
	}
	patches := merge(autopsyStored(t, "activity_apply_patch_shapes.ndjson"))
	report, err := capture.BuildAutopsy("one", "", patches)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range report.Files {
		paths = append(paths, f.Path)
	}
	for _, want := range []string{"/tmp/analyst_browser_boot.exs", "/work/proj/test_support/tab_client.exs", "MEMORY.md"} {
		if !slices.Contains(paths, want) {
			t.Errorf("missing %q in %v", want, paths)
		}
	}
	if !slices.IsSorted(paths) {
		t.Errorf("unsorted: %v", paths)
	}

	// A patch call and its patch_apply_end under one call id: the absolute
	// changes path only.
	real := autopsyStored(t, "activity_real_shapes.ndjson")
	var call, end event.Event
	for _, ev := range real {
		switch ev.Name {
		case "custom_tool_call:apply_patch":
			call = ev
		case "patch_apply_end":
			end = ev
		}
	}
	if call.ID == "" || end.ID == "" {
		t.Fatal("fixture lost its patch records")
	}
	call.CallID = end.CallID
	report, err = capture.BuildAutopsy("one", "", merge([]event.Event{call, end}))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Files) != 1 || report.Files[0].Path != "/work/proj/test/pipeline/identifier_resolution_test.exs" || report.Files[0].Calls != 1 {
		t.Errorf("files = %+v", report.Files)
	}

	minimal := autopsyOf(t, privacy.ModeMinimal, "one", merge(autopsyStored(t, "activity_apply_patch_shapes.ndjson")))
	if len(minimal.Files) != 0 || minimal.Files == nil {
		t.Errorf("minimal files = %+v", minimal.Files)
	}
	// Every file call, output-only patch results included.
	calls := map[string]bool{}
	for _, ev := range patches {
		if ev.Category == event.CategoryFile {
			calls[ev.CallID] = true
		}
	}
	if n, _ := autopsyUnknownCount(minimal, "paths_digested"); n != len(calls) {
		t.Errorf("paths_digested = %d, want %d", n, len(calls))
	}
}

func TestAutopsyEndStates(t *testing.T) {
	cases := []struct {
		name   string
		events []event.Event
		state  string
		open   int
	}{
		{"session end", autopsyClaudeAll(t)[:9], "session_end_captured", 1}, // pre_tool_use_edit has no result
		{"turn end only", autopsyClaudeAll(t)[:8], "turn_end_captured", 1},
		{"later prompt cancels", append(autopsyClaudeAll(t), autopsyClaude(t, "user_prompt_submit", "prompt-fixture", "prompt-two")), "no_end_captured", 1},
		{"late record of a seen call keeps the marker", append(autopsyClaudeAll(t)[:8], autopsyClaude(t, "post_tool_use_bash")), "turn_end_captured", 1},
		{"open call", autopsyClaudeAll(t)[:3], "no_end_captured", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := autopsyOf(t, privacy.ModeBalanced, autopsyClaudeSession, tc.events)
			if report.End.State != tc.state || report.End.OpenCalls != tc.open {
				t.Errorf("end = %+v, want %s with %d open", report.End, tc.state, tc.open)
			}
			autopsyWantUnknown(t, report, "no_end_marker", tc.state == "no_end_captured")
			autopsyWantUnknown(t, report, "unfinished_calls", true)
		})
	}
}

func TestAutopsyRequiresSourceWhenAmbiguous(t *testing.T) {
	events := []event.Event{
		autopsyClaude(t, "user_prompt_submit"),
		autopsyOpenCode(t, "session_idle", autopsyOpenSession, autopsyClaudeSession),
	}
	dir, _ := autopsyAdmit(t, privacy.ModeBalanced, events)
	_, err := capture.AutopsyOnce(context.Background(), dir, autopsyClaudeSession, "")
	if !errors.Is(err, capture.ErrAutopsyAmbiguousSource) || !strings.Contains(err.Error(), "claude-code, opencode") {
		t.Fatalf("err = %v", err)
	}
	report, err := capture.AutopsyOnce(context.Background(), dir, autopsyClaudeSession, "opencode")
	if err != nil || !slices.Equal(report.Sources, []string{"opencode"}) || report.Events != 1 {
		t.Fatalf("report %+v, err %v", report, err)
	}
	for _, miss := range [][2]string{{autopsyClaudeSession, "codex"}, {"no-such-session", ""}} {
		if _, err := capture.AutopsyOnce(context.Background(), dir, miss[0], miss[1]); !errors.Is(err, capture.ErrNotFound) {
			t.Errorf("%v: err = %v", miss, err)
		}
	}
}

func TestAutopsyOnceReportsUnreadableRecordAndIgnoresDuplicateIDs(t *testing.T) {
	dir, stored := autopsyAdmit(t, privacy.ModeBalanced, autopsyClaudeAll(t))
	files, err := filepath.Glob(filepath.Join(dir, "*.ndjson"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	duplicate, err := json.Marshal(stored[1])
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(files[len(files)-1], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(string(duplicate) + "\n" + `{"session_id":"session-fixture",broken` + "\n" + `{"session_id":"other",broken` + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	report, err := capture.AutopsyOnce(context.Background(), dir, autopsyClaudeSession, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Events != len(stored) {
		t.Errorf("events = %d, want %d", report.Events, len(stored))
	}
	if n, _ := autopsyUnknownCount(report, "unreadable_records"); n != 1 {
		t.Errorf("unreadable_records = %d, want 1", n)
	}
}

func TestAutopsyStepCapKeepsFailures(t *testing.T) {
	var events []event.Event
	for i := range 50 {
		events = append(events, autopsyClaude(t, "post_tool_use_bash", "tool-fixture", fmt.Sprintf("tool-%d", i)))
	}
	// The failure comes last, past the cap.
	events = append(events, autopsyClaude(t, "post_tool_use_failure",
		"claude-fixture-session", autopsyClaudeSession, "550e8400-e29b-41d4-a716-446655440000", "prompt-fixture"))
	report := autopsyOf(t, privacy.ModeBalanced, autopsyClaudeSession, events)
	turn := report.Turns[0]
	if len(turn.Steps) != 40 || turn.Omitted != 11 {
		t.Fatalf("steps %d omitted %d", len(turn.Steps), turn.Omitted)
	}
	if last := turn.Steps[39]; last.Outcome != "failed" {
		t.Errorf("failure dropped: %+v", last)
	}
}

func TestAutopsyRealSessionFixture(t *testing.T) {
	events := autopsyStored(t, "fixture.session.json")
	id := events[0].SessionID
	first, err := capture.BuildAutopsy(id, "", events)
	if err != nil {
		t.Fatal(err)
	}
	second, err := capture.BuildAutopsy(id, "", events)
	if err != nil {
		t.Fatal(err)
	}
	raw := autopsyJSON(t, first)
	if raw != autopsyJSON(t, second) {
		t.Error("two builds differ")
	}
	if len(raw) >= 100_000 {
		t.Errorf("report is %d bytes", len(raw))
	}
	if first.Events != 101 || first.Grouping != "turns" || len(first.Turns) != 3 {
		t.Errorf("events %d grouping %q turns %d", first.Events, first.Grouping, len(first.Turns))
	}
	for _, turn := range first.Turns {
		if turn.IDField != "prompt_id" {
			t.Errorf("turn = %+v", turn)
		}
	}
	if calls, _, _ := autopsyCalls(first); calls != 47 {
		t.Errorf("calls = %d, want 47", calls)
	}
}

// autopsyFind returns the first event with a name.
func autopsyFind(t *testing.T, events []event.Event, name string) event.Event {
	t.Helper()
	for _, ev := range events {
		if ev.Name == name {
			return ev
		}
	}
	t.Fatalf("no %s record", name)
	return event.Event{}
}

func autopsyBuild(t *testing.T, id string, events ...event.Event) capture.Autopsy {
	t.Helper()
	report, err := capture.BuildAutopsy(id, "", events)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// A prompt that is listed is a new one, so it cancels the end marker before it.
func TestAutopsyListedPromptCancelsEarlierEndMarker(t *testing.T) {
	// A rollout user_message outside any bracket names no turn.
	prompt := autopsyFind(t, autopsyRollout(t), "user_message")
	again := prompt
	again.ID = "second-prompt"
	stop := autopsyHook(t, "stop", autopsyHookSession, autopsyCodexSession)

	t.Run("unassigned, same text twice", func(t *testing.T) {
		report := autopsyBuild(t, autopsyCodexSession, prompt, stop, again)
		if report.Outside == nil || len(report.Outside.Asked) != 2 || report.End.State != "no_end_captured" {
			t.Errorf("unassigned %+v end %+v", report.Outside, report.End)
		}
	})
	t.Run("one turn, different text", func(t *testing.T) {
		first := autopsyHook(t, "user_prompt_submit")
		next := autopsyHook(t, "user_prompt_submit")
		next.ID, next.Payload["message"] = "second-prompt", "another value of the same field"
		report := autopsyBuild(t, autopsyHookSession, first, autopsyHook(t, "stop"), next)
		if len(report.Turns) != 1 || len(report.Turns[0].Asked) != 2 || report.End.State != "no_end_captured" {
			t.Errorf("turns %+v end %+v", report.Turns, report.End)
		}
	})
}

// A second feed of a prompt already listed may arrive after the turn ended.
func TestAutopsyLateSecondFeedKeepsEndMarker(t *testing.T) {
	otel := claudeotel.ParseLogs(autopsyRaw(t, "claudeotel", "logs"), autopsyClaude(t, "stop").Time)
	otelPrompt := autopsyFind(t, otel, "user_prompt")
	for _, mode := range []privacy.Mode{privacy.ModeFull, privacy.ModeBalanced} {
		report := autopsyOf(t, mode, autopsyClaudeSession, []event.Event{
			autopsyClaude(t, "user_prompt_submit"), autopsyClaude(t, "stop"), otelPrompt,
		})
		if len(report.Turns) != 1 || len(report.Turns[0].Asked) != 1 || report.End.State != "turn_end_captured" {
			t.Errorf("%s: turns %+v end %+v", mode, report.Turns, report.End)
		}
	}
	message := autopsyOpenCode(t, "message_updated_user")
	update := autopsyOpenCode(t, "message_updated_user")
	report := autopsyOf(t, privacy.ModeBalanced, autopsyOpenSession,
		[]event.Event{message, autopsyOpenCode(t, "session_idle"), update})
	if len(report.Outside.Asked) != 1 || report.End.State != "turn_end_captured" {
		t.Errorf("update: asked %+v end %+v", report.Outside.Asked, report.End)
	}
}

// A history can mix modes: an unassigned digest is not a copy of another
// readable prompt.
func TestAutopsyKeepsUnassignedDigestedPrompt(t *testing.T) {
	_, full := autopsyAdmit(t, privacy.ModeFull, []event.Event{autopsyFind(t, autopsyRollout(t), "user_message")})
	other := autopsyFind(t, autopsyRollout(t), "user_message")
	other.ID, other.Payload["message"] = "second-prompt", "another value of the same field"
	_, minimal := autopsyAdmit(t, privacy.ModeMinimal, []event.Event{other})
	report := autopsyBuild(t, autopsyCodexSession, full[0], minimal[0])
	if report.Outside == nil || len(report.Outside.Asked) != 2 || report.Outside.Asked[1].Status != "digested" {
		t.Fatalf("unassigned = %+v", report.Outside)
	}
	autopsyWantUnknown(t, report, "prompt_digested", true)
}

func TestAutopsyListsUnassignedWhenOnlyJudgedEventsAreOutside(t *testing.T) {
	// A pre-tool record with its ids cleared: it is judged but makes no call.
	loose := autopsyClaude(t, "pre_tool_use_bash")
	loose.ID, loose.PromptID, loose.CallID = "loose", "", ""
	report := autopsyBuild(t, autopsyClaudeSession, autopsyClaude(t, "user_prompt_submit"), loose)
	if report.Grouping != "partial" || report.Outside == nil || report.Outside.Events != 1 {
		t.Errorf("grouping %q unassigned %+v", report.Grouping, report.Outside)
	}
}

func TestAutopsyKeysTurnsByIDFieldAndValue(t *testing.T) {
	// The same value under the two identifier fields.
	other := autopsyClaude(t, "stop")
	other.ID, other.TurnID, other.PromptID = "other", "prompt-fixture", ""
	report := autopsyBuild(t, autopsyClaudeSession, autopsyClaude(t, "user_prompt_submit"), other)
	if len(report.Turns) != 2 {
		t.Errorf("turns = %+v", report.Turns)
	}
}

func TestAutopsyCutTextStaysWithinTheLimit(t *testing.T) {
	long := autopsyHook(t, "user_prompt_submit")
	long.Payload["message"] = strings.Repeat("a", 2500)
	got := autopsyBuild(t, autopsyHookSession, long).Turns[0].Asked[0]
	if n := len([]rune(got.Text)); n != 2000 || got.Status != "truncated" || !strings.HasSuffix(got.Text, "…") {
		t.Errorf("%d runes, status %q", n, got.Status)
	}
}

// Pins the existing Error Signature token: in minimal mode a digested
// error_class is named by its first 16 characters, as in /errors.
func TestAutopsyErrorKeyCarriesTheDigestToken(t *testing.T) {
	_, stored := autopsyAdmit(t, privacy.ModeMinimal, []event.Event{autopsyClaude(t, "stop_failure")})
	sum := stored[0].Payload["error_class"].(map[string]any)["sha256"].(string)
	report := autopsyBuild(t, autopsyClaudeOther, stored...)
	if len(report.Errors) != 1 || !strings.HasSuffix(report.Errors[0].Key, "|"+sum[:16]) {
		t.Errorf("errors = %+v", report.Errors)
	}
	if strings.Contains(autopsyJSON(t, report), sum[:17]) {
		t.Error("more than the token is returned")
	}
}

// Only the steps the report lists are worth keeping while folding.
func TestAutopsyStepCapOverNonCallSteps(t *testing.T) {
	var events []event.Event
	for i := range 100 {
		ev := autopsyClaude(t, "stop_failure", "claude-fixture-session", autopsyClaudeSession)
		ev.ID = fmt.Sprintf("failure-%03d", i)
		events = append(events, ev)
	}
	turn := autopsyBuild(t, autopsyClaudeSession, events...).Turns[0]
	if len(turn.Steps) != 40 || turn.Omitted != 60 || turn.Steps[39].EventID != "failure-039" {
		t.Errorf("steps %d omitted %d", len(turn.Steps), turn.Omitted)
	}
}
