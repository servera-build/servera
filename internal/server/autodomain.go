package server

import (
	"context"
	"time"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// autoDomain gives an app its generated domain when its first deployment in an environment goes
// live and it answers HTTP on its port: a web app, an API or a function is reachable at once, while
// a worker, a cron job or a service that answers nothing stays off the internet. So does one that came
// with a Compose file, a template or a move that gave it no address, whatever it answers: that is how a
// browser or a model server without a sign-in of its own is kept inside. Only the first live deployment
// gets one, so a domain someone removed stays removed, also in the environments made after that
// (mayBeOpen). Previews keep their own domains (ADR 0041).
//
// Without a domain a deployment is live as soon as its container runs, and an app may first prepare its
// database: it is asked for up to autoDomainWait before it counts as one that answers nothing.
func (s *Server) autoDomain(ctx context.Context, dep Deployment) {
	if s.baseDomain() == "" || dep.NodeID == nil {
		return
	}
	sv, err := s.store.GetService(ctx, dep.ServiceID)
	if err != nil || sv.Kind != "app" {
		return
	}
	cfg := dep.Config.Defaults()
	if cfg.Deploy.CronSchedule != "" || cfg.Source.Type == model.SourceCode && cfg.Source.Mode == model.FunctionModeWorker {
		return
	}
	var allowed, earlier, preview bool
	if err := s.store.db.QueryRow(ctx, `SELECT auto_domain FROM service_instances WHERE service_id=$1 AND environment_id=$2`,
		dep.ServiceID, dep.EnvironmentID).Scan(&allowed); err != nil || !allowed {
		return
	}
	_ = s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND live_at IS NOT NULL)`,
		dep.ServiceID, dep.EnvironmentID, dep.ID).Scan(&earlier)
	_ = s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM previews WHERE environment_id=$1)`, dep.EnvironmentID).Scan(&preview)
	if earlier || preview {
		return
	}
	named := func() bool {
		ds, err := s.store.ListDomains(ctx, sv.ID, dep.EnvironmentID)
		return err != nil || len(ds) > 0
	}
	if named() {
		return
	}
	// Any HTTP answer, a 404 included, says it serves HTTP; no answer says it does not.
	vars, _ := s.store.DeploymentEnv(ctx, dep.ID)
	node := *dep.NodeID
	if len(dep.ReplicaNodes) > 0 {
		node = dep.ReplicaNodes[0]
	}
	answers := func() bool {
		ictx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var res protocol.InvokeResult
		return s.hub.RequestOK(ictx, node, protocol.RequestInvoke, protocol.InvokeRequest{
			Container: workloadName(sv.Slug, dep.ID, 0), Network: networkName(dep.EnvironmentID),
			Port: servicePort(cfg.Networking.Port, vars), Method: "GET", Path: "/",
		}, nil, &res) == nil
	}
	for deadline := time.Now().Add(autoDomainWait); !answers(); time.Sleep(autoDomainEvery) {
		if time.Now().After(deadline) {
			return
		}
		if cur, err := s.store.GetDeployment(ctx, dep.ID); err != nil || cur.Status != StatusActive && cur.Status != StatusCrashed {
			return // stopped, or replaced by a newer one
		}
	}
	if named() {
		return // somebody gave it one meanwhile
	}
	p, err := s.store.GetProject(ctx, sv.ProjectID)
	if err != nil {
		return
	}
	env, err := s.store.GetEnvironment(ctx, dep.EnvironmentID)
	if err != nil {
		return
	}
	host := s.generatedHost(ctx, sv, p, env, env.Slug == "production")
	d, err := s.store.CreateDomain(ctx, sv.ID, env.ID, host, "generated", nil)
	if err != nil {
		s.log.Warn("automatic domain", "service", sv.Name, "host", host, "err", err)
		return
	}
	s.store.Audit(ctx, &p.WorkspaceID, nil, "system", "domain.create", "domain", &d.ID, map[string]string{"hostname": host, "automatic": "true"})
	where := "https://" + host
	if s.private() {
		where = s.names().localHost(host) + ", on this computer"
	}
	_ = s.store.AppendLogs(ctx, dep.ID, "deploy", []LogLine{{TS: time.Now(), Stream: "deploy",
		Line: "It answers HTTP, so it has a domain: " + where + " (remove it in Networking to keep it private)"}})
	s.hub.PushAll(ctx)
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer ccancel()
	_, _ = s.checkDomain(cctx, d)
}

const (
	autoDomainWait  = 2 * time.Minute
	autoDomainEvery = 3 * time.Second
)
