package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/words"
)

// SCIM 2.0 (RFC 7643, 7644; ADR 0073): an identity provider keeps Servera's accounts and groups in
// step with its directory. Each provider has its own bearer token; what it reaches is its own
// users and groups, and the accounts of its email domains. An administrator's account is never
// deactivated through SCIM: that stays a decision made in Servera.

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimGroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimPatchSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimTokenPrefix = "scim_"
)

type scimMeta struct {
	ResourceType string    `json:"resourceType"`
	Created      time.Time `json:"created"`
	LastModified time.Time `json:"lastModified"`
	Location     string    `json:"location"`
}

type scimName struct {
	Formatted  string `json:"formatted,omitempty"`
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

type scimEmail struct {
	Value   string `json:"value"`
	Primary bool   `json:"primary,omitempty"`
	Type    string `json:"type,omitempty"`
}

type scimUser struct {
	Schemas     []string    `json:"schemas"`
	ID          string      `json:"id"`
	ExternalID  string      `json:"externalId,omitempty"`
	UserName    string      `json:"userName"`
	DisplayName string      `json:"displayName,omitempty"`
	Name        *scimName   `json:"name,omitempty"`
	Emails      []scimEmail `json:"emails,omitempty"`
	Active      bool        `json:"active"`
	Meta        *scimMeta   `json:"meta,omitempty"`
}

type scimMember struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
}

type scimGroup struct {
	Schemas     []string     `json:"schemas"`
	ID          string       `json:"id"`
	ExternalID  string       `json:"externalId,omitempty"`
	DisplayName string       `json:"displayName"`
	Members     []scimMember `json:"members"`
	Meta        *scimMeta    `json:"meta,omitempty"`
}

type scimList struct {
	Schemas      []string `json:"schemas"`
	TotalResults int      `json:"totalResults"`
	StartIndex   int      `json:"startIndex"`
	ItemsPerPage int      `json:"itemsPerPage"`
	Resources    []any    `json:"Resources"`
}

type scimError struct {
	Schemas  []string `json:"schemas"`
	Status   string   `json:"status"`
	ScimType string   `json:"scimType,omitempty"`
	Detail   string   `json:"detail"`
}

type scimPatch struct {
	Schemas    []string `json:"schemas"`
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

func scimFail(w http.ResponseWriter, status int, scimType, detail string) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(scimError{Schemas: []string{scimErrorSchema}, Status: strconv.Itoa(status), ScimType: scimType, Detail: detail})
}

func scimWrite(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func scimRead(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// scimProvider is the provider a SCIM request is for, when its token is right.
func (s *Server) scimProvider(w http.ResponseWriter, r *http.Request) (SignInProvider, bool) {
	id, err := uuidParam(r, "providerID")
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if err != nil || !ok || !strings.HasPrefix(tok, scimTokenPrefix) {
		scimFail(w, http.StatusUnauthorized, "", "a SCIM token is needed")
		return SignInProvider{}, false
	}
	var hash []byte
	if err := s.store.db.QueryRow(r.Context(), `SELECT scim_token_hash FROM sign_in_providers WHERE id=$1 AND scim_token_hash IS NOT NULL`, id).Scan(&hash); err != nil {
		scimFail(w, http.StatusUnauthorized, "", "a SCIM token is needed")
		return SignInProvider{}, false
	}
	if subtle.ConstantTimeCompare(hashToken(tok), hash) != 1 {
		scimFail(w, http.StatusUnauthorized, "", "a SCIM token is needed")
		return SignInProvider{}, false
	}
	p, err := s.store.SignInProvider(r.Context(), id)
	if err != nil {
		scimFail(w, http.StatusUnauthorized, "", "a SCIM token is needed")
		return SignInProvider{}, false
	}
	return p, true
}

func (s *Server) scimBase(p SignInProvider) string {
	return s.publicURL() + "/api/v1/scim/v2/" + p.ID.String()
}

// ---- users ------------------------------------------------------------------------------------------

type scimAccount struct {
	id         uuid.UUID
	email      string
	name       string
	admin      bool
	disabled   bool
	externalID string
	created    time.Time
	updated    time.Time
}

const scimAccountCols = `u.id, u.email, u.name, u.admin, u.disabled_at IS NOT NULL, coalesce(su.external_id,''), u.created_at, u.updated_at`

func scanAccount(r pgx.Row) (scimAccount, error) {
	var a scimAccount
	err := r.Scan(&a.id, &a.email, &a.name, &a.admin, &a.disabled, &a.externalID, &a.created, &a.updated)
	return a, mapErr(err)
}

func (s *Server) scimUserOf(p SignInProvider, a scimAccount) scimUser {
	return scimUser{
		Schemas: []string{scimUserSchema}, ID: a.id.String(), ExternalID: a.externalID, UserName: a.email,
		DisplayName: a.name, Name: &scimName{Formatted: a.name}, Emails: []scimEmail{{Value: a.email, Primary: true, Type: "work"}},
		Active: !a.disabled,
		Meta:   &scimMeta{ResourceType: "User", Created: a.created, LastModified: a.updated, Location: s.scimBase(p) + "/Users/" + a.id.String()},
	}
}

// reaches reports whether the provider may manage an account: one of its own, or one with an
// address of its domains (any, when it names none).
func (p SignInProvider) reaches(email string) bool {
	if len(p.AllowedDomains) == 0 {
		return true
	}
	at := strings.LastIndexByte(email, '@')
	return at > 0 && slices.Contains(p.AllowedDomains, strings.ToLower(email[at+1:]))
}

func (s *Server) scimAccountByID(ctx context.Context, p SignInProvider, raw string) (scimAccount, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return scimAccount{}, ErrNotFound
	}
	a, err := scanAccount(s.store.db.QueryRow(ctx, `SELECT `+scimAccountCols+` FROM users u
		LEFT JOIN scim_users su ON su.user_id=u.id AND su.provider_id=$2 WHERE u.id=$1`, id, p.ID))
	if err != nil {
		return a, err
	}
	if !p.reaches(a.email) {
		return a, ErrNotFound
	}
	return a, nil
}

var scimFilterRe = regexp.MustCompile(`^\s*([A-Za-z.]+)\s+eq\s+"((?:[^"\\]|\\.)*)"\s*$`)

func (s *Server) scimListUsers(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	q := `SELECT ` + scimAccountCols + ` FROM users u LEFT JOIN scim_users su ON su.user_id=u.id AND su.provider_id=$1`
	args := []any{p.ID}
	if f := r.URL.Query().Get("filter"); f != "" {
		m := scimFilterRe.FindStringSubmatch(f)
		if m == nil {
			scimFail(w, http.StatusBadRequest, "invalidFilter", "only `attribute eq \"value\"` filters are supported")
			return
		}
		switch strings.ToLower(m[1]) {
		case "username", "emails.value", "emails":
			q += ` WHERE lower(u.email)=lower($2)`
		case "externalid":
			q += ` WHERE su.external_id=$2`
		case "id":
			if _, err := uuid.Parse(m[2]); err != nil {
				scimWrite(w, http.StatusOK, scimList{Schemas: []string{scimListSchema}, StartIndex: 1, Resources: []any{}})
				return
			}
			q += ` WHERE u.id=$2::uuid`
		default:
			scimFail(w, http.StatusBadRequest, "invalidFilter", "users are filtered by userName, externalId or id")
			return
		}
		args = append(args, strings.ReplaceAll(m[2], `\"`, `"`))
	} else {
		q += ` WHERE su.user_id IS NOT NULL` // without a filter, the provider's own
	}
	q += ` ORDER BY u.created_at`
	rows, err := s.store.db.Query(r.Context(), q, args...)
	if err != nil {
		scimFail(w, http.StatusInternalServerError, "", "listing failed")
		return
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (scimAccount, error) { return scanAccount(r) })
	if err != nil {
		scimFail(w, http.StatusInternalServerError, "", "listing failed")
		return
	}
	var out []any
	for _, a := range all {
		if p.reaches(a.email) {
			out = append(out, s.scimUserOf(p, a))
		}
	}
	scimWrite(w, http.StatusOK, scimPage(r, out))
}

// scimPage is one page of a list: startIndex counts from 1, count is at most 200.
func scimPage(r *http.Request, all []any) scimList {
	start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
	count, err := strconv.Atoi(r.URL.Query().Get("count"))
	if start < 1 {
		start = 1
	}
	if err != nil || count < 0 || count > 200 {
		count = 200
	}
	page := []any{}
	if start-1 < len(all) {
		page = all[start-1 : min(len(all), start-1+count)]
	}
	return scimList{Schemas: []string{scimListSchema}, TotalResults: len(all), StartIndex: start, ItemsPerPage: len(page), Resources: page}
}

func (s *Server) scimGetUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	a, err := s.scimAccountByID(r.Context(), p, chiParam(r, "scimUserID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such user")
		return
	}
	scimWrite(w, http.StatusOK, s.scimUserOf(p, a))
}

// scimInput is what a User resource sets.
type scimInput struct {
	email, name, externalID string
	active                  *bool
}

func scimInputOf(u scimUser) scimInput {
	in := scimInput{email: strings.TrimSpace(u.UserName), externalID: u.ExternalID, active: &u.Active}
	for _, e := range u.Emails {
		if e.Primary || in.email == "" || !strings.Contains(in.email, "@") {
			in.email = strings.TrimSpace(e.Value)
		}
	}
	in.name = strings.TrimSpace(u.DisplayName)
	if in.name == "" && u.Name != nil {
		in.name = strings.TrimSpace(firstNonEmpty(u.Name.Formatted, strings.TrimSpace(u.Name.GivenName+" "+u.Name.FamilyName)))
	}
	return in
}

func (s *Server) scimCreateUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	var u scimUser
	u.Active = true
	if err := scimRead(r, &u); err != nil {
		scimFail(w, http.StatusBadRequest, "invalidSyntax", "the body is not a User")
		return
	}
	in := scimInputOf(u)
	if !strings.Contains(in.email, "@") {
		scimFail(w, http.StatusBadRequest, "invalidValue", "userName or a primary email is the person's address")
		return
	}
	if !p.reaches(in.email) {
		scimFail(w, http.StatusForbidden, "", in.email+" is not of this provider's email domains")
		return
	}
	ctx := r.Context()
	// An existing account of the address is the provider's from now on; another is made.
	existing, err := s.store.UserByEmail(ctx, in.email)
	var uid uuid.UUID
	switch {
	case err == nil:
		uid = existing.ID
		var linked bool
		_ = s.store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_users WHERE provider_id=$1 AND user_id=$2)`, p.ID, uid).Scan(&linked)
		if linked {
			scimFail(w, http.StatusConflict, "uniqueness", in.email+" is already provisioned")
			return
		}
	case errors.Is(err, ErrNotFound):
		uid = ids.New()
		name := firstNonEmpty(in.name, in.email[:strings.IndexByte(in.email, '@')])
		if _, err := s.store.db.Exec(ctx, `INSERT INTO users (id,email,name,password_hash,admin,email_proven) VALUES ($1,$2,$3,'',false,true)`, uid, in.email, name); err != nil {
			scimFail(w, http.StatusInternalServerError, "", "the account could not be made")
			return
		}
		if p.JoinWorkspaceID != nil {
			_, _ = s.store.db.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) SELECT id,$2,$3 FROM workspaces
				WHERE id=$1 AND deleted_at IS NULL ON CONFLICT DO NOTHING`, *p.JoinWorkspaceID, uid, p.JoinRole)
		}
	default:
		scimFail(w, http.StatusInternalServerError, "", "the account could not be read")
		return
	}
	if _, err := s.store.db.Exec(ctx, `INSERT INTO scim_users (provider_id,user_id,external_id) VALUES ($1,$2,$3)
		ON CONFLICT (provider_id,user_id) DO UPDATE SET external_id=$3`, p.ID, uid, in.externalID); err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the account could not be linked")
		return
	}
	if in.active != nil && !*in.active {
		if err := s.scimSetActive(ctx, p, uid, false); err != nil {
			scimFail(w, http.StatusForbidden, "", err.Error())
			return
		}
	}
	s.store.Audit(ctx, nil, nil, "system", "scim.user.provision", "user", &uid, map[string]string{"provider": p.Name, "email": in.email})
	a, _ := s.scimAccountByID(ctx, p, uid.String())
	scimWrite(w, http.StatusCreated, s.scimUserOf(p, a))
}

// scimSetActive turns an account on or off. Off ends its sessions; its tokens stop working with it
// (ADR 0073). An administrator's account is left to Servera.
func (s *Server) scimSetActive(ctx context.Context, p SignInProvider, uid uuid.UUID, active bool) error {
	u, err := s.store.UserByID(ctx, uid)
	if err != nil {
		return err
	}
	if u.Admin && !active {
		return errors.New("an administrator of the installation is deactivated in Servera, not through SCIM")
	}
	if u.Disabled == !active {
		return nil
	}
	if active {
		_, err = s.store.db.Exec(ctx, `UPDATE users SET disabled_at=NULL, updated_at=now() WHERE id=$1`, uid)
	} else {
		_, err = s.store.db.Exec(ctx, `UPDATE users SET disabled_at=now(), updated_at=now() WHERE id=$1`, uid)
		if err == nil {
			err = s.store.deleteOtherSessions(ctx, uid, nil)
		}
	}
	action := "scim.user.activate"
	if !active {
		action = "scim.user.deactivate"
	}
	s.store.Audit(ctx, nil, nil, "system", action, "user", &uid, map[string]string{"provider": p.Name})
	return err
}

func (s *Server) scimReplaceUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	a, err := s.scimAccountByID(r.Context(), p, chiParam(r, "scimUserID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such user")
		return
	}
	var u scimUser
	u.Active = true
	if err := scimRead(r, &u); err != nil {
		scimFail(w, http.StatusBadRequest, "invalidSyntax", "the body is not a User")
		return
	}
	s.scimApply(w, r, p, a, scimInputOf(u))
}

func (s *Server) scimPatchUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	a, err := s.scimAccountByID(r.Context(), p, chiParam(r, "scimUserID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such user")
		return
	}
	var patch scimPatch
	if err := scimRead(r, &patch); err != nil {
		scimFail(w, http.StatusBadRequest, "invalidSyntax", "the body is not a PatchOp")
		return
	}
	in := scimInput{}
	set := func(path string, v json.RawMessage) {
		var str string
		var b bool
		switch strings.ToLower(path) {
		case "active":
			// Some providers send "False" as a string.
			if json.Unmarshal(v, &b) == nil {
				in.active = &b
			} else if json.Unmarshal(v, &str) == nil {
				b = strings.EqualFold(str, "true")
				in.active = &b
			}
		case "username":
			_ = json.Unmarshal(v, &in.email)
		case "displayname", "name.formatted":
			_ = json.Unmarshal(v, &in.name)
		case "externalid":
			_ = json.Unmarshal(v, &in.externalID)
		}
	}
	for _, op := range patch.Operations {
		if !strings.EqualFold(op.Op, "replace") && !strings.EqualFold(op.Op, "add") {
			continue
		}
		if op.Path != "" {
			set(op.Path, op.Value)
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(op.Value, &fields) == nil {
			for k, v := range fields {
				set(k, v)
			}
		}
	}
	s.scimApply(w, r, p, a, in)
}

// scimApply sets what a replace or patch changed: the name, the external id, whether the account
// is active. The address is the account's own, changed in Servera only.
func (s *Server) scimApply(w http.ResponseWriter, r *http.Request, p SignInProvider, a scimAccount, in scimInput) {
	ctx := r.Context()
	if in.name != "" && in.name != a.name {
		if _, err := s.store.db.Exec(ctx, `UPDATE users SET name=$2, updated_at=now() WHERE id=$1`, a.id, words.Cut(in.name, 100)); err != nil {
			scimFail(w, http.StatusInternalServerError, "", "the account could not be changed")
			return
		}
	}
	if _, err := s.store.db.Exec(ctx, `INSERT INTO scim_users (provider_id,user_id,external_id) VALUES ($1,$2,$3)
		ON CONFLICT (provider_id,user_id) DO UPDATE SET external_id=coalesce(nullif($3,''), scim_users.external_id)`, p.ID, a.id, in.externalID); err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the account could not be linked")
		return
	}
	if in.active != nil {
		if err := s.scimSetActive(ctx, p, a.id, *in.active); err != nil {
			scimFail(w, http.StatusForbidden, "", err.Error())
			return
		}
	}
	a, _ = s.scimAccountByID(ctx, p, a.id.String())
	scimWrite(w, http.StatusOK, s.scimUserOf(p, a))
}

// scimDeleteUser deactivates: who did what stays in the audit log (ADR 0073).
func (s *Server) scimDeleteUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	a, err := s.scimAccountByID(r.Context(), p, chiParam(r, "scimUserID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such user")
		return
	}
	if err := s.scimSetActive(r.Context(), p, a.id, false); err != nil {
		scimFail(w, http.StatusForbidden, "", err.Error())
		return
	}
	_, _ = s.store.db.Exec(r.Context(), `DELETE FROM scim_users WHERE provider_id=$1 AND user_id=$2`, p.ID, a.id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- groups -----------------------------------------------------------------------------------------

type scimGroupRow struct {
	id                    uuid.UUID
	name, externalID      string
	created, lastModified time.Time
}

func (s *Server) scimGroupOf(ctx context.Context, p SignInProvider, g scimGroupRow) scimGroup {
	out := scimGroup{Schemas: []string{scimGroupSchema}, ID: g.id.String(), ExternalID: g.externalID, DisplayName: g.name, Members: []scimMember{},
		Meta: &scimMeta{ResourceType: "Group", Created: g.created, LastModified: g.lastModified, Location: s.scimBase(p) + "/Groups/" + g.id.String()}}
	rows, err := s.store.db.Query(ctx, `SELECT u.id, u.email FROM scim_group_members m JOIN users u ON u.id=m.user_id WHERE m.group_id=$1 ORDER BY u.email`, g.id)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var m scimMember
			var id uuid.UUID
			if rows.Scan(&id, &m.Display) == nil {
				m.Value = id.String()
				out.Members = append(out.Members, m)
			}
		}
	}
	return out
}

const scimGroupCols = `id, display_name, external_id, created_at, updated_at`

func scanGroupRow(r pgx.Row) (scimGroupRow, error) {
	var g scimGroupRow
	err := r.Scan(&g.id, &g.name, &g.externalID, &g.created, &g.lastModified)
	return g, mapErr(err)
}

func (s *Server) scimGroupByID(ctx context.Context, p SignInProvider, raw string) (scimGroupRow, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return scimGroupRow{}, ErrNotFound
	}
	return scanGroupRow(s.store.db.QueryRow(ctx, `SELECT `+scimGroupCols+` FROM scim_groups WHERE id=$1 AND provider_id=$2`, id, p.ID))
}

func (s *Server) scimListGroups(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	q, args := `SELECT `+scimGroupCols+` FROM scim_groups WHERE provider_id=$1`, []any{p.ID}
	if f := r.URL.Query().Get("filter"); f != "" {
		m := scimFilterRe.FindStringSubmatch(f)
		if m == nil {
			scimFail(w, http.StatusBadRequest, "invalidFilter", "only `attribute eq \"value\"` filters are supported")
			return
		}
		switch strings.ToLower(m[1]) {
		case "displayname":
			q += ` AND display_name=$2`
		case "externalid":
			q += ` AND external_id=$2`
		default:
			scimFail(w, http.StatusBadRequest, "invalidFilter", "groups are filtered by displayName or externalId")
			return
		}
		args = append(args, strings.ReplaceAll(m[2], `\"`, `"`))
	}
	rows, err := s.store.db.Query(r.Context(), q+` ORDER BY display_name`, args...)
	if err != nil {
		scimFail(w, http.StatusInternalServerError, "", "listing failed")
		return
	}
	gs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (scimGroupRow, error) { return scanGroupRow(r) })
	if err != nil {
		scimFail(w, http.StatusInternalServerError, "", "listing failed")
		return
	}
	out := make([]any, 0, len(gs))
	excludeMembers := strings.Contains(r.URL.Query().Get("excludedAttributes"), "members")
	for _, g := range gs {
		sg := s.scimGroupOf(r.Context(), p, g)
		if excludeMembers {
			sg.Members = nil
		}
		out = append(out, sg)
	}
	scimWrite(w, http.StatusOK, scimPage(r, out))
}

func (s *Server) scimGetGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	g, err := s.scimGroupByID(r.Context(), p, chiParam(r, "scimGroupID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such group")
		return
	}
	scimWrite(w, http.StatusOK, s.scimGroupOf(r.Context(), p, g))
}

// memberIDs are the accounts of a members list that the provider reaches; others are refused.
func (s *Server) memberIDs(ctx context.Context, p SignInProvider, ms []scimMember) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, m := range ms {
		a, err := s.scimAccountByID(ctx, p, m.Value)
		if err != nil {
			return nil, fmt.Errorf("member %s is not a user of this provider", m.Value)
		}
		out = append(out, a.id)
	}
	return out, nil
}

func (s *Server) scimCreateGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	var g scimGroup
	if err := scimRead(r, &g); err != nil || strings.TrimSpace(g.DisplayName) == "" {
		scimFail(w, http.StatusBadRequest, "invalidValue", "a Group has a displayName")
		return
	}
	ctx := r.Context()
	members, err := s.memberIDs(ctx, p, g.Members)
	if err != nil {
		scimFail(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	id := ids.New()
	if _, err := s.store.db.Exec(ctx, `INSERT INTO scim_groups (id,provider_id,display_name,external_id) VALUES ($1,$2,$3,$4)`,
		id, p.ID, strings.TrimSpace(g.DisplayName), g.ExternalID); err != nil {
		if errors.Is(mapErr(err), ErrConflict) {
			scimFail(w, http.StatusConflict, "uniqueness", g.DisplayName+" exists")
			return
		}
		scimFail(w, http.StatusInternalServerError, "", "the group could not be made")
		return
	}
	if err := s.setGroupMembers(ctx, p, id, members, nil); err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the members could not be set")
		return
	}
	row, _ := s.scimGroupByID(ctx, p, id.String())
	scimWrite(w, http.StatusCreated, s.scimGroupOf(ctx, p, row))
}

// setGroupMembers adds and removes members (all of them replaced when set is not nil), then brings
// everyone affected in line with the provider's group mappings.
func (s *Server) setGroupMembers(ctx context.Context, p SignInProvider, group uuid.UUID, add, remove []uuid.UUID, set ...[]uuid.UUID) error {
	var affected []uuid.UUID
	err := s.store.tx(ctx, func(tx pgx.Tx) error {
		if len(set) > 0 {
			rows, err := tx.Query(ctx, `DELETE FROM scim_group_members WHERE group_id=$1 RETURNING user_id`, group)
			if err != nil {
				return err
			}
			old, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			affected = append(affected, old...)
			add = set[0]
		}
		for _, u := range add {
			if _, err := tx.Exec(ctx, `INSERT INTO scim_group_members (group_id,user_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, group, u); err != nil {
				return err
			}
		}
		for _, u := range remove {
			if _, err := tx.Exec(ctx, `DELETE FROM scim_group_members WHERE group_id=$1 AND user_id=$2`, group, u); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE scim_groups SET updated_at=now() WHERE id=$1`, group)
		return err
	})
	if err != nil {
		return err
	}
	affected = append(append(affected, add...), remove...)
	return s.syncSCIMGroups(ctx, p, affected)
}

// scimGroupNames are the groups a provider's SCIM has a person in.
func (s *Store) scimGroupNames(ctx context.Context, provider, user uuid.UUID) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT g.display_name FROM scim_group_members m JOIN scim_groups g ON g.id=m.group_id
		WHERE m.user_id=$1 AND g.provider_id=$2`, user, provider)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// syncSCIMGroups applies the provider's group mappings to people by their SCIM groups.
func (s *Server) syncSCIMGroups(ctx context.Context, p SignInProvider, users []uuid.UUID) error {
	if len(p.GroupMappings) == 0 {
		return nil
	}
	seen := map[uuid.UUID]bool{}
	for _, u := range users {
		if seen[u] {
			continue
		}
		seen[u] = true
		groups, err := s.store.scimGroupNames(ctx, p.ID, u)
		if err != nil {
			return err
		}
		if err := s.store.ApplyGroupMappings(ctx, p, u, groups); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) scimReplaceGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	cur, err := s.scimGroupByID(ctx, p, chiParam(r, "scimGroupID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such group")
		return
	}
	var g scimGroup
	if err := scimRead(r, &g); err != nil {
		scimFail(w, http.StatusBadRequest, "invalidSyntax", "the body is not a Group")
		return
	}
	members, err := s.memberIDs(ctx, p, g.Members)
	if err != nil {
		scimFail(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	if !s.scimRenameGroup(w, ctx, p, cur, g.DisplayName, g.ExternalID) {
		return
	}
	if members == nil {
		members = []uuid.UUID{}
	}
	if err := s.setGroupMembers(ctx, p, cur.id, nil, nil, members); err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the members could not be set")
		return
	}
	row, _ := s.scimGroupByID(ctx, p, cur.id.String())
	scimWrite(w, http.StatusOK, s.scimGroupOf(ctx, p, row))
}

// scimRenameGroup renames a group; its members' workspaces follow the new name.
func (s *Server) scimRenameGroup(w http.ResponseWriter, ctx context.Context, p SignInProvider, cur scimGroupRow, name, externalID string) bool {
	name = strings.TrimSpace(name)
	if (name == "" || name == cur.name) && externalID == "" {
		return true
	}
	if _, err := s.store.db.Exec(ctx, `UPDATE scim_groups SET display_name=coalesce(nullif($2,''),display_name),
		external_id=coalesce(nullif($3,''),external_id), updated_at=now() WHERE id=$1`, cur.id, name, externalID); err != nil {
		if errors.Is(mapErr(err), ErrConflict) {
			scimFail(w, http.StatusConflict, "uniqueness", name+" exists")
			return false
		}
		scimFail(w, http.StatusInternalServerError, "", "the group could not be changed")
		return false
	}
	if name != "" && name != cur.name {
		rows, err := s.store.db.Query(ctx, `SELECT user_id FROM scim_group_members WHERE group_id=$1`, cur.id)
		if err == nil {
			if members, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err == nil {
				_ = s.syncSCIMGroups(ctx, p, members)
			}
		}
	}
	return true
}

var scimMemberPathRe = regexp.MustCompile(`(?i)^members\[value eq "([^"]+)"\]$`)

func (s *Server) scimPatchGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	cur, err := s.scimGroupByID(ctx, p, chiParam(r, "scimGroupID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such group")
		return
	}
	var patch scimPatch
	if err := scimRead(r, &patch); err != nil {
		scimFail(w, http.StatusBadRequest, "invalidSyntax", "the body is not a PatchOp")
		return
	}
	for _, op := range patch.Operations {
		kind, path := strings.ToLower(op.Op), strings.TrimSpace(op.Path)
		var members []scimMember
		_ = json.Unmarshal(op.Value, &members)
		switch {
		case strings.EqualFold(path, "members") || (path == "" && kind == "add" && len(members) > 0):
			ids, err := s.memberIDs(ctx, p, members)
			if err != nil {
				scimFail(w, http.StatusBadRequest, "invalidValue", err.Error())
				return
			}
			switch kind {
			case "add":
				err = s.setGroupMembers(ctx, p, cur.id, ids, nil)
			case "remove":
				if len(members) == 0 { // remove all
					err = s.setGroupMembers(ctx, p, cur.id, nil, nil, []uuid.UUID{})
				} else {
					err = s.setGroupMembers(ctx, p, cur.id, nil, ids)
				}
			case "replace":
				if ids == nil {
					ids = []uuid.UUID{}
				}
				err = s.setGroupMembers(ctx, p, cur.id, nil, nil, ids)
			}
			if err != nil {
				scimFail(w, http.StatusInternalServerError, "", "the members could not be changed")
				return
			}
		case scimMemberPathRe.MatchString(path) && kind == "remove":
			id, err := uuid.Parse(scimMemberPathRe.FindStringSubmatch(path)[1])
			if err == nil {
				err = s.setGroupMembers(ctx, p, cur.id, nil, []uuid.UUID{id})
			}
			if err != nil {
				scimFail(w, http.StatusBadRequest, "invalidValue", "no such member")
				return
			}
		case strings.EqualFold(path, "displayName") || strings.EqualFold(path, "externalId") || path == "":
			var name, ext string
			if strings.EqualFold(path, "displayName") {
				_ = json.Unmarshal(op.Value, &name)
			} else if strings.EqualFold(path, "externalId") {
				_ = json.Unmarshal(op.Value, &ext)
			} else {
				var v struct {
					DisplayName string `json:"displayName"`
					ExternalID  string `json:"externalId"`
				}
				_ = json.Unmarshal(op.Value, &v)
				name, ext = v.DisplayName, v.ExternalID
			}
			if !s.scimRenameGroup(w, ctx, p, cur, name, ext) {
				return
			}
		}
	}
	row, _ := s.scimGroupByID(ctx, p, cur.id.String())
	scimWrite(w, http.StatusOK, s.scimGroupOf(ctx, p, row))
}

func (s *Server) scimDeleteGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	cur, err := s.scimGroupByID(ctx, p, chiParam(r, "scimGroupID"))
	if err != nil {
		scimFail(w, http.StatusNotFound, "", "no such group")
		return
	}
	rows, err := s.store.db.Query(ctx, `DELETE FROM scim_group_members WHERE group_id=$1 RETURNING user_id`, cur.id)
	if err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the group could not be deleted")
		return
	}
	members, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if _, err := s.store.db.Exec(ctx, `DELETE FROM scim_groups WHERE id=$1`, cur.id); err != nil {
		scimFail(w, http.StatusInternalServerError, "", "the group could not be deleted")
		return
	}
	_ = s.syncSCIMGroups(ctx, p, members)
	w.WriteHeader(http.StatusNoContent)
}

// ---- discovery ----------------------------------------------------------------------------------------

func (s *Server) scimServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.scimProvider(w, r); !ok {
		return
	}
	scimWrite(w, http.StatusOK, map[string]any{
		"schemas":        []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"patch":          map[string]bool{"supported": true},
		"bulk":           map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]any{"supported": true, "maxResults": 200},
		"changePassword": map[string]bool{"supported": false},
		"sort":           map[string]bool{"supported": false},
		"etag":           map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]any{{"type": "oauthbearertoken", "name": "Bearer token",
			"description": "The SCIM token made for this provider in Settings → People → Sign-In.", "primary": true}},
	})
}

func (s *Server) scimResourceTypes(w http.ResponseWriter, r *http.Request) {
	p, ok := s.scimProvider(w, r)
	if !ok {
		return
	}
	base := s.scimBase(p)
	scimWrite(w, http.StatusOK, scimList{Schemas: []string{scimListSchema}, TotalResults: 2, StartIndex: 1, ItemsPerPage: 2, Resources: []any{
		map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": "User", "name": "User",
			"endpoint": "/Users", "schema": scimUserSchema, "meta": map[string]string{"resourceType": "ResourceType", "location": base + "/ResourceTypes/User"}},
		map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": "Group", "name": "Group",
			"endpoint": "/Groups", "schema": scimGroupSchema, "meta": map[string]string{"resourceType": "ResourceType", "location": base + "/ResourceTypes/Group"}},
	}})
}

// ---- the token -------------------------------------------------------------------------------------------

type scimTokenResponse struct {
	Token string `json:"token" description:"Shown once: give it to the identity provider."`
	URL   string `json:"url" description:"The SCIM base URL to give the identity provider."`
}

// createSCIMToken makes the provider's SCIM token, replacing any it had.
func (s *Server) createSCIMToken(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "providerID")
	if err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.store.SignInProvider(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	tok, hash := newToken(scimTokenPrefix)
	if _, err := s.store.db.Exec(r.Context(), `UPDATE sign_in_providers SET scim_token_hash=$2 WHERE id=$1`, p.ID, hash); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "signin.scim.token", "settings", nil, map[string]string{"provider": p.Name})
	writeJSON(w, http.StatusCreated, scimTokenResponse{Token: tok, URL: s.scimBase(p)})
}

func (s *Server) deleteSCIMToken(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "providerID")
	if err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.store.SignInProvider(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.db.Exec(r.Context(), `UPDATE sign_in_providers SET scim_token_hash=NULL WHERE id=$1`, p.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "signin.scim.token.delete", "settings", nil, map[string]string{"provider": p.Name})
	w.WriteHeader(http.StatusNoContent)
}

type scimParams struct {
	ProviderID uuid.UUID `path:"providerID" json:"-"`
}

type scimUserParams struct {
	scimParams
	UserID string `path:"scimUserID" json:"-"`
}

type scimGroupParams struct {
	scimParams
	GroupID string `path:"scimGroupID" json:"-"`
}

type scimListParams struct {
	scimParams
	Filter     string `query:"filter" json:"-"`
	StartIndex int    `query:"startIndex" json:"-"`
	Count      int    `query:"count" json:"-"`
}

var scimRoutes = func() []route {
	const scimAuth = "Authenticated by the provider's SCIM token (Bearer), not by a Servera session or API token. "
	u, g := "/scim/v2/{providerID}/Users", "/scim/v2/{providerID}/Groups"
	return []route{
		{Method: http.MethodPost, Path: "/settings/sign-in/providers/{providerID}/scim-token", Access: accessInstanceAdmin, NoAsk: personOnly,
			Description: "Makes the provider's SCIM token, replacing any it had; shown once.",
			Request:     ssoProviderParams{}, Response: scimTokenResponse{}, Status: http.StatusCreated, Handler: (*Server).createSCIMToken},
		{Method: http.MethodDelete, Path: "/settings/sign-in/providers/{providerID}/scim-token", Access: accessInstanceAdmin, NoAsk: personOnly,
			Request: ssoProviderParams{}, Status: http.StatusNoContent, Handler: (*Server).deleteSCIMToken},
		{Method: http.MethodGet, Path: "/scim/v2/{providerID}/ServiceProviderConfig", Access: accessPublic, Description: scimAuth,
			Request: scimParams{}, Response: map[string]any{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimServiceProviderConfig},
		{Method: http.MethodGet, Path: "/scim/v2/{providerID}/ResourceTypes", Access: accessPublic, Description: scimAuth,
			Request: scimParams{}, Response: scimList{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimResourceTypes},
		{Method: http.MethodGet, Path: u, Access: accessPublic, Description: scimAuth + "Filters: userName, externalId or id eq \"…\".",
			Request: scimListParams{}, Response: scimList{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimListUsers},
		{Method: http.MethodPost, Path: u, Access: accessPublic, Description: scimAuth + "An existing account of the address is linked, not made again.",
			Request: scimParams{}, Response: scimUser{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			Status: http.StatusCreated, OptionalBody: true, Handler: (*Server).scimCreateUser},
		{Method: http.MethodGet, Path: u + "/{scimUserID}", Access: accessPublic, Description: scimAuth,
			Request: scimUserParams{}, Response: scimUser{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimGetUser},
		{Method: http.MethodPut, Path: u + "/{scimUserID}", Access: accessPublic, Description: scimAuth,
			Request: scimUserParams{}, Response: scimUser{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			OptionalBody: true, Handler: (*Server).scimReplaceUser},
		{Method: http.MethodPatch, Path: u + "/{scimUserID}", Access: accessPublic, Description: scimAuth + "active false deactivates the account.",
			Request: scimUserParams{}, Response: scimUser{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			OptionalBody: true, Handler: (*Server).scimPatchUser},
		{Method: http.MethodDelete, Path: u + "/{scimUserID}", Access: accessPublic, Description: scimAuth + "Deactivates the account; it is never deleted.",
			Request: scimUserParams{}, Status: http.StatusNoContent, Handler: (*Server).scimDeleteUser},
		{Method: http.MethodGet, Path: g, Access: accessPublic, Description: scimAuth + "Filters: displayName or externalId eq \"…\".",
			Request: scimListParams{}, Response: scimList{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimListGroups},
		{Method: http.MethodPost, Path: g, Access: accessPublic, Description: scimAuth,
			Request: scimParams{}, Response: scimGroup{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			Status: http.StatusCreated, OptionalBody: true, Handler: (*Server).scimCreateGroup},
		{Method: http.MethodGet, Path: g + "/{scimGroupID}", Access: accessPublic, Description: scimAuth,
			Request: scimGroupParams{}, Response: scimGroup{}, ResponseContentType: "application/scim+json", Handler: (*Server).scimGetGroup},
		{Method: http.MethodPut, Path: g + "/{scimGroupID}", Access: accessPublic, Description: scimAuth,
			Request: scimGroupParams{}, Response: scimGroup{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			OptionalBody: true, Handler: (*Server).scimReplaceGroup},
		{Method: http.MethodPatch, Path: g + "/{scimGroupID}", Access: accessPublic, Description: scimAuth,
			Request: scimGroupParams{}, Response: scimGroup{}, RequestContentType: "application/scim+json", ResponseContentType: "application/scim+json",
			OptionalBody: true, Handler: (*Server).scimPatchGroup},
		{Method: http.MethodDelete, Path: g + "/{scimGroupID}", Access: accessPublic, Description: scimAuth,
			Request: scimGroupParams{}, Status: http.StatusNoContent, Handler: (*Server).scimDeleteGroup},
	}
}()
