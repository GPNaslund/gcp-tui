package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// longConn is the string this whole feature exists for: a real connection
// string is ~70-90 columns with no spaces to break on, so a word wrapper alone
// leaves it overflowing and the viewport silently clips the tail — the dbname
// and sslmode disappear.
const longConn = "connect (app): postgresql://appuser:hunter2@127.0.0.3:15434/production_db?sslmode=disable"

func TestWrapBlock(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		width int
		want  func(t *testing.T, got string)
	}{
		{
			name:  "short line is untouched",
			in:    "already fits",
			width: 40,
			want: func(t *testing.T, got string) {
				if got != "already fits" {
					t.Errorf("want unchanged, got %q", got)
				}
			},
		},
		{
			name:  "long connection string is broken across lines that fit",
			in:    longConn,
			width: 40,
			want: func(t *testing.T, got string) {
				rows := strings.Split(got, "\n")
				if len(rows) < 2 {
					t.Fatalf("want the URL wrapped, got one row: %q", got)
				}
				for i, r := range rows {
					if w := lipgloss.Width(r); w > 40 {
						t.Errorf("row %d is %d cols wide, over the 40 limit: %q", i, w, r)
					}
				}
				// Nothing may be lost: the whole URL must survive the reflow.
				if flat := strings.ReplaceAll(strings.Join(rows, ""), " ", ""); !strings.Contains(flat, "production_db?sslmode=disable") {
					t.Errorf("the tail of the URL was dropped: %q", got)
				}
			},
		},
		{
			name:  "continuation rows are indented",
			in:    longConn,
			width: 40,
			want: func(t *testing.T, got string) {
				rows := strings.Split(got, "\n")
				if !strings.HasPrefix(rows[1], continuation) {
					t.Errorf("want continuation row indented with %q, got %q", continuation, rows[1])
				}
			},
		},
		{
			name:  "each source line wraps independently",
			in:    "short\n" + longConn + "\nshort again",
			width: 40,
			want: func(t *testing.T, got string) {
				rows := strings.Split(got, "\n")
				if rows[0] != "short" {
					t.Errorf("first row should be untouched, got %q", rows[0])
				}
				if rows[len(rows)-1] != "short again" {
					t.Errorf("last row should be untouched, got %q", rows[len(rows)-1])
				}
			},
		},
		{
			name:  "styled input keeps its width measured without ANSI",
			in:    lipgloss.NewStyle().Foreground(hot).Render(longConn),
			width: 40,
			want: func(t *testing.T, got string) {
				for i, r := range strings.Split(got, "\n") {
					if w := lipgloss.Width(r); w > 40 {
						t.Errorf("row %d is %d visible cols, over 40: %q", i, w, r)
					}
				}
			},
		},
		{
			name:  "below the minimum width wrapping is skipped",
			in:    longConn,
			width: minWrapWidth - 1,
			want: func(t *testing.T, got string) {
				if got != longConn {
					t.Errorf("want input returned unchanged below minWrapWidth, got %q", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.want(t, wrapBlock(tt.in, tt.width))
		})
	}
}

func TestKVLineWrapsValueUnderTheValueColumn(t *testing.T) {
	const width = 40
	got := kvLine(width, "inst", "my-production-project:europe-north2:my-production-database")
	rows := strings.Split(got, "\n")
	if len(rows) < 2 {
		t.Fatalf("want the value wrapped, got one row: %q", got)
	}
	for i, r := range rows {
		if w := lipgloss.Width(r); w > width {
			t.Errorf("row %d is %d cols wide, over %d: %q", i, w, width, r)
		}
	}
	// The key gutter is "  inst  " — 8 cells — and continuations hang under the
	// value so the key column stays clean.
	if !strings.HasPrefix(rows[1], strings.Repeat(" ", 8)) {
		t.Errorf("want continuation hung under the value column, got %q", rows[1])
	}
}

func TestKVLineShortValueStaysOnOneLine(t *testing.T) {
	got := kvLine(60, "auth", "IAM · 2 profile(s)")
	if strings.Contains(got, "\n") {
		t.Errorf("short value should not wrap, got %q", got)
	}
}

// TestPanelRewrapOnResize covers the bug this feature fixes end to end: before
// the fix a WindowSizeMsg only resized the viewport's clipping window, so text
// that ran off the right edge stayed lost after the terminal narrowed.
func TestPanelRewrapOnResize(t *testing.T) {
	tm, _ := testModel().Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	wide := tm.(Model)

	w, h := wide.panelViewportSize()
	wide.panel.open = true
	wide.panel.vp = viewport.New(w, h)
	wide.panel.setContent(longConn, w)

	if got := strings.Count(wide.panel.vp.View(), "\n"); got > 40 {
		t.Fatalf("sanity: unexpected content in the wide viewport")
	}
	if strings.Contains(wrapBlock(longConn, w), "\n") {
		t.Fatalf("sanity: the conn string should fit at width %d", w)
	}

	tm, _ = wide.Update(tea.WindowSizeMsg{Width: 70, Height: 40})
	narrow := tm.(Model)

	nw, _ := narrow.panelViewportSize()
	if narrow.panel.width != nw {
		t.Errorf("panel width = %d, want %d after resize", narrow.panel.width, nw)
	}
	if narrow.panel.raw != longConn {
		t.Errorf("raw content should survive a resize, got %q", narrow.panel.raw)
	}
	for i, r := range strings.Split(wrapBlock(narrow.panel.raw, nw), "\n") {
		if width := lipgloss.Width(r); width > nw {
			t.Errorf("row %d is %d cols after resize, over the %d-col pane: %q", i, width, nw, r)
		}
	}
	if !strings.Contains(narrow.panel.vp.View(), "sslmode=disable") {
		t.Errorf("the tail of the connection string is still clipped after the resize:\n%s", narrow.panel.vp.View())
	}
}
