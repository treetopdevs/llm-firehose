package capture_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/adapters/codexhook"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

// Text from the captured Codex payloads that only a content summary could carry
// once minimal mode has digested the payload.
var codexContent = []string{
	"Use the shell tool to run pwd",
	"grep -n error: app.log",
	"confirm the working directory",
	"fixture complete",
	"started: pwd",
	"failed: pwd",
}

func assertNoCodexContent(t *testing.T, where string, data []byte) {
	t.Helper()
	for _, text := range append([]string{"minimal_summary", "MinimalSummary"}, codexContent...) {
		if bytes.Contains(data, []byte(text)) {
			t.Errorf("%s holds %q", where, text)
		}
	}
}

func spoolBytes(t *testing.T, dir string) []byte {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.ndjson"))
	if err != nil || len(files) == 0 {
		t.Fatalf("spool files = %v, %v", files, err)
	}
	var all []byte
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	return all
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMinimalAdmissionKeepsNoCodexContentAnywhere(t *testing.T) {
	var observations []event.Event
	for _, name := range []string{"user_prompt_submit", "pre_tool_use", "post_tool_use_bash"} {
		raw, err := os.ReadFile(filepath.Join("..", "adapters", "codexhook", "testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		ev, err := codexhook.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		observations = append(observations, ev)
	}
	// No failed command has been captured: the captured exec_command payload
	// with only tool_response replaced, so the Error Signatures are not empty.
	raw, err := os.ReadFile(filepath.Join("..", "adapters", "codexhook", "testdata", "post_tool_use.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	payload["tool_response"] = "Process exited with code 1\nFinal output:\n"
	failed, err := codexhook.Parse(marshal(t, payload))
	if err != nil {
		t.Fatal(err)
	}
	observations = append(observations, failed)
	rollout, err := os.ReadFile(filepath.Join("..", "adapters", "codex", "testdata", "rollout_current_sanitized.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	parser := codex.NewFileParser()
	for _, line := range bytes.Split(bytes.TrimSpace(rollout), []byte("\n")) {
		ev, err := parser.ParseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if ev != nil {
			observations = append(observations, *ev)
		}
	}

	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeMinimal})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := engine.Subscribe(ctx)
	sessions := map[string]bool{}
	// The daemonless hook path admits through AdmitOnce, so it is held to the
	// same stored line as the Engine.
	oneShot := t.TempDir()
	for _, observation := range observations {
		stored, err := engine.Admit(ctx, observation)
		if err != nil {
			t.Fatal(err)
		}
		assertNoCodexContent(t, "admitted "+stored.Name, marshal(t, stored))
		if stored.MinimalSummary != "" {
			t.Errorf("admitted %s still carries the alternative line", stored.Name)
		}
		sessions[stored.SessionID] = true
		once, err := capture.AdmitOnce(ctx, capture.OneShotOptions{SpoolDir: oneShot, Policy: privacy.ModeMinimal}, observation)
		if err != nil {
			t.Fatal(err)
		}
		if once.Summary != stored.Summary {
			t.Errorf("%s one-shot summary = %q, engine summary = %q", once.Name, once.Summary, stored.Summary)
		}
	}
	assertNoCodexContent(t, "one-shot spool", spoolBytes(t, oneShot))
	// Publication happens inside Admit, so every frame is already buffered.
	published := 0
	for len(sub.Events) > 0 {
		assertNoCodexContent(t, "live subscription", marshal(t, <-sub.Events))
		published++
	}
	if published < len(observations) {
		t.Fatalf("published %d of %d events", published, len(observations))
	}

	assertNoCodexContent(t, "spool", spoolBytes(t, dir))
	// Absence alone would pass on blanked lines, so the stored ones are named.
	for where, data := range map[string][]byte{"spool": spoolBytes(t, dir), "one-shot spool": spoolBytes(t, oneShot)} {
		for _, line := range []string{"user prompt", "assistant message", "turn complete", "started shell tool", "completed shell tool", "failed shell tool"} {
			if !bytes.Contains(data, []byte(`"summary":"`+line+`"`)) {
				t.Errorf("%s has no %q summary", where, line)
			}
		}
	}
	if len(engine.ErrorSignatures("")) == 0 {
		t.Error("no error signature, so its content scan proves nothing")
	}
	var export bytes.Buffer
	if _, err := engine.Export(&export); err != nil {
		t.Fatal(err)
	}
	assertNoCodexContent(t, "export", export.Bytes())
	assertNoCodexContent(t, "sessions", marshal(t, engine.Sessions()))
	assertNoCodexContent(t, "attention", marshal(t, engine.Attention()))
	assertNoCodexContent(t, "error signatures", marshal(t, engine.ErrorSignatures("")))
	for id := range sessions {
		autopsy, err := engine.Autopsy(ctx, id, "codex")
		if err != nil {
			t.Fatal(err)
		}
		assertNoCodexContent(t, "autopsy", marshal(t, autopsy))
	}
}

// The durable watcher saves cursor and parser state, never events, so a record
// replayed after a failed Admission is parsed again and keeps its safe line.
func TestMinimalSummarySurvivesDurableReplay(t *testing.T) {
	rollout, err := os.ReadFile(filepath.Join("..", "adapters", "codex", "testdata", "rollout_current_sanitized.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var prompt []byte
	for _, line := range bytes.Split(rollout, []byte("\n")) {
		if bytes.Contains(line, []byte(`"type":"user_message"`)) {
			prompt = append(append([]byte(nil), line...), '\n')
		}
	}
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "codex-cursors.json")
	failing := codex.NewDurableWatcher(root, state, time.Second, func(event.Event) error {
		return errors.New("spool unavailable")
	})
	if err := failing.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "rollout-fresh.jsonl"), prompt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := failing.Poll(context.Background()); err == nil {
		t.Fatal("expected the sink failure")
	}
	if err := failing.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(state + "*")
	if err != nil || len(files) == 0 {
		t.Fatalf("watcher state = %v, %v", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "Use the shell tool") {
			t.Errorf("watcher state %s holds the prompt", filepath.Base(file))
		}
	}

	dir := t.TempDir()
	engine, err := capture.New(capture.Options{SpoolDir: dir, Policy: privacy.ModeMinimal})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	replay := codex.NewDurableWatcher(root, state, time.Second, func(ev event.Event) error {
		_, err := engine.Admit(context.Background(), ev)
		return err
	})
	defer replay.Close()
	if err := replay.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := replay.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	history, err := engine.Recent(10)
	if err != nil || len(history) != 1 || history[0].Summary != "user prompt" {
		t.Fatalf("replayed history = %+v, %v", history, err)
	}
	assertNoCodexContent(t, "spool", spoolBytes(t, dir))
}
