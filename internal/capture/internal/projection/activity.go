package projection

import (
	"context"
	"strings"
	"time"

	"agentfirehose/internal/event"
)

// ActivityRecord is the compact projection of one file or error observation
// needed by Engine.Activity. Keeping only file and error records in memory
// lets Activity answer multi-day queries without rescanning or JSON-decoding
// hundreds of megabytes of unrelated spool history.
type ActivityRecord struct {
	Time          time.Time
	RepoID        string
	JJRepoID      string
	WorktreeID    string
	JJWorkspaceID string
	RootAlias     string
	IsFile        bool
	ErrorSig      string
	Paths         []string
}

// compactActivity stores one ActivityRecord using interned uint32 string IDs
// and a flat activityPaths slice, keeping zero heap pointers per record.
type compactActivity struct {
	TimeSec       int64
	TimeNsec      int32
	RepoID        uint32
	JJRepoID      uint32
	WorktreeID    uint32
	JJWorkspaceID uint32
	RootAlias     uint32
	ErrorSig      uint32
	PathStart     uint32
	PathLen       uint32
	IsFile        bool
}

func (ix *Projection) internID(s string) uint32 {
	if s == "" {
		return 0
	}
	if id, ok := ix.strToID[s]; ok {
		return id
	}
	owned := strings.Clone(s)
	id := uint32(len(ix.idToStr))
	ix.idToStr = append(ix.idToStr, owned)
	ix.strToID[owned] = id
	return id
}

func (ix *Projection) intern(s string) string {
	if s == "" {
		return ""
	}
	return ix.idToStr[ix.internID(s)]
}

func (ix *Projection) str(id uint32) string {
	if int(id) >= len(ix.idToStr) {
		return ""
	}
	return ix.idToStr[id]
}

func (ix *Projection) markActivitySeen(id string) bool {
	if id == "" {
		return true
	}
	if id16, ok := parseHexID16(id); ok {
		if _, exists := ix.actSeenHex[id16]; exists {
			return false
		}
		ix.actSeenHex[id16] = struct{}{}
		return true
	}
	if _, exists := ix.actSeenOther[id]; exists {
		return false
	}
	ix.actSeenOther[strings.Clone(id)] = struct{}{}
	return true
}

func (ix *Projection) materializeActivity(c compactActivity) ActivityRecord {
	var paths []string
	if c.PathLen > 0 {
		paths = make([]string, c.PathLen)
		for i := range c.PathLen {
			paths[i] = ix.str(ix.activityPaths[c.PathStart+i])
		}
	}
	return ActivityRecord{
		Time:          time.Unix(c.TimeSec, int64(c.TimeNsec)).UTC(),
		RepoID:        ix.str(c.RepoID),
		JJRepoID:      ix.str(c.JJRepoID),
		WorktreeID:    ix.str(c.WorktreeID),
		JJWorkspaceID: ix.str(c.JJWorkspaceID),
		RootAlias:     ix.str(c.RootAlias),
		IsFile:        c.IsFile,
		ErrorSig:      ix.str(c.ErrorSig),
		Paths:         paths,
	}
}

// foldActivity indexes one file or error observation under its repository
// identities. Caller holds ix.mu. canonicalIdx is the UTC day index already
// recorded in ix.seen, or 0 when ev.ID is new.
func (ix *Projection) foldActivity(ev event.Event, dayIdx, canonicalIdx uint16) {
	signature, isError := ErrorObservationKey(ev)
	isFile := ev.Category == event.CategoryFile
	if !isFile && !isError {
		return
	}
	if ev.ID != "" {
		// A stable ID replayed into a different day file keeps its canonical
		// day only; on the same day, an earlier ineligible event never shadows
		// an eligible activity/error record, while actSeen prevents double
		// counting.
		if canonicalIdx != 0 && canonicalIdx != dayIdx {
			return
		}
		if !ix.markActivitySeen(ev.ID) {
			return
		}
	}
	if ev.RepoID == "" && ev.JJRepoID == "" {
		return
	}
	var paths []string
	if isFile {
		paths = EventActivityPaths(ev)
	} else {
		pathEvent := ev
		pathEvent.Category = event.CategoryFile
		paths = EventActivityPaths(pathEvent)
	}
	// Non-file error records without explicit paths never contribute to Heat
	// or ErrorPaths, so they need not be retained in the slice.
	if !isFile && len(paths) == 0 {
		return
	}
	pathStart := uint32(len(ix.activityPaths))
	for _, p := range paths {
		ix.activityPaths = append(ix.activityPaths, ix.internID(p))
	}

	repoID := ix.internID(ev.RepoID)
	jjRepoID := ix.internID(ev.JJRepoID)
	utc := ev.Time.UTC()
	idx := len(ix.activity)
	ix.activity = append(ix.activity, compactActivity{
		TimeSec:       utc.Unix(),
		TimeNsec:      int32(utc.Nanosecond()),
		RepoID:        repoID,
		JJRepoID:      jjRepoID,
		WorktreeID:    ix.internID(ev.WorktreeID),
		JJWorkspaceID: ix.internID(ev.JJWorkspaceID),
		RootAlias:     ix.internID(ev.RootAlias),
		ErrorSig:      ix.internID(signature),
		PathStart:     pathStart,
		PathLen:       uint32(len(paths)),
		IsFile:        isFile,
	})
	if repoID != 0 {
		ix.activityByRepo[repoID] = append(ix.activityByRepo[repoID], idx)
	}
	if jjRepoID != 0 && jjRepoID != repoID {
		ix.activityByRepo[jjRepoID] = append(ix.activityByRepo[jjRepoID], idx)
	}
}

// activityCheckInterval bounds how many out-of-window records ActivityRecords
// inspects between context cancellation checks while holding the read lock.
const activityCheckInterval = 128

// ActivityRecords streams every projected file or error observation matching
// any of repoIDs with timestamp in [from, to) to yield in ingestion order.
// Records carrying multiple matching repo aliases (e.g. colocated Git + JJ)
// are yielded once. Iteration stops promptly on ctx cancellation or when yield
// returns false.
func (ix *Projection) ActivityRecords(ctx context.Context, repoIDs []string, from, to time.Time, yield func(ActivityRecord) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	var lists [][]int
	var seenRepos map[uint32]bool
	for _, id := range repoIDs {
		if id == "" {
			continue
		}
		rid, ok := ix.strToID[id]
		if !ok {
			continue
		}
		if len(repoIDs) > 1 {
			if seenRepos == nil {
				seenRepos = make(map[uint32]bool, len(repoIDs))
			}
			if seenRepos[rid] {
				continue
			}
			seenRepos[rid] = true
		}
		if idxs := ix.activityByRepo[rid]; len(idxs) > 0 {
			lists = append(lists, idxs)
		}
	}
	if len(lists) == 0 {
		return nil
	}
	fromSec, fromNsec := from.UTC().Unix(), int32(from.UTC().Nanosecond())
	toSec, toNsec := to.UTC().Unix(), int32(to.UTC().Nanosecond())
	inWindow := func(c compactActivity) bool {
		if c.TimeSec < fromSec || (c.TimeSec == fromSec && c.TimeNsec < fromNsec) {
			return false
		}
		if c.TimeSec > toSec || (c.TimeSec == toSec && c.TimeNsec >= toNsec) {
			return false
		}
		return true
	}

	if len(lists) == 1 {
		for n, idx := range lists[0] {
			if n%activityCheckInterval == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			c := ix.activity[idx]
			if !inWindow(c) {
				continue
			}
			if !yield(ix.materializeActivity(c)) {
				return ctx.Err()
			}
		}
		return ctx.Err()
	}

	pos := make([]int, len(lists))
	lastIdx := -1
	for n := 0; ; n++ {
		if n%activityCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		minIdx := -1
		minList := -1
		for i, l := range lists {
			if pos[i] < len(l) {
				v := l[pos[i]]
				if minList < 0 || v < minIdx {
					minIdx = v
					minList = i
				}
			}
		}
		if minList < 0 {
			return ctx.Err()
		}
		pos[minList]++
		if minIdx == lastIdx {
			continue
		}
		lastIdx = minIdx
		c := ix.activity[minIdx]
		if !inWindow(c) {
			continue
		}
		if !yield(ix.materializeActivity(c)) {
			return ctx.Err()
		}
	}
}
