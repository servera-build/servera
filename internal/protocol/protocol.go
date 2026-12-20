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
	// Witness: the server was installed to vote only (ADR 0033): it takes no work.
	Witness bool `json:"witness,omitempty"`
	// NoPublicAddress: the server is behind a router (ADR 0085). It reports no mesh endpoint;
	// the others learn its address from its packets.
	NoPublicAddress bool `json:"noPublicAddress,omitempty"`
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
	// Usage of the whole host (from /proc), reported with every status.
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
	// BehindTunnel: requests reach the edge through the tunnel's connector, on servera-system. The
	// edge believes that network's forwarded headers and sends HTTP requests on to HTTPS.
	BehindTunnel bool `json:"behindTunnel,omitempty"`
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
	Error      string           `json:"error,omitempty"`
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
	RequestExecCapture  = "exec_capture"  // a command in a running container, its output captured (database browser)
	RequestPGRebuild    = "pg_rebuild"    // copy a running Postgres into a new data directory on its volume (ADR 0027)
	RequestPGProbe      = "pg_probe"      // read a Postgres image's major and the clusters on a volume (ADR 0027)
	RequestRedisProbe   = "redis_probe"   // read a Redis/Valkey image and check a volume's data with it (ADR 0027)
	RequestMySQLProbe   = "mysql_probe"   // read a MySQL/MariaDB image and the server that wrote a volume's data (ADR 0027)
	// Automatic takeover (ADR 0033): the control plane's proposer reaches the voters through these.
	RequestTakeoverVote    = "takeover_vote"    // a takeover.Msg for the agent's acceptor
	RequestTakeoverLease   = "takeover_lease"   // how long since the voter heard the primary
	RequestTakeoverPromote = "takeover_promote" // promote the standby, through the gate
	RequestTakeoverForget  = "takeover_forget"  // drop a register's state
	// RequestPrepareFunction fetches a function's files and prepares them (ADR 0067).
	RequestPrepareFunction = "prepare_function"
	RequestInvoke          = "invoke" // one HTTP request to a function's container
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

// ImportDBRequest copies a whole database from a source URL (e.g. a Railway public
// database URL) into a running database container, streaming dump → restore.
type ImportDBRequest struct {
	Engine    string            `json:"engine"`
	Container string            `json:"container"`
	Env       map[string]string `json:"env"`
	SourceURL string            `json:"sourceUrl"`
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
	Name     string            `json:"name"`
	Image    string            `json:"image"`
	PullAuth string            `json:"pullAuth,omitempty"` // as Workload.PullAuth
	Command  []string          `json:"command"`
	Env      map[string]string `json:"env"`
	Network  string            `json:"network"`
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
}

type ExecResult struct {
	ExitCode int `json:"exitCode"`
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
}

// PITRRequest prepares a new, empty Postgres volume so that the database starts by
// recovering a base backup up to TargetTime and then promotes.
type PITRRequest struct {
	Image      string `json:"image"`  // Postgres image of the new service
	Volume     string `json:"volume"` // docker volume of the new service
	MountPath  string `json:"mountPath"`
	PGData     string `json:"pgdata"`
	TargetTime string `json:"targetTime"` // RFC 3339
	// Base backup: local file, or off-site copy when missing locally.
	BaseLocation string      `json:"baseLocation"`
	BaseSHA256   string      `json:"baseSha256"`
	BaseOffsite  *OffsiteRef `json:"baseOffsite,omitempty"`
	// WAL: from the source container's archive if it is running, plus off-site segments.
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
}

// Result ends a request.
type Result struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

type InspectImageRequest struct {
	Image string `json:"image"`
	// PullAuth pulls from a private registry (ADR 0050).
	PullAuth string `json:"pullAuth,omitempty"`
	// Pull pulls the tag even when the node has an image of that name: the deployment takes the
	// newest image the tag names (ADR 0029). Without it, an image already present is used.
	Pull bool `json:"pull,omitempty"`
}

type InspectImageResult struct {
	ExposedPorts []int `json:"exposedPorts"`
	// Digest is the registry digest of the image ("sha256:…"), when the node knows it: the
	// deployment then runs exactly that image everywhere. Older agents leave it empty.
	Digest string `json:"digest,omitempty"`
}

// VolumeReceiveRequest starts a receiver that writes an incoming tar stream into an empty
// volume. It returns once the transfer finished and was verified.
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
