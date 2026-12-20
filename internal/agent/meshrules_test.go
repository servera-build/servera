package agent

import (
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
)

// Packets Docker DNATs to a published port (the edge's 80/443) must reach Docker's own rules:
// servera-system's subnet (10.200.1.0/24) lies inside the container range, and a drop of that range
// before them closed every real server's edge to the internet. The mesh interface stays filtered.
func TestMeshRulesLetPublishedPortsThrough(t *testing.T) {
	rules := meshFilterRules(protocol.Mesh{})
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

// `wg show <if> latest-handshakes` lists each peer's key and a Unix time, 0 for never (ADR 0085).
func TestParseHandshakes(t *testing.T) {
	got := parseHandshakes("aGVsbG8=\t1766232000\nd29ybGQ=\t0\n\nbroken line here\n")
	if len(got) != 2 || got["aGVsbG8="] != 1766232000 || got["d29ybGQ="] != 0 {
		t.Errorf("%v", got)
	}
}
