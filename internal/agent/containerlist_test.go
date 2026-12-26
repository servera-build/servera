package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The list is asked for once and then again only when Docker tells of a change, or cannot be heard.
func TestContainerListAsksAfterAChange(t *testing.T) {
	var lists atomic.Int32
	var state atomic.Value
	state.Store("running")
	events, listening, cut := make(chan string), make(chan string, 4), make(chan struct{}, 1)
	during := func() {}
	cli := answeringDocker(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/events") {
			lists.Add(1)
			body := fmt.Sprintf(`[{"Id":"a","Names":["/srv-web"],"State":%q,"Labels":{%q:"true",%q:"workload"}},{"Id":"b","Names":["/servera-edge"],"State":"running"},{"Id":"c","Names":["/old"],"State":"exited"}]`, state.Load(), LabelManaged, LabelKind)
			during()
			_, _ = io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		listening <- r.URL.RawQuery
		for {
			select {
			case e := <-events:
				_, _ = fmt.Fprintf(w, `{"Type":"container","Action":%q}`+"\n", e)
				w.(http.Flusher).Flush()
			case <-cut:
				return
			case <-r.Context().Done():
				return
			}
		}
	})
	l := newContainerList(cli, slog.New(slog.DiscardHandler))
	want := func(when string, asked int32) {
		t.Helper()
		if _, err := l.all(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := lists.Load(); got != asked {
			t.Fatalf("%s: Docker was asked %d times, want %d", when, got, asked)
		}
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	want("not listening", 1)
	want("not listening", 2)

	go l.watch(t.Context())
	if q := <-listening; !strings.Contains(q, "since=") || !strings.Contains(q, "die") || strings.Contains(q, "exec") {
		t.Errorf("asked for the events %s", q)
	}
	until("never listens", l.watched.Load)
	want("the first look since it listens", 3)
	want("nothing happened", 3)

	seen := l.changes.Load()
	state.Store("exited")
	events <- "die"
	until("the event did not arrive", func() bool { return l.changes.Load() > seen })
	want("a container ended", 4)
	if run, _ := l.running(t.Context()); len(run) != 1 || run[0].ID != "b" {
		t.Errorf("running: %+v, want only the edge", run)
	}
	want("nothing happened since", 4)

	// A change while Docker answers may not be in that answer.
	during = l.changed
	l.changed()
	want("a change during the answer", 5)
	during = func() {}
	want("asked again after it", 6)
	want("nothing happened since", 6)

	l.at = time.Now().Add(-containerListAge)
	want("an old list", 7)

	cut <- struct{}{}
	until("a cut stream goes unnoticed", func() bool { return !l.watched.Load() })
	want("the stream is cut", 8)
	want("the stream is cut", 9)
}

// Those who look at the same time share one answer, and one who gives up does not wait for the others.
func TestContainerListIsShared(t *testing.T) {
	var lists atomic.Int32
	answer := make(chan struct{})
	l := newContainerList(answeringDocker(t, func(w http.ResponseWriter, _ *http.Request) {
		lists.Add(1)
		<-answer
		_, _ = io.WriteString(w, `[]`)
	}), slog.New(slog.DiscardHandler))
	l.watched.Store(true)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := l.all(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	for lists.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.all(ctx); err == nil {
		t.Error("one who gave up got an answer")
	}
	close(answer)
	wg.Wait()
	if got := lists.Load(); got != 1 {
		t.Errorf("Docker was asked %d times, want once", got)
	}
}
