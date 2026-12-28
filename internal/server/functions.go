package server

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/codebundle"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Functions (ADR 0067): services whose source is a few files, run on a runtime image Servera
// publishes, without a build. The files are stored by hash in code_bundles; a service's config
// names its runtime and its files' hash.

// FunctionRuntime is a runtime a function can run on, as this release offers it.
type FunctionRuntime struct {
	Key  string `json:"key" enum:"bun,node,python,deno,go,php"`
	Name string `json:"name"`
	// Version is the runtime image's tag this release runs new functions on: the runtime's version
	// and Servera's revision of the image (images/functions/<key>/VERSION).
	Version  string            `json:"version"`
	Entry    string            `json:"entry" description:"The file the function starts from."`
	Starters []FunctionStarter `json:"starters" nullable:"false"`
}

// FunctionStarter is a new function's first files.
type FunctionStarter struct {
	Key   string            `json:"key" enum:"http,webhook,cron"`
	Name  string            `json:"name"`
	Files []codebundle.File `json:"files" nullable:"false"`
	// Cron is the schedule the starter is meant for; empty for one that answers requests.
	Cron string `json:"cron,omitempty"`
}

// functionRuntimes are this release's runtimes. Their versions match images/functions/*/VERSION
// (TestFunctionRuntimeVersions).
var functionRuntimes = []FunctionRuntime{
	{Key: model.RuntimeBun, Name: "Bun", Version: "1.3.14-1", Entry: "index.ts", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "index.ts", Content: bunHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "index.ts", Content: bunWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "index.ts", Content: bunCron}}},
	}},
	{Key: model.RuntimeNode, Name: "Node", Version: "24-1", Entry: "index.ts", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "index.ts", Content: nodeHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "index.ts", Content: nodeWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "index.ts", Content: nodeCron}}},
	}},
	{Key: model.RuntimePython, Name: "Python", Version: "3.13-1", Entry: "main.py", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "main.py", Content: pyHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "main.py", Content: pyWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "main.py", Content: pyCron}}},
	}},
	{Key: model.RuntimeDeno, Name: "Deno", Version: "2.9.9-1", Entry: "main.ts", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "main.ts", Content: denoHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "main.ts", Content: denoWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "main.ts", Content: denoCron}}},
	}},
	{Key: model.RuntimeGo, Name: "Go", Version: "1.27-1", Entry: "main.go", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "main.go", Content: goHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "main.go", Content: goWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "main.go", Content: goCron}}},
	}},
	{Key: model.RuntimePHP, Name: "PHP", Version: "8.4-1", Entry: "index.php", Starters: []FunctionStarter{
		{Key: "http", Name: "HTTP API", Files: []codebundle.File{{Path: "index.php", Content: phpHTTP}}},
		{Key: "webhook", Name: "Webhook receiver", Files: []codebundle.File{{Path: "index.php", Content: phpWebhook}}},
		{Key: "cron", Name: "Cron job", Cron: "0 * * * *", Files: []codebundle.File{{Path: "index.php", Content: phpCron}}},
	}},
}

func functionRuntime(key string) (FunctionRuntime, bool) {
	for _, r := range functionRuntimes {
		if r.Key == key {
			return r, true
		}
	}
	return FunctionRuntime{}, false
}

// functionImage is the runtime image a function runs on: SERVERA_FUNCTION_IMAGE with <runtime> and
// <version> filled in.
func (s *Server) functionImage(runtime, version string) string {
	ref := s.cfg.FunctionImage
	if ref == "" {
		ref = "ghcr.io/servera-build/servera-function-<runtime>:<version>"
	}
	if version == "" {
		r, _ := functionRuntime(runtime)
		version = r.Version
	}
	return strings.NewReplacer("<runtime>", runtime, "<version>", version).Replace(ref)
}

// functionMode is how a function's container runs: once for a cron, a worker that keeps running,
// or a server.
func functionMode(cfg model.ServiceConfig) string {
	switch {
	case cfg.Deploy.CronSchedule != "":
		return protocol.FunctionRun
	case cfg.Source.Mode == model.FunctionModeWorker:
		return protocol.FunctionWorker
	default:
		return protocol.FunctionServe
	}
}

// saveFunctionFiles stores files and returns their hash.
func (s *Server) saveFunctionFiles(ctx context.Context, files []codebundle.File) (string, error) {
	hash, archive, err := codebundle.Pack(files)
	if err != nil {
		return "", validationError{err}
	}
	if err := s.store.SaveBundle(ctx, hash, archive, codebundle.Size(files), len(files)); err != nil {
		return "", err
	}
	return hash, nil
}

// SaveBundle stores a function's files; files already stored are kept as they are.
func (s *Store) SaveBundle(ctx context.Context, hash string, archive []byte, size, files int) error {
	_, err := s.db.Exec(ctx, `INSERT INTO code_bundles (hash,archive,size,files) VALUES ($1,$2,$3,$4) ON CONFLICT (hash) DO NOTHING`,
		hash, archive, size, files)
	return err
}

// BundleArchive returns a function's files as stored, a gzipped tar.
func (s *Store) BundleArchive(ctx context.Context, hash string) ([]byte, error) {
	var b []byte
	err := s.db.QueryRow(ctx, `SELECT archive FROM code_bundles WHERE hash=$1`, hash).Scan(&b)
	return b, mapErr(err)
}

// FunctionFiles returns a function's files.
func (s *Store) FunctionFiles(ctx context.Context, hash string) ([]codebundle.File, error) {
	b, err := s.BundleArchive(ctx, hash)
	if err != nil {
		return nil, err
	}
	return codebundle.Unpack(b, hash)
}

// ---- API ----------------------------------------------------------------------------------------

func (s *Server) listFunctionRuntimes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, functionRuntimes)
}

// FunctionCode is a function's files in an environment, and what runs them.
type FunctionCode struct {
	Runtime        string            `json:"runtime" enum:"bun,node,python,deno,go,php"`
	RuntimeVersion string            `json:"runtimeVersion"`
	Bundle         string            `json:"bundle" description:"The sha256 of the files, as the service's config names them."`
	Files          []codebundle.File `json:"files" nullable:"false"`
	// From a repository (ADR 0067): its files are a folder of it, read-only here; they are the
	// latest deployment's, at its commit.
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`
	RootDir string `json:"rootDir,omitempty"`
	Commit  string `json:"commit,omitempty"`
}

func (s *Server) getFunctionCode(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	src := inst.Config.Source
	if src.Type != model.SourceCode {
		writeError(w, http.StatusUnprocessableEntity, "this service is not a function: its source is not code")
		return
	}
	out := FunctionCode{Runtime: src.Runtime, RuntimeVersion: src.RuntimeVersion, Bundle: src.Bundle, Files: []codebundle.File{},
		Repo: src.Repo, Branch: src.Branch, RootDir: src.RootDir}
	if src.Repo != "" {
		// The latest deployment that fetched them.
		if deps, err := s.store.ListDeployments(r.Context(), sv.ID, env.ID, 20); err == nil {
			for _, d := range deps {
				if d.Source.Bundle != "" {
					out.Bundle, out.Commit = d.Source.Bundle, d.Source.Commit
					break
				}
			}
		}
		src.Bundle = out.Bundle
	}
	if src.Bundle != "" {
		if out.Files, err = s.store.FunctionFiles(r.Context(), src.Bundle); err != nil {
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type putFunctionCodeRequest struct {
	serviceEnvParams
	Files []codebundle.File `json:"files" required:"true" description:"Every file of the function: a file left out is removed."`
	// Runtime moves the function to another runtime, or another version of it; empty keeps it.
	Runtime        string `json:"runtime,omitempty" enum:"bun,node,python,deno,go,php,"`
	RuntimeVersion string `json:"runtimeVersion,omitempty"`
	// Base makes the write safe between two people: it is refused when the code is another one by now.
	Base string `json:"base,omitempty" description:"The bundle the files were made from. With it, the write is refused (412) when somebody saved other code since."`
}

// putFunctionCode saves a function's files as its config's, like any change to its settings:
// deploying them is the next step (POST /services/{id}/deployments), or a change set's.
func (s *Server) putFunctionCode(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in putFunctionCodeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg := inst.Config
	if sv.Kind != "app" || (cfg.Source.Type != model.SourceCode && cfg.Source.Type != "") {
		writeError(w, http.StatusUnprocessableEntity, "only a function's code can be written: this service's source is not code")
		return
	}
	if cfg.Source.Repo != "" {
		writeError(w, http.StatusUnprocessableEntity, "this function's files are a folder of "+cfg.Source.Repo+": change them there, and a push deploys them")
		return
	}
	cfg.Source.Type = model.SourceCode
	if in.Runtime != "" && in.Runtime != cfg.Source.Runtime {
		cfg.Source.Runtime, cfg.Source.RuntimeVersion = in.Runtime, ""
	}
	if in.RuntimeVersion != "" {
		cfg.Source.RuntimeVersion = in.RuntimeVersion
	}
	if rt, ok := functionRuntime(cfg.Source.Runtime); ok && cfg.Source.RuntimeVersion == "" {
		cfg.Source.RuntimeVersion = rt.Version
	}
	if err := s.store.staysShared(r.Context(), sv, env.ID, cfg); err != nil {
		s.fail(w, err)
		return
	}
	hash, err := s.saveFunctionFiles(r.Context(), in.Files)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg.Source.Bundle = hash
	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	src := cfg.Source
	if cfg, err = s.store.ChangeInstanceConfig(r.Context(), sv.ID, env.ID, func(cfg *model.ServiceConfig) error {
		if now := cfg.Source.Bundle; in.Base != "" && now != in.Base && now != hash {
			return errStale
		}
		cfg.Source = src
		return nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "service.config.update", "service", &sv.ID, map[string]any{"environment": env.ID, "config": cfg})
	out := FunctionCode{Runtime: cfg.Source.Runtime, RuntimeVersion: cfg.Source.RuntimeVersion, Bundle: hash, Files: in.Files}
	writeJSON(w, http.StatusOK, out)
}

// newFunctionSource fills in a new function's source: the runtime's version, and its files (the
// given ones, or the runtime's first starter's).
func (s *Server) newFunctionSource(ctx context.Context, src *model.SourceConfig, files []codebundle.File, starter string) error {
	rt, ok := functionRuntime(src.Runtime)
	if !ok {
		return validationError{errors.New("source.runtime must be one of " + strings.Join(model.Runtimes, ", "))}
	}
	if src.RuntimeVersion == "" {
		src.RuntimeVersion = rt.Version
	}
	if src.Repo != "" {
		return nil // its files come from the repository at each deployment
	}
	if len(files) == 0 && src.Bundle == "" {
		files = rt.Starters[0].Files
		for _, st := range rt.Starters {
			if st.Key == starter {
				files = st.Files
			}
		}
	}
	if len(files) > 0 {
		hash, err := s.saveFunctionFiles(ctx, files)
		if err != nil {
			return err
		}
		src.Bundle = hash
	}
	return nil
}

// agentDownloadBundle serves a function's files to a node that runs a deployment of them: the
// files are not every node's to read.
func (s *Server) agentDownloadBundle(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	node, err := s.store.NodeByDownload(r.Context(), tok)
	if err != nil || tok == "" {
		http.Error(w, "invalid node token", http.StatusUnauthorized)
		return
	}
	hash := chiParam(r, "hash")
	var runs bool
	_ = s.store.db.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM deployments WHERE source->>'bundle'=$1
		AND (node_id=$2 OR $2 = ANY(replica_nodes)) AND status `+sqlIn(inUseStatuses())+`)`, hash, node.ID).Scan(&runs)
	if !runs {
		http.NotFound(w, r)
		return
	}
	b, err := s.store.BundleArchive(r.Context(), hash)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	_, _ = w.Write(b)
}

// ---- deploying ----------------------------------------------------------------------------------

// deployFunction resolves a function's runtime image on the node and prepares its files there, so
// the deployment shows the packages installed, and fails before anything is replaced when they
// cannot be (ADR 0067). It reports whether the deployment goes on.
func (d *deployer) deployFunction(ctx context.Context, dep *Deployment, cfg model.ServiceConfig, sv Service, nodeID uuid.UUID) bool {
	src := cfg.Source
	if !d.srv.hub.hasFeature(nodeID, protocol.FeatureFunctions) {
		d.fail(*dep, errors.New("this server's agent is older than functions: update Servera on it (Settings → Updates → Update Servers), then deploy again"))
		return false
	}
	var fromRepo *protocol.FetchFilesResult
	if src.Repo != "" {
		// The files are a folder of a repository, at the pushed commit or the branch's head.
		res, ok := d.fetchFunctionFiles(ctx, dep, src, nodeID)
		if !ok {
			return false
		}
		files := make([]codebundle.File, len(res.Files))
		for i, f := range res.Files {
			files[i] = codebundle.File(f)
		}
		hash, err := d.srv.saveFunctionFiles(ctx, files)
		if err != nil {
			d.fail(*dep, err)
			return false
		}
		src.Bundle, fromRepo = hash, res
	}
	if src.Bundle == "" {
		d.fail(*dep, errors.New("the function has no files yet: write them in its Code tab, or push them with servera functions push"))
		return false
	}
	if rt, ok := functionRuntime(src.Runtime); ok && src.RuntimeVersion == "" {
		src.RuntimeVersion = rt.Version // the newest this release runs
	}
	image := d.srv.functionImage(src.Runtime, src.RuntimeVersion)
	pull := !localRef(image)
	var insp protocol.InspectImageResult
	if err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestInspectImage, protocol.InspectImageRequest{Image: image, Pull: pull},
		func(lines []protocol.LogLine) {
			for _, l := range lines {
				d.logf(dep.ID, "build", "%s", l.Line)
			}
		}, &insp); err != nil {
		if !d.brokeOff(ctx, *dep, "build", tooLong) {
			d.fail(*dep, fmt.Errorf("pull the %s runtime: %w", src.Runtime, err))
		}
		return false
	}
	dep.Image = image
	if insp.Digest != "" && pull {
		dep.Image = pinImage(image, insp.Digest)
	}
	rt, _ := functionRuntime(src.Runtime)
	dep.Source = DeploymentSource{Runtime: src.Runtime, RuntimeVersion: src.RuntimeVersion, Bundle: src.Bundle,
		Message: firstNonEmpty(dep.Source.Message, "Function code")}
	if fromRepo != nil {
		dep.Source.Repo, dep.Source.Branch, dep.Source.Commit = src.Repo, src.Branch, fromRepo.Commit
		dep.Source.Message, dep.Source.AuthorName = fromRepo.Message, fromRepo.AuthorName
		dep.Source.AuthorLogin = githubLogin(fromRepo.AuthorEmail)
	}
	d.logf(dep.ID, "build", "Preparing the function's files on %s %s", rt.Name, src.RuntimeVersion)
	// The prepare is asked of the node now that the deployment names the files: the node may fetch
	// them only then.
	if err := d.srv.store.SetDeploymentBuilt(ctx, dep.ID, dep.Image, dep.Source); err != nil {
		d.fail(*dep, err)
		return false
	}
	var res protocol.PrepareFunctionResult
	printed := newTailBuffer(cronOutputMax)
	err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestPrepareFunction, protocol.PrepareFunctionRequest{
		DeploymentID: dep.ID.String(), Image: dep.Image, Function: d.srv.functionSpec(sv, cfg, src.Bundle),
	}, func(lines []protocol.LogLine) {
		out := make([]LogLine, len(lines))
		for i, l := range lines {
			out[i] = LogLine{TS: l.TS, Stream: "build", Line: l.Line}
			printed.WriteLine(l.Line)
		}
		_ = d.srv.store.AppendLogs(context.Background(), dep.ID, "build", out)
	}, &res)
	if err != nil {
		if d.brokeOff(ctx, *dep, "build", tooLong) {
			return false
		}
		d.fail(*dep, prepareFailure(err, printed))
		return false
	}
	if !res.Prepared {
		d.logf(dep.ID, "build", "These files were prepared on this server already")
	}
	return true
}

// prepareFailure is why a function's files could not be prepared: with the line that tells, when the
// prepare itself ended badly.
func prepareFailure(err error, out *tailBuffer) error {
	why := tellingLine(out.last(40))
	if why == "" || !strings.Contains(err.Error(), "preparing the function failed") {
		return err
	}
	return fmt.Errorf("%w%s%s", err, lastPrinted, why)
}

// codeMessage names a new deployment of a function's files, which have no commit to do it, by what they
// change from the deployment before: "index.ts +3 −1", "4 files +80 −2". Files that were deployed last
// keep the name they had then.
func (s *Server) codeMessage(ctx context.Context, serviceID, envID uuid.UUID, bundle string) string {
	deps, err := s.store.ListDeployments(ctx, serviceID, envID, 20)
	if err != nil {
		return ""
	}
	var was []codebundle.File
	if i := slices.IndexFunc(deps, func(d Deployment) bool { return d.Config.Source.Bundle != "" }); i >= 0 {
		before := deps[i]
		if before.Config.Source.Bundle == bundle {
			return before.Source.Message
		}
		if was, err = s.store.FunctionFiles(ctx, before.Config.Source.Bundle); err != nil {
			return ""
		}
	}
	is, err := s.store.FunctionFiles(ctx, bundle)
	if err != nil {
		return ""
	}
	return changeOf(was, is)
}

// changeOf says in a few words what changed between two versions of a function's files.
func changeOf(was, is []codebundle.File) string {
	texts := map[string][2]string{} // what each path had, and has
	for _, f := range was {
		texts[f.Path] = [2]string{f.Content}
	}
	for _, f := range is {
		texts[f.Path] = [2]string{texts[f.Path][0], f.Content}
	}
	var paths []string
	added, removed := 0, 0
	for _, path := range slices.Sorted(maps.Keys(texts)) {
		if t := texts[path]; t[0] != t[1] {
			paths = append(paths, path)
			a, r := changedLines(t[0], t[1])
			added, removed = added+a, removed+r
		}
	}
	what := plural(len(paths), "file")
	switch len(paths) {
	case 0:
		return ""
	case 1, 2:
		what = strings.Join(paths, " and ")
	}
	if added > 0 {
		what += fmt.Sprintf(" +%d", added)
	}
	if removed > 0 {
		what += fmt.Sprintf(" −%d", removed)
	}
	return what
}

// changedLines counts the lines a diff of two texts adds and removes.
func changedLines(was, is string) (added, removed int) {
	a, b := linesOf(was), linesOf(is)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	// The most lines both have in the same order stay; in a text rewritten at this length, none.
	stay := make([]int, len(b)+1)
	if len(a)*len(b) <= 4_000_000 {
		for _, line := range a {
			corner := 0
			for j, other := range b {
				above := stay[j+1]
				if line == other {
					stay[j+1] = corner + 1
				} else {
					stay[j+1] = max(above, stay[j])
				}
				corner = above
			}
		}
	}
	return len(b) - stay[len(b)], len(a) - stay[len(b)]
}

func linesOf(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// functionSpec is what an agent needs to run a function's files.
func (s *Server) functionSpec(sv Service, cfg model.ServiceConfig, bundle string) protocol.Function {
	return protocol.Function{Bundle: bundle, Runtime: cfg.Source.Runtime, Project: sv.ProjectID.String(), Mode: functionMode(cfg)}
}

// localRef reports whether an image reference names no registry: an image built on the server
// (the dev stack's runtimes), never pulled.
func localRef(ref string) bool {
	first, _, ok := strings.Cut(imageName(ref), "/")
	return ok && !strings.ContainsAny(first, ".:") && first != "localhost" && first != "docker.io"
}

// ---- invoking -----------------------------------------------------------------------------------

type invokeFunctionRequest struct {
	serviceEnvParams
	Method  string            `json:"method,omitempty" description:"GET by default."`
	Path    string            `json:"path,omitempty" description:"Starts with /, may carry a query; / by default."`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// FunctionAnswer is what a function answered an invocation.
type FunctionAnswer struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers" nullable:"false"`
	Body       string            `json:"body"`
	Truncated  bool              `json:"truncated,omitempty" description:"The body was longer than 256 KiB and was cut."`
	DurationMS int64             `json:"durationMs"`
}

// invokeFunction sends one request to a function's running container, through its server's agent,
// without a domain: the dashboard's Test panel and servera functions invoke (ADR 0067).
func (s *Server) invokeFunction(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in invokeFunctionRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Path == "" {
		in.Path = "/"
	}
	if !strings.HasPrefix(in.Path, "/") || len(in.Body) > 1<<20 {
		writeError(w, http.StatusUnprocessableEntity, "the path starts with /, and the body is at most 1 MiB")
		return
	}
	dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID)
	if err != nil || dep.NodeID == nil {
		writeError(w, http.StatusConflict, "the function is not running: deploy it first")
		return
	}
	cfg := dep.Config.Defaults()
	if dep.Source.Bundle == "" || functionMode(cfg) != protocol.FunctionServe {
		writeError(w, http.StatusUnprocessableEntity, "only a function that answers HTTP requests can be invoked; a cron or worker function runs on its own")
		return
	}
	node := *dep.NodeID
	if len(dep.ReplicaNodes) > 0 {
		node = dep.ReplicaNodes[0]
	}
	vars, _ := s.store.DeploymentEnv(r.Context(), dep.ID)
	var res protocol.InvokeResult
	if err := s.hub.RequestOK(r.Context(), node, protocol.RequestInvoke, protocol.InvokeRequest{
		Container: workloadName(sv.Slug, dep.ID, 0), Network: networkName(env.ID), Port: servicePort(cfg.Networking.Port, vars),
		Method: in.Method, Path: in.Path, Headers: in.Headers, Body: in.Body,
	}, nil, &res); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, &sv.ProjectID, "service.invoke", "service", &sv.ID, map[string]any{"environment": env.ID, "method": in.Method, "path": in.Path, "status": res.Status})
	writeJSON(w, http.StatusOK, FunctionAnswer(res))
}

// ---- serverless ------------------------------------------------------------------------------

// serverlessPlan is how one serverless function's deployment runs (ADR 0067, phase 2): its spec for
// the home server's gateway, and the gateway's address once the home agent has said where it is.
type serverlessPlan struct {
	spec   protocol.Serverless
	home   uuid.UUID
	gwAddr string // ip:port; "" until known, and the function is reached directly meanwhile
}

// gatewayPortBase is where gateway ports start: one per serverless function of an environment, on
// the agent's address on that environment's network.
const gatewayPortBase = 20000

// planServerless finds the deployments that run serverless: a function that answers requests, with
// a scale, on a server whose agent has a gateway, without a volume.
func (s *Server) planServerless(plan []planDeployment, snap *clusterSnapshot) map[uuid.UUID]*serverlessPlan {
	out := map[uuid.UUID]*serverlessPlan{}
	byEnv := map[uuid.UUID][]planDeployment{}
	for _, d := range plan {
		cfg := d.Config.Defaults()
		if d.Source.Bundle == "" || cfg.Deploy.Scale == nil || functionMode(cfg) != protocol.FunctionServe || d.NodeID == nil ||
			len(snap.volumesOf(d.Deployment)) > 0 || !s.hub.hasFeature(*d.NodeID, protocol.FeatureGateway) {
			continue
		}
		byEnv[d.EnvironmentID] = append(byEnv[d.EnvironmentID], d)
	}
	for envID, deps := range byEnv {
		// Ports by service, stable while the environment's functions stay: a hash, then the next
		// free one, in service order.
		services := map[uuid.UUID]bool{}
		for _, d := range deps {
			services[d.ServiceID] = true
		}
		ids := make([]uuid.UUID, 0, len(services))
		for id := range services {
			ids = append(ids, id)
		}
		port := gatewayPorts(ids)
		for _, d := range deps {
			sc := d.Config.Defaults().Deploy.Scale.Defaults()
			pause := sc.PauseAfterSeconds
			if pause < 0 {
				pause = 0
			}
			sp := &serverlessPlan{home: *d.NodeID, spec: protocol.Serverless{GatewayPort: port[d.ServiceID], AppPort: d.port,
				MinInstances: sc.MinInstances, MaxInstances: sc.MaxInstances, Concurrency: sc.Concurrency,
				PauseAfter: pause, StopAfter: sc.StopAfterSeconds, TimeoutSeconds: sc.TimeoutSeconds}}
			if st, ok := s.hub.NodeStatus(*d.NodeID); ok {
				if ip := st.NetworkAddrs[networkName(envID)]; ip != "" {
					sp.gwAddr = net.JoinHostPort(ip, strconv.Itoa(sp.spec.GatewayPort))
				}
			}
			out[d.ID] = sp
		}
	}
	return out
}

// FunctionActivity is what a serverless function is doing now, from its home server's gateway.
type FunctionActivity struct {
	Serverless bool `json:"serverless" description:"Whether a gateway runs it on demand; false: it runs like any service."`
	protocol.FunctionStatus
}

func (s *Server) getFunctionActivity(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := FunctionActivity{FunctionStatus: protocol.FunctionStatus{ServiceID: sv.ID.String(), EnvironmentID: env.ID.String(), Recent: []protocol.Invocation{}}}
	dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID)
	if err != nil || dep.NodeID == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if st, ok := s.hub.NodeStatus(*dep.NodeID); ok {
		for _, f := range st.Functions {
			if f.ServiceID == sv.ID.String() && f.EnvironmentID == env.ID.String() {
				out.Serverless, out.FunctionStatus = true, f
				out.LastError = startFailure(f.LastError)
				if out.Recent == nil {
					out.Recent = []protocol.Invocation{}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// startFailure is why an instance did not start, with the one line of its output that tells instead
// of the last few, which the agent sends in a row.
func startFailure(why string) string {
	how, printed, ok := strings.Cut(why, " while starting: ")
	if !ok {
		return why
	}
	return how + " while starting" + lastPrinted + tellingLine(strings.Split(printed, " | "))
}

// idleFunctions are an environment's serverless functions that run no instance now, by service,
// from their gateways' reports.
func (s *Server) idleFunctions(envID uuid.UUID) map[[2]uuid.UUID]bool {
	out := map[[2]uuid.UUID]bool{}
	if s.hub == nil {
		return out
	}
	for _, n := range s.hub.OnlineNodes() {
		st, ok := s.hub.NodeStatus(n)
		if !ok {
			continue
		}
		for _, f := range st.Functions {
			sid, err1 := uuid.Parse(f.ServiceID)
			eid, err2 := uuid.Parse(f.EnvironmentID)
			if err1 == nil && err2 == nil && (envID == uuid.Nil || eid == envID) && f.Running == 0 && f.Starting == 0 {
				out[[2]uuid.UUID{sid, eid}] = true
			}
		}
	}
	return out
}

// gatewayPorts gives each of an environment's serverless functions a port on the agent's address:
// a hash of the service, then the next free one in service order, so a function keeps its port
// while the environment's functions stay.
func gatewayPorts(ids []uuid.UUID) map[uuid.UUID]int {
	ids = slices.Clone(ids)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	taken, port := map[int]bool{}, map[uuid.UUID]int{}
	for _, id := range ids {
		h := fnv.New32a()
		_, _ = h.Write(id[:])
		p := gatewayPortBase + int(h.Sum32()%10000)
		for taken[p] {
			p = gatewayPortBase + (p-gatewayPortBase+1)%10000
		}
		taken[p], port[id] = true, p
	}
	return port
}

// fetchFunctionFiles asks the node for the function's folder of its repository, as a build
// fetches its source: with the workspace's credentials, and over plain HTTP only through a Git
// server an administrator connected (ADR 0044).
func (d *deployer) fetchFunctionFiles(ctx context.Context, dep *Deployment, src model.SourceConfig, nodeID uuid.UUID) (*protocol.FetchFilesResult, bool) {
	repoURL, _ := model.NormalizeRepoURL(src.Repo)
	cred := d.srv.fetchCredential(ctx, d.srv.workspaceOfService(ctx, dep.ServiceID), src.Repo)
	if strings.HasPrefix(repoURL, "http://") && cred.conn == nil {
		d.fail(*dep, fmt.Errorf("cannot fetch %s: a plain http:// repository is fetched only from a Git server connected in Settings → Sources and given to this workspace", repoURL))
		return nil, false
	}
	var res protocol.FetchFilesResult
	err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestFetchFiles, protocol.FetchFilesRequest{
		DeploymentID: dep.ID.String(), RepoURL: repoURL, Branch: src.Branch, Commit: dep.Source.Commit, RootDir: src.RootDir,
		GitToken: cred.token, GitUser: cred.user,
	}, func(lines []protocol.LogLine) {
		for _, l := range lines {
			d.logf(dep.ID, "build", "%s", l.Line)
		}
	}, &res)
	if err != nil {
		if !d.brokeOff(ctx, *dep, "build", tooLong) {
			d.fail(*dep, err)
		}
		return nil, false
	}
	return &res, true
}
