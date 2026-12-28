package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// Volume backups (ADR 0035): a helper container from the agent's own image mounts the volume and
// runs the archiver (or the extractor); the archive streams through the agent like a database dump.

// labelVolumeWork is on the helper: what it does and which containers wait for it (volumeWork). The helper
// outlives an agent that is stopped or killed, and a power cut, and tells the next one what to set going
// again. It is removed once that is done.
const labelVolumeWork = "dev.servera.volume-work"

type volumeWork struct {
	Volume string   `json:"volume"`
	Paused []string `json:"paused,omitempty"`
	// Restore: what the volume holds is exchanged.
	Restore bool `json:"restore,omitempty"`
	// Stopped are a restore's, with the restart policy to give back.
	Stopped map[string]container.RestartPolicy `json:"stopped,omitempty"`
}

// volumeLock keeps a volume to one backup or restore at a time.
func (r *Runtime) volumeLock(volume string) *sync.Mutex {
	mu, _ := r.volumeLocks.LoadOrStore(volume, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// restores says whether what a volume holds is being exchanged: nothing starts on it meanwhile.
func (r *Runtime) restores(volume string) bool {
	_, yes := r.restoring.Load(volume)
	return yes
}

// volumeHelper starts a container that mounts the volume at /data and waits, for commands run in it. done
// ends the work, as it then stands.
func (r *Runtime) volumeHelper(ctx context.Context, image string, work *volumeWork) (id string, done func(), err error) {
	if err := r.ensureImage(ctx, image); err != nil {
		return "", nil, err
	}
	name := "srv-volbak-" + strings.TrimPrefix(work.Volume, "servera-vol-")
	label, err := json.Marshal(work)
	if err != nil {
		return "", nil, err
	}
	_, _ = r.docker.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true})
	created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:  name,
		Image: image,
		Config: &container.Config{
			Entrypoint: []string{"sh", "-c", "trap 'exit 0' TERM; while :; do sleep 1; done"},
			Labels:     map[string]string{LabelManaged: "true", LabelKind: "exec", labelVolumeWork: string(label)},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			Mounts:      []mount.Mount{{Type: mount.TypeVolume, Source: work.Volume, Target: "/data", ReadOnly: !work.Restore}},
		},
	})
	if err != nil {
		return "", nil, err
	}
	if _, err := r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		_, _ = r.docker.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
		return "", nil, err
	}
	// A command in it does not end with the request, and the app would wait for one nobody hears of.
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(killed)
		_, _ = r.docker.ContainerKill(context.Background(), created.ID, client.ContainerKillOptions{Signal: "SIGKILL"})
	})
	return created.ID, sync.OnceFunc(func() {
		if !stop() {
			<-killed
		}
		ectx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := r.endVolumeWork(ectx, created.ID, *work); err != nil {
			r.log.Error("end a volume's backup or restore; trying again", "volume", work.Volume, "err", err)
		}
	}), nil
}

// volumeUsers are the running workload containers that mount a volume.
func (r *Runtime) volumeUsers(ctx context.Context, volume string) ([]container.Summary, error) {
	list, err := r.docker.ContainerList(ctx, client.ContainerListOptions{
		Filters: client.Filters{}.Add("volume", volume).Add("label", LabelManaged+"=true").Add("label", LabelKind+"=workload"),
	})
	return list.Items, err
}

// VolumeBackup archives a volume, pausing the containers that use it when asked.
func (r *Runtime) VolumeBackup(ctx context.Context, backupDir, image string, req protocol.VolumeBackupRequest) (*protocol.VolumeBackupResult, error) {
	mu := r.volumeLock(req.Volume)
	mu.Lock()
	unlock := sync.OnceFunc(mu.Unlock)
	defer unlock()
	// The helper made below takes the place of one that may still say what waits for it.
	if err := r.resumeVolumeWork(ctx, req.Volume); err != nil {
		return nil, err
	}
	work := volumeWork{Volume: req.Volume}
	var pause []string
	if req.Pause {
		users, err := r.volumeUsers(ctx, req.Volume)
		if err != nil {
			return nil, err
		}
		for _, c := range users {
			switch {
			case c.State != container.StatePaused:
				pause = append(pause, c.ID)
			case len(c.Names) > 0 && r.gw.state(strings.TrimPrefix(c.Names[0], "/")) != "":
				continue // a function's idle instance: its gateway wakes it
			}
			// One that is paused already was left so by an agent that kept no record of it.
			work.Paused = append(work.Paused, c.ID)
		}
	}
	helper, done, err := r.volumeHelper(ctx, image, &work)
	if err != nil {
		return nil, err
	}
	defer done() // whatever happens to the copy, even if the request is cancelled
	for _, id := range pause {
		if _, err := r.docker.ContainerPause(ctx, id, client.ContainerPauseOptions{}); err != nil {
			return nil, fmt.Errorf("pause the app for the copy: %w", err)
		}
	}
	var stderr strings.Builder
	res, err := writeBackupFile(backupDir, req.Target, func(w io.Writer) error {
		code, err := r.execIn(ctx, helper, []string{"servera-agent", "volume-archive", "--dir", "/data"}, nil, w, &stderr)
		if err == nil && code != 0 {
			err = fmt.Errorf("the archiver exited with code %d: %s", code, strings.TrimSpace(stderr.String()))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	sum, err := parseArchiveSummary(stderr.String())
	if err != nil {
		return nil, err
	}
	out := &protocol.VolumeBackupResult{BackupResult: *res, Files: sum.Files, Changed: sum.Changed, Skipped: sum.Skipped}
	done() // neither the app nor a restore waits for the upload
	unlock()
	if req.Offsite != nil && req.OffsiteKey != "" {
		if err := uploadBackupFile(ctx, backupDir, req.Target, req.OffsiteKey, *req.Offsite); err != nil {
			out.OffsiteError = err.Error()
		}
	}
	return out, nil
}

// VolumeRestore verifies a backup and that there is room for it beside what the volume holds, stops the
// containers using the volume, replaces its contents and starts them again.
func (r *Runtime) VolumeRestore(ctx context.Context, backupDir, image string, req protocol.VolumeRestoreRequest) error {
	file, cleanup, err := localOrOffsite(ctx, backupDir, req.Location, req.SHA256, req.Offsite)
	if err != nil {
		return err
	}
	defer cleanup()
	need, err := archiveNeeds(file)
	if err != nil {
		return fmt.Errorf("the backup cannot be read: %w", err)
	}
	mu := r.volumeLock(req.Volume)
	mu.Lock()
	defer mu.Unlock()
	if err := r.resumeVolumeWork(ctx, req.Volume); err != nil { // as in VolumeBackup
		return err
	}
	// Before the look at what runs on it: another service of a shared volume may be deployed right now.
	r.restoring.Store(req.Volume, true)
	begun := false
	defer func() {
		if !begun { // from then on done says when it is over
			r.restoring.Delete(req.Volume)
		}
	}()
	users, err := r.volumeUsers(ctx, req.Volume)
	if err != nil {
		return err
	}
	work := volumeWork{Volume: req.Volume, Restore: true, Stopped: map[string]container.RestartPolicy{}}
	for _, c := range users {
		insp, err := r.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		var policy container.RestartPolicy
		if insp.Container.HostConfig != nil {
			policy = insp.Container.HostConfig.RestartPolicy
		}
		work.Stopped[c.ID] = policy
	}
	helper, done, err := r.volumeHelper(ctx, image, &work)
	if err != nil {
		return err
	}
	begun = true
	defer done() // the app starts again however the restore ends: one that fails leaves what was there
	var room, stderr strings.Builder
	if code, err := r.execIn(ctx, helper, []string{"sh", "-c", "rm -rf /data/" + restoreDir + "/new; df -Pk /data"}, nil, &room, &stderr); err != nil {
		return err
	} else if free, ok := dfFree(room.String()); code == 0 && ok && free < need {
		return fmt.Errorf("the backup needs %s and the server's disk has %s free: what the volume holds stays until the backup is whole. Free up space on the server, then restore again",
			words.Bytes(float64(need)), words.Bytes(float64(free)))
	}
	timeout := 30
	for id := range work.Stopped {
		// Without its restart policy: after a power cut Docker would start it before the agent is there,
		// on data that is half exchanged.
		if _, err := r.docker.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: container.RestartPolicyDisabled}}); err != nil {
			return fmt.Errorf("stop the app for the restore: %w", err)
		}
		if _, err := r.docker.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
			return fmt.Errorf("stop the app for the restore: %w", err)
		}
	}
	// One whose start was under way already is made anew after the restore, as any that is missing.
	if users, err = r.volumeUsers(ctx, req.Volume); err != nil {
		return err
	}
	for _, c := range users {
		if err := r.removeContainer(ctx, c.ID, timeout); err != nil {
			return fmt.Errorf("stop the app for the restore: %w", err)
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	stderr.Reset()
	code, err := r.execIn(ctx, helper, []string{"servera-agent", "volume-extract", "--dir", "/data"}, f, io.Discard, &stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("restore: " + strings.TrimSpace(stderr.String()))
	}
	work.Restore = false // all of it is there: only the app is left to start
	return nil
}

// startRestored starts what a restore stopped, with the restart policy it had.
func (r *Runtime) startRestored(ctx context.Context, work volumeWork) error {
	var errs []error
	for id, policy := range work.Stopped {
		insp, err := r.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err == nil {
			_, err = r.docker.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{RestartPolicy: &policy})
		}
		if err == nil {
			w := protocol.Workload{Name: id}
			if insp.Container.NetworkSettings != nil {
				for name, ep := range insp.Container.NetworkSettings.Networks {
					if w.Network = name; ep != nil {
						w.Aliases = ep.Aliases
					}
				}
			}
			err = r.startStopped(ctx, id, w)
		}
		if err != nil && !noContainer(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// noContainer says that a container is gone: replaced or deleted since, so nothing waits for it.
func noContainer(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such container")
}

// resumeVolumeWork ends the backups and restores that nobody is at any more, because their agent was stopped
// or Docker did not answer, and sets going what was paused or stopped for them. volume is one that the caller
// has the lock of, or "" for all that are free. What does not succeed stays on record for the next pass.
func (r *Runtime) resumeVolumeWork(ctx context.Context, volume string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	list, err := r.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", labelVolumeWork)})
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list.Items {
		var work volumeWork
		if json.Unmarshal([]byte(c.Labels[labelVolumeWork]), &work) != nil || volume != "" && work.Volume != volume {
			continue
		}
		if err := r.resumeOne(ctx, c.ID, work, volume != ""); err != nil {
			errs = append(errs, fmt.Errorf("end the backup or restore that was broken off: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) resumeOne(ctx context.Context, helper string, work volumeWork, locked bool) error {
	if !locked {
		mu := r.volumeLock(work.Volume)
		if !mu.TryLock() {
			return nil // at work
		}
		defer mu.Unlock()
		// It may have ended since it was listed.
		if _, err := r.docker.ContainerInspect(ctx, helper, client.ContainerInspectOptions{}); noContainer(err) {
			return nil
		}
	}
	r.log.Warn("ending a volume's backup or restore that was broken off", "volume", work.Volume, "paused", len(work.Paused), "stopped", len(work.Stopped))
	return r.endVolumeWork(ctx, helper, work)
}

// endVolumeWork sets going what waits for a volume's backup or restore, after a restore once the volume holds
// all of the old data or all of the new, and removes the helper that says so.
func (r *Runtime) endVolumeWork(ctx context.Context, helper string, work volumeWork) error {
	for _, id := range work.Paused {
		insp, err := r.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err == nil && insp.Container.State != nil && insp.Container.State.Paused {
			_, err = r.docker.ContainerUnpause(ctx, id, client.ContainerUnpauseOptions{})
		}
		if err != nil && !noContainer(err) {
			return err
		}
	}
	if work.Restore {
		r.restoring.Store(work.Volume, true) // also after an error: nothing starts on data half exchanged
		if err := r.settleVolume(ctx, helper, work); err != nil {
			return err
		}
	}
	r.restoring.Delete(work.Volume)
	if err := r.startRestored(ctx, work); err != nil {
		return err
	}
	_, err := r.docker.ContainerRemove(ctx, helper, client.ContainerRemoveOptions{Force: true})
	return err
}

// settleVolume ends the exchange of a volume's contents that was broken off (settleRestore), in the
// helper that began it.
func (r *Runtime) settleVolume(ctx context.Context, helper string, work volumeWork) error {
	// Stopped first: an extraction may go on in it without us. A power cut stopped it already.
	now, timeout := 0, 30
	if _, err := r.docker.ContainerStop(ctx, helper, client.ContainerStopOptions{Timeout: &now}); err != nil {
		return err
	}
	if _, err := r.docker.ContainerStart(ctx, helper, client.ContainerStartOptions{}); err != nil {
		return err
	}
	var stderr strings.Builder
	if code, err := r.execIn(ctx, helper, []string{"test", "-e", "/data/" + restoreDir}, nil, io.Discard, &stderr); err != nil || code == 1 {
		return err // nothing was begun, or all of it was done
	}
	for id := range work.Stopped {
		// Someone may have started it since.
		if _, err := r.docker.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout}); err != nil && !noContainer(err) {
			return err
		}
	}
	code, err := r.execIn(ctx, helper, []string{"servera-agent", "volume-settle", "--dir", "/data"}, nil, io.Discard, &stderr)
	if err == nil && code != 0 {
		err = errors.New(strings.TrimSpace(stderr.String()))
	}
	return err
}

// dfFree reads the free space out of what df -Pk wrote about one directory.
func dfFree(out string) (int64, bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(lines) < 2 || len(f) < 4 {
		return 0, false
	}
	kb, err := strconv.ParseInt(f[3], 10, 64)
	return kb << 10, err == nil
}
