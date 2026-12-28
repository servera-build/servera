package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/offsite"
	"github.com/servera-build/servera/internal/protocol"
)

// volumeDocker is a Docker with one app, web, and the helper of a backup or a restore. The archive and
// the extraction go on until the helper is killed.
type volumeDocker struct {
	mu       sync.Mutex
	web      string // its state
	policy   string
	worker   string // of a second app on the volume; "" when there is none
	late     bool   // the worker's start is under way as a restore begins
	helper   string // the label the helper was made with; "" when there is none
	half     bool   // a restore was cut half-way
	broken   bool   // and the disk does not let it end
	refuses  bool   // Docker makes no container
	cmd      string
	made     []string // containers of a deploy
	started  []string // and those of them that ran
	making   func()   // called as one is made
	archive  []byte   // what an archive writes to its end, as Docker frames it
	did      []string
	inStream chan struct{}
	streams  []net.Conn
}

func (f *volumeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // without the API's version
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	say := func(code int, body string) { w.WriteHeader(code); _, _ = io.WriteString(w, body) }
	switch {
	case path == "containers/json" && strings.Contains(r.URL.RawQuery, "volume-work"):
		if f.helper == "" {
			say(200, `[]`)
			return
		}
		labels, _ := json.Marshal(map[string]string{labelVolumeWork: f.helper})
		say(200, `[{"Id":"helper","Names":["/srv-volbak-x"],"State":"running","Labels":`+string(labels)+`}]`)
	case path == "containers/json":
		var list []string
		for name, state := range map[string]string{"web": f.web, "worker": f.worker} {
			if state == "" || strings.Contains(r.URL.RawQuery, "servera-vol-x") && state == "exited" { // the running ones
				continue
			}
			list = append(list, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"State":%q,"Labels":{"dev.servera.config-hash":"h"},"Mounts":[{"Type":"volume","Name":"servera-vol-x"}]}`, name, name, state))
		}
		say(200, "["+strings.Join(list, ",")+"]")
	case path == "containers/create":
		if f.refuses {
			say(500, `{"message":"no space left on device"}`)
			return
		}
		var body struct{ Labels map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if name := r.URL.Query().Get("name"); !strings.HasPrefix(name, "srv-volbak-") {
			f.made = append(f.made, name)
			if f.making != nil {
				f.making()
			}
			say(201, `{"Id":"other"}`)
			return
		}
		f.helper = body.Labels[labelVolumeWork]
		if f.late {
			f.worker = "running"
		}
		say(201, `{"Id":"helper"}`)
	case path == "containers/worker/stop":
		f.worker = "exited"
		say(204, "")
	case path == "containers/worker/start" || path == "containers/worker/unpause":
		f.worker = "running"
		say(204, "")
	case path == "containers/worker/pause":
		f.worker = "paused"
		say(204, "")
	case path == "containers/worker/json":
		say(200, fmt.Sprintf(`{"Id":"worker","HostConfig":{"RestartPolicy":{"Name":"always"}},"State":{"Status":%q,"Running":%t,"Paused":%t}}`, f.worker, f.worker != "exited", f.worker == "paused"))
	case r.Method == http.MethodDelete && path == "containers/worker":
		f.worker = ""
		say(204, "")
	case path == "containers/other/start":
		f.started = append(f.started, f.made[len(f.made)-1])
		say(204, "")
	case r.Method == http.MethodDelete && path == "containers/other":
		say(204, "")
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "containers/"):
		f.helper = ""
		say(204, "")
	case path == "containers/web/pause":
		if f.web == "paused" {
			say(409, `{"message":"Container web is already paused"}`)
			return
		}
		f.web = "paused"
		say(204, "")
	case path == "containers/web/unpause" || path == "containers/web/start":
		f.web = "running"
		did := "web " + strings.TrimPrefix(path, "containers/web/")
		if f.half {
			did += " on half the data"
		}
		f.did = append(f.did, did)
		say(204, "")
	case path == "containers/helper/kill":
		for _, c := range f.streams {
			_ = c.Close()
		}
		f.streams = nil
		say(204, "")
	case path == "containers/web/stop":
		f.web = "exited"
		say(204, "")
	case path == "containers/web/update":
		var body struct{ RestartPolicy struct{ Name string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.policy = body.RestartPolicy.Name
		say(200, `{}`)
	case path == "containers/helper/exec":
		var body struct{ Cmd []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.cmd = strings.Join(body.Cmd, " ")
		say(201, `{"Id":"ex"}`)
	case path == "exec/ex/start":
		_, _ = io.Copy(io.Discard, r.Body) // unread, closing it would be a reset
		c, _, _ := w.(http.Hijacker).Hijack()
		_, _ = io.WriteString(c, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\n")
		if strings.Contains(f.cmd, "volume-archive") && f.archive != nil {
			_, _ = c.Write(f.archive)
			_ = c.Close()
			return
		}
		if strings.Contains(f.cmd, "volume-archive") || strings.Contains(f.cmd, "volume-extract") {
			f.half = strings.Contains(f.cmd, "volume-extract")
			f.inStream <- struct{}{}
			f.streams = append(f.streams, c) // left open: it goes on
			return
		}
		_ = c.Close()
	case path == "exec/ex/json":
		code := 0
		switch {
		case strings.HasPrefix(f.cmd, "test -e") && !f.half, strings.Contains(f.cmd, "volume-settle") && f.broken:
			code = 1
		case strings.Contains(f.cmd, "volume-settle"):
			f.half = false
			f.did = append(f.did, "settled while web is "+f.web)
		}
		say(200, fmt.Sprintf(`{"ID":"ex","ExitCode":%d}`, code))
	case path == "containers/web/json":
		say(200, fmt.Sprintf(`{"Id":"web","HostConfig":{"RestartPolicy":{"Name":%q}},"State":{"Status":%q,"Running":%t,"Paused":%t,"StartedAt":"2026-03-01T08:00:00Z","FinishedAt":"2026-03-01T09:00:00Z"}}`,
			f.policy, f.web, f.web != "exited", f.web == "paused"))
	case path == "networks", path == "images/json":
		say(200, `[]`)
	default:
		say(200, `{}`)
	}
}

// An agent that ends while it copies or restores a volume, in whatever way, leaves the app paused or
// stopped. The next one sets it going again, and first ends the exchange of the data.
func TestVolumeWorkOfAnEarlierAgentEnds(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	plant(t, src, map[string]string{"f": "hello"})
	file, err := os.Create(filepath.Join(dir, "b.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VolumeArchiveMain(src, file, io.Discard); err != nil {
		t.Fatal(err)
	}
	file.Close()
	want := protocol.DesiredState{Workloads: []protocol.Workload{{Name: "web", Restart: "on-failure", ConfigHash: "h", Port: 80, WaitForPort: true,
		Mounts: []protocol.Mount{{Volume: "servera-vol-x", Path: "/data"}}}}}
	backup := func(ctx context.Context, r *Runtime) {
		_, _ = r.VolumeBackup(ctx, t.TempDir(), "img", protocol.VolumeBackupRequest{Volume: "servera-vol-x", Target: "a/b.tar.gz", Pause: true})
	}
	restore := func(ctx context.Context, r *Runtime) {
		_ = r.VolumeRestore(ctx, dir, "img", protocol.VolumeRestoreRequest{Volume: "servera-vol-x", Location: "b.tar.gz"})
	}
	began := func(t *testing.T, f *volumeDocker) {
		t.Helper()
		select {
		case <-f.inStream:
			time.Sleep(100 * time.Millisecond) // the agent has the stream: from here on its context ends nothing
		case <-time.After(10 * time.Second):
			t.Fatal("the copy never began")
		}
	}
	docker := func(t *testing.T) (*volumeDocker, func() *Runtime) {
		f := &volumeDocker{web: "running", policy: "on-failure", inStream: make(chan struct{}, 2)}
		srv := httptest.NewServer(f)
		return f, func() *Runtime {
			c, err := client.New(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithAPIVersion("1.44"))
			if err != nil {
				t.Fatal(err)
			}
			return NewRuntime(c, slog.New(slog.DiscardHandler), []string{"servera-edge", "servera-agent"})
		}
	}
	setup := func(t *testing.T, work func(context.Context, *Runtime), left string) (*volumeDocker, func() *Runtime) {
		f, agent := docker(t)
		// Never heard of again: what it had left to do when it ends does not happen.
		go work(t.Context(), agent())
		began(t, f)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.web != left {
			t.Fatalf("during the copy the app is %s, want %s", f.web, left)
		}
		return f, agent
	}
	ended := func(t *testing.T, f *volumeDocker) {
		t.Helper()
		for range 500 {
			f.mu.Lock()
			gone := f.helper == ""
			f.mu.Unlock()
			if gone {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("the helper is still there")
	}
	check := func(t *testing.T, f *volumeDocker, did ...string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.web != "running" || f.policy != "on-failure" || f.helper != "" || !slices.Equal(f.did, did) {
			t.Errorf("the app is %s with policy %s, the helper %q, after %q; want it running after %q", f.web, f.policy, f.helper, f.did, did)
		}
	}
	t.Run("backup", func(t *testing.T) {
		f, agent := setup(t, backup, "paused")
		// By itself, before the control plane has said anything.
		a := &Agent{runtime: agent(), log: slog.New(slog.DiscardHandler)}
		go a.reconcileLoop(t.Context())
		ended(t, f)
		check(t, f, "web unpause")
	})
	t.Run("restore", func(t *testing.T) {
		f, agent := setup(t, restore, "exited")
		if f.policy != "no" {
			t.Errorf("the restart policy is %s: Docker would start the app on half the data after a power cut", f.policy)
		}
		if err := agent().resumeVolumeWork(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		check(t, f, "settled while web is exited", "web start")
	})
	// Two services on one volume (ADR 0138): both wait for the copy, and both go on.
	for name, work := range map[string]func(context.Context, *Runtime){"backup": backup, "restore": restore} {
		t.Run(name+" of a shared volume", func(t *testing.T) {
			f, agent := docker(t)
			f.worker = "running"
			ctx, cancel := context.WithCancel(t.Context())
			go work(ctx, agent())
			began(t, f)
			f.mu.Lock()
			if want := map[string]string{"backup": "paused", "restore": "exited"}[name]; f.web != want || f.worker != want {
				t.Errorf("during the %s web is %s and the worker %s, want both %s", name, f.web, f.worker, want)
			}
			f.mu.Unlock()
			cancel()
			ended(t, f)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.web != "running" || f.worker != "running" {
				t.Errorf("after the %s web is %s and the worker %s", name, f.web, f.worker)
			}
		})
	}
	t.Run("restore while a second service starts", func(t *testing.T) {
		f, agent := docker(t)
		f.late = true
		r := agent()
		ctx, cancel := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { defer close(over); restore(ctx, r) }()
		began(t, f)
		f.mu.Lock()
		if f.web != "exited" || f.worker != "" {
			t.Errorf("web is %s and the worker %q while the data is exchanged", f.web, f.worker)
		}
		f.mu.Unlock()
		both := protocol.DesiredState{Workloads: []protocol.Workload{want.Workloads[0], {Name: "worker", ConfigHash: "h", Image: "img", Mounts: want.Workloads[0].Mounts}}}
		_ = r.Apply(t.Context(), both)
		if len(f.made) != 0 {
			t.Errorf("%q were made on data half exchanged", f.made)
		}
		cancel()
		<-over
		_ = r.Apply(t.Context(), both)
		if !slices.Equal(f.made, []string{"worker"}) {
			t.Errorf("made after the restore: %q", f.made)
		}
	})
	t.Run("restore that begins while an app is made", func(t *testing.T) {
		f, agent := docker(t)
		r := agent()
		f.making = func() { r.restoring.Store("servera-vol-x", true) }
		both := protocol.DesiredState{Workloads: []protocol.Workload{want.Workloads[0], {Name: "worker", ConfigHash: "h", Image: "img", Mounts: want.Workloads[0].Mounts}}}
		if err := r.Apply(t.Context(), both); err != nil {
			t.Errorf("it is no failure: %v", err)
		}
		if len(f.made) != 1 || len(f.started) != 0 || r.isRefused("worker") {
			t.Errorf("made %q, started %q on data half exchanged, refused: %t", f.made, f.started, r.isRefused("worker"))
		}
		f.making = nil
		r.restoring.Delete("servera-vol-x")
		if err := r.Apply(t.Context(), both); err != nil || !slices.Equal(f.started, []string{"worker"}) {
			t.Errorf("after the restore %q started, %v", f.started, err)
		}
	})
	t.Run("a volume in use is not sent", func(t *testing.T) {
		f, agent := docker(t)
		f.web, f.worker = "exited", "running"
		_, err := agent().VolumeSend(t.Context(), "img", protocol.VolumeSendRequest{Volume: "servera-vol-x"}, func(string, string) {})
		if err == nil || !strings.Contains(err.Error(), "worker still runs on the volume") || len(f.made) != 0 {
			t.Errorf("%v, after making %q", err, f.made)
		}
	})
	t.Run("restore without a helper", func(t *testing.T) {
		f, agent := docker(t)
		r := agent()
		f.refuses = true
		if err := r.VolumeRestore(t.Context(), dir, "img", protocol.VolumeRestoreRequest{Volume: "servera-vol-x", Location: "b.tar.gz"}); err == nil {
			t.Error("nothing said about it")
		}
		if r.restores("servera-vol-x") || f.web != "running" {
			t.Errorf("the app is %s, and nothing starts on its volume any more: %t", f.web, r.restores("servera-vol-x"))
		}
	})
	t.Run("restore on a disk that fails", func(t *testing.T) {
		f, agent := setup(t, restore, "exited")
		f.broken = true
		r := agent()
		always := protocol.DesiredState{Workloads: slices.Clone(want.Workloads)}
		always.Workloads[0].Restart = "always"
		if err := r.resumeVolumeWork(t.Context(), ""); err == nil {
			t.Error("nothing said about it")
		}
		if err := r.Apply(t.Context(), always); err != nil {
			t.Fatal(err)
		}
		if f.web != "exited" {
			t.Errorf("the app is %s on data half exchanged", f.web)
		}
		f.broken = false
		if err := r.resumeVolumeWork(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		check(t, f, "settled while web is exited", "web start")
	})
	t.Run("the next backup comes first", func(t *testing.T) {
		f, agent := setup(t, restore, "exited")
		go backup(t.Context(), agent())
		began(t, f)
		f.mu.Lock()
		defer f.mu.Unlock()
		if want := []string{"settled while web is exited", "web start"}; !slices.Equal(f.did, want) || f.web != "paused" {
			t.Errorf("the app is %s after %q, want paused after %q", f.web, f.did, want)
		}
	})
	t.Run("its own goes on", func(t *testing.T) {
		f, agent := docker(t)
		r := agent()
		go backup(t.Context(), r)
		began(t, f)
		if err := r.resumeVolumeWork(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if f.web != "paused" || f.helper == "" {
			t.Errorf("the app is %s and the helper %q: the agent broke off its own backup", f.web, f.helper)
		}
	})
	t.Run("restore for an app that is down", func(t *testing.T) {
		f, agent := docker(t)
		f.web = "exited"
		go restore(t.Context(), agent())
		began(t, f)
		if err := agent().resumeVolumeWork(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if want := []string{"settled while web is exited"}; !slices.Equal(f.did, want) || f.helper != "" || f.web != "exited" {
			t.Errorf("after %q the app is %s, want it down after %q", f.did, f.web, want)
		}
	})
	// The agent goes on, but nobody waits for the request any more.
	for name, work := range map[string]func(context.Context, *Runtime){"backup": backup, "restore": restore} {
		t.Run(name+" when Servera restarts", func(t *testing.T) {
			f, agent := docker(t)
			ctx, cancel := context.WithCancel(t.Context())
			go work(ctx, agent())
			began(t, f)
			cancel()
			ended(t, f)
			check(t, f, map[string][]string{"backup": {"web unpause"}, "restore": {"settled while web is exited", "web start"}}[name]...)
		})
	}
	t.Run("restore again while the first is at work", func(t *testing.T) {
		f, agent := docker(t)
		r := agent()
		ctx, cancel := context.WithCancel(t.Context())
		go restore(ctx, r)
		began(t, f)
		go restore(t.Context(), r)
		time.Sleep(200 * time.Millisecond)
		f.mu.Lock()
		if len(f.inStream) != 0 || len(f.did) != 0 {
			t.Errorf("a second one began beside the first, after %q", f.did)
		}
		f.mu.Unlock()
		cancel()
		began(t, f)
		f.mu.Lock()
		defer f.mu.Unlock()
		if want := []string{"settled while web is exited", "web start"}; !slices.Equal(f.did, want) || f.web != "exited" {
			t.Errorf("the app is %s after %q, want exited after %q", f.web, f.did, want)
		}
	})
	t.Run("what its own could not end", func(t *testing.T) {
		f, agent := docker(t)
		f.broken = true
		r := agent()
		ctx, cancel := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { defer close(over); restore(ctx, r) }()
		began(t, f)
		cancel()
		<-over
		if f.web != "exited" || f.helper == "" {
			t.Fatalf("the app is %s on data half exchanged, the helper %q", f.web, f.helper)
		}
		// A deploy meanwhile does not start on it either.
		newer := protocol.DesiredState{Workloads: []protocol.Workload{{Name: "web", Restart: "always", ConfigHash: "h", Mounts: want.Workloads[0].Mounts},
			{Name: "web-2", ConfigHash: "h2", Image: "img", Mounts: want.Workloads[0].Mounts}}}
		if err := r.Apply(t.Context(), newer); err != nil {
			t.Fatal(err)
		}
		if f.web != "exited" || len(f.made) != 0 {
			t.Errorf("the app is %s and %q were made on data half exchanged", f.web, f.made)
		}
		f.broken = false
		if err := r.resumeVolumeWork(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		check(t, f, "settled while web is exited", "web start")
		_ = r.Apply(t.Context(), newer)
		if !slices.Equal(f.made, []string{"web-2"}) {
			t.Errorf("made after the restore: %q", f.made)
		}
	})
	t.Run("the upload of a backup is not waited for", func(t *testing.T) {
		f, agent := docker(t)
		var out, sum bytes.Buffer
		if err := VolumeArchiveMain(src, &out, &sum); err != nil {
			t.Fatal(err)
		}
		for stream, b := range [][]byte{1: out.Bytes(), 2: sum.Bytes()} {
			if stream > 0 {
				f.archive = append(binary.BigEndian.AppendUint32(append(f.archive, byte(stream), 0, 0, 0), uint32(len(b))), b...)
			}
		}
		r := agent()
		during := make(chan string, 99)
		away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			free := r.volumeLock("servera-vol-x").TryLock()
			if free {
				r.volumeLock("servera-vol-x").Unlock()
			}
			during <- fmt.Sprintf("%s, the volume free: %t", f.web, free)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer away.Close()
		key, _ := age.GenerateX25519Identity()
		res, err := r.VolumeBackup(t.Context(), t.TempDir(), "img", protocol.VolumeBackupRequest{Volume: "servera-vol-x", Target: "a/b.tar.gz", Pause: true, OffsiteKey: "k",
			Offsite: &offsite.Target{Type: "s3", S3: &offsite.S3Config{Insecure: true, PathStyle: true, Endpoint: away.Listener.Addr().String(), Region: "r", Bucket: "backups", AccessKey: "a", SecretKey: "s"}, Recipient: key.Recipient().String()}})
		if err != nil || res.OffsiteError == "" || len(during) == 0 {
			t.Fatalf("%+v, %v, with %d requests of the upload", res, err, len(during))
		}
		if got := <-during; got != "running, the volume free: true" {
			t.Errorf("the app is %s during the upload", got)
		}
		check(t, f, "web unpause")
	})
	t.Run("backup of an app an older agent left paused", func(t *testing.T) {
		f, agent := docker(t)
		f.web = "paused"
		ctx, cancel := context.WithCancel(t.Context())
		go backup(ctx, agent())
		began(t, f)
		cancel()
		ended(t, f)
		check(t, f, "web unpause")
	})
}

// A restore that is undone and cut off while it clears up does not take the old data's place with what
// is left of the new.
func TestSettleRestoreUndoneTwice(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	dir := t.TempDir()
	before := map[string]string{"a.db": "old", "locked/b": "old"}
	plant(t, dir, before)
	plant(t, filepath.Join(dir, restoreDir, "whole"), map[string]string{"a.db": "new", "fixed/c": "new"})
	was := tree(t, dir)
	maps.DeleteFunc(was, func(name, _ string) bool { return strings.HasPrefix(name, restoreDir) })
	locked, fixed := filepath.Join(dir, "locked"), filepath.Join(dir, restoreDir, "whole", "fixed")
	for _, p := range []string{locked, fixed} { // one cannot be moved, the other not be deleted
		if err := os.Chmod(p, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error { return os.Chmod(p, 0o700) })
	})
	if err := settleRestore(dir); err == nil {
		t.Fatal("exchanged what cannot be moved")
	}
	_, _ = os.Chmod(locked, 0o700), os.Chmod(fixed, 0o700)
	_ = settleRestore(dir)
	got := tree(t, dir)
	maps.DeleteFunc(got, func(name, _ string) bool { return strings.HasPrefix(name, restoreDir) })
	if !maps.Equal(got, was) {
		t.Errorf("the volume holds %v, want %v", got, was)
	}
}
