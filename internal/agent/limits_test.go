package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

const (
	aWorkload = "srv-web-0190d6f0000070008000000000000001-0"
	aVolume   = "servera-vol-0190d6f0-0000-7000-8000-000000000001"
	aNetwork  = "servera-env-0190d6f0000070008000000000000001"
	aBuild    = "servera/0190d6f0-0000-7000-8000-000000000001:0190d6f0-0000-7000-8000-000000000002"
)

// asked are the requests with a payload that names something on the server, and those that change it.
var asked = map[string]any{
	protocol.RequestBuild:             protocol.BuildRequest{},
	protocol.RequestFetchFiles:        protocol.FetchFilesRequest{},
	protocol.RequestCheckPages:        protocol.CheckPagesRequest{},
	protocol.RequestInvoke:            protocol.InvokeRequest{},
	protocol.RequestPrepareFunction:   protocol.PrepareFunctionRequest{},
	protocol.RequestExec:              protocol.ExecRequest{},
	protocol.RequestExecTTY:           protocol.ExecTTYRequest{},
	protocol.RequestExecCapture:       protocol.ExecCaptureRequest{},
	protocol.RequestBackup:            protocol.BackupRequest{},
	protocol.RequestRestore:           protocol.RestoreRequest{},
	protocol.RequestRestoreDrill:      protocol.RestoreDrillRequest{},
	protocol.RequestPGRebuild:         protocol.PGRebuildRequest{},
	protocol.RequestPGProbe:           protocol.PGProbeRequest{},
	protocol.RequestRedisProbe:        protocol.RedisProbeRequest{},
	protocol.RequestMySQLProbe:        protocol.MySQLProbeRequest{},
	protocol.RequestMongoProbe:        protocol.MongoProbeRequest{},
	protocol.RequestImportDB:          protocol.ImportDBRequest{},
	protocol.RequestStartUpgrade:      protocol.StartUpgradeRequest{},
	protocol.RequestStartHomeMove:     protocol.StartHomeMoveRequest{},
	protocol.RequestStartHomeReceiver: protocol.StartHomeReceiverRequest{},
	protocol.RequestTakeoverVote:      takeover.Msg{},
	protocol.RequestTakeoverPromote:   protocol.TakeoverPromoteRequest{},
	protocol.RequestVolumeReceive:     protocol.VolumeReceiveRequest{},
	protocol.RequestVolumeSend:        protocol.VolumeSendRequest{},
	protocol.RequestVolumeBackup:      protocol.VolumeBackupRequest{},
	protocol.RequestVolumeRestore:     protocol.VolumeRestoreRequest{},
	protocol.RequestBinlogShip:        protocol.BinlogShipRequest{},
	protocol.RequestBinlogReplay:      protocol.BinlogReplayRequest{},
	protocol.RequestImageReceive:      protocol.ImageReceiveRequest{},
	protocol.RequestImageSend:         protocol.ImageSendRequest{},
	protocol.RequestShipWAL:           protocol.ShipWALRequest{},
	protocol.RequestPITR:              protocol.PITRRequest{},
}

// fill gives every field that names a container, a volume or a network one of a service's, except the
// one at bad, and counts them in at.
func fill(v reflect.Value, bad int, at *int) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.Type().Elem().Kind() == reflect.Struct && strings.HasPrefix(v.Type().Elem().Name(), "CheckVersion") {
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), bad, at)
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[[]protocol.Mount]() {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fill(v.Index(0), bad, at)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f, ok := v.Field(i), ""
			switch v.Type().Field(i).Name {
			case "Container", "SourceContainer":
				ok = aWorkload
			case "Volume":
				ok = aVolume
			case "Network":
				ok = aNetwork
			}
			if ok == "" || f.Kind() != reflect.String {
				fill(f, bad, at)
				continue
			}
			if *at == bad {
				ok = "/"
			}
			*at++
			f.SetString(ok)
		}
	}
}

func request(t *testing.T, kind string, payload any) protocol.Request {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Request{Kind: kind, Payload: b}
}

// Whatever kind of request names a container, a volume or a network, it is a service's.
func TestRequestsNameOnlyWhatIsAServices(t *testing.T) {
	seen := 0
	for kind, payload := range asked {
		for bad := -1; ; bad++ {
			v, n := reflect.New(reflect.TypeOf(payload)).Elem(), 0
			fill(v, bad, &n)
			if f := v.FieldByName("Image"); kind == protocol.RequestBuild || kind == protocol.RequestImageReceive {
				f.SetString(aBuild)
			}
			if bad == n {
				break
			}
			err := mayAsk(request(t, kind, v.Interface()), true)
			if (err != nil) != (bad >= 0) {
				t.Errorf("%s with field %d of %d wrong: %v", kind, bad, n, err)
			}
			seen++
		}
	}
	if seen < len(asked)+20 {
		t.Errorf("only %d cases: the fields were not found", seen)
	}

	for _, c := range []struct {
		name    string
		kind    string
		payload any
		ok      bool
	}{
		{"the agent", protocol.RequestExecCapture, protocol.ExecCaptureRequest{Container: "servera-agent"}, false},
		{"a container's id", protocol.RequestExecCapture, protocol.ExecCaptureRequest{Container: "3f2a9c1b7d5e"}, false},
		{"a helper of the agent's", protocol.RequestExecCapture, protocol.ExecCaptureRequest{Container: "srv-image-receive-0190d6f00000"}, false},
		{"an extra replica", protocol.RequestExecCapture, protocol.ExecCaptureRequest{Container: aWorkload[:len(aWorkload)-1] + "12"}, true},
		{"the host's root", protocol.RequestVolumeSend, protocol.VolumeSendRequest{Volume: "/"}, false},
		{"a volume of Servera's", protocol.RequestVolumeSend, protocol.VolumeSendRequest{Volume: "servera_servera-db"}, false},
		{"a volume with options", protocol.RequestVolumeSend, protocol.VolumeSendRequest{Volume: aVolume + ":/x"}, false},
		{"the host's network", protocol.RequestExec, protocol.ExecRequest{Name: "srv-cron-web", Network: "host"}, false},
		{"Servera's network", protocol.RequestExec, protocol.ExecRequest{Name: "srv-cron-web", Network: "servera-system"}, false},
		{"a cron run", protocol.RequestExec, protocol.ExecRequest{Name: "srv-cron-web-0190d6f0", Network: aNetwork}, true},
		{"a run in Servera's place", protocol.RequestExec, protocol.ExecRequest{Name: "servera-agent", Network: aNetwork}, false},
		{"the backup of Servera's database", protocol.RequestBackup, protocol.BackupRequest{Container: "servera-db"}, true},
		{"a restore into it", protocol.RequestRestore, protocol.RestoreRequest{Container: "servera-db"}, false},
		{"a build of a service's", protocol.RequestBuild, protocol.BuildRequest{Image: aBuild}, true},
		{"a build in the agent's place", protocol.RequestBuild, protocol.BuildRequest{Image: "ghcr.io/servera-build/servera-agent:v1"}, false},
	} {
		if err := mayAsk(request(t, c.kind, c.payload), true); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestDesiredStateNamesOnlyWhatIsAServices(t *testing.T) {
	good := func() *protocol.DesiredState {
		return &protocol.DesiredState{
			Networks:  []protocol.Network{{Name: aNetwork}},
			Volumes:   []protocol.Volume{{Name: aVolume}},
			Workloads: []protocol.Workload{{Name: aWorkload, Network: aNetwork, Mounts: []protocol.Mount{{Volume: aVolume, Path: "/data"}}}},
			Addresses: []protocol.Address{{Name: "srv-addr-web-0190d6f0000070008000000000000001", Network: aNetwork}},
			Proxies:   []protocol.Proxy{{Name: "srv-tcp-web-20001", Network: aNetwork}},
			Poolers:   []protocol.Pooler{{Name: "srv-pool-web-0190d6f0000070008000000000000001", Workload: aWorkload}},
			Takeover:  &protocol.Takeover{Registers: []protocol.TakeoverRegister{{Container: aWorkload}, {}}},
		}
	}
	if err := checkDesired(good()); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*protocol.DesiredState){
		"network":            func(ds *protocol.DesiredState) { ds.Networks[0].Name = "servera-system" },
		"volume":             func(ds *protocol.DesiredState) { ds.Volumes[0].Name = "servera_servera-buildkit-run" },
		"workload":           func(ds *protocol.DesiredState) { ds.Workloads[0].Name = "servera-server" },
		"workload's network": func(ds *protocol.DesiredState) { ds.Workloads[0].Network = "host" },
		"workload's volume":  func(ds *protocol.DesiredState) { ds.Workloads[0].Mounts[0].Volume = "servera_servera-buildkit-run" },
		"address":            func(ds *protocol.DesiredState) { ds.Addresses[0].Name = "servera-edge" },
		"address's network":  func(ds *protocol.DesiredState) { ds.Addresses[0].Network = "servera-system" },
		"proxy":              func(ds *protocol.DesiredState) { ds.Proxies[0].Name = "servera-server" },
		"proxy's network":    func(ds *protocol.DesiredState) { ds.Proxies[0].Network = "host" },
		"pooler":             func(ds *protocol.DesiredState) { ds.Poolers[0].Name = "servera-agent" },
		"pooler's database":  func(ds *protocol.DesiredState) { ds.Poolers[0].Workload = "servera-mesh" },
		"takeover":           func(ds *protocol.DesiredState) { ds.Takeover.Registers[0].Container = "servera-agent" },
	} {
		ds := good()
		spoil(ds)
		if checkDesired(ds) == nil {
			t.Errorf("a wrong %s was taken", name)
		}
	}
}

// What changes Servera itself waits for a control plane the agent is sure of.
func TestServeraChangesOnlyForACertainControlPlane(t *testing.T) {
	for _, kind := range []string{protocol.RequestStartUpgrade, protocol.RequestStartHomeMove, protocol.RequestStartHomeReceiver} {
		if mayAsk(protocol.Request{Kind: kind}, false) == nil {
			t.Errorf("%s from one that is not", kind)
		}
		if err := mayAsk(protocol.Request{Kind: kind}, true); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if err := mayAsk(protocol.Request{Kind: protocol.RequestUpgradeStatus}, false); err != nil {
		t.Errorf("an earlier release is served otherwise: %v", err)
	}
	for addr, want := range map[string]bool{
		"wss://servera.example.com/api/agent/connect":               true,
		"ws://servera-server:8080/api/agent/connect":                true,
		"ws://servera-server.servera-system:8080/api/agent/connect": true,
		"ws://10.127.0.1:51880/api/agent/connect":                   true,
		"ws://192.0.2.7:8080/api/agent/connect":                     false,
		"ws://servera.example.com/api/agent/connect":                false,
		"ws://servera-server.example.com:8080/api/agent/connect":    false,
	} {
		if c := (&controlPlane{}); c.certain(false, addr) != want || !c.certain(true, addr) {
			t.Errorf("%s: certain %v", addr, !want)
		}
	}
}

// A session refuses before anything of a request is done, and goes on.
func TestASessionRefusesWhatIsNotAServices(t *testing.T) {
	for _, req := range []protocol.Request{
		request(t, protocol.RequestExecCapture, protocol.ExecCaptureRequest{Container: "servera-agent", Cmd: []string{"id"}}),
		request(t, protocol.RequestStartUpgrade, protocol.StartUpgradeRequest{Version: "v2", AgentOnly: true,
			AgentImage: "ghcr.io/servera-build/servera-agent@sha256:" + strings.Repeat("a", 64)}),
	} {
		old := &answering{request: &req}
		a := agentFor(t, t.TempDir(), old.start(t))
		if _, err := sessionWith(t, a, old); err != nil {
			t.Fatal(err)
		}
		if old.result.OK || old.result.Error == "" {
			t.Errorf("%s: %+v", req.Kind, old.result)
		}
	}
}

func TestBuildsNoBranchThatIsAnOption(t *testing.T) {
	for _, req := range []protocol.BuildRequest{{Branch: "--upload-pack=x"}, {Commit: "-x", Branch: "main"}} {
		req.RepoURL = t.TempDir()
		if _, _, _, err := gitCheckout(t.Context(), t.TempDir(), req, func(string, string) {}); err == nil || !strings.Contains(err.Error(), "is not a branch") {
			t.Errorf("%+v: %v", req, err)
		}
	}
}
