package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/servera-build/servera/internal/protocol"
)

// A name may lead to several servers, and each one's edge orders a certificate of its own. The CA looks at
// any of them, so the check of one server's order arrives at another. (ADR 0137) Caddy answers those of its own orders
// before any route; the edge sends the others here, and the agent asks the other servers.

// challengePath is where a CA looks for the answer of an order (RFC 8555, section 8.3).
const challengePath = "/.well-known/acme-challenge/"

// challengeToken is what a CA may ask for.
var challengeToken = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)

const (
	challengePatience = 3 * time.Second // a CA waits ten, and the edge three for an agent that restarts
	challengesAtOnce  = 128
)

// challengeClient asks an edge itself: no proxy, no redirect to follow, no connection kept.
var challengeClient = &http.Client{
	Transport:     &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// challengeServers are the edges that may know the answer to a check that arrived here.
func challengeServers(ds *protocol.DesiredState) []string {
	out := slices.Clone(ds.EdgePeers)
	if ds.ChallengesTo != "" && !slices.Contains(out, ds.ChallengesTo) {
		out = append(out, ds.ChallengesTo)
	}
	return out
}

// serveChallenge answers a CA's check of an order that another server made. When none knows it, the request
// goes on to HTTPS like any other: an app may have orders of its own.
func (a *Agent) serveChallenge(w http.ResponseWriter, r *http.Request) {
	if !a.fromEdge(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, challengePath)
	if r.Method == http.MethodGet && challengeToken.MatchString(token) {
		if answer := a.challengeAnswer(r.Context(), r.Host, token); answer != "" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, answer)
			return
		}
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	w.Header().Set("Location", "https://"+host+r.URL.RequestURI())
	w.WriteHeader(http.StatusPermanentRedirect)
}

// challengeAnswer waits its turn when many ask at once, and is "" when no server knows the answer.
func (a *Agent) challengeAnswer(ctx context.Context, host, token string) string {
	ds := a.firstDesired(ctx, challengePatience)
	if ds == nil || !a.challenges.enter(ctx, challengePatience) {
		return ""
	}
	defer a.challenges.leave()
	return askChallenge(ctx, challengeServers(ds), host, token)
}

// askChallenge asks all servers at once and returns the first answer, or "" when none has one.
func askChallenge(ctx context.Context, servers []string, host, token string) string {
	ctx, cancel := context.WithTimeout(ctx, challengePatience)
	defer cancel()
	answers := make(chan string, len(servers))
	for _, s := range servers {
		go func() {
			a, _ := challengeAt(ctx, s, host, token)
			answers <- a
		}()
	}
	for range servers {
		if a := <-answers; a != "" {
			return a
		}
	}
	return ""
}

// challengeAt asks one server. An answer is the token and the fingerprint of the account that ordered,
// and nothing else is taken for one: an app there may answer every path with a page.
func challengeAt(ctx context.Context, server, host, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server+challengePath+token, nil)
	if err != nil {
		return "", err
	}
	req.Host = host
	req.Header.Set(protocol.ChallengeHeader, "1")
	resp, err := challengeClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if err != nil {
		return "", err
	}
	answer := strings.TrimSpace(string(body))
	thumbprint, ok := strings.CutPrefix(answer, token+".")
	if resp.StatusCode != http.StatusOK || !ok || !challengeToken.MatchString(thumbprint) {
		return "", errors.New("no answer to this check")
	}
	return answer, nil
}

// turnstile lets a limited number in at once.
type turnstile chan struct{}

func (t turnstile) enter(ctx context.Context, patience time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	select {
	case t <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (t turnstile) leave() { <-t }
