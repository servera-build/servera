package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
)

// forbiddenError is a request the caller's role does not allow; its message says what it takes (403).
type forbiddenError struct{ error }

var (
	errWeakensBackups  = errors.New("only a project admin can lower what is kept: the backup schedule, how long backups are kept, point-in-time recovery or how often restores are tested")
	errRunsOnDatabase  = errors.New("only a project admin can change what runs on a database's data: its image or source, its commands, its user, its working directory or its schedule")
	errMovesFork       = errors.New("this preview is of a pull request from a fork: only a project admin can change the repository or the branch its services are built from")
	runsOnDatabaseData = []string{
		"source.type", "source.repo", "source.branch", "source.rootDir", "source.image", "source.runtime", "source.runtimeVersion", "source.bundle", "source.mode",
		"build.",
		"deploy.startCommand", "deploy.healthcheckCommand", "deploy.preDeployCommand", "deploy.user", "deploy.workingDir", "deploy.cronSchedule",
	}
)

// decidesWhatRuns says whether a setting chooses what runs in a service's container. On a database that
// is what runs on its data, as its superuser: an admin's change, as its version and the browser's writes
// are (ADR 0042). A health check or a pre-deploy command is a shell in the database's container as much
// as the terminal is.
func decidesWhatRuns(path string) bool {
	return slices.ContainsFunc(runsOnDatabaseData, func(p string) bool {
		return path == p || strings.HasSuffix(p, ".") && strings.HasPrefix(path, p)
	})
}

// mayConfigure refuses settings the caller may not give a service in an environment, whichever way they
// come: saved in its settings, copied from another environment, or put back.
func (s *Server) mayConfigure(r *http.Request, sv Service, envID uuid.UUID, cur, next model.ServiceConfig) error {
	if next.Source.Type == model.SourceImage {
		if err := mayRunImage(next.Source.Image, sv.ID); err != nil {
			return validationError{err}
		}
	}
	if err := s.store.staysShared(r.Context(), sv, envID, next); err != nil {
		return err
	}
	// Servera reads a database's start command and adds to it (pgextensions.go, redisimage.go): that is text.
	if sv.Kind == "database" && len(next.Deploy.StartArgs) > 0 {
		return validationError{errors.New("a database starts with deploy.startCommand: it takes no deploy.startArgs")}
	}
	var why error
	switch {
	case sv.Kind == "database" && slices.ContainsFunc(settingChanges(cur, next), func(c SettingChange) bool { return decidesWhatRuns(c.Path) }):
		why = errRunsOnDatabase
	// What can be recovered later is an admin's to lower, whoever holds the member's token: thinner
	// backups are deleted within the hour, off-site copies too, and nothing brings them back.
	case cur.Weakens(next):
		why = errWeakensBackups
	default:
		// What a fork's preview is built from is what an admin approved (ADR 0059).
		was, will := cur.Source, next.Source
		if !will.FromRepo() || will.Type == was.Type && will.Repo == was.Repo && will.Branch == was.Branch {
			return nil
		}
		if sha, err := s.store.ApprovedCommit(r.Context(), envID); err != nil || sha == "" {
			return err
		}
		why = errMovesFork
	}
	err := s.authorizeProject(r, sv.ProjectID, "admin")
	if errors.Is(err, errForbidden) {
		return forbiddenError{why}
	}
	return err
}
