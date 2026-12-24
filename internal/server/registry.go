package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"
)

// registryClient asks container registries what a tag names now (ADR 0029): one HEAD of the
// manifest, anonymous, through the standard token flow, which counts against no pull limit. It runs
// on the control plane with the outbound guard, as the host comes from a person's image name and the
// token address from the registry's answer.
type registryClient struct {
	http *http.Client
	arch string // of this server, as Go names it

	mu     sync.Mutex
	tokens map[string]registryToken // by realm, service and scope
}

type registryToken struct {
	value   string
	expires time.Time
}

// registryCredentialKey carries the credentials a registry request signs in with (ADR 0050): the
// set the workspace keeps for the image's registry. Without it, requests are anonymous.
type registryCredentialKey struct{}

func withRegistryCredential(ctx context.Context, c *RegistryCredential) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, registryCredentialKey{}, c)
}

func registryCredentialOf(ctx context.Context) *RegistryCredential {
	c, _ := ctx.Value(registryCredentialKey{}).(*RegistryCredential)
	return c
}

func newRegistryClient(h *http.Client) *registryClient {
	return &registryClient{http: h, arch: runtime.GOARCH, tokens: map[string]registryToken{}}
}

const manifestAccept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// registryRepo is where a reference's manifests and blobs are.
type registryRepo struct {
	host, path, tag string
}

func parseRegistryRef(ref string) (registryRepo, error) {
	named, err := reference.ParseNormalizedNamed(imageName(ref))
	if err != nil {
		return registryRepo{}, err
	}
	named = reference.TagNameOnly(named)
	r := registryRepo{host: reference.Domain(named), path: reference.Path(named)}
	if t, ok := named.(reference.Tagged); ok {
		r.tag = t.Tag()
	}
	if r.host == "docker.io" {
		r.host = "registry-1.docker.io"
	}
	return r, nil
}

// Digest is the digest the tag of ref names now.
func (c *registryClient) Digest(ctx context.Context, ref string) (string, error) {
	repo, err := parseRegistryRef(ref)
	if err != nil {
		return "", err
	}
	resp, err := c.do(ctx, http.MethodHead, repo, "/manifests/"+repo.tag, manifestAccept)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if d := resp.Header.Get("Docker-Content-Digest"); strings.HasPrefix(d, "sha256:") {
		return d, nil
	}
	// A registry that does not say the digest on HEAD: the manifest's own hash is its digest.
	resp, err = c.do(ctx, http.MethodGet, repo, "/manifests/"+repo.tag, manifestAccept)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// versionEnv are the variables official images say their release in.
var versionEnv = []string{"PG_VERSION", "MYSQL_VERSION", "MARIADB_VERSION", "VALKEY_VERSION", "REDIS_VERSION", "MONGO_VERSION"}

// debianVersionRe reads at most major.minor.patch: "9.7.4.1-1.el9" is MySQL 9.7.4, as the server says.
var debianVersionRe = regexp.MustCompile(`^(?:\d+:)?(\d+(?:\.\d+){0,2})`)

// imageConfig is the part of an image's configuration Servera reads.
type imageConfig struct {
	Env          []string            `json:"Env"`
	Labels       map[string]string   `json:"Labels"`
	Entrypoint   []string            `json:"Entrypoint"`
	Cmd          []string            `json:"Cmd"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts"`
}

// Version is the release an image of ref at digest says it is, from its configuration: an
// official image's version variable, else the OCI version label; "" when it says none.
func (c *registryClient) Version(ctx context.Context, ref, digest string) (string, error) {
	cfg, err := c.config(ctx, ref, digest)
	if err != nil || cfg == nil {
		return "", err
	}
	for _, key := range versionEnv {
		for _, kv := range cfg.Env {
			if v, ok := strings.CutPrefix(kv, key+"="); ok {
				// "18.1-1.pgdg13+1" and "1:11.8.5+maria~ubu2404" are 18.1 and 11.8.5.
				if m := debianVersionRe.FindStringSubmatch(v); m != nil {
					return m[1], nil
				}
				return v, nil
			}
		}
	}
	return cfg.Labels["org.opencontainers.image.version"], nil
}

// Config is the configuration of the image ref names now (its tag), for the server's platform
// family: its entrypoint, command and exposed ports. nil when the registry lists no image for
// Linux on amd64 or arm64.
func (c *registryClient) Config(ctx context.Context, ref string) (*imageConfig, error) {
	repo, err := parseRegistryRef(ref)
	if err != nil {
		return nil, err
	}
	return c.config(ctx, ref, repo.tag)
}

// arches are the architectures an image is read for, the one this server has first: an image can start
// differently on each (Trilium's has its init at /usr/bin/tini on arm64 and at /sbin/tini on amd64).
func (c *registryClient) arches() []string {
	if c.arch == "arm64" {
		return []string{"arm64", "amd64"}
	}
	return []string{"amd64", "arm64"}
}

// config reads the configuration of the image at manifest (a digest or a tag).
func (c *registryClient) config(ctx context.Context, ref, manifest string) (*imageConfig, error) {
	repo, err := parseRegistryRef(ref)
	if err != nil {
		return nil, err
	}
	var m struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := c.getJSON(ctx, repo, "/manifests/"+manifest, manifestAccept, &m); err != nil {
		return nil, err
	}
	if len(m.Manifests) > 0 { // an index: one image per platform, all of one release
		pick := ""
		for _, arch := range c.arches() {
			for _, x := range m.Manifests {
				if x.Platform.OS == "linux" && x.Platform.Architecture == arch {
					pick = x.Digest
					break
				}
			}
			if pick != "" {
				break
			}
		}
		if pick == "" {
			return nil, nil
		}
		if err := c.getJSON(ctx, repo, "/manifests/"+pick, manifestAccept, &m); err != nil {
			return nil, err
		}
	}
	if m.Config.Digest == "" {
		return nil, nil
	}
	var cfg struct {
		Config imageConfig `json:"config"`
	}
	if err := c.getJSON(ctx, repo, "/blobs/"+m.Config.Digest, "*/*", &cfg); err != nil {
		return nil, err
	}
	return &cfg.Config, nil
}

func (c *registryClient) getJSON(ctx context.Context, repo registryRepo, path, accept string, v any) error {
	resp, err := c.do(ctx, http.MethodGet, repo, path, accept)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
}

// do sends a request to the registry, with a token when the registry asks for one.
// registryStatusError is a registry's answer other than 200.
type registryStatusError struct {
	code int
	msg  string
}

func (e registryStatusError) Error() string { return e.msg }

// imageMissing says whether err means the registry has no such image for an anonymous pull: it
// does not exist (404), or exists only behind a login (Docker Hub answers 401 for both).
func imageMissing(err error) bool {
	var se registryStatusError
	return errors.As(err, &se) && (se.code == 401 || se.code == 403 || se.code == 404)
}

func (c *registryClient) do(ctx context.Context, method string, repo registryRepo, path, accept string) (*http.Response, error) {
	u := "https://" + repo.host + "/v2/" + repo.path + path
	key := ""
	cred := registryCredentialOf(ctx)
	basic := false // the registry asked for the credentials themselves, not a token
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		if basic {
			req.SetBasicAuth(cred.Username, cred.secret)
		} else if key != "" {
			c.mu.Lock()
			if t, ok := c.tokens[key]; ok {
				req.Header.Set("Authorization", "Bearer "+t.value)
			}
			c.mu.Unlock()
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			challenge := resp.Header.Get("WWW-Authenticate")
			resp.Body.Close()
			if scheme, _, _ := strings.Cut(challenge, " "); strings.EqualFold(scheme, "Basic") && cred != nil {
				basic = true
				continue
			}
			if key, err = c.token(ctx, challenge, repo); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, registryStatusError{code: resp.StatusCode, msg: fmt.Sprintf("%s answered %s for %s:%s", repo.host, resp.Status, repo.path, repo.tag)}
		}
		return resp, nil
	}
	return nil, errors.New("the registry refused the token it gave")
}

var challengeRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// token gets a pull token for the challenge of a 401, and returns its cache key: anonymous, or
// signed in with the context's registry credentials. A token got with credentials is cached apart,
// under them, so it never answers an anonymous request or another workspace's.
func (c *registryClient) token(ctx context.Context, challenge string, repo registryRepo) (string, error) {
	cred := registryCredentialOf(ctx)
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%s needs credentials: add them under Settings → Sources", repo.host)
	}
	p := map[string]string{}
	for _, m := range challengeRe.FindAllStringSubmatch(params, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", fmt.Errorf("%s gave no usable token address", repo.host)
	}
	scope := p["scope"]
	if scope == "" {
		scope = "repository:" + repo.path + ":pull"
	}
	key := realm.String() + "|" + p["service"] + "|" + scope
	if cred != nil {
		key += "|" + cred.ID.String() + "|" + cred.UpdatedAt.String()
	}
	c.mu.Lock()
	t, ok := c.tokens[key]
	c.mu.Unlock()
	if ok && time.Now().Before(t.expires) {
		return key, nil
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if cred != nil {
		req.SetBasicAuth(cred.Username, cred.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if cred != nil {
			return "", fmt.Errorf("%s refused the credentials for %s (%s)", repo.host, cred.Registry, resp.Status)
		}
		return "", fmt.Errorf("%s gave no anonymous token (%s): the image may be private", repo.host, resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", err
	}
	value := tok.Token
	if value == "" {
		value = tok.AccessToken
	}
	if tok.ExpiresIn <= 0 {
		tok.ExpiresIn = 60
	}
	c.mu.Lock()
	c.tokens[key] = registryToken{value: value, expires: time.Now().Add(time.Duration(tok.ExpiresIn-10) * time.Second)}
	c.mu.Unlock()
	return key, nil
}
