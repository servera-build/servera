package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/servera-build/servera/internal/cli/tui"
)

// savedTemplate is a project that was saved as a template of its workspace (ADR 0124).
type savedTemplate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Services    []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"services"`
	Asks  []templateAsk `json:"asks"`
	Notes []string      `json:"notes,omitempty"` // what of the project it cannot carry

	WorkspaceID string `json:"workspaceId,omitempty"`
	workspace   string // its name, when the person has several
}

// templateAsk is a value that a template was saved without.
type templateAsk struct {
	ID     string   `json:"id"`
	Key    string   `json:"key"`
	Secret bool     `json:"secret"`
	For    []string `json:"for"`
}

// what says what the template is: its description, or the services it makes.
func (t savedTemplate) what() string {
	if t.Description != "" {
		return t.Description
	}
	names := []string{}
	for _, s := range t.Services {
		names = append(names, s.Name)
	}
	return strings.Join(names, ", ")
}

// errTemplatesHidden is what a lookup that found nothing adds when it could not read them all.
var errTemplatesHidden = errors.New("not every saved template can be read with this token: it is limited to projects or a role, or you are a viewer of the workspace")

// savedTemplates are those of the given workspaces, of all of the person's without one. A token for one
// project may not list them, and a server from before ADR 0124 has none: neither is an error of a list,
// but hidden says that there may be more.
func savedTemplates(ctx context.Context, cl *Client, workspaces ...string) (all []savedTemplate, hidden bool, err error) {
	names := map[string]string{}
	if len(workspaces) == 0 {
		me, err := whoami(ctx, cl)
		if err != nil {
			return nil, false, err
		}
		for _, w := range me.Workspaces {
			workspaces = append(workspaces, w.ID)
			if len(me.Workspaces) > 1 {
				names[w.ID] = w.Name
			}
		}
	}
	all = []savedTemplate{}
	for _, w := range workspaces {
		var list []savedTemplate
		var ae *APIError
		err := cl.Do(ctx, http.MethodGet, "/workspaces/"+w+"/templates", nil, &list)
		if errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusNotFound) {
			hidden = hidden || ae.Status == http.StatusForbidden
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, t := range list {
			t.WorkspaceID, t.workspace = w, names[w]
			all = append(all, t)
		}
	}
	return all, hidden, nil
}

// findSaved is the template with that ID or name, nil when there is none.
func findSaved(list []savedTemplate, ref string) (*savedTemplate, error) {
	var found *savedTemplate
	for i, t := range list {
		if t.ID == ref {
			return &list[i], nil
		}
		if strings.EqualFold(t.Name, ref) {
			if found != nil {
				return nil, fmt.Errorf("several workspaces have a template %s: pass its ID (%s or %s)", t.Name, found.ID, t.ID)
			}
			found = &list[i]
		}
	}
	return found, nil
}

// workspaceOf is the ID of the target project's workspace.
func workspaceOf(ctx context.Context, tg *target) (string, error) {
	var there struct {
		Project struct {
			WorkspaceID string `json:"workspaceId"`
		} `json:"project"`
	}
	err := tg.client.Do(ctx, http.MethodGet, "/projects/"+tg.project.ID, nil, &there)
	return there.Project.WorkspaceID, err
}

// savedFor finds a template among those of the target project's workspace, nil when there is none.
func savedFor(ctx context.Context, tg *target, ref string) (*savedTemplate, error) {
	w, err := workspaceOf(ctx, tg)
	if err != nil {
		return nil, err
	}
	list, hidden, err := savedTemplates(ctx, tg.client, w)
	if err != nil {
		return nil, err
	}
	t, err := findSaved(list, ref)
	if t == nil && err == nil && hidden {
		return nil, fmt.Errorf("no built-in template %q, and %w", ref, errTemplatesHidden)
	}
	return t, err
}

// answers pairs what was given, by variable or by service.VARIABLE, with what the template asks for, and
// says what is still missing. An empty answer is one: the value is then set later. A variable that is
// itself the ID of one of the values answers only that one.
func (t savedTemplate) answers(given map[string]string) (answers map[string]string, missing []templateAsk, err error) {
	answers, used := map[string]string{}, map[string]bool{}
	for _, a := range t.Asks {
		names := []string{a.ID}
		if !slices.ContainsFunc(t.Asks, func(b templateAsk) bool { return b.ID == a.Key }) {
			names = append(names, a.Key)
		}
		for _, name := range names {
			if v, ok := given[name]; ok {
				answers[a.ID], used[name] = v, true
				break
			}
		}
		if _, ok := answers[a.ID]; !ok {
			missing = append(missing, a)
		}
	}
	for name := range given {
		if !used[name] {
			return nil, nil, fmt.Errorf("%s does not ask for %s; it asks for %s", t.Name, name, firstNonEmpty(asked(t.Asks), "nothing"))
		}
	}
	return answers, missing, nil
}

func asked(asks []templateAsk) string {
	ids := []string{}
	for _, a := range asks {
		ids = append(ids, a.ID)
	}
	return strings.Join(ids, ", ")
}

// use makes the template's services in the target's project.
func (t savedTemplate) use(ctx context.Context, tg *target, answers map[string]string, server string) ([]Service, error) {
	body := map[string]any{"answers": answers}
	if err := serverBody(ctx, tg.client, server, body); err != nil {
		return nil, err
	}
	var created []Service
	return created, tg.client.Do(ctx, http.MethodPost, "/projects/"+tg.project.ID+"/templates/"+t.ID, body, &created)
}

// addSaved is `servera add -t` for a saved template: in a terminal it asks for what was not given.
func addSaved(ctx context.Context, tg *target, t savedTemplate, given map[string]string, server string, asking bool) ([]Service, error) {
	answers, missing, err := t.answers(given)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 && !asking {
		return nil, fmt.Errorf("%s asks for %s: pass each with -v %s=VALUE (-v %s= sets it later)", t.Name, asked(missing), missing[0].ID, missing[0].ID)
	}
	sayNotes(t.Notes)
	if len(missing) > 0 {
		ui()
	}
	for _, a := range missing {
		who := "For every service"
		if len(a.For) > 0 {
			who = "For " + strings.Join(a.For, ", ")
		}
		if answers[a.ID], err = tui.Ask(a.Key, who+"\nEnter alone sets it later", a.Secret, os.Stdin, os.Stderr); err != nil {
			return nil, err
		}
	}
	return t.use(ctx, tg, answers, server)
}

// sayNotes prints what a template cannot carry.
func sayNotes(notes []string) {
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, yell(n))
	}
}

// ---- saving ------------------------------------------------------------------------------------------

type templatePlace struct {
	Service string `json:"service"`
	Key     string `json:"key"`
}

func (p templatePlace) String() string {
	if p.Service == "" {
		return p.Key
	}
	return p.Service + "." + p.Key
}

// decision is a value of a project, and what a template made from it does with it.
type decision struct {
	Variables []string `json:"variables"`
	Value     string   `json:"value,omitempty"`
	Secret    bool     `json:"secret"`
	Use       string   `json:"use"`

	places []templatePlace
}

// decisions reads the values of the target's environment, each with what was chosen for it (by VARIABLE
// or service.VARIABLE), or else what the server suggests, and what a template cannot carry.
func decisions(ctx context.Context, tg *target, chosen map[string]string) (out []decision, notes []string, err error) {
	var draft struct {
		Values []struct {
			Places    []templatePlace `json:"places"`
			Value     string          `json:"value"`
			Secret    bool            `json:"secret"`
			Suggested string          `json:"suggested"`
		} `json:"values"`
		Notes []string `json:"notes"`
	}
	if err := tg.client.Do(ctx, http.MethodGet, "/projects/"+tg.project.ID+"/template"+tg.envQ(), nil, &draft); err != nil {
		return nil, nil, err
	}
	out = []decision{}
	used := map[string]bool{}
	for _, v := range draft.Values {
		d := decision{Value: v.Value, Secret: v.Secret, Use: v.Suggested, places: v.Places}
		by, exact := "", false
		for _, p := range v.Places {
			d.Variables = append(d.Variables, p.String())
			for _, name := range []string{p.String(), p.Key} {
				use, ok := chosen[name]
				if !ok {
					continue
				}
				used[name] = true
				own := name == p.String()
				if by != "" && own == exact && use != d.Use {
					return nil, nil, fmt.Errorf("%s and %s hold the same secret: %s and %s cannot both be done with it", by, name, d.Use, use)
				}
				if by == "" || own && !exact {
					d.Use, by, exact = use, name, own
				}
				break
			}
		}
		if !slices.Contains([]string{"keep", "generate", "ask"}, d.Use) {
			return nil, nil, fmt.Errorf("%s: %q is not keep, generate or ask", d.Variables[0], d.Use)
		}
		out = append(out, d)
	}
	for name := range chosen {
		if !used[name] {
			return nil, nil, fmt.Errorf("there is nothing to decide about %s in %s / %s", name, tg.project.Name, tg.env.Name)
		}
	}
	return out, draft.Notes, nil
}

func saveTemplate(ctx context.Context, tg *target, name, description string, ds []decision) (savedTemplate, error) {
	type choice struct {
		templatePlace
		Use string `json:"use"`
	}
	values := []choice{}
	for _, d := range ds {
		for _, p := range d.places {
			values = append(values, choice{p, d.Use})
		}
	}
	var t savedTemplate
	return t, tg.client.Do(ctx, http.MethodPost, "/projects/"+tg.project.ID+"/template",
		map[string]any{"environmentId": tg.env.ID, "name": firstNonEmpty(name, tg.project.Name), "description": description, "values": values}, &t)
}

func saveTemplateCmd() *cobra.Command {
	var t targetFlags
	var description string
	var keep, generate, ask []string
	var yes, asJSON bool
	c := &cobra.Command{Use: "save [NAME]", Short: "Save the project as a template of its workspace", Args: takes(0, 1, ""),
		Long: "Save the project as a template of its workspace: its services with their settings, without their data.\n\n" +
			"Secrets are never saved. A new project gets new ones, or they are asked for. The other values are kept.\n" +
			"What becomes of each is shown before anything is saved.",
		RunE: func(cmd *cobra.Command, args []string) error {
			tg, err := resolve(cmd.Context(), t, false)
			if err != nil {
				return err
			}
			chosen := map[string]string{}
			for use, names := range map[string][]string{"keep": keep, "generate": generate, "ask": ask} {
				for _, n := range names {
					if was, ok := chosen[n]; ok && was != use {
						return fmt.Errorf("%s is given to both --%s and --%s", n, was, use)
					}
					chosen[n] = use
				}
			}
			ds, notes, err := decisions(cmd.Context(), tg, chosen)
			if err != nil {
				return err
			}
			sayNotes(notes)
			name := firstNonEmpty(strings.Join(args, ""), tg.project.Name)
			if !yes && len(ds) > 0 {
				rows := [][]string{{dim("VARIABLE"), dim("VALUE"), dim("IN THE TEMPLATE")}}
				for _, d := range ds {
					value := d.Value
					if d.Secret {
						value = "secret"
					}
					rows = append(rows, []string{strings.Join(d.Variables, ", "), value, map[string]string{"keep": "kept as it is", "generate": "a new one each time", "ask": "asked for"}[d.Use]})
				}
				out := os.Stdout
				if asJSON {
					out = os.Stderr
				}
				tableTo(out, rows)
			}
			if err := confirm(fmt.Sprintf("Save %s / %s as the template %s?", tg.project.Name, tg.env.Name, name), yes); err != nil {
				return err
			}
			saved, err := saveTemplate(cmd.Context(), tg, name, description, ds)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(saved)
			}
			fmt.Printf("Saved %s. Add it to a project with `%s`\n", bold(saved.Name), addWith(saved, nil))
			return nil
		}}
	addTargetFlags(c, &t, false)
	c.Flags().StringVar(&description, "description", "", "What it is for")
	c.Flags().StringArrayVar(&keep, "keep", nil, "VARIABLE or service.VARIABLE to save as it is (repeatable)")
	c.Flags().StringArrayVar(&generate, "generate", nil, "VARIABLE or service.VARIABLE to make anew each time (repeatable)")
	c.Flags().StringArrayVar(&ask, "ask", nil, "VARIABLE or service.VARIABLE to ask for each time (repeatable)")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	c.Flags().BoolVar(&asJSON, "json", false, "Output in JSON format")
	return c
}

// deleteSaved deletes the template with that ID or name, once agree has agreed.
func deleteSaved(ctx context.Context, ref string, agree func(savedTemplate) error) (savedTemplate, error) {
	cl, err := apiClient()
	if err != nil {
		return savedTemplate{}, err
	}
	list, hidden, err := savedTemplates(ctx, cl)
	if err != nil {
		return savedTemplate{}, err
	}
	t, err := findSaved(list, ref)
	if err != nil {
		return savedTemplate{}, err
	}
	if t == nil && hidden {
		return savedTemplate{}, fmt.Errorf("no saved template %q found; %w", ref, errTemplatesHidden)
	}
	if t == nil {
		return savedTemplate{}, fmt.Errorf("no saved template %q", ref)
	}
	if err := agree(*t); err != nil {
		return *t, err
	}
	return *t, cl.Do(ctx, http.MethodDelete, "/workspaces/"+t.WorkspaceID+"/templates/"+t.ID, nil, nil)
}

func deleteTemplateCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{Use: "delete NAME", Aliases: []string{"rm"}, Short: "Delete a saved template; projects made from it stay",
		Args: takes(1, 1, "Which saved template?", "servera templates"), RunE: func(cmd *cobra.Command, args []string) error {
			t, err := deleteSaved(cmd.Context(), args[0], func(t savedTemplate) error {
				return confirm("Delete the template "+t.Name+"? It cannot be put back.", yes)
			})
			if err != nil {
				return err
			}
			fmt.Println("Deleted", t.Name)
			return nil
		}}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	return c
}

var plainName = regexp.MustCompile(`^[\p{L}\p{N}_.][\p{L}\p{N}_. -]*$`)

// addWith is the command that adds a saved template: by its name, unless a shell would read that
// otherwise or a built-in template has it.
func addWith(t savedTemplate, builtin []listing) string {
	taken := strings.EqualFold(t.Name, "list") || slices.ContainsFunc(builtin, func(l listing) bool { return strings.EqualFold(l.Key, t.Name) })
	switch {
	case taken || !plainName.MatchString(t.Name):
		return "servera add -t " + t.ID
	case strings.Contains(t.Name, " "):
		return `servera add -t "` + t.Name + `"`
	}
	return "servera add -t " + t.Name
}
