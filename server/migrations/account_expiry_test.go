package migrations

import (
	"io/fs"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/testdb"
)

const accountExpiryMigration = "010_account_items_never_expire.sql"

func TestMigration010ClearsAccountItemExpiry(t *testing.T) {
	ctx := t.Context()
	pool := testdb.NewSchemaPool(t)
	names, err := listMigrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("schema_migrations", createMigrationsTableSQL)
	for _, name := range names {
		if name >= accountExpiryMigration {
			continue
		}
		body, err := fs.ReadFile(sqlFiles, name)
		if err != nil {
			t.Fatal(err)
		}
		exec(name, string(body))
		exec("record "+name, `INSERT INTO schema_migrations (name, applied_at) VALUES ($1, now())`, name)
	}

	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	expires := now.Add(7 * 24 * time.Hour)
	exec("seed items", `
		INSERT INTO dw_items (id, uuid, kind, owner_principal_id, idle_expiry_seconds, created_at, updated_at, expires_at) VALUES
		(1, gen_random_uuid(), 'measurement_project', 'acct-1', 7*86400, $1, $1, $2),
		(2, gen_random_uuid(), 'measurement_project', NULL, 7*86400, $1, $1, $2)`, now, expires)

	if _, err := Apply(ctx, pool, now); err != nil {
		t.Fatalf("apply 010: %v", err)
	}

	var acctExpires *time.Time
	if err := pool.QueryRow(ctx, `SELECT expires_at FROM dw_items WHERE id = 1`).Scan(&acctExpires); err != nil {
		t.Fatal(err)
	}
	if acctExpires != nil {
		t.Fatalf("account item expires_at = %v, want NULL", acctExpires)
	}

	var anonExpires *time.Time
	if err := pool.QueryRow(ctx, `SELECT expires_at FROM dw_items WHERE id = 2`).Scan(&anonExpires); err != nil {
		t.Fatal(err)
	}
	if anonExpires == nil || !anonExpires.Equal(expires) {
		t.Fatalf("anonymous item expires_at = %v, want %v", anonExpires, expires)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_items (uuid, kind, owner_principal_id, idle_expiry_seconds, created_at, updated_at, expires_at)
		VALUES (gen_random_uuid(), 'measurement_project', NULL, 7*86400, $1, $1, NULL)`, now); err == nil {
		t.Fatal("expected CHECK constraint to reject anonymous item with NULL expires_at")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_items (uuid, kind, owner_principal_id, idle_expiry_seconds, created_at, updated_at, expires_at)
		VALUES (gen_random_uuid(), 'measurement_project', 'acct-2', 7*86400, $1, $1, $2)`, now, expires); err == nil {
		t.Fatal("expected CHECK constraint to reject account item with non-NULL expires_at")
	}
}
