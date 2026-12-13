// Package projection maintains derived, queryable state over the spool: session
// and trace summaries, touched-file artifacts, and the day files each id
// appears in. The spool stays the source of truth (migration plan, Phase 2);
// the Projection is rebuilt from it at startup and updated incrementally, so it
// can always be thrown away.
package projection

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentfirehose/internal/event"
	"agentfirehose/internal/transition"
)

// Session summarizes one agent session.
type Session struct {
	ID           string       `json:"id"`
	Source       string       `json:"source"`
	Agent        string       `json:"agent,omitempty"`
	Repo         string       `json:"repo,omitempty"`
	CWD          string       `json:"cwd,omitempty"`
	FirstTime    time.Time    `json:"first_time"`
	LastTime     time.Time    `json:"last_time"`
	Events       int          `json:"events"`
	State        SessionState `json:"state"`
	StateSince   time.Time    `json:"state_since"`
	StateReason  string       `json:"state_reason,omitempty"`
	HasError     bool         `json:"has_error,omitempty"`
	LastSummary  string       `json:"last_summary,omitempty"`
	LastCategory string       `json:"last_category,omitempty"`
	// Title is the human name for the session: the source's own session title
	// when it sends one (latest wins), otherwise an excerpt of the first prompt.
	// Additive; empty when nothing captured names the session.
	Title string `json:"title,omitempty"`
}

// Trace summarizes causally related events sharing one trace_id.
type Trace struct {
	ID        string    `json:"id"`
	FirstTime time.Time `json:"first_time"`
	LastTime  time.Time `json:"last_time"`
	Events    int       `json:"events"`
}

// FileArtifact summarizes all touches of one file path across sources.
type FileArtifact struct {
	Path      string    `json:"path"`
	Events    int       `json:"events"`
	Sources   []string  `json:"sources"`
	FirstTime time.Time `json:"first_time"`
	LastTime  time.Time `json:"last_time"`
}

// Projection is a thread-safe disposable view over Captured Events.
type Projection struct {
	mu           sync.RWMutex
	gen          atomic.Uint64
	sessions     map[string]*sessionEntry
	traces       map[string]*traceEntry
	files        map[string]*fileEntry
	fileSessions map[fileSessionKey]*FileSession
	worktrees    map[worktreeKey]*worktreeEntry
	errSigs      map[string]*errorSignatureEntry
	days         *dayTable
	seen         *seenIndex
	inbox        map[inboxKey]*InboxSession
	warnings     map[inboxKey]Evidence
	gap          *CaptureGap

	// identityDays maps each Git/JJ repository or workspace identity value seen
	// on a Captured Event to the UTC day indices that contain it. allDays is
	// every day index with at least one projected event. readGap records that
	// some spool record could not be read.
	identityDays map[string][]uint32
	allDays      []uint32
	readGap      bool

	activity       []compactActivity
	activityPaths  []uint32
	activityByRepo map[uint32][]int
	actSeenHex     map[[16]byte]struct{}
	actSeenOther   map[string]struct{}
	strToID        map[string]uint32
	idToStr        []string
}

type sessionEntry struct {
	Session
	title        titleState
	days         []uint32
	lastActivity time.Time
	openTools    int // tool calls begun (PreToolUse) but not yet finished
}

type traceEntry struct {
	Trace
	days []uint32
}

type fileEntry struct {
	FileArtifact
	sources map[string]bool
}

func New() *Projection {
	return &Projection{
		sessions:     map[string]*sessionEntry{},
		traces:       map[string]*traceEntry{},
		files:        map[string]*fileEntry{},
		fileSessions: map[fileSessionKey]*FileSession{},
		worktrees:    map[worktreeKey]*worktreeEntry{},
		errSigs:      map[string]*errorSignatureEntry{},
		days:         newDayTable(),
		seen:         newSeenIndex(),
		inbox:        map[inboxKey]*InboxSession{},
		warnings:     map[inboxKey]Evidence{},

		identityDays: map[string][]uint32{},

		activityByRepo: map[uint32][]int{},
		actSeenHex:     map[[16]byte]struct{}{},
		actSeenOther:   map[string]struct{}{},
		strToID:        map[string]uint32{},
		idToStr:        []string{""},
	}
}

// Close releases any open cold-index file handle held by the Projection.
func (ix *Projection) Close() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.seen == nil {
		return nil
	}
	return ix.seen.close()
}

// Build rebuilds the Projection from every event in the spool directory,
// streaming each day file into Apply so the spool is never held in memory. A
// missing directory yields an empty Projection; unreadable records are skipped
// by the spool reader and recorded as a read gap.
func Build(dir string) (*Projection, error) {
	return BuildWithCache(dir, "")
}

// resetsGap reports whether applyInbox overwrites gap unconditionally for ev.
func resetsGap(ev event.Event) bool {
	return ev.ID != "" && ev.Source == "firehose" && ev.Name == "parse-error" && ev.Category == event.CategoryMeta
}

// buildNow stamps the rebuild's read gap; a seam for tests.
var buildNow = time.Now

// SourceFirehose is the synthetic source for stream-only derived frames.
const SourceFirehose = transition.Source

// NameStateTransition is the event name for attention-state SSE frames.
const NameStateTransition = transition.Name

// Apply folds one event into the Projection. Events with an id already applied
// are ignored, so replays (e.g. the startup tail overlapping the build read)
// never double-count. When a session's attention state changes, Apply returns
// a stream-only synthetic event (never spooled). When the event reveals an idle
// crossing and also changes state, Apply returns the final transition;
// ApplyResult returns both.
func (ix *Projection) Apply(ev event.Event) *event.Event {
	transitions, _ := ix.ApplyResult(ev)
	if len(transitions) == 0 {
		return nil
	}
	return transitions[len(transitions)-1]
}

// ApplyResult folds one event into the Projection and reports whether its stable id
// was new, along with the attention transitions it caused, in order: an idle
// crossing revealed by the event's arrival, then the event's own change. The
// seen set spans the lifetime of the Projection so an old replay can never be
// counted twice.
func (ix *Projection) ApplyResult(ev event.Event) ([]*event.Event, bool) {
	transitions, applied, _ := ix.ApplyChecked(ev)
	return transitions, applied
}

// ApplyChecked behaves like ApplyResult but surfaces any cold-index I/O error
// instead of misclassifying an unreadable cold ID as newly seen.
func (ix *Projection) ApplyChecked(ev event.Event) ([]*event.Event, bool, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.applyLocked(ev)
}

func (ix *Projection) applyLocked(ev event.Event) ([]*event.Event, bool, error) {
	if ev.Source == SourceFirehose && ev.Name == NameStateTransition {
		return nil, false, nil
	}

	dayStr := ev.Time.UTC().Format("2006-01-02")
	dayIdx := ix.days.intern(dayStr)
	if ev.ID != "" {
		canonicalIdx, added, err := ix.seen.add(ev.ID, dayIdx)
		if err != nil {
			return nil, false, err
		}
		if !added {
			ix.foldActivity(ev, dayIdx, canonicalIdx)
			return nil, false, nil
		}
	}
	ix.foldActivity(ev, dayIdx, 0)

	ix.applyInbox(ev)
	ix.indexDay(ev, dayIdx)
	var transitions []*event.Event

	if ev.SessionID != "" {
		s, ok := ix.sessions[ev.SessionID]
		if !ok {
			s = &sessionEntry{
				Session: Session{
					ID:         ev.SessionID,
					FirstTime:  ev.Time,
					LastTime:   ev.Time,
					State:      StateWorking,
					StateSince: ev.Time,
				},
				lastActivity: ev.Time,
			}
			ix.sessions[ev.SessionID] = s
		}
		// Snapshot the session's evidence of life and attention state as they
		// stood immediately before this event, so an idle crossing that
		// happened *between* the previous event and this one can be applied
		// below using the same rule AdvanceIdle uses live.
		priorLastActivity := s.lastActivity
		priorOpenTools := s.openTools
		priorAttention := Attention{
			State:    s.State,
			Since:    s.StateSince,
			Reason:   s.StateReason,
			HasError: s.HasError,
		}

		s.Events++
		if ev.Time.Before(s.FirstTime) {
			s.FirstTime = ev.Time
		}
		if !ev.Time.Before(s.LastTime) {
			s.LastTime = ev.Time
			s.LastSummary = ev.Summary
			s.LastCategory = ix.intern(string(ev.Category))
		}
		if s.Source == "" {
			s.Source = ix.intern(ev.Source)
		}
		// /sessions aggregates every source under one native id and keeps the
		// first source seen; only that source's evidence may name the row.
		if ev.Source == s.Source && s.title.consider(ev) {
			s.Title = s.title.title
		}
		if s.Agent == "" {
			s.Agent = ix.intern(ev.Agent)
		}
		if s.Repo == "" {
			s.Repo = ix.intern(ev.Repo)
		}
		if s.CWD == "" {
			s.CWD = ix.intern(ev.CWD)
		}
		s.days = addDayIdx(s.days, dayIdx)
		// lastActivity must be monotonic per session, mirroring LastTime above:
		// append order does not establish timestamp order (a source can be
		// applied out of order relative to another, or relative to itself), so
		// a late-arriving event carrying an older source time must not drag
		// the session's evidence of life backwards — that would make the idle
		// sweep derive state_since from stale evidence.
		if !ev.Time.Before(s.lastActivity) {
			s.lastActivity = ev.Time
		}

		switch {
		case strings.HasPrefix(ev.Name, "PreToolUse"):
			s.openTools++
		case strings.HasPrefix(ev.Name, "PostToolUse"):
			if s.openTools > 0 {
				s.openTools--
			}
		case isSessionEnd(ev):
			// A lost PostToolUse must not pin the session out of idle forever.
			s.openTools = 0
		}

		// Codex review finding F1 (round 3): AdvanceIdle's periodic sweep is
		// what normally carries a working session into idle, but that
		// transition is never spooled. Live, the sweep ticks every 5s, so it
		// always gets a chance to run between two real events and the
		// session is already idle by the time a later event (e.g. an error,
		// which does not itself restart the idle clock — see isActivity)
		// arrives. A spool rebuild applies events back-to-back with no sweep
		// interleaved, so without this, the same two events would leave the
		// session "working" until some later sweep derives state_since from
		// whatever event happened to update lastActivity next, rather than
		// from the original threshold crossing — a restart-dependent answer
		// for the same spool. Applying the same crossing TickIdle would
		// apply, using the state exactly as it stood before this event,
		// keeps replay and incremental projection identical regardless of
		// ordering. Errors and other non-activity events do not restart the
		// idle clock: they only ever land here if a crossing already
		// occurred, and the subsequent Transition call decides on top of
		// that honestly-idled state.
		originalState := priorAttention.State
		prev := priorAttention
		crossed, crossedChanged := TickIdle(prev, priorLastActivity, ev.Time, priorOpenTools > 0)
		if crossedChanged {
			prev = crossed
			s.State = crossed.State
			s.StateSince = crossed.Since
			s.StateReason = crossed.Reason
			// The crossing is a real state change in its own right, whether
			// or not this event changes state on top of it. Publish it first
			// so a live subscriber sees the idle interval: without it, a
			// meta event would publish nothing and an activity event would
			// publish working → working, and no later sweep can recover the
			// crossing because the projection has already moved past it.
			transitions = append(transitions, newStateTransition(ev.SessionID, originalState, crossed, ev.Time))
		}
		next, changed := Transition(prev, ev)
		if changed {
			s.State = next.State
			s.StateSince = next.Since
			s.StateReason = next.Reason
			s.HasError = next.HasError
			transitions = append(transitions, newStateTransition(ev.SessionID, prev.State, next, ev.Time))
		}
	}

	if ev.TraceID != "" {
		tr, ok := ix.traces[ev.TraceID]
		if !ok {
			tr = &traceEntry{
				Trace: Trace{ID: ev.TraceID, FirstTime: ev.Time, LastTime: ev.Time},
			}
			ix.traces[ev.TraceID] = tr
		}
		tr.Events++
		if ev.Time.Before(tr.FirstTime) {
			tr.FirstTime = ev.Time
		}
		if !ev.Time.Before(tr.LastTime) {
			tr.LastTime = ev.Time
		}
		tr.days = addDayIdx(tr.days, dayIdx)
	}

	for _, p := range EventFilePaths(ev) {
		ip := ix.intern(p)
		ix.foldFileSession(ev, ip)
		f, ok := ix.files[ip]
		if !ok {
			f = &fileEntry{
				FileArtifact: FileArtifact{Path: ip, FirstTime: ev.Time, LastTime: ev.Time},
				sources:      map[string]bool{},
			}
			ix.files[ip] = f
		}
		f.Events++
		if ev.Time.Before(f.FirstTime) {
			f.FirstTime = ev.Time
		}
		if !ev.Time.Before(f.LastTime) {
			f.LastTime = ev.Time
		}
		if ev.Source != "" {
			src := ix.intern(ev.Source)
			if !f.sources[src] {
				f.sources[src] = true
				f.Sources = append(f.Sources, src)
			}
		}
	}

	ix.foldWorktree(ev)
	ix.foldErrorSignature(ev)
	ix.gen.Add(1)
	return transitions, true, nil
}

// Generation returns a monotonic counter incremented whenever the Projection
// mutates (new event applied or idle transition recorded).
func (ix *Projection) Generation() uint64 {
	return ix.gen.Load()
}

// AdvanceIdle moves quiet working sessions to idle and returns one synthetic
// transition event per session that changed.
func (ix *Projection) AdvanceIdle(now time.Time) []*event.Event {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	var out []*event.Event
	for id, s := range ix.sessions {
		prev := Attention{
			State:    s.State,
			Since:    s.StateSince,
			Reason:   s.StateReason,
			HasError: s.HasError,
		}
		next, changed := TickIdle(prev, s.lastActivity, now, s.openTools > 0)
		if !changed {
			continue
		}
		s.State = next.State
		s.StateSince = next.Since
		s.StateReason = next.Reason
		// The transition publishes now, at the sweep's own tick — never at
		// next.Since, which on a cold rebuild can be hours or days in the
		// past (the session's own threshold crossing). A live timeline
		// appends events in arrival order and never sorts, so a historical
		// Time here would render this row — which just arrived — as if it
		// happened long before rows already on screen. next.Since (the
		// honest "when this state began") still travels in the payload for
		// viewers that need it (see newStateTransition).
		out = append(out, newStateTransition(id, prev.State, next, now))
	}
	if len(out) > 0 {
		ix.gen.Add(1)
	}
	return out
}

func newStateTransition(sessionID string, prev SessionState, next Attention, t time.Time) *event.Event {
	ev := transition.Live(transition.Change{
		SessionID: sessionID,
		State:     string(next.State),
		Prev:      string(prev),
		Reason:    next.Reason,
		HasError:  next.HasError,
		Since:     next.Since,
		At:        t,
	})
	return &ev
}

// EventFilePaths extracts the file paths a file-category event touched.
// Adapters store them differently: claude-code uses payload.file_path,
// opencode payload.file, codex a payload.changes map keyed by path. A
// minimal-mode record holds a {sha256,len} digest where the changes map was;
// that is no path at all.
func EventFilePaths(ev event.Event) []string {
	if ev.Category != event.CategoryFile {
		return nil
	}
	for _, key := range []string{"file_path", "path", "file"} {
		if p, ok := ev.Payload[key].(string); ok && p != "" {
			return []string{p}
		}
	}
	if changes, ok := ev.Payload["changes"].(map[string]any); ok && !isDigest(changes) {
		paths := make([]string, 0, len(changes))
		for p := range changes {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		return paths
	}
	return nil
}

// isDigest reports whether v is a privacy {sha256,len} digest. len is left
// untyped: it is an int in memory and a float64 after a spool round trip.
func isDigest(v map[string]any) bool {
	_, hasSum := v["sha256"].(string)
	_, hasLen := v["len"]
	return len(v) == 2 && hasSum && hasLen
}

// Sessions returns session summaries, most recently active first.
func (ix *Projection) Sessions() []Session {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]Session, 0, len(ix.sessions))
	for _, s := range ix.sessions {
		out = append(out, s.Session)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastTime.Equal(out[j].LastTime) {
			return out[i].LastTime.After(out[j].LastTime)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Session returns one session summary by id.
func (ix *Projection) Session(id string) (Session, bool) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	s, ok := ix.sessions[id]
	if !ok {
		return Session{}, false
	}
	return s.Session, true
}

// SessionDays returns the UTC day files (YYYY-MM-DD) containing the session,
// oldest first, so readers can limit spool reads to the relevant files.
func (ix *Projection) SessionDays(id string) []string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	s, ok := ix.sessions[id]
	if !ok {
		return nil
	}
	return ix.sortedDayNames(s.days)
}

// Traces returns trace summaries, most recently active first.
func (ix *Projection) Traces() []Trace {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]Trace, 0, len(ix.traces))
	for _, tr := range ix.traces {
		out = append(out, tr.Trace)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastTime.Equal(out[j].LastTime) {
			return out[i].LastTime.After(out[j].LastTime)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// TraceDays returns the UTC day files containing the trace, oldest first.
func (ix *Projection) TraceDays(id string) []string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	tr, ok := ix.traces[id]
	if !ok {
		return nil
	}
	return ix.sortedDayNames(tr.days)
}

// Files returns touched-file artifacts, most recently touched first.
func (ix *Projection) Files() []FileArtifact {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]FileArtifact, 0, len(ix.files))
	for _, f := range ix.files {
		art := f.FileArtifact
		if f.Sources != nil {
			art.Sources = append([]string(nil), f.Sources...)
		}
		out = append(out, art)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastTime.Equal(out[j].LastTime) {
			return out[i].LastTime.After(out[j].LastTime)
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func (ix *Projection) sortedDayNames(idxs []uint32) []string {
	out := make([]string, 0, len(idxs))
	for _, idx := range idxs {
		if name := ix.days.name(idx); name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (ix *Projection) sortedDaySetNames(days map[uint32]bool) []string {
	out := make([]string, 0, len(days))
	for idx := range days {
		if name := ix.days.name(idx); name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// indexDay records which day index holds the event under each identity value it
// carries. Runs under the write lock, after exact-ID deduplication.
func (ix *Projection) indexDay(ev event.Event, dayIdx uint32) {
	ix.allDays = addDayIdx(ix.allDays, dayIdx)
	for _, id := range [...]string{ev.RepoID, ev.JJRepoID, ev.WorktreeID, ev.JJWorkspaceID} {
		if id == "" {
			continue
		}
		k := ix.intern(id)
		ix.identityDays[k] = addDayIdx(ix.identityDays[k], dayIdx)
	}
	if ev.Source == SourceFirehose && ev.Name == "parse-error" && ev.Category == event.CategoryMeta {
		// The live tailer reports an unreadable appended record this way.
		ix.readGap = true
	}
}

// IdentityDays returns the UTC day files (YYYY-MM-DD), oldest first, holding
// an event that carries any of the identity values (repository or workspace,
// Git or JJ). Empty values never match.
func (ix *Projection) IdentityDays(values []string) []string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.sortedDaySetNames(ix.unionDays(values))
}

func (ix *Projection) unionDays(values []string) map[uint32]bool {
	out := map[uint32]bool{}
	for _, v := range values {
		for _, day := range ix.identityDays[v] {
			out[day] = true
		}
	}
	return out
}

// TimelineDays returns the candidate day files, newest first, for a historical
// query. Each group is a set of alternative identity values (an identity plus
// its aliases); a day qualifies only if it holds an event for every group, and
// for sessionID when set. No group and no session means every projected day.
// The result is a superset of the days that can hold a matching event; callers
// still apply the exact event filters.
func (ix *Projection) TimelineDays(groups [][]string, sessionID string) []string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var days map[uint32]bool
	narrow := func(next map[uint32]bool) {
		if days == nil {
			days = next
			return
		}
		for day := range days {
			if !next[day] {
				delete(days, day)
			}
		}
	}
	for _, group := range groups {
		narrow(ix.unionDays(group))
	}
	if sessionID != "" {
		s, ok := ix.sessions[sessionID]
		if !ok {
			return nil
		}
		next := make(map[uint32]bool, len(s.days))
		for _, day := range s.days {
			next[day] = true
		}
		narrow(next)
	}
	var out []string
	if days == nil {
		out = ix.sortedDayNames(ix.allDays)
	} else {
		out = ix.sortedDaySetNames(days)
	}
	slices.Reverse(out)
	return out
}

// seenMapForTest returns the full materialized seen map for equivalence tests.
func (ix *Projection) seenMapForTest() map[string]string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.seen.allAsMap(ix.days)
}

// ReadGap reports that some spool record could not be read, either while the
// Projection was rebuilt or later by the live tailer. It describes missing
// evidence, not a captured event.
func (ix *Projection) ReadGap() bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.readGap
}
