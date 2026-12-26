package migrations

import (
	"io/fs"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRunNotesCompositePKAndShareTokenMigrations(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := Apply(ctx, pool, time.Now().UTC()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	// Re-running raw DDL must be idempotent.
	for _, name := range []string{"004_run_notes_composite_pk.sql", "005_run_share_token.sql"} {
		body, err := fs.ReadFile(sqlFiles, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("re-run %s: %v", name, err)
		}
	}

	var pkCols []string
	if err := pool.QueryRow(ctx, `
		SELECT ARRAY(
			SELECT a.attname
			FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
			JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
			ORDER BY k.ord
		)
		FROM pg_constraint c
		WHERE c.conrelid = 'meeting_run_notes'::regclass
		  AND c.contype = 'p'`,
	).Scan(&pkCols); err != nil {
		t.Fatalf("query meeting_run_notes pk: %v", err)
	}
	wantCols := []string{"run_id", "id"}
	if !slices.Equal(pkCols, wantCols) {
		t.Fatalf("meeting_run_notes pk cols = %v, want %v", pkCols, wantCols)
	}

	var hasShareToken bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'meeting_runs' AND column_name = 'share_token'
		)`,
	).Scan(&hasShareToken); err != nil {
		t.Fatalf("query meeting_runs.share_token: %v", err)
	}
	if !hasShareToken {
		t.Fatalf("expected meeting_runs.share_token column to exist")
	}
}
