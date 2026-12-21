-- 001_meeting_hud.sql: Meeting HUD schema for Done When server.

CREATE TABLE IF NOT EXISTS meeting_types (
    owner_kind   TEXT        NOT NULL CHECK (owner_kind IN ('account', 'link')),
    owner_id     TEXT        NOT NULL CHECK (owner_id <> ''),
    id           TEXT        NOT NULL CHECK (id <> ''),
    title        TEXT        NOT NULL,
    yaml_content TEXT        NOT NULL,
    content_hash TEXT        NOT NULL,
    version      INT         NOT NULL DEFAULT 1,
    created_at   TIMESTAMPTZ NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL,
    deleted_at   TIMESTAMPTZ,
    PRIMARY KEY (owner_kind, owner_id, id)
);

CREATE TABLE IF NOT EXISTS meeting_type_versions (
    owner_kind   TEXT        NOT NULL,
    owner_id     TEXT        NOT NULL,
    type_id      TEXT        NOT NULL,
    version      INT         NOT NULL,
    yaml_content TEXT        NOT NULL,
    content_hash TEXT        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (owner_kind, owner_id, type_id, version),
    FOREIGN KEY (owner_kind, owner_id, type_id)
        REFERENCES meeting_types (owner_kind, owner_id, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS meeting_runs (
    id                     TEXT        PRIMARY KEY,
    owner_kind             TEXT        NOT NULL CHECK (owner_kind IN ('account', 'link')),
    owner_id               TEXT        NOT NULL CHECK (owner_id <> ''),
    template_id            TEXT        NOT NULL,
    template_hash          TEXT        NOT NULL,
    resolved_template_yaml TEXT        NOT NULL,
    share_token_hash       TEXT        UNIQUE,
    started_at             TIMESTAMPTZ NOT NULL,
    duration_minutes       INT         NOT NULL CHECK (duration_minutes > 0),
    active_path            TEXT,
    completed_at           TIMESTAMPTZ,
    change_seq             BIGINT      NOT NULL DEFAULT 1,
    finish_summary         JSONB,
    created_at             TIMESTAMPTZ NOT NULL,
    updated_at             TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS meeting_runs_owner_started_idx
    ON meeting_runs (owner_kind, owner_id, started_at DESC);

CREATE INDEX IF NOT EXISTS meeting_runs_owner_template_idx
    ON meeting_runs (owner_kind, owner_id, template_id);

CREATE TABLE IF NOT EXISTS meeting_session_state (
    owner_kind    TEXT        NOT NULL CHECK (owner_kind IN ('account', 'link')),
    owner_id      TEXT        NOT NULL CHECK (owner_id <> ''),
    latest_run_id TEXT        REFERENCES meeting_runs (id) ON DELETE SET NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (owner_kind, owner_id)
);

CREATE TABLE IF NOT EXISTS meeting_timing_events (
    id         TEXT        PRIMARY KEY,
    run_id     TEXT        NOT NULL REFERENCES meeting_runs (id) ON DELETE CASCADE,
    seq        BIGINT      NOT NULL,
    path       TEXT        NOT NULL,
    event_type TEXT        NOT NULL CHECK (event_type IN ('activated', 'deactivated', 'completed', 'uncompleted')),
    timestamp  TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (run_id, seq)
);

CREATE INDEX IF NOT EXISTS meeting_timing_events_run_seq_idx
    ON meeting_timing_events (run_id, seq);

CREATE TABLE IF NOT EXISTS meeting_run_notes (
    id         TEXT        PRIMARY KEY,
    run_id     TEXT        NOT NULL REFERENCES meeting_runs (id) ON DELETE CASCADE,
    path       TEXT,
    kind       TEXT        NOT NULL CHECK (kind IN ('item', 'meeting', 'spin-off')),
    body       TEXT        NOT NULL DEFAULT '',
    revision   BIGINT      NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS meeting_run_notes_run_idx
    ON meeting_run_notes (run_id);

CREATE TABLE IF NOT EXISTS meeting_run_roll_calls (
    run_id     TEXT        PRIMARY KEY REFERENCES meeting_runs (id) ON DELETE CASCADE,
    data       JSONB       NOT NULL,
    revision   BIGINT      NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS meeting_run_ratings (
    run_id      TEXT        NOT NULL REFERENCES meeting_runs (id) ON DELETE CASCADE,
    path        TEXT        NOT NULL,
    participant TEXT        NOT NULL,
    score       INT         NOT NULL CHECK (score BETWEEN 1 AND 10),
    updated_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (run_id, path, participant)
);

CREATE INDEX IF NOT EXISTS meeting_run_ratings_run_idx
    ON meeting_run_ratings (run_id);
