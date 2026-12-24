package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A registry that wants a token, as Docker Hub and GHCR do, serving an index of two platforms.
func TestRegistryClient(t *testing.T) {
	const (
		index  = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		amd64  = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
		config = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	)
	tokens := 0
	var host string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			tokens++
			if r.URL.Query().Get("scope") != "repository:library/mysql:pull" {
				t.Errorf("scope %q", r.URL.Query().Get("scope"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "t0k", "expires_in": 300})
			return
		}
		if r.Header.Get("Authorization") != "Bearer t0k" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+host+`/token",service="registry.test",scope="repository:library/mysql:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/library/mysql/manifests/9.7":
			if !strings.Contains(r.Header.Get("Accept"), "image.index") {
				t.Error("the index is not accepted")
			}
			w.Header().Set("Docker-Content-Digest", index)
		case "/v2/library/mysql/manifests/" + index:
			_ = json.NewEncoder(w).Encode(map[string]any{"manifests": []any{
				map[string]any{"digest": "sha256:9", "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
				map[string]any{"digest": amd64, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
			}})
		case "/v2/library/mysql/manifests/" + amd64:
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]string{"digest": config}})
		case "/v2/library/mysql/blobs/" + config:
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]any{"Env": []string{"PATH=/usr/bin", "MYSQL_VERSION=9.7.5.1-1.el9"}}})
		case "/v2/library/mysql/manifests/sha256:9":
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]string{"digest": "sha256:9c"}})
		case "/v2/library/mysql/blobs/sha256:9c":
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]any{"Entrypoint": []string{"/usr/bin/tini"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host = strings.TrimPrefix(srv.URL, "https://")
	c := newRegistryClient(srv.Client())
	c.arch = "amd64"
	ref := host + "/library/mysql:9.7"
	d, err := c.Digest(context.Background(), ref)
	if err != nil || d != index {
		t.Fatalf("digest %q, %v", d, err)
	}
	v, err := c.Version(context.Background(), ref+"@"+d, d)
	if err != nil || v != "9.7.5" {
		t.Fatalf("version %q, %v", v, err)
	}
	// An image can start differently on each architecture: this server's own is read.
	c.arch = "arm64"
	if cfg, err := c.config(context.Background(), ref, d); err != nil || cfg == nil || len(cfg.Entrypoint) != 1 || cfg.Entrypoint[0] != "/usr/bin/tini" {
		t.Errorf("config on arm64: %+v, %v", cfg, err)
	}
	if tokens != 1 {
		t.Errorf("%d tokens fetched, want 1 (cached)", tokens)
	}
	if _, err := c.Digest(context.Background(), host+"/library/mysql:missing"); err == nil {
		t.Error("a missing tag must fail")
	}
}

func TestImageRefs(t *testing.T) {
	d := "sha256:bed06242130285d540e3ab29a3a4128b72a05aeef0753d89320d5c1bd9a3998f"
	if n, g := splitImage("mysql:9.7@" + d); n != "mysql:9.7" || g != d {
		t.Errorf("split: %q %q", n, g)
	}
	if got := pinImage("mysql:9.7@sha256:old", d); got != "mysql:9.7@"+d {
		t.Errorf("pin: %q", got)
	}
	if got := shortDigest(d); got != "sha256:bed062421302" {
		t.Errorf("short: %q", got)
	}
	src := repeatSource(Deployment{Image: "mysql:9.7@" + d, Source: DeploymentSource{Image: "mysql:9.7"}})
	if src.Image != "mysql:9.7" || src.Digest != d {
		t.Errorf("repeat: %+v", src)
	}
	if src := repeatSource(Deployment{Image: "servera/x:y", Source: DeploymentSource{Commit: "abc"}}); src.Digest != "" || src.Commit != "abc" {
		t.Errorf("repeat of a build: %+v", src)
	}
}
