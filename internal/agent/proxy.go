package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// ---- TCP proxy for services on other nodes ---------------------------------------------------

// RunProxy forwards TCP connections from opts.Listen to opts.Target until ctx is done, speaking
// TLS for a database protocol when it has a certificate (ADR 0037). It runs as the entrypoint of
// proxy containers ("servera-agent proxy").
func RunProxy(ctx context.Context, opts ProxyOptions, log *slog.Logger) error {
	ln, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	p := &tlsProxy{opts: opts, certs: newCertFile(opts.TLSDir, opts.TLSHost), log: log}
	p.dial = func(ctx context.Context) (net.Conn, error) {
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		up, err := d.DialContext(ctx, "tcp", opts.Target)
		if err != nil {
			log.Warn("proxy dial", "target", opts.Target, "err", err)
		}
		return up, err
	}
	log.Info("proxy listening", "listen", opts.Listen, "target", opts.Target, "protocol", opts.Protocol,
		"tls", p.canTLS(), "requireTLS", opts.RequireTLS)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go p.handle(ctx, c)
	}
}

func proxyHash(p protocol.Proxy) string {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

// applyProxies converges proxy containers to the desired list.
func (r *Runtime) applyProxies(ctx context.Context, image, dataDir string, proxies []protocol.Proxy) error {
	res, err := r.docker.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: client.Filters{}.Add("label", LabelManaged+"=true").Add("label", LabelKind+"=proxy"),
	})
	if err != nil {
		return err
	}
	existing := map[string]container.Summary{}
	for _, c := range res.Items {
		existing[strings.TrimPrefix(c.Names[0], "/")] = c
	}
	imageID := ""
	if len(proxies) > 0 {
		if err := r.ensureImage(ctx, image); err != nil {
			return err
		}
		if img, err := r.docker.ImageInspect(ctx, image); err == nil {
			imageID = img.ID
		}
	}
	var errs []error
	// Proxies that speak TLS mount only the directory with their certificates (ADR 0037).
	var tlsMount *mount.Mount
	for _, p := range proxies {
		if p.TLSHost == "" || tlsMount != nil {
			continue
		}
		// The directory must exist before Docker mounts it; the certificates arrive later.
		if err := os.MkdirAll(filepath.Join(dataDir, tcpTLSSubdir), 0o700); err != nil {
			errs = append(errs, fmt.Errorf("proxy certificates: %w", err))
			break
		}
		dm, err := r.dataMount(ctx, dataDir)
		if err != nil {
			errs = append(errs, fmt.Errorf("proxy certificates: %w", err))
			break
		}
		m := mount.Mount{Type: dm.Type, Source: dm.Source, Target: "/tls", ReadOnly: true}
		if dm.Type == mount.TypeVolume {
			m.VolumeOptions = &mount.VolumeOptions{Subpath: tcpTLSSubdir}
		} else {
			m.Source = strings.TrimSuffix(dm.Source, "/") + "/" + tcpTLSSubdir
		}
		tlsMount = &m
	}
	want := map[string]bool{}
	for _, p := range proxies {
		want[p.Name] = true
		hash := proxyHash(p) + "-" + strings.TrimPrefix(imageID, "sha256:")[:min(12, len(strings.TrimPrefix(imageID, "sha256:")))]
		if cur, ok := existing[p.Name]; ok {
			if cur.Labels[LabelConfigHash] == hash && cur.State == container.StateRunning {
				continue
			}
			_ = r.removeContainer(ctx, cur.ID, 1)
		}
		args := []string{"servera-agent", "proxy", "--listen", ":" + strconv.Itoa(p.Port), "--target", p.Target}
		if p.Protocol != "" {
			args = append(args, "--protocol", p.Protocol)
		}
		cfg := &container.Config{
			Entrypoint: args,
			Labels:     map[string]string{LabelManaged: "true", LabelKind: "proxy", LabelConfigHash: hash},
		}
		hostCfg := &container.HostConfig{
			RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyAlways},
			SecurityOpt:    []string{"no-new-privileges:true"},
			ReadonlyRootfs: true,
		}
		if p.TLSHost != "" && tlsMount != nil {
			cfg.Entrypoint = append(cfg.Entrypoint, "--tls-dir", "/tls", "--tls-host", p.TLSHost)
			if p.RequireTLS {
				cfg.Entrypoint = append(cfg.Entrypoint, "--require-tls")
			}
			hostCfg.Mounts = []mount.Mount{*tlsMount}
		}
		// A TCP proxy publishes its port through Docker's default bridge, so the public path
		// never touches the environment network (whose range the mesh firewall keeps closed
		// to outside traffic), and joins the environment network only to dial the service.
		primary, aliases := p.Network, p.Aliases
		if p.PublishPort > 0 {
			primary, aliases = "bridge", nil
			port, err := network.ParsePort(strconv.Itoa(p.Port) + "/tcp")
			if err != nil {
				errs = append(errs, err)
				continue
			}
			cfg.ExposedPorts = network.PortSet{port: struct{}{}}
			hostCfg.PortBindings = network.PortMap{port: {{HostPort: strconv.Itoa(p.PublishPort)}}}
		}
		created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
			Name:       p.Name,
			Image:      image,
			Config:     cfg,
			HostConfig: hostCfg,
			NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
				primary: {Aliases: aliases},
			}},
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("proxy %s: %w", p.Name, err))
			continue
		}
		if p.PublishPort > 0 {
			// Dial the service through its environment network; no names are registered.
			if _, err := r.docker.NetworkConnect(ctx, p.Network, client.NetworkConnectOptions{Container: created.ID}); err != nil {
				errs = append(errs, fmt.Errorf("proxy %s: connect %s: %w", p.Name, p.Network, err))
				_ = r.removeContainer(ctx, created.ID, 1)
				continue
			}
		}
		if _, err := r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			errs = append(errs, err)
		}
	}
	for name, c := range existing {
		if !want[name] {
			_ = r.removeContainer(ctx, c.ID, 1)
		}
	}
	return errors.Join(errs...)
}

// ---- volume transfer between nodes -------------------------------------------------------------

// runHostOneOff runs the agent image with the host network and a volume mounted at /data,
// waits for it to exit and returns its output (the JSON result on the last line).
func (r *Runtime) runHostOneOff(ctx context.Context, image, name, volume string, args []string, timeout time.Duration) (string, error) {
	return r.runHostOneOffBinds(ctx, image, name, []string{volume + ":/data"}, args, timeout)
}

// runHostOneOffBinds runs the agent image once on the host network with the given binds and returns
// its output.
func (r *Runtime) runHostOneOffBinds(ctx context.Context, image, name string, binds, args []string, timeout time.Duration) (string, error) {
	return r.runHostOneOffWatched(ctx, image, name, binds, args, timeout, nil)
}

// runHostOneOffWatched is runHostOneOffBinds that also hands each line to onLine as it is printed.
func (r *Runtime) runHostOneOffWatched(ctx context.Context, image, name string, binds, args []string, timeout time.Duration, onLine func(string)) (string, error) {
	if err := r.ensureImage(ctx, image); err != nil {
		return "", err
	}
	_, _ = r.docker.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true})
	created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:  name,
		Image: image,
		Config: &container.Config{
			Entrypoint: append([]string{"servera-agent"}, args...),
			Labels:     map[string]string{LabelManaged: "true", LabelKind: "exec"},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "host",
			Binds:       binds,
		},
	})
	if err != nil {
		return "", err
	}
	defer func() {
		_, _ = r.docker.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
	}()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := r.docker.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return "", err
	}
	if onLine != nil {
		go func() { _ = r.StreamLogsByID(ctx, created.ID, name, func(l protocol.LogLine) { onLine(l.Line) }) }()
	}
	var code int64
	select {
	case res := <-wait.Result:
		code = res.StatusCode
	case err := <-wait.Error:
		return "", err
	case <-ctx.Done():
		return "", fmt.Errorf("transfer timed out after %s", timeout)
	}
	var out strings.Builder
	_ = r.StreamLogsByID(context.Background(), created.ID, name, func(l protocol.LogLine) { out.WriteString(l.Line + "\n") })
	if code != 0 {
		return "", fmt.Errorf("transfer failed (exit %d): %s", code, lastLines(out.String(), 5))
	}
	return out.String(), nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

func parseTransferResult(out string) (*protocol.VolumeTransferResult, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var res protocol.VolumeTransferResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		return nil, fmt.Errorf("unexpected transfer output: %s", lastLines(out, 3))
	}
	return &res, nil
}

func (r *Runtime) VolumeReceive(ctx context.Context, image string, req protocol.VolumeReceiveRequest) (*protocol.VolumeTransferResult, error) {
	if err := r.ensureVolume(ctx, req.Volume); err != nil {
		return nil, err
	}
	args := []string{"volume-receive", "--listen", req.Listen, "--token", req.Token, "--dir", "/data"}
	if req.Replace {
		args = append(args, "--replace")
	}
	out, err := r.runHostOneOff(ctx, image, "srv-receive-"+strings.TrimPrefix(req.Volume, "servera-vol-"), req.Volume, args, 6*time.Hour)
	if err != nil {
		return nil, err
	}
	return parseTransferResult(out)
}

func (r *Runtime) VolumeSend(ctx context.Context, image string, req protocol.VolumeSendRequest, logf LogFunc) (*protocol.VolumeTransferResult, error) {
	// What runs on it goes on writing here after its files were read, and that would be lost.
	if users, err := r.volumeUsers(ctx, req.Volume); err != nil {
		return nil, err
	} else if len(users) > 0 {
		name := users[0].ID
		if len(users[0].Names) > 0 {
			name = strings.TrimPrefix(users[0].Names[0], "/")
		}
		return nil, fmt.Errorf("%s still runs on the volume: wait until it has stopped, then try again", name)
	}
	// The sender's progress lines go to the control plane as they come (a move shows its copy).
	onLine := func(line string) {
		if strings.HasPrefix(line, protocol.TransferProgress) {
			logf("system", line)
		}
	}
	out, err := r.runHostOneOffWatched(ctx, image, "srv-send-"+strings.TrimPrefix(req.Volume, "servera-vol-"),
		[]string{req.Volume + ":/data"}, []string{"volume-send", "--to", req.Target, "--token", req.Token, "--dir", "/data"}, 6*time.Hour, onLine)
	if err != nil {
		return nil, err
	}
	return parseTransferResult(out)
}
