package migrations

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMigration006ObservationUUIDScopedPerProject(t *testing.T) {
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
		t.Fatalf("apply: %v", err)
	}

	now := time.Now().UTC()
	makeProj := func(code string) (int64, int64, int64) {
		var itemID, projID, seriesID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO dw_items (uuid, kind, idle_expiry_seconds, created_at, updated_at, expires_at)
			VALUES ($1, 'measurement_project', 86400, $2, $2, $3) RETURNING id`,
			uuid.NewString(), now, now.Add(24*time.Hour)).Scan(&itemID); err != nil {
			t.Fatalf("insert item: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM dw_items WHERE id = $1`, itemID) })
		if err := pool.QueryRow(ctx, `
			INSERT INTO dw_measurement_projects (uuid, item_id, project_code, kind, name, start_value, started_at, created_at, updated_at)
			VALUES ($1, $2, $3, 'deadline_forecast', $3, 10, $4, $4, $4) RETURNING id`,
			uuid.NewString(), itemID, code, now).Scan(&projID); err != nil {
			t.Fatalf("insert project: %v", err)
		}
		if err := pool.QueryRow(ctx, `
			INSERT INTO dw_measurement_series (uuid, item_id, project_id, series_code, name, unit_slug, created_at)
			VALUES ($1, $2, $3, 'value', 'Value', 'unitless', $4) RETURNING id`,
			uuid.NewString(), itemID, projID, now).Scan(&seriesID); err != nil {
			t.Fatalf("insert series: %v", err)
		}
		return itemID, projID, seriesID
	}

	itemA, projA, seriesA := makeProj("p-a")
	itemB, projB, seriesB := makeProj("p-b")
	sharedObsUUID := uuid.NewString()

	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, observed_at, value, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, 1, $5)`,
		sharedObsUUID, itemA, projA, seriesA, now); err != nil {
		t.Fatalf("insert obs in project A: %v", err)
	}
	// Same observation UUID MUST succeed in a distinct project B!
	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, observed_at, value, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, 2, $5)`,
		sharedObsUUID, itemB, projB, seriesB, now); err != nil {
		t.Fatalf("insert same obs UUID in project B failed: %v", err)
	}
	// Duplicate observation UUID in the SAME project A MUST fail unique constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_measurement_observations (uuid, item_id, project_id, series_id, observed_at, value, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, 3, $5)`,
		sharedObsUUID, itemA, projA, seriesA, now); err == nil {
		t.Fatal("expected duplicate (project_id, uuid) in project A to fail")
	}
}
