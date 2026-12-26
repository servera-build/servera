// Package protocol defines the messages exchanged between the control plane and node agents.
//
// Transport: the agent dials the control plane and holds one WebSocket connection,
// authenticated with its node token. Every frame is one JSON Envelope.
//
// Model:
//   - The control plane is the source of truth. It sends the full DesiredState for the node
//     whenever it changes (and periodically). The agent converges its containers to it, so a
//     lost message or an agent restart can never leave the node in an unknown state.
//   - Imperative work (builds, backups, restores, log streams) is sent as a Request with an id.
//     The agent answers with Progress frames (e.g. log lines) and exactly one Result.
//   - The agent reports observed state (NodeStatus) and events (container exits, OOM kills).
package protocol

import (
	"encoding/json"
	"time"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/offsite"
	"github.com/servera-build/servera/internal/takeover"
)

// Version is bumped on incompatible changes. The control plane accepts agents
// with the same major version.
const Version = "1"

// Message types.
const (
	TypeHello        = "hello"         // agent → server, first frame
	TypeWelcome      = "welcome"       // server → agent
	TypeDesiredState = "desired_state" // server → agent
	TypeNodeStatus   = "node_status"   // agent → server
	TypeEvent        = "event"         // agent → server
	TypeRequest      = "request"       // server → agent
	TypeProgress     = "progress"      // agent → server
	TypeResult       = "result"        // agent → server
	TypeCancel       = "cancel"        // server → agent
	TypeInput        = "input"         // server → agent: stdin/resize for an interactive request
	TypePing         = "ping"
	TypeLogs         = "logs" // agent → server: a batch of workload output (ADR 0020)
)

// Envelope wraps every frame.
type Envelope struct {
	Type string          `json:"type"`
	ID   string          `json:"id,omitempty"` // request id for request/progress/result/cancel
	Data json.RawMessage `json:"data,omitempty"`
}

// Hello is the agent's first frame.
type Hello struct {
	// Token is the node's token, on a connection both sides proved themselves on and sealed
	// (wire.Handshake, ADR 0117). Otherwise it came in the request's Authorization header.
	Token           string   `json:"token,omitempty"`
	ProtocolVersion string   `json:"protocolVersion"`
	AgentVersion    string   `json:"agentVersion"`
	Hostname        string   `json:"hostname"`
	Capacity        Capacity `json:"capacity"`
	// WireGuard identity for the node mesh.
	WGPublicKey  string `json:"wgPublicKey,omitempty"`
	MeshEndpoint string `json:"meshEndpoint,omitempty"` // host:port peers use to reach this node
	// Features the agent supports beyond the protocol version, so a control plane newer than a
	// node's agent plans what that agent can run (nodes of a cluster upgrade one at a time).
	Features []string `json:"features,omitempty"`
	// Boot is new each time the agent starts. A connection with another Boot is another process, so
	// the finite jobs (Durable) of the one before are lost and fail at once instead of being waited
	// for. Empty from agents before v0.1.0-rc.42, whose copies between servers end with the
	// connection.
	Boot string `json:"boot,omitempty"`
	// Jobs are the finite jobs (Durable) this process was asked for and still knows: those it runs
	// and those it finished lately. One the control plane waits for that is not here never arrived:
	// it was written into a connection already cut, and is sent again (FeatureJobs).
	Jobs []string `json:"jobs,omitempty"`
	// Witness: the server was installed to vote only (ADR 0033): it takes no work.
	Witness bool `json:"witness,omitempty"`
	// NoPublicAddress: the server is behind a router (ADR 0085). It reports no mesh endpoint;
	// the others learn its address from its packets.
	NoPublicAddress bool `json:"noPublicAddress,omitempty"`
	// HomeTerm and HomeProof are the highest term this server has seen and that home's signature
	// under it (ADR 0115): a control plane that is told of a newer home stops.
	HomeTerm  int64  `json:"homeTerm,omitempty"`
	HomeProof string `json:"homeProof,omitempty"`
}

// FeatureAddresses: the agent runs address holders (ADR 0028).
const FeatureAddresses = "addresses"

type Capacity struct {
	CPUs        int    `json:"cpus"`
	MemoryBytes uint64 `json:"memoryBytes"`
	DiskBytes   uint64 `json:"diskBytes"`
	DiskFree    uint64 `json:"diskFree"`
	Arch        string `json:"arch"`
	OS          string `json:"os"`
	Docker      string `json:"docker"`
	// Usage of the whole host (from /proc), reported with every status. Where a lower limit holds for
	// Servera's containers together, MemoryBytes is that limit and MemoryUsed what is used under it.
	MemoryUsed uint64  `json:"memoryUsed,omitempty"`
	CPUPercent float64 `json:"cpuPercent,omitempty"` // of all CPUs, 0-100
	Load1      float64 `json:"load1,omitempty"`
	// Storage is the health of the host's disks and RAID arrays; nil where there is nothing to
	// report (no RAID and no SMART results, e.g. a cloud VM or a development machine).
	Storage *StorageHealth `json:"storage,omitempty"`
}

// StorageHealth is what the agent knows about the host's disks: RAID arrays from /proc/mdstat
// and SMART results the host writes for it (the agent has no access to the disks themselves).
type StorageHealth struct {
	Arrays []RAIDArray  `json:"arrays,omitempty"`
	Disks  []DiskHealth `json:"disks,omitempty"`
	// SMARTCheckedAt is when the host last wrote SMART results.
	SMARTCheckedAt *time.Time `json:"smartCheckedAt,omitempty"`
}

// RAIDArray is a Linux software RAID array (md).
type RAIDArray struct {
	Name    string `json:"name"`  // md0
	Level   string `json:"level"` // raid1
	Devices int    `json:"devices"`
	Active  int    `json:"active"`
	// Sync is a running rebuild or check, e.g. "recovery 8.5%".
	Sync string `json:"sync,omitempty"`
}

// Degraded reports whether the array runs with fewer disks than it should.
func (a RAIDArray) Degraded() bool { return a.Active < a.Devices }

// DiskHealth is one disk's SMART verdict.
type DiskHealth struct {
	Device string `json:"device"` // nvme0
	Model  string `json:"model,omitempty"`
	// Passed is the drive's own overall assessment.
	Passed bool `json:"passed"`
	// Problem says what is wrong in words when the disk failed or shows warning signs.
	Problem string `json:"problem,omitempty"`
	// WearPercent is how much of its rated endurance an SSD has used (NVMe percentage used).
	WearPercent *int `json:"wearPercent,omitempty"`
}

type Welcome struct {
	NodeID string `json:"nodeId"`
	// EdgeBaseDomain is the suffix for generated domains, e.g. "servera.localhost".
	EdgeBaseDomain string `json:"edgeBaseDomain"`
	MeshIndex      int    `json:"meshIndex"`
	// HomeTerm counts the moves of the installation's home (ADR 0115). An agent keeps the highest it
	// has seen and leaves a control plane that says a lower one: a copy of a home that moved on.
	HomeTerm int64 `json:"homeTerm,omitempty"`
	// HomeProof is the home's signature under its term. The agent keeps it and shows it in Hello.
	HomeProof string `json:"homeProof,omitempty"`
}

// DesiredState is the complete set of workloads that must run on the node.
type DesiredState struct {
	Revision  int64      `json:"revision"`
	Networks  []Network  `json:"networks"`
	Addresses []Address  `json:"addresses"` // nil from a control plane that predates them: holders are left alone
	Volumes   []Volume   `json:"volumes"`
	Workloads []Workload `json:"workloads"`
	Routes    []Route    `json:"routes"`
	// Proxies give services that run on other nodes their usual names on this node.
	Proxies []Proxy `json:"proxies,omitempty"`
	// Poolers run beside database workloads, in their network namespace (ADR 0062). Sent only to
	// agents with FeaturePooler.
	Poolers []Pooler `json:"poolers,omitempty"`
	// Mesh is the node's WireGuard mesh configuration; nil on single-node installs.
	Mesh *Mesh `json:"mesh,omitempty"`
	// Takeover is what the node needs to vote on the registers of databases with automatic
	// takeover and to guard the primaries it runs (ADR 0033); nil when there are none.
	Takeover *Takeover `json:"takeover,omitempty"`
	// Tunnel is the Cloudflare Tunnel connector the node runs (ADR 0086); nil: none.
	Tunnel *Tunnel `json:"tunnel,omitempty"`
	// EdgeMark tells this server's edge from the others' (EdgeMarkHeader).
	EdgeMark string `json:"edgeMark,omitempty"`
	// BehindTunnel: requests reach the edge through the tunnel's connector, on servera-system. The
	// edge believes that network's forwarded headers and sends HTTP requests on to HTTPS.
	BehindTunnel bool `json:"behindTunnel,omitempty"`
	// ControlPlane is the dashboard's address (ADR 0095), for an agent that connected through one of
	// its names: after a move the new one with the old as fallback. Sent only to agents with
	// FeatureServerURL; nil otherwise.
	ControlPlane *ControlPlaneURL `json:"controlPlane,omitempty"`
	// Wildcard is a certificate for a name and every name one level under it, got through DNS
	// challenges at an acme-dns server (ADR 0094): sent to the edge the name points at, the control
	// plane's, by agents with FeatureWildcardCert; nil otherwise.
	Wildcard *WildcardCert `json:"wildcard,omitempty"`
	// HomeDoor is the home's door on the mesh, for a server that was the home once: it keeps a door of
	// its own that leads there (ADR 0115).
	HomeDoor string `json:"homeDoor,omitempty"`
	// ChallengesTo is the home's address and port for certificate checks, for a server that was the home
	// once: names still lead here, and the home gets its certificates for them before they lead there.
	ChallengesTo string `json:"challengesTo,omitempty"`
	// EdgePeers are the other servers' edges, by mesh address and port 80. A name may lead to several
	// servers, and the CA's check of one's order may arrive at this one: it asks them for the answer.
	EdgePeers []string `json:"edgePeers,omitempty"`
	// EdgeAliases are names the edge also answers to inside every environment network: the buckets'
	// private name (ADR 0127), and a private installation's storage host, which no DNS knows (ADR 0099).
	EdgeAliases []string `json:"edgeAliases,omitempty"`
}

// ControlPlaneURL is where an agent connects after the dashboard moved: URL, checked first; Fallback
// is the address it connected through, still served until the old names are retired.
type ControlPlaneURL struct {
	URL      string `json:"url"`
	Fallback string `json:"fallback,omitempty"`
	// Only: no old name is served any more; the agent dials URL alone, never its .env's address,
	// which may name a retired domain someone else now holds.
	Only bool `json:"only,omitempty"`
}

// Tunnel is a Cloudflare Tunnel connector (ADR 0086).
type Tunnel struct {
	Image string `json:"image"`
	Token string `json:"token"` // the connector's, not an API token
}

// Takeover configures a node's agent as a voter (ADR 0033).
type Takeover struct {
	Self   string `json:"self"`   // this node's id, its name as a voter
	Secret string `json:"secret"` // base64; signs the requests between agents
	// Listen is where the node's voter is reached: its mesh address and the voter port.
	Listen string `json:"listen"`
	// Peers are the other voters: node id → their Listen.
	Peers     map[string]string  `json:"peers"`
	Registers []TakeoverRegister `json:"registers"`
}

// TakeoverRegister is one database's register.
type TakeoverRegister struct {
	Key    string   `json:"key"`    // <service>/<environment>/<generation>
	Voters []string `json:"voters"` // node ids, fixed for the register's generation
	// Container is the database's primary on this node, when it runs here: the agent guards it.
	Container string `json:"container,omitempty"`
	// StandbyName is the standby's application_name, what synchronous_standby_names names.
	StandbyName string `json:"standbyName,omitempty"`
}

// TakeoverStatus is a node's part in automatic takeover.
type TakeoverStatus struct {
	// Voting: the agent serves its voter, reached on its mesh address.
	Voting bool   `json:"voting"`
	Error  string `json:"error,omitempty"`
	// Fenced are the registers whose primary this node stopped (ADR 0033, section 4).
	Fenced []string `json:"fenced,omitempty"`
}

// TakeoverLeaseRequest asks a voter how long since it heard Primary as the primary of Key.
type TakeoverLeaseRequest struct {
	Key     string `json:"key"`
	Primary string `json:"primary"`
}

type TakeoverLeaseResult struct {
	AgeMs int64 `json:"ageMs"`
}

// TakeoverPromoteRequest asks the standby's agent to promote it, if the register still says what
// the command assumes (the gate, ADR 0033 section 4b).
type TakeoverPromoteRequest struct {
	Key       string           `json:"key"`
	Container string           `json:"container"`
	Command   takeover.Command `json:"command"`
}

// TakeoverForgetRequest removes what a voter keeps for a register (the database is gone, or a new
// generation replaced it).
type TakeoverForgetRequest struct {
	Key string `json:"key"`
}

// Address is a service's stable private address on a node (ADR 0028): a small container on the
// environment network that owns the service's names and an address pinned for its life, and
// forwards in the kernel to whatever runs the service now. Deploys, restarts and rebuilds change
// the targets, never the name or the address.
type Address struct {
	Name      string   `json:"name"` // container name
	Network   string   `json:"network"`
	ServiceID string   `json:"serviceId"`
	Aliases   []string `json:"aliases"`
	// Local are workload containers on this node (their addresses are read here); Remote are
	// mesh addresses of replicas on other nodes.
	Local  []string `json:"local,omitempty"`
	Remote []string `json:"remote,omitempty"`
	// Forward, when set, takes every connection to the name to this ip:port instead: a serverless
	// function's gateway (ADR 0067).
	Forward string `json:"forward,omitempty"`
}

// Network is one private network per project environment.
type Network struct {
	Name   string `json:"name"`             // e.g. servera-env-<environment id>
	Subnet string `json:"subnet,omitempty"` // routable /24 inside the node's mesh range
	// EdgeAliases are names the edge answers to in this network alone, beside DesiredState.EdgeAliases
	// (ADR 0129). Sent only to agents with FeatureExtensionName.
	EdgeAliases []string `json:"edgeAliases,omitempty"`
}

// Mesh configures the node's WireGuard interface, routes and firewall.
type Mesh struct {
	Index      int        `json:"index"`
	Address    string     `json:"address"` // e.g. 10.127.0.2/16
	ListenPort int        `json:"listenPort"`
	Peers      []MeshPeer `json:"peers"`
	// EnvRules: mesh traffic into LocalSubnet is accepted only from PeerSubnets (the same
	// environment on other nodes).
	EnvRules []MeshEnvRule `json:"envRules"`
	// PublicTargets are ip:port of local workloads with public routes; peer nodes' edges
	// may reach them.
	PublicTargets []string `json:"publicTargets"`
	// Ordered are the indexes of the build servers that extensions added (ADR 0133). They reach the home's
	// door and hand over an image, and nothing else here.
	Ordered []int `json:"ordered,omitempty"`
}

type MeshPeer struct {
	Index      int      `json:"index"`
	PublicKey  string   `json:"publicKey"`
	Endpoint   string   `json:"endpoint"`
	AllowedIPs []string `json:"allowedIps"`
}

type MeshEnvRule struct {
	LocalSubnet string   `json:"localSubnet"`
	PeerSubnets []string `json:"peerSubnets"`
}

// Proxy forwards TCP from a local name to a service on another node, or from a public
// port of the node to a local service (TCP proxy).
type Proxy struct {
	Name    string   `json:"name"` // container name
	Network string   `json:"network"`
	Aliases []string `json:"aliases"`
	Port    int      `json:"port"`
	Target  string   `json:"target"` // ip:port or name:port to dial
	// PublishPort, when set, publishes Port on all host addresses (TCP proxies). Such
	// proxies have no aliases.
	PublishPort int `json:"publishPort,omitempty"`
	// Protocol is the database protocol the TCP proxy speaks TLS for (postgres, mysql, redis,
	// mongo); empty for raw TCP (ADR 0037).
	Protocol string `json:"protocol,omitempty"`
	// TLSHost is the certificate the proxy presents, which the edge obtains the way TLS says
	// (acme or internal); empty when the proxy has no TLS.
	TLSHost    string `json:"tlsHost,omitempty"`
	TLS        string `json:"tls,omitempty"`
	RequireTLS bool   `json:"requireTls,omitempty"`
}

// Pooler is a connection pooler that shares a database container's network namespace (ADR 0062):
// it listens on the database's own address, so the service's name reaches it on its port from
// every node, and it reaches the database on localhost. It is created again whenever the database
// container is, or restarts.
type Pooler struct {
	Name     string `json:"name"`     // container name
	Workload string `json:"workload"` // the database container whose network it shares
	Image    string `json:"image"`
	// Command is run with sh -c; Env carries its configuration (files it writes before starting).
	Command  string            `json:"command"`
	Env      map[string]string `json:"env"`
	User     string            `json:"user,omitempty"`
	MemoryMB int               `json:"memoryMB,omitempty"`
}

type Volume struct {
	Name string `json:"name"` // docker volume name, e.g. servera-vol-<volume id>
}

// Workload is one container of a deployment.
type Workload struct {
	Name          string `json:"name"` // container name, unique per node
	DeploymentID  string `json:"deploymentId"`
	ServiceID     string `json:"serviceId"`
	EnvironmentID string `json:"environmentId"`
	Replica       int    `json:"replica"`
	Image         string `json:"image"`
	// PullAuth is the X-Registry-Auth that pulls Image from a private registry (ADR 0050). Never
	// part of the hash, logged or written to disk: a changed token must not restart anything.
	PullAuth string   `json:"pullAuth,omitempty"`
	Command  []string `json:"command,omitempty"` // shell form start command, run with sh -c
	// Args, instead of Command, run without a shell (FeatureStartArgs).
	Args []string `json:"args,omitempty"`
	// User and WorkingDir replace the image's own; ShmSizeMB sizes /dev/shm (ADR 0081).
	User       string            `json:"user,omitempty"`
	WorkingDir string            `json:"workingDir,omitempty"`
	ShmSizeMB  int               `json:"shmSizeMB,omitempty"`
	Env        map[string]string `json:"env"`
	Network    string            `json:"network"`
	Aliases    []string          `json:"aliases"` // private DNS names
	Edge       bool              `json:"edge"`    // attach to the edge network (has public routes)
	Mounts     []Mount           `json:"mounts,omitempty"`
	Port       int               `json:"port,omitempty"`
	// WaitForPort makes the health check wait until Port accepts connections (services that
	// receive traffic). Workers without one are healthy once they keep running.
	WaitForPort bool         `json:"waitForPort,omitempty"`
	Healthcheck *Healthcheck `json:"healthcheck,omitempty"`
	Restart     string       `json:"restart"`
	MaxRestarts int          `json:"maxRestarts,omitempty"`
	// TakeoverKey and TakeoverEpoch, on a database with automatic takeover (ADR 0033): the agent
	// does not start it while its gate knows a newer epoch, or while it fenced it. Not part of the
	// hash.
	TakeoverKey   string `json:"takeoverKey,omitempty"`
	TakeoverEpoch uint64 `json:"takeoverEpoch,omitempty"`
	// SyncStandby, on a Postgres primary with a standby, is the standby's application name: the agent
	// makes commits wait for it while it streams, and stops waiting the moment it does not (ADR 0032).
	// Not part of the hash: it changes without restarting the database.
	SyncStandby string  `json:"syncStandby,omitempty"`
	CPUs        float64 `json:"cpus,omitempty"`
	MemoryMB    int     `json:"memoryMB,omitempty"`
	StopTimeout int     `json:"stopTimeout,omitempty"`
	// Function, for a service whose source is code (ADR 0067): Image is the runtime, and the agent
	// runs it on the prepared files, read-only.
	Function *Function `json:"function,omitempty"`
	// ConfigHash changes whenever anything above changes; the agent recreates the
	// container when the hash differs from the running container's label.
	ConfigHash string `json:"configHash"`
}

type Mount struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
}

// Function is what the agent needs to run a function (ADR 0067): its files by hash, which it
// fetches from the control plane and prepares once per server into a volume the function mounts
// read-only, and how to run them.
type Function struct {
	Bundle  string `json:"bundle"`  // sha256 of the files
	Runtime string `json:"runtime"` // bun | node | python
	// Project names the package cache prepares use: a project's functions never read packages
	// another project's prepare wrote.
	Project string `json:"project"`
	Mode    string `json:"mode"` // serve | worker | run
	// Serverless, for a function that serves (ADR 0067, phase 2): this server's agent fronts it with
	// a gateway and runs its instances itself, from none up to MaxInstances.
	Serverless *Serverless `json:"serverless,omitempty"`
}

// Serverless is how the gateway runs a function's instances (ADR 0067).
type Serverless struct {
	// GatewayPort is where the agent listens for the function, on its own address on the
	// function's network; the edge and the function's private name are pointed there.
	GatewayPort int `json:"gatewayPort"`
	// AppPort is the port the function's instances listen on.
	AppPort      int `json:"appPort"`
	MinInstances int `json:"minInstances"`
	MaxInstances int `json:"maxInstances"`
	// Concurrency is how many requests one instance takes at once; more wait for a free one, or
	// for a new instance.
	Concurrency int `json:"concurrency"`
	// PauseAfter and StopAfter are seconds without a request before an instance is paused, then
	// stopped. TimeoutSeconds bounds one request.
	PauseAfter     int `json:"pauseAfter"`
	StopAfter      int `json:"stopAfter"`
	TimeoutSeconds int `json:"timeoutSeconds"`
}

// Function modes: the launcher command a runtime image runs.
const (
	FunctionServe  = "serve"
	FunctionWorker = "worker"
	FunctionRun    = "run"
)

// PrepareFunctionRequest prepares a function's files on a node ahead of starting it, so a
// deployment shows the prepare's output and fails on it before anything is replaced.
type PrepareFunctionRequest struct {
	DeploymentID string   `json:"deploymentId"`
	Image        string   `json:"image"`
	PullAuth     string   `json:"pullAuth,omitempty"`
	Function     Function `json:"function"`
}

// InvokeRequest sends one HTTP request to a function's container (ADR 0067): the dashboard's Test
// panel and servera functions invoke. The agent finds the container by name, on its environment
// network; nothing else can be reached this way.
type InvokeRequest struct {
	Container string            `json:"container"`
	Network   string            `json:"network"`
	Port      int               `json:"port"`
	Method    string            `json:"method"`
	Path      string            `json:"path"` // starts with /, may carry a query
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body,omitempty"`
}

// InvokeResult is the function's answer, its body cut at InvokeMaxBody.
type InvokeResult struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	Truncated  bool              `json:"truncated,omitempty"`
	DurationMS int64             `json:"durationMs"`
}

// InvokeMaxBody is how much of an answer an invocation returns.
const InvokeMaxBody = 256 << 10

// FetchFilesRequest asks for a function's files from a folder of a repository at a commit (or a
// branch's head), with the same credentials a build uses.
type FetchFilesRequest struct {
	DeploymentID string `json:"deploymentId"`
	RepoURL      string `json:"repoUrl"`
	Branch       string `json:"branch,omitempty"`
	Commit       string `json:"commit,omitempty"`
	RootDir      string `json:"rootDir,omitempty"`
	GitToken     string `json:"gitToken,omitempty"`
	GitUser      string `json:"gitUser,omitempty"`
}

// FetchFilesResult is the folder's files, as text, and the commit they are from.
type FetchFilesResult struct {
	Files       []FunctionFile `json:"files"`
	Commit      string         `json:"commit"`
	Message     string         `json:"message"`
	AuthorName  string         `json:"authorName,omitempty"`
	AuthorEmail string         `json:"authorEmail,omitempty"`
}

// FunctionFile is one file of a function.
type FunctionFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// PrepareFunctionResult says whether the files were prepared now or had been already.
type PrepareFunctionResult struct {
	Volume   string `json:"volume"`
	Prepared bool   `json:"prepared"` // false: an earlier prepare is reused
}

type Healthcheck struct {
	Path    string `json:"path"`
	Timeout int    `json:"timeout"` // seconds until the deployment is considered failed
	// Command, instead of a path: run in the container, exit 0 is healthy (ADR 0052).
	Command string `json:"command,omitempty"`
	// Liveness keeps checking after the workload is healthy, and restarts it, as its restart
	// policy allows, when it stops answering (ADR 0052).
	Liveness bool `json:"liveness,omitempty"`
}

// Route sends traffic for Host to the workloads of a deployment.
type Route struct {
	Host      string   `json:"host"`
	Upstreams []string `json:"upstreams"` // container-name:port on the edge network
	TLS       string   `json:"tls"`       // "acme", "internal" or "none"
	// ServiceID and EnvironmentID attribute access logs to the service (empty for the
	// dashboard's own route).
	ServiceID     string `json:"serviceId,omitempty"`
	EnvironmentID string `json:"environmentId,omitempty"`
	// AuthURL, when set, is asked about every request first (forward auth, ADR 0058): a 2xx lets
	// it through, any other answer (a redirect to sign in) goes back to the client as it is. Sent
	// only to agents with FeatureEdgeAuth.
	AuthURL string `json:"authUrl,omitempty"`
	// RateLimit, when set, turns away a client address's requests beyond it with 429 (ADR 0063).
	// An edge without the rate limit module serves the route without it.
	RateLimit *RateLimit `json:"rateLimit,omitempty"`
	// Asleep: the service sleeps (ADR 0066). The edge sends its requests to the agent, which wakes it,
	// waits for it and sends the client back. Upstreams are empty. Sent only to agents with
	// FeatureSleep.
	Asleep bool `json:"asleep,omitempty"`
	// Unavailable: every server running the service has been disconnected for a while. The edge
	// answers 503 at once, saying so, instead of trying the replicas for seconds and failing with
	// an empty 502. Upstreams are empty. Sent only to agents with FeatureUnavailable.
	Unavailable bool `json:"unavailable,omitempty"`
	// Inside: only containers in this server's environment networks are served, never a visitor who
	// comes in at the server's own address (ADR 0115).
	Inside bool `json:"inside,omitempty"`
	// InsideOf narrows Inside to these subnets, those of single environments (ADR 0129). Sent only to
	// agents with FeatureExtensionName.
	InsideOf []string `json:"insideOf,omitempty"`
}

// RateLimit is how many requests one client address may make in a sliding window (ADR 0063).
type RateLimit struct {
	Requests      int `json:"requests" minimum:"1" maximum:"1000000"`
	WindowSeconds int `json:"windowSeconds" minimum:"1" maximum:"3600"`
}

// NodeStatus reports what is actually running.
type NodeStatus struct {
	Revision   int64            `json:"revision"` // last DesiredState revision applied
	Capacity   Capacity         `json:"capacity"`
	Workloads  []WorkloadStatus `json:"workloads"`
	VolumeSize map[string]int64 `json:"volumeSize,omitempty"` // Docker volume name → bytes used
	// Others are the running containers that are no workload: Servera's own, its jobs, and what somebody
	// else runs on the server. Disk is what takes the disk beside the volumes. Older agents send neither.
	Others []OtherContainer `json:"others,omitempty"`
	Disk   *DiskUse         `json:"disk,omitempty"`
	Error  string           `json:"error,omitempty"`
	// EnvNetworks are the environment networks on the node (FeatureNetworkPrune); null until
	// the agent has listed them, so the control plane keeps their subnets.
	EnvNetworks []string `json:"envNetworks"`
	// Takeover is the node's part in automatic takeover (FeatureTakeover); nil when it has none.
	Takeover *TakeoverStatus `json:"takeover,omitempty"`
	// LastRequests is when the edge last served each service, by "<service id>/<environment id>",
	// in Unix seconds (FeatureSleep).
	LastRequests map[string]int64 `json:"lastRequests,omitempty"`
	// NetworkAddrs is the agent's own address on each environment network it is joined to: where
	// the gateway listens for that environment's serverless functions (FeatureGateway).
	NetworkAddrs map[string]string `json:"networkAddrs,omitempty"`
	// Functions are the serverless functions this node's gateway fronts (FeatureGateway).
	Functions []FunctionStatus `json:"functions,omitempty"`
	// MeshHandshakes is when this node last completed a WireGuard handshake with each peer, by
	// the peer's public key, in Unix seconds (0: never). Nil until the agent has read them
	// (ADR 0085): the dashboard shows servers whose private network does not connect.
	MeshHandshakes map[string]int64 `json:"meshHandshakes,omitempty"`
}

// OtherContainer is a running container that is no workload.
type OtherContainer struct {
	Name        string  `json:"name"`
	State       string  `json:"state"` // as Docker says it: running, paused, restarting
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes uint64  `json:"memoryBytes"`
}

// DiskUse is what Docker keeps on the server's disk beside the volumes of services (NodeStatus.VolumeSize),
// in bytes.
type DiskUse struct {
	Images     int64 `json:"images"`
	BuildCache int64 `json:"buildCache"`
	// System is Servera's own volumes: its database, certificates and files.
	System int64 `json:"system"`
	// OtherVolumes are the volumes Servera did not make.
	OtherVolumes int64 `json:"otherVolumes"`
	// Containers is what each container wrote outside its volumes, by its name.
	Containers map[string]int64 `json:"containers,omitempty"`
}

// FunctionStatus is what a gateway reports of one serverless function (ADR 0067).
type FunctionStatus struct {
	ServiceID     string `json:"serviceId"`
	EnvironmentID string `json:"environmentId"`
	DeploymentID  string `json:"deploymentId"`
	Running       int    `json:"running"`
	Paused        int    `json:"paused"`
	Starting      int    `json:"starting"`
	InFlight      int    `json:"inFlight"`
	Queued        int    `json:"queued"`
	LastRequest   int64  `json:"lastRequest,omitempty"` // Unix seconds
	// LastError is why the latest start of an instance failed, while that is recent.
	LastError string `json:"lastError,omitempty"`
	// Since the gateway started: requests answered, those with a 5xx or no answer, and cold starts.
	Requests   int64 `json:"requests"`
	Errors     int64 `json:"errors"`
	ColdStarts int64 `json:"coldStarts"`
	// Recent are the last invocations, newest first.
	Recent []Invocation `json:"recent,omitempty"`
}

// Invocation is one request a gateway passed to a function.
type Invocation struct {
	At         int64  `json:"at"` // Unix milliseconds
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"` // 0: no answer
	DurationMS int64  `json:"durationMs"`
	Cold       bool   `json:"cold,omitempty"`
	Instance   int    `json:"instance"`
}

// Workload states.
const (
	StateStarting = "starting" // created, health check pending
	StateHealthy  = "healthy"  // running and (if configured) passing its health check
	StateExited   = "exited"   // stopped; see ExitCode
	StateFailed   = "failed"   // could not be created/started, or health check timed out
	// StateUnresponsive: running, but failing its liveness check, and not restarted (its policy
	// says never, or the restarts ran out). Back to healthy when it answers again (ADR 0052).
	StateUnresponsive = "unresponsive"
	// StateIdle: a serverless function's instance paused by its gateway while nobody calls it (ADR
	// 0067). Neither healthy nor crashed: its deployment stays live.
	StateIdle = "idle"
)

type WorkloadStatus struct {
	Name         string    `json:"name"`
	DeploymentID string    `json:"deploymentId"`
	State        string    `json:"state"`
	Detail       string    `json:"detail,omitempty"`
	ExitCode     int       `json:"exitCode,omitempty"`
	Restarts     int       `json:"restarts"`
	OOMKilled    bool      `json:"oomKilled,omitempty"`
	StartedAt    time.Time `json:"startedAt"`
	CPUPercent   float64   `json:"cpuPercent"`
	MemoryBytes  uint64    `json:"memoryBytes"`
	// NetRxBytes and NetTxBytes count the container's traffic since it started.
	NetRxBytes uint64 `json:"netRxBytes,omitempty"`
	NetTxBytes uint64 `json:"netTxBytes,omitempty"`
	IP         string `json:"ip,omitempty"` // address on its environment network
	// SilentPort is the port requests go to while nothing there accepts them, although the workload is
	// healthy: it got its address after it was live. Listening are the ports it does listen on, where its
	// image lets the agent look. Older agents leave both empty.
	SilentPort int   `json:"silentPort,omitempty"`
	Listening  []int `json:"listening,omitempty"`
}

// Event is a notable change observed by the agent.
type Event struct {
	Kind         string    `json:"kind"` // die, oom, health_failed, restart
	Name         string    `json:"name"`
	DeploymentID string    `json:"deploymentId"`
	Detail       string    `json:"detail,omitempty"`
	At           time.Time `json:"at"`
}

// Request kinds.
const (
	RequestBuild    = "build"
	RequestLogs     = "logs"
	RequestBackup   = "backup"
	RequestRestore  = "restore"
	RequestExec     = "exec" // one-off command in a new container (pre-deploy, cron)
	RequestImportDB = "import_db"
	// RequestInspectImage pulls an image if needed and reports its exposed ports.
	RequestInspectImage = "inspect_image"
	// RequestStartUpgrade starts the upgrader (ADR 0022): a one-off container of the new release's
	// agent image that runs upgrade.sh and survives the restart of the control plane and the agent.
	RequestStartUpgrade = "start_upgrade"
	// RequestUpgradeStatus reads the upgrader's status and the end of its log.
	RequestUpgradeStatus = "upgrade_status"
	RequestOffsiteUpload = "offsite_upload"
	RequestDeleteBackup  = "delete_backup"
	RequestReadBackup    = "read_backup"
	RequestShipWAL       = "ship_wal"
	RequestPITR          = "pitr_prepare"
	RequestVolumeReceive = "volume_receive"
	RequestExecTTY       = "exec_tty" // interactive command in a running container (ssh, connect)
	RequestRestart       = "restart"  // restart a deployment's containers without rebuilding
	RequestVolumeSend    = "volume_send"
	// Volume backups (ADR 0035).
	RequestVolumeBackup  = "volume_backup"
	RequestVolumeRestore = "volume_restore"
	// MySQL and MariaDB point-in-time recovery (ADR 0036).
	RequestBinlogShip   = "binlog_ship"
	RequestBinlogReplay = "binlog_replay"
	RequestBinlogSearch = "binlog_search"
	// RequestImageReceive and RequestImageSend copy a built image between nodes (ADR 0031).
	RequestImageReceive = "image_receive"
	RequestImageSend    = "image_send"
	// RequestImageGC removes the built images a node no longer needs (ADR 0031).
	RequestImageGC = "image_gc"
	// RequestVolumeGC removes the Docker volumes of deleted volumes, and copies left by moves.
	RequestVolumeGC     = "volume_gc"
	RequestRestoreDrill = "restore_drill" // restore a backup into a throwaway container and verify it
	RequestHTTPLogs     = "http_logs"     // recent edge access log entries of a service
	RequestHTTPMetrics  = "http_metrics"  // per-minute request metrics of a service
	RequestHTTPSummary  = "http_summary"  // how many requests every service got, and how many failed
	RequestExecCapture  = "exec_capture"  // a command in a running container, its output captured (database browser)
	RequestPGRebuild    = "pg_rebuild"    // copy a running Postgres into a new data directory on its volume (ADR 0027)
	RequestPGProbe      = "pg_probe"      // read a Postgres image's major and the clusters on a volume (ADR 0027)
	RequestRedisProbe   = "redis_probe"   // read a Redis/Valkey image and check a volume's data with it (ADR 0027)
	RequestMySQLProbe   = "mysql_probe"   // read a MySQL/MariaDB image and the server that wrote a volume's data (ADR 0027)
	RequestMongoProbe   = "mongo_probe"   // read which MongoDB an image runs (ADR 0027)
	// Automatic takeover (ADR 0033): the control plane's proposer reaches the voters through these.
	RequestTakeoverVote    = "takeover_vote"    // a takeover.Msg for the agent's acceptor
	RequestTakeoverLease   = "takeover_lease"   // how long since the voter heard the primary
	RequestTakeoverPromote = "takeover_promote" // promote the standby, through the gate
	RequestTakeoverForget  = "takeover_forget"  // drop a register's state
	// RequestPrepareFunction fetches a function's files and prepares them (ADR 0067).
	RequestPrepareFunction = "prepare_function"
	RequestInvoke          = "invoke" // one HTTP request to a function's container
	// RequestStartHomeMove starts the program that moves the home away from this server, and
	// RequestStartHomeReceiver the one on the server that becomes it (ADR 0115).
	RequestStartHomeMove     = "start_home_move"
	RequestStartHomeReceiver = "start_home_receiver"
	// RequestHomeCopy says what an old home still keeps on this server; with Delete it is deleted.
	RequestHomeCopy = "home_copy"
	// RequestCheckEdge looks from this server whether another one's edge answers (CheckEdgeRequest).
	RequestCheckEdge = "check_edge"
	// RequestFetchFiles checks out a commit and returns a folder's files: a function's code from
	// a repository (ADR 0067).
	RequestFetchFiles = "fetch_files"
)

// Durable reports whether a request is a finite job that finishes, and reports its result, even
// when the connection that asked for it drops and comes back: builds, image pulls, backups, one-off
// commands. Streams and interactive sessions end with their connection.
func Durable(kind string) bool {
	switch kind {
	case RequestBuild, RequestInspectImage, RequestBackup, RequestRestore, RequestExec, RequestImportDB, RequestOffsiteUpload, RequestPrepareFunction, RequestFetchFiles,
		RequestDeleteBackup, RequestShipWAL, RequestPITR, RequestRestart, RequestRestoreDrill:
		return true
	}
	return Transfer(kind)
}

// StartHomeMoveRequest is all the mover needs: it goes on by itself while the control plane is away.
type StartHomeMoveRequest struct {
	Attempt string `json:"attempt"`
	Token   string `json:"token"` // for the receiver and for both control planes
	Term    int64  `json:"term"`  // the new home's
	// The new home: its name in the installation and its address on the mesh.
	ToName string `json:"toName"`
	ToMesh string `json:"toMesh"`
	// The old one, this server.
	FromID     string `json:"fromId"`
	FromPublic bool   `json:"fromPublic"` // it has an address the others can dial
	// URL is the dashboard's address, for what runs beside the agent there (Servera for Mac).
	URL     string `json:"url,omitempty"`
	Version string `json:"version"`
}

// CheckEdgeRequest asks a server to look at another one's edge as a visitor from elsewhere would.
type CheckEdgeRequest struct {
	Address string `json:"address"` // ip:port
	Host    string `json:"host"`
	// Insecure: the installation makes its own certificates, which nobody outside trusts.
	Insecure bool `json:"insecure,omitempty"`
}

// StartHomeReceiverRequest starts the receiving end.
type StartHomeReceiverRequest struct {
	Attempt string `json:"attempt"`
	Token   string `json:"token"`
	Listen  string `json:"listen"`
	Name    string `json:"name"` // this server's name in the installation
}

// HomeReceiverPort is where the receiver listens on the mesh while a move runs.
const HomeReceiverPort = 51881

// HomeCopyRequest asks about an old home's copy on a server.
type HomeCopyRequest struct {
	// Attempt: take away only what this move left, which never became the home.
	Attempt string `json:"attempt,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// HomeCopy is what an old home left on a server when it moved away.
type HomeCopy struct {
	Present bool  `json:"present"`
	Bytes   int64 `json:"bytes"`
}

// HomeMoverReport is what the mover tells a control plane, the old one or the new one.
type HomeMoverReport struct {
	Attempt string `json:"attempt"`
	Step    string `json:"step"` // check, prepare, hold, switch, start, follow, done
	Detail  string `json:"detail,omitempty"`
	Percent int    `json:"percent,omitempty"`
	// Hold asks that nothing long starts any more; it lapses when it is not asked again.
	Hold            bool   `json:"hold,omitempty"`
	ExpectedSeconds int    `json:"expectedSeconds,omitempty"`
	Error           string `json:"error,omitempty"` // the move ended here, and the old home goes on
}

// HomeMoverAnswer is the control plane's answer.
type HomeMoverAnswer struct {
	Cancelled bool     `json:"cancelled,omitempty"`
	Held      bool     `json:"held,omitempty"`
	WaitsFor  []string `json:"waitsFor,omitempty"` // work under way that a stop would break
	// FromConnected: the old home's agent has reached the new one.
	FromConnected bool  `json:"fromConnected,omitempty"`
	Term          int64 `json:"term"`
}

// Transfer reports whether a request is one end of a copy between two servers. The bytes go over
// the mesh, not over the agents' connections, so a connection that drops and comes back does not
// end it. Each end runs in a container named after what it copies, which the next copy replaces.
func Transfer(kind string) bool {
	switch kind {
	case RequestVolumeReceive, RequestVolumeSend, RequestImageReceive, RequestImageSend:
		return true
	}
	return false
}

// HTTPLogsRequest filters the edge access log of one service. Zero values match all.
type HTTPLogsRequest struct {
	ServiceID     string    `json:"serviceId"`
	EnvironmentID string    `json:"environmentId"`
	Since         time.Time `json:"since,omitzero"`
	Until         time.Time `json:"until,omitzero"`
	Limit         int       `json:"limit"`
	Method        string    `json:"method,omitempty"`
	StatusMin     int       `json:"statusMin,omitempty"`
	StatusMax     int       `json:"statusMax,omitempty"`
	Path          string    `json:"path,omitempty"` // substring of the request URI
	RequestID     string    `json:"requestId,omitempty"`
}

// HTTPLogEntry is one request handled by a node's edge proxy.
type HTTPLogEntry struct {
	TS         time.Time `json:"ts"`
	Node       string    `json:"node,omitempty"`
	Host       string    `json:"host"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Proto      string    `json:"proto"`
	Status     int       `json:"status"`
	DurationMS float64   `json:"durationMs"`
	Bytes      int64     `json:"bytes"`
	ClientIP   string    `json:"clientIp"`
	UserAgent  string    `json:"userAgent,omitempty"`
	RequestID  string    `json:"requestId,omitempty"`
}

type HTTPMetricsRequest struct {
	ServiceID     string    `json:"serviceId"`
	EnvironmentID string    `json:"environmentId"`
	Since         time.Time `json:"since"`
}

// DomainCheckPath is what the control plane asks a domain for to see whether it leads here through
// Cloudflare. The edge answers it in the app's place, and it counts as nobody's visit.
const DomainCheckPath = "/.well-known/servera/check"

// EdgeMarkHeader is where an edge says which server's it is (DesiredState.EdgeMark), on DomainCheckPath.
const EdgeMarkHeader = "Servera-Edge"

// ChallengeHeader marks a certificate check that one server passes on to another (DesiredState.EdgePeers),
// which answers it or not, and asks nobody else.
const ChallengeHeader = "Servera-Challenge"

// HTTPLatencyBoundsMS are the upper bounds of the latency histogram buckets; one more
// bucket counts slower requests. Buckets from several nodes add up.
var HTTPLatencyBoundsMS = []float64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

// HTTPMetricBucket aggregates the requests of one service in one minute on one node.
type HTTPMetricBucket struct {
	Minute        time.Time `json:"minute"`
	Requests      int       `json:"requests"`
	Status        [6]int    `json:"status"` // by class: [1]=1xx … [5]=5xx
	DurationSumMS float64   `json:"durationSumMs"`
	Histogram     []int     `json:"histogram"` // len(HTTPLatencyBoundsMS)+1
}

// HTTPSummaryRequest asks for the requests of every service since Since, and among them those since
// RecentSince. An agent from before it answers with an error.
type HTTPSummaryRequest struct {
	Since       time.Time `json:"since"`
	RecentSince time.Time `json:"recentSince"`
}

// HTTPSummary counts one service's requests on one node; a request failed when it was answered with
// a 5xx status.
type HTTPSummary struct {
	ServiceID      string `json:"serviceId"`
	EnvironmentID  string `json:"environmentId"`
	Requests       int    `json:"requests"`
	Failed         int    `json:"failed"`
	RecentRequests int    `json:"recentRequests"`
	RecentFailed   int    `json:"recentFailed"`
}

// ImportDBRequest copies a whole database from a source URL (e.g. a Railway public
// database URL) into a running database container, streaming dump → restore.
type ImportDBRequest struct {
	Engine    string            `json:"engine"`
	Container string            `json:"container"`
	Env       map[string]string `json:"env"`
	SourceURL string            `json:"sourceUrl,omitempty"`
	// Upload is a dump that the control plane has received (dbengine.Dump), in place of SourceURL.
	Upload *Upload `json:"upload,omitempty"`
}

// Upload is a file on the control plane, which the agent downloads for as long as the request runs.
type Upload struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

// ExecCaptureRequest runs a command in a running container with the given environment and
// stdin, and returns what it printed. Each stream keeps at most MaxBytes (default 4 MiB).
type ExecCaptureRequest struct {
	Container string            `json:"container"`
	Cmd       []string          `json:"cmd"`
	Env       map[string]string `json:"env,omitempty"`
	Stdin     string            `json:"stdin,omitempty"`
	MaxBytes  int               `json:"maxBytes,omitempty"`
}

type ExecCaptureResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exitCode"`
	Truncated bool   `json:"truncated"` // stdout was longer than MaxBytes
}

// ImportUntouched begins the error of an import that failed before it changed the database: of one into
// MySQL, and of any engine's from an Upload.
const ImportUntouched = "nothing was changed: "

// ImportDBResult is what an import verified: the rows of each table (documents of each
// collection, keys of a Redis database) on the source and on the copy, -1 where a side could not
// be counted. Older agents answer without it.
// PGRebuildRequest copies the running Postgres in Container into a new cluster: a temporary
// container of Image, on the same network and volume, initialises PGData with InitDBArgs and
// loads every database, role and grant from it, then stops. Args are the extra start options
// (shared_preload_libraries and the extensions' settings) the data needs to load.
type PGRebuildRequest struct {
	Container  string   `json:"container"`
	Image      string   `json:"image"`
	PGData     string   `json:"pgdata"`
	InitDBArgs string   `json:"initdbArgs"`
	Args       []string `json:"args,omitempty"`
}

type PGRebuildResult struct {
	Counts []ImportCount `json:"counts"`
}

// PGProbeRequest asks what a Postgres image is and, with a volume, which clusters the volume holds
// and which directory the image would open. The volume is mounted read-only.
type PGProbeRequest struct {
	Image     string `json:"image"`
	Volume    string `json:"volume,omitempty"`
	MountPath string `json:"mountPath,omitempty"`
	PGData    string `json:"pgdata,omitempty"` // the deployment's PGDATA; empty keeps the image's
}

type PGProbeResult struct {
	Major      string   `json:"major"`   // PG_MAJOR, or read from postgres --version
	Version    string   `json:"version"` // postgres --version
	Musl       bool     `json:"musl"`
	Bash       bool     `json:"bash"`
	PGData     string   `json:"pgdata"` // the directory the image would open
	Extensions []string `json:"extensions"`
	// Preload are the libraries the image itself loads at start (its postgresql.conf.sample or
	// its command), which a start command must keep: Citus, for one, does not start without.
	Preload  []string    `json:"preload"`
	Clusters []PGCluster `json:"clusters"`
}

// RedisProbeRequest asks what a Redis or Valkey image is and whether it can load the data on a
// volume (mounted read-only).
type RedisProbeRequest struct {
	Image  string `json:"image"`
	Volume string `json:"volume,omitempty"`
}

type RedisProbeResult struct {
	Server  string `json:"server"`  // valkey-server or redis-server
	Version string `json:"version"` // e.g. 9.2.1
	Bundle  bool   `json:"bundle"`  // the image loads its modules through bundle-docker-entrypoint.sh
	// Entrypoint: the image has the official docker-entrypoint.sh, which drops to its own user.
	Entrypoint bool     `json:"entrypoint"`
	Modules    []string `json:"modules"` // module files the image ships
	// The snapshot the server would load first (the AOF's base, else dump.rdb), as a path on the
	// volume, its header, and whether the image's own check-rdb reads it.
	RDB      string `json:"rdb,omitempty"`
	RDBMagic string `json:"rdbMagic,omitempty"`
	RDBOK    bool   `json:"rdbOk"`
	RDBError string `json:"rdbError,omitempty"`
}

// MySQLProbeRequest asks what a MySQL or MariaDB image runs and which server wrote the data on a
// volume (mounted read-only).
type MySQLProbeRequest struct {
	Image  string `json:"image"`
	Volume string `json:"volume,omitempty"`
}

type MySQLProbeResult struct {
	Flavor  string `json:"flavor"`  // mysql or mariadb
	Version string `json:"version"` // e.g. 9.7.4
	// The data's: its flavor ("" for an empty volume) and the version that last opened it ("" when
	// it does not say: MySQL before 8.0.35 kept no history).
	DataFlavor  string `json:"dataFlavor,omitempty"`
	DataVersion string `json:"dataVersion,omitempty"`
}

// MongoProbeRequest asks which MongoDB an image runs. Its data says nothing without a server, so the
// running database is asked about that.
type MongoProbeRequest struct {
	Image string `json:"image"`
}

type MongoProbeResult struct {
	Version string `json:"version"` // e.g. 9.0.9
}

// PGCluster is a data directory found on a volume.
type PGCluster struct {
	Dir   string `json:"dir"`
	Major string `json:"major"`
}

type ImportDBResult struct {
	Counts []ImportCount `json:"counts"`
	// Warnings are what the copy left out or could not do, for the import log.
	Warnings []string `json:"warnings,omitempty"`
}

type ImportCount struct {
	Name   string `json:"name"`
	Source int64  `json:"source"`
	Target int64  `json:"target"`
}

type Request struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// BuildRequest builds an image from a Git repository.
type BuildRequest struct {
	DeploymentID   string            `json:"deploymentId"`
	RepoURL        string            `json:"repoUrl"`
	Branch         string            `json:"branch"`
	Commit         string            `json:"commit,omitempty"` // exact commit; empty = branch head
	RootDir        string            `json:"rootDir,omitempty"`
	Builder        string            `json:"builder"`
	DockerfilePath string            `json:"dockerfilePath,omitempty"`
	BuildCommand   string            `json:"buildCommand,omitempty"`
	StartCommand   string            `json:"startCommand,omitempty"`
	StaticDir      string            `json:"staticDir,omitempty"`   // static builder: the directory to serve
	SPAFallback    bool              `json:"spaFallback,omitempty"` // static builder: unknown paths get index.html
	Env            map[string]string `json:"env"`                   // available to the build as variables/secrets
	Image          string            `json:"image"`
	GitToken       string            `json:"gitToken,omitempty"`
	// GitUser is the username beside GitToken: x-access-token (GitHub, and the default), oauth2
	// (GitLab), the token's owner (Gitea, Forgejo) (ADR 0044).
	GitUser string `json:"gitUser,omitempty"`
	// CacheID keeps this service's build caches apart from every other service's.
	CacheID string `json:"cacheId,omitempty"`
	// ArchiveID, when set, builds from an uploaded source archive (servera up) instead of Git.
	ArchiveID     string `json:"archiveId,omitempty"`
	ArchiveSHA256 string `json:"archiveSha256,omitempty"`
}

type BuildResult struct {
	Image  string `json:"image"`
	Commit string `json:"commit"`
	// Message is the commit subject, shown in the deployment list.
	Message string `json:"message"`
	// The commit's author, as Git records it: the deployment list shows who changed what.
	AuthorName  string `json:"authorName,omitempty"`
	AuthorEmail string `json:"authorEmail,omitempty"`
	// CodeConfig is the source's railway.json/railway.toml, if any; its deploy settings
	// override the service's for this deployment.
	CodeConfig *model.CodeConfig `json:"codeConfig,omitempty"`
	// Release is the release: line of the source's Procfile, where the Procfile counts: Railpack built it,
	// and not as a static site.
	Release string `json:"release,omitempty"`
	// OwnStart is set beside it when the app starts with another command than the Procfile's.
	OwnStart bool `json:"ownStart,omitempty"`
}

// LogsRequest streams runtime logs of a deployment's containers.
type LogsRequest struct {
	DeploymentID string `json:"deploymentId"`
	Tail         int    `json:"tail"`
	Follow       bool   `json:"follow"`
	Since        string `json:"since,omitempty"`
}

// LogLine is sent as Progress data for builds and log streams.
type LogLine struct {
	TS     time.Time `json:"ts"`
	Stream string    `json:"stream"` // build, stdout, stderr, system
	Line   string    `json:"line"`
	Source string    `json:"source,omitempty"` // container name
}

// ShippedLog is one line of a workload's output, shipped to the control plane as it is written.
type ShippedLog struct {
	TS            time.Time `json:"ts"`
	ServiceID     string    `json:"serviceId"`
	EnvironmentID string    `json:"environmentId"`
	DeploymentID  string    `json:"deploymentId"`
	Replica       string    `json:"replica"` // container name
	Stream        string    `json:"stream"`  // stdout, stderr
	Line          string    `json:"line"`
}

// ExecRequest runs a one-off container (pre-deploy command, cron run).
type ExecRequest struct {
	Name      string            `json:"name"`
	Image     string            `json:"image"`
	ServiceID string            `json:"serviceId,omitempty"` // as InspectImageRequest.ServiceID
	PullAuth  string            `json:"pullAuth,omitempty"`  // as Workload.PullAuth
	Command   []string          `json:"command"`
	Args      []string          `json:"args,omitempty"` // as Workload.Args
	Env       map[string]string `json:"env"`
	Network   string            `json:"network"`
	// Subnet is the network's routable subnet on multi-node installs; the agent creates the
	// network if this is the environment's first container on the node.
	Subnet   string  `json:"subnet,omitempty"`
	Mounts   []Mount `json:"mounts,omitempty"`
	Timeout  int     `json:"timeout"`
	MemoryMB int     `json:"memoryMB,omitempty"`
	CPUs     float64 `json:"cpus,omitempty"` // the service's CPU limit, as its containers have
	// User, WorkingDir and ShmSizeMB: the service's own, as its containers have (ADR 0081).
	User       string `json:"user,omitempty"`
	WorkingDir string `json:"workingDir,omitempty"`
	ShmSizeMB  int    `json:"shmSizeMB,omitempty"`
	// Function runs a function once (its cron) instead of Command (ADR 0067).
	Function *Function `json:"function,omitempty"`
	// SkipIfRunning answers StillRunning when a container of this name runs, as a cron run does that
	// a restarted control plane knows nothing of; without it the agent lets that one end first. An agent
	// without FeatureExecWaits ends it and starts over.
	SkipIfRunning bool `json:"skipIfRunning,omitempty"`
	// EndRunning asks the one that runs to end instead of waiting for it.
	EndRunning bool `json:"endRunning,omitempty"`
}

type ExecResult struct {
	ExitCode     int  `json:"exitCode"`
	StillRunning bool `json:"stillRunning,omitempty"`
}

// BackupRequest takes a backup of a database service: a logical dump (engine postgres,
// mysql, redis, mongo) or a physical base backup for PITR (engine postgres-base).
type BackupRequest struct {
	BackupID  string            `json:"backupId"`
	Engine    string            `json:"engine"`
	Container string            `json:"container"` // running database container
	Env       map[string]string `json:"env"`
	Target    string            `json:"target"` // path under the node's backup directory
	// Offsite, when set, receives an encrypted copy right after the local backup.
	Offsite    *offsite.Target `json:"offsite,omitempty"`
	OffsiteKey string          `json:"offsiteKey,omitempty"`
}

type BackupResult struct {
	Location  string `json:"location"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	// OffsiteError is set when the local backup succeeded but the off-site copy did not;
	// the control plane retries the upload.
	OffsiteError string `json:"offsiteError,omitempty"`
	// BinlogFile and BinlogPos are where a MySQL or MariaDB dump stands in the binary log, when the
	// log is on: point-in-time recovery replays from there (ADR 0036).
	BinlogFile string `json:"binlogFile,omitempty"`
	BinlogPos  int64  `json:"binlogPos,omitempty"`
}

// OffsiteUploadRequest (re)uploads an existing local backup file.
type OffsiteUploadRequest struct {
	Location string         `json:"location"`
	Key      string         `json:"key"`
	Target   offsite.Target `json:"target"`
}

// OffsiteRef points at an off-site copy and carries the key needed to decrypt it.
type OffsiteRef struct {
	Target   offsite.Target `json:"target"`
	Key      string         `json:"key"`
	Identity string         `json:"identity"`
}

type RestoreRequest struct {
	BackupID  string            `json:"backupId"`
	Engine    string            `json:"engine"`
	Container string            `json:"container"`
	Env       map[string]string `json:"env"`
	Location  string            `json:"location"`
	SHA256    string            `json:"sha256"`
	// Offsite is used when the local file is missing (e.g. the node was replaced).
	Offsite *OffsiteRef `json:"offsite,omitempty"`
	// KeepAccounts leaves the database's own accounts as they are: the backup is another
	// environment's, and its accounts have other passwords. An older agent ignores it.
	KeepAccounts bool `json:"keepAccounts,omitempty"`
}

// RestoreDrillRequest restores a backup into a throwaway container of the same image.
type RestoreDrillRequest struct {
	BackupID string      `json:"backupId"`
	Engine   string      `json:"engine"`
	Image    string      `json:"image"`
	Location string      `json:"location"`
	SHA256   string      `json:"sha256"`
	Offsite  *OffsiteRef `json:"offsite,omitempty"`
	// PreferOffsite restores from the off-site copy even when the local file exists, which
	// exercises the disaster-recovery path.
	PreferOffsite bool `json:"preferOffsite"`
	MemoryMB      int  `json:"memoryMB,omitempty"`
}

type RestoreDrillResult struct {
	Source     string `json:"source"` // local | off-site
	SizeBytes  int64  `json:"sizeBytes"`
	Tables     int    `json:"tables"` // tables or collections
	Rows       int64  `json:"rows"`   // rows, documents or keys (estimates)
	DurationMS int64  `json:"durationMs"`
}

// DeleteBackupRequest removes a backup locally and off-site.
type DeleteBackupRequest struct {
	Location   string          `json:"location"`
	Offsite    *offsite.Target `json:"offsite,omitempty"`
	OffsiteKey string          `json:"offsiteKey,omitempty"`
}

// ReadBackupRequest reads a piece of a backup's local file: a download goes through the control
// plane, which asks for the next piece only once the person's browser has taken the last.
type ReadBackupRequest struct {
	Location string `json:"location"`
	Offset   int64  `json:"offset"`
	Length   int    `json:"length"` // at most ReadBackupMax
}

// ReadBackupMax keeps a piece well under the largest message of an agent's connection.
const ReadBackupMax = 4 << 20

type ReadBackupResult struct {
	Size int64  `json:"size"` // of the whole file
	Data []byte `json:"data"` // empty past its end
}

// ShipWALRequest copies archived WAL segments of a Postgres container off-site and
// prunes local segments older than RetainDays.
type ShipWALRequest struct {
	Container  string          `json:"container"`
	ArchiveDir string          `json:"archiveDir"`
	Offsite    *offsite.Target `json:"offsite,omitempty"`
	Prefix     string          `json:"prefix"` // off-site key prefix, e.g. wal/<env>/<service>
	RetainDays int             `json:"retainDays"`
	// PruneThrough, for a standby's archive (ADR 0032), removes every segment whose name sorts at
	// or before it: its database has shipped them off-site. Nothing is uploaded with it.
	PruneThrough string `json:"pruneThrough,omitempty"`
	// WindowDays keeps the WAL from the newest base backup taken before the recovery window's
	// start (ADR 0047), and replaces RetainDays's age-based pruning on agents that know it.
	WindowDays int `json:"windowDays,omitempty"`
}

type ShipWALResult struct {
	Shipped     int    `json:"shipped"`
	LastShipped string `json:"lastShipped"` // a segment's name, without .gz
	Pruned      int    `json:"pruned"`
	// Compressed and ArchiveBytes come from agents that compress the archive (ADR 0047).
	Compressed   int   `json:"compressed,omitempty"`
	ArchiveBytes int64 `json:"archiveBytes,omitempty"`
	// OffsitePruned is how many off-site WAL files outside the recovery window were deleted this
	// round; OffsitePruneError why that stopped early (ADR 0047, off-site amendment).
	OffsitePruned     int    `json:"offsitePruned,omitempty"`
	OffsitePruneError string `json:"offsitePruneError,omitempty"`
	// WholeSince is set when a part of the WAL after the oldest base backup is missing: no base backup
	// from before this moment leads up to now.
	WholeSince *time.Time `json:"wholeSince,omitempty"`
}

// PITRRequest prepares a new, empty Postgres volume so that the database starts by
// recovering a base backup up to TargetTime and then promotes.
type PITRRequest struct {
	Image      string `json:"image"`  // Postgres image of the new service
	Volume     string `json:"volume"` // docker volume of the new service
	MountPath  string `json:"mountPath"`
	PGData     string `json:"pgdata"`
	TargetTime string `json:"targetTime"` // RFC 3339
	// TargetLSN, when set, is the first record that is not replayed: a copy from right before a
	// table was dropped (ADR 0107). Agents from before it recover to TargetTime.
	TargetLSN string `json:"targetLsn,omitempty"`
	// Base backup: local file, or off-site copy when missing locally.
	BaseLocation string      `json:"baseLocation"`
	BaseSHA256   string      `json:"baseSha256"`
	BaseOffsite  *OffsiteRef `json:"baseOffsite,omitempty"`
	// WAL: from the source container's archive if it is running, and what is missing there from
	// off-site storage.
	SourceContainer  string          `json:"sourceContainer,omitempty"`
	SourceArchiveDir string          `json:"sourceArchiveDir"`
	WALOffsite       *offsite.Target `json:"walOffsite,omitempty"`
	WALPrefix        string          `json:"walPrefix,omitempty"`
	Identity         string          `json:"identity,omitempty"`
	// ToEnd replays all available WAL instead of stopping at TargetTime (used when the
	// target is later than the newest archived WAL).
	ToEnd bool `json:"toEnd,omitempty"`
}

type PITRResult struct {
	WALSegments int `json:"walSegments"`
	// Short: a part of the WAL is missing and the new database ends before the target, at Reached, the
	// last change it holds, when that is known.
	Short   bool       `json:"short,omitempty"`
	Reached *time.Time `json:"reached,omitempty"`
}

// What a request ends with whose agent went away in the middle of it: how far the work came, nobody knows.
const (
	AgentGone      = "agent disconnected"
	AgentRestarted = "the agent restarted"
)

// Result ends a request.
type Result struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

type InspectImageRequest struct {
	Image string `json:"image"`
	// ServiceID is the service that will run the image: the agent refuses it another one's build. An
	// older control plane leaves it empty.
	ServiceID string `json:"serviceId,omitempty"`
	// PullAuth pulls from a private registry (ADR 0050).
	PullAuth string `json:"pullAuth,omitempty"`
	// Pull pulls the tag even when the node has an image of that name: the deployment takes the
	// newest image the tag names (ADR 0029). Without it, an image already present is used.
	Pull bool `json:"pull,omitempty"`
	// Copies says which copies of the image already on the server the service may run without the
	// registry handing it over. Nil: any (one workspace, or an older control plane).
	Copies *ImageCopies `json:"copies,omitempty"`
}

// ImageCopies is what a workspace may run of the images other workspaces brought to a server (ADR 0050).
type ImageCopies struct {
	// Known are the digests of the image's repository that the workspace has run before.
	Known []string `json:"known,omitempty"`
	// Unasked allows a copy when the registry cannot be asked (it is down, or limits pulls): no other
	// workspace signs in to it.
	Unasked bool `json:"unasked,omitempty"`
}

type InspectImageResult struct {
	ExposedPorts []int `json:"exposedPorts"`
	// Volumes are the folders the image declares as its data (VOLUME). Older agents leave it empty.
	Volumes []string `json:"volumes,omitempty"`
	// Digest is the registry digest of the image ("sha256:…"), when the node knows it: the
	// deployment then runs exactly that image everywhere. Older agents leave it empty.
	Digest string `json:"digest,omitempty"`
	// Architecture is the processor the image was built for ("amd64", "arm64"). Older agents
	// leave it empty.
	Architecture string `json:"architecture,omitempty"`
}

// VolumeReceiveRequest starts a receiver that writes an incoming tar stream into an empty
// volume. It returns once the transfer finished and was verified.
// TransferProgress starts the lines a volume's sender prints every two seconds while it sends: the
// bytes sent so far and the bytes there are to send. The agent passes them on as the request's log,
// and the control plane shows a move's copy as it goes (ADR 0090).
const TransferProgress = "progress "

type VolumeReceiveRequest struct {
	Volume string `json:"volume"`
	Listen string `json:"listen"` // mesh ip:port
	Token  string `json:"token"`
	// Replace allows overwriting a stale copy left on this node by an earlier move.
	Replace bool `json:"replace,omitempty"`
}

// VolumeSendRequest streams a volume to a receiver over the mesh.
type VolumeSendRequest struct {
	Volume string `json:"volume"`
	Target string `json:"target"` // receiver ip:port
	Token  string `json:"token"`
}

// ImageReceiveRequest starts a receiver for one image copy on the node's mesh address. The stream
// is written to disk and loaded into Docker only when its SHA-256 matches the sender's.
type ImageReceiveRequest struct {
	Image  string `json:"image"` // the name the image must have once loaded
	Listen string `json:"listen"`
	Token  string `json:"token"`
}

// ImageGCRequest names the built images (servera/<service>:<deployment>) a node must keep; the
// others older than MinAgeSeconds are removed, unless a container (even a stopped one) uses them.
type ImageGCRequest struct {
	Keep          []string `json:"keep"`
	MinAgeSeconds int      `json:"minAgeSeconds"`
}

// ImageGCResult lists what was removed and how much space it held.
type ImageGCResult struct {
	Removed []string `json:"removed"`
	Bytes   int64    `json:"bytes"`
	Kept    int      `json:"kept"`
}

// VolumeGCRequest names the Docker volumes (servera-vol-<id>) a node must remove. Only the names
// given are touched, and Docker refuses one a container still uses.
type VolumeGCRequest struct {
	Remove []string `json:"remove"`
}

// VolumeGCResult says what happened to each name: removed, or not on this node at all.
type VolumeGCResult struct {
	Removed []string `json:"removed"`
	Missing []string `json:"missing"`
	Bytes   int64    `json:"bytes"`
	// Failed maps a name to why it stays (in use, for one).
	Failed map[string]string `json:"failed,omitempty"`
}

// ImageSendRequest streams an image (docker save) to a receiver over the mesh.
type ImageSendRequest struct {
	Image  string `json:"image"`
	Target string `json:"target"` // receiver ip:port
	Token  string `json:"token"`
}

type VolumeTransferResult struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// ExecTTYRequest runs an interactive command inside a running workload container. Output
// arrives as Progress frames whose lines have Stream "b64" and base64 data; input and
// terminal resizes are sent as Input frames with the same request id.
type ExecTTYRequest struct {
	Container string   `json:"container"`
	Cmd       []string `json:"cmd"`
	TTY       bool     `json:"tty"`
	Cols      uint     `json:"cols,omitempty"`
	Rows      uint     `json:"rows,omitempty"`
	// LeaveNothing: whatever the command started ends with the session, also in the background (ADR
	// 0108). An agent from before this only lets go of the command.
	LeaveNothing bool `json:"leaveNothing,omitempty"`
}

// Input is stdin data, a terminal resize or end-of-input for an interactive request.
type Input struct {
	Data []byte `json:"data,omitempty"`
	Cols uint   `json:"cols,omitempty"`
	Rows uint   `json:"rows,omitempty"`
	EOF  bool   `json:"eof,omitempty"`
}

type RestartRequest struct {
	DeploymentID string `json:"deploymentId"`
}

// StartUpgradeRequest starts the upgrader on a node. Images are pinned by digest; AgentOnly
// upgrades a node without a control plane.
type StartUpgradeRequest struct {
	Version     string `json:"version"`
	ServerImage string `json:"serverImage,omitempty"`
	AgentImage  string `json:"agentImage"`
	AgentOnly   bool   `json:"agentOnly,omitempty"`
}

// UpgradeStatus is the upgrader's status file, the end of its log, and whether it still runs.
type UpgradeStatus struct {
	State     string `json:"state" enum:"running,succeeded,rolled-back,failed"` // "" when none ran
	Step      string `json:"step"`
	Detail    string `json:"detail"`
	Version   string `json:"version"`
	From      string `json:"from"`
	StartedAt string `json:"startedAt"`
	UpdatedAt string `json:"updatedAt"`
	// Running: the upgrader's container still runs. A "running" state without it stopped without
	// a result.
	Running bool   `json:"running"`
	Log     string `json:"log"`
}

// FeatureUpgrader: the agent can start the upgrader (ADR 0022).
const FeatureUpgrader = "upgrader"

// FeatureImageCopy: the agent copies images to and from other nodes (ADR 0031).
const FeatureImageCopy = "image-copy"

// FeatureImageNames: the agent refuses a copied image that brings any name but its own, so it takes one
// from a build server (ADR 0120).
const FeatureImageNames = "image-names"

// FeatureSupervised: the agent knows the restart policy "supervised" (Docker's "no", restarted by
// the agent while desired), which a database with a standby needs (ADR 0032).
const FeatureSupervised = "supervised"

// FeatureNetworkPrune: the agent removes the networks of environments gone from its node and
// reports the ones it has (NodeStatus.EnvNetworks), so their subnets can be handed out again.
const FeatureNetworkPrune = "network-prune"

// FeatureImageGC: the agent removes built images the control plane no longer keeps (ADR 0031).
const FeatureImageGC = "image-gc"

// FeatureVolumeGC: the agent removes the Docker volumes the control plane names (volume_gc).
const FeatureVolumeGC = "volume-gc"

// FeatureTakeover: the agent votes on database registers and guards their primaries (ADR 0033).
const FeatureTakeover = "takeover"

// FeatureStartArgs: the agent runs Workload.Args and ExecRequest.Args without a shell. An older one
// would ignore them and run the image's own command, so it gets them as a shell command.
const FeatureStartArgs = "start-args"

// FeatureStaticBuild: the agent knows the static builder and its settings (ADR 0048). An older
// agent would build such a service with plain Railpack and ignore the folder to serve.
const FeatureStaticBuild = "static-build"

// FeatureEdgeAuth: the agent's edge asks Route.AuthURL before passing a request (ADR 0058). An
// older agent would ignore it and serve a protected domain to anyone, so it gets no such route.
const FeatureEdgeAuth = "edge-auth"

// FeatureSleep: the agent reports LastRequests and wakes asleep routes (ADR 0066).
const FeatureSleep = "sleep"

// FeatureUnavailable: the edge answers a Route marked Unavailable itself (503).
const FeatureUnavailable = "unavailable"

// FeatureTunnel: the agent runs a Cloudflare Tunnel connector and its edge serves behind it (ADR 0086).
const FeatureTunnel = "tunnel"

// FeatureFunctions: the agent prepares and runs functions (ADR 0067).
const FeatureFunctions = "functions"

// FeatureGateway: the agent fronts serverless functions with its gateway (ADR 0067, phase 2).
const FeatureGateway = "gateway"

// EventWake, from the agent: a request reached a service that sleeps; Name is "<service id>/<environment id>".
const EventWake = "wake"

// FeaturePooler: the agent runs DesiredState.Poolers (ADR 0062).
const FeaturePooler = "pooler"

// FeatureServerURL: the agent follows DesiredState.ControlPlane to the dashboard's new address and
// serves GET /api/agent/whoami checks (ADR 0095).
const FeatureServerURL = "server-url"

// FeatureWildcardCert: the agent's edge takes DesiredState.Wildcard (ADR 0094).
const FeatureWildcardCert = "wildcard-cert"

// FeatureJobs: the agent says in its Hello which finite jobs it knows.
const FeatureJobs = "jobs"

// FeatureExecWaits: the agent never starts a one-off command over one of the same name that runs.
const FeatureExecWaits = "exec-waits"

// FeatureHome: the agent keeps the home's term and its last mesh, runs the home's door on the mesh,
// and moves the home or takes it in (ADR 0115).
const FeatureHome = "home"

// FeatureUploads: the agent takes the data of a database or a volume from an Upload (ADR 0123).
const FeatureUploads = "uploads"

// FeatureStorageName: the agent's edge answers to EdgeAliases, and serves a Route that is Inside to the
// environment networks alone, so it can be given StoragePrivateHost (ADR 0127).
const FeatureStorageName = "storage-name"

// StoragePrivateHost is where the apps on every server reach the buckets, at the edge inside their own
// networks. A service's name has no dots, so none can take it (ADR 0127).
const StoragePrivateHost = "s3.storage.servera.internal"

// FeatureExtensionName: the agent's edge answers to Network.EdgeAliases, and keeps a Route to its InsideOf,
// so extensions run there and reach Servera at ExtensionsPrivateHost (ADR 0129).
const FeatureExtensionName = "extension-name"

// ExtensionsPrivateHost is where an extension calls Servera, at the edge inside its own network and in no
// other (ADR 0129).
const ExtensionsPrivateHost = "api.extensions.servera.internal"

// VolumeReceivePort and ImageReceivePort are the first ports a server receives a volume or an image on, on
// its mesh address while the copy runs; TransferPorts is how many there are of each. The mesh firewall lets
// servers reach no others (servers.md): a new port is opened by one release and used by a later one.
const (
	VolumeReceivePort = 51900
	ImageReceivePort  = 52000
	TransferPorts     = 256
)

// HomeDoorPort is where the home answers the installation's other servers, on its mesh address.
const HomeDoorPort = 51880

// WildcardCert is one certificate for Domain and *.Domain, its DNS challenge answered at an acme-dns
// server: the free name's service (ADR 0094).
type WildcardCert struct {
	Domain  string  `json:"domain"`
	ACMEDNS ACMEDNS `json:"acmeDns"`
}

// ACMEDNS is an account at an acme-dns server, as Caddy's acmedns module takes it.
type ACMEDNS struct {
	ServerURL string `json:"serverUrl"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	Subdomain string `json:"subdomain"`
}

// VolumeBackupRequest archives an app's volume into the node's backup directory (ADR 0035).
type VolumeBackupRequest struct {
	BackupID string `json:"backupId"`
	Volume   string `json:"volume"` // the Docker volume
	Target   string `json:"target"` // path under the node's backup directory
	// Pause freezes the containers using the volume while it is copied, so every file is as it
	// was at one moment.
	Pause      bool            `json:"pause,omitempty"`
	Offsite    *offsite.Target `json:"offsite,omitempty"`
	OffsiteKey string          `json:"offsiteKey,omitempty"`
}

type VolumeBackupResult struct {
	BackupResult
	Files int `json:"files"`
	// Changed lists files whose size or time changed while they were copied (not paused).
	Changed []string `json:"changed,omitempty"`
	Skipped int      `json:"skipped,omitempty"` // sockets, devices, pipes
}

// VolumeRestoreRequest replaces a volume's contents with a backup: the containers using it stop
// for the restore and start again after it.
type VolumeRestoreRequest struct {
	BackupID string      `json:"backupId"`
	Volume   string      `json:"volume"`
	Location string      `json:"location"`
	SHA256   string      `json:"sha256"`
	Offsite  *OffsiteRef `json:"offsite,omitempty"`
	// Upload is an archive that the control plane has received, in place of a backup's file.
	Upload *Upload `json:"upload,omitempty"`
}

// BinlogShipRequest copies a MySQL or MariaDB database's closed binary log files into the node's
// backup directory and off-site (ADR 0036), rotating the log first when it grew.
type BinlogShipRequest struct {
	Container  string `json:"container"`
	ArchiveDir string `json:"archiveDir"` // under the node's backup directory
	LastFile   string `json:"lastFile"`   // the last file already copied
	// FreshSize is the size of the log right after the last rotation: bigger means new writes.
	FreshSize int64 `json:"freshSize"`
	// Flush rotates the log whatever its size (before a restore, to copy the newest writes).
	Flush         bool            `json:"flush,omitempty"`
	Offsite       *offsite.Target `json:"offsite,omitempty"`
	OffsitePrefix string          `json:"offsitePrefix,omitempty"`
}

type BinlogFile struct {
	Name         string `json:"name"`
	Location     string `json:"location"`
	SizeBytes    int64  `json:"sizeBytes"`
	SHA256       string `json:"sha256"`
	FirstAt      int64  `json:"firstAt"` // Unix seconds of its first event (0: none)
	LastAt       int64  `json:"lastAt"`
	OffsiteKey   string `json:"offsiteKey,omitempty"`
	OffsiteError string `json:"offsiteError,omitempty"`
}

type BinlogShipResult struct {
	Enabled   bool         `json:"enabled"` // the database's binary log is on
	Files     []BinlogFile `json:"files"`
	FreshSize int64        `json:"freshSize"`
	// Error stops shipping after the files already copied; the next run continues.
	Error string `json:"error,omitempty"`
}

// BinlogReplayRequest restores a dump into a new MySQL or MariaDB database and replays its binary
// log up to a time (ADR 0036).
type BinlogReplayRequest struct {
	Container string         `json:"container"`
	MariaDB   bool           `json:"mariadb"`
	Base      RestoreRequest `json:"base"`
	Files     []BinlogRef    `json:"files"`    // from the dump's file on, in order
	StartPos  int64          `json:"startPos"` // in the first file
	Target    int64          `json:"target"`   // Unix seconds
	// StopFile and StopPos are where to stop exactly, when that is known (ADR 0126): the last file and
	// the start of the first transaction that is not replayed. An agent that does not know them stops at
	// Target, which is before.
	StopFile string `json:"stopFile,omitempty"`
	StopPos  int64  `json:"stopPos,omitempty"`
}

// BinlogSearchRequest asks the copied binary log when tables went (ADR 0126).
type BinlogSearchRequest struct {
	Files    []BinlogRef   `json:"files"`    // in order
	StartPos int64         `json:"startPos"` // in the first file
	Tables   []BinlogTable `json:"tables"`
}

type BinlogTable struct {
	Database string `json:"database"`
	Name     string `json:"name"`
}

type BinlogSearchResult struct {
	Tables []BinlogWent `json:"tables"` // one for each asked for, in their order
	// Unreadable: a part of the log is compressed or encrypted.
	Unreadable bool `json:"unreadable,omitempty"`
}

// BinlogWent is the transaction that took a table's rows; without a file nothing in the log did.
type BinlogWent struct {
	File string `json:"file,omitempty"`
	Pos  int64  `json:"pos,omitempty"` // where it starts
	At   int64  `json:"at,omitempty"`  // Unix seconds of its commit
	// Share is how much of all that was deleted from the table it deleted, from 0 to 1; 0 when the
	// table was dropped, truncated or replaced.
	Share float64 `json:"share,omitempty"`
	// Kept: nothing took it, and it was renamed or altered: it is there, under a name or a number of its own.
	Kept bool `json:"kept,omitempty"`
}

type BinlogRef struct {
	Name     string      `json:"name"`
	Location string      `json:"location"`
	SHA256   string      `json:"sha256"`
	Offsite  *OffsiteRef `json:"offsite,omitempty"`
}

type BinlogReplayResult struct {
	StopFile string `json:"stopFile"`
	StopPos  int64  `json:"stopPos"`
}
