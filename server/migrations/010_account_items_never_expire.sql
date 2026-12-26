-- 010_account_items_never_expire.sql: Account-owned items stay until explicitly deleted;
-- anonymous items keep their idle expiry window.

ALTER TABLE dw_items
    ALTER COLUMN expires_at DROP NOT NULL;

UPDATE dw_items
SET expires_at = NULL
WHERE NULLIF(owner_principal_id, '') IS NOT NULL;

ALTER TABLE dw_items
    DROP CONSTRAINT IF EXISTS dw_items_expiry_ownership_check;

ALTER TABLE dw_items
    ADD CONSTRAINT dw_items_expiry_ownership_check
    CHECK (
        (NULLIF(owner_principal_id, '') IS NULL AND expires_at IS NOT NULL)
        OR (NULLIF(owner_principal_id, '') IS NOT NULL AND expires_at IS NULL)
    );

DROP INDEX IF EXISTS dw_items_expires_at_idx;

CREATE INDEX IF NOT EXISTS dw_items_expires_at_idx
    ON dw_items (expires_at)
    WHERE expires_at IS NOT NULL;
