package cli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/servera-build/servera/internal/dbengine"
)

// generateServeraTS renders a servera.json document as a readable servera.ts: databases
// first, references between services as db.ref("VAR"), shared references as shared("VAR").

var (
	exactRef   = regexp.MustCompile(`^\$\{\{\s*([^.}\s]+)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}$`)
	tsKeyRe    = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	reservedTS = map[string]bool{"defineConfig": true, "service": true, "postgres": true, "mysql": true, "mariadb": true, "redis": true, "mongo": true,
		"shared": true, "secret": true, "environment": true, "default": true, "new": true, "class": true, "function": true, "const": true,
		"let": true, "var": true, "return": true, "import": true, "export": true, "delete": true, "in": true, "for": true, "if": true}
	templateFuncs = map[string]string{"postgres": "postgres", "mysql": "mysql", "mariadb": "mariadb", "valkey": "redis", "redis": "redis", "mongo": "mongo"}
	// engineOption is the option a database function needs to name its template: redis() is
	// Valkey unless it says engine "redis".
	engineOption = map[string]string{"redis": "redis"}
)

func tsIdent(name string, used map[string]bool) string {
	var b strings.Builder
	upper := false
	for i, r := range name {
		switch {
		case unicode.IsLetter(r) || (unicode.IsDigit(r) && b.Len() > 0) || r == '_':
			if upper {
				r = unicode.ToUpper(r)
				upper = false
			} else if i == 0 || b.Len() == 0 {
				r = unicode.ToLower(r)
			}
			b.WriteRune(r)
		default:
			upper = b.Len() > 0
		}
	}
	id := b.String()
	if id == "" {
		id = "svc"
	}
	if reservedTS[id] {
		id += "Service"
	}
	base := id
	for n := 2; used[id]; n++ {
		id = fmt.Sprintf("%s%d", base, n)
	}
	used[id] = true
	return id
}

type tsCtx struct {
	idents map[string]string // service name (lower) → identifier
}

// literal renders v as a TypeScript expression.
func (c *tsCtx) literal(v any, indent string) string {
	switch t := v.(type) {
	case string:
		if m := exactRef.FindStringSubmatch(t); m != nil {
			if strings.EqualFold(m[1], "shared") {
				return fmt.Sprintf("shared(%q)", m[2])
			}
			if id, ok := c.idents[strings.ToLower(m[1])]; ok {
				return fmt.Sprintf("%s.ref(%q)", id, m[2])
			}
		}
		raw, _ := json.Marshal(t)
		return string(raw)
	case map[string]any:
		if len(t) == 0 {
			return "{}"
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range keys {
			key := k
			if !tsKeyRe.MatchString(k) {
				raw, _ := json.Marshal(k)
				key = string(raw)
			}
			fmt.Fprintf(&b, "%s  %s: %s,\n", indent, key, c.literal(t[k], indent+"  "))
		}
		b.WriteString(indent + "}")
		return b.String()
	case []any:
		if len(t) == 0 {
			return "[]"
		}
		parts := make([]string, len(t))
		short := true
		for i, e := range t {
			parts[i] = c.literal(e, indent+"  ")
			short = short && !strings.Contains(parts[i], "\n") && len(parts[i]) < 40
		}
		if short {
			return "[" + strings.Join(parts, ", ") + "]"
		}
		return "[\n" + indent + "  " + strings.Join(parts, ",\n"+indent+"  ") + ",\n" + indent + "]"
	default:
		raw, _ := json.Marshal(t)
		return string(raw)
	}
}

// sourceKeys are the settings of a source that belong to its type; servera.ts tells the type by them. What a
// source of another type left behind is not written.
var sourceKeys = map[any][]string{
	"repo":  {"repo", "branch", "rootDir", "watchPaths", "autoDeploy", "waitForCI"},
	"image": {"image", "autoUpdate"},
	"http":  {"request"},
}

// notInTS is what a service is when servera.ts has no way to say it. Written as service(), it would be read
// as an app.
func notInTS(s iacService) string {
	src, _ := s.Config["source"].(map[string]any)
	switch {
	case src["type"] == "code":
		return "a function"
	case s.Template == "bucket":
		return "a bucket"
	}
	return ""
}

// generateServeraTS writes doc as TypeScript, with notes on what it leaves out as comments.
func generateServeraTS(doc iacDoc, notes []string) string {
	names := make([]string, 0, len(doc.Services))
	var left []string
	for n, s := range doc.Services {
		if is := notInTS(s); is != "" {
			left = append(left, fmt.Sprintf("  // %q: %s, not described in servera.ts yet; apply keeps it as it is.\n", n, is))
			continue
		}
		names = append(names, n)
	}
	sort.Strings(left)
	for _, note := range notes {
		left = append(left, "  // "+strings.Map(func(r rune) rune { // a name may have a line break, which would end the comment
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				return ' '
			}
			return r
		}, note)+"\n")
	}
	sort.Slice(names, func(i, j int) bool {
		ti, tj := doc.Services[names[i]].Template != "", doc.Services[names[j]].Template != ""
		if ti != tj {
			return ti // databases first, so apps can reference them
		}
		return names[i] < names[j]
	})
	used := map[string]bool{}
	c := &tsCtx{idents: map[string]string{}}
	for _, n := range names {
		c.idents[strings.ToLower(n)] = tsIdent(n, used)
	}
	imports := map[string]bool{"defineConfig": true}
	var body strings.Builder
	for _, n := range names {
		s := doc.Services[n]
		opts := map[string]any{}
		for k, v := range normalize(s.Config).(map[string]any) {
			opts[k] = v
		}
		if src, ok := opts["source"].(map[string]any); ok {
			own := sourceKeys[src["type"]]
			for k, v := range src {
				if v == "" || v == nil || !slices.Contains(own, k) {
					delete(src, k)
				}
			}
			if src["repo"] == nil && src["image"] == nil && src["request"] == nil {
				delete(opts, "source") // no configured source (e.g. deployed with servera up)
			}
		}
		if e, ok := engineOption[s.Template]; ok {
			opts["engine"] = e
		}
		// A database's declared extensions are an option of their own (ADR 0027).
		if db, ok := opts["database"].(map[string]any); ok {
			delete(opts, "database")
			if exts, ok := db["extensions"].([]any); ok && len(exts) > 0 {
				opts["extensions"] = exts
			}
		}
		if len(s.Variables) > 0 {
			vars := map[string]any{}
			for k, v := range s.Variables {
				vars[k] = v
			}
			opts["variables"] = vars
		}
		if len(s.Domains) > 0 {
			var ds []any
			for _, d := range s.Domains {
				switch {
				case d.Generated && d.Port == 0:
					ds = append(ds, "generated")
				case d.Hostname != "" && d.Port == 0:
					ds = append(ds, d.Hostname)
				default:
					m := map[string]any{"port": d.Port}
					if d.Generated {
						m["generated"] = true
					} else {
						m["hostname"] = d.Hostname
					}
					ds = append(ds, m)
				}
			}
			opts["domains"] = ds
		}
		if len(s.Volumes) > 0 {
			vs := make([]any, len(s.Volumes))
			for i, v := range s.Volumes {
				vs[i] = v
			}
			opts["volumes"] = vs
		}
		fn := "service"
		if s.Template != "" {
			fn = templateFuncs[s.Template]
			if fn == "" {
				fn = "service"
			}
		}
		if len(s.TCPProxies) > 0 {
			if fn != "service" && len(s.TCPProxies) == 1 && s.TCPProxies[0] == dbengine.Of(s.Template).Port {
				opts["tcpProxy"] = true
			} else {
				ps := make([]any, len(s.TCPProxies))
				for i, p := range s.TCPProxies {
					ps[i] = p
				}
				opts["tcpProxies"] = ps
			}
		}
		imports[fn] = true
		args := fmt.Sprintf("%q", n)
		if len(opts) > 0 {
			args += ", " + c.literal(opts, "  ")
		}
		fmt.Fprintf(&body, "  const %s = %s(%s);\n", c.idents[strings.ToLower(n)], fn, args)
	}
	sharedVars := ""
	if len(doc.SharedVariables) > 0 {
		m := map[string]any{}
		for k, v := range doc.SharedVariables {
			m[k] = v
		}
		sharedVars = "    sharedVariables: " + c.literal(m, "    ") + ",\n"
	}
	if strings.Contains(body.String()+sharedVars, "shared(") {
		imports["shared"] = true
	}
	ids := make([]string, 0, len(names))
	for _, n := range names {
		ids = append(ids, c.idents[strings.ToLower(n)])
	}
	importList := make([]string, 0, len(imports))
	for k := range imports {
		importList = append(importList, k)
	}
	sort.Strings(importList)

	var out strings.Builder
	fmt.Fprintf(&out, "// Servera configuration: servera config plan / servera config apply\n")
	fmt.Fprintf(&out, "// Docs: docs/guides/config-as-code.md. Types: servera-env.d.ts.\n")
	fmt.Fprintf(&out, "import { %s } from \"servera/config\";\n\n", strings.Join(importList, ", "))
	fmt.Fprintf(&out, "export default defineConfig(({ environment }) => {\n")
	out.WriteString(body.String())
	out.WriteString(strings.Join(left, ""))
	fmt.Fprintf(&out, "\n  return {\n    project: %q,\n%s    services: [%s],\n  };\n});\n", doc.Project, sharedVars, strings.Join(ids, ", "))
	return out.String()
}
