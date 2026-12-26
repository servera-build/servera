package agent

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/containerd/platforms"
	bk "github.com/moby/buildkit/client"
	"github.com/moby/buildkit/client/llb"
	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/secrets/secretsprovider"
	"github.com/moby/moby/client"
	specs "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/railwayapp/railpack/buildkit"
	"github.com/railwayapp/railpack/core"
	rpapp "github.com/railwayapp/railpack/core/app"
	"github.com/tonistiigi/fsutil"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Builder turns a Git repository into a container image using BuildKit, with either
// Railpack (zero-config) or the repository's Dockerfile. The image is loaded into the
// node's Docker engine.
type Builder struct {
	BuildKitAddr string // e.g. unix:///run/buildkit/buildkitd.sock
	WorkDir      string // scratch space for checkouts
	Docker       *client.Client
	// ServerHTTP, Client and Bearer let the builder download uploaded source archives. ServerURL, when
	// set, gives the control plane's address at the moment of a download: the one the agent is
	// connected through, which can move (ADR 0095).
	ServerHTTP string
	ServerURL  func() string
	Client     *http.Client  // http.DefaultClient if nil
	Bearer     func() string // what it shows; nothing if nil
}

func (b *Builder) serverBase() string {
	if b.ServerURL != nil {
		return b.ServerURL()
	}
	return b.ServerHTTP
}

// LogFunc receives build output line by line.
type LogFunc func(stream, line string)

func (b *Builder) Build(ctx context.Context, req protocol.BuildRequest, logf LogFunc) (*protocol.BuildResult, error) {
	dir, err := os.MkdirTemp(b.WorkDir, "build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	var commit, message string
	var author gitAuthor
	if req.ArchiveID != "" {
		logf("system", "Fetching uploaded source")
		n, err := b.fetchArchive(ctx, req.ArchiveID, req.ArchiveSHA256, dir)
		if err != nil {
			return nil, fmt.Errorf("uploaded source: %w", err)
		}
		logf("system", fmt.Sprintf("Unpacked %d files", n))
	} else {
		logf("system", fmt.Sprintf("Cloning %s (%s)", redactURL(req.RepoURL), firstNonEmpty(req.Commit, req.Branch, "default branch")))
		var err error
		commit, message, author, err = gitCheckout(ctx, dir, req, logf)
		if err != nil {
			return nil, err
		}
		logf("system", fmt.Sprintf("Checked out %s %s", shortSHA(commit), message))
	}

	// The source is untrusted: a symlink to a path outside it (say /var/lib/servera) must not
	// let this process read node files while it prepares the build.
	srcDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	removed, err := removeEscapingSymlinks(srcDir)
	if err != nil {
		return nil, fmt.Errorf("inspect source: %w", err)
	}
	for i, r := range removed {
		if i == 10 {
			logf("system", fmt.Sprintf("warning: removed %d more symlinks that point outside the source", len(removed)-10))
			break
		}
		logf("system", "warning: removed symlink "+r+": it points outside the source")
	}

	appDir := srcDir
	if req.RootDir != "" {
		appDir, err = containedPath(srcDir, req.RootDir)
		if err != nil {
			return nil, fmt.Errorf("root directory %q does not exist in the repository", req.RootDir)
		}
		if st, err := os.Stat(appDir); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("root directory %q does not exist in the repository", req.RootDir)
		}
	}

	// railway.json / railway.toml in the source override the service's build settings.
	codeCfg, err := model.ReadCodeConfig(appDir)
	if err != nil {
		return nil, err
	}
	if codeCfg != nil {
		req.Builder, req.DockerfilePath, req.BuildCommand = codeCfg.BuildOverrides(req.Builder, req.DockerfilePath, req.BuildCommand)
		if codeCfg.Deploy.StartCommand != "" {
			req.StartCommand = codeCfg.Deploy.StartCommand
		}
		logf("system", "Using settings from "+codeCfg.File)
		if len(codeCfg.Deploy.Ignored) > 0 {
			logf("system", "Ignoring unsupported "+codeCfg.File+" deploy keys: "+strings.Join(codeCfg.Deploy.Ignored, ", "))
		}
	}

	builder := req.Builder
	dockerfile := firstNonEmpty(req.DockerfilePath, "Dockerfile")
	if builder == "" {
		if _, err := os.Stat(filepath.Join(appDir, dockerfile)); err == nil {
			builder = model.BuilderDockerfile
		} else {
			builder = model.BuilderRailpack
		}
	}
	var staticDir string
	if builder == model.BuilderStatic {
		if staticDir, err = staticRoot(appDir, req.StaticDir); err != nil {
			return nil, err
		}
		// Railpack's staticfile provider serves RAILPACK_STATIC_FILE_ROOT.
		req.Env = staticEnv(req.Env, staticDir)
	}

	bkc, err := bk.New(ctx, b.BuildKitAddr)
	if err != nil {
		return nil, fmt.Errorf("connect to buildkit: %w", err)
	}
	defer bkc.Close()
	if err := b.wakeBuildKit(ctx, func(ctx context.Context) error { _, err := bkc.Info(ctx); return err }, logf); err != nil {
		return nil, err
	}

	platform := platforms.Normalize(platforms.DefaultSpec())
	platform.OS = "linux"
	platform.Architecture = runtime.GOARCH

	appFS, err := fsutil.NewFS(appDir)
	if err != nil {
		return nil, err
	}
	secrets := map[string][]byte{}
	for k, v := range req.Env {
		secrets[k] = []byte(v)
	}

	pipeR, pipeW := io.Pipe()
	defer pipeW.CloseWithError(errors.New("build aborted"))
	loadErr := make(chan error, 1)
	go func() {
		err := loadBuilt(ctx, b.Docker, pipeR)
		// First the reason, then the end of the pipe: a build that breaks off on it finds the reason.
		loadErr <- err
		if err == nil {
			err = errNotTaken
		}
		_ = pipeR.CloseWithError(err)
	}()
	// failed is why a build ended. When Docker could not take the image, that is why, and what BuildKit
	// says is only that its pipe was closed.
	var noRoom atomic.Bool
	failed := func(err error) error {
		select {
		case loaded := <-loadErr:
			if loaded != nil {
				return fmt.Errorf("load image into docker: %w", loaded)
			}
		default:
		}
		_ = pipeW.CloseWithError(err)
		if noRoom.Load() && !diskFull(err.Error()) {
			err = fmt.Errorf("%w: %w", syscall.ENOSPC, err)
		}
		return fmt.Errorf("build failed: %w", err)
	}

	solve := bk.SolveOpt{
		LocalMounts: map[string]fsutil.FS{"context": appFS},
		Session:     []session.Attachable{secretsprovider.FromMap(secrets)},
		Exports: []bk.ExportEntry{{
			Type:   bk.ExporterDocker,
			Attrs:  map[string]string{"name": req.Image},
			Output: func(map[string]string) (io.WriteCloser, error) { return pipeW, nil },
		}},
	}

	statusCh := make(chan *bk.SolveStatus)
	progressDone := make(chan struct{})
	go func() {
		streamProgress(statusCh, func(stream, line string) {
			// A command that finds no room ends with some code of its own. The disk is looked at while the
			// build still holds it: what it wrote may be gone a moment later.
			if diskFull(line) {
				if free, ok := freeBytes(b.WorkDir); ok && free < spareRoom {
					noRoom.Store(true)
				}
			}
			logf(stream, line)
		})
		close(progressDone)
	}()

	var procfile appProcfile
	var ownStart bool
	switch builder {
	case model.BuilderDockerfile:
		logf("system", "Building with Dockerfile "+dockerfile)
		readAppProcfile(appDir).leftOut("when a Dockerfile builds the app", logf)
		dfDir, err := b.prepareDockerfile(appDir, dockerfile, logf)
		if err != nil {
			close(statusCh)
			return nil, err
		}
		defer os.RemoveAll(dfDir)
		dfFS, err := fsutil.NewFS(dfDir)
		if err != nil {
			close(statusCh)
			return nil, err
		}
		solve.LocalMounts["dockerfile"] = dfFS
		solve.Frontend = "dockerfile.v0"
		solve.FrontendAttrs = dockerfileAttrs(filepath.Base(dockerfile), platforms.Format(platform), cacheScope(req), req.Env)
		_, err = bkc.Solve(ctx, nil, solve, statusCh)
		<-progressDone
		if err != nil {
			return nil, failed(err)
		}
		_ = pipeW.Close()
	default:
		opts := &core.GenerateBuildPlanOptions{BuildCommand: req.BuildCommand, StartCommand: req.StartCommand}
		if builder == model.BuilderStatic {
			from := staticDir
			if from == "." {
				from = "the root directory"
			}
			logf("system", "Building as a static site from "+from)
			cfgPath, cleanup, err := staticfileConfig(appDir)
			if err != nil {
				close(statusCh)
				return nil, err
			}
			defer cleanup()
			// No build or start command: the site is served as it is in the source.
			opts = &core.GenerateBuildPlanOptions{ConfigFilePath: cfgPath}
		} else {
			logf("system", "Building with Railpack")
		}
		env := map[string]string{}
		for k, v := range req.Env {
			env[k] = v
		}
		app, err := rpapp.NewApp(appDir)
		if err != nil {
			close(statusCh)
			return nil, err
		}
		procfile = readAppProcfile(appDir)
		restore, err := procfile.hideRelease()
		if err != nil {
			close(statusCh)
			return nil, err
		}
		result, err := core.GenerateBuildPlan(app, rpapp.NewEnvironment(&env), opts)
		if err := restore(); err != nil {
			close(statusCh)
			return nil, err
		}
		if result != nil {
			for _, l := range result.Logs {
				if builder == model.BuilderStatic && staticNoise(l.Msg) {
					continue
				}
				logf("build", strings.TrimSpace(l.Msg))
			}
			// A static build ignores what Railpack detects, so naming it would only confuse.
			if len(result.DetectedProviders) > 0 && builder != model.BuilderStatic {
				logf("system", "Detected: "+strings.Join(result.DetectedProviders, ", "))
			}
		}
		if err != nil {
			close(statusCh)
			return nil, fmt.Errorf("railpack: %w", err)
		}
		if !result.Success || result.Plan == nil {
			close(statusCh)
			return nil, errors.New("railpack could not determine how to build this app; add a Dockerfile or set build/start commands")
		}
		if builder == model.BuilderStatic || servesFiles(result) {
			procfile.leftOut("for a static site", logf)
			procfile.release = ""
		}
		if procfile.release != "" {
			set, err := startSet(app, rpapp.NewEnvironment(&env), opts)
			if err != nil {
				close(statusCh)
				return nil, fmt.Errorf("railpack: %w", err)
			}
			ownStart = procfile.ownStart(set)
			if strings.HasPrefix(set, procfile.release+" && ") {
				procfile.release = "" // the start command runs it, as that of a dropped folder with a volume does
			}
		}
		if builder == model.BuilderStatic && req.SPAFallback {
			if err := withSPAFallback(result.Plan); err != nil {
				logf("system", "Not adding the fallback to index.html: the source has its own Caddyfile")
			} else {
				logf("system", "Paths with no file are answered with index.html")
			}
		}
		state, image, err := buildkit.ConvertPlanToLLB(result.Plan, buildkit.ConvertPlanOptions{
			BuildPlatform: platform,
			SecretsHash:   secretsHash(req.Env),
			CacheKey:      cacheScope(req),
		})
		if err != nil {
			close(statusCh)
			return nil, fmt.Errorf("railpack: %w", err)
		}
		image.Config.Labels = map[string]string{buildLabel: cacheScope(req)}
		imageJSON, err := json.Marshal(image)
		if err != nil {
			close(statusCh)
			return nil, err
		}
		solve.Exports[0].Attrs["containerimage.config"] = string(imageJSON)
		def, err := state.Marshal(ctx, platformConstraint(platform))
		if err != nil {
			close(statusCh)
			return nil, err
		}
		if err := scopeSteps(def, cacheScope(req)); err != nil {
			close(statusCh)
			return nil, err
		}
		_, err = bkc.Solve(ctx, def, solve, statusCh)
		<-progressDone
		if err != nil {
			return nil, failed(err)
		}
		_ = pipeW.Close()
	}

	if err := <-loadErr; err != nil {
		return nil, fmt.Errorf("load image into docker: %w", err)
	}
	logf("system", "Image built: "+req.Image)
	return &protocol.BuildResult{Image: req.Image, Commit: commit, Message: message, AuthorName: author.name, AuthorEmail: author.email, CodeConfig: codeCfg, Release: procfile.release, OwnStart: ownStart}, nil
}

// errNotTaken is what a build is told that writes on after Docker has the image, or stopped reading it.
var errNotTaken = errors.New("docker did not take the image")

// loadBuilt gives Docker the image a build writes. Docker answers 200 before it has read it, and says what
// went wrong in the answer's body.
func loadBuilt(ctx context.Context, docker *client.Client, image io.Reader) error {
	res, err := docker.ImageLoad(ctx, image)
	if err != nil {
		return err
	}
	defer res.Close()
	return loadError(res)
}

// diskFull reports whether a tool's words say that there is no room left on the disk.
func diskFull(said string) bool {
	return strings.Contains(strings.ToLower(said), "no space left on device")
}

// gitCheckout fetches exactly one commit with depth 1. Credentials are passed in an
// HTTP header for this command only and never written to disk or the remote URL.
type gitAuthor struct{ name, email string }

func gitCheckout(ctx context.Context, dir string, req protocol.BuildRequest, logf LogFunc) (string, string, gitAuthor, error) {
	auth := gitAuthArgs(req)
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append(auth, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(redactURL(out.String())))
		}
		return strings.TrimSpace(out.String()), nil
	}
	if _, err := run("init", "-q"); err != nil {
		return "", "", gitAuthor{}, err
	}
	if _, err := run("remote", "add", "origin", req.RepoURL); err != nil {
		return "", "", gitAuthor{}, err
	}
	ref := firstNonEmpty(req.Commit, req.Branch, "HEAD")
	for _, name := range []string{req.Commit, req.Branch} {
		if strings.HasPrefix(name, "-") { // git would read it as an option
			return "", "", gitAuthor{}, fmt.Errorf("%q is not a branch, tag or commit", name)
		}
	}
	_, err := run("fetch", "-q", "--depth", "1", "origin", ref)
	if err != nil && req.Commit != "" && req.Branch != "" {
		// A server that gives no commit by its id: fetch the branch (a fork's pull request ref,
		// ADR 0059) and build it only if its head is exactly that commit.
		if _, berr := run("fetch", "-q", "--depth", "1", "origin", req.Branch); berr == nil {
			head, herr := run("rev-parse", "FETCH_HEAD")
			if herr == nil && strings.HasPrefix(head, req.Commit) {
				err = nil
			} else if herr == nil {
				return "", "", gitAuthor{}, fmt.Errorf("%s is now at %.7s, not the commit %.7s this deployment builds; deploy again from the dashboard", req.Branch, head, req.Commit)
			}
		}
	}
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "could not read Username"), strings.Contains(msg, "Authentication failed"), strings.Contains(msg, "Repository not found"):
			return "", "", gitAuthor{}, fmt.Errorf("cannot access %s: the repository is private or does not exist. Connect the account that can read it in Settings → Sources, then deploy again", redactURL(req.RepoURL))
		case strings.Contains(msg, "couldn't find remote ref"):
			return "", "", gitAuthor{}, fmt.Errorf("branch, tag or commit %q not found in %s", ref, redactURL(req.RepoURL))
		}
		return "", "", gitAuthor{}, err
	}
	if _, err := run("checkout", "-q", "FETCH_HEAD"); err != nil {
		return "", "", gitAuthor{}, err
	}
	if _, err := run("submodule", "update", "-q", "--init", "--recursive", "--depth", "1"); err != nil {
		logf("system", "warning: "+err.Error())
	}
	sha, err := run("rev-parse", "HEAD")
	if err != nil {
		return "", "", gitAuthor{}, err
	}
	msg, _ := run("log", "-1", "--format=%s")
	var author gitAuthor
	if a, err := run("log", "-1", "--format=%an%x00%ae"); err == nil {
		author.name, author.email, _ = strings.Cut(a, "\x00")
	}
	_ = os.RemoveAll(filepath.Join(dir, ".git"))
	return sha, msg, author, nil
}

// streamProgress converts BuildKit status updates into readable log lines.
func streamProgress(ch chan *bk.SolveStatus, logf LogFunc) {
	started := map[string]bool{}
	done := map[string]bool{}
	names := map[string]string{}
	for s := range ch {
		for _, v := range s.Vertexes {
			id := v.Digest.String()
			names[id] = v.Name
			if v.Started != nil && !started[id] && !strings.HasPrefix(v.Name, "[internal]") {
				started[id] = true
				logf("build", "▸ "+v.Name)
			}
			if v.Completed != nil && !done[id] {
				done[id] = true
				if v.Error != "" && !strings.Contains(v.Error, "context canceled") {
					logf("build", "✖ "+v.Name+": "+v.Error)
				} else if v.Cached && !strings.HasPrefix(v.Name, "[internal]") {
					logf("build", "  cached")
				}
			}
		}
		for _, l := range s.Logs {
			for _, line := range strings.Split(strings.TrimRight(string(l.Data), "\n"), "\n") {
				if line = strings.TrimRight(line, "\r"); line != "" {
					logf("build", "  "+line)
				}
			}
		}
	}
}

func secretsHash(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\n", k, env[k])
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// redactURL removes credentials embedded in URLs from log output.
func redactURL(s string) string {
	return credRe.ReplaceAllString(s, "${1}***@")
}

var credRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+@`)

func platformConstraint(p specs.Platform) llb.ConstraintsOpt {
	return llb.Platform(p)
}

// fetchUpload downloads what the control plane keeps under id into a file in dir, which the caller
// removes, and verifies its checksum. guarded refuses one that would fill the disk.
func (b *Builder) fetchUpload(ctx context.Context, id, wantSHA, dir string, guarded bool) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.serverBase()+"/api/agent/uploads/"+id, nil)
	if err != nil {
		return "", err
	}
	if b.Bearer != nil {
		req.Header.Set("Authorization", "Bearer "+b.Bearer())
	}
	resp, err := cmp.Or(b.Client, http.DefaultClient).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: %s", resp.Status)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	room := &diskRoom{}
	if guarded {
		if room, err = newDiskRoom(func() (int64, bool) { return freeBytes(dir) }, resp.ContentLength); err != nil {
			return "", err
		}
	}
	tmp, err := os.CreateTemp(dir, "upload-*.tar.gz")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), room.reader(resp.Body))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if got := hex.EncodeToString(h.Sum(nil)); err == nil && wantSHA != "" && got != wantSHA {
		err = fmt.Errorf("checksum mismatch (want %s, got %s)", wantSHA, got)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

// fetchArchive downloads an uploaded source archive from the control plane, verifies its
// checksum and extracts it into dir. Paths are confined to dir.
func (b *Builder) fetchArchive(ctx context.Context, id, wantSHA, dir string) (int, error) {
	name, err := b.fetchUpload(ctx, id, wantSHA, b.WorkDir, false)
	if err != nil {
		return 0, err
	}
	defer os.Remove(name)
	tmp, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer tmp.Close()

	gz, err := gzip.NewReader(tmp)
	if err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	tr := tar.NewReader(gz)
	n := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		name := filepath.Clean(hdr.Name)
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return n, err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return n, err
			}
			mode := os.FileMode(hdr.Mode).Perm() | 0o600
			f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return n, err
			}
			if _, err := io.Copy(f, io.LimitReader(tr, hdr.Size)); err != nil {
				f.Close()
				return n, err
			}
			f.Close()
			n++
		case tar.TypeSymlink:
			_ = root.Symlink(hdr.Linkname, name) // os.Root keeps symlinks from escaping dir
		}
	}
}
