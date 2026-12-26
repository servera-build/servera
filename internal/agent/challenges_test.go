package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/servera-build/servera/internal/protocol"
)

// The CA's check of one server's order arrives at another, which asks the others and gives their answer.
func TestCertificateChecksAreAnsweredForOtherServers(t *testing.T) {
	const token, answer = "evaGxfADs6pSRb2LAv9IZf17Dt3juxGJ-PCt92wr-oA", "evaGxfADs6pSRb2LAv9IZf17Dt3juxGJ-PCt92wr-oA.9jg46WB3rR_AHD-EBXdN7cBkH1WOu0tA3M9fm21mqTI"
	server := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return strings.TrimPrefix(s.URL, "http://")
	}
	knows := server(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "app.example.com" || r.Header.Get(protocol.ChallengeHeader) == "" || r.URL.Path != challengePath+token {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	})
	page := server(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<h1>Every path is a page</h1>")) })
	echo := server(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(token + ".<script>alert(1)</script>"))
	})
	away := server(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+knows+r.URL.Path, http.StatusFound)
	})
	silent := server(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	const gone = "127.0.0.1:1"

	ask := func(ds protocol.DesiredState, from, method, path string) *httptest.ResponseRecorder {
		a := &Agent{kick: make(chan struct{}, 1), challenges: make(turnstile, 1)}
		a.setDesired(&ds)
		r := httptest.NewRequest(method, "http://app.example.com"+path, nil)
		r.RemoteAddr = from
		w := httptest.NewRecorder()
		a.serveChallenge(w, r)
		return w
	}
	const edge = "127.0.0.1:4000"
	began := time.Now()
	for name, ds := range map[string]protocol.DesiredState{
		"beside others":   {EdgePeers: []string{gone, page, echo, away, silent, knows}},
		"the home's":      {ChallengesTo: knows},
		"the home's also": {EdgePeers: []string{page}, ChallengesTo: knows},
	} {
		if w := ask(ds, edge, "GET", challengePath+token); w.Code != http.StatusOK || w.Body.String() != answer {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
	}
	if took := time.Since(began); took > challengePatience/2 {
		t.Errorf("waited %s for a server that says nothing", took)
	}

	// Nobody's: on to HTTPS, where an app may have the answer.
	none := protocol.DesiredState{EdgePeers: []string{gone, page, echo, away}}
	for _, c := range []struct{ method, path string }{{"GET", challengePath + token}, {"POST", challengePath + token}, {"GET", challengePath + "short"}, {"GET", challengePath + token + "/more?a=b"}} {
		w := ask(none, edge, c.method, c.path)
		if got := w.Header().Get("Location"); w.Code != http.StatusPermanentRedirect || got != "https://app.example.com"+c.path {
			t.Errorf("%s %s: %d to %q", c.method, c.path, w.Code, got)
		}
	}
}

func TestTurnstile(t *testing.T) {
	s := make(turnstile, 1)
	if !s.enter(t.Context(), time.Second) || s.enter(t.Context(), 10*time.Millisecond) {
		t.Fatal("one at a time")
	}
	time.AfterFunc(20*time.Millisecond, s.leave)
	if !s.enter(t.Context(), 5*time.Second) {
		t.Error("the next one did not wait its turn")
	}
}
