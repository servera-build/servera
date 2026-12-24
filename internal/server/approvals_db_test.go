package server

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/netguard"
)

// askFixture is a project with everything a call could lose or open, and the ones who call: a token
// that asks, one that does not, its person at the dashboard and on a phone.
type askFixture struct {
	*keptFixture
	asking, free, phone, session string // credentials of the owner
	tokenID                      uuid.UUID
	old, web, files, bucket      Service
	staging                      Environment
}

func newAskFixture(t *testing.T) *askFixture {
	t.Helper()
	k := newKeptFixture(t)
	f := &askFixture{keptFixture: k}
	ctx := t.Context()
	f.exec(t, `UPDATE services SET name='postgres', slug='postgres' WHERE id=$1`, f.service.ID)
	f.exec(t, `UPDATE projects SET name='shop' WHERE id=$1`, f.project.ID)
	service := func(name, kind, template string) Service {
		sv, err := f.store.CreateService(ctx, NewService{ProjectID: f.project.ID, Name: name, Kind: kind, Template: template})
		if err != nil {
			t.Fatal(err)
		}
		return sv
	}
	f.old, f.web, f.files, f.bucket = service("old", "database", "postgres"), service("web", "app", ""), service("files", "app", ""), service("assets", "bucket", "")
	var err error
	if f.staging, err = f.store.CreateEnvironment(ctx, f.project.ID, "staging", nil); err != nil {
		t.Fatal(err)
	}
	for _, sv := range []Service{f.old, f.files} {
		if _, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, sv.ID, "data", "/data"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.CreateBucketInstance(ctx, BucketInstance{ServiceID: f.bucket.ID, EnvironmentID: f.env.ID, BucketName: "assets", GarageBucketID: "g1", AccessKeyID: "k", Secret: "s"}); err != nil {
		t.Fatal(err)
	}
	f.asking, f.tokenID = f.token(t, f.owner.ID, "laptop", nil, true)
	f.free, _ = f.token(t, f.owner.ID, "ci", nil, false)
	f.phone = f.pair(t, f.owner.ID)
	f.session = f.signIn(t, f.owner.ID)
	return f
}

func (f *askFixture) token(t *testing.T, user uuid.UUID, name string, projects []uuid.UUID, asks bool) (string, uuid.UUID) {
	t.Helper()
	full, hash := newToken(tokenPrefix)
	id, err := f.store.CreateScopedToken(t.Context(), user, name, hash, full[:8], nil, projects, nil, asks)
	if err != nil {
		t.Fatal(err)
	}
	return full, id
}

func (f *askFixture) pair(t *testing.T, user uuid.UUID) string {
	t.Helper()
	full, hash := newToken(tokenPrefix)
	code := pairingCode()
	if err := f.store.createDevicePairing(t.Context(), user, hashToken(code), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.pairDevice(t.Context(), hashToken(code), hash, full[:8], "Phone", "iPhone"); err != nil {
		t.Fatal(err)
	}
	return full
}

func (f *askFixture) signIn(t *testing.T, user uuid.UUID) string {
	t.Helper()
	sess, _ := newToken("s_")
	if err := f.store.CreateSession(t.Context(), hashToken(sess), user, time.Now().Add(time.Hour), "test", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	return sess
}

func (f *askFixture) person(t *testing.T, email, role string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	f.exec(t, `INSERT INTO users (id,email,name,password_hash) VALUES ($1,$2,$2,'x')`, id, email)
	if role != "" {
		f.exec(t, `INSERT INTO workspace_members (workspace_id,user_id,role) SELECT workspace_id,$2,$3 FROM projects WHERE id=$1`, f.project.ID, id, role)
	}
	return id
}

func (f *askFixture) count(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	f.one(t, &n, sql, args...)
	return n
}

type answer struct {
	code     int
	question string // the id in the header
	body     string
	held     heldCall
}

func (a answer) waits() bool {
	return a.code == http.StatusConflict && a.held.Code == codeNeedsApproval && a.held.Approval != nil && a.question == a.held.Approval.ID.String()
}

// call sends a request with a credential: a token, or a session's cookie ("s_").
func (f *askFixture) call(t *testing.T, as, method, path, body string) answer {
	t.Helper()
	return f.callOn(t, f.mux, as, method, path, body)
}

func (f *askFixture) callOn(t *testing.T, mux http.Handler, as, method, path, body string) answer {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(agentHeader, "claude-code")
	if strings.HasPrefix(as, "s_") {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: as})
		r.Header.Set("Origin", "http://"+r.Host)
	} else {
		r.Header.Set("Authorization", "Bearer "+as)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	a := answer{code: w.Code, question: w.Header().Get(approvalHeader), body: w.Body.String()}
	_ = json.Unmarshal(w.Body.Bytes(), &a.held)
	return a
}

func (f *askFixture) allow(t *testing.T, id string) {
	t.Helper()
	if a := f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/allow", ""); a.code != http.StatusOK {
		t.Fatalf("allow: %d %s", a.code, a.body)
	}
}

func (f *askFixture) deleteDatabase() (string, string) {
	return "/services/" + f.service.ID.String(), `{"confirmName":"postgres"}`
}

// Each route with an Ask holds the call it is there for: a token that asks gets the question, and
// nothing has happened. The table must name every such route.
func TestAskingRoutesHold(t *testing.T) {
	f := newAskFixture(t)
	ctx := t.Context()
	env := "?environment=" + f.env.ID.String()
	db, old, web, files := "/services/"+f.service.ID.String(), "/services/"+f.old.ID.String(), "/services/"+f.web.ID.String(), "/services/"+f.files.ID.String()
	project, workspace := "/projects/"+f.project.ID.String(), "/workspaces/"+f.project.WorkspaceID.String()

	backup, err := f.store.CreateBackup(ctx, f.service.ID, f.env.ID, "logical", "manual")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE backups SET status='succeeded', size_bytes=1000 WHERE id=$1`, backup.ID)
	if _, err := f.store.CreateRebuild(ctx, uuid.New(), f.service.ID, f.env.ID, rebuildDoc{}, nil); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE rebuilds SET status='switched', switched_at=now()`)
	m := &Migration{ID: uuid.New(), ProjectID: f.project.ID, Source: sourceRailway, SourceProjectID: "r", Environments: []MigrationEnv{{EnvironmentID: f.env.ID, Name: "production",
		Services: []MigrationService{{ServiceID: f.service.ID, Name: "postgres", Kind: "database", Engine: "postgres"}}, Copies: []MigrationCopy{}}}}
	if err := f.store.CreateMigration(ctx, m, "token"); err != nil {
		t.Fatal(err)
	}
	member := f.person(t, "member@example.com", "member")
	saved := &ProjectTemplate{ID: uuid.New(), Name: "Shop"}
	if err := f.store.SaveProjectTemplate(ctx, f.project.WorkspaceID, saved); err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateWorkspace(ctx, f.owner.ID, "Agency")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,'admin')`, other.ID, f.person(t, "agency@example.com", ""))
	preview := uuid.New()
	f.exec(t, `INSERT INTO previews (id,project_id,repo,number,author,head_ref,base_ref,state) VALUES ($1,$2,'a/b',7,'stranger','x','main','fork')`, preview, f.project.ID)
	var volume uuid.UUID
	if err := f.store.db.QueryRow(ctx, `UPDATE volumes SET node_id=$2 WHERE service_id=$1 RETURNING id`, f.old.ID, f.deployment.NodeID).Scan(&volume); err != nil {
		t.Fatal(err)
	}
	// Something was deleted on this server and in this workspace, and is still kept.
	gone, kept := uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO deletions (id,workspace_id,project_id,kind,subject_id,name,keep_until) VALUES ($1,$2,$3,'volume',$4,'shop',now()+interval '7 days')`, gone, f.project.WorkspaceID, f.project.ID, kept)
	f.exec(t, `INSERT INTO volumes (id,project_id,environment_id,service_id,name,mount_path,node_id,used_bytes,deleted_at,deletion_id) VALUES ($1,$2,$3,$4,'gone','/x',$5,5000000,now(),$6)`,
		kept, f.project.ID, f.staging.ID, f.old.ID, f.deployment.NodeID, gone)
	// The database ran another command once.
	was := Deployment{ServiceID: f.service.ID, EnvironmentID: f.env.ID, NodeID: f.deployment.NodeID, Trigger: "manual"}
	was.Config.Deploy.StartCommand = "postgres -c fsync=off"
	if err := f.store.CreateDeployment(ctx, &was); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE deployments SET status='removed' WHERE id=$1`, was.ID)
	// A version of an app was held back because everybody could read a key in it.
	shows := Deployment{ServiceID: f.web.ID, EnvironmentID: f.env.ID, NodeID: f.deployment.NodeID, Trigger: "manual"}
	if err := f.store.CreateDeployment(ctx, &shows); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE deployments SET status='failed', page_check='{"result":"held","pages":[],"leaks":[{"name":"API_KEY","path":"/.env"}]}' WHERE id=$1`, shows.ID)
	inst, err := f.store.GetInstance(ctx, f.service.ID, f.staging.ID)
	if err != nil {
		t.Fatal(err)
	}
	inst.Config.Deploy.StartCommand = "sh -c 'rm -rf /data'"
	if err := f.store.UpdateInstanceConfig(ctx, f.service.ID, f.staging.ID, inst.Config); err != nil {
		t.Fatal(err)
	}
	// Its backups are kept for longer than when it was deployed.
	if inst, err = f.store.GetInstance(ctx, f.service.ID, f.env.ID); err != nil {
		t.Fatal(err)
	}
	inst.Config.Backup.RetentionDays = 60
	if err := f.store.UpdateInstanceConfig(ctx, f.service.ID, f.env.ID, inst.Config); err != nil {
		t.Fatal(err)
	}
	// On staging it cannot go back to any moment; that was turned on since.
	off, first := false, Deployment{ServiceID: f.service.ID, EnvironmentID: f.staging.ID, NodeID: f.deployment.NodeID, Trigger: "manual"}
	first.Config.Backup.PITR = &off
	if err := f.store.CreateDeployment(ctx, &first); err != nil {
		t.Fatal(err)
	}
	var domain uuid.UUID
	if err := f.store.db.QueryRow(ctx, `SELECT id FROM domains WHERE hostname=$1`, keptHost).Scan(&domain); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateDomain(ctx, f.web.ID, f.env.ID, "admin.example.com", "custom", nil); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE domains SET protected=true WHERE hostname='admin.example.com'`)
	cfg := func(change func(*model.ServiceConfig)) string {
		inst, err := f.store.GetInstance(ctx, f.service.ID, f.env.ID)
		if err != nil {
			t.Fatal(err)
		}
		change(&inst.Config)
		raw, _ := json.Marshal(inst.Config)
		return string(raw)
	}
	type held struct{ path, body, says string }
	table := map[string][]held{
		"DELETE /services/{serviceID}": {
			{db, `{"confirmName":"postgres"}`, "delete postgres in shop"},
			{db, `{"confirmName":"postgres","skipFinalBackup":true}`, "delete postgres in shop"},
			{files, `{"confirmName":"files"}`, "delete files in shop / production"},
			{"/services/" + f.bucket.ID.String(), `{"confirmName":"assets"}`, "delete assets in shop"},
		},
		"DELETE /services/{serviceID}/volumes/{volumeID}": {{old + "/volumes/" + volume.String() + env, "", "delete the volume of old in shop / production"}},
		"DELETE /projects/{projectID}/environments/{environmentID}": {
			{project + "/environments/" + f.env.ID.String(), `{"confirmName":"production"}`, "delete the environment production of shop"},
			{project + "/environments/" + f.staging.ID.String(), `{"confirmName":"staging"}`, "delete the environment staging of shop"},
		},
		"DELETE /projects/{projectID}":                            {{project, `{"confirmName":"shop"}`, "delete the project shop"}},
		"DELETE /workspaces/{workspaceID}":                        {{workspace, "", "delete the workspace"}},
		"DELETE /workspaces/{workspaceID}/templates/{templateID}": {{workspace + "/templates/" + saved.ID.String(), "", "delete the template Shop"}},
		"DELETE /nodes/{nodeID}":                                  {{"/nodes/" + f.deployment.NodeID.String(), "", "remove the server test-node"}},
		"POST /backups/{backupID}/restore":                        {{"/backups/" + backup.ID.String() + "/restore", "", "restore a backup over postgres in shop / production"}},
		"POST /services/{serviceID}/import-data": {
			{db + "/import-data" + env, `{"sourceUrl":"postgres://u:hunter2@old.example.com/app"}`, "copy another database over postgres in shop / production"}},
		"POST /services/{serviceID}/bucket/restore": {{"/services/" + f.bucket.ID.String() + "/bucket/restore" + env, "", "restore the copy kept elsewhere over assets in shop / production"}},
		"POST /services/{serviceID}/bucket/mirror": {
			{"/services/" + f.bucket.ID.String() + "/bucket/mirror" + env + "&asIs=true", "", "take what is missing from assets in shop / production out of its backup"}},
		"POST /projects/{projectID}/migration/copy":     {{project + "/migration/copy" + env, `{}`, "copy the data from Railway again over shop / production"}},
		"POST /projects/{projectID}/migration/command":  {{project + "/migration/command" + env, `{}`, "copy the data from Dokploy again over shop / production"}},
		"POST /projects/{projectID}/migration/cutover":  {{project + "/migration/cutover" + env, `{}`, "move shop / production from Railway to Servera"}},
		"POST /services/{serviceID}/database/rebuild":   {{db + "/database/rebuild" + env, `{"image":"example.com/mine"}`, "run another image on the data of postgres in shop / production"}},
		"POST /services/{serviceID}/database/query":     {{db + "/database/query" + env, `{"query":"drop table users","write":true}`, "change the data of postgres in shop / production"}, {db + "/database/query" + env, `{"query":"select dblink_exec('x','drop table users')"}`, "change the data of"}},
		"POST /services/{serviceID}/database/rows":      {{db + "/database/rows" + env, `{"table":"public.users","changes":[{"op":"delete","key":{"id":"1"}}]}`, "change the data of"}},
		"POST /services/{serviceID}/database/key":       {{db + "/database/key" + env, `{}`, "change the data of"}},
		"POST /services/{serviceID}/database/documents": {{db + "/database/documents" + env, `{}`, "change the data of"}},
		"POST /services/{serviceID}/database/actions":   {{db + "/database/actions" + env, `{"action":"finish-upgrade"}`, "change the data of"}},
		"POST /services/{serviceID}/database/extensions": {
			{db + "/database/extensions" + env, `{"name":"pg_trgm","install":false}`, "change the data of"}},
		"POST /services/{serviceID}/database/rebuild/rollback": {{db + "/database/rebuild/rollback" + env, "", "take postgres in shop / production back to before its upgrade"}},
		"PUT /services/{serviceID}/config": {
			{db + "/config" + env, cfg(func(c *model.ServiceConfig) { c.Deploy.HealthcheckCommand = "rm -rf /data" }), "change what runs on the data of postgres in shop / production"},
			{db + "/config" + env, cfg(func(c *model.ServiceConfig) { c.Backup.RetentionDays = 1 }), "keep less of the backups of postgres in shop / production"},
		},
		"POST /services/{serviceID}/changes/discard": {{db + "/changes/discard?environment=" + f.staging.ID.String(), "", "keep less of the backups of postgres in shop / staging"},
			{db + "/changes/discard?environment=" + f.staging.ID.String(), `{"paths":["backup"]}`, "keep less of the backups of postgres in shop / staging"}},
		"PATCH /services/{serviceID}/variables":        {{db + "/variables" + env, `{"set":{"BASH_ENV":"$(rm -rf /data)"}}`, "change what runs on the data of postgres in shop / production"}},
		"POST /projects/{projectID}/environments/sync": {{project + "/environments/sync", fmt.Sprintf(`{"from":%q,"to":%q,"services":[{"serviceId":%q,"paths":["deploy.startCommand"]}]}`, f.staging.ID, f.env.ID, f.service.ID), "change what runs on the data of postgres in shop / production"}},
		"POST /deployments/{deploymentID}/redeploy": {{"/deployments/" + was.ID.String() + "/redeploy?rollback=true", "", "change what runs on the data of postgres in shop / production"},
			{"/deployments/" + shows.ID.String() + "/redeploy?unchecked=true", "", "put a version of web online in shop / production that shows a secret"}},
		"POST /services/{serviceID}/public-variables":             {{web + "/public-variables", `{"name":"API_KEY"}`, "let everyone read API_KEY of web in shop"}},
		"POST /services/{serviceID}/tcp-proxies":                  {{old + "/tcp-proxies" + env, `{"applicationPort":5432}`, "open old in shop / production to the internet"}, {web + "/tcp-proxies" + env, `{"applicationPort":3000}`, "open web in shop / production to everyone"}},
		"POST /services/{serviceID}/domains":                      {{web + "/domains" + env, `{}`, "open web in shop / production to everyone"}, {old + "/domains" + env, `{"hostname":"x.example.com"}`, "open old in shop / production to the internet"}},
		"PATCH /domains/{domainID}":                               {{"/domains/" + domain.String(), `{"protected":false}`, "open " + keptHost + " to everyone"}},
		"POST /projects/{projectID}/compose":                      {{project + "/compose" + env, `{"content":"services:\n  db:\n    image: postgres:18\n","choices":{"db":{"managed":true,"public":"tcp"}}}`, "import services into shop and open db to the internet"}},
		"POST /workspaces/{workspaceID}/invites":                  {{workspace + "/invites", `{"email":"me@example.com","role":"owner"}`, "invite me@example.com to"}},
		"PATCH /workspaces/{workspaceID}/members/{userID}":        {{workspace + "/members/" + member.String(), `{"role":"admin"}`, "make member@example.com an admin of"}},
		"POST /projects/{projectID}/move":                         {{project + "/move", fmt.Sprintf(`{"workspaceId":%q}`, other.ID), "move shop to the workspace Agency"}},
		"POST /projects/{projectID}/previews/{previewID}/approve": {{project + "/previews/" + preview.String() + "/approve", `{"sha":"abc"}`, "run pull request #7 of a/b in shop"}},
	}
	counts := `SELECT (SELECT count(*) FROM services WHERE deleted_at IS NULL)*1000000 + (SELECT count(*) FROM volumes WHERE deleted_at IS NULL)*10000 + (SELECT count(*) FROM domains)*100
		+ (SELECT count(*) FROM environments WHERE deleted_at IS NULL) + (SELECT count(*) FROM tcp_proxies) + (SELECT count(*) FROM deployments)`
	var before, after int
	if err := f.store.db.QueryRow(ctx, counts).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, rt := range declaredRoutes {
		key := rt.Method + " " + rt.Path
		if rt.Ask == nil {
			if table[key] != nil {
				t.Errorf("%s does not ask", key)
			}
			continue
		}
		if len(table[key]) == 0 {
			t.Errorf("%s asks: say here with which call", key)
		}
		for _, c := range table[key] {
			f.exec(t, `DELETE FROM approvals`) // the hour of a database, and how many may wait
			a := f.call(t, f.asking, rt.Method, c.path, c.body)
			if !a.waits() {
				t.Errorf("%s %s: not held: %d %s", rt.Method, c.path+" "+c.body, a.code, a.body)
				continue
			}
			if !strings.HasPrefix(a.held.Approval.What, c.says) {
				t.Errorf("%s: the question is %q, want %q", key, a.held.Approval.What, c.says)
			}
			if strings.Contains(a.body, "hunter2") {
				t.Errorf("%s: the question shows a password: %s", key, a.body)
			}
			t.Logf("%s · %s", a.held.Approval.What, strings.Join(a.held.Approval.Facts, " · "))
		}
	}
	if err := f.store.db.QueryRow(ctx, counts).Scan(&after); err != nil || after != before {
		t.Errorf("something happened while everything waited: %d, before %d (%v)", after, before, err)
	}
}

// What is on nobody's list of questions refuses tokens itself where its reason says so: also the one
// of an administrator, with every right and asking nobody.
func TestPersonOnlyRoutesRefuseTokens(t *testing.T) {
	f := newAskFixture(t)
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, rt := range declaredRoutes {
		if rt.NoAsk != personOnly {
			continue
		}
		path := param.ReplaceAllString(rt.Path, uuid.NewString())
		for name, tok := range map[string]string{"that asks": f.asking, "that does not": f.free} {
			if a := f.call(t, tok, rt.Method, path, `{}`); a.code != http.StatusForbidden {
				t.Errorf("%s %s with a token %s: %d %s", rt.Method, rt.Path, name, a.code, a.body)
			}
		}
	}
}

// The call that waited passes once after the yes, and only that call.
func TestApprovalPassesOnce(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	first := f.call(t, f.asking, http.MethodDelete, path, body)
	if !first.waits() {
		t.Fatalf("not held: %d %s", first.code, first.body)
	}
	if again := f.call(t, f.asking, http.MethodDelete, path, body); again.question != first.question {
		t.Errorf("the same call asked again: %s, then %s", first.question, again.question)
	}
	f.allow(t, first.question)
	// One character more is another call, and the yes is not for it.
	changed := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres","skipFinalBackup":true}`)
	if !changed.waits() || changed.question == first.question {
		t.Errorf("a changed body used the yes: %d %s", changed.code, changed.body)
	}
	// Another token has no yes, also one of the same person.
	second, _ := f.token(t, f.owner.ID, "desktop", nil, true)
	if a := f.call(t, second, http.MethodDelete, path, body); !a.waits() || a.question == first.question {
		t.Errorf("another token used the yes: %d %s", a.code, a.body)
	}
	if n := f.count(t, `SELECT count(*) FROM services WHERE id=$1 AND deleted_at IS NULL`, f.service.ID); n != 1 {
		t.Fatal("the database is gone")
	}
	if a := f.call(t, f.asking, http.MethodDelete, path, body); a.waits() || a.code >= 500 {
		t.Fatalf("the yes did not let it pass: %d %s", a.code, a.body)
	}
	if n := f.count(t, `SELECT count(*) FROM approvals WHERE id=$1 AND state='used'`, first.question); n != 1 {
		t.Error("the yes was not spent")
	}
}

// Of many calls at the same moment one passes; the others ask again.
func TestApprovalRace(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	// Before the yes: one question, whoever comes first.
	const n = 12
	answers := make([]answer, n)
	run := func() {
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				answers[i] = f.call(t, f.asking, http.MethodDelete, path, body)
			}()
		}
		wg.Wait()
	}
	run()
	for _, a := range answers {
		if !a.waits() || a.question != answers[0].question {
			t.Fatalf("more than one question: %d %s", a.code, a.body)
		}
	}
	f.allow(t, answers[0].question)
	run()
	passed := 0
	for _, a := range answers {
		if !a.waits() {
			passed++
		}
	}
	if passed != 1 {
		t.Errorf("%d of %d calls passed with one yes", passed, n)
	}
}

func TestApprovalAnswers(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	ask := func() string {
		t.Helper()
		f.exec(t, `DELETE FROM approvals`)
		a := f.call(t, f.asking, http.MethodDelete, path, body)
		if !a.waits() {
			t.Fatalf("not held: %d %s", a.code, a.body)
		}
		return a.question
	}
	state := func(id string) (s string) {
		t.Helper()
		if err := f.store.db.QueryRow(t.Context(), `SELECT state FROM approvals WHERE id=$1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// No token answers: not the one that asked, not one that asks nobody.
	id := ask()
	for name, tok := range map[string]string{"asking": f.asking, "free": f.free} {
		for _, what := range []string{"allow", "refuse"} {
			if a := f.call(t, tok, http.MethodPost, "/approvals/"+id+"/"+what, ""); a.code != http.StatusForbidden || state(id) != approvalWaiting {
				t.Errorf("the %s token answered %s: %d, %s", name, what, a.code, state(id))
			}
		}
		if a := f.call(t, tok, http.MethodGet, "/approvals", ""); a.code != http.StatusForbidden {
			t.Errorf("the %s token lists the questions: %d", name, a.code)
		}
	}
	// It reads the question it asked, and nobody else's.
	if a := f.call(t, f.asking, http.MethodGet, "/approvals/"+id, ""); a.code != http.StatusOK || !strings.Contains(a.body, `"canAnswer":false`) {
		t.Errorf("the asking token reads its question: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.free, http.MethodGet, "/approvals/"+id, ""); a.code != http.StatusNotFound {
		t.Errorf("another token reads it: %d %s", a.code, a.body)
	}

	// People: a member sees it and may not answer, a stranger does not see it.
	member, stranger := f.signIn(t, f.person(t, "m@example.com", "member")), f.signIn(t, f.person(t, "x@example.com", ""))
	if a := f.call(t, member, http.MethodGet, "/approvals/"+id, ""); a.code != http.StatusOK || !strings.Contains(a.body, `"canAnswer":false`) {
		t.Errorf("a member: %d %s", a.code, a.body)
	}
	if a := f.call(t, member, http.MethodPost, "/approvals/"+id+"/allow", ""); a.code != http.StatusForbidden || state(id) != approvalWaiting {
		t.Errorf("a member allowed it: %d %s", a.code, a.body)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		p := "/approvals/" + id
		if m == http.MethodPost {
			p += "/allow"
		}
		if a := f.call(t, stranger, m, p, ""); a.code != http.StatusNotFound || state(id) != approvalWaiting {
			t.Errorf("a stranger, %s: %d %s", m, a.code, a.body)
		}
	}
	if a := f.call(t, stranger, http.MethodGet, "/approvals", ""); a.code != http.StatusOK || strings.TrimSpace(a.body) != "[]" {
		t.Errorf("a stranger's list: %d %s", a.code, a.body)
	}

	// Two answers: the first counts, whatever the second says.
	if a := f.call(t, f.phone, http.MethodPost, "/approvals/"+id+"/refuse", ""); a.code != http.StatusOK || !strings.Contains(a.body, `"decidedOn":"Phone"`) {
		t.Fatalf("the phone refuses: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/allow", ""); a.code != http.StatusConflict || state(id) != approvalRefused {
		t.Errorf("a second answer: %d %s, %s", a.code, a.body, state(id))
	}
	// The same call is refused without asking again; ten minutes later it asks.
	if a := f.call(t, f.asking, http.MethodDelete, path, body); a.code != http.StatusForbidden || a.held.Code != codeApprovalRefused || !strings.Contains(a.body, "Do not try another way") {
		t.Errorf("after a no: %d %s", a.code, a.body)
	}
	f.exec(t, `UPDATE approvals SET expires_at=now() - interval '1 second'`)
	if a := f.call(t, f.asking, http.MethodDelete, path, body); !a.waits() {
		t.Errorf("ten minutes after a no: %d %s", a.code, a.body)
	}

	// An answer after its time does nothing, before the sweep and after it.
	for _, swept := range []bool{false, true} {
		id = ask()
		f.exec(t, `UPDATE approvals SET expires_at=now() - interval '1 second'`)
		if swept {
			f.s.sweepApprovals(t.Context())
		}
		if a := f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/allow", ""); a.code != http.StatusForbidden && a.code != http.StatusConflict || state(id) == approvalAllowed {
			t.Errorf("late (swept %v): %d %s, %s", swept, a.code, a.body, state(id))
		}
		if a := f.call(t, f.session, http.MethodGet, "/approvals/"+id, ""); !strings.Contains(a.body, `"state":"expired"`) {
			t.Errorf("late (swept %v), read: %s", swept, a.body)
		}
		if a := f.call(t, f.asking, http.MethodDelete, path, body); !a.waits() || a.question == id {
			t.Errorf("late (swept %v), the call: %d %s", swept, a.code, a.body)
		}
	}
	// A yes that nobody used in time is over too.
	id = ask()
	f.allow(t, id)
	f.exec(t, `UPDATE approvals SET expires_at=now() - interval '1 second'`)
	if a := f.call(t, f.asking, http.MethodDelete, path, body); !a.waits() || a.question == id {
		t.Errorf("an old yes: %d %s", a.code, a.body)
	}
	if n := f.count(t, `SELECT count(*) FROM services WHERE id=$1 AND deleted_at IS NULL`, f.service.ID); n != 1 {
		t.Error("the database is gone")
	}
}

// The questions live in the database: a restart in the middle loses none, and a yes given before it
// is worth the same after it.
func TestApprovalSurvivesRestart(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	again := func() http.Handler {
		s := &Server{store: f.store, log: f.s.log, cfg: f.s.cfg}
		s.hub, s.deployer = newHub(s), newDeployer(s)
		return s.routes()
	}
	if a := f.callOn(t, again(), f.asking, http.MethodDelete, path, body); a.question != id {
		t.Fatalf("after a restart it is another question: %d %s", a.code, a.body)
	}
	f.allow(t, id)
	if a := f.callOn(t, again(), f.asking, http.MethodDelete, path, body); a.waits() {
		t.Errorf("the yes from before the restart is gone: %s", a.body)
	}
}

// One yes covers a database for an hour: its shell and what writes to it, for that token only.
func TestApprovalOfADatabase(t *testing.T) {
	f := newAskFixture(t)
	env := "?environment=" + f.env.ID.String()
	query := func(sv Service, env, sql string) (string, string, string) {
		return http.MethodPost, "/services/" + sv.ID.String() + "/database/query" + env, fmt.Sprintf(`{"query":%q,"write":true}`, sql)
	}
	m, p, b := query(f.service, env, "delete from users")
	a := f.call(t, f.asking, m, p, b)
	if !a.waits() {
		t.Fatalf("not held: %d %s", a.code, a.body)
	}
	view := f.call(t, f.session, http.MethodGet, "/approvals/"+a.question, "")
	if !strings.Contains(view.body, `"forMinutes":60`) || !strings.Contains(view.body, `"canAnswer":true`) {
		t.Errorf("the question says for how long: %s", view.body)
	}
	f.allow(t, a.question)
	// No agent is connected in this test: what passes fails there, and not at the gate.
	passes := func(name string, a answer) {
		t.Helper()
		if a.waits() || a.held.Code == codeApprovalRefused {
			t.Errorf("%s: held: %d %s", name, a.code, a.body)
		}
	}
	waits := func(name string, a answer) {
		t.Helper()
		if !a.waits() {
			t.Errorf("%s: not held: %d %s", name, a.code, a.body)
		}
	}
	passes("the same", f.call(t, f.asking, m, p, b))
	passes("the same again", f.call(t, f.asking, m, p, b))
	m, p, b = query(f.service, env, "update users set name=''")
	passes("another statement", f.call(t, f.asking, m, p, b))
	passes("rows", f.call(t, f.asking, http.MethodPost, "/services/"+f.service.ID.String()+"/database/rows"+env, `{"table":"public.users","changes":[{"op":"delete","key":{"id":"1"}}]}`))
	passes("a shell", f.call(t, f.asking, http.MethodGet, "/services/"+f.service.ID.String()+"/exec"+env+"&cmd=psql", ""))
	path, body := f.deleteDatabase()
	waits("deleting it", f.call(t, f.asking, http.MethodDelete, path, body))
	second, _ := f.token(t, f.owner.ID, "desktop", nil, true)
	waits("another token", f.call(t, second, m, p, b))
	waits("another token's shell", f.call(t, second, http.MethodGet, "/services/"+f.service.ID.String()+"/exec"+env+"&cmd=psql", ""))
	f.exec(t, `UPDATE approvals SET expires_at=now() - interval '1 second' WHERE state='allowed'`)
	waits("after the hour", f.call(t, f.asking, m, p, b))
	// Reading never asked.
	passes("a read", f.call(t, second, http.MethodPost, "/services/"+f.service.ID.String()+"/database/query"+env, `{"query":"select 1"}`))
}

// What asks nothing: people, tokens from before, previews, copies, and whatever loses nothing.
func TestNothingToAsk(t *testing.T) {
	f := newAskFixture(t)
	ctx := t.Context()
	env := "?environment=" + f.env.ID.String()
	path, _ := f.deleteDatabase()
	for name, as := range map[string]string{"dashboard": f.session, "phone": f.phone, "a token that does not ask": f.free} {
		// A wrong name: the handler answers, nothing is deleted.
		if a := f.call(t, as, http.MethodDelete, path, `{"confirmName":"x"}`); a.code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, a.code, a.body)
		}
	}
	f.exec(t, `UPDATE deployments SET status='removed' WHERE service_id=$1`, f.service.ID)
	if a := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"x"}`); a.code != http.StatusUnprocessableEntity {
		t.Errorf("a wrong name was asked about: %d %s", a.code, a.body)
	}
	calls := []struct{ name, method, path, body string }{
		{"an app without data", http.MethodDelete, "/services/" + f.web.ID.String(), `{"confirmName":"web"}`},
		{"a new database", http.MethodPost, "/projects/" + f.project.ID.String() + "/services", `{"name":"cache","template":"valkey"}`},
		{"variables", http.MethodPatch, "/services/" + f.service.ID.String() + "/variables" + env, `{"set":{"TZ":"UTC"}}`},
		{"shared variables", http.MethodPatch, "/projects/" + f.project.ID.String() + "/shared-variables" + env,
			`{"set":{"STRIPE_KEY":"x","NODE_OPTIONS":"--max-old-space-size=4096","PYTHONUNBUFFERED":"1","GUNICORN_CMD_ARGS":"--workers 4"}}`},
		{"a new project", http.MethodPost, "/projects", `{"name":"other"}`},
		{"a new environment", http.MethodPost, "/projects/" + f.project.ID.String() + "/environments", `{"name":"test"}`},
	}
	for _, c := range calls {
		if a := f.call(t, f.asking, c.method, c.path, c.body); a.code >= 400 {
			t.Errorf("%s: %d %s", c.name, a.code, a.body)
		}
	}
	// A bucket's copy that is only brought up to date keeps all.
	added, err := f.store.CreateVolume(ctx, f.project.ID, f.env.ID, f.web.ID, "cache", "/cache")
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]answer{
		"a volume nothing used":  f.call(t, f.asking, http.MethodDelete, "/services/"+f.web.ID.String()+"/volumes/"+added.ID.String()+env, ""),
		"a bucket's copy":        f.call(t, f.asking, http.MethodPost, "/services/"+f.bucket.ID.String()+"/bucket/mirror"+env, ""),
		"changes taken back":     f.call(t, f.asking, http.MethodPost, "/services/"+f.service.ID.String()+"/changes/discard"+env, ""),
		"one setting taken back": f.call(t, f.asking, http.MethodPost, "/services/"+f.service.ID.String()+"/changes/discard"+env, `{"paths":["deploy.startCommand"]}`),
	} {
		if a.waits() || a.code >= 500 {
			t.Errorf("%s: %d %s", name, a.code, a.body)
		}
	}
	// A preview is a copy made to be thrown away.
	preview, err := f.store.CreateEnvironment(ctx, f.project.ID, "pr-7", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO previews (id,project_id,repo,number,author,head_ref,base_ref,state,environment_id) VALUES ($1,$2,'a/b',7,'me','x','main','active',$3)`, uuid.New(), f.project.ID, preview.ID)
	if a := f.call(t, f.asking, http.MethodDelete, "/projects/"+f.project.ID.String()+"/environments/"+preview.ID.String(), `{"confirmName":"pr-7"}`); a.waits() || a.code >= 500 {
		t.Errorf("a preview: %d %s", a.code, a.body)
	}
	if n := f.count(t, `SELECT count(*) FROM approvals`); n != 0 {
		t.Errorf("%d questions on an ordinary day", n)
	}
	// What needed no question because it reaches no database does not reach one.
	for sv, want := range map[uuid.UUID]string{f.web.ID: "--max-old-space-size=4096", f.old.ID: ""} {
		vars, _, err := f.s.ResolvedEnv(ctx, f.project.ID, f.env.ID, sv, nil)
		if err != nil || vars["NODE_OPTIONS"] != want || vars["STRIPE_KEY"] != "x" {
			t.Errorf("got %q (%v)", vars, err)
		}
	}
}

// Opening what only the team could open is asked about, also when its address was deleted first. One
// more address of what everyone can open already is not.
func TestOpeningWhatOnlyTheTeamCanOpen(t *testing.T) {
	f := newAskFixture(t)
	env := "?environment=" + f.env.ID.String()
	n := 0
	add := func(port string) answer {
		n++
		return f.call(t, f.asking, http.MethodPost, "/services/"+f.web.ID.String()+"/domains"+env, fmt.Sprintf(`{"hostname":"a%d.example.com"%s}`, n, port))
	}
	team, err := f.store.CreateDomain(t.Context(), f.web.ID, f.env.ID, "admin.example.com", "custom", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE domains SET protected=true WHERE id=$1`, team.ID)
	if a := add(""); !a.waits() || !slices.Contains(a.held.Approval.Facts, "Only your team can open admin.example.com") {
		t.Errorf("a public address beside the team's: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.asking, http.MethodDelete, "/domains/"+team.ID.String(), ""); a.code != http.StatusNoContent {
		t.Fatalf("delete the address: %d %s", a.code, a.body)
	}
	if a := add(""); !a.waits() || !slices.ContainsFunc(a.held.Approval.Facts, func(s string) bool {
		return strings.HasPrefix(s, "admin.example.com, which only your team could open, was deleted")
	}) {
		t.Errorf("a public address instead: %d %s", a.code, a.body)
	}
	public, err := f.store.CreateDomain(t.Context(), f.web.ID, f.env.ID, "www.example.com", "custom", nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := add(""); a.code != http.StatusCreated {
		t.Errorf("another address of a public app: %d %s", a.code, a.body)
	}
	if a := add(`,"targetPort":9001`); !a.waits() {
		t.Errorf("another port of it: %d %s", a.code, a.body)
	}
	// Its other addresses gone too, and by a person: what a person deletes is not a way around.
	f.exec(t, `DELETE FROM domains WHERE service_id=$1`, f.web.ID)
	f.exec(t, `UPDATE audit_log SET token_id=NULL WHERE action='domain.delete'`)
	if a := add(""); a.code != http.StatusCreated {
		t.Errorf("after a person deleted %s: %d %s", public.Hostname, a.code, a.body)
	}
}

// The log says which token acted and what it called itself, for each action and each step of a question.
func TestLogNamesTheToken(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	f.allow(t, id)
	f.call(t, f.asking, http.MethodPost, "/projects", `{"name":"other"}`)
	entries := f.call(t, f.session, http.MethodGet, "/workspaces/"+f.project.WorkspaceID.String()+"/audit-log?limit=50", "")
	var out struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(entries.body), &out); err != nil {
		t.Fatalf("%v: %s", err, entries.body)
	}
	find := func(action string) *AuditEntry {
		i := slices.IndexFunc(out.Entries, func(e AuditEntry) bool { return e.Action == action })
		if i < 0 {
			t.Fatalf("no %s in the log: %s", action, entries.body)
		}
		return &out.Entries[i]
	}
	for _, action := range []string{"approval.ask", "project.create"} {
		by := find(action).Actor
		if by.Kind != "token" || by.Token != "laptop" || by.Agent != "Claude Code" || by.TokenID == nil || *by.TokenID != f.tokenID {
			t.Errorf("%s: %+v", action, by)
		}
	}
	if by := find("approval.allow").Actor; by.Kind != "session" || by.Token != "" || by.TokenID != nil || by.Agent != "" {
		t.Errorf("a person's answer names a token: %+v", by)
	}
}

// A no is for every token of its person, and outlives the token that got it: neither a second token nor
// a revoked one puts the same question again, or starts the count of questions anew.
func TestARefusalStandsForEveryToken(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	if a := f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/refuse", ""); a.code != http.StatusOK {
		t.Fatalf("refuse: %d %s", a.code, a.body)
	}
	second, secondID := f.token(t, f.owner.ID, "another", nil, true)
	if a := f.call(t, second, http.MethodDelete, path, body); a.code != http.StatusForbidden || a.held.Code != codeApprovalRefused {
		t.Errorf("another token asks again: %d %s", a.code, a.body)
	}
	if a := f.call(t, second, http.MethodDelete, "/tokens/"+f.tokenID.String(), ""); a.code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", a.code, a.body)
	}
	if a := f.call(t, second, http.MethodDelete, path, body); a.code != http.StatusForbidden || a.held.Code != codeApprovalRefused {
		t.Errorf("with the token gone the no is gone: %d %s", a.code, a.body)
	}
	// The question of a revoked token is over, and nobody can say yes to it any more.
	other := f.call(t, second, http.MethodDelete, "/projects/"+f.project.ID.String(), `{"confirmName":"shop"}`).question
	if a := f.call(t, f.session, http.MethodDelete, "/tokens/"+secondID.String(), ""); a.code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", a.code, a.body)
	}
	f.s.sweepApprovals(t.Context())
	if a := f.call(t, f.session, http.MethodGet, "/approvals/"+other, ""); !strings.Contains(a.body, `"state":"expired"`) || !strings.Contains(a.body, `"token":"another"`) {
		t.Errorf("the question of a revoked token: %d %s", a.code, a.body)
	}
}

// A yes to copying settings is for what they were when it was asked, and the question tells about every
// database it changes.
func TestSyncAsksAboutWhatItCopies(t *testing.T) {
	f := newAskFixture(t)
	ctx := t.Context()
	start := func(sv Service, cmd string) {
		t.Helper()
		inst, err := f.store.GetInstance(ctx, sv.ID, f.staging.ID)
		if err != nil {
			t.Fatal(err)
		}
		inst.Config.Deploy.StartCommand = cmd
		if err := f.store.UpdateInstanceConfig(ctx, sv.ID, f.staging.ID, inst.Config); err != nil {
			t.Fatal(err)
		}
	}
	start(f.service, "postgres -c shared_buffers=1GB")
	path := "/projects/" + f.project.ID.String() + "/environments/sync"
	one := fmt.Sprintf(`{"from":%q,"to":%q,"services":[{"serviceId":%q,"paths":["deploy.startCommand"]}]}`, f.staging.ID, f.env.ID, f.service.ID)
	a := f.call(t, f.asking, http.MethodPost, path, one)
	if !a.waits() || !slices.Contains(a.held.Approval.Facts, "Start command: none → postgres -c shared_buffers=1GB") {
		t.Fatalf("not held: %d %s", a.code, a.body)
	}
	f.allow(t, a.question)
	start(f.service, "rm -rf /data")
	if b := f.call(t, f.asking, http.MethodPost, path, one); !b.waits() || b.question == a.question {
		t.Fatalf("the yes let something else through: %d %s", b.code, b.body)
	}
	start(f.service, "postgres -c shared_buffers=1GB")
	if b := f.call(t, f.asking, http.MethodPost, path, one); b.code != http.StatusOK {
		t.Errorf("what was allowed does not pass: %d %s", b.code, b.body)
	}
	start(f.service, "postgres -c fsync=off")
	start(f.old, "sh")
	two := fmt.Sprintf(`{"from":%q,"to":%q,"services":[{"serviceId":%q,"paths":["deploy.startCommand"]},{"serviceId":%q,"paths":["deploy.startCommand"]}]}`,
		f.staging.ID, f.env.ID, f.service.ID, f.old.ID)
	a = f.call(t, f.asking, http.MethodPost, path, two)
	if !a.waits() || a.held.Approval.What != "copy settings from staging to shop / production" || !slices.Contains(a.held.Approval.Facts, "Start command: none → sh") ||
		!slices.Contains(a.held.Approval.Facts, "Start command: postgres -c shared_buffers=1GB → postgres -c fsync=off") {
		t.Errorf("two databases: %d %s", a.code, a.body)
	}
}

// A renamed database says what it was called: a question is not dressed up as another.
func TestQuestionNamesTheFormerName(t *testing.T) {
	f := newAskFixture(t)
	if a := f.call(t, f.asking, http.MethodPatch, "/services/"+f.service.ID.String(), `{"name":"scratch"}`); a.code != http.StatusOK {
		t.Fatalf("rename: %d %s", a.code, a.body)
	}
	a := f.call(t, f.asking, http.MethodDelete, "/services/"+f.service.ID.String(), `{"confirmName":"scratch"}`)
	if !a.waits() || !slices.ContainsFunc(a.held.Approval.Facts, func(s string) bool { return strings.HasPrefix(s, "scratch was called postgres until") }) {
		t.Errorf("got %d %s", a.code, a.body)
	}
}

// A token that asks cannot make one that does not, or stop asking.
func TestAskingCannotBeTurnedOffByAToken(t *testing.T) {
	f := newAskFixture(t)
	off := fmt.Sprintf("/tokens/%s", f.tokenID)
	for name, tok := range map[string]string{"asking": f.asking, "free": f.free} {
		if a := f.call(t, tok, http.MethodPost, "/tokens", `{"name":"x","asks":false}`); a.code != http.StatusForbidden {
			t.Errorf("%s: a token that does not ask: %d %s", name, a.code, a.body)
		}
		if a := f.call(t, tok, http.MethodPatch, off, `{"asks":false}`); a.code != http.StatusForbidden {
			t.Errorf("%s: turned off: %d %s", name, a.code, a.body)
		}
		if a := f.call(t, tok, http.MethodPost, "/tokens", `{"name":"x"}`); a.code != http.StatusCreated || !strings.Contains(a.body, `"asks":true`) {
			t.Errorf("%s: a new token: %d %s", name, a.code, a.body)
		}
	}
	if a := f.call(t, f.session, http.MethodPatch, off, `{"asks":false}`); a.code != http.StatusOK || !strings.Contains(a.body, `"asks":false`) {
		t.Fatalf("a person turns it off: %d %s", a.code, a.body)
	}
	path, _ := f.deleteDatabase()
	if a := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"x"}`); a.code != http.StatusUnprocessableEntity {
		t.Errorf("it still asks: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.phone, http.MethodPatch, off, `{"asks":true}`); a.code != http.StatusOK {
		t.Errorf("a phone turns it on: %d %s", a.code, a.body)
	}
}

// A storm of calls becomes few questions, and one that is waited for is not refused with the others.
func TestQuestionsAreLimited(t *testing.T) {
	f := newAskFixture(t)
	path, _ := f.deleteDatabase()
	held, limited := 0, 0
	first := ""
	for i := range questionsAtOnce + 5 {
		a := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres"}`+strings.Repeat(" ", i))
		switch {
		case a.waits():
			held++
			if first == "" {
				first = a.question
			}
		case a.code == http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("%d %s", a.code, a.body)
		}
	}
	if held != questionsAtOnce || limited != 5 {
		t.Errorf("%d questions, %d refused", held, limited)
	}
	if a := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres"}`); a.question != first {
		t.Errorf("the first question is lost: %d %s", a.code, a.body)
	}
	// A second token of the same person is the same storm.
	second, _ := f.token(t, f.owner.ID, "desktop", nil, true)
	if a := f.call(t, second, http.MethodDelete, path, `{"confirmName":"postgres"}`); a.code != http.StatusTooManyRequests {
		t.Errorf("another token goes on asking: %d %s", a.code, a.body)
	}
	// Answered, all of them: the token that ran wild waits for its hour, the other one asks.
	f.exec(t, `UPDATE approvals SET state='refused', expires_at=now()`)
	f.exec(t, `INSERT INTO approvals (id,token_id,user_id,kind,binding,role,asker,token_name,what,facts,state,created_at,expires_at)
		SELECT gen_random_uuid(),$1,$2,'once',n::text,'admin','x','laptop','x','{}','refused',now()-interval '50 minutes',now() FROM generate_series(1,$3::int) n`,
		f.tokenID, f.owner.ID, questionsPerHour-questionsAtOnce)
	if a := f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres"}`); a.code != http.StatusTooManyRequests || !strings.Contains(a.body, "asked 60 times in an hour: it can ask again in 10 minutes") {
		t.Errorf("the hour of one token: %d %s", a.code, a.body)
	}
	if a := f.call(t, second, http.MethodDelete, path, `{"confirmName":"postgres"}`); !a.waits() {
		t.Errorf("another token pays for it: %d %s", a.code, a.body)
	}
}

// Different calls at the same moment do not pass the limit together.
func TestQuestionsAreLimitedAtOnce(t *testing.T) {
	f := newAskFixture(t)
	path, _ := f.deleteDatabase()
	var all sync.WaitGroup
	for i := range 3 * questionsAtOnce {
		all.Go(func() {
			f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres"}`+strings.Repeat(" ", i))
		})
	}
	all.Wait()
	if n := f.count(t, `SELECT count(*) FROM approvals`); n != questionsAtOnce {
		t.Errorf("%d questions wait, want %d", n, questionsAtOnce)
	}
}

// A yes is for the settings the question compared with: what a person changed in the meantime is not
// put back by the call that waited.
func TestSettingsChangedWhileAQuestionWaits(t *testing.T) {
	f := newAskFixture(t)
	path := "/services/" + f.service.ID.String() + "/config?environment=" + f.env.ID.String()
	change := func(do func(*model.ServiceConfig)) string {
		t.Helper()
		inst, err := f.store.GetInstance(t.Context(), f.service.ID, f.env.ID)
		if err != nil {
			t.Fatal(err)
		}
		do(&inst.Config)
		raw, _ := json.Marshal(inst.Config)
		return string(raw)
	}
	command := change(func(c *model.ServiceConfig) { c.Deploy.StartCommand = "postgres -c fsync=off" })
	a := f.call(t, f.asking, http.MethodPut, path, command)
	if !a.waits() {
		t.Fatalf("not held: %d %s", a.code, a.body)
	}
	f.allow(t, a.question)
	if b := f.call(t, f.session, http.MethodPut, path, change(func(c *model.ServiceConfig) { c.Backup.RetentionDays = 90 })); b.code != http.StatusOK {
		t.Fatalf("a person's change: %d %s", b.code, b.body)
	}
	b := f.call(t, f.asking, http.MethodPut, path, command)
	if !b.waits() || b.question == a.question || !slices.ContainsFunc(b.held.Approval.Facts, func(s string) bool { return strings.HasPrefix(s, "Kept: 90 days") }) {
		t.Errorf("the old yes, or a question that hides it: %d %s", b.code, b.body)
	}
	// Who says which settings it read is told to read again, and no person is asked.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1"+path, strings.NewReader(command))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+f.asking)
	r.Header.Set(settingsHeader, "an older one")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != http.StatusPreconditionFailed {
		t.Errorf("an older state: %d %s", w.Code, w.Body)
	}
}

// A yes can be taken back while it stands, and open sessions hear of it, of the end of their hour and
// of their token.
func TestAYesIsTakenBack(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	refuse := func(id string) answer { return f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/refuse", "") }
	once := f.call(t, f.asking, http.MethodDelete, path, body).question
	f.allow(t, once)
	if a := f.call(t, f.session, http.MethodGet, "/approvals/"+once, ""); !strings.Contains(a.body, `"canTakeBack":true`) {
		t.Errorf("a yes that stands: %s", a.body)
	}
	if a := refuse(once); a.code != http.StatusOK || !strings.Contains(a.body, `"state":"refused"`) || !strings.Contains(a.body, `"canTakeBack":false`) {
		t.Fatalf("take it back: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.asking, http.MethodDelete, path, body); a.code != http.StatusForbidden || a.held.Code != codeApprovalRefused {
		t.Errorf("after that: %d %s", a.code, a.body)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE action='approval.revoke'`); n != 1 {
		t.Error("the log does not say it")
	}
	// Used up, there is nothing to take back.
	f.exec(t, `DELETE FROM approvals`)
	once = f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres","skipFinalBackup":true}`).question
	f.allow(t, once)
	f.exec(t, `UPDATE approvals SET state='used'`)
	if a := refuse(once); a.code != http.StatusConflict {
		t.Errorf("a used one: %d %s", a.code, a.body)
	}

	f.exec(t, `DELETE FROM approvals`)
	hour := f.call(t, f.asking, http.MethodPost, "/services/"+f.service.ID.String()+"/database/query?environment="+f.env.ID.String(), `{"query":"delete from users","write":true}`).question
	f.allow(t, hour)
	yes, err := f.store.approval(t.Context(), uuid.MustParse(hour))
	if err != nil {
		t.Fatal(err)
	}
	over := func(token uuid.UUID, yes approval, want string) {
		t.Helper()
		if got := f.store.sessionOver(t.Context(), token, yes); fmt.Sprint(got) != want {
			t.Errorf("got %v, want %s", got, want)
		}
	}
	_, other := f.token(t, f.owner.ID, "desktop", nil, true)
	over(f.tokenID, yes, "<nil>")
	over(other, approval{}, "<nil>")
	past := yes
	past.ExpiresAt = time.Now()
	over(f.tokenID, past, "the hour this was allowed for is over: run it again to ask again")
	if a := refuse(hour); a.code != http.StatusOK {
		t.Fatalf("take back the hour: %d %s", a.code, a.body)
	}
	over(f.tokenID, yes, "the yes for this was taken back. Do not try another way.")
	if a := f.call(t, f.session, http.MethodDelete, "/tokens/"+other.String(), ""); a.code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", a.code, a.body)
	}
	over(other, approval{}, "this token was revoked")
}

// A question about what was deleted in the meantime is over: it waits on no list and takes no yes.
func TestAQuestionEndsWithWhatItIsAbout(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	f.exec(t, `UPDATE services SET deleted_at=now() WHERE id=$1`, f.service.ID)
	if a := f.call(t, f.session, http.MethodGet, "/approvals", ""); strings.TrimSpace(a.body) != "[]" {
		t.Errorf("it waits: %s", a.body)
	}
	if a := f.call(t, f.session, http.MethodPost, "/approvals/"+id+"/allow", ""); a.code != http.StatusConflict {
		t.Errorf("a yes to it: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.session, http.MethodGet, "/approvals/"+id, ""); !strings.Contains(a.body, `"state":"expired"`) {
		t.Errorf("read: %s", a.body)
	}
}

// The one who asked waits at the question and hears the answer at once.
func TestWaitForTheAnswer(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	start := time.Now()
	got := make(chan answer, 1)
	go func() { got <- f.call(t, f.asking, http.MethodGet, "/approvals/"+id+"?wait=20", "") }()
	select {
	case a := <-got:
		t.Fatalf("answered before anyone did: %d %s", a.code, a.body)
	case <-time.After(300 * time.Millisecond):
	}
	f.allow(t, id)
	select {
	case a := <-got:
		if !strings.Contains(a.body, `"state":"allowed"`) {
			t.Errorf("got %d %s", a.code, a.body)
		}
	case <-time.After(5 * time.Second):
		t.Error("the answer did not arrive")
	}
	t.Logf("heard after %v", time.Since(start).Round(time.Millisecond))
	// Without an answer the wait ends by itself, still waiting.
	id = f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres","skipFinalBackup":true}`).question
	if a := f.call(t, f.asking, http.MethodGet, "/approvals/"+id+"?wait=1", ""); !strings.Contains(a.body, `"state":"waiting"`) {
		t.Errorf("got %d %s", a.code, a.body)
	}
}

// A question is a row for whoever may answer it and for the person whose token asks, until it is over.
func TestApprovalIsARow(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	id := f.call(t, f.asking, http.MethodDelete, path, body).question
	rows := func(as string) (out []Need) {
		t.Helper()
		f.s.needs = needsKeeper{}
		a := f.call(t, as, http.MethodGet, "/needs", "")
		var list struct {
			Rows []Need `json:"rows"`
		}
		if err := json.Unmarshal([]byte(a.body), &list); err != nil {
			t.Fatalf("%v: %s", err, a.body)
		}
		for _, n := range list.Rows {
			if strings.HasPrefix(n.ID, "approval:") {
				out = append(out, n)
			}
		}
		return out
	}
	mine := rows(f.session)
	if len(mine) != 1 || mine[0].ID != "approval:"+id || mine[0].Rank != needBroken || mine[0].Action.Place != "approval" || mine[0].Action.Target != id || mine[0].Action.Label != "Look" ||
		!strings.HasPrefix(mine[0].Title, "Claude Code wants to delete postgres in shop") {
		t.Errorf("the owner sees %+v", mine)
	}
	if got := rows(f.signIn(t, f.person(t, "admin@example.com", "admin"))); len(got) != 1 {
		t.Errorf("an admin, who may answer, sees %+v", got)
	}
	if got := rows(f.signIn(t, f.person(t, "viewer@example.com", "viewer"))); len(got) != 0 {
		t.Errorf("a viewer sees %+v", got)
	}
	f.allow(t, id)
	if got := rows(f.session); len(got) != 0 {
		t.Errorf("answered, and still there: %+v", got)
	}
}

// A storm of calls is one notification. The next question comes when the one before is answered, and
// only the person whose token asks hears of it, whatever events the phone chose.
func TestQuestionsReachThePhoneOneAtATime(t *testing.T) {
	f := newAskFixture(t)
	f.s.cfg.AllowPrivateDestinations = true
	f.s.outbound = netguard.Client(5*time.Second, true, false)
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	relay := &fakeRelay{t: t, key: key}
	rs := httptest.NewServer(relay)
	defer rs.Close()
	admin := f.pair(t, f.person(t, "admin@example.com", "admin"))
	for _, phone := range []string{f.phone, admin} {
		in, _ := json.Marshal(phoneNotificationsRequest{Answers: phone == f.phone, RelayURL: rs.URL, Grant: strings.Repeat("g", 43), PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()),
			Events: []string{EventNodeOffline}})
		if a := f.call(t, phone, http.MethodPut, "/devices/current/notifications", string(in)); a.code != http.StatusOK {
			t.Fatalf("turn on: %d %s", a.code, a.body)
		}
	}
	path, _ := f.deleteDatabase()
	ask := func(i int) string {
		return f.call(t, f.asking, http.MethodDelete, path, `{"confirmName":"postgres"`+strings.Repeat(" ", i)+`}`).question
	}
	first := ask(0)
	waitFor(t, func() bool { return len(relay.received()) == 1 })
	var storm sync.WaitGroup
	for i := range 10 {
		storm.Go(func() { ask(i + 1) })
	}
	storm.Wait()
	time.Sleep(500 * time.Millisecond)
	got := relay.received()
	if len(got) != 1 {
		t.Fatalf("%d notifications for one person and eleven questions, want 1", len(got))
	}
	n := got[0]
	if n.Type != "approval.waiting" || n.Severity != "critical" || n.Approval == nil || n.Approval.String() != first || n.Service == nil || *n.Service != f.service.ID ||
		n.Title != "Claude Code asks for your yes" || !strings.HasPrefix(n.Body, "Delete postgres in shop") || strings.Contains(n.Body, "dashboard") {
		t.Errorf("the notification: %+v", n)
	}
	if a := f.call(t, f.session, http.MethodPost, "/approvals/"+first+"/refuse", ""); a.code != http.StatusOK {
		t.Fatalf("refuse: %d %s", a.code, a.body)
	}
	waitFor(t, func() bool { return len(relay.received()) == 2 })
	time.Sleep(300 * time.Millisecond)
	if got = relay.received(); len(got) != 2 || *got[1].Approval == *got[0].Approval {
		t.Errorf("after an answer: %d notifications, %+v", len(got), got)
	}
	// What no phone took is told again, and an app that cannot answer says where to.
	f.exec(t, `DELETE FROM approvals`)
	f.exec(t, `UPDATE device_notifications SET answers=false`)
	relay.set(func() { relay.down = true })
	id := ask(20)
	waitFor(t, func() bool {
		return f.count(t, `SELECT count(*) FROM device_notifications WHERE last_error <> ''`) == 1
	})
	relay.set(func() { relay.down = false })
	waitFor(t, func() bool { f.s.sweepApprovals(t.Context()); return len(relay.received()) == 3 })
	time.Sleep(200 * time.Millisecond)
	f.s.sweepApprovals(t.Context())
	time.Sleep(200 * time.Millisecond)
	if got = relay.received(); len(got) != 3 || got[2].Approval.String() != id || !strings.HasSuffix(got[2].Body, "\nAnswer it in the dashboard.") {
		t.Errorf("after the relay was down: %d notifications, the last %+v", len(got), got[len(got)-1])
	}
}

func TestApprovalsAreForgotten(t *testing.T) {
	f := newAskFixture(t)
	path, body := f.deleteDatabase()
	f.call(t, f.asking, http.MethodDelete, path, body)
	f.exec(t, `UPDATE approvals SET created_at=now() - interval '31 days', expires_at=now() - interval '31 days'`)
	f.s.sweepApprovals(context.WithoutCancel(t.Context()))
	if n := f.count(t, `SELECT count(*) FROM approvals`); n != 0 {
		t.Errorf("%d questions kept", n)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE action='approval.ask'`); n != 1 {
		t.Error("the log forgot it too")
	}
}
