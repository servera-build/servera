// Package dbengine holds the facts about each database template that the control plane, the agent
// and the CLI share. Work that differs per engine (its commands, its URLs) stays with the code that
// does it, and versions are in package catalog (ADR 0029).
package dbengine

// The engines. Each is also a template's key, so Of takes an engine where the template is not known.
const (
	Postgres = "postgres"
	MySQL    = "mysql" // MySQL and MariaDB
	Redis    = "redis" // Valkey and Redis
	Mongo    = "mongo"
)

// Shell expressions for the client an image has, for the engines where its name depends on the image.
const (
	MySQLClient   = `$(command -v mysql || command -v mariadb)`
	MariaDBClient = `$(command -v mariadb || command -v mysql)` // newer images drop the mysql name
	RedisClient   = `$(command -v valkey-cli || command -v redis-cli)`
)

// Facts are what holds for every database a template creates.
type Facts struct {
	Engine string // what the agent is told to back up, restore and import
	Port   int    // the port the database listens on
	Client string // MySQLClient, MariaDBClient or RedisClient; empty where the name is always the same
	// ImportFromURL is whether another server's data can be copied into it.
	ImportFromURL bool
	// PointInTimeRecovery is whether it can be restored to a moment between two backups.
	PointInTimeRecovery bool
	// Restore is whether the agent can restore its logical backups into it.
	Restore bool
}

var templates = map[string]Facts{
	"postgres": {Engine: Postgres, Port: 5432, ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
	"mysql":    {Engine: MySQL, Port: 3306, Client: MySQLClient, ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
	"mariadb":  {Engine: MySQL, Port: 3306, Client: MariaDBClient, ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
	"valkey":   {Engine: Redis, Port: 6379, Client: RedisClient, ImportFromURL: true},
	"redis":    {Engine: Redis, Port: 6379, Client: RedisClient, ImportFromURL: true},
	"mongo":    {Engine: Mongo, Port: 27017, ImportFromURL: true, Restore: true},
}

// Of returns a template's facts, or none for a service that is not a database.
func Of(template string) Facts { return templates[template] }
