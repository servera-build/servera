package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/words"
)

// Recovery from a lost node (ADR 0031). A node whose agent has been disconnected for longer than
// nodeUnrouteAfter stops receiving traffic (the planner skips its replicas); one disconnected for
// NodeLostAfter is lost, and every stateless service that ran on it runs again on the nodes that
// are left, with the same image and settings. Services with a volume stay: their data is there.

type recovery struct {
	mu sync.Mutex
	// unrouted are the nodes whose replicas left the routing tables in this disconnection.
	unrouted map[uuid.UUID]bool
	// offlineRouted are the nodes gone long enough that their services' domains answer that the
	// server is offline (routeOfflineAfter), pushed once in this disconnection.
	offlineRouted map[uuid.UUID]bool
	// tried are the services already handled for a lost node in this disconnection: one attempt
	// each, so a recovery that fails does not create a deployment every tick.
	tried map[uuid.UUID]map[[2]uuid.UUID]bool
	// report is what has been done for a lost node in this disconnection, all of it: the alert
	// says everything, not only what the latest pass found.
	report map[uuid.UUID]*lostReport
}

type lostReport struct{ moved, stuck, failed []string }

func (s *Server) runRecovery(ctx context.Context) {
	if s.cfg.NodeLostAfter <= 0 {
		return
	}
	rc := &recovery{unrouted: map[uuid.UUID]bool{}, offlineRouted: map[uuid.UUID]bool{}, tried: map[uuid.UUID]map[[2]uuid.UUID]bool{}, report: map[uuid.UUID]*lostReport{}}
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.checkNodes(ctx, rc)
	}
}

func (s *Server) checkNodes(ctx context.Context, rc *recovery) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return
	}
	for _, n := range nodes {
		off := s.hub.OfflineFor(n.ID)
		routable := s.hub.Routable(n.ID)
		rc.mu.Lock()
		if routable {
			delete(rc.unrouted, n.ID)
		}
		if off == 0 {
			delete(rc.offlineRouted, n.ID)
		}
		if off == 0 && routable {
			delete(rc.tried, n.ID)
			delete(rc.report, n.ID)
			rc.mu.Unlock()
			// Whether the node was lost is the alert's stored state, not this process's memory: a
			// control plane restarted while a node was away must still close the alert when it
			// returns (setPlatformAlert does nothing when the alert is not raised).
			back := fmt.Sprintf("%s answers again. The services that moved away stay where they run now; it removed its old copies of them.", n.Name)
			if !n.Public {
				back = fmt.Sprintf("%s answers again, and the services on it run again.", n.Name) // nothing moved off it (ADR 0085)
			}
			s.setPlatformAlert(ctx, "node:"+n.ID.String()+":lost", false, EventNodeOnline, back, &n)
			continue
		}
		unroute := !routable && !rc.unrouted[n.ID]
		if unroute {
			rc.unrouted[n.ID] = true
		}
		rc.mu.Unlock()
		if unroute {
			// Its replicas leave every node's routing tables where replicas elsewhere take the traffic.
			s.log.Warn("node silent: its replicas no longer receive traffic where others can take it", "node", n.Name, "offline", off.Round(time.Second))
			s.hub.PushAll(ctx)
		}
		if off == 0 {
			continue // silent but connected: not lost until its connection is dropped
		}
		rc.mu.Lock()
		offline := off >= routeOfflineAfter && !rc.offlineRouted[n.ID]
		if offline {
			rc.offlineRouted[n.ID] = true
		}
		rc.mu.Unlock()
		if offline {
			// Domains served only from it answer at once that its server is offline.
			s.hub.PushAll(ctx)
		}
		if off < s.cfg.NodeLostAfter || time.Since(s.hub.started) < s.cfg.NodeLostAfter || n.Status == "disabled" || s.nodeUpgrading(n.Name) || s.unheardSinceMove(n) {
			continue
		}
		s.recoverNode(ctx, rc, n)
	}
}

// nodeUpgrading reports whether Settings → Updates is upgrading this node's agent right now.
func (s *Server) nodeUpgrading(name string) bool {
	s.nodeUp.mu.Lock()
	defer s.nodeUp.mu.Unlock()
	return s.nodeUp.running && s.nodeUp.current == name
}

// recoverNode runs the stateless services of a lost node on the nodes that are left.
func (s *Server) recoverNode(ctx context.Context, rc *recovery, lost Node) {
	deps, err := s.store.DeploymentsByStatus(ctx, "active", "crashed")
	if err != nil {
		return
	}
	if !lost.Public {
		s.awaitNode(ctx, rc, lost, deps)
		return
	}
	rc.mu.Lock()
	tried := rc.tried[lost.ID]
	first := tried == nil
	if tried == nil {
		tried = map[[2]uuid.UUID]bool{}
		rc.tried[lost.ID] = tried
	}
	rc.mu.Unlock()

	var moved, stuck, failed []string
	for _, d := range deps {
		key := [2]uuid.UUID{d.ServiceID, d.EnvironmentID}
		if d.NodeID == nil || !slices.Contains(d.Nodes(), lost.ID) {
			continue
		}
		rc.mu.Lock()
		done := tried[key]
		tried[key] = true
		rc.mu.Unlock()
		if done {
			continue
		}
		sv, err := s.store.GetService(ctx, d.ServiceID)
		if err != nil || sv.Kind == "bucket" {
			continue
		}
		label := s.serviceLabel(ctx, sv, d.EnvironmentID)
		if vols, _ := s.store.MountedVolumes(ctx, d); len(vols) > 0 {
			if *d.NodeID == lost.ID {
				stuck = append(stuck, label)
			}
			continue
		}
		if s.newerDeploymentPending(ctx, d) {
			// Someone deployed it meanwhile; that deployment is placed on the nodes that are left. Not tried
			// yet: it may fail, or be lost too.
			rc.mu.Lock()
			delete(tried, key)
			rc.mu.Unlock()
			continue
		}
		target := *d.NodeID
		if target == lost.ID {
			if target, err = s.pickNode(ctx, lost.ID); err != nil {
				failed = append(failed, label+": "+err.Error())
				continue
			}
			if err := s.store.SetInstanceNode(ctx, d.ServiceID, d.EnvironmentID, target); err != nil {
				failed = append(failed, label+": "+err.Error())
				continue
			}
		}
		nd, err := s.runElsewhere(ctx, d, target, nil, "recover")
		if err != nil {
			failed = append(failed, label+": "+err.Error())
			continue
		}
		s.deployer.logf(nd.ID, "build", "%s was lost (disconnected for %s); running this service again on the servers that are left",
			lost.Name, s.cfg.NodeLostAfter)
		where := "the other servers"
		if tn, err := s.store.GetNode(ctx, target); err == nil && target != *d.NodeID {
			where = tn.Name
		}
		moved = append(moved, label+" → "+where)
	}
	if len(moved)+len(stuck)+len(failed) == 0 && !first {
		return
	}
	rc.mu.Lock()
	rep := rc.report[lost.ID]
	if rep == nil {
		rep = &lostReport{}
		rc.report[lost.ID] = rep
	}
	rep.moved, rep.stuck, rep.failed = append(rep.moved, moved...), append(rep.stuck, stuck...), append(rep.failed, failed...)
	moved, stuck, failed = slices.Clone(rep.moved), slices.Clone(rep.stuck), slices.Clone(rep.failed)
	rc.mu.Unlock()
	s.log.Warn("node lost", "node", lost.Name, "moved", len(moved), "with volumes", len(stuck), "failed", len(failed))
	var b strings.Builder
	fmt.Fprintf(&b, "%s does not answer: nothing was heard from it for %s.", lost.Name, words.Duration(s.cfg.NodeLostAfter))
	if len(moved) > 0 {
		fmt.Fprintf(&b, "\nRunning again elsewhere: %s.", strings.Join(moved, ", "))
	}
	if len(stuck) > 0 {
		fmt.Fprintf(&b, "\nStill down, their data is on that server: %s. Bring the server back, or restore their latest backup on another one.", strings.Join(stuck, ", "))
	}
	if len(failed) > 0 {
		fmt.Fprintf(&b, "\nCould not be moved: %s.", strings.Join(failed, "; "))
	}
	if len(moved)+len(stuck)+len(failed) == 0 {
		b.WriteString("\nNo service ran only there.")
	}
	s.setPlatformAlert(ctx, "node:"+lost.ID.String()+":lost", true, EventNodeOffline, b.String(), &lost)
}

// newerDeploymentPending reports whether the service has a deployment newer than d on its way. One whose
// containers are on lost servers is not: it waits for them (ADR 0105), and might for ever.
func (s *Server) newerDeploymentPending(ctx context.Context, d Deployment) bool {
	deps, err := s.store.ListDeployments(ctx, d.ServiceID, d.EnvironmentID, 5)
	if err != nil {
		return false
	}
	for _, x := range deps {
		if x.Status == StatusDeploying && !slices.ContainsFunc(x.Nodes(), func(n uuid.UUID) bool { return s.hub.OfflineFor(n) < s.cfg.NodeLostAfter }) {
			continue
		}
		if x.CreatedAt.After(d.CreatedAt) && slices.Contains(inProgressStatuses(), x.Status) {
			return true
		}
	}
	return false
}

// awaitNode reports a server behind a router that went away (ADR 0085). Nothing moves: what runs
// there was put there for that machine, and a home machine that is off for the night is not lost.
// Its services wait for it; replicas on other servers keep serving.
func (s *Server) awaitNode(ctx context.Context, rc *recovery, lost Node, deps []Deployment) {
	rc.mu.Lock()
	if rc.tried[lost.ID] != nil {
		rc.mu.Unlock()
		return // reported once in this disconnection
	}
	rc.tried[lost.ID] = map[[2]uuid.UUID]bool{}
	rc.mu.Unlock()
	var down []string
	for _, d := range deps {
		if d.NodeID == nil || *d.NodeID != lost.ID {
			continue
		}
		sv, err := s.store.GetService(ctx, d.ServiceID)
		if err != nil || sv.Kind == "bucket" {
			continue
		}
		label := s.serviceLabel(ctx, sv, d.EnvironmentID)
		down = append(down, label)
	}
	s.log.Warn("server without a public address is away", "node", lost.Name, "services", len(down))
	var b strings.Builder
	fmt.Fprintf(&b, "%s does not answer: nothing was heard from it for %s. It has no public address, so nothing moves off it.", lost.Name, words.Duration(s.cfg.NodeLostAfter))
	if len(down) > 0 {
		fmt.Fprintf(&b, "\nDown until it is back: %s.", strings.Join(down, ", "))
	} else {
		b.WriteString("\nNo service ran only there.")
	}
	s.setPlatformAlert(ctx, "node:"+lost.ID.String()+":lost", true, EventNodeOffline, b.String(), &lost)
}

// serviceLabel names a service in an alert about a server: "project / service (environment)",
// since services of different projects often share a name (web, api, postgres).
func (s *Server) serviceLabel(ctx context.Context, sv Service, envID uuid.UUID) string {
	label := sv.Name
	if p, err := s.store.GetProject(ctx, sv.ProjectID); err == nil {
		label = p.Name + " / " + sv.Name
	}
	if env, err := s.store.GetEnvironment(ctx, envID); err == nil {
		label += " (" + env.Name + ")"
	}
	return label
}
