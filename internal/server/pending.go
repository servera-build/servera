package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// variablesFingerprint hashes what a service's variables are made of: its own variables and
// the environment's shared ones, by key and raw value. Two equal fingerprints mean a deploy
// would see the same variables, so editing a value and putting it back counts as no change.
func variablesFingerprint(vars []Variable, serviceID uuid.UUID) string {
	lines := make([]string, 0, len(vars))
	for _, v := range vars {
		switch {
		case v.ServiceID == nil:
			lines = append(lines, "shared\x00"+v.Key+"\x00"+v.Value)
		case *v.ServiceID == serviceID:
			lines = append(lines, "own\x00"+v.Key+"\x00"+v.Value)
		}
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\x01")))
	return hex.EncodeToString(sum[:])
}

// variablesChangedSince says whether a service's variables differ from those its deployment
// was built with. Deployments made before fingerprints were kept fall back to timestamps,
// which miss deletions but catch edits.
func variablesChangedSince(vars []Variable, serviceID uuid.UUID, depHash string, depCreated time.Time) bool {
	if depHash != "" {
		return variablesFingerprint(vars, serviceID) != depHash
	}
	for _, v := range vars {
		if (v.ServiceID == nil || *v.ServiceID == serviceID) && v.UpdatedAt.After(depCreated) {
			return true
		}
	}
	return false
}

// snapshotOf returns the raw variables a deploy of the service sees.
func snapshotOf(vars []Variable, serviceID uuid.UUID) VariablesSnapshot {
	snap := VariablesSnapshot{Own: map[string]string{}, Shared: map[string]string{}}
	for _, v := range vars {
		switch {
		case v.ServiceID == nil:
			snap.Shared[v.Key] = v.Value
		case *v.ServiceID == serviceID:
			snap.Own[v.Key] = v.Value
		}
	}
	return snap
}

// recordVariables keeps the fingerprint and the raw snapshot of the variables a deployment is
// built with.
func (s *Server) recordVariables(ctx context.Context, dep Deployment) error {
	vars, err := s.store.ListVariables(ctx, dep.EnvironmentID, nil, true)
	if err != nil {
		return err
	}
	return s.store.SetDeploymentVariables(ctx, dep.ID, variablesFingerprint(vars, dep.ServiceID), snapshotOf(vars, dep.ServiceID))
}

// VariableChange is one difference between a deployment's variables and the current ones.
// Values are never returned.
type VariableChange struct {
	Key    string `json:"key"`
	Change string `json:"change" enum:"added,edited,removed"`
}

// diffVariables lists how `now` differs from `then`, by key.
func diffVariables(then, now map[string]string) []VariableChange {
	out := []VariableChange{}
	for k, v := range now {
		old, ok := then[k]
		switch {
		case !ok:
			out = append(out, VariableChange{k, "added"})
		case old != v:
			out = append(out, VariableChange{k, "edited"})
		}
	}
	for k := range then {
		if _, ok := now[k]; !ok {
			out = append(out, VariableChange{k, "removed"})
		}
	}
	slices.SortFunc(out, func(a, b VariableChange) int { return strings.Compare(a.Key, b.Key) })
	return out
}
