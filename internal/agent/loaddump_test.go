package agent

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
)

// What a move brings is downloaded only where there is room for it: a full disk stops every database.
func TestMovedDataNeedsRoom(t *testing.T) {
	t.Parallel()
	size := 5
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		_, _ = w.Write([]byte("whole"))
	}))
	defer srv.Close()
	data := t.TempDir()
	a := &Agent{cfg: Config{DataDir: data}, builder: &Builder{WorkDir: data, ServerURL: func() string { return srv.URL }}}
	file, err := a.fetchMoved(t.Context(), &protocol.Upload{ID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(file); string(raw) != "whole" {
		t.Errorf("%q", raw)
	}
	size = 1 << 60
	_, err = a.fetchMoved(t.Context(), &protocol.Upload{ID: "x"})
	if err = ofACopy(err); err == nil || !strings.HasPrefix(err.Error(), protocol.ImportUntouched+"the copy needs at least") || !strings.HasSuffix(err.Error(), "then copy again") {
		t.Errorf("larger than the disk: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(data, "backups")); len(left) != 1 {
		t.Errorf("%d files", len(left))
	}

	// An agent that was stopped leaves one behind; backups stay.
	backup := filepath.Join(data, "backups", "postgres.tar.gz")
	if err := os.WriteFile(backup, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dropMoved(data)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it stays: %v", err)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Error(err)
	}
}
