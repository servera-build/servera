package cli

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/servera-build/servera/internal/cli/tui"
	"github.com/servera-build/servera/internal/words"
)

// ---- up --------------------------------------------------------------------------------------------------

func upCmd() *cobra.Command {
	var t targetFlags
	var detach, ci, asJSON, yes, newProject, noGitignore, pathAsRoot, verbose bool
	var message, name, workspace, server string
	var variables, without []string
	c := &cobra.Command{Use: "up [PATH]", Short: "Put a directory online", Args: takes(0, 1, ""),
		Long: "Packs PATH (default: the current directory) honouring .gitignore, uploads it and builds it\n" +
			"(Dockerfile if present, otherwise Railpack). Without --ci it keeps streaming the service's\n" +
			"logs after the deployment is live; press Ctrl-C to stop watching (the service keeps running).\n\n" +
			"In a directory that is not linked yet, Servera looks at what is in it and says what it becomes:\n" +
			"its apps, the databases they need, their addresses and secrets. It asks only for the values\n" +
			"nobody else can know (those in your .env are used), makes everything at once, or nothing, and\n" +
			"links the directory, so that the next one is a new version, planned the same way. It ends once\n" +
			"everything runs. Without a terminal it ends with what is missing before anything is made; give it\n" +
			"with --variable KEY=VALUE, or go without it with --without KEY.",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			_ = pathAsRoot // PATH is always the archive root in Servera
			_ = yes
			if asJSON {
				ci = true
			}
			t.dir = dir
			tg, err := resolve(ctx, t, true)
			again := err == nil && tg.service.ofFolder()
			if again || newProject || errors.Is(err, errNotLinked) || t.service == "" && (errors.Is(err, errNoServices) || errors.Is(err, errSeveral)) {
				o := upFlags{name: name, workspace: workspace, server: server, message: message, variables: variables, without: without,
					newProject: newProject, detach: detach, ci: ci, asJSON: asJSON, yes: yes, verbose: verbose}
				if noGitignore {
					return errors.New("--no-gitignore is for a service that was not made from a directory: name what should go along in a .serveraignore, such as !dist/")
				}
				if again && !newProject {
					o.service = tg.service.Service.ID
				}
				up := upFolder(ctx, t, dir, o, err)
				if !errors.Is(up, errNoPlans) {
					return up
				}
				// A server from before plans: an empty service of the directory's name, as it was.
				if !newProject {
					return err
				}
				if err := createAndLink(ctx, dir, name, workspace, server); err != nil {
					return err
				}
				tg, err = resolve(ctx, t, true)
			}
			if err != nil {
				return err
			}
			if len(variables) > 0 || len(without) > 0 {
				return errors.New("--variable and --without are for a directory whose needs Servera works out: this one goes to " + tg.service.Service.Name + ", set its variables with `servera variable set`")
			}
			if !asJSON && !ci && !detach && !verbose && moving() {
				return upForPeople(ctx, tg, dir, message, !noGitignore)
			}
			info := func(format string, a ...any) {
				if !asJSON {
					fmt.Fprintf(os.Stderr, format, a...)
				}
			}
			info("Packing %s …\n", dir)
			archive, files, err := packDirectory(dir, !noGitignore)
			if err != nil {
				return err
			}
			if verbose {
				info("Archive: %d files, %s, sha256 %x\n", files, words.Bytes(float64(len(archive))), sha256.Sum256(archive))
			}
			info("Uploading %d files (%s) to %s/%s …\n", files, words.Bytes(float64(len(archive))), tg.project.Name, tg.service.Service.Name)
			d, err := uploadArchive(ctx, tg, archive, message)
			if err != nil {
				return err
			}
			if detach {
				if asJSON {
					return printJSON(d)
				}
				info("Deployment %s queued\nBuild logs: servera logs -b %s\n", d.ID, d.ID)
				return nil
			}
			info("Deployment %s queued\n", d.ID)
			said := ""
			final, err := followToEnd(ctx, tg.client, d.ID, func(l LogLine) { said = l.Line; printLog(l, asJSON) }, nil)
			if err != nil {
				return err
			}
			if asJSON {
				out := map[string]any{"deploymentId": d.ID, "status": final.Status, "statusDetail": final.StatusDetail,
					"service": tg.service.Service.Name, "environment": tg.env.Name, "project": tg.project.Name}
				if final.Check != nil {
					out["check"] = final.Check
				}
				raw, _ := json.Marshal(out)
				fmt.Println(string(raw))
			}
			if final.Status != "active" {
				switch why := "✖ " + final.StatusDetail; {
				case heldBack(*final):
					if said != why { // else it is the log's last line
						info("%s\n", red(why))
					}
					info("Deploy it all the same: %s\n", anywayCommand)
				case final.StatusDetail != "":
					info("%s\n", red("✖ "+words.Why(final.StatusDetail).String()))
				}
				return &exitError{code: 1}
			}
			info("%s\n", green("✔ Deployed"))
			if ci || !isTTY(os.Stdout) {
				return nil
			}
			info("%s\n", dim("Streaming logs (Ctrl-C to stop watching; the service keeps running)"))
			_ = tg.client.Stream(ctx, "/services/"+tg.service.Service.ID+"/logs"+q("environment", tg.env.ID, "tail", "50"), func(ev string, data []byte) bool {
				if ev == "logs" {
					var ls []LogLine
					if json.Unmarshal(data, &ls) == nil {
						for _, l := range ls {
							printLog(l, false)
						}
					}
				}
				return ev != "error"
			})
			return nil
		}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&detach, "detach", "d", false, "Return once the deployment is queued")
	c.Flags().BoolVar(&detach, "no-wait", false, "Alias of --detach")
	c.Flags().BoolVarP(&ci, "ci", "c", false, "Stream build logs, then exit")
	c.Flags().StringVarP(&message, "message", "m", "", "Deployment message")
	c.Flags().BoolVar(&asJSON, "json", false, "Build logs as NDJSON and a final JSON result (implies --ci)")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Accept defaults; never prompt")
	c.Flags().BoolVar(&newProject, "new", false, "Make a new project of this directory, whatever it is linked to; with --project, a new app of that project")
	c.Flags().StringArrayVar(&variables, "variable", nil, "A value the directory asks for: KEY=VALUE (repeatable)")
	c.Flags().StringArrayVar(&without, "without", nil, "Deploy without this variable (repeatable)")
	c.Flags().StringVar(&name, "name", "", "Name of a new project (default: the directory's name)")
	c.Flags().StringVarP(&workspace, "workspace", "w", "", "Workspace of a new project")
	c.Flags().StringVar(&server, "server", "", "For a new project: the server it runs on from the start (a Mac, a machine behind a router): name or ID")
	c.Flags().BoolVar(&noGitignore, "no-gitignore", false, "Upload ignored files too (only .git is skipped)")
	c.Flags().BoolVar(&pathAsRoot, "path-as-root", false, "Use PATH as the archive root (always the case in Servera)")
	c.Flags().BoolVar(&verbose, "verbose", false, "Print archive details")
	return c
}

// createAndLink creates a project with one empty service named after dir and links the
// current directory to both (servera up --new).
func createAndLink(ctx context.Context, dir, name, workspace, server string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	cl, err := NewClient(cfg)
	if err != nil {
		return err
	}
	abs, _ := filepath.Abs(dir)
	svcName := baseName(abs)
	if name == "" {
		name = svcName
	}
	body := map[string]any{"name": name}
	if workspace != "" {
		me, err := whoami(ctx, cl)
		if err != nil {
			return err
		}
		for _, w := range me.Workspaces {
			if w.ID == workspace || strings.EqualFold(w.Name, workspace) {
				body["workspaceId"] = w.ID
			}
		}
		if body["workspaceId"] == nil {
			return fmt.Errorf("workspace %q not found", workspace)
		}
	}
	var res struct {
		Project     Project     `json:"project"`
		Environment Environment `json:"environment"`
	}
	if err := cl.Do(ctx, http.MethodPost, "/projects", body, &res); err != nil {
		return err
	}
	svBody := map[string]any{"name": svcName, "source": nil}
	if err := serverBody(ctx, cl, server, svBody); err != nil {
		return err
	}
	var sv Service
	if err := cl.Do(ctx, http.MethodPost, "/projects/"+res.Project.ID+"/services", svBody, &sv); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Created project %s with service %s\n", bold(res.Project.Name), bold(sv.Name))
	return saveLink(cfg, Link{ProjectID: res.Project.ID, ProjectName: res.Project.Name, EnvironmentID: res.Environment.ID,
		EnvironmentName: res.Environment.Name, ServiceID: sv.ID, ServiceName: sv.Name})
}

// packDirectory archives dir as tar.gz. In a Git repository it includes exactly what Git
// would (tracked + untracked, honouring .gitignore); otherwise it skips .git, node_modules
// and patterns in .serveraignore / .gitignore.
func packDirectory(dir string, honourIgnore bool) ([]byte, int, error) {
	var files []string
	var err error
	if honourIgnore {
		if files, err = gitFiles(dir); err != nil {
			files, err = walkFiles(dir, true)
		}
	} else {
		files, err = walkFiles(dir, false)
	}
	if err != nil {
		return nil, 0, err
	}
	sort.Strings(files)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	n := 0
	for _, rel := range files {
		full := filepath.Join(dir, rel)
		info, err := os.Lstat(full)
		if err != nil || info.IsDir() {
			continue
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(full); err != nil {
				continue
			}
		} else if !info.Mode().IsRegular() {
			continue
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return nil, 0, err
		}
		hdr.Name = filepath.ToSlash(rel)
		hdr.Uname, hdr.Gname, hdr.Uid, hdr.Gid = "", "", 0, 0
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, 0, err
		}
		if link == "" {
			f, err := os.Open(full)
			if err != nil {
				return nil, 0, err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return nil, 0, err
			}
		}
		n++
	}
	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	if n == 0 {
		return nil, 0, errors.New("nothing to upload")
	}
	return buf.Bytes(), n, nil
}

func gitFiles(dir string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func walkFiles(dir string, honourIgnore bool) ([]string, error) {
	var patterns []string
	names := []string{".serveraignore", ".gitignore", ".dockerignore"}
	if !honourIgnore {
		names = nil
	}
	for _, name := range names {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			for _, l := range strings.Split(string(raw), "\n") {
				if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "!") {
					patterns = append(patterns, strings.Trim(l, "/"))
				}
			}
		}
	}
	ignored := func(rel string) bool {
		base := filepath.Base(rel)
		if base == ".git" || honourIgnore && base == "node_modules" {
			return true
		}
		for _, p := range patterns {
			if ok, _ := filepath.Match(p, base); ok {
				return true
			}
			if ok, _ := filepath.Match(p, rel); ok {
				return true
			}
		}
		return false
	}
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == "." {
			return nil
		}
		if ignored(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			files = append(files, rel)
		}
		return nil
	})
	return files, err
}

// followBuild streams a deployment's build and deploy logs until it reaches a final state.
func followBuild(ctx context.Context, cl *Client, depID string, asJSON bool) (*Deployment, error) {
	return followToEnd(ctx, cl, depID, func(l LogLine) { printLog(l, asJSON) }, nil)
}

// watchDeployment follows a deployment until it ends: each build or deploy line to line, each
// change of state to state (either may be nil). It returns the deployment as it ended.
func watchDeployment(ctx context.Context, cl *Client, depID string, line func(LogLine), state func(Deployment)) (*Deployment, error) {
	var last Deployment
	err := cl.Stream(ctx, "/deployments/"+depID+"/logs", func(ev string, data []byte) bool {
		switch ev {
		case "logs":
			var lines []LogLine
			if line != nil && json.Unmarshal(data, &lines) == nil {
				for _, l := range lines {
					line(l)
				}
			}
		case "deployment":
			if json.Unmarshal(data, &last) == nil && state != nil {
				state(last)
			}
		case "end":
			return false
		}
		return true
	})
	return &last, err
}

var logDay sync.Once

func printLog(l LogLine, asJSON bool) { printServiceLog(l, "", 0, asJSON) }

// printServiceLog prints one log line; service (when several stream together) in a column width
// wide. In a terminal it is the dashboard's line: time, level, message, fields (ADR 0092).
func printServiceLog(l LogLine, service string, width int, asJSON bool) {
	if asJSON {
		var raw []byte
		if service != "" {
			raw, _ = json.Marshal(struct {
				LogLine
				Service string `json:"service"`
			}{l, service})
		} else {
			raw, _ = json.Marshal(l)
		}
		fmt.Println(string(raw))
		return
	}
	if forPeople() {
		logDay.Do(func() { tui.WithDay(l.TS) }) // lines come oldest first
		show(tui.LogLine(tui.Log{TS: l.TS, Service: service, Level: l.Level, Line: l.Line}, width, 0))
		return
	}
	if service != "" {
		fmt.Printf("%-*s  %s\n", width, service, l.Line)
		return
	}
	fmt.Println(l.Line)
}

// ---- logs --------------------------------------------------------------------------------------------------

func logsCmd() *cobra.Command {
	var t targetFlags
	var build, deploy, latest, asJSON, httpLogs, interactive bool
	var lines int
	var filter, since, until, method, status, path, requestID string
	c := &cobra.Command{Use: "logs [DEPLOYMENT_ID]", Short: "View build or deploy logs (streams unless --lines, --since or --until is given)", Args: takes(0, 1, ""),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			var from, to time.Time
			var err error
			if since != "" {
				if from, err = parseTime(since); err != nil {
					return err
				}
			}
			if until != "" {
				if to, err = parseTime(until); err != nil {
					return err
				}
			}
			if interactive {
				if len(args) > 0 {
					return errors.New("-i shows what services print while they run; for the build of a deployment: servera logs " + args[0])
				}
				return viewLogs(ctx, t, filter, from, to)
			}
			match := func(l LogLine) bool {
				if filter != "" && !strings.Contains(strings.ToLower(l.Line), strings.ToLower(filter)) {
					return false
				}
				if !from.IsZero() && l.TS.Before(from) || !to.IsZero() && l.TS.After(to) {
					return false
				}
				return true
			}
			stream := !cmd.Flags().Changed("lines") && since == "" && until == ""
			if httpLogs {
				tg, err := resolve(ctx, t, true)
				if err != nil {
					return err
				}
				return followHTTPLogs(ctx, tg, httpLogQuery{lines: lines, since: since, until: until, method: method, status: status, path: path, requestID: requestID, filter: filter}, stream, asJSON)
			}
			if build || len(args) == 1 && !deploy {
				// Build (and deploy-step) logs of one deployment.
				var cl *Client
				depID := ""
				if len(args) == 1 {
					if cl, err = apiClient(); err != nil {
						return err
					}
					if depID, err = wholeID(args[0], "deployment", "servera deployment list", func() ([]string, error) {
						tg, err := resolve(ctx, t, true)
						if err != nil {
							return nil, err
						}
						deps, err := listDeployments(ctx, tg, 100)
						return idsOf(deps, func(d Deployment) string { return d.ID }), err
					}); err != nil {
						return err
					}
				} else {
					tg, err := resolve(ctx, t, true)
					if err != nil {
						return err
					}
					deps, err := listDeployments(ctx, tg, 1)
					if err != nil {
						return err
					}
					if len(deps) == 0 {
						return errors.New("no deployments yet")
					}
					cl, depID = tg.client, deps[0].ID
				}
				if !stream {
					all, err := deploymentLogLines(ctx, cl, depID)
					if err != nil {
						return err
					}
					kept := []LogLine{}
					for _, l := range all {
						if match(l) {
							kept = append(kept, l)
						}
					}
					if lines > 0 && len(kept) > lines {
						kept = kept[len(kept)-lines:]
					}
					for _, l := range kept {
						printLog(l, asJSON)
					}
					return nil
				}
				return cl.Stream(ctx, "/deployments/"+depID+"/logs", func(ev string, data []byte) bool {
					switch ev {
					case "logs":
						var ls []LogLine
						if json.Unmarshal(data, &ls) == nil {
							for _, l := range ls {
								if match(l) {
									printLog(l, asJSON)
								}
							}
						}
					case "end":
						return false
					}
					return true
				})
			}
			tg, err := resolve(ctx, t, true)
			if err != nil && t.service == "" && !latest && strings.Contains(err.Error(), "several services") {
				// No one service: all of them, together, each line saying whose it is.
				if tg, err = resolve(ctx, t, false); err != nil {
					return err
				}
				svcs, err := tg.client.Canvas(ctx, tg.project.ID, tg.env.ID)
				if err != nil {
					return err
				}
				n := lines
				if n <= 0 {
					n = 200
				}
				return allServiceLogs(ctx, tg, svcs, n, stream, filter != "" || since != "" || until != "", match, asJSON)
			}
			if err != nil {
				return err
			}
			if latest {
				// Deploy logs of the newest deployment, even while it builds or after it failed.
				deps, err := listDeployments(ctx, tg, 1)
				if err != nil || len(deps) == 0 {
					return errors.New("no deployments yet")
				}
				return logsCmdFor(ctx, tg.client, deps[0].ID, match, asJSON)
			}
			n := lines
			if n <= 0 {
				n = 200
			}
			if !stream {
				var res struct {
					Lines []LogLine `json:"lines"`
				}
				tail := n
				if filter != "" || since != "" || until != "" {
					tail = 5000 // filter a larger window, then cut to --lines
				}
				if err := tg.client.Do(ctx, http.MethodGet, "/services/"+tg.service.Service.ID+"/logs"+q("environment", tg.env.ID, "follow", "false", "tail", strconv.Itoa(tail)), nil, &res); err != nil {
					return err
				}
				sort.SliceStable(res.Lines, func(i, j int) bool { return res.Lines[i].TS.Before(res.Lines[j].TS) })
				kept := []LogLine{}
				for _, l := range res.Lines {
					if match(l) {
						kept = append(kept, l)
					}
				}
				if len(kept) > n {
					kept = kept[len(kept)-n:]
				}
				for _, l := range kept {
					printLog(l, asJSON)
				}
				return nil
			}
			return tg.client.Stream(ctx, "/services/"+tg.service.Service.ID+"/logs"+q("environment", tg.env.ID, "tail", strconv.Itoa(n)), func(ev string, data []byte) bool {
				switch ev {
				case "logs":
					var ls []LogLine
					if json.Unmarshal(data, &ls) == nil {
						for _, l := range ls {
							if match(l) {
								printLog(l, asJSON)
							}
						}
					}
				case "error":
					fmt.Fprintln(os.Stderr, red(string(data)))
					return false
				}
				return true
			})
		}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&deploy, "deployment", "d", false, "Deploy (runtime) logs (default)")
	c.Flags().BoolVarP(&build, "build", "b", false, "Build logs of the latest (or given) deployment")
	c.Flags().BoolVar(&latest, "latest", false, "Logs of the newest deployment, even if it is building or failed")
	c.Flags().IntVarP(&lines, "lines", "n", 0, "Fetch this many lines and exit instead of streaming")
	c.Flags().StringVarP(&filter, "filter", "f", "", "Only lines containing this text (case-insensitive)")
	c.Flags().StringVarP(&since, "since", "S", "", "Start time: RFC 3339 or a duration ago (30m, 2h)")
	c.Flags().StringVarP(&until, "until", "U", "", "End time: RFC 3339 or a duration ago")
	c.Flags().BoolVar(&asJSON, "json", false, "Output JSON lines")
	c.Flags().BoolVar(&httpLogs, "http", false, "HTTP request logs from the edge proxy")
	c.Flags().StringVar(&method, "method", "", "HTTP logs: only this method (GET, POST…)")
	c.Flags().StringVar(&status, "status", "", "HTTP logs: status filter (404, 5xx, >=400, 500..599)")
	c.Flags().StringVar(&path, "path", "", "HTTP logs: path contains this text")
	c.Flags().StringVar(&requestID, "request-id", "", "HTTP logs: one request (X-Request-Id)")
	c.Flags().BoolVarP(&interactive, "interactive", "i", false, "Read the logs full screen: search, pause, jump to errors (--filter takes the dashboard's search)")
	c.MarkFlagsMutuallyExclusive("http", "build")
	for _, other := range []string{"http", "build", "latest", "lines", "json"} {
		c.MarkFlagsMutuallyExclusive("interactive", other)
	}
	return c
}

type httpLogQuery struct {
	lines                                                 int
	since, until, method, status, path, requestID, filter string
}

type httpLogEntry struct {
	TS         time.Time `json:"ts"`
	Node       string    `json:"node"`
	Host       string    `json:"host"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMS float64   `json:"durationMs"`
	Bytes      int64     `json:"bytes"`
	ClientIP   string    `json:"clientIp"`
	UserAgent  string    `json:"userAgent"`
	RequestID  string    `json:"requestId"`
}

func fetchHTTPLogs(ctx context.Context, tg *target, hq httpLogQuery, since string, limit int) ([]httpLogEntry, error) {
	var res struct {
		Entries  []httpLogEntry `json:"entries"`
		Warnings []string       `json:"warnings"`
	}
	err := tg.client.Do(ctx, http.MethodGet, "/services/"+tg.service.Service.ID+"/http-logs"+q("environment", tg.env.ID, "limit", strconv.Itoa(limit),
		"since", since, "until", hq.until, "method", hq.method, "status", hq.status, "path", hq.path, "requestId", hq.requestID), nil, &res)
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, yell("warning: "+w))
	}
	return res.Entries, err
}

func printHTTPLog(e httpLogEntry, asJSON bool) {
	if asJSON {
		raw, _ := json.Marshal(e)
		fmt.Println(string(raw))
		return
	}
	if forPeople() {
		w := 40
		if tw := termWidth(); tw > 0 {
			w = max(20, min(70, tw-44))
		}
		show(tui.HTTPLine(tui.HTTPLog{TS: e.TS, Status: e.Status, Method: e.Method, Path: e.Path, Ms: e.DurationMS, Bytes: e.Bytes}, w))
		return
	}
	st := strconv.Itoa(e.Status)
	switch {
	case e.Status >= 500:
		st = red(st)
	case e.Status >= 400:
		st = yell(st)
	default:
		st = green(st)
	}
	fmt.Printf("%s %-6s %s %s %s %s\n", dim(e.TS.Local().Format("2006-01-02 15:04:05.000")), e.Method, st, e.Path,
		dim(fmt.Sprintf("%.0fms %s", e.DurationMS, words.Bytes(float64(int(e.Bytes))))), dim(e.RequestID))
}

// followHTTPLogs prints matching requests oldest first; when streaming it polls for new ones.
func followHTTPLogs(ctx context.Context, tg *target, hq httpLogQuery, stream, asJSON bool) error {
	n := hq.lines
	if n <= 0 {
		n = 100
	}
	match := func(e httpLogEntry) bool {
		return hq.filter == "" || strings.Contains(strings.ToLower(e.Path+" "+e.UserAgent+" "+e.ClientIP), strings.ToLower(hq.filter))
	}
	entries, err := fetchHTTPLogs(ctx, tg, hq, hq.since, n)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	last := time.Time{}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		seen[e.TS.String()+e.RequestID] = true
		if e.TS.After(last) {
			last = e.TS
		}
		if match(e) {
			printHTTPLog(e, asJSON)
		}
	}
	if !stream {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
		from := last
		if from.IsZero() {
			from = time.Now().Add(-5 * time.Second)
		}
		entries, err := fetchHTTPLogs(ctx, tg, hq, from.Format(time.RFC3339Nano), 1000)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fmt.Fprintln(os.Stderr, red(err.Error()))
			continue
		}
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			k := e.TS.String() + e.RequestID
			if seen[k] {
				continue
			}
			seen[k] = true
			if e.TS.After(last) {
				last = e.TS
			}
			if match(e) {
				printHTTPLog(e, asJSON)
			}
		}
	}
}

// logsCmdFor prints the build and deploy log of a deployment so far.
func logsCmdFor(ctx context.Context, cl *Client, depID string, match func(LogLine) bool, asJSON bool) error {
	all, err := deploymentLogLines(ctx, cl, depID)
	if err != nil {
		return err
	}
	for _, l := range all {
		if match(l) {
			printLog(l, asJSON)
		}
	}
	return nil
}

// ---- variables ----------------------------------------------------------------------------------------------

type variablesResponse struct {
	Variables []struct {
		Key    string `json:"key"`
		Value  string `json:"value"`
		Sealed bool   `json:"sealed"`
	} `json:"variables"`
	Resolved map[string]string `json:"resolved"`
	// Sealed are names whose value the server does not return (ADR 0051).
	Sealed   []string `json:"sealed"`
	Warnings []string `json:"warnings"`
}

func variableCmd() *cobra.Command {
	var t targetFlags
	var kv, asJSON, skipDeploys, fromStdin, seal bool
	list := func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var res variablesResponse
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/variables"+tg.envQ(), nil, &res); err != nil {
			return err
		}
		keys := make([]string, 0, len(res.Resolved))
		for k := range res.Resolved {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		switch {
		case asJSON:
			return printJSON(res.Resolved)
		case kv:
			for _, k := range keys {
				fmt.Printf("%s=%s\n", k, res.Resolved[k])
			}
		default:
			own := map[string]bool{}
			for _, v := range res.Variables {
				own[v.Key] = true
			}
			rows := [][]string{{dim("NAME"), dim("VALUE")}}
			// Sealed values are not returned; say they are there, as the dashboard does.
			if res.Resolved == nil {
				res.Resolved = map[string]string{}
			}
			for _, k := range res.Sealed {
				keys = append(keys, k)
				res.Resolved[k] = dim("sealed")
			}
			sort.Strings(keys)
			for _, k := range keys {
				v := words.Cut(res.Resolved[k], 60)
				name := k
				if !own[k] {
					name = dim(k)
				}
				rows = append(rows, []string{name, v})
			}
			listed(rows, "No variables. Set one with: servera variable set KEY=value")
			for _, w := range res.Warnings {
				fmt.Fprintln(os.Stderr, yell("warning: "+w))
			}
		}
		return nil
	}
	redeploy := func(ctx context.Context, tg *target) {
		if skipDeploys {
			return
		}
		if d, err := redeployLatest(ctx, tg); err == nil && d != nil {
			fmt.Fprintln(os.Stderr, "Redeploying to apply the change (use --skip-deploys to skip)")
		}
	}
	c := &cobra.Command{Use: "variable", Aliases: []string{"variables", "vars", "var"}, Short: "Manage variables", RunE: list}
	ls := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List variables (resolved values)", RunE: list}
	set := &cobra.Command{Use: "set KEY=VALUE... | KEY --stdin", Short: "Set variables", Args: takes(1, 0, "which variable, to what?"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			m := map[string]string{}
			if fromStdin {
				if len(args) != 1 {
					return errors.New("--stdin takes exactly one KEY")
				}
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					return err
				}
				m[args[0]] = strings.TrimRight(string(raw), "\n")
			} else {
				for _, a := range args {
					k, v, ok := strings.Cut(a, "=")
					if !ok {
						return fmt.Errorf("%q must be KEY=VALUE", a)
					}
					m[k] = v
				}
			}
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			body := map[string]any{"set": m}
			if seal {
				body["seal"] = keys
			}
			if err := tg.client.Do(cmd.Context(), http.MethodPatch, "/services/"+tg.service.Service.ID+"/variables"+tg.envQ(), body, nil); err != nil {
				return err
			}
			if asJSON {
				_ = printJSON(map[string]any{"set": keys})
			} else {
				if seal {
					fmt.Println("Set and sealed", strings.Join(keys, ", "))
				} else {
					fmt.Println("Set", strings.Join(keys, ", "))
				}
			}
			redeploy(cmd.Context(), tg)
			return nil
		}}
	set.Flags().BoolVar(&fromStdin, "stdin", false, "Read the value of KEY from stdin")
	set.Flags().BoolVar(&seal, "seal", false, "Seal the variables: deployments get them, nobody can read them back (cannot be undone)")
	del := &cobra.Command{Use: "delete KEY...", Aliases: []string{"rm", "remove"}, Short: "Delete variables", Args: takes(1, 0, "which ones?", "servera variable list"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			if err := tg.client.Do(cmd.Context(), http.MethodPatch, "/services/"+tg.service.Service.ID+"/variables"+tg.envQ(), map[string]any{"remove": args}, nil); err != nil {
				return err
			}
			if asJSON {
				_ = printJSON(map[string]any{"deleted": args})
			} else {
				fmt.Println("Deleted", strings.Join(args, ", "))
			}
			redeploy(cmd.Context(), tg)
			return nil
		}}
	for _, sc := range []*cobra.Command{c, ls, set, del} {
		if sc != c {
			addTargetFlags(sc, &t, true)
		}
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	addTargetFlags(c, &t, true)
	for _, sc := range []*cobra.Command{c, ls} {
		sc.Flags().BoolVarP(&kv, "kv", "k", false, "KEY=VALUE format with raw values")
	}
	for _, sc := range []*cobra.Command{set, del} {
		sc.Flags().BoolVar(&skipDeploys, "skip-deploys", false, "Do not redeploy the service")
	}
	c.AddCommand(ls, set, del)
	return c
}

// redeployLatest re-runs the latest deployment (same source, current variables). It does
// nothing when the service was never deployed.
func redeployLatest(ctx context.Context, tg *target) (*Deployment, error) {
	deps, err := listDeployments(ctx, tg, 1)
	if err != nil || len(deps) == 0 {
		return nil, err
	}
	var d Deployment
	return &d, tg.client.Do(ctx, http.MethodPost, "/deployments/"+deps[0].ID+"/redeploy", nil, &d)
}

// ---- run / shell ------------------------------------------------------------------------------------------------

func serviceEnv(cmd *cobra.Command, t targetFlags) ([]string, *target, error) {
	tg, err := resolve(cmd.Context(), t, true)
	if err != nil {
		return nil, nil, err
	}
	var res variablesResponse
	if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/variables"+tg.envQ(), nil, &res); err != nil {
		return nil, nil, err
	}
	env := os.Environ()
	for k, v := range res.Resolved {
		env = append(env, k+"="+v)
	}
	return env, tg, nil
}

func runCmd() *cobra.Command {
	var t targetFlags
	c := &cobra.Command{Use: "run [flags] -- COMMAND [ARGS...]", Aliases: []string{"local"}, Short: "Run a local command with the service's variables",
		Args: takes(1, 0, "which command?"), DisableFlagParsing: false,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, _, err := serviceEnv(cmd, t)
			if err != nil {
				return err
			}
			return runChild(args, env)
		}}
	addTargetFlags(c, &t, true)
	c.Flags().SetInterspersed(false) // flags after the command belong to the command
	return c
}

func runChild(args, env []string) error {
	p := exec.Command(args[0], args[1:]...)
	p.Env, p.Stdin, p.Stdout, p.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	if err := p.Start(); err != nil {
		return err
	}
	go func() {
		for s := range sig {
			_ = p.Process.Signal(s)
		}
	}()
	err := p.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &exitError{code: ee.ExitCode()}
	}
	return err
}

func shellCmd() *cobra.Command {
	var t targetFlags
	var silent bool
	c := &cobra.Command{Use: "shell", Short: "Open a local shell with the service's variables", RunE: func(cmd *cobra.Command, _ []string) error {
		env, tg, err := serviceEnv(cmd, t)
		if err != nil {
			return err
		}
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		if !silent {
			fmt.Fprintf(os.Stderr, "Entering a shell with the variables of %s (%s). Type exit to leave.\n", bold(tg.service.Service.Name), tg.env.Name)
		}
		return runChild([]string{sh}, append(env, "SERVERA_SHELL=1"))
	}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVar(&silent, "silent", false, "No banner")
	return c
}

// ---- ssh / connect (remote, interactive) ---------------------------------------------------------------------------

type execMsg struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	Cols    uint   `json:"cols,omitempty"`
	Rows    uint   `json:"rows,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// remoteExec opens an interactive session in a service container through the control plane.
func remoteExec(ctx context.Context, tg *target, mode string, command []string) error {
	tty := isTTY(os.Stdin) && isTTY(os.Stdout)
	cols, rows := 80, 24
	if tty {
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
			cols, rows = w, h
		}
	}
	params := url.Values{"mode": {mode}, "cols": {strconv.Itoa(cols)}, "rows": {strconv.Itoa(rows)}}
	if !tty {
		params.Set("tty", "0")
	}
	if len(command) > 0 {
		raw, _ := json.Marshal(command)
		params.Set("cmd", string(raw))
	}
	ws, err := dialExec(ctx, tg, params)
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	if tty {
		old, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err == nil {
			defer term.Restore(int(os.Stdin.Fd()), old)
		}
		resizeCtx, stopResize := context.WithCancel(ctx)
		defer stopResize()
		winch := watchResize(resizeCtx)
		go func() {
			for range winch {
				if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
					_ = wsjson.Write(ctx, ws, execMsg{Type: "resize", Cols: uint(w), Rows: uint(h)})
				}
			}
		}()
	}
	go func() {
		r := bufio.NewReader(os.Stdin)
		buf := make([]byte, 32*1024)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if werr := wsjson.Write(ctx, ws, execMsg{Type: "stdin", Data: base64.StdEncoding.EncodeToString(buf[:n])}); werr != nil {
					return
				}
			}
			if err != nil {
				_ = wsjson.Write(ctx, ws, execMsg{Type: "eof"})
				return
			}
		}
	}()
	for {
		var m execMsg
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			return nil
		}
		switch m.Type {
		case "stdout", "stderr":
			data, _ := base64.StdEncoding.DecodeString(m.Data)
			if m.Type == "stderr" {
				_, _ = os.Stderr.Write(data)
			} else {
				_, _ = os.Stdout.Write(data)
			}
		case "exit":
			if m.Code != 0 {
				return &exitError{code: m.Code}
			}
			return nil
		case "error":
			return errors.New(m.Message)
		}
	}
}

func sshCmd() *cobra.Command {
	var t targetFlags
	c := &cobra.Command{Use: "ssh [COMMAND...]", Short: "Open a shell (or run a command) inside a running service", Args: cobra.ArbitraryArgs, RunE: func(cmd *cobra.Command, args []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		if len(args) > 0 {
			return remoteExec(cmd.Context(), tg, "cmd", args)
		}
		return remoteExec(cmd.Context(), tg, "shell", nil)
	}}
	addTargetFlags(c, &t, true)
	c.Flags().SetInterspersed(false)
	return c
}

func connectCmd() *cobra.Command {
	var t targetFlags
	c := &cobra.Command{Use: "connect [SERVICE]", Short: "Open a database shell (psql, mysql, valkey-cli, mongosh) inside the database container", Args: takes(0, 1, ""),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				t.service = args[0]
			}
			tg, err := resolve(cmd.Context(), t, false)
			if err != nil {
				return err
			}
			if t.service == "" {
				svcs, err := tg.client.Canvas(cmd.Context(), tg.project.ID, tg.env.ID)
				if err != nil {
					return err
				}
				var dbs []CanvasService
				names := []string{}
				for _, s := range svcs {
					if s.Service.Kind == "database" {
						dbs = append(dbs, s)
						names = append(names, s.Service.Name)
					}
				}
				i, err := choose("Select a database", names)
				if err != nil {
					return err
				}
				tg.service = &dbs[i]
			} else if tg, err = resolve(cmd.Context(), t, true); err != nil {
				return err
			}
			return remoteExec(cmd.Context(), tg, "db", nil)
		}}
	addTargetFlags(c, &t, false)
	return c
}

// ---- backups, PITR, nodes (Servera extras) ---------------------------------------------------------------------------

func backupCmd() *cobra.Command {
	var t targetFlags
	var asJSON, base, yes bool
	c := &cobra.Command{Use: "backup", Aliases: []string{"backups"}, Short: "List, make, restore and download backups"}
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List backups", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var bs []map[string]any
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/backups"+tg.envQ(), nil, &bs); err != nil {
			return err
		}
		if asJSON {
			return printJSON(bs)
		}
		rows := [][]string{{dim("ID"), dim("CREATED"), dim("MADE"), dim("STATE"), dim("ELSEWHERE"), dim("SIZE")}}
		for _, b := range bs {
			size, _ := b["sizeBytes"].(float64)
			made := words.Backup(fmt.Sprint(b["trigger"]))
			if b["kind"] == "base" {
				made = "For point-in-time recovery" // what a recovery starts from: backup restore takes the others
			}
			rows = append(rows, []string{fmt.Sprint(b["id"]), ago(fmt.Sprint(b["createdAt"])), made, stateWord(fmt.Sprint(b["status"])),
				elsewhere(fmt.Sprint(b["offsiteStatus"])), words.Bytes(size)})
		}
		listed(rows, "No backups. Make one with: servera backup create")
		return nil
	}}
	create := &cobra.Command{Use: "create", Short: "Back up now", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		made, err := backUp(cmd.Context(), tg, base)
		if asJSON && len(made) > 0 {
			shown := made[0]
			for _, b := range made {
				if b.Status == "failed" {
					shown = b
					break
				}
			}
			return errors.Join(printJSON(shown.whole), err)
		}
		for _, b := range made {
			if b.Status != "failed" {
				fmt.Printf("Backed up, %s: %s\n", words.Bytes(b.SizeBytes), b.ID)
			}
		}
		return err
	}}
	create.Flags().BoolVar(&base, "base", false, "Physical base backup for point-in-time recovery (Postgres)")
	restore := &cobra.Command{Use: "restore BACKUP_ID", Short: "Restore a backup into the database (a safety backup is taken first)", Args: which("servera backup list"),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl, id, err := backupNamed(cmd.Context(), t, args[0])
			if err != nil {
				return err
			}
			if err := confirm("Replace the database contents with backup "+id+"?", yes); err != nil {
				return err
			}
			if err := restoreBackup(cmd.Context(), cl, id); err != nil {
				return err
			}
			fmt.Println("Restored", id)
			return nil
		}}
	restore.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	addTargetFlags(restore, &t, true)
	for _, sc := range []*cobra.Command{list, create} {
		addTargetFlags(sc, &t, true)
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	drill := &cobra.Command{Use: "drill", Short: "Test restore: the newest backup into a throwaway database, which is checked (yours is not touched)", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Restoring the newest backup into a throwaway database …")
		d, err := testRestore(cmd.Context(), tg)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(d)
		}
		if d["status"] != "succeeded" {
			fmt.Println(red("✖ " + words.Why(fmt.Sprint(d["detail"])).String()))
			return &exitError{code: 1}
		}
		ms, _ := d["durationMs"].(float64)
		fmt.Printf("%s %s in %s\n", green("✔"), d["detail"], words.Duration(time.Duration(ms)*time.Millisecond))
		return nil
	}}
	drills := &cobra.Command{Use: "drills", Short: "List the test restores and what each found", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var ds []map[string]any
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/backups/drills"+tg.envQ(), nil, &ds); err != nil {
			return err
		}
		if asJSON {
			return printJSON(ds)
		}
		rows := [][]string{{dim("STARTED"), dim("RUN"), dim("STATE"), dim("DETAIL")}}
		for _, d := range ds {
			detail := fmt.Sprint(d["detail"])
			if d["status"] == "failed" {
				detail = words.Why(detail).String()
			}
			rows = append(rows, []string{ago(fmt.Sprint(d["startedAt"])), words.Backup(fmt.Sprint(d["trigger"])), stateWord(fmt.Sprint(d["status"])), words.Cut(detail, 80)})
		}
		listed(rows, "No restore was tested yet. Test one with: servera backup drill")
		return nil
	}}
	for _, sc := range []*cobra.Command{drill, drills} {
		addTargetFlags(sc, &t, true)
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	download := backupDownloadCmd(&t)
	addTargetFlags(download, &t, true)
	c.AddCommand(list, create, restore, download, drill, drills)
	return c
}

// elsewhere says whether a backup is on another storage as well.
func elsewhere(copied string) string {
	switch copied {
	case "uploaded":
		return "Yes"
	case "failed":
		return red("Failed")
	case "pending":
		return "Copying"
	}
	return "No"
}

func postgresCmd() *cobra.Command {
	var t targetFlags
	var at string
	c := &cobra.Command{Use: "postgres", Short: "Postgres features: point-in-time recovery"}
	pitr := &cobra.Command{Use: "pitr", Short: "Restore a Postgres service to a point in time, into a new service", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		ts, err := parseTime(at)
		if err != nil {
			return err
		}
		sv, err := restoreMoment(cmd.Context(), tg, ts)
		if err != nil {
			return err
		}
		fmt.Printf("Restored into a new service: %s\n", bold(sv.Name))
		return nil
	}}
	addTargetFlags(pitr, &t, true)
	pitr.Flags().StringVar(&at, "to", "", "Target time: RFC 3339 (2026-12-07T15:04:05Z) or relative (10m, 2h ago)")
	_ = pitr.MarkFlagRequired("to")
	pitr.AddCommand(pitrStatusCmd())
	c.AddCommand(pitr)
	return c
}

func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(strings.TrimSpace(strings.TrimSuffix(s, " ago"))); err == nil {
		return time.Now().Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q (use RFC 3339 or a duration like 15m)", s)
}

func serverCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{Use: "server", Aliases: []string{"servers", "node", "nodes"}, Short: "List the servers of this installation"}
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List the servers", RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := LoadConfig()
		if err != nil {
			return err
		}
		cl, err := NewClient(cfg)
		if err != nil {
			return err
		}
		var ns []map[string]any
		if err := cl.Do(cmd.Context(), http.MethodGet, "/nodes", nil, &ns); err != nil {
			return err
		}
		if asJSON {
			return printJSON(ns)
		}
		state := func(n map[string]any) string {
			switch {
			case n["online"] != true:
				return "offline"
			case n["buildServer"] == true:
				return "build server"
			case n["schedulable"] == false:
				return "paused"
			}
			return "online"
		}
		services := func(n map[string]any) any {
			if n["online"] != true {
				return "–" // nobody can count them now
			}
			if s, ok := n["services"]; ok {
				return s
			}
			return n["workloads"] // an older Servera counts containers only
		}
		if forPeople() {
			ui()
			rows := [][]string{}
			for _, n := range ns {
				where := "public address"
				if n["public"] == false {
					where = "behind a router"
				}
				size := ""
				if c, ok := n["capacity"].(map[string]any); ok {
					cpus, _ := c["cpus"].(float64)
					mem, _ := c["memoryBytes"].(float64)
					size = fmt.Sprintf("%d vCPU · %s · %v", int(cpus), tui.Bytes(mem), c["arch"])
				}
				rows = append(rows, []string{tui.Title.Render(fmt.Sprint(n["name"])), tui.Status(state(n)), tui.Muted.Render(where), size, fmt.Sprint(services(n))})
			}
			show(tui.Header("Servers", hostOf(cl.URL), plural(len(ns), "server")))
			show(tui.Table([]string{"NAME", "STATE", "REACHED", "SIZE", "SERVICES"}, rows))
			return nil
		}
		rows := [][]string{{"NAME", "STATE", "SERVICES"}}
		for _, n := range ns {
			rows = append(rows, []string{fmt.Sprint(n["name"]), stateWord(state(n)), fmt.Sprint(services(n))})
		}
		listed(rows, "No servers.")
		return nil
	}}
	list.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.AddCommand(list)
	return c
}
