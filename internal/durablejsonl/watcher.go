// Package durablejsonl provides crash-safe tailing for append-oriented JSONL
// sources. It checkpoints parser context and offsets only after the mapped
// event has been accepted by the durable sink.
package durablejsonl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"agentfirehose/internal/event"
)

const (
	maxFingerprintLine       = 1 << 20
	defaultWALCompactBytes   = 512 << 10
	defaultWALCompactRecords = 2000
	defaultWALSyncBatch      = 64
	defaultFullScanInterval  = 15 * time.Second
	defaultHotFileWindow     = 24 * time.Hour
)

// discoveryClockTolerance guards new-file discovery against filesystem mtime
// granularity: Linux's coarse clock lags time.Now() by a jiffy (observed
// ~1ms, spec allows ~10ms), and network/virtualized filesystems can be
// coarser still. One second dwarfs every known lag while keeping genuinely
// old moved-in files (hours or days) safely on the baseline path.
const discoveryClockTolerance = time.Second

// Parser maps one source line and serializes the source-specific context
// required to parse the next line.
type Parser interface {
	ParseLine([]byte) (*event.Event, error)
	Snapshot() (json.RawMessage, error)
}

// Options defines one durable source without coupling the watcher to its
// native schema.
type Options struct {
	Root             string
	StatePath        string
	Interval         time.Duration
	FullScanInterval time.Duration
	Match            func(path string, entry os.DirEntry) bool
	NewParser        func(snapshot json.RawMessage) (Parser, error)
	Sink             func(event.Event) error
	ParseWarning     func(snapshot json.RawMessage, err error) event.Event
	CaptureWarning   func(err error) event.Event
}

type cursorFile struct {
	Offset       int64           `json:"offset"`
	Parser       json.RawMessage `json:"parser,omitempty"`
	Identity     string          `json:"identity,omitempty"`
	LastLineHash string          `json:"last_line_hash,omitempty"`
	PendingID    string          `json:"pending_id,omitempty"`
	PendingNext  int64           `json:"pending_next,omitempty"`
}

type cursorState struct {
	Epoch       string                `json:"epoch,omitempty"`
	SavedAt     time.Time             `json:"saved_at"`
	DiscoveryAt time.Time             `json:"discovery_at,omitempty"`
	Files       map[string]cursorFile `json:"files"`
}

type walEntry struct {
	Epoch       string     `json:"epoch,omitempty"`
	Path        string     `json:"path"`
	Cursor      cursorFile `json:"cursor"`
	SavedAt     time.Time  `json:"saved_at,omitempty"`
	DiscoveryAt time.Time  `json:"discovery_at,omitempty"`
}

type fileState struct {
	offset        int64
	parser        Parser
	identity      string
	lastLineHash  string
	dirtySkipped  bool
	needsRecovery bool
}

type fileStamp struct {
	size    int64
	modTime time.Time
}

// Watcher tails all files selected by Match under Root.
type Watcher struct {
	options              Options
	state                cursorState
	files                map[string]*fileState
	observed             map[string]fileStamp
	warned               map[string]bool
	discoveryWatermark   time.Time
	firstLineFingerprint func(string) (string, error)
	lastLineFingerprint  func(string, int64) (string, error)
	loaded               bool

	walFile           *os.File
	walBytes          int64
	walRecords        int
	walUnsynced       int
	walNeedsNewline   bool
	walDirSynced      bool
	walCompactBytes   int64
	walCompactRecords int

	now          func() time.Time
	lastFullScan time.Time
	hotPaths     []string
	watchedDirs  map[string]time.Time
	fullScans    int
}

// New constructs a watcher. Initialize performs filesystem work.
func New(options Options) *Watcher {
	return &Watcher{
		options:              options,
		files:                map[string]*fileState{},
		observed:             map[string]fileStamp{},
		warned:               map[string]bool{},
		firstLineFingerprint: firstLineHash,
		lastLineFingerprint:  lastLineHashBefore,
		walCompactBytes:      defaultWALCompactBytes,
		walCompactRecords:    defaultWALCompactRecords,
		watchedDirs:          map[string]time.Time{},
	}
}

func (w *Watcher) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// Close releases any open WAL file descriptor.
func (w *Watcher) Close() error {
	if w.walFile == nil {
		return nil
	}
	err := w.walFile.Close()
	w.walFile = nil
	return err
}

func (w *Watcher) walPath() string {
	if w.options.StatePath == "" {
		return ""
	}
	return w.options.StatePath + ".wal"
}

// Loaded reports whether Initialize has established a usable checkpoint.
func (w *Watcher) Loaded() bool {
	return w.loaded
}

// Initialize loads a checkpoint or baselines pre-existing matched files.
func (w *Watcher) Initialize() error {
	if w.loaded {
		return nil
	}
	if w.options.Match == nil {
		return errors.New("durablejsonl: file matcher is required")
	}
	if w.options.NewParser == nil {
		return errors.New("durablejsonl: parser factory is required")
	}
	w.state = cursorState{Files: map[string]cursorFile{}}
	w.files = map[string]*fileState{}
	w.observed = map[string]fileStamp{}

	data, err := os.ReadFile(w.options.StatePath)
	switch {
	case err == nil:
		if decodeErr := json.Unmarshal(data, &w.state); decodeErr != nil {
			quarantinePath, renameErr := w.quarantineCorruptState()
			if renameErr != nil {
				return renameErr
			}
			if err := w.initializeBaseline(); err != nil {
				return err
			}
			w.Report(fmt.Errorf("corrupt cursor quarantined at %s: %w", filepath.Base(quarantinePath), decodeErr))
			return nil
		}
		if w.state.Files == nil {
			w.state.Files = map[string]cursorFile{}
		}
		needsCleanWAL, walErr := w.replayWAL()
		if walErr != nil {
			return walErr
		}
		w.discoveryWatermark = w.state.DiscoveryAt
		if w.discoveryWatermark.IsZero() {
			w.discoveryWatermark = w.state.SavedAt
		}
		pruned := w.pruneMissingLocked()
		for path, cursor := range w.state.Files {
			parser, parserErr := w.options.NewParser(cursor.Parser)
			if parserErr != nil {
				quarantinePath, renameErr := w.quarantineCorruptState()
				if renameErr != nil {
					return renameErr
				}
				if err := w.initializeBaseline(); err != nil {
					return err
				}
				w.Report(fmt.Errorf(
					"corrupt parser checkpoint quarantined at %s for %s: %w",
					filepath.Base(quarantinePath),
					filepath.Base(path),
					parserErr,
				))
				return nil
			}
			w.files[path] = &fileState{
				offset:       cursor.Offset,
				parser:       parser,
				identity:     cursor.Identity,
				lastLineHash: cursor.LastLineHash,
			}
		}
		if pruned || needsCleanWAL || w.state.Epoch == "" || w.shouldCompact() {
			// Best-effort compaction on load so stale entries shrink, legacy
			// snapshots receive an epoch, and any truncated or superseded WAL
			// is cleaned before new O_APPEND writes land.
			_ = w.compact()
		}
	case os.IsNotExist(err):
		return w.initializeBaseline()
	default:
		return err
	}
	w.loaded = true
	return nil
}

func (w *Watcher) replayWAL() (bool, error) {
	path := w.walPath()
	if path == "" {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	var bytesRead int64
	var records int
	hasPartialTail := false
	hasStaleEpoch := false
	snapshotSavedAt := w.state.SavedAt
	for {
		line, readErr := reader.ReadBytes('\n')
		if errors.Is(readErr, io.EOF) {
			// An incomplete trailing line without '\n' indicates a crash
			// mid-write; ignore it safely and truncate/compact before appending.
			if len(line) > 0 {
				hasPartialTail = true
			}
			break
		}
		if readErr != nil {
			_ = f.Close()
			return false, readErr
		}
		bytesRead += int64(len(line))
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var entry walEntry
		if json.Unmarshal(line, &entry) != nil || entry.Path == "" {
			// Ignore malformed WAL records rather than discarding the snapshot.
			continue
		}
		// Only apply WAL entries matching the loaded snapshot's epoch. For
		// legacy pre-epoch snapshots (both Epoch == ""), also reject entries
		// strictly older than the snapshot's SavedAt (e.g., externally replaced
		// snapshot sitting next to an older WAL).
		if entry.Epoch != w.state.Epoch ||
			(w.state.Epoch == "" && !snapshotSavedAt.IsZero() && !entry.SavedAt.IsZero() && entry.SavedAt.Before(snapshotSavedAt)) {
			hasStaleEpoch = true
			continue
		}
		w.state.Files[entry.Path] = entry.Cursor
		if entry.SavedAt.After(w.state.SavedAt) {
			w.state.SavedAt = entry.SavedAt
		}
		if entry.DiscoveryAt.After(w.state.DiscoveryAt) {
			w.state.DiscoveryAt = entry.DiscoveryAt
		}
		records++
	}
	_ = f.Close()
	if hasPartialTail {
		if truncErr := os.Truncate(path, bytesRead); truncErr != nil {
			w.walNeedsNewline = true
		}
	}
	w.walBytes = bytesRead
	w.walRecords = records
	return hasPartialTail || hasStaleEpoch, nil
}

func (w *Watcher) pruneMissingLocked() bool {
	pruned := false
	for path := range w.state.Files {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			delete(w.state.Files, path)
			delete(w.files, path)
			delete(w.observed, path)
			pruned = true
		}
	}
	return pruned
}

func (w *Watcher) initializeBaseline() error {
	_ = w.Close()
	if wp := w.walPath(); wp != "" {
		_ = os.Remove(wp)
	}
	w.walBytes, w.walRecords, w.walUnsynced = 0, 0, 0
	w.walNeedsNewline = false
	w.walDirSynced = false
	w.state = cursorState{Files: map[string]cursorFile{}}
	w.files = map[string]*fileState{}
	w.observed = map[string]fileStamp{}
	w.discoveryWatermark = time.Now().UTC()
	w.state.DiscoveryAt = w.discoveryWatermark
	for _, path := range w.scan() {
		state, cursor, err := w.baseline(path)
		if err != nil {
			continue
		}
		w.files[path] = state
		w.state.Files[path] = cursor
		if info, statErr := os.Stat(path); statErr == nil {
			w.observed[path] = stampFor(info)
		}
	}
	w.loaded = true
	if err := w.save(); err != nil {
		w.loaded = false
		return err
	}
	return nil
}

func (w *Watcher) quarantineCorruptState() (string, error) {
	_ = w.Close()
	if wp := w.walPath(); wp != "" {
		_ = os.Remove(wp)
	}
	w.walBytes, w.walRecords, w.walUnsynced = 0, 0, 0
	w.walDirSynced = false
	suffix := time.Now().UTC().Format("20060102T150405.000000000Z")
	path := w.options.StatePath + ".corrupt-" + suffix
	return path, os.Rename(w.options.StatePath, path)
}

// Run polls until cancellation. Transient failures retain the checkpoint and
// retry on the next tick.
func (w *Watcher) Run(ctx context.Context) {
	defer func() { _ = w.Close() }()
	if err := w.Initialize(); err != nil {
		w.Report(err)
	} else if err := w.Poll(ctx); err != nil && !errors.Is(err, context.Canceled) {
		w.Report(err)
	}
	interval := w.options.Interval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.Poll(ctx); err != nil && !errors.Is(err, context.Canceled) {
				w.Report(err)
			}
		}
	}
}

// Poll processes every complete newly appended line.
func (w *Watcher) Poll(ctx context.Context) error {
	if err := w.Initialize(); err != nil {
		return err
	}
	paths, pendingDiscovery := w.scanForPoll()
	allProcessed := true
	for _, path := range paths {
		state, ok := w.files[path]
		if !ok {
			info, err := os.Stat(path)
			if err != nil {
				// A single undiscoverable file must not starve the rest of
				// the scan; it is retried on the next poll.
				allProcessed = false
				w.Report(fmt.Errorf("discover %s: %w", filepath.Base(path), err))
				continue
			}
			// The watermark exists to avoid importing history from old files
			// moved into the watched tree — never to classify freshly created
			// files. Linux stamps mtimes from the kernel's coarse clock, which
			// lags time.Now() by up to a few milliseconds, so a file created
			// right after Initialize can stamp before the watermark. Baseline
			// only files clearly older than the watermark; anything inside the
			// tolerance reads from byte zero, and stable IDs deduplicate the
			// bounded double-import that can cause.
			if !w.discoveryWatermark.IsZero() &&
				info.ModTime().Before(w.discoveryWatermark.Add(-discoveryClockTolerance)) {
				state, cursor, err := w.baseline(path)
				if err != nil {
					allProcessed = false
					w.Report(fmt.Errorf("baseline %s: %w", filepath.Base(path), err))
					continue
				}
				w.files[path] = state
				w.state.Files[path] = cursor
				w.observed[path] = stampFor(info)
				if err := w.appendWAL(path, cursor, true); err != nil {
					// State persistence failure stays fatal: advancing without
					// a checkpoint would break append-before-checkpoint.
					return err
				}
				if err := w.maybeCompact(); err != nil {
					return err
				}
				continue
			}
			parser, err := w.options.NewParser(nil)
			if err != nil {
				allProcessed = false
				w.Report(fmt.Errorf("parser for %s: %w", filepath.Base(path), err))
				continue
			}
			state = &fileState{parser: parser}
			w.files[path] = state
		}
		if err := w.ensureRecovered(path, state); err != nil {
			return err
		}
		if err := w.resetIfChanged(path, state); err != nil {
			return err
		}
		if err := w.readAppends(ctx, path, state); err != nil {
			return err
		}
		if _, checkpointed := w.state.Files[path]; !checkpointed {
			allProcessed = false
		}
	}
	if allProcessed && !pendingDiscovery.IsZero() && pendingDiscovery.After(w.state.DiscoveryAt) {
		w.state.DiscoveryAt = pendingDiscovery
	}
	if w.walUnsynced > 0 {
		if err := w.syncWAL(); err != nil {
			return err
		}
		if err := w.maybeCompact(); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watcher) ensureRecovered(path string, state *fileState) error {
	if !state.needsRecovery {
		return nil
	}
	ckpt := w.state.Files[path]
	parser, err := w.options.NewParser(ckpt.Parser)
	if err != nil {
		return err
	}
	state.parser = parser
	state.offset = ckpt.Offset
	state.identity = ckpt.Identity
	state.lastLineHash = ckpt.LastLineHash
	state.dirtySkipped = false
	state.needsRecovery = false
	return nil
}

func (w *Watcher) resetIfChanged(path string, state *fileState) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	stamp := stampFor(info)
	if previous, ok := w.observed[path]; ok && previous == stamp {
		return nil
	}
	changed := info.Size() < state.offset
	if !changed && state.offset > 0 {
		identity, identityErr := w.firstLineFingerprint(path)
		if identityErr != nil {
			w.Report(fmt.Errorf("fingerprint %s: %w", filepath.Base(path), identityErr))
			return nil
		}
		lastHash, lastErr := w.lastLineFingerprint(path, state.offset)
		if lastErr != nil {
			w.Report(fmt.Errorf("fingerprint %s: %w", filepath.Base(path), lastErr))
			return nil
		}
		changed = (state.identity != "" && identity != state.identity) ||
			(state.lastLineHash != "" && lastHash != state.lastLineHash)
	}
	if !changed {
		w.observed[path] = stamp
		return nil
	}
	parser, err := w.options.NewParser(nil)
	if err != nil {
		return err
	}
	state.offset = 0
	state.parser = parser
	state.identity = ""
	state.lastLineHash = ""
	state.dirtySkipped = false
	state.needsRecovery = false
	w.observed[path] = stamp
	w.state.Files[path] = cursorFile{}
	if err := w.appendWAL(path, cursorFile{}, true); err != nil {
		return err
	}
	return w.maybeCompact()
}

func (w *Watcher) readAppends(ctx context.Context, path string, state *fileState) error {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	if _, err := file.Seek(state.offset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(file)
	read := state.offset
	wroteWAL := false
	flushSkipped := func() error {
		if !state.dirtySkipped || state.needsRecovery || w.state.Files[path].PendingID != "" {
			return nil
		}
		after, snapErr := state.parser.Snapshot()
		if snapErr != nil {
			return snapErr
		}
		cursor := cursorFile{
			Offset:       state.offset,
			Parser:       after,
			Identity:     state.identity,
			LastLineHash: state.lastLineHash,
		}
		if err := w.appendWAL(path, cursor, false); err != nil {
			return err
		}
		w.state.Files[path] = cursor
		state.dirtySkipped = false
		wroteWAL = true
		return nil
	}
	finish := func(retErr error) error {
		if flushErr := flushSkipped(); flushErr != nil && retErr == nil {
			retErr = flushErr
		}
		if wroteWAL || w.walUnsynced > 0 {
			if syncErr := w.syncWAL(); syncErr != nil && retErr == nil {
				retErr = syncErr
			}
			if retErr == nil {
				if compactErr := w.maybeCompact(); compactErr != nil {
					retErr = compactErr
				}
			}
		}
		return retErr
	}
	for {
		select {
		case <-ctx.Done():
			return finish(ctx.Err())
		default:
		}
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return finish(nil)
		}
		if err != nil {
			return finish(err)
		}
		next := read + int64(len(line))
		line = bytes.TrimSuffix(line, []byte{'\n'})
		line = bytes.TrimSuffix(line, []byte{'\r'})

		before, err := state.parser.Snapshot()
		if err != nil {
			return finish(err)
		}
		mapped, parseErr := state.parser.ParseLine(line)
		if parseErr != nil {
			restored, restoreErr := w.options.NewParser(before)
			if restoreErr != nil {
				// Restore parser and cursor atomically from the last durable
				// checkpoint only if reconstruction succeeds; otherwise mark
				// needsRecovery so the next poll reconstructs before reading.
				ckpt := w.state.Files[path]
				if p, pErr := w.options.NewParser(ckpt.Parser); pErr == nil {
					state.parser = p
					state.offset = ckpt.Offset
					state.identity = ckpt.Identity
					state.lastLineHash = ckpt.LastLineHash
					state.dirtySkipped = false
					state.needsRecovery = false
				} else {
					state.dirtySkipped = false
					state.needsRecovery = true
				}
				return finish(restoreErr)
			}
			state.parser = restored
			if w.options.ParseWarning != nil {
				warning := w.options.ParseWarning(before, parseErr)
				mapped = &warning
			}
		}

		// Intentionally skipped lines advance cursor state in memory and flush
		// to the WAL in a single batched entry at the next emitted event or EOF.
		if mapped == nil {
			if read == 0 {
				state.identity = hashLine(line)
			}
			state.offset = next
			state.lastLineHash = hashLine(line)
			read = next
			state.dirtySkipped = true
			continue
		}

		current := w.state.Files[path]
		pending := cursorFile{
			Offset:       read,
			Parser:       before,
			Identity:     state.identity,
			LastLineHash: state.lastLineHash,
		}
		if current.PendingID != "" && current.PendingNext == next {
			mapped.ID = current.PendingID
			pending = current
			state.dirtySkipped = false
		} else {
			pending.PendingID = mapped.ID
			pending.PendingNext = next
			// Sync pending record before delivery so PendingID survives host
			// crashes and prevents duplicate random IDs on restart.
			if err := w.appendWAL(path, pending, true); err != nil {
				w.rollbackParser(state, before, path)
				return finish(err)
			}
			w.state.Files[path] = pending
			wroteWAL = true
			state.dirtySkipped = false
		}
		if w.options.Sink != nil {
			if err := w.options.Sink(*mapped); err != nil {
				_ = w.syncWAL()
				w.rollbackParser(state, before, path)
				return err
			}
		}
		after, err := state.parser.Snapshot()
		if err != nil {
			w.rollbackParser(state, before, path)
			return finish(err)
		}
		identity := state.identity
		if read == 0 {
			identity = hashLine(line)
		}
		cursor := cursorFile{
			Offset:       next,
			Parser:       after,
			Identity:     identity,
			LastLineHash: hashLine(line),
		}
		w.state.Files[path] = cursor
		if err := w.appendWAL(path, cursor, false); err != nil {
			w.rollbackParser(state, before, path)
			w.state.Files[path] = pending
			return finish(err)
		}
		wroteWAL = true
		state.dirtySkipped = false
		state.offset = next
		state.identity = identity
		state.lastLineHash = cursor.LastLineHash
		read = next
	}
}

// Report persists a capture warning at most once per successful unique error.
func (w *Watcher) Report(err error) {
	if err == nil || w.options.Sink == nil || w.options.CaptureWarning == nil {
		return
	}
	key := warningKey(err)
	if w.warned[key] {
		return
	}
	if sinkErr := w.options.Sink(w.options.CaptureWarning(err)); sinkErr == nil {
		w.warned[key] = true
	}
}

func warningKey(err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return "fs:" + pathErr.Op
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return "fs:" + linkErr.Op
	}
	return err.Error()
}

// rollbackParser restores the parser to the pre-line snapshot after a
// persistence or sink failure. If the snapshot cannot be rehydrated the
// already-advanced parser is kept instead of a nil one: a live parser cannot
// panic the next poll, the durable cursor still points at the pre-line
// state, and a restart rebuilds cleanly from the checkpoint.
func (w *Watcher) rollbackParser(state *fileState, before json.RawMessage, path string) {
	parser, err := w.options.NewParser(before)
	if err != nil {
		w.Report(fmt.Errorf("rollback parser %s: %w", filepath.Base(path), err))
		return
	}
	state.parser = parser
}

func (w *Watcher) appendWAL(path string, cursor cursorFile, forceSync bool) error {
	walPath := w.walPath()
	if walPath == "" {
		return nil
	}
	if w.state.Epoch == "" {
		if err := w.compact(); err != nil {
			return err
		}
	}
	if w.walFile == nil {
		if err := os.MkdirAll(filepath.Dir(walPath), 0o700); err != nil {
			return err
		}
		_, statErr := os.Stat(walPath)
		created := errors.Is(statErr, fs.ErrNotExist)
		f, err := os.OpenFile(walPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		w.walFile = f
		if created {
			w.walDirSynced = false
		}
	}
	now := time.Now().UTC()
	w.state.SavedAt = now
	data, err := json.Marshal(walEntry{
		Epoch:       w.state.Epoch,
		Path:        path,
		Cursor:      cursor,
		SavedAt:     now,
		DiscoveryAt: w.state.DiscoveryAt,
	})
	if err != nil {
		return err
	}
	if w.walNeedsNewline {
		data = append([]byte{'\n'}, data...)
	}
	data = append(data, '\n')
	n, err := w.walFile.Write(data)
	if err != nil {
		if n > 0 {
			w.walNeedsNewline = true
			_ = w.Close()
		}
		return err
	}
	w.walNeedsNewline = false
	w.walBytes += int64(n)
	w.walRecords++
	w.walUnsynced++
	if forceSync || w.walUnsynced >= defaultWALSyncBatch {
		return w.syncWAL()
	}
	return nil
}

func (w *Watcher) syncWAL() error {
	if w.walFile == nil || w.walUnsynced == 0 {
		return nil
	}
	if err := w.walFile.Sync(); err != nil {
		return err
	}
	if !w.walDirSynced {
		if err := syncParentDir(filepath.Dir(w.walPath())); err != nil {
			return err
		}
		w.walDirSynced = true
	}
	w.walUnsynced = 0
	return nil
}

func (w *Watcher) shouldCompact() bool {
	maxBytes := w.walCompactBytes
	if maxBytes <= 0 {
		maxBytes = defaultWALCompactBytes
	}
	maxRecords := w.walCompactRecords
	if maxRecords <= 0 {
		maxRecords = defaultWALCompactRecords
	}
	return w.walBytes >= maxBytes || w.walRecords >= maxRecords
}

func (w *Watcher) maybeCompact() error {
	if !w.shouldCompact() {
		return nil
	}
	return w.compact()
}

func (w *Watcher) compact() error {
	w.pruneMissingLocked()
	if err := w.save(); err != nil {
		return err
	}
	_ = w.Close()
	if wp := w.walPath(); wp != "" {
		if err := os.Remove(wp); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if truncErr := os.Truncate(wp, 0); truncErr != nil {
				return err
			}
		}
	}
	w.walBytes, w.walRecords, w.walUnsynced = 0, 0, 0
	w.walNeedsNewline = false
	w.walDirSynced = false
	return nil
}

func (w *Watcher) save() error {
	next := w.state
	next.Epoch = event.NewID()
	next.SavedAt = time.Now().UTC()
	if w.options.StatePath == "" {
		w.state.Epoch = next.Epoch
		w.state.SavedAt = next.SavedAt
		return nil
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.options.StatePath), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(w.options.StatePath), ".durable-jsonl-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, w.options.StatePath); err != nil {
		cleanup()
		return err
	}
	w.state.Epoch = next.Epoch
	w.state.SavedAt = next.SavedAt
	return nil
}

func (w *Watcher) baseline(path string) (*fileState, cursorFile, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, cursorFile{}, err
	}
	defer file.Close()
	parser, err := w.options.NewParser(nil)
	if err != nil {
		return nil, cursorFile{}, err
	}
	reader := bufio.NewReader(file)
	var offset int64
	var identity string
	var lastHash string
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, cursorFile{}, err
		}
		offset += int64(len(line))
		line = bytes.TrimSuffix(line, []byte{'\n'})
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if identity == "" {
			identity = hashLine(line)
		}
		lastHash = hashLine(line)
		_, _ = parser.ParseLine(line)
	}
	snapshot, err := parser.Snapshot()
	if err != nil {
		return nil, cursorFile{}, err
	}
	state := &fileState{
		offset:       offset,
		parser:       parser,
		identity:     identity,
		lastLineHash: lastHash,
	}
	cursor := cursorFile{
		Offset:       offset,
		Parser:       snapshot,
		Identity:     identity,
		LastLineHash: lastHash,
	}
	return state, cursor, nil
}

func (w *Watcher) scan() []string {
	var paths []string
	_ = filepath.WalkDir(w.options.Root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && w.options.Match(path, entry) {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	return paths
}

// scanForPoll returns hot files on fast ticks without walking hundreds of cold
// date directories, falling back to a full WalkDir periodically or whenever a
// watched directory's mtime changes (or is within discoveryClockTolerance of now).
// When a full WalkDir runs, it also returns the discoveryStart timestamp so the
// caller advances w.state.DiscoveryAt only after processing every discovered file.
func (w *Watcher) scanForPoll() ([]string, time.Time) {
	now := w.clock()
	root := filepath.Clean(w.options.Root)
	fullInterval := w.options.FullScanInterval
	if fullInterval <= 0 {
		fullInterval = defaultFullScanInterval
	}
	// Cover UTC-12..UTC+14 local-time date subdirectories around now.
	probeDays := []time.Time{now.UTC().AddDate(0, 0, -1), now.UTC(), now.UTC().AddDate(0, 0, 1)}
	needFull := w.lastFullScan.IsZero() || now.Sub(w.lastFullScan) >= fullInterval || len(w.watchedDirs) == 0
	if !needFull {
		for dir, prevMod := range w.watchedDirs {
			info, err := os.Stat(dir)
			if err != nil {
				needFull = true
				break
			}
			mod := info.ModTime()
			if !mod.Equal(prevMod) || now.Sub(mod) <= discoveryClockTolerance {
				needFull = true
				break
			}
		}
	}
	if !needFull {
		for _, day := range probeDays {
			for _, rel := range []string{
				day.Format("2006"),
				filepath.Join(day.Format("2006"), day.Format("01")),
				filepath.Join(day.Format("2006"), day.Format("01"), day.Format("02")),
			} {
				candidate := filepath.Join(root, rel)
				if _, tracked := w.watchedDirs[candidate]; tracked {
					continue
				}
				if _, err := os.Stat(candidate); err == nil {
					needFull = true
					break
				}
			}
			if needFull {
				break
			}
		}
	}
	if !needFull {
		return w.hotPaths, time.Time{}
	}

	var all []string
	var hot []string
	dirs := map[string]time.Time{}
	addDir := func(d string) {
		if d == "" {
			return
		}
		if _, seen := dirs[d]; seen {
			return
		}
		if info, err := os.Stat(d); err == nil {
			dirs[d] = info.ModTime()
		}
	}
	addDir(root)
	discoveryStart := time.Now().UTC()
	walkHadErr := false
	hotCutoff := now.Add(-defaultHotFileWindow)
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			walkHadErr = true
			return nil
		}
		if !w.options.Match(path, entry) {
			return nil
		}
		all = append(all, path)
		info, infoErr := entry.Info()
		if infoErr != nil || !info.ModTime().Before(hotCutoff) {
			hot = append(hot, path)
			for d := filepath.Dir(path); d != "" && d != filepath.Dir(d); d = filepath.Dir(d) {
				addDir(d)
				if d == root {
					break
				}
			}
		}
		return nil
	})
	for _, day := range probeDays {
		for _, rel := range []string{
			day.Format("2006"),
			filepath.Join(day.Format("2006"), day.Format("01")),
			filepath.Join(day.Format("2006"), day.Format("01"), day.Format("02")),
		} {
			addDir(filepath.Join(root, rel))
		}
	}
	sort.Strings(all)
	sort.Strings(hot)
	w.hotPaths = hot
	w.watchedDirs = dirs
	w.lastFullScan = now
	w.fullScans++
	if walkHadErr {
		return all, time.Time{}
	}
	return all, discoveryStart
}

func firstLineHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, maxFingerprintLine)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", err
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	return hashLine(line), nil
}

func lastLineHashBefore(path string, offset int64) (string, error) {
	if offset <= 0 {
		return "", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	// Read up to maxFingerprintLine+2 bytes so a trailing "\r\n" or "\n"
	// leaves the full maxFingerprintLine tail intact for lines longer than
	// maxFingerprintLine (matching hashLine).
	start := offset - (maxFingerprintLine + 2)
	if start < 0 {
		start = 0
	}
	size := offset - start
	buffer := make([]byte, size)
	n, err := file.ReadAt(buffer, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	buffer = buffer[:n]
	buffer = bytes.TrimSuffix(buffer, []byte{'\n'})
	buffer = bytes.TrimSuffix(buffer, []byte{'\r'})
	if index := bytes.LastIndexByte(buffer, '\n'); index >= 0 {
		buffer = buffer[index+1:]
	}
	return hashLine(buffer), nil
}

func hashLine(line []byte) string {
	if len(line) > maxFingerprintLine {
		line = line[len(line)-maxFingerprintLine:]
	}
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

func stampFor(info os.FileInfo) fileStamp {
	return fileStamp{size: info.Size(), modTime: info.ModTime()}
}
