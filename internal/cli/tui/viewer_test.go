package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// logStore answers as the server does, from a slice.
type logStore struct {
	lines []Log
	err   error
}

func (s *logStore) write(n int, level, text string) {
	for range n {
		id := int64(len(s.lines) + 1)
		s.lines = append(s.lines, Log{ID: id, TS: time.Now().Add(time.Duration(id) * time.Millisecond), Service: "web", Level: level, Line: fmt.Sprintf("%s %d", text, id)})
	}
}

func (s *logStore) source() LogSource {
	return LogSource{
		Page: func(_ context.Context, q LogQuery) ([]Log, bool, error) {
			var fit []Log
			for _, l := range s.lines {
				if strings.Contains(l.Line, q.Search) && (q.Before == nil || l.ID < q.Before.ID) && (q.After == nil || l.ID > q.After.ID) {
					fit = append(fit, l)
				}
			}
			more := len(fit) > q.Limit
			if more && q.After != nil {
				fit = fit[:q.Limit]
			} else if more {
				fit = fit[len(fit)-q.Limit:]
			}
			return append([]Log(nil), fit...), more, s.err
		},
		Around: func(_ context.Context, l Log) ([]Log, error) {
			return append([]Log(nil), s.lines[max(0, l.ID-6):min(int64(len(s.lines)), l.ID+5)]...), s.err
		},
	}
}

func open(t *testing.T, s *logStore) *logViewer {
	t.Helper()
	m := newLogViewer(t.Context(), LogView{Title: "shop / production", Follow: true, ShowService: true, Source: s.source()})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 23}) // 20 lines of log
	settle(m, m.newest())
	return m
}

// settle runs what the viewer asks for until it asks for nothing more.
func settle(m *logViewer, cmd tea.Cmd) {
	for cmd != nil {
		_, cmd = m.Update(cmd())
	}
}

func press(m *logViewer, keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		_, cmd := m.Update(k)
		if !m.typing {
			settle(m, cmd)
		}
	}
}

func char(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func (m *logViewer) at() Log { return m.lines[m.cur] }

func TestViewerFollowsAndPauses(t *testing.T) {
	s := &logStore{}
	s.write(50, "info", "line")
	m := open(t, s)
	s.write(5, "info", "line")
	settle(m, m.readNewer())
	if m.at().ID != 55 || !strings.Contains(m.screen(), "Live") {
		t.Fatalf("following: at %d\n%s", m.at().ID, ansi.Strip(m.screen()))
	}
	// Going up holds the list still while lines come below it.
	press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	top := m.top
	s.write(7, "info", "line")
	settle(m, m.readNewer())
	if m.at().ID != 54 || m.top != top || !strings.Contains(ansi.Strip(m.screen()), "Paused  ·  7 new") {
		t.Fatalf("paused: at %d, top %d (was %d)\n%s", m.at().ID, m.top, top, ansi.Strip(m.screen()))
	}
	press(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if m.at().ID != 62 || !m.follow {
		t.Errorf("resumed at %d", m.at().ID)
	}
}

// Someone who reads further up is not made to hold everything a busy service writes meanwhile.
func TestViewerStopsGatheringAndStartsAnew(t *testing.T) {
	s := &logStore{}
	s.write(50, "info", "line")
	m := open(t, s)
	press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	s.write(9000, "info", "line")
	for range 40 {
		settle(m, m.readNewer())
	}
	if len(m.lines) > 50+logAhead+logPage {
		t.Errorf("holds %d lines", len(m.lines))
	}
	s.err = errors.New("away for a moment")
	press(m, char('G'))
	s.err = nil
	settle(m, m.readNewer())
	if m.at().ID != 9050 || !m.follow {
		t.Errorf("at %d after G", m.at().ID)
	}
}

func TestViewerJumpsToErrors(t *testing.T) {
	s := &logStore{}
	s.write(3, "info", "line")
	s.write(1, "error", "old failure") // 4: far above what is read at first
	s.write(1500, "info", "line")
	s.write(1, "error", "late failure") // 1505
	s.write(3, "info", "line")
	m := open(t, s)
	press(m, char('e'))
	if m.at().ID != 1505 {
		t.Fatalf("first error: %d", m.at().ID)
	}
	if !strings.Contains(m.screen(), "line 1504") {
		t.Error("what led to the error does not show")
	}
	press(m, char('e'))
	if m.at().ID != 4 {
		t.Fatalf("older error: %d", m.at().ID)
	}
	press(m, char('e'))
	if m.at().ID != 4 || m.note != "No error before this line" {
		t.Errorf("no more: at %d, %q", m.at().ID, m.note)
	}
	press(m, char('E'))
	if m.at().ID != 1505 {
		t.Errorf("next error: %d", m.at().ID)
	}
}

func TestViewerSearchesAndShowsWhatIsAroundALine(t *testing.T) {
	s := &logStore{}
	s.write(20, "info", "line")
	s.write(1, "error", "needle")
	s.write(20, "info", "line")
	m := open(t, s)
	press(m, char('/'), char('n'), char('e'), char('q'), tea.KeyPressMsg{Code: tea.KeyBackspace}, char('e'), tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.v.Search != "nee" || len(m.lines) != 1 {
		t.Fatalf("search %q found %d", m.v.Search, len(m.lines))
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.around == nil || m.around.lines[m.around.cur].ID != 21 || len(m.around.lines) != 11 {
		t.Fatalf("around: %+v", m.around)
	}
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "line 20") || !strings.Contains(out, "·  error  ·  web") {
		t.Errorf("around the line:\n%s", out)
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.around != nil || len(m.lines) != 1 {
		t.Errorf("esc did not go back")
	}
}

func TestViewerMarksWhatWasSearchedFor(t *testing.T) {
	s := &logStore{}
	s.write(1, "info", "web TIMEOUTS and timeout for ğ界 web")
	m := open(t, s)
	marked := func(search string) string {
		m.marks = marksOf(search)
		var got []string
		for _, part := range strings.Split(m.row(m.lines[0], false), Match.Render("x")[:strings.Index(Match.Render("x"), "x")])[1:] {
			got = append(got, part[:strings.Index(part, "\x1b")])
		}
		return strings.Join(got, ",")
	}
	for search, want := range map[string]string{
		"":                                "",
		"time OR timeouts":                "TIMEOUTS,time",
		`"and timeout" -web @level:error`: "and timeout",
		"web":                             "web,web", // not the service column
		"界":                               "界",
		"f*r (":                           "f,r,r",
	} {
		if got := marked(search); search == "f*r (" {
			if !strings.HasPrefix(got, "f") { // brackets are text, not a pattern
				t.Errorf("%q marks %q", search, got)
			}
		} else if got != want {
			t.Errorf("%q marks %q, want %q", search, got, want)
		}
	}
	// The selected row keeps its background past the colours inside it, and its width.
	if row := m.row(m.lines[0], true); ansi.StringWidth(row) != m.width || strings.Contains(strings.TrimSuffix(row, ansi.ResetStyle), ansi.ResetStyle+"\x1b[38") {
		t.Errorf("selected row: %q", row)
	}
}

func TestOnlyErrors(t *testing.T) {
	for search, want := range map[string]string{
		"":                       "@level:error",
		"timeout":                "timeout @level:error",
		`a "b or c" or @x:"d e"`: `a "b or c" @level:error OR @x:"d e" @level:error`,
	} {
		if got := onlyErrors(search); got != want {
			t.Errorf("onlyErrors(%q) = %q, want %q", search, got, want)
		}
	}
}

// A line longer than the screen can be read to its end, and the keys can be looked up from anywhere.
func TestViewerShowsAWholeLine(t *testing.T) {
	s := &logStore{}
	s.write(1, "info", strings.Repeat("word ", 1000)+"the end")
	m := open(t, s)
	enter, esc := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEscape}
	press(m, enter)
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "… enter shows all of it") {
		t.Fatalf("around:\n%s", out)
	}
	press(m, enter, tea.KeyPressMsg{Code: tea.KeyEnd})
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "the end") {
		t.Errorf("whole line:\n%s", out)
	}
	press(m, char('?'))
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "The error before this line") || strings.Contains(out, "the end") {
		t.Errorf("keys:\n%s", out)
	}
	press(m, char('x'), esc)
	if m.help || m.full || m.around == nil {
		t.Error("esc goes back one step")
	}
}

// A search the server refuses, and a server that stops answering, are said; the first answer
// failing is the command's error.
func TestViewerSaysWhatWentWrong(t *testing.T) {
	s := &logStore{}
	s.write(5, "info", "line")
	m := open(t, s)
	s.err = errors.New("the server is away")
	settle(m, m.readNewer())
	settle(m, m.readNewer())
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "No answer, trying again") || !strings.Contains(out, "line 5") {
		t.Errorf("lost:\n%s", out)
	}
	press(m, char('/'), char('x'), tea.KeyPressMsg{Code: tea.KeyEnter})
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "✕ the server is away") {
		t.Errorf("refused:\n%s", out)
	}
	// A search that finds nothing goes on asking without a word about it.
	s.err = nil
	settle(m, m.readNewer())
	m.readNewer()
	if out := ansi.Strip(m.screen()); !strings.Contains(out, "No line fits this search") {
		t.Errorf("nothing found:\n%s", out)
	}
	s.err = errors.New("the server is away")
	m = newLogViewer(t.Context(), LogView{Source: s.source()})
	m.Update(m.newest()())
	if m.fatal == nil {
		t.Error("the first failure is not the command's")
	}
}

// Whatever a program writes, and however small the terminal is, the screen keeps its size.
func TestViewerKeepsItsShape(t *testing.T) {
	s := &logStore{}
	s.write(3, "info", "a\x1b[2J\x1b[Hb\r\tc\nd "+strings.Repeat("ğ界", 200))
	m := open(t, s)
	m.marks = marksOf("d OR ğ")
	for _, size := range [][2]int{{100, 23}, {30, 8}, {5, 3}, {1, 1}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEnter}, char('?'), {Code: tea.KeyEscape}, {Code: tea.KeyEscape}, {Code: tea.KeyEscape}} {
			press(m, k)
			lines := strings.Split(m.screen(), "\n")
			if len(lines) > size[1] {
				t.Errorf("%v: %d rows", size, len(lines))
			}
			if last := ansi.Strip(lines[len(lines)-1]); size[0] >= 30 && !m.help && !strings.Contains(last, "q quit") {
				t.Errorf("%v: no way out in %q", size, last)
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] || strings.ContainsAny(l, "\r\t") || strings.Contains(l, "\x1b[2J") {
					t.Errorf("%v: %q", size, l)
				}
			}
		}
	}
}
