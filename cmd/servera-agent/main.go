// Command servera-agent runs on every node and executes the control plane's desired state.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/servera-build/servera/internal/agent"
	"github.com/servera-build/servera/internal/env"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Subcommands run inside helper containers started by the agent.
	if len(os.Args) > 1 {
		if err := subcommand(ctx, log, os.Args[1], os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}

	token, err := env.Required("SERVERA_NODE_TOKEN")
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
	cfg := agent.Config{
		ServerURL:        env.String("SERVERA_SERVER_URL", "ws://servera-server:8080/api/agent/connect"),
		Token:            token,
		Version:          version,
		BuildKitAddr:     env.String("SERVERA_BUILDKIT_ADDR", "unix:///run/buildkit/buildkitd.sock"),
		EdgeAdmin:        env.String("SERVERA_EDGE_ADMIN", "unix:///run/servera-edge/admin.sock"),
		ACMEEmail:        env.String("SERVERA_ACME_EMAIL", ""),
		AskListen:        env.String("SERVERA_ASK_LISTEN", ":9090"),
		AskURL:           env.String("SERVERA_ASK_URL", "http://servera-agent:9090/ask"),
		DataDir:          env.String("SERVERA_DATA_DIR", "/var/lib/servera"),
		SystemContainers: env.List("SERVERA_SYSTEM_CONTAINERS", []string{"servera-edge", "servera-agent"}),
		AgentImage:       env.String("SERVERA_AGENT_IMAGE", "servera/agent:dev"),
		MeshEndpoint:     env.String("SERVERA_MESH_ENDPOINT", ""),
		Witness:          env.String("SERVERA_WITNESS", "") == "1",
		NoPublicAddress:  env.String("SERVERA_NO_PUBLIC_ADDRESS", "") == "1",
		NetworkGrace:     networkGrace(),
	}
	a, err := agent.New(cfg, log)
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
	if err := a.Run(ctx); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func subcommand(ctx context.Context, log *slog.Logger, name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	switch name {
	case "version":
		fmt.Println("servera-agent", version)
		return nil
	case "proxy":
		var o agent.ProxyOptions
		fs.StringVar(&o.Listen, "listen", "", "address to listen on")
		fs.StringVar(&o.Target, "target", "", "ip:port to forward to")
		fs.StringVar(&o.Protocol, "protocol", "", "database protocol on the target: postgres, mysql, redis or mongo")
		fs.StringVar(&o.TLSDir, "tls-dir", "", "directory with <host>.crt and <host>.key")
		fs.StringVar(&o.TLSHost, "tls-host", "", "host name of the certificate to present")
		fs.BoolVar(&o.RequireTLS, "require-tls", false, "refuse clients that do not negotiate TLS")
		_ = fs.Parse(args)
		return agent.RunProxy(ctx, o, log)
	case "mesh-apply":
		return agent.MeshApply(os.Stdin)
	case "voter-relay":
		listen := fs.String("listen", "", "mesh address and port to listen on")
		socket := fs.String("socket", "", "the agent's voter socket")
		_ = fs.Parse(args)
		return agent.RunVoterRelay(ctx, *listen, *socket, netip.MustParsePrefix(agent.MeshRange), log)
	case "volume-receive":
		listen := fs.String("listen", "", "mesh address to listen on")
		token := fs.String("token", "", "one-time transfer token")
		dir := fs.String("dir", "/data", "target directory")
		replace := fs.Bool("replace", false, "overwrite a stale copy")
		_ = fs.Parse(args)
		return agent.VolumeReceiveMain(ctx, *listen, *token, *dir, *replace)
	case "image-receive":
		listen := fs.String("listen", "", "mesh address to listen on")
		token := fs.String("token", "", "one-time transfer token")
		image := fs.String("image", "", "name the image has once loaded")
		dir := fs.String("dir", "/var/lib/servera/image-copies", "where the stream waits until it is verified")
		_ = fs.Parse(args)
		return agent.ImageReceiveMain(ctx, *listen, *token, *image, *dir)
	case "image-send":
		to := fs.String("to", "", "receiver address")
		token := fs.String("token", "", "one-time transfer token")
		image := fs.String("image", "", "image to send")
		_ = fs.Parse(args)
		return agent.ImageSendMain(ctx, *to, *token, *image)
	case "volume-archive":
		dir := fs.String("dir", "/data", "volume directory")
		_ = fs.Parse(args)
		return agent.VolumeArchiveMain(*dir, os.Stdout, os.Stderr)
	case "volume-extract":
		dir := fs.String("dir", "/data", "volume directory")
		_ = fs.Parse(args)
		return agent.VolumeExtractMain(*dir, os.Stdin)
	case "volume-send":
		to := fs.String("to", "", "receiver address")
		token := fs.String("token", "", "one-time transfer token")
		dir := fs.String("dir", "/data", "source directory")
		_ = fs.Parse(args)
		return agent.VolumeSendMain(ctx, *to, *token, *dir)
	}
	return fmt.Errorf("unknown command %q", name)
}

// networkGrace reads SERVERA_NETWORK_GRACE: how old an unused environment network must be
// before the agent removes it, at least 10s (tests shorten it); 10 minutes by default.
func networkGrace() time.Duration {
	v := env.String("SERVERA_NETWORK_GRACE", "")
	if v == "" {
		return agent.DefaultNetworkGrace
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 10*time.Second {
		slog.Warn("ignoring SERVERA_NETWORK_GRACE: want a duration of at least 10s", "value", v)
		return agent.DefaultNetworkGrace
	}
	return d
}
