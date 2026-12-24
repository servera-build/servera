package server

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// GroupMapping gives the people of a provider's group a workspace, with a role (ADR 0073).
type GroupMapping struct {
	Group       string    `json:"group" description:"The group's name or id, as the provider sends it."`
	WorkspaceID uuid.UUID `json:"workspaceId"`
	Role        string    `json:"role" enum:"viewer,member,admin"`
}

func (p SignInProvider) groupsClaim() string {
	if c := strings.TrimSpace(p.GroupsClaim); c != "" {
		return c
	}
	return "groups"
}

// mappedRoles is the workspace each of the groups gives, with the highest role among them.
func (p SignInProvider) mappedRoles(groups []string) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	for _, m := range p.GroupMappings {
		if !slices.ContainsFunc(groups, func(g string) bool { return strings.EqualFold(strings.TrimSpace(g), m.Group) }) {
			continue
		}
		if roleRank[m.Role] > roleRank[out[m.WorkspaceID]] {
			out[m.WorkspaceID] = m.Role
		}
	}
	return out
}

// claimGroups reads a groups claim: a list of names, or one name.
func claimGroups(v any) []string {
	switch g := v.(type) {
	case []any:
		out := make([]string, 0, len(g))
		for _, x := range g {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if g != "" {
			return []string{g}
		}
	}
	return nil
}

// validMappings checks an administrator's mappings: each names a group, a live workspace and a
// role a provider may give.
func (s *Store) validMappings(ctx context.Context, ms []GroupMapping) error {
	for _, m := range ms {
		if strings.TrimSpace(m.Group) == "" {
			return validationError{errors.New("each group mapping names a group")}
		}
		if m.Role != "viewer" && m.Role != "member" && m.Role != "admin" {
			return validationError{errors.New("a group gives the role viewer, member or admin")}
		}
		var ok bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE id=$1 AND deleted_at IS NULL)`, m.WorkspaceID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return validationError{errors.New("a group mapping names a workspace that does not exist")}
		}
	}
	return nil
}

// ApplyGroupMappings makes a person's memberships of the provider's mapped workspaces follow their
// groups.
func (s *Store) ApplyGroupMappings(ctx context.Context, p SignInProvider, userID uuid.UUID, groups []string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return applyGroupMappings(ctx, tx, p, userID, groups) })
}

// applyGroupMappings gives each workspace the groups give, with its role, and leaves those the
// provider gave before and no group gives now. A membership made by hand or by an invitation is
// never the provider's: it is left as it is, whatever the groups say. An account whose address nobody
// proved gets none until its owner signs in with the provider: somebody else may have made it.
func applyGroupMappings(ctx context.Context, tx pgx.Tx, p SignInProvider, userID uuid.UUID, groups []string) error {
	if len(p.GroupMappings) == 0 {
		return nil
	}
	want := p.mappedRoles(groups)
	var proven bool
	if err := tx.QueryRow(ctx, `SELECT email_proven OR admin OR password_hash='' FROM users WHERE id=$1`, userID).Scan(&proven); err != nil {
		return err
	}
	if !proven {
		clear(want)
	}
	keep := make([]uuid.UUID, 0, len(want))
	for ws, role := range want {
		keep = append(keep, ws)
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role,managed_by)
			SELECT id, $2, $3, $4 FROM workspaces WHERE id=$1 AND deleted_at IS NULL
			ON CONFLICT (workspace_id,user_id) DO UPDATE SET role=excluded.role WHERE workspace_members.managed_by=$4`,
			ws, userID, role, p.ID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM workspace_members WHERE user_id=$1 AND managed_by=$2 AND NOT (workspace_id = ANY($3))`,
		userID, p.ID, keep)
	return err
}
