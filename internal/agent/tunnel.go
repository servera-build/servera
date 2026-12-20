package agent

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// The Cloudflare Tunnel connector of an installation with no public server (ADR 0086): cloudflared
// on servera-system, sending every request to the edge. The control plane keeps the tunnel and its
// records; this keeps the connector running with the token it is given.

const (
	tunnelContainerName = "servera-tunnel"
	labelTunnelToken    = "servera.tunnel.token"
	systemNetwork       = "servera-system"
)

// applyTunnel runs the connector t asks for, or removes it when t is nil.
func (r *Runtime) applyTunnel(ctx context.Context, t *protocol.Tunnel) error {
	insp, err := r.docker.ContainerInspect(ctx, tunnelContainerName, client.ContainerInspectOptions{})
	exists := err == nil
	if t == nil {
		if exists {
			_, err := r.docker.ContainerRemove(ctx, tunnelContainerName, client.ContainerRemoveOptions{Force: true})
			return err
		}
		return nil
	}
	if err := r.ensureImage(ctx, t.Image); err != nil {
		return err
	}
	img, err := r.docker.ImageInspect(ctx, t.Image)
	if err != nil {
		return err
	}
	// The token's hash, not the token: labels are visible to anyone who can inspect containers.
	tokenHash := fmt.Sprintf("%x", sha256.Sum256([]byte(t.Token)))[:16]
	if exists && insp.Container.State != nil && insp.Container.State.Running && insp.Container.Image == img.ID &&
		insp.Container.Config != nil && insp.Container.Config.Labels[labelTunnelToken] == tokenHash {
		return nil
	}
	if exists {
		_, _ = r.docker.ContainerRemove(ctx, tunnelContainerName, client.ContainerRemoveOptions{Force: true})
	}
	created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:  tunnelContainerName,
		Image: t.Image,
		Config: &container.Config{
			Cmd:    []string{"tunnel", "--no-autoupdate", "run"},
			Env:    []string{"TUNNEL_TOKEN=" + t.Token},
			Labels: map[string]string{LabelManaged: "true", LabelKind: "system", labelTunnelToken: tokenHash},
		},
		HostConfig: &container.HostConfig{
			NetworkMode:   systemNetwork,
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyAlways},
		},
	})
	if err != nil {
		return err
	}
	_, err = r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{})
	return err
}

// systemSubnet is servera-system's subnet: behind a tunnel, the connector's requests come from it.
func (r *Runtime) systemSubnet(ctx context.Context) string {
	insp, err := r.docker.NetworkInspect(ctx, systemNetwork, client.NetworkInspectOptions{})
	if err != nil || len(insp.Network.IPAM.Config) == 0 {
		return ""
	}
	return insp.Network.IPAM.Config[0].Subnet.String()
}
