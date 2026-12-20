package dbengine

import "testing"

func TestOf(t *testing.T) {
	for template, want := range map[string]Facts{
		"postgres": {Engine: "postgres", Port: 5432, ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
		"mysql": {Engine: "mysql", Port: 3306, Client: "$(command -v mysql || command -v mariadb)",
			ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
		"mariadb": {Engine: "mysql", Port: 3306, Client: "$(command -v mariadb || command -v mysql)",
			ImportFromURL: true, PointInTimeRecovery: true, Restore: true},
		"valkey": {Engine: "redis", Port: 6379, Client: "$(command -v valkey-cli || command -v redis-cli)", ImportFromURL: true},
		"redis":  {Engine: "redis", Port: 6379, Client: "$(command -v valkey-cli || command -v redis-cli)", ImportFromURL: true},
		"mongo":  {Engine: "mongo", Port: 27017, ImportFromURL: true, Restore: true},
		"":       {}, // an app
		"ghost":  {},
	} {
		if got := Of(template); got != want {
			t.Errorf("%q: got %+v, want %+v", template, got, want)
		}
	}
}

// The agent knows the engine only, and asks with that.
func TestOfTakesAnEngine(t *testing.T) {
	for template, facts := range templates {
		if of := Of(facts.Engine); of.Engine != facts.Engine || of.Port != facts.Port {
			t.Errorf("%s: its engine %q gives %+v", template, facts.Engine, of)
		}
	}
}
