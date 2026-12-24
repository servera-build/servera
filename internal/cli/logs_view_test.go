package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/servera-build/servera/internal/cli/tui"
)

// The viewer looks back until it has enough: a quiet place's lines are a week old.
func TestLogSourceLooksFurtherBack(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		asked = append(asked, v.Get("from")+" "+v.Get("before")+v.Get("after")+" "+v.Get("services")+" "+v.Get("q"))
		if v.Get("from") == "1h" || v.Get("from") == "24h" {
			_, _ = fmt.Fprint(w, `{"entries":[],"hasMore":false}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"entries":[{"id":7,"ts":"2026-03-01T10:00:00.123456Z","service":"api","deploymentId":null,"level":"error","message":"boom","attributes":{"b":2,"a":"x"}}],"hasMore":true}`)
	}))
	defer srv.Close()
	tg := &target{client: &Client{URL: srv.URL, HTTP: srv.Client()}, service: &CanvasService{}}
	tg.service.Service.ID = "s1"
	src := logSource(tg, time.Time{}, time.Time{})
	lines, more, err := src.Page(t.Context(), tui.LogQuery{Search: "@level:error", Limit: 300})
	if err != nil || !more || len(lines) != 1 || lines[0].Line != "boom" || fmt.Sprint(lines[0].Fields) != "[{a x} {b 2}]" {
		t.Fatalf("%+v %v %v", lines, more, err)
	}
	if fmt.Sprint(asked) != "[1h  s1 @level:error 24h  s1 @level:error 168h  s1 @level:error]" {
		t.Errorf("asked %q", asked)
	}
	asked = nil
	if _, _, err := src.Page(t.Context(), tui.LogQuery{After: &lines[0], Limit: 300}); err != nil || len(asked) != 1 ||
		asked[0] != "2026-03-01T10:00:00.123456Z 2026-03-01T10:00:00.123456Z_7 s1 " {
		t.Errorf("newer: %q %v", asked, err)
	}
}
