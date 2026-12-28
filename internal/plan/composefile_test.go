package plan

import (
	"slices"
	"testing"

	"github.com/servera-build/servera/internal/compose"
)

func TestAFolderSaysThatReadOnlyIsNotKept(t *testing.T) {
	c, err := compose.Parse(t.Context(), []byte("services:\n  backup: {image: a, volumes: [\"up:/up:ro\"]}\n  web: {image: a, volumes: [\"up:/srv\"]}\nvolumes: {up: }\n"), nil, compose.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := &Plan{Compose: "compose.yaml"}
	p.fromCompose(c, nil, "")
	if want := []string{"backup can write to the volume up, which the Compose file only lets it read: every service that uses a shared volume can write to it."}; !slices.Equal(p.Notes, want) {
		t.Errorf("notes\n got %q\nwant %q", p.Notes, want)
	}
}
