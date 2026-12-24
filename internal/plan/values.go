package plan

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Where a variable's value comes from.
const (
	FromPerson     = "person"     // only a person knows it: it is asked for
	FromDatabase   = "database"   // the database made with the apps
	FromAddress    = "address"    // the address an app is given
	FromSecret     = "secret"     // a random secret, made once
	FromFolder     = "folder"     // the folder's own example has a value that works
	FromProduction = "production" // what running on a server means: APP_ENV=production, DEBUG=false
)

// Variable is a value the apps read.
type Variable struct {
	Name string   `json:"name"`
	Apps []string `json:"apps" nullable:"false" description:"The apps that read it, by their names in the plan."`
	From string   `json:"from" enum:"person,database,address,secret,folder,production" description:"Where its value comes from: person is the only one that is asked for."`
	Of   string   `json:"of,omitempty" description:"For database and address: which database or app. For a secret: the database on another server that was written with it."`
	// Value is the value itself (folder, production), or how it is made (Fill).
	Value    string `json:"value,omitempty" description:"The value (folder, production), or how it is made: {DATABASE_URL} is the database's own variable, {url} and {host} are the app's address, {private} its address inside the project, base64:32 is 32 random bytes."`
	Hint     string `json:"hint,omitempty" description:"What the folder says about it."`
	File     string `json:"file,omitempty" description:"The file that names it."`
	Secret   bool   `json:"secret,omitempty" description:"Its name says that it is not to be shown."`
	Optional bool   `json:"optional,omitempty" description:"The app starts without it: it is not asked for, and may be answered."`
	// Own says that the folder's own .env has a value for it. The value is not here: only the
	// person's computer has it, and sends it with the answers.
	Own bool `json:"own,omitempty" description:"The folder's .env has a value for it, which stayed on the person's computer: send it with the answers. A secret that names a database is what that one was written with: send it only when that database is kept."`

	kept bool // Own, for what is a secret of the app itself
}

// Database kinds are the names of Servera's database templates.
const (
	Postgres = "postgres"
	MySQL    = "mysql"
	MariaDB  = "mariadb"
	Redis    = "valkey"
	Mongo    = "mongo"
	sqlite   = "sqlite"
	foreign  = "" // a server Servera has no template for
)

// databaseNames are what people call them.
var databaseNames = map[string]string{Postgres: "Postgres", MySQL: "MySQL", MariaDB: "MariaDB", Redis: "Redis", "redis": "Redis", Mongo: "MongoDB"}

// parts are the variables of each database (templates.go), by what they hold.
var parts = map[string]map[string]string{
	Postgres: {"url": "{DATABASE_URL}", "host": "{PGHOST}", "port": "{PGPORT}", "user": "{PGUSER}", "password": "{PGPASSWORD}", "name": "{PGDATABASE}"},
	MySQL:    {"url": "{MYSQL_URL}", "host": "{MYSQLHOST}", "port": "{MYSQLPORT}", "user": "{MYSQLUSER}", "password": "{MYSQLPASSWORD}", "name": "{MYSQLDATABASE}"},
	Redis:    {"url": "{REDIS_URL}", "host": "{REDISHOST}", "port": "{REDISPORT}", "user": "{REDISUSER}", "password": "{REDISPASSWORD}", "name": "0"},
	Mongo:    {"url": "{MONGO_URL}", "host": "{MONGOHOST}", "port": "{MONGOPORT}", "user": "{MONGOUSER}", "password": "{MONGOPASSWORD}", "name": "app"},
}

func init() { parts[MariaDB] = parts[MySQL] }

var (
	// publicPrefix is how frameworks mark a value that ends up in the page.
	publicPrefix = regexp.MustCompile(`^(?:NEXT_PUBLIC_|NUXT_PUBLIC_|VITE_|REACT_APP_|EXPO_PUBLIC_|GATSBY_|VUE_APP_|PUBLIC_|NG_APP_)`)

	// given is what Servera or the framework sets by itself.
	given    = regexp.MustCompile(`^(?:PORT|HOST|HOSTNAME|BIND|NODE_ENV|RAILS_ENV|RACK_ENV|PWD|HOME|PATH|SHELL|USER|TERM|LANG|CI|NODE_OPTIONS|VERCEL(?:_.*)?|RAILWAY_.*|SERVERA_.*|RENDER(?:_.*)?|FLY_.*|HEROKU_.*|COMPOSE_.*|DOCKER_.*|npm_.*)$`)
	testOnly = regexp.MustCompile(`(?:^|_)(?:TEST|TESTING|E2E|CYPRESS|PLAYWRIGHT|SHADOW)(?:_|$)`)

	secretish  = regexp.MustCompile(`(?i)(?:passw|passphrase|secret|token|credential|private|dsn|(?:^|_)pass$|(?:^|_)pwd$|(?:^|_)key$|(?:^|_)keys$|api_?key)`)
	publicKey  = regexp.MustCompile(`(?i)(?:public|publishable|site)_?key|key_?id$|anon_key`)
	envKind    = regexp.MustCompile(`(?:^|_)(?:ENV|ENVIRONMENT|STAGE)$`)
	debugKey   = regexp.MustCompile(`^(?:[A-Z]+_)?DEBUG$`)
	trueish    = regexp.MustCompile(`(?i)^(?:true|1|yes|on)$`)
	devValue   = regexp.MustCompile(`(?i)^(?:dev|development|local|test|testing)$`)
	listenPort = regexp.MustCompile(`^(?:APP|SERVER|API|HTTP|WEB|LISTEN|BACKEND|SERVICE)_PORT$`)

	// ownSecret are secrets an app makes up for itself: nobody else has to know them.
	ownSecret = regexp.MustCompile(`^(?:[A-Z0-9]+_)*(?:SECRET_KEY_BASE|SESSION_(?:SECRET|KEY|PASSWORD)|JWT(?:_[A-Z]+)*_(?:SECRET|KEY)|JWT_SECRET_KEY|(?:ACCESS|REFRESH|AUTH|CSRF|XSRF)_(?:TOKEN_)?SECRET|TOKEN_SECRET|COOKIE_(?:SECRET|PASSWORD|KEY|SECRET_KEY)|ENCRYPTION_(?:KEY|SECRET)|SIGNING_(?:KEY|SECRET)|HASH_(?:SALT|SECRET|KEY)|(?:TOKEN|PASSWORD|API_TOKEN|TRANSFER_TOKEN)_SALT|CRON_SECRET|REVALIDATE_SECRET|REVALIDATION_SECRET|PREVIEW_SECRET|DRAFT_SECRET|INTERNAL_API_(?:KEY|SECRET))$` +
		`|^(?:SECRET|SECRET_KEY|SECRET_TOKEN|APP_SECRET|APP_KEY|APP_KEYS|APPLICATION_SECRET|DJANGO_SECRET|DJANGO_SECRET_KEY|FLASK_SECRET|FLASK_SECRET_KEY|NEXTAUTH_SECRET|BETTER_AUTH_SECRET|AUTH0_SECRET|PAYLOAD_SECRET|NUXT_SESSION_PASSWORD|SALT|PEPPER|SECURE_KEY|KEYSTONE_SECRET|MEDUSA_SECRET)$`)
	// chooseOne is an example's way to say: make one up.
	chooseOne = regexp.MustCompile(`(?i)change[-_ ]?(?:me|this|it)|^(?:super|my|very|some|a)?[-_ ]?(?:super|very)?[-_ ]?(?:long|strong|secure)?[-_ ]?secret(?:[-_ ]?(?:key|string))?$`)
	makeIt    = regexp.MustCompile(`(?i)openssl rand|random|generate|gen(?:erated?)? (?:a|with)|any (?:long )?string|at least \d+ char|\d+ characters`)

	// provider are names of other companies: what carries one is given out by them.
	provider = regexp.MustCompile(`(?:^|_)(?:STRIPE|PAYPAL|PADDLE|LEMONSQUEEZY|POLAR|SLACK|DISCORD|TELEGRAM|WHATSAPP|GITHUB|GITLAB|BITBUCKET|GOOGLE|GCP|FACEBOOK|META|INSTAGRAM|TWITTER|LINKEDIN|TIKTOK|SPOTIFY|TWITCH|APPLE|MICROSOFT|AZURE|AWS|S3|R2|MINIO|CLOUDFLARE|SUPABASE|FIREBASE|CLERK|AUTH0|OKTA|KINDE|WORKOS|KEYCLOAK|OIDC|OAUTH|SAML|TWILIO|SENDGRID|RESEND|MAILGUN|MAILCHIMP|POSTMARK|SES|OPENAI|ANTHROPIC|GEMINI|GROQ|MISTRAL|COHERE|REPLICATE|HUGGINGFACE|HF|ELEVENLABS|DEEPSEEK|OPENROUTER|PINECONE|PUSHER|ABLY|ALGOLIA|SHOPIFY|SANITY|CONTENTFUL|STORYBLOK|CLOUDINARY|IMGIX|UPLOADTHING|MAPBOX|SENTRY|LINEAR|NOTION|AIRTABLE|ZOOM|PLAID|SVIX|TURNSTILE|RECAPTCHA|HCAPTCHA|VAPID|WEBHOOK|LIVEKIT|INNGEST|TRIGGER|UPSTASH|NEON|TURSO|TMDB|OPENWEATHER|WEATHER|MAPS|CLIENT)(?:_|$)`)

	// canWait are values an app starts without: what they turn on stays off.
	canWait      = regexp.MustCompile(`(?:^|_)(?:SENTRY|ANALYTICS|GA|GTM|GOOGLE_TAG|POSTHOG|PLAUSIBLE|UMAMI|MIXPANEL|SEGMENT|HOTJAR|DATADOG|DD|NEW_RELIC|NEWRELIC|LOGTAIL|AXIOM|HONEYCOMB|OTEL|SMTP|MAIL|MAILER|EMAIL|PROXY|CDN|VERIFICATION)(?:_|$)`)
	saysOptional = regexp.MustCompile(`(?i)\b(?:optional|not required|leave (?:it )?(?:empty|blank)|only (?:needed|required|used) (?:for|in|if|when)|if you (?:want|use|need))\b`)

	blank = regexp.MustCompile(`(?i)^$|your|xxx|change[-_ ]?(?:me|this|it)|replace|<[^>]*>|\.\.\.|…|\btodo\b|insert|placeholder|dummy|fill[-_ ]?(?:me|in)|^(?:secret|password|token|key|string|value|null|none|undefined|abc123?|123456?|foo|bar|test|example)$|^\*+$|^[-_]+$|^\[.*\]$|^\{[^{].*\}$|^(?:sk|pk|rk|whsec|price)_(?:test|live)?_?[x.*]*$|example\.(?:com|org|net)|my-?domain|yourdomain|super-?secret|some-`)

	ownAddress = regexp.MustCompile(`^(?:[A-Z0-9]+_)*(?:APP|SITE|BASE|ROOT|PUBLIC|NEXTAUTH|AUTH|BETTER_AUTH|SERVER|WEB|WEBSITE|WEBAPP|CANONICAL|EXTERNAL|DEPLOY|DEPLOYMENT|FRONTEND|FRONT_END|CLIENT|BACKEND|BACK_END|API|API_BASE|DASHBOARD|ADMIN|CORS|ALLOWED|TRUSTED|CSRF_TRUSTED|WS|WEBSOCKET|SOCKET|GRAPHQL)_(?:URL|URI|URLS|ORIGIN|ORIGINS|HOST|HOSTS|HOSTNAME|DOMAIN|ADDRESS|ENDPOINT)$|^(?:URL|ORIGIN|DOMAIN|PHX_HOST|API|CORS_ORIGIN|CORS_ORIGINS|CORS_ALLOWED_ORIGINS|DJANGO_ALLOWED_HOSTS|NEXT_PUBLIC_API)$`)
	hostOnly   = regexp.MustCompile(`(?:HOST|HOSTS|HOSTNAME|DOMAIN)$`)
	localHosts = regexp.MustCompile(`(?i)^(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[?::1\]?|host\.docker\.internal)(?::\d+)?(?:,.*)?$`)
	anyLocal   = regexp.MustCompile(`(?i)^(https?|wss?)://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|host\.docker\.internal)(?::(\d+))?(/[^\s?#]*)?`)
	apiSide    = regexp.MustCompile(`(?:^|_)(?:API|BACKEND|BACK_END|SERVER|GRAPHQL|WS|WEBSOCKET|SOCKET)(?:_|$)`)
	webSide    = regexp.MustCompile(`(?:^|_)(?:FRONTEND|FRONT_END|CLIENT|WEB|WEBAPP|WEBSITE|SITE|CORS|ALLOWED_ORIGINS?|DASHBOARD)(?:_|$)`)

	// otherFront are names for pages that another app serves.
	otherFront = regexp.MustCompile(`(?:^|_)(?:FRONTEND|FRONT_END|CLIENT|CORS|ALLOWED_ORIGINS?|DASHBOARD)(?:_|$)`)

	databaseKey   = regexp.MustCompile(`^(?:[A-Z0-9]+_)*?(SPRING_DATASOURCE|SPRING_DATA_REDIS|SPRING_DATA_MONGODB|DATASOURCE|DATABASE|DB|SQL|POSTGRESQL|POSTGRES|PG|MYSQL|MARIADB|REDIS|VALKEY|KV|MONGODB|MONGO|CELERY_BROKER|CELERY_RESULT_BACKEND|BROKER|RESULT_BACKEND|QUEUE|DIRECT)_?(PRISMA_URL|URL_NON_POOLING|DIRECT_URL|URL|URI|DSN|CONNECTION_STRING|CONN_STR|HOST|HOSTNAME|SERVER|ADDR|ADDRESS|PORT|USERNAME|USER|PASSWORD|PASSWD|PASS|PWD|NAME|DATABASE|DBNAME|DB|INDEX)?$`)
	databaseWhich = regexp.MustCompile(`^(?:[A-Z0-9]+_)*(?:DB|DATABASE)_(?:CONNECTION|DRIVER|TYPE|ENGINE|CLIENT|DIALECT|PROVIDER|ADAPTER|VENDOR)$`)
	databaseTLS   = regexp.MustCompile(`^(?:[A-Z0-9]+_)*(?:DB|DATABASE|PG|POSTGRES|MYSQL|REDIS|MONGO|MONGODB)_?(?:SSL|TLS|SSLMODE|SSL_MODE|USE_SSL|REQUIRE_SSL|SSL_REQUIRED)$`)
	restAPI       = regexp.MustCompile(`REST|(?:^|_)(?:TOKEN|API)(?:_|$)|READ_ONLY`)
	sqlitePath    = regexp.MustCompile(`(?i)(?:^file:|^sqlite|\.(?:db|sqlite3?)$|^:memory:$)`)
	sqliteKey     = regexp.MustCompile(`^(?:[A-Z0-9]+_)*(?:DB|DATABASE|SQLITE|SQLITE_DB|SQLITE_DATABASE)_(?:PATH|FILE|FILENAME|FILE_NAME|LOCATION)$`)

	keyValueDSN = regexp.MustCompile(`(?i)\bhost=\S+`)
	goMySQL     = regexp.MustCompile(`@tcp\([^)]*\)/[^?]*(\?\S*)?$`)
	adoNet      = regexp.MustCompile(`(?i)(?:^|;)\s*(?:host|server|data source)\s*=[^;]+;`)
	redisIndex  = regexp.MustCompile(`^rediss?://[^/]*(/\d+)$`)
	mongoName   = regexp.MustCompile(`^mongodb(?:\+srv)?://[^/]*/([A-Za-z0-9_-]+)`)
)

// kindOfScheme names the database an address is for; ok is false when it is no database.
func kindOfScheme(value string) (kind string, ok bool) {
	v := strings.ToLower(strings.TrimPrefix(strings.ToLower(value), "jdbc:"))
	m := scheme.FindStringSubmatch(v)
	if m == nil {
		if sqlitePath.MatchString(v) {
			return sqlite, true
		}
		return "", false
	}
	switch base, _, _ := strings.Cut(m[1], "+"); base {
	case "postgres", "postgresql", "psql", "pgsql", "postgis", "prisma", "ecto":
		return Postgres, true
	case "mysql", "mysql2", "mariadb":
		return MySQL, true
	case "redis", "rediss", "valkey":
		return Redis, true
	case "mongodb":
		return Mongo, true
	case "sqlite", "sqlite3", "file":
		return sqlite, true
	case "amqp", "amqps", "sqlserver", "mssql", "libsql", "cockroachdb", "clickhouse", "kafka", "nats", "neo4j", "bolt", "cassandra", "oracle":
		return foreign, true
	}
	return "", false
}

// kindOfWord names the database a word stands for ("pgsql", "postgresql", "mysql2").
func kindOfWord(w string) string {
	switch w = strings.ToLower(w); {
	case strings.HasPrefix(w, "postgres"), w == "pg", w == "pgsql", strings.Contains(w, ".postgresql"), w == "cockroachdb":
		return Postgres
	case strings.HasPrefix(w, "mysql"), strings.HasSuffix(w, ".mysql"):
		return MySQL
	case strings.HasPrefix(w, "mariadb"):
		return MariaDB
	case strings.HasPrefix(w, "mongo"):
		return Mongo
	case strings.HasPrefix(w, "sqlite"), w == "better-sqlite3", w == "better-sqlite", strings.HasSuffix(w, ".sqlite3"), w == "turso", w == "libsql":
		return sqlite
	case w == "redis", w == "valkey":
		return Redis
	}
	return ""
}

// databaseVariable reads a variable as part of a connection to a database: which kind, and what the
// variable is set to. generic is the kind that DB_HOST and DATABASE_URL mean in this app.
func databaseVariable(key, value, generic string) (kind, set string, ok bool) {
	m := databaseKey.FindStringSubmatch(key)
	byValue, named := kindOfScheme(value)
	if m == nil {
		if !named || byValue == "" || strings.HasPrefix(strings.ToLower(value), "http") {
			return "", "", false
		}
		m = []string{key, "DATABASE", "URL"}
	}
	if named && byValue == foreign || restAPI.MatchString(key) && !named {
		return "", "", false
	}
	word, part := m[1], m[2]
	field := map[string]string{"HOST": "host", "HOSTNAME": "host", "SERVER": "host", "ADDR": "addr", "ADDRESS": "addr", "PORT": "port",
		"USERNAME": "user", "USER": "user", "PASSWORD": "password", "PASSWD": "password", "PASS": "password", "PWD": "password",
		"NAME": "name", "DATABASE": "name", "DBNAME": "name", "DB": "name", "INDEX": "name"}[part]
	if field == "" {
		field = "url"
	}
	switch word {
	case "POSTGRESQL", "POSTGRES", "PG":
		kind = Postgres
	case "MYSQL":
		kind = MySQL
	case "MARIADB":
		kind = MariaDB
	case "REDIS", "VALKEY", "KV", "CELERY_BROKER", "CELERY_RESULT_BACKEND", "BROKER", "RESULT_BACKEND", "SPRING_DATA_REDIS":
		kind = Redis
	case "MONGODB", "MONGO", "SPRING_DATA_MONGODB":
		kind = Mongo
	case "QUEUE":
		if !named {
			return "", "", false
		}
	case "DIRECT":
		if field != "url" {
			return "", "", false
		}
		kind = generic
	default:
		kind = generic
	}
	if named {
		kind = byValue
	}
	if part == "" {
		// REDIS or MONGO alone, or DATABASE=app: only an address says that it is one.
		if !named {
			return "", "", false
		}
	}
	if kind == sqlite {
		return sqlite, value, true
	}
	if kind == "" {
		kind = Postgres
	}
	p := parts[kind]
	switch {
	case field == "addr":
		return kind, p["host"] + ":" + p["port"], true
	case field == "name" && kind == Mongo && value != "" && !blank.MatchString(value):
		return kind, value, true
	case field == "name" && kind == Redis:
		if regexp.MustCompile(`^\d+$`).MatchString(value) {
			return kind, value, true
		}
		return kind, "0", true
	case field != "url":
		return kind, p[field], true
	}
	return kind, connection(kind, value), true
}

// connection is the address of a database in the form the folder shows it in.
func connection(kind, value string) string {
	p := parts[kind]
	switch kind {
	case Redis:
		if m := redisIndex.FindStringSubmatch(value); m != nil && m[1] != "/0" {
			return p["url"] + m[1]
		}
		return p["url"]
	case Mongo:
		if m := mongoName.FindStringSubmatch(value); m != nil {
			return p["url"] + "/" + m[1] + "?authSource=admin"
		}
		return p["url"]
	}
	low := strings.ToLower(value)
	at := p["host"] + ":" + p["port"] + "/" + p["name"]
	switch {
	case strings.HasPrefix(low, "jdbc:"):
		s := map[string]string{Postgres: "postgresql", MySQL: "mysql", MariaDB: "mariadb"}[kind]
		return "jdbc:" + s + "://" + at
	case goMySQL.MatchString(value):
		return p["user"] + ":" + p["password"] + "@tcp(" + p["host"] + ":" + p["port"] + ")/" + p["name"] + goMySQL.FindStringSubmatch(value)[1]
	case adoNet.MatchString(value):
		if kind == Postgres {
			return "Host=" + p["host"] + ";Port=" + p["port"] + ";Database=" + p["name"] + ";Username=" + p["user"] + ";Password=" + p["password"]
		}
		return "Server=" + p["host"] + ";Port=" + p["port"] + ";Database=" + p["name"] + ";User=" + p["user"] + ";Password=" + p["password"]
	case keyValueDSN.MatchString(value) && kind == Postgres:
		return "host=" + p["host"] + " port=" + p["port"] + " user=" + p["user"] + " password=" + p["password"] + " dbname=" + p["name"] + " sslmode=disable"
	}
	if m := scheme.FindStringSubmatch(low); m != nil && strings.Contains(m[1], "+") {
		return m[1] + "://" + p["user"] + ":" + p["password"] + "@" + at
	}
	return p["url"]
}

// secretForm is how a random secret is made for a variable: what the folder asks for when it says,
// 64 hexadecimal digits otherwise.
func secretForm(key, value, about string) string {
	low := strings.ToLower(about)
	switch {
	case key == "APP_KEYS":
		return "list:4"
	case strings.HasPrefix(value, "base64:"), key == "APP_KEY":
		return "base64::32"
	case strings.Contains(low, "rand -base64"), strings.Contains(low, "base64"):
		return "base64:32"
	case strings.Contains(low, "rand -hex 16"), regexp.MustCompile(`\b32[- ]char`).MatchString(low) && !strings.Contains(low, "at least"):
		return "hex:16"
	}
	return "hex:32"
}

// address reads a variable as the address of one of the apps: whose, and in what form.
func address(key, value string, me int, apps []App) (of int, set string, ok bool) {
	bare := publicPrefix.ReplaceAllString(key, "")
	local := anyLocal.FindStringSubmatch(value)
	stem, _, _ := strings.Cut(bare, "_")
	named := ownAddress.MatchString(bare) || hostOrURL.MatchString(bare) && slices.ContainsFunc(apps, func(a App) bool { return strings.EqualFold(a.Name, stem) })
	switch {
	case local != nil:
	case named && (blank.MatchString(value) || localHosts.MatchString(value)):
	default:
		return 0, "", false
	}
	if of = whose(bare, stem, local, me, apps); of < 0 {
		return 0, "", false
	}
	form := "{url}"
	if of != me && !apps[me].static() && bare == key && !webSide.MatchString(key) && !apps[of].front {
		form = "{private}" // one server asks another: inside the project, whatever its address outside
	}
	if hostOnly.MatchString(bare) && local == nil {
		form = "{host}"
	}
	if local != nil {
		if strings.HasPrefix(strings.ToLower(local[1]), "ws") {
			form = strings.Replace(form, "{url}", "{wsurl}", 1)
			form = strings.Replace(form, "{private}", "{wsprivate}", 1)
		}
		if tail := strings.TrimRight(local[3], "/"); tail != "" {
			form += tail
		}
	}
	return of, form, true
}

var hostOrURL = regexp.MustCompile(`_(?:URL|URI|HOST|ORIGIN|DOMAIN|ENDPOINT)$`)

// whose picks the app an address belongs to: the one that listens on the port it names, or the one
// its name speaks of. -1 is none of them: a front end of an API that comes alone, or a server that
// only runs on the developer's computer.
func whose(key, stem string, local []string, me int, apps []App) int {
	for i, a := range apps {
		if len(apps) > 1 && strings.EqualFold(a.Name, stem) && a.Answers {
			return i
		}
	}
	port := ""
	if local != nil {
		port = local[2]
	}
	if port != "" {
		if apps[me].dev != 0 && strconv.Itoa(apps[me].dev) == port {
			return me
		}
		for i, a := range apps {
			if a.dev != 0 && strconv.Itoa(a.dev) == port {
				return i
			}
		}
	}
	pick := func(want func(App) bool) int {
		if want(apps[me]) {
			return me
		}
		return slices.IndexFunc(apps, want)
	}
	switch {
	case webSide.MatchString(key):
		of := pick(func(a App) bool { return a.front })
		if of < 0 && len(apps) == 1 && apps[me].Answers && !otherFront.MatchString(key) {
			return me // SITE_URL of a server that comes alone is its own
		}
		return of
	case apiSide.MatchString(key):
		// A site with a server of its own answers its own API, unless the address names another port.
		return pick(func(a App) bool { return a.Answers && !a.static() && (!a.front || port == "" || a.dev == 0) })
	case local != nil && !ownAddress.MatchString(key):
		return -1 // something else that runs on the developer's computer
	}
	return me
}

// tellsNothing reports whether a value is there only to be replaced.
func tellsNothing(v string) bool { return blank.MatchString(v) }

func hides(key string) bool { return secretish.MatchString(key) && !publicKey.MatchString(key) }

// production is what an example's value for this computer becomes on a server.
func production(key, value string) (string, bool) {
	switch {
	case envKind.MatchString(key) && (devValue.MatchString(value) || value == ""):
		return "production", true
	case debugKey.MatchString(key) && trueish.MatchString(value):
		if off := map[string]string{"True": "False", "1": "0", "yes": "no", "on": "off"}[value]; off != "" {
			return off, true
		}
		return "false", true
	case databaseTLS.MatchString(key):
		if strings.HasSuffix(key, "MODE") {
			return "disable", true
		}
		return "false", true
	}
	return "", false
}

// decide says where the value of one line comes from, for one app. ok is false for what needs no
// value: Servera sets it, or it is for tests.
func decide(l envLine, me int, apps []App, generic string) (v Variable, kind string, ok bool) {
	key, value := l.Key, l.Value
	v = Variable{Name: key, Secret: hides(key)}
	if given.MatchString(key) || testOnly.MatchString(key) {
		return v, "", false
	}
	if set, yes := production(key, value); yes {
		if l.Off {
			return v, "", false
		}
		v.From, v.Value = FromProduction, set
		return v, "", true
	}
	if databaseWhich.MatchString(key) {
		if l.Off || tellsNothing(value) {
			return v, "", false
		}
		v.From, v.Value = FromFolder, value
		return v, "", true
	}
	if kind, set, yes := databaseVariable(key, value, generic); yes {
		if l.Off {
			return v, "", false
		}
		v.From, v.Value = FromDatabase, set
		return v, kind, true
	}
	if l.Off {
		v.From, v.Optional = FromPerson, true
		return v, "", true
	}
	about := l.Comment
	if (ownSecret.MatchString(key) && (key == "AUTH0_SECRET" || !provider.MatchString(key))) ||
		v.Secret && !provider.MatchString(key) && !strings.Contains(key, "PASS") &&
			(makeIt.MatchString(about+" "+value) || strings.Contains(key, "SECRET") && chooseOne.MatchString(value)) {
		v.From, v.Value = FromSecret, secretForm(key, value, about+" "+value)
		return v, "", true
	}
	if of, set, yes := address(key, value, me, apps); yes {
		v.From, v.Of, v.Value, v.Secret = FromAddress, apps[of].Name, set, false
		return v, "", true
	}
	usable := !tellsNothing(value) && !localHosts.MatchString(value) && !localURL.MatchString(value)
	if usable && !v.Secret {
		v.From, v.Value = FromFolder, value
		return v, "", true
	}
	v.From = FromPerson
	// The address of a front end that is not in the folder can wait: it is often made after its API.
	v.Optional = l.optional || saysOptional.MatchString(about) || canWait.MatchString(key) ||
		webSide.MatchString(key) && (localURL.MatchString(value) || localHosts.MatchString(value))
	return v, "", true
}

// Hides reports whether a variable's name says that its value is secret.
func Hides(key string) bool { return hides(key) }

// OwnSecret reports whether a variable's name says that an app makes its value up for itself: a new one
// is as good, and nobody else has to know it.
func OwnSecret(key string) bool { return ownSecret.MatchString(key) }
