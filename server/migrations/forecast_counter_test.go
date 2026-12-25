package migrations

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const forecastCounterMigration = "003_forecast_counter_contract.sql"

func TestSavedForecastsMoveToThePublishedShape(t *testing.T) {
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
	published := `{"rate": {"perDay": 1, "perHour": 1, "perMinute": 1, "perSecond": 1}, "detail": {"posteriorLines": [], "arrivalHistogram": {"bins": [], "neverCount": 0}}, "pooledRunCount": 3}`
	cases := map[string]struct{ saved, want string }{
		"flat": {
			saved: `{"warnings": [{"code": "no_false_eta", "severity": "", "message": "m"}], "counter": {"ratePerDay": 86400, "remainingWork": 5, "neverFraction": 0, "remainingDays": {}, "probabilityOnTime": 0.25, "completionInterval": {"lower": "2026-12-01T00:00:00Z", "upper": "2026-12-02T00:00:00Z"}, "arrivalHistogram": {"bins": [], "neverCount": 2}, "posteriorLines": [{"points": []}]}}`,
			want:  `{"warnings": [{"code": "no_false_eta", "severity": "warning", "message": "m"}], "counter": {"rate": {"perDay": 86400, "perHour": 3600, "perMinute": 60, "perSecond": 1}, "pooledRunCount": 1, "deadlineProbability": 0.25, "completionInterval": {"confidence": 0.9, "lower": "2026-12-01T00:00:00Z", "upper": "2026-12-02T00:00:00Z"}, "detail": {"arrivalHistogram": {"bins": [], "neverCount": 2}, "posteriorLines": [{"points": []}]}}}`,
		},
		"flat without optional parts": {
			saved: `{"counter": {"ratePerDay": 0, "arrivalHistogram": {"bins": [], "neverCount": 9}}}`,
			want:  `{"counter": {"rate": {"perDay": 0, "perHour": 0, "perMinute": 0, "perSecond": 0}, "pooledRunCount": 1, "detail": {"arrivalHistogram": {"bins": [], "neverCount": 9}, "posteriorLines": []}}}`,
		},
		"too little history": {saved: `{"counter": {"ratePerDay": 0, "remainingDays": {}}}`, want: `{}`},
		"already published":  {saved: `{"counter": ` + published + `}`, want: `{"counter": ` + published + `}`},
		"no counter":         {saved: `{"status": "ok"}`, want: `{"status": "ok"}`},
	}
	sql, err := fs.ReadFile(sqlFiles, forecastCounterMigration)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runUUID := insertSavedForecast(ctx, t, pool, tc.saved)
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				t.Fatalf("run migration: %v", err)
			}
			var same bool
			var got json.RawMessage
			if err := pool.QueryRow(ctx, `SELECT result_json = $2::jsonb, result_json FROM dw_measurement_forecast_runs WHERE uuid = $1`,
				runUUID, tc.want).Scan(&same, &got); err != nil {
				t.Fatalf("read forecast: %v", err)
			}
			if !same {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func insertSavedForecast(ctx context.Context, t *testing.T, pool *pgxpool.Pool, result string) string {
	t.Helper()
	runUUID, now := uuid.NewString(), time.Now().UTC()
	var itemID, projectID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO dw_items (uuid, kind, idle_expiry_seconds, created_at, updated_at, expires_at)
		VALUES ($1, 'measurement_project', 86400, $2, $2, $3) RETURNING id`,
		uuid.NewString(), now, now.Add(24*time.Hour)).Scan(&itemID); err != nil {
		t.Fatalf("insert item: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM dw_items WHERE id = $1`, itemID) })
	if err := pool.QueryRow(ctx, `
		INSERT INTO dw_measurement_projects (uuid, item_id, project_code, kind, name, created_at, updated_at)
		VALUES ($1, $2, 'saved', 'deadline_forecast', 'Saved', $3, $3) RETURNING id`,
		uuid.NewString(), itemID, now).Scan(&projectID); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO dw_measurement_forecast_runs (uuid, item_id, project_id, status, method, seed, sample_count, input_count, generated_at, result_json, created_at)
		VALUES ($1, $2, $3, 'ok', 'bayesian_linear_regression', 1, 100, 3, $4, $5::jsonb, $4)`,
		runUUID, itemID, projectID, now, result); err != nil {
		t.Fatalf("insert forecast: %v", err)
	}
	return runUUID
}
