package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/interpolation"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"

	"github.com/servera-build/servera/internal/words"
)

// ---- Loading a file --------------------------------------------------------------------------
//
// A Compose file is a member's text, and the paths in it are paths of their computer. Loading it
// opens nothing here: what names another file is taken out before the library sees it, the library
// is told not to read, its loader refuses every path, and what it would read last (env_file,
// label_file) is taken out of the model between its steps.

// What a file may grow to once its aliases, extends and variables are written out. The largest
// public Compose files stay far below.
const (
	maxNodes     = 50_000
	maxText      = 4 << 20
	maxDepth     = 100
	maxDocuments = 8
	maxResets    = 200
	// maxAliases: the library compares each alias with those before it.
	maxAliases   = 2000
	maxVariables = 1000
	maxPorts     = 1 << 16
	// maxSearch bounds the ${…}s of a line times its length: the library reads the rest of the line
	// again for each.
	maxSearch = 16 << 20
	// maxCompared bounds the resets times what the file becomes: the library compares each with all.
	maxCompared = 4 << 20
	// portNodes is what one port adds to a file, as the library writes it out.
	portNodes = 6
	// maxProblem is the longest message about a file, in characters.
	maxProblem = 1000
)

var (
	errTooMuch      = errors.New("it becomes too large once its aliases, extends and variables are written out")
	errTooManyPorts = fmt.Errorf("it has too many ports once its port ranges, extends and YAML documents are put together: at most %d", maxPorts)
	errTooManyMarks = errors.New("it has too many !reset and !override tags, or extends of other files, for its size")
)

// source is a Compose file that has been read, not loaded.
type source struct {
	content []byte
	// docs are its YAML documents: docs[0] is the one a plan's variables come from.
	docs []map[string]any
	// extends are the files its services extend from, by service, also through others of this file.
	extends map[string]string
	// nodes and resets are how much it is, written out.
	nodes, resets int
}

// readSource reads the file's documents and takes out what extends from other files.
func readSource(content []byte) (*source, error) {
	src := &source{content: content, extends: map[string]string{}}
	var nodes []*yaml.Node
	all := size{}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New(yamlProblem(err))
		}
		if len(nodes) == maxDocuments {
			return nil, fmt.Errorf("it has more than %d YAML documents", maxDocuments)
		}
		one, err := measure(&n, map[*yaml.Node]*size{})
		if err != nil {
			return nil, err
		}
		all = all.plus(one)
		if err := all.check(); err != nil {
			return nil, err
		}
		var data map[string]any
		if err := n.Decode(&data); err != nil {
			return nil, errors.New(yamlProblem(err))
		}
		nodes, src.docs = append(nodes, &n), append(src.docs, data)
	}
	src.resets = all.resets
	grown := all.nodes
	within := map[string][]string{} // the services of this file a service extends
	for _, d := range src.docs {
		for _, section := range extendable {
			entries, _ := d[section].(map[string]any)
			grown += gained(entries, maxNodes, func(name string) int { return count(entries[name]) })
			if section != "services" {
				continue
			}
			for name, e := range entries {
				entry, _ := e.(map[string]any)
				if ref, file, ok := extendsOf(entry); file != "" {
					src.extends[name] = file
				} else if ok {
					within[name] = append(within[name], ref)
				}
			}
		}
	}
	if grown*len(src.docs) > maxNodes { // the library goes over all of it again for each document
		return nil, errTooMuch
	}
	src.nodes = grown
	seen := map[string]bool{}
	var from func(name string) string
	from = func(name string) string {
		if !seen[name] {
			seen[name] = true
			for _, ref := range within[name] {
				if file := from(ref); file != "" && src.extends[name] == "" {
					src.extends[name] = file
				}
			}
		}
		return src.extends[name]
	}
	for name := range within {
		from(name)
	}
	return src, src.withoutFiles(nodes)
}

// extendable are the sections whose entries can extend one another.
var extendable = []string{"services", "jobs"}

// gained is what the entries of a section get from those they extend, where own is what one has
// itself. It stops counting above most.
func gained(entries map[string]any, most int, own func(name string) int) int {
	sizes := map[string]int{}
	var of func(name string) int
	of = func(name string) int {
		if n, ok := sizes[name]; ok {
			return n // 0 while it is being counted: the library reports the circle
		}
		sizes[name] = 0
		n := own(name)
		entry, _ := entries[name].(map[string]any)
		if ref, file, ok := extendsOf(entry); ok && file == "" {
			n += of(ref)
		}
		sizes[name] = min(n, most+1)
		return sizes[name]
	}
	total := 0
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		if ref, file, ok := extendsOf(entry); ok && file == "" {
			total = min(total+of(ref), most+1)
		}
	}
	return total
}

// extendsOf reads an entry's extends: the entry it names, and the file that is in, if another.
func extendsOf(entry map[string]any) (ref, file string, ok bool) {
	switch e := entry["extends"].(type) {
	case string:
		return e, "", true
	case map[string]any:
		ref, _ = e["service"].(string)
		if f := e["file"]; f != nil {
			file = words.Cut(strings.Join(strings.Fields(fmt.Sprint(f)), " "), 100)
			if file == "" {
				file = "another file"
			}
		}
		return ref, file, true
	}
	return "", "", false
}

func count(v any) int {
	n := 1
	switch v := v.(type) {
	case map[string]any:
		for _, e := range v {
			n += 1 + count(e)
		}
	case []any:
		for _, e := range v {
			n += count(e)
		}
	}
	return n
}

// withoutFiles marks every extends that names a file with !reset, which leaves it out. A file
// without one is loaded as it was written.
func (s *source) withoutFiles(nodes []*yaml.Node) error {
	marked, seen := false, map[*yaml.Node]bool{}
	names := map[*yaml.Node]bool{} // mappings whose keys are names: a config may be called extends, and has a file
	for _, n := range nodes {
		if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
			top := target(n.Content[0])
			for i := 0; i+1 < len(top.Content); i += 2 {
				if k := target(top.Content[i]).Value; k == "configs" || k == "secrets" {
					names[target(top.Content[i+1])] = true
				}
			}
		}
	}
	var mark func(n *yaml.Node)
	mark = func(n *yaml.Node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		if n.Kind == yaml.MappingNode && !names[n] {
			for i := 0; i+1 < len(n.Content); i += 2 {
				v := n.Content[i+1]
				if target(n.Content[i]).Value != "extends" || !namesFile(v) {
					continue
				}
				marked = true
				if v.Kind == yaml.AliasNode {
					n.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!reset", Value: "null"}
				} else {
					v.Tag, v.Style = "!reset", v.Style|yaml.TaggedStyle // in its place: an anchor in it may be used elsewhere
				}
			}
		}
		n.HeadComment, n.LineComment, n.FootComment = "", "", ""
		for _, c := range n.Content {
			mark(c)
		}
	}
	for _, n := range nodes {
		mark(n)
	}
	if !marked {
		return nil
	}
	// The marks cost what the person's own resets do, once for each alias of what they are in.
	all := size{}
	for _, n := range nodes {
		one, err := measure(n, map[*yaml.Node]*size{})
		if err != nil {
			return err
		}
		all = all.plus(one)
		if err := all.check(); err != nil {
			return err
		}
	}
	s.resets = all.resets
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	for _, n := range nodes {
		if err := enc.Encode(n); err != nil {
			return errors.New(yamlProblem(err))
		}
	}
	if err := enc.Close(); err != nil {
		return errors.New(yamlProblem(err))
	}
	s.content = out.Bytes()
	return nil
}

// target is the node an alias stands for, or n itself.
func target(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return n.Alias
	}
	return n
}

// namesFile says whether an extends has a file, its own or merged into it.
func namesFile(n *yaml.Node) bool {
	n = target(n)
	if n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		v := target(n.Content[i+1])
		switch target(n.Content[i]).Value {
		case "file":
			if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!null" {
				return true
			}
		case "<<":
			if namesFile(v) {
				return true
			}
			if v.Kind == yaml.SequenceNode {
				for _, m := range v.Content {
					if namesFile(m) {
						return true
					}
				}
			}
		}
	}
	return false
}

// size is what a node becomes once its aliases are written out.
type size struct{ nodes, text, search, resets, aliases, depth int }

func (a size) plus(b size) size {
	// Far above the limits, and far below what an int holds.
	add := func(x, y int) int { return min(x+y, 1<<30) }
	return size{add(a.nodes, b.nodes), add(a.text, b.text), add(a.search, b.search), add(a.resets, b.resets),
		add(a.aliases, b.aliases), max(a.depth, b.depth)}
}

func (a size) check() error {
	switch {
	case a.nodes > maxNodes || a.text > maxText || a.search > maxSearch:
		return errTooMuch
	case a.aliases > maxAliases:
		return fmt.Errorf("it has more than %d YAML aliases", maxAliases)
	case a.resets > maxResets:
		return errTooManyMarks
	}
	return nil
}

// measure finds the size of a node; known holds those of the anchors, nil while one is measured.
func measure(n *yaml.Node, known map[*yaml.Node]*size) (size, error) {
	if n.Kind == yaml.AliasNode {
		s, err := measure(n.Alias, known)
		return s.plus(size{aliases: 1}), err
	}
	if n.Anchor != "" {
		if s, ok := known[n]; ok {
			if s == nil {
				return size{}, fmt.Errorf("the anchor %s contains itself", words.Cut(n.Anchor, 60))
			}
			return *s, nil
		}
		known[n] = nil
	}
	s := size{nodes: 1, text: len(n.Value)}
	if n.Tag == "!reset" || n.Tag == "!override" {
		s.resets = 1
	}
	for line := range strings.Lines(n.Value) {
		s.search = min(s.search+strings.Count(line, "${")*len(line), 1<<30)
	}
	for _, c := range n.Content {
		one, err := measure(c, known)
		if err != nil {
			return size{}, err
		}
		s = s.plus(one)
	}
	if s.depth++; s.depth > maxDepth {
		return size{}, fmt.Errorf("it is nested more than %d levels deep", maxDepth)
	}
	if n.Anchor != "" {
		known[n] = &s
	}
	return s, nil
}

// noFiles is the library's way to other files: there is none.
type noFiles struct{}

func (noFiles) Accept(string) bool { return true }

func (noFiles) Load(context.Context, string) (string, error) {
	return "", errors.New("it names another file, which is not part of the import")
}

func (noFiles) Dir(string) string { return "" }

// load gives the file to the library with env, and says what of each service was taken out.
func (s *source) load(ctx context.Context, env types.Mapping) (*types.Project, map[string][]Note, error) {
	details := types.ConfigDetails{
		WorkingDir:  "/",
		ConfigFiles: []types.ConfigFile{{Filename: "compose.yaml", Content: s.content}},
		Environment: env,
	}
	grown := &growth{}
	options := func(o *loader.Options) {
		o.SetProjectName(projectName, true)
		o.ResolvePaths = false
		o.SkipInclude = true
		o.SkipResolveEnvironment = true
		o.SkipResolveLabels = true
		o.SkipNormalization = true // done below, without the files
		o.ResourceLoaders = []loader.ResourceLoader{noFiles{}}
		grown.watch(o.Interpolate, env)
	}
	if err := s.portsFit(env); err != nil {
		return nil, nil, err
	}
	model, err := loader.LoadModelWithContext(ctx, details, options)
	if grown.tooMuch {
		return nil, nil, errTooMuch
	}
	if err != nil {
		return nil, nil, err
	}
	left := s.takeOut(model)
	model["name"] = projectName
	if model, err = loader.Normalize(model, env); err != nil {
		return nil, nil, err
	}
	project, err := loader.ModelToProject(model, loader.ToOptions(&details, []func(*loader.Options){options}), details)
	if err != nil {
		for name, file := range s.extends {
			services, _ := model["services"].(map[string]any)
			sv, _ := services[name].(map[string]any)
			if sv != nil && sv["image"] == nil && sv["build"] == nil && sv["profiles"] == nil {
				return nil, nil, fmt.Errorf("the service %s has no image here: it extends one of %s, which is not part of the import. "+
					"Put that service into this file", name, file)
			}
		}
		return nil, nil, err
	}
	return project, left, nil
}

const projectName = "import"

// takeOut removes from the model what the library would read from files, and the hooks it copies each
// service into. It says so for each service.
func (s *source) takeOut(model map[string]any) map[string][]Note {
	const files = "the files are not part of the import: put their "
	left := map[string][]Note{}
	for _, section := range extendable {
		entries, _ := model[section].(map[string]any)
		for name, e := range entries {
			entry, _ := e.(map[string]any)
			if file := s.extends[name]; file != "" && section == "services" {
				left[name] = append(left[name], Note{What: "extends: " + file, Why: "the file is not part of the import: put what the service takes from it into this one"})
			}
			for _, k := range []struct{ key, why string }{
				{"env_file", files + "variables under environment, or on the service afterwards"},
				{"label_file", files + "labels under labels"},
				{"pre_start", "nothing runs before a service here: do it in the image's entrypoint or the start command"},
			} {
				v, ok := entry[k.key]
				delete(entry, k.key)
				if list, isList := v.([]any); ok && v != nil && (!isList || len(list) > 0) && section == "services" {
					left[name] = append(left[name], Note{What: k.key, Why: k.why, dotEnv: k.key == "env_file" && isDotEnv(v)})
				}
			}
		}
	}
	return left
}

// isDotEnv says whether an env_file is the .env beside the Compose file, and no other file.
func isDotEnv(v any) bool {
	switch v := v.(type) {
	case string:
		return path.Clean(v) == ".env"
	case map[string]any:
		return isDotEnv(v["path"])
	case []any:
		return len(v) == 1 && isDotEnv(v[0])
	}
	return false
}

// growth watches what the variables of a file become.
type growth struct {
	text    int
	tooMuch bool
}

// watch makes o fill in variables from env and nowhere else, within the limits.
func (g *growth) watch(o *interpolation.Options, env types.Mapping) {
	o.LookupValue = func(name string) (string, bool) {
		v, ok := env[name]
		if g.text += len(v); g.text > maxText {
			g.tooMuch = true
			return "", ok
		}
		return v, ok
	}
	o.Substitute = func(text string, values template.Mapping) (string, error) {
		if g.tooMuch {
			return "", errTooMuch
		}
		return template.Substitute(text, values)
	}
}

// portsFit counts the ports of every service, with those it extends: the library makes an entry of
// its own for each port of a range, and goes over all of them again for each further document.
func (s *source) portsFit(env types.Mapping) error {
	fill, total, all := interpolation.Options{}, 0, 0
	(&growth{}).watch(&fill, env)
	for _, d := range s.docs {
		for _, section := range extendable {
			entries, _ := d[section].(map[string]any)
			own := map[string]int{}
			for name, e := range entries {
				entry, _ := e.(map[string]any)
				ports, _ := entry["ports"].([]any)
				for _, p := range ports {
					text, _ := p.(string)
					// Of a text that cannot be filled in, the library says what is wrong with it.
					text, _ = fill.Substitute(text, template.Mapping(fill.LookupValue))
					own[name] += portCount(text)
				}
				total += own[name]
			}
			total += gained(entries, maxPorts, func(name string) int { return own[name] })
		}
		if all += total; all > maxPorts {
			return errTooManyPorts
		}
	}
	if s.resets*(s.nodes+total*portNodes) > maxCompared {
		return errTooManyMarks
	}
	return nil
}

// portRange is the container's side of a ports entry that is a range.
var portRange = regexp.MustCompile(`(\d+)-(\d+)(?:/[A-Za-z]*)?$`)

// portCount is how many ports an entry of ports stands for: each becomes one of its own.
func portCount(ports string) int {
	m := portRange.FindStringSubmatch(strings.TrimSpace(ports))
	if m == nil {
		return 1
	}
	from, err1 := strconv.Atoi(m[1])
	to, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil || to < from {
		return 1 // the library says what is wrong with it
	}
	return min(to-from+1, maxPorts+1)
}

// problem is what the library or the YAML parser says about a file, at a length to be read.
func problem(err error) string { return words.Cut(err.Error(), maxProblem) }
