package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/gpnaslund/gcp-tui/internal/config"
)

// Instrument-panel palette: neutral ink on the terminal's own background, with a
// teal/red/amber accent triad. Teal reads as safe (staging), red as danger
// (prod) — the chrome's temperature is the warning.
var (
	ink   = lipgloss.Color("#E6EDF3")
	muted = lipgloss.Color("#6E7681")
	line  = lipgloss.Color("#30363D")
	cool  = lipgloss.Color("#2DD4BF")
	hot   = lipgloss.Color("#F2555A")
	amber = lipgloss.Color("#E3B341")
)

// riskColor is the signature: cool for safe environments, hot for ones that
// require confirmation (prod).
func riskColor(e config.Env) lipgloss.Color {
	if e.Confirm {
		return hot
	}
	return cool
}

func riskTag(e config.Env) string {
	tag, c := "STAGING", cool
	if e.Confirm {
		tag, c = "PROD", hot
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color("#0B0E14")).
		Background(c).
		Bold(true).
		Padding(0, 1).
		Render(tag)
}

func label(s string) string {
	return lipgloss.NewStyle().Foreground(muted).Render(s)
}

func statusPill(name string, ok bool) string {
	c := cool
	if !ok {
		c = hot
	}
	return lipgloss.NewStyle().Foreground(c).Render("●") + lipgloss.NewStyle().Foreground(muted).Render(name)
}

// fitRow places left and right text on one line of the given width, pushing
// right to the far edge.
func fitRow(left, right string, width int) string {
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

// minWrapWidth is the narrowest pane we will reflow into. Below it a hanging
// indent costs more columns than it buys, so wrapping is skipped entirely and
// the terminal's own clipping takes over.
const minWrapWidth = 8

// continuation is the hanging indent prefixed to every wrapped row, so a line
// that ran over is visually distinct from the next real line. Panels stack
// heterogeneous content (log rows, key/value pairs, connection strings) with no
// other structure to tell them apart.
const continuation = "  "

// wrapBlock reflows a block of text to width, per source line. It uses
// ansi.Wrap rather than ansi.Wordwrap because the strings that most need this
// are connection strings — a 90-character postgresql:// URL contains no spaces,
// so a pure word wrapper leaves it overflowing. ansi.Wrap breaks inside a word
// when the word alone exceeds the limit, and is ANSI-aware, so it is safe to
// apply to content that has already been styled.
//
// Continuation rows are indented, which is why the wrap limit is width minus
// the indent: the reflowed line still fits the pane once the indent is added.
func wrapBlock(s string, width int) string {
	if width < minWrapWidth {
		return s
	}
	limit := width - len(continuation)
	src := strings.Split(s, "\n")
	out := make([]string, 0, len(src))
	for _, line := range src {
		if lipgloss.Width(line) <= width {
			out = append(out, line)
			continue
		}
		rows := strings.Split(ansi.Wrap(line, limit, " -_/:,"), "\n")
		for i, r := range rows {
			if i > 0 {
				r = continuation + r
			}
			out = append(out, r)
		}
	}
	return strings.Join(out, "\n")
}

// kvLine renders one "  key  value" detail row, wrapping the value into the
// pane and hanging its continuation under the value column so the key column
// stays a clean gutter. It is the shared form of the two identical ad-hoc
// renderers the inspector and the instance-detail panel used to carry.
func kvLine(width int, k, v string) string {
	gutter := "  " + k + "  "
	indent := strings.Repeat(" ", lipgloss.Width(gutter))
	avail := width - lipgloss.Width(gutter)
	styled := lipgloss.NewStyle().Foreground(ink).Render(v)
	if avail < minWrapWidth || lipgloss.Width(v) <= avail {
		return "  " + label(k) + "  " + styled
	}
	rows := strings.Split(ansi.Wrap(styled, avail, " -_/:,"), "\n")
	for i := range rows {
		if i == 0 {
			rows[i] = "  " + label(k) + "  " + rows[i]
		} else {
			rows[i] = indent + rows[i]
		}
	}
	return strings.Join(rows, "\n")
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// pane wraps body in a rounded border of the given color, sized so the bordered
// box is exactly totalW x totalH.
func pane(body string, totalW, totalH int, border lipgloss.Color) string {
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Width(totalW-2).
		Height(totalH-2).
		Padding(0, 1).
		Render(body)
}
