// Package spool is the Capture Engine's sealed daily append-only NDJSON
// persistence and reconciliation implementation. Capture Admission is its only
// production writer; hosts and viewers use Capture queries and subscriptions.
package spool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentfirehose/internal/event"
)

// Writer appends events to the daily spool file in Dir.
type Writer struct {
	Dir   string
	now   func() time.Time
	newID func() string
	write func(*os.File, []byte) (int, error)

	mu       sync.Mutex
	dirReady bool
	curDay   string
	curPath  string
	curFile  *os.File
	curInfo  os.FileInfo
	readBuf  []byte // reused to read each append back
}

func NewWriter(dir string) *Writer {
	return NewWriterWithSeams(dir, time.Now, event.NewID)
}

// NewWriterWithSeams constructs sealed deterministic persistence for Capture
// Engine tests without exposing clocks or identifiers through the public API.
func NewWriterWithSeams(dir string, now func() time.Time, newID func() string) *Writer {
	return &Writer{Dir: dir, now: now, newID: newID, write: (*os.File).Write}
}

func fileFor(dir string, t time.Time) string {
	return filepath.Join(dir, t.UTC().Format("2006-01-02")+".ndjson")
}

// ErrRecordTooLarge means the serialized line cannot be read back. No bytes
// have been written, so Admission can substitute a warning.
var ErrRecordTooLarge = errors.New("spool: record exceeds reader limit")

// Append writes ev as one NDJSON line to today's spool file and returns the
// exact event represented by that durable record. The caller's value is not
// mutated. Callers that need repository identity must Enrich before privacy
// redaction and Append.
func (w *Writer) Append(ev event.Event) (event.Event, error) {
	if err := ev.Validate(); err != nil {
		return event.Event{}, err
	}
	if ev.ID == "" {
		ev.ID = w.newID()
	}
	if ev.CaptureTime == nil {
		captured := w.now().UTC()
		ev.CaptureTime = &captured
	}
	if ev.SchemaVersion == 0 {
		ev.SchemaVersion = event.CurrentSchemaVersion
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return event.Event{}, fmt.Errorf("spool: marshal: %w", err)
	}
	if len(data)+1 > maxRecordBytes { // readLineInto counts the newline too.
		return event.Event{}, ErrRecordTooLarge
	}
	day := ev.Time.UTC().Format("2006-01-02")
	line := append(data, '\n')

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.curFile != nil && w.curDay == day {
		fi, statErr := os.Stat(w.curPath)
		if statErr != nil || w.curInfo == nil || !os.SameFile(fi, w.curInfo) {
			_ = w.curFile.Close()
			w.curFile = nil
			w.curInfo = nil
			if statErr != nil {
				w.dirReady = false
			}
		}
	}
	if w.curFile == nil || w.curDay != day {
		if w.curFile != nil {
			_ = w.curFile.Close()
			w.curFile = nil
			w.curInfo = nil
		}
		if !w.dirReady {
			if err := os.MkdirAll(w.Dir, 0o755); err != nil {
				return event.Event{}, fmt.Errorf("spool: mkdir: %w", err)
			}
			w.dirReady = true
		}
		path := filepath.Join(w.Dir, day+".ndjson")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
		if err != nil {
			// Directory may have been removed; retry after MkdirAll once.
			if mkErr := os.MkdirAll(w.Dir, 0o755); mkErr != nil {
				return event.Event{}, fmt.Errorf("spool: mkdir: %w", mkErr)
			}
			f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
			if err != nil {
				return event.Event{}, fmt.Errorf("spool: open: %w", err)
			}
		}
		fi, _ := f.Stat()
		w.curFile = f
		w.curDay = day
		w.curPath = path
		w.curInfo = fi
	}
	if err := w.appendOwnLine(line); err != nil {
		_ = w.curFile.Close()
		w.curFile = nil
		w.curInfo = nil
		return event.Event{}, err
	}
	return ev, nil
}

// appendAttempts bounds how often one record is written before giving up.
const appendAttempts = 3

const readBackBytes = 32 << 10

// appendOwnLine appends line to the open day file until it reads back whole on a
// line of its own. A write cut short in any process (disk full, crash, kill)
// leaves a fragment with no newline, which swallows whatever is appended
// next; that copy is unreadable, so line is appended again. Checking after the
// write covers a fragment that arrives at any moment before it, without a lock,
// and the file is only ever appended to.
func (w *Writer) appendOwnLine(line []byte) error {
	for range appendAttempts {
		if _, err := w.write(w.curFile, line); err != nil {
			return err
		}
		ok, err := w.onOwnLine(line)
		if err != nil {
			// The bytes were written; only the check failed. Reporting failure
			// would make the caller store a record that is already visible, so
			// accept it unverified and start the next append on a new handle.
			_ = w.curFile.Close()
			w.curFile = nil
			w.curInfo = nil
			return nil
		}
		if ok {
			return nil
		}
	}
	return fmt.Errorf("spool: record not on its own line after %d appends", appendAttempts)
}

// onOwnLine reports whether line, just written, is intact at the end of that
// write and begins the file or follows a newline. With O_APPEND the file
// position after a write is the end of that write, however many processes are
// appending. The whole record is compared because os.File.Write retries a short
// write: another process can append in between, and a newline of its own can
// then sit exactly one record length before the end.
func (w *Writer) onOwnLine(line []byte) (bool, error) {
	end, err := w.curFile.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, fmt.Errorf("spool: verify: %w", err)
	}
	start := end - int64(len(line))
	if start < 0 {
		return false, nil
	}
	if w.readBuf == nil {
		w.readBuf = make([]byte, readBackBytes)
	}
	for off := max(start-1, 0); off < end; {
		chunk := w.readBuf[:min(int64(len(w.readBuf)), end-off)]
		if _, err := w.curFile.ReadAt(chunk, off); err != nil {
			return false, fmt.Errorf("spool: verify: %w", err)
		}
		if off < start {
			if chunk[0] != '\n' {
				return false, nil
			}
			chunk, off = chunk[1:], start
		}
		if !bytes.HasPrefix(line[off-start:], chunk) {
			return false, nil
		}
		off += int64(len(chunk))
	}
	return true, nil
}

// Close releases any cached open spool file descriptor. Subsequent Append calls
// reopen the active daily file lazily.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.curFile == nil {
		return nil
	}
	err := w.curFile.Close()
	w.curFile = nil
	w.curInfo = nil
	return err
}

// spoolFiles returns the .ndjson files in dir, oldest first.
func spoolFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".ndjson") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files) // YYYY-MM-DD names sort chronologically
	return files, nil
}

// ReadLastN returns up to n most recent events across spool files, oldest first.
// It scans from the end of the newest files backwards in bounded chunks so small
// queries do not read or decode entire multi-hundred-MB daily files.
func ReadLastN(dir string, n int) ([]event.Event, error) {
	if n <= 0 {
		return nil, nil
	}
	files, err := spoolFiles(dir)
	if err != nil {
		return nil, err
	}
	var all []event.Event
	// Read newest files first, taking at most the remaining needed events per file.
	for i := len(files) - 1; i >= 0 && len(all) < n; i-- {
		need := n - len(all)
		evs, err := readLastNFile(files[i], need)
		if err != nil {
			return nil, err
		}
		all = append(evs, all...)
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, nil
}

const reverseReadChunkBytes = 64 << 10

// readLastNFile returns up to need most recent parseable events from path,
// oldest first, by scanning backwards from EOF in 64 KiB chunks.
func readLastNFile(path string, need int) ([]event.Event, error) {
	if need <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	offset := fi.Size()
	if offset == 0 {
		return nil, nil
	}

	capHint := need
	if capHint > 1024 {
		capHint = 1024
	}
	rev := make([]event.Event, 0, capHint)
	var chunks [][]byte // suffix pieces of the line spanning the chunk boundary, newest first
	carryLen := 0       // byte count of the spanning line, including its trailing '\n' when present
	oversized := false

	decodeAndKeep := func(line []byte) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) == 0 {
			return
		}
		var ev event.Event
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		rev = append(rev, ev)
	}

	flushCarry := func(prefix []byte) {
		totalLen := carryLen + len(prefix)
		if oversized || totalLen > maxRecordBytes {
			chunks = chunks[:0]
			carryLen = 0
			oversized = false
			return
		}
		if len(chunks) == 0 {
			if len(prefix) > 0 {
				decodeAndKeep(prefix)
			}
			carryLen = 0
			return
		}
		fullLen := len(prefix)
		for _, c := range chunks {
			fullLen += len(c)
		}
		joined := make([]byte, 0, fullLen)
		joined = append(joined, prefix...)
		for i := len(chunks) - 1; i >= 0; i-- {
			joined = append(joined, chunks[i]...)
		}
		decodeAndKeep(joined)
		chunks = chunks[:0]
		carryLen = 0
		oversized = false
	}

	buf := make([]byte, reverseReadChunkBytes)
	for offset > 0 && len(rev) < need {
		readSize := int64(len(buf))
		if offset < readSize {
			readSize = offset
		}
		offset -= readSize
		chunk := buf[:readSize]
		n, err := f.ReadAt(chunk, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		chunk = chunk[:n]
		if len(chunk) == 0 {
			continue
		}

		lastNL := bytes.LastIndexByte(chunk, '\n')
		if lastNL < 0 {
			if !oversized {
				carryLen += len(chunk)
				if carryLen > maxRecordBytes {
					oversized = true
					chunks = chunks[:0]
				} else {
					chunks = append(chunks, bytes.Clone(chunk))
				}
			}
			continue
		}

		// Bytes after lastNL complete the line accumulating in chunks.
		flushCarry(chunk[lastNL+1:])
		if len(rev) >= need {
			break
		}

		// Walk remaining complete lines inside chunk[:lastNL], newest first.
		end := lastNL
		for end > 0 && len(rev) < need {
			prevNL := bytes.LastIndexByte(chunk[:end], '\n')
			if prevNL < 0 {
				carryLen = end + 1 // +1 for the '\n' at chunk[end]
				if carryLen > maxRecordBytes {
					oversized = true
					chunks = chunks[:0]
				} else {
					oversized = false
					chunks = append(chunks[:0], bytes.Clone(chunk[:end]))
				}
				break
			}
			if end-prevNL <= maxRecordBytes {
				decodeAndKeep(chunk[prevNL+1 : end])
			}
			end = prevNL
		}
		if end == 0 && len(rev) < need {
			// chunk[0] == '\n' terminates the line ending in the previous chunk.
			carryLen = 1
			oversized = false
			chunks = chunks[:0]
		}
	}

	if offset == 0 && len(rev) < need && (len(chunks) > 0 || carryLen > 0) {
		flushCarry(nil)
	}

	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

// StreamAll streams every parseable physical spool record oldest first without
// holding the spool in memory. Matches ordinary reader/export semantics: retains
// stable-ID duplicates and skips oversized or unparseable lines.
func StreamAll(dir string, yield func(event.Event) error) error {
	files, err := spoolFiles(dir)
	if err != nil {
		return err
	}
	var scratch []byte
	for _, path := range files {
		scratch, err = streamFileAll(path, scratch, yield)
		if err != nil {
			return err
		}
	}
	return nil
}

func streamFileAll(path string, scratch []byte, yield func(event.Event) error) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return scratch, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	for {
		var line []byte
		line, _, scratch, err = readLineInto(reader, true, scratch)
		if errors.Is(err, io.EOF) {
			return scratch, nil
		}
		if errors.Is(err, errOversizedRecord) {
			continue
		}
		if err != nil {
			return scratch, err
		}
		var ev event.Event
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if err := yield(ev); err != nil {
			return scratch, err
		}
	}
}

// ReadLastDistinctN returns up to n recent logical events, oldest first. It
// starts with a bounded physical window and expands only when crash-window
// replay duplicates leave fewer than n stable IDs.
func ReadLastDistinctN(dir string, n int) ([]event.Event, error) {
	if n <= 0 {
		return nil, nil
	}
	physicalLimit := n
	for {
		events, err := ReadLastN(dir, physicalLimit)
		if err != nil {
			return nil, err
		}
		deduplicated := deduplicateStableIDs(events)
		if len(deduplicated) >= n {
			return deduplicated[len(deduplicated)-n:], nil
		}
		if len(events) < physicalLimit {
			return deduplicated, nil
		}
		if physicalLimit > int(^uint(0)>>1)/2 {
			return deduplicated, nil
		}
		physicalLimit *= 2
	}
}

func deduplicateStableIDs(events []event.Event) []event.Event {
	seen := make(map[string]bool, len(events))
	out := make([]event.Event, 0, len(events))
	for _, ev := range events {
		if ev.ID != "" && seen[ev.ID] {
			continue
		}
		if ev.ID != "" {
			seen[ev.ID] = true
		}
		out = append(out, ev)
	}
	return out
}

// ReadDays returns all events from the named UTC day files (YYYY-MM-DD),
// oldest first. Missing files are skipped so callers can pass index-derived
// day lists without racing file rotation.
func ReadDays(dir string, days []string) ([]event.Event, error) {
	sorted := append([]string(nil), days...)
	sort.Strings(sorted) // day names sort chronologically
	var all []event.Event
	for _, day := range sorted {
		evs, err := readFile(filepath.Join(dir, day+".ndjson"))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		all = append(all, evs...)
	}
	return all, nil
}

func readFile(path string) ([]event.Event, error) { return readFileReport(path, func() {}) }

// ReadForProjection reports skipped records without changing the ordinary
// reader/export contract. Gaps describe missing evidence, not captured events.
func ReadForProjection(dir string) ([]event.Event, bool, error) {
	files, err := spoolFiles(dir)
	if err != nil {
		return nil, false, err
	}
	all := []event.Event{}
	gaps := false
	for _, file := range files {
		evs, err := readFileReport(file, func() { gaps = true })
		if err != nil {
			return nil, gaps, err
		}
		for _, ev := range evs {
			if ev.Validate() != nil {
				gaps = true
				continue
			}
			all = append(all, ev)
		}
	}
	return all, gaps, nil
}

// SpoolDayFiles returns the sorted daily .ndjson spool file paths in dir,
// oldest first. A missing directory yields nil, nil.
func SpoolDayFiles(dir string) ([]string, error) {
	return spoolFiles(dir)
}

// slimProjectionEvent decodes all envelope fields needed by Projection while
// leaving payload and raw as RawMessage so unused multi-KB fields are skipped.
type slimProjectionEvent struct {
	SchemaVersion   int              `json:"schema_version,omitempty"`
	ID              string           `json:"id"`
	Time            time.Time        `json:"time"`
	SourceTime      *time.Time       `json:"source_time,omitempty"`
	CaptureTime     *time.Time       `json:"capture_time,omitempty"`
	Source          string           `json:"source"`
	Agent           string           `json:"agent,omitempty"`
	SessionID       string           `json:"session_id,omitempty"`
	TraceID         string           `json:"trace_id,omitempty"`
	TurnID          string           `json:"turn_id,omitempty"`
	CallID          string           `json:"call_id,omitempty"`
	UpstreamEventID string           `json:"upstream_event_id,omitempty"`
	PromptID        string           `json:"prompt_id,omitempty"`
	MessageID       string           `json:"message_id,omitempty"`
	ParentID        string           `json:"parent_id,omitempty"`
	RequestID       string           `json:"request_id,omitempty"`
	Sequence        *int64           `json:"sequence,omitempty"`
	Transport       string           `json:"transport,omitempty"`
	SourceVersion   string           `json:"source_version,omitempty"`
	Category        event.Category   `json:"category"`
	Name            string           `json:"name,omitempty"`
	Severity        event.Severity   `json:"severity,omitempty"`
	Summary         string           `json:"summary,omitempty"`
	Repo            string           `json:"repo,omitempty"`
	CWD             string           `json:"cwd,omitempty"`
	RepoID          string           `json:"repo_id,omitempty"`
	WorktreeID      string           `json:"worktree_id,omitempty"`
	JJRepoID        string           `json:"jj_repo_id,omitempty"`
	JJWorkspaceID   string           `json:"jj_workspace_id,omitempty"`
	RootAlias       string           `json:"root_alias,omitempty"`
	Payload         checkedRawObject `json:"payload,omitempty"`
	Raw             checkedRawString `json:"raw,omitempty"`
}

var (
	needleSessionTitle = []byte("session_title")
	needleApplyPatch   = []byte("apply_patch")
	needleUnicodeEsc   = []byte(`\u`)
	errInvalidFieldTyp = errors.New("spool: invalid field type")
)

// checkedRawObject validates every occurrence of the "payload" key (including
// duplicate keys and overflowing JSON numbers) as a JSON object or null without
// allocating map[string]any.
type checkedRawObject struct {
	raw   json.RawMessage
	count int
}

func (c *checkedRawObject) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if trimmed[0] != '{' || hasOverflowJSONNumber(trimmed) {
			return errInvalidFieldTyp
		}
	}
	c.count++
	c.raw = b
	return nil
}

// hasOverflowJSONNumber scans a valid JSON object without allocating and
// reports whether any unquoted JSON number overflows float64 (e.g. 1e999),
// matching encoding/json's map[string]any decode validation.
func hasOverflowJSONNumber(b []byte) bool {
	inString := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inString {
			if c == '\\' {
				i++
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if (c >= '0' && c <= '9') || c == '-' {
			start := i
			hasExp := false
			for i+1 < len(b) {
				nc := b[i+1]
				if (nc >= '0' && nc <= '9') || nc == '.' || nc == '+' || nc == '-' {
					i++
					continue
				}
				if nc == 'e' || nc == 'E' {
					hasExp = true
					i++
					continue
				}
				break
			}
			if hasExp || i-start >= 300 {
				f, err := strconv.ParseFloat(string(b[start:i+1]), 64)
				if err != nil && math.IsInf(f, 0) {
					return true
				}
			}
		}
	}
	return false
}

// checkedRawString validates every occurrence of the "raw" key (including
// duplicate keys in one JSON object) as a JSON string or null without
// allocating a decoded Go string unless required. Matches Go's encoding/json
// string decoding where JSON null preserves any prior string value.
type checkedRawString struct {
	raw json.RawMessage
}

func (c *checkedRawString) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] != '"' {
		return errInvalidFieldTyp
	}
	c.raw = b
	return nil
}

func projectionNeedsRaw(s *slimProjectionEvent) bool {
	return s.Source == "claude-code" && s.Category == event.CategoryShell && strings.HasPrefix(s.Name, "PostToolUse:")
}

func projectionNeedsPayload(s *slimProjectionEvent, rawPayload json.RawMessage) bool {
	trimmed := bytes.TrimSpace(rawPayload)
	if len(trimmed) <= 2 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	if s.Category == event.CategoryFile ||
		s.Category == event.CategoryError ||
		s.Severity == event.SeverityError ||
		s.Category == event.CategoryPrompt {
		return true
	}
	if s.Category == event.CategoryPermission && s.Source == "claude-code" && s.Name == "Notification" {
		return true
	}
	if projectionNeedsRaw(s) {
		return true
	}
	if s.SessionID != "" && bytes.Contains(trimmed, needleSessionTitle) {
		return true
	}
	if s.WorktreeID != "" && bytes.Contains(trimmed, needleApplyPatch) {
		return true
	}
	if (s.SessionID != "" || s.WorktreeID != "") && bytes.Contains(trimmed, needleUnicodeEsc) {
		return true
	}
	return false
}

// ScanFileForProjectionSlim streams one day file into yield, skipping
// decoding of payload maps and raw strings for events whose Projection fold
// does not read them. Reports invalid, type-mismatched, or oversized lines via
// onGap identically to scanFileForProjection. Returning false from yield stops
// scanning immediately.
func ScanFileForProjectionSlim(path string, scratch []byte, onGap func(), yield func(event.Event) bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return scratch, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	for {
		var line []byte
		line, _, scratch, err = readLineInto(reader, true, scratch)
		if errors.Is(err, io.EOF) {
			return scratch, nil
		}
		if errors.Is(err, errOversizedRecord) {
			onGap()
			continue
		}
		if err != nil {
			return scratch, err
		}
		var slim slimProjectionEvent
		if json.Unmarshal(line, &slim) != nil {
			onGap()
			continue
		}
		// Duplicate "payload" keys in one JSON object merge fields (or clear on
		// later null) under encoding/json; fall back to full decoding for exact parity.
		if slim.Payload.count > 1 {
			var ev event.Event
			if json.Unmarshal(line, &ev) != nil || ev.Validate() != nil {
				onGap()
				continue
			}
			if !yield(ev) {
				return scratch, nil
			}
			continue
		}
		ev := event.Event{
			SchemaVersion:   slim.SchemaVersion,
			ID:              slim.ID,
			Time:            slim.Time,
			SourceTime:      slim.SourceTime,
			CaptureTime:     slim.CaptureTime,
			Source:          slim.Source,
			Agent:           slim.Agent,
			SessionID:       slim.SessionID,
			TraceID:         slim.TraceID,
			TurnID:          slim.TurnID,
			CallID:          slim.CallID,
			UpstreamEventID: slim.UpstreamEventID,
			PromptID:        slim.PromptID,
			MessageID:       slim.MessageID,
			ParentID:        slim.ParentID,
			RequestID:       slim.RequestID,
			Sequence:        slim.Sequence,
			Transport:       slim.Transport,
			SourceVersion:   slim.SourceVersion,
			Category:        slim.Category,
			Name:            slim.Name,
			Severity:        slim.Severity,
			Summary:         slim.Summary,
			Repo:            slim.Repo,
			CWD:             slim.CWD,
			RepoID:          slim.RepoID,
			WorktreeID:      slim.WorktreeID,
			JJRepoID:        slim.JJRepoID,
			JJWorkspaceID:   slim.JJWorkspaceID,
			RootAlias:       slim.RootAlias,
		}
		if ev.Validate() != nil {
			onGap()
			continue
		}
		if projectionNeedsPayload(&slim, slim.Payload.raw) {
			if json.Unmarshal(slim.Payload.raw, &ev.Payload) != nil {
				onGap()
				continue
			}
		}
		if len(slim.Raw.raw) > 0 && projectionNeedsRaw(&slim) {
			if json.Unmarshal(slim.Raw.raw, &ev.Raw) != nil {
				onGap()
				continue
			}
		}
		if !yield(ev) {
			return scratch, nil
		}
	}
}

// ScanForProjection streams the same records ReadForProjection returns, in
// the same order, to yield without holding the spool in memory. Oversized,
// undecodable, or invalid records are reported through onGap exactly where
// ReadForProjection reports gaps. A missing dir is empty; a listed file that
// cannot be opened (including one removed after listing) is an error.
func ScanForProjection(dir string, onGap func(), yield func(event.Event)) error {
	files, err := spoolFiles(dir)
	if err != nil {
		return err
	}
	var scratch []byte
	for _, file := range files {
		if scratch, err = scanFileForProjection(file, scratch, onGap, yield); err != nil {
			return err
		}
	}
	return nil
}

func scanFileForProjection(path string, scratch []byte, onGap func(), yield func(event.Event)) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return scratch, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	for {
		var line []byte
		line, _, scratch, err = readLineInto(reader, true, scratch)
		if errors.Is(err, io.EOF) {
			return scratch, nil
		}
		if errors.Is(err, errOversizedRecord) {
			onGap()
			continue
		}
		if err != nil {
			return scratch, err
		}
		// line is backed by scratch and overwritten by the next record. That
		// is safe because json.Unmarshal copies every string it decodes into
		// ev (Event has no []byte or json.RawMessage fields), so no yielded
		// event aliases the buffer.
		var ev event.Event
		if json.Unmarshal(line, &ev) != nil || ev.Validate() != nil {
			onGap()
			continue
		}
		yield(ev)
	}
}

func readFileReport(path string, onGap func()) ([]event.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var evs []event.Event
	reader := bufio.NewReader(f)
	for {
		line, _, err := readLine(reader, true)
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errOversizedRecord) {
			onGap()
			continue
		}
		if err != nil {
			return nil, err
		}
		var ev event.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			onGap()
			continue // ordinary reader semantics still skip bad lines
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

// Tailer polls the spool directory and delivers newly appended events.
type Tailer struct {
	Dir              string
	Interval         time.Duration
	FullScanInterval time.Duration
	offsets          map[string]int64
	primed           bool
	hotFiles         []string
	lastFullScan     time.Time
	dirModTime       time.Time
	now              func() time.Time
}

const (
	defaultTailerFullScanInterval = 10 * time.Second
	tailerHotFileCount            = 2
	tailerCoarseMtimeGuard        = time.Second
)

func NewTailer(dir string, interval time.Duration) *Tailer {
	return &Tailer{
		Dir:              dir,
		Interval:         interval,
		FullScanInterval: defaultTailerFullScanInterval,
		offsets:          map[string]int64{},
	}
}

func (t *Tailer) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func recentTailFiles(files []string) []string {
	if len(files) <= tailerHotFileCount {
		return append([]string(nil), files...)
	}
	return append([]string(nil), files[len(files)-tailerHotFileCount:]...)
}

// Prime records current file sizes so Run only streams lines appended after
// this call. Calling it before Run pins the snapshot boundary: a caller can
// read the spool (e.g. an index rebuild) after Prime without losing events
// appended in between. Not safe to call concurrently with Run.
func (t *Tailer) Prime() {
	if t.primed {
		return
	}
	t.primed = true
	if t.offsets == nil {
		t.offsets = map[string]int64{}
	}
	if di, err := os.Stat(t.Dir); err == nil {
		t.dirModTime = di.ModTime()
	}
	if files, err := spoolFiles(t.Dir); err == nil {
		t.hotFiles = recentTailFiles(files)
		t.lastFullScan = t.clock()
		for _, f := range files {
			if fi, err := os.Stat(f); err == nil {
				t.offsets[f] = fi.Size()
			}
		}
	}
}

// Run polls until ctx is done, sending new events (and meta/warn events for
// unparseable lines) on ch. Files existing at start are skipped to their end
// unless Prime already pinned an earlier boundary.
func (t *Tailer) Run(ctx context.Context, ch chan<- event.Event) {
	t.RunAck(ctx, func(ev event.Event) error {
		select {
		case ch <- ev:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// RunAck polls until ctx is done and advances each file offset only after
// deliver acknowledges the record. Capture reconciliation uses this to retry a
// durable record after a transient Projection failure.
func (t *Tailer) RunAck(ctx context.Context, deliver func(event.Event) error) {
	t.Prime()
	ticker := time.NewTicker(t.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.pollAck(deliver)
		}
	}
}

// maxRecordBytes caps a single NDJSON record including its newline. It sits above the
// 5 MiB large-record round-trip tests while still bounding live-tail memory.
const maxRecordBytes = 8 << 20

var errOversizedRecord = errors.New("spool: oversized record")

func (t *Tailer) pollAck(deliver func(event.Event) error) {
	if t.offsets == nil {
		t.offsets = map[string]int64{}
	}
	now := t.clock()
	fullInterval := t.FullScanInterval
	if fullInterval <= 0 {
		fullInterval = defaultTailerFullScanInterval
	}
	needFull := t.lastFullScan.IsZero() || now.Sub(t.lastFullScan) >= fullInterval || len(t.hotFiles) == 0
	var nextDirMod time.Time
	hasDirMod := false
	if di, err := os.Stat(t.Dir); err != nil {
		needFull = true
	} else {
		nextDirMod = di.ModTime()
		hasDirMod = true
		if !nextDirMod.Equal(t.dirModTime) || now.Sub(nextDirMod) <= tailerCoarseMtimeGuard {
			needFull = true
		}
	}
	var files []string
	if needFull {
		var err error
		files, err = spoolFiles(t.Dir)
		if err != nil {
			return
		}
		if hasDirMod {
			t.dirModTime = nextDirMod
		}
		t.hotFiles = recentTailFiles(files)
		t.lastFullScan = now
	} else {
		files = t.hotFiles
	}
	for _, path := range files {
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		off := t.offsets[path]
		if fi.Size() <= off {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		if _, err := f.Seek(off, 0); err != nil {
			f.Close()
			continue
		}
		reader := bufio.NewReader(f)
		read := off
		for {
			recordStart := read
			line, consumed, readErr := readLine(reader, false)
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil && !errors.Is(readErr, errOversizedRecord) {
				break
			}
			read += consumed
			var ev event.Event
			var perr error
			if errors.Is(readErr, errOversizedRecord) {
				captured := time.Now().UTC()
				ev = event.Event{
					ID:          event.NewID(),
					Time:        captured,
					CaptureTime: &captured,
					Source:      "firehose",
					Category:    event.CategoryMeta,
					Name:        "parse-error",
					Severity:    event.SeverityWarn,
					Summary:     fmt.Sprintf("oversized spool record in %s (>%d bytes)", filepath.Base(path), maxRecordBytes),
				}
			} else {
				ev, perr = parseLine(line)
				if perr != nil {
					captured := time.Now().UTC()
					ev = event.Event{
						ID:          event.NewID(),
						Time:        captured,
						CaptureTime: &captured,
						Source:      "firehose",
						Category:    event.CategoryMeta,
						Name:        "parse-error",
						Severity:    event.SeverityWarn,
						Summary:     fmt.Sprintf("unparseable spool line in %s: %v", filepath.Base(path), perr),
					}
				}
			}
			if err := deliver(ev); err != nil {
				t.offsets[path] = recordStart
				break
			}
			t.offsets[path] = read
		}
		f.Close()
	}
}

// readLine returns one record and the exact number of bytes consumed. Snapshot
// readers accept a legacy final record without a newline; live tailers leave
// unfinished records unconsumed so a later append can complete them. Records
// larger than maxRecordBytes are quarantined: the remainder through the next
// newline (or EOF) is consumed and errOversizedRecord is returned.
func readLine(reader *bufio.Reader, acceptFinal bool) ([]byte, int64, error) {
	line, consumed, _, err := readLineInto(reader, acceptFinal, nil)
	return line, consumed, err
}

// readLineInto is readLine backed by a caller-owned scratch buffer. It returns
// the buffer to pass to the next call; the returned line aliases it and is
// valid only until then. On an oversized record the incoming scratch is
// returned, so a reallocation past maxRecordBytes is not retained.
func readLineInto(reader *bufio.Reader, acceptFinal bool, scratch []byte) ([]byte, int64, []byte, error) {
	raw := scratch[:0]
	for {
		chunk, err := reader.ReadSlice('\n')
		raw = append(raw, chunk...)
		if len(raw) > maxRecordBytes {
			consumed := int64(len(raw))
			if len(chunk) == 0 || chunk[len(chunk)-1] != '\n' {
				skipped, skipErr := discardThroughNewline(reader)
				consumed += skipped
				if skipErr != nil && !errors.Is(skipErr, io.EOF) {
					return nil, consumed, scratch, skipErr
				}
			}
			return nil, consumed, scratch, errOversizedRecord
		}
		if err == nil {
			line := bytes.TrimSuffix(raw, []byte{'\n'})
			line = bytes.TrimSuffix(line, []byte{'\r'})
			return line, int64(len(raw)), raw, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(raw) == 0 || !acceptFinal {
				return nil, 0, raw, io.EOF
			}
			line := bytes.TrimSuffix(raw, []byte{'\r'})
			return line, int64(len(raw)), raw, nil
		}
		return nil, 0, raw, err
	}
}

func discardThroughNewline(reader *bufio.Reader) (int64, error) {
	var n int64
	for {
		chunk, err := reader.ReadSlice('\n')
		n += int64(len(chunk))
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			return n, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return n, err
	}
}

func parseLine(line []byte) (event.Event, error) {
	var ev event.Event
	if err := json.Unmarshal(line, &ev); err != nil {
		return ev, err
	}
	if err := ev.Validate(); err != nil {
		return ev, err
	}
	return ev, nil
}

// Prefilter narrows ScanDay decoding using the raw bytes of each record. A
// record is decoded only when, for every group, it contains at least one of
// the group's alternatives. It is a superset filter: it may let through records
// the caller's own predicate later rejects, but never drops a record that
// carries one of the alternatives written by this package's Writer.
type Prefilter [][][]byte

func (p Prefilter) admits(line []byte) bool {
	for _, group := range p {
		found := false
		for _, needle := range group {
			if bytes.Contains(line, needle) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// IdentityNeedles returns the encoded JSON string form of each identity value,
// for use as a Prefilter group. ok is false when any value cannot be located
// reliably in raw bytes (empty, non-ASCII, control, or characters a JSON
// encoder may escape), in which case the caller must not prefilter on the group.
func IdentityNeedles(values []string) ([][]byte, bool) {
	needles := make([][]byte, 0, len(values))
	for _, v := range values {
		if v == "" {
			return nil, false
		}
		for i := 0; i < len(v); i++ {
			c := v[i]
			if c < 0x20 || c > 0x7e || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
				return nil, false
			}
		}
		needles = append(needles, []byte(`"`+v+`"`))
	}
	return needles, true
}

// scanCheckInterval bounds how many records ScanDay reads between context checks.
const scanCheckInterval = 128

// ScanDay streams the validated events of one UTC day file (YYYY-MM-DD) to
// yield in file order, without holding the file in memory. A missing day is
// empty. Unreadable, oversized, or invalid records are skipped and reported
// through onGap; a record the filter rejects is never decoded and so is never
// reported. The context is checked between records, so cancellation stops a
// large file promptly with ctx.Err().
func ScanDay(ctx context.Context, dir, day string, filter Prefilter, onGap func(), yield func(event.Event)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(dir, day+".ndjson"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	var scratch []byte
	for n := 1; ; n++ {
		if n%scanCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		var line []byte
		line, _, scratch, err = readLineInto(reader, true, scratch)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, errOversizedRecord) {
			onGap()
			continue
		}
		if err != nil {
			return err
		}
		if !filter.admits(line) {
			continue
		}
		var ev event.Event
		if json.Unmarshal(line, &ev) != nil || ev.Validate() != nil {
			onGap()
			continue
		}
		yield(ev)
	}
}
