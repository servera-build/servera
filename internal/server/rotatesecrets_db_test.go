package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/home"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/plan"
	"github.com/servera-build/servera/internal/secretbox"
)

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	box, err := secretbox.FromBase64(secretbox.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// rotationURL is the test's database for a role of its own, whose password a rotation may change: the
// role of the tests is everybody's.
func rotationURL(t *testing.T, st *Store, password string) string {
	t.Helper()
	role := "rotate_" + strings.ReplaceAll(ids.New().String(), "-", "")
	if _, err := st.db.Exec(t.Context(), fmt.Sprintf(`CREATE ROLE %s SUPERUSER LOGIN PASSWORD '%s'`, role, password)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := st.db.Exec(ctx, `DROP ROLE `+role); err != nil {
			t.Errorf("drop the test's role: %v", err)
		}
	})
	c := st.db.Config().ConnConfig
	return (&url.URL{Scheme: "postgres", User: url.UserPassword(role, password), Host: fmt.Sprintf("%s:%d", c.Host, c.Port), Path: "/" + c.Database, RawQuery: "sslmode=disable"}).String()
}

func rotationConn(t *testing.T, url string, passwords ...string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := ConnectForRotation(ctx, url, passwords...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

type sealedFixture struct {
	seedFixture
	user uuid.UUID
	// open reads every secret as the control plane does, with the store it is given.
	open func(t *testing.T, s *Server) map[string]string
}

// newSealedFixture puts a value in every place that is sealed, through the functions that do it.
func newSealedFixture(t *testing.T) sealedFixture {
	t.Helper()
	f := newSeedFixture(t)
	ctx, st, s := t.Context(), f.s.store, f.s
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	u, err := st.UserByEmail(ctx, "owner@example.com")
	must(err)
	workspace := f.project.WorkspaceID

	must(st.UpsertVariablesSealing(ctx, f.project.ID, f.base.ID, &f.app.ID, map[string]string{"TOKEN": "a variable", "EMPTY": ""}, nil, []string{"TOKEN"}))
	must(st.UpsertVariables(ctx, f.project.ID, f.base.ID, nil, map[string]string{"SHARED": "a shared variable"}, nil))
	dep := Deployment{ServiceID: f.app.ID, EnvironmentID: f.base.ID, Config: model.ServiceConfig{}, Trigger: "manual"}
	must(st.CreateDeployment(ctx, &dep))
	must(st.SetDeploymentEnv(ctx, dep.ID, map[string]string{"TOKEN": "a frozen variable"}))
	must(st.SetDeploymentVariables(ctx, dep.ID, "hash", VariablesSnapshot{Own: map[string]string{"TOKEN": "a snapshot"}}))
	hook, err := st.CreateWebhook(ctx, f.project.ID, Webhook{Name: "hook", Events: []string{"deployment.failed"}, headers: map[string]string{"X-Key": "a header"}}, "https://example.com/hook", "a signing secret")
	must(err)
	channel, err := st.SaveChannel(ctx, NotificationChannel{ID: ids.New(), Name: "chat", Kind: "telegram", Events: []string{}, cfg: channelConfig{BotToken: "a bot token"}})
	must(err)
	phone := phoneSubscription{DeviceID: ids.New(), UserID: u.ID, RelayURL: "https://relay.example.com", grant: "a grant", PublicKey: make([]byte, 32), Events: []string{}}
	must(st.savePhoneSubscription(ctx, phone))
	must(st.CreateBucketInstance(ctx, BucketInstance{ServiceID: f.db.ID, EnvironmentID: f.base.ID, BucketName: "b", GarageBucketID: "g", AccessKeyID: "k", Secret: "a bucket's secret"}))
	m := &Migration{ProjectID: f.project.ID, Source: sourceRailway, SourceProjectID: "r"}
	must(st.CreateMigration(ctx, m, "a Railway token"))
	for col, secret := range map[string]string{"totp_secret_enc": "a second step", "totp_pending_enc": "one being set up"} {
		_, err := st.db.Exec(ctx, `UPDATE users SET `+col+`=$2 WHERE id=$1`, u.ID, st.box.Seal([]byte(secret), totpAAD(u.ID)))
		must(err)
	}
	git, err := st.CreateGitConnection(ctx, GitConnection{Kind: "gitea", Name: "git", BaseURL: "https://git.example.com", Account: "a", token: "a Git token"})
	must(err)
	must(st.saveGitHook(ctx, git.ID, gitHook{repo: "a/b", hookID: "1", secret: "a hook's secret"}))
	template := &ProjectTemplate{ID: ids.New(), Name: "a template", content: templateContent{Services: []templateService{{Name: "a saved service"}}}}
	must(st.SaveProjectTemplate(ctx, workspace, template))
	registry, err := st.SaveRegistryCredential(ctx, RegistryCredential{Registry: "ghcr.io", Username: "a", workspaceID: workspace, secret: "a registry's token"})
	must(err)
	provider := SignInProvider{ID: ids.New(), Kind: "oidc", Name: "sso", AllowedDomains: []string{}, JoinRole: "member"}
	must(st.SaveSignInProvider(ctx, provider, "a client secret"))
	waiting, applied := storedPlan{ID: ids.New(), Plan: plan.Plan{}, Expires: time.Now().Add(time.Hour)}, storedPlan{ID: ids.New(), Expires: time.Now().Add(time.Hour)}
	for _, p := range []storedPlan{waiting, applied} {
		_, err := st.CreatePlan(ctx, p, u.ID)
		must(err)
	}
	must(st.SetPlanResult(ctx, applied.ID, []byte(`{}`)))
	must(s.saveSealed(ctx, settingSMTP, smtpSettings{Host: "smtp.example.com", Password: "a mail password"}))
	_, _, err = s.backupIdentity(ctx)
	must(err)
	must(s.saveSealed(ctx, "of a later version", "a later secret"))
	must(st.SetSetting(ctx, settingHomeProbe, st.box.Seal([]byte("servera"), []byte(settingHomeProbe))))
	must(st.CreateSession(ctx, []byte("a session"), u.ID, time.Now().Add(time.Hour), "", ""))
	_, err = st.db.Exec(ctx, `INSERT INTO api_tokens (id,user_id,name,token_hash,prefix,kind) VALUES ($1,$2,'phone','a','a','device'), ($3,$2,'agent','b','b','api')`, phone.DeviceID, u.ID, ids.New())
	must(err)

	return sealedFixture{seedFixture: f, user: u.ID, open: func(t *testing.T, s *Server) map[string]string {
		t.Helper()
		st, out := s.store, map[string]string{}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, sv := range []*uuid.UUID{&f.app.ID, nil} {
			vars, err := st.ListVariables(ctx, f.base.ID, sv, false)
			must(err)
			for _, v := range vars {
				out["variable "+v.Key] = v.Value
			}
		}
		env, err := st.DeploymentEnv(ctx, dep.ID)
		must(err)
		out["frozen"] = env["TOKEN"]
		snap, _, err := st.DeploymentVariables(ctx, dep.ID)
		must(err)
		out["snapshot"] = snap.Own["TOKEN"]
		w, err := st.GetWebhook(ctx, hook.ID)
		must(err)
		out["webhook"] = w.url + " " + w.secret + " " + w.headers["X-Key"]
		c, err := st.GetChannel(ctx, channel.ID)
		must(err)
		out["channel"] = c.cfg.BotToken
		p, err := st.phoneSubscription(ctx, phone.DeviceID)
		must(err)
		out["phone"] = p.grant
		b, err := st.GetBucketInstance(ctx, f.db.ID, f.base.ID)
		must(err)
		out["bucket"] = b.Secret
		out["migration"], err = st.MigrationToken(ctx, m)
		must(err)
		for _, pending := range []bool{false, true} {
			secret, _, err := st.userTOTP(ctx, u.ID, pending)
			must(err)
			out[fmt.Sprint("second step ", pending)] = string(secret)
		}
		g, err := st.GetGitConnection(ctx, git.ID)
		must(err)
		out["git"] = g.token
		hooks, err := st.gitHooks(ctx, git.ID)
		must(err)
		out["git hook"] = hooks[0].secret
		r, err := st.GetRegistryCredential(ctx, workspace, registry.ID)
		must(err)
		out["registry"] = r.secret
		saved, err := st.GetProjectTemplate(ctx, workspace, template.ID)
		must(err)
		out["template"] = saved.content.Services[0].Name
		sso, err := st.SignInProvider(ctx, provider.ID)
		must(err)
		out["provider"] = sso.secret
		_, err = st.LockPlan(ctx, waiting.ID, u.ID)
		must(err)
		var mail smtpSettings
		_, err = s.loadSealed(ctx, settingSMTP, &mail)
		must(err)
		out["mail"] = mail.Password
		out["recovery key"], _, err = s.backupIdentity(ctx)
		must(err)
		var later string
		_, err = s.loadSealed(ctx, "of a later version", &later)
		must(err)
		out["later"] = later
		var probe []byte
		must(st.GetSetting(ctx, settingHomeProbe, &probe))
		raw, err := st.box.Open(probe, []byte(settingHomeProbe))
		must(err)
		out["probe"] = string(raw)
		return out
	}}
}

// with is the control plane started with another key.
func (f sealedFixture) with(box *secretbox.Box) *Server {
	return &Server{store: NewStore(f.s.store.db.Pool, box), log: f.s.log}
}

// Every column that could hold a sealed value is one that is known to, or known not to.
func TestEverySealedColumnIsKnown(t *testing.T) {
	st := newTestStore(t)
	plain := map[string]bool{ // hashes, public keys, pictures, code
		"workspaces.logo": true, "projects.logo": true, "users.avatar": true, "code_bundles.archive": true,
		"sessions.id_hash": true, "api_tokens.token_hash": true, "nodes.token_hash": true, "workspace_invites.token_hash": true, "workspace_invites.mail_token_hash": true,
		"device_pairings.code_hash": true, "recovery_codes.code_hash": true, "sign_in_providers.scim_token_hash": true,
		"passkeys.credential_id": true, "passkeys.public_key": true, "device_notifications.public_key": true,
	}
	sealed := map[string]bool{}
	for _, c := range sealedColumns {
		sealed[c.table+"."+c.column] = true
	}
	rows, err := st.db.Query(t.Context(), `SELECT table_name||'.'||column_name FROM information_schema.columns
		WHERE table_schema='public' AND (data_type='bytea' OR column_name ~ '(_enc|sealed)$' AND data_type<>'boolean')`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range columns {
		if !sealed[c] && !plain[c] {
			t.Errorf("%s: is it sealed with the installation's key? Then add it to sealedColumns (rotatesecrets.go), or it is lost when the key is replaced; else to plain, here", c)
		}
		delete(sealed, c)
		delete(plain, c)
	}
	for c := range sealed {
		t.Errorf("sealedColumns has %s, and the database does not", c)
	}
	for c := range plain {
		t.Errorf("the database has no %s any more", c)
	}
}

func TestRotateSecrets(t *testing.T) {
	f := newSealedFixture(t)
	ctx := t.Context()
	before := f.open(t, f.s)
	for what, v := range before {
		if v == "" && what != "variable EMPTY" {
			t.Fatalf("the fixture has no %s", what)
		}
	}
	for _, c := range sealedColumns {
		var n int
		if err := f.s.store.db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE length(%s)>0`, c.table, c.column)).Scan(&n); err != nil || n == 0 {
			t.Fatalf("the fixture has nothing in %s.%s: %v", c.table, c.column, err)
		}
	}
	url, dir, next := rotationURL(t, f.s.store, "old-password"), t.TempDir(), newBox(t)
	r := SecretsRotation{Attempt: "one", OldKey: f.s.store.box, NewKey: next, DBPassword: "new'password"}

	n, err := CheckSecrets(ctx, rotationConn(t, url), dir, f.s.store.box)
	if err != nil || n == 0 {
		t.Fatalf("check: %d, %v", n, err)
	}
	res, err := RotateSecrets(ctx, rotationConn(t, url), dir, r)
	if err != nil || res.Before || res.Values != n || res.Sessions != 0 {
		t.Fatalf("rotate: %+v, %v", res, err)
	}
	after := f.open(t, f.with(next))
	for what, v := range before {
		if after[what] != v {
			t.Errorf("%s: %q became %q", what, v, after[what])
		}
	}
	if _, err := VerifySecrets(ctx, rotationConn(t, url, "new'password"), next); err != nil {
		t.Errorf("verify: %v", err)
	}
	if _, err := VerifySecrets(ctx, rotationConn(t, url, "new'password"), f.s.store.box); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d of %d", n, n)) {
		t.Errorf("the old key still opens something: %v", err)
	}
	if _, err := ConnectForRotation(ctx, url); err == nil {
		t.Error("the old password still connects")
	}
	// Run again: whichever password is at hand first, it sees that all is done and does nothing.
	if res, err = RotateSecrets(ctx, rotationConn(t, url, "old-password", "new'password"), dir, r); err != nil || !res.Before {
		t.Errorf("again: %+v, %v", res, err)
	}
	var sessions, tokens int
	if err := f.s.store.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM api_tokens)`).Scan(&sessions, &tokens); err != nil || sessions != 1 || tokens != 2 {
		t.Errorf("signed out unasked: %d sessions, %d tokens, %v", sessions, tokens, err)
	}

	// And once more, with everyone signed out.
	last := newBox(t)
	res, err = RotateSecrets(ctx, rotationConn(t, url, "new'password"), dir, SecretsRotation{Attempt: "two", OldKey: next, NewKey: last, DBPassword: "third", SignOut: true})
	if err != nil || res.Values != n || res.Sessions != 1 || res.Apps != 1 {
		t.Fatalf("the second rotation: %+v, %v", res, err)
	}
	if err := f.s.store.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM api_tokens WHERE kind='api')`).Scan(&sessions, &tokens); err != nil || sessions != 0 || tokens != 1 {
		t.Errorf("sign everyone out: %d sessions, %d agents' tokens, %v", sessions, tokens, err)
	}
	var entries int
	if err := f.s.store.db.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action='system.secrets'`).Scan(&entries); err != nil || entries != 2 {
		t.Errorf("%d entries in the activity log, %v", entries, err)
	}
}

// Many rows are read in portions, while the same transaction changes them.
func TestRotateManyValues(t *testing.T) {
	f := newSeedFixture(t)
	ctx, st := t.Context(), f.s.store
	set := map[string]string{}
	for i := range 2*resealRows + 1 {
		set[fmt.Sprintf("KEY_%d", i)] = fmt.Sprint(i)
	}
	if err := st.UpsertVariables(ctx, f.project.ID, f.base.ID, nil, set, nil); err != nil {
		t.Fatal(err)
	}
	next := newBox(t)
	res, err := RotateSecrets(ctx, rotationConn(t, rotationURL(t, st, "old")), t.TempDir(), SecretsRotation{Attempt: "one", OldKey: st.box, NewKey: next, DBPassword: "new"})
	if err != nil || res.Values != len(set) {
		t.Fatalf("%+v, %v", res, err)
	}
	vars, err := NewStore(st.db.Pool, next).ListVariables(ctx, f.base.ID, nil, false)
	if err != nil || len(vars) != len(set) {
		t.Fatalf("%d variables, %v", len(vars), err)
	}
	for _, v := range vars {
		if v.Value != set[v.Key] {
			t.Fatalf("%s is %q", v.Key, v.Value)
		}
	}
}

// sealedNow is every sealed value as it is stored, to see that none changed.
func sealedNow(t *testing.T, st *Store) string {
	t.Helper()
	var out bytes.Buffer
	for _, c := range sealedColumns {
		var all string
		if err := st.db.QueryRow(t.Context(), fmt.Sprintf(`SELECT coalesce(string_agg(encode(%s,'hex'), ',' ORDER BY %s, %s), '') FROM %s`, c.column, c.id, c.rest, c.table)).Scan(&all); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&out, all)
	}
	var settings string
	if err := st.db.QueryRow(t.Context(), `SELECT string_agg(key||value::text, ',' ORDER BY key) FROM settings`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	return out.String() + settings
}

// Whatever ends it before the last moment, nothing has changed: not one value, nor the password.
func TestRotateSecretsAllOrNothing(t *testing.T) {
	f := newSealedFixture(t)
	st, dir := f.s.store, t.TempDir()
	url := rotationURL(t, st, "old")
	was := sealedNow(t, st)
	rotate := func(t *testing.T, r SecretsRotation) error {
		t.Helper()
		_, err := RotateSecrets(t.Context(), rotationConn(t, url), dir, r)
		return err
	}
	unchanged := func(t *testing.T, err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("want an error with %q, got %v", says, err)
		}
		if !errors.As(err, new(UnchangedError)) {
			t.Errorf("it does not say that nothing changed: %v", err)
		}
		if sealedNow(t, st) != was {
			t.Error("something changed")
		}
		rotationConn(t, url).Close(context.Background()) // with the old password
	}
	r := SecretsRotation{Attempt: "one", OldKey: st.box, NewKey: newBox(t), DBPassword: "new", SignOut: true}
	exec := func(t *testing.T, sql string) {
		t.Helper()
		if _, err := st.db.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("the wrong key", func(t *testing.T) {
		wrong := r
		wrong.OldKey = newBox(t)
		unchanged(t, rotate(t, wrong), "do not open with the key")
		if _, err := CheckSecrets(t.Context(), rotationConn(t, url), dir, wrong.OldKey); err == nil {
			t.Error("the check lets a wrong key through")
		}
	})
	// A write that fails in each table in turn, and in what follows them.
	tables := map[string]bool{"settings": true, "sessions": true, "api_tokens": true, "audit_log": true}
	for _, c := range sealedColumns {
		tables[c.table] = true
	}
	exec(t, `CREATE FUNCTION broken() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'cut off here'; END $$`)
	for table := range tables {
		t.Run("cut off in "+table, func(t *testing.T) {
			exec(t, `CREATE TRIGGER broken BEFORE INSERT OR UPDATE OR DELETE ON `+table+` FOR EACH ROW EXECUTE FUNCTION broken()`)
			defer exec(t, `DROP TRIGGER broken ON `+table)
			unchanged(t, rotate(t, r), "cut off here")
		})
	}
	t.Run("one value that does not open", func(t *testing.T) {
		exec(t, `UPDATE git_hooks SET secret_enc = secret_enc || '\x00'`)
		defer exec(t, `UPDATE git_hooks SET secret_enc = substring(secret_enc FROM 1 FOR length(secret_enc)-1)`)
		_, err := CheckSecrets(t.Context(), rotationConn(t, url), dir, st.box)
		if err == nil || !strings.Contains(err.Error(), "git_hooks.secret_enc") || strings.Contains(err.Error(), "a hook's secret") {
			t.Errorf("the check says %v", err)
		}
		if err := rotate(t, r); err == nil || !errors.As(err, new(UnchangedError)) {
			t.Errorf("the rotation says %v", err)
		}
	})
	t.Run("the connection is lost", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		conn := rotationConn(t, url)
		hold, err := st.db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Rollback(context.Background()) //nolint:errcheck
		if _, err := hold.Exec(ctx, `LOCK TABLE plans IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		go func() { time.Sleep(300 * time.Millisecond); cancel() }()
		_, err = RotateSecrets(ctx, conn, dir, r)
		_ = hold.Rollback(context.Background())
		unchanged(t, err, "")
	})
	t.Run("the control plane runs", func(t *testing.T) {
		lock, err := home.Run(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		_, err = RotateSecrets(ctx, rotationConn(t, url), dir, r)
		if err == nil || !strings.Contains(err.Error(), "still runs") || errors.As(err, new(UnchangedError)) || sealedNow(t, st) != was {
			t.Errorf("%v", err)
		}
	})
	// After all of that, it works.
	if err := rotate(t, r); err != nil {
		t.Fatal(err)
	}
}

// Two runs of one attempt, the first cut off from the person who started it: the second waits for it
// and says that it is done, never that nothing changed.
func TestRotateSecretsTwiceAtOnce(t *testing.T) {
	f := newSealedFixture(t)
	st, dir := f.s.store, t.TempDir()
	url := rotationURL(t, st, "old")
	r := SecretsRotation{Attempt: "one", OldKey: st.box, NewKey: newBox(t), DBPassword: "new"}
	type outcome struct {
		res SecretsRotationResult
		err error
	}
	out := make(chan outcome, 2)
	for range 2 {
		conn := rotationConn(t, url)
		go func() {
			res, err := RotateSecrets(t.Context(), conn, dir, r)
			out <- outcome{res, err}
		}()
	}
	a, b := <-out, <-out
	if a.err != nil || b.err != nil || a.res.Before == b.res.Before {
		t.Fatalf("%+v, %+v", a, b)
	}
}

func TestRotateSecretsRefusedElsewhere(t *testing.T) {
	st := newTestStore(t)
	url, ctx := rotationURL(t, st, "old"), t.Context()
	refused := func(t *testing.T, dir, says string) {
		t.Helper()
		if _, err := CheckSecrets(ctx, rotationConn(t, url), dir, st.box); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("check: want %q, got %v", says, err)
		}
		_, err := RotateSecrets(ctx, rotationConn(t, url), dir, SecretsRotation{Attempt: "one", OldKey: st.box, NewKey: newBox(t), DBPassword: "new"})
		if err == nil || !strings.Contains(err.Error(), says) || !errors.As(err, new(UnchangedError)) {
			t.Errorf("rotate: want %q, got %v", says, err)
		}
	}
	t.Run("an old home", func(t *testing.T) {
		dir := t.TempDir()
		if err := home.Write(dir, home.RetiredFile, home.Retired{To: "big", Term: 1}); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, "runs on the server big now")
	})
	t.Run("a new home that waits", func(t *testing.T) {
		dir := t.TempDir()
		if err := home.Write(dir, home.WaitingFile, home.Waiting{Term: 1}); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, "is moving to another server")
	})
	t.Run("in the middle of a move", func(t *testing.T) {
		if err := st.SetSetting(ctx, settingHomeMove, homeMoveRecord{HomeMove: HomeMove{State: homeMoveRunning}}); err != nil {
			t.Fatal(err)
		}
		refused(t, t.TempDir(), "is moving to another server")
		if err := st.SetSetting(ctx, settingHomeMove, homeMoveRecord{HomeMove: HomeMove{State: "done"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckSecrets(ctx, rotationConn(t, url), t.TempDir(), st.box); err != nil {
			t.Errorf("after the move: %v", err)
		}
	})
}

func TestStorageTakes(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer new" {
			w.WriteHeader(http.StatusForbidden)
		}
		_ = json.NewEncoder(w).Encode(struct{}{})
	}))
	defer storage.Close()
	if err := StorageTakes(t.Context(), storage.URL, "new"); err != nil {
		t.Error(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := StorageTakes(ctx, storage.URL, "old"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("the storage's refusal went unnoticed: %v", err)
	}
}

// Asked for only when an interrupted run goes on, signing everyone out happens all the same, once.
func TestRotateSecretsSignsOutLater(t *testing.T) {
	f := newSealedFixture(t)
	ctx, st, dir := t.Context(), f.s.store, t.TempDir()
	url := rotationURL(t, st, "old")
	r := SecretsRotation{Attempt: "one", OldKey: st.box, NewKey: newBox(t), DBPassword: "new"}
	if _, err := RotateSecrets(ctx, rotationConn(t, url), dir, r); err != nil {
		t.Fatal(err)
	}
	r.SignOut = true
	res, err := RotateSecrets(ctx, rotationConn(t, url, "new"), dir, r)
	if err != nil || !res.Before || !res.SignedOut || res.Sessions != 1 || res.Apps != 1 || res.Values != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	var sessions, apps, entries int
	if err := st.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM api_tokens WHERE kind='device'),
		(SELECT count(*) FROM audit_log WHERE action='system.secrets' AND data->>'signedOut'='true')`).Scan(&sessions, &apps, &entries); err != nil || sessions != 0 || apps != 0 || entries != 1 {
		t.Errorf("%d sessions, %d apps, %d entries, %v", sessions, apps, entries, err)
	}
	if _, err := VerifySecrets(ctx, rotationConn(t, url, "new"), r.NewKey); err != nil {
		t.Error(err)
	}
	// Who has signed in since stays so.
	if err := st.CreateSession(ctx, []byte("a later one"), f.user, time.Now().Add(time.Hour), "", ""); err != nil {
		t.Fatal(err)
	}
	if res, err = RotateSecrets(ctx, rotationConn(t, url, "new"), dir, r); err != nil || !res.Before || res.SignedOut {
		t.Errorf("a third time: %+v, %v", res, err)
	}
}

func TestSecretsLeftToReplace(t *testing.T) {
	f := newSealedFixture(t)
	ctx, st := t.Context(), f.s.store
	conn := rotationConn(t, rotationURL(t, st, "old"))
	lists := func(freeName string) string {
		t.Helper()
		theirs, err := SecretsFromElsewhere(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		stay, err := SecretsThatStay(ctx, conn, freeName)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(append(theirs, stay...), "\n")
	}
	later := []string{"Cloudflare Tunnel's own token", "takeovers", "k7f3q.servera.run"}
	got := lists("")
	for _, want := range []string{"email server", "Git servers", "registries", "webhooks", "Railway", "two-step"} {
		if !strings.Contains(got, want) {
			t.Errorf("it does not name %q:\n%s", want, got)
		}
	}
	for _, not := range later {
		if strings.Contains(got, not) {
			t.Errorf("it names %q, which is not there", not)
		}
	}
	if err := f.s.saveSealed(ctx, settingTunnel, tunnelState{TunnelID: "t", Token: "a connector's token"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.takeoverSecret(ctx); err != nil {
		t.Fatal(err)
	}
	got = lists("k7f3q.servera.run")
	for _, want := range later {
		if !strings.Contains(got, want) {
			t.Errorf("it does not name %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "a connector's token") {
		t.Error("it shows a secret")
	}
	if err := st.SetSetting(ctx, freeNameSetting, freeNameState{Name: "k7f3q.servera.run", Released: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lists("k7f3q.servera.run"), "k7f3q") {
		t.Error("it names a free name that was given back")
	}
}
