// Package catalog is the version catalog (ADR 0029): the database series Servera offers and when
// each series' support ends, as endoflife.date publishes it. catalog.json is the one place to
// change them; scripts/catalog-update refreshes its cycles and a weekly workflow proposes the result.
package catalog

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

//go:embed catalog.json
var raw []byte

// Catalog is catalog.json.
type Catalog struct {
	// Checked is the day the cycles were last read from endoflife.date.
	Checked string            `json:"checked"`
	Engines map[string]Engine `json:"engines"`
}

// Engine is one database engine.
type Engine struct {
	Name string `json:"name"`
	// Product is the engine's name on endoflife.date.
	Product string `json:"product"`
	// Offered are the series new databases can run, newest (the default) first. Only a person
	// changes them: a new series needs its image, its upgrade path and its tests.
	Offered []string `json:"offered"`
	// Cycles are the engine's release series with their end of support, newest first.
	Cycles []Cycle `json:"cycles"`
}

// Cycle is one release series.
type Cycle struct {
	Cycle string `json:"cycle"`
	// EOL is the last day of support (YYYY-MM-DD), empty when none is announced.
	EOL    string `json:"eol,omitempty"`
	Latest string `json:"latest,omitempty"`
	LTS    bool   `json:"lts,omitempty"`
}

var current = mustParse(raw)

func mustParse(b []byte) Catalog {
	var c Catalog
	if err := json.Unmarshal(b, &c); err != nil {
		panic("catalog.json: " + err.Error())
	}
	return c
}

// Get returns the catalog.
func Get() Catalog { return current }

// Offered are the series of an engine new databases can run, newest first.
func Offered(engine string) []string {
	return append([]string(nil), current.Engines[engine].Offered...)
}

// Support is how long a running version is supported.
type Support struct {
	Cycle string `json:"cycle"`
	EOL   string `json:"eol,omitempty"`
	// State is "supported", "ending" (within six months) or "ended"; "unknown" without a date.
	State  string `json:"state" enum:"supported,ending,ended,unknown"`
	Latest string `json:"latest,omitempty"`
}

// SupportOf finds the cycle of a version ("9.7.4" is 9.7, "18.1" is 18, "9.0.3" is Valkey 9.0) and
// says how long it is supported on the given day. ok is false for a version the catalog does not
// know.
func SupportOf(engine, version string, today time.Time) (s Support, ok bool) {
	e, found := current.Engines[engine]
	if !found || version == "" {
		return Support{}, false
	}
	parts := strings.Split(version, ".")
	var c *Cycle
	for _, n := range []int{2, 1} {
		if len(parts) < n {
			continue
		}
		key := strings.Join(parts[:n], ".")
		for i := range e.Cycles {
			if e.Cycles[i].Cycle == key {
				c = &e.Cycles[i]
				break
			}
		}
		if c != nil {
			break
		}
	}
	if c == nil && len(parts) == 1 {
		// A major alone (Valkey's "9", a tag that follows its newest minor): its newest cycle.
		for i := range e.Cycles {
			if strings.SplitN(e.Cycles[i].Cycle, ".", 2)[0] == parts[0] {
				c = &e.Cycles[i]
				break
			}
		}
	}
	if c == nil {
		return Support{}, false
	}
	s = Support{Cycle: c.Cycle, EOL: c.EOL, Latest: c.Latest, State: "unknown"}
	if end, err := time.Parse("2006-01-02", c.EOL); err == nil {
		day := today.UTC().Truncate(24 * time.Hour)
		switch {
		case day.After(end):
			s.State = "ended"
		case day.AddDate(0, 6, 0).After(end):
			s.State = "ending"
		default:
			s.State = "supported"
		}
	}
	return s, true
}

// Newer reports whether version a is newer than b, comparing dotted numbers ("9.10" > "9.7").
func Newer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := -1, -1
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}
