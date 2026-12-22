package projection

import (
	"bufio"
	"bytes"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

const (
	snapshotVersion      = 4
	snapshotMagic        = "AFPROJ04"
	snapshotSubdir       = "v4"
	checkpointPrefix     = "ckpt-"
	snapshotExt          = ".bin"
	coldSeenExt          = ".seen"
	checkpointSpacing    = 4
	rebuildRetries       = 2
	hotClosedDayWindow   = 2
	parallelChunkEvents  = 256
	maxParallelScanConcr = 8
	activeFileGuard      = 5 * time.Minute
	agedSpoolThreshold   = 10 * time.Minute
	staleTempAge         = time.Hour
	fileSampleBytes      = 4096
)

type cachedFileMeta struct {
	Name           string
	Size           int64
	ModTimeNano    int64
	Inode          uint64
	CTimeNano      int64
	HeadTailSHA256 [32]byte
}

type snapTitleState struct {
	Title         string
	Authoritative bool
	At            time.Time
	ID            string
}

type snapSession struct {
	Session      Session
	Title        snapTitleState
	Days         []uint32
	LastActivity time.Time
	OpenTools    int
}

type snapTrace struct {
	Trace Trace
	Days  []uint32
}

type snapWorktree struct {
	Repo       string
	Worktree   string
	First      time.Time
	Last       time.Time
	Signal     int
	Meta       int
	Sessions   []WorktreeSession
	Paths      []string
	Saturated  bool
	LastCommit time.Time
	LastMerge  time.Time
	Marks      []WorktreeMark
	MarksTotal int
}

type snapMemberObs struct {
	Time time.Time
	ID   string
}

type snapErrSig struct {
	Sig        ErrorSignature
	Members    map[string][]snapMemberObs
	Sessions   map[string]ErrorSession
	SampleTime time.Time
	SampleID   string
}

type snapInbox struct {
	Session   InboxSession
	Signal    Evidence
	Uncertain Evidence
	Identity  [7]Evidence
	Title     snapTitleState
}

type snapWarning struct {
	Source   string
	Name     string
	Evidence Evidence
}

type snapIdentityDays struct {
	Key  string
	Days []uint32
}

type cachedSnapshot struct {
	Version        int
	SpoolDirHash   [32]byte
	Manifest       []cachedFileMeta
	Days           []string
	IDToStr        []string
	Sessions       []snapSession
	Traces         []snapTrace
	Files          []FileArtifact
	FileSessions   []FileSession
	Worktrees      []snapWorktree
	ErrSigs        []snapErrSig
	Inbox          []snapInbox
	Warnings       []snapWarning
	Gap            *CaptureGap
	ReadGap        bool
	HadScanGap     bool
	GapReset       bool
	IdentityDays   []snapIdentityDays
	AllDays        []uint32
	Activity       []compactActivity
	ActivityPaths  []uint32
	ActivityByRepo map[uint32][]int
	HotSeen        []coldSeenRecord
	OtherSeen      map[string]uint32
	ColdSeenCount  uint32
	ColdSeenSHA256 [32]byte
	ActSeenHex     [][16]byte
	ActSeenOther   []string
}

// A checkpoint is the Projection as it stood after folding the first N day
// files. Much of the fold depends on order (attention state and open tool
// calls, a session's first-seen source, agent, repo and cwd, ties on
// LastSummary, file source order, activity order, the canonical day of an id,
// warning and capture-gap precedence), so a record added to day D cannot be
// folded onto a later state. A checkpoint is only ever resumed: its manifest
// must still match the first N files exactly, and every later file is folded on
// top in file order, which is the same sequence a full rebuild applies.
//
// A change to what the fold computes must bump snapshotVersion, or old
// checkpoints would carry the old answers.

// folder applies spool records in file order and carries the read-gap flags a
// checkpoint has to remember.
type folder struct {
	ix    *Projection
	gaps  bool
	reset bool
	err   error
}

func (f *folder) gap() { f.gaps = true }

func (f *folder) apply(ev event.Event) {
	if f.err != nil {
		return
	}
	if _, applied, err := f.ix.applyLocked(ev); err != nil {
		f.err = err
	} else if applied && resetsGap(ev) {
		f.reset = true
	}
}

// BuildWithCache rebuilds the Projection from dir using parallel slim decoding
// and, when cacheDir is non-empty, strictly disposable versioned checkpoints of
// closed past days, each with its own cold on-disk seen index. Any cache
// mismatch or corruption silently falls back to an older checkpoint or to a
// full rebuild from the spool.
func BuildWithCache(dir, cacheDir string) (*Projection, error) {
	return buildWithCache(dir, cacheDir, rebuildRetries)
}

func buildWithCache(dir, cacheDir string, retries int) (*Projection, error) {
	files, err := spool.SpoolDayFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return New(), nil
	}
	meta, err := statSpoolFiles(files)
	if err != nil {
		return nil, err
	}

	var f folder
	covered := 0
	root := ""
	if cacheDir != "" {
		root = filepath.Join(cacheDir, snapshotSubdir)
		if loaded, gaps, reset, n, ok := tryLoadSnapshot(root, dir, meta); ok {
			// Re-verify the covered historical prefix immediately after loading
			// so a late append or edit between the initial stat and snapshot
			// load cannot be omitted.
			if after, statErr := statSpoolFiles(files[:n]); statErr == nil && sameFileMeta(meta[:n], after) {
				f = folder{ix: loaded, gaps: gaps, reset: reset}
				covered = n
			} else {
				_ = loaded.Close()
			}
		}
	}
	if f.ix == nil {
		f.ix = New()
	}

	// retry discards a view that cannot be trusted. A checkpoint older than the
	// change is still good, so only repeated trouble gives up on the cache.
	retry := func() (*Projection, error) {
		_ = f.ix.Close()
		if retries > 0 && f.err == nil {
			return buildWithCache(dir, cacheDir, retries-1)
		}
		return buildWithCache(dir, "", 0)
	}
	scan := func(paths []string) error {
		if err := scanFilesParallel(paths, f.gap, f.apply); err != nil {
			return err
		}
		return f.err
	}

	from := covered
	if root != "" {
		from, _, err = publishCheckpoints(&f, root, dir, files, meta, covered, closedDayCount(meta), scan)
	}
	if err == nil {
		err = scan(files[from:])
	}
	if f.err != nil {
		return retry()
	}
	if err != nil {
		_ = f.ix.Close()
		return nil, err
	}

	// Final check for warm-loaded prefixes: if any covered file mutated while
	// later days were being scanned, discard the cached view.
	if covered > 0 {
		if final, statErr := statSpoolFiles(files[:covered]); statErr != nil || !sameFileMeta(meta[:covered], final) {
			return retry()
		}
	}

	// Preserve exact read-gap seed precedence: sample buildNow() after scanning
	// all files so legacy ID-less records compare against the post-scan instant.
	ix := f.ix
	if f.gaps {
		if !f.reset {
			seed := &CaptureGap{Source: "firehose", Time: buildNow().UTC(), Summary: "Some spool records could not be read while rebuilding history."}
			if g := ix.gap; g == nil || !(g.Time.After(seed.Time) || g.Time.Equal(seed.Time) && g.Source > seed.Source) {
				ix.gap = seed
			}
		}
		ix.readGap = true
	}
	return ix, nil
}

// Advance brings the checkpoints in cacheDir up to date with the closed, quiet
// days, so the next start does not refold what arrived while this process was
// running. It folds a private Projection from the spool (never the live one,
// which holds open days in arrival order), one file at a time, and reports
// whether it published a checkpoint.
func Advance(ctx context.Context, dir, cacheDir string) (bool, error) {
	if cacheDir == "" || ctx.Err() != nil {
		return false, ctx.Err()
	}
	files, err := spool.SpoolDayFiles(dir)
	if err != nil || len(files) == 0 {
		return false, err
	}
	meta, err := statSpoolFiles(files)
	if err != nil {
		return false, err
	}
	closed := closedDayCount(meta)
	if closed == 0 {
		return false, nil
	}
	root := filepath.Join(cacheDir, snapshotSubdir)
	if _, err := os.Stat(filepath.Join(root, checkpointStems(dir, meta[:closed])[closed]+snapshotExt)); err == nil {
		return false, nil
	}

	var f folder
	covered := 0
	if loaded, gaps, reset, n, ok := tryLoadSnapshot(root, dir, meta[:closed]); ok {
		f = folder{ix: loaded, gaps: gaps, reset: reset}
		covered = n
	} else {
		f.ix = New()
	}
	defer func() { _ = f.ix.Close() }()

	var scratch []byte
	scan := func(paths []string) error {
		for _, path := range paths {
			records := 0
			var scanErr error
			scratch, scanErr = spool.ScanFileForProjectionSlim(path, scratch, f.gap, func(ev event.Event) bool {
				if records%parallelChunkEvents == 0 && ctx.Err() != nil {
					return false
				}
				records++
				f.apply(ev)
				return f.err == nil
			})
			observeScan(path, records)
			if err := errors.Join(ctx.Err(), scanErr, f.err); err != nil {
				return err
			}
		}
		return nil
	}
	_, saved, err := publishCheckpoints(&f, root, dir, files, meta, covered, closed, scan)
	return saved > 0, err
}

// Advancer calls Advance for a long-running process, skipping the attempt while
// the closed days look the same as at the last one. The comparison is a stat per
// file, so it may miss an edit that restores size and mtime; that only delays a
// checkpoint, because loading one verifies the files in full.
type Advancer struct {
	dir, cacheDir string
	last          string
}

func NewAdvancer(dir, cacheDir string) *Advancer {
	return &Advancer{dir: dir, cacheDir: cacheDir}
}

// Advance reports whether it published a checkpoint. An attempt that ran is not
// repeated until a closed day changes, even if saving failed: a full disk is not
// helped by folding the same days every few minutes.
func (a *Advancer) Advance(ctx context.Context) (bool, error) {
	state, err := closedDayState(a.dir)
	if err != nil {
		return false, err
	}
	if state == a.last {
		return false, nil
	}
	advanced, err := Advance(ctx, a.dir, a.cacheDir)
	if ctx.Err() == nil {
		a.last = state
	}
	return advanced, err
}

// closedDayState describes the closed day files without reading them.
func closedDayState(dir string) (string, error) {
	files, err := spool.SpoolDayFiles(dir)
	if err != nil || len(files) == 0 {
		return "", err
	}
	meta := make([]cachedFileMeta, len(files))
	for i, path := range files {
		fi, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		meta[i] = cachedFileMeta{Name: filepath.Base(path), Size: fi.Size(), ModTimeNano: fi.ModTime().UnixNano()}
	}
	var b strings.Builder
	for _, m := range meta[:closedDayCount(meta)] {
		fmt.Fprintf(&b, "%s %d %d\n", m.Name, m.Size, m.ModTimeNano)
	}
	return b.String(), nil
}

// closedDayCount is how many leading day files may be checkpointed: all but the
// newest, stopping before one still being written.
func closedDayCount(meta []cachedFileMeta) int {
	closed := len(meta) - 1
	// On aged real-world spools (oldest file > 10m old), stop before any
	// historical file modified within the last 5 minutes (e.g. late Codex
	// rollout catch-up writing past UTC days) so warm restarts still hit the
	// cache for all immutable older days.
	now := buildNow()
	if closed > 0 && now.Sub(time.Unix(0, meta[0].ModTimeNano)) > agedSpoolThreshold {
		cutoff := now.Add(-activeFileGuard)
		for i := range closed {
			if time.Unix(0, meta[i].ModTimeNano).After(cutoff) {
				return i
			}
		}
	}
	return closed
}

// checkpointCuts lists the prefix lengths to keep when closed day files are
// checkpointable: the newest, one three to six days behind it for late records,
// and the next such anchor while it ages into that place.
func checkpointCuts(closed int) []int {
	round := func(n int) int { return max(0, n) / checkpointSpacing * checkpointSpacing }
	cuts := []int{round(closed - 3), round(closed), closed}
	cuts = slices.Compact(cuts)
	return slices.DeleteFunc(cuts, func(n int) bool { return n <= 0 })
}

// publishCheckpoints folds files[from:closed] into f, publishing a checkpoint
// at every cut passed. It returns how far it folded and how many it wrote.
// A file that changed under the scan stops publication, not the build.
func publishCheckpoints(f *folder, root, dir string, files []string, meta []cachedFileMeta, from, closed int, scan func([]string) error) (int, int, error) {
	saved := 0
	for _, cut := range checkpointCuts(closed) {
		if cut <= from {
			continue
		}
		if err := scan(files[from:cut]); err != nil {
			return from, saved, err
		}
		from = cut
		// Re-verify none of the checkpointed files changed mid-scan before
		// publishing the manifest; failure never aborts startup.
		after, err := statSpoolFiles(files[:cut])
		if err != nil || !sameFileMeta(meta[:cut], after) {
			break
		}
		if saveSnapshot(root, dir, meta[:cut], f.ix, f.gaps, f.reset) == nil {
			saved++
		}
	}
	if saved > 0 {
		pruneCheckpoints(root, checkpointStems(dir, meta), closed)
		removeV3Snapshot(filepath.Dir(root))
	}
	return from, saved, nil
}

// checkpointStems names the checkpoint of every prefix of manifest; element n
// covers its first n files. The name binds the spool directory and the exact
// file identities, so finding a usable checkpoint needs no file contents.
func checkpointStems(dir string, manifest []cachedFileMeta) []string {
	h := sha256.New()
	dirHash := spoolDirDigest(dir)
	_, _ = h.Write(dirHash[:])
	stems := make([]string, len(manifest)+1)
	for i, m := range manifest {
		fmt.Fprintf(h, "%q %d %d %d %d %x\n", m.Name, m.Size, m.ModTimeNano, m.Inode, m.CTimeNano, m.HeadTailSHA256)
		stems[i+1] = fmt.Sprintf("%s%06d-%x", checkpointPrefix, i+1, h.Sum(nil)[:8])
	}
	return stems
}

// pruneCheckpoints drops checkpoints that no longer match the spool or are no
// longer wanted, and temporary files a crash left behind. Removal is best
// effort: another process losing a file only costs it a refold.
func pruneCheckpoints(root string, stems []string, closed int) {
	keep := map[string]bool{}
	for _, cut := range checkpointCuts(closed) {
		keep[stems[cut]] = true
	}
	for _, stem := range stems[closed+1:] {
		keep[stem] = true
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		ext := filepath.Ext(name)
		switch {
		case strings.HasPrefix(name, checkpointPrefix) && (ext == snapshotExt || ext == coldSeenExt):
			if keep[strings.TrimSuffix(name, ext)] {
				continue
			}
		case ext == ".tmp":
			if info, err := e.Info(); err != nil || time.Since(info.ModTime()) < staleTempAge {
				continue
			}
		default:
			continue
		}
		_ = os.Remove(filepath.Join(root, name))
	}
}

// removeV3Snapshot deletes the single-snapshot files this format replaces. A
// downgraded binary finds nothing there and rebuilds from the spool.
func removeV3Snapshot(cacheDir string) {
	old := filepath.Join(cacheDir, "v3")
	_ = os.Remove(filepath.Join(old, "projection-snapshot.v3.bin"))
	_ = os.Remove(filepath.Join(old, "seen-cold.v3.bin"))
	_ = os.Remove(old) // only succeeds once empty
}

func statSpoolFiles(paths []string) ([]cachedFileMeta, error) {
	out := make([]cachedFileMeta, len(paths))
	var headBuf, tailBuf [fileSampleBytes]byte
	for i, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		size := fi.Size()
		inode, ctimeNano := fileIdentityMeta(fi)
		h := sha256.New()
		if inode == 0 && ctimeNano == 0 {
			// Platform lacks a kernel change token (inode + ctime): hash full
			// file contents so in-place middle edits with restored mtime still
			// invalidate the cached snapshot.
			if _, cerr := io.Copy(h, f); cerr != nil {
				_ = f.Close()
				return nil, cerr
			}
		} else {
			headLen := min(size, int64(len(headBuf)))
			if headLen > 0 {
				n, rerr := f.ReadAt(headBuf[:headLen], 0)
				if rerr != nil && rerr != io.EOF {
					_ = f.Close()
					return nil, rerr
				}
				_, _ = h.Write(headBuf[:n])
			}
			if size > int64(len(headBuf)) {
				tailOff := size - int64(len(tailBuf))
				if tailOff < headLen {
					tailOff = headLen
				}
				n, rerr := f.ReadAt(tailBuf[:size-tailOff], tailOff)
				if rerr != nil && rerr != io.EOF {
					_ = f.Close()
					return nil, rerr
				}
				_, _ = h.Write(tailBuf[:n])
			}
		}
		_ = f.Close()
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		out[i] = cachedFileMeta{
			Name:           filepath.Base(p),
			Size:           size,
			ModTimeNano:    fi.ModTime().UnixNano(),
			Inode:          inode,
			CTimeNano:      ctimeNano,
			HeadTailSHA256: sum,
		}
	}
	return out, nil
}

func sameFileMeta(a, b []cachedFileMeta) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// onFileScanned observes how many records each day file yielded; a seam for
// tests that must prove a checkpoint was actually used.
var onFileScanned func(path string, records int)

func observeScan(path string, records int) {
	if onFileScanned != nil {
		onFileScanned(path, records)
	}
}

type scanChunk struct {
	events []event.Event
	gaps   bool
	err    error
}

// scanFilesParallel decodes daily files concurrently across bounded workers
// while yielding events in strict chronological file and line order.
func scanFilesParallel(paths []string, onGap func(), yield func(event.Event)) error {
	if len(paths) == 0 {
		return nil
	}
	if len(paths) == 1 {
		records := 0
		_, err := spool.ScanFileForProjectionSlim(paths[0], nil, onGap, func(ev event.Event) bool {
			records++
			yield(ev)
			return true
		})
		observeScan(paths[0], records)
		return err
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > maxParallelScanConcr {
		workers = maxParallelScanConcr
	}
	if workers > len(paths) {
		workers = len(paths)
	}
	if workers < 1 {
		workers = 1
	}

	fileChans := make([]chan scanChunk, len(paths))
	for i := range fileChans {
		fileChans[i] = make(chan scanChunk, 2)
	}
	stop := make(chan struct{})
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup

	// Dispatch in strict file order so file i always acquires sem before i+workers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i, path := range paths {
			select {
			case <-stop:
				close(fileChans[i])
				continue
			default:
			}
			select {
			case <-stop:
				close(fileChans[i])
				continue
			case sem <- struct{}{}:
			}
			wg.Add(1)
			go func(idx int, p string) {
				defer wg.Done()
				defer func() { <-sem }()
				defer close(fileChans[idx])

				batch := make([]event.Event, 0, parallelChunkEvents)
				chunkGaps := false
				flush := func() bool {
					if len(batch) == 0 && !chunkGaps {
						return true
					}
					c := scanChunk{events: batch, gaps: chunkGaps}
					batch = make([]event.Event, 0, parallelChunkEvents)
					chunkGaps = false
					select {
					case fileChans[idx] <- c:
						return true
					case <-stop:
						return false
					}
				}
				stopped := false
				_, err := spool.ScanFileForProjectionSlim(p, nil, func() {
					chunkGaps = true
				}, func(ev event.Event) bool {
					if stopped {
						return false
					}
					batch = append(batch, ev)
					if len(batch) >= parallelChunkEvents {
						if !flush() {
							stopped = true
							return false
						}
					}
					return true
				})
				if stopped {
					return
				}
				if err != nil {
					select {
					case fileChans[idx] <- scanChunk{events: batch, gaps: chunkGaps, err: err}:
					case <-stop:
					}
					return
				}
				_ = flush()
			}(i, path)
		}
	}()

	var firstErr error
	for i, ch := range fileChans {
		records := 0
		for chunk := range ch {
			records += len(chunk.events)
			if chunk.gaps {
				onGap()
			}
			for _, ev := range chunk.events {
				yield(ev)
			}
			if chunk.err != nil {
				firstErr = chunk.err
				close(stop)
				wg.Wait()
				return firstErr
			}
		}
		observeScan(paths[i], records)
	}
	wg.Wait()
	return nil
}

func spoolDirDigest(dir string) [32]byte {
	clean := filepath.Clean(dir)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	return sha256.Sum256([]byte(clean))
}

func saveSnapshot(root, spoolDir string, manifest []cachedFileMeta, ix *Projection, hadScanGap, gapReset bool) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	stem := checkpointStems(spoolDir, manifest)[len(manifest)]
	// Keep the most recent hotClosedDayWindow day indices in hotHex; spill older
	// closed days to the cold index so RAM stays bounded on multi-month spools.
	keepDays := map[uint32]bool{}
	dayNames := ix.sortedDayNames(ix.allDays)
	if len(dayNames) <= hotClosedDayWindow {
		for _, name := range dayNames {
			keepDays[ix.days.byDay[name]] = true
		}
	} else {
		for _, name := range dayNames[len(dayNames)-hotClosedDayWindow:] {
			keepDays[ix.days.byDay[name]] = true
		}
	}

	coldSum, err := ix.seen.spillCold(filepath.Join(root, stem+coldSeenExt), keepDays)
	if err != nil {
		return err
	}

	snap := cachedSnapshot{
		Version:        snapshotVersion,
		SpoolDirHash:   spoolDirDigest(spoolDir),
		Manifest:       manifest,
		Days:           ix.days.days,
		IDToStr:        ix.idToStr,
		Gap:            ix.gap,
		ReadGap:        ix.readGap,
		HadScanGap:     hadScanGap,
		GapReset:       gapReset,
		AllDays:        ix.allDays,
		Activity:       ix.activity,
		ActivityPaths:  ix.activityPaths,
		ActivityByRepo: ix.activityByRepo,
		OtherSeen:      ix.seen.other,
		ColdSeenCount:  ix.seen.coldCount,
		ColdSeenSHA256: coldSum,
	}

	snap.Sessions = make([]snapSession, 0, len(ix.sessions))
	for _, s := range ix.sessions {
		snap.Sessions = append(snap.Sessions, snapSession{
			Session: s.Session,
			Title: snapTitleState{
				Title:         s.title.title,
				Authoritative: s.title.authoritative,
				At:            s.title.at,
				ID:            s.title.id,
			},
			Days:         s.days,
			LastActivity: s.lastActivity,
			OpenTools:    s.openTools,
		})
	}
	snap.Traces = make([]snapTrace, 0, len(ix.traces))
	for _, tr := range ix.traces {
		snap.Traces = append(snap.Traces, snapTrace{Trace: tr.Trace, Days: tr.days})
	}
	snap.Files = make([]FileArtifact, 0, len(ix.files))
	for _, f := range ix.files {
		snap.Files = append(snap.Files, f.FileArtifact)
	}
	snap.FileSessions = make([]FileSession, 0, len(ix.fileSessions))
	for _, fs := range ix.fileSessions {
		snap.FileSessions = append(snap.FileSessions, *fs)
	}
	snap.Worktrees = make([]snapWorktree, 0, len(ix.worktrees))
	for k, w := range ix.worktrees {
		sw := snapWorktree{
			Repo:       k.repo,
			Worktree:   k.worktree,
			First:      w.first,
			Last:       w.last,
			Signal:     w.signal,
			Meta:       w.meta,
			Sessions:   make([]WorktreeSession, 0, len(w.sessions)),
			Paths:      make([]string, 0, len(w.paths)),
			Saturated:  w.saturated,
			LastCommit: w.lastCommit,
			LastMerge:  w.lastMerge,
			Marks:      w.marks,
			MarksTotal: w.marksTotal,
		}
		for _, se := range w.sessions {
			sw.Sessions = append(sw.Sessions, *se)
		}
		for p := range w.paths {
			sw.Paths = append(sw.Paths, p)
		}
		snap.Worktrees = append(snap.Worktrees, sw)
	}
	snap.ErrSigs = make([]snapErrSig, 0, len(ix.errSigs))
	for _, e := range ix.errSigs {
		members := make(map[string][]snapMemberObs, len(e.members))
		for sid, ms := range e.members {
			dst := make([]snapMemberObs, len(ms))
			for i, m := range ms {
				dst[i] = snapMemberObs{Time: m.time, ID: m.id}
			}
			members[sid] = dst
		}
		snap.ErrSigs = append(snap.ErrSigs, snapErrSig{
			Sig:        e.ErrorSignature,
			Members:    members,
			Sessions:   e.sessions,
			SampleTime: e.sampleTime,
			SampleID:   e.sampleID,
		})
	}
	snap.Inbox = make([]snapInbox, 0, len(ix.inbox))
	for _, s := range ix.inbox {
		snap.Inbox = append(snap.Inbox, snapInbox{
			Session:   *s,
			Signal:    s.signal,
			Uncertain: s.uncertain,
			Identity:  s.identity,
			Title: snapTitleState{
				Title:         s.title.title,
				Authoritative: s.title.authoritative,
				At:            s.title.at,
				ID:            s.title.id,
			},
		})
	}
	snap.Warnings = make([]snapWarning, 0, len(ix.warnings))
	for k, ev := range ix.warnings {
		snap.Warnings = append(snap.Warnings, snapWarning{Source: k.source, Name: k.session, Evidence: ev})
	}
	snap.IdentityDays = make([]snapIdentityDays, 0, len(ix.identityDays))
	for k, ds := range ix.identityDays {
		snap.IdentityDays = append(snap.IdentityDays, snapIdentityDays{Key: k, Days: ds})
	}
	snap.HotSeen = make([]coldSeenRecord, 0, len(ix.seen.hotHex))
	for id, d := range ix.seen.hotHex {
		snap.HotSeen = append(snap.HotSeen, coldSeenRecord{ID: id, Day: d})
	}
	snap.ActSeenHex = make([][16]byte, 0, len(ix.actSeenHex))
	for id := range ix.actSeenHex {
		snap.ActSeenHex = append(snap.ActSeenHex, id)
	}
	snap.ActSeenOther = make([]string, 0, len(ix.actSeenOther))
	for id := range ix.actSeenOther {
		snap.ActSeenOther = append(snap.ActSeenOther, id)
	}

	tmp, err := os.CreateTemp(root, ".proj-snap-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	published := false
	defer func() {
		_ = tmp.Close()
		if !published {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	// Hash and write as gob emits, so the encoded snapshot is not also collected
	// into our own buffer. gob still assembles the message in memory.
	sum := sha256.New()
	bw := bufio.NewWriterSize(tmp, 256<<10)
	w := io.MultiWriter(bw, sum)
	if _, err := io.WriteString(w, snapshotMagic); err != nil {
		return err
	}
	if err := gob.NewEncoder(w).Encode(&snap); err != nil {
		return err
	}
	if _, err := bw.Write(sum.Sum(nil)); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(root, stem+snapshotExt)); err != nil {
		return err
	}
	published = true
	return nil
}

// readSnapshot verifies magic and checksum over one open handle, then decodes
// from the same handle, so the encoded file is never also held in memory.
func readSnapshot(path string, snap *cachedSnapshot) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size() - sha256.Size
	if size < int64(len(snapshotMagic)) {
		return errors.New("snapshot: too short")
	}
	var magic [len(snapshotMagic)]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil || string(magic[:]) != snapshotMagic {
		return errors.New("snapshot: bad magic")
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, io.NewSectionReader(f, 0, size)); err != nil {
		return err
	}
	var want [sha256.Size]byte
	if _, err := f.ReadAt(want[:], size); err != nil || !bytes.Equal(sum.Sum(nil), want[:]) {
		return errors.New("snapshot: checksum mismatch")
	}
	body := io.NewSectionReader(f, int64(len(magic)), size-int64(len(magic)))
	return gob.NewDecoder(bufio.NewReader(body)).Decode(snap)
}

// tryLoadSnapshot loads the checkpoint covering the longest prefix of current
// that is present and intact.
func tryLoadSnapshot(root, spoolDir string, current []cachedFileMeta) (*Projection, bool, bool, int, bool) {
	stems := checkpointStems(spoolDir, current)
	for n := len(current); n > 0; n-- {
		if ix, gaps, reset, ok := loadCheckpoint(root, stems[n], spoolDir, current[:n]); ok {
			return ix, gaps, reset, n, true
		}
	}
	return nil, false, false, 0, false
}

func loadCheckpoint(root, stem, spoolDir string, covered []cachedFileMeta) (*Projection, bool, bool, bool) {
	var snap cachedSnapshot
	if err := readSnapshot(filepath.Join(root, stem+snapshotExt), &snap); err != nil {
		return nil, false, false, false
	}
	if snap.Version != snapshotVersion || snap.SpoolDirHash != spoolDirDigest(spoolDir) || !sameFileMeta(snap.Manifest, covered) {
		return nil, false, false, false
	}

	ix := New()
	if len(snap.Days) > 0 {
		ix.days.days = snap.Days
		ix.days.byDay = make(map[string]uint32, len(snap.Days))
		for i, name := range snap.Days {
			if i > 0 && name != "" {
				ix.days.byDay[name] = uint32(i)
			}
		}
	}
	if len(snap.IDToStr) > 0 {
		ix.idToStr = snap.IDToStr
		ix.strToID = make(map[string]uint32, len(snap.IDToStr))
		for i, s := range snap.IDToStr {
			if i > 0 && s != "" {
				ix.strToID[s] = uint32(i)
			}
		}
	}

	if snap.ColdSeenCount > 0 {
		if err := ix.seen.loadCold(filepath.Join(root, stem+coldSeenExt), snap.ColdSeenCount, snap.ColdSeenSHA256); err != nil {
			return nil, false, false, false
		}
	}
	ix.seen.hotHex = make(map[[16]byte]uint32, len(snap.HotSeen))
	for _, r := range snap.HotSeen {
		ix.seen.hotHex[r.ID] = r.Day
	}
	if snap.OtherSeen != nil {
		ix.seen.other = snap.OtherSeen
	}

	for _, ss := range snap.Sessions {
		ss.Session.Source = ix.intern(ss.Session.Source)
		ss.Session.Agent = ix.intern(ss.Session.Agent)
		ss.Session.Repo = ix.intern(ss.Session.Repo)
		ss.Session.CWD = ix.intern(ss.Session.CWD)
		ss.Session.LastCategory = ix.intern(ss.Session.LastCategory)
		e := &sessionEntry{
			Session: ss.Session,
			title: titleState{
				title:         ss.Title.Title,
				authoritative: ss.Title.Authoritative,
				at:            ss.Title.At,
				id:            ss.Title.ID,
			},
			days:         ss.Days,
			lastActivity: ss.LastActivity,
			openTools:    ss.OpenTools,
		}
		ix.sessions[ss.Session.ID] = e
	}
	for _, st := range snap.Traces {
		ix.traces[st.Trace.ID] = &traceEntry{Trace: st.Trace, days: st.Days}
	}
	for _, f := range snap.Files {
		f.Path = ix.intern(f.Path)
		srcs := make(map[string]bool, len(f.Sources))
		for i, src := range f.Sources {
			isrc := ix.intern(src)
			f.Sources[i] = isrc
			srcs[isrc] = true
		}
		ix.files[f.Path] = &fileEntry{FileArtifact: f, sources: srcs}
	}
	for _, fs := range snap.FileSessions {
		row := fs
		row.WorkspaceKind = ix.intern(row.WorkspaceKind)
		row.Workspace = ix.intern(row.Workspace)
		row.Path = ix.intern(row.Path)
		row.Source = ix.intern(row.Source)
		key := fileSessionKey{row.WorkspaceKind, row.Workspace, row.Path, row.Source, row.SessionID}
		ix.fileSessions[key] = &row
	}
	for _, sw := range snap.Worktrees {
		repo := ix.intern(sw.Repo)
		wt := ix.intern(sw.Worktree)
		w := &worktreeEntry{
			first:      sw.First,
			last:       sw.Last,
			signal:     sw.Signal,
			meta:       sw.Meta,
			sessions:   make(map[worktreeSessionKey]*WorktreeSession, len(sw.Sessions)),
			paths:      make(map[string]struct{}, len(sw.Paths)),
			saturated:  sw.Saturated,
			lastCommit: sw.LastCommit,
			lastMerge:  sw.LastMerge,
			marks:      sw.Marks,
			marksTotal: sw.MarksTotal,
		}
		for _, se := range sw.Sessions {
			copySe := se
			copySe.Source = ix.intern(copySe.Source)
			w.sessions[worktreeSessionKey{copySe.Source, copySe.SessionID}] = &copySe
		}
		for _, p := range sw.Paths {
			w.paths[p] = struct{}{} // not interned, as in addPath: evicted paths must be freeable
		}
		if len(w.paths) == maxWorktreePathGuard {
			w.pathHeap = make(pathMaxHeap, 0, len(w.paths))
			for p := range w.paths {
				w.pathHeap = append(w.pathHeap, p)
			}
			heap.Init(&w.pathHeap)
		}
		ix.worktrees[worktreeKey{repo, wt}] = w
	}
	for _, se := range snap.ErrSigs {
		se.Sig.Source = ix.intern(se.Sig.Source)
		se.Sig.Category = ix.intern(se.Sig.Category)
		se.Sig.Name = ix.intern(se.Sig.Name)
		for i, p := range se.Sig.Paths {
			se.Sig.Paths[i] = ix.intern(p)
		}
		members := make(map[string][]memberObs, len(se.Members))
		for sid, ms := range se.Members {
			dst := make([]memberObs, len(ms))
			for i, m := range ms {
				dst[i] = memberObs{time: m.Time, id: m.ID}
			}
			members[sid] = dst
		}
		sessions := se.Sessions
		if sessions == nil {
			sessions = map[string]ErrorSession{}
		}
		ix.errSigs[se.Sig.Key] = &errorSignatureEntry{
			ErrorSignature: se.Sig,
			members:        members,
			sessions:       sessions,
			sampleTime:     se.SampleTime,
			sampleID:       se.SampleID,
		}
	}
	for _, si := range snap.Inbox {
		s := si.Session
		s.Source = ix.intern(s.Source)
		s.Agent = ix.intern(s.Agent)
		s.Repo = ix.intern(s.Repo)
		s.CWD = ix.intern(s.CWD)
		s.RepoID = ix.intern(s.RepoID)
		s.WorktreeID = ix.intern(s.WorktreeID)
		s.JJRepoID = ix.intern(s.JJRepoID)
		s.JJWorkspaceID = ix.intern(s.JJWorkspaceID)
		s.signal = si.Signal
		s.uncertain = si.Uncertain
		s.identity = si.Identity
		s.title = titleState{
			title:         si.Title.Title,
			authoritative: si.Title.Authoritative,
			at:            si.Title.At,
			id:            si.Title.ID,
		}
		ix.inbox[inboxKey{s.Source, s.ID}] = &s
	}
	for _, sw := range snap.Warnings {
		ix.warnings[inboxKey{ix.intern(sw.Source), ix.intern(sw.Name)}] = sw.Evidence
	}
	ix.gap = snap.Gap
	ix.readGap = snap.ReadGap
	ix.allDays = snap.AllDays
	for _, id := range snap.IdentityDays {
		ix.identityDays[ix.intern(id.Key)] = id.Days
	}
	ix.activity = snap.Activity
	ix.activityPaths = snap.ActivityPaths
	if snap.ActivityByRepo != nil {
		ix.activityByRepo = snap.ActivityByRepo
	}
	ix.actSeenHex = make(map[[16]byte]struct{}, len(snap.ActSeenHex))
	for _, id := range snap.ActSeenHex {
		ix.actSeenHex[id] = struct{}{}
	}
	ix.actSeenOther = make(map[string]struct{}, len(snap.ActSeenOther))
	for _, id := range snap.ActSeenOther {
		ix.actSeenOther[id] = struct{}{}
	}
	return ix, snap.HadScanGap, snap.GapReset, true
}
