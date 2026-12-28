package compose

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var offered = map[string][]string{
	"postgres": {"18", "17", "16"},
	"mysql":    {"9.7", "8.4"},
	"mariadb":  {"12.3", "11.8", "11.4", "10.11"},
	"valkey":   {"9", "8"},
	"redis":    {"8.2", "8.12"},
	"mongo":    {"8"},
}

func opts() Options {
	return Options{
		Offered: func(t string) []string { return offered[t] },
		Slug:    func(name string) string { return strings.ReplaceAll(strings.ToLower(name), "_", "-") },
	}
}

const app = `
x-env: &common
  TZ: UTC
services:
  web:
    image: ghcr.io/example/app:1.2
    ports: ["8080:3000", "9229:9229"]
    environment:
      <<: *common
      DATABASE_URL: postgres://app:${DB_PASSWORD}@db:5432/app
      REDIS_URL: redis://cache:6379/0
      SECRET_KEY: ${SECRET_KEY:?set a secret}
      MODE: ${MODE:-production}
    depends_on: [db, cache]
    command: ["node", "server.js"]
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost:3000/healthz"]
    deploy: {replicas: 2, resources: {limits: {cpus: "0.5", memory: 512M}}}
    restart: unless-stopped
    volumes:
      - uploads:/app/uploads
      - ./config/app.yml:/app/config.yml:ro
      - /var/run/docker.sock:/var/run/docker.sock
  worker:
    build: {context: ./worker}
    entrypoint: ["/bin/worker"]
    command: ["--queue", "default jobs"]
    env_file: .env
    volumes: [uploads:/data]
    privileged: true
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_DB: app
    volumes:
      - pgdata:/var/lib/postgresql/data
      - ./init.sql:/docker-entrypoint-initdb.d/init.sql:ro
    ports: ["5432:5432"]
  cache:
    image: redis:7-alpine
  legacy:
    image: mysql:8
    environment: {MYSQL_ROOT_PASSWORD: rootpassword1}
  geo:
    image: postgis/postgis:16-3.4
  debug:
    image: busybox
    profiles: [debug]
volumes:
  pgdata:
  uploads:
networks:
  backend:
`

func service(t *testing.T, p *Plan, name string) Service {
	t.Helper()
	for _, s := range p.Services {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no service %s", name)
	return Service{}
}

func hasNote(s Service, what string) bool {
	for _, n := range s.NotCarried {
		if strings.Contains(n.What, what) {
			return true
		}
	}
	return false
}

func TestParseApp(t *testing.T) {
	p, err := Parse(context.Background(), []byte(app), map[string]string{"DB_PASSWORD": "s3cretpw"}, opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Services) != 6 || len(p.Skipped) != 1 || p.Skipped[0].Name != "debug" {
		t.Fatalf("services %d, skipped %v", len(p.Services), p.Skipped)
	}

	web := service(t, p, "web")
	if web.Port != 3000 || web.Public != "domain" || !hasNote(web, "port 9229") {
		t.Errorf("web: the first HTTP port gets the domain: port %d %q %v", web.Port, web.Public, web.NotCarried)
	}
	if web.Variables["TZ"] != "UTC" || web.Variables["MODE"] != "production" {
		t.Errorf("web: anchors and defaults: %v", web.Variables)
	}
	if web.Variables["DATABASE_URL"] != "postgres://app:${{db.POSTGRES_PASSWORD}}@db:5432/app" {
		t.Errorf("web: the copied password becomes a reference: %s", web.Variables["DATABASE_URL"])
	}
	if web.Variables["REDIS_URL"] != "redis://default:${{cache.REDIS_PASSWORD}}@cache:6379/0" {
		t.Errorf("web: a Redis URL gets the managed database's password: %s", web.Variables["REDIS_URL"])
	}
	if len(web.Rewrites) != 2 {
		t.Errorf("web: rewrites are listed: %v", web.Rewrites)
	}
	if web.Variables["SECRET_KEY"] != "${SECRET_KEY}" {
		t.Errorf("web: a missing value shows as itself: %q", web.Variables["SECRET_KEY"])
	}
	if !web.NeedsEntrypoint || web.StartCommand != "" || strings.Join(web.Command, " ") != "node server.js" {
		t.Errorf("web: command alone keeps the image's entrypoint: %+v", web)
	}
	if web.HealthcheckPath != "/healthz" || web.Replicas != 2 || web.CPUs != 0.5 || web.MemoryMB != 512 || web.Restart != "always" {
		t.Errorf("web: health %q replicas %d cpus %v memory %d restart %q", web.HealthcheckPath, web.Replicas, web.CPUs, web.MemoryMB, web.Restart)
	}
	if len(web.Volumes) != 1 || web.Volumes[0].Path != "/app/uploads" || !hasNote(web, "file ./config/app.yml") || !hasNote(web, "Docker socket") {
		t.Errorf("web: volumes %v notes %v", web.Volumes, web.NotCarried)
	}
	if strings.Join(web.Uses, ",") != "cache,db" {
		t.Errorf("web uses %v", web.Uses)
	}

	worker := service(t, p, "worker")
	if worker.Image != "" || worker.Build == nil || worker.Build.Context != "./worker" {
		t.Errorf("worker: a build has no image: %+v", worker.Build)
	}
	if worker.StartCommand != `exec /bin/worker --queue 'default jobs'` {
		t.Errorf("worker: entrypoint and command: %q", worker.StartCommand)
	}
	if !hasNote(worker, "env_file") || !hasNote(worker, "privileged") {
		t.Errorf("worker notes: %v", worker.NotCarried)
	}
	if len(worker.Volumes) != 1 || worker.Volumes[0].SharedWith != "web" || hasNote(worker, "volume") {
		t.Errorf("worker shares web's volume: %+v %v", worker.Volumes, worker.NotCarried)
	}

	db := service(t, p, "db")
	if db.Database != "postgres" || db.Version != "17" || !db.Managed || db.Public != "" || len(db.Volumes) != 0 {
		t.Errorf("db: a managed Postgres 17, private, the template's volume: %+v", db)
	}
	if !hasNote(db, "file ./init.sql") {
		t.Errorf("db: init scripts are not carried: %v", db.NotCarried)
	}
	if cache := service(t, p, "cache"); cache.Database != "redis" || cache.Version != "8.2" || !cache.Managed {
		t.Errorf("cache: redis:7 becomes Redis 8.2, the nearest newer series offered: %+v", cache)
	}
	if legacy := service(t, p, "legacy"); legacy.Database != "mysql" || legacy.Version != "8.4" {
		t.Errorf("legacy: mysql:8 is 8.4: %+v", legacy)
	}
	if geo := service(t, p, "geo"); geo.Database != "postgres" || geo.Version != "16" {
		t.Errorf("geo: PostGIS on 16: %+v", geo)
	}

	vars := map[string]Variable{}
	for _, v := range p.Variables {
		vars[v.Name] = v
	}
	if v := vars["SECRET_KEY"]; !v.Required || !v.Secret || strings.Join(v.UsedBy, ",") != "web" {
		t.Errorf("SECRET_KEY: %+v", v)
	}
	if v := vars["DB_PASSWORD"]; !v.Required || !v.Secret || strings.Join(v.UsedBy, ",") != "db,web" {
		t.Errorf("DB_PASSWORD: %+v", v)
	}
	if v := vars["MODE"]; v.Required || v.Default != "production" {
		t.Errorf("MODE: %+v", v)
	}
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "network") {
		t.Errorf("notes: %v", p.Notes)
	}
}

// A volume that several services mount is one volume, of the first that writes to it.
func TestParseSharedVolumes(t *testing.T) {
	const web = "  web: {image: a, volumes: [\"up:/srv\"]}\n"
	for name, tc := range map[string]struct {
		services string
		volumes  string // of each service: path, and whose it is when it is shared
		notes    string // what is said about volumes
	}{
		"web and worker": {web + "  worker: {image: a, volumes: [\"up:/data\"]}", "web /srv; worker /data=web", ""},
		"three": {web + "  api: {image: a, volumes: [\"up:/up\"]}\n  worker: {image: a, volumes: [\"up:/data\", \"cache:/cache\"]}",
			"api /up; web /srv=api; worker /data=api /cache", ""},
		"the first only reads": {web + "  backup: {image: a, volumes: [\"up:/up:ro\"]}", "backup /up=web; web /srv", "backup: read-only volume up"},
		"all only read": {"  a: {image: a, volumes: [\"up:/a:ro\"]}\n  b: {image: a, volumes: [\"up:/b:ro\"]}", "a /a; b /b=a",
			"a: read-only volume up; b: read-only volume up"},
		"one alone that reads": {"  a: {image: a, volumes: [\"up:/a:ro\"]}", "a /a", ""},
		"a managed database":   {"  backup: {image: a, volumes: [\"up:/pg:ro\"]}\n  db: {image: \"postgres:17\", volumes: [\"up:/var/lib/postgresql/data\"]}", "backup /pg; db", "backup: volume up shared with db"},
		"a plain database":     {"  backup: {image: a, volumes: [\"up:/pg:ro\"]}\n  plain: {image: \"postgres:17\", volumes: [\"up:/var/lib/postgresql/data\"]}", "backup /pg; plain /var/lib/postgresql/data", "backup: volume up shared with plain"},
		"two databases":        {"  db: {image: \"mysql:8\", volumes: [\"up:/a\"]}\n  plain: {image: \"postgres:17\", volumes: [\"up:/b\"]}", "db; plain /b", "plain: volume up shared with db"},
		"a storage server":     {web + "  s3: {image: minio/minio, volumes: [\"up:/data\"]}", "s3 /data; web /srv", "web: volume up shared with s3"},
		"two paths of one":     {web + "  worker: {image: a, volumes: [\"up:/a\", \"up:/b\"]}", "web /srv; worker /a=web /b", "worker: volume up shared with web"},
		"inside another":       {web + "  worker: {image: a, volumes: [\"own:/data\", \"up:/data/up\"]}", "web /srv; worker /data /data/up", "worker: volume up shared with web"},
		"a similar path":       {web + "  worker: {image: a, volumes: [\"own:/data\", \"up:/data-up\"]}", "web /srv; worker /data /data-up=web", ""},
		"a folder of it": {web + "  worker: {image: a, volumes: [{type: volume, source: up, target: /data, volume: {subpath: in}}]}",
			"web /srv; worker /data", "worker: volume up shared with web"},
		"a directory of the host": {"  a: {image: a, volumes: [\"./up:/a\"]}\n  b: {image: a, volumes: [\"./up:/b\"]}", "a /a; b /b", ""},
	} {
		o := opts()
		o.Unmanaged = map[string]bool{"plain": true}
		p, err := Parse(t.Context(), []byte("services:\n"+tc.services+"\nvolumes: {up: , own: , cache: }\n"), nil, o)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := volumesOf(p); got != tc.volumes {
			t.Errorf("%s: volumes\n got %s\nwant %s", name, got, tc.volumes)
		}
		var notes []string
		for _, s := range p.Services {
			for _, n := range s.NotCarried {
				if strings.Contains(n.What, "volume ") {
					notes = append(notes, s.Name+": "+n.What)
				}
			}
		}
		if got := strings.Join(notes, "; "); got != tc.notes {
			t.Errorf("%s: notes\n got %s\nwant %s", name, got, tc.notes)
		}
	}
}

func TestVolumesFromSaysHowToShare(t *testing.T) {
	p, err := Parse(t.Context(), []byte("services:\n  web: {image: a, volumes: [\"up:/srv\"]}\n  worker: {image: a, volumes_from: [web]}\nvolumes: {up: }\n"), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	worker := service(t, p, "worker")
	if !slices.ContainsFunc(worker.NotCarried, func(n Note) bool {
		return n.What == "volumes_from" && strings.Contains(n.Why, "name the volume in both services to share it")
	}) {
		t.Errorf("notes: %v", worker.NotCarried)
	}
}

// volumesOf lists each service's volumes, with whose they are when they are shared.
func volumesOf(p *Plan) string {
	var out []string
	for _, s := range p.Services {
		line := s.Name
		for _, v := range s.Volumes {
			line += " " + v.Path
			if v.SharedWith != "" {
				line += "=" + v.SharedWith
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

// Without the service it belongs to, a shared volume is the next one's.
func TestSharedVolumeKeepsAnOwner(t *testing.T) {
	const file = `
services:
  api: {image: a, x-servera: {name: Shop}, volumes: ["up:/up", "logs:/logs"]}
  web: {image: a, volumes: ["up:/srv"]}
  worker: {image: a, volumes: ["up:/data", "logs:/var/log"]}
volumes: {up: , logs: }
`
	o := opts()
	o.Slug = func(name string) string { return name + "-2" }
	p, err := Parse(t.Context(), []byte(file), nil, o)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := volumesOf(p), "api /up /logs; web /srv=api; worker /data=api /var/log=api"; got != want {
		t.Fatalf("under other names here:\n got %s\nwant %s", got, want)
	}
	if at := p.Services[1].Volumes[0].OwnerPath; at != "/up" {
		t.Errorf("api has it at %q", at)
	}
	p.Services = p.Services[1:]
	p.KeepOwners()
	if got, want := volumesOf(p), "web /srv; worker /data=web /var/log"; got != want {
		t.Errorf("without api:\n got %s\nwant %s", got, want)
	}
	if at := p.Services[1].Volumes[0].OwnerPath; at != "/srv" {
		t.Errorf("web has it at %q", at)
	}

	// A path that a variable is part of is the owner's path with its value, too.
	p, err = Parse(t.Context(), []byte("services:\n  web: {image: a, volumes: [\"up:/srv/${DIR}\"]}\n  worker: {image: a, volumes: [\"up:/data\"]}\nvolumes: {up: }\n"), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	p.Replace(Placeholder("DIR"), "files")
	p.KeepOwners()
	if got, want := volumesOf(p), "web /srv/files; worker /data=web"; got != want || p.Services[1].Volumes[0].OwnerPath != "/srv/files" {
		t.Errorf("with a value: %s, want %s: %+v", got, want, p.Services[1].Volumes)
	}

	// The client that creates a bucket is left out, and what it shared stays with the others.
	o = opts()
	o.Buckets = true
	p, err = Parse(t.Context(), []byte(`
services:
  a-client: {image: minio/mc, depends_on: [s3], volumes: ["up:/up"]}
  s3: {image: minio/minio}
  web: {image: a, depends_on: [s3], environment: {S3_BUCKET: files}, volumes: ["up:/srv"]}
  worker: {image: a, volumes: ["up:/data"]}
volumes: {up: }
`), nil, o)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := volumesOf(p), "s3; web /srv; worker /data=web"; got != want {
		t.Errorf("without the client:\n got %s\nwant %s", got, want)
	}
}

// What a file takes from its server is not a volume: Docker cannot mount one over a file, and an
// empty one would hide what the service has there.
func TestParseHostPaths(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  git:
    image: gitea/gitea:1.24
    volumes:
      - ./gitea:/data
      - /etc/timezone:/etc/timezone:ro
      - /etc/localtime:/etc/localtime:ro
      - /etc/passwd:/etc/passwd:ro
      - /sys:/sys:ro
      - /:/rootfs:ro
      - /srv/media:/media
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	git := service(t, p, "git")
	if len(git.Volumes) != 2 || git.Volumes[0].Path != "/data" || git.Volumes[1].Path != "/media" {
		t.Errorf("volumes: %v", git.Volumes)
	}
	for _, what := range []string{"/etc/timezone", "/etc/localtime", "file /etc/passwd", "host directory /sys", "host directory /", "host directory /srv/media"} {
		if !slices.ContainsFunc(git.NotCarried, func(n Note) bool { return n.What == what }) {
			t.Errorf("%s is not mentioned: %v", what, git.NotCarried)
		}
	}
}

func TestParseRedisPassword(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  app:
    image: app
    environment: {REDIS_URL: "redis://:hunter22@redis:6379"}
  redis:
    image: redis:7
    command: ["redis-server", "--requirepass", "hunter22"]
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	r := service(t, p, "redis")
	if r.Variables["REDIS_PASSWORD"] != "hunter22" || len(r.Command) != 0 || r.StartCommand != "" {
		t.Errorf("the password moves into REDIS_PASSWORD, the command goes: %+v", r)
	}
	if got := service(t, p, "app").Variables["REDIS_URL"]; got != "redis://:${{redis.REDIS_PASSWORD}}@redis:6379" {
		t.Errorf("the copied password becomes a reference: %s", got)
	}
}

func TestParsePortsWithoutHTTP(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  mqtt:
    image: eclipse-mosquitto
    ports: ["1883:1883"]
  api:
    image: api
    expose: ["8000"]
  db:
    image: postgres:12
    ports: ["5432:5432"]
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	if m := service(t, p, "mqtt"); m.Port != 1883 || m.Public != "tcp" {
		t.Errorf("a published non-HTTP port is offered a TCP proxy: %+v", m)
	}
	if a := service(t, p, "api"); a.Port != 8000 || a.Public != "" {
		t.Errorf("an exposed port is private: %+v", a)
	}
	if d := service(t, p, "db"); d.Version != "16" || d.Public != "" {
		t.Errorf("Postgres 12 becomes the oldest offered, 16, and stays private: %+v", d)
	}
}

// A port bound to an address that nobody outside reaches is not one the file asks to open.
func TestParseLocalPorts(t *testing.T) {
	for ports, want := range map[string]struct {
		port      int
		public    string
		published []int
		local     []int
	}{
		`"127.0.0.1:8081:8080"`:                      {8080, "", nil, []int{8080}},
		`"127.0.0.1:2222:22", "127.0.0.1:3000:3000"`: {3000, "", nil, []int{22, 3000}},
		`"[::1]:8080:8080", "127.0.0.1:8080:8080"`:   {8080, "", nil, []int{8080}},
		`"10.0.0.4:8080:8080"`:                       {8080, "", nil, []int{8080}},
		`"100.64.1.2:8080:8080"`:                     {8080, "", nil, []int{8080}},
		`"${BIND:-127.0.0.1}:8080:8080"`:             {8080, "", nil, []int{8080}},
		`"127.0.0.1:8080:8080", "8080:8080"`:         {8080, "domain", []int{8080}, nil},
		`"127.0.0.1:9090:9090", "80:8080"`:           {8080, "domain", []int{8080}, []int{9090}},
		`"0.0.0.0:8080:8080"`:                        {8080, "domain", []int{8080}, nil},
		`"[::]:8080:8080"`:                           {8080, "domain", []int{8080}, nil},
		`"203.0.113.7:8080:8080"`:                    {8080, "domain", []int{8080}, nil},
	} {
		p, err := Parse(t.Context(), []byte("services:\n  app:\n    image: app\n    ports: ["+ports+"]\n  db:\n    image: postgres:17\n    ports: [\"127.0.0.1:5432:5432\"]\n"), nil, opts())
		if err != nil {
			t.Fatalf("%s: %v", ports, err)
		}
		a := service(t, p, "app")
		if a.Port != want.port || a.Public != want.public || !slices.Equal(a.Published, want.published) || !slices.Equal(a.Local, want.local) {
			t.Errorf("%s: port %d, public %q, published %v, local %v", ports, a.Port, a.Public, a.Published, a.Local)
		}
		for _, port := range want.local {
			if !hasNote(a, LocalPort(port)) {
				t.Errorf("%s: does not say that %d stays private: %+v", ports, port, a.NotCarried)
			}
		}
		// A managed database is private whatever its port was bound to.
		if d := service(t, p, "db"); d.Public != "" || len(d.Published) > 0 || !slices.Equal(d.Local, []int{5432}) || len(d.NotCarried) > 0 {
			t.Errorf("db: %+v", d)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	for _, c := range []string{"", "services: [", "version: '3'", strings.Repeat("x", MaxSize+1)} {
		if _, err := Parse(context.Background(), []byte(c), nil, opts()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%.20q: %v", c, err)
		}
	}
	// A variable without a value is blamed for what it causes, not for another mistake.
	for file, blamed := range map[string]bool{
		"services:\n  a:\n    image: a\n    environment: {P: \"${DB_PASSWORD}\"}\n    depends_on: [b]\n": false,
		"services:\n  a:\n    image: a\n    mem_limit: \"${DB_PASSWORD}x\"\n":                            true,
	} {
		_, err := Parse(context.Background(), []byte(file), nil, opts())
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "it needs DB_PASSWORD") != blamed {
			t.Errorf("blames the variable, want %v: %v", blamed, err)
		}
	}
	// A missing value in a port cannot be shown as itself.
	if _, err := Parse(context.Background(), []byte("services:\n  a:\n    image: a\n    ports: [\"${PORT}:80\"]\n"), nil, opts()); err != nil {
		t.Errorf("a missing port value plans as empty: %v", err)
	}
}

func TestShellJoinAndFiles(t *testing.T) {
	if got := ShellJoin([]string{"sh", "-c", "echo $HOME", "it's"}); got != `sh -c 'echo $HOME' 'it'\''s'` {
		t.Errorf("ShellJoin: %s", got)
	}
	for p, want := range map[string]bool{"./data": false, "./nginx.conf": true, "/var/lib/x": false, ".env": true, "./v1.2": false, "./init.sql": true} {
		if LooksLikeFile(p) != want {
			t.Errorf("LooksLikeFile(%s) != %v", p, want)
		}
	}
}

func TestParseRenamesAndPasswordlessDatabases(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  my_app:
    image: app
    environment:
      API: http://my_api:8000
      MONGO_URL: mongodb://mongo:27017/app
      DATABASE_URL: postgres://postgres@pg/postgres
  my_api:
    image: api
  mongo:
    image: mongo:7
  pg:
    image: postgres:16
    environment: {POSTGRES_HOST_AUTH_METHOD: trust}
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	app := service(t, p, "my_app")
	if app.Slug != "my-app" || app.Variables["API"] != "http://my-api:8000" {
		t.Errorf("a renamed host is followed: %s %s", app.Slug, app.Variables["API"])
	}
	if got := app.Variables["MONGO_URL"]; got != "mongodb://${{mongo.MONGO_INITDB_ROOT_USERNAME}}:${{mongo.MONGO_INITDB_ROOT_PASSWORD}}@mongo:27017/app?authSource=admin" {
		t.Errorf("a MongoDB URL without credentials gets the managed database's: %s", got)
	}
	if got := app.Variables["DATABASE_URL"]; got != "postgres://postgres:${{pg.POSTGRES_PASSWORD}}@pg/postgres" {
		t.Errorf("a Postgres URL without a password gets the managed database's: %s", got)
	}
	if len(app.Rewrites) != 3 {
		t.Errorf("rewrites: %+v", app.Rewrites)
	}
}

func TestParseSameWordCredentials(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  db:
    image: mariadb:11.4
    environment: {MYSQL_ROOT_PASSWORD: root, MYSQL_DATABASE: wordpress, MYSQL_USER: wordpress, MYSQL_PASSWORD: wordpress}
  wordpress:
    image: wordpress
    ports: ["80:80"]
    environment:
      WORDPRESS_DB_HOST: db
      WORDPRESS_DB_USER: wordpress
      WORDPRESS_DB_PASSWORD: wordpress
      WORDPRESS_DB_NAME: wordpress
      MYSQL_URL: mysql://wordpress:wordpress@db:3306/wordpress
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	wp := service(t, p, "wordpress")
	if wp.Variables["WORDPRESS_DB_USER"] != "wordpress" || wp.Variables["WORDPRESS_DB_NAME"] != "wordpress" {
		t.Errorf("a user or database name that is the same word as the password stays: %v", wp.Variables)
	}
	if wp.Variables["WORDPRESS_DB_PASSWORD"] != "${{db.MYSQL_PASSWORD}}" {
		t.Errorf("the password becomes a reference: %s", wp.Variables["WORDPRESS_DB_PASSWORD"])
	}
	if wp.Variables["MYSQL_URL"] != "mysql://wordpress:${{db.MYSQL_PASSWORD}}@db:3306/wordpress" {
		t.Errorf("only a URL's password is replaced: %s", wp.Variables["MYSQL_URL"])
	}
	if db := service(t, p, "db"); len(db.Uses) != 0 {
		t.Errorf("a database named like a service is not a connection: %v", db.Uses)
	}
	if strings.Join(wp.Uses, ",") != "db" {
		t.Errorf("WORDPRESS_DB_HOST=db is: %v", wp.Uses)
	}
}

func TestParseHostStyleConnections(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  worker:
    image: n8nio/n8n
    environment: {QUEUE_BULL_REDIS_HOST: redis, DB_POSTGRESDB_HOST: pg, DB_POSTGRESDB_PASSWORD: pgpass}
  redis:
    image: redis:7
  pg:
    image: postgres:16
    environment: {POSTGRES_PASSWORD: pgpass}
    volumes: ["./init-data:/docker-entrypoint-initdb.d"]
  mail:
    image: axllent/mailpit
    ports: ["1025:1025", "8025:8025"]
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	w := service(t, p, "worker")
	if w.Variables["QUEUE_BULL_REDIS_PASSWORD"] != "${{redis.REDIS_PASSWORD}}" {
		t.Errorf("a host variable to a passwordless Redis gets its password beside it: %v", w.Variables)
	}
	if _, ok := w.Variables["DB_POSTGRESDB_PASSWORD"]; !ok || w.Variables["DB_POSTGRESDB_PASSWORD"] != "${{pg.POSTGRES_PASSWORD}}" {
		t.Errorf("an existing password is a reference, not a second one: %v", w.Variables)
	}
	if !hasNote(service(t, p, "pg"), "directory ./init-data") {
		t.Errorf("an init directory of a managed database is listed")
	}
	if m := service(t, p, "mail"); m.Port != 8025 || m.Public != "domain" || !hasNote(m, "port 1025") {
		t.Errorf("SMTP is not the web port: %+v", m)
	}
}

func TestParseRedisFamilies(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  a: {image: "redis:8.12-alpine"}
  b: {image: "redis/redis-stack-server:7.4.0-v1"}
  c: {image: "valkey/valkey:8"}
  d: {image: "redis"}
  e: {image: "redis:8-alpine"}
  f: {image: "redis:7"}
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a": "redis 8.12", "b": "redis 8.2", "c": "valkey 8", "d": "redis 8.12", "e": "redis 8.12", "f": "redis 8.2"} {
		if s := service(t, p, name); s.Database+" "+s.Version != want {
			t.Errorf("%s: %s %s, want %s", name, s.Database, s.Version, want)
		}
	}
}

func TestUnknownServeraKeysAreNoted(t *testing.T) {
	plan, err := Parse(context.Background(), []byte(`
x-servera: {name: Shop, description: d, category: c, website: w, license: l, icon: {full: true}, signIn: {user: a}, retired: r, region: eu, extension: {contract: 1}}
networks: {front: {}}
services:
  admin:
    image: example/admin:1
    x-servera: {protected: true, name: Admin, asks: [a]}
  web:
    image: example/web:1
    x-servera: {name: Web}
`), nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, web := plan.Services[0], plan.Services[1]
	if want := []Note{{What: "x-servera.asks", Why: notKnown}, {What: "x-servera.protected", Why: notKnown}}; admin.Title != "Admin" || !slices.Equal(admin.NotCarried, want) {
		t.Errorf("admin: %q, %v", admin.Title, admin.NotCarried)
	}
	if web.Title != "Web" || len(web.NotCarried) != 0 {
		t.Errorf("web: %q, %v", web.Title, web.NotCarried)
	}
	if len(plan.Notes) != 3 || !strings.HasPrefix(plan.Notes[0], "Networks: ") || !strings.HasPrefix(plan.Notes[1], "x-servera.extension: this file is an extension's") ||
		plan.Notes[2] != "x-servera.region: "+notKnown+"." {
		t.Errorf("the file: %q", plan.Notes)
	}
}

func TestOwnVariablesTitlesAndSettings(t *testing.T) {
	plan, err := Parse(context.Background(), []byte(`
services:
  app:
    image: example/app:1
    x-servera: {name: "The App"}
    ports: ["3000:3000"]
    environment:
      PUBLIC_URL: https://${SERVERA_PUBLIC_DOMAIN}/
      INTERNAL: http://${SERVERA_PRIVATE_DOMAIN:-localhost}:3000
      DATABASE_URL: postgres://app:${DB_PASSWORD}@db:5432/app
  db:
    image: postgres:16
    command: postgres -c max_locks_per_transaction=512 --shared-buffers=256MB
    environment: {POSTGRES_USER: app, POSTGRES_PASSWORD: "${DB_PASSWORD}", POSTGRES_DB: app}
  other:
    image: postgres:16
    command: ["postgres", "-c", "log_statement=all; rm -rf /"]
`), map[string]string{"DB_PASSWORD": "pw-of-the-test"}, opts())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Service{}
	for _, s := range plan.Services {
		by[s.Name] = s
	}
	app := by["app"]
	if app.Title != "The App" {
		t.Errorf("title = %q", app.Title)
	}
	if app.Variables["PUBLIC_URL"] != "https://${{SERVERA_PUBLIC_DOMAIN}}/" || app.Variables["INTERNAL"] != "http://${{SERVERA_PRIVATE_DOMAIN}}:3000" {
		t.Errorf("own variables: %v", app.Variables)
	}
	for _, v := range plan.Variables {
		if strings.HasPrefix(v.Name, "SERVERA_") {
			t.Errorf("%s is asked for", v.Name)
		}
	}
	if db := by["db"]; !slices.Equal(db.Settings, []string{"max_locks_per_transaction=512", "shared_buffers=256MB"}) || len(db.NotCarried) != 0 {
		t.Errorf("settings %v, notes %v", db.Settings, db.NotCarried)
	}
	if o := by["other"]; len(o.Settings) != 0 || len(o.NotCarried) != 1 {
		t.Errorf("an unsafe setting is carried: %v %v", o.Settings, o.NotCarried)
	}
}

func TestUserWorkingDirAndShmSize(t *testing.T) {
	p, err := Parse(context.Background(), []byte(`
services:
  browser:
    image: example/browser
    user: "1000:1000"
    working_dir: /srv/app
    shm_size: 1gb
  odd:
    image: example/odd
    user: "${MISSING_UID}:"
    working_dir: relative/dir
    shm_size: 1500k
`), nil, opts())
	if err != nil {
		t.Fatal(err)
	}
	b := service(t, p, "browser")
	if b.User != "1000:1000" || b.WorkingDir != "/srv/app" || b.ShmSizeMB != 1024 || len(b.NotCarried) != 0 {
		t.Errorf("user, working_dir and shm_size are carried: %+v", b)
	}
	o := service(t, p, "odd")
	if o.User != "" || o.WorkingDir != "" || o.ShmSizeMB != 2 || len(o.NotCarried) != 2 {
		t.Errorf("a malformed user and a relative directory are noted; shm_size rounds up: %+v", o)
	}
}

// A project that already has a postgres names the file's one postgres-2: only the host follows.
func TestParseRenamesOnlyTheHost(t *testing.T) {
	for _, c := range []struct{ service, value, want string }{
		{"redis", "redis://redis:6379/0", "redis://redis-2:6379/0"},
		{"redis", "redis://redis", "redis://redis-2"},
		{"redis", "redis://cache:6379", "redis://cache:6379"},
		{"postgres", "postgres://postgres:pw@postgres:5432/postgres", "postgres://postgres:pw@postgres-2:5432/postgres"},
		{"postgres", "postgres://app:postgres@postgres/postgres?sslmode=disable", "postgres://app:postgres@postgres-2/postgres?sslmode=disable"},
		{"postgres", "jdbc:postgres://postgres:5432/app", "jdbc:postgres://postgres-2:5432/app"},
		{"mongo", "mongodb://u:pw@mongo:27017,other:27017/mongo", "mongodb://u:pw@mongo-2:27017,other:27017/mongo"},
		{"mysql", "mysql+pymysql://root:pw@mysql:3306/app", "mysql+pymysql://root:pw@mysql-2:3306/app"},
		{"postgres", "jdbc:postgresql://postgres:5432/app?user=postgres&password=postgres", "jdbc:postgresql://postgres-2:5432/app?user=postgres&password=postgres"},
		{"postgres", "postgresql:///app?user=postgres&host=postgres", "postgresql:///app?user=postgres&host=postgres-2"},
		{"redis", "redis:6379", "redis-2:6379"},
		{"redis", "redis", "redis-2"},
		{"mongo", "mongodb://other:27017,mongo:27017/mongo", "mongodb://other:27017,mongo-2:27017/mongo"},
		{"postgres", "postgres://app:my-postgres-pw@postgres:5432/app", "postgres://app:my-postgres-pw@postgres-2:5432/app"},
		{"postgres", "postgres://app:x!postgres;y@postgres:5432/app", "postgres://app:x!postgres;y@postgres-2:5432/app"},
		{"postgres", "postgresql:///postgres?host=postgres", "postgresql:///postgres?host=postgres-2"},
		{"db", "jdbc:sqlserver://db:1433;user=sa;password=P@ss", "jdbc:sqlserver://db-2:1433;user=sa;password=P@ss"},
		{"db", "jdbc:sqlserver://db;user=sa;password=P@ss", "jdbc:sqlserver://db-2;user=sa;password=P@ss"},
		{"api", `{"api":"http://api:8000"}`, `{"api":"http://api-2:8000"}`},
		{"redis", "redis:6379,password=P@ss,ssl=False", "redis-2:6379,password=P@ss,ssl=False"},
		{"mysql", "jdbc:mysql:loadbalance://mysql:3306/app", "jdbc:mysql:loadbalance://mysql-2:3306/app"},
		{"clickhouse", "jdbc:clickhouse:http://clickhouse:8123/db", "jdbc:clickhouse:http://clickhouse-2:8123/db"},
		{"mysql", "mysql:host=mysql;port=3306;dbname=mysql", "mysql:host=mysql-2;port=3306;dbname=mysql"},
		{"kafka", "1@kafka:9093,2@other:9093", "1@kafka-2:9093,2@other:9093"},
		{"kafka", "1@other:9093,2@kafka:9093,3@third:9093", "1@other:9093,2@kafka-2:9093,3@third:9093"},
		{"api", "api:8000,me@example.com", "api-2:8000,me@example.com"},
		{"db", "jdbc:sqlserver://db:1433;databaseName=db", "jdbc:sqlserver://db-2:1433;databaseName=db"},
		{"api", `{"url":"http://api:8000","from":"me@example.com"}`, `{"url":"http://api-2:8000","from":"me@example.com"}`},
		{"api", "API=http://api:8000\nMAIL=me@example.com", "API=http://api-2:8000\nMAIL=me@example.com"},
		{"api", "http://other/?q\nAPI=api:8000", "http://other/?q\nAPI=api-2:8000"},
		{"api", "http://proxy/?target=api:8000", "http://proxy/?target=api-2:8000"},
		{"api", "web=web:3000;api=api:8000", "web=web:3000;api=api-2:8000"},
		{"mysql", "mysql:pw@tcp(mysql:3306)/mysql", "mysql:pw@tcp(mysql-2:3306)/mysql"},
		{"api", "http://api:8000/api", "http://api-2:8000/api"},
		{"api", "api:8000", "api-2:8000"},
	} {
		p, err := Parse(context.Background(), []byte("services:\n  app:\n    image: app\n    environment:\n      SOME_URL: "+
			strconv.Quote(c.value)+"\n  "+c.service+":\n    image: helper\n"), nil, Options{Slug: func(name string) string { return name + "-2" }})
		if err != nil {
			t.Fatal(err)
		}
		if got := service(t, p, "app").Variables["SOME_URL"]; got != c.want {
			t.Errorf("%s: %s, want %s", c.value, got, c.want)
		}
	}
}

// A renamed managed database still gives its password to the URL.
func TestParseRenamedDatabaseKeepsItsPassword(t *testing.T) {
	p, err := Parse(context.Background(), []byte("services:\n  app:\n    image: app\n    environment:\n      REDIS_URL: redis://redis:6379\n"+
		"  redis:\n    image: valkey/valkey:9\n"), nil, Options{Offered: func(t string) []string { return offered[t] }, Slug: func(name string) string { return name + "-2" }})
	if err != nil {
		t.Fatal(err)
	}
	if got := service(t, p, "app").Variables["REDIS_URL"]; got != "redis://default:${{redis-2.REDIS_PASSWORD}}@redis-2:6379" {
		t.Errorf("the password is missing: %s", got)
	}
}

// A long value is read once, not once more for each name in it.
func TestRenameHostLongValue(t *testing.T) {
	for _, part := range []string{"db:1 ", "db:", "db,", "?a=db;", "x://db:1,", "db@", "db=db"} {
		took := func(size int) time.Duration {
			v := "x://?" + strings.Repeat(part, size/len(part))
			began := time.Now()
			renameHost(hostRe("db"), v, "db-2")
			return time.Since(began)
		}
		// Eight times as long takes about eight times as long: 64 times when each name reads it all again.
		// A busy machine is slower, whatever it reads: the shorter one is measured beside it.
		if short, long := took(MaxSize/16), took(MaxSize/2); long > 32*short+time.Second {
			t.Errorf("%q repeated took %s, and an eighth of it %s", part, long, short)
		}
	}
}
