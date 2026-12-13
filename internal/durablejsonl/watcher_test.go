package durablejsonl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/event"
)

type testParser struct {
	Session string `json:"session,omitempty"`
	Lines   int    `json:"lines"`
}

func newTestParser(snapshot json.RawMessage) (Parser, error) {
	parser := &testParser{}
	if len(snapshot) > 0 {
		if err := json.Unmarshal(snapshot, parser); err != nil {
			return nil, err
		}
	}
	return parser, nil
}

func (p *testParser) ParseLine(line []byte) (*event.Event, error) {
	var raw struct {
		Type    string `json:"type"`
		Session string `json:"session"`
		Text    string `json:"text"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, err
	}
	p.Lines++
	if raw.Session != "" {
		p.Session = raw.Session
	}
	if raw.Type == "skip" {
		return nil, nil
	}
	return &event.Event{
		ID:        event.NewID(),
		Time:      time.Date(2026, 7, 25, 12, 0, p.Lines, 0, time.UTC),
		Source:    "test",
		SessionID: p.Session,
		Category:  event.CategoryMessage,
		Summary:   raw.Text,
	}, nil
}

func (p *testParser) Snapshot() (json.RawMessage, error) {
	return json.Marshal(p)
}

func testOptions(t *testing.T, root, state string, sink func(event.Event) error) Options {
	t.Helper()
	return Options{
		Root:      root,
		StatePath: state,
		Interval:  time.Millisecond,
		Match: func(path string, entry os.DirEntry) bool {
			return !entry.IsDir() && strings.HasSuffix(path, ".jsonl")
		},
		NewParser: newTestParser,
		Sink:      sink,
		ParseWarning: func(snapshot json.RawMessage, err error) event.Event {
			return event.Event{
				ID:       event.NewID(),
				Time:     time.Now().UTC(),
				Source:   "test",
				Category: event.CategoryMeta,
				Name:     "parse-warning",
				Severity: event.SeverityWarn,
			}
		},
		CaptureWarning: func(err error) event.Event {
			return event.Event{
				ID:       event.NewID(),
				Time:     time.Now().UTC(),
				Source:   "test",
				Category: event.CategoryMeta,
				Name:     "capture-warning",
				Severity: event.SeverityWarn,
				Summary:  err.Error(),
			}
		},
	}
}

func TestWatcherBaselinesExistingFilesAndReadsNewFilesFromStart(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "a-active.jsonl")
	if err := os.WriteFile(old, []byte(`{"session":"old","text":"history"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("baseline imported history: %+v", got)
	}
	if err := appendLine(old, `{"text":"after baseline"}`); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(root, "z-new.jsonl")
	if err := os.WriteFile(fresh, []byte(`{"session":"fresh","text":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	bySession := map[string]event.Event{}
	for _, captured := range got {
		bySession[captured.SessionID] = captured
	}
	if len(got) != 2 || bySession["old"].Summary != "after baseline" || bySession["fresh"].Summary != "first" {
		t.Fatalf("captured events = %+v", got)
	}
}

func TestWatcherUnreadableFileDoesNotStarveLaterFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0 does not block reads for root")
	}
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}

	unreadable := filepath.Join(root, "a-unreadable.jsonl")
	if err := os.WriteFile(unreadable, []byte(`{"session":"blocked","text":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := filepath.Join(root, "z-readable.jsonl")
	if err := os.WriteFile(later, []byte(`{"session":"live","text":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got = nil

	if err := appendLine(unreadable, `{"text":"unreadable append"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	if err := appendLine(later, `{"text":"must not starve"}`); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("unreadable file aborted poll: %v", err)
	}
	if len(got) != 2 || got[0].Name != "capture-warning" ||
		got[1].SessionID != "live" || got[1].Summary != "must not starve" {
		t.Fatalf("later capture = %+v", got)
	}
}

func TestWatcherFingerprintsOnlyWhenObservedFileStampChanges(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "active.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"history"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := New(testOptions(t, root, filepath.Join(t.TempDir(), "state.json"), func(event.Event) error {
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	firstReads := 0
	lastReads := 0
	w.firstLineFingerprint = func(path string) (string, error) {
		firstReads++
		return firstLineHash(path)
	}
	w.lastLineFingerprint = func(path string, offset int64) (string, error) {
		lastReads++
		return lastLineHashBefore(path, offset)
	}

	for range 3 {
		if err := w.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if firstReads != 0 || lastReads != 0 {
		t.Fatalf("unchanged file fingerprinted %d/%d times", firstReads, lastReads)
	}
	if err := appendLine(path, `{"text":"new"}`); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if firstReads != 1 || lastReads != 1 {
		t.Fatalf("changed file fingerprint reads = %d/%d, want 1/1", firstReads, lastReads)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if firstReads != 1 || lastReads != 1 {
		t.Fatalf("unchanged post-append file fingerprinted again: %d/%d", firstReads, lastReads)
	}
}

// On Linux, file mtimes come from the kernel's coarse clock and can lag
// time.Now() by a jiffy (~1-4ms), so a file created immediately after
// Initialize can stamp BEFORE the discovery watermark and be wrongly
// baselined at EOF — losing its committed lines. Chtimes simulates that lag
// deterministically on every OS.
func TestWatcherReadsFileCreatedJustAfterStartDespiteCoarseClockLag(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lagged := time.Now().Add(-500 * time.Millisecond)
	if err := os.Chtimes(path, lagged, lagged); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Summary != "first" {
		t.Fatalf("coarse-clock-lagged new file was baselined instead of read: %+v", got)
	}
}

func TestWatcherAppendsBeforeCheckpointAndReplaysStablePendingID(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var attempted string
	first := New(testOptions(t, root, state, func(ev event.Event) error {
		attempted = ev.ID
		return errors.New("spool unavailable")
	}))
	if err := first.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"retry me"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := first.Poll(context.Background()); err == nil {
		t.Fatal("expected sink failure")
	}

	var replayed []event.Event
	second := New(testOptions(t, root, state, func(ev event.Event) error {
		replayed = append(replayed, ev)
		return nil
	}))
	if err := second.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := second.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(replayed) != 1 || replayed[0].ID != attempted {
		t.Fatalf("replay = %+v, want pending id %q", replayed, attempted)
	}
}

func TestWatcherLeavesPartialLineAndPersistsParseWarningBeforeAdvancing(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"partial`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("partial line captured: %+v", got)
	}
	if err := appendRaw(path, `"}`+"\nnot-json\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Summary != "partial" || got[1].Name != "parse-warning" {
		t.Fatalf("completed/invalid capture = %+v", got)
	}

	var afterRestart []event.Event
	restarted := New(testOptions(t, root, state, func(ev event.Event) error {
		afterRestart = append(afterRestart, ev)
		return nil
	}))
	if err := restarted.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(afterRestart) != 0 {
		t.Fatalf("parse warning cursor did not advance: %+v", afterRestart)
	}
}

func TestWatcherRecoversFromTruncateAndReplacement(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"one","text":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"session":"two","text":"replacement"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].SessionID != "two" || got[1].Summary != "replacement" {
		t.Fatalf("replacement capture = %+v", got)
	}
}

func TestWatcherRecoversWhenFileShrinksBelowCheckpoint(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"long-session","text":"a deliberately long first event"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"session":"new","text":"short"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].SessionID != "new" || got[1].Summary != "short" {
		t.Fatalf("truncate recovery = %+v", got)
	}
}

func TestWatcherUsesExplicitMatcher(t *testing.T) {
	root := t.TempDir()
	var got []event.Event
	w := New(testOptions(t, root, filepath.Join(t.TempDir(), "state.json"), func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignored.log"), []byte(`{"text":"ignored"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "accepted.jsonl"), []byte(`{"text":"accepted"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Summary != "accepted" {
		t.Fatalf("matcher capture = %+v", got)
	}
}

func TestWatcherQuarantinesSemanticallyCorruptParserCheckpoint(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "existing.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"history"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state.json")
	first := New(testOptions(t, root, state, func(event.Event) error { return nil }))
	if err := first.Initialize(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	files := document["files"].(map[string]any)
	cursor := files[path].(map[string]any)
	cursor["parser"] = "not-a-parser-snapshot"
	corrupt, _ := json.Marshal(document)
	if err := os.WriteFile(state, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	var got []event.Event
	restarted := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := restarted.Initialize(); err != nil {
		t.Fatalf("semantic cursor corruption disabled capture: %v", err)
	}
	if len(got) != 1 || got[0].Name != "capture-warning" {
		t.Fatalf("cursor warning = %+v", got)
	}
	backups, err := filepath.Glob(state + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("corrupt cursor was not quarantined: backups=%v err=%v", backups, err)
	}
	if err := appendLine(path, `{"text":"after recovery"}`); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].SessionID != "s1" || got[1].Summary != "after recovery" {
		t.Fatalf("capture did not recover parser context: %+v", got)
	}
}

func TestWatcherQuarantinesMalformedJSONCheckpoint(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "existing.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"history"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(state, []byte(`{"saved_at":`), 0o600); err != nil {
		t.Fatal(err)
	}

	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatalf("malformed cursor disabled capture: %v", err)
	}
	if len(got) != 1 || got[0].Name != "capture-warning" {
		t.Fatalf("cursor warning = %+v", got)
	}
	backups, err := filepath.Glob(state + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("malformed cursor was not quarantined: backups=%v err=%v", backups, err)
	}
	if err := appendLine(path, `{"text":"after recovery"}`); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].SessionID != "s1" || got[1].Summary != "after recovery" {
		t.Fatalf("capture did not resume after quarantine: %+v", got)
	}
}

func appendLine(path, line string) error {
	return appendRaw(path, line+"\n")
}

func appendRaw(path, value string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.WriteString(value)
	return err
}

// A single bad file discovered mid-run (here: an old unreadable file whose
// baseline fingerprint read fails) must not abort the poll for files sorted
// after it.
func TestWatcherDiscoveryFailureDoesNotStarveLaterFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0 does not block reads for root")
	}
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}

	bad := filepath.Join(root, "a-bad.jsonl")
	if err := os.WriteFile(bad, []byte(`{"session":"bad","text":"old"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(bad, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o600) })

	good := filepath.Join(root, "z-good.jsonl")
	if err := os.WriteFile(good, []byte(`{"session":"live","text":"works"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("bad discovered file aborted poll: %v", err)
	}
	var live *event.Event
	for i := range got {
		if got[i].SessionID == "live" {
			live = &got[i]
		}
	}
	if live == nil || live.Summary != "works" {
		t.Fatalf("later file starved by discovery failure: %+v", got)
	}
}

// If NewParser fails while rolling back after a sink failure, the watcher
// must not be left with a nil parser that panics the next poll; the pending
// line must still be re-deliverable.
func TestWatcherSurvivesParserRollbackFailure(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	sinkFails := true
	var delivered []event.Event
	opts := testOptions(t, root, state, func(ev event.Event) error {
		if sinkFails {
			return errors.New("spool unavailable")
		}
		delivered = append(delivered, ev)
		return nil
	})
	calls := 0
	opts.NewParser = func(snapshot json.RawMessage) (Parser, error) {
		calls++
		if calls == 2 { // the rollback rehydration after the first sink failure
			return nil, errors.New("snapshot rehydration failed")
		}
		return newTestParser(snapshot)
	}
	w := New(opts)
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fresh.jsonl")
	if err := os.WriteFile(path, []byte(`{"session":"s1","text":"retry me"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err == nil {
		t.Fatal("expected sink failure")
	}

	sinkFails = false
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("second poll panicked on nil parser: %v", r)
		}
	}()
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if len(delivered) != 1 || delivered[0].Summary != "retry me" {
		t.Fatalf("pending line lost after rollback failure: %+v", delivered)
	}
}

func TestReportDedupsByStableErrorClassification(t *testing.T) {
	var got []event.Event
	w := New(testOptions(t, t.TempDir(), filepath.Join(t.TempDir(), "state.json"), func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))

	first := &os.PathError{Op: "rename", Path: "/tmp/a", Err: errors.New("cross-device")}
	second := &os.PathError{Op: "rename", Path: "/tmp/b", Err: errors.New("cross-device")}
	openErr := &os.PathError{Op: "open", Path: "/tmp/c", Err: errors.New("permission denied")}

	w.Report(first)
	w.Report(second)
	w.Report(openErr)
	if len(got) != 2 {
		t.Fatalf("warnings = %d (%+v), want 2 distinct categories (rename once, open once)", len(got), got)
	}

	got = nil
	sinkFail := New(testOptions(t, t.TempDir(), filepath.Join(t.TempDir(), "state.json"), func(ev event.Event) error {
		return errors.New("sink down")
	}))
	sinkFail.Report(first)
	sinkFail.options.Sink = func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}
	sinkFail.Report(first)
	if len(got) != 1 {
		t.Fatalf("failed sink should not mark warned; retry delivered %d, want 1", len(got))
	}
}

func TestWatcherLargeLineOver1MiBDoesNotResetCursor(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "huge.jsonl")
	bigText := strings.Repeat("a", maxFingerprintLine+4096)
	line1 := `{"session":"big","text":"` + bigText + `"}`
	if err := os.WriteFile(path, []byte(line1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("first poll delivered %d events, want 1", len(got))
	}
	// Append a second line so mtime/size change and resetIfChanged verifies lastLineHashBefore.
	if err := appendLine(path, `{"text":"second"}`); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Summary != "second" {
		t.Fatalf("large line caused spurious reset: got %d events (summaries: %q, ...)", len(got), got[len(got)-1].Summary)
	}
}

func TestWatcherPrunesDeletedFilesFromState(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.jsonl")
	gone := filepath.Join(root, "gone.jsonl")
	if err := os.WriteFile(keep, []byte(`{"session":"keep","text":"init"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gone, []byte(`{"session":"gone","text":"init"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state.json")
	w1 := New(testOptions(t, root, state, func(event.Event) error { return nil }))
	if err := w1.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}

	var got []event.Event
	w2 := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w2.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, stillTracked := w2.state.Files[gone]; stillTracked {
		t.Fatalf("deleted file %s still present in watcher state after Initialize", gone)
	}
	data, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var persisted cursorState
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if _, stillOnDisk := persisted.Files[gone]; stillOnDisk {
		t.Fatalf("deleted file %s still persisted in %s", gone, state)
	}
	if err := appendLine(keep, `{"text":"after-prune"}`); err != nil {
		t.Fatal(err)
	}
	if err := w2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SessionID != "keep" || got[0].Summary != "after-prune" {
		t.Fatalf("kept file stopped tailing after prune: %+v", got)
	}
}

func TestWatcherWALRecoveryHandlesTruncatedTailAndSkippedLines(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w1 := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	if err := w1.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "stream.jsonl")
	content := strings.Join([]string{
		`{"session":"s1","text":"one"}`,
		`{"type":"skip"}`,
		`{"type":"skip"}`,
		`{"text":"two"}`,
		`{"type":"skip"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("first poll got %d events, want 2", len(got))
	}
	// Verify WAL was used (avoiding rewriting full snapshot on every line) and
	// simulate a mid-write crash by appending a partial WAL record.
	walPath := state + ".wal"
	walInfo, err := os.Stat(walPath)
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty WAL at %s, err=%v", walPath, err)
	}
	if err := appendRaw(walPath, `{"path":"truncated`); err != nil {
		t.Fatal(err)
	}

	var got2 []event.Event
	w2 := New(testOptions(t, root, state, func(ev event.Event) error {
		got2 = append(got2, ev)
		return nil
	}))
	if err := w2.Initialize(); err != nil {
		t.Fatal(err)
	}
	// Should NOT quarantine corrupt state on truncated WAL tail.
	if backups, _ := filepath.Glob(state + ".corrupt-*"); len(backups) != 0 {
		t.Fatalf("truncated WAL tail unexpectedly quarantined snapshot: %v", backups)
	}
	if err := appendLine(path, `{"text":"three"}`); err != nil {
		t.Fatal(err)
	}
	if err := w2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got2) != 1 || got2[0].SessionID != "s1" || got2[0].Summary != "three" {
		t.Fatalf("after WAL recovery got %+v, want only 'three' in session s1", got2)
	}
	_ = w2.Close()

	// Third restart (Finding #1): ensure post-recovery WAL record was not
	// concatenated onto the truncated tail and silently dropped.
	var got3 []event.Event
	w3 := New(testOptions(t, root, state, func(ev event.Event) error {
		got3 = append(got3, ev)
		return nil
	}))
	if err := w3.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(path, `{"text":"four"}`); err != nil {
		t.Fatal(err)
	}
	if err := w3.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got3) != 1 || got3[0].SessionID != "s1" || got3[0].Summary != "four" {
		t.Fatalf("third restart after truncated WAL got %+v, want only 'four'", got3)
	}
	_ = w3.Close()
}

type failNthSnapshotParser struct {
	*testParser
	failAt *int
	calls  *int
}

func (p *failNthSnapshotParser) Snapshot() (json.RawMessage, error) {
	*p.calls++
	if *p.calls == *p.failAt {
		return nil, errors.New("injected post-sink snapshot failure")
	}
	return p.testParser.Snapshot()
}

func TestWatcherSkippedLinesDoNotWipePendingIDOnPostSinkFailure(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var sinkIDs []string
	failAt := 3 // call 1: before line 1 (skip), call 2: before line 2 (emit), call 3: after sink on line 2
	calls := 0
	opts := testOptions(t, root, state, func(ev event.Event) error {
		sinkIDs = append(sinkIDs, ev.ID)
		return nil
	})
	opts.NewParser = func(snapshot json.RawMessage) (Parser, error) {
		base, err := newTestParser(snapshot)
		if err != nil {
			return nil, err
		}
		return &failNthSnapshotParser{testParser: base.(*testParser), failAt: &failAt, calls: &calls}, nil
	}
	w := New(opts)
	defer w.Close()
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "mixed.jsonl")
	content := `{"type":"skip"}` + "\n" + `{"session":"s1","text":"important"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err == nil {
		t.Fatal("expected injected post-sink snapshot error")
	}
	if len(sinkIDs) != 1 {
		t.Fatalf("sink calls = %d, want 1", len(sinkIDs))
	}
	// Retry must replay the exact same PendingID rather than minting a fresh ID.
	failAt = 0
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("retry poll: %v", err)
	}
	if len(sinkIDs) != 2 || sinkIDs[1] != sinkIDs[0] {
		t.Fatalf("replayed IDs = %v, want identical PendingID %q", sinkIDs, sinkIDs[0])
	}
}

func TestWatcherWALCompactsIntoCompactSnapshot(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	var got []event.Event
	w := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	// Lower threshold in test so compaction runs deterministically.
	w.walCompactRecords = 20
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "burst.jsonl")
	var sb strings.Builder
	sb.WriteString(`{"session":"burst","text":"line-0"}` + "\n")
	for i := 1; i < 30; i++ {
		sb.WriteString(`{"text":"line-n"}` + "\n")
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 30 {
		t.Fatalf("got %d events, want 30", len(got))
	}
	// Snapshot should be compact JSON (no 2-space indent newlines bloat).
	data, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "\n  \"") {
		t.Fatalf("snapshot still pretty-printed with MarshalIndent")
	}
	// Restart after compaction and confirm clean continuation.
	var got2 []event.Event
	w2 := New(testOptions(t, root, state, func(ev event.Event) error {
		got2 = append(got2, ev)
		return nil
	}))
	if err := w2.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(path, `{"text":"after-compact"}`); err != nil {
		t.Fatal(err)
	}
	if err := w2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got2) != 1 || got2[0].SessionID != "burst" || got2[0].Summary != "after-compact" {
		t.Fatalf("after compaction got %+v, want 'after-compact'", got2)
	}
}

func TestWatcherHotColdSplitAvoidsFullWalkAndCatchesColdAppend(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")

	coldDir := filepath.Join(root, "2025", "01", "01")
	hotDir := filepath.Join(root, "2026", "12", "12")
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	coldFile := filepath.Join(coldDir, "cold.jsonl")
	hotFile := filepath.Join(hotDir, "hot.jsonl")
	if err := os.WriteFile(coldFile, []byte(`{"session":"cold","text":"init"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hotFile, []byte(`{"session":"hot","text":"init"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Backdate cold file & directories beyond the 24h hot window and past the coarse-mtime window.
	oldTime := time.Now().Add(-72 * time.Hour)
	quietTime := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(coldFile, oldTime, oldTime)
	_ = os.Chtimes(coldDir, oldTime, oldTime)
	_ = os.Chtimes(filepath.Dir(coldDir), oldTime, oldTime)
	_ = os.Chtimes(filepath.Dir(filepath.Dir(coldDir)), oldTime, oldTime)
	_ = os.Chtimes(hotDir, quietTime, quietTime)
	_ = os.Chtimes(filepath.Dir(hotDir), quietTime, quietTime)
	_ = os.Chtimes(filepath.Dir(filepath.Dir(hotDir)), quietTime, quietTime)
	_ = os.Chtimes(root, quietTime, quietTime)

	var got []event.Event
	opts := testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	})
	opts.FullScanInterval = 15 * time.Second
	w := New(opts)
	defer w.Close()

	now := time.Now()
	w.now = func() time.Time { return now }

	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	// First poll establishes full scan + hot/cold partition.
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	fullBefore := w.fullScans
	if fullBefore != 1 {
		t.Fatalf("fullScans after first poll = %d, want 1", fullBefore)
	}

	// Append to hot file and cold file, then poll 1s later: fast tick must
	// skip full tree walk, deliver hot immediately, and defer cold until full scan.
	if err := appendLine(hotFile, `{"text":"hot-update"}`); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(coldFile, `{"text":"cold-late"}`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.fullScans != fullBefore {
		t.Fatalf("fast tick ran full walk: fullScans=%d, want %d", w.fullScans, fullBefore)
	}
	if len(got) != 1 || got[0].Summary != "hot-update" {
		t.Fatalf("fast tick got %+v, want [hot-update]", got)
	}

	// Advance past FullScanInterval: slow full walk catches the cold append.
	now = now.Add(16 * time.Second)
	if err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.fullScans != fullBefore+1 {
		t.Fatalf("slow scan did not run full walk: fullScans=%d, want %d", w.fullScans, fullBefore+1)
	}
	if len(got) != 2 || got[1].Summary != "cold-late" {
		t.Fatalf("slow scan got %+v, want [hot-update, cold-late]", got)
	}
}

func TestWatcherLegacyEpochlessSnapshotReplaysLegacyWAL(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	path := filepath.Join(root, "rollout.jsonl")
	line1 := `{"session":"s1","text":"one"}` + "\n"
	line2 := `{"text":"two"}` + "\n"
	if err := os.WriteFile(path, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-time.Minute)
	t1 := t0.Add(10 * time.Second)
	// Simulate pre-Phase-3 snapshot + WAL (both Epoch == "", WAL newer than snapshot).
	snap := cursorState{
		SavedAt: t0,
		Files: map[string]cursorFile{
			path: {Offset: 0},
		},
	}
	snapBytes, _ := json.Marshal(snap)
	if err := os.WriteFile(state, snapBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	parserSnap, _ := json.Marshal(&testParser{Session: "s1", Lines: 1})
	wal := walEntry{
		Path:    path,
		SavedAt: t1,
		Cursor: cursorFile{
			Offset:       int64(len(line1)),
			Parser:       parserSnap,
			Identity:     hashLine([]byte(`{"session":"s1","text":"one"}`)),
			LastLineHash: hashLine([]byte(`{"session":"s1","text":"one"}`)),
		},
	}
	walBytes, _ := json.Marshal(wal)
	if err := os.WriteFile(state+".wal", append(walBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	var got []event.Event
	opts := testOptions(t, root+string(filepath.Separator), state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	})
	w := New(opts)
	defer w.Close()
	if err := w.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if w.state.Epoch == "" {
		t.Fatal("expected Initialize to assign a fresh epoch to legacy snapshot")
	}
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	// Line 1 was already checkpointed in the legacy WAL, so only line 2 should emit.
	if len(got) != 1 || got[0].Summary != "two" || got[0].SessionID != "s1" {
		t.Fatalf("got %+v, want only line 'two' with session s1", got)
	}
}

func TestWatcherParseErrorWithFailedParserRestoreDoesNotPanic(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	path := filepath.Join(root, "bad.jsonl")

	failRestore := false
	opts := testOptions(t, root, state, func(ev event.Event) error { return nil })
	opts.NewParser = func(snapshot json.RawMessage) (Parser, error) {
		if failRestore {
			return nil, errors.New("restore failed")
		}
		return newTestParser(snapshot)
	}
	w := New(opts)
	defer w.Close()
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	// Skipped line sets dirtySkipped=true, then malformed JSON triggers NewParser(before).
	if err := os.WriteFile(path, []byte(`{"type":"skip","session":"s1"}`+"\n"+`{corrupt`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// First poll builds the new parser normally, then fails on restore after parse error.
	calls := 0
	w.options.NewParser = func(snapshot json.RawMessage) (Parser, error) {
		calls++
		if calls >= 2 && failRestore {
			return nil, errors.New("restore failed")
		}
		return newTestParser(snapshot)
	}
	failRestore = true
	if err := w.Poll(context.Background()); err == nil || !strings.Contains(err.Error(), "restore failed") {
		t.Fatalf("expected restore failed error without panic, got %v", err)
	}
}

func TestWatcherRestartDoesNotSkipLogCreatedBetweenFullScans(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")

	oldDir := filepath.Join(root, "2024", "06", "01")
	hotDir := filepath.Join(root, "2026", "12", "12")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hotFile := filepath.Join(hotDir, "hot.jsonl")
	if err := os.WriteFile(hotFile, []byte(`{"session":"hot","text":"init"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	quiet := time.Now().Add(-10 * time.Minute)
	for _, d := range []string{oldDir, filepath.Dir(oldDir), filepath.Dir(filepath.Dir(oldDir)), hotDir, filepath.Dir(hotDir), filepath.Dir(filepath.Dir(hotDir)), root} {
		_ = os.Chtimes(d, quiet, quiet)
	}

	var got1 []event.Event
	opts1 := testOptions(t, root, state, func(ev event.Event) error {
		got1 = append(got1, ev)
		return nil
	})
	opts1.FullScanInterval = time.Hour
	w1 := New(opts1)
	now := time.Now()
	w1.now = func() time.Time { return now }
	if err := w1.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := w1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Backdate DiscoveryAt to simulate a full scan completed 20s ago, create
	// a new log 15s ago (after DiscoveryAt, before SavedAt = now), and advance
	// SavedAt via an unrelated hot-file write + compaction without a full scan.
	w1.state.DiscoveryAt = time.Now().UTC().Add(-20 * time.Second)
	newLog := filepath.Join(oldDir, "missed-if-savedat-used.jsonl")
	if err := os.WriteFile(newLog, []byte(`{"session":"late","text":"must-deliver"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC().Add(-15 * time.Second)
	_ = os.Chtimes(newLog, createdAt, createdAt)

	if err := appendLine(hotFile, `{"text":"hot-2"}`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := w1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w1.compact(); err != nil {
		t.Fatal(err)
	}
	_ = w1.Close()

	// Restart: DiscoveryAt must preserve the last completed discovery boundary,
	// so newLog is delivered from byte 0 rather than baselined as old history.
	var got2 []event.Event
	w2 := New(testOptions(t, root, state, func(ev event.Event) error {
		got2 = append(got2, ev)
		return nil
	}))
	defer w2.Close()
	if err := w2.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := w2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got2) != 1 || got2[0].Summary != "must-deliver" {
		t.Fatalf("restart skipped log created between full scans: got %+v, want [must-deliver]", got2)
	}
}

func TestWatcherSkippedCheckpointRetriesOnIdlePollAndRecoversAtomically(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")
	path := filepath.Join(root, "skip.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"skip","session":"s-skip"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	failAfterParse := false
	parsedLines := 0
	opts := testOptions(t, root, state, func(ev event.Event) error { return nil })
	opts.NewParser = func(snapshot json.RawMessage) (Parser, error) {
		base, err := newTestParser(snapshot)
		if err != nil {
			return nil, err
		}
		return &flakySnapshotParser{
			base: base,
			onParse: func() {
				parsedLines++
			},
			fail: func() bool {
				// Fail specifically on flushSkipped() after the appended skipped
				// line has been consumed (letting Initialize and pre-line before
				// Snapshot succeed).
				return failAfterParse && parsedLines >= 2
			},
		}, nil
	}
	w := New(opts)
	defer w.Close()
	if err := w.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(path, `{"type":"skip","session":"s-skip-2"}`); err != nil {
		t.Fatal(err)
	}
	failAfterParse = true
	if err := w.Poll(context.Background()); err == nil {
		t.Fatal("expected snapshot failure during flushSkipped")
	}
	if !w.files[path].dirtySkipped {
		t.Fatal("expected dirtySkipped to remain pending after flushSkipped error")
	}
	// On the next idle poll (no new bytes appended), flushSkipped must retry and persist the offset.
	failAfterParse = false
	if err := w.Poll(context.Background()); err != nil {
		t.Fatalf("idle retry poll failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.state.Files[path].Offset; got != info.Size() {
		t.Fatalf("persisted offset after idle retry = %d, want %d", got, info.Size())
	}
}

type flakySnapshotParser struct {
	base    Parser
	onParse func()
	fail    func() bool
}

func (p *flakySnapshotParser) ParseLine(line []byte) (*event.Event, error) {
	ev, err := p.base.ParseLine(line)
	if p.onParse != nil {
		p.onParse()
	}
	return ev, err
}

func (p *flakySnapshotParser) Snapshot() (json.RawMessage, error) {
	if p.fail() {
		return nil, errors.New("injected snapshot error")
	}
	return p.base.Snapshot()
}

func TestWatcherDiscoveryAtDoesNotAdvancePastUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 000 does not block reads on windows or as root")
	}
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state.json")

	// Start watcher cleanly so discoveryWatermark is initialized.
	w1 := New(testOptions(t, root, state, func(ev event.Event) error { return nil }))
	if err := w1.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := w1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	prevDiscovery := w1.state.DiscoveryAt

	// Create a newly discovered file that is temporarily unreadable.
	unreadable := filepath.Join(root, "unreadable.jsonl")
	if err := os.WriteFile(unreadable, []byte(`{"session":"s1","text":"must-not-baseline"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })

	// Force a full scan while the file is unreadable.
	w1.lastFullScan = time.Time{}
	if err := w1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !w1.state.DiscoveryAt.Equal(prevDiscovery) {
		t.Fatalf("DiscoveryAt advanced past unreadable file: prev=%v got=%v", prevDiscovery, w1.state.DiscoveryAt)
	}
	if err := w1.compact(); err != nil {
		t.Fatal(err)
	}
	_ = w1.Close()

	// Restore read permissions and restart; the file must be read from byte 0.
	if err := os.Chmod(unreadable, 0o600); err != nil {
		t.Fatal(err)
	}
	var got []event.Event
	w2 := New(testOptions(t, root, state, func(ev event.Event) error {
		got = append(got, ev)
		return nil
	}))
	defer w2.Close()
	if err := w2.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := w2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Summary != "must-not-baseline" {
		t.Fatalf("restart missed previously unreadable file: got %+v", got)
	}
}
