package tui

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"

	"agentfirehose/internal/event"
)

// hostile is terminal-steering text a source could put in any string it sends.
const hostile = "x\x1b]0;owned\x07\x1b[2J\u009b\u061c\u200e\u200f\u202e\u2066\u2028\u2029y"

var sgr = regexp.MustCompile("\x1b\\[[0-9;]*m")

// assertSafe fails on anything but the colour codes the views add themselves.
func assertSafe(t *testing.T, name, view string) {
	t.Helper()
	for _, r := range sgr.ReplaceAllString(view, "") {
		bidi := unicode.Is(unicode.Bidi_Control, r)
		if r != 0x0a && (unicode.IsControl(r) || bidi || r == 0x2028 || r == 0x2029) {
			t.Errorf("%s: %U reached the terminal:\n%q", name, r, view)
			return
		}
	}
}

func TestStripControlRemovesBidiControlsAndSeparators(t *testing.T) {
	for _, r := range []rune{0x061c, 0x200e, 0x200f, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069, 0x2028, 0x2029} {
		if got := stripControl("a" + string(r) + "b"); strings.ContainsRune(got, r) {
			t.Errorf("%U kept: %q", r, got)
		}
	}
	// Joiners that build one emoji out of several are text, not steering.
	if family := "\U0001F468\u200d\U0001F469"; stripControl(family) != family {
		t.Errorf("joiner removed: %q", stripControl(family))
	}
}

func TestNoViewLetsCapturedTextSteerTheTerminal(t *testing.T) {
	now := t0.Add(time.Minute)
	ev := event.Event{
		ID: hostile, Time: now, Source: hostile, Agent: hostile, SessionID: hostile,
		TurnID: hostile, CallID: hostile, TraceID: hostile, Repo: hostile, CWD: hostile,
		Category: event.CategoryTool, Name: hostile, Severity: event.SeverityWarn,
		Summary: hostile, Raw: hostile,
		Payload: map[string]any{"phase": "start", "tool_name": hostile, hostile: hostile,
			"digest": map[string]any{"sha256": hostile, "len": hostile}},
	}
	m := NewModel(nil)
	m.now = func() time.Time { return now }
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 400, Height: 80})
	m = push(mm.(Model), ev)
	for _, state := range []string{hostile, stateNeedsInput} {
		tr := stateTransition(60, hostile, state, hostile)
		tr.Time = now
		m = push(m, tr)
		assertSafe(t, "feed", m.View())
		lanes := key(m, "l")
		assertSafe(t, "lanes", lanes.View())
		assertSafe(t, "call", key(key(m, "k"), "enter").View())
		workspace := key(m, "esc")
		assertSafe(t, "workspace", workspace.View())
		assertSafe(t, "workspace scope", key(workspace, "enter").View())
	}
	assertSafe(t, "source filter", key(m, "a").View())
	assertSafe(t, "search", typed(key(m, "/"), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(hostile)}).View())

	ahead, dirty := 1, true
	list := key(m, "esc")
	list.alt = altWorktree
	list = list.applyWorktrees(WorktreesMsg{List: WorktreeList{StateKnown: true, Rows: []WorktreeRow{{
		ID: hostile, Repo: hostile, Path: hostile, State: hostile, Last: now, Ahead: &ahead, Dirty: &dirty,
		Sessions: []SessionRef{{Source: hostile, ID: hostile}},
	}}}})
	assertSafe(t, "worktrees", list.View())
	assertSafe(t, "worktree scope", key(list, "enter").View())
	assertSafe(t, "worktree error", list.applyWorktrees(WorktreesMsg{Err: errors.New(hostile)}).View())
}
