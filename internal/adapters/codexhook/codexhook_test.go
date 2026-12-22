package codexhook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRealLifecycleAndPromptFixtures(t *testing.T) {
	start, err := Parse(fixture(t, "session_start"))
	if err != nil || start.Name != "SessionStart" || start.Category != event.CategorySession {
		t.Fatalf("SessionStart = %+v, %v", start, err)
	}
	if start.Source != "codex" || start.Payload["transport"] != "hook" {
		t.Fatalf("transport = %+v", start)
	}
	if start.CaptureTime == nil || !start.Time.Equal(*start.CaptureTime) {
		t.Errorf("capture_time = %v, want hook observation time %v", start.CaptureTime, start.Time)
	}
	if start.SourceTime != nil {
		t.Errorf("source_time = %v, want absent because the native hook supplies no timestamp", start.SourceTime)
	}

	prompt, err := Parse(fixture(t, "user_prompt_submit"))
	if err != nil || prompt.Category != event.CategoryPrompt || prompt.TurnID != "019f9488-turn" {
		t.Fatalf("UserPromptSubmit = %+v, %v", prompt, err)
	}
	if prompt.Payload["message"] != "Use the shell tool to run pwd, then report the path." {
		t.Fatalf("prompt payload = %+v", prompt.Payload)
	}
}

func TestRealToolFixturesCorrelateAndFlattenOutput(t *testing.T) {
	pre, err := Parse(fixture(t, "pre_tool_use"))
	if err != nil {
		t.Fatal(err)
	}
	post, err := Parse(fixture(t, "post_tool_use"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []event.Event{pre, post} {
		if (ev.Name != "PreToolUse" && ev.Name != "PostToolUse") ||
			ev.Category != event.CategoryShell || ev.CallID != "call_xYz123" ||
			ev.TurnID != "019f9488-turn" || ev.Payload["tool_name"] != "exec_command" {
			t.Fatalf("tool event = %+v", ev)
		}
	}
	if pre.Payload["phase"] != "start" || post.Payload["phase"] != "end" {
		t.Fatalf("phases: pre=%+v post=%+v", pre.Payload, post.Payload)
	}
	if output, ok := post.Payload["output"].(string); !ok || !strings.Contains(output, "Process exited") {
		t.Fatalf("top-level output = %#v", post.Payload["output"])
	}
}

func TestDocumentedHookNamesUseCommonEnvelopeAndFailureSeverity(t *testing.T) {
	// Codex does not deterministically emit the remaining lifecycle hooks in a
	// short disposable task. Validate only their documented common envelope
	// here; event-specific payload mapping is covered exclusively by the real
	// captured fixtures above and in testdata/README.md.
	tests := []struct {
		name string
		cat  event.Category
	}{
		{"SessionEnd", event.CategorySession},
		{"PermissionRequest", event.CategoryPermission},
		{"PreCompact", event.CategoryMeta},
		{"PostCompact", event.CategoryMeta},
		{"SubagentStart", event.CategorySession},
		{"SubagentStop", event.CategorySession},
	}
	for _, tt := range tests {
		raw := []byte(`{"session_id":"s","turn_id":"t","hook_event_name":"` + tt.name + `","cwd":"/repo"}`)
		ev, err := Parse(raw)
		if err != nil || ev.Name != tt.name || ev.Category != tt.cat {
			t.Errorf("%s = %+v, %v", tt.name, ev, err)
		}
	}

	raw := []byte(`{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"apply_patch","tool_use_id":"c","tool_response":{"success":false,"error":"patch rejected"}}`)
	ev, err := Parse(raw)
	if err != nil || ev.Category != event.CategoryFile || ev.Severity != event.SeverityError {
		t.Fatalf("failed patch = %+v, %v", ev, err)
	}
}

func TestRealStopFixturePreservesSafeActivity(t *testing.T) {
	ev, err := Parse(fixture(t, "stop"))
	if err != nil || ev.Name != "Stop" || ev.TurnID != "019f9488-turn" {
		t.Fatalf("Stop = %+v, %v", ev, err)
	}
	if output, ok := ev.Payload["output"].(string); !ok || !strings.Contains(output, "working directory") {
		t.Fatalf("Stop output = %#v", ev.Payload["output"])
	}
}

func TestNonzeroProcessExitCodeIsFailed(t *testing.T) {
	raw := []byte(`{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"exec_command","tool_use_id":"c","tool_response":"Process exited with code 3\nFinal output:\nboom\n"}`)
	ev, err := Parse(raw)
	if err != nil || ev.Severity != event.SeverityError {
		t.Fatalf("exit 3 = %+v, %v", ev, err)
	}
}

func TestOutputIsTopLevelForFrozenPrivacyModes(t *testing.T) {
	raw := []byte(`{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"exec_command","tool_response":"` +
		strings.Repeat("x", 500) + `"}`)
	ev, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	balanced := privacy.Redact(ev, privacy.ModeBalanced)
	output, ok := balanced.Payload["output"].(string)
	if !ok || len([]rune(output)) != 241 {
		t.Fatalf("balanced output = %#v", balanced.Payload["output"])
	}
	minimal := privacy.Redact(ev, privacy.ModeMinimal)
	if _, ok := minimal.Payload["output"].(map[string]any); !ok {
		t.Fatalf("minimal output = %#v", minimal.Payload["output"])
	}
}

// The header Codex writes above a command's output decides success. The text
// heuristic applies only when the response reports no exit code.
func TestExitCodeHeaderDecidesSeverity(t *testing.T) {
	const head = "Chunk ID: d98a80\nWall time: 0.0069 seconds\n"
	tests := []struct {
		name, response string
		failed         bool
	}{
		{"exit 0 printing error:", head + "Process exited with code 0\nFinal output:\n3:error: boom\n", false},
		{"exit 0 printing error:, token count header", head + "Process exited with code 0\nOriginal token count: 4\nOutput:\n3:error: boom\n", false},
		{"shell_command exit 0 printing error:", "Exit code: 0\nWall time: 0 seconds\nTotal output lines: 1\nOutput:\nerror: boom\n", false},
		{"output quoting a header is not a header", "Command: cat session.log\nChunk ID: d98a80\nProcess exited with code 0\nOutput:\nerror: boom\n", true},
		{"negative code", head + "Process exited with code -1\nOriginal token count: 0\nOutput:\n", true},
		{"signal code", head + "Process exited with code 130\nOutput:\n", true},
		{"shell_command nonzero", "Exit code: 1\nWall time: 0 seconds\nOutput:\n", true},
		{"phrase inside output", head + "Process exited with code 0\nOutput:\nProcess exited with code 1\n", false},
		{"phrase only in headerless output", "ran the tests\nProcess exited with code 1\n", false},
		{"header without a number", head + "Process exited with code \nOutput:\nerror: boom\n", true},
		{"still running keeps the heuristic", head + "Process running with session ID 7\nOutput:\nerror: boom\n", true},
		{"still running ignores phrase in output", head + "Process running with session ID 7\nOutput:\nProcess exited with code 1\n", false},
		{"headerless error text", "grep: app.log\nerror: boom\n", true},
		{"headerless output opening like a header", "Exit code: 0\nerror: boom\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failed("exec_command", tt.response); got != tt.failed {
				t.Errorf("failed(%q) = %v, want %v", tt.response, got, tt.failed)
			}
		})
	}
}

// withResponse is a captured payload with only its tool_response replaced.
func withResponse(t *testing.T, name, response string) []byte {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(fixture(t, name), &payload); err != nil {
		t.Fatal(err)
	}
	payload["tool_response"] = response
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func without(t *testing.T, name, field string) []byte {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(fixture(t, name), &payload); err != nil {
		t.Fatal(err)
	}
	delete(payload, field)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSuccessfulCommandPrintingErrorIsNotAnError(t *testing.T) {
	ev, err := Parse(withResponse(t, "post_tool_use", "Chunk ID: d98a80\nWall time: 0.006949 seconds\nProcess exited with code 0\nFinal output:\n3:error: boom\n"))
	if err != nil || ev.Severity != event.SeverityInfo || ev.Payload["status"] != "success" || ev.Summary != "completed: pwd" {
		t.Fatalf("exec_command = %+v, %v", ev, err)
	}
}

func TestRealApplyPatchFixtureSucceeds(t *testing.T) {
	ev, err := Parse(fixture(t, "post_tool_use_apply_patch"))
	if err != nil || ev.Category != event.CategoryFile || ev.Severity != event.SeverityInfo || ev.Payload["status"] != "success" {
		t.Fatalf("apply_patch = %+v, %v", ev, err)
	}
}

// Captured Bash hooks carry the command's own output and no exit status, so
// nothing in the text says whether the command failed.
func TestBashOutputNeverDecidesFailure(t *testing.T) {
	for _, raw := range [][]byte{
		fixture(t, "post_tool_use_bash"),
		withResponse(t, "post_tool_use_bash", "Exit code: 1\nOutput:\nerror: boom\n"),
	} {
		ev, err := Parse(raw)
		if err != nil || ev.Severity != event.SeverityInfo || ev.Payload["status"] != "success" || ev.Summary != "completed: grep -n error: app.log" {
			t.Errorf("Bash = %+v, %v", ev, err)
		}
	}
}

// Minimal mode stores the adapter's content-free line; balanced and full keep
// the excerpt byte for byte. No failed-command payload has been captured, so
// that case replaces only tool_response in the captured exec_command payload.
func TestMinimalSummaryCarriesNoPromptOrCommandText(t *testing.T) {
	tests := []struct {
		name          string
		raw           []byte
		full, minimal string
	}{
		{"prompt", fixture(t, "user_prompt_submit"), `prompt: "Use the shell tool to run pwd, then report the path."`, "user prompt"},
		{"started", fixture(t, "pre_tool_use"), "started: pwd", "started shell tool"},
		{"completed", fixture(t, "post_tool_use"), "completed: pwd", "completed shell tool"},
		{"completed Bash", fixture(t, "post_tool_use_bash"), "completed: grep -n error: app.log", "completed shell tool"},
		{"failed exec_command", withResponse(t, "post_tool_use", "Process exited with code 1\nFinal output:\n"), "failed: pwd", "failed shell tool"},
		// No command means nothing was copied, so the line is kept. The payload is
		// the captured one with tool_input removed.
		{"no command", without(t, "pre_tool_use", "tool_input"), "exec_command started", "exec_command started"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := Parse(tt.raw)
			if err != nil {
				t.Fatal(err)
			}
			for mode, want := range map[privacy.Mode]string{privacy.ModeMinimal: tt.minimal, privacy.ModeBalanced: tt.full, privacy.ModeFull: tt.full} {
				if got := privacy.Redact(ev, mode).Summary; got != want {
					t.Errorf("%s summary = %q, want %q", mode, got, want)
				}
			}
		})
	}
}
