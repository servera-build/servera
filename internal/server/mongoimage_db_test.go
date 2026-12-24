package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// A MongoDB's image is compared with the running database before a deployment replaces it: refused
// when it cannot open the data, and preceded by a backup when it is another release series.
func TestMongoImageCheck(t *testing.T) {
	f := newKeptFixture(t)
	f.exec(t, `UPDATE services SET template='mongo', slug='mongo' WHERE id=$1`, f.service.ID)
	f.exec(t, `UPDATE deployments SET image='mongo:8.0@sha256:old' WHERE id=$1`, f.deployment.ID)
	sv, err := f.store.GetService(t.Context(), f.service.ID)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var image, runs, fcv string
	var probes, backups int
	var backupFails, silent, oldAgent bool
	fakeAgent(t, f.s, *f.deployment.NodeID, func(kind string, payload json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch kind {
		case protocol.RequestMongoProbe:
			if oldAgent {
				return nil, fmt.Errorf("unknown request kind %q", kind)
			}
			probes++
			return protocol.MongoProbeResult{Version: image}, nil
		case protocol.RequestBackup:
			backups++
			if backupFails {
				return nil, errors.New("the disk is full")
			}
			return protocol.BackupResult{Location: "x", SizeBytes: 10}, nil
		case protocol.RequestExecCapture:
			var req protocol.ExecCaptureRequest
			_ = json.Unmarshal(payload, &req)
			if silent {
				return protocol.ExecCaptureResult{ExitCode: 1, Stderr: "connect ECONNREFUSED"}, nil
			}
			if code := req.Env["SERVERA_CODE"]; strings.Contains(code, "setFeatureCompatibilityVersion") {
				if !strings.Contains(code, `"8.0", confirm: true`) {
					return nil, errors.New("unexpected " + code)
				}
				fcv = "8.0"
				return protocol.ExecCaptureResult{Stdout: `{"ok":1}`}, nil
			}
			return protocol.ExecCaptureResult{Stdout: fmt.Sprintf(`{"version":%q,"compatibility":%q}`, runs, fcv)}, nil
		}
		return struct{}{}, nil
	})
	check := func(tag string) error {
		next := Deployment{ServiceID: sv.ID, EnvironmentID: f.env.ID, NodeID: f.deployment.NodeID, Trigger: "manual",
			Config: model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceImage, Image: "mongo"}}}
		if err := f.store.CreateDeployment(t.Context(), &next); err != nil {
			t.Fatal(err)
		}
		next.Image = tag
		err := f.s.deployer.checkMongoImage(t.Context(), &next, sv, *f.deployment.NodeID)
		f.exec(t, `DELETE FROM deployments WHERE id=$1`, next.ID)
		return err
	}
	for _, c := range []struct {
		name, tag, image, runs, fcv string
		want                        string // a part of the error, "" for none
		probed                      bool
		backups                     int
		set                         func()
	}{
		{"the image it runs", "mongo:8.0@sha256:old", "8.0.40", "8.0.40", "8.0", "", false, 0, nil},
		{"a patch release", "mongo:8.0@sha256:new", "8.0.41", "8.0.40", "8.0", "", true, 0, nil},
		{"a tag that moved to another series", "mongo:8@sha256:new", "8.3.18", "8.0.40", "8.0", "", true, 1, nil},
		{"an upgrade", "mongo:9.0@sha256:new", "9.0.9", "8.0.40", "8.0", "", true, 1, nil},
		{"back again", "mongo:7.0@sha256:new", "7.0.50", "8.0.40", "7.0", "", true, 1, nil},
		{"back too late", "mongo:7.0@sha256:new", "7.0.50", "8.0.40", "8.0", "cannot open", true, 0, nil},
		{"two at once", "mongo:9.0@sha256:new", "9.0.9", "7.0.50", "7.0", "Upgrade to 8.0 first", true, 0, nil},
		{"a backup that fails", "mongo:9.0@sha256:new", "9.0.9", "8.0.40", "8.0", "the disk is full", true, 1, func() { backupFails = true }},
		{"a database that does not answer", "mongo:9.0@sha256:new", "9.0.9", "8.0.40", "8.0", "", true, 1, func() { silent = true }},
		{"an agent that cannot look", "mongo:9.0@sha256:new", "9.0.9", "8.0.40", "8.0", "", false, 1, func() { oldAgent = true }},
	} {
		mu.Lock()
		image, runs, fcv, probes, backups = c.image, c.runs, c.fcv, 0, 0
		backupFails, silent, oldAgent = false, false, false
		if c.set != nil {
			c.set()
		}
		mu.Unlock()
		err := check(c.tag)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want …%s…", c.name, err, c.want)
		}
		if (probes > 0) != c.probed || backups != c.backups {
			t.Errorf("%s: %d probes, %d backups, want probed %v and %d backups", c.name, probes, backups, c.probed, c.backups)
		}
	}

	// Finishing the upgrade moves the data's format to the release that runs, once.
	runs, fcv, silent, oldAgent = "8.0.40", "7.0", false, false
	target := &dbTarget{sv: sv, env: f.env, dep: f.deployment, engine: "mongo"}
	if info, err := f.s.mongoVersionInfo(t.Context(), target); err != nil || info.Compatibility != "7.0" || len(info.Upgrades) != 0 {
		t.Fatalf("before: %+v %v", info, err)
	}
	if _, err := f.s.mongoFinishUpgrade(t.Context(), target); err != nil || fcv != "8.0" {
		t.Fatalf("finish: %v, the data is in the format of %s", err, fcv)
	}
	var conflict conflictError
	if _, err := f.s.mongoFinishUpgrade(t.Context(), target); !errors.As(err, &conflict) {
		t.Fatalf("finished already: %v", err)
	}

	// A database that does not run is left to MongoDB, which refuses what it cannot open; one that
	// never ran has no data.
	f.exec(t, `UPDATE deployments SET status='crashed' WHERE id=$1`, f.deployment.ID)
	probes, backups = 0, 0
	if err := check("mongo:9.0@sha256:new"); err != nil || probes+backups > 0 {
		t.Errorf("not running: %v, %d probes, %d backups", err, probes, backups)
	}
	sv.ID = uuid.New()
	if err := f.s.deployer.checkMongoImage(t.Context(), &Deployment{ServiceID: sv.ID, EnvironmentID: f.env.ID, Image: "mongo:9.0"}, sv, *f.deployment.NodeID); err != nil {
		t.Errorf("a new database: %v", err)
	}
}
