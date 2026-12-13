package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tayfunerbilen/servera/internal/db"
	"github.com/tayfunerbilen/servera/internal/ids"
	"github.com/tayfunerbilen/servera/internal/secretbox"
)

// Give each test a database so Store methods can open their own transactions.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("SERVERA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set SERVERA_TEST_DATABASE_URL or run scripts/test-db.sh")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	admin, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })

	name := "servera_test_" + ids.New().String()
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context is canceled before cleanup. The pool closes before the drop.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP DATABASE "+ident); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})

	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(pool, box)
}

func TestStoreMigrations(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	// A second startup on the migrated database has no more work to do.
	if err := db.Migrate(t.Context(), store.db); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListNodes(t.Context()); err != nil {
		t.Fatal(err)
	}
}
