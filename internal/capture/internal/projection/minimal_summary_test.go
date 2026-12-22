package projection

import (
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
		privacy.ModeBalanced: "codex|shell|PostToolUse|" + normalizeErrorSummary("failed: grep -n error: app.log"),
	} {
		key, ok := ErrorObservationKey(codexHookEvent(t, "post_tool_use_bash", mode))
		if !ok || key != want {
			t.Errorf("%s key = %q, %v, want %q", mode, key, ok, want)
		}
	}
}
