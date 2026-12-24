package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Every project asks for its move: that there was none is an answer, not an error.
func TestAProjectWithoutAMoveAnswersNull(t *testing.T) {
	t.Parallel()
	f := newKeptFixture(t)
	sess := "session-" + uuid.NewString()
	if err := f.store.CreateSession(t.Context(), hashToken(sess), f.owner.ID, time.Now().Add(time.Hour), "test", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	routes := f.s.routes()
	ask := func(method, path string) (int, string) {
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/projects/"+f.project.ID.String()+"/migration"+path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: sess})
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, body := ask(http.MethodGet, ""); code != http.StatusOK || body != "null" {
		t.Errorf("no move: %d %s", code, body)
	}
	if code, body := ask(http.MethodPost, "/finish"); code < 400 || !strings.Contains(body, "not imported from Railway") {
		t.Errorf("finishing none: %d %s", code, body)
	}
	m := &Migration{ProjectID: f.project.ID, Source: sourceRailway, SourceProjectID: "r", SourceProjectName: "shop", Environments: []MigrationEnv{}}
	if err := f.store.CreateMigration(t.Context(), m, "token"); err != nil {
		t.Fatal(err)
	}
	if code, body := ask(http.MethodGet, ""); code != http.StatusOK || !strings.Contains(body, `"railwayProjectName":"shop"`) {
		t.Errorf("a move: %d %s", code, body)
	}
}
