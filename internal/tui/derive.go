package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"agentfirehose/internal/event"
	"agentfirehose/internal/transition"
)

// The band and lane views are derived entirely from what the viewer already
// holds: the event ring and engine-owned attention. Nothing here re-folds the
// attention state machine; it only places the engine's answer next to activity.

const (
	bandBuckets = 10
	bandBucket  = 30 * time.Second
	// bandWindow is how long a quiet session stays in the band. Sessions the
	// engine reports as working or needing you stay regardless.
	bandWindow = 10 * time.Minute
	// attentionCap bounds the viewer's copy of engine attention; needs-input
	// entries are never evicted.
	attentionCap = 64
	// laneMaxOpenSpan caps how far an unfinished tool call is drawn: past this
	// we cannot honestly claim it is still running.
	laneMaxOpenSpan = 30 * time.Minute
	// Engine state is trusted only while it is still plausible. A session that
	// has not reported anything for longer than this is a ghost, not a live one.
	needsStaleAfter   = 24 * time.Hour
	workingStaleAfter = laneMaxOpenSpan
	minLaneWidth      = 10
	maxLabelRunes     = 12
	// The dwell bar measures time in the current state against a hairline at
	// five minutes and is full at ten: seven cells before the line, seven
	// after, at half-cell resolution. A session waiting past the line is the
	// one you forgot. The desktop draws the same fractions of the same range.
	dwellCells  = 15
	dwellHair   = 7 // cell index of the five-minute hairline
	dwellMax    = 10 * time.Minute
	dwellHalves = 2 * (dwellCells - 1)

	stateWorking = "working"
	stateIdle    = "idle"
	stateDone    = "done"
)

var laneWindows = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

var sparkGlyphs = []rune("▁▂▃▄▅▆▇█")

// sessionInfo is one session as the band and lane views see it.
type sessionInfo struct {
	ID      string
	Source  string // capture source of the first event seen; empty for attention-only entries
	Label   string // agent, falling back to source family
	Where   string // workspace identity: repo, else cwd (a digest under balanced privacy)
	Last    time.Time
	Summary string
	State   string
	Since   time.Time
	Reason  string
	Buckets [bandBuckets]int // events per bandBucket, oldest first
	// HasError mirrors the engine's HasError overlay for this session.
	HasError bool
}

func isTransition(ev event.Event) bool { return transition.Is(ev) }

// workspaceKey is the identity the matrix and scope compare on; see
// workspaceLabel for how it is printed.
func workspaceKey(repo, cwd string) string {
	if repo != "" {
		return repo
	}
	return cwd
}

// agentLabel is the one place an agent name is prepared for the terminal, so
// every column that prints it is control-sequence safe.
func agentLabel(agent, source string) string {
	label := stripControl(orDefault(agent, source))
	if r := []rune(label); len(r) > maxLabelRunes {
		label = string(r[:maxLabelRunes])
	}
	return label
}

// liveSessions folds the timeline and engine attention into one entry per
// session: needs-you first (longest wait first), then most recent activity.
func (m Model) liveSessions(now time.Time) []sessionInfo {
	byID := map[string]*sessionInfo{}
	ix := m.wscopeIndex()
	for _, ev := range m.events {
		if ev.SessionID == "" || isTransition(ev) {
			continue
		}
		if ix != nil && !ix.has(m.wscope, ev) {
			continue
		}
		s := byID[ev.SessionID]
		if s == nil {
			s = &sessionInfo{ID: ev.SessionID, Source: ev.Source, Label: agentLabel(ev.Agent, ev.Source)}
			byID[ev.SessionID] = s
		}
		if !ev.Time.Before(s.Last) {
			s.Last = ev.Time
			s.Summary = ev.Summary
			if where := workspaceKey(ev.Repo, ev.CWD); where != "" {
				s.Where = where
			}
		}
		age := now.Sub(ev.Time)
		if age < 0 {
			age = 0
		}
		if idx := bandBuckets - 1 - int(age/bandBucket); idx >= 0 && idx < bandBuckets {
			s.Buckets[idx]++
		}
	}
	for id, a := range m.attention {
		if ix != nil && !ix.hasAttention(id, a) {
			continue
		}
		s := byID[id]
		if s == nil {
			s = &sessionInfo{ID: id, Source: a.Source, Label: agentLabel(a.Agent, a.Source)}
			byID[id] = s
		}
		s.State, s.Since, s.Reason, s.HasError = a.State, a.Since, a.Reason, a.HasError
		// a.Last is the engine's own record of this session's last activity
		// (preload, or an ordinary event noteAttention carried forward) and
		// must count even when no matching event survived in the timeline
		// ring — otherwise an idle/done session judged fresh on Last alone
		// (attentionFresh) looks dead here while needsYouCount, which reads
		// a.Last directly, still sees it as live.
		if a.Last.After(s.Last) {
			s.Last = a.Last
		}
		if s.Where == "" {
			s.Where = a.Where
		}
	}
	out := make([]sessionInfo, 0, len(byID))
	for _, s := range byID {
		// A state change is evidence of life only when the engine asserts a
		// live state. A daemon restart stamps every historical session idle,
		// and that must not make hundreds of them live.
		if !attentionFresh(s.State, s.Last, s.Since, now) {
			continue
		}
		if s.Label == "" {
			s.Label = agentLabel("", s.ID)
		}
		if m.scope != nil && !m.scope.has(*s) {
			continue
		}
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.State == stateNeedsInput) != (b.State == stateNeedsInput) {
			return a.State == stateNeedsInput
		}
		// Waiting sessions queue as the desktop Board does: oldest request
		// first, ties by source then id. Later activity never reorders them.
		if a.State == stateNeedsInput {
			if !a.Since.Equal(b.Since) {
				return a.Since.Before(b.Since)
			}
		} else if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.ID < b.ID
	})
	return out
}

// matrixCell is one workspace × agent pair at the workspace altitude: the
// activity of every live session in the pair on one sparkline, the worst of
// their states, and how many there are.
type matrixCell struct {
	Where, Agent string
	Buckets      [bandBuckets]int
	Sessions     int
	State        string
	Last         time.Time
	// HasError is true when any live session folded into this cell has an
	// unresolved error overlay.
	HasError bool
}

type matrix struct {
	Wheres []string     // rows, most recently active first
	Agents []string     // columns, alphabetical
	Cells  []matrixCell // occupied cells in reading order
}

func (mx matrix) cell(where, agent string) (matrixCell, bool) {
	for _, c := range mx.Cells {
		if c.Where == where && c.Agent == agent {
			return c, true
		}
	}
	return matrixCell{}, false
}

// buildMatrix folds live sessions into workspace rows and agent columns.
func buildMatrix(sessions []sessionInfo) matrix {
	type key struct{ where, agent string }
	cells := map[key]*matrixCell{}
	rowLast := map[string]time.Time{}
	agents := map[string]bool{}
	for _, s := range sessions {
		k := key{s.Where, s.Label}
		c := cells[k]
		if c == nil {
			c = &matrixCell{Where: s.Where, Agent: s.Label}
			cells[k] = c
		}
		for i, n := range s.Buckets {
			c.Buckets[i] += n
		}
		c.Sessions++
		c.State = worstState(c.State, s.State)
		c.HasError = c.HasError || s.HasError
		last := s.Last
		if s.Since.After(last) {
			last = s.Since
		}
		if last.After(c.Last) {
			c.Last = last
		}
		if last.After(rowLast[s.Where]) {
			rowLast[s.Where] = last
		}
		agents[s.Label] = true
	}
	var mx matrix
	for w := range rowLast {
		mx.Wheres = append(mx.Wheres, w)
	}
	sort.Slice(mx.Wheres, func(i, j int) bool {
		a, b := mx.Wheres[i], mx.Wheres[j]
		if !rowLast[a].Equal(rowLast[b]) {
			return rowLast[a].After(rowLast[b])
		}
		return a < b
	})
	for a := range agents {
		mx.Agents = append(mx.Agents, a)
	}
	sort.Strings(mx.Agents)
	for _, w := range mx.Wheres {
		for _, a := range mx.Agents {
			if c := cells[key{w, a}]; c != nil {
				mx.Cells = append(mx.Cells, *c)
			}
		}
	}
	return mx
}

var stateRank = map[string]int{stateIdle: 1, stateWorking: 2, stateNeedsInput: 3}

// worstState is the state that most needs the reader: needs you, then
// working, then idle.
func worstState(a, b string) string {
	if stateRank[b] > stateRank[a] {
		return b
	}
	return a
}

// attentionFresh decides whether an attention entry (last real activity
// `last`, plus the engine's own `state`/`since`) is still plausible evidence
// of a live session, as of `now`. `since` is preferred over `last` only while
// the engine still asserts a live state (working or needs_input) — a daemon
// restart's idle stamp is not evidence of life. liveSessions, needsYouCount,
// and oldestNeedsYouReason all call this so they can never drift into
// disagreeing about what counts as fresh.
func attentionFresh(state string, last, since, now time.Time) bool {
	ref := last
	if since.After(ref) && (state == stateNeedsInput || state == stateWorking) {
		ref = since
	}
	return stateFresh(state, ref, now)
}

// stateFresh reports whether a session still belongs on screen: recent
// activity, or an engine state that is still plausible given its age.
func stateFresh(state string, ref, now time.Time) bool {
	if ref.IsZero() {
		return false
	}
	age := now.Sub(ref)
	switch state {
	case stateNeedsInput:
		return age <= needsStaleAfter
	case stateWorking:
		return age <= workingStaleAfter
	default:
		return age <= bandWindow
	}
}

// sparkline draws counts on a shared scale so shapes compare across rows.
// Zero is blank: a gap is the signal, not a short bar.
func sparkline(buckets []int, scale int) string {
	var b strings.Builder
	for _, n := range buckets {
		if n <= 0 || scale <= 0 {
			b.WriteRune(' ')
			continue
		}
		level := (n*len(sparkGlyphs) + scale - 1) / scale
		level = min(max(level, 1), len(sparkGlyphs))
		b.WriteRune(sparkGlyphs[level-1])
	}
	return b.String()
}

// dwellBar draws d as a horizontal bar of dwellCells cells with the hairline
// in place: the fraction of dwellMax, rounded to half a cell (▌), so the bar
// visibly grows while a session waits.
func dwellBar(d time.Duration) string {
	d = min(max(d, 0), dwellMax)
	halves := int((d*dwellHalves + dwellMax/2) / dwellMax)
	cells := make([]rune, dwellCells)
	for i := range cells {
		unit := i
		if i > dwellHair {
			unit = i - 1
		}
		switch {
		case i == dwellHair:
			cells[i] = '│'
		case 2*unit+2 <= halves:
			cells[i] = '█'
		case 2*unit+1 <= halves:
			cells[i] = '▌'
		default:
			cells[i] = ' '
		}
	}
	return string(cells)
}

func formatAge(d time.Duration) string {
	switch {
	case d < time.Second:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// laneCell is one slot of wall time in one session's lane.
type laneCell struct {
	Events int
	Span   bool // a tool call opened earlier is still running through this slot
	Error  bool
	Needs  bool
}

type lane struct {
	sessionInfo
	Cells []laneCell
}

// buildLanes places every session's events on one wall-clock axis that ends
// at now. Tool calls are paired by call id: a start opens a span, the matching
// end closes it, and an unfinished call runs to now (bounded by laneMaxOpenSpan).
func buildLanes(events []event.Event, sessions []sessionInfo, now time.Time, window time.Duration, width int) []lane {
	width = max(width, 1)
	slot := max(window/time.Duration(width), time.Millisecond)
	cellAt := func(t time.Time) int {
		if !t.Before(now) {
			return width - 1
		}
		return width - 1 - int(now.Sub(t)/slot)
	}
	index := make(map[string]int, len(sessions))
	lanes := make([]lane, len(sessions))
	for i, s := range sessions {
		lanes[i] = lane{sessionInfo: s, Cells: make([]laneCell, width)}
		index[s.ID] = i
	}

	type spanKey struct{ source, session, call string }
	type span struct {
		start, end     time.Time
		started, ended bool
	}
	spans := map[spanKey]*span{}
	var order []spanKey
	for _, ev := range events {
		i, ok := index[ev.SessionID]
		if !ok {
			continue
		}
		cells := lanes[i].Cells
		if isTransition(ev) {
			if state, _ := ev.Payload["state"].(string); state == stateNeedsInput {
				if c := cellAt(ev.Time); c >= 0 {
					cells[c].Needs = true
				}
			}
			continue
		}
		if c := cellAt(ev.Time); c >= 0 {
			cells[c].Events++
			if ev.Severity == event.SeverityError || ev.Category == event.CategoryError {
				cells[c].Error = true
			}
		}
		if ev.CallID == "" {
			continue
		}
		phase, _ := ev.Payload["phase"].(string)
		if phase != "start" && phase != "end" {
			continue
		}
		key := spanKey{ev.Source, ev.SessionID, ev.CallID}
		sp := spans[key]
		if sp == nil {
			sp = &span{}
			spans[key] = sp
			order = append(order, key)
		}
		if phase == "start" && !sp.started {
			sp.start, sp.started = ev.Time, true
		} else if phase == "end" && !sp.ended {
			sp.end, sp.ended = ev.Time, true
		}
	}
	for _, key := range order {
		sp := spans[key]
		if !sp.started {
			continue
		}
		ln := &lanes[index[key.session]]
		end := sp.end
		if !sp.ended || end.Before(sp.start) {
			// An unfinished call runs to now only while the engine still says
			// the session is working; otherwise it ends at the last report.
			end = now
			if ln.State != stateWorking && ln.State != "" && !ln.Last.IsZero() {
				end = ln.Last
			}
			if limit := sp.start.Add(laneMaxOpenSpan); limit.Before(end) {
				end = limit
			}
		}
		from, to := max(cellAt(sp.start), 0), cellAt(end)
		for c := from; c <= to && c < width; c++ {
			ln.Cells[c].Span = true
		}
	}
	return lanes
}

var axisSteps = []time.Duration{
	10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute,
	15 * time.Minute, 30 * time.Minute, time.Hour,
}

func axisStep(slot time.Duration) time.Duration {
	for _, step := range axisSteps {
		if step >= 10*slot {
			return step
		}
	}
	return axisSteps[len(axisSteps)-1]
}

// laneAxis labels whole clock times that fall inside the window, so labels
// slide left as time passes instead of showing arbitrary offsets from now.
func laneAxis(now time.Time, window time.Duration, width int) string {
	width = max(width, 1)
	slot := max(window/time.Duration(width), time.Millisecond)
	step := axisStep(slot)
	layout := "15:04"
	if step < time.Minute {
		layout = "15:04:05"
	}
	cells := []rune(strings.Repeat(" ", width))
	start := now.Add(-window)
	next := 0
	for i := 0; i < width; i++ {
		t := start.Add(time.Duration(i) * slot)
		mark := t.Truncate(step)
		if !mark.After(t.Add(-slot)) {
			continue
		}
		label := []rune("╷" + mark.Local().Format(layout))
		if i < next || i+len(label) > width {
			continue
		}
		copy(cells[i:], label)
		next = i + len(label) + 1
	}
	return string(cells)
}

func windowLabel(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}
