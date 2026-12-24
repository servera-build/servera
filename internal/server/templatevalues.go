package server

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/plan"
)

// What a template recognises in a value: secrets, and names that lead to one of the project's services.

var (
	yesOrNo    = regexp.MustCompile(`(?i)^(?:true|false|yes|no|on|off)$`)
	plainCount = regexp.MustCompile(`(?i)^\d{1,6}[a-z]{0,2}$`) // TOKEN_TTL=3600
	// namesSecret is a variable that holds the secret itself, so that a number in it is a PIN and no setting.
	namesSecret = regexp.MustCompile(`(?i)(?:PASSWORD|PASSWD|PASSPHRASE|PASS|PWD|SECRET|TOKEN|KEY|PIN|SALT|PEPPER)$`)
	hexSecret   = regexp.MustCompile(`^(?:[0-9a-f]{2}){8,256}$`)

	schemeSlashes = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)
	portFollows   = regexp.MustCompile(`^\d+(?:[/?#,]|$)`)
	goLogin       = regexp.MustCompile(`(?i)^[^\s:@/]*:(\S+)@[a-z0-9]*\(`)                                                                                             // app:password@tcp(db:3306)/app
	namedPassword = regexp.MustCompile(`(?i)(?:^|[?&;\s{,"'])(?:password|passwd|pwd|accountkey|sharedaccesskey)["']?\s*[:=]\s*(?:'([^']+)'|"([^"]+)"|([^\s;&"',}]+))`) // Server=db;Password=…
)

// withoutRefs is a value whose references are taken out, each byte by a NUL, so that places stay the same.
func withoutRefs(value string) string {
	return refRe.ReplaceAllStringFunc(value, func(ref string) string { return strings.Repeat("\x00", len(ref)) })
}

// written is what a value holds besides references.
func written(value string) string { return strings.TrimSpace(refRe.ReplaceAllString(value, "")) }

// outsideRefs changes what stands between a value's references.
func outsideRefs(value string, change func(string) string) string {
	var b strings.Builder
	last := 0
	for _, at := range refRe.FindAllStringIndex(value, -1) {
		b.WriteString(change(value[last:at[0]]))
		b.WriteString(value[at[0]:at[1]])
		last = at[1]
	}
	b.WriteString(change(value[last:]))
	return b.String()
}

// findPassword is where a connection string has its password written out: in a URL, in the form Go's MySQL
// driver reads, or by its name (JDBC, ADO.NET, libpq).
func findPassword(value string) (from, to int, ok bool) {
	v := withoutRefs(value)
	is := func(from, to int) bool { return strings.Trim(v[from:to], "\x00") != "" }
	for _, at := range schemeSlashes.FindAllStringIndex(v, -1) {
		colon := strings.IndexByte(v[at[1]:], ':')
		if colon < 0 || strings.ContainsAny(v[at[1]:at[1]+colon], "/?# \t\n") {
			continue
		}
		from := at[1] + colon + 1
		end := strings.IndexByte(v[from:], '@')
		if end < 0 || portFollows.MatchString(v[from:]) || strings.ContainsAny(v[from:from+end], " \t\n") {
			continue
		}
		for { // an @ in the password itself
			host := v[from+end+1:]
			if i := strings.IndexAny(host, "/?# \t\n"); i >= 0 {
				host = host[:i]
			}
			more := strings.IndexByte(host, '@')
			if more < 0 {
				break
			}
			end += 1 + more
		}
		if is(from, from+end) {
			return from, from + end, true
		}
	}
	if m := goLogin.FindStringSubmatchIndex(v); m != nil && is(m[2], m[3]) {
		return m[2], m[3], true
	}
	for _, m := range namedPassword.FindAllStringSubmatchIndex(v, -1) {
		for i := 2; i < len(m); i += 2 {
			if m[i] >= 0 && is(m[i], m[i+1]) && !yesOrNo.MatchString(v[m[i]:m[i+1]]) {
				return m[i], m[i+1], true
			}
		}
	}
	return 0, 0, false
}

// isSecret says whether a variable's value is one, by its name or by what it holds.
func isSecret(key, value string) bool {
	w := written(value)
	if w == "" {
		return false
	}
	if _, _, ok := findPassword(value); ok {
		return true
	}
	return (plan.Hides(key) || plan.OwnSecret(key)) && !yesOrNo.MatchString(w) && (namesSecret.MatchString(key) || !plainCount.MatchString(w))
}

// distinctive says whether a secret can be told from an ordinary word, wherever it stands: "postgres" as a
// password cannot, and is a user and a host as well.
func distinctive(secret string) bool {
	return len(secret) >= 16 || len(secret) >= 12 && strings.ContainsAny(secret, "0123456789") && strings.Trim(secret, "0123456789") != ""
}

// leadToPassword writes a reference where a database's password is written out.
func leadToPassword(key, value, password, ref string) string {
	if plan.Hides(key) && strings.TrimSpace(value) == password {
		return ref
	}
	if from, to, ok := findPassword(value); ok {
		found := value[from:to]
		if plain, err := url.PathUnescape(found); found == password || err == nil && plain == password {
			value = value[:from] + ref + value[to:]
		}
	}
	if distinctive(password) {
		value = outsideRefs(value, func(s string) string { return strings.ReplaceAll(s, password, ref) })
	}
	return value
}

// notRailways gives what a project from Railway reads by its RAILWAY_* variables and .railway.internal
// names (ADR 0068) the names every project has. own are the variables the project sets itself.
func notRailways(own map[string]bool) func(string) string {
	return func(value string) string {
		value = refRe.ReplaceAllStringFunc(value, func(ref string) string {
			key := refRe.FindStringSubmatch(ref)[2]
			is, ok := railwayAliases[key]
			if key == "RAILWAY_PRIVATE_DOMAIN" {
				is, ok = "SERVERA_PRIVATE_DOMAIN", true
			}
			if !ok || own[key] {
				return ref
			}
			i := strings.LastIndex(ref, key)
			return ref[:i] + is + ref[i+len(key):]
		})
		return strings.ReplaceAll(value, ".railway.internal", ".servera.internal")
	}
}

// eachText changes the texts of a service's settings that may name another service.
func eachText(cfg *model.ServiceConfig, change func(string) string) {
	cfg.Deploy.StartCommand = change(cfg.Deploy.StartCommand)
	cfg.Deploy.PreDeployCommand = change(cfg.Deploy.PreDeployCommand)
	cfg.Deploy.HealthcheckCommand = change(cfg.Deploy.HealthcheckCommand)
	if cfg.Source.Request != nil {
		req := *cfg.Source.Request
		req.URL, req.Body, req.Headers = change(req.URL), change(req.Body), slices.Clone(req.Headers)
		for i := range req.Headers {
			req.Headers[i] = change(req.Headers[i])
		}
		cfg.Source.Request = &req
	}
}

// privateHosts writes the new private names of services in a variable's value or, without a key, in another
// text, where the old ones are written out: http://api:3000 would lead to the project's own api. All in
// one go, for a new name may be another's old one.
func privateHosts(renamed map[string]string) func(key, value string) string {
	if len(renamed) == 0 {
		return func(_, value string) string { return value }
	}
	var names []string
	for name := range renamed {
		names = append(names, regexp.QuoteMeta(name))
	}
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) })
	any := `(` + strings.Join(names, "|") + `)`
	// A name before a password (//postgres:…@) is a user's.
	at := regexp.MustCompile(`(?:^|[\s"'=,(@]|//)` + any + `(?:\.servera\.internal|:(?:80|\d{3,5})\b)|(?://|@)` + any + `(?:[/,?#\s"')]|$|:\d|:\x00+(?:[^@\x00]|$))`)
	return func(key, value string) string {
		if now, ok := renamed[value]; ok && key != "" && compose.HoldsHost(key) {
			return now
		}
		var b strings.Builder
		last := 0
		for _, m := range at.FindAllStringSubmatchIndex(withoutRefs(value), -1) {
			from, to := max(m[2], m[4]), max(m[3], m[5])
			b.WriteString(value[last:from] + renamed[value[from:to]])
			last = to
		}
		return b.String() + value[last:]
	}
}
