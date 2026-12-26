-- 007_second_review_fixes.sql:
-- 1. Alert deliveries become the durable queue: due_at is when a pending row may next be claimed
--    (it doubles as the claim lease), and email rows point at their subscription for the address.
-- 2. Repair forecasts that 006 assigned to a run created after the forecast was made.
-- 3. Extend items whose existing estimate_stale rule could never fire before the item expired, and shorten
--    365-day rules to 364.

ALTER TABLE dw_item_alert_deliveries
    ADD COLUMN IF NOT EXISTS due_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS subscription_id BIGINT REFERENCES dw_item_alert_subscriptions (id) ON DELETE CASCADE;

-- Rows stranded by an earlier restart are sent now if still timely, and closed otherwise.
UPDATE dw_item_alert_deliveries
SET outcome = 'failed', last_error_class = 'expired', updated_at = now()
WHERE outcome = 'pending' AND created_at < now() - INTERVAL '24 hours';

CREATE INDEX IF NOT EXISTS dw_item_alert_deliveries_due_idx
    ON dw_item_alert_deliveries (due_at, id)
    WHERE outcome = 'pending';

UPDATE dw_measurement_forecast_runs f
SET run_id = (
    SELECT r.id
    FROM dw_measurement_runs r
    WHERE r.project_id = f.project_id
    ORDER BY (r.created_at <= f.created_at) DESC,
             CASE WHEN r.created_at <= f.created_at THEN r.created_at END DESC,
             r.created_at ASC,
             r.id DESC
    LIMIT 1
)
FROM dw_measurement_runs assigned
WHERE assigned.id = f.run_id
  AND assigned.created_at > f.created_at;

-- 364 days is the longest wait that fits inside the 365-day maximum lifetime of an idle item.
UPDATE dw_item_alert_rules
SET stale_days = 364, updated_at = now()
WHERE rule_type = 'estimate_stale' AND stale_days > 364;

UPDATE dw_items i
SET idle_expiry_seconds = needed.seconds,
    expires_at = i.expires_at + (needed.seconds - i.idle_expiry_seconds) * INTERVAL '1 second'
FROM (
    SELECT item_id, (MAX(stale_days) + 1) * 86400 AS seconds
    FROM dw_item_alert_rules
    WHERE rule_type = 'estimate_stale' AND stale_days IS NOT NULL
    GROUP BY item_id
) needed
WHERE needed.item_id = i.id
  AND i.idle_expiry_seconds < needed.seconds;
