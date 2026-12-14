package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/tayfunerbilen/servera/internal/catalog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// Redis databases run Valkey's bundle by default (ADR 0027), and any Redis or Valkey image
// otherwise. Before an image replaces a running database, a deployment checks it can load the
// data: the image's own check-rdb reads the snapshot on the volume (a server never loads what a
// newer one wrote), and a module whose data the database holds must be in the image (a server
// does not start on data of a type it does not know). The check runs before the database stops.

// redisModuleOf names the module a module file loads, as MODULE LIST reports it.
func redisModuleOf(file string) string {
	base := strings.TrimSuffix(path.Base(file), ".so")
	switch base {
	case "libjson", "rejson", "librejson":
		return "json"
	case "libsearch", "redisearch", "libredisearch":
		return "search"
	case "libvalkey_bloom", "redisbloom", "libredisbloom":
		return "bf"
	case "libvalkey_ldap":
		return "ldap"
	case "redistimeseries", "libredistimeseries":
		return "timeseries"
	}
	return strings.TrimPrefix(base, "lib")
}

// redisModuleData says how to find a module's data: a key type (SCAN TYPE), or a command listing
// what it holds. A module absent here holds no data (ldap) or is unknown.
var redisModuleData = map[string]struct{ keyType, list string }{
	"json":       {keyType: "ReJSON-RL"},
	"ReJSON":     {keyType: "ReJSON-RL"},
	"bf":         {keyType: "bloomfltr"},
	"timeseries": {keyType: "TSDB-TYPE"},
	"search":     {list: "FT._LIST"},
}

var (
	loadModuleRe   = regexp.MustCompile(`--loadmodule\s+(\S+)`)
	redisManagedRe = regexp.MustCompile(`^exec (bundle-docker-entrypoint\.sh |docker-entrypoint\.sh )?(valkey|redis)-server `)
)

// redisStartCommand fits Servera's command to an image, Valkey or Redis: the image's own server,
// through the bundle's entrypoint (its modules) where the image has it, else the official
// entrypoint (which drops to the image's user). A command of the person's own is left alone.
func redisStartCommand(cmd string, probe protocol.RedisProbeResult) string {
	if !redisManagedRe.MatchString(cmd) || (probe.Server != "valkey-server" && probe.Server != "redis-server") {
		return cmd
	}
	ep := ""
	switch {
	case probe.Bundle:
		ep = "bundle-docker-entrypoint.sh "
	case probe.Entrypoint:
		ep = "docker-entrypoint.sh "
	}
	return redisManagedRe.ReplaceAllString(cmd, "exec "+ep+probe.Server+" ")
}

// redisBuiltIn are the modules Redis 8 and later build in and load by themselves.
var redisBuiltIn = []string{"bf", "json", "search", "timeseries", "vectorset"}

// canonicalModule is one name per module across the families: Redis reports its JSON module as
// ReJSON, Valkey's bundle as json; both hold the same ReJSON-RL type.
func canonicalModule(name string) string {
	if name == "ReJSON" {
		return "json"
	}
	return name
}

// redisModulesLoaded are the modules a start command loads on an image.
func redisModulesLoaded(cmd string, probe protocol.RedisProbeResult) []string {
	var out []string
	if probe.Server == "redis-server" && pgMajorAtLeast(strings.Split(probe.Version, ".")[0], 8) {
		out = append(out, redisBuiltIn...)
	}
	if probe.Bundle && strings.Contains(cmd, "bundle-docker-entrypoint.sh") {
		for _, f := range probe.Modules {
			out = append(out, redisModuleOf(f))
		}
	}
	for _, m := range loadModuleRe.FindAllStringSubmatch(cmd, -1) {
		out = append(out, redisModuleOf(m[1]))
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// redisImageProblem is why an image cannot load the data, or nil. inUse are the modules whose
// data the database holds (nil when it could not be asked).
func redisImageProblem(image string, probe protocol.RedisProbeResult, loaded, inUse []string) error {
	keep := "The database keeps running on its current image."
	if probe.RDB != "" && !probe.RDBOK {
		why := probe.RDBError
		if why == "" {
			why = "check-rdb could not read it"
		}
		return fmt.Errorf("%s (%s %s) cannot load the data on the volume (%s, written as %s): %s. A server loads data written by the same or an older version of its own family. %s",
			image, strings.TrimSuffix(probe.Server, "-server"), probe.Version, probe.RDB, probe.RDBMagic, why, keep)
	}
	var missing []string
	for _, m := range inUse {
		if !slices.ContainsFunc(loaded, func(l string) bool { return canonicalModule(l) == canonicalModule(m) }) {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the database holds data of the %s module, which %s does not load: the server would not start on it. Use an image with the module (Valkey's bundle has json, search and bf; Redis 8 also timeseries and vectorset), or delete that data first. %s",
			strings.Join(missing, ", "), image, keep)
	}
	return nil
}

// redisModulesInUse are the loaded modules of the running server that hold data. keep are the
// modules the next image loads: only the others are looked for.
func (s *Server) redisModulesInUse(ctx context.Context, t *dbTarget, keep []string) ([]string, error) {
	loaded, err := s.redisModuleList(ctx, t)
	if err != nil {
		return nil, err
	}
	var inUse []string
	for _, m := range loaded {
		if slices.Contains(keep, m) {
			continue
		}
		d, ok := redisModuleData[m]
		if !ok {
			continue
		}
		script := redisHasTypeScript
		arg := d.keyType
		if d.list != "" {
			script, arg = redisListScript, d.list
		}
		res, err := s.dbExec(ctx, t, []string{"sh", "-c", script, "sh", arg}, nil, "", 10*time.Minute)
		if err == nil && res.ExitCode != 0 {
			err = errors.New(strings.TrimSpace(res.Stderr))
		}
		if err != nil {
			// The module is loaded and the image drops it: not knowing is a reason to stop.
			return nil, fmt.Errorf("could not check whether the database holds data of the %s module, which the image does not load: %w. The database keeps running on its current image", m, err)
		}
		if strings.TrimSpace(res.Stdout) != "" {
			inUse = append(inUse, m)
		}
	}
	return inUse, nil
}

// redisHasTypeScript prints one key of the type $1, walking the keyspace in steps (SCAN ... TYPE,
// which valkey-cli's --scan cannot filter by). Any answer that is not a SCAN reply is an error:
// a check that cannot run must not read as "no data".
const redisHasTypeScript = `c=$(command -v valkey-cli || command -v redis-cli)
cur=0
while :; do
  out=$(REDISCLI_AUTH="$REDIS_PASSWORD" "$c" --no-auth-warning SCAN "$cur" COUNT 1000 TYPE "$1") || exit 1
  cur=$(printf '%s\n' "$out" | head -n 1)
  case "$cur" in ''|*[!0-9]*) printf '%s\n' "$out" >&2; exit 1 ;; esac
  key=$(printf '%s\n' "$out" | sed -n '2p')
  if [ -n "$key" ]; then echo "$key"; exit 0; fi
  [ "$cur" = 0 ] && exit 0
done`

// redisListScript prints the first entry a listing command ($1) returns.
const redisListScript = `c=$(command -v valkey-cli || command -v redis-cli)
out=$(REDISCLI_AUTH="$REDIS_PASSWORD" "$c" --no-auth-warning "$1") || exit 1
case "$out" in ERR*|WRONGTYPE*|NOPERM*) printf '%s\n' "$out" >&2; exit 1 ;; esac
printf '%s\n' "$out" | head -n 1`

// redisModuleList is MODULE LIST's names on the running server.
func (s *Server) redisModuleList(ctx context.Context, t *dbTarget) ([]string, error) {
	res, err := s.dbExec(ctx, t, redisCmd("MODULE", "LIST"), nil, "", 30*time.Second)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, errors.New(strings.TrimSpace(res.Stderr))
	}
	out := []string{}
	lines := strings.Split(strings.ReplaceAll(res.Stdout, "\r", ""), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "name" {
			if n := strings.TrimSpace(lines[i+1]); n != "" && n != "lua" { // lua is built in
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Server) redisProbe(ctx context.Context, nodeID uuid.UUID, req protocol.RedisProbeRequest) (protocol.RedisProbeResult, error) {
	var res protocol.RedisProbeResult
	err := s.hub.RequestOK(ctx, nodeID, protocol.RequestRedisProbe, req, nil, &res)
	return res, err
}

// checkRedisImage refuses an image that cannot load the database's data, and fits the start
// command to the image (see above).
func (d *deployer) checkRedisImage(ctx context.Context, dep *Deployment, cfg *model.ServiceConfig, sv Service, nodeID uuid.UUID) error {
	if sv.Kind != "database" || engineOf(sv.Template) != "redis" {
		return nil
	}
	vols, err := d.srv.store.ServiceVolumes(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil || len(vols) == 0 {
		return err
	}
	// The running database, when it answers: what it holds is compared with the image.
	var running *dbTarget
	if active, err := d.srv.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID); err == nil && active.NodeID != nil && active.Status == StatusActive {
		envRow, _ := d.srv.store.GetEnvironment(ctx, dep.EnvironmentID)
		t := &dbTarget{sv: sv, env: envRow, dep: active, engine: "redis"}
		if _, err := d.srv.redisModuleList(ctx, t); err != nil {
			// Stopped or crashing: there is nothing to compare with but the files.
			d.logf(dep.ID, "build", "warning: the running database does not answer, so only its files are checked: %v", err)
		} else {
			running = t
		}
	}
	if running != nil && (running.dep.Image != dep.Image || running.dep.Config.Deploy.StartCommand != cfg.Deploy.StartCommand) {
		// All the data in one snapshot, so the image's check-rdb reads every key: an AOF's
		// increments are commands (a module's among them, even of keys since deleted) that the
		// next server replays.
		d.logf(dep.ID, "build", "Compacting the data into one snapshot for the check")
		if err := d.srv.redisCompact(ctx, running); err != nil {
			return fmt.Errorf("could not compact the data before checking the image: %w. The database keeps running on its current image", err)
		}
	}
	probe, err := d.srv.redisProbe(ctx, nodeID, protocol.RedisProbeRequest{Image: dep.Image, Volume: vols[0].DockerName()})
	if err != nil {
		if strings.Contains(err.Error(), "unknown request kind") {
			d.logf(dep.ID, "build", "warning: %v; upgrade the node to have images checked before they replace a database", errProbeUnsupported)
			return nil
		}
		return fmt.Errorf("check the image: %w", err)
	}
	if cmd := redisStartCommand(cfg.Deploy.StartCommand, probe); cmd != cfg.Deploy.StartCommand {
		cfg.Deploy.StartCommand = cmd
		dep.Config.Deploy.StartCommand = cmd
		if err := d.srv.store.SetDeploymentConfig(ctx, dep.ID, dep.Config); err != nil {
			return err
		}
	}
	loaded := redisModulesLoaded(cfg.Deploy.StartCommand, probe)
	mods := "no modules"
	if len(loaded) > 0 {
		mods = "modules " + strings.Join(loaded, ", ")
	}
	d.logf(dep.ID, "build", "%s %s with %s", strings.TrimSuffix(probe.Server, "-server"), probe.Version, mods)
	var inUse []string
	if running != nil {
		if inUse, err = d.srv.redisModulesInUse(ctx, running, loaded); err != nil {
			return err
		}
	}
	return redisImageProblem(imageName(dep.Image), probe, loaded, inUse)
}

// redisCompactScript rewrites the AOF (or saves the snapshot, without AOF) and waits for it.
const redisCompactScript = `c=$(command -v valkey-cli || command -v redis-cli)
a() { REDISCLI_AUTH="$REDIS_PASSWORD" "$c" --no-auth-warning "$@"; }
if a INFO persistence | tr -d '\r' | grep -q '^aof_enabled:1'; then a BGREWRITEAOF >/dev/null 2>&1 || true; k=aof; else a BGSAVE >/dev/null 2>&1 || true; k=rdb; fi
i=0
while :; do
  info=$(a INFO persistence | tr -d '\r') || exit 1
  if [ "$k" = aof ]; then
    if printf '%s\n' "$info" | grep -q '^aof_rewrite_in_progress:0' && printf '%s\n' "$info" | grep -q '^aof_rewrite_scheduled:0'; then
      printf '%s\n' "$info" | grep -q '^aof_last_bgrewrite_status:ok' || { echo "the AOF rewrite failed (is the volume full?)" >&2; exit 1; }
      exit 0
    fi
  elif printf '%s\n' "$info" | grep -q '^rdb_bgsave_in_progress:0'; then
    printf '%s\n' "$info" | grep -q '^rdb_last_bgsave_status:ok' || { echo "the snapshot failed (is the volume full?)" >&2; exit 1; }
    exit 0
  fi
  i=$((i+1)); [ $i -gt 900 ] && { echo "it did not finish within 15 minutes" >&2; exit 1; }
  sleep 1
done`

func (s *Server) redisCompact(ctx context.Context, t *dbTarget) error {
	res, err := s.dbExec(ctx, t, []string{"sh", "-c", redisCompactScript}, nil, "", 16*time.Minute)
	if err == nil && res.ExitCode != 0 {
		err = errors.New(strings.TrimSpace(res.Stderr))
	}
	return err
}

// ---- version and update ------------------------------------------------------------------------

type RedisVersionInfo struct {
	Server      string   `json:"server"`  // valkey or redis
	Version     string   `json:"version"` // e.g. 9.2.1
	Image       string   `json:"image"`
	Modules     []string `json:"modules" nullable:"false"` // loaded, as MODULE LIST names them
	UpdateImage string   `json:"updateImage"`              // Valkey's bundle to move to, else ""
	// Support is how long the running release is supported (ADR 0029).
	Support *catalog.Support `json:"support,omitempty"`
}

var redisInfoRe = regexp.MustCompile(`(?m)^(valkey_version|redis_version|server_name):(\S+)`)

func (s *Server) redisVersionInfo(ctx context.Context, t *dbTarget) (*RedisVersionInfo, error) {
	res, err := s.dbExec(ctx, t, redisCmd("INFO", "server"), nil, "", 30*time.Second)
	if err != nil {
		return nil, err
	}
	info := &RedisVersionInfo{Server: "redis", Image: imageName(t.dep.Image), Modules: []string{}}
	for _, m := range redisInfoRe.FindAllStringSubmatch(strings.ReplaceAll(res.Stdout, "\r", ""), -1) {
		switch m[1] {
		case "valkey_version":
			info.Server, info.Version = "valkey", m[2]
		case "redis_version":
			if info.Version == "" {
				info.Version = m[2]
			}
		case "server_name":
			info.Server = m[2]
		}
	}
	if mods, err := s.redisModuleList(ctx, t); err == nil {
		info.Modules = mods
	}
	// The newest image of the database's own family, unless it runs it or a newer server: a
	// server only loads data written by the same or an older version. Redis stays Redis, at its
	// long-term series; Valkey moves to the bundle of its newest major.
	switch info.Server {
	case "redis":
		if target := redisImage(redisLatest); info.Image != target && versionBefore(info.Version, redisLatest) {
			info.UpdateImage = target
		}
	default:
		if target := valkeyImage(valkeyLatest); info.Image != target && (info.Server != "valkey" || !pgMajorAtLeast(strings.Split(info.Version, ".")[0], mustAtoi(valkeyLatest)+1)) {
			info.UpdateImage = target
		}
	}
	info.Support = supportOf(info.Server, info.Version)
	return info, nil
}

// versionBefore says whether a dotted version is older than a series (7.4.2 before 8.2).
func versionBefore(version, series string) bool {
	v, s := strings.Split(version, "."), strings.Split(series, ".")
	for i := range s {
		if i >= len(v) {
			return true
		}
		a, b := mustAtoi(v[i]), mustAtoi(s[i])
		if a != b {
			return a < b
		}
	}
	return false
}

// redisUpdateImage moves a database to the newest image of its family: a change to deploy, checked then.
func (s *Server) redisUpdateImage(w http.ResponseWriter, r *http.Request, t *dbTarget) {
	info, err := s.redisVersionInfo(r.Context(), t)
	if err != nil {
		s.fail(w, err)
		return
	}
	if info.UpdateImage == "" {
		s.fail(w, conflictError{errors.New("the database runs the current image")})
		return
	}
	inst, err := s.store.GetInstance(r.Context(), t.sv.ID, t.env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg := inst.Config
	cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: info.UpdateImage}
	// Servera's own command moves to the image's server and entrypoint: Valkey's bundle loads its
	// modules through its own; Redis's official entrypoint drops to the redis user.
	if redisManagedRe.MatchString(cfg.Deploy.StartCommand) {
		to := "exec bundle-docker-entrypoint.sh valkey-server "
		if info.Server == "redis" {
			to = "exec docker-entrypoint.sh redis-server "
		}
		cfg.Deploy.StartCommand = redisManagedRe.ReplaceAllString(cfg.Deploy.StartCommand, to)
	}
	if err := s.store.UpdateInstanceConfig(r.Context(), t.sv.ID, t.env.ID, cfg); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.update_image", "service", &t.sv.ID, map[string]string{"image": info.UpdateImage})
	writeJSON(w, http.StatusOK, dbUpdateImageResponse{Image: info.UpdateImage})
}
