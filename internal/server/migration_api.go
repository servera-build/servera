package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
)

// The move from Railway or Dokploy, over the API (ADR 0025, ADR 0121).

// GET /projects/{projectID}/migration: null for a project that was not imported, which
// is most of them, so having none is an answer and not an error.
func (s *Server) getMigration(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	m, err := s.store.ProjectMigration(r.Context(), p.ID)
	if err != nil && !errors.Is(err, errNoMigration) {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// migrationCtx loads the project's move for a change; cutover and Move Back also change DNS
// through the installation's Cloudflare token, so they also need an instance admin.
func (s *Server) migrationCtx(r *http.Request, instanceAdmin bool) (*Migration, uuid.UUID, error) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, uuid.Nil, err
	}
	if instanceAdmin && !s.isInstanceAdmin(r) {
		return nil, uuid.Nil, errForbidden
	}
	m, err := s.store.ProjectMigration(r.Context(), p.ID)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if m.FinishedAt != nil {
		return nil, uuid.Nil, errMoveFinished(m)
	}
	if instanceAdmin && m.Source != sourceRailway {
		return nil, uuid.Nil, errNotYet(m)
	}
	var envID uuid.UUID
	if r.URL.Query().Has("environment") {
		if envID, err = envQuery(r); err != nil {
			return nil, uuid.Nil, err
		}
		if m.env(envID) == nil {
			return nil, uuid.Nil, ErrNotFound
		}
	}
	return m, envID, nil
}

func errMoveFinished(m *Migration) error {
	return conflictError{errors.New("the move from " + sourceNames[m.Source] + " is finished")}
}

// errNotYet refuses what a move cannot do yet: switching knows only Railway (ADR 0121).
func errNotYet(m *Migration) error {
	return conflictError{errors.New("a move from " + sourceNames[m.Source] + " cannot switch domains yet: point them here at your DNS provider")}
}

// The finish and token routes also validate environment when supplied.
type migrationParams struct {
	projectParams
	Environment uuid.UUID `query:"environment" json:"-"`
}

// GET /projects/{projectID}/migration/cutover?environment=: what the cutover would do.
func (s *Server) getCutoverPlan(w http.ResponseWriter, r *http.Request) {
	m, envID, err := s.migrationCtx(r, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if envID == uuid.Nil {
		s.fail(w, validationError{errors.New("query parameter environment is required")})
		return
	}
	plan, err := s.cutoverPlan(r.Context(), m, m.env(envID))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// POST /projects/{projectID}/migration/cutover?environment= {pause, hashes, token?}
func (s *Server) postCutover(w http.ResponseWriter, r *http.Request) {
	m, envID, err := s.migrationCtx(r, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in cutoverRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if s.private() {
		writeError(w, http.StatusConflict, errPrivate("domains can switch to it"))
		return
	}
	m, err = s.startCutover(r.Context(), principal(r.Context()).UserID, m, envID, in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, m)
}

type moveBackRequest struct {
	projectEnvParams
	Token string `json:"token,omitempty"`
}

// POST /projects/{projectID}/migration/move-back?environment= {token?}
func (s *Server) postMoveBack(w http.ResponseWriter, r *http.Request) {
	m, envID, err := s.migrationCtx(r, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in moveBackRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	m, err = s.startMoveBack(r.Context(), principal(r.Context()).UserID, m, envID, in.Token)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, m)
}

type migrationCopyRequest struct {
	projectEnvParams
	ServiceID *uuid.UUID `json:"serviceId,omitempty"`
	Token     string     `json:"token,omitempty"`
}

// POST /projects/{projectID}/migration/copy?environment= {serviceId?, token?}: copy the data
// from Railway again (every database of the environment, or one). Refused once traffic moves
// here: it would overwrite what was written on Servera since.
func (s *Server) postMigrationCopy(w http.ResponseWriter, r *http.Request) {
	m, envID, err := s.migrationCtx(r, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	if m.Source != sourceRailway {
		s.fail(w, conflictError{errors.New("copy the data from the project's map in the dashboard: it makes a command to run on Dokploy's server")})
		return
	}
	var in migrationCopyRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	env := m.env(envID)
	if env == nil {
		s.fail(w, validationError{errors.New("query parameter environment is required")})
		return
	}
	if env.switching() {
		s.fail(w, conflictError{errors.New("traffic already moved here: copying from Railway again would overwrite what was written on Servera since")})
		return
	}
	var todo []MigrationService
	for _, ms := range env.Services {
		if ms.Engine == "" || (in.ServiceID != nil && *in.ServiceID != ms.ServiceID) {
			continue
		}
		for _, c := range env.Copies {
			if c.ServiceID == ms.ServiceID && c.State == "running" {
				s.fail(w, conflictError{errors.New("a copy of " + ms.Name + " is already running")})
				return
			}
		}
		todo = append(todo, ms)
	}
	if len(todo) == 0 {
		s.fail(w, validationError{errors.New("no database here can be copied from Railway")})
		return
	}
	token := in.Token
	if token == "" {
		if token, err = s.store.MigrationToken(r.Context(), m); err != nil {
			s.fail(w, err)
			return
		}
	}
	if token == "" {
		s.fail(w, validationError{errors.New("the Railway token is needed to copy the data: paste it again")})
		return
	}
	s.audit(r, &m.ProjectID, "migration.copy", "project", &m.ProjectID, map[string]any{"environment": env.Name, "services": len(todo)})
	for _, ms := range todo {
		// Recorded as running before answering, so the panel shows it right away.
		id := ms.ServiceID
		if _, err := s.store.UpdateMigration(r.Context(), m.ProjectID, func(m *Migration) error {
			cp := m.env(envID).copy(id)
			*cp = MigrationCopy{ServiceID: id, State: "running", StartedAt: time.Now().UTC(), Counts: cp.Counts}
			return nil
		}); err != nil {
			s.fail(w, err)
			return
		}
		go func(env MigrationEnv, ms MigrationService) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
			defer cancel()
			_ = s.copyService(ctx, newRailwayClient(token), m.ProjectID, env, ms)
		}(*env, ms)
	}
	m, err = s.store.ProjectMigration(r.Context(), m.ProjectID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, m)
}

// POST /projects/{projectID}/migration/finish: the move is done; the Railway token is dropped and
// the panel goes away. Removing the project on Railway stays with the person.
func (s *Server) finishMigration(w http.ResponseWriter, r *http.Request) {
	m, _, err := s.migrationCtx(r, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, e := range m.Environments {
		if e.Cutover != nil && (e.Cutover.State == "running" || e.Cutover.State == "moving-back") {
			s.fail(w, conflictError{errors.New("wait for the switch in " + e.Name + " to finish")})
			return
		}
	}
	if err := m.sending(); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.ForgetMigrationToken(r.Context(), m.ID); err != nil {
		s.fail(w, err)
		return
	}
	m, err = s.store.UpdateMigration(r.Context(), m.ProjectID, func(m *Migration) error {
		if err := m.sending(); err != nil { // begun meanwhile
			return err
		}
		now := time.Now().UTC()
		m.FinishedAt = &now
		for i := range m.Environments {
			m.Environments[i].Command = nil
		}
		return nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.sends.drop(m.ProjectID, uuid.Nil)
	s.audit(r, &m.ProjectID, "migration.finish", "project", &m.ProjectID, nil)
	writeJSON(w, http.StatusOK, m)
}

// sending refuses to finish a move while data from Dokploy comes in or is put in place: it would replace
// what is here after the steps are gone.
func (m *Migration) sending() error {
	if m.Source == sourceRailway {
		return nil
	}
	for _, e := range m.Environments {
		for _, cp := range e.Copies {
			if i := slices.IndexFunc(e.Services, func(ms MigrationService) bool { return ms.ServiceID == cp.ServiceID }); i >= 0 && cp.State == "running" {
				return conflictError{errors.New("wait for the copy of " + e.Services[i].Name + " to finish")}
			}
		}
	}
	return nil
}

// DELETE /projects/{projectID}/migration/token: drop the Railway token now; copying and pausing
// then ask for it again.
func (s *Server) forgetMigrationToken(w http.ResponseWriter, r *http.Request) {
	m, _, err := s.migrationCtx(r, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.ForgetMigrationToken(r.Context(), m.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &m.ProjectID, "migration.token.forget", "project", &m.ProjectID, nil)
	w.WriteHeader(http.StatusNoContent)
}
