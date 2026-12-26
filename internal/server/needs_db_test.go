package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/offsite"
)

// Things go wrong one at a time. Each gives exactly one row, in its words and rank and with the
// screen that ends it, and the row leaves by itself once it is mended.
func TestNeedsComeAndGo(t *testing.T) {
	f := newKeptFixture(t)
	s := f.s
	s.platform = newPlatformMonitor()
	ctx := t.Context()
	sid, eid, node := f.service.ID, f.env.ID, *f.deployment.NodeID
	// What a check of the domain found, some time ago.
	look := func(found DomainDNS, ago time.Duration) {
		t.Helper()
		var id uuid.UUID
		f.one(t, &id, `SELECT id FROM domains WHERE hostname=$1`, keptHost)
		at := time.Now().Add(ago)
		found.CheckedAt, found.Found = &at, []string{}
		if err := s.store.SaveDomainCheck(ctx, id, found); err != nil {
			t.Fatal(err)
		}
	}
	live := func() {
		t.Helper()
		ends := time.Now().Add(80 * 24 * time.Hour)
		look(DomainDNS{State: DNSLive, CertExpiresAt: &ends}, 0)
	}
	live()
	f.exec(t, `UPDATE nodes SET status='online', version='v-test'`)
	f.exec(t, `UPDATE users SET totp_enabled_at=now()`)
	if err := s.store.SetSetting(ctx, settingRecoveryKitSaved, recoveryKitSaved{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO need_snoozes (user_id, need_id, until) SELECT $1, n, now() + interval '1 day' FROM unnest(ARRAY['offsite','no-channel']) n`, f.owner.ID)

	list := func() NeedsList {
		t.Helper()
		if err := s.collectNeeds(ctx); err != nil {
			t.Fatal(err)
		}
		v := needsViewer{user: f.owner.ID, admin: true, projects: map[uuid.UUID]string{f.project.ID: "owner"}, snoozed: map[string]bool{"offsite": true, "no-channel": true}}
		return s.needs.latest().listFor(v, time.Now())
	}
	if got := list(); len(got.Rows) != 0 || got.State != needsFine {
		t.Fatalf("before anything breaks: %s %+v", got.State, got.Rows)
	}

	failed := uuid.New()
	deploy := func(id uuid.UUID, status DeploymentStatus, detail string) {
		f.exec(t, `INSERT INTO deployments (id, service_id, environment_id, node_id, status, status_detail, trigger, config, created_at, updated_at, finished_at)
			SELECT $1, service_id, environment_id, node_id, $3, $4, 'manual', config, now(), now(), now() FROM deployments WHERE id=$2`, id, f.deployment.ID, status, detail)
	}
	drill, monitor, preview, cronRun, badBackup := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	alert := func(kind string) string { return "node:" + node.String() + ":" + kind }
	for _, c := range []struct {
		name  string
		wreck func()
		mend  func()
		title string
		rank  string
		place string
		tab   string
	}{
		{"a failed deploy, the old version serves",
			func() { deploy(failed, StatusFailed, "The build failed. See its logs.") },
			func() { f.exec(t, `DELETE FROM deployments WHERE id=$1`, failed) },
			"The last deployment of Test Database failed", needWaiting, "deployment", ""},
		{"a crash",
			func() {
				f.exec(t, `UPDATE deployments SET status='crashed', status_detail='exit code 1'||chr(10)||'stack' WHERE id=$1`, f.deployment.ID)
			},
			func() {
				f.exec(t, `UPDATE deployments SET status='active', status_detail='' WHERE id=$1`, f.deployment.ID)
			},
			"Test Database is down", needBroken, "deployment", ""},
		{"a domain that led here",
			func() { look(DomainDNS{State: DNSMissing}, 0) },
			live,
			keptHost + " does not lead here any more", needBroken, "service", "settings"},
		{"a domain that led here through a proxy, without a certificate to show",
			func() {
				look(DomainDNS{State: DNSLive}, -10*time.Minute)
				look(DomainDNS{State: DNSElsewhere}, 0)
			},
			live,
			keptHost + " does not lead here any more", needBroken, "service", "settings"},
		{"a domain that led here and does not answer for five minutes",
			func() {
				// Long after the last check, as after an upgrade: one that fails is no news, and neither is a lookup
				// that failed before it.
				look(DomainDNS{State: DNSLive}, -5*time.Hour)
				look(DomainDNS{State: DNSError}, -10*time.Minute)
				look(DomainDNS{State: DNSReady}, -5*time.Minute)
				if got := list(); len(got.Rows) != 0 {
					t.Errorf("one check that failed: %+v", got.Rows)
				}
				look(DomainDNS{State: DNSReady}, 0)
			},
			live,
			keptHost + " does not answer any more", needBroken, "service", "settings"},
		{"a domain that never led here",
			func() { f.exec(t, `UPDATE domains SET reached_at=NULL`); look(DomainDNS{State: DNSMissing}, 0) },
			live,
			keptHost + " does not lead here yet", needWaiting, "service", "settings"},
		{"a domain on a network with its own DNS",
			func() {
				s.cfg.TLSMode = "internal"
				f.exec(t, `UPDATE domains SET reached_at=NULL`)
				look(DomainDNS{State: DNSMissing, Detail: "There is no DNS record for this name yet."}, 0)
				if got := list(); len(got.Rows) != 1 || got.Rows[0].Detail != "There is no DNS record for this name yet." || got.Rows[0].Action.Label != "Open Domain" {
					t.Errorf("it names a record its settings do not show: %+v", got.Rows)
				}
				look(DomainDNS{State: DNSLocal}, -time.Minute)
				look(DomainDNS{State: DNSMissing}, 0)
			},
			func() { s.cfg.TLSMode = ""; live() },
			keptHost + " does not lead here any more", needBroken, "service", "settings"},
		{"addresses Servera gave, after their record went",
			func() {
				f.exec(t, `INSERT INTO domains (id, service_id, environment_id, hostname, kind, status, dns_state, dns_checked_at, reached_at)
					SELECT gen_random_uuid(), $1, $2, h || '.apps.example.com', 'generated', 'active', 'missing', now(), now() - interval '1 hour' FROM unnest(ARRAY['a','b']) h`, sid, eid)
			},
			func() { f.exec(t, `DELETE FROM domains WHERE kind='generated'`) },
			"2 addresses do not answer", needBroken, "settings", ""},
		{"addresses Servera gave, whose certificates are not renewed",
			func() {
				f.exec(t, `INSERT INTO domains (id, service_id, environment_id, hostname, kind, status, dns_state, dns_checked_at, reached_at, cert_expires_at)
					SELECT gen_random_uuid(), $1, $2, h || '.apps.example.com', 'generated', 'active', 'live', now(), now(), now() + interval '5 days' FROM unnest(ARRAY['a','b']) h`, sid, eid)
			},
			func() { f.exec(t, `DELETE FROM domains WHERE kind='generated'`) },
			"The certificates of 2 addresses are not renewing", needWaiting, "settings", ""},
		{"a certificate that is not renewed",
			func() { f.exec(t, `UPDATE domains SET cert_expires_at=now() + interval '5 days'`) },
			func() { f.exec(t, `UPDATE domains SET cert_expires_at=now() + interval '80 days'`) },
			keptHost + "'s certificate is not renewing", needWaiting, "service", "settings"},
		{"a backup that failed",
			func() {
				f.exec(t, `INSERT INTO backups (id, service_id, environment_id, kind, trigger, status, status_detail, created_at, finished_at) VALUES ($1,$2,$3,'logical','schedule','failed','No space left on device',now(),now())`, badBackup, sid, eid)
			},
			func() { f.exec(t, `DELETE FROM backups WHERE id=$1`, badBackup) },
			"The last backup of Test Database failed", needWaiting, "service", "backups"},
		{"a restore test that failed",
			func() {
				f.exec(t, `INSERT INTO restore_drills (id, service_id, environment_id, trigger, status, detail, finished_at) VALUES ($1,$2,$3,'schedule','failed','pg_restore: could not read',now())`, drill, sid, eid)
			},
			func() { f.exec(t, `UPDATE restore_drills SET status='succeeded' WHERE id=$1`, drill) },
			"The last test restore of Test Database failed", needWaiting, "service", "backups"},
		{"a monitor",
			func() {
				f.exec(t, `INSERT INTO monitors (id, project_id, service_id, environment_id, name, metric, threshold, state, last_value, state_changed_at) VALUES ($1,$2,$3,$4,'Memory above 80%','memory_percent',80,'alerting',91.4,now())`, monitor, f.project.ID, sid, eid)
			},
			func() { f.exec(t, `UPDATE monitors SET state='ok' WHERE id=$1`, monitor) },
			"Memory above 80%", needWaiting, "health", ""},
		{"a pull request from a fork",
			func() {
				f.exec(t, `INSERT INTO previews (id, project_id, repo, number, title, author, head_ref, base_ref, state) VALUES ($1,$2,'acme/shop',12,'Fix the cart','ada','fix','main','fork')`, preview, f.project.ID)
			},
			func() { f.exec(t, `UPDATE previews SET state='dismissed' WHERE id=$1`, preview) },
			"Pull request #12 is from a fork", needWaiting, "previews", ""},
		{"a job whose run failed",
			func() {
				f.exec(t, `UPDATE deployments SET config=jsonb_set(config, '{deploy}', '{"cronSchedule":"0 3 * * *"}') WHERE id=$1`, f.deployment.ID)
				f.exec(t, `INSERT INTO cron_runs (id, service_id, environment_id, trigger, status, detail, finished_at) VALUES ($1,$2,$3,'schedule','failed','exited with code 1; it last printed: no such table',now())`, cronRun, sid, eid)
			},
			func() { f.exec(t, `UPDATE cron_runs SET status='succeeded' WHERE id=$1`, cronRun) },
			"The last run of Test Database failed", needWaiting, "service", ""},
		{"a bucket's backup",
			func() {
				_ = s.saveSealed(ctx, settingBackupTarget, offsite.Target{})
				f.exec(t, `INSERT INTO bucket_instances (service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc, mirror_error) VALUES ($1,$2,'files-a1','g','GK','','access denied')`, sid, eid)
			},
			func() {
				f.exec(t, `DELETE FROM bucket_instances`)
				f.exec(t, `DELETE FROM settings WHERE key=$1`, settingBackupTarget)
			},
			"The last backup of Test Database failed", needWaiting, "service", ""},
		{"a restore that broke off",
			func() {
				_ = s.saveSealed(ctx, settingBackupTarget, offsite.Target{})
				f.exec(t, `INSERT INTO bucket_instances (service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc, restore_state, restore_detail)
					VALUES ($1,$2,'files-a1','g','GK','','failed','The restore stopped after 3 objects: read a.pdf: sftp open a.pdf: connection lost')`, sid, eid)
			},
			func() {
				f.exec(t, `DELETE FROM bucket_instances`)
				f.exec(t, `DELETE FROM settings WHERE key=$1`, settingBackupTarget)
			},
			"The last restore of Test Database failed", needWaiting, "service", ""},
		{"a storage that takes no copies",
			func() {
				_ = s.saveSealed(ctx, settingBackupTarget, offsite.Target{})
				for _, name := range []string{"files", "media"} {
					f.exec(t, `INSERT INTO services (id, project_id, name, slug, kind) VALUES (gen_random_uuid(),$1,$2,$2,'bucket')`, f.project.ID, name)
				}
				f.exec(t, `INSERT INTO bucket_instances (service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc, mirror_error)
					SELECT id, $1, name || '-a1', name, 'GK', '', 'no route to host' FROM services WHERE kind='bucket'`, eid)
			},
			func() {
				f.exec(t, `DELETE FROM services WHERE kind='bucket'`)
				f.exec(t, `DELETE FROM settings WHERE key=$1`, settingBackupTarget)
			},
			"The last backups of 2 buckets failed", needWaiting, "settings", ""},
		{"a storage that does not answer",
			func() {
				for _, name := range []string{"files", "media"} {
					f.exec(t, `INSERT INTO services (id, project_id, name, slug, kind) VALUES (gen_random_uuid(),$1,$2,$2,'bucket')`, f.project.ID, name)
				}
				f.exec(t, `INSERT INTO service_instances (id, service_id, environment_id) SELECT gen_random_uuid(), id, $1 FROM services WHERE kind='bucket'`, eid)
				f.exec(t, `INSERT INTO bucket_instances (service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc)
					SELECT id, $1, name || '-a1', name, 'GK', '' FROM services WHERE kind='bucket'`, eid)
				s.platform.storageAway = time.Now().Add(-time.Hour)
			},
			func() {
				f.exec(t, `DELETE FROM service_instances WHERE service_id IN (SELECT id FROM services WHERE kind='bucket')`)
				f.exec(t, `DELETE FROM services WHERE kind='bucket'`)
				s.platform.storageAway = time.Time{}
			},
			"2 buckets cannot be reached", needBroken, "project", ""},
		{"a server that is away",
			func() {
				f.exec(t, `INSERT INTO platform_alerts (key, state, message) VALUES ($1,'alerting','🔴') ON CONFLICT (key) DO UPDATE SET state='alerting'`, alert("offline"))
				s.platform.offlineSeen[node] = time.Now().Add(-time.Hour)
			},
			func() {
				f.exec(t, `UPDATE platform_alerts SET state='ok'`)
				delete(s.platform.offlineSeen, node)
			},
			"test-node does not answer", needBroken, "server", ""},
		{"a server that is away, and all that follows from it",
			func() {
				f.exec(t, `INSERT INTO platform_alerts (key, state, message) VALUES ($1,'alerting','🔴') ON CONFLICT (key) DO UPDATE SET state='alerting'`, alert("offline"))
				deploy(failed, StatusFailed, "Server offline: the server holding this service's volume is offline")
				f.exec(t, `UPDATE deployments SET status='crashed' WHERE id=$1`, f.deployment.ID)
				f.exec(t, `INSERT INTO backups (id, service_id, environment_id, node_id, kind, trigger, status, status_detail, created_at, finished_at) VALUES ($1,$2,$3,$4,'logical','schedule','failed','agent disconnected',now(),now())`, badBackup, sid, eid, node)
				f.exec(t, `UPDATE restore_drills SET status='failed', backup_id=$2 WHERE id=$1`, drill, badBackup)
				f.exec(t, `UPDATE monitors SET state='alerting' WHERE id=$1`, monitor)
				f.exec(t, `UPDATE cron_runs SET status='failed' WHERE id=$1`, cronRun)
				look(DomainDNS{State: DNSLive}, -20*time.Minute)
				look(DomainDNS{State: DNSReady}, 0)
				member := needsViewer{user: f.owner.ID, projects: map[uuid.UUID]string{f.project.ID: "member"}}
				list()
				if got := s.needs.latest().listFor(member, time.Now()); len(got.Rows) != 1 || got.Rows[0].Title != "Test Database cannot be reached" {
					t.Errorf("who cannot see servers is told %+v", got.Rows)
				}
			},
			func() {
				f.exec(t, `UPDATE platform_alerts SET state='ok'`)
				f.exec(t, `DELETE FROM deployments WHERE id=$1`, failed)
				f.exec(t, `UPDATE deployments SET status='active' WHERE id=$1`, f.deployment.ID)
				f.exec(t, `UPDATE restore_drills SET status='succeeded'`)
				f.exec(t, `DELETE FROM backups WHERE id=$1`, badBackup)
				f.exec(t, `UPDATE monitors SET state='ok'`)
				f.exec(t, `UPDATE cron_runs SET status='succeeded'`)
				live()
			},
			"test-node does not answer", needBroken, "server", ""},
		{"a server short of memory",
			func() {
				f.exec(t, `INSERT INTO platform_alerts (key, state, message) VALUES ($1,'alerting','🔴')`, alert("memory"))
			},
			func() { f.exec(t, `UPDATE platform_alerts SET state='ok'`) },
			"test-node is short of memory", needWaiting, "server", ""},
		{"a disk that fills up",
			func() {
				f.exec(t, `INSERT INTO metric_samples (ts, kind, target_id, disk_free, disk_total)
					SELECT now() - make_interval(hours => h), 'node', $1, (20 + h) * 1000000000::bigint, 200000000000 FROM generate_series(0, 72) h`, node)
				s.needs.disksAt = time.Time{}
			},
			func() { f.exec(t, `DELETE FROM metric_samples`); s.needs.disksAt = time.Time{} },
			"The disk of test-node is full in about 1 day", needWaiting, "server", ""},
		{"Servera's own backup",
			func() {
				_ = s.store.SetSetting(ctx, settingControlPlaneBackups, []controlPlaneBackup{{Error: "no node online", CreatedAt: time.Now()}})
			},
			func() {
				_ = s.store.SetSetting(ctx, settingControlPlaneBackups, []controlPlaneBackup{{CreatedAt: time.Now()}})
			},
			"Servera's own backup failed", needWaiting, "settings", ""},
	} {
		c.wreck()
		got := list()
		if len(got.Rows) != 1 {
			t.Errorf("%s: %d rows, want one: %+v", c.name, len(got.Rows), got.Rows)
		} else {
			r := got.Rows[0]
			if r.Title != c.title || r.Rank != c.rank || r.Action.Place != c.place || r.Action.Tab != c.tab {
				t.Errorf("%s: %q (%s, %s/%s), want %q (%s, %s/%s)", c.name, r.Title, r.Rank, r.Action.Place, r.Action.Tab, c.title, c.rank, c.place, c.tab)
			}
			if r.Action.Label == "" || !strings.HasPrefix(r.Action.URL, "https://servera.test/") || r.Since.IsZero() || time.Since(r.Since) < -time.Minute {
				t.Errorf("%s: button %q to %q, since %s", c.name, r.Action.Label, r.Action.URL, r.Since)
			}
			if got.State != needsNeeds || got.Count != 1 {
				t.Errorf("%s: %s, count %d", c.name, got.State, got.Count)
			}
		}
		c.mend()
		if got := list(); len(got.Rows) != 0 {
			t.Errorf("%s: still there after it was mended: %+v", c.name, got.Rows)
		}
	}
}

// A disk is said to fill up only when it still does, at the slower of the week's pace and the last day's.
func TestDiskForecast(t *testing.T) {
	f := newKeptFixture(t)
	f.s.platform = newPlatformMonitor()
	node := *f.deployment.NodeID
	f.exec(t, `UPDATE nodes SET status='online'`)
	for _, c := range []struct {
		name  string
		free  string // GB free, h hours ago
		hours int    // measured for so long
		want  string // the row, "" for none
		fact  bool   // whether anything is said about disks
	}{
		{"fills at one pace", "20 + h * 5 / 24.0", 168, "The disk of test-node is full in about 4 days", true},
		{"loses it at one moment of the day", "20 + 5 * div(h + 7, 24)", 168, "The disk of test-node is full in about 4 days", true},
		{"filled fast, now slower", "20 + h * 2 / 24.0 + greatest(h - 48, 0) * 8 / 24.0", 168, "The disk of test-node is full in about 10 days", true},
		{"filled for four days, then stopped", "20 + greatest(h - 72, 0) * 10 / 24.0", 168, "", true},
		{"lost much at once in the middle of the week", "CASE WHEN h > 84 THEN 60 ELSE 20 END", 168, "", true},
		{"filled for six days, then some was freed", "CASE WHEN h < 24 THEN 33 ELSE 18 + (h - 24) * 7 / 24.0 END", 168, "", true},
		{"a server's first two days", "20 + h * 10 / 24.0", 48, "", false},
	} {
		f.exec(t, `DELETE FROM metric_samples`)
		f.exec(t, `INSERT INTO metric_samples (ts, kind, target_id, disk_free, disk_total)
			SELECT now() - make_interval(hours => h), 'node', $1, ((`+c.free+`) * 1000000000.0)::bigint, 200000000000 FROM generate_series(0, $2::int) h`, node, c.hours)
		f.s.needs.disksAt = time.Time{}
		if err := f.s.collectNeeds(t.Context()); err != nil {
			t.Fatal(err)
		}
		snap := f.s.needs.latest()
		viewer := needsViewer{user: f.owner.ID, admin: true, snoozed: map[string]bool{}}
		id := "server-disk-soon:" + node.String()
		find := func(l NeedsList) (title string) {
			for _, r := range l.Rows {
				if r.ID == id {
					title = r.Title
				}
			}
			return title
		}
		list := snap.listFor(viewer, time.Now())
		if got := find(list); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if got := slices.ContainsFunc(list.Facts, func(n NeedFact) bool { return n.ID == "disks" }); got != c.fact {
			t.Errorf("%s: something said about disks: %v, want %v", c.name, got, c.fact)
		}
		viewer.snoozed[id] = true
		if got := find(snap.listFor(viewer, time.Now())); got != "" {
			t.Errorf("%s: put aside and still there: %q", c.name, got)
		}
	}
}

// The list keeps when a row was first true over a restart, and a preview's trouble is not on it.
func TestNeedsMemoryAndPreviews(t *testing.T) {
	f := newKeptFixture(t)
	ctx := t.Context()
	rows := []Need{{ID: "x"}}
	if err := f.store.rememberNeeds(ctx, rows); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE needs SET first_seen = now() - interval '3 days'`)
	again := []Need{{ID: "x"}, {ID: "y", Since: time.Now().Add(-time.Hour)}}
	if err := f.store.rememberNeeds(ctx, again); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(again[0].Since); d < 71*time.Hour || d > 73*time.Hour {
		t.Errorf("x is %s old, want three days", d)
	}
	if d := time.Since(again[1].Since); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("y keeps its own time: %s", d)
	}
	if err := f.store.rememberNeeds(ctx, nil); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE needs SET last_seen = now() - interval '2 hours'`)
	if err := f.store.rememberNeeds(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var left int
	f.one(t, &left, `SELECT count(*) FROM needs`)
	if left != 0 {
		t.Errorf("%d rows remembered that ended two hours ago", left)
	}

	f.exec(t, `INSERT INTO previews (id, project_id, repo, number, head_ref, base_ref, state, environment_id) VALUES ($1,$2,'acme/shop',3,'x','main','active',$3)`, uuid.New(), f.project.ID, f.env.ID)
	f.exec(t, `UPDATE deployments SET status='crashed' WHERE id=$1`, f.deployment.ID)
	if err := f.s.collectNeeds(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.s.needs.latest().rows {
		if strings.HasPrefix(r.ID, "down:") {
			t.Errorf("a preview that crashed is on the list: %+v", r)
		}
	}
	states, err := f.s.instanceStates(ctx, &f.project.ID)
	if err != nil || len(states) != 1 || !states[0].Preview || states[0].State.Is != isDown {
		t.Errorf("states %+v %v, want one preview that is down", states, err)
	}
}

// Over the API: the owner's list, and what may be hidden.
func TestNeedsAPI(t *testing.T) {
	f := newKeptFixture(t)
	call := func(method, path, body string) (int, NeedsList) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(context.WithValue(t.Context(), userKey, &Principal{UserID: f.owner.ID, Kind: "session"}))
		rec := httptest.NewRecorder()
		if method == http.MethodGet {
			f.s.getNeeds(rec, req)
		} else {
			f.s.snoozeNeed(rec, req)
		}
		var l NeedsList
		_ = json.Unmarshal(rec.Body.Bytes(), &l)
		return rec.Code, l
	}
	code, l := call(http.MethodGet, "/needs", "")
	if code != http.StatusOK || l.State != needsNeeds {
		t.Fatalf("%d %+v", code, l)
	}
	ids := map[string]bool{}
	for _, r := range l.Rows {
		ids[r.ID] = r.Snoozable
	}
	if !ids["offsite"] {
		t.Fatalf("a database without a copy elsewhere: %v", ids)
	}
	if code, l = call(http.MethodPost, "/needs/snooze", `{"id":"offsite"}`); code != http.StatusOK {
		t.Fatalf("snooze: %d", code)
	}
	for _, r := range l.Rows {
		if r.ID == "offsite" {
			t.Error("still there after Not Now")
		}
	}
	f.exec(t, `UPDATE deployments SET status='crashed' WHERE id=$1`, f.deployment.ID)
	if err := f.s.collectNeeds(t.Context()); err != nil {
		t.Fatal(err)
	}
	if code, _ = call(http.MethodPost, "/needs/snooze", `{"id":"down:`+f.service.ID.String()+`:`+f.env.ID.String()+`"}`); code != http.StatusConflict {
		t.Errorf("hiding what is broken: %d, want 409", code)
	}
	if code, _ = call(http.MethodPost, "/needs/snooze", `{"id":"nothing"}`); code != http.StatusNotFound {
		t.Errorf("hiding what is not there: %d, want 404", code)
	}
}

// Settings that cannot be read leave the list as it was, and are read again the next time.
func TestNeedsKeepWhatCannotBeRead(t *testing.T) {
	f := newKeptFixture(t)
	ctx := t.Context()
	f.exec(t, `UPDATE nodes SET status='online'`)
	if err := f.store.UpsertVariables(ctx, f.project.ID, f.env.ID, &f.service.ID, map[string]string{"LOST": "${{nowhere.URL}}"}, nil); err != nil {
		t.Fatal(err)
	}
	now, unread := time.Now(), 0
	rows := func() int {
		t.Helper()
		sc, err := f.s.needScope(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.now = now
		snap := &needsSnapshot{at: now}
		defer func() {
			unread = len(snap.unread)
			if got := snap.listFor(needsViewer{projects: map[uuid.UUID]string{f.project.ID: "owner"}}, now).State; unread > 0 && got == needsFine {
				t.Error("all is well with a project that cannot be read")
			}
		}()
		if err := f.s.attentionNeeds(ctx, sc, snap); err != nil {
			t.Fatal(err)
		}
		return len(snap.rows)
	}
	want := rows()
	if want == 0 {
		t.Fatal("a variable that leads nowhere is no row")
	}
	f.exec(t, `ALTER TABLE variables RENAME TO variables_away`)
	f.s.needs.touch(f.project.ID)
	for range 2 {
		if got := rows(); got != want {
			t.Errorf("%d rows while the settings cannot be read, want the %d from before", got, want)
		}
	}
	if unread != 0 {
		t.Error("what was read a moment ago is taken for unknown")
	}
	now = now.Add(attentionEvery + time.Minute)
	if rows(); unread != 1 {
		t.Error("what could not be read for long is taken for known")
	}
	f.s.needs.attention = nil
	if got := rows(); got != 0 || unread != 1 {
		t.Errorf("never read: %d rows, %d unread", got, unread)
	}
	f.exec(t, `ALTER TABLE variables_away RENAME TO variables`)
	f.exec(t, `DELETE FROM variables`)
	if got := rows(); got != want-1 {
		t.Errorf("%d rows once they can be read again, want %d", got, want-1)
	}
}

// A domain that answered and just failed is looked at again after a minute; one that is down for longer,
// that works, or that never led here waits its ten minutes.
func TestDomainThatJustFailedIsCheckedAgainSoon(t *testing.T) {
	f := newKeptFixture(t)
	for _, c := range []struct {
		name, state, reached, failing, checked string
		due                                    bool
	}{
		{"just failed", "ready", "5 hours", "1 minute", "1 minute", true},
		{"just failed, looked at now", "proxied", "5 hours", "1 minute", "10 seconds", false},
		{"down for an hour", "ready", "5 hours", "1 hour", "1 minute", false},
		{"down for an hour, ten minutes later", "ready", "5 hours", "1 hour", "11 minutes", true},
		{"works", "live", "1 minute", "", "1 minute", false},
		{"never led here", "missing", "", "1 minute", "1 minute", false},
		{"behind a proxy, never seen here", "proxied", "", "1 minute", "1 minute", false},
	} {
		f.exec(t, `UPDATE domains SET created_at=now() - interval '1 day', dns_state=$1, reached_at=now() - NULLIF($2,'')::interval,
			failing_since=now() - NULLIF($3,'')::interval, dns_checked_at=now() - $4::interval`, c.state, c.reached, c.failing, c.checked)
		ds, err := f.s.store.DomainsToCheck(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := len(ds) > 0; got != c.due {
			t.Errorf("%s: due %v, want %v", c.name, got, c.due)
		}
	}
	// A new one may only wait for its certificate, behind a proxy too.
	for state, due := range map[string]bool{"ready": true, "proxied": true, "missing": false} {
		f.exec(t, `UPDATE domains SET created_at=now() - interval '10 minutes', dns_state=$1, reached_at=NULL, failing_since=now(), dns_checked_at=now() - interval '1 minute'`, state)
		if ds, err := f.s.store.DomainsToCheck(t.Context()); err != nil || (len(ds) > 0) != due {
			t.Errorf("a new domain that is %s: %d due (%v), want %v", state, len(ds), err, due)
		}
	}
}
