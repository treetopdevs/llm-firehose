package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"agentfirehose/internal/event"
)

var pageSizes = [][2]int{{80, 24}, {120, 30}, {40, 24}, {40, 8}, {20, 5}, {10, 3}, {80, 2}, {8, 2}, {40, 1}, {1, 1}}

func resize(m Model, w, h int) Model {
	mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return mm.(Model)
}

// screen is the view as the renderer counts it: one row per "\n" piece.
func screen(m Model) []string {
	lines := strings.Split(plain(m.View()), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return lines
}

// tallCall has a live session, twenty payload keys and a long raw line.
func tallCall() Model {
	m := NewModel(nil)
	m.now = func() time.Time { return t0.Add(time.Minute) }
	ev := mkEv(1, event.CategoryTool, "ran: the headline summary")
	ev.Payload = map[string]any{"tool_name": "Bash"}
	for i := range 20 {
		ev.Payload[fmt.Sprintf("key%02d", i)] = fmt.Sprintf("value %02d", i)
	}
	ev.Raw = strings.Repeat("raw words ", 30) + "the-raw-end"
	return key(push(m, ev), "enter")
}

func TestHelpAndCallViewsStayInsideTheTerminal(t *testing.T) {
	views := map[string]struct {
		open  Model
		title string
	}{
		"help": {key(NewModel(nil), "?"), "HELP  (? or esc to close)"},
		"call": {tallCall(), "CALL  claude · session s1  (esc to close)"},
	}
	for name, v := range views {
		for _, size := range pageSizes {
			w, h := size[0], size[1]
			at := fmt.Sprintf("%s %dx%d", name, w, h)
			full := screen(resize(v.open, w, 100000))
			m := resize(v.open, w, h)
			seen := map[string]bool{}
			for steps := 0; ; steps++ {
				if steps > len(full) {
					t.Fatalf("%s: still scrolling after %d steps", at, steps)
				}
				lines := screen(m)
				if len(lines) > h {
					t.Fatalf("%s: %d lines", at, len(lines))
				}
				for _, line := range lines {
					if lipgloss.Width(line) > w {
						t.Fatalf("%s: line wider than the terminal: %q", at, line)
					}
					seen[line] = true
				}
				if h >= 3 && (lines[0] == "" || !strings.HasPrefix(v.title, lines[0])) {
					t.Fatalf("%s: title not pinned after %d steps: %q", at, steps, lines[0])
				}
				// Neighbouring rows can read alike, so watch the offset.
				next := key(m, "j")
				if next.scroll == m.scroll {
					break
				}
				m = next
			}
			for _, line := range full {
				if !seen[line] {
					t.Fatalf("%s: unreachable line %q", at, line)
				}
			}
			if len(full) <= h {
				continue
			}
			// The bottom row says there is more, where there is room for one.
			if h >= 2 && w >= 6 {
				top := screen(resize(v.open, w, h))
				if got := top[len(top)-1]; !strings.HasPrefix(got, "↑0 ↓") {
					t.Fatalf("%s: no more-lines row: %q", at, got)
				}
			}
			// One step up from the bottom moves at once.
			if up := key(m, "k"); up.scroll != m.scroll-1 {
				t.Fatalf("%s: up moved from %d to %d at the bottom", at, m.scroll, up.scroll)
			}
		}
	}
}

func TestTallCallKeepsItsHeadline(t *testing.T) {
	m := resize(tallCall(), 80, 24)
	for range 40 {
		m = typed(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	view := strings.Join(screen(m), "\n")
	for _, want := range []string{"CALL", "tool  Bash", "ran: the headline summary", "the-raw-end"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q at the bottom:\n%s", want, view)
		}
	}
	top := typed(m, tea.KeyMsg{Type: tea.KeyUp}, tea.KeyMsg{Type: tea.KeyUp})
	if strings.Join(screen(top), "\n") == view {
		t.Error("arrow up did not scroll")
	}
}

func TestReopenedPagesStartAtTheTop(t *testing.T) {
	m := resize(NewModel(nil), 80, 10)
	m = key(m, "?")
	first := m.View()
	for _, closer := range []string{"esc", "q", "enter", "?"} {
		m = key(key(key(m, "j"), "j"), closer)
		m = key(m, "?")
		if m.View() != first {
			t.Fatalf("help reopened scrolled after %q:\n%s", closer, m.View())
		}
	}
	call := resize(tallCall(), 80, 10)
	first = call.View()
	for _, closer := range []string{"esc", "q"} {
		call = key(key(key(key(call, "j"), "j"), closer), "enter")
		if call.View() != first {
			t.Fatalf("call reopened scrolled after %q:\n%s", closer, call.View())
		}
	}
}

func TestRawIsCutBetweenCharacters(t *testing.T) {
	ev := mkEv(1, event.CategoryTool, "s")
	ev.Raw = "a" + strings.Repeat("é", 1500)
	m := key(push(resize(NewModel(nil), 80, 100), ev), "enter")
	if view := m.View(); !utf8.ValidString(view) || !strings.Contains(view, "é…") {
		t.Fatalf("raw cut inside a character:\n%q", view)
	}
}

// A row that no filter width can hold must still show up to be scrolled to.
func TestCallValuesSurviveNarrowTerminals(t *testing.T) {
	ev := mkEv(1, event.CategoryTool, "ran: it")
	ev.Payload = map[string]any{"tool_name": "Bash", strings.Repeat("k", 36): "v-marker"}
	for _, w := range []int{40, 20, 10} {
		m := key(push(resize(NewModel(nil), w, 100000), ev), "enter")
		view := strings.ReplaceAll(strings.Join(screen(m), "\n"), "\n", "")
		for _, want := range []string{"v-marker", "Bash", "ran: it", "e1"} {
			if !strings.Contains(strings.ReplaceAll(view, " ", ""), strings.ReplaceAll(want, " ", "")) {
				t.Errorf("width %d: %q is gone:\n%s", w, want, strings.Join(screen(m), "\n"))
			}
		}
	}
}

// The wrapper counts a keycap emoji narrower than the renderer does, and the
// renderer cuts whatever is too wide.
func TestWrappedRowsLoseNothing(t *testing.T) {
	for _, glyph := range []string{"1\ufe0f\u20e3", "\u754c", "e\u0301"} {
		long := strings.Repeat(glyph, 30)
		var joined strings.Builder
		for _, line := range wrapLines([]string{dimStyle.Render(long)}, 10) {
			if got := lipgloss.Width(line); got > 10 {
				t.Errorf("%+q: row is %d wide", glyph, got)
			}
			joined.WriteString(strings.TrimRight(plain(line), " "))
		}
		if joined.String() != long {
			t.Errorf("%+q: wrapped to %+q", glyph, joined.String())
		}
	}
}
