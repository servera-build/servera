// Command servera-server runs the Servera control plane.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/servera-build/servera/internal/db"
	"github.com/servera-build/servera/internal/env"
	"github.com/servera-build/servera/internal/secretbox"
	"github.com/servera-build/servera/internal/server"
	"github.com/servera-build/servera/web"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("servera-server", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "account" {
		if err := account(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dbURL, err := env.Required("SERVERA_DATABASE_URL")
	if err != nil {
		return err
	}
	key, err := env.Required("SERVERA_SECRET_KEY")
	if err != nil {
		return errors.New("SERVERA_SECRET_KEY is required (32 random bytes, base64); generate one with: openssl rand -base64 32")
	}
	box, err := secretbox.FromBase64(key)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, dbURL, 2*time.Minute)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}

	cfg := server.Config{
		Version:                  version,
		Listen:                   env.String("SERVERA_LISTEN", ":8080"),
		DataDir:                  env.String("SERVERA_DATA_DIR", "/var/lib/servera-server"),
		TCPProxyDomain:           env.String("SERVERA_TCP_PROXY_DOMAIN", ""),
		TCPProxyPorts:            env.String("SERVERA_TCP_PROXY_PORTS", "20000-29999"),
		PublicIPs:                env.List("SERVERA_PUBLIC_IPS", nil),
		DNSResolvers:             env.List("SERVERA_DNS_RESOLVERS", []string{"1.1.1.1:53", "8.8.8.8:53"}),
		PostgresImage:            env.String("SERVERA_POSTGRES_IMAGE", "ghcr.io/servera-build/servera-postgres:<major>-<version>"),
		FunctionImage:            env.String("SERVERA_FUNCTION_IMAGE", "ghcr.io/servera-build/servera-function-<runtime>:<version>"),
		UpdateCheck:              updateCheck(),
		ReleasesURL:              env.String("SERVERA_RELEASES_URL", "https://api.github.com/repos/servera-build/servera/releases?per_page=30"),
		CloudflareAPI:            env.String("SERVERA_CLOUDFLARE_API", "https://api.cloudflare.com/client/v4"),
		Tunnel:                   env.String("SERVERA_TUNNEL", ""),
		TunnelImage:              env.String("SERVERA_TUNNEL_IMAGE", "cloudflare/cloudflared:2025.11.1"),
		CloudflareToken:          env.String("SERVERA_CLOUDFLARE_TOKEN", ""),
		NodeLostAfter:            nodeLostAfter(),
		ImageGCMinAge:            durationEnv("SERVERA_IMAGE_GC_MIN_AGE", 24*time.Hour, time.Second),
		VolumeGCGrace:            durationEnv("SERVERA_VOLUME_GC_GRACE", 24*time.Hour, time.Second),
		SubnetReuseAfter:         durationEnv("SERVERA_SUBNET_REUSE_AFTER", 10*time.Minute, 10*time.Second),
		BaseDomain:               env.String("SERVERA_BASE_DOMAIN", "servera.localhost"),
		PanelDomain:              env.String("SERVERA_PANEL_DOMAIN", ""),
		PanelUpstream:            env.String("SERVERA_PANEL_UPSTREAM", ""),
		DisableTLS:               env.Bool("SERVERA_DISABLE_TLS", false),
		TLSMode:                  env.String("SERVERA_TLS_MODE", "acme"),
		DevOrigin:                env.String("SERVERA_DEV_ORIGIN", ""),
		GitHubToken:              env.String("SERVERA_GITHUB_TOKEN", ""),
		GitHubAPIURL:             env.String("SERVERA_GITHUB_API_URL", ""),
		SetupToken:               env.String("SERVERA_SETUP_TOKEN", ""),
		StorageAdminURL:          env.String("SERVERA_STORAGE_ADMIN_URL", "http://servera-storage:3903"),
		StorageAdminToken:        env.String("SERVERA_STORAGE_ADMIN_TOKEN", ""),
		StorageS3Addr:            env.String("SERVERA_STORAGE_S3_ADDR", "servera-storage:3900"),
		StoragePublicURL:         env.String("SERVERA_STORAGE_PUBLIC_URL", ""),
		StorageGatewayListen:     env.String("SERVERA_STORAGE_GATEWAY_LISTEN", ":8081"),
		StorageGatewayUpstream:   env.String("SERVERA_STORAGE_GATEWAY_UPSTREAM", "servera-server:8081"),
		AllowPrivateDestinations: env.Bool("SERVERA_ALLOW_PRIVATE_DESTINATIONS", false),
		BootstrapNodeName:        env.String("SERVERA_BOOTSTRAP_NODE_NAME", ""),
		BootstrapNodeToken:       env.String("SERVERA_BOOTSTRAP_NODE_TOKEN", ""),
		ControlPlaneDBContainer:  env.String("SERVERA_CONTROL_PLANE_DB_CONTAINER", "servera-db"),
	}
	return server.New(cfg, pool, box, web.Handler(), log).Run(ctx)
}

// updateCheck is on unless SERVERA_UPDATE_CHECK says off (off, false, 0 or no).
func updateCheck() bool {
	switch strings.ToLower(strings.TrimSpace(env.String("SERVERA_UPDATE_CHECK", "on"))) {
	case "off", "false", "0", "no":
		return false
	}
	return true
}

// nodeLostAfter reads SERVERA_NODE_LOST_AFTER (ADR 0031): a duration of at least 30s, or "off".
func nodeLostAfter() time.Duration {
	v := env.String("SERVERA_NODE_LOST_AFTER", "3m")
	if v == "off" || v == "0" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 30*time.Second {
		slog.Warn("SERVERA_NODE_LOST_AFTER must be a duration of at least 30s, or off; using 3m", "value", v)
		return 3 * time.Minute
	}
	return d
}

// durationEnv reads a duration of at least min, or def.
func durationEnv(key string, def, min time.Duration) time.Duration {
	v := env.String(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < min {
		slog.Warn("ignoring "+key+": want a duration of at least "+min.String(), "value", v)
		return def
	}
	return d
}

// account recovers an account from the server itself (ADR 0034): whoever can run commands here has
// the server and its secret key already.
//
//	servera-server account reset-password <email>   a new random password, printed once
//	servera-server account reset-two-step <email>    two-step sign-in off
func account(args []string) error {
	if len(args) != 2 || (args[0] != "reset-password" && args[0] != "reset-two-step") {
		return errors.New("usage: servera-server account reset-password <email> | reset-two-step <email>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dbURL, err := env.Required("SERVERA_DATABASE_URL")
	if err != nil {
		return err
	}
	box, err := secretbox.FromBase64(os.Getenv("SERVERA_SECRET_KEY"))
	if err != nil {
		return errors.New("SERVERA_SECRET_KEY is missing or not valid: run this inside the servera-server container")
	}
	pool, err := db.Open(ctx, dbURL, 30*time.Second)
	if err != nil {
		return err
	}
	defer pool.Close()
	st := server.NewStore(pool, box)
	switch args[0] {
	case "reset-password":
		pw, err := server.ResetPassword(ctx, st, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("New password for %s (signed out everywhere, its API tokens revoked): %s\nChange it after signing in: Settings → Account.\n", args[1], pw)
	case "reset-two-step":
		if err := server.ResetTwoStep(ctx, st, args[1]); err != nil {
			return err
		}
		fmt.Printf("Two-step sign-in is off for %s, it is signed out everywhere and its API tokens are revoked. Turn it on again from Settings → Account.\n", args[1])
	}
	return nil
}
