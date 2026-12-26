package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
)

// Packets Docker DNATs to a published port (the edge's 80/443) must reach Docker's own rules:
// servera-system's subnet (10.200.1.0/24) lies inside the container range, and a drop of that range
// before them closed every real server's edge to the internet. The mesh interface stays filtered.
func TestMeshRulesLetPublishedPortsThrough(t *testing.T) {
	rules := meshFilterRules(protocol.Mesh{}, "10.200.1.0/24")
	index := func(want string) int {
		for i, r := range rules {
			if strings.Join(r, " ") == want {
				return i
			}
		}
		t.Fatalf("rule %q missing from %v", want, rules)
		return -1
	}
	dnat := index("-m conntrack --ctstate DNAT -j RETURN")
	meshDrop := index("-i " + MeshInterface + " -j DROP")
	rangeDrop := index("-d " + ContainerRange + " ! -i br-+ -j DROP")
	if !(meshDrop < dnat && dnat < rangeDrop) {
		t.Fatalf("order: mesh drop %d, published ports %d, container range drop %d", meshDrop, dnat, rangeDrop)
	}
}

// The servers' own addresses, the home's door among them, are for Servera's own containers: a build
// step or an app on this server is stopped before the rule that lets everything out over the mesh.
func TestOnlySystemContainersReachTheServersThemselves(t *testing.T) {
	var got []string
	for _, r := range meshFilterRules(protocol.Mesh{}, "10.200.1.0/24") {
		got = append(got, strings.Join(r, " "))
	}
	drop, out := slices.Index(got, "-d "+MeshRange+" ! -s 10.200.1.0/24 -j DROP"), slices.Index(got, "-o "+MeshInterface+" -j ACCEPT")
	if drop < 0 || out < 0 || drop > out {
		t.Fatalf("the drop is at %d, the way out at %d: %v", drop, out, got)
	}
	// What a hub passes on between two servers behind routers comes first (ADR 0085): a service with data
	// moves between them this way.
	relay := slices.Index(got, "-i "+MeshInterface+" -o "+MeshInterface+" -s "+MeshRange+" -d "+MeshRange+" -j ACCEPT")
	if relay < 0 || relay > drop {
		t.Fatalf("passing on is at %d, the drop at %d: %v", relay, drop, got)
	}
}

// Another server asks this one's edge for the answer to a certificate check: port 80 as published, and no
// other. A build server that an extension added does not, nor does a container.
func TestAnotherServerAsksTheEdge(t *testing.T) {
	var got []string
	for _, r := range meshFilterRules(protocol.Mesh{Ordered: []int{7}}, "10.200.1.0/24") {
		got = append(got, strings.Join(r, " "))
	}
	ask := slices.Index(got, "-s "+MeshRange+" -d 10.200.1.0/24 -i "+MeshInterface+" -p tcp -m conntrack --ctstate DNAT --ctorigdstport 80 -j ACCEPT")
	ordered, drop := slices.Index(got, "-i "+MeshInterface+" -s "+meshAddress(7)+" -j DROP"), slices.Index(got, "-i "+MeshInterface+" -j DROP")
	if ordered < 0 || ask < ordered || drop < ask {
		t.Fatalf("a build server is stopped at %d, the edge is open at %d, the rest closed at %d: %v", ordered, ask, drop, got)
	}
}

// On this server itself another one reaches the ports Servera's servers use between each other, and no others.
func TestAnotherServerReachesOnlyServerasPorts(t *testing.T) {
	want := `*filter
:SERVERA-MESH-IN - [0:0]
-A SERVERA-MESH-IN -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A SERVERA-MESH-IN ! -s 10.127.0.0/16 -j DROP
-A SERVERA-MESH-IN -p icmp -j ACCEPT
-A SERVERA-MESH-IN -p tcp -m tcp --dport 51880 -j ACCEPT
-A SERVERA-MESH-IN -p tcp -m tcp --dport 52000:52255 -j ACCEPT
-A SERVERA-MESH-IN -p tcp -m tcp --dport 7600 -j ACCEPT
-A SERVERA-MESH-IN -p tcp -m tcp --dport 51881 -j ACCEPT
-A SERVERA-MESH-IN -p tcp -m tcp --dport 51900:52155 -j ACCEPT
-A SERVERA-MESH-IN -j DROP
COMMIT
`
	if got := meshInputRestore(protocol.Mesh{}); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A build server that an extension added (ADR 0133) reaches the home's door and hands over its image. The rest
// of a server's ports, and every container, are closed to it.
func TestAnOrderedServerReachesLess(t *testing.T) {
	m := protocol.Mesh{Ordered: []int{7}, PublicTargets: []string{"10.129.1.5:3000"}}
	in := meshInputRestore(m)
	after := func(rule, drop string) bool { return strings.Index(in, rule) > strings.Index(in, drop) }
	const drop = "-s 10.127.0.7/32 -j DROP"
	if !strings.Contains(in, drop) || after("--dport 51880 ", drop) || after("--dport 52000:52255 ", drop) ||
		!after("--dport 7600 ", drop) || !after("--dport 51881 ", drop) || !after("--dport 51900:52155 ", drop) {
		t.Error(in)
	}
	var got []string
	for _, r := range meshFilterRules(m, "10.200.1.0/24") {
		got = append(got, strings.Join(r, " "))
	}
	closed := slices.Index(got, "-i "+MeshInterface+" -s 10.127.0.7/32 -j DROP")
	open := slices.Index(got, "-i "+MeshInterface+" -s "+MeshRange+" -d 10.129.1.5 -p tcp --dport 3000 -j ACCEPT")
	relay := slices.Index(got, "-i "+MeshInterface+" -o "+MeshInterface+" -s "+MeshRange+" -d "+MeshRange+" -j ACCEPT")
	if closed < relay || closed > open || relay < 0 {
		t.Errorf("passing on %d, closed %d, the app %d: %v", relay, closed, open, got)
	}
}

// `wg show <if> latest-handshakes` lists each peer's key and a Unix time, 0 for never (ADR 0085).
func TestParseHandshakes(t *testing.T) {
	got := parseHandshakes("aGVsbG8=\t1766232000\nd29ybGQ=\t0\n\nbroken line here\n")
	if len(got) != 2 || got["aGVsbG8="] != 1766232000 || got["d29ybGQ="] != 0 {
		t.Errorf("%v", got)
	}
}
