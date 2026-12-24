package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/servera-build/servera/internal/home"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/secretbox"
)

// Replacing the installation's own secrets (ADR 0116). scripts/rotate-secrets.sh makes the new ones,
// stops the control plane and writes them to .env; what depends on them in the database is here, and
// changes in one transaction: the database goes with the old .env or with the new one, never with half
// of each.

// sealedColumn is a column whose values are sealed with SERVERA_SECRET_KEY. id and rest are what binds
// a value to its row.
type sealedColumn struct {
	table, column string
	id, rest      string // SQL; id is a uuid
	aad           func(id uuid.UUID, rest string) ([]byte, error)
}

func boundTo(f func(uuid.UUID) []byte) func(uuid.UUID, string) ([]byte, error) {
	return func(id uuid.UUID, _ string) ([]byte, error) { return f(id), nil }
}

var boundToID = boundTo(func(id uuid.UUID) []byte { return id[:] })

// sealedColumns are all of them. A column that is left out cannot be read any more once the key is
// replaced: TestEverySealedColumnIsKnown and TestEverySealerIsKnown look for one. Values in settings
// are found by their shape (resealSettings).
var sealedColumns = []sealedColumn{
	{"variables", "value_enc", "id", "''", boundToID},
	{"deployments", "env_enc", "id", "''", boundToID},
	{"deployments", "vars_enc", "id", "''", boundTo(varsSnapshotAAD)},
	{"webhooks", "url_enc", "id", "''", boundToID},
	{"webhooks", "secret_enc", "id", "''", boundTo(func(id uuid.UUID) []byte { return append(id[:], 's') })},
	{"webhooks", "headers_enc", "id", "''", boundTo(headersAAD)},
	{"notification_channels", "config_enc", "id", "''", boundToID},
	{"device_notifications", "grant_enc", "device_id", "''", boundToID},
	{"bucket_instances", "secret_enc", "service_id", "environment_id::text", func(id uuid.UUID, rest string) ([]byte, error) {
		env, err := uuid.Parse(rest)
		return bucketAAD(id, env), err
	}},
	{"migrations", "token_enc", "id", "''", boundTo(tokenAAD)},
	{"users", "totp_secret_enc", "id", "''", boundTo(totpAAD)},
	{"users", "totp_pending_enc", "id", "''", boundTo(totpAAD)},
	{"git_connections", "token_enc", "id", "''", boundTo(gitTokenAAD)},
	{"git_hooks", "secret_enc", "connection_id", "repo", func(id uuid.UUID, repo string) ([]byte, error) { return gitHookAAD(id, repo), nil }},
	{"registry_credentials", "secret_enc", "id", "''", boundTo(registryAAD)},
	{"sign_in_providers", "client_secret", "id", "''", boundToID},
	{"plans", "sealed", "id", "''", boundToID},
	{"project_templates", "content_enc", "id", "''", boundTo(templateAAD)},
}

// settingSecretsRotated is written in the transaction that replaces the secrets. An attempt that was
// cut off reads in it whether the database has changed already.
const settingSecretsRotated = "secretsRotated"

type secretsRotated struct {
	Attempt   string    `json:"attempt"`
	At        time.Time `json:"at"`
	SignedOut bool      `json:"signedOut,omitempty"`
}

// SecretsRotation is one replacement of the secrets the database depends on.
type SecretsRotation struct {
	Attempt        string // the same when it is run again
	OldKey, NewKey *secretbox.Box
	DBPassword     string // the new one, of the role that connects
	SignOut        bool   // end every session, of browsers and of paired apps
}

// SecretsRotationResult says what was done.
type SecretsRotationResult struct {
	Before    bool // an earlier run of this attempt had changed the secrets
	Values    int  // values sealed anew
	SignedOut bool // by this run
	Sessions  int64
	Apps      int64
}

// UnchangedError ends a rotation that left the database as it was, for certain.
type UnchangedError struct{ error }

func (e UnchangedError) Unwrap() error { return e.error }

// ConnectForRotation opens the database with the first of the passwords it takes: after an
// interruption either may be the right one.
func ConnectForRotation(ctx context.Context, url string, passwords ...string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, errors.New("SERVERA_DATABASE_URL is not valid")
	}
	if len(passwords) == 0 {
		passwords = []string{cfg.Password}
	}
	for {
		for _, pw := range passwords {
			c := cfg.Copy()
			c.Password = pw
			var conn *pgx.Conn
			if conn, err = pgx.ConnectConfig(ctx, c); err == nil {
				return conn, nil
			}
		}
		if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && (pg.Code == "28P01" || pg.Code == "28000") {
			return nil, errors.New("the database does not take the password in .env")
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the database cannot be reached: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// CheckSecrets makes sure that the secrets can be replaced now, and changes nothing: this is the
// installation's home, nothing moves, and everything opens with the key. It says how many values are
// sealed.
func CheckSecrets(ctx context.Context, db *pgx.Conn, dataDir string, key *secretbox.Box) (values int, err error) {
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := mayRotate(ctx, tx, dataDir); err != nil {
			return err
		}
		values, err = reseal(ctx, tx, key, nil)
		return err
	})
	return values, err
}

func mayRotate(ctx context.Context, tx pgx.Tx, dataDir string) error {
	if r, there, err := home.Read[home.Retired](dataDir, home.RetiredFile); err != nil {
		return err
	} else if there {
		to := "another server"
		if r.To != "" {
			to = "the server " + r.To
		}
		return errors.New("Servera runs on " + to + " now, and this is an old copy: replace the secrets there")
	}
	_, waiting, err := home.Read[home.Waiting](dataDir, home.WaitingFile)
	if err != nil {
		return err
	}
	var m homeMoveRecord
	if _, err := settingIn(ctx, tx, settingHomeMove, &m); err != nil {
		return err
	}
	if waiting || m.State == homeMoveRunning {
		return errors.New("Servera is moving to another server: replace the secrets when it has moved")
	}
	return nil
}

// RotateSecrets replaces what depends on the secrets in the database, all of it or nothing. The control
// plane must be stopped: it would go on writing with the old key.
func RotateSecrets(ctx context.Context, db *pgx.Conn, dataDir string, r SecretsRotation) (SecretsRotationResult, error) {
	var res SecretsRotationResult
	if r.Attempt == "" || r.DBPassword == "" || r.OldKey == nil || r.NewKey == nil {
		return res, errors.New("a rotation needs its attempt, both keys and the new password")
	}
	hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// While this is held no control plane runs, whoever starts its container, and no other rotation.
	lock, err := home.Hold(hctx, dataDir)
	if err != nil {
		return res, fmt.Errorf("the control plane still runs: %w", err)
	}
	defer lock.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// A run that was cut off may still be ending in the database: this waits for it, so that what is
	// read next is the truth.
	if _, err := tx.Exec(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return res, err
	}
	var last secretsRotated
	if _, err := settingIn(ctx, tx, settingSecretsRotated, &last); err != nil {
		return res, err
	}
	if last.Attempt == r.Attempt {
		res.Before = true
		if !r.SignOut || last.SignedOut {
			return res, nil
		}
		// Asked for only when it was run again.
		if err := signOutEveryone(ctx, tx, &res); err != nil {
			return res, err
		}
		last.SignedOut = true
		if err := recordRotation(ctx, tx, last); err != nil {
			return res, err
		}
		return res, tx.Commit(ctx)
	}
	if err := r.in(ctx, tx, dataDir, &res); err != nil {
		return res, UnchangedError{err}
	}
	// Whether an answer that never came was a yes is read from the setting the next time.
	return res, tx.Commit(ctx)
}

func (r SecretsRotation) in(ctx context.Context, tx pgx.Tx, dataDir string, res *SecretsRotationResult) error {
	if err := mayRotate(ctx, tx, dataDir); err != nil {
		return err
	}
	n, err := reseal(ctx, tx, r.OldKey, r.NewKey)
	if err != nil {
		return err
	}
	if again, err := reseal(ctx, tx, r.NewKey, nil); err != nil {
		return fmt.Errorf("after sealing anew: %w", err)
	} else if again != n {
		return fmt.Errorf("%d values were sealed anew, and %d are there", n, again)
	}
	res.Values = n
	if r.SignOut {
		if err := signOutEveryone(ctx, tx, res); err != nil {
			return err
		}
	}
	if err := recordRotation(ctx, tx, secretsRotated{Attempt: r.Attempt, At: time.Now().UTC(), SignedOut: r.SignOut}); err != nil {
		return err
	}
	// The password in the same transaction: a control plane that starts with an .env the database does
	// not go with cannot connect, and so writes nothing.
	var alter string
	if err := tx.QueryRow(ctx, `SELECT format('ALTER ROLE %I PASSWORD %L', current_user, $1::text)`, r.DBPassword).Scan(&alter); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, alter); err != nil {
		return errors.New("the database password could not be changed") // the statement stays out of the message
	}
	return nil
}

func signOutEveryone(ctx context.Context, tx pgx.Tx, res *SecretsRotationResult) error {
	sessions, err := tx.Exec(ctx, `DELETE FROM sessions`)
	if err != nil {
		return err
	}
	apps, err := tx.Exec(ctx, `DELETE FROM api_tokens WHERE kind='device'`)
	if err != nil {
		return err
	}
	res.SignedOut, res.Sessions, res.Apps = true, sessions.RowsAffected(), apps.RowsAffected()
	return nil
}

func recordRotation(ctx context.Context, tx pgx.Tx, done secretsRotated) error {
	raw, _ := json.Marshal(done)
	if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`,
		settingSecretsRotated, raw); err != nil {
		return err
	}
	data, _ := json.Marshal(map[string]bool{"signedOut": done.SignedOut})
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (id,actor_kind,action,target_kind,data) VALUES ($1,'system','system.secrets','system',$2)`, ids.New(), data)
	return err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func settingIn(ctx context.Context, q rowQuerier, key string, v any) (bool, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

const resealRows = 500 // at a time

// reseal opens every sealed value with one key and seals it with another; without another it only
// looks. A value that does not open ends it, after all of them have been looked at.
func reseal(ctx context.Context, tx pgx.Tx, from, to *secretbox.Box) (int, error) {
	n, bad := 0, []string{}
	for _, c := range sealedColumns {
		if to != nil {
			if _, err := tx.Exec(ctx, "LOCK TABLE "+c.table+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
				return n, err
			}
		}
		if err := c.reseal(ctx, tx, from, to, &n, &bad); err != nil {
			return n, fmt.Errorf("%s.%s: %w", c.table, c.column, err)
		}
	}
	if err := resealSettings(ctx, tx, from, to, &n, &bad); err != nil {
		return n, fmt.Errorf("settings: %w", err)
	}
	if len(bad) > 0 {
		some := strings.Join(bad[:min(len(bad), 10)], ", ")
		if len(bad) > 10 {
			some += ", …"
		}
		return n, fmt.Errorf("%d of %d sealed values do not open with the key (%s)", len(bad), n, some)
	}
	return n, nil
}

func (c sealedColumn) reseal(ctx context.Context, tx pgx.Tx, from, to *secretbox.Box, n *int, bad *[]string) error {
	// Empty is what a plan leaves behind when it is applied.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DECLARE sealed_values NO SCROLL CURSOR FOR SELECT ctid::text, %s, %s, %s FROM %s WHERE length(%s) > 0`,
		c.id, c.rest, c.column, c.table, c.column)); err != nil {
		return err
	}
	type value struct {
		Row  string
		ID   uuid.UUID
		Rest string
		Enc  []byte
	}
	for {
		rows, err := tx.Query(ctx, fmt.Sprintf(`FETCH %d FROM sealed_values`, resealRows))
		if err != nil {
			return err
		}
		values, err := pgx.CollectRows(rows, pgx.RowToStructByPos[value])
		if err != nil {
			return err
		}
		if len(values) == 0 {
			_, err := tx.Exec(ctx, `CLOSE sealed_values`)
			return err
		}
		*n += len(values)
		var changes pgx.Batch
		for _, v := range values {
			aad, err := c.aad(v.ID, v.Rest)
			if err != nil {
				return err
			}
			plain, err := from.Open(v.Enc, aad)
			if err != nil {
				*bad = append(*bad, strings.TrimSpace(c.table+"."+c.column+" "+v.ID.String()+" "+v.Rest))
				continue
			}
			if to != nil {
				changes.Queue(fmt.Sprintf(`UPDATE %s SET %s=$2 WHERE ctid=$1::text::tid`, c.table, c.column), v.Row, to.Seal(plain, aad)).Exec(func(tag pgconn.CommandTag) error {
					if tag.RowsAffected() != 1 {
						return errors.New("a row changed meanwhile")
					}
					return nil
				})
			}
		}
		if changes.Len() > 0 {
			if err := tx.SendBatch(ctx, &changes).Close(); err != nil {
				return err
			}
		}
	}
}

// resealSettings goes through the settings of saveSealed, whatever their names, and the value a move
// seals for the new home to try.
func resealSettings(ctx context.Context, tx pgx.Tx, from, to *secretbox.Box, n *int, bad *[]string) error {
	rows, err := tx.Query(ctx, `SELECT key, value FROM settings WHERE key=$1 OR jsonb_typeof(value)='object' AND value ? 'sealed' ORDER BY key`, settingHomeProbe)
	if err != nil {
		return err
	}
	type setting struct {
		Key   string
		Value []byte
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[setting])
	if err != nil {
		return err
	}
	for _, st := range settings {
		var enc sealedSetting
		into := any(&enc)
		if st.Key == settingHomeProbe {
			into = &enc.Sealed
		}
		if err := json.Unmarshal(st.Value, into); err != nil {
			return fmt.Errorf("%s: %w", st.Key, err)
		}
		*n++
		plain, err := from.Open(enc.Sealed, []byte(st.Key))
		if err != nil {
			*bad = append(*bad, "settings "+st.Key)
			continue
		}
		if to == nil {
			continue
		}
		enc.Sealed = to.Seal(plain, []byte(st.Key))
		raw, err := json.Marshal(into)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, st.Key, raw); err != nil {
			return err
		}
	}
	return nil
}

// VerifySecrets makes sure that everything in the database of a running installation opens with the key.
// It says how many values are sealed.
func VerifySecrets(ctx context.Context, db *pgx.Conn, key *secretbox.Box) (n int, err error) {
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
		n, err = reseal(ctx, tx, key, nil)
		return err
	})
	return n, err
}

// StorageTakes asks the object storage, until ctx ends, whether it takes the token: it may be starting
// still.
func StorageTakes(ctx context.Context, url, token string) error {
	g := &garageClient{url: url, token: token, http: &http.Client{Timeout: 5 * time.Second}}
	var last error
	for {
		err := g.call(ctx, http.MethodGet, "/v2/GetClusterStatus", nil, nil, nil)
		if err == nil {
			return nil
		}
		if last == nil || ctx.Err() == nil { // that the time is up says nothing about the storage
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(time.Second):
		}
	}
}

// SecretsFromElsewhere names the credentials Servera keeps that others gave: only they can replace them.
func SecretsFromElsewhere(ctx context.Context, db *pgx.Conn) ([]string, error) {
	out := []string{}
	for _, k := range []struct{ what, there string }{
		{"the access to the storage that keeps your backups elsewhere", `SELECT 1 FROM settings WHERE key='` + settingBackupTarget + `'`},
		{"the email server's password", `SELECT 1 FROM settings WHERE key='` + settingSMTP + `'`},
		{"the Cloudflare token", `SELECT 1 FROM settings WHERE key='` + settingCloudflare + `'`},
		{"the Cloudflare Tunnel's own token, which is another one: a new tunnel has a new one. Stop Publishing… and Publish… again in Settings → Domains; if Servera was installed with --tunnel, delete the tunnel at Cloudflare, and Servera makes another", `SELECT 1 FROM settings WHERE key='` + settingTunnel + `'`},
		{"the GitHub App's private key", `SELECT 1 FROM settings WHERE key='` + settingGitHubApp + `'`},
		{"the tokens of Git servers", `SELECT 1 FROM git_connections`},
		{"the logins of image registries", `SELECT 1 FROM registry_credentials`},
		{"the client secrets of sign-in providers", `SELECT 1 FROM sign_in_providers WHERE length(client_secret) > 0`},
		{"the addresses and tokens notifications go to", `SELECT 1 FROM notification_channels`},
		{"the addresses, headers and signing secrets of webhooks", `SELECT 1 FROM webhooks`},
		{"the Railway tokens of moves that are not finished", `SELECT 1 FROM migrations WHERE token_enc IS NOT NULL`},
	} {
		var there bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (`+k.there+`)`).Scan(&there); err != nil {
			return nil, err
		}
		if there {
			out = append(out, k.what)
		}
	}
	return out, nil
}

// SecretsThatStay names the installation's own secrets that are there and were not replaced, with what
// that means. freeName is the name whose key the installation has, or empty.
func SecretsThatStay(ctx context.Context, db *pgx.Conn, freeName string) ([]string, error) {
	out := []string{}
	if freeName != "" {
		var st freeNameState
		if _, err := settingIn(ctx, db, freeNameSetting, &st); err != nil {
			return nil, err
		}
		if !st.Released {
			out = append(out, "the key of "+freeName+": whoever has it can point the name elsewhere and get a certificate for it. Moving to a domain of your own ends that (Settings → Domains)")
		}
	}
	for _, k := range []struct{ what, there string }{
		{"the secret that signs the automatic takeovers of databases: it is of use only inside your servers' private network", `SELECT 1 FROM settings WHERE key='` + settingTakeoverKey + `'`},
		{"the keys of two-step sign-in, of use only with the password: who has it turns it off and on again (Settings → You)", `SELECT 1 FROM users WHERE length(totp_secret_enc) > 0`},
	} {
		var there bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (`+k.there+`)`).Scan(&there); err != nil {
			return nil, err
		}
		if there {
			out = append(out, k.what)
		}
	}
	return out, nil
}

// OldCopies names the servers that still keep what a move left there, with the secrets of then.
func OldCopies(ctx context.Context, db *pgx.Conn) ([]string, error) {
	var h homeSetting
	if _, err := settingIn(ctx, db, settingHome, &h); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT name FROM nodes WHERE id = ANY($1) ORDER BY name`, h.Copies)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
