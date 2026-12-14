package agent

import (
	"testing"

	"github.com/tayfunerbilen/servera/internal/protocol"
)

func TestFinishedJob(t *testing.T) {
	for _, c := range []struct {
		name string
		w    protocol.Workload
		code int
		want bool
	}{
		{"a job with no port", protocol.Workload{Restart: "never"}, 0, true},
		// A template's one-shot admin setup runs the app's image and takes the port it exposes.
		{"a job with its image's port", protocol.Workload{Restart: "never", Port: 9000}, 0, true},
		{"a job that failed", protocol.Workload{Restart: "never", Port: 9000}, 1, false},
		{"a server that stopped", protocol.Workload{Restart: "never", Port: 8080, WaitForPort: true}, 0, false},
		{"a service that restarts", protocol.Workload{Restart: "on-failure"}, 0, false},
		{"the default policy", protocol.Workload{}, 0, false},
	} {
		if got := finishedJob(c.w, c.code); got != c.want {
			t.Errorf("%s: finishedJob = %v, want %v", c.name, got, c.want)
		}
	}
}
