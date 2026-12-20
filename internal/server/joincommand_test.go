package server

import (
	"strings"
	"testing"
)

// A server joins with the installation's own version: the installer's default, `latest`, names
// only a stable release, so a pre-release installation's join command failed to pull its agent.
func TestJoinCommandPinsTheVersion(t *testing.T) {
	for _, tc := range []struct {
		version, want string
	}{
		{"v0.1.0-rc.31", " --version v0.1.0-rc.31"},
		{"0.2.0", " --version v0.2.0"},
		{"dev", ""},
		{"1504509", ""},
	} {
		s := &Server{cfg: Config{PublicURL: "https://servera.example.com", Version: tc.version}}
		cmd := s.joinCommand(Node{Public: true}, "tok")
		got := ""
		if i := strings.Index(cmd, " --version "); i >= 0 {
			got = cmd[i:]
		}
		if got != tc.want {
			t.Errorf("version %q: command %q, want it to end in %q", tc.version, cmd, tc.want)
		}
	}
	s := &Server{cfg: Config{PublicURL: "https://servera.example.com", Version: "v0.1.0-rc.31"}}
	if cmd := s.joinCommand(Node{}, "tok"); !strings.HasSuffix(cmd, " --version v0.1.0-rc.31 --no-public-address") {
		t.Errorf("behind a router: %q", cmd)
	}
}
