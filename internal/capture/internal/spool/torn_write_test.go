package spool

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"agentfirehose/internal/event"
)

const tornFragment = `{"schema_version":1,"id":"torn","time":"2026-07-02T09:`

var tornBase = time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)

// appendBytes writes to a day file through its own handle, as another process
// would.
func appendBytes(t testing.TB, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

// openWriter returns a Writer closed when the test ends: Windows cannot remove a
// temporary directory holding an open file.
func openWriter(t testing.TB, dir string) *Writer {
	t.Helper()
	w := NewWriter(dir)
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func mustAppend(t testing.TB, w *Writer, i int) {
	t.Helper()
	if _, err := w.Append(mkEvent(i, tornBase)); err != nil {
		t.Fatalf("append %d: %v", i, err)
	}
}

func ids(evs []event.Event) []string {
	out := []string{}
	for _, ev := range evs {
		out = append(out, ev.ID)
	}
	return out
}

// checkReaders asserts every snapshot reader returns want, and that those which
// report gaps see exactly wantGaps of them.
func checkReaders(t *testing.T, dir string, want []string, wantGaps int) {
	t.Helper()
	check := func(name string, got []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s ids = %v, want %v", name, got, want)
		}
	}
	lastN, err := ReadLastN(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	check("ReadLastN", ids(lastN))

	var streamed []event.Event
	if err := StreamAll(dir, func(ev event.Event) error { streamed = append(streamed, ev); return nil }); err != nil {
		t.Fatal(err)
	}
	check("StreamAll", ids(streamed))

	files, err := spoolFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	var days []string
	var scanned, slim, projected []event.Event
	var scanGaps, slimGaps, projectionGaps int
	for _, path := range files {
		day := filepath.Base(path)[:len("2006-01-02")]
		days = append(days, day)
		if err := ScanDay(context.Background(), dir, day, nil, func() { scanGaps++ }, func(ev event.Event) { scanned = append(scanned, ev) }); err != nil {
			t.Fatal(err)
		}
		if _, err := ScanFileForProjectionSlim(path, nil, func() { slimGaps++ }, func(ev event.Event) bool { slim = append(slim, ev); return true }); err != nil {
			t.Fatal(err)
		}
	}
	byDay, err := ReadDays(dir, days)
	if err != nil {
		t.Fatal(err)
	}
	if err := ScanForProjection(dir, func() { projectionGaps++ }, func(ev event.Event) { projected = append(projected, ev) }); err != nil {
		t.Fatal(err)
	}
	check("ReadDays", ids(byDay))
	check("ScanDay", ids(scanned))
	check("ScanFileForProjectionSlim", ids(slim))
	check("ScanForProjection", ids(projected))
	for name, got := range map[string]int{"ScanDay": scanGaps, "ScanFileForProjectionSlim": slimGaps, "ScanForProjection": projectionGaps} {
		if got != wantGaps {
			t.Errorf("%s gaps = %d, want %d", name, got, wantGaps)
		}
	}
}

// checkNoBlankLines guards against a repair that leaves empty lines, which
// readers report as capture gaps.
func checkNoBlankLines(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(data, []byte("\n")) || bytes.Contains(data, []byte("\n\n")) {
		t.Errorf("%s has a blank line", filepath.Base(path))
	}
}

func TestAppendAfterFragmentFromEarlierProcess(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	appendBytes(t, path, tornFragment)

	mustAppend(t, openWriter(t, dir), 1)

	checkReaders(t, dir, []string{"ev-1"}, 1)
	checkNoBlankLines(t, path)
}

func TestAppendAfterFragmentWhileFileIsOpen(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	w := openWriter(t, dir)
	mustAppend(t, w, 1)
	appendBytes(t, path, tornFragment)

	mustAppend(t, w, 2)
	mustAppend(t, w, 3)

	checkReaders(t, dir, []string{"ev-1", "ev-2", "ev-3"}, 1)
	checkNoBlankLines(t, path)
}

// A day file the writer rolls over into may end in a fragment; an empty one
// needs no repair.
func TestAppendAcrossDayRolloverAndEmptyFile(t *testing.T) {
	dir := t.TempDir()
	next := tornBase.Add(24 * time.Hour)
	appendBytes(t, fileFor(dir, tornBase), "")
	appendBytes(t, fileFor(dir, next), tornFragment)

	w := openWriter(t, dir)
	mustAppend(t, w, 1)
	if _, err := w.Append(mkEvent(2, next)); err != nil {
		t.Fatal(err)
	}

	checkReaders(t, dir, []string{"ev-1", "ev-2"}, 1)
	checkNoBlankLines(t, fileFor(dir, tornBase))
	checkNoBlankLines(t, fileFor(dir, next))
}

func tailIDs(tailer *Tailer) (got []string) {
	tailer.pollAck(func(ev event.Event) error {
		if ev.Name == "parse-error" {
			got = append(got, "parse-error")
		} else {
			got = append(got, ev.ID)
		}
		return nil
	})
	return got
}

// A live tailer waiting on a fragment warns once for it and then delivers the
// record appended behind it.
func TestTailerDeliversRecordAfterFragment(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	w := openWriter(t, dir)
	mustAppend(t, w, 1)
	tailer := NewTailer(dir, time.Millisecond)
	tailer.Prime()

	appendBytes(t, path, tornFragment)
	if got := tailIDs(tailer); len(got) != 0 {
		t.Fatalf("unfinished fragment delivered %v", got)
	}
	mustAppend(t, w, 2)

	if got, want := tailIDs(tailer), []string{"parse-error", "ev-2"}; !slices.Equal(got, want) {
		t.Fatalf("tailed %v, want %v", got, want)
	}
}

// A tailer primed after the fragment starts mid-line. It must not warn; it sees
// the record in the joined line and again on its own line, and Capture
// deduplicates by ID.
func TestTailerPrimedAfterFragmentDeliversRecordWithoutWarning(t *testing.T) {
	dir := t.TempDir()
	appendBytes(t, fileFor(dir, tornBase), tornFragment)
	tailer := NewTailer(dir, time.Millisecond)
	tailer.Prime()

	mustAppend(t, openWriter(t, dir), 1)

	if got, want := tailIDs(tailer), []string{"ev-1", "ev-1"}; !slices.Equal(got, want) {
		t.Fatalf("tailed %v, want %v", got, want)
	}
}

// A writer whose own write fails part way leaves the fragment behind; its next
// record must still be readable.
func TestAppendAfterOwnFailedWrite(t *testing.T) {
	dir := t.TempDir()
	w := openWriter(t, dir)
	w.write = func(f *os.File, line []byte) (int, error) {
		n, err := f.Write(line[:10])
		if err != nil {
			return n, err
		}
		return n, syscall.ENOSPC
	}
	if _, err := w.Append(mkEvent(1, tornBase)); err == nil {
		t.Fatal("torn write acknowledged")
	}
	w.write = (*os.File).Write
	mustAppend(t, w, 2)

	checkReaders(t, dir, []string{"ev-2"}, 1)
}

// os.File.Write retries a short write, so another process can append between
// the two halves of one record.
func TestAppendSplitByAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	w := openWriter(t, dir)
	mustAppend(t, w, 0)
	split := true
	w.write = func(f *os.File, line []byte) (int, error) {
		if !split {
			return f.Write(line)
		}
		split = false
		if _, err := f.Write(line[:10]); err != nil {
			return 0, err
		}
		appendBytes(t, path, `{"other":"process"}`+"\n")
		n, err := f.Write(line[10:])
		return 10 + n, err
	}

	mustAppend(t, w, 1)

	evs, err := ReadLastN(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	// The interloping line parses as JSON, so lenient readers keep it as an
	// event without an id; only the two halves of ev-1 are lost.
	if got := ids(evs); !slices.Contains(got, "ev-1") {
		t.Fatalf("acknowledged record missing: %v", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "{") || !strings.Contains(last, `"ev-1"`) {
		t.Fatalf("last line is not the whole record: %q", last)
	}
}

// The interloper may itself append twice, having landed behind the first half.
// The second half can then end a record length after one of its newlines, so
// the preceding byte alone does not show that the record is whole.
func TestAppendSplitByAnotherProcessThatRetries(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	w := openWriter(t, dir)
	split := true
	w.write = func(f *os.File, line []byte) (int, error) {
		if !split {
			return f.Write(line)
		}
		split = false
		// Both of the interloper's appends are as long as the first half, and
		// only the newline is left for the second.
		half := len(line) - 1
		other := strings.Repeat("y", half-1) + "\n"
		if _, err := f.Write(line[:half]); err != nil {
			return 0, err
		}
		appendBytes(t, path, other)
		appendBytes(t, path, other)
		n, err := f.Write(line[half:])
		return half + n, err
	}

	mustAppend(t, w, 1)

	evs, err := ReadLastN(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(evs); !slices.Equal(got, []string{"ev-1"}) {
		t.Fatalf("ids = %v, want the acknowledged record", got)
	}
}

// A complete write whose read-back fails is in the file, so reporting it as
// failed would make the caller store it again.
func TestAppendAcknowledgesAWriteItCannotReadBack(t *testing.T) {
	dir := t.TempDir()
	w := openWriter(t, dir)
	w.write = func(f *os.File, line []byte) (int, error) {
		n, err := f.Write(line)
		_ = f.Close() // the seek and read that follow fail
		return n, err
	}
	mustAppend(t, w, 1)
	w.write = (*os.File).Write
	mustAppend(t, w, 2)
	checkReaders(t, dir, []string{"ev-1", "ev-2"}, 0)
}

// A record that can never be placed on its own line is not acknowledged, and
// the writer does not retry forever.
func TestAppendGivesUpWhenRecordNeverLandsCleanly(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	w := openWriter(t, dir)
	writes := 0
	w.write = func(f *os.File, line []byte) (int, error) {
		writes++
		appendBytes(t, path, tornFragment)
		return f.Write(line)
	}

	if _, err := w.Append(mkEvent(1, tornBase)); err == nil {
		t.Fatal("joined record acknowledged")
	}
	if writes != appendAttempts {
		t.Fatalf("writes = %d, want %d", writes, appendAttempts)
	}
}

// Separate writers hold separate descriptors, as separate processes do.
// Whatever the interleaving, every acknowledged record is readable and no
// repair leaves a blank line.
func TestConcurrentWritersAmongFragments(t *testing.T) {
	dir := t.TempDir()
	path := fileFor(dir, tornBase)
	const writers, perWriter, fragments = 4, 100, 100
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		acked []string
	)
	for n := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := NewWriter(dir)
			defer w.Close()
			for i := range perWriter {
				ev := mkEvent(i, tornBase)
				ev.ID = fmt.Sprintf("w%d-%d", n, i)
				if _, err := w.Append(ev); err != nil {
					continue
				}
				mu.Lock()
				acked = append(acked, ev.ID)
				mu.Unlock()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		for range fragments {
			if _, err := f.WriteString(tornFragment); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()

	read := map[string]bool{}
	if err := StreamAll(dir, func(ev event.Event) error { read[ev.ID] = true; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, id := range acked {
		if !read[id] {
			t.Errorf("acknowledged record %s is unreadable", id)
		}
	}
	checkNoBlankLines(t, path)
}
