package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/servera-build/servera/internal/cli/tui"
	"github.com/servera-build/servera/internal/words"
)

// ---- environments -----------------------------------------------------------------------------------

func environmentCmd() *cobra.Command {
	var t targetFlags
	var asJSON, yes bool
	var duplicate string
	c := &cobra.Command{Use: "environment [ENVIRONMENT]", Aliases: []string{"env"}, Short: "Create, delete, list or link environments",
		Args: takes(0, 1, ""),
		RunE: func(cmd *cobra.Command, args []string) error { // `servera environment NAME` links it
			if len(args) == 0 {
				return cmd.Help()
			}
			return linkEnvironment(cmd, t, args[0])
		}}
	addTargetFlags(c, &t, false)
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List environments", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, false)
		if err != nil {
			return err
		}
		envs, err := tg.client.Environments(cmd.Context(), tg.project.ID)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(envs)
		}
		for _, e := range envs {
			mark := "  "
			if e.ID == tg.env.ID {
				mark = green("● ")
			}
			if e.Preview != nil {
				fmt.Printf("%s%s  %s\n", mark, e.Name, dim(fmt.Sprintf("#%d %s", e.Preview.Number, e.Preview.Title)))
				continue
			}
			fmt.Println(mark + e.Name)
		}
		return nil
	}}
	newEnv := &cobra.Command{Use: "new NAME", Aliases: []string{"create", "add"}, Short: "Create an environment (optionally duplicating another)", Args: takes(1, 1, "what should it be called?"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, false)
			if err != nil {
				return err
			}
			body := map[string]any{"name": args[0]}
			if duplicate != "" {
				src, err := tg.client.ResolveEnvironment(cmd.Context(), tg.project.ID, duplicate)
				if err != nil {
					return err
				}
				body["from"] = src.ID
			}
			var env Environment
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/projects/"+tg.project.ID+"/environments", body, &env); err != nil {
				return err
			}
			if asJSON {
				return printJSON(env)
			}
			fmt.Println("Created environment", bold(env.Name))
			return nil
		}}
	newEnv.Flags().StringVarP(&duplicate, "duplicate", "d", "", "Copy services, settings and variables from this environment")
	var skip bool
	del := &cobra.Command{Use: "delete NAME", Aliases: []string{"rm", "remove"}, Short: "Delete an environment (databases get a final backup)", Args: which("servera environment list"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, false)
			if err != nil {
				return err
			}
			env, err := tg.client.ResolveEnvironment(cmd.Context(), tg.project.ID, args[0])
			if err != nil {
				return err
			}
			if err := confirm("Delete environment "+env.Name+" and stop its services?", yes); err != nil {
				return err
			}
			if err := deleteNamed(cmd.Context(), tg.client, "/projects/"+tg.project.ID+"/environments/"+env.ID, env.Name, skip, "add --skip-final-backup"); err != nil {
				return err
			}
			fmt.Println("Deleted environment", env.Name+putBackHint(cmd.Context(), tg.client, env.ID, env.Name))
			return nil
		}}
	link := &cobra.Command{Use: "link NAME", Short: "Link this directory to an environment", Args: which("servera environment list"),
		RunE: func(cmd *cobra.Command, args []string) error { return linkEnvironment(cmd, t, args[0]) }}
	for _, sc := range []*cobra.Command{list, newEnv, del, link} {
		projectFlag(sc, &t)
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	del.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	skipBackup(del, &skip)
	c.AddCommand(list, newEnv, del, link)
	return c
}

func linkEnvironment(cmd *cobra.Command, t targetFlags, name string) error {
	tg, err := resolve(cmd.Context(), t, false)
	if err != nil {
		return err
	}
	env, err := tg.client.ResolveEnvironment(cmd.Context(), tg.project.ID, name)
	if err != nil {
		return err
	}
	if err := saveLink(tg.cfg, Link{ProjectID: tg.project.ID, ProjectName: tg.project.Name, EnvironmentID: env.ID, EnvironmentName: env.Name}); err != nil {
		return err
	}
	fmt.Println("Linked environment", bold(env.Name))
	return nil
}

// ---- services ----------------------------------------------------------------------------------------

func serviceCmd() *cobra.Command {
	var t targetFlags
	var asJSON, yes bool
	c := &cobra.Command{Use: "service [SERVICE]", Short: "Manage services", Args: takes(0, 1, ""),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			return linkService(cmd, t, args[0])
		}}
	addTargetFlags(c, &t, false)
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List services in the environment", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, false)
		if err != nil {
			return err
		}
		svcs, err := tg.client.Canvas(cmd.Context(), tg.project.ID, tg.env.ID)
		if err != nil {
			return err
		}
		if asJSON {
			out := make([]Service, 0, len(svcs))
			for _, s := range svcs {
				out = append(out, s.Service)
			}
			return printJSON(out)
		}
		rows := [][]string{{dim("NAME"), dim("KIND"), dim("ID")}}
		for _, s := range svcs {
			kind := s.Service.Kind
			if s.Service.Template != "" {
				kind = s.Service.Template
			}
			rows = append(rows, []string{s.Service.Name, kind, dim(s.Service.ID)})
		}
		listed(rows, "No services. Make one with: servera add")
		return nil
	}}
	link := &cobra.Command{Use: "link SERVICE", Short: "Link a service to this directory", Args: which("servera service list"),
		RunE: func(cmd *cobra.Command, args []string) error { return linkService(cmd, t, args[0]) }}
	var st targetFlags
	var skip bool
	del := &cobra.Command{Use: "delete [SERVICE]", Aliases: []string{"remove", "rm"}, Short: "Delete a service (databases get a final backup)", Args: takes(0, 1, ""), RunE: func(cmd *cobra.Command, args []string) error {
		if err := named(&st.service, args); err != nil {
			return err
		}
		tg, err := resolve(cmd.Context(), st, true)
		if err != nil {
			return err
		}
		if err := confirm("Delete service "+tg.service.Service.Name+"?", yes); err != nil {
			return err
		}
		if err := deleteNamed(cmd.Context(), tg.client, "/services/"+tg.service.Service.ID, tg.service.Service.Name, skip, "add --skip-final-backup"); err != nil {
			return err
		}
		if asJSON {
			return printJSON(map[string]string{"deleted": tg.service.Service.ID})
		}
		fmt.Println("Deleted", tg.service.Service.Name+putBackHint(cmd.Context(), tg.client, tg.service.Service.ID, tg.service.Service.Name))
		return nil
	}}
	addTargetFlags(del, &st, true)
	del.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	skipBackup(del, &skip)
	addTargetFlags(list, &t, false)
	addTargetFlags(link, &t, false)
	status := statusCmd()
	var repo, branch, image string
	var source = &cobra.Command{Use: "source", Short: "Connect a service to a repository or image"}
	connect := &cobra.Command{Use: "connect", Short: "Connect a repository (--repo) or image (--image)", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), st, true)
		if err != nil {
			return err
		}
		var source replaced
		switch {
		case repo != "":
			source = replaced{"type": "repo", "repo": repo, "branch": branch, "autoDeploy": true}
		case image != "":
			source = replaced{"type": "image", "image": image}
		default:
			return errors.New("pass --repo or --image")
		}
		if _, err := tg.client.changeConfig(cmd.Context(), tg.service.Service.ID, tg.envQ(), map[string]any{"source": source}); err != nil {
			return err
		}
		fmt.Println("Source connected. Deploy with `servera redeploy --from-source`.")
		return nil
	}}
	addTargetFlags(connect, &st, true)
	connect.Flags().StringVar(&repo, "repo", "", "Repository: GitHub owner/name, or the clone URL of any Git server")
	connect.Flags().StringVar(&branch, "branch", "", "Branch (defaults to the repository's default branch)")
	connect.Flags().StringVar(&image, "image", "", "Docker image")
	source.AddCommand(connect)
	list.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	del.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.AddCommand(list, link, del, status, source, redeployCmd(), restartCmd(), logsCmd(), scaleCmd(), serviceFilesCmd(), moveCmd())
	return c
}

func linkService(cmd *cobra.Command, t targetFlags, ref string) error {
	tg, err := resolve(cmd.Context(), t, false)
	if err != nil {
		return err
	}
	s, err := tg.client.ResolveService(cmd.Context(), tg.project.ID, tg.env.ID, ref)
	if err != nil {
		return err
	}
	if err := saveLink(tg.cfg, Link{ProjectID: tg.project.ID, ProjectName: tg.project.Name, EnvironmentID: tg.env.ID, EnvironmentName: tg.env.Name,
		ServiceID: s.Service.ID, ServiceName: s.Service.Name}); err != nil {
		return err
	}
	fmt.Println("Linked service", bold(s.Service.Name))
	return nil
}

func addCmd() *cobra.Command {
	var t targetFlags
	var database, name, repo, branch, image, address, method, schedule, stack, server string
	var vars []string
	var asJSON bool
	c := &cobra.Command{Use: "add", Short: "Add a service: a database (-d), a repository (-r), an image (-i), a template's services (-t) or a cron job that calls a URL (--url)", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, false)
		if err != nil {
			return err
		}
		if address != "" && schedule == "" {
			return errors.New("say when to call the URL with --cron, such as --cron \"0 6 * * *\" (UTC)")
		}
		if schedule != "" && repo == "" && image == "" && address == "" {
			return errors.New("--cron goes with --url, --repo or --image")
		}
		if method != "" && address == "" {
			return errors.New("--method goes with --url")
		}
		if stack != "" {
			given, err := keyValues(vars)
			if err != nil {
				return err
			}
			return addStack(cmd.Context(), tg, stack, given, server, asJSON)
		}
		body := map[string]any{"name": name}
		if schedule != "" {
			body["cronSchedule"] = schedule
		}
		if err := serverBody(cmd.Context(), tg.client, server, body); err != nil {
			return err
		}
		switch {
		case database != "":
			body["template"] = map[string]string{"postgres": "postgres", "postgresql": "postgres", "redis": "valkey", "valkey": "valkey", "redis-official": "redis", "mysql": "mysql", "mariadb": "mariadb", "mongo": "mongo", "mongodb": "mongo"}[strings.ToLower(database)]
			if body["template"] == "" {
				return fmt.Errorf("unknown database %q (postgres, mysql, mariadb, redis, redis-official, mongo)", database)
			}
		case repo != "":
			body["source"] = map[string]any{"type": "repo", "repo": repo, "branch": branch}
			body["deploy"] = true
		case image != "":
			body["source"] = map[string]any{"type": "image", "image": image}
			body["deploy"] = true
		case address != "":
			body["source"] = requestSource(address, method)
			body["deploy"] = true
		default:
			body["source"] = nil // an empty service; connect a source later
		}
		if len(vars) > 0 {
			if body["variables"], err = keyValues(vars); err != nil {
				return err
			}
		}
		made, err := createService(cmd.Context(), tg, body)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(made)
		}
		fmt.Println("Created service", bold(made.Name))
		if made.OnlyIn != "" {
			fmt.Printf("Deploying in %s only: it does not run in the project's other environments\n", made.OnlyIn)
		}
		return nil
	}}
	addTargetFlags(c, &t, false)
	c.Flags().StringVarP(&database, "database", "d", "", "Database to add: postgres, mysql, mariadb, redis (Valkey), redis-official, mongo")
	c.Flags().StringVarP(&name, "service", "s", "", "Name of the new service")
	c.Flags().StringVarP(&repo, "repo", "r", "", "Repository to deploy: GitHub owner/name, or the clone URL of any Git server")
	c.Flags().StringVar(&branch, "branch", "", "Branch of the repository")
	c.Flags().StringVarP(&image, "image", "i", "", "Docker image to deploy")
	c.Flags().StringVar(&address, "url", "", "URL to call on the --cron schedule; ${{NAME}} in it is one of the service's variables")
	c.Flags().StringVar(&method, "method", "", "Method the URL is called with: GET (the default), POST, PUT, PATCH or DELETE")
	c.Flags().StringVar(&schedule, "cron", "", "Run on this schedule (UTC, cron's five fields) instead of all the time, in the linked environment or the one of -e")
	c.Flags().StringVarP(&stack, "template", "t", "", "Template to add with its databases, wired and deployed: n8n, uptime-kuma, umami…, or a saved one by its name (servera add -t list)")
	c.Flags().StringArrayVarP(&vars, "variables", "v", nil, "KEY=VALUE variable (repeatable); with -t, a value the saved template asks for")
	c.Flags().StringVar(&server, "server", "", "Server to run it on from the start (a Mac, a machine behind a router): name or ID (servera server list)")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	return c
}

// keyValues reads -v KEY=VALUE.
func keyValues(vars []string) (map[string]string, error) {
	m := map[string]string{}
	for _, kv := range vars {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("variable %q must be KEY=VALUE", kv)
		}
		m[k] = v
	}
	return m, nil
}

// createdService is a new service, and where it was deployed when that is not everywhere.
type createdService struct {
	Service
	// OnlyIn is the environment that a cron job was deployed in, when the project has others.
	OnlyIn string `json:"deployedOnlyIn,omitempty"`
}

// createService creates a service in the target's project. When body says deploy, the server deploys it in
// every environment there is. A cron job would then do its work once in each of them (send the same mail
// from staging too), so one with a schedule is deployed here, and only in the target's environment. A
// function's cron starter brings its schedule along.
func createService(ctx context.Context, tg *target, body map[string]any) (createdService, error) {
	deploy := false
	if (body["cronSchedule"] != nil || body["starter"] == "cron") && body["template"] == nil {
		deploy = body["deploy"] == true && body["source"] != nil
		body["deploy"] = false
	}
	var made createdService
	if err := tg.client.Do(ctx, http.MethodPost, "/projects/"+tg.project.ID+"/services", body, &made.Service); err != nil || !deploy {
		return made, err
	}
	if err := tg.client.Do(ctx, http.MethodPost, "/services/"+made.ID+"/deployments"+tg.envQ(), nil, nil); err != nil {
		return made, fmt.Errorf("%s was created, but could not be deployed in %s: %w", made.Name, tg.env.Name, err)
	}
	// It runs either way: without the list, only the note about the other environments is left out.
	if envs, err := tg.client.Environments(ctx, tg.project.ID); err == nil && len(envs) > 1 {
		made.OnlyIn = tg.env.Name
	}
	return made, nil
}

// requestSource is the source of a cron job that only calls a URL (ADR 0118).
func requestSource(address, method string) map[string]any {
	req := map[string]any{"url": address}
	if method != "" {
		req["method"] = strings.ToUpper(method)
	}
	return map[string]any{"type": "http", "request": req}
}

// addStack creates a template's services (an app with its databases, or a saved project) in the project;
// "list" lists the templates. A built-in one goes before a saved one of the same name.
func addStack(ctx context.Context, tg *target, key string, given map[string]string, server string, asJSON bool) error {
	if key == "list" {
		w, err := workspaceOf(ctx, tg)
		if err != nil {
			return err
		}
		return listTemplates(ctx, "", asJSON, w)
	}
	var stacks []listing
	if err := tg.client.Do(ctx, http.MethodGet, "/stacks", nil, &stacks); err != nil {
		return err
	}
	found := false
	keys := []string{}
	for _, st := range stacks {
		keys = append(keys, st.Key)
		found = found || st.Key == strings.ToLower(key)
	}
	var created []Service
	if found {
		if len(given) > 0 {
			return errors.New("-v goes with a saved template that asks for values; set those of a built-in one with `servera variable set`")
		}
		body := map[string]any{}
		if err := serverBody(ctx, tg.client, server, body); err != nil {
			return err
		}
		if err := tg.client.Do(ctx, http.MethodPost, "/projects/"+tg.project.ID+"/stacks/"+strings.ToLower(key), body, &created); err != nil {
			return err
		}
	} else {
		saved, err := savedFor(ctx, tg, key)
		if err != nil {
			return err
		}
		if saved == nil {
			return fmt.Errorf("unknown template %q (%s)", key, strings.Join(keys, ", "))
		}
		if created, err = addSaved(ctx, tg, *saved, given, server, !asJSON && isTTY(os.Stdin) && moving()); err != nil {
			return err
		}
	}
	if asJSON {
		return printJSON(created)
	}
	names := []string{}
	for _, sv := range created {
		names = append(names, bold(sv.Name))
	}
	fmt.Printf("Created %s (deploying)\n", strings.Join(names, ", "))
	return nil
}

// ---- deployments ------------------------------------------------------------------------------------

func listDeployments(ctx context.Context, tg *target, limit int) ([]Deployment, error) {
	var deps []Deployment
	err := tg.client.Do(ctx, http.MethodGet, "/services/"+tg.service.Service.ID+"/deployments"+q("environment", tg.env.ID, "limit", strconv.Itoa(limit)), nil, &deps)
	return deps, err
}

func deploymentCmd() *cobra.Command {
	c := &cobra.Command{Use: "deployment", Aliases: []string{"deployments"}, Short: "Manage deployments"}
	var t targetFlags
	var asJSON bool
	var limit int
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List deployments of a service", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		deps, err := listDeployments(cmd.Context(), tg, limit)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(deps)
		}
		rows := [][]string{{dim("ID"), dim("STATE"), dim("TRIGGER"), dim("SOURCE"), dim("CREATED")}}
		for _, d := range deps {
			src := d.Source.Image
			if d.Source.Commit != "" {
				src = d.Source.Commit[:min(7, len(d.Source.Commit))] + " " + words.Cut(d.Source.Message, 40)
			} else if d.Source.Upload != "" {
				src = "upload " + words.Cut(d.Source.Message, 40)
			}
			state := d.Status
			if state == "building" && d.Config != nil && (d.Config.Source.Type == "image" || d.Config.Source.Type == "http") && d.Source.Upload == "" {
				state = "deploying" // it is fetched, not built
			}
			status := stateWord(state)
			if heldBack(d) {
				status = inColor(words.Word{Label: "Held back", Tone: "warning"})
			}
			rows = append(rows, []string{d.ID, status, words.Trigger(d.Trigger), src, ago(d.CreatedAt)})
		}
		listed(rows, "No deployments. Make one with: servera up")
		return nil
	}}
	addTargetFlags(list, &t, true)
	list.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	list.Flags().IntVar(&limit, "limit", 20, "Number of deployments, at most 100")
	up := upCmd()
	up.Aliases = []string{"deploy"}
	c.AddCommand(list, up, redeployCmd())
	return c
}

func redeployCmd() *cobra.Command {
	var t targetFlags
	var yes, asJSON, fromSource, detach, anyway bool
	var commit string
	c := &cobra.Command{Use: "redeploy [SERVICE]", Short: "Redeploy the latest deployment (or the configured source with --from-source)",
		Args: takes(0, 1, ""),
		Long: "Deploys the latest deployment's commit or image again and waits until it is live. The exit code is 1\n" +
			"when it does not go live. When it was held back because a page is broken on the new version,\n" +
			"the page and what the app printed are shown; --anyway then deploys that same version all the same.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := named(&t.service, args); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			tg, err := resolve(ctx, t, true)
			if err != nil {
				return err
			}
			question := "Redeploy " + tg.service.Service.Name + "?"
			if anyway {
				question = "Deploy the version of " + tg.service.Service.Name + " that was held back?"
			}
			if err := confirm(question, yes || !isTTY(stdin())); err != nil {
				return err
			}
			var d Deployment
			switch {
			case fromSource:
				err = tg.client.Do(ctx, http.MethodPost, "/services/"+tg.service.Service.ID+"/deployments"+tg.envQ(), nil, &d)
			case commit != "":
				err = tg.client.Do(ctx, http.MethodPost, "/services/"+tg.service.Service.ID+"/deployments"+tg.envQ(), map[string]string{"commit": commit}, &d)
			default:
				d, err = redeployOf(ctx, tg, anyway)
			}
			if err != nil {
				return err
			}
			if detach && asJSON {
				return printJSON(d)
			}
			people := !asJSON && forPeople()
			if detach && people {
				ui()
				show(tui.Done("Redeploying "+tg.service.Service.Name, "") + "\n" + tui.Note("Follow it:", "servera logs -b "+d.ID))
				return nil
			}
			if people && moving() {
				p := newProcess("Redeploying "+tg.project.Name+" / "+tg.service.Service.Name, []string{tg.env.Name, hostOf(tg.client.URL)}, "Building", "Starting")
				defer p.stop()
				final, err := p.follow(ctx, tg, d.ID, 0)
				if final == nil {
					return err
				}
				url := ""
				if len(tg.service.Domains) > 0 {
					url = tg.client.address(tg.service.Domains[0])
				}
				p.done("  " + tui.Done(tg.service.Service.Name+" is live", url))
				return nil
			}
			if !asJSON {
				fmt.Printf("Redeploying %s (%s)\n", tg.service.Service.Name, d.ID)
			}
			if detach {
				return nil
			}
			said := ""
			var line func(LogLine)
			if !asJSON {
				line = func(l LogLine) { said = l.Line; printLog(l, false) }
			}
			final, err := followToEnd(ctx, tg.client, d.ID, line, nil)
			if err != nil {
				return err
			}
			if asJSON {
				if err := printJSON(final); err != nil {
					return err
				}
			}
			if final.Status == "active" {
				if !asJSON {
					fmt.Fprintln(os.Stderr, green("✔ Deployed"))
				}
				return nil
			}
			if !asJSON {
				if why := "✖ " + firstNonEmpty(final.StatusDetail, "The deployment ended "+final.Status+"."); said != why {
					fmt.Fprintln(os.Stderr, red(why))
				}
				if heldBack(*final) {
					fmt.Fprintln(os.Stderr, "Deploy it all the same: "+anywayCommand)
				}
			}
			return &exitError{code: 1}
		}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.Flags().BoolVar(&fromSource, "from-source", false, "Deploy the latest commit or image of the configured source")
	c.Flags().StringVar(&commit, "commit", "", "Deploy a specific commit")
	c.Flags().BoolVar(&anyway, "anyway", false, "Deploy the version that was held back, without opening its pages first")
	c.Flags().BoolVarP(&detach, "detach", "d", false, "Return once the deployment is queued")
	c.Flags().BoolVar(&detach, "no-wait", false, "Alias of --detach")
	c.MarkFlagsMutuallyExclusive("anyway", "from-source", "commit")
	return c
}

func activeDeployment(ctx context.Context, tg *target) (*Deployment, error) {
	if tg.service.Deployment != nil && (tg.service.Deployment.Status == "active" || tg.service.Deployment.Status == "crashed") {
		return tg.service.Deployment, nil
	}
	deps, err := listDeployments(ctx, tg, 20)
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		if d.Status == "active" || d.Status == "crashed" {
			return &d, nil
		}
	}
	return nil, errors.New("the service has no running deployment")
}

func restartCmd() *cobra.Command {
	var t targetFlags
	var yes, asJSON bool
	c := &cobra.Command{Use: "restart [SERVICE]", Short: "Restart the running deployment without rebuilding", Args: takes(0, 1, ""), RunE: func(cmd *cobra.Command, args []string) error {
		if err := named(&t.service, args); err != nil {
			return err
		}
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		d, err := activeDeployment(cmd.Context(), tg)
		if err != nil {
			return err
		}
		if err := confirm("Restart "+tg.service.Service.Name+"?", yes || !isTTY(stdin())); err != nil {
			return err
		}
		if err := tg.client.Do(cmd.Context(), http.MethodPost, "/deployments/"+d.ID+"/restart", nil, nil); err != nil {
			return err
		}
		if asJSON {
			return printJSON(map[string]string{"restarted": d.ID})
		}
		fmt.Println("Restarted", tg.service.Service.Name)
		return nil
	}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	return c
}

func downCmd() *cobra.Command {
	var t targetFlags
	var yes bool
	c := &cobra.Command{Use: "down [SERVICE]", Short: "Stop the running deployment of a service", Args: takes(0, 1, ""), RunE: func(cmd *cobra.Command, args []string) error {
		if err := named(&t.service, args); err != nil {
			return err
		}
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		d, err := activeDeployment(cmd.Context(), tg)
		if err != nil {
			return err
		}
		if err := confirm("Stop "+tg.service.Service.Name+"? It goes offline until the next deploy.", yes); err != nil {
			return err
		}
		if err := tg.client.Do(cmd.Context(), http.MethodPost, "/deployments/"+d.ID+"/cancel", nil, nil); err != nil {
			return err
		}
		fmt.Println("Stopped", tg.service.Service.Name)
		return nil
	}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	return c
}

func scaleCmd() *cobra.Command {
	var t targetFlags
	var asJSON bool
	c := &cobra.Command{Use: "scale REPLICAS | REGION=REPLICAS...", Short: "Set the number of replicas", Args: takes(1, 0, "how many?"),
		RunE: func(cmd *cobra.Command, args []string) error {
			total := 0
			for _, a := range args {
				_, n, ok := strings.Cut(a, "=")
				if !ok {
					n = a
				}
				v, err := strconv.Atoi(n)
				if err != nil || v < 0 {
					return fmt.Errorf("invalid replica count %q", a)
				}
				total += v
			}
			if total < 1 || total > 50 {
				return errors.New("replicas must be between 1 and 50")
			}
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			if _, err := tg.client.changeConfig(cmd.Context(), tg.service.Service.ID, tg.envQ(), map[string]any{"deploy": map[string]any{"replicas": total}}); err != nil {
				return err
			}
			var d Deployment
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/services/"+tg.service.Service.ID+"/deployments"+tg.envQ(), nil, &d); err != nil {
				return err
			}
			if asJSON {
				return printJSON(map[string]any{"replicas": total, "deployment": d})
			}
			fmt.Printf("Scaling %s to %d replica(s)\n", tg.service.Service.Name, total)
			return nil
		}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	return c
}

// ---- domains and volumes -----------------------------------------------------------------------------

func domainCmd() *cobra.Command {
	var t targetFlags
	var port int
	var asJSON, yes bool
	c := &cobra.Command{Use: "domain [DOMAIN]", Short: "Generate a domain, or add a custom one", Args: takes(0, 1, ""),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			body := map[string]any{}
			if len(args) == 1 {
				body["hostname"] = args[0]
			}
			if port > 0 {
				body["targetPort"] = port
			}
			var d map[string]any
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/services/"+tg.service.Service.ID+"/domains"+tg.envQ(), body, &d); err != nil {
				return err
			}
			var dns *DomainDNS
			if len(args) == 1 && d["kind"] == "custom" {
				r := setUpDomainDNS(cmd.Context(), tg.client, fmt.Sprint(d["id"]), false)
				dns = &r
				d["dns"] = r
			}
			if asJSON {
				return printJSON(d)
			}
			fmt.Println(bold(fmt.Sprint(d["hostname"])))
			if dns != nil {
				switch dns.Status {
				case "set-up", "already":
					fmt.Println(dim("DNS: " + dns.Detail))
				case "needs-confirmation":
					fmt.Println(dim("DNS: " + dns.Detail))
				default:
					fmt.Println(dim("Point an A/AAAA record (or a CNAME) for this name at your Servera server. The certificate is issued on the first HTTPS request."))
					fmt.Println(dim("(Cloudflare: " + dns.Detail + ")"))
				}
			}
			return nil
		}}
	// Here -p is the port, as in Railway's CLI: the one command where it is not the project.
	c.Flags().StringVar(&t.project, "project", "", "Project ID or name (defaults to linked project)")
	c.Flags().StringVarP(&t.environment, "environment", "e", "", "Environment ID or name (defaults to linked environment)")
	c.Flags().StringVarP(&t.service, "service", "s", "", "Service ID or name (defaults to linked service)")
	c.Flags().IntVarP(&port, "port", "p", 0, "Port the domain routes to")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List the service's domains", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var ds []map[string]any
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/domains"+tg.envQ(), nil, &ds); err != nil {
			return err
		}
		if asJSON {
			return printJSON(ds)
		}
		if len(ds) == 0 {
			fmt.Println("No domains. Make one with: servera domain")
		}
		for _, d := range ds {
			fmt.Printf("%s  %s\n", d["hostname"], dim(fmt.Sprint(d["kind"])))
		}
		return nil
	}}
	del := &cobra.Command{Use: "delete DOMAIN", Aliases: []string{"remove", "rm"}, Short: "Delete a domain", Args: which("servera domain list"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			var ds []map[string]any
			if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/domains"+tg.envQ(), nil, &ds); err != nil {
				return err
			}
			for _, d := range ds {
				if strings.EqualFold(fmt.Sprint(d["hostname"]), args[0]) {
					if err := confirm("Delete domain "+args[0]+"?", yes); err != nil {
						return err
					}
					if err := tg.client.Do(cmd.Context(), http.MethodDelete, "/domains/"+fmt.Sprint(d["id"]), nil, nil); err != nil {
						return err
					}
					fmt.Println("Deleted domain", args[0])
					return nil
				}
			}
			return fmt.Errorf("%s has no domain %s: servera domain list shows them", tg.service.Service.Name, args[0])
		}}
	for _, sc := range []*cobra.Command{list, del} {
		addTargetFlags(sc, &t, true)
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	del.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	var replace bool
	dns := &cobra.Command{Use: "dns DOMAIN", Short: "Point a custom domain at the service through Cloudflare", Args: which("servera domain list"),
		Long: "Creates the domain's DNS records in Cloudflare, with the token the installation has. Records that exist\n" +
			"there now are only replaced with --replace: that moves the traffic they carry to this service.",
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, true)
			if err != nil {
				return err
			}
			id, err := findDomainID(cmd.Context(), tg, args[0])
			if err != nil {
				return err
			}
			r := setUpDomainDNS(cmd.Context(), tg.client, id, replace)
			if asJSON {
				if err := printJSON(r); err != nil {
					return err
				}
			} else {
				for _, ch := range r.Changes {
					if ch.Action == "keep" {
						continue
					}
					line := "  " + ch.Action
					if ch.Before != nil {
						line += " " + ch.Before.Type + " " + ch.Before.Content
					}
					if ch.After != nil {
						line += " → " + ch.After.Type + " " + ch.After.Content
					}
					fmt.Println(dim(line))
				}
				fmt.Println(r.Detail)
			}
			if r.Status == "manual" || r.Status == "needs-confirmation" {
				return &exitError{code: 1}
			}
			return nil
		}}
	addTargetFlags(dns, &t, true)
	dns.Flags().BoolVar(&replace, "replace", false, "Replace the records the name has in Cloudflare now")
	dns.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.AddCommand(list, del, domainStatusCmd(), dns)
	return c
}

// environmentVolumes are the volumes of the target's environment, each once, and its services' names by ID.
func environmentVolumes(ctx context.Context, tg *target) (vols []map[string]any, names map[string]string, err error) {
	var canvas struct {
		Services []struct {
			Service Service          `json:"service"`
			Volumes []map[string]any `json:"volumes"`
		} `json:"services"`
	}
	if err := tg.client.Do(ctx, http.MethodGet, "/projects/"+tg.project.ID+"/canvas"+tg.envQ(), nil, &canvas); err != nil {
		return nil, nil, err
	}
	names = map[string]string{}
	for _, s := range canvas.Services {
		names[s.Service.ID] = s.Service.Name
		for _, v := range s.Volumes {
			if !isShared(v, s.Service.ID) { // the service it belongs to lists it too
				vols = append(vols, v)
			}
		}
	}
	return vols, names, nil
}

// isShared says whether a volume in a service's list belongs to another service (ADR 0138).
func isShared(v map[string]any, serviceID string) bool {
	owner, _ := v["serviceId"].(string)
	return owner != "" && owner != serviceID
}

// volumeUsers names the services that share a volume, the one it belongs to first.
func volumeUsers(v map[string]any, names map[string]string) (out []string) {
	users, _ := v["users"].([]any)
	for _, u := range users {
		u, _ := u.(map[string]any)
		out = append(out, names[fmt.Sprint(u["serviceId"])])
	}
	return out
}

// addVolume gives the service a new volume, or with ref (an ID or a name) one that another service has. owner
// is that service's name.
func addVolume(ctx context.Context, tg *target, mount, ref string) (v map[string]any, owner string, err error) {
	body := map[string]string{"mountPath": mount}
	if ref != "" {
		vols, names, err := environmentVolumes(ctx, tg)
		if err != nil {
			return nil, "", err
		}
		found := slices.DeleteFunc(slices.Clone(vols), func(v map[string]any) bool { return v["id"] != ref })
		if len(found) == 0 {
			found = slices.DeleteFunc(vols, func(v map[string]any) bool { return v["name"] != ref })
		}
		switch len(found) {
		case 0:
			return nil, "", fmt.Errorf("no volume %s in %s: servera volume list -s SERVICE shows a service's", ref, tg.env.Name)
		case 1:
		default:
			return nil, "", fmt.Errorf("%d volumes are called %s: give the ID, which servera volume list -s SERVICE shows", len(found), ref)
		}
		body["volumeId"], owner = fmt.Sprint(found[0]["id"]), names[fmt.Sprint(found[0]["serviceId"])]
	}
	err = tg.client.Do(ctx, http.MethodPost, "/services/"+tg.service.Service.ID+"/volumes"+tg.envQ(), body, &v)
	return v, owner, err
}

func volumeCmd() *cobra.Command {
	var t targetFlags
	var asJSON, yes bool
	var mount, volume string
	c := &cobra.Command{Use: "volume", Aliases: []string{"volumes"}, Short: "Manage volumes"}
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List the service's volumes", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var vs []map[string]any
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/volumes"+tg.envQ(), nil, &vs); err != nil {
			return err
		}
		if asJSON {
			return printJSON(vs)
		}
		if len(vs) == 0 {
			fmt.Println("No volumes. Add one with: servera volume add --mount-path /data")
		}
		var names map[string]string
		if slices.ContainsFunc(vs, func(v map[string]any) bool { return v["users"] != nil }) {
			if _, names, err = environmentVolumes(cmd.Context(), tg); err != nil {
				return err
			}
		}
		for _, v := range vs {
			line := fmt.Sprintf("%s  %s  %s", v["name"], v["mountPath"], dim(fmt.Sprint(v["id"])))
			if users := volumeUsers(v, names); len(users) > 0 {
				line += "  belongs to " + users[0] + ", shared with " + strings.Join(users[1:], ", ")
			}
			fmt.Println(line)
		}
		return nil
	}}
	add := &cobra.Command{Use: "add", Aliases: []string{"create", "new"}, Short: "Add a new volume to the service, or with --volume one that another service has", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(mount, "/") {
			return errors.New("--mount-path starts with a slash: /data")
		}
		v, owner, err := addVolume(cmd.Context(), tg, mount, volume)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(v)
		}
		if volume != "" {
			fmt.Printf("%s now shares %s's volume %s, at %s; it is mounted on the next deploy\n", tg.service.Service.Name, owner, v["name"], mount)
			return nil
		}
		fmt.Printf("Added volume at %s; it is mounted on the next deploy\n", mount)
		return nil
	}}
	add.Flags().StringVarP(&mount, "mount-path", "m", "", "Mount path inside the container")
	add.Flags().StringVarP(&volume, "volume", "v", "", "Share this volume of another service in the environment, by ID or name, instead of making a new one")
	_ = add.MarkFlagRequired("mount-path")
	del := &cobra.Command{Use: "delete [VOLUME]", Aliases: []string{"remove", "rm"}, Short: "Delete a volume, or take one that belongs to another service away (stop the service that runs with it first)", Args: takes(0, 1, ""), RunE: func(cmd *cobra.Command, args []string) error {
		if err := named(&volume, args); err != nil {
			return err
		}
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		var vs []map[string]any
		if err := tg.client.Do(cmd.Context(), http.MethodGet, "/services/"+tg.service.Service.ID+"/volumes"+tg.envQ(), nil, &vs); err != nil {
			return err
		}
		if volume == "" && len(vs) > 1 {
			return fmt.Errorf("%s has %d volumes; name one with -v (servera volume list shows them)", tg.service.Service.Name, len(vs))
		}
		for _, v := range vs {
			if volume == "" || v["id"] == volume || v["name"] == volume || v["mountPath"] == volume {
				question, owner := fmt.Sprintf("Delete volume %s (%s)?", v["name"], v["mountPath"]), ""
				shared := isShared(v, tg.service.Service.ID)
				if shared {
					_, names, err := environmentVolumes(cmd.Context(), tg)
					if err != nil {
						return err
					}
					owner = names[fmt.Sprint(v["serviceId"])]
					question = fmt.Sprintf("Take volume %s (%s) away from %s? It stays with %s, with its data.", v["name"], v["mountPath"], tg.service.Service.Name, owner)
				}
				if err := confirm(question, yes); err != nil {
					return err
				}
				if err := tg.client.Do(cmd.Context(), http.MethodDelete, "/services/"+tg.service.Service.ID+"/volumes/"+fmt.Sprint(v["id"])+tg.envQ(), nil, nil); err != nil {
					return err
				}
				if shared {
					fmt.Printf("Took volume %s away from %s; it stays with %s, with its data\n", v["name"], tg.service.Service.Name, owner)
					return nil
				}
				fmt.Println("Deleted volume", fmt.Sprint(v["name"])+putBackHint(cmd.Context(), tg.client, fmt.Sprint(v["id"]), fmt.Sprint(v["name"])))
				return nil
			}
		}
		if volume == "" {
			return fmt.Errorf("%s has no volume", tg.service.Service.Name)
		}
		return fmt.Errorf("no volume %s: servera volume list shows them", volume)
	}}
	del.Flags().StringVarP(&volume, "volume", "v", "", "Volume ID, name or mount path")
	del.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	for _, sc := range []*cobra.Command{list, add, del} {
		addTargetFlags(sc, &t, true)
		sc.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	}
	c.AddCommand(list, add, del)
	var ft targetFlags
	c.AddCommand(volumeFilesCmds(&ft)...)
	return c
}

// ---- cron, metrics, templates ------------------------------------------------------------------------

func cronCmd() *cobra.Command {
	var t targetFlags
	c := &cobra.Command{Use: "cron", Short: "Run a cron service off-schedule, or stop its run"}
	run := &cobra.Command{Use: "run", Short: "Trigger a cron service now", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		if err := tg.client.Do(cmd.Context(), http.MethodPost, "/services/"+tg.service.Service.ID+"/cron/run"+tg.envQ(), nil, nil); err != nil {
			return err
		}
		fmt.Println("Started", tg.service.Service.Name, "- follow it with `servera logs -d`")
		return nil
	}}
	stop := &cobra.Command{Use: "stop", Short: "Stop the run that is under way; the schedule goes on", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, true)
		if err != nil {
			return err
		}
		if err := tg.client.Do(cmd.Context(), http.MethodPost, "/services/"+tg.service.Service.ID+"/cron/stop"+tg.envQ(), nil, nil); err != nil {
			return err
		}
		fmt.Println("Stopping", tg.service.Service.Name)
		return nil
	}}
	addTargetFlags(run, &t, true)
	addTargetFlags(stop, &t, true)
	c.AddCommand(run, stop, cronListCmd())
	return c
}

func metricsCmd() *cobra.Command {
	var t targetFlags
	var all, asJSON bool
	c := &cobra.Command{Use: "metrics", Short: "Show current CPU and memory usage", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, !all)
		if err != nil {
			return err
		}
		svcs, err := tg.client.Canvas(cmd.Context(), tg.project.ID, tg.env.ID)
		if err != nil {
			return err
		}
		type m struct {
			Service  string  `json:"service"`
			CPU      float64 `json:"cpuPercent"`
			MemoryMB float64 `json:"memoryMB"`
		}
		var out []m
		for _, s := range svcs {
			if all || s.Service.ID == tg.service.Service.ID {
				out = append(out, m{s.Service.Name, s.CPU, s.MemoryMB})
			}
		}
		if asJSON {
			return printJSON(out)
		}
		rows := [][]string{{dim("SERVICE"), dim("CPU"), dim("MEMORY")}}
		for _, x := range out {
			rows = append(rows, []string{x.Service, fmt.Sprintf("%.1f%%", x.CPU), fmt.Sprintf("%.0f MB", x.MemoryMB)})
		}
		table(rows)
		return nil
	}}
	addTargetFlags(c, &t, true)
	c.Flags().BoolVarP(&all, "all", "a", false, "All services of the environment")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	return c
}

func templatesCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{Use: "templates", Aliases: []string{"template"}, Short: "List the templates: the workspace's own, apps with their databases, and databases", RunE: func(cmd *cobra.Command, _ []string) error {
		return listTemplates(cmd.Context(), "", asJSON)
	}}
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	search := &cobra.Command{Use: "search [QUERY]", Short: "Search the templates", Args: takes(0, 1, ""), RunE: func(cmd *cobra.Command, args []string) error {
		return listTemplates(cmd.Context(), strings.Join(args, ""), asJSON)
	}}
	search.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.AddCommand(search, saveTemplateCmd(), deleteTemplateCmd())
	return c
}

// listing is a template as the lists show it: a saved project, an app with its databases (`servera add -t`), or a
// database (`servera add -d`).
type listing struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Workspace   string `json:"workspace,omitempty"` // of a saved one, when the person has several
	Add         string `json:"add"`
}

// listTemplates prints what `servera add` can add, all of it or what has query in it. The saved ones are
// those of the given workspaces, or of all of the person's.
func listTemplates(ctx context.Context, query string, asJSON bool, workspaces ...string) error {
	cl, err := apiClient()
	if err != nil {
		return err
	}
	var apps, databases []listing
	if err := cl.Do(ctx, http.MethodGet, "/stacks", nil, &apps); err != nil {
		return err
	}
	if err := cl.Do(ctx, http.MethodGet, "/templates", nil, &databases); err != nil {
		return err
	}
	own, _, err := savedTemplates(ctx, cl, workspaces...)
	if err != nil {
		return err
	}
	all := []listing{}
	for _, t := range own {
		all = append(all, listing{Key: t.ID, Name: t.Name, Description: t.what(), Category: "Your Templates", Workspace: t.workspace, Add: addWith(t, apps)})
	}
	for i := range apps {
		apps[i].Add = "servera add -t " + apps[i].Key
	}
	for i := range databases {
		databases[i].Category, databases[i].Add = "Database", "servera add -d "+databases[i].Key
	}
	found := []listing{}
	for _, x := range append(append(all, apps...), databases...) {
		if strings.Contains(strings.ToLower(x.Key+" "+x.Name+" "+x.Description+" "+x.Category+" "+x.Workspace), strings.ToLower(query)) {
			found = append(found, x)
		}
	}
	if asJSON {
		return printJSON(found)
	}
	rows := [][]string{{dim("NAME"), dim("KIND"), dim("WHAT IT IS"), dim("ADD IT WITH")}}
	for _, x := range found {
		kind := x.Category
		if x.Workspace != "" {
			kind += " · " + x.Workspace
		}
		rows = append(rows, []string{x.Name, kind, words.Cut(x.Description, 60), x.Add})
	}
	listed(rows, fmt.Sprintf("No template matches %q", query))
	return nil
}

func deployTemplateCmd() *cobra.Command {
	var t targetFlags
	var tmpl []string
	var server string
	c := &cobra.Command{Use: "deploy", Short: "Provision a template (database) into the project", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := resolve(cmd.Context(), t, false)
		if err != nil {
			return err
		}
		if len(tmpl) == 0 {
			return errors.New("pass --template (see `servera templates`)")
		}
		for _, k := range tmpl {
			body := map[string]any{"template": k}
			if err := serverBody(cmd.Context(), tg.client, server, body); err != nil {
				return err
			}
			var sv Service
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/projects/"+tg.project.ID+"/services", body, &sv); err != nil {
				return err
			}
			fmt.Println("Deployed", bold(sv.Name))
		}
		return nil
	}}
	addTargetFlags(c, &t, false)
	c.Flags().StringArrayVarP(&tmpl, "template", "t", nil, "Template key (repeatable)")
	c.Flags().StringVar(&server, "server", "", "Server to run it on from the start: name or ID (servera server list)")
	return c
}

// ---- helpers -------------------------------------------------------------------------------------------

func ago(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return words.Ago(t, time.Now())
}
