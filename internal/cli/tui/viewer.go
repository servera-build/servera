package tui

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The full-screen log viewer, `servera logs -i` (ADR 0092): the dashboard's Logs page in a
// terminal. It draws and keeps the lines; the cli package reads them from the server.

// LogQuery asks for the newest lines a search finds, or the ones next to a line.
type LogQuery struct {
	Search        string
	Before, After *Log
	Limit         int
}

// LogSource is where the viewer's lines come from. Both answer oldest first.
type LogSource struct {
	Page   func(ctx context.Context, q LogQuery) (lines []Log, more bool, err error)
	Around func(ctx context.Context, l Log) ([]Log, error) // a line with its service's lines before and after it
}

// LogView is what the viewer shows and how it begins.
type LogView struct {
	Title       string
	Search      string
	Follow      bool // new lines are read as they are written
	ShowService bool
	Source      LogSource
}

const (
	logPage   = 300
	logEvery  = 2 * time.Second
	logMany   = 6000 // while following, above this many lines the oldest are let go, down to logKeep
	logKeep   = 5000
	logAhead  = 2000 // lines that may gather below someone who reads further up
	logSearch = 5000 // how many lines a jump to an error reads back at most
)

// ViewLogs takes the terminal over until the person leaves.
func ViewLogs(ctx context.Context, v LogView, in io.Reader, out io.Writer) error {
	m := newLogViewer(ctx, v)
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out)).Run()
	if ctx.Err() != nil {
		return nil // interrupted from outside, which is a way to leave
	}
	if err != nil {
		return err
	}
	return m.fatal
}

// logList is a list of lines with a selected one.
type logList struct {
	lines    []Log
	cur, top int
}

// move selects another line; fit then scrolls so that it shows on a screen of rows.
func (l *logList) move(to int) { l.cur = max(0, min(to, len(l.lines)-1)) }

func (l *logList) fit(rows int) {
	l.top = max(0, min(l.top, l.cur, len(l.lines)-rows))
	l.top = max(l.top, l.cur-rows+1)
}

type logViewer struct {
	ctx           context.Context
	v             LogView
	width, height int

	logList
	around  *logList // the lines around one of them, over the list
	full    bool     // the selected one of those in full, over both
	fullTop int
	help    bool
	errors  bool           // only errors, of what the search finds
	marks   *regexp.Regexp // the search's words, to mark them where they are
	input   textinput.Model
	typing  bool
	follow  bool
	seeking int  // while jumping to an error that is not read yet: how many lines there were, plus one
	older   bool // there is more before the first line
	behind  bool // more was written than is read while the person reads further up
	fresh   int  // lines that came since following stopped

	begun   bool // the first answer came
	loaded  bool // this search's first answer came
	turn    int  // answers to an earlier search no longer matter
	busy    bool // an older page is on its way
	polling bool // a newer one is
	silent  int  // answers that went missing in a row
	problem string
	note    string // said until the next key
	service int    // the service column's width
	fatal   error
}

type (
	logsNewest struct {
		turn  int
		lines []Log
		more  bool
		err   error
	}
	logsOlder  logsNewest
	logsNewer  logsNewest
	logsAround struct {
		logsNewest
		at int64
	}
	logsTick struct{}
)

func newLogViewer(ctx context.Context, v LogView) *logViewer {
	in := textinput.New()
	in.Prompt = "/ "
	in.Placeholder = `words, "a phrase", @level:error, @service:api, -not`
	s := in.Styles()
	s.Focused.Prompt, s.Focused.Text, s.Focused.Placeholder = Subtle, Text, Subtle
	in.SetStyles(s)
	return &logViewer{ctx: ctx, v: v, input: in, follow: v.Follow, width: 80, height: 24, marks: marksOf(v.Search)}
}

func (m *logViewer) Init() tea.Cmd { return tea.Batch(m.newest(), m.tick()) }

func (m *logViewer) tick() tea.Cmd {
	if !m.v.Follow {
		return nil
	}
	return tea.Tick(logEvery, func(time.Time) tea.Msg { return logsTick{} })
}

func (m *logViewer) ask(q LogQuery) func() logsNewest {
	if q.Search = m.v.Search; m.errors {
		q.Search = onlyErrors(q.Search)
	}
	turn := m.turn
	return func() logsNewest {
		lines, more, err := m.v.Source.Page(m.ctx, q)
		return logsNewest{turn, lines, more, err}
	}
}

// newest begins the list anew at its end.
func (m *logViewer) newest() tea.Cmd {
	m.turn++
	m.busy, m.polling, m.seeking = false, true, 0
	ask := m.ask(LogQuery{Limit: logPage})
	return func() tea.Msg { return ask() }
}

func (m *logViewer) readOlder(limit int) tea.Cmd {
	if m.busy || !m.older || len(m.lines) == 0 {
		return nil
	}
	m.busy = true
	first := m.lines[0]
	ask := m.ask(LogQuery{Before: &first, Limit: limit})
	return func() tea.Msg { return logsOlder(ask()) }
}

func (m *logViewer) readNewer() tea.Cmd {
	if m.polling || m.behind && !m.follow {
		return nil
	}
	if len(m.lines) == 0 || m.behind {
		return m.newest()
	}
	m.polling = true
	last := m.lines[len(m.lines)-1]
	ask := m.ask(LogQuery{After: &last, Limit: logPage})
	return func() tea.Msg { return logsNewer(ask()) }
}

// know takes in what new lines need of the columns.
func (m *logViewer) know(lines []Log) {
	if len(lines) > 0 {
		WithDay(lines[0].TS)
	}
	if m.v.ShowService {
		for _, l := range lines {
			m.service = max(m.service, ansi.StringWidth(l.Service))
		}
	}
}

func (m *logViewer) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	m.fit(m.rows())
	if m.around != nil {
		m.around.fit(m.rows())
		if m.full {
			m.fullTop = max(0, min(m.fullTop, len(m.said(m.around.lines[m.around.cur]))-m.rows()))
		}
	}
	return m, cmd
}

func (m *logViewer) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(1, m.width-4))
	case logsTick:
		return tea.Batch(m.readNewer(), m.tick())
	case logsNewest:
		return m.gotNewest(msg)
	case logsOlder:
		return m.gotOlder(msg)
	case logsNewer:
		return m.gotNewer(msg)
	case logsAround:
		if msg.turn != m.turn {
			return nil
		}
		if msg.err != nil {
			m.note = msg.err.Error()
			return nil
		}
		if len(msg.lines) == 0 {
			m.note = "The line is no longer kept"
			return nil
		}
		m.know(msg.lines)
		m.around = &logList{lines: msg.lines}
		for i, l := range msg.lines {
			if l.ID == msg.at {
				m.around.cur = i
			}
		}
		m.around.top = m.around.cur - m.rows()/2 // in the middle, as far as there are lines
	case tea.KeyPressMsg:
		m.note = ""
		if msg.String() == "ctrl+c" {
			return tea.Quit
		}
		if m.help {
			m.help = false
			return nil
		}
		if m.typing {
			return m.typed(msg)
		}
		return m.key(msg.String())
	default:
		if m.typing { // a paste, the cursor's blinking
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
	}
	return nil
}

func (m *logViewer) gotNewest(msg logsNewest) tea.Cmd {
	if msg.turn != m.turn {
		return nil
	}
	m.polling = false
	if msg.err != nil {
		if !m.begun {
			m.fatal = msg.err // nothing to show yet: the command says why, as it always does
			return tea.Quit
		}
		m.loaded, m.problem = true, msg.err.Error()
		m.silent++
		return nil
	}
	m.know(msg.lines)
	m.begun, m.loaded, m.problem, m.silent = true, true, "", 0
	m.lines, m.older, m.behind, m.fresh = msg.lines, msg.more, false, 0
	m.move(len(m.lines) - 1)
	return nil
}

func (m *logViewer) gotOlder(msg logsOlder) tea.Cmd {
	if msg.turn != m.turn {
		return nil
	}
	m.busy = false
	if msg.err != nil {
		m.seeking, m.note = 0, msg.err.Error()
		return nil
	}
	m.know(msg.lines)
	n := len(msg.lines)
	m.lines = append(msg.lines, m.lines...)
	m.cur, m.top, m.older = m.cur+n, m.top+n, msg.more && n > 0
	if m.seeking > 0 {
		return m.previousError(n)
	}
	return nil
}

func (m *logViewer) gotNewer(msg logsNewer) tea.Cmd {
	if msg.turn != m.turn {
		return nil
	}
	m.polling = false
	if msg.err != nil {
		m.silent++ // one answer may go missing without a word about it
		return nil
	}
	m.silent = 0
	if m.follow && msg.more {
		return m.newest() // too much was written meanwhile to read all of it: go on from the end
	}
	m.know(msg.lines)
	m.lines = append(m.lines, msg.lines...)
	if !m.follow {
		m.fresh += len(msg.lines)
		m.behind = m.fresh >= logAhead
		return nil
	}
	if len(m.lines) > logMany {
		m.lines, m.older = append([]Log(nil), m.lines[len(m.lines)-logKeep:]...), true
	}
	m.move(len(m.lines) - 1)
	return nil
}

// typed is a key while the search is written.
func (m *logViewer) typed(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		m.typing = false
		m.input.Blur()
		return nil
	case "enter":
		m.typing = false
		m.input.Blur()
		m.v.Search = strings.TrimSpace(m.input.Value())
		m.marks = marksOf(m.v.Search)
		return m.search()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return cmd
}

// search begins the list anew for what is looked for now.
func (m *logViewer) search() tea.Cmd {
	m.follow, m.lines, m.loaded = m.v.Follow, nil, false
	m.problem, m.fresh, m.behind = "", 0, false
	return m.newest()
}

func (m *logViewer) key(k string) tea.Cmd {
	if k == "?" {
		m.help = true
		return nil
	}
	if m.full && m.fullKey(k) {
		return nil
	}
	l, page := &m.logList, max(1, m.rows()-1)
	if m.around != nil {
		l = m.around
	}
	switch k {
	case "q":
		return tea.Quit
	case "esc":
		m.around = nil
		return nil
	case "enter":
		if m.around == nil {
			return m.openAround()
		}
		m.full, m.fullTop = true, 0
		return nil
	case "y":
		if len(l.lines) == 0 {
			return nil
		}
		m.note = "Copied"
		return tea.SetClipboard(whole(l.lines[l.cur]))
	case "up", "k":
		l.move(l.cur - 1)
	case "down", "j":
		l.move(l.cur + 1)
	case "pgup", "ctrl+b", "b":
		l.move(l.cur - page)
	case "pgdown", "ctrl+f", "f":
		l.move(l.cur + page)
	case "home", "g":
		l.move(0)
	case "end", "G":
		l.move(len(l.lines) - 1)
		if m.around == nil {
			return m.resume()
		}
	default:
		if m.around == nil {
			return m.listKey(k)
		}
		return nil
	}
	if m.around != nil {
		return nil
	}
	// Going up stops the list where one reads; coming back to its end follows it again.
	if m.cur < len(m.lines)-1 {
		m.follow = false
	} else if (k == "down" || k == "j" || strings.HasPrefix(k, "pgd") || k == "f" || k == "ctrl+f") && !m.follow {
		return m.resume()
	}
	if m.cur < logPage/3 {
		return m.readOlder(logPage)
	}
	return nil
}

// fullKey is a key while one line fills the screen; false leaves it to the others.
func (m *logViewer) fullKey(k string) bool {
	switch k {
	case "esc", "enter":
		m.full = false
	case "up", "k":
		m.fullTop--
	case "down", "j":
		m.fullTop++
	case "pgup", "ctrl+b", "b":
		m.fullTop -= m.rows() - 1
	case "pgdown", "ctrl+f", "f", "space":
		m.fullTop += m.rows() - 1
	case "home", "g":
		m.fullTop = 0
	case "end", "G":
		m.fullTop = len(m.said(m.around.lines[m.around.cur]))
	default:
		return false
	}
	return true
}

// openAround reads what the selected line's service wrote before and after it.
func (m *logViewer) openAround() tea.Cmd {
	if len(m.lines) == 0 {
		return nil
	}
	m.follow = false
	at, turn := m.lines[m.cur], m.turn
	return func() tea.Msg {
		lines, err := m.v.Source.Around(m.ctx, at)
		return logsAround{logsNewest{turn: turn, lines: lines, err: err}, at.ID}
	}
}

// listKey is a key that means something in the list only, not around one of its lines.
func (m *logViewer) listKey(k string) tea.Cmd {
	switch k {
	case "space":
		if !m.v.Follow {
			return nil
		}
		if m.follow {
			m.follow = false
			return nil
		}
		return m.resume()
	case "/":
		m.typing = true
		m.input.SetValue(m.v.Search)
		m.input.CursorEnd()
		return m.input.Focus()
	case "o":
		m.errors = !m.errors
		return m.search()
	case "e":
		m.seeking = len(m.lines) + 1
		if m.follow {
			return m.previousError(len(m.lines)) // the newest line may be the one
		}
		return m.previousError(m.cur)
	case "E":
		for i := m.cur + 1; i < len(m.lines); i++ {
			if m.lines[i].Level == "error" {
				m.jump(i)
				return nil
			}
		}
		m.note = "No error after this line"
	}
	return nil
}

// resume goes to the end and follows it.
func (m *logViewer) resume() tea.Cmd {
	m.follow = m.v.Follow
	m.fresh = 0
	m.move(len(m.lines) - 1)
	if m.behind {
		return m.newest()
	}
	return nil
}

// jump selects a line in the middle of the screen: what led to an error stands above it.
func (m *logViewer) jump(to int) {
	m.follow = false
	m.move(to)
	m.top = m.cur - m.rows()/2
}

// previousError selects the last error before the line at end, reading older lines until there is
// one: showing errors only would find it sooner, without the lines around it.
func (m *logViewer) previousError(end int) tea.Cmd {
	for i := min(end, len(m.lines)) - 1; i >= 0; i-- {
		if m.lines[i].Level == "error" {
			m.seeking = 0
			m.jump(i)
			return nil
		}
	}
	if m.older && len(m.lines)-m.seeking < logSearch {
		return m.readOlder(1000)
	}
	if m.seeking = 0; m.older {
		m.note = "No error in the last lines before this one; o looks further"
	} else {
		m.note = "No error before this line"
	}
	return nil
}

// whole is all a line says, with its fields.
func whole(l Log) string {
	s := l.Line
	for _, f := range l.Fields {
		s += "\n" + f.Key + "=" + f.Value
	}
	return s
}

// ---- drawing ---------------------------------------------------------------------------------

// rows is how many lines of the log fit: the screen without its head and foot, and around a line
// without what is said about the selected one.
func (m *logViewer) rows() int {
	rows := m.height - 3
	if m.around != nil && !m.full {
		rows -= m.detailRows()
	}
	return max(1, rows)
}

func (m *logViewer) detailRows() int { return max(3, (m.height-3)*2/5) }

func (m *logViewer) View() tea.View {
	v := tea.NewView(m.screen())
	v.AltScreen = true
	v.WindowTitle = "servera logs"
	return v
}

func (m *logViewer) screen() string {
	out := []string{m.head(), Rule.Render(strings.Repeat("─", max(0, m.width)))}
	l := &m.logList
	if m.around != nil {
		l = m.around
	}
	rows, over := m.rows(), []string(nil)
	if m.help {
		rows, over = max(1, m.height-3), helpLines()
	} else if m.full {
		over = m.said(l.lines[l.cur])
		over = over[min(m.fullTop, len(over)):]
	}
	for i := l.top; i < l.top+rows; i++ {
		switch {
		case over != nil:
			if at := i - l.top; at < len(over) {
				out = append(out, over[at])
			} else {
				out = append(out, "")
			}
		case i < len(l.lines):
			out = append(out, m.row(l.lines[i], i == l.cur))
		case i == 0:
			out = append(out, "  "+m.nothing())
		default:
			out = append(out, "")
		}
	}
	if m.around != nil && over == nil {
		out = append(out, m.detail(l.lines[l.cur])...)
	}
	out = append(out, m.foot())
	for i := range out {
		out[i] = ansi.Truncate(out[i], m.width, "…")
	}
	return strings.Join(out[:min(len(out), max(1, m.height))], "\n")
}

func (m *logViewer) head() string {
	left := Title.Render(plain(m.v.Title))
	if m.around != nil {
		return left + Muted.Render("  ·  around one line, whatever the search")
	}
	if m.v.Search != "" {
		left += Muted.Render("  ·  " + plain(m.v.Search))
	}
	if m.errors {
		left += "  " + Danger.Render("●") + " " + Text.Render("errors only")
	}
	state := ""
	switch {
	case !m.loaded || m.problem != "" && len(m.lines) == 0:
	case m.silent > 1:
		state = Warning.Render("●") + " " + Text.Render("No answer, trying again")
	case m.follow:
		state = Success.Render("●") + " " + Text.Render("Live")
	case m.v.Follow:
		state = Muted.Render("●") + " " + Text.Render("Paused")
		if m.fresh > 0 {
			more := ""
			if m.behind {
				more = "+"
			}
			state += Muted.Render(fmt.Sprintf("  ·  %d%s new", m.fresh, more))
		}
	}
	room := m.width - lipgloss.Width(state) - 2
	if state == "" || room < 1 {
		return left
	}
	left = ansi.Truncate(left, room, "…")
	return left + strings.Repeat(" ", room+2-lipgloss.Width(left)) + state
}

func (m *logViewer) nothing() string {
	switch {
	case m.problem != "":
		return Danger.Render("✕") + " " + Text.Render(plain(m.problem))
	case !m.loaded:
		return Muted.Render("Reading the logs…")
	case m.errors && m.v.Search == "":
		return Muted.Render("No errors")
	case m.v.Search != "":
		return Muted.Render("No line fits this search")
	}
	return Muted.Render("Nothing was logged")
}

func (m *logViewer) row(l Log, selected bool) string {
	l.Line = plain(l.Line)
	fields := make([]Field, len(l.Fields))
	for i, f := range l.Fields {
		fields[i] = Field{plain(f.Key), plain(f.Value)}
	}
	l.Fields = fields
	message := 2 + len(LogTime) + 2 + levelWidth // the column it begins in
	if m.service > 0 {
		message += m.service + 2
	}
	row := m.marked("  "+LogLine(l, m.service, max(1, m.width-2)), message)
	if !selected {
		return row
	}
	// The row's own colours end in resets, which would end the background too.
	bg := ansi.Style{}.BackgroundColor(rowBg).String()
	row = Link.Underline(false).Render("▌") + ansi.TruncateLeft(row, 1, "") + strings.Repeat(" ", max(0, m.width-lipgloss.Width(row)))
	return bg + strings.ReplaceAll(row, ansi.ResetStyle, ansi.ResetStyle+bg) + ansi.ResetStyle
}

// marked is s with the search's words standing out, from a column on.
func (m *logViewer) marked(s string, from int) string {
	if m.marks == nil {
		return s
	}
	bare := ansi.Strip(s)
	var ranges []lipgloss.Range
	for _, at := range m.marks.FindAllStringIndex(bare, -1) {
		if start := ansi.StringWidth(bare[:at[0]]); start >= from {
			ranges = append(ranges, lipgloss.NewRange(start, start+ansi.StringWidth(bare[at[0]:at[1]]), Match))
		}
	}
	return lipgloss.StyleRanges(s, ranges...)
}

// What stands between spaces in a search, a phrase in quotes counting as one (docs/guides/logs.md).
var logTokens = regexp.MustCompile(`(?:[^\s"]|"[^"]*"?)+`)

// marksOf finds the words a search looks for in the messages; nil when it names none.
func marksOf(search string) *regexp.Regexp {
	var words []string
	for _, t := range logTokens.FindAllString(search, -1) {
		if up := strings.ToUpper(t); t[0] == '@' || t[0] == '-' || up == "AND" || up == "OR" {
			continue
		}
		for _, w := range strings.Split(strings.ReplaceAll(t, `"`, ""), "*") {
			if w != "" {
				words = append(words, regexp.QuoteMeta(w))
			}
		}
	}
	if len(words) == 0 {
		return nil
	}
	// The longest first: "timeouts" before "time", or only its beginning would be marked.
	slices.SortFunc(words, func(a, b string) int { return len(b) - len(a) })
	return regexp.MustCompile("(?i)" + strings.Join(words, "|"))
}

// onlyErrors is the search with one more condition; it belongs to each side of an OR.
func onlyErrors(search string) string {
	out := ""
	for _, t := range logTokens.FindAllString(search, -1) {
		if strings.EqualFold(t, "OR") {
			t = "@level:error OR"
		}
		out += t + " "
	}
	return out + "@level:error"
}

// said is all there is to a line: when, where from, the whole of its message, its fields.
func (m *logViewer) said(l Log) []string {
	facts := []string{l.TS.Local().Format("Jan 02 15:04:05.000"), l.Level, l.Service, l.Stream, l.Replica}
	if len(l.Deployment) >= 8 {
		facts = append(facts, "deployment "+l.Deployment[:8])
	}
	said := facts[:0]
	for _, f := range facts {
		if f != "" {
			said = append(said, plain(f))
		}
	}
	out := []string{Muted.Render(strings.Join(said, "  ·  "))}
	add := func(s string) {
		out = append(out, strings.Split(ansi.Wrap(s, max(1, m.width), ""), "\n")...)
	}
	for _, part := range strings.Split(l.Line, "\n") {
		add(m.marked(Text.Render(plain(part)), 0))
	}
	for _, f := range l.Fields {
		add(Subtle.Render(plain(f.Key)+"=") + Muted.Render(plain(f.Value)))
	}
	return out
}

// detail says the selected line below the ones around it, as far as there is room.
func (m *logViewer) detail(l Log) []string {
	out := append([]string{Rule.Render(strings.Repeat("─", max(0, m.width)))}, m.said(l)...)
	n := m.detailRows()
	if len(out) > n {
		out = append(out[:n-1], Subtle.Render("… enter shows all of it"))
	}
	for len(out) < n {
		out = append(out, "")
	}
	return out
}

func (m *logViewer) foot() string {
	if m.typing {
		return m.input.View()
	}
	if m.note != "" {
		return Text.Render(plain(m.note))
	}
	if m.seeking > 0 {
		return Muted.Render("Looking for an error…")
	}
	hint := func(key, does string) string { return Key.Render(key) + " " + Subtle.Render(does) }
	if m.help {
		return hint("any key", "back")
	}
	keys := []string{hint("/", "search"), hint("o", "errors only"), hint("e", "previous error"), hint("enter", "around it"), hint("y", "copy")}
	if m.errors {
		keys[1] = hint("o", "all lines")
	}
	if m.v.Follow && m.follow {
		keys = append([]string{hint("space", "pause")}, keys...)
	} else if m.v.Follow {
		keys = append([]string{hint("space", "newest")}, keys...)
	}
	if m.full {
		keys = []string{hint("esc", "back"), hint("↑↓", "scroll"), hint("y", "copy")}
	} else if m.around != nil {
		keys = []string{hint("esc", "back"), hint("enter", "whole line"), hint("↑↓", "move"), hint("y", "copy")}
	}
	// The way out and the list of keys stay on a narrow screen; the others as far as they fit.
	last := hint("?", "keys") + "   " + hint("q", "quit")
	line := ""
	for _, k := range keys {
		if lipgloss.Width(line+k)+3+lipgloss.Width(last) > m.width {
			break
		}
		line += k + "   "
	}
	return line + last
}

func helpLines() []string {
	var out []string
	for _, k := range [][2]string{
		{"/", "Search: words, \"a phrase\", @level:error, @service:api, -not, a OR b"},
		{"o", "Errors only, and all lines again"},
		{"e  E", "The error before this line, the one after it"},
		{"space", "Pause, and go on from the newest line"},
		{"↑ ↓  k j", "Line by line; going up pauses"},
		{"PgUp PgDn  b f", "Screen by screen"},
		{"g  G", "The first line read so far, the newest"},
		{"enter", "What its service wrote around the line; again, the whole line"},
		{"esc", "Back"},
		{"y", "Copy the line with its fields"},
		{"q", "Quit"},
	} {
		out = append(out, "  "+Key.Render(k[0])+strings.Repeat(" ", 17-ansi.StringWidth(k[0]))+Text.Render(k[1]))
	}
	return out
}

// plain is text as one row can hold it. What a program wrote must not move the cursor, colour the
// screen or break its lines.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, strings.ReplaceAll(ansi.Strip(s), "\t", "    "))
}
