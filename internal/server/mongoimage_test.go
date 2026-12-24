package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/catalog"
)

// What each server does with each data format, as measured with 7.0.50, 8.0.40, 8.2.12, 8.3.18 and
// 9.0.9: it starts, or refuses ("Wrong mongod version") and leaves the data as it was.
func TestMongoOpens(t *testing.T) {
	for fcv, servers := range map[string]string{
		"7.0": "7.0 8.0",
		"8.0": "8.0 8.2 8.3 9.0",
		"8.2": "8.2 8.3",
		"8.3": "8.3 9.0",
		"9.0": "9.0",
	} {
		for _, server := range []string{"7.0", "8.0", "8.2", "8.3", "9.0"} {
			opens, known := mongoOpens(server, fcv)
			if want := slices.Contains(strings.Fields(servers), server); opens != want || !known {
				t.Errorf("MongoDB %s on data of %s: opens %v (known %v), want %v", server, fcv, opens, known, want)
			}
		}
	}
	// Before 5.0 every series was a major release.
	if opens, _ := mongoOpens("5.0", "4.4"); !opens {
		t.Error("5.0 opens data of 4.4")
	}
	if opens, _ := mongoOpens("5.0", "4.0"); opens {
		t.Error("5.0 does not open data of 4.0")
	}
	if _, known := mongoOpens("42.0", "9.0"); known {
		t.Error("a series the catalog does not list is not judged")
	}
}

func TestMongoImageProblem(t *testing.T) {
	for _, c := range []struct {
		name, image, version, fcv string
		want                      string // a part of the error, "" for none
	}{
		{"the same release", "9.0.9", "9.0.4", "9.0", ""},
		{"the next major release", "9.0.9", "8.0.40", "8.0", ""},
		{"a minor release on the way", "8.3.18", "8.0.40", "8.0", ""},
		{"back before the upgrade is finished", "8.0.40", "9.0.9", "8.0", ""},
		{"back after it is finished", "8.0.40", "9.0.9", "9.0", "cannot open"},
		{"two major releases at once", "9.0.9", "7.0.50", "7.0", "Upgrade to 8.0 first"},
		{"further while an upgrade is not finished", "9.0.9", "8.0.40", "7.0", "the upgrade to 8.0 is not finished"},
		{"8.2 goes to 8.3 first", "9.0.9", "8.2.12", "8.2", "Upgrade to 8.3 first"},
		{"a release newer than the catalog", "42.0.1", "9.0.9", "9.0", ""},
	} {
		err := mongoImageProblem("example:1", c.image, MongoVersionInfo{Version: c.version, Compatibility: c.fcv})
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want …%s…", c.name, err, c.want)
		}
	}
}

func TestMongoUpgrades(t *testing.T) {
	for _, c := range []struct{ version, fcv, want string }{
		{"9.0.9", "9.0", ""}, {"8.3.18", "8.3", "9.0"}, {"8.0.40", "8.0", "9.0 8.3"}, {"7.0.50", "7.0", "8.0"},
		{"8.2.12", "8.2", "8.3"}, {"6.0.30", "6.0", "7.0"},
		{"8.0.40", "7.0", ""}, {"8.3.18", "8.0", ""}, // to be finished first
	} {
		if got := strings.Join(mongoUpgrades(c.version, c.fcv), " "); got != c.want {
			t.Errorf("%s in the format of %s: %q, want %q", c.version, c.fcv, got, c.want)
		}
	}
	// Every offered release has a way up to the newest one, a step at a time.
	for _, v := range catalog.Offered("mongo") {
		for steps := 0; v != mongoLatest; steps++ {
			up := mongoUpgrades(v+".1", v)
			if len(up) == 0 || steps > 5 {
				t.Fatalf("MongoDB %s has no way to %s", v, mongoLatest)
			}
			v = up[0]
		}
	}
}
