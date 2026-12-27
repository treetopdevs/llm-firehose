package capture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"agentfirehose/internal/capture/internal/projection"
	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

// ErrAutopsyAmbiguousSource reports a session ID shared by several sources.
var ErrAutopsyAmbiguousSource = errors.New("capture: session has more than one source; name one")

// Autopsy is a report of one session built only from Captured Events.
type Autopsy struct {
	SessionID string           `json:"session_id"`
	Sources   []string         `json:"sources"`
	Title     string           `json:"title,omitempty"`
	FirstTime time.Time        `json:"first_time"`
	LastTime  time.Time        `json:"last_time"`
	Events    int              `json:"events"`
	Grouping  string           `json:"grouping"` // "turns" | "partial" | "none"
	Turns     []AutopsyTurn    `json:"turns"`    // order of first appearance
	Outside   *AutopsyTurn     `json:"unassigned,omitempty"`
	Files     []AutopsyFile    `json:"files"`
	Errors    []AutopsyError   `json:"errors"` // Error Signatures, this session only
	End       AutopsyEnd       `json:"end"`
	Unknowns  []AutopsyUnknown `json:"unknowns"`
}

// AutopsyTurn is one source-native turn, or the events outside any turn.
type AutopsyTurn struct {
	Index     int           `json:"index"` // 1-based; 0 for unassigned
	ID        string        `json:"id,omitempty"`
	IDField   string        `json:"id_field,omitempty"` // "turn_id" | "prompt_id"
	State     string        `json:"state"`              // ended | failed | aborted | no_end_captured
	FirstTime time.Time     `json:"first_time"`
	LastTime  time.Time     `json:"last_time"`
	Events    int           `json:"events"`
	Bracketed int           `json:"bracketed_events,omitempty"`
	Asked     []AutopsyText `json:"asked"`
	Reply     *AutopsyText  `json:"reply,omitempty"` // last captured reply
	Tools     []AutopsyTool `json:"tools"`
	Steps     []AutopsyStep `json:"steps"`
	Omitted   int           `json:"omitted_steps,omitempty"`
}

// AutopsyText is a prompt or reply as far as it was captured.
type AutopsyText struct {
	EventID string `json:"event_id"`
	Status  string `json:"status"` // captured | truncated | digested | not_captured
	Text    string `json:"text,omitempty"`
}

// AutopsyTool counts the calls of one tool in a turn.
type AutopsyTool struct {
	Name     string `json:"name"`
	Calls    int    `json:"calls"`
	Failed   int    `json:"failed"`
	NoResult int    `json:"no_result"`
}

// AutopsyStep is one call, permission event, error or compaction.
type AutopsyStep struct {
	EventID         string    `json:"event_id"`
	Time            time.Time `json:"time"`
	Category        string    `json:"category"`
	Summary         string    `json:"summary"`
	Outcome         string    `json:"outcome,omitempty"` // ended | failed | no_result; calls only
	ExitCode        *int      `json:"exit_code,omitempty"`
	PreviousEventID string    `json:"previous_event_id,omitempty"` // previous matching command in this turn
	Paths           []string  `json:"paths,omitempty"`
}

// AutopsyFile is one path file tools touched.
type AutopsyFile struct {
	Path   string `json:"path"`
	Calls  int    `json:"calls"`
	Failed int    `json:"failed"`
	Turns  []int  `json:"turns"`
}

// AutopsyError is one Error Signature counted within the session.
type AutopsyError struct {
	Key      string   `json:"key"`
	Summary  string   `json:"summary"`
	Count    int      `json:"count"`
	Recurred bool     `json:"recurred"`
	Turns    []int    `json:"turns"`
	EventIDs []string `json:"event_ids"`
}

// AutopsyEnd says which end markers were captured. EventID, Name, Summary and
// Time describe the last non-meta event.
type AutopsyEnd struct {
	State     string    `json:"state"` // session_end_captured | turn_end_captured | no_end_captured
	EventID   string    `json:"event_id,omitempty"`
	Name      string    `json:"name,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Time      time.Time `json:"time"`
	OpenCalls int       `json:"open_calls"`
}

// AutopsyUnknown is something the report cannot tell.
type AutopsyUnknown struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Count  int    `json:"count"`
}

// Report limits. Counts stay exact; only the listed text and ids are cut.
const (
	autopsyMaxTextRunes = 2000
	autopsyMaxSteps     = 40
	autopsyMaxEventIDs  = 20
	// autopsyBalancedRunes is the length of a value balanced mode cut: 240
	// runes and the ellipsis.
	autopsyBalancedRunes = 241
)

// BuildAutopsy folds events, in spool order, into a report.
func BuildAutopsy(sessionID, source string, events []event.Event) (Autopsy, error) {
	fold := newAutopsyFold(sessionID, source)
	for _, ev := range events {
		fold.add(ev)
	}
	return fold.report()
}

// Autopsy reports one session from the day files the Projection names. It scans
// them itself because history() discards read gaps.
func (e *Engine) Autopsy(ctx context.Context, id, source string) (Autopsy, error) {
	if err := ctx.Err(); err != nil {
		return Autopsy{}, err
	}
	days := e.projection.SessionDays(id)
	if len(days) == 0 {
		return Autopsy{}, fmt.Errorf("%w: session %q", ErrNotFound, id)
	}
	return autopsyScan(ctx, e.scanDay, e.spoolDir, days, id, source)
}

// AutopsyOnce reports one session by reading every day file, without a
// Projection.
func AutopsyOnce(ctx context.Context, spoolDir, id, source string) (Autopsy, error) {
	if spoolDir == "" {
		return Autopsy{}, fmt.Errorf("capture: spool directory is required")
	}
	files, err := spool.SpoolDayFiles(spoolDir)
	if err != nil {
		return Autopsy{}, err
	}
	days := make([]string, len(files))
	for i, file := range files {
		days[i] = strings.TrimSuffix(filepath.Base(file), ".ndjson")
	}
	return autopsyScan(ctx, spool.ScanDay, spoolDir, days, id, source)
}

// autopsyScan folds the named days. Unreadable records count only on days that
// hold an event of the session, so a full scan and a day-indexed one agree.
func autopsyScan(ctx context.Context, scan dayScanner, dir string, days []string, id, source string) (Autopsy, error) {
	var filter spool.Prefilter
	if needles, ok := spool.IdentityNeedles([]string{id}); ok {
		filter = spool.Prefilter{needles}
	}
	fold := newAutopsyFold(id, source)
	for _, day := range days {
		gaps, matched := 0, false
		err := scan(ctx, dir, day, filter, func() { gaps++ }, func(ev event.Event) {
			if fold.add(ev) {
				matched = true
			}
		})
		if contextErr := ctx.Err(); contextErr != nil {
			return Autopsy{}, contextErr
		}
		if err != nil {
			return Autopsy{}, err
		}
		if matched {
			fold.gap(gaps)
		}
	}
	return fold.report()
}

// autopsyFold drops payload and raw with each event. What it keeps still grows
// with the session: every event id (exact dedupe), one record per call, the
// listed prompts and each Error Signature. Non-call steps are capped.
type autopsyFold struct {
	id, source  string
	sources     map[string]bool
	seen        map[string]bool
	seq         int
	events      int
	first, last time.Time

	title              string
	titleAuthoritative bool
	titleAt            time.Time
	titleID            string

	turns   []*autopsyTurnState
	byTurn  map[string]*autopsyTurnState
	outside *autopsyTurnState
	calls   []*autopsyCall
	byCall  map[string]*autopsyCall
	errs    map[string]*autopsyErrorState
	bracket string // open Codex rollout turn

	judgedIn, judgedOut int
	sessionStart        bool
	sessionEnd, turnEnd bool
	lastSignal          AutopsyEnd
	unknownEvents       int
	unreadable          int
}

type autopsyTurnState struct {
	AutopsyTurn
	span  autopsySpan
	asked []autopsyText
	reply *AutopsyText
	steps []autopsyStep
	// Of the non-call steps only the first of each kind can be listed.
	keptFailed, keptOther, skipped int
	aborted, failed, ended         bool
}

type autopsyText struct {
	AutopsyText
	identity  string // hash of the full text or the digest; never rendered
	messageID string
	name      string
}

type autopsyStep struct {
	AutopsyStep
	seq    int
	failed bool
}

// autopsySpan counts events and their time bounds.
type autopsySpan struct {
	events      int
	first, last time.Time
}

func (s *autopsySpan) add(o autopsySpan) {
	if s.events == 0 || o.first.Before(s.first) {
		s.first = o.first
	}
	if s.events == 0 || o.last.After(s.last) {
		s.last = o.last
	}
	s.events += o.events
}

func autopsyInstant(t time.Time) autopsySpan { return autopsySpan{events: 1, first: t, last: t} }

type autopsyCall struct {
	command   [3]string
	resultSeq int
	seq       int
	turn      *autopsyTurnState
	name      string
	nameRank  int
	step      AutopsyStep
	stepRank  int

	file, failed, terminal bool
	hook, rollout          bool
	outputResult           bool // a rollout *_output:* result
	otherResult            bool // any other result
	changes, paths         []string
	digestedPath           bool

	// Events that carry no turn of their own follow the call's turn.
	orphans autopsySpan
}

type autopsyErrorState struct {
	AutopsyError
	turns map[*autopsyTurnState]bool
	calls map[*autopsyCall]bool
}

func newAutopsyFold(id, source string) *autopsyFold {
	return &autopsyFold{
		id: id, source: source,
		sources: map[string]bool{},
		seen:    map[string]bool{},
		byTurn:  map[string]*autopsyTurnState{},
		outside: &autopsyTurnState{},
		byCall:  map[string]*autopsyCall{},
		errs:    map[string]*autopsyErrorState{},
	}
}

func (f *autopsyFold) gap(n int) { f.unreadable += n }

// add folds one event and reports whether it belongs to the session.
func (f *autopsyFold) add(ev event.Event) bool {
	if ev.SessionID != f.id || f.source != "" && ev.Source != f.source {
		return false
	}
	if ev.ID != "" {
		if f.seen[ev.ID] {
			return true
		}
		f.seen[ev.ID] = true
	}
	f.seq++
	f.events++
	f.sources[ev.Source] = true
	if f.events == 1 || ev.Time.Before(f.first) {
		f.first = ev.Time
	}
	if f.events == 1 || ev.Time.After(f.last) {
		f.last = ev.Time
	}
	f.addTitle(ev)
	switch ev.Name {
	case "SessionStart", "session.created", "session_meta":
		f.sessionStart = true
	case "adapter.unknown_event":
		f.unknownEvents++
	}
	if strings.HasPrefix(ev.Name, "unmapped:") {
		f.unknownEvents++
	}

	turn, bracketed := f.turnOf(ev)
	call, newCall := f.callOf(ev, turn)
	if turn == nil && call == nil {
		turn = f.outside
	}
	if turn != nil {
		turn.span.add(autopsyInstant(ev.Time))
		if bracketed {
			turn.Bracketed++
		}
	} else {
		call.orphans.add(autopsyInstant(ev.Time))
	}
	if call == nil && autopsyJudged(ev.Category) {
		if turn == f.outside {
			f.judgedOut++
		} else {
			f.judgedIn++
		}
	}
	if call != nil && turn != nil {
		f.judgedIn++
	}

	newPrompt := ev.Category == event.CategoryPrompt && f.addPrompt(turn, ev)
	if newPrompt || newCall {
		f.sessionEnd, f.turnEnd = false, false
	}
	if turn != nil {
		f.addReply(turn, ev)
	}
	f.addMarkers(turn, ev)
	f.addStep(turn, ev)
	f.addError(turn, call, ev)
	if ev.Category != event.CategoryMeta {
		f.lastSignal = AutopsyEnd{EventID: ev.ID, Name: ev.Name, Summary: ev.Summary, Time: ev.Time}
	}
	return true
}

func (f *autopsyFold) addTitle(ev event.Event) {
	title, authoritative := projection.SessionTitle(ev)
	if title == "" {
		return
	}
	// Mirrors the Projection: the latest of a source's own titles, else the
	// earliest prompt excerpt.
	order := ev.Time.Compare(f.titleAt)
	if order == 0 {
		order = strings.Compare(ev.ID, f.titleID)
	}
	switch {
	case f.title == "", authoritative && !f.titleAuthoritative:
	case authoritative && order > 0:
	case !authoritative && !f.titleAuthoritative && order < 0:
	default:
		return
	}
	f.title, f.titleAuthoritative, f.titleAt, f.titleID = title, authoritative, ev.Time, ev.ID
}

// turnOf returns the turn an event names, or for an unnamed Codex rollout
// record the open task_started bracket. nil means the event names no turn.
func (f *autopsyFold) turnOf(ev event.Event) (turn *autopsyTurnState, bracketed bool) {
	id, field := ev.TurnID, "turn_id"
	if id == "" {
		id, field = ev.PromptID, "prompt_id"
	}
	if ev.Source == "codex" {
		if id == "" && f.bracket != "" && autopsyRolloutRecord(ev.Name) {
			id, field, bracketed = f.bracket, "turn_id", true
		}
		switch ev.Name {
		case "task_started":
			f.bracket = ev.TurnID
		case "task_complete", "turn_aborted":
			if ev.TurnID == "" || ev.TurnID == f.bracket {
				f.bracket = ""
			}
		}
	}
	if id == "" {
		return nil, false
	}
	// The two identifier fields are separate namespaces.
	key := field + ":" + id
	turn = f.byTurn[key]
	if turn == nil {
		turn = &autopsyTurnState{AutopsyTurn: AutopsyTurn{Index: len(f.turns) + 1, ID: id, IDField: field}}
		f.byTurn[key] = turn
		f.turns = append(f.turns, turn)
	}
	return turn, bracketed
}

// autopsyRolloutRecord names the Codex rollout records that can lack a turn_id.
// Hook records of the same source use PascalCase names and never match.
func autopsyRolloutRecord(name string) bool {
	kind, _, named := strings.Cut(name, ":")
	switch kind {
	case "user_message", "agent_message", "local_shell_call":
		return true
	case "function_call", "custom_tool_call", "tool_search_call":
		return named
	}
	return named && strings.HasSuffix(kind, "_output")
}

func autopsyJudged(c event.Category) bool {
	switch c {
	case event.CategoryPrompt, event.CategoryMessage, event.CategoryTool, event.CategoryShell,
		event.CategoryFile, event.CategoryPermission, event.CategoryError:
		return true
	}
	return false
}

// callOf folds a tool, shell or file event into its call. Without a call_id
// only a result counts as a call.
func (f *autopsyFold) callOf(ev event.Event, turn *autopsyTurnState) (call *autopsyCall, isNew bool) {
	switch ev.Category {
	case event.CategoryTool, event.CategoryShell, event.CategoryFile:
	default:
		return nil, false
	}
	terminal := autopsyTerminal(ev)
	if ev.CallID != "" {
		call = f.byCall[ev.CallID]
	} else if !terminal {
		return nil, false
	}
	if call == nil {
		call, isNew = &autopsyCall{seq: f.seq, stepRank: -1, nameRank: -1}, true
		f.calls = append(f.calls, call)
		if ev.CallID != "" {
			f.byCall[ev.CallID] = call
		}
	}
	if call.turn == nil {
		call.turn = turn
	}
	if name, rank := autopsyToolName(ev); rank > call.nameRank {
		call.name, call.nameRank = name, rank
	}
	status, _ := ev.Payload["status"].(string)
	failed := ev.Severity == event.SeverityWarn || ev.Severity == event.SeverityError ||
		status == "error" || status == "interrupted"
	call.failed = call.failed || failed
	call.terminal = call.terminal || terminal
	call.file = call.file || ev.Category == event.CategoryFile

	kind, _, _ := strings.Cut(ev.Name, ":")
	output := strings.HasSuffix(kind, "_output")
	if terminal {
		call.outputResult = call.outputResult || output
		call.otherResult = call.otherResult || !output
	}
	if ev.Source == "codex" {
		if kind == "PreToolUse" || kind == "PostToolUse" {
			call.hook = true
		} else {
			call.rollout = true
		}
	}
	// The step shows the most telling record: a failure, else a result with a
	// summary of its own, else the first.
	rank := 0
	if terminal {
		rank = 2
		if output || ev.Name == "tool_result" {
			rank = 1
		}
	}
	if failed {
		rank += 3
	}
	var exitCode *int
	if terminal && ev.Category == event.CategoryShell {
		call.resultSeq = f.seq
		// Payload numbers arrive as ints from adapters and floats from the spool.
		switch n := ev.Payload["exit_code"].(type) {
		case int:
			exitCode = &n
		case float64:
			if code := int(n); float64(code) == n {
				exitCode = &code
			}
		}
		command, _ := ev.Payload["command"].(string)
		if ev.CWD != "" && command != "" && !strings.HasSuffix(command, "…") {
			call.command = [3]string{ev.Name, ev.CWD, command}
		}
		if exitCode != nil {
			rank++
		}
	}
	if rank > call.stepRank {
		call.stepRank = rank
		call.step = AutopsyStep{EventID: ev.ID, Time: ev.Time, Category: string(ev.Category), Summary: ev.Summary, ExitCode: exitCode}
	}
	f.addPaths(call, ev)
	return call, isNew
}

func (f *autopsyFold) addPaths(call *autopsyCall, ev event.Event) {
	if changes, ok := ev.Payload["changes"].(map[string]any); ok {
		if _, digested := autopsyDigest(changes); !digested {
			for path := range changes {
				call.changes = autopsyAppend(call.changes, path)
			}
		}
	}
	for _, path := range projection.EventActivityPaths(ev) {
		call.paths = autopsyAppend(call.paths, path)
	}
	keys := []string{"file_path", "path", "file", "changes", "input", "tool_input"}
	// An apply_patch result can be the only record naming the files. tool_name
	// is a digest too in minimal mode, so the event name decides.
	if ev.Category == event.CategoryFile && strings.HasSuffix(ev.Name, "_output:apply_patch") {
		keys = append(keys, "output")
	}
	for _, key := range keys {
		if _, digested := autopsyDigest(ev.Payload[key]); digested {
			call.digestedPath = true
		}
	}
}

func autopsyAppend(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	// Cloned so a path cut from patch text does not keep the payload alive.
	return append(list, strings.Clone(s))
}

// autopsyTerminal recognises a call's result from the envelope. Payload values
// are digests in minimal mode, so the name decides first.
func autopsyTerminal(ev event.Event) bool {
	kind, _, named := strings.Cut(ev.Name, ":")
	switch kind {
	case "PostToolUse", "PostToolUseFailure", "function_call_output", "custom_tool_call_output",
		"tool_search_output", "mcp_tool_call_end":
		return true
	case "tool":
		// The OpenCode adapter emits only terminal tool states.
		if named && ev.Source == "opencode" {
			return true
		}
	case "tool_result":
		return true
	}
	if strings.HasSuffix(kind, "_end") {
		return true
	}
	phase, _ := ev.Payload["phase"].(string)
	return phase == "end"
}

// autopsyToolName returns the best name an event gives its tool and how much to
// trust it.
func autopsyToolName(ev event.Event) (string, int) {
	if name, ok := ev.Payload["tool_name"].(string); ok && name != "" {
		return name, 3
	}
	if _, name, ok := strings.Cut(ev.Name, ":"); ok && name != "" {
		return name, 2
	}
	switch ev.Name {
	case "patch_apply_end":
		return "apply_patch", 1
	case "exec_command_end":
		return "exec_command", 1
	case "web_search_end":
		return "web_search", 1
	case "local_shell_call":
		return "shell", 1
	}
	return string(ev.Category), 0
}

// autopsyDigest reports a minimal-mode {sha256,len} value and its sum.
func autopsyDigest(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 2 {
		return "", false
	}
	sum, hasSum := m["sha256"].(string)
	_, hasLen := m["len"]
	return sum, hasSum && hasLen
}

// autopsyTextOf reads how much of a value was captured. The configured mode is
// not consulted: a history can mix modes.
func autopsyTextOf(ev event.Event, v any) autopsyText {
	out := autopsyText{
		AutopsyText: AutopsyText{EventID: ev.ID, Status: "not_captured"},
		messageID:   ev.MessageID,
		name:        ev.Name,
	}
	if sum, ok := autopsyDigest(v); ok {
		out.Status, out.identity = "digested", sum
		return out
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return out
	}
	sum := sha256.Sum256([]byte(s))
	out.Status, out.identity = "captured", string(sum[:])
	switch n := utf8.RuneCountInString(s); {
	case n == autopsyBalancedRunes && strings.HasSuffix(s, "…"):
		out.Status = "truncated"
	case n > autopsyMaxTextRunes:
		out.Status, s = "truncated", string([]rune(s)[:autopsyMaxTextRunes-1])+"…"
	}
	out.Text = strings.Clone(s)
	return out
}

// autopsyRawField reads one field of a full-mode Claude hook payload. raw is
// read for nothing else.
func autopsyRawField(ev event.Event, field string) any {
	if ev.Raw == "" {
		return nil
	}
	var fields map[string]json.RawMessage
	var value string
	if json.Unmarshal([]byte(ev.Raw), &fields) != nil || json.Unmarshal(fields[field], &value) != nil {
		return nil
	}
	return value
}

// addPrompt lists a prompt unless it is a copy of a listed one, and reports
// whether it is a new one. Only a new prompt cancels an end marker.
func (f *autopsyFold) addPrompt(turn *autopsyTurnState, ev event.Event) bool {
	var value any
	if ev.Source == "claude-code" && ev.Name == "UserPromptSubmit" {
		value = autopsyRawField(ev, "prompt")
	} else if value = ev.Payload["message"]; value == nil {
		value = ev.Payload["prompt"]
	}
	text := autopsyTextOf(ev, value)

	isNew := true
	for _, have := range turn.asked {
		otherFeed := have.name != text.name
		sameMessage := text.messageID != "" && have.messageID == text.messageID
		switch {
		case text.identity != "":
			// One prompt can arrive from two feeds.
			if otherFeed && have.identity == text.identity {
				return false
			}
		// An updated message that kept nothing adds nothing.
		case sameMessage:
			return false
		// A turn holds one prompt, so a second feed that also kept nothing is
		// the same one. Unassigned prompts are never merged this way.
		case turn != f.outside && otherFeed && have.Status == text.Status:
			return false
		}
		// Listed, but not new: a changed message, or in a turn a second feed
		// where one side kept nothing to compare.
		if sameMessage || turn != f.outside && otherFeed && (text.identity == "" || have.identity == "") {
			isNew = false
		}
	}
	turn.asked = append(turn.asked, text)
	return isNew
}

func (f *autopsyFold) addReply(turn *autopsyTurnState, ev event.Event) {
	var value any
	switch {
	case ev.Source == "claude-code" && ev.Name == "Stop":
		value = autopsyRawField(ev, "last_assistant_message")
	case ev.Source == "codex" && (ev.Name == "task_complete" || ev.Name == "Stop"):
		value = ev.Payload["output"]
	case ev.Category == event.CategoryMessage:
		value = ev.Payload["message"]
	default:
		return
	}
	text := autopsyTextOf(ev, value).AutopsyText
	// The last readable reply wins; a textless one never hides it, and a record
	// that kept nothing never hides a digest.
	if have := turn.reply; have != nil && text.Text == "" &&
		(have.Text != "" || have.Status == "digested" && text.Status == "not_captured") {
		return
	}
	turn.reply = &text
}

func (f *autopsyFold) addMarkers(turn *autopsyTurnState, ev event.Event) {
	var aborted, failed, ended bool
	switch ev.Name {
	case "SessionEnd", "session.deleted":
		f.sessionEnd = true
	case "turn_aborted":
		aborted = true
	case "StopFailure":
		failed = true
	case "Stop", "task_complete", "session.idle":
		ended = true
	}
	if !aborted && !failed && !ended {
		return
	}
	f.turnEnd = true
	if turn != nil {
		turn.aborted = turn.aborted || aborted
		turn.failed = turn.failed || failed
		turn.ended = turn.ended || ended
	}
}

// addStep records the steps that are not calls.
func (f *autopsyFold) addStep(turn *autopsyTurnState, ev event.Event) {
	switch {
	case ev.Category == event.CategoryPermission, ev.Category == event.CategoryError:
	case ev.Name == "PreCompact", ev.Name == "PostCompact", ev.Name == "compacted", ev.Name == "context_compacted":
	default:
		return
	}
	if turn == nil {
		return
	}
	failed := ev.Category == event.CategoryError
	kept := &turn.keptOther
	if failed {
		kept = &turn.keptFailed
	}
	if *kept == autopsyMaxSteps {
		turn.skipped++
		return
	}
	*kept++
	turn.steps = append(turn.steps, autopsyStep{
		AutopsyStep: AutopsyStep{EventID: ev.ID, Time: ev.Time, Category: string(ev.Category), Summary: ev.Summary},
		seq:         f.seq,
		failed:      failed,
	})
}

func (f *autopsyFold) addError(turn *autopsyTurnState, call *autopsyCall, ev event.Event) {
	key, ok := projection.ErrorObservationKey(ev)
	if !ok {
		return
	}
	e := f.errs[key]
	if e == nil {
		e = &autopsyErrorState{
			AutopsyError: AutopsyError{Key: key, EventIDs: []string{}},
			turns:        map[*autopsyTurnState]bool{},
			calls:        map[*autopsyCall]bool{},
		}
		f.errs[key] = e
	}
	e.Count++
	if e.Summary == "" {
		e.Summary = ev.Summary
	}
	if len(e.EventIDs) < autopsyMaxEventIDs {
		e.EventIDs = append(e.EventIDs, ev.ID)
	}
	if turn != nil {
		e.turns[turn] = true
	} else if call != nil {
		e.calls[call] = true
	}
}

func (f *autopsyFold) report() (Autopsy, error) {
	sources := slices.Sorted(maps.Keys(f.sources))
	if f.events == 0 {
		return Autopsy{}, fmt.Errorf("%w: session %q", ErrNotFound, f.id)
	}
	if f.source == "" && len(sources) > 1 {
		return Autopsy{}, fmt.Errorf("%w: %s", ErrAutopsyAmbiguousSource, strings.Join(sources, ", "))
	}
	out := Autopsy{
		SessionID: f.id, Sources: sources, Title: f.title,
		FirstTime: f.first, LastTime: f.last, Events: f.events,
		Turns: []AutopsyTurn{}, Files: []AutopsyFile{}, Errors: []AutopsyError{}, Unknowns: []AutopsyUnknown{},
	}

	// Calls settle first: their turns take the events that named none.
	var open, unverified, hookOnly, rolloutOnly, digestedPaths int
	callsOf := map[*autopsyTurnState][]*autopsyCall{}
	files := map[string]*AutopsyFile{}
	for _, call := range f.calls {
		turn := call.turn
		if turn == nil {
			turn = f.outside
		}
		if n := call.orphans.events; n > 0 {
			turn.span.add(call.orphans)
			if turn == f.outside {
				f.judgedOut += n
			} else {
				f.judgedIn += n
			}
		}
		callsOf[turn] = append(callsOf[turn], call)
		if !call.terminal {
			open++
		}
		if call.outputResult && !call.otherResult {
			unverified++
		}
		if call.hook && !call.rollout {
			hookOnly++
		}
		if call.rollout && !call.hook {
			rolloutOnly++
		}
		if !call.file {
			continue
		}
		// A patch header's relative path and the absolute path in changes name
		// one file, so changes wins.
		paths := call.changes
		if len(paths) == 0 {
			paths = call.paths
		}
		if len(paths) == 0 && call.digestedPath {
			digestedPaths++
		}
		slices.Sort(paths)
		call.step.Paths = paths
		for _, path := range paths {
			file := files[path]
			if file == nil {
				file = &AutopsyFile{Path: path, Turns: []int{}}
				files[path] = file
			}
			file.Calls++
			if call.failed {
				file.Failed++
			}
			if turn.Index > 0 && !slices.Contains(file.Turns, turn.Index) {
				file.Turns = append(file.Turns, turn.Index)
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		slices.Sort(files[path].Turns)
		out.Files = append(out.Files, *files[path])
	}

	switch {
	case len(f.turns) == 0:
		out.Grouping = "none"
	case f.judgedOut > 0:
		out.Grouping = "partial"
	default:
		out.Grouping = "turns"
	}
	for _, turn := range f.turns {
		out.Turns = append(out.Turns, turn.finish(callsOf[turn]))
	}
	outside := f.outside.finish(callsOf[f.outside])
	if outside.Events > 0 && (out.Grouping == "none" || f.judgedOut > 0 || len(outside.Asked) > 0 || outside.Reply != nil ||
		len(outside.Tools) > 0 || len(outside.Steps) > 0) {
		out.Outside = &outside
	}

	for _, key := range slices.Sorted(maps.Keys(f.errs)) {
		e := f.errs[key]
		for call := range e.calls {
			if call.turn != nil {
				e.turns[call.turn] = true
			}
		}
		e.Turns = []int{}
		for turn := range e.turns {
			if turn.Index > 0 {
				e.Turns = append(e.Turns, turn.Index)
			}
		}
		slices.Sort(e.Turns)
		e.Recurred = e.Count > 1
		out.Errors = append(out.Errors, e.AutopsyError)
	}
	slices.SortStableFunc(out.Errors, func(a, b AutopsyError) int { return b.Count - a.Count })

	out.End = f.lastSignal
	out.End.OpenCalls = open
	switch {
	case f.sessionEnd:
		out.End.State = "session_end_captured"
	case f.turnEnd:
		out.End.State = "turn_end_captured"
	default:
		out.End.State = "no_end_captured"
	}

	unknown := func(present bool, code string, count int, detail string) {
		if present {
			out.Unknowns = append(out.Unknowns, AutopsyUnknown{Code: code, Detail: detail, Count: count})
		}
	}
	all := out.Turns
	if out.Outside != nil {
		all = append(slices.Clone(out.Turns), *out.Outside)
	}
	asked := map[string]int{}
	var prompts, unprompted, replies, unreplied, bracketed int
	for _, turn := range all {
		for _, text := range turn.Asked {
			prompts++
			asked[text.Status]++
		}
		if turn.Index > 0 && len(turn.Asked) == 0 {
			unprompted++
		}
		if turn.Reply != nil && turn.Reply.Text != "" {
			replies++
		} else if turn.Index > 0 || turn.Reply != nil || len(turn.Asked) > 0 {
			unreplied++
		}
		if turn.Bracketed > 0 {
			bracketed++
		}
	}
	noPrompt := asked["not_captured"] + unprompted
	unknown(out.Grouping == "none", "no_turn_ids", f.judgedOut,
		"no record names a turn, so nothing is grouped")
	unknown(out.Grouping == "partial", "unassigned_events", f.judgedOut,
		"records that name no turn are listed as unassigned")
	unknown(bracketed > 0, "bracketed_turns", bracketed,
		"turns that hold Codex rollout records placed by file order between task_started and its end")
	unknown(noPrompt > 0 || prompts == 0, "prompt_not_captured", noPrompt,
		"prompt text that was not captured")
	unknown(asked["truncated"] > 0, "prompt_truncated", asked["truncated"], "prompts cut short")
	unknown(asked["digested"] > 0, "prompt_digested", asked["digested"], "prompts stored only as a digest")
	unknown(unreplied > 0 || replies == 0, "reply_not_captured", unreplied, "turns with no readable reply")
	unknown(!f.sessionStart, "no_session_start", 0, "no session start record was captured")
	unknown(out.End.State == "no_end_captured", "no_end_marker", 0,
		"no end marker follows the last prompt or call")
	unknown(open > 0, "unfinished_calls", open, "calls with no captured result")
	unknown(digestedPaths > 0, "paths_digested", digestedPaths, "file calls whose paths are stored only as digests")
	unknown(hookOnly > 0 && rolloutOnly > 0, "codex_calls_may_overlap", min(hookOnly, rolloutOnly),
		"Codex hook and rollout call records have unmatched ids, so calls and paths may be counted twice")
	unknown(unverified > 0, "call_outcome_unverified", unverified,
		"Codex calls whose only result is a rollout output record, which does not say how the call went")
	unknown(f.unknownEvents > 0, "adapter_unknown_events", f.unknownEvents,
		"records an adapter did not recognise")
	unknown(f.unreadable > 0, "unreadable_records", f.unreadable,
		"unreadable records on the days of this session, which may belong to it")
	unknown(true, "unobserved_changes", 0,
		"user edits and files changed by shell commands are not seen")
	return out, nil
}

// finish turns the fold state and the turn's calls into the reported turn.
func (t *autopsyTurnState) finish(calls []*autopsyCall) AutopsyTurn {
	out := t.AutopsyTurn
	out.Events, out.FirstTime, out.LastTime = t.span.events, t.span.first, t.span.last
	switch {
	case t.aborted:
		out.State = "aborted"
	case t.failed:
		out.State = "failed"
	case t.ended:
		out.State = "ended"
	default:
		out.State = "no_end_captured"
	}
	out.Asked = []AutopsyText{}
	for _, a := range t.asked {
		// A textless entry is dropped only for a readable copy of it: the same
		// message, or in a turn the other feed.
		copied := a.Text == "" && slices.ContainsFunc(t.asked, func(b autopsyText) bool {
			return b.Text != "" && (a.messageID != "" && a.messageID == b.messageID ||
				t.Index > 0 && a.name != b.name)
		})
		if !copied {
			out.Asked = append(out.Asked, a.AutopsyText)
		}
	}
	out.Reply = t.reply

	out.Tools = []AutopsyTool{}
	byName := map[string]int{}
	steps := slices.Clone(t.steps)
	previous := map[[3]string]*autopsyCall{}
	for _, call := range calls {
		i, ok := byName[call.name]
		if !ok {
			i = len(out.Tools)
			byName[call.name] = i
			out.Tools = append(out.Tools, AutopsyTool{Name: call.name})
		}
		tool, step := &out.Tools[i], call.step
		if t.Index > 0 && call.command[2] != "" {
			// Calls are ordered by their first observation. Parallel runs
			// cannot establish recovery, even when their command text matches.
			prior := previous[call.command]
			if prior != nil && prior.resultSeq < call.seq && !step.Time.Before(prior.step.Time) {
				step.PreviousEventID = prior.step.EventID
			}
			if prior == nil || prior.resultSeq < call.resultSeq {
				previous[call.command] = call
			}
		}
		tool.Calls++
		switch {
		case call.failed:
			tool.Failed++
			step.Outcome = "failed"
		case call.terminal:
			step.Outcome = "ended"
		default:
			step.Outcome = "no_result"
		}
		if !call.terminal {
			tool.NoResult++
		}
		steps = append(steps, autopsyStep{AutopsyStep: step, seq: call.seq, failed: call.failed})
	}
	slices.SortStableFunc(steps, func(a, b autopsyStep) int { return a.seq - b.seq })
	out.Omitted = t.skipped
	if len(steps) > autopsyMaxSteps {
		out.Omitted += len(steps) - autopsyMaxSteps
		// Failures are kept first, then the earliest.
		kept := slices.Clone(steps)
		slices.SortStableFunc(kept, func(a, b autopsyStep) int {
			switch {
			case a.failed == b.failed:
				return 0
			case a.failed:
				return -1
			}
			return 1
		})
		steps = kept[:autopsyMaxSteps]
		slices.SortStableFunc(steps, func(a, b autopsyStep) int { return a.seq - b.seq })
	}
	out.Steps = []AutopsyStep{}
	for _, step := range steps {
		out.Steps = append(out.Steps, step.AutopsyStep)
	}
	return out
}
