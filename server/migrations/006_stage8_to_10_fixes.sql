-- 006_stage8_to_10_fixes.sql:
-- 1. F55/F57: Store explicit start_value and started_at on measurement projects and runs,
--    and scope measurement forecast runs to their measurement run_id.
-- 2. F58: Scope observation UUID uniqueness to (project_id, uuid) instead of globally across
--    all projects so one project reusing a UUID never silently drops rows in another.
-- 3. F61: Index forecast runs by (item_id, created_at DESC, id DESC) and (run_id, created_at DESC, id DESC).

ALTER TABLE dw_measurement_projects
    ADD COLUMN IF NOT EXISTS start_value DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS started_at  TIMESTAMPTZ;

ALTER TABLE dw_measurement_runs
    ADD COLUMN IF NOT EXISTS start_value DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS started_at  TIMESTAMPTZ;

ALTER TABLE dw_measurement_forecast_runs
    ADD COLUMN IF NOT EXISTS run_id BIGINT REFERENCES dw_measurement_runs (id) ON DELETE CASCADE;

UPDATE dw_measurement_forecast_runs f
SET run_id = (
    SELECT r.id
    FROM dw_measurement_runs r
    WHERE r.project_id = f.project_id
    ORDER BY r.created_at DESC, r.id DESC
    LIMIT 1
)
WHERE f.run_id IS NULL;

CREATE INDEX IF NOT EXISTS dw_measurement_forecast_runs_item_created_idx
    ON dw_measurement_forecast_runs (item_id, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS dw_measurement_forecast_runs_run_created_idx
    ON dw_measurement_forecast_runs (run_id, created_at DESC, id DESC)
    WHERE run_id IS NOT NULL;

DO $$
DECLARE
    rec RECORD;
    has_composite BOOLEAN;
BEGIN
    -- Drop any single-column UNIQUE constraint on dw_measurement_observations(uuid).
    FOR rec IN
        SELECT c.conname
        FROM pg_constraint c
        WHERE c.conrelid = 'dw_measurement_observations'::regclass
          AND c.contype = 'u'
          AND ARRAY(
              SELECT a.attname::text
              FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
              JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
              ORDER BY k.ord
          ) = ARRAY['uuid']
    LOOP
        EXECUTE format('ALTER TABLE dw_measurement_observations DROP CONSTRAINT %I', rec.conname);
    END LOOP;

    SELECT EXISTS (
        SELECT 1
        FROM pg_constraint c
        WHERE c.conrelid = 'dw_measurement_observations'::regclass
          AND c.contype = 'u'
          AND ARRAY(
              SELECT a.attname::text
              FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
              JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
              ORDER BY k.ord
          ) = ARRAY['project_id', 'uuid']
    ) INTO has_composite;

    IF NOT has_composite THEN
        ALTER TABLE dw_measurement_observations
            ADD CONSTRAINT dw_measurement_observations_project_uuid_key UNIQUE (project_id, uuid);
    END IF;
END $$;
