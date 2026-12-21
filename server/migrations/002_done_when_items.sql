-- 002_done_when_items.sql: Done When own-items schema (C1 + C2).
-- Every item-owned table cascades from dw_items(id) so idle expiry deletes
-- an item and all of its child rows in one statement.

CREATE TABLE IF NOT EXISTS dw_items (
    id                  BIGSERIAL   PRIMARY KEY,
    uuid                UUID        NOT NULL UNIQUE,
    kind                TEXT        NOT NULL CHECK (kind IN ('measurement_project', 'link_collection', 'plan', 'uncertainty_model')),
    owner_principal_id  TEXT,
    name                TEXT,
    revision            BIGINT      NOT NULL DEFAULT 1 CHECK (revision >= 1),
    idle_expiry_seconds INT         NOT NULL CHECK (idle_expiry_seconds BETWEEN 60 AND 31536000),
    created_at          TIMESTAMPTZ NOT NULL,
    updated_at          TIMESTAMPTZ NOT NULL,
    expires_at          TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_items_owner_updated_idx
    ON dw_items (owner_principal_id, updated_at DESC)
    WHERE owner_principal_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS dw_items_expires_at_idx
    ON dw_items (expires_at);

CREATE TABLE IF NOT EXISTS dw_item_links (
    id          BIGSERIAL   PRIMARY KEY,
    uuid        UUID        NOT NULL UNIQUE,
    item_id     BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    link_role   TEXT        NOT NULL CHECK (link_role IN ('owner', 'share')),
    token_hash  TEXT        NOT NULL UNIQUE,
    share_token TEXT,
    created_at  TIMESTAMPTZ NOT NULL,
    CHECK (link_role = 'share' OR share_token IS NULL)
);

CREATE INDEX IF NOT EXISTS dw_item_links_item_idx
    ON dw_item_links (item_id);

CREATE TABLE IF NOT EXISTS dw_link_collection_entries (
    id                 BIGSERIAL   PRIMARY KEY,
    uuid               UUID        NOT NULL UNIQUE,
    collection_item_id BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    link_id            BIGINT      NOT NULL REFERENCES dw_item_links (id) ON DELETE CASCADE,
    entry_order        INT         NOT NULL CHECK (entry_order >= 0),
    created_at         TIMESTAMPTZ NOT NULL,
    UNIQUE (collection_item_id, link_id)
);

CREATE INDEX IF NOT EXISTS dw_link_collection_entries_collection_idx
    ON dw_link_collection_entries (collection_item_id, entry_order ASC);

-- Measurement projects (counters and estimate-based projects)

CREATE TABLE IF NOT EXISTS dw_measurement_projects (
    id                   BIGSERIAL   PRIMARY KEY,
    uuid                 UUID        NOT NULL UNIQUE,
    item_id              BIGINT      NOT NULL UNIQUE REFERENCES dw_items (id) ON DELETE CASCADE,
    project_code         TEXT        NOT NULL,
    kind                 TEXT        NOT NULL CHECK (kind IN ('deadline_forecast', 'runway_forecast')),
    status               TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'completed', 'canceled')),
    name                 TEXT        NOT NULL,
    description          TEXT        NOT NULL DEFAULT '',
    definition_of_done   TEXT        NOT NULL DEFAULT '',
    delivery_target_date TIMESTAMPTZ,
    completed_at         TIMESTAMPTZ,
    series_root_uuid     UUID,
    run_similar          BOOLEAN     NOT NULL DEFAULT FALSE,
    forecast_method      TEXT        NOT NULL DEFAULT 'bayesian_linear_regression',
    created_at           TIMESTAMPTZ NOT NULL,
    updated_at           TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS dw_measurement_series (
    id                   BIGSERIAL   PRIMARY KEY,
    uuid                 UUID        NOT NULL UNIQUE,
    item_id              BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id           BIGINT      NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    series_code          TEXT        NOT NULL,
    name                 TEXT        NOT NULL,
    unit_slug            TEXT        NOT NULL,
    unit_label           TEXT,
    completion_direction TEXT        NOT NULL DEFAULT 'increase',
    source               TEXT        NOT NULL DEFAULT 'manual',
    created_at           TIMESTAMPTZ NOT NULL,
    UNIQUE (project_id, series_code)
);

CREATE INDEX IF NOT EXISTS dw_measurement_series_item_idx
    ON dw_measurement_series (item_id);

CREATE TABLE IF NOT EXISTS dw_measurement_runs (
    id           BIGSERIAL   PRIMARY KEY,
    uuid         UUID        NOT NULL UNIQUE,
    item_id      BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id   BIGINT      NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    project_code TEXT        NOT NULL,
    name         TEXT        NOT NULL,
    status       TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'completed', 'canceled')),
    target_date  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_measurement_runs_project_created_idx
    ON dw_measurement_runs (project_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS dw_measurement_observations (
    id              BIGSERIAL        PRIMARY KEY,
    uuid            UUID             NOT NULL UNIQUE,
    item_id         BIGINT           NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id      BIGINT           NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    series_id       BIGINT           NOT NULL REFERENCES dw_measurement_series (id) ON DELETE CASCADE,
    run_id          BIGINT           REFERENCES dw_measurement_runs (id) ON DELETE CASCADE,
    idempotency_key TEXT,
    observed_at     TIMESTAMPTZ      NOT NULL,
    value           DOUBLE PRECISION NOT NULL,
    created_at      TIMESTAMPTZ      NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS dw_measurement_observations_idemp_idx
    ON dw_measurement_observations (project_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;

CREATE INDEX IF NOT EXISTS dw_measurement_observations_project_time_idx
    ON dw_measurement_observations (project_id, observed_at ASC, id ASC);

CREATE INDEX IF NOT EXISTS dw_measurement_observations_run_time_idx
    ON dw_measurement_observations (run_id, observed_at ASC, id ASC)
    WHERE run_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS dw_measurement_targets (
    id           BIGSERIAL        PRIMARY KEY,
    uuid         UUID             NOT NULL UNIQUE,
    item_id      BIGINT           NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id   BIGINT           NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    target_code  TEXT             NOT NULL,
    name         TEXT             NOT NULL,
    target_value DOUBLE PRECISION NOT NULL,
    target_date  TIMESTAMPTZ,
    state        TEXT             NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'completed', 'canceled')),
    completed_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ      NOT NULL,
    updated_at   TIMESTAMPTZ      NOT NULL,
    UNIQUE (project_id, target_code)
);

CREATE TABLE IF NOT EXISTS dw_measurement_estimates (
    id           BIGSERIAL   PRIMARY KEY,
    uuid         UUID        NOT NULL UNIQUE,
    item_id      BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id   BIGINT      NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    estimated_at TIMESTAMPTZ NOT NULL,
    low_date     TIMESTAMPTZ NOT NULL,
    high_date    TIMESTAMPTZ NOT NULL,
    note         TEXT        NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL,
    CHECK (high_date >= low_date)
);

CREATE INDEX IF NOT EXISTS dw_measurement_estimates_project_time_idx
    ON dw_measurement_estimates (project_id, estimated_at ASC, id ASC);

CREATE TABLE IF NOT EXISTS dw_measurement_forecast_runs (
    id            BIGSERIAL   PRIMARY KEY,
    uuid          UUID        NOT NULL UNIQUE,
    item_id       BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    project_id    BIGINT      NOT NULL REFERENCES dw_measurement_projects (id) ON DELETE CASCADE,
    status        TEXT        NOT NULL,
    method        TEXT        NOT NULL,
    seed          BIGINT      NOT NULL,
    sample_count  INT         NOT NULL,
    input_count   INT         NOT NULL,
    forecast_from TIMESTAMPTZ,
    generated_at  TIMESTAMPTZ NOT NULL,
    result_json   JSONB       NOT NULL,
    story_json    JSONB,
    created_at    TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_measurement_forecast_runs_project_gen_idx
    ON dw_measurement_forecast_runs (project_id, generated_at DESC, id DESC);

-- Plans

CREATE TABLE IF NOT EXISTS dw_plans (
    id         BIGSERIAL   PRIMARY KEY,
    uuid       UUID        NOT NULL UNIQUE,
    item_id    BIGINT      NOT NULL UNIQUE REFERENCES dw_items (id) ON DELETE CASCADE,
    name       TEXT        NOT NULL DEFAULT '',
    revision   BIGINT      NOT NULL DEFAULT 1 CHECK (revision >= 1),
    deadline   TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS dw_plan_parts (
    id             BIGSERIAL   PRIMARY KEY,
    uuid           UUID        NOT NULL UNIQUE,
    item_id        BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    plan_id        BIGINT      NOT NULL REFERENCES dw_plans (id) ON DELETE CASCADE,
    part_item_uuid UUID        NOT NULL,
    part_link_id   BIGINT      REFERENCES dw_item_links (id) ON DELETE SET NULL,
    required       BOOLEAN     NOT NULL DEFAULT TRUE,
    part_order     INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL,
    UNIQUE (plan_id, part_item_uuid)
);

CREATE INDEX IF NOT EXISTS dw_plan_parts_item_idx
    ON dw_plan_parts (item_id);

CREATE TABLE IF NOT EXISTS dw_plan_dependencies (
    id                BIGSERIAL   PRIMARY KEY,
    uuid              UUID        NOT NULL UNIQUE,
    item_id           BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    plan_id           BIGINT      NOT NULL REFERENCES dw_plans (id) ON DELETE CASCADE,
    part_item_uuid    UUID        NOT NULL,
    prerequisite_uuid UUID        NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL,
    UNIQUE (plan_id, part_item_uuid, prerequisite_uuid)
);

CREATE INDEX IF NOT EXISTS dw_plan_dependencies_item_idx
    ON dw_plan_dependencies (item_id);

CREATE TABLE IF NOT EXISTS dw_plan_forecast_runs (
    id          BIGSERIAL   PRIMARY KEY,
    uuid        UUID        NOT NULL UNIQUE,
    item_id     BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    plan_id     BIGINT      NOT NULL REFERENCES dw_plans (id) ON DELETE CASCADE,
    revision    BIGINT      NOT NULL,
    as_of       TIMESTAMPTZ NOT NULL,
    result_json JSONB       NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_plan_forecast_runs_plan_rev_idx
    ON dw_plan_forecast_runs (plan_id, revision DESC, id DESC);

-- Uncertainty models

CREATE TABLE IF NOT EXISTS dw_uncertainty_models (
    id                  BIGSERIAL   PRIMARY KEY,
    uuid                UUID        NOT NULL UNIQUE,
    item_id             BIGINT      NOT NULL UNIQUE REFERENCES dw_items (id) ON DELETE CASCADE,
    name                TEXT        NOT NULL,
    description         TEXT        NOT NULL DEFAULT '',
    latest_version      INT         NOT NULL DEFAULT 0 CHECK (latest_version >= 0),
    queued_failure_json JSONB,
    created_at          TIMESTAMPTZ NOT NULL,
    updated_at          TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS dw_uncertainty_model_versions (
    id              BIGSERIAL   PRIMARY KEY,
    uuid            UUID        NOT NULL UNIQUE,
    item_id         BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    model_id        BIGINT      NOT NULL REFERENCES dw_uncertainty_models (id) ON DELETE CASCADE,
    version_number  INT         NOT NULL CHECK (version_number >= 1),
    note            TEXT        NOT NULL DEFAULT '',
    quantities_json JSONB       NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL,
    UNIQUE (model_id, version_number)
);

CREATE INDEX IF NOT EXISTS dw_uncertainty_model_versions_item_idx
    ON dw_uncertainty_model_versions (item_id);

CREATE TABLE IF NOT EXISTS dw_uncertainty_model_runs (
    id                       BIGSERIAL   PRIMARY KEY,
    uuid                     UUID        NOT NULL UNIQUE,
    item_id                  BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    model_id                 BIGINT      NOT NULL REFERENCES dw_uncertainty_models (id) ON DELETE CASCADE,
    version_number           INT         NOT NULL CHECK (version_number >= 1),
    trigger                  TEXT        NOT NULL DEFAULT 'request',
    source_forecast_run_uuid UUID,
    seed                     BIGINT      NOT NULL,
    sample_count             INT         NOT NULL,
    result_json              JSONB       NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_uncertainty_model_runs_model_created_idx
    ON dw_uncertainty_model_runs (model_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS dw_uncertainty_model_input_bindings (
    id                  BIGSERIAL   PRIMARY KEY,
    uuid                UUID        NOT NULL UNIQUE,
    item_id             BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    model_id            BIGINT      NOT NULL REFERENCES dw_uncertainty_models (id) ON DELETE CASCADE,
    version_id          BIGINT      NOT NULL REFERENCES dw_uncertainty_model_versions (id) ON DELETE CASCADE,
    quantity_name       TEXT        NOT NULL,
    source_kind         TEXT        NOT NULL,
    source_project_uuid UUID        NOT NULL,
    source_field        TEXT        NOT NULL,
    source_link_id      BIGINT      REFERENCES dw_item_links (id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL,
    UNIQUE (version_id, quantity_name)
);

CREATE INDEX IF NOT EXISTS dw_uncertainty_model_input_bindings_item_idx
    ON dw_uncertainty_model_input_bindings (item_id);

-- Alerts

CREATE TABLE IF NOT EXISTS dw_item_alert_rules (
    id            BIGSERIAL        PRIMARY KEY,
    uuid          UUID             NOT NULL UNIQUE,
    item_id       BIGINT           NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    rule_type     TEXT             NOT NULL CHECK (rule_type IN (
        'deadline_probability_below',
        'model_range_above',
        'target_reached',
        'estimate_stale',
        'forecast_moved_inside_target'
    )),
    threshold     DOUBLE PRECISION,
    model_output  TEXT,
    stale_days    INT,
    condition_met BOOLEAN          NOT NULL DEFAULT FALSE,
    crossings     INT              NOT NULL DEFAULT 0 CHECK (crossings >= 0),
    created_at    TIMESTAMPTZ      NOT NULL,
    updated_at    TIMESTAMPTZ      NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_item_alert_rules_item_idx
    ON dw_item_alert_rules (item_id);

CREATE TABLE IF NOT EXISTS dw_item_alert_webhooks (
    id             BIGSERIAL   PRIMARY KEY,
    uuid           UUID        NOT NULL UNIQUE,
    item_id        BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    kind           TEXT        NOT NULL CHECK (kind IN ('webhook', 'slack')),
    endpoint       TEXT        NOT NULL,
    signing_secret TEXT        NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_item_alert_webhooks_item_idx
    ON dw_item_alert_webhooks (item_id);

CREATE TABLE IF NOT EXISTS dw_item_alert_subscriptions (
    id           BIGSERIAL   PRIMARY KEY,
    uuid         UUID        NOT NULL UNIQUE,
    item_id      BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    principal_id TEXT        NOT NULL,
    email        TEXT        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL,
    UNIQUE (item_id, principal_id)
);

CREATE INDEX IF NOT EXISTS dw_item_alert_subscriptions_item_idx
    ON dw_item_alert_subscriptions (item_id);

CREATE TABLE IF NOT EXISTS dw_item_alert_deliveries (
    id               BIGSERIAL   PRIMARY KEY,
    uuid             UUID        NOT NULL UNIQUE,
    item_id          BIGINT      NOT NULL REFERENCES dw_items (id) ON DELETE CASCADE,
    rule_id          BIGINT      NOT NULL REFERENCES dw_item_alert_rules (id) ON DELETE CASCADE,
    rule_type        TEXT        NOT NULL,
    crossing         INT         NOT NULL CHECK (crossing >= 1),
    channel          TEXT        NOT NULL CHECK (channel IN ('webhook', 'slack', 'email')),
    webhook_id       BIGINT      REFERENCES dw_item_alert_webhooks (id) ON DELETE CASCADE,
    outcome          TEXT        NOT NULL CHECK (outcome IN ('pending', 'sent', 'failed')),
    attempts         INT         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error_class TEXT,
    last_status_code INT,
    created_at       TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS dw_item_alert_deliveries_item_created_idx
    ON dw_item_alert_deliveries (item_id, created_at DESC, id DESC);
