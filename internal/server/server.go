// Package server implements the Servera control plane: API, agent hub, deployer and scheduler.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/servera-build/servera/internal/catalog"
	"github.com/servera-build/servera/internal/netguard"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/secretbox"
)

// Config configures the control plane.
type Config struct {
	Version string
	Listen  string // e.g. :8080
	// BaseDomain is the suffix for generated service domains (e.g. servera.localhost or apps.example.com).
	BaseDomain string
	// PanelDomain serves the dashboard through the edge proxy (e.g. servera.localhost).
	PanelDomain   string
	PanelUpstream string // how the edge reaches the server, e.g. servera-server:8080
	DisableTLS    bool
	// TLSMode is acme (Let's Encrypt, default), internal (Caddy's own CA, for installs that
	// are not reachable from the internet) or none.
	TLSMode string
	// DevOrigin allows the Vite dev server origin for cookie-authenticated requests.
	DevOrigin string
	// AllowPrivateDestinations lets webhooks, notification channels and Git polling reach
	// loopback, private and link-local addresses (receivers on the local network). Off by
	// default: those requests are made from the control plane, inside its network.
	AllowPrivateDestinations bool
	// Object storage (ADR 0017). Disabled when StorageAdminToken is empty.
	StorageAdminURL   string // Garage admin API, e.g. http://servera-storage:3903
	StorageAdminToken string
	StorageS3Addr     string // Garage S3 API host:port on the system network (edge upstream)
	StoragePublicURL  string // overrides https://s3.<BaseDomain>
	// StorageGatewayListen serves the S3 gateway the edge forwards to (see storagegw.go), and
	// StorageGatewayUpstream is how the edge reaches it.
	StorageGatewayListen   string
	StorageGatewayUpstream string
	// ExtensionsListen serves what extensions call (extension_door.go), and ExtensionsUpstream is how the
	// edge reaches it. It is a door of its own, so that no request that comes in from outside gets there.
	ExtensionsListen   string
	ExtensionsUpstream string
	// SetupToken must accompany the owner account's creation on a fresh installation, so the
	// first visitor of a new server cannot claim it. Empty: one is generated at start and
	// written to DataDir/setup-token while no user exists.
	SetupToken string
	// GitHubToken is a static fallback token for private repositories; the GitHub App
	// (Settings → Sources) is preferred.
	GitHubToken string
	// GitHubAPIURL replaces GitHub's API address (tests point it at a fake).
	GitHubAPIURL string
	// PublicURL is how browsers and GitHub reach the dashboard, e.g. https://servera.example.com.
	// Defaults to the panel domain.
	PublicURL string
	// BootstrapNode registers a node with this name and token at startup (single-node installs).
	// HomeKey signs the home's term (ADR 0115), made from the secret key.
	HomeKey []byte

	BootstrapNodeName  string
	BootstrapNodeToken string
	// DataDir holds control-plane files such as source uploads.
	DataDir string
	// TCPProxyDomain is the hostname clients use for TCP proxies on the first node
	// (default: tcp.<base domain>, covered by the wildcard DNS record). TCPProxyPorts is the
	// range public ports are taken from, e.g. 20000-29999.
	TCPProxyDomain string
	TCPProxyPorts  string
	// PublicIPs are extra public addresses traffic reaches the installation on (a load balancer
	// or floating IP); servers' own public endpoints are known already. Used by domain checks.
	PublicIPs []string
	// DNSResolvers are the DNS servers domain checks ask (host:port), so a check sees the
	// public record rather than a local one. Empty uses the system resolver.
	DNSResolvers []string
	// Image is the image this control plane runs, as the installer named it.
	Image string
	// PostgresImage is the image of new Postgres databases (ADR 0027), with <major> and <version>
	// (Servera's own) placeholders: ghcr.io/<owner>/servera-postgres:<major>-<version>.
	PostgresImage string
	// FunctionImage is the runtime image of functions (ADR 0067), with <runtime> and <version>
	// placeholders: ghcr.io/<owner>/servera-function-<runtime>:<version>.
	FunctionImage string
	// UpdateCheck asks ReleasesURL for the newest release every 6 hours (ADR 0021).
	UpdateCheck bool
	ReleasesURL string
	// ImageGCMinAge is how old a built image must be before garbage collection may remove it.
	ImageGCMinAge time.Duration
	// KeepDeleted is how long a deleted project, environment, service or volume can be put back
	// (ADR 0100); its data stays on disk that long.
	KeepDeleted time.Duration
	// VolumeGCGrace is how long what cannot be put back stays on disk before it is removed: a
	// preview's volume, a standby's, and the copy a moved volume leaves on its old server.
	VolumeGCGrace time.Duration
	// SubnetReuseAfter is how long a deleted environment keeps its subnets on its nodes.
	SubnetReuseAfter time.Duration
	// NodeLostAfter is how long a node is disconnected before its stateless services are run on
	// other nodes (ADR 0031). Zero turns recovery off.
	NodeLostAfter time.Duration
	// CloudflareAPI is Cloudflare's v4 API base URL (ADR 0023); tests point it elsewhere.
	CloudflareAPI string
	// Tunnel is "cloudflare" for an installation with no public server (ADR 0086): the control
	// plane keeps a Cloudflare Tunnel and a record for every hostname it serves.
	Tunnel string
	// Door is "none" for an installation that starts private (ADR 0099): stored on the first start,
	// ignored after that.
	Door string
	// TunnelImage is the cloudflared image the control plane's server runs the connector with.
	TunnelImage string
	// CloudflareToken is the installer's token, stored as the installation's Cloudflare token on
	// the first start when none is stored (ADR 0086).
	CloudflareToken string
	// FreeName is the free name under servera.run the installer claimed (k7f3q.servera.run), with
	// its key; NamesURL is the names service that keeps it (ADR 0094).
	FreeName    string
	FreeNameKey string
	NamesURL    string
	// ControlPlaneDBContainer is the container running the control-plane Postgres, backed
	// up daily by the agent on its node.
	ControlPlaneDBContainer string
}

// shutdownGrace is how long requests in flight have to finish when the control plane stops.
const shutdownGrace = 2 * time.Second

type Server struct {
	takeovers      takeoverState // automatic takeover (ADR 0033)
	cfg            Config
	oneOffs        oneOffEnvs                 // where a one-off command needs its environment's network
	cronRunning    sync.Map                   // "serviceID/envID" of a cron run in progress to the run (*cronJob)
	logQueue       chan []protocol.ShippedLog // shipped runtime logs on their way to the store
	log            *slog.Logger
	store          *Store
	hub            *Hub
	live           liveFeed     // changes the dashboard follows (livechanges.go)
	extensions     extensionHub // what waits for the extensions (extension_hub.go)
	telling        sync.Map     // people whose phones are being told of a question (approvals.go)
	logFeed        logFeed
	logCovers      logCovers     // what hides secrets in the lines extensions read (extension_logs.go)
	logLives       []logLife     // set once, at the start
	logNotify      logNotifier   // optional override (e.g. Postgres LISTEN/NOTIFY); defaults to &s.logFeed
	logFallback    time.Duration // optional fallback interval for runtimeLogs; defaults to runtimeLogFallbackInterval
	logFlush       time.Duration // optional flush interval for runLogWriter; defaults to runtimeLogFlushInterval
	serviceLinesFn serviceLinesFunc
	deployer       *deployer
	ciKick         chan struct{} // wakes the Wait for CI loop (waitci.go)
	previewKick    chan struct{} // wakes the pull request previews loop (previews.go)
	// The installation's domains (ADR 0095): the snapshot every read goes through, and the loop
	// that proves a staged move (domains.go).
	domainSnap     atomic.Pointer[domainNames]
	domainMoveKick chan struct{}
	freeNames      freeNameKeeper // the free name's renewals (ADR 0094)
	doorNow        atomic.Pointer[doorSetting]
	homeNow        atomic.Pointer[homeSetting] // which home this is (ADR 0115)
	homeMoveMu     sync.Mutex                  // one change of the stored move at a time
	startedAt      time.Time                   // when this control plane started
	holdUntil      atomic.Int64                // nothing long starts before then (Unix ns)
	empty          emptier                     // a server whose services all move away (nodeempty.go)
	addressProblem atomic.Pointer[string]      // what keeps the installation's address from moving to the home
	sends          moveSends                   // commands that copy the data of a move here
	longRequests   atomic.Int64                // requests under way that start long work
	schedule       scheduleMark                // how far the scheduler has come, for a home that moves
	stop           context.CancelCauseFunc     // ends Run
	publishing     sync.Mutex                  // one Publish or Stop Publishing at a time (publish.go)
	// through asks a name through Cloudflare, unless a test, which has none, says how.
	through func(context.Context, string) error
	// askMark asks which edge answers for a host, as through does (nodenames.go).
	askMark func(ctx context.Context, host string, at []netip.Addr) (string, error)
	// lookEdge looks at an edge from here, as through does (joinhome.go).
	lookEdge func(context.Context, protocol.CheckEdgeRequest) error
	// lookupEdge says where the edge is on the network, as through does (freedoor.go).
	lookupEdge func(context.Context) (string, error)
	// lookupDNS is asked instead of the public resolvers in tests.
	lookupDNS    resolver
	github       *ghClient
	cli          *cliLogins
	monitors     *monitorTracker
	platform     *platformMonitor
	needs        needsKeeper // the one list of what needs a person (ADR 0101)
	web          http.Handler
	loginLimiter *limiter
	// lastReqs is when each service was last asked for, from the agents (ADR 0066).
	lastReqs lastRequests
	// accountLimiter caps failed sign-ins per account, whatever address they come from.
	accountLimiter *limiter
	// inviteLimiter bounds invitations and new addresses per user, which can send mail through the installation's SMTP.
	inviteLimiter *limiter
	// challenges are sign-ins waiting for their second step (account.go).
	challenges challenges
	// emailChanges are new addresses waiting for the code mailed to them (accountemail.go).
	emailChanges emailChanges
	// passkeyWaits are the challenges given to sign-in pages, and passkeyLimiter how many a network may
	// ask for: every opened page asks for one. passkeyAdds are those given for adding a passkey, after
	// the password: strangers cannot push them out (passkeys.go).
	passkeyWaits   passkeyCeremonies
	passkeyAdds    passkeyCeremonies
	passkeyLimiter *limiter
	// passkeyConfirms are the challenges that confirm a risky step, and browserConfirms the paired apps
	// that confirm in a browser (confirm.go).
	passkeyConfirms passkeyCeremonies
	browserConfirms browserConfirms
	proxies         *trustedProxies
	setupToken      string
	// outbound sends webhooks and notifications (no redirects) and gitPoll polls Git hosts: both
	// refuse private destinations unless the installation allows them. gitHTTP fetches what a
	// person names (a compose file's URL) and Servera's own releases, never on a private network.
	outbound *http.Client
	// registry asks container registries what tags name now (ADR 0029).
	registry *registryClient
	// reviewed are the extensions somebody at Servera has read; extensionUpdates the newer versions of
	// others, by extension (foundUpdate).
	reviewed         []catalog.Extension
	extensionUpdates sync.Map
	gitHTTP          *http.Client
	gitPoll          *http.Client
	// releases reads the release feed and its image lists: addresses the operator configured
	// (SERVERA_RELEASES_URL), so they may be on a private network when the installation allows it.
	releases *http.Client
	garage   *garageClient
	updates  updateState
	// nodeUp is the other servers' agents being upgraded after the control plane (ADR 0022).
	nodeUp nodeUpgrade
	// autoUp guards the setting of updating by itself (ADR 0104) and the start of an update, which a
	// person, a second one and the window can all ask for at once.
	autoUp sync.Mutex
	// ownBackup is since when Servera's own database is being backed up; nil while it is not.
	ownBackup atomic.Pointer[time.Time]
	cfCache   cloudflareCache
	builders  buildServers // what is built on build servers (ADR 0120)
	// links are the connections the projects page draws (projectlinks.go).
	links linkCache
	// restores are what is being restored now, and how it ended (restoring.go).
	restores restores
	// "serviceID/envID" → time.Time: since when a Postgres' WAL archive is whole, where a part is missing
	wholeSince sync.Map
	readers    readerLogins // the logins of read-only queries (dbx_reader.go)
	// tunnel keeps the Cloudflare Tunnel of an installation with no public server (ADR 0086); nil otherwise.
	tunnel *tunnelKeeper
}

func New(cfg Config, pool *pgxpool.Pool, box *secretbox.Box, web http.Handler, log *slog.Logger) *Server {
	if cfg.GitHubAPIURL != "" {
		githubAPI = strings.TrimSuffix(cfg.GitHubAPIURL, "/")
	}
	s := &Server{cfg: cfg, log: log, store: NewStore(pool, box), web: web, loginLimiter: newLimiter(10, time.Minute), inviteLimiter: newLimiter(30, time.Hour),
		logQueue: make(chan []protocol.ShippedLog, 1000), startedAt: time.Now()}
	s.store.subnetReuseAfter = cfg.SubnetReuseAfter
	s.hub = newHub(s)
	s.deployer = newDeployer(s)
	s.ciKick = make(chan struct{}, 1)
	s.previewKick = make(chan struct{}, 1)
	s.domainMoveKick = make(chan struct{}, 1)
	s.freeNames.kick = make(chan struct{}, 1)
	s.github = newGHClient(s)
	s.cli = &cliLogins{byCode: map[string]*cliLogin{}}
	s.monitors = newMonitorTracker()
	s.platform = newPlatformMonitor()
	s.tunnel = &tunnelKeeper{kick: make(chan struct{}, 1)}
	s.empty.kick = make(chan struct{}, 1)
	s.accountLimiter = newLimiter(20, 15*time.Minute)
	s.passkeyLimiter = newLimiter(60, time.Minute)
	s.proxies = newTrustedProxies(edgeHost)
	if s.cfg.StorageAdminURL == "" {
		s.cfg.StorageAdminURL = "http://servera-storage:3903"
	}
	if s.cfg.StorageS3Addr == "" {
		s.cfg.StorageS3Addr = "servera-storage:3900"
	}
	if s.cfg.StorageGatewayListen == "" {
		s.cfg.StorageGatewayListen = ":8081"
	}
	if s.cfg.StorageGatewayUpstream == "" {
		s.cfg.StorageGatewayUpstream = "servera-server:8081"
	}
	if s.cfg.ExtensionsListen == "" {
		s.cfg.ExtensionsListen = ":8082"
	}
	if s.cfg.ExtensionsUpstream == "" {
		s.cfg.ExtensionsUpstream = "servera-server:8082"
	}
	s.garage = &garageClient{url: s.cfg.StorageAdminURL, token: s.cfg.StorageAdminToken, http: &http.Client{Timeout: 30 * time.Second}}
	s.outbound = netguard.Client(10*time.Second, cfg.AllowPrivateDestinations, false)
	// The setting reaches what it names (webhooks, notification channels, Git polling) and no more:
	// a compose file's URL, which any member gives, or a registry, would otherwise reach the
	// control plane's own network (ADR 0072).
	s.reviewed = catalog.Extensions()
	s.registry = newRegistryClient(netguard.Client(20*time.Second, false, true))
	s.gitHTTP = netguard.Client(20*time.Second, false, true)
	s.gitPoll = netguard.Client(20*time.Second, cfg.AllowPrivateDestinations, true)
	s.releases = netguard.Client(20*time.Second, cfg.AllowPrivateDestinations, true)
	if s.cfg.DataDir == "" {
		s.cfg.DataDir = "/var/lib/servera-server"
	}
	return s
}

// Run serves the API and runs background loops until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s.stop = stop
	// Both are read before anything is served or planned: an edge told of a public installation
	// orders certificates at once.
	if err := s.waitFor(ctx, s.loadDomains); err != nil {
		return err
	}
	if err := s.waitFor(ctx, s.loadDoor); err != nil {
		return err
	}
	if err := s.waitFor(ctx, s.loadHome); err != nil {
		return err
	}
	if err := s.alone(ctx); err != nil {
		return err
	}
	if err := s.waitFor(ctx, func(ctx context.Context) bool {
		err := s.settleHome(ctx)
		if err != nil {
			s.log.Warn("home: settle after the move; trying again", "err", err)
		} else if err = s.holdUntilFollowed(ctx); err != nil {
			s.log.Warn("home: read the move; trying again", "err", err)
		}
		return err == nil
	}); err != nil {
		return err
	}
	if err := s.initSetupToken(ctx); err != nil {
		return err
	}
	if err := s.bootstrapNode(ctx); err != nil {
		return err
	}
	if nodes, err := s.store.ListNodes(ctx); err != nil {
		s.log.Warn("read which servers were gone already", "err", err)
	} else {
		s.hub.markGone(nodes)
	}
	// A run or a backup this control plane started before it stopped has no end to hear any more.
	if err := s.store.InterruptCronRuns(ctx); err != nil {
		s.log.Warn("close interrupted cron runs", "err", err)
	}
	if err := s.store.InterruptBackups(ctx); err != nil {
		s.log.Warn("close interrupted backups", "err", err)
	}
	// What was pressed in an extension before is not handed out: its answers were in memory.
	if err := s.store.startPresses(ctx); err != nil {
		s.log.Warn("withdraw what was pressed in extensions", "err", err)
	}
	// Before the first line is written, and before an extension reads one.
	if err := s.beginLogLife(ctx); err != nil {
		s.log.Warn("see whether the log is of a backup that was put back", "err", err)
	}
	go s.finishRestores(ctx)
	s.recoverMomentRestores(ctx)
	go s.deployer.run(ctx)
	go s.runScheduler(ctx)
	go s.runTunnel(ctx)
	go s.runHomeAddress(ctx)
	s.recoverMigrations(ctx)
	s.recoverMoves(ctx)
	s.recoverBucketRestores(ctx)
	started := time.Now()
	go func() {
		// The agents reconnect first: the recovery runs commands in the databases.
		select {
		case <-ctx.Done():
			return
		case <-time.After(45 * time.Second):
		}
		s.recoverRebuilds(ctx, started)
		s.resumeSeeds(ctx)
		s.recoverLosses(ctx, started)
	}()
	s.recordVersion(ctx)
	s.loadReleaseFeed(ctx)
	go s.runUpdateChecks(ctx)
	go s.followUpgradePlan(ctx)
	go s.runStandbyWatch(ctx)
	go s.runTakeovers(ctx)
	go s.runLogWriter(ctx)
	go s.runRecovery(ctx)
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(time.Minute):
			s.fillCommitAuthors(ctx)
		}
	}()
	go s.serveStorageGateway(ctx)
	go s.serveExtensions(ctx)
	apart(ctx, loopsApart,
		s.runAutoDeploy, s.runGitHooks, s.runCIWaiter, s.runDomainChecks, s.runDomainMoves, s.runFreeName,
		s.runImageChecks, s.runAutoImageUpdates, s.runAutoUpgrades, s.runMonitors, s.runMetricsSampler,
		s.rereadLogLevels, s.runPlatformMonitor, s.runNeeds, s.runApprovals, s.runPhoneSweep,
		s.runLiveActivities, s.runImageGCLoop, s.runVolumeGCLoop, s.runPreviews, s.runPageSaver, s.runSleep,
		s.runHomeWatch, s.runEmptying, s.runBucketJanitor, s.runBucketMirror,
		s.tendExtensions,
	)
	if s.cfg.ControlPlaneDBContainer != "" {
		go s.runControlPlaneBackups(ctx)
	}
	go func() {
		// Periodic full push: repairs drift and expires drain windows.
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.hub.PushAll(ctx)
			}
		}
	}()

	// Streams (changes, logs) last as long as their browser tab: on shutdown, requests get
	// shutdownGrace to finish, then every request's context ends, so the streams return and the
	// control plane stops in seconds rather than when its stop timeout kills it. An upgrade waits
	// for that stop before it starts the new containers (ADR 0063).
	base, endRequests := context.WithCancel(context.Background())
	defer endRequests()
	routes := s.routes()
	go s.serveHomeDoor(ctx, routes)
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           routes,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
	}
	srv.RegisterOnShutdown(func() { time.AfterFunc(shutdownGrace, endRequests) })
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	s.log.Info("control plane listening", "addr", s.cfg.Listen, "base_domain", s.baseDomain())
	select {
	case <-ctx.Done():
		// A connection still open once the requests were told to end is closed, not waited for.
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace+3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); errors.Is(err, context.DeadlineExceeded) {
			s.log.Warn("closing connections that outlived the shutdown")
			return srv.Close()
		} else if err != nil {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// bootstrapNode makes sure the configured local node exists with the configured token.
func (s *Server) bootstrapNode(ctx context.Context) error {
	if s.cfg.BootstrapNodeName == "" || s.cfg.BootstrapNodeToken == "" {
		return nil
	}
	hash := hashToken(s.cfg.BootstrapNodeToken)
	n, err := s.store.NodeByName(ctx, s.cfg.BootstrapNodeName)
	if errors.Is(err, ErrNotFound) {
		_, err = s.store.CreateNode(ctx, s.cfg.BootstrapNodeName, hash, true)
		return err
	}
	if err != nil {
		return err
	}
	return s.store.SetNodeToken(ctx, n.ID, hash)
}

// limiter is a small fixed-window rate limiter keyed by client address.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, hits: map[string][]time.Time{}}
}

// full reports whether key has used its budget, without counting this call.
func (l *limiter) full(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, t := range l.hits[key] {
		if time.Since(t) < l.window {
			n++
		}
	}
	return n >= l.max
}

// wait is how long until key may be used again.
func (l *limiter) wait(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	hits := l.hits[key]
	if len(hits) < l.max {
		return 0
	}
	return time.Until(hits[len(hits)-l.max].Add(l.window))
}

// allow counts a hit for key and reports whether it is within the budget.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 {
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
				delete(l.hits, k)
			}
		}
	}
	recent := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			recent = append(recent, t)
		}
	}
	if len(recent) >= l.max {
		l.hits[key] = recent
		return false
	}
	l.hits[key] = append(recent, now)
	return true
}
