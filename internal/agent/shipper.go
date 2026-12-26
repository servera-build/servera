package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// Log shipping (ADR 0020): every workload container's output goes to the control plane as it
// is written, so logs outlive containers and can be searched across an environment.

const (
	shipBufferMax = 50_000   // lines kept while the control plane is unreachable
	shipLineMax   = 16 << 10 // longer lines are cut
	shipBatchMax  = 500      // lines per message
)

type logShipper struct {
	docker  *client.Client
	list    *containerList
	log     *slog.Logger
	cursors string // file of the last shipped timestamp per container

	mu        sync.Mutex
	buf       []protocol.ShippedLog
	following map[string]bool
	last      map[string]time.Time // container id → last shipped line's time
	wake      chan struct{}
}

func newLogShipper(docker *client.Client, list *containerList, dataDir string, log *slog.Logger) *logShipper {
	s := &logShipper{docker: docker, list: list, log: log, cursors: filepath.Join(dataDir, "log-cursors.json"),
		following: map[string]bool{}, last: map[string]time.Time{}, wake: make(chan struct{}, 1)}
	if raw, err := os.ReadFile(s.cursors); err == nil {
		_ = json.Unmarshal(raw, &s.last)
	}
	return s
}

// Run follows new containers as they appear until ctx ends.
func (s *logShipper) Run(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	save := time.NewTicker(10 * time.Second)
	defer save.Stop()
	for {
		s.discover(ctx)
		select {
		case <-ctx.Done():
			s.saveCursors()
			return
		case <-tick.C:
		case <-save.C:
			s.saveCursors()
		}
	}
}

func (s *logShipper) discover(ctx context.Context) {
	running, err := s.list.running(ctx)
	if err != nil {
		return
	}
	alive := map[string]bool{}
	for _, c := range running {
		if !isWorkload(c) {
			continue
		}
		alive[c.ID] = true
		s.mu.Lock()
		busy := s.following[c.ID]
		if !busy {
			s.following[c.ID] = true
		}
		s.mu.Unlock()
		if busy {
			continue
		}
		meta := protocol.ShippedLog{
			ServiceID:     c.Labels[LabelService],
			EnvironmentID: c.Labels[LabelEnvironment],
			DeploymentID:  c.Labels[LabelDeployment],
			Replica:       strings.TrimPrefix(firstName(c.Names), "/"),
		}
		go s.follow(ctx, c.ID, meta)
	}
	// Forget the cursors of containers that are gone.
	s.mu.Lock()
	for id := range s.last {
		if !alive[id] && !s.following[id] {
			delete(s.last, id)
		}
	}
	s.mu.Unlock()
}

func firstName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// follow ships one container's output from where it stopped last time until the container
// stops.
func (s *logShipper) follow(ctx context.Context, id string, meta protocol.ShippedLog) {
	defer func() {
		s.mu.Lock()
		delete(s.following, id)
		s.mu.Unlock()
	}()
	s.mu.Lock()
	since := s.last[id]
	s.mu.Unlock()
	opts := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Follow: true}
	if !since.IsZero() {
		// Docker's since is inclusive; one nanosecond later skips the line already shipped.
		opts.Since = formatDockerSince(since)
	}
	rc, err := s.docker.ContainerLogs(ctx, id, opts)
	if err != nil {
		return
	}
	defer rc.Close()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(outW, errW, rc)
		outW.CloseWithError(err)
		errW.CloseWithError(err)
	}()
	var wg sync.WaitGroup
	pump := func(rd io.Reader, stream string) {
		defer wg.Done()
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 64*1024), 4<<20)
		for sc.Scan() {
			ts, line := splitTimestamp(sc.Text())
			line = truncateUTF8(line, shipLineMax)
			l := meta
			l.TS, l.Stream, l.Line = ts, stream, line
			s.add(id, l)
		}
	}
	wg.Add(2)
	go pump(outR, "stdout")
	go pump(errR, "stderr")
	wg.Wait()
}

// formatDockerSince formats the Docker `since` timestamp one nanosecond past the last shipped
// line, zero-padding nanoseconds so Docker does not misread e.g. 500ns as 500ms.
func formatDockerSince(since time.Time) string {
	t := since.Add(time.Nanosecond)
	return fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond())
}

// truncateUTF8 shortens s to at most maxBytes without splitting a multi-byte UTF-8 sequence,
// and strips invalid UTF-8 bytes so Postgres COPY never rejects a whole log batch.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) > maxBytes {
		n := maxBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + "…"
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return s
}

func (s *logShipper) add(container string, l protocol.ShippedLog) {
	s.mu.Lock()
	s.buf = append(s.buf, l)
	if len(s.buf) > shipBufferMax {
		s.buf = s.buf[len(s.buf)-shipBufferMax:]
	}
	if l.TS.After(s.last[container]) {
		s.last[container] = l.TS
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// take returns up to n buffered lines, oldest first.
func (s *logShipper) take(n int) []protocol.ShippedLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) == 0 {
		return nil
	}
	n = min(n, len(s.buf))
	out := append([]protocol.ShippedLog(nil), s.buf[:n]...)
	if n == len(s.buf) {
		s.buf = nil
	} else {
		s.buf = s.buf[n:]
	}
	return out
}

// requeue puts back lines a send could not deliver.
func (s *logShipper) requeue(lines []protocol.ShippedLog) {
	s.mu.Lock()
	s.buf = append(lines, s.buf...)
	if len(s.buf) > shipBufferMax {
		s.buf = s.buf[len(s.buf)-shipBufferMax:]
	}
	s.mu.Unlock()
}

// Send delivers buffered lines through send until ctx ends or a send fails (the connection
// dropped; the lines wait for the next one).
func (s *logShipper) Send(ctx context.Context, send func([]protocol.ShippedLog) error) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		for {
			batch := s.take(shipBatchMax)
			if len(batch) == 0 {
				break
			}
			if err := send(batch); err != nil {
				s.requeue(batch)
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
			// Gather a little more before the next message.
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func (s *logShipper) saveCursors() {
	s.mu.Lock()
	raw, err := json.Marshal(s.last)
	s.mu.Unlock()
	if err != nil {
		return
	}
	tmp := s.cursors + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, s.cursors)
	}
}
