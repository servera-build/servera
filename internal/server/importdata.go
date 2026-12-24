package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/protocol"
)

// Copying database data during a Railway import. Railway databases are private unless they
// have a TCP proxy. With the user's consent (copyData), the importer adds one through Railway's
// API, streams the database into Servera over TLS, and removes the proxy again, whatever
// happens. The token lives in memory for the duration of the copy only.

// startImportDataCopy starts the copy of every Postgres, MySQL, MongoDB and Redis database of the move,
// in every environment, and returns their names.
func (s *Server) startImportDataCopy(token string, m *Migration) []string {
	var names []string
	for _, env := range m.Environments {
		for _, ms := range env.Services {
			if ms.Engine == "" {
				continue
			}
			if len(m.Environments) > 1 {
				names = append(names, ms.Name+" ("+env.Name+")")
			} else {
				names = append(names, ms.Name)
			}
			go func(env MigrationEnv, ms MigrationService) {
				ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
				defer cancel()
				_ = s.copyService(ctx, newRailwayClient(token), m.ProjectID, env, ms)
			}(env, ms)
		}
	}
	return names
}

func newRailwayClient(token string) *railwayClient {
	return &railwayClient{token: token, http: &http.Client{Timeout: 60 * time.Second}}
}

// copyService copies one database from Railway and records the copy, and what it verified, with
// the move.
func (s *Server) copyService(ctx context.Context, c *railwayClient, projectID uuid.UUID, env MigrationEnv, ms MigrationService) error {
	record := func(fn func(cp *MigrationCopy)) {
		_, err := s.store.UpdateMigration(context.WithoutCancel(ctx), projectID, func(m *Migration) error {
			if e := m.env(env.EnvironmentID); e != nil {
				fn(e.copy(ms.ServiceID))
			}
			return nil
		})
		if err != nil {
			s.log.Warn("migration: record copy", "service", ms.Name, "err", err)
		}
	}
	record(func(cp *MigrationCopy) {
		*cp = MigrationCopy{ServiceID: ms.ServiceID, State: "running", StartedAt: time.Now().UTC(), Counts: []protocol.ImportCount{}}
	})
	sv, err := s.store.GetService(ctx, ms.ServiceID)
	var counts []protocol.ImportCount
	if err == nil {
		counts, err = s.copyFromRailway(ctx, c, env.RailwayID, ms.RailwayID, sv, env.EnvironmentID, ms.Engine)
		if err != nil {
			s.importLog(ctx, sv, env.EnvironmentID, "✖ Copying data from Railway failed: %v", err)
		}
	}
	if err != nil {
		s.log.Warn("import: data copy failed", "service", ms.Name, "err", err)
	}
	record(func(cp *MigrationCopy) {
		now := time.Now().UTC()
		cp.FinishedAt, cp.State, cp.Counts = &now, "done", counts
		if cp.Counts == nil {
			cp.Counts = []protocol.ImportCount{}
		}
		if err != nil {
			cp.State, cp.Error = "failed", upperFirst(err.Error())
		}
	})
	return err
}

func (s *Server) copyFromRailway(ctx context.Context, c *railwayClient, rwEnvID, rwServiceID string, sv Service, envID uuid.UUID, engine string) ([]protocol.ImportCount, error) {
	port := dbengine.Of(engine).Port
	s.importLog(ctx, sv, envID, "Waiting for %s to run before copying its data from Railway", sv.Name)
	dep, err := s.waitActive(ctx, sv.ID, envID, 15*time.Minute)
	if err != nil {
		return nil, err
	}

	// A proxy that already exists stays; one Servera opens is closed again.
	host, proxyPort, existed, err := c.tcpProxy(ctx, rwEnvID, rwServiceID, port)
	if err != nil {
		return nil, err
	}
	if !existed {
		s.importLog(ctx, sv, envID, "Opening a temporary TCP proxy on Railway")
		if err := c.setTCPProxy(ctx, rwEnvID, rwServiceID, port, true); err != nil {
			return nil, fmt.Errorf("open a TCP proxy on Railway: %w", err)
		}
		defer func() {
			// Removed even when the copy failed or the context ended.
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := c.setTCPProxy(cctx, rwEnvID, rwServiceID, port, false); err != nil {
				s.importLog(cctx, sv, envID, "✖ Could not remove the temporary TCP proxy on Railway: %v. Remove it in Railway → %s → Settings → Networking.", err, sv.Name)
				return
			}
			s.importLog(cctx, sv, envID, "Removed the temporary TCP proxy on Railway")
		}()
		if host, proxyPort, err = c.waitTCPProxy(ctx, rwEnvID, rwServiceID, port); err != nil {
			return nil, err
		}
	}

	denv, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return nil, err
	}
	source := sourceURL(engine, denv, host, proxyPort)
	if source == "" {
		return nil, errors.New("the database's user and password variables are missing")
	}
	if engine == "redis" {
		// Railway's Redis proxy speaks plain TCP, as its own REDIS_PUBLIC_URL does.
		s.importLog(ctx, sv, envID, "Copying data from Railway (by replication, through the proxy)")
	} else {
		s.importLog(ctx, sv, envID, "Copying data from Railway (encrypted connection)")
	}
	start := time.Now()
	res, err := s.copyDatabase(ctx, sv, envID, protocol.ImportDBRequest{SourceURL: source})
	if err != nil {
		return nil, err
	}
	s.importLog(ctx, sv, envID, "✔ Data copied from Railway in %s", time.Since(start).Round(time.Second))
	if line := countsSummary(engine, "Railway", res.Counts); line != "" {
		s.importLog(ctx, sv, envID, "%s", line)
	}
	for _, w := range res.Warnings {
		s.importLog(ctx, sv, envID, "⚠ %s", w)
	}
	if names := s.redeployReferencing(ctx, sv, envID, "data-import"); len(names) > 0 {
		s.importLog(ctx, sv, envID, "Restarting the services that use it: %v", names)
	}
	return res.Counts, nil
}

// countsSummary says what a copy verified, in one line for the log.
func countsSummary(engine, from string, counts []protocol.ImportCount) string {
	if len(counts) == 0 {
		return ""
	}
	unit := map[string]string{"postgres": "table", "mysql": "table", "mongo": "collection", "redis": "database"}[engine]
	items := map[string]string{"postgres": "row", "mysql": "row", "mongo": "document", "redis": "key"}[engine]
	var total int64
	var differ []string
	unknown := 0
	for _, c := range counts {
		if c.Target >= 0 {
			total += c.Target
		}
		switch {
		case c.Source < 0 || c.Target < 0:
			unknown++
		case c.Source != c.Target:
			differ = append(differ, fmt.Sprintf("%s (%d on %s, %d here)", c.Name, c.Source, from, c.Target))
		}
	}
	head := fmt.Sprintf("%s, %s", plural(len(counts), unit), plural(int(total), items))
	switch {
	case len(differ) > 0:
		return fmt.Sprintf("✖ Verified %s: %d differ from %s: %s. Copy again once nothing writes to %s.", head, len(differ), from, strings.Join(differ, "; "), from)
	case unknown > 0:
		return fmt.Sprintf("Verified %s: %d could not be counted on both sides.", head, unknown)
	}
	return fmt.Sprintf("✔ Verified %s: the same as on %s", head, from)
}

// plural is a count with its word: "1 object", "14,298 objects".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	count := strconv.Itoa(n)
	for i := len(count) - 3; i > 0; i -= 3 {
		count = count[:i] + "," + count[i:]
	}
	return count + " " + word + "s"
}

// sourceURL is the connection URL of the Railway database through its proxy. The importer
// gives the Servera database Railway's user, password and database name, so the target's
// environment has them.
func sourceURL(engine string, env map[string]string, host string, port int) string {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	switch engine {
	case "postgres":
		user, pass, db := env["POSTGRES_USER"], env["POSTGRES_PASSWORD"], env["POSTGRES_DB"]
		if user == "" || pass == "" {
			return ""
		}
		if db == "" {
			db = "postgres"
		}
		return (&url.URL{Scheme: "postgresql", User: url.UserPassword(user, pass), Host: addr, Path: "/" + db, RawQuery: "sslmode=require"}).String()
	case "redis":
		pass := env["REDIS_PASSWORD"]
		if pass == "" {
			return ""
		}
		user := env["REDISUSER"]
		if user == "" {
			user = "default"
		}
		return (&url.URL{Scheme: "redis", User: url.UserPassword(user, pass), Host: addr}).String()
	case "mysql":
		// Railway's MySQL signs in as root with the password the import keeps.
		pass := env["MYSQL_ROOT_PASSWORD"]
		if pass == "" {
			return ""
		}
		return (&url.URL{Scheme: "mysql", User: url.UserPassword("root", pass), Host: addr, Path: "/"}).String()
	case "mongo":
		user, pass := env["MONGO_INITDB_ROOT_USERNAME"], env["MONGO_INITDB_ROOT_PASSWORD"]
		if user == "" || pass == "" {
			return ""
		}
		return (&url.URL{Scheme: "mongodb", User: url.UserPassword(user, pass), Host: addr, Path: "/", RawQuery: "authSource=admin"}).String()
	}
	return ""
}

// sourceSchemes is what the address of a database an engine can import from begins with.
var sourceSchemes = map[string][]string{
	dbengine.Postgres: {"postgresql", "postgres"},
	dbengine.MySQL:    {"mysql", "mariadb"},
	dbengine.Mongo:    {"mongodb", "mongodb+srv"},
	dbengine.Redis:    {"redis", "rediss", "valkey"},
}

// checkSourceURL refuses what is not the address of another database of the engine: PostgreSQL's
// tools take any other text for the name of a database on their own server.
func checkSourceURL(engine, address string) error {
	schemes := sourceSchemes[engine]
	scheme, _, ok := strings.Cut(address, "://")
	if !ok || !slices.Contains(schemes, scheme) {
		return fmt.Errorf("the address must begin with %s://", schemes[0])
	}
	return nil
}

// waitActive waits until the service has an active deployment on a node.
func (s *Server) waitActive(ctx context.Context, serviceID, envID uuid.UUID, limit time.Duration) (Deployment, error) {
	deadline := time.Now().Add(limit)
	for {
		if dep, err := s.store.ActiveDeployment(ctx, serviceID, envID); err == nil && dep.NodeID != nil {
			return dep, nil
		}
		if time.Now().After(deadline) {
			return Deployment{}, errors.New("the database did not start in time")
		}
		select {
		case <-ctx.Done():
			return Deployment{}, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// copyDatabase replaces a database's contents with what from names, its SourceURL or Upload, after a safety backup,
// and returns what the agent verified (nothing from an older agent).
func (s *Server) copyDatabase(ctx context.Context, sv Service, envID uuid.UUID, from protocol.ImportDBRequest) (*protocol.ImportDBResult, error) {
	engine := engineOf(sv.Template)
	dep, err := s.store.ActiveDeployment(ctx, sv.ID, envID)
	if err != nil || dep.NodeID == nil {
		return nil, errors.New("the database is not running")
	}
	if _, err := s.runBackup(ctx, sv.ID, envID, "pre-import"); err != nil {
		return nil, fmt.Errorf("safety backup failed, nothing was copied: %w", err)
	}
	denv, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return nil, err
	}
	defer s.holdCensus(ctx, sv.ID, envID)() // its tables are replaced (ADR 0107)
	res := &protocol.ImportDBResult{}
	from.Engine, from.Container, from.Env = engine, workloadName(sv.Slug, dep.ID, 0), denv
	err = s.hub.RequestOK(ctx, *dep.NodeID, protocol.RequestImportDB, from, nil, res)
	if engine == dbengine.MySQL && (err == nil || !strings.HasPrefix(err.Error(), protocol.ImportUntouched)) {
		s.binlogStartsAnew(context.WithoutCancel(ctx), sv.ID, envID)
	}
	if err != nil {
		if from.Upload != nil && !strings.HasPrefix(err.Error(), protocol.ImportUntouched) {
			err = fmt.Errorf("%w. The database may hold only a part of the data now: its backup from before the copy can be restored", err)
		}
		return nil, err
	}
	if res.Counts == nil {
		res.Counts = []protocol.ImportCount{}
	}
	return res, nil
}

// importLog writes a progress line into the service's latest deployment log.
func (s *Server) importLog(ctx context.Context, sv Service, envID uuid.UUID, format string, args ...any) {
	deps, err := s.store.ListDeployments(ctx, sv.ID, envID, 1)
	if err != nil || len(deps) == 0 {
		return
	}
	_ = s.store.AppendLogs(context.Background(), deps[0].ID, "deploy", []LogLine{{TS: time.Now(), Stream: "deploy", Line: fmt.Sprintf(format, args...)}})
}

// ---- Railway TCP proxies ---------------------------------------------------------------------

// tcpProxy returns the service's TCP proxy to port, if there is one.
func (c *railwayClient) tcpProxy(ctx context.Context, envID, serviceID string, port int) (string, int, bool, error) {
	var out struct {
		TCPProxies []struct {
			ApplicationPort int     `json:"applicationPort"`
			Domain          string  `json:"domain"`
			ProxyPort       int     `json:"proxyPort"`
			DeletedAt       *string `json:"deletedAt"`
		} `json:"tcpProxies"`
	}
	if err := c.query(ctx, `query($e:String!,$s:String!){ tcpProxies(environmentId:$e, serviceId:$s){ applicationPort domain proxyPort deletedAt } }`,
		map[string]any{"e": envID, "s": serviceID}, &out); err != nil {
		return "", 0, false, err
	}
	for _, p := range out.TCPProxies {
		if p.ApplicationPort == port && p.DeletedAt == nil && p.Domain != "" && p.ProxyPort > 0 {
			return p.Domain, p.ProxyPort, true, nil
		}
	}
	return "", 0, false, nil
}

// setTCPProxy adds or removes the service's TCP proxy to port, without redeploying anything.
func (c *railwayClient) setTCPProxy(ctx context.Context, envID, serviceID string, port int, on bool) error {
	var value any // null removes the proxy
	msg := "Servera: remove the temporary TCP proxy used to copy data"
	if on {
		value = map[string]any{}
		msg = "Servera: temporary TCP proxy to copy data (removed when done)"
	}
	patch := map[string]any{"services": map[string]any{serviceID: map[string]any{
		"networking": map[string]any{"tcpProxies": map[string]any{strconv.Itoa(port): value}},
	}}}
	var out map[string]any
	return c.query(ctx, `mutation($e:String!,$p:EnvironmentConfig!,$m:String){ environmentPatchCommit(environmentId:$e, patch:$p, commitMessage:$m, skipDeploys:true) }`,
		map[string]any{"e": envID, "p": patch, "m": msg}, &out)
}

// waitTCPProxy waits until the new proxy has an address and accepts connections.
func (c *railwayClient) waitTCPProxy(ctx context.Context, envID, serviceID string, port int) (string, int, error) {
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		host, p, ok, err := c.tcpProxy(ctx, envID, serviceID, port)
		if err != nil {
			return "", 0, err
		}
		if ok {
			if conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(p)), 5*time.Second); err == nil {
				conn.Close()
				return host, p, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", 0, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return "", 0, errors.New("the TCP proxy on Railway did not become reachable within 5 minutes")
}
