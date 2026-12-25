-- 005_run_share_token.sql: Store recoverable read-only share_token alongside share_token_hash
-- so POST /api/v1/meeting-runs/{id}/share-link is idempotent and rotation is an explicit action.

ALTER TABLE meeting_runs
    ADD COLUMN IF NOT EXISTS share_token TEXT;
