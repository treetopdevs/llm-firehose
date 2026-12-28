// Package tui renders the live firehose timeline with Bubble Tea.
package tui

import (
	"cmp"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"agentfirehose/internal/event"
	"agentfirehose/internal/livesubscription"
	"agentfirehose/internal/store"
	"agentfirehose/internal/transition"
)

const (
	maxEvents       = 20000
	coalesceWindow  = 5 * time.Second
	stateNeedsInput = "needs_input"
)

// EventMsg delivers one new event into the model.
type EventMsg struct{ Event event.Event }

// ExportFunc writes events somewhere and returns a description of where.
type ExportFunc func([]event.Event) (string, error)

// SessionAttention is the engine-owned Projection state needed by the view.
type SessionAttention struct {
	ID     string
	Source string
	Agent  string
	Repo   string
	CWD    string
	State  string
	Since  time.Time
	Reason string
	// Last is the session's last real activity (projection/capture Session's
	// LastTime), used to tell a live needs_input/working state from one a
	// daemon restart stamped over a long-dead session.
	Last time.Time
	// HasError mirrors the engine's HasError overlay: an error was observed
	// in this session and no activity has cleared it yet.
	HasError bool
}

type attention struct {
	State    string
	Since    time.Time
	Reason   string
	Source   string
	Agent    string
	Where    string
	Last     time.Time
	HasError bool
}

// altitude is the reading distance: the workspace matrix, or the session
// strip over event rows. The call altitude is a selected event (detail).
type altitude int

const (
	altSession altitude = iota
	altWorkspace
	altWorktree
)

// cellScope narrows the session altitude to one workspace × agent cell.
type cellScope struct{ Where, Agent string }

func (c cellScope) has(s sessionInfo) bool {
	return s.Where == c.Where && s.Label == c.Agent
}

// holds reports whether an event itself is in the cell. Sessions are also
// members through any one of their events; see Model.scoped.
func (c cellScope) holds(ev event.Event) bool {
	return !isTransition(ev) && workspaceKey(ev.Repo, ev.CWD) == c.Where &&
		agentLabel(ev.Agent, ev.Source) == c.Agent
}

// tickMsg redraws once a second so ages, sparklines, and the lane axis move
// even when no event arrives.
type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// Model is the Bubble Tea model for the firehose view.
type Model struct {
	ch      <-chan event.Event
	events  []event.Event
	filter  store.Filter
	catIdx  int
	srcIdx  int
	sources []string // discovered source families, for cycling
	// conn is the feed this view reads, not capture: hooks record regardless.
	conn     livesubscription.Connection
	paused   bool
	frozen   int // len(events) at pause time
	unread   int
	total    int
	cursor   int // -1 = follow bottom
	detail   *event.Event
	search   bool
	buf      string
	compact  bool
	status   string
	width    int
	height   int
	ExportFn ExportFunc
	// attention mirrors engine-owned session state: the NEEDS YOU indicator,
	// the band's state column, and lane labels all read from it.
	attention map[string]attention
	help      bool
	scroll    int  // rows scrolled in the help or call view
	lanes     bool // the strip over the rows is lanes rather than the band
	laneIdx   int  // index into laneWindows
	alt       altitude
	scope     *cellScope
	cellIdx   int // selected cell at the workspace altitude, reading order
	now       func() time.Time

	// Moving between places: see nav.go.
	cellKey    cellScope // the selected cell by identity, since the matrix reorders
	hasCellKey bool
	feedLanes  bool // the reader's strip choice for the whole feed
	back       []place
	forward    []place
	navNote    string // a one-key note, cleared by the next key

	// Worktree rung: the list altitude between workspace and session.
	wsrc          WorktreeSource
	worktrees     []WorktreeRow
	wtKnown       bool
	wtSel         string // wtKey of the selected row, so refreshes keep it
	wtLost        bool   // the selected row vanished in a refresh; cleared on the next key
	wtIdx         int
	wtTop         int
	wtUnavailable bool
	wtErr         error
	wtInflight    bool
	wtFetchedAt   time.Time // last successful fetch only
	wscope        *worktreeScope
}

var categoryCycle = []event.Category{
	"", event.CategorySession, event.CategoryPrompt, event.CategoryMessage,
	event.CategoryTool, event.CategoryFile, event.CategoryPermission,
	event.CategoryShell, event.CategoryError, event.CategoryMeta,
}

func NewModel(ch <-chan event.Event) Model {
	return Model{
		ch: ch, cursor: -1, width: 80, height: 24, attention: map[string]attention{},
		laneIdx: 1, now: time.Now,
	}
}

// Preload seeds the model with historical events (spool replay) so the
// timeline is populated before live events arrive.
func (m Model) Preload(evs []event.Event) Model {
	m.events = append(m.events, evs...)
	m.total += len(evs)
	for _, ev := range evs {
		if !hasSource(m.sources, ev.Source) {
			m.sources = append(m.sources, ev.Source)
		}
	}
	return m
}

// PreloadSessions seeds attention from the Capture Engine Projection. Durable
// history is presentation data and is not folded a second time by the view.
func (m Model) PreloadSessions(sessions []SessionAttention) Model {
	if m.attention == nil {
		m.attention = map[string]attention{}
	}
	for _, session := range sessions {
		if session.ID == "" || session.State == "" || session.State == stateDone {
			continue
		}
		m.attention[session.ID] = attention{
			State: session.State, Since: session.Since, Reason: session.Reason,
			Source: session.Source, Agent: session.Agent, Where: workspaceKey(session.Repo, session.CWD),
			Last: session.Last, HasError: session.HasError,
		}
	}
	m.boundAttention()
	return m
}

// Paused reports whether live scrolling is held.
func (m Model) Paused() bool { return m.paused }

// Filter exposes the active filter (for tests and status display).
func (m Model) Filter() store.Filter { return m.filter }

func (m Model) Init() tea.Cmd { return tea.Batch(m.wait(), tick()) }

func (m Model) wait() tea.Cmd {
	if m.ch == nil {
		return nil
	}
	ch := m.ch
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return EventMsg{Event: ev}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.syncWorktreeSelection()
		return m, nil
	case WorktreesMsg:
		return m.applyWorktrees(msg), nil
	case EventMsg:
		if conn, ok := livesubscription.ConnectionFrom(msg.Event); ok {
			m.conn = conn
			return m, m.wait()
		}
		m.noteAttention(msg.Event)
		if transition.IsReconciled(msg.Event) {
			return m, m.wait()
		}
		m.noteWorktreeScope(msg.Event)
		m.events = append(m.events, msg.Event)
		m.total++
		if len(m.events) > maxEvents {
			drop := len(m.events) - maxEvents
			m.events = m.events[drop:]
			if m.frozen > 0 {
				m.frozen = max(0, m.frozen-drop)
			}
		}
		if !hasSource(m.sources, msg.Event.Source) {
			m.sources = append(m.sources, msg.Event.Source)
		}
		if m.paused {
			m.unread++
		}
		return m, m.wait()
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tickMsg:
		if m.shouldRefreshWorktrees(m.now()) {
			m.wtInflight = true
			return m, tea.Batch(tick(), fetchWorktrees(m.wsrc))
		}
		return m, tick()
	}
	return m, nil
}

func hasSource(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.navNote = ""
	// A terminal sends Esc as a prefix byte, so Esc pressed just before a
	// bracket arrives as one alt+bracket key. Honor both presses.
	if k := msg.String(); k == "alt+[" || k == "alt+]" {
		escaped, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
		return escaped.(Model).handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: msg.Runes})
	}
	if m.search {
		switch msg.Type {
		case tea.KeyCtrlC:
			return m, tea.Quit
		case tea.KeyEnter:
			before := m
			m.search = false
			m.filter.Text = m.buf
			m.keepSelection(before)
		case tea.KeyEsc:
			before := m
			m.search = false
			m.buf = ""
			m.filter.Text = ""
			m.keepSelection(before)
		case tea.KeyBackspace:
			_, size := utf8.DecodeLastRuneInString(m.buf)
			m.buf = m.buf[:len(m.buf)-size]
		case tea.KeySpace:
			m.buf += " "
		case tea.KeyRunes:
			m.buf += string(msg.Runes)
		}
		return m, nil
	}
	if m.detail != nil {
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "esc", "q":
			m.detail, m.scroll = nil, 0
		case "up", "k":
			m.scrollPage(-1)
		case "down", "j":
			m.scrollPage(1)
		}
		return m, nil
	}
	if m.help {
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "esc", "q", "enter", "?":
			m.help, m.scroll = false, 0
		case "up", "k":
			m.scrollPage(-1)
		case "down", "j":
			m.scrollPage(1)
		}
		return m, nil
	}
	if moved, ok := m.handlePlaceKey(msg.String()); ok {
		return moved, nil
	}
	if m.alt == altWorkspace {
		return m.handleWorkspaceKey(msg)
	}
	if m.alt == altWorktree {
		return m.handleWorktreeKey(msg)
	}
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "w":
		return m.enterWorktrees()
	case "esc":
		// A selected row is cleared first, so one Esc never both drops the
		// selection and leaves the view.
		if m.cursor >= 0 {
			m.cursor = -1
			return m, nil
		}
		m.pushPlace()
		toList := m.wscope != nil
		m.leaveScope()
		if toList {
			// Ascend to the worktree list, selection unchanged.
			m.alt = altWorktree
			return m, nil
		}
		// Ascend: the workspace shows everything, with the cursor left on
		// the cell we came from.
		m.alt = altWorkspace
	case " ":
		if m.paused {
			m.paused = false
			m.frozen = 0
			m.unread = 0
			m.cursor = -1
		} else {
			m.paused = true
			m.frozen = len(m.events)
		}
	case "enter":
		rows := m.visibleRows()
		if len(rows) > 0 {
			i := m.cursor
			if i < 0 || i >= len(rows) {
				i = len(rows) - 1
			}
			ev := rows[i].Event
			m.detail = &ev
		}
	case "up", "k":
		rows := m.visibleRows()
		if m.cursor < 0 || m.cursor >= len(rows) {
			m.cursor = len(rows) - 1
		}
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		rows := m.visibleRows()
		if m.cursor >= 0 && m.cursor < len(rows)-1 {
			m.cursor++
		} else {
			m.cursor = -1 // back to follow
		}
	case "f":
		before := m
		m.catIdx = (m.catIdx + 1) % len(categoryCycle)
		m.filter.Category = categoryCycle[m.catIdx]
		m.keepSelection(before)
	case "a":
		before := m
		cycle := append([]string{""}, m.sources...)
		m.srcIdx = (m.srcIdx + 1) % len(cycle)
		m.filter.Source = cycle[m.srcIdx]
		m.keepSelection(before)
	case "/":
		m.search = true
		m.buf = ""
	case "t":
		m.compact = !m.compact
	case "?":
		m.help = true
	case "l":
		m.lanes = !m.lanes
	case "-":
		m.laneIdx = max(m.laneIdx-1, 0)
	case "+", "=":
		m.laneIdx = min(m.laneIdx+1, len(laneWindows)-1)
	case "e":
		if m.ExportFn != nil {
			evs := m.filteredEvents()
			if dest, err := m.ExportFn(evs); err != nil {
				m.status = "export failed: " + err.Error()
			} else {
				m.status = fmt.Sprintf("exported %d events to %s", len(evs), dest)
			}
		}
	}
	return m, nil
}

// keepSelection re-places the cursor after a filter change: on the row that
// now holds the selected event, or else another observation from its old row
// (a filter can hide the one a row is named after), else at the nearest index.
// With no rows left the feed follows again.
func (m *Model) keepSelection(before Model) {
	if m.cursor < 0 {
		return
	}
	oldEvents := before.filteredEvents()
	old, oldRow := store.CoalesceMembers(oldEvents, coalesceWindow)
	if len(old) == 0 {
		m.cursor = -1
		return
	}
	i := min(m.cursor, len(old)-1)
	rows, newRow := store.CoalesceMembers(m.filteredEvents(), coalesceWindow)
	if j, ok := newRow[old[i].Event.ID]; ok && old[i].Event.ID != "" {
		m.cursor = j
		return
	}
	found := -1
	for _, ev := range oldEvents {
		if j, ok := newRow[ev.ID]; ok && ev.ID != "" && oldRow[ev.ID] == i {
			found = j // the latest one wins, as it names a row
		}
	}
	if found < 0 {
		found = min(i, len(rows)-1)
	}
	m.cursor = found
}

// handleWorkspaceKey moves between occupied cells in reading order; enter
// descends into the selected cell with the strip switched to lanes, which is
// how a session reads at that altitude.
func (m Model) handleWorkspaceKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.help = true
	case "w":
		return m.enterWorktrees()
	case "up", "k", "left", "h":
		cells := buildMatrix(m.liveSessions(m.now())).Cells
		m.selectCell(cells, m.selectedCellIndex(cells)-1)
	case "down", "j", "right":
		cells := buildMatrix(m.liveSessions(m.now())).Cells
		m.selectCell(cells, m.selectedCellIndex(cells)+1)
	case "enter":
		cells := buildMatrix(m.liveSessions(m.now())).Cells
		if len(cells) == 0 {
			return m, nil
		}
		m.selectCell(cells, m.selectedCellIndex(cells))
		m.pushPlace()
		m.enterScope()
		scope := m.cellKey
		m.scope = &scope
	}
	return m, nil
}

func (m Model) filteredEvents() []event.Event {
	evs := m.events
	if m.paused {
		evs = evs[:m.frozen]
	}
	evs = m.scoped(evs)
	out := make([]event.Event, 0, len(evs))
	for _, ev := range evs {
		if m.filter.Match(ev) {
			out = append(out, ev)
		}
	}
	return out
}

// scoped keeps the events of the sessions in the scope cell. A session is a
// member through its engine attention or through any one of its events, so
// transitions and events without a workspace stay with their session.
func (m Model) scoped(evs []event.Event) []event.Event {
	if m.wscope != nil {
		ix := m.wscopeIndex()
		out := make([]event.Event, 0, len(evs))
		for _, ev := range evs {
			if ix.has(m.wscope, ev) {
				out = append(out, ev)
			}
		}
		return out
	}
	if m.scope == nil {
		return evs
	}
	in := map[string]bool{}
	for id, a := range m.attention {
		if a.Where == m.scope.Where && agentLabel(a.Agent, a.Source) == m.scope.Agent {
			in[id] = true
		}
	}
	for _, ev := range evs {
		if ev.SessionID != "" && m.scope.holds(ev) {
			in[ev.SessionID] = true
		}
	}
	out := make([]event.Event, 0, len(evs))
	for _, ev := range evs {
		if m.scope.holds(ev) || (ev.SessionID != "" && in[ev.SessionID]) {
			out = append(out, ev)
		}
	}
	return out
}

func (m Model) visibleRows() []store.Row {
	return store.Coalesce(m.filteredEvents(), coalesceWindow)
}

// noteAttention applies engine-owned, live-only Projection transitions.
func (m Model) noteAttention(ev event.Event) {
	if frames, ok := transition.Batch(ev); ok {
		// Evict once, after the whole snapshot is in.
		for _, frame := range frames {
			m.applyAttention(frame)
		}
		m.boundAttention()
		return
	}
	m.applyAttention(ev)
	// Only a transition can add a session or make one evictable.
	if isTransition(ev) {
		m.boundAttention()
	}
}

func (m Model) applyAttention(ev event.Event) {
	if ev.SessionID == "" || m.attention == nil {
		return
	}
	if !isTransition(ev) {
		// An ordinary event is real evidence the session is alive, the same
		// evidence liveSessions already reads straight off m.events. An
		// already-tracked session's Last must move forward with it so
		// needsYouCount/oldestNeedsYouReason (which have no access to the
		// event ring) do not disagree with liveSessions about what counts as
		// fresh. A session with no attention entry yet needs none created
		// here — it cannot appear in the header until a transition tracks it.
		//
		// Normal state.transition frames carry no agent/workspace identity
		// (only a reconciliation snapshot stamps that), so an attention
		// entry's Source/Agent/Where would otherwise stay empty for the
		// entire life of a session that never needed input or idled with an
		// identified transition. liveSessions papers over this by reading
		// identity straight off the session's own events in the ring — but
		// once every one of those events ages out of the bounded 20,000-event
		// ring, there is nothing left to fall back on and the session lands
		// in an unknown workspace cell. Ordinary events already carry the
		// session's real identity, the same way a reconciliation snapshot
		// does, so fold it in here too.
		if prev, ok := m.attention[ev.SessionID]; ok {
			changed := false
			if ev.Time.After(prev.Last) {
				prev.Last = ev.Time
				changed = true
			}
			if ev.Source != "" && prev.Source == "" {
				prev.Source = ev.Source
				changed = true
			}
			if ev.Agent != "" && prev.Agent == "" {
				prev.Agent = ev.Agent
				changed = true
			}
			if w := workspaceKey(ev.Repo, ev.CWD); w != "" && prev.Where == "" {
				prev.Where = w
				changed = true
			}
			if changed {
				m.attention[ev.SessionID] = prev
			}
		}
		return
	}
	state, _ := ev.Payload["state"].(string)
	if state == "" || state == stateDone {
		delete(m.attention, ev.SessionID)
		return
	}
	reason, _ := ev.Payload["reason"].(string)
	if reason == "" && state == stateNeedsInput {
		reason = ev.Summary
	}
	hasError, _ := ev.Payload["has_error"].(bool)
	prev := m.attention[ev.SessionID]
	// last_time is present only on a reconciliation snapshot (client and
	// daemonless reconnect paths): the session's real last activity, needed
	// when the session's own events have scrolled out of the bounded
	// recovery window and there is no prior attention entry to carry Last
	// forward from. An ordinary transition carries no such key, so Last
	// keeps its usual carry-forward behavior.
	last := prev.Last
	if lastTime, ok := ev.Payload["last_time"].(time.Time); ok && lastTime.After(last) {
		last = lastTime
	}
	// since is the state's own honest start time, carried in the payload
	// separately from ev.Time (when this transition was published). They
	// coincide for an ordinary state change, but not for an idle sweep after
	// a restart (ev.Time is the sweep's tick; since is the historical
	// threshold crossing) or for a transition that only flips has_error
	// (ev.Time is the error's own arrival; since is unchanged from whatever
	// state the session was already in). Using ev.Time here would restart
	// the viewer's dwell clock in both cases.
	since := ev.Time
	if s, ok := ev.Payload["since"].(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			since = parsed
		}
	} else if state == prev.State && reason == prev.Reason && hasError && !prev.HasError {
		// Version skew: a daemon old enough to predate the "since" payload
		// key (wave 3) carries none at all. Falling back to ev.Time is right
		// for a genuine state change, but an error-only transition — same
		// state, same reason, only has_error flipping — publishes at the
		// error's own arrival, not the state's start; keep the prior
		// state_since instead of resetting a long wait's dwell clock.
		//
		// That fallback must only fire when the error is being newly raised
		// (prior HasError false, this one true): recovery — an activity
		// event with prev.HasError true, which Transition (attention.go)
		// resets Since for even though the primary state does not change —
		// has the exact same state and reason on the way in and the way
		// out. Guarding on the has_error edge tells the two apart; anything
		// else (recovery, or has_error unchanged) falls back to ev.Time.
		since = prev.Since
	}
	// Identity (source/agent/workspace) is normally carried forward from the
	// session's prior attention entry, seeded once by PreloadSessions or an
	// earlier transition. A reconciliation snapshot (client and daemonless
	// reconnect paths) instead stamps the event's own Agent/Repo/CWD and a
	// payload source: the only source of truth when a session has no prior
	// attention entry and its own events have scrolled out of the bounded
	// recovery ring, which otherwise leaves it with an empty identity and
	// puts its restored state under an unknown workspace cell.
	source := prev.Source
	if s, ok := ev.Payload["source"].(string); ok && s != "" {
		source = s
	}
	agent := prev.Agent
	if ev.Agent != "" {
		agent = ev.Agent
	}
	where := prev.Where
	if w := workspaceKey(ev.Repo, ev.CWD); w != "" {
		where = w
	}
	m.attention[ev.SessionID] = attention{
		State: state, Since: since, Reason: reason,
		Source: source, Agent: agent, Where: where, Last: last,
		HasError: hasError,
	}
}

// boundAttention evicts the stalest routine entries past attentionCap.
// Sessions that need you are never evicted.
func (m Model) boundAttention() {
	excess := len(m.attention) - attentionCap
	if excess <= 0 {
		return
	}
	routine := make([]string, 0, len(m.attention))
	for id, a := range m.attention {
		if a.State != stateNeedsInput {
			routine = append(routine, id)
		}
	}
	// Stalest first; one sort, since a startup snapshot can hold thousands.
	slices.SortFunc(routine, func(a, b string) int {
		return cmp.Or(m.attention[a].Since.Compare(m.attention[b].Since), cmp.Compare(a, b))
	})
	for _, id := range routine[:min(excess, len(routine))] {
		delete(m.attention, id)
	}
}

// needsYouCount is the header's count of sessions genuinely waiting on the
// reader right now. It applies the same freshness rule liveSessions applies
// at the session and workspace altitudes — a session that asked a question
// and then died must not haunt the header forever. The count stays global
// (not narrowed by m.scope), matching the header's existing behavior.
func (m Model) needsYouCount() int {
	now := m.now()
	n := 0
	for _, a := range m.attention {
		if a.State == stateNeedsInput && attentionFresh(a.State, a.Last, a.Since, now) {
			n++
		}
	}
	return n
}

func (m Model) oldestNeedsYouReason() string {
	now := m.now()
	var best attention
	var bestID string
	found := false
	for id, a := range m.attention {
		if a.State != stateNeedsInput || !attentionFresh(a.State, a.Last, a.Since, now) {
			continue
		}
		// The queue order liveSessions uses: oldest request, then source, then id.
		first := a.Since.Before(best.Since)
		if a.Since.Equal(best.Since) {
			first = a.Source < best.Source || (a.Source == best.Source && id < bestID)
		}
		if !found || first {
			best, bestID = a, id
			found = true
		}
	}
	if !found {
		return ""
	}
	return best.Reason
}
