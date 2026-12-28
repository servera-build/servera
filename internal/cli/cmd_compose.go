package cli

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// composePlan is the part of a Compose import plan the CLI shows (ADR 0038).
type composePlan struct {
	Services []struct {
		Name       string                                      `json:"name"`
		Slug       string                                      `json:"slug"`
		Image      string                                      `json:"image"`
		Build      *struct{ Context string }                   `json:"build"`
		Database   string                                      `json:"database"`
		Version    string                                      `json:"version"`
		Managed    bool                                        `json:"managed"`
		Port       int                                         `json:"port"`
		Public     string                                      `json:"public"`
		Variables  map[string]string                           `json:"variables"`
		NotCarried []struct{ What, Why string }                `json:"notCarried"`
		Volumes    []struct{ Path, Source, SharedWith string } `json:"volumes"`
	} `json:"services"`
	Variables []struct {
		Name     string   `json:"name"`
		Default  string   `json:"default"`
		Required bool     `json:"required"`
		Secret   bool     `json:"secret"`
		UsedBy   []string `json:"usedBy"`
	} `json:"variables"`
	Skipped []struct{ Name, Reason string } `json:"skipped"`
	Notes   []string                        `json:"notes"`
}

type composePreviewOut struct {
	Content string      `json:"content"`
	Plan    composePlan `json:"plan"`
}

// composeSecret is a random secret for a variable the file leaves empty.
func composeSecret() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// composeBody is the request for a file, a URL or stdin ("-").
func composeBody(src string, values map[string]string, choices map[string]map[string]any) (map[string]any, error) {
	body := map[string]any{"values": values, "choices": choices}
	switch {
	case strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://"):
		body["url"] = src
	case src == "-":
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 256<<10+1))
		if err != nil {
			return nil, err
		}
		body["content"] = string(b)
	default:
		b, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		body["content"] = string(b)
	}
	return body, nil
}

func composeCmd() *cobra.Command {
	c := &cobra.Command{Use: "compose", Short: "Import a Docker Compose file as services"}
	var t targetFlags
	var sets, plain, public []string
	var generate, dryRun, asJSON bool
	imp := &cobra.Command{
		Use:   "import FILE|URL|-",
		Short: "Turn a Compose file into services of the project (databases become managed ones)",
		Long: "Plans a Docker Compose file and creates its services in the project: each service becomes a Servera service, and " +
			"official database images become managed databases. --dry-run shows the plan only.",
		Example: "  servera compose import docker-compose.yml\n" +
			"  servera compose import https://github.com/owner/repo/blob/main/compose.yaml --generate\n" +
			"  servera compose import compose.yml --set APP_SECRET=… --plain redis --public db=tcp --dry-run",
		Args: takes(1, 1, "which file?"),
		RunE: func(cmd *cobra.Command, args []string) error {
			values := map[string]string{}
			for _, kv := range sets {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--set takes KEY=VALUE, got %q", kv)
				}
				values[k] = v
			}
			choices := map[string]map[string]any{}
			for _, name := range plain {
				choices[name] = map[string]any{"managed": false}
			}
			for _, p := range public {
				name, how, ok := strings.Cut(p, "=")
				if !ok {
					return fmt.Errorf("--public takes SERVICE=domain|tcp|private, got %q", p)
				}
				if how == "private" {
					how = ""
				}
				if choices[name] == nil {
					choices[name] = map[string]any{}
				}
				choices[name]["public"] = how
			}
			tg, err := resolve(cmd.Context(), t, false)
			if err != nil {
				return err
			}
			body, err := composeBody(args[0], values, choices)
			if err != nil {
				return err
			}
			body["projectId"] = tg.project.ID
			var pv composePreviewOut
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/compose/preview", body, &pv); err != nil {
				return err
			}
			var missing []string
			for _, v := range pv.Plan.Variables {
				if !v.Required || values[v.Name] != "" {
					continue
				}
				if generate && v.Secret {
					values[v.Name] = composeSecret()
					continue
				}
				missing = append(missing, v.Name)
			}
			if asJSON && dryRun {
				return printJSON(pv.Plan)
			}
			if !asJSON {
				printComposePlan(pv.Plan, values)
			}
			if dryRun {
				return nil
			}
			if len(missing) > 0 {
				return fmt.Errorf("these variables need a value: %s (--set KEY=VALUE, or --generate for secrets)", strings.Join(missing, ", "))
			}
			// Import the file as previewed (a URL was fetched once already).
			body = map[string]any{"content": pv.Content, "values": values, "choices": choices}
			var created []Service
			if err := tg.client.Do(cmd.Context(), http.MethodPost, "/projects/"+tg.project.ID+"/compose", body, &created); err != nil {
				return err
			}
			if asJSON {
				return printJSON(created)
			}
			fmt.Printf("\nImported %d services into %s: %s\n", len(created), bold(tg.project.Name), tg.cfg.URL+"/projects/"+tg.project.ID)
			return nil
		},
	}
	addTargetFlags(imp, &t, false)
	imp.Flags().StringArrayVar(&sets, "set", nil, "A value for one of the file's ${VARIABLES} (KEY=VALUE, repeatable)")
	imp.Flags().BoolVar(&generate, "generate", false, "Fill secret variables without a value with random secrets")
	imp.Flags().StringArrayVar(&plain, "plain", nil, "Keep this database service as a plain container, not a managed database (repeatable)")
	imp.Flags().StringArrayVar(&public, "public", nil, "How a service is reached from outside: SERVICE=domain|tcp|private (repeatable)")
	imp.Flags().BoolVar(&dryRun, "dry-run", false, "Show the plan without creating anything")
	imp.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	c.AddCommand(imp)
	return c
}

func printComposePlan(p composePlan, values map[string]string) {
	rows := [][]string{{dim("SERVICE"), dim("BECOMES"), dim("FROM OUTSIDE"), dim("NOTES")}}
	for _, s := range p.Services {
		becomes := s.Image
		switch {
		case s.Managed:
			becomes = "managed " + s.Database + " " + s.Version
		case s.Build != nil:
			becomes = "a service to connect to its repository (" + s.Build.Context + ")"
		}
		pub := map[string]string{"domain": "domain", "tcp": "TCP proxy", "": "private"}[s.Public]
		notes := ""
		if n := len(s.NotCarried); n > 0 {
			notes = fmt.Sprintf("%d not carried over", n)
		}
		name := s.Name
		if s.Slug != s.Name {
			name += " (" + s.Slug + ")"
		}
		rows = append(rows, []string{name, becomes, pub, notes})
	}
	table(rows)
	for _, s := range p.Services {
		for _, v := range s.Volumes {
			if v.SharedWith != "" {
				fmt.Printf("  %s shares %s's volume %s, at %s\n", dim(s.Name+":"), v.SharedWith, v.Source, v.Path)
			}
		}
		for _, n := range s.NotCarried {
			fmt.Printf("  %s %s: %s\n", dim(s.Name+":"), n.What, n.Why)
		}
	}
	for _, s := range p.Skipped {
		fmt.Printf("  %s left out: %s\n", s.Name, s.Reason)
	}
	for _, n := range p.Notes {
		fmt.Println(" ", n)
	}
	if len(p.Variables) > 0 {
		fmt.Println()
		for _, v := range p.Variables {
			state := "set"
			switch {
			case values[v.Name] != "":
			case v.Default != "":
				state = "default " + v.Default
			case v.Required:
				state = "needs a value"
			}
			fmt.Printf("  ${%s}  %s  %s\n", v.Name, state, dim("("+strings.Join(v.UsedBy, ", ")+")"))
		}
	}
}
