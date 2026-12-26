package migrations

import (
	"io/fs"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/testdb"
)

const secondReviewMigration = "007_second_review_fixes.sql"

// The database is filled at version 006, the way production is, before 007 runs.
func TestMigration007RepairsPopulatedDatabase(t *testing.T) {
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
	preApplied := 0
	for _, name := range names {
		if name >= secondReviewMigration {
			continue
		}
		body, err := fs.ReadFile(sqlFiles, name)
		if err != nil {
			t.Fatal(err)
		}
		exec(name, string(body))
		exec("record "+name, `INSERT INTO schema_migrations (name, applied_at) VALUES ($1, now())`, name)
		preApplied++
	}

	day := func(n int) time.Time { return time.Date(2026, 6, n, 0, 0, 0, 0, time.UTC) }
	expires := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	// Item 1: two runs, one 14-day stale rule on a 7-day item. Item 2: a stale rule that already fits.
	// Item 3: a 365-day rule, which an idle item expires too soon to reach.
	exec("items", `
		INSERT INTO dw_items (id, uuid, kind, idle_expiry_seconds, created_at, updated_at, expires_at) VALUES
		(1, gen_random_uuid(), 'measurement_project', 7*86400, $1, $1, $2),
		(2, gen_random_uuid(), 'measurement_project', 30*86400, $1, $1, $2),
		(3, gen_random_uuid(), 'measurement_project', 365*86400, $1, $1, $2)`, day(1), expires)
	exec("project", `
		INSERT INTO dw_measurement_projects (id, uuid, item_id, project_code, kind, name, started_at, created_at, updated_at)
		VALUES (1, gen_random_uuid(), 1, 'p', 'deadline_forecast', 'p', $1, $1, $1)`, day(1))
	exec("runs", `
		INSERT INTO dw_measurement_runs (id, uuid, item_id, project_id, project_code, name, status, created_at, updated_at) VALUES
		(1, gen_random_uuid(), 1, 1, 'p', 'first', 'completed', $1, $1),
		(2, gen_random_uuid(), 1, 1, 'p', 'second', 'active', $2, $2)`, day(2), day(10))
	// 006 put every forecast on run 2.
	exec("forecasts", `
		INSERT INTO dw_measurement_forecast_runs (id, uuid, item_id, project_id, run_id, status, method, seed, sample_count, input_count, generated_at, result_json, created_at) VALUES
		(1, gen_random_uuid(), 1, 1, 2, 'ok', 'bayesian_rate', 1, 1, 1, $1, '{}', $1),
		(2, gen_random_uuid(), 1, 1, 2, 'ok', 'bayesian_rate', 1, 1, 1, $2, '{}', $2),
		(3, gen_random_uuid(), 1, 1, 2, 'ok', 'bayesian_rate', 1, 1, 1, $3, '{}', $3)`, day(1), day(5), day(12))
	exec("rules", `
		INSERT INTO dw_item_alert_rules (id, uuid, item_id, rule_type, stale_days, created_at, updated_at) VALUES
		(1, gen_random_uuid(), 1, 'estimate_stale', 14, $1, $1),
		(2, gen_random_uuid(), 2, 'estimate_stale', 14, $1, $1),
		(3, gen_random_uuid(), 3, 'estimate_stale', 365, $1, $1)`, day(1))
	exec("deliveries", `
		INSERT INTO dw_item_alert_deliveries (id, uuid, item_id, rule_id, rule_type, crossing, channel, outcome, created_at, updated_at) VALUES
		(1, gen_random_uuid(), 1, 1, 'estimate_stale', 1, 'webhook', 'pending', now() - interval '3 days', now()),
		(2, gen_random_uuid(), 1, 1, 'estimate_stale', 2, 'webhook', 'pending', now() - interval '1 hour', now()),
		(3, gen_random_uuid(), 1, 1, 'estimate_stale', 3, 'webhook', 'sent', now() - interval '3 days', now())`)

	applied, err := Apply(ctx, pool, time.Now().UTC())
	if err != nil {
		t.Fatalf("apply 007: %v", err)
	}
	wantApplied := len(names) - preApplied
	if applied != wantApplied {
		t.Fatalf("applied %d migrations, want %d (007 and later)", applied, wantApplied)
	}

	for id, want := range map[int64]int64{1: 1, 2: 1, 3: 2} {
		var got int64
		if err := pool.QueryRow(ctx, `SELECT run_id FROM dw_measurement_forecast_runs WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("forecast %d run_id = %d, want %d", id, got, want)
		}
	}
	for id, want := range map[int64]struct {
		seconds int
		expires time.Time
	}{1: {15 * 86400, expires.Add(8 * 24 * time.Hour)}, 2: {30 * 86400, expires}, 3: {365 * 86400, expires}} {
		var seconds int
		var expiresAt time.Time
		if err := pool.QueryRow(ctx, `SELECT idle_expiry_seconds, expires_at FROM dw_items WHERE id = $1`, id).Scan(&seconds, &expiresAt); err != nil {
			t.Fatal(err)
		}
		if seconds != want.seconds || !expiresAt.Equal(want.expires) {
			t.Errorf("item %d expiry = %d s at %s, want %d s at %s", id, seconds, expiresAt, want.seconds, want.expires)
		}
	}
	var staleDays int
	if err := pool.QueryRow(ctx, `SELECT stale_days FROM dw_item_alert_rules WHERE id = 3`).Scan(&staleDays); err != nil || staleDays != 364 {
		t.Errorf("365-day rule = %d days, %v; want 364", staleDays, err)
	}
	for id, want := range map[int64]string{1: "failed/expired", 2: "pending/", 3: "sent/"} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT outcome || '/' || COALESCE(last_error_class, '') FROM dw_item_alert_deliveries WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("delivery %d = %s, want %s", id, got, want)
		}
	}
}
