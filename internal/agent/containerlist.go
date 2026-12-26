package agent

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// containerListAge is how old the kept list may get without a word from Docker, should one be missed.
const containerListAge = time.Minute

// containerList keeps Docker's list of the server's containers for those who look every few seconds: the
// status, the meter and the log shipper. A list costs Docker several milliseconds of processor time for each
// container (it looks its image up in containerd), and more than half of what an idle server used was
// lists that said the same (#285). Docker is asked again once it has told of a change. While it cannot be
// listened to, every look asks it, as before.
//
// Reconciling asks Docker itself: it acts on what it reads.
type containerList struct {
	docker *client.Client
	log    *slog.Logger

	watched atomic.Bool
	changes atomic.Uint64 // counted before a list is asked for, so a change during it is not missed

	turn chan struct{} // held by the one who reads or asks; what follows is theirs
	kept []container.Summary
	at   time.Time
	of   uint64 // changes when kept was asked for
}

func newContainerList(docker *client.Client, log *slog.Logger) *containerList {
	return &containerList{docker: docker, log: log, turn: make(chan struct{}, 1)}
}

// changed makes the next look ask Docker.
func (l *containerList) changed() { l.changes.Add(1) }

// all returns every container, stopped ones too. It is shared: callers do not change it.
func (l *containerList) all(ctx context.Context) ([]container.Summary, error) {
	select {
	case l.turn <- struct{}{}:
		defer func() { <-l.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	now := l.changes.Load()
	if l.watched.Load() && !l.at.IsZero() && l.of == now && time.Since(l.at) < containerListAge {
		return l.kept, nil
	}
	res, err := l.docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	l.kept, l.at, l.of = res.Items, time.Now(), now
	return l.kept, nil
}

// running returns the containers that run, paused ones too, as Docker lists them when not asked for all.
func (l *containerList) running(ctx context.Context) ([]container.Summary, error) {
	all, err := l.all(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]container.Summary, 0, len(all))
	for _, c := range all {
		if c.State == container.StateRunning || c.State == container.StatePaused || c.State == container.StateRestarting {
			out = append(out, c)
		}
	}
	return out, nil
}

func isWorkload(c container.Summary) bool {
	return c.Labels[LabelManaged] == "true" && c.Labels[LabelKind] == "workload"
}

// watch listens to Docker until ctx ends. The commands of health checks are events too, many a minute:
// Docker is asked only for those that change the list.
func (l *containerList) watch(ctx context.Context) {
	filters := client.Filters{}.Add("type", "container")
	for _, e := range []string{"create", "start", "die", "stop", "destroy", "pause", "unpause", "rename", "restart", "update"} {
		filters = filters.Add("event", e)
	}
	for ctx.Err() == nil {
		sub, cancel := context.WithCancel(ctx)
		// Docker answers just before it listens: what happened in between is asked for as well.
		since := strconv.FormatInt(time.Now().Add(-2*time.Second).Unix(), 10)
		res := l.docker.Events(sub, client.EventsListOptions{Filters: filters, Since: since})
		l.changed()
		l.watched.Store(true)
		err := l.listen(ctx, res)
		l.watched.Store(false)
		cancel()
		if ctx.Err() != nil {
			return
		}
		l.log.Warn("watch containers", "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (l *containerList) listen(ctx context.Context, res client.EventsResult) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-res.Messages:
			l.changed()
		case err := <-res.Err:
			return err
		}
	}
}

// others returns the running containers that are no workload. An address holder uses next to nothing, and
// every service has one: they would hide the rest.
func (l *containerList) others(ctx context.Context) (others []container.Summary, alive map[string]bool, err error) {
	run, err := l.running(ctx)
	if err != nil {
		return nil, nil, err
	}
	alive = make(map[string]bool, len(run))
	for _, c := range run {
		alive[c.ID] = true
	}
	return slices.DeleteFunc(run, func(c container.Summary) bool {
		return c.Labels[LabelKind] == "workload" || c.Labels[LabelKind] == kindAddress || len(c.Names) == 0
	}), alive, nil
}
