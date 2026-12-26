package agent

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// An app that closes well when its server goes down ends with 0, and Docker leaves it stopped then:
// it starts again with its server. One that ended by itself before that stays as it was, and a job that
// had done its work is not called crashed by an agent that has just started.
func TestWhatEndedWithItsServerStartsAgain(t *testing.T) {
	type box struct{ state, started, ended string }
	const down, up = "2026-03-01T10:00:0%d.5Z", "2026-03-01T10:02:00Z"
	at := func(second int) string { return fmt.Sprintf(down, second) }
	boxes := map[string]box{
		"servera-edge":  {"running", up, at(1)},
		"servera-agent": {"running", up, at(2)},
		"web":           {"exited", "2026-03-01T08:00:00Z", at(0)},
		"web-ended":     {"exited", "2026-03-01T08:00:00Z", "2026-03-01T09:00:00Z"},
		"job":           {"exited", "2026-03-01T08:00:00Z", "2026-03-01T08:05:00Z"},
	}
	started := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // without the API's version
		w.Header().Set("Content-Type", "application/json")
		name := strings.TrimSuffix(strings.TrimPrefix(path, "containers/"), "/json")
		b, ok := boxes[name]
		switch {
		case path == "containers/json":
			var all []string
			for n, b := range boxes {
				if b.state == "exited" {
					all = append(all, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"State":"exited","Labels":{"dev.servera.managed":"true","dev.servera.kind":"workload","dev.servera.config-hash":"h"}}`, n, n))
				}
			}
			_, _ = io.WriteString(w, "["+strings.Join(all, ",")+"]")
		case ok:
			_, _ = fmt.Fprintf(w, `{"Id":%q,"HostConfig":{"RestartPolicy":{"Name":"on-failure"}},"State":{"Status":%q,"ExitCode":0,"StartedAt":%q,"FinishedAt":%q}}`, name, b.state, b.started, b.ended)
		case strings.HasSuffix(path, "/start"):
			started[strings.TrimSuffix(name, "/start")] = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && path == "networks":
			_, _ = io.WriteString(w, `[]`)
		case strings.HasSuffix(path, "/json"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	c, err := client.New(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithAPIVersion("1.44"))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRuntime(c, slog.New(slog.DiscardHandler), []string{"servera-edge", "servera-agent"})
	if ws, err := r.Status(t.Context()); err != nil || len(ws) != 0 {
		t.Fatalf("before the first reconcile: %+v (%v), want nothing said about what ended with 0", ws, err)
	}
	if err := r.Apply(t.Context(), protocol.DesiredState{Workloads: []protocol.Workload{
		{Name: "web", Restart: "on-failure", ConfigHash: "h", Port: 80, WaitForPort: true},
		{Name: "web-ended", Restart: "on-failure", ConfigHash: "h", Port: 80, WaitForPort: true},
		{Name: "job", Restart: "on-failure", ConfigHash: "h"},
	}}); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || !started["web"] {
		t.Errorf("started %v, want web alone", started)
	}
	ws, err := r.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, w := range ws {
		got[w.Name] = w.State
	}
	want := map[string]string{"web": protocol.StateStarting, "web-ended": protocol.StateExited, "job": protocol.StateHealthy}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("states %v, want %v", got, want)
	}

	// The agent alone was restarted: its containers did not end with the server.
	boxes["servera-edge"] = box{"running", "2026-02-01T10:00:00Z", "2026-02-01T09:58:00Z"}
	clear(started)
	if err := r.Apply(t.Context(), protocol.DesiredState{Workloads: []protocol.Workload{{Name: "web", Restart: "on-failure", ConfigHash: "h"}}}); err != nil || len(started) != 0 {
		t.Errorf("started %v (%v), want nothing", started, err)
	}
}
