package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
)

// Pull request previews (ADR 0041): an environment per open pull request of a repository a
// project builds, copied from a base environment, running the pull request's branch with empty
// databases, deleted when the pull request closes. One reconciler keeps them in step with the
// repository's host: GitHub, or a GitLab (merge requests), Gitea or Forgejo connection (ADR 0045).

// PreviewSettings are a project's preview settings.
type PreviewSettings struct {
	Enabled           bool       `json:"enabled"`
	BaseEnvironmentID *uuid.UUID `json:"baseEnvironmentId,omitempty"`
	Limit             int        `json:"limit,omitempty"`
	// SleepMinutes is how long a preview's app stays awake unasked (ADR 0066): 0 is 30 minutes, -1 never.
	SleepMinutes int `json:"sleepMinutes,omitempty" minimum:"-1" maximum:"1440"`
	// Seeds are the backups new previews start their databases from (ADR 0087): at most one per
	// database of the base environment. A database without one starts empty.
	Seeds []PreviewSeed `json:"seeds,omitempty"`
}

// PreviewSeed is the backup a database of the base environment starts its previews from.
type PreviewSeed struct {
	ServiceID uuid.UUID `json:"serviceId"`
	BackupID  uuid.UUID `json:"backupId" description:"A successful logical backup of the service in the base environment."`
}

// PreviewDatabase is a database of the base environment, which previews can start from a backup.
type PreviewDatabase struct {
	ID     uuid.UUID          `json:"id"`
	Name   string             `json:"name"`
	Engine string             `json:"engine"`
	Seed   *PreviewSeedChoice `json:"seed,omitempty"`
}

// PreviewSeedChoice is the backup chosen for a database, as the settings show it.
type PreviewSeedChoice struct {
	BackupID  uuid.UUID `json:"backupId"`
	CreatedAt time.Time `json:"createdAt"`
	SizeBytes int64     `json:"sizeBytes"`
	// Missing is true when the chosen backup no longer exists: previews start that database empty.
	Missing bool `json:"missing"`
}

// auditSeeds records each database whose seed was chosen, changed or removed: a seed is the base
// environment's data reaching unreviewed code, so the choice itself is on record (ADR 0087).
func (s *Server) auditSeeds(r *http.Request, projectID uuid.UUID, before, after []PreviewSeed) {
	was, now := map[uuid.UUID]uuid.UUID{}, map[uuid.UUID]uuid.UUID{}
	for _, sd := range before {
		was[sd.ServiceID] = sd.BackupID
	}
	for _, sd := range after {
		now[sd.ServiceID] = sd.BackupID
	}
	for svcID := range mergeKeys(was, now) {
		if was[svcID] == now[svcID] {
			continue
		}
		data := map[string]any{"backup": nil}
		if sv, err := s.store.GetService(r.Context(), svcID); err == nil {
			data["service"] = sv.Name
		}
		if id, ok := now[svcID]; ok {
			data["backup"] = id
			if b, err := s.store.GetBackup(r.Context(), id); err == nil {
				data["backupCreatedAt"] = b.CreatedAt
			}
		}
		svc := svcID
		s.audit(r, &projectID, "previews.seed", "service", &svc, data)
	}
}

func mergeKeys(a, b map[uuid.UUID]uuid.UUID) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// seedsToCheck are the seeds a settings change must check: every one when the base environment
// changes, else only those new or pointing at another backup. A seed already saved whose backup
// or database went away stays as it is (previews report it), so it never locks the other settings.
func seedsToCheck(before, after []PreviewSeed, baseChanged bool) []PreviewSeed {
	if baseChanged {
		return after
	}
	was := map[uuid.UUID]uuid.UUID{}
	for _, sd := range before {
		was[sd.ServiceID] = sd.BackupID
	}
	var out []PreviewSeed
	for _, sd := range after {
		if id, ok := was[sd.ServiceID]; !ok || id != sd.BackupID {
			out = append(out, sd)
		}
	}
	return out
}

// checkSeeds refuses seeds a preview could not start from: each must be a successful logical
// backup of a database of the base environment, one per database. Its errors are meant for people.
func (s *Server) checkSeeds(ctx context.Context, projectID, baseID uuid.UUID, seeds []PreviewSeed) error {
	seen := map[uuid.UUID]bool{}
	for _, sd := range seeds {
		if seen[sd.ServiceID] {
			return errors.New("one backup per database")
		}
		seen[sd.ServiceID] = true
		sv, err := s.store.GetService(ctx, sd.ServiceID)
		if err != nil || sv.ProjectID != projectID || sv.Kind != "database" || sv.StandbyOf != nil {
			return errors.New("only a database of the project can start from a backup")
		}
		if !dbengine.Of(sv.Template).Restore {
			return fmt.Errorf("%s's backups cannot be restored yet, so its previews start empty", sv.Name)
		}
		b, err := s.store.GetBackup(ctx, sd.BackupID)
		if err != nil {
			return errors.New("the chosen backup does not exist")
		}
		if b.ServiceID != sv.ID || b.EnvironmentID != baseID {
			return errors.New("the backup must be of the base environment's database: choose the seeds again")
		}
		if b.Kind != "logical" || b.Status != "succeeded" {
			return errors.New("only a successful logical backup can start a preview's database")
		}
	}
	return nil
}

const (
	defaultPreviewLimit = 5
	maxPreviewLimit     = 20
)

func (ps PreviewSettings) limit() int {
	if ps.Limit <= 0 {
		return defaultPreviewLimit
	}
	return min(ps.Limit, maxPreviewLimit)
}

// Preview is one open pull request a project sees, and what became of it.
type Preview struct {
	ID      uuid.UUID `json:"id"`
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Title   string    `json:"title"`
	URL     string    `json:"url"`
	Author  string    `json:"author"`
	HeadRef string    `json:"headRef"`
	HeadSHA string    `json:"headSha"`
	BaseRef string    `json:"baseRef"`
	// State: active (has an environment), waiting (over the limit), fork (from a fork, not
	// approved), approval (a fork's preview whose newer commits wait for approval), dismissed.
	State string `json:"state" enum:"active,waiting,fork,approval,dismissed"`
	// ApprovedSHA is the commit of a fork's pull request a project admin let run (ADR 0059).
	ApprovedSHA   string     `json:"approvedSha,omitempty"`
	ApprovedBy    string     `json:"approvedBy,omitempty"`
	EnvironmentID *uuid.UUID `json:"environmentId,omitempty"`
	// Seeds are what became of the backups its databases started from (ADR 0087).
	Seeds       []SeedState `json:"seeds,omitempty"`
	UpdatedAt   time.Time   `json:"updatedAt"`
	commentID   *int64
	commentBody string
}

func (s *Store) previewSettings(ctx context.Context, projectID uuid.UUID) (PreviewSettings, error) {
	var raw []byte
	var ps PreviewSettings
	if err := s.db.QueryRow(ctx, `SELECT previews FROM projects WHERE id=$1 AND deleted_at IS NULL`, projectID).Scan(&raw); err != nil {
		return ps, mapErr(err)
	}
	return ps, json.Unmarshal(raw, &ps)
}

func (s *Store) setPreviewSettings(ctx context.Context, projectID uuid.UUID, ps PreviewSettings) error {
	raw, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE projects SET previews=$2, updated_at=now() WHERE id=$1`, projectID, raw)
	return err
}

const previewCols = `p.id,p.repo,p.number,p.title,p.url,p.author,p.head_ref,p.head_sha,p.base_ref,p.state,p.environment_id,p.comment_id,
	p.comment_body,p.updated_at,p.approved_sha,coalesce(nullif(u.name, ''), u.email, '')`

func (s *Store) listPreviews(ctx context.Context, projectID uuid.UUID) ([]Preview, error) {
	rows, err := s.db.Query(ctx, `SELECT `+previewCols+` FROM previews p LEFT JOIN users u ON u.id = p.approved_by
		WHERE p.project_id=$1 ORDER BY p.number`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Preview, error) {
		var p Preview
		return p, r.Scan(&p.ID, &p.Repo, &p.Number, &p.Title, &p.URL, &p.Author, &p.HeadRef, &p.HeadSHA, &p.BaseRef,
			&p.State, &p.EnvironmentID, &p.commentID, &p.commentBody, &p.UpdatedAt, &p.ApprovedSHA, &p.ApprovedBy)
	})
}

func (s *Store) savePreview(ctx context.Context, projectID uuid.UUID, p *Preview) error {
	if p.ID == uuid.Nil {
		p.ID = ids.New()
	}
	_, err := s.db.Exec(ctx, `INSERT INTO previews (id,project_id,repo,number,title,url,author,head_ref,head_sha,base_ref,state,environment_id,comment_id,comment_body)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		ON CONFLICT (project_id,repo,number) DO UPDATE SET title=$5, url=$6, author=$7, head_ref=$8, head_sha=$9, base_ref=$10,
			state=$11, environment_id=$12, comment_id=$13, comment_body=$14, updated_at=now()`,
		p.ID, projectID, p.Repo, p.Number, p.Title, p.URL, p.Author, p.HeadRef, p.HeadSHA, p.BaseRef, p.State, p.EnvironmentID, p.commentID, p.commentBody)
	return err
}

// previewMu keeps one reconciliation at a time: two must never create the same preview.
var previewMu sync.Mutex

// previewBase is the environment previews copy: the one the settings name, else production,
// else the project's first. Never a preview itself.
func (s *Server) previewBase(ctx context.Context, projectID uuid.UUID, ps PreviewSettings) (Environment, error) {
	envs, err := s.store.ListEnvironments(ctx, projectID)
	if err != nil {
		return Environment{}, err
	}
	var first *Environment
	for i, e := range envs {
		if e.Preview != nil {
			continue
		}
		if ps.BaseEnvironmentID != nil && e.ID == *ps.BaseEnvironmentID {
			return e, nil
		}
		if first == nil {
			first = &envs[i]
		}
	}
	for _, e := range envs {
		if e.Preview == nil && e.Slug == "production" {
			return e, nil
		}
	}
	if first == nil {
		return Environment{}, errors.New("the project has no environment to copy")
	}
	return *first, nil
}

// previewSource is a repository the base environment's services build, as a service names it,
// with the branches they follow ("" is the repository's default branch).
type previewSource struct {
	source   string
	branches map[string]bool
}

// previewSources are the repositories the base environment's services build, by repoKey in lower
// case.
func (s *Server) previewSources(ctx context.Context, projectID, baseID uuid.UUID) (map[string]*previewSource, error) {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string]*previewSource{}
	for _, sv := range svcs {
		inst, err := s.store.GetInstance(ctx, sv.ID, baseID)
		if err != nil || inst.Config.Source.Type != model.SourceRepo {
			continue
		}
		key, ok := repoKey(inst.Config.Source.Repo)
		if !ok {
			continue
		}
		key = strings.ToLower(key)
		if out[key] == nil {
			out[key] = &previewSource{source: inst.Config.Source.Repo, branches: map[string]bool{}}
		}
		out[key].branches[inst.Config.Source.Branch] = true
	}
	return out, nil
}

// reconcilePreviews brings a project's previews in step with its repositories' open pull requests:
// new ones get an environment (up to the limit), closed ones lose theirs. A repository whose pull
// requests could not be read changes nothing. anonymous allows reading without a token.
func (s *Server) reconcilePreviews(ctx context.Context, projectID uuid.UUID, anonymous bool) error {
	previewMu.Lock()
	defer previewMu.Unlock()
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	ps, err := s.store.previewSettings(ctx, projectID)
	if err != nil {
		return err
	}
	existing, err := s.store.listPreviews(ctx, projectID)
	if err != nil {
		return err
	}
	key := func(repo string, n int) string { return fmt.Sprintf("%s#%d", strings.ToLower(repo), n) }
	rows := map[string]*Preview{}
	for i := range existing {
		rows[key(existing[i].Repo, existing[i].Number)] = &existing[i]
	}
	if !ps.Enabled {
		for _, row := range existing {
			s.removePreview(ctx, p, row, "Previews were turned off for this project.")
		}
		return nil
	}
	base, err := s.previewBase(ctx, projectID, ps)
	if err != nil {
		return err
	}
	sources, err := s.previewSources(ctx, projectID, base.ID)
	if err != nil {
		return err
	}

	type openChange struct {
		repo string // repoKey, as a new preview stores it
		cr   changeRequest
		host gitHost
	}
	listed := map[string]gitHost{} // repositories whose change requests were read, with their host
	var open []openChange
	ws := s.workspaceOfProject(ctx, projectID)
	for k, src := range sources {
		host, err := s.hostOf(ctx, ws, src.source, anonymous)
		if err != nil {
			continue // no token this round, or a host Servera does not read
		}
		crs, err := host.openChanges(ctx)
		if err != nil {
			s.log.Warn("previews: list change requests", "repo", k, "err", err)
			continue
		}
		listed[k] = host
		repo, _ := repoKey(src.source)
		for _, cr := range crs {
			if src.branches[cr.BaseRef] || (src.branches[""] && cr.BaseRef == cr.DefaultBranch) {
				open = append(open, openChange{repo: repo, cr: cr, host: host})
			}
		}
	}
	sort.Slice(open, func(i, j int) bool {
		if open[i].repo != open[j].repo {
			return open[i].repo < open[j].repo
		}
		return open[i].cr.Number < open[j].cr.Number
	})

	// Closed (or no longer aimed at a branch the project builds): the preview goes.
	still := map[string]bool{}
	for _, o := range open {
		still[key(o.repo, o.cr.Number)] = true
	}
	for k, row := range rows {
		if host := listed[strings.ToLower(row.Repo)]; host != nil && !still[k] {
			s.removePreview(ctx, p, *row, "The "+host.changeName()+" was closed: its preview was deleted.")
			delete(rows, k)
		}
	}

	active := 0
	for _, row := range rows {
		if row.State == "active" {
			active++
		}
	}
	for _, o := range open {
		pr := o.cr
		k := key(o.repo, pr.Number)
		row := rows[k]
		if row == nil {
			// A row keeps the repository as first written (GitHub's casing before ADR 0045): it is
			// part of the row's unique key.
			row = &Preview{Repo: o.repo, Number: pr.Number}
			rows[k] = row
		}
		headMoved := row.HeadRef != "" && row.HeadRef != pr.HeadRef
		row.Title, row.URL, row.Author, row.HeadRef, row.HeadSHA, row.BaseRef = pr.Title, pr.URL, pr.Author, pr.HeadRef, pr.HeadSHA, pr.BaseRef
		switch {
		case row.State == "dismissed":
		case pr.Fork && row.EnvironmentID != nil:
			// A fork's preview runs the commit approved; a newer one waits for approval (ADR 0059).
			row.State = "active"
			if pr.HeadSHA != row.ApprovedSHA {
				row.State = "approval"
			}
		case pr.Fork && (row.ApprovedSHA == "" || row.ApprovedSHA != pr.HeadSHA):
			row.State = "fork"
		case pr.Fork && active < ps.limit():
			envID, err := s.createPreview(ctx, p, base, row.Repo, pr, &forkPin{ref: o.host.changeRef(pr.Number), sha: row.ApprovedSHA}, nil)
			if err != nil {
				s.log.Warn("previews: create", "repo", row.Repo, "number", pr.Number, "err", err)
				row.State = "waiting"
				break
			}
			row.State, row.EnvironmentID = "active", &envID
			active++
		case pr.Fork:
			row.State = "waiting"
		case row.State == "active" && row.EnvironmentID != nil:
			if headMoved {
				s.followBranch(ctx, projectID, *row.EnvironmentID, row.Repo, pr)
			}
		case active < ps.limit():
			envID, err := s.createPreview(ctx, p, base, row.Repo, pr, nil, ps.Seeds)
			if err != nil {
				s.log.Warn("previews: create", "repo", row.Repo, "number", pr.Number, "err", err)
				row.State = "waiting"
				break
			}
			row.State, row.EnvironmentID = "active", &envID
			active++
		default:
			row.State = "waiting"
		}
		if err := s.store.savePreview(ctx, projectID, row); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if (row.State == "active" || row.State == "approval") && row.EnvironmentID != nil {
			s.updatePreviewComment(ctx, p, row)
		}
	}
	return nil
}

// sameBranch says whether a service following branch (empty: the default) builds base.
func sameBranch(branch, base, defaultBranch string) bool {
	return branch == base || branch == "" && base == defaultBranch
}

// forkPin is how a fork's approved pull request is built: from the base repository's ref for the
// change request, at exactly the approved commit, never following later pushes (ADR 0059).
type forkPin struct{ ref, sha string }

// createPreview makes a change request's environment: a copy of base whose services built from the
// change request's repository follow its branch (or, for a fork, build its approved commit), with
// empty databases under new passwords and a generated domain wherever base has one, and deploys it.
// seeds are the backups its databases start from (ADR 0087); a fork's preview (pin) never uses them.
func (s *Server) createPreview(ctx context.Context, p Project, base Environment, repo string, pr changeRequest, pin *forkPin, seeds []PreviewSeed) (uuid.UUID, error) {
	env, err := s.store.CreateEnvironment(ctx, p.ID, fmt.Sprintf("pr-%d", pr.Number), &base.ID)
	if err != nil {
		return uuid.Nil, err
	}
	svcs, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return env.ID, err
	}
	var deploy []Service
	pinned := map[uuid.UUID]bool{}
	for _, sv := range svcs {
		inst, err := s.store.GetInstance(ctx, sv.ID, env.ID)
		if err != nil {
			continue // a standby: it belongs to its environment only
		}
		cfg := inst.Config
		if cfg.Source.Type == model.SourceRepo {
			if sameRepo(cfg.Source.Repo, repo) && sameBranch(cfg.Source.Branch, pr.BaseRef, pr.DefaultBranch) {
				cfg.Source.Branch, cfg.Source.AutoDeploy = pr.HeadRef, true
				if pin != nil {
					// Pushes to a fork deploy nothing: each commit is approved first.
					cfg.Source.Branch, cfg.Source.AutoDeploy = pin.ref, false
					pinned[sv.ID] = true
				}
				if err := s.store.UpdateInstanceConfig(ctx, sv.ID, env.ID, cfg); err != nil {
					return env.ID, err
				}
			}
		}
		if engineOf(sv.Template) == "postgres" && cfg.Backup.PITR == nil {
			// A preview's database is thrown away with its pull request: no point-in-time
			// recovery unless someone turns it on there (ADR 0047).
			off := false
			cfg.Backup.PITR = &off
			if err := s.store.UpdateInstanceConfig(ctx, sv.ID, env.ID, cfg); err != nil {
				return env.ID, err
			}
		}
		if key := passwordVariable(engineOf(sv.Template)); key != "" {
			if err := s.store.UpsertVariables(ctx, p.ID, env.ID, &sv.ID, map[string]string{key: password(32)}, nil); err != nil {
				return env.ID, err
			}
		}
		if s.cfg.BaseDomain != "" {
			if ds, _ := s.store.ListDomains(ctx, sv.ID, base.ID); len(ds) > 0 {
				if _, err := s.store.CreateDomain(ctx, sv.ID, env.ID, s.importedHost(p, env, false, sv), "generated", nil); err != nil {
					s.log.Warn("previews: generated domain", "service", sv.Name, "err", err)
				}
			}
		}
		// What runs in the base environment runs in the preview; a service never deployed there
		// (no source yet) stays as it is.
		if _, err := s.store.ActiveDeployment(ctx, sv.ID, base.ID); err == nil || sv.Kind == "bucket" {
			deploy = append(deploy, sv)
		}
	}
	now, later := deploy, []Service(nil)
	var states []SeedState
	if pin == nil && len(seeds) > 0 {
		states = s.seedStates(ctx, seeds, deploy, base.ID)
		seeded := map[uuid.UUID]bool{}
		for _, st := range states {
			seeded[st.ServiceID] = true
		}
		now, later = splitForSeeds(deploy, seeded)
		s.placeSeeds(ctx, env.ID, states)
	}
	if len(states) > 0 {
		run := SeedRun{EnvironmentID: env.ID, ProjectID: p.ID, Databases: states, HeldAutoDeploy: s.holdAutoDeploy(ctx, env.ID, later)}
		for _, sv := range later {
			run.Apps = append(run.Apps, sv.ID)
		}
		if err := s.store.createSeedRun(ctx, run); err != nil {
			// The apps must never wait for seeds nobody restores: they deploy with empty databases.
			s.log.Warn("previews: seeds", "environment", env.ID, "err", err)
			for _, id := range run.HeldAutoDeploy {
				if inst, err := s.store.GetInstance(ctx, id, env.ID); err == nil {
					cfg := inst.Config
					cfg.Source.AutoDeploy = true
					_ = s.store.UpdateInstanceConfig(ctx, id, env.ID, cfg)
				}
			}
			now, later = deploy, nil
		} else {
			defer func() { go s.runSeeds(context.Background(), env.ID) }()
		}
	}
	for _, sv := range now {
		var err error
		if pinned[sv.ID] {
			_, err = s.enqueueCommit(ctx, sv.ID, env.ID, "create", nil, pin.sha)
		} else {
			_, err = s.enqueueDeployment(ctx, sv.ID, env.ID, "create", nil)
		}
		if err != nil {
			s.log.Warn("previews: deploy", "service", sv.Name, "err", err)
		}
	}
	s.store.Audit(ctx, nil, &p.ID, "system", "preview.create", "environment", &env.ID,
		map[string]any{"repo": repo, "number": pr.Number, "branch": pr.HeadRef})
	s.hub.PushAll(ctx)
	return env.ID, nil
}

// followBranch points a preview's services at a change request's new head branch (its author
// renamed it) and deploys them.
func (s *Server) followBranch(ctx context.Context, projectID, envID uuid.UUID, repo string, pr changeRequest) {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return
	}
	for _, sv := range svcs {
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if err != nil || inst.Config.Source.Type != model.SourceRepo || !inst.Config.Source.AutoDeploy {
			continue
		}
		if !sameRepo(inst.Config.Source.Repo, repo) {
			continue
		}
		cfg := inst.Config
		cfg.Source.Branch = pr.HeadRef
		if s.store.UpdateInstanceConfig(ctx, sv.ID, envID, cfg) == nil {
			_, _ = s.enqueueDeployment(ctx, sv.ID, envID, "redeploy", nil)
		}
	}
}

// removePreview deletes a preview's environment (no final backup: it held a pull request's test
// data) and forgets the pull request, saying why on its comment.
func (s *Server) removePreview(ctx context.Context, p Project, row Preview, why string) {
	if row.EnvironmentID != nil {
		s.deactivateGitHubDeployments(ctx, *row.EnvironmentID) // GitHub stops offering their links (ADR 0064)
		if err := s.store.RemoveEnvironment(ctx, *row.EnvironmentID); err != nil {
			s.log.Warn("previews: remove environment", "err", err)
			return
		}
		s.store.Audit(ctx, nil, &p.ID, "system", "preview.delete", "environment", row.EnvironmentID,
			map[string]any{"repo": row.Repo, "number": row.Number})
		s.hub.PushAll(ctx)
		go s.reconcileBuckets(context.Background())
	}
	if row.commentID != nil && *row.commentID > 0 {
		if host, err := s.hostOf(ctx, p.WorkspaceID, row.Repo, false); err == nil {
			s.writePreviewComment(ctx, host, row, "### Servera preview\n\n"+why)
		}
	}
	_, _ = s.store.db.Exec(ctx, `DELETE FROM previews WHERE id=$1`, row.ID)
}

// ---- the pull request comment ------------------------------------------------------------------

// previewCommentBody lists a preview's services with their links and how their deployments are.
func (s *Server) previewCommentBody(ctx context.Context, p Project, row *Preview, change string) string {
	envID := *row.EnvironmentID
	svcs, _ := s.store.ListServices(ctx, p.ID)
	latest, _ := s.store.LatestDeployments(ctx, envID)
	status := map[uuid.UUID]DeploymentStatus{}
	for _, d := range latest {
		status[d.ServiceID] = d.Status
	}
	var b strings.Builder
	sha := row.HeadSHA
	if row.ApprovedSHA != "" {
		sha = row.ApprovedSHA // a fork's preview runs the commit approved (ADR 0059)
	}
	if len(sha) > 7 {
		sha = sha[:7]
	}
	fmt.Fprintf(&b, "### Servera preview\n\n`pr-%d` of **%s**, running `%s` at `%s`.\n\n| Service | Link | Status |\n| --- | --- | --- |\n",
		row.Number, p.Name, row.HeadRef, sha)
	for _, sv := range svcs {
		st, ok := status[sv.ID]
		if !ok {
			continue
		}
		link := ""
		if ds, _ := s.store.ListDomains(ctx, sv.ID, envID); len(ds) > 0 {
			scheme := "https"
			if s.tlsMode(ds[0].Hostname) == "none" {
				scheme = "http"
			}
			link = fmt.Sprintf("[%s](%s://%s)", ds[0].Hostname, scheme, ds[0].Hostname)
		}
		word := map[DeploymentStatus]string{StatusActive: "✅ Live", StatusQueued: "⏳ Queued", StatusBuilding: "⏳ Building",
			StatusDeploying: "⏳ Starting", StatusFailed: "❌ Failed", StatusCrashed: "❌ Crashed", StatusCancelled: "Cancelled"}[st]
		if word == "" {
			word = string(st)
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", sv.Name, link, word)
	}
	if r, err := s.store.seedRun(ctx, envID); err == nil && len(r.Databases) > 0 {
		baseName := "the base environment"
		if ps, err := s.store.previewSettings(ctx, p.ID); err == nil {
			if base, err := s.previewBase(ctx, p.ID, ps); err == nil {
				baseName = base.Name
			}
		}
		b.WriteString("\n" + seedLines(r.Databases, baseName))
	}
	if row.State == "approval" {
		fmt.Fprintf(&b, "\nNewer commits of this %s come from a fork: they run once a maintainer of the project approves them in Servera.\n", change)
	}
	fmt.Fprintf(&b, "\n[Open in Servera](%s/projects/%s?env=%s) · The preview's databases start empty unless the project starts them from a backup, and it is deleted when the %s is closed.\n",
		s.publicURL(), p.ID, envID, change)
	return b.String()
}

// updatePreviewComment keeps one comment on the change request current. On GitHub it needs the
// App's "Pull requests: write" permission; on every host, an installation the host's readers can
// reach (its links must open). Without them the commit statuses carry the links.
func (s *Server) updatePreviewComment(ctx context.Context, p Project, row *Preview) {
	if row.commentID != nil && *row.commentID < 0 {
		return
	}
	host, err := s.hostOf(ctx, p.WorkspaceID, row.Repo, false)
	if err != nil || !host.linksOpen() {
		return
	}
	body := s.previewCommentBody(ctx, p, row, host.changeName())
	if body == row.commentBody {
		return
	}
	id := s.writePreviewComment(ctx, host, *row, body)
	if id == 0 {
		return
	}
	row.commentID, row.commentBody = &id, body
	_ = s.store.savePreview(ctx, p.ID, row)
}

// writePreviewComment posts or edits the comment; it answers the comment's id, -1 when the host
// refuses comments (it is not asked again), 0 on another error.
func (s *Server) writePreviewComment(ctx context.Context, host gitHost, row Preview, body string) int64 {
	var id int64
	if row.commentID != nil {
		id = *row.commentID
	}
	return host.writeComment(ctx, row.Number, id, body)
}

// ---- running it ---------------------------------------------------------------------------------

// previewInterval is how often previews are reconciled; without a token, every fifth time.
const previewInterval = time.Minute

func (s *Server) runPreviews(ctx context.Context) {
	t := time.NewTicker(previewInterval)
	defer t.Stop()
	for tick := 1; ; tick++ {
		anonymous := tick%5 == 0
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.previewKick:
			anonymous = true
		}
		rows, err := s.store.db.Query(ctx, `SELECT id FROM projects WHERE deleted_at IS NULL AND (previews->>'enabled')::boolean`)
		if err != nil {
			continue
		}
		projects, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		s.resumeSeeds(ctx)
		for _, id := range projects {
			if err := s.reconcilePreviews(ctx, id, anonymous); err != nil {
				s.log.Warn("previews", "project", id, "err", err)
			}
		}
	}
}

// kickPreviews reconciles at once (a pull_request webhook).
func (s *Server) kickPreviews() {
	select {
	case s.previewKick <- struct{}{}:
	default:
	}
}

// ---- API ----------------------------------------------------------------------------------------

type previewsOut struct {
	Settings PreviewSettings `json:"settings"`
	Base     *Environment    `json:"base,omitempty"`
	Previews []Preview       `json:"previews" nullable:"false"`
	// Repos are the repositories the base environment builds: their change requests get previews.
	Repos []string `json:"repos" nullable:"false"`
	// Apps are the base environment's app services and where they come from, so the dashboard can
	// point at the one to connect to a repository when none is.
	Apps []PreviewApp `json:"apps" nullable:"false"`
	// GitHub says how pull requests are found: by webhook, or by polling (with a token or without).
	GitHub previewGitHub `json:"github"`
	// Unread are the repositories Servera cannot list change requests of: a host no connection
	// given to the workspace reaches (ADR 0045). GitHub.Token is also true when a connection reads
	// one of Repos.
	Unread []string `json:"unread" nullable:"false"`
	// Databases are the base environment's databases, with the backup each starts previews from.
	Databases []PreviewDatabase `json:"databases" nullable:"false"`
}

type previewGitHub struct {
	App      bool `json:"app"`
	Webhooks bool `json:"webhooks"`
	Token    bool `json:"token"`
}

type putPreviewsRequest struct {
	projectParams
	PreviewSettings
}

// PreviewApp is an app service of the base environment and its source.
type PreviewApp struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Source string    `json:"source" enum:"repo,image,"` // empty when no source is configured
	Repo   string    `json:"repo,omitempty"`
}

func (s *Server) previewsOf(ctx context.Context, projectID uuid.UUID) (previewsOut, error) {
	var out previewsOut
	ps, err := s.store.previewSettings(ctx, projectID)
	if err != nil {
		return out, err
	}
	out.Settings = ps
	if out.Settings.Limit == 0 {
		out.Settings.Limit = defaultPreviewLimit
	}
	if out.Previews, err = s.store.listPreviews(ctx, projectID); err != nil {
		return out, err
	}
	for i := range out.Previews {
		if id := out.Previews[i].EnvironmentID; id != nil {
			if r, err := s.store.seedRun(ctx, *id); err == nil {
				out.Previews[i].Seeds = r.Databases
			}
		}
	}
	out.Repos, out.Apps, out.Unread, out.Databases = []string{}, []PreviewApp{}, []string{}, []PreviewDatabase{}
	if base, err := s.previewBase(ctx, projectID, ps); err == nil {
		out.Base = &base
		seeds := map[uuid.UUID]uuid.UUID{}
		for _, sd := range ps.Seeds {
			seeds[sd.ServiceID] = sd.BackupID
		}
		if svcs, err := s.store.ListServices(ctx, projectID); err == nil {
			for _, sv := range svcs {
				if sv.Kind == "database" && sv.StandbyOf == nil {
					if !dbengine.Of(sv.Template).Restore {
						continue // its backups cannot be restored: nothing to choose
					}
					if _, err := s.store.GetInstance(ctx, sv.ID, base.ID); err != nil {
						continue
					}
					db := PreviewDatabase{ID: sv.ID, Name: sv.Name, Engine: engineOf(sv.Template)}
					if id, ok := seeds[sv.ID]; ok {
						db.Seed = &PreviewSeedChoice{BackupID: id, Missing: true}
						if b, err := s.store.GetBackup(ctx, id); err == nil {
							db.Seed.CreatedAt, db.Seed.SizeBytes, db.Seed.Missing = b.CreatedAt, b.SizeBytes, false
						}
					}
					out.Databases = append(out.Databases, db)
					continue
				}
				if sv.Kind != "app" || sv.StandbyOf != nil {
					continue
				}
				inst, err := s.store.GetInstance(ctx, sv.ID, base.ID)
				if err != nil {
					continue // not in the base environment
				}
				out.Apps = append(out.Apps, PreviewApp{ID: sv.ID, Name: sv.Name, Source: string(inst.Config.Source.Type), Repo: inst.Config.Source.Repo})
			}
		}
		if sources, err := s.previewSources(ctx, projectID, base.ID); err == nil {
			ws := s.workspaceOfProject(ctx, projectID)
			for _, src := range sources {
				repo, _ := repoKey(src.source)
				out.Repos = append(out.Repos, repo)
				switch _, err := s.hostOf(ctx, ws, src.source, false); {
				case err == nil:
					out.GitHub.Token = true
				case errors.Is(err, errNoHost):
					out.Unread = append(out.Unread, repo)
				}
			}
			sort.Strings(out.Repos)
			sort.Strings(out.Unread)
		}
	}
	a, _ := s.github.app(ctx)
	out.GitHub.App = a != nil
	out.GitHub.Webhooks = a != nil && s.reachableFromInternet()
	return out, nil
}

// GET /projects/{id}/previews
func (s *Server) getPreviews(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.previewsOf(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PUT /projects/{id}/previews {enabled, baseEnvironmentId, limit}: change the settings and
// reconcile at once (turning previews off deletes the open ones).
func (s *Server) putPreviews(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in putPreviewsRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Limit < 0 || in.Limit > maxPreviewLimit {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("the limit is 1 to %d previews", maxPreviewLimit))
		return
	}
	if in.SleepMinutes < -1 || in.SleepMinutes > 1440 {
		writeError(w, http.StatusUnprocessableEntity, "sleepMinutes is -1 (never) or up to 1440")
		return
	}
	if in.BaseEnvironmentID != nil {
		envs, _ := s.store.ListEnvironments(r.Context(), p.ID)
		found := false
		for _, e := range envs {
			found = found || e.ID == *in.BaseEnvironmentID && e.Preview == nil
		}
		if !found {
			writeError(w, http.StatusUnprocessableEntity, "the base environment must be one of the project's, not a preview")
			return
		}
	}
	before, err := s.store.previewSettings(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(in.Seeds) > 0 {
		base, err := s.previewBase(r.Context(), p.ID, in.PreviewSettings)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		oldBase, _ := s.previewBase(r.Context(), p.ID, before)
		seen := map[uuid.UUID]bool{}
		for _, sd := range in.Seeds {
			if seen[sd.ServiceID] {
				writeError(w, http.StatusUnprocessableEntity, "one backup per database")
				return
			}
			seen[sd.ServiceID] = true
		}
		if err := s.checkSeeds(r.Context(), p.ID, base.ID, seedsToCheck(before.Seeds, in.Seeds, oldBase.ID != base.ID)); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	if err := s.store.setPreviewSettings(r.Context(), p.ID, in.PreviewSettings); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "previews.update", "project", &p.ID, in.PreviewSettings)
	s.auditSeeds(r, p.ID, before.Seeds, in.Seeds)
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := s.reconcilePreviews(ctx, p.ID, true); err != nil {
		s.log.Warn("previews", "project", p.ID, "err", err)
	}
	out, err := s.previewsOf(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /projects/{id}/previews/sync: look at the pull requests now.
func (s *Server) syncPreviews(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := s.reconcilePreviews(ctx, p.ID, true); err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.previewsOf(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- approving a fork's pull request (ADR 0059) -------------------------------------------------

type approvePreviewRequest struct {
	projectParams
	PreviewID uuid.UUID `path:"previewID" json:"-"`
	// SHA is the commit the person looked at: the approval holds only while it is the pull
	// request's head, so nothing pushed after they looked runs on it.
	SHA string `json:"sha" description:"The head commit being approved, as the preview list shows it."`
}

// approvePreview lets a fork's pull request run, at exactly the commit shown: its preview is made
// (or, already running, deploys that commit). A later push waits for another approval.
func (s *Server) approvePreview(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in approvePreviewRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	id, err := uuidParam(r, "previewID")
	if err != nil {
		s.fail(w, err)
		return
	}
	previewMu.Lock()
	rows, err := s.store.listPreviews(r.Context(), p.ID)
	if err != nil {
		previewMu.Unlock()
		s.fail(w, err)
		return
	}
	var row *Preview
	for i := range rows {
		if rows[i].ID == id {
			row = &rows[i]
		}
	}
	switch {
	case row == nil:
		previewMu.Unlock()
		s.fail(w, ErrNotFound)
		return
	case row.State != "fork" && row.State != "approval":
		previewMu.Unlock()
		s.fail(w, validationError{errors.New("only a pull request from a fork waits for approval")})
		return
	case in.SHA == "" || in.SHA != row.HeadSHA:
		previewMu.Unlock()
		s.fail(w, conflictError{errors.New("the pull request has new commits since this list was loaded: look at them, then approve again")})
		return
	}
	uid := principal(r.Context()).UserID
	if _, err := s.store.db.Exec(r.Context(), `UPDATE previews SET approved_sha=$2, approved_by=$3, approved_at=now() WHERE id=$1`, row.ID, in.SHA, uid); err != nil {
		previewMu.Unlock()
		s.fail(w, err)
		return
	}
	// Already running: its pinned services build the approved commit now.
	if row.EnvironmentID != nil {
		svcs, _ := s.store.ListServices(r.Context(), p.ID)
		for _, sv := range svcs {
			inst, err := s.store.GetInstance(r.Context(), sv.ID, *row.EnvironmentID)
			if err != nil || inst.Config.Source.Type != model.SourceRepo || !strings.HasPrefix(inst.Config.Source.Branch, "refs/") || !sameRepo(inst.Config.Source.Repo, row.Repo) {
				continue
			}
			if _, err := s.enqueueCommit(r.Context(), sv.ID, *row.EnvironmentID, "redeploy", &uid, in.SHA); err != nil {
				s.log.Warn("previews: deploy approved commit", "service", sv.Name, "err", err)
			}
		}
		_, _ = s.store.db.Exec(r.Context(), `UPDATE previews SET state='active', updated_at=now() WHERE id=$1`, row.ID)
	}
	previewMu.Unlock()
	s.audit(r, &p.ID, "preview.approve", "project", &p.ID, map[string]any{"repo": row.Repo, "number": row.Number, "sha": in.SHA, "author": row.Author})
	if row.EnvironmentID == nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		if err := s.reconcilePreviews(ctx, p.ID, true); err != nil {
			s.fail(w, err)
			return
		}
	}
	out, err := s.previewsOf(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// isChangeRef says a branch is a change request's ref, as a fork's preview builds (ADR 0059).
func isChangeRef(branch string) bool {
	return strings.HasPrefix(branch, "refs/pull/") || strings.HasPrefix(branch, "refs/merge-requests/")
}

// ApprovedCommit is the approved commit of the fork's pull request whose preview envID is.
func (s *Store) ApprovedCommit(ctx context.Context, envID uuid.UUID) (string, error) {
	var sha string
	err := s.db.QueryRow(ctx, `SELECT approved_sha FROM previews WHERE environment_id=$1`, envID).Scan(&sha)
	return sha, mapErr(err)
}

// enqueueCommit deploys one commit of a service's repository, without following its branch.
func (s *Server) enqueueCommit(ctx context.Context, serviceID, envID uuid.UUID, trigger string, by *uuid.UUID, sha string) (Deployment, error) {
	inst, err := s.store.GetInstance(ctx, serviceID, envID)
	if err != nil {
		return Deployment{}, err
	}
	if inst.Config.Source.Type != model.SourceRepo {
		return Deployment{}, validationError{errors.New("the service is not built from a repository")}
	}
	d := Deployment{ServiceID: serviceID, EnvironmentID: envID, Trigger: trigger, TriggeredBy: by, Config: inst.Config, NodeID: inst.NodeID,
		Source: DeploymentSource{Repo: inst.Config.Source.Repo, Branch: inst.Config.Source.Branch, Commit: sha}}
	if err := s.store.CreateDeployment(ctx, &d); err != nil {
		return d, err
	}
	s.deployer.kick()
	return d, nil
}
