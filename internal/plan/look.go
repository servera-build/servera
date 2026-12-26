package plan

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/servera-build/servera/internal/model"
)

// look reads one folder as an app; nil when nothing in it says that it is one. The order is the
// builder's own (Railpack's providers), a Dockerfile before everything.
func look(t *Tree, dir string) *App {
	var a *App
	switch {
	case dockerfile(t, dir) != "":
		a = dockerApp(t, dir, dockerfile(t, dir))
	case t.First(dir, "index.php", "composer.json", "artisan") != "" || t.Has(join(dir, "public/index.php")):
		a = phpApp(t, dir)
	case t.First(dir, "go.mod", "main.go", "go.work") != "":
		a = goApp(t, dir)
	case len(t.Named(dir, "pom.*")) > 0, t.First(dir, "gradlew", "build.gradle", "build.gradle.kts") != "":
		a = javaApp(t, dir)
	case t.Has(join(dir, "Cargo.toml")):
		a = rustApp(t, dir)
	case t.Has(join(dir, "Gemfile")):
		a = rubyApp(t, dir)
	case t.Has(join(dir, "mix.exs")):
		a = &App{Stack: "Elixir", Answers: true}
		if strings.Contains(t.Text(join(dir, "mix.exs")), ":phoenix") {
			a.Stack, a.Env = "Phoenix", map[string]string{"PHX_SERVER": "true"}
		}
		a.driversIn(t.Text(join(dir, "mix.exs")), elixirDrivers)
	case t.First(dir, pythonFiles...) != "":
		a = pythonApp(t, dir)
	case t.First(dir, "deno.json", "deno.jsonc") != "":
		a = denoApp(t, dir)
	case len(t.Named(dir, "*.csproj"))+len(t.Named(dir, "*.fsproj")) > 0:
		a = dotnetApp(t, dir)
	case t.Has(join(dir, "package.json")):
		a = nodeApp(t, dir, readPackage(t, dir))
	case t.Has(join(dir, "gleam.toml")):
		a = &App{Stack: "Gleam", Answers: true}
	case t.First(dir, "CMakeLists.txt", "meson.build") != "":
		a = &App{Stack: "C++", Answers: true}
	case t.Has(join(dir, "start.sh")):
		a = &App{Stack: "Shell", Answers: true}
	default:
		a = siteApp(t, dir)
	}
	if a == nil {
		return nil
	}
	a.Dir = dir
	if a.RootDir == "" {
		a.RootDir = dir
	}
	if a.Builder == "" {
		a.Builder = "railpack"
	}
	a.procfile(t, dir)
	a.lines = append(a.lines, known(t, a)...)
	return a
}

// staticDirs are where a site without a build keeps its pages.
var staticDirs = []string{"", "public", "dist", "build", "site", "www", "docs", "out", "_site", "html"}

// siteApp is a folder of pages.
func siteApp(t *Tree, dir string) *App {
	a := &App{Stack: "Website", Builder: "static", Answers: true, front: true}
	for _, d := range staticDirs {
		at := join(dir, d)
		if d != "" && builtBySomething(t, at) {
			continue // an app of its own, which happens to be called site
		}
		if t.Has(join(at, "index.html")) || t.Has(join(at, "index.htm")) {
			a.StaticDir = d
			if d == "" {
				a.StaticDir = "."
			}
			return a
		}
	}
	if t.Has(join(dir, "Staticfile")) {
		a.StaticDir = "."
		if m := regexp.MustCompile(`(?m)^root:\s*(\S+)`).FindStringSubmatch(t.Text(join(dir, "Staticfile"))); m != nil {
			a.StaticDir = strings.Trim(m[1], `"'/`)
		}
		return a
	}
	// One page under a name of its own is the site all the same.
	if pages := append(t.Named(dir, "*.html"), t.Named(dir, "*.htm")...); len(pages) == 1 {
		a.StaticDir, a.Page = ".", pages[0]
		return a
	}
	return nil
}

// builtBySomething reports whether a folder has a file that says how to build it.
func builtBySomething(t *Tree, dir string) bool {
	return dockerfile(t, dir) != "" || t.First(dir, append([]string{"package.json", "composer.json", "index.php", "go.mod", "Cargo.toml", "Gemfile", "pom.xml", "deno.json"}, pythonFiles...)...) != ""
}

// Dockerfiles.

var (
	otherDockerfile = regexp.MustCompile(`(?i)^(?:dockerfile\.([a-z0-9_-]+)|([a-z0-9_-]+)\.dockerfile)$`)
	// notAnApp are the endings of Dockerfiles that are the same app for another purpose.
	notAnApp        = regexp.MustCompile(`(?i)^(?:dev|development|local|test|tests|testing|ci|debug|base|builder|build|e2e|staging|alpine|slim|arm|arm64|amd64|gpu|cuda|old|bak|example|dockerignore)$`)
	productionFiles = []string{"Dockerfile.prod", "Dockerfile.production"}
	fromRe          = regexp.MustCompile(`(?im)^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)`)
	workdirRe       = regexp.MustCompile(`(?im)^\s*WORKDIR\s+(/\S+)`)
	workerName      = regexp.MustCompile(`(?i)(?:^|[-_.])(?:worker|workers|bot|cron|scheduler|celery|beat|sidekiq|jobs?|queue|consumer|migrator|migrate)(?:$|[-_.])`)
)

// dockerfile is the one a folder is built with: the one named for production before the plain one.
func dockerfile(t *Tree, dir string) string {
	if f := t.First(dir, productionFiles...); f != "" {
		return f
	}
	return t.First(dir, "Dockerfile", "dockerfile", "Containerfile")
}

func dockerApp(t *Tree, dir, file string) *App {
	a := &App{Stack: "Dockerfile", Builder: "dockerfile", Dockerfile: file, Answers: true}
	text := t.Text(join(dir, file))
	expose := exposed(text)
	if a.Port = expose; expose == 0 {
		a.Port = basePort(text)
	}
	a.dev = a.Port
	if from := fromRe.FindAllStringSubmatch(text, -1); from != nil && webServer.MatchString(from[len(from)-1][1]) {
		a.front = true
	}
	// What is inside says more than the file it is built by: its framework and its packages.
	if in := inside(t, dir); in != nil {
		a.kinds, a.front = in.kinds, a.front || in.front && expose == 0
		if in.Stack != "Website" && in.Stack != "Node.js" {
			a.Stack = in.Stack
		}
		a.lines = append(a.lines, in.lines...)
		if in.Volume != "" { // the same place, in the folder the image works in
			if m := workdirRe.FindAllStringSubmatch(text, -1); m != nil {
				a.Volume = path.Join(m[len(m)-1][1], strings.TrimPrefix(in.Volume, "/app/"))
			}
		}
		a.Answers = in.Answers || expose > 0
		// The image does its own migrations, or the framework's command does them.
		if in.PreDeploy != "" && !strings.Contains(text, "migrat") && !strings.Contains(text, "db push") && !strings.Contains(scriptsRun(t, dir, text), "migrat") {
			a.PreDeploy = in.PreDeploy
		}
	}
	return a
}

var (
	exposeLine = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(.+)$`)
	portNumber = regexp.MustCompile(`(?:^|\s)(\d+)(?:/tcp)?(?:\s|$)`)
	stageStart = regexp.MustCompile(`(?im)^\s*FROM\s`)
	webServer  = regexp.MustCompile(`^(?:docker\.io/)?(?:library/)?(?:nginx|nginxinc/|httpd|caddy)`)
	apache     = regexp.MustCompile(`^(?:docker\.io/)?(?:library/)?(?:nginx|httpd|caddy|php:\S*apache|wordpress)`)
)

// exposed is the port a Dockerfile says its last stage listens on, 0 when it does not say. Of
// several it is the first that is neither the encrypted twin of another nor a debugger's.
func exposed(text string) int {
	if at := stageStart.FindAllStringIndex(text, -1); len(at) > 0 && exposeLine.MatchString(text[at[len(at)-1][0]:]) {
		text = text[at[len(at)-1][0]:]
	}
	port := 0
	for _, line := range exposeLine.FindAllStringSubmatch(text, -1) {
		for _, m := range portNumber.FindAllStringSubmatch(strings.ReplaceAll(line[1], " ", "  "), -1) {
			n, _ := strconv.Atoi(m[1])
			if n < 1 || n > 65535 || port != 0 && port != 443 && port != 9229 {
				continue
			}
			port = n
		}
	}
	return port
}

// basePort is the port of a server that an image is built on, for a Dockerfile that adds only pages.
func basePort(text string) int {
	from := fromRe.FindAllStringSubmatch(text, -1)
	switch {
	case from == nil:
	case strings.Contains(from[len(from)-1][1], "nginx-unprivileged"):
		return 8080
	case apache.MatchString(from[len(from)-1][1]):
		return 80
	}
	return 0
}

// scriptsRun is the text of the start scripts a Dockerfile names.
func scriptsRun(t *Tree, dir, text string) string {
	var b strings.Builder
	for _, f := range t.Under(dir) {
		if strings.HasSuffix(f, ".sh") && strings.Contains(text, path.Base(f)) {
			b.WriteString(t.Text(f))
		}
	}
	if pkg := readPackage(t, dir); pkg != nil {
		b.WriteString(pkg.Scripts["start"])
	}
	return b.String()
}

// inside looks at a folder past its Dockerfile.
func inside(t *Tree, dir string) *App {
	var files []File
	for _, p := range t.Under(dir) {
		if dirOf(p) == dir && (matches([]string{"Dockerfile*", "*.dockerfile", "Containerfile", "Procfile"}, path.Base(p)) || IsEnv(p) || isExample(path.Base(p))) {
			continue
		}
		files = append(files, *t.files[p])
	}
	in := look(NewTree(files), dir)
	if in != nil {
		in.lines = slices.DeleteFunc(in.lines, func(l envKnown) bool { return !l.ofStack })
	}
	return in
}

// extra are the other apps of the same folder: a Dockerfile of each (Dockerfile.worker), or the
// lines of a Procfile that are not the site.
func extra(t *Tree, dir string, main *App) (out []App) {
	if main.Builder == "dockerfile" {
		for _, n := range t.In(dir) {
			m := otherDockerfile.FindStringSubmatch(n)
			if m == nil || !t.Has(join(dir, n)) || n == main.Dockerfile || strings.HasPrefix(strings.ToLower(n), "dockerfile.prod") {
				continue
			}
			name := strings.ToLower(m[1] + m[2])
			if notAnApp.MatchString(name) {
				continue
			}
			a := dockerApp(t, dir, n)
			a.Name, a.Dir, a.RootDir, a.PreDeploy = name, dir, dir, ""
			a.Answers = !workerName.MatchString(name)
			a.lines = main.lines
			out = append(out, *a)
		}
		return out
	}
	for _, l := range procfile(t, dir) {
		if l.Name == "web" || l.Name == "release" || main.Builder != "railpack" || main.static() {
			continue
		}
		a := *main
		a.Name, a.Answers, a.Start, a.PreDeploy, a.Port, a.AskStart = l.Name, false, l.Command, "", 0, false
		out = append(out, a)
	}
	return out
}

// Procfile.

func procfile(t *Tree, dir string) []model.ProcfileLine {
	return model.ReadProcfile(t.Text(join(dir, "Procfile")))
}

// procfile takes the commands of a Procfile: web starts the app, release runs before a deployment.
func (a *App) procfile(t *Tree, dir string) {
	lines := procfile(t, dir)
	if a.Builder != "railpack" || a.static() {
		return
	}
	for _, l := range lines {
		switch l.Name {
		case "web":
			a.Start, a.AskStart, a.Answers = l.Command, false, true
		case "release":
			a.PreDeploy = l.Command
		}
	}
	if len(lines) == 1 && lines[0].Name != "web" && lines[0].Name != "release" {
		a.Start, a.AskStart, a.Answers = lines[0].Command, false, false
	}
}

// Drivers: which databases the packages of an app talk to.

type driver struct {
	re   *regexp.Regexp
	kind string
}

func drivers(pairs ...string) (out []driver) {
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, driver{regexp.MustCompile(pairs[i]), pairs[i+1]})
	}
	return out
}

func (a *App) driversIn(text string, list []driver) {
	for _, d := range list {
		if d.re.MatchString(text) && !slices.Contains(a.kinds, d.kind) {
			a.kinds = append(a.kinds, d.kind)
		}
	}
}

var (
	elixirDrivers = drivers(`:postgrex`, Postgres, `:myxql`, MySQL, `:redix`, Redis, `:mongodb`, Mongo, `:ecto_sqlite3`, sqlite)
	goDrivers     = drivers(`github\.com/(?:lib/pq|jackc/pgx)|gorm\.io/driver/postgres|github\.com/uptrace/bun/driver/pgdriver`, Postgres,
		`github\.com/go-sql-driver/mysql|gorm\.io/driver/mysql`, MySQL, `go\.mongodb\.org/mongo-driver`, Mongo,
		`github\.com/(?:redis/go-redis|go-redis/redis|gomodule/redigo|hibiken/asynq)`, Redis,
		`github\.com/mattn/go-sqlite3|modernc\.org/sqlite|gorm\.io/driver/sqlite|github\.com/glebarez/sqlite`, sqlite)
	javaDrivers = drivers(`org\.postgresql|<artifactId>postgresql`, Postgres, `mysql-connector`, MySQL, `mariadb-java-client`, MariaDB,
		`data-mongodb|mongodb-driver`, Mongo, `data-redis|jedis|lettuce|redisson`, Redis, `sqlite-jdbc`, sqlite)
	rubyDrivers   = drivers(`gem ['"]pg['"]`, Postgres, `gem ['"](?:mysql2|trilogy)['"]`, MySQL, `gem ['"](?:mongoid|mongo)['"]`, Mongo, `gem ['"](?:redis|sidekiq|resque)['"]`, Redis, `gem ['"]sqlite3['"]`, sqlite)
	dotnetDrivers = drivers(`Npgsql`, Postgres, `MySqlConnector|Pomelo\.EntityFrameworkCore|MySql\.Data`, MySQL, `MongoDB\.Driver`, Mongo, `StackExchange\.Redis|StackExchangeRedis`, Redis, `(?i)Sqlite`, sqlite, `SqlServer`, foreign)
	phpDrivers    = drivers(`"ext-pdo_pgsql"|"ext-pgsql"`, Postgres, `"ext-pdo_mysql"|"ext-mysqli"`, MySQL, `"mongodb/`, Mongo, `"predis/predis"|"ext-redis"`, Redis)
	pyDrivers     = drivers(`(?m)^(?:psycopg|psycopg2|psycopg2-binary|psycopg-binary|asyncpg|pg8000)$`, Postgres, `(?m)^(?:pymysql|mysqlclient|mysql-connector-python|aiomysql|asyncmy)$`, MySQL,
		`(?m)^(?:pymongo|motor|mongoengine|beanie|odmantic)$`, Mongo, `(?m)^(?:redis|django-redis|rq|arq|celery-redis|aioredis|flask-redis)$`, Redis, `(?m)^aiosqlite$`, sqlite)
)

// Python.

var pythonFiles = []string{"requirements.txt", "pyproject.toml", "Pipfile", "manage.py", "main.py", "app.py", "start.py", "bot.py", "server.py", "hello.py"}

var (
	pyName    = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)(\[[^\]]*\])?`)
	fastAPI   = regexp.MustCompile(`(?m)^(\w+)(?:\s*:\s*\w+)?\s*=\s*(?:fastapi\.)?FastAPI\(`)
	flaskApp  = regexp.MustCompile(`(?m)^(\w+)\s*=\s*(?:flask\.)?Flask\(`)
	starlette = regexp.MustCompile(`(?m)^(\w+)\s*=\s*(?:Starlette|FastHTML|Litestar)\(|^(\w+),\s*rt\s*=\s*fast_app\(`)
	factory   = regexp.MustCompile(`(?m)^def (create_app|make_app)\(\s*\)`)
	factoryIn = regexp.MustCompile(`(?m)^def (create_app|make_app)\(`)
	wsgiRe    = regexp.MustCompile(`WSGI_APPLICATION\s*=\s*['"]([\w.]+)\.application['"]`)
	botRe     = regexp.MustCompile(`(?m)^(?:discord-py|discord|py-cord|nextcord|disnake|python-telegram-bot|aiogram|pytelegrambotapi|telethon|pyrogram|slack-bolt|tweepy)$`)
)

// pythonDeps are the packages an app is installed with, by their normal names, one on a line.
func pythonDeps(t *Tree, dir string) string {
	var out []string
	add := func(s string) (extras string) {
		if m := pyName.FindStringSubmatch(s); m != nil {
			name := strings.ReplaceAll(strings.ToLower(m[1]), "_", "-")
			out = append(out, name)
			for _, e := range strings.Split(strings.Trim(m[2], "[]"), ",") {
				if e = strings.TrimSpace(strings.ToLower(e)); e != "" {
					out = append(out, name+"-"+e) // celery[redis]
				}
			}
		}
		return ""
	}
	for _, f := range t.Named(dir, "requirements*.txt") {
		if strings.Contains(f, "dev") || strings.Contains(f, "test") {
			continue
		}
		for _, line := range strings.Split(t.Text(join(dir, f)), "\n") {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' && line[0] != '-' {
				add(line)
			}
		}
	}
	var py struct {
		Project struct {
			Dependencies []string `toml:"dependencies"`
		} `toml:"project"`
		Tool struct {
			Poetry struct {
				Dependencies map[string]any `toml:"dependencies"`
			} `toml:"poetry"`
		} `toml:"tool"`
	}
	if _, err := toml.Decode(t.Text(join(dir, "pyproject.toml")), &py); err == nil {
		for _, d := range py.Project.Dependencies {
			add(d)
		}
		for d := range py.Tool.Poetry.Dependencies {
			add(d)
		}
	}
	var pip struct {
		Packages map[string]any `toml:"packages"`
	}
	if _, err := toml.Decode(t.Text(join(dir, "Pipfile")), &pip); err == nil {
		for d := range pip.Packages {
			add(d)
		}
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), "\n")
}

func pythonApp(t *Tree, dir string) *App {
	deps := pythonDeps(t, dir)
	has := func(name string) bool { return slices.Contains(strings.Split(deps, "\n"), name) }
	a := &App{Stack: "Python", Answers: true, dev: 8000}
	a.driversIn(deps, pyDrivers)
	if has("sqlalchemy") || has("sqlmodel") || has("flask-sqlalchemy") {
		// SQLAlchemy names the driver in the address, and by itself takes one that may not be here.
		switch {
		case has("psycopg2") || has("psycopg2-binary") || has("mysqlclient"):
		case has("asyncpg"):
			a.scheme = "postgresql+asyncpg://"
		case has("psycopg") || has("psycopg-binary"):
			a.scheme = "postgresql+psycopg://"
		case has("pymysql"):
			a.scheme = "mysql+pymysql://"
		case has("aiomysql"):
			a.scheme = "mysql+aiomysql://"
		}
	}
	if strings.Contains(deps, "celery-redis") || has("celery") && has("redis") {
		a.driversIn("redis", pyDrivers)
	}
	const port = "${PORT:-8000}"
	switch {
	case t.Has(join(dir, "manage.py")) && has("django"):
		a.Stack = "Django"
		a.django(t, dir, has("gunicorn"))
	case has("streamlit") && pyFile(t, dir, regexp.MustCompile(`(?m)^import streamlit|^from streamlit`)) != "":
		a.Stack, a.dev = "Streamlit", 8501
		a.Start = "streamlit run " + pyFile(t, dir, regexp.MustCompile(`(?m)^import streamlit|^from streamlit`)) + " --server.port ${PORT:-8501} --server.address 0.0.0.0 --server.headless true"
	case has("fastapi") || has("fastapi-standard") || has("starlette") || has("python-fasthtml") || has("litestar"):
		a.Stack = "FastAPI"
		if !has("fastapi") {
			a.Stack = "Python"
		}
		re := fastAPI
		file := pyFile(t, dir, re)
		if file == "" {
			re = starlette
			file = pyFile(t, dir, re)
		}
		if file != "" {
			a.Start = "uvicorn " + module(file) + ":" + variable(re, t.Text(join(dir, file))) + " --host 0.0.0.0 --port " + port
			if !strings.Contains(deps, "uvicorn") && !has("fastapi-standard") {
				a.BuildCommand = pipInstall(t, dir, "uvicorn")
			}
		}
	case has("flask"):
		a.Stack, a.dev = "Flask", 5000
		file, app := pyFile(t, dir, flaskApp), ""
		if file != "" {
			app = module(file) + ":" + variable(flaskApp, t.Text(join(dir, file)))
		} else if file = pyFile(t, dir, factory); file != "" {
			app = "'" + module(file) + ":" + factory.FindStringSubmatch(t.Text(join(dir, file)))[1] + "()'"
		} else if file = pyFile(t, dir, factoryIn); file != "" {
			app = "'" + module(file) + ":" + factoryIn.FindStringSubmatch(t.Text(join(dir, file)))[1] + "()'"
		}
		switch {
		case app != "" && has("gunicorn"):
			a.Start = "gunicorn --bind 0.0.0.0:" + port + " " + app
		case app != "":
			a.Start = "flask --app " + module(file) + " run --host 0.0.0.0 --port " + port
		}
	case botRe.MatchString(deps):
		a.Answers = false
	}
	if a.Start == "" && a.Stack != "Django" {
		if f := t.First(dir, "main.py", "app.py", "start.py", "bot.py", "hello.py", "server.py"); f == "" {
			a.AskStart = true
			if f = pyFile(t, dir, regexp.MustCompile(`(?m)^if __name__ == ['"]__main__['"]`)); f != "" {
				a.Start, a.AskStart = "python "+f, false
			}
		}
	}
	switch {
	case t.Has(join(dir, "alembic.ini")) && has("alembic"):
		a.PreDeploy = "alembic upgrade head"
	case has("flask-migrate") && t.HasDir(join(dir, "migrations")):
		app := pyFile(t, dir, flaskApp)
		if app == "" {
			app = pyFile(t, dir, factoryIn)
		}
		a.PreDeploy = "flask --app " + module(app) + " db upgrade"
	}
	return a
}

// pyFile finds the source file something is written in: the shallowest, the usual names first.
func pyFile(t *Tree, dir string, re *regexp.Regexp) string {
	best := ""
	for _, f := range t.Under(dir) {
		rel := f
		if dir != "" {
			rel = f[len(dir)+1:]
		}
		if path.Ext(f) != ".py" || strings.Contains("/"+rel, "/test") || strings.Contains("/"+rel, "/venv/") || !re.MatchString(t.Text(f)) {
			continue
		}
		if best == "" || strings.Count(rel, "/") < strings.Count(best, "/") || strings.Count(rel, "/") == strings.Count(best, "/") && usualFirst(rel, best) {
			best = rel
		}
	}
	return best
}

func usualFirst(a, b string) bool {
	order := []string{"main.py", "app.py", "wsgi.py", "server.py", "__init__.py", "api.py"}
	at := func(f string) int {
		if i := slices.Index(order, path.Base(f)); i >= 0 {
			return i
		}
		return len(order)
	}
	return at(a) < at(b)
}

func module(file string) string {
	return strings.TrimSuffix(strings.ReplaceAll(strings.TrimSuffix(file, ".py"), "/", "."), ".__init__")
}

func variable(re *regexp.Regexp, text string) string {
	for _, m := range re.FindStringSubmatch(text)[1:] {
		if m != "" {
			return m
		}
	}
	return "app"
}

// pipInstall adds a server an app is written for but does not name among its packages.
func pipInstall(t *Tree, dir, name string) string {
	if t.Has(join(dir, "uv.lock")) {
		return "uv pip install " + name
	}
	return "/app/.venv/bin/python -m pip install " + name
}

// django finds what Django needs around its own command.
func (a *App) django(t *Tree, dir string, gunicorn bool) {
	settings := ""
	for _, f := range t.Under(dir) {
		if path.Ext(f) == ".py" && strings.Contains(f, "settings") {
			settings += t.Text(f) + "\n"
		}
	}
	var steps []string
	if !gunicorn {
		steps = append(steps, pipInstall(t, dir, "gunicorn"))
	}
	if regexp.MustCompile(`(?m)^STATIC_ROOT\s*=`).MatchString(settings) {
		steps = append(steps, "python manage.py collectstatic --noinput")
	}
	a.BuildCommand = strings.Join(steps, " && ")
	if m := wsgiRe.FindStringSubmatch(settings); m != nil {
		a.Start = "python manage.py migrate --noinput && gunicorn --bind 0.0.0.0:${PORT:-8000} " + m[1] + ":application"
	} else {
		a.Start = "python manage.py migrate --noinput && python manage.py runserver 0.0.0.0:${PORT:-8000}"
	}
	if regexp.MustCompile(`(?m)^ALLOWED_HOSTS\s*=\s*\[\s*\]`).MatchString(settings) {
		a.notes = append(a.notes, "settings.py lets nobody in: ALLOWED_HOSTS is empty. Add the address of the app, or ['*'].")
	}
	if regexp.MustCompile(`(?s)django\.db\.backends\.sqlite3['"],\s*['"]NAME['"]:\s*BASE_DIR`).MatchString(settings) {
		a.notes = append(a.notes, fileDatabase("settings.py"))
	}
	if regexp.MustCompile(`django\.db\.backends\.postgresql`).MatchString(settings) && !slices.Contains(a.kinds, Postgres) {
		a.kinds = append([]string{Postgres}, a.kinds...)
	}
}

// fileDatabase is said when a database file lies among the app's own files.
func fileDatabase(file string) string {
	return file + " keeps the data in a file beside the app: every deployment starts with an empty one. Read the database from DATABASE_URL."
}

// PHP.

func phpApp(t *Tree, dir string) *App {
	a := &App{Stack: "PHP", Answers: true, front: true, dev: 8000}
	composer := t.Text(join(dir, "composer.json"))
	a.driversIn(composer, phpDrivers)
	switch {
	case t.Has(join(dir, "artisan")):
		a.laravel(t, dir)
	case strings.Contains(composer, `"symfony/framework-bundle"`):
		a.Stack = "Symfony"
		a.Env = map[string]string{"APP_ENV": "prod"}
	default:
		// Plain PHP says which database it uses only in its code.
		for _, f := range t.Under(dir) {
			if path.Ext(f) != ".php" {
				continue
			}
			for kind, re := range map[string]*regexp.Regexp{MySQL: phpMySQL, Postgres: phpPostgres} {
				if re.MatchString(t.Text(f)) && !slices.Contains(a.kinds, kind) {
					a.kinds = append(a.kinds, kind)
				}
			}
		}
		slices.Sort(a.kinds)
		var ext []string
		if slices.Contains(a.kinds, MySQL) {
			ext = append(ext, "pdo_mysql", "mysqli")
		}
		if slices.Contains(a.kinds, Postgres) {
			ext = append(ext, "pdo_pgsql", "pgsql")
		}
		if len(ext) > 0 {
			a.Env = map[string]string{"RAILPACK_PHP_EXTENSIONS": strings.Join(ext, ",")}
		}
	}
	return a
}

// laravel reads the example every Laravel project begins with: most of it is for things the project
// does not use, and its database is a file unless it says otherwise.
func (a *App) laravel(t *Tree, dir string) {
	a.Stack = "Laravel"
	lines := written(t, dir)
	value := func(key string) string {
		for _, l := range lines {
			if l.Key == key && !l.Off {
				return l.Value
			}
		}
		return ""
	}
	redis := slices.Contains(a.kinds, Redis)
	for _, k := range []string{"CACHE_STORE", "CACHE_DRIVER", "SESSION_DRIVER", "QUEUE_CONNECTION", "BROADCAST_CONNECTION", "BROADCAST_DRIVER"} {
		redis = redis || value(k) == "redis"
	}
	for _, l := range lines {
		service, _, _ := strings.Cut(l.Key, "_")
		switch {
		case service == "REDIS" && !redis:
			continue
		case service == "MAIL" || service == "PUSHER" || service == "ABLY" || service == "REVERB" || service == "MEMCACHED":
			l.optional = true
		case service == "AWS":
			l.optional = value("FILESYSTEM_DISK") != "s3"
		}
		a.settled = append(a.settled, l)
	}
	if kind := kindOfWord(value("DB_CONNECTION")); kind == sqlite || kind == "" && len(lines) > 0 && value("DB_HOST") == "" && value("DB_URL") == "" {
		a.settled = append(a.settled, envKnown{envLine: envLine{Key: "DB_DATABASE", Value: "database/database.sqlite"}, file: join(dir, ".env.example"), ofStack: true})
	}
}

var (
	phpMySQL    = regexp.MustCompile(`new mysqli\(|mysqli_connect\(|['"]mysql:`)
	phpPostgres = regexp.MustCompile(`pg_connect\(|['"]pgsql:`)
)

// Go.

func goApp(t *Tree, dir string) *App {
	a := &App{Stack: "Go", Answers: true, dev: 8080}
	a.driversIn(t.Text(join(dir, "go.mod")), goDrivers)
	top := slices.ContainsFunc(t.Named(dir, "*.go"), func(f string) bool {
		return regexp.MustCompile(`(?m)^package main\b`).MatchString(t.Text(join(dir, f)))
	})
	cmds := t.Folders(join(dir, "cmd"))
	if !top && len(cmds) > 1 {
		pick := cmds[0]
		for _, want := range []string{path.Base(goModule(t, dir)), "web", "app", "api", "server"} {
			if slices.Contains(cmds, want) {
				pick = want
			}
		}
		if pick != cmds[0] {
			a.Env = map[string]string{"RAILPACK_GO_BIN": pick}
		}
	}
	if !top && len(cmds) == 0 && !t.Has(join(dir, "go.work")) {
		return nil // a library
	}
	return a
}

func goModule(t *Tree, dir string) string {
	if m := regexp.MustCompile(`(?m)^module\s+(\S+)`).FindStringSubmatch(t.Text(join(dir, "go.mod"))); m != nil {
		return m[1]
	}
	return ""
}

// Java, Rust, Ruby, Deno, .NET.

func javaApp(t *Tree, dir string) *App {
	a := &App{Stack: "Java", Answers: true, dev: 8080}
	var text string
	for _, f := range append(t.Named(dir, "pom.*"), t.Named(dir, "build.gradle*")...) {
		text += t.Text(join(dir, f))
	}
	a.driversIn(text, javaDrivers)
	if !strings.Contains(text, "spring-boot") && !strings.Contains(text, "org.springframework.boot") {
		return a
	}
	a.Stack = "Spring Boot"
	// Spring reads these by itself, whatever application.properties says about localhost.
	settings := ""
	for _, f := range []string{"application.properties", "application.yml", "application.yaml"} {
		settings += t.Text(join(dir, "src/main/resources/"+f))
	}
	file := join(dir, "src/main/resources/application.properties")
	for _, kind := range a.kinds {
		var keys []envLine
		switch kind {
		case Postgres, MySQL, MariaDB:
			if regexp.MustCompile(`url\s*[=:]\s*.*\$\{`).MatchString(settings) {
				continue // it names its own variables
			}
			keys = []envLine{{Key: "SPRING_DATASOURCE_URL", Value: "jdbc:" + map[string]string{Postgres: "postgresql", MySQL: "mysql", MariaDB: "mariadb"}[kind] + "://localhost/app"},
				{Key: "SPRING_DATASOURCE_USERNAME"}, {Key: "SPRING_DATASOURCE_PASSWORD"}}
		case Mongo:
			keys = []envLine{{Key: "SPRING_DATA_MONGODB_URI", Value: "mongodb://localhost/app"}}
		case Redis:
			keys = []envLine{{Key: "SPRING_DATA_REDIS_URL", Value: "redis://localhost"}}
		}
		for _, k := range keys {
			a.lines = append(a.lines, envKnown{envLine: k, file: file, required: true})
		}
	}
	return a
}

func rustApp(t *Tree, dir string) *App {
	a := &App{Stack: "Rust", Answers: true, dev: 8080}
	var c struct {
		Package      map[string]any `toml:"package"`
		Workspace    map[string]any `toml:"workspace"`
		Bin          []any          `toml:"bin"`
		Dependencies map[string]any `toml:"dependencies"`
	}
	text := t.Text(join(dir, "Cargo.toml"))
	if _, err := toml.Decode(text, &c); err == nil && c.Workspace == nil && len(c.Bin) == 0 &&
		!t.Has(join(dir, "src/main.rs")) && !t.HasDir(join(dir, "src/bin")) && t.Has(join(dir, "src/lib.rs")) {
		return nil // a library
	}
	features := func(name, want string) bool {
		m, _ := c.Dependencies[name].(map[string]any)
		list, _ := m["features"].([]any)
		return slices.ContainsFunc(list, func(f any) bool { s, _ := f.(string); return strings.HasPrefix(s, want) })
	}
	add := func(kind string, yes bool) {
		if yes && !slices.Contains(a.kinds, kind) {
			a.kinds = append(a.kinds, kind)
		}
	}
	for _, orm := range []string{"sqlx", "diesel", "sea-orm", "diesel-async"} {
		add(Postgres, features(orm, "postgres") || features(orm, "sqlx-postgres"))
		add(MySQL, features(orm, "mysql") || features(orm, "sqlx-mysql"))
		add(sqlite, features(orm, "sqlite") || features(orm, "sqlx-sqlite"))
	}
	for dep, kind := range map[string]string{"tokio-postgres": Postgres, "postgres": Postgres, "mysql": MySQL, "mysql_async": MySQL, "mongodb": Mongo, "redis": Redis, "fred": Redis, "rusqlite": sqlite} {
		add(kind, c.Dependencies[dep] != nil)
	}
	slices.Sort(a.kinds)
	return a
}

func rubyApp(t *Tree, dir string) *App {
	gems := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(t.Text(join(dir, "Gemfile")), "")
	a := &App{Stack: "Ruby", Answers: true, dev: 3000}
	switch {
	case regexp.MustCompile(`gem ['"]rails['"]`).MatchString(gems) || t.Has(join(dir, "bin/rails")):
		a.Stack, a.front = "Rails", true
		a.driversIn(gems, rubyDrivers)
		a.PreDeploy = "bundle exec rails db:prepare"
		a.Env = map[string]string{"RAILS_ENV": "production", "RAILS_LOG_TO_STDOUT": "true", "RAILS_SERVE_STATIC_FILES": "true"}
		if t.Has(join(dir, "config/credentials.yml.enc")) {
			a.lines = append(a.lines, envKnown{envLine: envLine{Key: "RAILS_MASTER_KEY", Comment: "what is in config/master.key"}, file: join(dir, "config/credentials.yml.enc"), required: true, ofStack: true})
		} else {
			a.lines = append(a.lines, envKnown{envLine: envLine{Key: "SECRET_KEY_BASE"}, file: join(dir, "Gemfile"), required: true, ofStack: true})
		}
		if len(a.kinds) > 0 && slices.Index(a.kinds, sqlite) == 0 {
			a.kinds = a.kinds[1:]
			a.Volume, a.PreDeploy = "/app/storage", ""
			a.Start = "bundle exec rails db:prepare && bundle exec rails server -b 0.0.0.0 -p ${PORT:-3000}"
		}
	case regexp.MustCompile(`gem ['"](?:jekyll|github-pages)['"]`).MatchString(gems):
		return nil
	case regexp.MustCompile(`gem ['"]sinatra['"]`).MatchString(gems):
		a.Stack, a.dev = "Sinatra", 4567
		a.driversIn(gems, rubyDrivers)
	default:
		a.driversIn(gems, rubyDrivers)
	}
	return a
}

func denoApp(t *Tree, dir string) *App {
	a := &App{Stack: "Deno", Answers: true, dev: 8000}
	var c struct {
		Tasks map[string]any `json:"tasks"`
	}
	for _, f := range []string{"deno.json", "deno.jsonc"} {
		if t.Has(join(dir, f)) && t.JSON(join(dir, f), &c) == nil {
			break
		}
	}
	text := t.Text(join(dir, "deno.json")) + t.Text(join(dir, "deno.jsonc"))
	if strings.Contains(text, "fresh") {
		a.Stack, a.front = "Fresh", true
	}
	if c.Tasks["start"] != nil && !strings.Contains(strings.ToLower(asText(c.Tasks["start"])), "--watch") {
		a.Start = "deno task start"
	}
	if c.Tasks["build"] != nil {
		a.BuildCommand = "deno task build"
	}
	a.driversIn(text, drivers(`npm:(?:pg|postgres)\b|jsr:@db/postgres|deno-postgres`, Postgres, `npm:(?:mysql2?)\b`, MySQL, `npm:(?:mongodb|mongoose)`, Mongo, `npm:(?:redis|ioredis)`, Redis))
	return a
}

func asText(v any) string {
	if m, ok := v.(map[string]any); ok {
		v = m["command"]
	}
	s, _ := v.(string)
	return s
}

func dotnetApp(t *Tree, dir string) *App {
	a := &App{Stack: ".NET", Answers: true, dev: 5000}
	var text string
	files := append(t.Named(dir, "*.csproj"), t.Named(dir, "*.fsproj")...)
	for _, f := range files {
		text += t.Text(join(dir, f))
	}
	if strings.Contains(text, "Microsoft.NET.Test.Sdk") {
		return nil
	}
	a.driversIn(text, dotnetDrivers)
	a.Answers = strings.Contains(text, "Sdk.Web") || strings.Contains(text, "Sdk.BlazorWebAssembly")
	var c struct {
		ConnectionStrings map[string]string `json:"ConnectionStrings"`
	}
	_ = t.JSON(join(dir, "appsettings.json"), &c)
	for _, name := range sortedKeys(c.ConnectionStrings) {
		kind := first(a.kinds, func(k string) bool { return k != Redis })
		value := "Host=localhost;"
		if strings.Contains(strings.ToLower(name), "redis") {
			kind, value = Redis, "redis://localhost"
		}
		if kind == "" || kind == sqlite {
			continue
		}
		set := connection(kind, value)
		if kind == Redis {
			set = parts[Redis]["host"] + ":" + parts[Redis]["port"] + ",password=" + parts[Redis]["password"]
		}
		a.given = append(a.given, Variable{Name: "ConnectionStrings__" + name, From: FromDatabase, Of: kind, Value: set, Secret: true, File: join(dir, "appsettings.json")})
	}
	if slices.Contains(a.kinds, foreign) {
		a.kinds = slices.DeleteFunc(a.kinds, func(k string) bool { return k == foreign })
		a.notes = append(a.notes, "It talks to SQL Server, which Servera does not make. Give it the address of one.")
	}
	return a
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
