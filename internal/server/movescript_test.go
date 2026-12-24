package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// moveTaker stands in for Servera: it breaks off as many requests as it is told to, and keeps the rest.
type moveTaker struct {
	*httptest.Server
	mu     sync.Mutex
	breaks int // connections closed without a word
	busy   int // answers of a proxy without its server
	got    []string
}

func newMoveTaker(t *testing.T) *moveTaker {
	m := &moveTaker{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.breaks > 0 {
			m.breaks--
			panic(http.ErrAbortHandler)
		}
		if m.busy > 0 {
			m.busy--
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		body, _ := io.ReadAll(r.Body)
		m.got = append(m.got, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
		if strings.Contains(string(body), "full disk") {
			http.Error(w, "the disk is full", http.StatusInsufficientStorage)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *moveTaker) all() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.got, "\n")
}

// moveBash runs lines after the functions of the real script, on this computer: as no root, without the
// tools of a server, and without its pauses.
func moveBash(t *testing.T, url, lines string) *exec.Cmd {
	t.Helper()
	for _, tool := range []string{"bash", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	_, functions, ok := strings.Cut(moveScript(url, "Shop / production"), "\ntmp=$(mktemp")
	if !ok {
		t.Fatal("the script begins otherwise")
	}
	file := filepath.Join(t.TempDir(), "move.sh")
	script := "set -u -o pipefail\nurl='" + url + "'\npiece=1\ntmp=$(mktemp" + functions + "\nsleep() { :; }\ndd() { [ -e \"$tmp/read\" ] && : >\"$tmp/piece\" || cat >\"$tmp/piece\"; : >\"$tmp/read\"; }\n" + lines
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", file)
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "no_proxy=127.0.0.1")
	return cmd
}

// A connection that breaks costs a request and not the copy: curl itself does not try those again.
func TestMoveScriptTriesAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		breaks, busy int
		data         string
		sent         bool
		says         string
	}{
		"whole":                {0, 0, "a dump", true, "sent"},
		"it breaks":            {3, 0, "a dump", true, "sent"},
		"a proxy alone":        {0, 3, "a dump", true, "sent"},
		"it never comes back":  {1000, 0, "a dump", false, "failed: curl:"},
		"refused for a reason": {0, 0, "full disk", false, "failed: the disk is full"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMoveTaker(t)
			m.breaks, m.busy = tc.breaks, tc.busy
			out, err := moveBash(t, m.URL, "begin svm_x db\nprintf '"+tc.data+"' | send\nend $?\nfinish\n").CombinedOutput()
			if (err == nil) != tc.sent || !strings.Contains(string(out), tc.says) {
				t.Errorf("%v %s", err, out)
			}
			pieces := strings.Count(m.all(), "/data/0 Bearer svm_x "+tc.data)
			if tc.breaks < 1000 && pieces != 1 {
				t.Errorf("%d times a piece: %s", pieces, m.all())
			}
			if tc.sent != strings.Contains(m.all(), "/done Bearer svm_x pieces\t") {
				t.Errorf("the report: %s", m.all())
			}
		})
	}
	// Also the report alone, without which nothing would be put in place.
	m := newMoveTaker(t)
	out, err := moveBash(t, m.URL, "begin svm_x db\nprintf 'warn\\tone stays\\n' >\"$tmp/report\"\nend 0\nfinish\n").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "  one stays") || !strings.HasPrefix(m.all(), "/done") {
		t.Errorf("%v %s: %s", err, out, m.all())
	}
}

// A command that is broken off says so, for the item under way only, and leaves nothing behind.
func TestMoveScriptBrokenOff(t *testing.T) {
	t.Parallel()
	// Tests that a script started with & ignore SIGINT, and bash cannot trap what it was started without.
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT)
	t.Cleanup(func() { signal.Stop(c) })
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			m := newMoveTaker(t)
			cmd := moveBash(t, m.URL, "begin svm_a one\nend 0\nbegin svm_b two\ncall 1 \"$url/ready\"\ncommand sleep 30 | cat\nend 0\nfinish\n")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for i := 0; !strings.Contains(m.all(), "/ready"); i++ {
				if i > 200 {
					t.Fatal("the second one did not begin")
				}
				time.Sleep(50 * time.Millisecond)
			}
			// The group that this test has just made, as a terminal does.
			if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 128+int(sig) {
				t.Errorf("it ended with %v", err)
			}
			if all := m.all(); !strings.HasSuffix(all, "/done Bearer svm_b failed\tThe command was stopped\n") || strings.Count(all, "/done") != 2 {
				t.Errorf("told: %s", all)
			}
			for _, env := range cmd.Env {
				if dir, ok := strings.CutPrefix(env, "TMPDIR="); ok && dir != os.Getenv("TMPDIR") {
					if left, _ := os.ReadDir(dir); len(left) > 0 {
						t.Errorf("it leaves %v", left)
					}
				}
			}
		})
	}
}
