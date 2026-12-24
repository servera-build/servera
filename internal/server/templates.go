package server

import (
	"crypto/rand"
	"fmt"
	"github.com/servera-build/servera/internal/catalog"
	"github.com/servera-build/servera/internal/dbengine"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/servera-build/servera/internal/model"
)

// Template describes a one-click database.
type Template struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Image       string `json:"image"`
	License     string `json:"license"`
	Port        int    `json:"port"`
	MountPath   string `json:"mountPath"`
	// variables returns the service variables; values may reference the service's own
	// provided variables (e.g. its private domain) with ${{ <slug>.X }} placeholders that
	// are expanded at deploy time.
	variables func(slug string) map[string]string
	command   string
	// Versions a new database can run, newest (the default) first; empty for templates with one.
	Versions []string `json:"versions,omitempty"`
}

func password(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		b[i] = alphabet[k.Int64()]
	}
	return string(b)
}

// Variable names follow Railway's templates so imported apps keep working.
var templates = []Template{
	{
		// The image is Servera's (ADR 0027), resolved per version by Server.instantiate.
		Key: "postgres", Name: "PostgreSQL", Icon: "postgres", License: "PostgreSQL",
		Description: "Relational database with pgvector, PostGIS, pg_cron, TimescaleDB and 90 more extensions, point-in-time recovery and daily backups.",
		Port:        dbengine.Of("postgres").Port, MountPath: "/var/lib/postgresql", Versions: catalog.Offered("postgres"),
		// Continuous WAL archiving for point-in-time recovery: every completed segment (and at
		// least one per minute, archive_timeout) is copied to a local archive that the agent
		// ships off-site. The archive lives on the same volume as the data; the off-site copy
		// is what protects against losing the disk.
		// The libraries loaded at start (pg_stat_statements and those of the declared extensions)
		// are added at deploy time (pgStartCommand).
		command: `mkdir -p ` + walArchiveDir + ` && chown postgres:postgres ` + walArchiveDir + ` && exec docker-entrypoint.sh postgres` +
			` -c wal_level=replica` + pgArchiveFlags,
		variables: func(slug string) map[string]string {
			pw := password(32)
			return map[string]string{
				"POSTGRES_USER":     "postgres",
				"POSTGRES_PASSWORD": pw,
				"POSTGRES_DB":       "app",
				"PGHOST":            "${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}",
				"PGPORT":            "5432",
				"PGUSER":            "postgres",
				"PGPASSWORD":        "${{" + slug + ".POSTGRES_PASSWORD}}",
				"PGDATABASE":        "app",
				"DATABASE_URL":      "postgresql://postgres:${{" + slug + ".POSTGRES_PASSWORD}}@${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}:5432/app",
			}
		},
	},
	{
		// Valkey's bundle (ADR 0027): the server with its JSON, Search, Bloom and LDAP modules,
		// loaded by the image's entrypoint, which also drops to the valkey user.
		Key: "valkey", Name: "Redis (Valkey)", Icon: "redis", Image: valkeyImage(valkeyLatest), License: "BSD-3-Clause",
		Description: "Redis-compatible in-memory store (Valkey, BSD licensed) with JSON, Search and Bloom filters. Persistence and daily backups enabled.",
		Port:        dbengine.Of("valkey").Port, MountPath: "/data", Versions: catalog.Offered("valkey"),
		command:   valkeyCommand,
		variables: redisVariables,
	},
	{
		// Redis itself, from its official image: Redis 8 builds Search, JSON, time series,
		// probabilistic types and vector sets in. AGPLv3 (or RSALv2/SSPLv1) since Redis 8; Valkey
		// above is the BSD-licensed fork, and the default.
		Key: "redis", Name: "Redis", Icon: "redis", Image: redisImage(redisLatest), License: "AGPL-3.0",
		Description: "Redis from its official image, with Search, JSON, time series and vector sets built in (AGPLv3). Persistence and daily backups enabled.",
		Port:        dbengine.Of("redis").Port, MountPath: "/data", Versions: catalog.Offered("redis"),
		command:   redisCommand,
		variables: redisVariables,
	},
	{
		// LTS releases only (ADR 0027): an innovation release cannot go back to an LTS.
		Key: "mysql", Name: "MySQL", Icon: "mysql", Image: "mysql:" + mysqlLatest, License: "GPL-2.0",
		Description: "MySQL LTS. Daily backups are enabled by default.",
		Port:        dbengine.Of("mysql").Port, MountPath: "/var/lib/mysql", Versions: catalog.Offered("mysql"),
		variables: mysqlVariables,
	},
	{
		// MariaDB's LTS releases. The official image accepts MySQL's variable names, so apps and
		// Servera use the same ones; it upgrades its system tables itself after a version change.
		Key: "mariadb", Name: "MariaDB", Icon: "mariadb", Image: "mariadb:" + mariadbLatest, License: "GPL-2.0",
		Description: "MariaDB LTS, MySQL-compatible. Daily backups are enabled by default.",
		Port:        dbengine.Of("mariadb").Port, MountPath: "/var/lib/mysql", Versions: catalog.Offered("mariadb"),
		// Its binary log, off by default in MariaDB, is what point-in-time recovery replays (ADR 0036).
		command: mariadbBinlogCommand,
		variables: func(slug string) map[string]string {
			vars := mysqlVariables(slug)
			vars["MARIADB_AUTO_UPGRADE"] = "1"
			return vars
		},
	},
	{
		Key: "mongo", Name: "MongoDB", Icon: "mongo", Image: "mongo:" + mongoLatest, License: "SSPL-1.0",
		Description: "Document database. Note: MongoDB is licensed under the SSPL.",
		Port:        dbengine.Of("mongo").Port, MountPath: "/data/db", Versions: catalog.Offered("mongo"),
		variables: func(slug string) map[string]string {
			return map[string]string{
				"MONGO_INITDB_ROOT_USERNAME": "mongo",
				"MONGO_INITDB_ROOT_PASSWORD": password(32),
				"MONGOHOST":                  "${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}",
				"MONGOPORT":                  "27017",
				"MONGOUSER":                  "mongo",
				"MONGOPASSWORD":              "${{" + slug + ".MONGO_INITDB_ROOT_PASSWORD}}",
				"MONGO_URL":                  "mongodb://mongo:${{" + slug + ".MONGO_INITDB_ROOT_PASSWORD}}@${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}:27017",
			}
		},
	},
}

func templateByKey(key string) (Template, bool) {
	for _, t := range templates {
		if t.Key == key {
			return t, true
		}
	}
	return Template{}, false
}

// engineOf maps a template to the backup engine the agent understands.
func engineOf(template string) string { return dbengine.Of(template).Engine }

// DatabaseSupport is what a database service can do, for clients to read in place of its template.
type DatabaseSupport struct {
	Engine              string `json:"engine" enum:"postgres,mysql,redis,mongo" description:"What the database speaks: MariaDB is mysql, Valkey is redis."`
	ImportFromURL       bool   `json:"importFromUrl" description:"Whether import-data can copy another server's data into it."`
	PointInTimeRecovery bool   `json:"pointInTimeRecovery" description:"Whether it can be restored to a moment between two backups. Whether that is on, and how far back it reaches, is in recovery."`
	Restore             bool   `json:"restore" description:"Whether Servera can put one of its backups back into it. One it cannot is downloaded and restored by hand."`
}

// databaseSupport is what a service can do as a database, nil for an app or a bucket. A standby's
// data is its database's (ADR 0032): it is imported and restored there.
func databaseSupport(template string, standby bool) *DatabaseSupport {
	facts := dbengine.Of(template)
	if facts.Engine == "" {
		return nil
	}
	return &DatabaseSupport{Engine: facts.Engine, ImportFromURL: facts.ImportFromURL && !standby,
		PointInTimeRecovery: facts.PointInTimeRecovery && !standby, Restore: facts.Restore && !standby}
}

func (t Template) config() model.ServiceConfig {
	return model.ServiceConfig{
		Source:     model.SourceConfig{Type: model.SourceImage, Image: t.Image},
		Deploy:     model.DeployConfig{StartCommand: t.command, RestartPolicy: model.RestartAlways, DrainSeconds: 0},
		Networking: model.NetworkingConfig{Port: t.Port},
		// Durability by default: a daily logical backup kept for 14 days.
		Backup: model.BackupConfig{Schedule: "17 3 * * *", RetentionDays: 14},
	}
}

// mysqlLatest and mariadbLatest are the LTS releases new MySQL and MariaDB databases get, and
// mongoLatest the MongoDB release.
const (
	mysqlLatest   = "9.7"
	mariadbLatest = "12.3"
	mongoLatest   = "9.0"
)

// mysqlVariables are a MySQL or MariaDB database's variables, named as in Railway's template.
func mysqlVariables(slug string) map[string]string {
	return map[string]string{
		"MYSQL_ROOT_PASSWORD": password(32),
		"MYSQL_DATABASE":      "app",
		"MYSQLHOST":           "${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}",
		"MYSQLPORT":           "3306",
		"MYSQLUSER":           "root",
		"MYSQLPASSWORD":       "${{" + slug + ".MYSQL_ROOT_PASSWORD}}",
		"MYSQLDATABASE":       "app",
		"MYSQL_URL":           "mysql://root:${{" + slug + ".MYSQL_ROOT_PASSWORD}}@${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}:3306/app",
	}
}

// valkeyLatest is the Valkey major new Redis databases get unless another is chosen.
const valkeyLatest = "9"

// valkeyCommand starts Valkey through the bundle's entrypoint (modules, the valkey user). The
// deploy fits it to the image it runs (redisStartCommand).
const valkeyCommand = `exec bundle-docker-entrypoint.sh valkey-server --requirepass "$REDIS_PASSWORD" --appendonly yes --save 60 1000 --dir /data`

// redisLatest is the Redis series new Redis databases get unless another is chosen: 8.2, supported
// until 2030 (the series Railway's template runs).
const redisLatest = "8.2"

// redisCommand starts Redis through its official entrypoint, which drops to the redis user; Redis
// 8 loads its built-in modules itself.
const redisCommand = `exec docker-entrypoint.sh redis-server --requirepass "$REDIS_PASSWORD" --appendonly yes --save 60 1000 --dir /data`

// redisImage is Redis's official image of a series.
func redisImage(series string) string { return "redis:" + series + "-alpine" }

// redisVariables are a Redis or Valkey database's variables, named as in Railway's template.
func redisVariables(slug string) map[string]string {
	return map[string]string{
		"REDIS_PASSWORD": password(32),
		"REDISHOST":      "${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}",
		"REDISPORT":      "6379",
		"REDISUSER":      "default",
		"REDISPASSWORD":  "${{" + slug + ".REDIS_PASSWORD}}",
		"REDIS_URL":      "redis://default:${{" + slug + ".REDIS_PASSWORD}}@${{" + slug + ".SERVERA_PRIVATE_DOMAIN}}:6379",
	}
}

// valkeyImage is Valkey's bundle image of a major.
func valkeyImage(major string) string { return "valkey/valkey-bundle:" + major + "-alpine" }

// pgLatest is the PostgreSQL major new databases get unless another is chosen.
const pgLatest = "18"

// postgresImage is Servera's PostgreSQL image for a major, as this installation names it.
func (s *Server) postgresImage(major string) string {
	ref := s.cfg.PostgresImage
	if ref == "" {
		ref = "ghcr.io/servera-build/servera-postgres:<major>-<version>"
	}
	return strings.NewReplacer("<major>", major, "<version>", s.cfg.Version).Replace(ref)
}

// instantiate is a template made concrete for a new database: its configuration and variables.
// For Postgres the version picks the image and the data directory, and the collation is one no
// operating system update can change (ADR 0027), unless an import asks for the source's.
func (s *Server) instantiate(t Template, version, slug, collation string) (model.ServiceConfig, map[string]string, error) {
	cfg, vars := t.config(), t.variables(slug)
	if image, ok := map[string]func(string) string{
		"valkey":  valkeyImage,
		"redis":   redisImage,
		"mysql":   func(v string) string { return "mysql:" + v },
		"mariadb": func(v string) string { return "mariadb:" + v },
		"mongo":   func(v string) string { return "mongo:" + v },
	}[t.Key]; ok {
		if version == "" {
			version = t.Versions[0]
		}
		if !slices.Contains(t.Versions, version) {
			return cfg, nil, validationError{fmt.Errorf("%s %s is not offered; choose %s", t.Name, version, strings.Join(t.Versions, ", "))}
		}
		cfg.Source.Image = image(version)
		return cfg, vars, nil
	}
	if t.Key != "postgres" {
		return cfg, vars, nil
	}
	if version == "" {
		version = pgLatest
	}
	if !slices.Contains(t.Versions, version) {
		return cfg, nil, validationError{fmt.Errorf("PostgreSQL %s is not offered; choose %s", version, strings.Join(t.Versions, ", "))}
	}
	cfg.Source.Image = s.postgresImage(version)
	vars["PGDATA"] = "/var/lib/postgresql/" + version + "/docker"
	vars["POSTGRES_INITDB_ARGS"] = pgInitDBArgs(version, collation)
	return cfg, vars, nil
}

// pgInitDBArgs initialises a cluster of a major: with a libc locale when one is asked for (a
// database that must sort as its source did), else with the code-point C.UTF-8 collation, the
// builtin provider's from 17 on (ADR 0027).
func pgInitDBArgs(major, locale string) string {
	switch {
	case locale != "":
		return "--locale=" + locale + " --encoding=UTF8"
	case pgMajorAtLeast(major, 17):
		return "--locale-provider=builtin --builtin-locale=C.UTF-8 --encoding=UTF8"
	default:
		return "--locale=C.UTF-8 --encoding=UTF8"
	}
}

func pgMajorAtLeast(major string, n int) bool {
	v, err := strconv.Atoi(major)
	return err == nil && v >= n
}

// mariadbBinlogCommand starts MariaDB with its binary log on, kept 7 days in the database (copies
// leave it every minute, ADR 0036).
const mariadbBinlogCommand = "exec docker-entrypoint.sh mariadbd --log-bin=binlog --server-id=1 --binlog-format=ROW --binlog-expire-logs-seconds=604800"
