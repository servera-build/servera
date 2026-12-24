package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/distribution/reference"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/offsite"
	"github.com/servera-build/servera/internal/protocol"
)

// ---- logs ---------------------------------------------------------------------------

// StreamLogs sends the runtime logs of all containers of a deployment.
func (r *Runtime) StreamLogs(ctx context.Context, req protocol.LogsRequest, send func(protocol.LogLine)) error {
	res, err := r.docker.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: client.Filters{}.Add("label", LabelDeployment+"="+req.DeploymentID),
	})
	if err != nil {
		return err
	}
	if len(res.Items) == 0 {
		return errors.New("no containers for this deployment on the server")
	}
	tail := "200"
	if req.Tail > 0 {
		tail = strconv.Itoa(min(req.Tail, 5000))
	}
	errCh := make(chan error, len(res.Items))
	for _, c := range res.Items {
		name := strings.TrimPrefix(c.Names[0], "/")
		go func() {
			rc, err := r.docker.ContainerLogs(ctx, c.ID, client.ContainerLogsOptions{
				ShowStdout: true, ShowStderr: true, Timestamps: true,
				Follow: req.Follow, Tail: tail, Since: req.Since,
			})
			if err != nil {
				errCh <- err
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
			done := make(chan struct{}, 2)
			pump := func(rd io.Reader, stream string) {
				_ = eachLogLine(rd, func(ts time.Time, line string) {
					send(protocol.LogLine{TS: ts, Stream: stream, Line: line, Source: name})
				})
				done <- struct{}{}
			}
			go pump(outR, "stdout")
			go pump(errR, "stderr")
			<-done
			<-done
			errCh <- nil
		}()
	}
	var errs []error
	for range res.Items {
		if err := <-errCh; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// logLineMax is the longest line that is sent whole.
const logLineMax = 1 << 20

// eachLogLine reads a container's output with Docker's timestamps, line by line. A line over logLineMax
// comes in pieces: an answer of a cron job's request is often one line of any length, and what is printed
// after it says how it ended.
func eachLogLine(rd io.Reader, send func(ts time.Time, line string)) error {
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 64<<10), logLineMax)
	more := false // the piece just read does not end its line
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		n, line, err := bufio.ScanLines(data, atEOF)
		if more = n == 0 && len(data) >= logLineMax; !more {
			return n, line, err
		}
		n = len(data)
		for i := 1; i < utf8.UTFMax; i++ {
			if last := data[n-i:]; utf8.RuneStart(last[0]) {
				if !utf8.FullRune(last) {
					n -= i // the character goes on in the next piece
				}
				break
			}
		}
		return n, data[:n], nil
	})
	var at time.Time
	for inside := false; sc.Scan(); inside = more {
		line := sc.Text()
		if !inside {
			at, line = splitTimestamp(line)
		} else if line == "" {
			continue // the line ended where it was cut
		}
		send(at, line)
	}
	return sc.Err()
}

func splitTimestamp(s string) (time.Time, string) {
	if i := strings.IndexByte(s, ' '); i > 0 {
		if ts, err := time.Parse(time.RFC3339Nano, s[:i]); err == nil {
			return ts, s[i+1:]
		}
	}
	return time.Now(), s
}

// ---- one-off commands ---------------------------------------------------------------

// Exec runs a one-off container to completion (pre-deploy commands, cron runs) and
// streams its output. The container is removed afterwards.
func (r *Runtime) Exec(ctx context.Context, req protocol.ExecRequest, send func(protocol.LogLine)) (int, error) {
	image, err := r.serviceImage(ctx, req.Image, req.PullAuth, req.ServiceID)
	if err != nil {
		return -1, err
	}
	if req.Network != "" {
		// A pre-deploy command of an environment's first deployment on this node runs
		// before the desired state has created the network.
		if err := r.ensureNetwork(ctx, req.Network, req.Subnet); err != nil {
			return -1, fmt.Errorf("network %s: %w", req.Network, err)
		}
	}
	env := make([]string, 0, len(req.Env))
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	cfg := &container.Config{
		Env:    env,
		Labels: map[string]string{LabelManaged: "true", LabelKind: "exec"},
	}
	cfg.User, cfg.WorkingDir = req.User, req.WorkingDir
	if len(req.Command) > 0 && req.Function == nil { // otherwise the image's own entrypoint and command run
		cfg.Entrypoint = []string{"/bin/sh", "-c"}
		cfg.Cmd = []string{strings.Join(req.Command, " ")}
	}
	// The same limits as the service's own containers (createWorkload): a pre-deploy command or a
	// cron run is its code too, and must not sniff the network or fork without end.
	host := &container.HostConfig{SecurityOpt: []string{"no-new-privileges:true"}, Init: boolPtr(true), CapDrop: []string{"NET_RAW"}}
	host.Resources.PidsLimit = int64Ptr(defaultPidsLimit)
	if req.ShmSizeMB > 0 {
		host.ShmSize = int64(req.ShmSizeMB) << 20
	}
	if req.MemoryMB > 0 {
		host.Resources.Memory = int64(req.MemoryMB) << 20
	}
	if req.CPUs > 0 {
		host.Resources.NanoCPUs = int64(req.CPUs * 1e9)
	}
	for _, m := range req.Mounts {
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Volume, Target: m.Path})
	}
	if req.Function != nil {
		// A function's cron run (ADR 0067), on its prepared files.
		vol, _, err := r.PrepareFunction(ctx, req.Image, req.PullAuth, *req.Function, send)
		if err != nil {
			return -1, err
		}
		functionContainer(cfg, host, vol, req.Function.Mode)
	}
	netCfg := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{req.Network: {}}}
	timeout := time.Duration(max(req.Timeout, 1)) * time.Second
	named, err := r.takeExecName(ctx, req, timeout)
	if err != nil {
		return -1, err
	}
	defer named()
	created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: req.Name, Config: cfg, HostConfig: host, NetworkingConfig: netCfg, Image: image,
	})
	if err != nil {
		return -1, err
	}
	defer func() {
		_, _ = r.docker.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	}()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := r.docker.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return -1, err
	}
	named()
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		_ = r.StreamLogsByID(ctx, created.ID, req.Name, send)
	}()
	select {
	case res := <-wait.Result:
		<-logsDone
		if res.Error != nil && res.Error.Message != "" {
			return int(res.StatusCode), errors.New(res.Error.Message)
		}
		return int(res.StatusCode), nil
	case err := <-wait.Error:
		return -1, err
	case <-ctx.Done():
		// Its last moment to put things in order, before it is removed.
		_ = r.stopExec(created.ID)
		if errors.Is(ctx.Err(), context.Canceled) {
			return -1, errors.New("the command was stopped")
		}
		return -1, fmt.Errorf("command timed out after %s", timeout)
	}
}

// errStillRunning answers a request with SkipIfRunning.
var errStillRunning = errors.New("the previous run is still running")

// stopExec asks a one-off command to end and gives it ten seconds for that.
func (r *Runtime) stopExec(id string) error {
	grace := 10
	_, err := r.docker.ContainerStop(context.Background(), id, client.ContainerStopOptions{Timeout: &grace})
	return err
}

// takeExecName frees the name of a one-off command and keeps it until done is called. One that still
// runs under it is not started over: a control plane that restarted, or was out of reach for long,
// asks for a job again while the first is at work. It ends by itself, within the time it was given.
func (r *Runtime) takeExecName(ctx context.Context, req protocol.ExecRequest, timeout time.Duration) (done func(), err error) {
	lock, _ := r.execNames.LoadOrStore(req.Name, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	var removing time.Time
	for {
		mu.Lock()
		insp, err := r.docker.ContainerInspect(ctx, req.Name, client.ContainerInspectOptions{})
		if err != nil && !noContainer(err) {
			mu.Unlock()
			return nil, err
		}
		st := insp.Container.State
		if err != nil || st == nil || !st.Running {
			_, err := r.docker.ContainerRemove(ctx, req.Name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			if err == nil || noContainer(err) {
				return sync.OnceFunc(mu.Unlock), nil
			}
			// The one that ended just now is being removed by the request that ran it: its name is not free yet.
			mu.Unlock()
			if removing.IsZero() {
				removing = time.Now()
			}
			if ctx.Err() != nil || time.Since(removing) > 30*time.Second {
				return nil, err
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		mu.Unlock()
		// Its agent may be gone, and nobody else ends it when its time is up.
		left := timeout
		if started, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil {
			left = time.Until(started.Add(timeout))
		}
		if req.EndRunning {
			left = 0
		}
		if req.SkipIfRunning && left > 0 {
			return nil, errStillRunning
		}
		wctx, cancel := context.WithTimeout(ctx, left)
		wait := r.docker.ContainerWait(wctx, insp.Container.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
		select {
		case <-wait.Result:
		case err = <-wait.Error:
		case <-wctx.Done():
		}
		over := wctx.Err() != nil
		cancel()
		if over {
			err = r.stopExec(insp.Container.ID)
		}
		if ctx.Err() != nil {
			return nil, errors.New("the command was stopped")
		}
		if err != nil && !noContainer(err) {
			return nil, err
		}
	}
}

// StreamLogsByID follows one container's logs until it exits.
func (r *Runtime) StreamLogsByID(ctx context.Context, id, name string, send func(protocol.LogLine)) error {
	rc, err := r.docker.ContainerLogs(ctx, id, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Timestamps: true, Follow: true,
	})
	if err != nil {
		return err
	}
	defer rc.Close()
	pr, pw := io.Pipe()
	defer pr.Close() // or the copy below waits for a reader for good
	go func() {
		_, err := stdcopy.StdCopy(pw, pw, rc)
		pw.CloseWithError(err)
	}()
	return eachLogLine(pr, func(ts time.Time, line string) {
		send(protocol.LogLine{TS: ts, Stream: "stdout", Line: line, Source: name})
	})
}

// ---- backups ------------------------------------------------------------------------

// dumpCommand returns the command that writes a logical backup of the engine to stdout.
func dumpCommand(engine string) ([]string, error) {
	switch engine {
	case "postgres":
		// Custom format: compressed, supports selective and parallel restore.
		return []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" pg_dump -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-owner --no-privileges`}, nil
	case "postgres-base":
		// Physical base backup for point-in-time recovery; includes the WAL needed to make
		// it consistent (-X fetch), as one gzipped tar on stdout.
		return []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" pg_basebackup -h 127.0.0.1 -U "$POSTGRES_USER" -D - -Ft -X fetch -z --checkpoint=fast`}, nil
	case "mysql":
		// Every database but the system schemas, not only MYSQL_DATABASE: an app may create its
		// own, and a copy from another server replaces them all. bash for pipefail: a dump that
		// fails must fail the backup, not leave a short file.
		return []string{"bash", "-c", mysqlDumpScript}, nil
	case "mongo":
		return []string{"sh", "-c", `mongodump --archive --gzip -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`}, nil
	case "redis":
		return []string{"sh", "-c", redisDumpScript}, nil
	}
	return nil, fmt.Errorf("backups are not supported for %q", engine)
}

// redisDumpScript has the server write its data to a file first. One that is cut short, as when the
// disk is full, must fail the backup, not be taken for it.
const redisDumpScript = `f=/tmp/servera-dump.rdb; cli=` + dbengine.RedisClient + `
said=$(REDISCLI_AUTH="$REDIS_PASSWORD" "$cli" --rdb "$f" 2>&1) && cat "$f" || { echo "$said" | tail -n 1 >&2; rm -f "$f"; exit 1; }
rm -f "$f"`

// mysqlDumpScript dumps every database of a MySQL or MariaDB server but the system schemas, with
// their routines, triggers and events, gzipped on stdout.
const mysqlDumpScript = `set -e -o pipefail
` + mysqlTools + `
list=$(MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$MYSQL" -h 127.0.0.1 -u root -N -B -r -e "SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ('mysql','sys','information_schema','performance_schema') ORDER BY 1")
if [ -z "$list" ]; then printf '' | gzip; exit 0; fi
mapfile -t dbs <<<"$list"
# MySQL with GTIDs on (9.x by default) would write the server's GTID set into the dump, which the
# same server then refuses to take back: a backup must restore where it was taken.
gtid=(); if ! "$MYSQL" --version | grep -qi mariadb; then gtid=(--set-gtid-purged=OFF); fi
# With the binary log on, the dump records the log position it is consistent with (as a comment),
# where a point-in-time recovery starts replaying (ADR 0036); it is copied to stderr for the agent.
coords=()
if [ "$(MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$MYSQL" -h 127.0.0.1 -u root -N -B -e 'SELECT @@log_bin')" = 1 ]; then
  if "$MYSQL" --version | grep -qi mariadb; then coords=(--master-data=2); else coords=(--source-data=2); fi
fi
MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$MYSQLDUMP" -h 127.0.0.1 -u root --single-transaction --routines --triggers --events --hex-blob --max-allowed-packet=1G "${gtid[@]}" "${coords[@]}" --databases "${dbs[@]}" \
  | tee >( (grep -m1 -E '^-- CHANGE (REPLICATION SOURCE|MASTER) TO' >&2 || true; cat >/dev/null) ) | gzip
`

// mysqlStripGTID drops the GTID set older MySQL backups carry (taken with GTIDs on), which a server
// that has executed those transactions refuses, and the line that would keep the restore out of the
// binary log, where point-in-time recovery has to find it; nothing else in a dump is changed. A set of
// several servers spans lines (",\n"), so the statement is skipped up to its semicolon.
const mysqlStripGTID = `awk '/^SET @@SESSION.SQL_LOG_BIN= *0;$/ { next } /^SET @@GLOBAL.GTID_PURGED=/ { skip = 1 } skip { if (/;$/) skip = 0; next } { print }'`

// mysqlTools finds the client tools of the image, MySQL's or MariaDB's (MariaDB 11 and later ship
// no mysql* names), as $MYSQL, $MYSQLDUMP and $MYSQLADMIN. The agent is told the engine, which the
// two share, so MySQL's name is tried first for both.
const mysqlTools = `MYSQL=` + dbengine.MySQLClient + `; MYSQLDUMP=$(command -v mysqldump || command -v mariadb-dump); MYSQLADMIN=$(command -v mysqladmin || command -v mariadb-admin); `

// restoreCommand returns the command that loads a logical backup from stdin. keepAccounts leaves the
// database's accounts as they are: of these backups only MongoDB's holds any.
func restoreCommand(engine string, keepAccounts bool) ([]string, error) {
	switch engine {
	case "postgres":
		return []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" pg_restore -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists --no-owner --no-privileges --single-transaction`}, nil
	case "mysql":
		return []string{"sh", "-c", mysqlTools + `gunzip | ` + mysqlStripGTID + ` | MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$MYSQL" -h 127.0.0.1 -u root`}, nil
	case "mongo":
		if keepAccounts {
			return []string{"sh", "-c", `mongorestore --archive --gzip --drop --nsExclude 'admin.*' ` + mongoRoot}, nil
		}
		// An image before 5.0 has no mongosh to take the accounts over with: they come in with the data.
		return []string{"sh", "-c", "command -v mongosh >/dev/null || exec mongorestore --archive --gzip --drop " + mongoRoot +
			"\ncode=0\nmongorestore --archive --gzip " + mongoSetAccountsAside + mongoTakeAccounts}, nil
	}
	return nil, fmt.Errorf("one-click restore is not supported for %q yet", engine)
}

// mongoRoot signs MongoDB's tools in as the database's root user.
const mongoRoot = `-u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`

// mongoSetAccountsAside ends a mongorestore that brings another database's accounts along, or those
// of an earlier password. mongorestore itself would replace the root user it is signed in as: even
// with the same password it loses its login then, before the indexes are made, and the password the
// service has stops working. So the users and roles come in as plain collections. A backup taken while
// another restore ran, or after one was killed, holds such collections itself: they are left out, as
// two of a name cannot be restored.
const mongoSetAccountsAside = `--drop --nsExclude 'admin.servera_users' --nsExclude 'admin.servera_roles' --nsExclude 'admin.servera_version' --nsFrom 'admin.system.*' --nsTo 'admin.servera_*' ` + mongoRoot + ` || code=$?
`

// mongoTakeAccounts then takes them over with the command mongorestore uses, and removes the
// collections, whatever became of either. An account that is there already gets the password and roles
// of the backup, for which the command has to replace all of them (drop): so those the backup does not
// have are added to its own first, and with them the two that stay as they are, the root user and
// Servera's read-only login.
const mongoTakeAccounts = `RESTORED=$code mongosh --quiet ` + mongoRoot + ` --eval '
const admin = db.getSiblingDB("admin");
try {
  if (process.env.RESTORED === "0") {
    admin.servera_users.deleteMany({_id: {$in: ["admin." + process.env.MONGO_INITDB_ROOT_USERNAME, "admin.` + dbengine.Reader + `"]}});
    ["users", "roles"].forEach(function (c) {
      const aside = admin.getCollection("servera_" + c);
      admin.getCollection("system." + c).find().forEach(function (d) { if (!aside.findOne({_id: d._id})) aside.insertOne(d) });
    });
    admin.runCommand({_mergeAuthzCollections: 1, tempUsersCollection: "admin.servera_users", tempRolesCollection: "admin.servera_roles", db: "", drop: true});
  }
} finally {
  ["users", "roles", "version"].forEach(function (c) { admin.getCollection("servera_" + c).drop() });
}
' </dev/null >/dev/null || code=$((code ? code : 1))
[ "$code" = 0 ] || exit "$code"
`

// Backup streams a logical dump from a running database container into the node's
// backup directory, fsyncs it and returns its checksum. The file is written to a
// temporary name and renamed only after a successful, complete dump.
func (r *Runtime) Backup(ctx context.Context, backupDir string, req protocol.BackupRequest) (*protocol.BackupResult, error) {
	cmd, err := dumpCommand(req.Engine)
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	res, err := writeBackupFile(backupDir, req.Target, func(w io.Writer) error {
		code, err := r.execIn(ctx, req.Container, cmd, nil, w, &stderr)
		if err == nil && code != 0 {
			err = fmt.Errorf("dump exited with code %d: %s", code, toolError(stderr.String()))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	res.BinlogFile, res.BinlogPos = dumpBinlogPosition(stderr.String())
	if req.Offsite != nil && req.OffsiteKey != "" {
		if err := uploadBackupFile(ctx, backupDir, req.Target, req.OffsiteKey, *req.Offsite); err != nil {
			res.OffsiteError = err.Error()
		}
	}
	return res, nil
}

// writeBackupFile writes what produce writes to a new backup file under backupDir, with its
// SHA-256: through a .partial file, synced, then linked into place, so a backup is whole or absent
// and never replaces another.
func writeBackupFile(backupDir, location string, produce func(io.Writer) error) (*protocol.BackupResult, error) {
	target := filepath.Join(backupDir, filepath.Clean("/"+location))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return nil, err
	}
	// Never overwrite an existing backup.
	if _, err := os.Stat(target); err == nil {
		return nil, fmt.Errorf("backup %s already exists", location)
	}
	tmp := target + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp)
	h := sha256.New()
	err = produce(io.MultiWriter(f, h))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return nil, err
	}
	if st.Size() == 0 {
		return nil, errors.New("dump produced no data")
	}
	// Link instead of rename: fails if the target appeared meanwhile, never replaces it.
	if err := os.Link(tmp, target); err != nil {
		return nil, err
	}
	if d, err := os.Open(filepath.Dir(target)); err == nil {
		_ = d.Sync() // persist the directory entry
		d.Close()
	}
	return &protocol.BackupResult{Location: location, SizeBytes: st.Size(), SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// Restore verifies a backup's checksum and streams it into the database.
func (r *Runtime) Restore(ctx context.Context, backupDir string, req protocol.RestoreRequest) error {
	cmd, err := restoreCommand(req.Engine, req.KeepAccounts)
	if err != nil {
		return err
	}
	path, cleanup, err := localOrOffsite(ctx, backupDir, req.Location, req.SHA256, req.Offsite)
	if err != nil {
		return err
	}
	defer cleanup()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	room, err := r.roomFor(ctx, req.Container, dataDirs[req.Engine], fileSize(f))
	if err != nil {
		return err
	}
	room.parts = req.Engine != "postgres"
	var stderr strings.Builder
	code, err := r.execIn(ctx, req.Container, cmd, room.reader(f), io.Discard, &stderr)
	if err != nil {
		return room.or(err)
	}
	if code != 0 {
		return room.or(fmt.Errorf("restore exited with code %d: %s", code, toolError(stderr.String())))
	}
	return nil
}

func verifyChecksum(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); want != "" && got != want {
		return errors.New("the backup's file on this server is damaged")
	}
	return nil
}

// execIn runs a command inside a running container, optionally feeding stdin.
func (r *Runtime) execIn(ctx context.Context, containerName string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return r.execWith(ctx, containerName, client.ExecCreateOptions{Cmd: cmd}, stdin, stdout, stderr)
}

func (r *Runtime) execWith(ctx context.Context, containerName string, opts client.ExecCreateOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	opts.AttachStdin, opts.AttachStdout, opts.AttachStderr = stdin != nil, true, true
	ex, err := r.docker.ExecCreate(ctx, containerName, opts)
	if err != nil {
		return -1, err
	}
	att, err := r.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{})
	if err != nil {
		return -1, err
	}
	defer att.Close()
	// A failure while reading stdin (a producer that died half-way, as a tar of a file that
	// vanished) must fail the command: the command itself only sees a short input and may
	// well exit 0 with half the data.
	fed := make(chan error, 1)
	if stdin != nil {
		go func() {
			_, err := io.Copy(att.Conn, stdin)
			_ = att.CloseWrite()
			fed <- err
		}()
	}
	if _, err := stdcopy.StdCopy(stdout, stderr, att.Reader); err != nil {
		return -1, err
	}
	insp, err := r.docker.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
	if err != nil {
		return -1, err
	}
	if stdin != nil && insp.ExitCode == 0 {
		select {
		case err := <-fed:
			if err != nil {
				return -1, fmt.Errorf("feeding the command its input: %w", err)
			}
		case <-time.After(10 * time.Second): // the command finished without reading it all
		}
	}
	return insp.ExitCode, nil
}

// ExecCapture runs a command in a running container and captures its output, for the database
// browser. The environment and stdin carry the query, never the command line.
func (r *Runtime) ExecCapture(ctx context.Context, req protocol.ExecCaptureRequest) (*protocol.ExecCaptureResult, error) {
	if len(req.Cmd) == 0 {
		return nil, errors.New("no command")
	}
	max := req.MaxBytes
	if max <= 0 || max > 16<<20 {
		max = 4 << 20
	}
	env := make([]string, 0, len(req.Env))
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	ex, err := r.docker.ExecCreate(ctx, req.Container, client.ExecCreateOptions{
		Cmd: req.Cmd, Env: env, AttachStdout: true, AttachStderr: true, AttachStdin: req.Stdin != "",
	})
	if err != nil {
		return nil, err
	}
	att, err := r.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, err
	}
	defer att.Close()
	if req.Stdin != "" {
		go func() {
			_, _ = io.WriteString(att.Conn, req.Stdin)
			_ = att.CloseWrite()
		}()
	}
	stdout, stderr := &cappedBuffer{max: max}, &cappedBuffer{max: 64 << 10}
	if _, err := stdcopy.StdCopy(stdout, stderr, att.Reader); err != nil {
		return nil, err
	}
	insp, err := r.docker.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
	if err != nil {
		return nil, err
	}
	return &protocol.ExecCaptureResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: insp.ExitCode, Truncated: stdout.over}, nil
}

// cappedBuffer keeps the first max bytes written to it and notes that there was more.
type cappedBuffer struct {
	strings.Builder
	max  int
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		b.over = true
		if room > 0 {
			b.Builder.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Builder.Write(p)
}

// DeleteBackup removes a backup file and its off-site copy. Paths are confined to the
// backup directory.
func (r *Runtime) DeleteBackup(ctx context.Context, backupDir string, req protocol.DeleteBackupRequest) error {
	if req.Offsite != nil && req.OffsiteKey != "" {
		st, err := offsite.Open(ctx, *req.Offsite)
		if err != nil {
			return err
		}
		err = st.Delete(ctx, req.OffsiteKey)
		st.Close()
		if err != nil {
			return err
		}
	}
	if req.Location == "" {
		return nil
	}
	err := os.Remove(filepath.Join(backupDir, filepath.Clean("/"+req.Location)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// readBackup returns a piece of a backup file. Paths are confined to the backup directory.
func readBackup(backupDir string, req protocol.ReadBackupRequest) (*protocol.ReadBackupResult, error) {
	if req.Offset < 0 || req.Length < 0 || req.Location == "" {
		return nil, errors.New("invalid read of a backup")
	}
	f, err := os.Open(filepath.Join(backupDir, filepath.Clean("/"+req.Location)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("the backup's file is not on this server")
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a backup file")
	}
	buf := make([]byte, min(int64(req.Length), protocol.ReadBackupMax, max(0, st.Size()-req.Offset)))
	n, err := f.ReadAt(buf, req.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return &protocol.ReadBackupResult{Size: st.Size(), Data: buf[:n]}, nil
}

// importCommand streams a dump from SOURCE_URL straight into the local database.
// pipefail makes a failing dump fail the whole import.
func importCommand(engine string) ([]string, error) {
	switch engine {
	case "postgres":
		return []string{"sh", "-c", postgresImportScript}, nil
	case "mongo":
		// bash: the image's sh (dash) has no pipefail, and a failed dump must not look like a copy.
		return []string{"bash", "-c", mongoImportScript}, nil
	case "mysql":
		// bash: pipefail and arrays (database names may hold spaces).
		return []string{"bash", "-c", mysqlImportScript}, nil
	case "redis":
		// Replication, not a dump: the target becomes a replica of the source, takes a full copy
		// (every type, with its TTL), and is detached again. A newer Redis writes a newer RDB
		// format than Valkey reads by default, so the version check is relaxed for the copy only.
		return []string{"sh", "-c", redisImportScript}, nil
	}
	return nil, fmt.Errorf("data import is not supported for %q yet", engine)
}

// postgresImportScript replaces the target database with the source, atomically: the source's
// roles are created (those that exist are left as they are), the target's own schemas are dropped
// and the source is loaded as plain SQL with its owners and grants, all in one transaction, so a
// failure anywhere leaves the target exactly as it was. Roles come with their password hashes, so
// apps that connect as their own role keep working; a source that does not let its user read
// them gets roles without passwords, and one that hides roles altogether is loaded without owners
// and grants, as before. (pg_restore --clean drops object by object, which fails on a target that
// already has the schema, for example partitioned tables an app's migrations created.)
const postgresImportScript = `set -e -o pipefail
export PGPASSWORD="$POSTGRES_PASSWORD"
t() { PGOPTIONS='-c client_min_messages=warning' psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1 -q "$@"; }
roles=$(pg_dumpall -d "$SOURCE_URL" --roles-only 2>/dev/null || pg_dumpall -d "$SOURCE_URL" --roles-only --no-role-passwords 2>/dev/null || true)
own=""
if [ -z "$roles" ]; then own="--no-owner --no-privileges"; fi
# Every role but the connecting one.
roles=$(printf '%s\n' "$roles" | grep -v -E "^(CREATE|ALTER) ROLE \"?$POSTGRES_USER\"?( |;)" | ` + dbengine.PostgresRoles + ` || true)
drops=$(t -Atc "select coalesce(string_agg(format('DROP SCHEMA %I CASCADE;', nspname), ' '), '') from pg_namespace where nspname !~ '^pg_' and nspname <> 'information_schema'")
# public is recreated as PostgreSQL creates it (pg_dump leaves a default public schema out).
public="CREATE SCHEMA public AUTHORIZATION pg_database_owner; GRANT USAGE ON SCHEMA public TO PUBLIC; COMMENT ON SCHEMA public IS 'standard public schema';"
# One transaction, committed only when pg_dump finished: if the source fails half-way, psql reaches
# the end of its input with the transaction open and PostgreSQL rolls it back, drops included.
{ echo "BEGIN;"; printf '%s\n' "$roles"; echo "$drops $public"; pg_dump "$SOURCE_URL" --format=plain $own && echo "COMMIT;"; } | t >/dev/null
# Verification: exact row counts of every table on both sides (a slow source only skips it).
counts() { awk -F'\t' 'FILENAME == ARGV[1] { s[$1] = $2; next } { seen[$1] = 1; print "count\t" $1 "\t" (($1 in s) ? s[$1] : -1) "\t" $2 } END { for (k in s) if (!(k in seen)) print "count\t" k "\t" s[k] "\t-1" }' "$1" "$2"; }
q="` + dbengine.PostgresCounts + `"
tab=$(printf '\t'); src=$(mktemp); tgt=$(mktemp)
PGOPTIONS='-c statement_timeout=300000' psql "$SOURCE_URL" -X -At -F "$tab" -c "$q" >"$src" 2>/dev/null || : >"$src"
t -X -At -F "$tab" -c "$q" >"$tgt" 2>/dev/null || : >"$tgt"
counts "$src" "$tgt"; rm -f "$src" "$tgt"
`

// mysqlImportScript copies every database of a MySQL or MariaDB source (the system schemas
// aside) with its routines, triggers and events. DDL is not transactional in MySQL, so the dump
// is taken whole into a file first: a source that fails half-way leaves the target as it was. Only
// then are the target's own databases dropped and the dump loaded. The connection must be
// encrypted (MySQL always offers TLS; MariaDB does from 11.4). Accounts are not copied: they are
// listed as warnings (the root password is the service's own variable, which the import keeps).
// The load stays out of the binary log, which would hold all of the data a second time: the server
// starts point-in-time recovery anew after it. "loading" tells it that the database is touched.
// Then the rows of every table are counted on both sides.
const mysqlImportScript = `set -e -o pipefail
` + mysqlTools + `
if "$MYSQL" --version | grep -qi mariadb; then tls=(--ssl --skip-ssl-verify-server-cert); gtid=(); else tls=(--ssl-mode=REQUIRED); gtid=(--set-gtid-purged=OFF); fi
conn=(--protocol=TCP -h "$SOURCE_HOST" -P "$SOURCE_PORT" -u "$SOURCE_USER" "${tls[@]}")
src() { local bin=$1; shift; MYSQL_PWD="$SOURCE_PASSWORD" "$bin" "${conn[@]}" "$@"; }
tgt() { local bin=$1; shift; MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$bin" --protocol=TCP -h 127.0.0.1 -u root "$@"; }
system="'mysql','sys','information_schema','performance_schema'"
cipher=$(src "$MYSQL" -N -B -e "SHOW SESSION STATUS LIKE 'Ssl_cipher'" | cut -f2)
if [ -z "$cipher" ]; then echo "the source offers no encrypted connection (MariaDB before 11.4 needs TLS set up)" >&2; exit 1; fi
list=$(src "$MYSQL" -N -B -r -e "SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ($system) ORDER BY 1")
if [ -z "$list" ]; then echo "the source has no databases to copy" >&2; exit 1; fi
mapfile -t dbs <<<"$list"
dump=$(mktemp); trap 'rm -f "$dump"' EXIT
src "$MYSQLDUMP" --single-transaction --routines --triggers --events --hex-blob --max-allowed-packet=1G "${gtid[@]}" --databases "${dbs[@]}" | gzip -1 >"$dump"
drops=$(tgt "$MYSQL" -N -B -r -e "SELECT CONCAT('DROP DATABASE ', CHAR(96), REPLACE(schema_name, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96), ';') FROM information_schema.schemata WHERE schema_name NOT IN ($system)")
echo loading
{ echo "SET SESSION sql_log_bin = 0;"; printf '%s\n' "$drops"; gunzip -c "$dump"; } | tgt "$MYSQL" --max-allowed-packet=1G
users=$(src "$MYSQL" -N -B -r -e "SELECT GROUP_CONCAT(CONCAT(user, '@', host) ORDER BY user SEPARATOR ', ') FROM mysql.user WHERE user NOT IN ('root', '', 'mysql.sys', 'mysql.session', 'mysql.infoschema', 'mariadb.sys', 'healthcheck', '` + dbengine.Reader + `')" 2>/dev/null || true)
if [ -n "$users" ] && [ "$users" != NULL ]; then printf 'warn\tAccounts other than root are not copied: %s. Create them on this database if an app signs in with them.\n' "$users"; fi
# Verification: exact row counts of every table on both sides (a slow source only skips it).
counts() { awk -F'\t' 'FILENAME == ARGV[1] { s[$1] = $2; next } { seen[$1] = 1; print "count\t" $1 "\t" (($1 in s) ? s[$1] : -1) "\t" $2 } END { for (k in s) if (!(k in seen)) print "count\t" k "\t" s[k] "\t-1" }' "$1" "$2"; }
q="` + dbengine.MySQLCounts + `"
s=$(mktemp); t=$(mktemp); trap 'rm -f "$dump" "$s" "$t"' EXIT
uq=$(src "$MYSQL" -N -B -r -e "$q" 2>/dev/null || true)
to=(); if command -v timeout >/dev/null; then to=(timeout 900); fi
if [ -n "$uq" ] && [ "$uq" != NULL ]; then MYSQL_PWD="$SOURCE_PASSWORD" "${to[@]}" "$MYSQL" "${conn[@]}" -N -B -r -e "$uq" >"$s" 2>/dev/null || : >"$s"; fi
uq=$(tgt "$MYSQL" -N -B -r -e "$q" 2>/dev/null || true)
if [ -n "$uq" ] && [ "$uq" != NULL ]; then tgt "$MYSQL" -N -B -r -e "$uq" >"$t" 2>/dev/null || : >"$t"; fi
counts "$s" "$t"
`

// mongoImportScript copies every database of the source (mongorestore --drop replaces each
// collection it brings) and its accounts but the root user, then counts the documents of every
// collection on both sides.
const mongoImportScript = `set -e -o pipefail
code=0
mongodump --archive --uri "$SOURCE_URL" | mongorestore --archive ` + mongoSetAccountsAside + mongoTakeAccounts + `counts() { awk -F'\t' 'FILENAME == ARGV[1] { s[$1] = $2; next } { seen[$1] = 1; print "count\t" $1 "\t" (($1 in s) ? s[$1] : -1) "\t" $2 } END { for (k in s) if (!(k in seen)) print "count\t" k "\t" s[k] "\t-1" }' "$1" "$2"; }
js='` + dbengine.MongoCounts + `'
src=$(mktemp); tgt=$(mktemp)
mongosh --quiet "$SOURCE_URL" --eval "$js" >"$src" 2>/dev/null || : >"$src"
mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --eval "$js" >"$tgt" 2>/dev/null || : >"$tgt"
counts "$src" "$tgt"; rm -f "$src" "$tgt"
`

const redisImportScript = `set -e
# Valkey's image has valkey-cli, Redis's redis-cli.
cli=` + dbengine.RedisClient + `
c() { "$cli" --no-auth-warning -a "$REDIS_PASSWORD" "$@"; }
restore() { c replicaof no one >/dev/null 2>&1 || true; c config set masterauth "" >/dev/null 2>&1 || true; c config set masteruser "" >/dev/null 2>&1 || true; c config set rdb-version-check strict >/dev/null 2>&1 || true; }
trap restore EXIT
# Valkey reads a newer Redis's RDB with the check relaxed; Redis copies from the same series and
# has no such setting.
c config set rdb-version-check relaxed >/dev/null 2>&1 || true
# A replica goes on trying to reach a source that is not there: ask it first.
src() { if [ -n "$SOURCE_PASSWORD" ]; then set -- --user "${SOURCE_USER:-default}" --pass "$SOURCE_PASSWORD" "$@"; fi; "$cli" --no-auth-warning -h "$SOURCE_HOST" -p "$SOURCE_PORT" "$@"; }
said=$(src ping 2>&1 || true)
case "$said" in *PONG*|*NOPERM*) ;; *) echo "$said" | head -n 1 >&2; exit 1 ;; esac
[ -n "$SOURCE_USER" ] && [ "$SOURCE_USER" != default ] && c config set masteruser "$SOURCE_USER" >/dev/null
c config set masterauth "$SOURCE_PASSWORD" >/dev/null
c replicaof "$SOURCE_HOST" "$SOURCE_PORT" >/dev/null
i=0
while :; do
  info=$(c info replication | tr -d '\r')
  if echo "$info" | grep -q '^master_link_status:up' && echo "$info" | grep -q '^master_sync_in_progress:0'; then break; fi
  i=$((i+1))
  if [ $i -gt 1800 ]; then echo "the copy did not finish within 30 minutes" >&2; exit 1; fi
  sleep 1
done
c replicaof no one >/dev/null
c bgrewriteaof >/dev/null 2>&1 || true
# Verification: the number of keys on both sides (a source still in use keeps changing).
there=$(src dbsize 2>/dev/null || echo -1)
printf 'count\tkeys\t%s\t%s\n' "$there" "$(c dbsize)"
`

// ImportDB copies a database from req.SourceURL into the container. The source URL is
// passed as an environment variable of the exec, never on a command line.
func (r *Runtime) ImportDB(ctx context.Context, req protocol.ImportDBRequest) (*protocol.ImportDBResult, error) {
	cmd, err := importCommand(req.Engine)
	if err != nil {
		return nil, err
	}
	env := []string{"SOURCE_URL=" + req.SourceURL}
	if req.Engine == "redis" || req.Engine == "mysql" {
		u, err := url.Parse(req.SourceURL)
		if err != nil || u.Hostname() == "" {
			return nil, errors.New("the source address is not valid")
		}
		port := u.Port()
		if port == "" {
			port = strconv.Itoa(dbengine.Of(req.Engine).Port)
		}
		pass, _ := u.User.Password()
		env = []string{"SOURCE_HOST=" + u.Hostname(), "SOURCE_PORT=" + port, "SOURCE_USER=" + u.User.Username(), "SOURCE_PASSWORD=" + pass}
	}
	ex, err := r.docker.ExecCreate(ctx, req.Container, client.ExecCreateOptions{
		Cmd: cmd, AttachStdout: true, AttachStderr: true, Env: env,
	})
	if err != nil {
		return nil, err
	}
	att, err := r.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, err
	}
	defer att.Close()
	var stdout, stderr strings.Builder
	if _, err := stdcopy.StdCopy(&stdout, &stderr, att.Reader); err != nil {
		return nil, err
	}
	insp, err := r.docker.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
	if err != nil {
		return nil, err
	}
	if insp.ExitCode != 0 {
		msg := importError(toolError(stderr.String()))
		if len(msg) > 2000 {
			msg = msg[len(msg)-2000:]
		}
		if msg == "" {
			msg = fmt.Sprintf("the import failed (exit %d)", insp.ExitCode)
		}
		if req.Engine == "mysql" && !strings.Contains(stdout.String(), "loading\n") {
			msg = protocol.ImportUntouched + msg
		}
		return nil, errors.New(redactURL(msg))
	}
	return &protocol.ImportDBResult{Counts: parseImportCounts(stdout.String()), Warnings: parseImportWarnings(stdout.String())}, nil
}

// mongoLine is a line of MongoDB's tools: they log every collection they read or write, and why they
// failed in one of them.
var mongoLine = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\S+\s+(?:Failed: |(error connecting to host: ))(.*)$`)

// toolError is what a database's tool printed when it failed, without the log around it. Of two in a
// pipe the first to fail is the reason, and the other one only heard of it.
func toolError(stderr string) string {
	for line := range strings.Lines(stderr) {
		if m := mongoLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return m[1] + m[2]
		}
	}
	return strings.TrimSpace(stderr)
}

// importError keeps what explains a failed import: PostgreSQL's notices and their details
// (the schemas a copy drops) are not the error.
func importError(stderr string) string {
	var keep []string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "NOTICE:") || strings.HasPrefix(line, "DETAIL:") || strings.HasPrefix(line, "HINT:") ||
			strings.HasPrefix(line, "drop cascades to ") {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, " ")
}

// parseImportWarnings reads the "warn<TAB>text" lines the import scripts print.
func parseImportWarnings(out string) []string {
	var warns []string
	for _, line := range strings.Split(out, "\n") {
		if text, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "warn\t"); ok && text != "" {
			warns = append(warns, text)
		}
	}
	return warns
}

// parseImportCounts reads the "count<TAB>name<TAB>source<TAB>target" lines the import scripts
// print after copying; -1 is a side that was not counted.
func parseImportCounts(out string) []protocol.ImportCount {
	counts := []protocol.ImportCount{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 4 || f[0] != "count" {
			continue
		}
		src, err1 := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		tgt, err2 := strconv.ParseInt(strings.TrimSpace(f[3]), 10, 64)
		if err1 != nil {
			src = -1
		}
		if err2 != nil {
			tgt = -1
		}
		counts = append(counts, protocol.ImportCount{Name: f[1], Source: src, Target: tgt})
	}
	return counts
}

// InspectImage pulls the image if needed and returns its exposed TCP ports, lowest first. It refuses an
// image the service may not run (serviceImage).
func (r *Runtime) InspectImage(ctx context.Context, req protocol.InspectImageRequest, logf LogFunc) (*protocol.InspectImageResult, error) {
	if model.ImageByID(req.Image) {
		return nil, model.ErrImageByID
	}
	ref, auth := model.NamedImage(req.Image), req.PullAuth
	had := r.hasImage(ctx, ref)
	if req.Pull && !strings.Contains(ref, "@") && !localOnly(ref) {
		// The newest image the tag names, even if the node has an older one (ADR 0029).
		logf("system", "Pulling "+ref)
		err := r.pullImage(ctx, ref, auth, func(msg string) { logf("system", msg) })
		if err != nil {
			// An image that is in no registry (built here, or loaded from an offline bundle) runs
			// as the node has it.
			if _, ierr := r.docker.ImageInspect(ctx, ref); ierr != nil || ctx.Err() != nil {
				return nil, pullError(ref, auth != "", err)
			}
			logf("system", fmt.Sprintf("Could not pull %s (%v); using the image this server has", ref, err))
		} else {
			had = false // the name leads where the registry says now
		}
	} else {
		if !had {
			logf("system", "Pulling "+ref)
		}
		if err := r.ensureImageAuth(ctx, ref, auth); err != nil {
			return nil, err
		}
	}
	insp, err := r.docker.ImageInspect(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := r.refuseOthers(ctx, ref, req.ServiceID, had); err != nil {
		return nil, err
	}
	// An image of one processor only runs on a server of another as far as its first instruction:
	// a server of each kind joins one installation (a Mac beside a VPS, ADR 0088). Say so before
	// anything starts.
	if a := insp.Architecture; a != "" && a != goruntime.GOARCH {
		return nil, fmt.Errorf("%s is built for %s processors, and this server's is %s: run it on an %s server, "+
			"or pick a tag or image built for %s", ref, a, goruntime.GOARCH, a, goruntime.GOARCH)
	}
	res := &protocol.InspectImageResult{ExposedPorts: []int{}, Digest: repoDigest(ref, insp.RepoDigests), Architecture: insp.Architecture}
	if insp.Config != nil {
		for p := range insp.Config.ExposedPorts {
			port, proto, _ := strings.Cut(string(p), "/")
			if proto != "" && proto != "tcp" {
				continue
			}
			if n, err := strconv.Atoi(port); err == nil {
				res.ExposedPorts = append(res.ExposedPorts, n)
			}
		}
	}
	sort.Ints(res.ExposedPorts)
	if insp.Config != nil {
		res.Volumes = slices.Sorted(maps.Keys(insp.Config.Volumes))
	}
	return res, nil
}

// repoDigest is the registry digest an image was pulled by, for the repository ref names
// ("mysql:9.7" and "docker.io/library/mysql@sha256:…" are one repository). An image built
// locally has none.
func repoDigest(ref string, repoDigests []string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}
	if c, ok := named.(reference.Canonical); ok {
		return c.Digest().String()
	}
	for _, rd := range repoDigests {
		n, err := reference.ParseNormalizedNamed(rd)
		if err != nil {
			continue
		}
		if c, ok := n.(reference.Canonical); ok && n.Name() == named.Name() {
			return c.Digest().String()
		}
	}
	return ""
}

var dumpPositionRe = regexp.MustCompile(`CHANGE (?:REPLICATION SOURCE|MASTER) TO (?:SOURCE|MASTER)_LOG_FILE='([^']+)', (?:SOURCE|MASTER)_LOG_POS=(\d+)`)

// dumpBinlogPosition reads the binary log position a MySQL or MariaDB dump recorded (ADR 0036).
func dumpBinlogPosition(stderr string) (string, int64) {
	m := dumpPositionRe.FindStringSubmatch(stderr)
	if m == nil {
		return "", 0
	}
	pos, _ := strconv.ParseInt(m[2], 10, 64)
	return m[1], pos
}
