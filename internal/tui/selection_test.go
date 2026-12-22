package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"agentfirehose/internal/event"
)

// selectedID is the event under the cursor, or "" when the feed follows live.
func selectedID(t *testing.T, m Model) string {
	t.Helper()
	if m.cursor < 0 {
		return ""
	}
	rows := m.visibleRows()
	if m.cursor >= len(rows) {
		t.Fatalf("cursor %d is past the %d visible rows", m.cursor, len(rows))
	}
	return rows[m.cursor].Event.ID
}

func search(m Model, text string) Model {
	return typed(key(m, "/"), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)}, tea.KeyMsg{Type: tea.KeyEnter})
}

// feedOf is 100 tool events, every tenth one a "mark" from codex.
func feedOf() Model {
	m := newTestModel()
	for i := range 100 {
		ev := mkEv(i, event.CategoryTool, fmt.Sprintf("step %d", i))
		if i%10 == 5 {
			ev.Source, ev.Summary = "codex", fmt.Sprintf("mark %d", i)
		}
		m = push(m, ev)
	}
	return m
}

func up(m Model, n int) Model {
	for range n {
		m = key(m, "k")
	}
	return m
}

func TestFilterToOneRowDrawsIt(t *testing.T) {
	m := newTestModel()
	m = push(m, mkEv(0, event.CategorySession, "the only session row"))
	for i := 1; i < 100; i++ {
		m = push(m, mkEv(i, event.CategoryTool, "tool"))
	}
	m = key(up(m, 1), "f")
	if got := selectedID(t, m); got != "e0" {
		t.Fatalf("selected %q, want e0", got)
	}
	if view := m.View(); !strings.Contains(view, "the only session row") {
		t.Fatalf("matching row not drawn:\n%s", view)
	}
}

func TestFilterChangeKeepsTheSelectedEvent(t *testing.T) {
	m := up(feedOf(), 25) // e74 is one above e75, a mark
	m = up(m, 0)
	m = key(m, "j") // e75
	if got := selectedID(t, m); got != "e75" {
		t.Fatalf("setup selected %q", got)
	}
	got := search(m, "mark")
	if id := selectedID(t, got); id != "e75" {
		t.Errorf("search: selected %q, want e75", id)
	}
	if id := selectedID(t, key(up(m, 1), "a")); id != "e74" { // claude-code only
		t.Errorf("source: selected %q, want e74", id)
	}
	// Clearing the search widens the rows again; the selection stays put.
	cleared := typed(key(search(m, "mark"), "/"), tea.KeyMsg{Type: tea.KeyEsc})
	if id := selectedID(t, cleared); id != "e75" {
		t.Errorf("clear: selected %q, want e75", id)
	}
}

func TestFilterChangeClampsAHiddenSelection(t *testing.T) {
	m := up(feedOf(), 1) // e98, not a mark
	got := search(m, "mark")
	if id := selectedID(t, got); id != "e95" {
		t.Fatalf("selected %q, want the last mark", id)
	}
	// Nothing matches: the feed follows again and says it is waiting.
	none := search(m, "nothing matches this")
	if none.cursor != -1 || !strings.Contains(none.View(), "waiting for agent activity") {
		t.Fatalf("cursor %d, view:\n%s", none.cursor, none.View())
	}
}

func TestFollowingFeedStaysFollowingAcrossFilters(t *testing.T) {
	m := search(feedOf(), "mark")
	if m.cursor != -1 {
		t.Fatalf("cursor = %d, want follow", m.cursor)
	}
}

// A selection past the end, however it got there, still draws and moves.
func TestStaleCursorIsDrawnAtTheLastRow(t *testing.T) {
	m := feedOf()
	m.cursor = 500
	if view := m.View(); !strings.Contains(view, "step 99") {
		t.Fatalf("last row not drawn:\n%s", view)
	}
	if got := selectedID(t, key(m, "k")); got != "e98" {
		t.Fatalf("up selected %q, want e98", got)
	}
}

// Two observations of one call share a row named after the later one. A filter
// that hides only that observation must not move the selection off the call.
func TestFilterChangeStaysOnACoalescedCall(t *testing.T) {
	m := newTestModel()
	observe := func(i int, summary, call string) {
		ev := mkEv(i, event.CategoryTool, summary)
		ev.TurnID, ev.CallID = "t1", call
		ev.Payload = map[string]any{"phase": "start", "tool_name": "Bash"}
		m = push(m, ev)
	}
	observe(1, "go build", "c1")
	observe(2, "go test hook", "c2")
	observe(3, "go test tail", "c2")
	observe(4, "go vet", "c3")
	m = up(m, 1)
	if got := selectedID(t, m); got != "e3" {
		t.Fatalf("setup selected %q", got)
	}
	hook := search(m, "hook")
	if got := selectedID(t, hook); got != "e2" {
		t.Fatalf("narrowed: selected %q, want e2", got)
	}
	cleared := typed(key(hook, "/"), tea.KeyMsg{Type: tea.KeyEsc})
	if got := selectedID(t, cleared); got != "e3" {
		t.Fatalf("cleared: selected %q, want e3", got)
	}
}

// Minimal privacy stores payload values, phase included, as digest objects.
func TestFilterChangeSurvivesDigestedPayloads(t *testing.T) {
	m := newTestModel()
	for i := 1; i <= 2; i++ {
		ev := mkEv(i, event.CategoryTool, fmt.Sprintf("digest %d", i))
		ev.TurnID, ev.CallID = "t1", "c1"
		ev.Payload = map[string]any{"phase": map[string]any{"sha256": fmt.Sprint(i), "len": 3.0}}
		m = push(m, ev)
	}
	m = search(up(m, 1), "digest 2")
	if got := selectedID(t, m); got != "e2" {
		t.Fatalf("selected %q, want e2", got)
	}
}

// One call id can own several rows when its observations are far apart. A
// selection hidden inside a row lands on that row, not the first of the call.
func TestFilterChangePicksTheNearestRowOfACall(t *testing.T) {
	m := newTestModel()
	for i, at := range []int{0, 10, 11} {
		ev := mkEv(at, event.CategoryTool, fmt.Sprintf("observation %d", i))
		ev.TurnID, ev.CallID = "t1", "c1"
		ev.Payload = map[string]any{"phase": "start", "tool_name": "Bash"}
		m = push(m, ev)
	}
	m = search(m, "observation 1")
	m = up(m, 1)
	if got := selectedID(t, m); got != "e10" {
		t.Fatalf("setup selected %q", got)
	}
	cleared := typed(key(m, "/"), tea.KeyMsg{Type: tea.KeyEsc})
	if got := selectedID(t, cleared); got != "e11" {
		t.Fatalf("cleared: selected %q, want e11", got)
	}
}

// Rows are chains: each observation joins if it is close to the one before. The
// selection must follow the row that holds it, however far the row is named.
func TestFilterChangeFollowsTheRowHoldingTheSelection(t *testing.T) {
	m := newTestModel()
	for i, at := range []int{0, 6, 10, 14} {
		ev := mkEv(at, event.CategoryTool, fmt.Sprintf("observation %d", i))
		ev.TurnID, ev.CallID = "t1", "c1"
		ev.Payload = map[string]any{"phase": "start", "tool_name": "Bash"}
		m = push(m, ev)
	}
	m = up(search(m, "observation 1"), 1)
	if got := selectedID(t, m); got != "e6" {
		t.Fatalf("setup selected %q", got)
	}
	cleared := typed(key(m, "/"), tea.KeyMsg{Type: tea.KeyEsc})
	if got := selectedID(t, cleared); got != "e14" {
		t.Fatalf("cleared: selected %q, want e14", got)
	}
}
