-- 008_alert_delivery_recovery.sql: Let the maintenance job send alert deliveries that a stopped process left pending.
-- An email delivery now names its subscription, because the recipient is not stored on the delivery.
-- Older rows and rows from the previous release keep NULL and are closed as failed instead of guessed.

ALTER TABLE dw_item_alert_deliveries
    ADD COLUMN IF NOT EXISTS subscription_id BIGINT REFERENCES dw_item_alert_subscriptions (id) ON DELETE CASCADE;

CREATE INDEX IF NOT EXISTS dw_item_alert_deliveries_pending_idx
    ON dw_item_alert_deliveries (updated_at) WHERE outcome = 'pending';
