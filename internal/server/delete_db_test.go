package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeleteFinalBackupFailed(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"service", "project"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			store := newTestStore(t)
			f := newDeletionFixture(t, store, StatusActive)
			s := &Server{store: store, log: slog.New(slog.DiscardHandler)}
			// With no connected agent on the deployment's node, the final backup fails.
			s.hub = newHub(s)

			token, hash := newToken(tokenPrefix)
			if _, err := store.CreateAPIToken(t.Context(), f.owner.ID, "delete test", hash, token[:8]); err != nil {
				t.Fatalf("create API token: %v", err)
			}
			path, confirmName := "/api/v1/services/"+f.service.ID.String(), f.service.Name
			if target == "project" {
				path, confirmName = "/api/v1/projects/"+f.project.ID.String(), f.project.Name
			}
			body, err := json.Marshal(map[string]string{"confirmName": confirmName})
			if err != nil {
				t.Fatalf("encode delete request: %v", err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.routes().ServeHTTP(rec, req)

			if got := rec.Code; got != http.StatusConflict {
				t.Fatalf("delete returned status %d, want %d: %s", got, http.StatusConflict, rec.Body.String())
			}
			var response apiError
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode delete response %q: %v", rec.Body.String(), err)
			}
			if got, want := response.Code, "final_backup_failed"; got != want {
				t.Errorf("delete returned code %q, want %q", got, want)
			}
			if _, err := store.GetService(t.Context(), f.service.ID); err != nil {
				t.Errorf("service missing after failed delete: %v", err)
			}
			if _, err := store.GetProject(t.Context(), f.project.ID); err != nil {
				t.Errorf("project missing after failed delete: %v", err)
			}
		})
	}
}
