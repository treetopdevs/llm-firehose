package tui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
)

// The help and call views are pages: the headline stays put and the rest
// scrolls under it. Bubble Tea drops the top lines of a view taller than the
// terminal, so a page never renders more rows than there are.

// page is one full-screen view laid out for the current terminal.
type page struct {
	pinned, body []string
	window       int // body rows on screen
}

func (p page) maxScroll() int { return max(len(p.body)-p.window, 0) }

// layout wraps head and body to the terminal and splits its height between
// them. Head rows that leave no room for a body row and the more-lines row
// scroll with the body, so a very short terminal can still reach everything.
func (m Model) layout(head, body []string) page {
	head, body = wrapLines(head, m.width), wrapLines(body, m.width)
	if m.height <= 0 || len(head)+len(body) <= m.height {
		return page{pinned: head, body: body, window: len(body)}
	}
	pinned := min(len(head), max(m.height-2, 0))
	body = append(head[pinned:len(head):len(head)], body...)
	return page{pinned: head[:pinned], body: body, window: max(m.height-pinned-1, 1)}
}

// wrapLines folds every line wider than the terminal onto further lines.
func wrapLines(lines []string, width int) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if width <= 0 || lipgloss.Width(line) <= width {
			out = append(out, line)
			continue
		}
		for _, row := range strings.Split(lipgloss.NewStyle().Width(width).Render(line), "\n") {
			if lipgloss.Width(row) <= width {
				out = append(out, row)
				continue
			}
			out = append(out, chop(ansiEscape.ReplaceAllString(row, ""), width)...)
		}
	}
	return out
}

// chop folds a row the wrapper measured too short, such as one of keycap
// emoji, keeping each character with its marks. The renderer would otherwise
// cut the overhang off.
func chop(s string, width int) []string {
	var rows []string
	row, char := "", ""
	add := func() {
		if row != "" && lipgloss.Width(row+char) > width {
			rows = append(rows, row)
			row = ""
		}
		row, char = row+char, ""
	}
	for _, r := range s {
		if !unicode.IsMark(r) {
			add()
		}
		char += string(r)
	}
	add()
	return append(rows, row)
}

// currentPage is the open call or help view.
func (m Model) currentPage() page {
	if m.detail != nil {
		return m.layout(m.callLines(m.now()))
	}
	return m.layout(m.helpLines())
}

func (m Model) viewPage() string {
	p := m.currentPage()
	// The content or the terminal may have shrunk since the last key.
	at := min(m.scroll, p.maxScroll())
	end := min(at+p.window, len(p.body))
	lines := append(p.pinned[:len(p.pinned):len(p.pinned)], p.body[at:end]...)
	if p.maxScroll() > 0 && len(lines) < m.height {
		more := fmt.Sprintf("↑%d ↓%d more · ↑↓ j k scroll", at, len(p.body)-end)
		lines = append(lines, dimStyle.Render(fit(more, m.width)))
	}
	return strings.Join(lines, "\n")
}

// scrollPage moves the open page by delta rows from what is on screen.
func (m *Model) scrollPage(delta int) {
	limit := m.currentPage().maxScroll()
	m.scroll = max(min(min(m.scroll, limit)+delta, limit), 0)
}

// splitLines is the rows of a block that ends each row with a newline.
func splitLines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }
