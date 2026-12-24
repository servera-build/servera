package server

import (
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/model"
)

// A name of 48 characters has no room for a number: it is cut for it, where it once looked for ever.
func TestPlanTakesAFreeName(t *testing.T) {
	long := strings.Repeat("a", 60)
	m := &planMaker{existing: []Service{{Name: "Web", Slug: "old"}, {Name: long, Slug: model.Slugify(long)}}}
	for _, c := range []struct{ name, want string }{
		{"api", "api"}, {"api", "api-2"}, {"API", "API-3"},
		{"web", "web-2"}, {"old", "old-2"},
		{long, strings.Repeat("a", 46) + "-2"}, {long, strings.Repeat("a", 46) + "-3"},
	} {
		if got := m.free(c.name); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
