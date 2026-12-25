-- 003_forecast_counter_contract.sql: Done When's own engine saved counter
-- forecasts in a flat shape that no client reads. Rewrite those runs to the
-- published shape. Runs that already hold "detail" are left alone, and a run
-- without a histogram had too little history to have a counter result.

UPDATE dw_measurement_forecast_runs
SET result_json = result_json - 'counter'
WHERE jsonb_typeof(result_json -> 'counter') = 'object'
  AND NOT (result_json -> 'counter') ? 'detail'
  AND NOT (result_json -> 'counter') ? 'arrivalHistogram';

UPDATE dw_measurement_forecast_runs AS run
SET result_json = jsonb_set(run.result_json, '{counter}', jsonb_strip_nulls(jsonb_build_object(
    'completionInterval', CASE
        WHEN old.counter ? 'completionInterval'
        THEN (old.counter -> 'completionInterval') || '{"confidence": 0.9}'::jsonb
    END,
    'deadlineProbability', old.counter -> 'probabilityOnTime',
    'rate', jsonb_build_object(
        'perDay', old.per_day,
        'perHour', old.per_day / 24,
        'perMinute', old.per_day / 1440,
        'perSecond', old.per_day / 86400
    ),
    'pooledRunCount', 1,
    'detail', jsonb_build_object(
        'arrivalHistogram', old.counter -> 'arrivalHistogram',
        'posteriorLines', COALESCE(old.counter -> 'posteriorLines', '[]'::jsonb)
    )
)))
FROM (
    SELECT id,
           result_json -> 'counter' AS counter,
           COALESCE((result_json -> 'counter' ->> 'ratePerDay')::double precision, 0) AS per_day
    FROM dw_measurement_forecast_runs
    WHERE jsonb_typeof(result_json -> 'counter') = 'object'
      AND NOT (result_json -> 'counter') ? 'detail'
) AS old
WHERE run.id = old.id;

UPDATE dw_measurement_forecast_runs AS run
SET result_json = jsonb_set(run.result_json, '{warnings}', (
    SELECT jsonb_agg(
        CASE WHEN COALESCE(warning ->> 'severity', '') = ''
             THEN warning || '{"severity": "warning"}'::jsonb
             ELSE warning
        END ORDER BY position)
    FROM jsonb_array_elements(run.result_json -> 'warnings') WITH ORDINALITY AS list (warning, position)
))
WHERE jsonb_typeof(run.result_json -> 'warnings') = 'array'
  AND run.result_json -> 'warnings' @> '[{"severity": ""}]'::jsonb;
