package server

import (
	"testing"

	"github.com/google/uuid"
)

// All that wait are one row: the clients show one suggestion.
func TestExtensionUpdateNeed(t *testing.T) {
	s := &Server{}
	var all []extension
	add := func(name, version, state string) *extension {
		all = append(all, extension{ID: uuid.New(), Name: name, State: state, Consent: "a"})
		e := &all[len(all)-1]
		if version != "" {
			s.extensionUpdates.Store(e.ID, foundUpdate{"a", ExtensionUpdate{Version: version}})
		}
		return e
	}
	says := func(title, place, section string) *Need {
		t.Helper()
		n := s.extensionUpdateNeed(all)
		if n == nil || n.Title != title || n.Action.Place != place || n.Action.Section != section || n.Rank != needIdea || !n.adminOnly || !n.Snoozable {
			t.Errorf("%q: %+v", title, n)
			return &Need{}
		}
		return n
	}
	add("Neighbours", "", "installed")
	add("Gone", "2.0.0", "leaving")
	if n := s.extensionUpdateNeed(all); n != nil {
		t.Errorf("nothing waits: %+v", n)
	}
	add("Errors", "0.1.1", "installed")
	one := says("Errors 0.1.1 is out", "extension", "")
	add("Tripwire", "0.1.1", "installed")
	two := says("Errors and Tripwire can be updated", "settings", "extensions")
	if one.ID == two.ID {
		t.Error("what was put aside for one hides the next one too")
	}
	add("Clock", "3", "installed")
	says("3 extensions can be updated", "settings", "extensions")
}
