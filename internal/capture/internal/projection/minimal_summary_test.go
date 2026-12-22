package projection

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agentfirehose/internal/adapters/codexhook"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

func codexHookEvent(t *testing.T, name string, mode privacy.Mode) event.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "adapters", "codexhook", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	ev, err := codexhook.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return privacy.Redact(ev, mode)
}

// failedCodexCommand is the captured exec_command payload with only
// tool_response replaced: no failed command has been captured.
func failedCodexCommand(t *testing.T, mode privacy.Mode) event.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "adapters", "codexhook", "testdata", "post_tool_use.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	payload["tool_response"] = "Process exited with code 1\nFinal output:\n"
	if raw, err = json.Marshal(payload); err != nil {
		t.Fatal(err)
	}
	ev, err := codexhook.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return privacy.Redact(ev, mode)
}

func TestMinimalCodexPromptNamesNoSessionButOldHistoryStillDoes(t *testing.T) {
	ev := codexHookEvent(t, "user_prompt_submit", privacy.ModeMinimal)
	if title, _ := SessionTitle(ev); title != "" {
		t.Errorf("new minimal title = %q, want none", title)
	}
	// A minimal event stored before the change kept the excerpt beside a
	// digested payload; it keeps naming its session.
	ev.Summary = `prompt: "Use the shell tool to run pwd, then report the path."`
	if title, _ := SessionTitle(ev); title != "Use the shell tool to run pwd, then report the path." {
		t.Errorf("old minimal title = %q", title)
	}
}

func TestMinimalCodexShellFailureSignatureCarriesNoCommand(t *testing.T) {
	for mode, want := range map[privacy.Mode]string{
		privacy.ModeMinimal:  "codex|shell|PostToolUse|failed shell tool",
		privacy.ModeBalanced: "codex|shell|PostToolUse|" + normalizeErrorSummary("failed: pwd"),
	} {
		key, ok := ErrorObservationKey(failedCodexCommand(t, mode))
		if !ok || key != want {
			t.Errorf("%s key = %q, %v, want %q", mode, key, ok, want)
		}
	}
}
