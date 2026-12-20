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
	// A newer one, so the old one is not the newest successful backup, which always stays.
	recent, err := store.CreateBackup(ctx, f.service.ID, f.deployment.EnvironmentID, "logical", "schedule")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishBackup(ctx, recent.ID, "succeeded", "", "/backups/y", "def", 10); err != nil {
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

// The newest successful backup stays however old it is: backups that have failed for longer than the
// retention must not leave a service with none.
func TestExpiredBackupsKeepTheNewestSuccessfulOne(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	f := newDeletionFixture(t, store, StatusActive)
	ctx := t.Context()
	backup := func(status string, daysAgo int) Backup {
		t.Helper()
		b, err := store.CreateBackup(ctx, f.service.ID, f.deployment.EnvironmentID, "logical", "schedule")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.FinishBackup(ctx, b.ID, status, "", "/backups/x", "abc", 10); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(ctx, `UPDATE backups SET created_at = now() - make_interval(days => $2) WHERE id=$1`, b.ID, daysAgo); err != nil {
			t.Fatal(err)
		}
		return b
	}
	older := backup("succeeded", 40)
	newest := backup("succeeded", 30)
	failed := backup("failed", 20)
	expired, err := store.ExpiredBackups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, b := range expired {
		ids[b.ID.String()] = true
	}
	if !ids[older.ID.String()] || !ids[failed.ID.String()] || ids[newest.ID.String()] || len(ids) != 2 {
		t.Errorf("expired %v: want the 40-day-old success and the failure, not the newest success (30 days)", expired)
	}
}
