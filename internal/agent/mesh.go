package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/crypto/curve25519"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

// The node mesh: a WireGuard interface (servera0), routes to every peer node's container
// range, and firewall rules that keep environments isolated across nodes. The agent itself
// is unprivileged; a helper container ("servera-mesh", host network, NET_ADMIN) runs the
// same binary in mesh-apply mode to change the host's network configuration.

const (
	MeshInterface     = "servera0"
	meshContainerName = "servera-mesh"
	meshChain         = "SERVERA-MESH"
	meshInputChain    = "SERVERA-MESH-IN"
	// ContainerRange holds every node's environment subnets: 10.(128+N).k.0/24.
	ContainerRange = "10.128.0.0/9"
	// MeshRange holds node addresses on the WireGuard interface: 10.127.0.N.
	MeshRange = "10.127.0.0/16"
)

// meshKeys loads or creates the node's WireGuard key pair.
func meshKeys(dataDir string) (private, public string, err error) {
	path := filepath.Join(dataDir, "mesh", "private.key")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return "", "", err
		}
		// Clamp as WireGuard does.
		key[0] &= 248
		key[31] = (key[31] & 127) | 64
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", "", err
		}
		raw = []byte(base64.StdEncoding.EncodeToString(key))
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return "", "", err
		}
	} else if err != nil {
		return "", "", err
	}
	priv, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(priv) != 32 {
		return "", "", errors.New("invalid mesh private key")
	}
	pub, err := curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(raw)), base64.StdEncoding.EncodeToString(pub), nil
}

// meshHandshakeCache keeps the last read of the peers' handshakes.
type meshHandshakeCache struct {
	mu   sync.Mutex
	at   time.Time
	last map[string]int64
}

// meshApplyInput is what the agent sends to the helper's mesh-apply on stdin.
type meshApplyInput struct {
	PrivateKey string         `json:"privateKey"`
	Mesh       protocol.Mesh  `json:"mesh"`
	Bridges    []bridgeSubnet `json:"bridges"`
	// SystemSubnet is servera-system's: its containers may reach the servers' own addresses.
	SystemSubnet string `json:"systemSubnet"`
}

type bridgeSubnet struct {
	Interface string `json:"interface"` // br-<network id prefix>
	Subnet    string `json:"subnet"`
}

// ensureMeshContainer starts the privileged helper if it is not running.
func (r *Runtime) ensureMeshContainer(ctx context.Context, image string) error {
	if err := r.ensureImage(ctx, image); err != nil {
		return err
	}
	img, err := r.docker.ImageInspect(ctx, image)
	if err != nil {
		return err
	}
	// Compare image ids, not tags: an upgraded agent image keeps its tag.
	insp, err := r.docker.ContainerInspect(ctx, meshContainerName, client.ContainerInspectOptions{})
	if err == nil && insp.Container.State != nil && insp.Container.State.Running && insp.Container.Image == img.ID {
		return nil
	}
	if err == nil {
		_, _ = r.docker.ContainerRemove(ctx, meshContainerName, client.ContainerRemoveOptions{Force: true})
	}
	created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:  meshContainerName,
		Image: image,
		Config: &container.Config{
			Entrypoint: []string{"sh", "-c", "trap 'exit 0' TERM; while :; do sleep 3600 & wait $!; done"},
			Labels:     map[string]string{LabelManaged: "true", LabelKind: "system"},
		},
		HostConfig: &container.HostConfig{
			NetworkMode:   "host",
			CapAdd:        []string{"NET_ADMIN", "NET_RAW"},
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyAlways},
		},
	})
	if err != nil {
		return err
	}
	_, err = r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{})
	return err
}

// applyMesh pushes the mesh configuration into the host through the helper container.
func (r *Runtime) applyMesh(ctx context.Context, image, privateKey string, mesh protocol.Mesh, networks []protocol.Network) error {
	if err := r.ensureMeshContainer(ctx, image); err != nil {
		return fmt.Errorf("mesh helper: %w", err)
	}
	in := meshApplyInput{PrivateKey: privateKey, Mesh: mesh, SystemSubnet: r.systemSubnet(ctx)}
	for _, n := range networks {
		if n.Subnet == "" {
			continue
		}
		insp, err := r.docker.NetworkInspect(ctx, n.Name, client.NetworkInspectOptions{})
		if err != nil {
			continue
		}
		in.Bridges = append(in.Bridges, bridgeSubnet{Interface: "br-" + insp.Network.ID[:12], Subnet: n.Subnet})
	}
	raw, _ := json.Marshal(in)
	var stderr strings.Builder
	code, err := r.execIn(ctx, meshContainerName, []string{"servera-agent", "mesh-apply"}, bytes.NewReader(raw), io.Discard, &stderr)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s", strings.TrimSpace(stderr.String()))
	}
	return err
}

// ---- mesh-apply (runs inside the helper, in the host network namespace) ---------------------

// MeshApply configures WireGuard, routes and firewall rules from JSON on r. It is
// idempotent: every run converges to the given state.
func MeshApply(r io.Reader) error {
	var in meshApplyInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	m := in.Mesh
	runIn := func(stdin, name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		var out bytes.Buffer
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if err != nil {
			return out.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
		}
		return out.String(), nil
	}
	run := func(name string, args ...string) (string, error) { return runIn("", name, args...) }

	// 1. Interface and address.
	if _, err := run("ip", "link", "show", MeshInterface); err != nil {
		if _, err := run("ip", "link", "add", MeshInterface, "type", "wireguard"); err != nil {
			return err
		}
	}
	// The key goes in on stdin, never through a file: Ubuntu's AppArmor profile for wg reads keys
	// only from /etc/wireguard, and since Docker 29.10.2 the host's profiles apply to the programs
	// in a container too, so a key in /tmp was refused and the mesh never came up.
	// A server behind a router (ADR 0085) has port 0: nobody dials it, so it keeps whatever port
	// the kernel gave the interface, and a home machine's own WireGuard on 51820 is left alone.
	wgArgs := []string{"set", MeshInterface, "private-key", "/dev/stdin"}
	if m.ListenPort != 0 {
		wgArgs = append(wgArgs, "listen-port", fmt.Sprint(m.ListenPort))
	}
	if _, err := runIn(in.PrivateKey, "wg", wgArgs...); err != nil {
		return err
	}
	out, _ := run("ip", "-4", "-o", "addr", "show", "dev", MeshInterface)
	if !strings.Contains(out, " "+m.Address+" ") {
		_, _ = run("ip", "addr", "flush", "dev", MeshInterface)
		if _, err := run("ip", "addr", "add", m.Address, "dev", MeshInterface); err != nil {
			return err
		}
	}
	if _, err := run("ip", "link", "set", MeshInterface, "up", "mtu", "1420"); err != nil {
		return err
	}

	// 2. Peers: add/update desired ones, remove the rest.
	want := map[string]protocol.MeshPeer{}
	for _, p := range m.Peers {
		want[p.PublicKey] = p
		args := []string{"set", MeshInterface, "peer", p.PublicKey, "allowed-ips", strings.Join(p.AllowedIPs, ","), "persistent-keepalive", "25"}
		if p.Endpoint != "" {
			args = append(args, "endpoint", p.Endpoint)
		}
		if _, err := run("wg", args...); err != nil {
			return err
		}
	}
	if cur, err := run("wg", "show", MeshInterface, "peers"); err == nil {
		for _, k := range strings.Fields(cur) {
			if _, ok := want[k]; !ok {
				_, _ = run("wg", "set", MeshInterface, "peer", k, "remove")
			}
		}
	}

	// 3. Routes to every peer's ranges.
	for _, p := range m.Peers {
		for _, cidr := range p.AllowedIPs {
			if strings.HasPrefix(cidr, "10.127.") {
				continue // covered by the interface address
			}
			if _, err := run("ip", "route", "replace", cidr, "dev", MeshInterface); err != nil {
				return err
			}
		}
	}

	// 4. Firewall, using the iptables backend Docker uses.
	ipt := detectIptables(run)
	rules := meshFilterRules(m, in.SystemSubnet)
	if err := replaceChain(run, ipt, "filter", meshChain, rules); err != nil {
		return err
	}
	if _, err := run(ipt, "-t", "filter", "-C", "DOCKER-USER", "-j", meshChain); err != nil {
		if _, err := run(ipt, "-t", "filter", "-I", "DOCKER-USER", "1", "-j", meshChain); err != nil {
			return err
		}
	}
	// Environment traffic keeps its source address across the mesh (no masquerade), so the
	// receiving node can tell which environment it comes from. Only this node's environments:
	// Docker's other networks (servera-system, where the agent runs, from the installer's address
	// pool 10.200.0.0/16) lie inside the container range too, have the same subnet on every node,
	// and must leave as this node's mesh address, or the other end cannot answer them.
	natRule := []string{"-s", nodeEnvRange(m.Index), "-o", MeshInterface, "-j", "ACCEPT"}
	if err := ensureFirst(run, ipt, "nat", "POSTROUTING", natRule); err != nil {
		return err
	}
	// The rule before 2026-12-10 kept the source of the whole container range.
	legacy := []string{"-t", "nat", "-D", "POSTROUTING", "-s", ContainerRange, "-o", MeshInterface, "-j", "ACCEPT"}
	for i := 0; i < 8; i++ {
		if _, err := run(ipt, legacy...); err != nil {
			break
		}
	}
	// What arrives over the mesh for this server itself is decided here alone, before the host's own
	// firewall. The chain is filled in one step, so it is never half there.
	if _, err := runIn(meshInputRestore(m), ipt+"-restore", "-w", "--noflush"); err != nil {
		return err
	}
	if err := ensureFirst(run, ipt, "filter", "INPUT", []string{"-i", MeshInterface, "-j", meshInputChain}); err != nil {
		return err
	}
	// Up to v0.1.0-rc.55 every port of a server was open to the others.
	for i := 0; i < 8; i++ {
		if _, err := run(ipt, "-t", "filter", "-D", "INPUT", "-s", MeshRange, "-i", MeshInterface, "-j", "ACCEPT"); err != nil {
			break
		}
	}
	// Docker drops packets to container addresses that arrive on non-bridge interfaces
	// (raw PREROUTING); allow those coming from the mesh, the filter chain decides.
	rawRule := []string{"-d", ContainerRange, "-i", MeshInterface, "-j", "ACCEPT"} // iptables -S canonical order
	_ = ensureFirst(run, ipt, "raw", "PREROUTING", rawRule)
	return nil
}

// meshInputRestore is the SERVERA-MESH-IN chain as iptables-restore reads it: what another server reaches on
// this one's own addresses. Those are the ports Servera's servers use between each other, and no others: SSH,
// or whatever else listens on this server, is not for a server that somebody broke into. A container of another
// server keeps its own address across the mesh and gets nothing. A build server that an extension added gets less
// than the others.
func meshInputRestore(m protocol.Mesh) string {
	rules := []string{
		"-m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
		"! -s " + MeshRange + " -j DROP",
		"-p icmp -j ACCEPT",
	}
	open := func(ports ...string) {
		for _, p := range ports {
			rules = append(rules, "-p tcp -m tcp --dport "+p+" -j ACCEPT")
		}
	}
	open(strconv.Itoa(protocol.HomeDoorPort), fmt.Sprintf("%d:%d", protocol.ImageReceivePort, protocol.ImageReceivePort+protocol.TransferPorts-1))
	for _, i := range m.Ordered {
		rules = append(rules, "-s "+meshAddress(i)+" -j DROP")
	}
	open(strconv.Itoa(takeover.Port), strconv.Itoa(protocol.HomeReceiverPort),
		fmt.Sprintf("%d:%d", protocol.VolumeReceivePort, protocol.VolumeReceivePort+protocol.TransferPorts-1))
	rules = append(rules, "-j DROP")
	out := "*filter\n:" + meshInputChain + " - [0:0]\n"
	for _, r := range rules {
		out += "-A " + meshInputChain + " " + r + "\n"
	}
	return out + "COMMIT\n"
}

// meshAddress is the address on the mesh of the node with index n, as iptables writes it.
func meshAddress(n int) string { return fmt.Sprintf("10.127.0.%d/32", n) }

// nodeEnvRange holds the subnets of the environments on the node with mesh index n:
// 10.(128+n).k.0/24.
func nodeEnvRange(n int) string {
	return fmt.Sprintf("10.%d.0.0/16", 128+n)
}

// ensureFirst keeps a rule at the top of a chain. Docker inserts its own rules at the top
// whenever it creates a network (e.g. MASQUERADE for the new subnet), which would shadow
// ours; re-inserting on every apply restores the order.
func ensureFirst(run func(string, ...string) (string, error), ipt, table, chain string, rule []string) error {
	out, err := run(ipt, "-t", table, "-S", chain)
	if err != nil {
		return err
	}
	want := "-A " + chain + " " + strings.Join(rule, " ")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// lines[0] is the policy (-P) line; the first rule follows.
	if len(lines) > 1 && strings.TrimSpace(lines[1]) == want {
		return nil
	}
	for {
		if _, err := run(ipt, append([]string{"-t", table, "-D", chain}, rule...)...); err != nil {
			break // no more copies
		}
	}
	_, err = run(ipt, append([]string{"-t", table, "-I", chain, "1"}, rule...)...)
	return err
}

// detectIptables returns the iptables binary whose backend has Docker's chains.
func detectIptables(run func(string, ...string) (string, error)) string {
	for _, b := range []string{"iptables-nft", "iptables-legacy", "iptables"} {
		if _, err := run(b, "-t", "filter", "-S", "DOCKER-USER"); err == nil {
			return b
		}
	}
	return "iptables"
}

// replaceChain atomically rebuilds a chain: rules go into a fresh chain that is then
// swapped in, so traffic never passes a half-built rule set.
func replaceChain(run func(string, ...string) (string, error), ipt, table, chain string, rules [][]string) error {
	next := chain + "-NEXT"
	_, _ = run(ipt, "-t", table, "-N", next)
	if _, err := run(ipt, "-t", table, "-F", next); err != nil {
		return err
	}
	for _, r := range rules {
		if _, err := run(ipt, append([]string{"-t", table, "-A", next}, r...)...); err != nil {
			return err
		}
	}
	if _, err := run(ipt, "-t", table, "-S", chain); err != nil {
		// First run: the new chain simply gets the final name.
		_, err := run(ipt, "-t", table, "-E", next, chain)
		return err
	}
	// Point references at the new chain, then retire the old one.
	old := chain + "-OLD"
	_, _ = run(ipt, "-t", table, "-F", old)
	_, _ = run(ipt, "-t", table, "-X", old)
	if _, err := run(ipt, "-t", table, "-E", chain, old); err != nil {
		return err
	}
	if _, err := run(ipt, "-t", table, "-E", next, chain); err != nil {
		return err
	}
	// References follow the renamed chain object, so DOCKER-USER now jumps to ...-OLD.
	// Add the jump to the fresh chain first, then remove the old one: there is no moment
	// without mesh rules.
	if _, err := run(ipt, "-t", table, "-C", "DOCKER-USER", "-j", chain); err != nil {
		if _, err := run(ipt, "-t", table, "-I", "DOCKER-USER", "1", "-j", chain); err != nil {
			return err
		}
	}
	_, _ = run(ipt, "-t", table, "-D", "DOCKER-USER", "-j", old)
	_, _ = run(ipt, "-t", table, "-F", old)
	_, _ = run(ipt, "-t", table, "-X", old)
	return nil
}

// meshFilterRules is the SERVERA-MESH chain, which Docker's DOCKER-USER jumps to for every
// forwarded packet: replies pass, the mesh reaches only what its peers may reach, published ports
// go on to Docker's rules, and nothing else from outside reaches a container address.
func meshFilterRules(m protocol.Mesh, systemSubnet string) [][]string {
	rules := [][]string{
		// Replies to connections containers opened (to the internet or across the mesh)
		// arrive on any interface and must pass before the DROP rules below.
		{"-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"},
		// Link-local addresses (cloud metadata services at 169.254.169.254 hand out instance
		// credentials and user data) are never for applications.
		{"-s", ContainerRange, "-d", "169.254.0.0/16", "-j", "DROP"},
	}
	if systemSubnet != "" {
		// A server that passes on for two behind routers (ADR 0085): from one server itself to another.
		rules = append(rules, []string{"-i", MeshInterface, "-o", MeshInterface, "-s", MeshRange, "-d", MeshRange, "-j", "ACCEPT"})
		// The servers' own addresses: the home's door among them (ADR 0115). Servera's own containers
		// reach them; a build step, whose address the host would replace with its own, does not.
		rules = append(rules, []string{"-d", MeshRange, "!", "-s", systemSubnet, "-j", "DROP"})
	}
	rules = append(rules, []string{"-o", MeshInterface, "-j", "ACCEPT"})
	for _, i := range m.Ordered { // no container here is for them, those with a domain included
		rules = append(rules, []string{"-i", MeshInterface, "-s", meshAddress(i), "-j", "DROP"})
	}
	if systemSubnet != "" {
		// Another server asks this one's edge about a certificate check that arrived there (challenges.go).
		rules = append(rules, []string{"-s", MeshRange, "-d", systemSubnet, "-i", MeshInterface, "-p", "tcp", "-m", "conntrack", "--ctstate", "DNAT", "--ctorigdstport", "80", "-j", "ACCEPT"})
	}
	for _, e := range m.EnvRules {
		for _, ps := range e.PeerSubnets {
			rules = append(rules, []string{"-i", MeshInterface, "-s", ps, "-d", e.LocalSubnet, "-j", "ACCEPT"})
		}
	}
	for _, t := range m.PublicTargets {
		ip, port, ok := strings.Cut(t, ":")
		if ok {
			rules = append(rules, []string{"-i", MeshInterface, "-s", MeshRange, "-d", ip, "-p", "tcp", "--dport", port, "-j", "ACCEPT"})
		}
	}
	rules = append(rules,
		[]string{"-i", MeshInterface, "-j", "DROP"},
		// Published ports (the edge's 80 and 443, TCP proxies) reach containers through Docker's
		// DNAT; Docker's own chain decides on those. servera-system's subnet lies inside the
		// container range, so without this the drop below closed the edge to the internet.
		[]string{"-m", "conntrack", "--ctstate", "DNAT", "-j", "RETURN"},
		// Container ranges are reachable only through the mesh and Docker's own bridges.
		[]string{"-d", ContainerRange, "!", "-i", "br-+", "-j", "DROP"},
		[]string{"-j", "RETURN"},
	)
	return rules
}

// meshHandshakes reads, through the mesh helper, when the last handshake with each peer was
// (ADR 0085), at most every 30 seconds; nil when there is no mesh.
func (r *Runtime) meshHandshakes(ctx context.Context) map[string]int64 {
	r.meshHS.mu.Lock()
	defer r.meshHS.mu.Unlock()
	if time.Since(r.meshHS.at) < 30*time.Second {
		return r.meshHS.last
	}
	r.meshHS.at = time.Now()
	var out strings.Builder
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	code, err := r.execIn(cctx, meshContainerName, []string{"wg", "show", MeshInterface, "latest-handshakes"}, nil, &out, io.Discard)
	if err != nil || code != 0 {
		r.meshHS.last = nil
		return nil
	}
	r.meshHS.last = parseHandshakes(out.String())
	return r.meshHS.last
}

// parseHandshakes reads `wg show <if> latest-handshakes`: a peer's public key and a Unix time
// (0 for never) on each line.
func parseHandshakes(s string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if t, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			out[f[0]] = t
		}
	}
	return out
}
