package server

import (
	"testing"
)

// ExpiredBackups reads every column a backup has: a scan that fails leaves every backup in place.
func TestExpiredBackupsFindsOldScheduledBackups(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	f := newDeletionFixture(t, store, StatusActive)
	ctx := t.Context()
	b, err := store.CreateBackup(ctx, f.service.ID, f.deployment.EnvironmentID, "logical", "schedule")
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	if err := store.FinishBackup(ctx, b.ID, "succeeded", "", "/backups/x", "abc", 10); err != nil {
		t.Fatalf("finish backup: %v", err)
	}
	if _, err := store.db.Exec(ctx, `UPDATE backups SET created_at = now() - interval '30 days' WHERE id=$1`, b.ID); err != nil {
		t.Fatal(err)
	}
	expired, err := store.ExpiredBackups(ctx)
	if err != nil {
		t.Fatalf("expired backups: %v", err)
	}
	if len(expired) != 1 || expired[0].ID != b.ID {
		t.Fatalf("expired backups = %v, want the 30-day-old scheduled one", expired)
	}
}
