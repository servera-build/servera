// Package tui draws the servera CLI's screens for people (ADR 0092): the dashboard's colours and
// words in a terminal. It only draws; the cli package decides when a screen is for a person (a
// terminal) and prints everything else, pipes, --json and the MCP server, as plain text.
package tui

import (
	"image/color"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"

	"github.com/servera-build/servera/internal/words"
)

// The dashboard's tokens (web/src/index.css), set for a light or dark terminal by Init.
var (
	fg, muted, subtle, border            color.Color
	success, warning, danger, change     color.Color
	rowBg, matchFg                       color.Color
	Title, Text, Muted, Subtle, Key      lipgloss.Style
	Success, Warning, Danger, Link, Rule lipgloss.Style
	Match                                lipgloss.Style // a word that was searched for
)

func init() { Init(true) }

// Init picks the tokens for a dark or light terminal background.
func Init(isDark bool) {
	pick := lipgloss.LightDark(isDark)
	c := func(light, dark string) color.Color { return pick(lipgloss.Color(light), lipgloss.Color(dark)) }
	fg, muted, subtle, border = c("#1d1d1f", "#f5f5f7"), c("#58585d", "#aeaeb2"), c("#6e6e73", "#8e8e93"), c("#d2d2d7", "#3a3a3c")
	success, warning, danger, change = c("#248a3d", "#30d158"), c("#a65f00", "#ff9f0a"), c("#d70015", "#ff453a"), c("#007aff", "#0a84ff")
	rowBg, matchFg = c("#ececf0", "#2c2c2e"), c("#7a4a00", "#ffd60a")

	s := lipgloss.NewStyle()
	Title, Text, Key = s.Bold(true).Foreground(fg), s.Foreground(fg), s.Bold(true).Foreground(fg)
	Muted, Subtle, Rule = s.Foreground(muted), s.Foreground(subtle), s.Foreground(border)
	Success, Warning, Danger = s.Foreground(success), s.Foreground(warning), s.Foreground(danger)
	Link = s.Foreground(change).Underline(true)
	Match = s.Bold(true).Foreground(matchFg)
}

// Println writes a screen to w in the colours w can show: true colour, 256, 16 or none (NO_COLOR,
// TERM=dumb, a pipe).
func Println(w io.Writer, s string) { _, _ = lipgloss.Fprintln(w, s) }

// Word is a state as every screen of Servera says it: a dot and a word, never colour alone.
func Word(w words.Word) string {
	dot := Muted
	switch w.Tone {
	case "success":
		dot = Success
	case "danger":
		dot = Danger
	case "warning":
		dot = Warning
	}
	return dot.Render("●") + " " + Text.Render(w.Label)
}

// Status is a state by its name in the API: a deployment's, a backup's, a server's, a run's.
func Status(s string) string { return Word(words.State(s)) }

// Table draws rows under a header with the dashboard's hairline. Widths count what shows, so
// colours never push a column out of line.
func Table(headers []string, rows [][]string) string {
	cols := len(headers)
	if cols == 0 && len(rows) > 0 {
		cols = len(rows[0])
	}
	t := table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderColumn(false).BorderHeader(len(headers) > 0).
		BorderStyle(Rule).
		Rows(rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			s := lipgloss.NewStyle()
			if col < cols-1 {
				s = s.PaddingRight(3)
			}
			if row == table.HeaderRow {
				return s.Foreground(subtle)
			}
			return s.Foreground(fg)
		})
	if len(headers) > 0 {
		t = t.Headers(headers...)
	}
	return strings.TrimRight(t.String(), "\n")
}

// Header is a screen's first lines: what it is about, and where.
func Header(title string, facts ...string) string {
	out := Title.Render(title)
	if len(facts) > 0 {
		out += "\n" + Muted.Render(strings.Join(facts, "  ·  "))
	}
	return out + "\n"
}

// Done is the line a command ends on when it worked; url may be empty.
func Done(what, url string) string {
	out := Success.Render("✓") + " " + Title.Render(what)
	if url != "" {
		out += "  " + Link.Render(url)
	}
	return out
}

// Failed is the line a command ends on when it did not.
func Failed(what, why string) string {
	out := Danger.Render("✕") + " " + Title.Render(what)
	if why != "" {
		out += "\n  " + Text.Render(why)
	}
	return out
}

// Note is a quiet line on the side (an update, a hint), with its command set apart.
func Note(text, command string) string {
	out := Subtle.Render("›") + " " + Muted.Render(text)
	if command != "" {
		out += " " + Key.Render(command)
	}
	return out
}

// Bar is a progress bar in the dashboard's ink, with what it counts beside it.
func Bar(share float64, width int, label string) string {
	share = max(0, min(1, share))
	n := int(share*float64(width) + 0.5)
	return Text.Render(strings.Repeat("━", n)) + Rule.Render(strings.Repeat("━", width-n)) + "  " + Muted.Render(label)
}

// Box frames what a step prints (a build's last lines), quietly.
func Box(lines []string, width int) string {
	return lipgloss.NewStyle().MarginLeft(4).
		Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(0, 1).Width(width).Foreground(subtle).
		Render(strings.Join(lines, "\n"))
}

// Bytes is a size the way the dashboard writes it.
func Bytes(n float64) string { return words.Bytes(n) }
