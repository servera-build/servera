package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/servera-build/servera/internal/cli/tui"
)

// viewLogs is `servera logs -i`: the project's log store, full screen, for one service or, where
// none is meant, all of them.
func viewLogs(ctx context.Context, t targetFlags, search string, from, to time.Time) error {
	if !moving() || !isTTY(os.Stdin) {
		return errors.New("-i needs a terminal; without it `servera logs` prints the lines")
	}
	tg, err := resolve(ctx, t, true)
	if errors.Is(err, errSeveral) && t.service == "" {
		tg, err = resolve(ctx, t, false)
	}
	if err != nil {
		return err
	}
	title := tg.project.Name + " / " + tg.env.Name
	if tg.service != nil {
		title += " / " + tg.service.Service.Name
	}
	ui()
	return tui.ViewLogs(ctx, tui.LogView{
		Title: title, Search: search, Follow: to.IsZero(), ShowService: tg.service == nil, Source: logSource(tg, from, to),
	}, os.Stdin, os.Stdout)
}

// logRecord is one line of the log store (GET /projects/{id}/logs).
type logRecord struct {
	ID           int64          `json:"id"`
	TS           time.Time      `json:"ts"`
	Service      string         `json:"service"`
	DeploymentID string         `json:"deploymentId"`
	Replica      string         `json:"replica"`
	Stream       string         `json:"stream"`
	Level        string         `json:"level"`
	Message      string         `json:"message"`
	Attributes   map[string]any `json:"attributes"`
}

type logRecords struct {
	Entries []logRecord `json:"entries"`
	HasMore bool        `json:"hasMore"`
}

func (r logRecords) lines() []tui.Log {
	out := make([]tui.Log, len(r.Entries))
	for i, e := range r.Entries {
		out[i] = tui.Log{TS: e.TS, Service: e.Service, Level: e.Level, Line: e.Message,
			ID: e.ID, Fields: tui.Fields(e.Attributes), Stream: e.Stream, Replica: e.Replica, Deployment: e.DeploymentID}
	}
	return out
}

func logCursor(l *tui.Log) string {
	if l == nil {
		return ""
	}
	return l.TS.UTC().Format(time.RFC3339Nano) + "_" + strconv.FormatInt(l.ID, 10)
}

// logSource reads the lines from the server. Without a from it looks back as far as it needs to,
// as the dashboard does: a busy place answers from its last hour, a quiet one from its month.
func logSource(tg *target, from, to time.Time) tui.LogSource {
	path, service, until := "/projects/"+tg.project.ID+"/logs", "", ""
	if tg.service != nil {
		service = tg.service.Service.ID
	}
	if !to.IsZero() {
		until = to.UTC().Format(time.RFC3339Nano)
	}
	const enough = 40
	return tui.LogSource{
		Page: func(ctx context.Context, lq tui.LogQuery) ([]tui.Log, bool, error) {
			back := []string{"1h", "24h", "168h", "720h"}
			if !from.IsZero() {
				back = []string{from.UTC().Format(time.RFC3339Nano)}
			}
			if lq.After != nil {
				back = []string{lq.After.TS.UTC().Format(time.RFC3339Nano)}
			}
			var res logRecords
			for _, since := range back {
				res = logRecords{}
				if err := tg.client.Do(ctx, http.MethodGet, path+q("environment", tg.env.ID, "services", service, "q", lq.Search,
					"from", since, "until", until, "before", logCursor(lq.Before), "after", logCursor(lq.After), "limit", strconv.Itoa(lq.Limit)), nil, &res); err != nil {
					return nil, false, err
				}
				if res.HasMore || len(res.Entries) >= enough {
					break
				}
			}
			// A span that held enough says nothing about the longer ones: there may be more before it.
			return res.lines(), res.HasMore || from.IsZero() && lq.After == nil && len(res.Entries) >= enough, nil
		},
		Around: func(ctx context.Context, l tui.Log) ([]tui.Log, error) {
			var res logRecords
			err := tg.client.Do(ctx, http.MethodGet, path+"/"+strconv.FormatInt(l.ID, 10)+"/context"+q("environment", tg.env.ID, "n", "100"), nil, &res)
			return res.lines(), err
		},
	}
}
