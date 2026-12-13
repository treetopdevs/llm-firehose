package projection

import (
	"bytes"
	"container/heap"
	"crypto/sha256"
	"encoding/gob"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

const (
	snapshotVersion      = 3
	snapshotMagic        = "AFPROJ03"
	snapshotSubdir       = "v3"
	snapshotFileName     = "projection-snapshot.v3.bin"
	coldSeenFileName     = "seen-cold.v3.bin"
	hotClosedDayWindow   = 2
	parallelChunkEvents  = 256
	maxParallelScanConcr = 8
	activeFileGuard      = 5 * time.Minute
	agedSpoolThreshold   = 10 * time.Minute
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

// BuildWithCache rebuilds the Projection from dir using parallel slim decoding
// and, when cacheDir is non-empty, a strictly disposable versioned snapshot +
// cold on-disk seen index covering immutable closed past UTC days. Any cache
// mismatch or corruption silently falls back to a full rebuild from the spool.
func BuildWithCache(dir, cacheDir string) (*Projection, error) {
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

	var ix *Projection
	var gaps, reset bool
	startIdx := 0
	loadedCovered := 0

	versionedCache := ""
	if cacheDir != "" {
		versionedCache = filepath.Join(cacheDir, snapshotSubdir)
	}

	if versionedCache != "" && len(files) >= 2 {
		if loaded, loadedGaps, loadedReset, covered, ok := tryLoadSnapshot(versionedCache, dir, meta); ok {
			// Re-verify the covered historical prefix immediately after loading
			// so a late append or edit between the initial stat and snapshot
			// load cannot be omitted.
			if afterLoadMeta, statErr := statSpoolFiles(files[:covered]); statErr == nil && sameFileMeta(meta[:covered], afterLoadMeta) {
				ix = loaded
				gaps = loadedGaps
				reset = loadedReset
				startIdx = covered
				loadedCovered = covered
			} else {
				_ = loaded.Close()
			}
		}
	}

	if ix == nil {
		ix = New()
	}

	closedCount := len(files)
	if versionedCache != "" {
		closedCount = len(files) - 1
		// On aged real-world spools (oldest file > 10m old), stop the closed-day
		// snapshot before any historical file modified within the last 5 minutes
		// (e.g. late Codex rollout catch-up writing past UTC days) so warm
		// restarts still hit the cache for all immutable older days.
		now := buildNow()
		if closedCount > 0 && now.Sub(time.Unix(0, meta[0].ModTimeNano)) > agedSpoolThreshold {
			cutoff := now.Add(-activeFileGuard)
			for i := 0; i < closedCount; i++ {
				if time.Unix(0, meta[i].ModTimeNano).After(cutoff) {
					closedCount = i
					break
				}
			}
		}
	}
	var applyErr error
	if startIdx < closedCount {
		if err := scanFilesParallel(files[startIdx:closedCount], func() { gaps = true }, func(ev event.Event) {
			if applyErr != nil {
				return
			}
			if _, applied, err := ix.applyLocked(ev); err != nil {
				applyErr = err
			} else if applied && resetsGap(ev) {
				reset = true
			}
		}); err != nil {
			_ = ix.Close()
			return nil, err
		}
		if applyErr != nil {
			_ = ix.Close()
			return BuildWithCache(dir, "")
		}
		startIdx = closedCount
		if versionedCache != "" && closedCount > 0 {
			// Re-verify none of the snapshotted files changed mid-scan before
			// publishing the manifest; failure never aborts startup.
			if afterMeta, statErr := statSpoolFiles(files[:closedCount]); statErr == nil && sameFileMeta(meta[:closedCount], afterMeta) {
				_ = saveSnapshot(versionedCache, dir, meta[:closedCount], ix, gaps, reset)
			}
		}
	}

	if startIdx < len(files) {
		if err := scanFilesParallel(files[startIdx:], func() { gaps = true }, func(ev event.Event) {
			if applyErr != nil {
				return
			}
			if _, applied, err := ix.applyLocked(ev); err != nil {
				applyErr = err
			} else if applied && resetsGap(ev) {
				reset = true
			}
		}); err != nil {
			_ = ix.Close()
			return nil, err
		}
		if applyErr != nil {
			_ = ix.Close()
			return BuildWithCache(dir, "")
		}
	}

	// Final check for warm-loaded prefixes: if any covered file mutated while
	// open days were being scanned, discard the cached view and rebuild cleanly.
	if loadedCovered > 0 {
		if finalMeta, statErr := statSpoolFiles(files[:loadedCovered]); statErr != nil || !sameFileMeta(meta[:loadedCovered], finalMeta) {
			_ = ix.Close()
			return BuildWithCache(dir, "")
		}
	}

	// Preserve exact read-gap seed precedence: sample buildNow() after scanning
	// all files so legacy ID-less records compare against the post-scan instant.
	if gaps {
		if !reset {
			seed := &CaptureGap{Source: "firehose", Time: buildNow().UTC(), Summary: "Some spool records could not be read while rebuilding history."}
			if g := ix.gap; g == nil || !(g.Time.After(seed.Time) || g.Time.Equal(seed.Time) && g.Source > seed.Source) {
				ix.gap = seed
			}
		}
		ix.readGap = true
	}
	return ix, nil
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
		_, err := spool.ScanFileForProjectionSlim(paths[0], nil, onGap, func(ev event.Event) bool {
			yield(ev)
			return true
		})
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
	for _, ch := range fileChans {
		for chunk := range ch {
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

func saveSnapshot(cacheDir, spoolDir string, manifest []cachedFileMeta, ix *Projection, hadScanGap, gapReset bool) error {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	// Keep the most recent hotClosedDayWindow day indices in hotHex; spill older
	// closed days to seen-cold.v2.bin so RAM stays bounded on multi-month spools.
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

	coldPath := filepath.Join(cacheDir, coldSeenFileName)
	coldSum, err := ix.seen.spillCold(coldPath, keepDays)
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

	var buf bytes.Buffer
	buf.WriteString(snapshotMagic)
	if err := gob.NewEncoder(&buf).Encode(&snap); err != nil {
		return err
	}
	sum := sha256.Sum256(buf.Bytes())
	buf.Write(sum[:])

	snapPath := filepath.Join(cacheDir, snapshotFileName)
	tmp, err := os.CreateTemp(cacheDir, ".proj-snap-*.tmp")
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
	if _, err := tmp.Write(buf.Bytes()); err != nil {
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
	if err := os.Rename(tmpPath, snapPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func tryLoadSnapshot(cacheDir, spoolDir string, current []cachedFileMeta) (*Projection, bool, bool, int, bool) {
	snapPath := filepath.Join(cacheDir, snapshotFileName)
	raw, err := os.ReadFile(snapPath)
	if err != nil || len(raw) < len(snapshotMagic)+sha256.Size {
		return nil, false, false, 0, false
	}
	payload := raw[:len(raw)-sha256.Size]
	if string(payload[:len(snapshotMagic)]) != snapshotMagic {
		return nil, false, false, 0, false
	}
	wantSum := sha256.Sum256(payload)
	if !bytes.Equal(wantSum[:], raw[len(raw)-sha256.Size:]) {
		return nil, false, false, 0, false
	}
	var snap cachedSnapshot
	if err := gob.NewDecoder(bytes.NewReader(payload[len(snapshotMagic):])).Decode(&snap); err != nil {
		return nil, false, false, 0, false
	}
	if snap.Version != snapshotVersion || snap.SpoolDirHash != spoolDirDigest(spoolDir) {
		return nil, false, false, 0, false
	}
	if len(snap.Manifest) == 0 || len(snap.Manifest) > len(current) {
		return nil, false, false, 0, false
	}
	for i, m := range snap.Manifest {
		if current[i] != m {
			return nil, false, false, 0, false
		}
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
		coldPath := filepath.Join(cacheDir, coldSeenFileName)
		if err := ix.seen.loadCold(coldPath, snap.ColdSeenCount, snap.ColdSeenSHA256); err != nil {
			return nil, false, false, 0, false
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
			w.paths[ix.intern(p)] = struct{}{}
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
	return ix, snap.HadScanGap, snap.GapReset, len(snap.Manifest), true
}
