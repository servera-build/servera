package tui

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Log is one line a service printed.
type Log struct {
	TS      time.Time
	Service string
	Level   string // debug, info, warn or error, as the server read it from the line
	Line    string

	// What the log store knows besides, for the full-screen viewer: Line is then the message alone.
	ID                          int64
	Fields                      []Field
	Stream, Replica, Deployment string
}

// LogTime is how log lines say their time: the clock alone, or with the day when the lines go back
// further than today (WithDay). One format for a whole screen keeps its columns in line.
var LogTime = "15:04:05"

// WithDay switches LogTime to carry the day when t is before today.
func WithDay(t time.Time) {
	y, m, d := time.Now().Date()
	if t.Local().Before(time.Date(y, m, d, 0, 0, 0, 0, time.Local)) {
		LogTime = "Jan 02 15:04:05"
	}
}

// Field is one key and value of a structured (JSON) line.
type Field struct{ Key, Value string }

var (
	// Prefixes that repeat what the time column says: Postgres and Redis print their own.
	pgPrefix    = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(\.\d+)? \w+ \[\d+\] (LOG|ERROR|WARNING|FATAL|PANIC|DETAIL|HINT|STATEMENT|NOTICE|INFO):\s+`)
	redisPrefix = regexp.MustCompile(`^\d+:[XCSM] \d+ \w+ \d{4} \d\d:\d\d:\d\d\.\d+ ([.\-*#]) `)
	tag         = regexp.MustCompile(`(?i)^\[(error|warn|warning|info|debug)\]\s*`)
	continued   = regexp.MustCompile(`^\s+(at |\.\.\.|File ")|^\s{4,}\S`)
)

// Parse reads what a line says: its message without what the time and level columns say already, and,
// for JSON lines, the rest of its fields.
func Parse(line string) (msg string, fields []Field) {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
		var m map[string]any
		if json.Unmarshal([]byte(t), &m) == nil {
			pick := func(keys ...string) string {
				for _, k := range keys {
					if v, ok := m[k]; ok {
						delete(m, k)
						return fmt.Sprint(v)
					}
				}
				return ""
			}
			pick("level", "lvl", "severity", "log.level")
			msg = pick("msg", "message", "event")
			pick("time", "ts", "timestamp", "@timestamp")
			if msg == "" {
				return line, nil
			}
			return msg, Fields(m)
		}
	}
	for _, said := range []*regexp.Regexp{pgPrefix, redisPrefix, tag} {
		if at := said.FindStringIndex(line); at != nil {
			return line[at[1]:], nil
		}
	}
	return line, nil
}

// Fields are the fields of a structured line, by name.
func Fields(m map[string]any) (fields []Field) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v, _ := json.Marshal(m[k])
		fields = append(fields, Field{k, strings.Trim(string(v), `"`)})
	}
	return fields
}

// Continued is a line that belongs to the one before it (a stack frame).
func Continued(line string) bool { return continued.MatchString(line) }

const levelWidth = 8

func levelMark(level string) string {
	switch level {
	case "error":
		return Danger.Render("● error") + " "
	case "warn":
		return Warning.Render("● warn ") + " "
	}
	return strings.Repeat(" ", levelWidth) // the column stays, so every message starts in one place
}

// LogLine is one line of `servera logs`: a quiet time, the service when there are several
// (serviceWidth > 0), the level when the line has one, the message, and a JSON line's fields.
// width > 0 cuts the line to the terminal.
func LogLine(l Log, serviceWidth, width int) string {
	ts := Subtle.Render(l.TS.Local().Format(LogTime))
	svc := ""
	if serviceWidth > 0 {
		svc = Muted.Render(fmt.Sprintf("%-*s", serviceWidth, l.Service)) + "  "
	}
	head := ts + "  " + svc
	if Continued(l.Line) {
		head += strings.Repeat(" ", levelWidth)
		return head + clip(Subtle.Render(strings.TrimSpace(l.Line)), width-lipgloss.Width(head))
	}
	msg, fields := l.Line, l.Fields
	if len(fields) == 0 {
		msg, fields = Parse(l.Line)
	}
	var body string
	switch l.Level {
	case "error":
		body = Title.Render(msg)
	case "debug":
		body = Subtle.Render(msg)
	default:
		body = Text.Render(msg)
	}
	if len(fields) > 0 {
		kv := make([]string, 0, len(fields))
		for _, f := range fields {
			kv = append(kv, Subtle.Render(f.Key+"=")+Muted.Render(f.Value))
		}
		body += "  " + strings.Join(kv, " ")
	}
	head += levelMark(l.Level)
	return head + clip(body, width-lipgloss.Width(head))
}

func clip(s string, w int) string {
	if w <= 0 {
		return s
	}
	return ansi.Truncate(s, w, "…")
}

// HTTPLog is one request the edge proxy served.
type HTTPLog struct {
	TS     time.Time
	Status int
	Method string
	Path   string
	Ms     float64
	Bytes  int64
}

// HTTPLine lines requests up: time, status (coloured, and still the number), method, path, how
// long, how much. pathWidth is the path column; longer paths are cut.
func HTTPLine(e HTTPLog, pathWidth int) string {
	st := Success
	switch {
	case e.Status >= 500:
		st = Danger
	case e.Status >= 400:
		st = Warning
	case e.Status >= 300:
		st = Muted
	}
	path := e.Path
	if ansi.StringWidth(path) > pathWidth {
		path = ansi.Truncate(path, pathWidth, "…")
	}
	ms := fmt.Sprintf("%.0f ms", e.Ms)
	if e.Ms < 1 {
		ms = "<1 ms"
	}
	took := Subtle
	if e.Ms >= 500 {
		took = Warning
	}
	return Subtle.Render(e.TS.Local().Format("15:04:05")) + "  " + st.Render(fmt.Sprint(e.Status)) + "  " +
		Muted.Render(fmt.Sprintf("%-7s", e.Method)) + Text.Render(path+strings.Repeat(" ", max(0, pathWidth-ansi.StringWidth(path)))) + "  " +
		took.Render(fmt.Sprintf("%7s", ms)) + "  " + Subtle.Render(fmt.Sprintf("%8s", Bytes(float64(e.Bytes))))
}
