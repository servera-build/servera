package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/servera-build/servera/internal/cli/tui"
	"github.com/servera-build/servera/internal/words"
)

// Version is set by the build.
var Version = "dev"

// Execute runs the CLI.
func Execute() int {
	root := NewRoot()
	if err := root.Execute(); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

func NewRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "servera",
		Short:         "Deploy and operate apps and databases on your Servera installation",
		Long:          "Deploy and operate apps and databases on your Servera installation.\nCommands and flags are named as in the Railway CLI, so habits and scripts carry over.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
	}
	root.SetVersionTemplate("servera {{.Version}}\n`servera version` compares it with your installation; `servera upgrade` brings it in step.\n")
	group := func(id, title string, cs ...*cobra.Command) {
		root.AddGroup(&cobra.Group{ID: id, Title: title})
		for _, c := range cs {
			c.GroupID = id
		}
		root.AddCommand(cs...)
	}
	cobra.EnableCommandSorting = false // in the order they are used, not of the alphabet
	group("start", "Start:", loginCmd(), initCmd(), linkCmd(), upCmd(), addCmd(), logsCmd(), statusCmd(), openCmd())
	group("project", "A project:", listCmd(), projectCmd(), environmentCmd(), configCmd(), composeCmd(), templatesCmd(), webhookCmd(), deletedCmd(), putBackCmd(), unlinkCmd())
	group("service", "A service:", serviceCmd(), variableCmd(), domainCmd(), tcpProxyCmd(), volumeCmd(), scaleCmd(), deploymentCmd(), redeployCmd(), restartCmd(), downCmd(),
		cronCmd(), functionsCmd(), metricsCmd(), monitorCmd(), sshCmd(), runCmd(), shellCmd())
	group("data", "Its data:", connectCmd(), backupCmd(), postgresCmd(), dbCmd(), bucketCmd())
	group("rest", "The installation and you:", serverCmd(), tokenCmd(), whoamiCmd(), logoutCmd(), mcpCmd(), apiCmd(), upgradeCmd(), versionCmd(), docsCmd())
	root.SetHelpCommandGroupID("rest")
	root.SetCompletionCommandGroupID("rest")
	// What has another name here keeps working for hands and scripts that come from Railway's CLI, or
	// from an older one of ours; help does not say everything twice.
	root.AddCommand(hidden(deleteCmd()), hidden(deployTemplateCmd()), restoreCmd())
	for _, c := range root.Commands() {
		for _, sc := range c.Commands() {
			sc.Hidden = sc.Hidden || doubled[c.Name()+" "+sc.Name()]
		}
	}
	nothingAfter(root)
	// One line on stderr, after the command, when the CLI is older than the installation (ADR 0091):
	// not for the MCP server (its stdout is the protocol, its stderr a client's log), nor for the
	// commands that already say it, nor when stderr is not a terminal.
	root.PersistentPostRun = func(cmd *cobra.Command, _ []string) {
		switch cmd.Name() {
		case "mcp", "version", "upgrade", "completion", "help":
			return
		}
		if fi, err := os.Stderr.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return
		}
		if line := updateNotice(cmd.Context()); line != "" {
			showErr("\n" + line)
		}
	}
	return root
}

// nothingAfter makes every command that does not say which words it takes refuse them.
func nothingAfter(c *cobra.Command) {
	if c.Runnable() && c.Args == nil {
		c.Args = noWords
	}
	for _, sc := range c.Commands() {
		nothingAfter(sc)
	}
}

// doubled are the second names of a command that stands on its own.
var doubled = map[string]bool{
	"project list": true, "project link": true,
	"service logs": true, "service redeploy": true, "service restart": true, "service scale": true, "service status": true,
	"deployment up": true, "deployment redeploy": true,
}

func hidden(c *cobra.Command) *cobra.Command {
	c.Hidden = true
	return c
}

// ---- target resolution ---------------------------------------------------------------------------

type targetFlags struct {
	project, environment, service string
	dir                           string // the directory it is about, when that is not the current one
}

func addTargetFlags(c *cobra.Command, t *targetFlags, withService bool) {
	c.Flags().StringVarP(&t.project, "project", "p", "", "Project ID or name (defaults to linked project)")
	c.Flags().StringVarP(&t.environment, "environment", "e", "", "Environment ID or name (defaults to linked environment)")
	if withService {
		c.Flags().StringVarP(&t.service, "service", "s", "", "Service ID or name (defaults to linked service)")
	}
}

// projectFlag is for a command about a whole project.
func projectFlag(c *cobra.Command, t *targetFlags) {
	c.Flags().StringVarP(&t.project, "project", "p", "", "Project ID or name (defaults to linked project)")
}

type target struct {
	cfg     *Config
	client  *Client
	project Project
	env     Environment
	service *CanvasService
}

// errNotLinked: neither the directory nor a flag says which project is meant.
var errNotLinked = errors.New("no linked project: run `servera link` or pass --project")

// What a project has when no service of it is meant yet: none, or several.
var (
	errNoServices = errors.New("the project has no services: create one with `servera add` or `servera up`")
	errSeveral    = errors.New("several services")
)

// resolve finds the project, environment and (if needService) service from flags or the
// directory's link. A single non-database service is chosen automatically.
func resolve(ctx context.Context, t targetFlags, needService bool) (*target, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	cl, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	link, linked := cfg.linkOf(t.dir)
	out := &target{cfg: cfg, client: cl}
	switch {
	case t.project != "":
		if out.project, err = cl.ResolveProject(ctx, t.project); err != nil {
			return nil, err
		}
	case linked:
		out.project = Project{ID: link.ProjectID, Name: link.ProjectName}
	default:
		return nil, errNotLinked
	}
	envRef := t.environment
	if envRef == "" && linked && link.ProjectID == out.project.ID {
		envRef = link.EnvironmentID
	}
	if out.env, err = cl.ResolveEnvironment(ctx, out.project.ID, envRef); err != nil {
		return nil, err
	}
	if !needService {
		return out, nil
	}
	svcRef := t.service
	if svcRef == "" && linked && link.ProjectID == out.project.ID {
		svcRef = link.ServiceID
	}
	if svcRef != "" {
		s, err := cl.ResolveService(ctx, out.project.ID, out.env.ID, svcRef)
		if err != nil {
			return nil, err
		}
		out.service = &s
		return out, nil
	}
	svcs, err := cl.Canvas(ctx, out.project.ID, out.env.ID)
	if err != nil {
		return nil, err
	}
	var apps []CanvasService
	for _, s := range svcs {
		if s.Service.Kind == "app" {
			apps = append(apps, s)
		}
	}
	if len(apps) == 1 {
		out.service = &apps[0]
		return out, nil
	}
	if len(svcs) == 0 {
		return nil, errNoServices
	}
	names := []string{}
	for _, s := range svcs {
		names = append(names, s.Service.Name)
	}
	return nil, fmt.Errorf("%w in %s/%s; pass --service (%s) or run `servera service link`", errSeveral, out.project.Name, out.env.Name, strings.Join(names, ", "))
}

func (t *target) envQ() string { return q("environment", t.env.ID) }

// ---- output helpers --------------------------------------------------------------------------------

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// listed prints a table under its header, or what there is none of: "No volumes".
func listed(rows [][]string, none string) {
	if len(rows) < 2 {
		fmt.Println(none)
		return
	}
	table(rows)
}

// table prints rows; a first row in capitals is the header. In a terminal it is the dashboard's
// table, aligned by what shows; elsewhere plain columns.
func table(rows [][]string) { tableTo(os.Stdout, rows) }

func tableTo(f *os.File, rows [][]string) {
	if forPeople() && isTTY(f) && len(rows) > 0 {
		ui()
		if headerRow(rows[0]) {
			h := make([]string, len(rows[0]))
			for i, c := range rows[0] {
				h[i] = ansi.Strip(c)
			}
			tui.Println(f, tui.Table(h, rows[1:]))
		} else {
			tui.Println(f, tui.Table(nil, rows))
		}
		return
	}
	tw := tabwriter.NewWriter(f, 0, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func stdin() *os.File { return os.Stdin }

var (
	bold  = color("1")
	dim   = color("2")
	green = color("32")
	red   = color("31")
	cyan  = color("36")
	yell  = color("33")
)

func color(code string) func(string) string {
	return func(s string) string {
		if os.Getenv("NO_COLOR") != "" || !isTTY(os.Stdout) {
			return s
		}
		return "\033[" + code + "m" + s + "\033[0m"
	}
}

// stateWord is a state of the API in Servera's words, as the dashboard has them; --json keeps the API's.
func stateWord(s string) string { return inColor(words.State(s)) }

func inColor(w words.Word) string {
	if forPeople() {
		ui()
		return tui.Word(w)
	}
	switch w.Tone {
	case "success":
		return green(w.Label)
	case "danger":
		return red(w.Label)
	case "warning":
		return yell(w.Label)
	}
	return dim(w.Label)
}

// confirm asks y/N unless yes is set; it refuses in non-interactive sessions.
func confirm(prompt string, yes bool) error {
	if yes {
		return nil
	}
	if !isTTY(os.Stdin) {
		return errors.New("refusing without confirmation in a non-interactive session; pass --yes")
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a == "y" || a == "yes" {
		return nil
	}
	return errors.New("cancelled")
}

// choose asks for one of items and returns its index.
func choose(prompt string, items []string) (int, error) { return chooseWith(prompt, items, nil) }

// chooseWith is choose with a quiet detail beside each item. In a terminal it is a list to move
// through and filter; with stdin a terminal but not stderr, a numbered list.
func chooseWith(prompt string, items, detail []string) (int, error) {
	if len(items) == 0 {
		return -1, errors.New("nothing to choose from")
	}
	if len(items) == 1 {
		return 0, nil
	}
	if !isTTY(os.Stdin) {
		return -1, fmt.Errorf("%s: pass it as a flag in non-interactive sessions", strings.ToLower(prompt))
	}
	if isTTY(os.Stderr) && os.Getenv("TERM") != "dumb" {
		ui()
		i, err := tui.Pick(prompt, items, detail, os.Stdin, os.Stderr)
		if errors.Is(err, tui.ErrCancelled) {
			return -1, errors.New("cancelled")
		}
		return i, err
	}
	fmt.Fprintln(os.Stderr, bold(prompt))
	for i, it := range items {
		fmt.Fprintf(os.Stderr, "  %2d) %s\n", i+1, it)
	}
	fmt.Fprint(os.Stderr, "> ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(items) {
		return -1, errors.New("invalid choice")
	}
	return n - 1, nil
}

func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	_ = c.Start()
}
