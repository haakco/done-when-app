//! Local SQLite cache and durable FIFO outbox for offline-first Done When clients.

use std::collections::HashSet;
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use chrono::{DateTime, SecondsFormat, Utc};
use rusqlite::{Connection, OptionalExtension, Params, Transaction, TransactionBehavior, params};
use serde::{Deserialize, Serialize};

use crate::dto::{
    FinishSummary, MeetingRun, MeetingType, MeetingTypeSummary, RollCallData, RunNote, RunRating,
    RunRollCall, TimingEvent,
};
use crate::error::{ClientError, ClientResult};
use crate::session::ANONYMOUS_OWNER_KEY;

const SCHEMA_SQL: &str = r#"
CREATE TABLE IF NOT EXISTS local_meeting_types (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    yaml_content TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    version INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    deleted_at TEXT
);

CREATE TABLE IF NOT EXISTS local_meeting_runs (
    id TEXT PRIMARY KEY,
    template_id TEXT NOT NULL,
    template_hash TEXT NOT NULL,
    resolved_template_yaml TEXT NOT NULL,
    started_at TEXT NOT NULL,
    duration_minutes INTEGER NOT NULL,
    active_path TEXT,
    completed_at TEXT,
    change_seq INTEGER NOT NULL,
    last_pulled_seq INTEGER NOT NULL DEFAULT 0,
    finish_summary_json TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_timing_events (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES local_meeting_runs(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    path TEXT NOT NULL,
    event_type TEXT NOT NULL,
    timestamp TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_local_timing_events_run ON local_timing_events(run_id);

CREATE TABLE IF NOT EXISTS local_run_notes (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES local_meeting_runs(id) ON DELETE CASCADE,
    path TEXT,
    kind TEXT NOT NULL,
    body TEXT NOT NULL,
    revision INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_local_run_notes_run ON local_run_notes(run_id);

CREATE TABLE IF NOT EXISTS local_run_roll_calls (
    run_id TEXT PRIMARY KEY REFERENCES local_meeting_runs(id) ON DELETE CASCADE,
    data_json TEXT NOT NULL,
    revision INTEGER NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_run_ratings (
    run_id TEXT NOT NULL REFERENCES local_meeting_runs(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    participant TEXT NOT NULL,
    score INTEGER NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (run_id, path, participant)
);

CREATE TABLE IF NOT EXISTS local_session_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    latest_run_id TEXT REFERENCES local_meeting_runs(id) ON DELETE SET NULL
);
INSERT OR IGNORE INTO local_session_state (singleton, latest_run_id) VALUES (1, NULL);

CREATE TABLE IF NOT EXISTS outbox_ops (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT,
    op_kind TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT,
    status TEXT NOT NULL DEFAULT 'pending'
);
"#;

/// Database every identity shared before databases were separated by host and owner.
const LEGACY_DB_FILE: &str = "meetings.db";

/// Copies the cached rows of the attached `source` database; rows already here win.
const ADOPT_SQL: &str = r#"
INSERT OR IGNORE INTO main.local_meeting_types SELECT * FROM source.local_meeting_types;
INSERT OR IGNORE INTO main.local_meeting_runs
    (id, template_id, template_hash, resolved_template_yaml, started_at, duration_minutes,
     active_path, completed_at, change_seq, last_pulled_seq, finish_summary_json, created_at,
     updated_at)
SELECT id, template_id, template_hash, resolved_template_yaml, started_at, duration_minutes,
     active_path, completed_at, change_seq, last_pulled_seq, finish_summary_json, created_at,
     updated_at
FROM source.local_meeting_runs;
INSERT OR IGNORE INTO main.local_timing_events SELECT * FROM source.local_timing_events;
INSERT OR IGNORE INTO main.local_run_notes SELECT * FROM source.local_run_notes;
INSERT OR IGNORE INTO main.local_run_roll_calls SELECT * FROM source.local_run_roll_calls;
INSERT OR IGNORE INTO main.local_run_ratings SELECT * FROM source.local_run_ratings;
UPDATE main.local_session_state
SET latest_run_id = COALESCE(
    latest_run_id, (SELECT latest_run_id FROM source.local_session_state WHERE singleton = 1));
"#;

/// How long a flush waits for another process that is already sending from the same database.
const FLUSH_LOCK_WAIT: Duration = Duration::from_secs(5);
const FLUSH_LOCK_POLL: Duration = Duration::from_millis(50);

/// Local projection of a meeting run and all child records.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LocalRunSnapshot {
    pub run: MeetingRun,
    pub events: Vec<TimingEvent>,
    pub notes: Vec<RunNote>,
    pub roll_call: Option<RunRollCall>,
    pub ratings: Vec<RunRating>,
}

/// Operation kinds queued in `outbox_ops`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum OutboxOpKind {
    SaveMeetingType,
    DeleteMeetingType,
    CreateRun,
    UpdateBounds,
    AppendEvents,
    UpsertNote,
    UpsertRollCall,
    UpdateRatings,
    FinishRun,
    DeleteRun,
}

impl OutboxOpKind {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::SaveMeetingType => "save_meeting_type",
            Self::DeleteMeetingType => "delete_meeting_type",
            Self::CreateRun => "create_run",
            Self::UpdateBounds => "update_bounds",
            Self::AppendEvents => "append_events",
            Self::UpsertNote => "upsert_note",
            Self::UpsertRollCall => "upsert_roll_call",
            Self::UpdateRatings => "update_ratings",
            Self::FinishRun => "finish_run",
            Self::DeleteRun => "delete_run",
        }
    }

    pub fn parse(raw: &str) -> ClientResult<Self> {
        match raw {
            "save_meeting_type" => Ok(Self::SaveMeetingType),
            "delete_meeting_type" => Ok(Self::DeleteMeetingType),
            "create_run" => Ok(Self::CreateRun),
            "update_bounds" => Ok(Self::UpdateBounds),
            "append_events" => Ok(Self::AppendEvents),
            "upsert_note" => Ok(Self::UpsertNote),
            "upsert_roll_call" => Ok(Self::UpsertRollCall),
            "update_ratings" => Ok(Self::UpdateRatings),
            "finish_run" => Ok(Self::FinishRun),
            "delete_run" => Ok(Self::DeleteRun),
            other => Err(ClientError::InvalidInput(format!(
                "unknown outbox op_kind: {other}"
            ))),
        }
    }
}

/// Queue status for an operation in `outbox_ops`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum OutboxOpStatus {
    Pending,
    Parked,
}

impl OutboxOpStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Pending => "pending",
            Self::Parked => "parked",
        }
    }

    pub fn parse(raw: &str) -> ClientResult<Self> {
        match raw {
            "pending" => Ok(Self::Pending),
            "parked" => Ok(Self::Parked),
            other => Err(ClientError::InvalidInput(format!(
                "unknown outbox status: {other}"
            ))),
        }
    }
}

/// One queued mutation stored in `outbox_ops`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutboxOp {
    pub seq: i64,
    pub run_id: Option<String>,
    pub op_kind: OutboxOpKind,
    pub payload_json: String,
    pub created_at: DateTime<Utc>,
    pub attempts: i64,
    pub last_error: Option<String>,
    pub status: OutboxOpStatus,
}

impl OutboxOp {
    fn payload_field(&self, field: &str) -> Option<String> {
        let payload: serde_json::Value = serde_json::from_str(&self.payload_json).ok()?;
        Some(payload.get(field)?.as_str()?.to_owned())
    }

    /// Whether later changes to the same run must wait for this one when it is refused.
    pub(crate) fn blocks_run(&self) -> bool {
        !matches!(
            self.op_kind,
            OutboxOpKind::UpsertNote | OutboxOpKind::UpsertRollCall
        )
    }

    pub(crate) fn targets_note(&self, run_id: &str, note_id: &str) -> bool {
        self.op_kind == OutboxOpKind::UpsertNote
            && self.run_id.as_deref() == Some(run_id)
            && self.payload_field("note_id").as_deref() == Some(note_id)
    }

    pub(crate) fn targets_roll_call(&self, run_id: &str) -> bool {
        self.op_kind == OutboxOpKind::UpsertRollCall && self.run_id.as_deref() == Some(run_id)
    }

    pub(crate) fn targets_type(&self, type_id: &str) -> bool {
        matches!(
            self.op_kind,
            OutboxOpKind::SaveMeetingType | OutboxOpKind::DeleteMeetingType
        ) && self.payload_field("id").as_deref() == Some(type_id)
    }
}

/// SQLite-backed local cache and durable outbox queue.
pub struct LocalStore {
    conn: Connection,
    /// Lock file shared by every process that sends from this database; none in memory.
    flush_lock_path: Option<PathBuf>,
}

/// A local database with unsent changes that belong to no signed-in identity.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StrandedWork {
    pub path: PathBuf,
    pub unsent: usize,
}

/// Held while one process sends from a database.
pub(crate) struct FlushLock {
    _file: Option<fs::File>,
}

impl LocalStore {
    /// Compute the isolated SQLite database path for a `(host, owner_key)` pair:
    /// `<data_dir>/profiles/<sha256(host|owner)>/meetings.db`.
    pub fn scoped_db_path(data_dir: impl AsRef<Path>, host: &str, owner_key: &str) -> PathBuf {
        let norm_host = host.trim().trim_end_matches('/').to_ascii_lowercase();
        let norm_owner = owner_key.trim();
        let material = format!(
            "{}:{}\0{}:{}",
            norm_host.len(),
            norm_host,
            norm_owner.len(),
            norm_owner
        );
        let profile = crate::sync::sha256_hex(&material);
        data_dir
            .as_ref()
            .join("profiles")
            .join(profile)
            .join("meetings.db")
    }

    /// Open (or create) the isolated local SQLite database for `(host, owner_key)`.
    /// On first open of a new scoped path, takes over a legacy `<data_dir>/meetings.db` that
    /// holds no unsent changes; one that does stays for [`Self::stranded_work`].
    pub fn open_scoped(
        data_dir: impl AsRef<Path>,
        host: &str,
        owner_key: &str,
    ) -> ClientResult<Self> {
        let data_dir = data_dir.as_ref();
        let target_path = Self::scoped_db_path(data_dir, host, owner_key);
        let legacy_path = data_dir.join(LEGACY_DB_FILE);
        Self::migrate_legacy_db(&legacy_path, &target_path)?;
        Self::open(target_path)
    }

    /// Unsent changes on this device that belong to no signed-in identity: those of the
    /// anonymous database for `host`, and those of a database written before databases were
    /// separated by owner. They are only ever sent after [`Self::adopt`].
    pub fn stranded_work(
        data_dir: impl AsRef<Path>,
        host: &str,
        owner_key: &str,
    ) -> ClientResult<Vec<StrandedWork>> {
        let data_dir = data_dir.as_ref();
        let own_path = Self::scoped_db_path(data_dir, host, owner_key);
        let mut found = Vec::new();
        for path in [
            data_dir.join(LEGACY_DB_FILE),
            Self::scoped_db_path(data_dir, host, ANONYMOUS_OWNER_KEY),
        ] {
            if path == own_path || !path.is_file() {
                continue;
            }
            let unsent = Self::open(&path)?.unsent_outbox_count()?;
            if unsent > 0 {
                found.push(StrandedWork { path, unsent });
            }
        }
        Ok(found)
    }

    /// Moves everything in the database at `source` into this one, its unsent changes behind
    /// the ones already queued, and removes `source`. Returns the number of unsent changes.
    pub fn adopt(&mut self, source: &Path) -> ClientResult<usize> {
        // Opening it brings an older database up to the current schema.
        drop(Self::open(source)?);
        let name = source.to_str().ok_or_else(|| {
            ClientError::InvalidInput(format!("unreadable path {}", source.display()))
        })?;
        self.conn
            .execute("ATTACH DATABASE ?1 AS source", params![name])?;
        let moved = self.transaction(|tx| {
            tx.execute_batch(ADOPT_SQL)?;
            let moved = tx.execute(
                "INSERT INTO outbox_ops
                    (run_id, op_kind, payload_json, created_at, attempts, last_error, status)
                 SELECT run_id, op_kind, payload_json, created_at, attempts, last_error, status
                 FROM source.outbox_ops ORDER BY seq",
                [],
            )?;
            tx.execute("DELETE FROM source.outbox_ops", [])?;
            Ok(moved)
        });
        self.conn.execute_batch("DETACH DATABASE source")?;
        let moved = moved?;
        Self::remove_db_files(source)?;
        Ok(moved)
    }

    /// Migrates a legacy SQLite database file (and optional `-wal` / `-shm` sidecars) to
    /// `target_path` if `legacy_path` exists without unsent changes and `target_path` does not
    /// yet exist. Nobody knows whose unsent changes a legacy database holds.
    pub fn migrate_legacy_db(legacy_path: &Path, target_path: &Path) -> ClientResult<bool> {
        if legacy_path == target_path || target_path.exists() || !legacy_path.is_file() {
            return Ok(false);
        }
        if Self::open(legacy_path)?.unsent_outbox_count()? > 0 {
            return Ok(false);
        }
        if let Some(parent) = target_path.parent()
            && !parent.as_os_str().is_empty()
        {
            create_private_dir(parent)?;
        }
        move_file_preserving_data(legacy_path, target_path)?;
        for suffix in ["-wal", "-shm"] {
            let legacy_sidecar = sidecar_path(legacy_path, suffix);
            if legacy_sidecar.is_file() {
                let target_sidecar = sidecar_path(target_path, suffix);
                move_file_preserving_data(&legacy_sidecar, &target_sidecar)?;
            }
        }
        tighten_db_permissions(target_path)?;
        Ok(true)
    }

    /// Removes a local SQLite database file and its `-wal`/`-shm` sidecars if present.
    pub fn remove_db_files(path: &Path) -> ClientResult<()> {
        for candidate in [
            path.to_path_buf(),
            sidecar_path(path, "-wal"),
            sidecar_path(path, "-shm"),
            sidecar_path(path, "-flush.lock"),
        ] {
            if let Err(err) = fs::remove_file(&candidate)
                && err.kind() != std::io::ErrorKind::NotFound
            {
                return Err(err.into());
            }
        }
        Ok(())
    }

    /// Open (or create) the local SQLite database at `path` with WAL mode enabled.
    /// On Unix, restricts parent directory permissions to `0700` and database file
    /// permissions to `0600`.
    pub fn open(path: impl AsRef<Path>) -> ClientResult<Self> {
        let path = path.as_ref();
        if let Some(parent) = path.parent()
            && !parent.as_os_str().is_empty()
        {
            create_private_dir(parent)?;
        }
        ensure_private_file(path)?;
        let conn = Connection::open(path)?;
        let store = Self::init(conn, Some(sidecar_path(path, "-flush.lock")))?;
        tighten_db_permissions(path)?;
        Ok(store)
    }

    /// Open an isolated in-memory SQLite database for tests.
    pub fn open_in_memory() -> ClientResult<Self> {
        let conn = Connection::open_in_memory()?;
        Self::init(conn, None)
    }

    fn init(conn: Connection, flush_lock_path: Option<PathBuf>) -> ClientResult<Self> {
        conn.busy_timeout(Duration::from_millis(3000))?;
        conn.execute_batch("PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;")?;
        conn.execute_batch(SCHEMA_SQL)?;
        ensure_column(
            &conn,
            "outbox_ops",
            "status",
            "ALTER TABLE outbox_ops ADD COLUMN status TEXT NOT NULL DEFAULT 'pending'",
        )?;
        ensure_column(
            &conn,
            "local_meeting_runs",
            "last_pulled_seq",
            "ALTER TABLE local_meeting_runs ADD COLUMN last_pulled_seq INTEGER NOT NULL DEFAULT 0",
        )?;
        Ok(Self {
            conn,
            flush_lock_path,
        })
    }

    pub(crate) fn conn(&self) -> &Connection {
        &self.conn
    }

    /// Claims the right to send from this database until the lock is dropped. Returns `None`
    /// when another process is still sending after a short wait.
    pub(crate) fn lock_flush(&self) -> ClientResult<Option<FlushLock>> {
        let Some(path) = &self.flush_lock_path else {
            return Ok(Some(FlushLock { _file: None }));
        };
        ensure_private_file(path)?;
        let file = fs::OpenOptions::new().write(true).open(path)?;
        let deadline = Instant::now() + FLUSH_LOCK_WAIT;
        loop {
            match file.try_lock() {
                Ok(()) => return Ok(Some(FlushLock { _file: Some(file) })),
                Err(fs::TryLockError::WouldBlock) if Instant::now() < deadline => {
                    std::thread::sleep(FLUSH_LOCK_POLL);
                }
                Err(fs::TryLockError::WouldBlock) => return Ok(None),
                Err(fs::TryLockError::Error(error)) => return Err(error.into()),
            }
        }
    }

    /// Run `f` inside an immediate SQLite transaction.
    pub fn transaction<T>(
        &mut self,
        f: impl FnOnce(&Transaction<'_>) -> ClientResult<T>,
    ) -> ClientResult<T> {
        let tx = self
            .conn
            .transaction_with_behavior(TransactionBehavior::Immediate)?;
        let value = f(&tx)?;
        tx.commit()?;
        Ok(value)
    }

    pub fn list_meeting_types(&self) -> ClientResult<Vec<MeetingTypeSummary>> {
        let mut stmt = self.conn.prepare(
            "SELECT id, title, content_hash, version, created_at, updated_at
             FROM local_meeting_types
             WHERE deleted_at IS NULL
             ORDER BY id ASC",
        )?;
        let rows = stmt.query_map([], |row| {
            Ok((
                row.get::<_, String>(0)?,
                row.get::<_, String>(1)?,
                row.get::<_, String>(2)?,
                row.get::<_, i64>(3)?,
                row.get::<_, String>(4)?,
                row.get::<_, String>(5)?,
            ))
        })?;
        let mut out = Vec::new();
        for row in rows {
            let (id, title, content_hash, version, created_at, updated_at) = row?;
            out.push(MeetingTypeSummary {
                id,
                title,
                content_hash,
                version,
                created_at: parse_ts(&created_at)?,
                updated_at: parse_ts(&updated_at)?,
            });
        }
        Ok(out)
    }

    pub fn get_meeting_type(&self, id: &str) -> ClientResult<Option<MeetingType>> {
        get_meeting_type_conn(&self.conn, id)
    }

    pub fn upsert_meeting_type(&self, mt: &MeetingType) -> ClientResult<()> {
        upsert_meeting_type_conn(&self.conn, mt)
    }

    /// Upsert a server meeting type only if no pending/parked local outbox mutation exists for it.
    pub fn upsert_meeting_type_if_clean(&self, mt: &MeetingType) -> ClientResult<bool> {
        if self.has_unsent_meeting_type_op(&mt.id)? {
            return Ok(false);
        }
        upsert_meeting_type_conn(&self.conn, mt)?;
        Ok(true)
    }

    pub fn mark_meeting_type_deleted(&self, id: &str, now: DateTime<Utc>) -> ClientResult<()> {
        mark_meeting_type_deleted_conn(&self.conn, id, now)
    }

    pub fn list_runs(&self) -> ClientResult<Vec<MeetingRun>> {
        let mut stmt = self.conn.prepare(
            "SELECT id, template_id, template_hash, resolved_template_yaml, started_at,
                    duration_minutes, active_path, completed_at, change_seq,
                    finish_summary_json, created_at, updated_at
             FROM local_meeting_runs
             ORDER BY started_at DESC, id DESC",
        )?;
        let rows = stmt.query_map([], read_run_tuple)?;
        let mut out = Vec::new();
        for row in rows {
            out.push(tuple_to_run(row?)?);
        }
        Ok(out)
    }

    pub fn get_run(&self, run_id: &str) -> ClientResult<Option<MeetingRun>> {
        get_run_conn(&self.conn, run_id)
    }

    pub fn upsert_run(&self, run: &MeetingRun) -> ClientResult<()> {
        upsert_run_conn(&self.conn, run)
    }

    pub fn delete_run(&self, run_id: &str) -> ClientResult<()> {
        delete_run_conn(&self.conn, run_id)
    }

    pub fn load_run(&self, run_id: &str) -> ClientResult<Option<LocalRunSnapshot>> {
        let Some(run) = self.get_run(run_id)? else {
            return Ok(None);
        };
        let events = self.list_events(run_id)?;
        let notes = self.list_notes(run_id)?;
        let roll_call = self.get_roll_call(run_id)?;
        let ratings = self.list_ratings(run_id)?;
        Ok(Some(LocalRunSnapshot {
            run,
            events,
            notes,
            roll_call,
            ratings,
        }))
    }

    pub fn list_events(&self, run_id: &str) -> ClientResult<Vec<TimingEvent>> {
        let mut stmt = self.conn.prepare(
            "SELECT id, run_id, seq, path, event_type, timestamp, created_at
             FROM local_timing_events
             WHERE run_id = ?1
             ORDER BY CASE WHEN seq > 0 THEN 0 ELSE 1 END, seq ASC, rowid ASC",
        )?;
        let rows = stmt.query_map(params![run_id], |r| {
            Ok((
                r.get::<_, String>(0)?,
                r.get::<_, String>(1)?,
                r.get::<_, i64>(2)?,
                r.get::<_, String>(3)?,
                r.get::<_, String>(4)?,
                r.get::<_, String>(5)?,
                r.get::<_, String>(6)?,
            ))
        })?;
        let mut out = Vec::new();
        for row in rows {
            let (id, run_id, seq, path, event_type, timestamp, created_at) = row?;
            out.push(TimingEvent {
                id,
                run_id,
                seq,
                path,
                event_type,
                timestamp: parse_ts(&timestamp)?,
                created_at: parse_ts(&created_at)?,
            });
        }
        Ok(out)
    }

    /// Highest server-confirmed event sequence pulled by `pull_run` for `run_id`.
    pub fn last_pulled_seq(&self, run_id: &str) -> ClientResult<i64> {
        let seq = self
            .conn
            .query_row(
                "SELECT last_pulled_seq FROM local_meeting_runs WHERE id = ?1",
                params![run_id],
                |r| r.get::<_, i64>(0),
            )
            .optional()?
            .unwrap_or(0);
        Ok(seq)
    }

    pub fn list_notes(&self, run_id: &str) -> ClientResult<Vec<RunNote>> {
        query_notes(&self.conn, "run_id = ?1", params![run_id])
    }

    pub fn get_roll_call(&self, run_id: &str) -> ClientResult<Option<RunRollCall>> {
        get_roll_call_conn(&self.conn, run_id)
    }

    pub fn list_ratings(&self, run_id: &str) -> ClientResult<Vec<RunRating>> {
        let mut stmt = self.conn.prepare(
            "SELECT run_id, path, participant, score, updated_at
             FROM local_run_ratings
             WHERE run_id = ?1
             ORDER BY path ASC, participant ASC",
        )?;
        let rows = stmt.query_map(params![run_id], |r| {
            Ok((
                r.get::<_, String>(0)?,
                r.get::<_, String>(1)?,
                r.get::<_, String>(2)?,
                r.get::<_, i32>(3)?,
                r.get::<_, String>(4)?,
            ))
        })?;
        let mut out = Vec::new();
        for row in rows {
            let (run_id, path, participant, score, updated_at) = row?;
            out.push(RunRating {
                run_id,
                path,
                participant,
                score,
                updated_at: parse_ts(&updated_at)?,
            });
        }
        Ok(out)
    }

    pub fn latest_run_id(&self) -> ClientResult<Option<String>> {
        let value = self
            .conn
            .query_row(
                "SELECT latest_run_id FROM local_session_state WHERE singleton = 1",
                [],
                |r| r.get::<_, Option<String>>(0),
            )
            .optional()?
            .flatten();
        Ok(value)
    }

    pub fn set_latest_run_id(&self, run_id: Option<&str>) -> ClientResult<()> {
        set_latest_run_id_conn(&self.conn, run_id)
    }

    pub fn pending_outbox_count(&self) -> ClientResult<usize> {
        let count: i64 = self.conn.query_row(
            "SELECT COUNT(*) FROM outbox_ops WHERE status = 'pending'",
            [],
            |r| r.get(0),
        )?;
        Ok(usize::try_from(count.max(0)).unwrap_or(0))
    }

    pub fn parked_outbox_count(&self) -> ClientResult<usize> {
        let count: i64 = self.conn.query_row(
            "SELECT COUNT(*) FROM outbox_ops WHERE status = 'parked'",
            [],
            |r| r.get(0),
        )?;
        Ok(usize::try_from(count.max(0)).unwrap_or(0))
    }

    pub fn unsent_outbox_count(&self) -> ClientResult<usize> {
        let count: i64 = self.conn.query_row(
            "SELECT COUNT(*) FROM outbox_ops WHERE status IN ('pending', 'parked')",
            [],
            |r| r.get(0),
        )?;
        Ok(usize::try_from(count.max(0)).unwrap_or(0))
    }

    /// Whether a pending or parked change of `kind` exists for `run_id`.
    pub fn has_unsent_op(&self, run_id: &str, kind: OutboxOpKind) -> ClientResult<bool> {
        Ok(unsent_kinds_conn(&self.conn, run_id, 0)?.contains(&kind))
    }

    /// Whether a pending or parked save or delete targets the meeting type `type_id`.
    pub fn has_unsent_meeting_type_op(&self, type_id: &str) -> ClientResult<bool> {
        Ok(unsent_ops_conn(&self.conn, 0)?
            .iter()
            .any(|op| op.targets_type(type_id)))
    }

    pub fn list_outbox_ops(&self) -> ClientResult<Vec<OutboxOp>> {
        self.list_outbox_ops_by_status(OutboxOpStatus::Pending)
    }

    pub fn list_parked_ops(&self) -> ClientResult<Vec<OutboxOp>> {
        self.list_outbox_ops_by_status(OutboxOpStatus::Parked)
    }

    fn list_outbox_ops_by_status(&self, status: OutboxOpStatus) -> ClientResult<Vec<OutboxOp>> {
        query_ops(&self.conn, "status = ?1", params![status.as_str()])
    }

    /// Next pending operation after `after_seq`, read fresh so a rewritten payload is never
    /// sent from a stale copy.
    pub(crate) fn next_pending_op(&self, after_seq: i64) -> ClientResult<Option<OutboxOp>> {
        let next: Option<i64> = self.conn.query_row(
            "SELECT MIN(seq) FROM outbox_ops WHERE status = 'pending' AND seq > ?1",
            params![after_seq],
            |r| r.get(0),
        )?;
        match next {
            Some(seq) => get_op_conn(&self.conn, seq),
            None => Ok(None),
        }
    }

    /// Runs whose later changes must wait for a parked one. A parked note or roll call stands
    /// alone, so it never holds back the rest of its meeting.
    pub fn blocked_run_ids(&self) -> ClientResult<Vec<String>> {
        let mut stmt = self.conn.prepare(
            "SELECT DISTINCT run_id
             FROM outbox_ops
             WHERE status = 'parked' AND run_id IS NOT NULL
               AND op_kind NOT IN ('upsert_note', 'upsert_roll_call')",
        )?;
        let rows = stmt.query_map([], |r| r.get::<_, String>(0))?;
        let mut out = Vec::new();
        for row in rows {
            out.push(row?);
        }
        Ok(out)
    }

    /// Removes a sent operation. One whose content changed while it was being sent stays queued.
    pub(crate) fn remove_sent_op(&self, op: &OutboxOp) -> ClientResult<()> {
        self.conn.execute(
            "DELETE FROM outbox_ops WHERE seq = ?1 AND payload_json = ?2",
            params![op.seq, op.payload_json],
        )?;
        Ok(())
    }

    pub fn record_outbox_failure(&self, seq: i64, error: &str) -> ClientResult<()> {
        self.conn.execute(
            "UPDATE outbox_ops SET attempts = attempts + 1, last_error = ?2 WHERE seq = ?1",
            params![seq, error],
        )?;
        Ok(())
    }

    pub fn park_outbox_op(&self, seq: i64, error: &str) -> ClientResult<()> {
        self.conn.execute(
            "UPDATE outbox_ops
             SET status = 'parked', attempts = attempts + 1, last_error = ?2
             WHERE seq = ?1",
            params![seq, error],
        )?;
        Ok(())
    }

    pub(crate) fn retry_parked_op(&self, seq: i64) -> ClientResult<()> {
        let updated = self.conn.execute(
            "UPDATE outbox_ops
             SET status = 'pending', last_error = NULL
             WHERE seq = ?1 AND status = 'parked'",
            params![seq],
        )?;
        if updated == 0 {
            return Err(ClientError::NotFound(format!(
                "parked outbox op {seq} not found"
            )));
        }
        Ok(())
    }
}

pub(crate) fn upsert_meeting_type_conn(conn: &Connection, mt: &MeetingType) -> ClientResult<()> {
    conn.execute(
        "INSERT INTO local_meeting_types
            (id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
         ON CONFLICT(id) DO UPDATE SET
            title = excluded.title,
            yaml_content = excluded.yaml_content,
            content_hash = excluded.content_hash,
            version = excluded.version,
            created_at = excluded.created_at,
            updated_at = excluded.updated_at,
            deleted_at = excluded.deleted_at",
        params![
            mt.id,
            mt.title,
            mt.yaml_content,
            mt.content_hash,
            mt.version,
            fmt_ts(mt.created_at),
            fmt_ts(mt.updated_at),
            mt.deleted_at.map(fmt_ts),
        ],
    )?;
    Ok(())
}

pub(crate) fn get_meeting_type_conn(
    conn: &Connection,
    id: &str,
) -> ClientResult<Option<MeetingType>> {
    let row = conn
        .query_row(
            "SELECT id, title, yaml_content, content_hash, version, created_at, updated_at, deleted_at
             FROM local_meeting_types
             WHERE id = ?1",
            params![id],
            |r| {
                Ok((
                    r.get::<_, String>(0)?,
                    r.get::<_, String>(1)?,
                    r.get::<_, String>(2)?,
                    r.get::<_, String>(3)?,
                    r.get::<_, i64>(4)?,
                    r.get::<_, String>(5)?,
                    r.get::<_, String>(6)?,
                    r.get::<_, Option<String>>(7)?,
                ))
            },
        )
        .optional()?;
    match row {
        None => Ok(None),
        Some((
            id,
            title,
            yaml_content,
            content_hash,
            version,
            created_at,
            updated_at,
            deleted_at,
        )) => Ok(Some(MeetingType {
            id,
            title,
            yaml_content,
            content_hash,
            version,
            created_at: parse_ts(&created_at)?,
            updated_at: parse_ts(&updated_at)?,
            deleted_at: deleted_at.as_deref().map(parse_ts).transpose()?,
        })),
    }
}

pub(crate) fn mark_meeting_type_deleted_conn(
    conn: &Connection,
    id: &str,
    now: DateTime<Utc>,
) -> ClientResult<()> {
    let ts = fmt_ts(now);
    conn.execute(
        "UPDATE local_meeting_types SET deleted_at = ?2, updated_at = ?2 WHERE id = ?1",
        params![id, ts],
    )?;
    Ok(())
}

pub(crate) fn get_run_conn(conn: &Connection, run_id: &str) -> ClientResult<Option<MeetingRun>> {
    let row = conn
        .query_row(
            "SELECT id, template_id, template_hash, resolved_template_yaml, started_at,
                    duration_minutes, active_path, completed_at, change_seq,
                    finish_summary_json, created_at, updated_at
             FROM local_meeting_runs
             WHERE id = ?1",
            params![run_id],
            read_run_tuple,
        )
        .optional()?;
    row.map(tuple_to_run).transpose()
}

pub(crate) fn upsert_run_conn(conn: &Connection, run: &MeetingRun) -> ClientResult<()> {
    let summary_json = run
        .finish_summary
        .as_ref()
        .map(serde_json::to_string)
        .transpose()
        .map_err(|e| ClientError::InvalidInput(format!("encode finish summary: {e}")))?;
    conn.execute(
        "INSERT INTO local_meeting_runs
            (id, template_id, template_hash, resolved_template_yaml, started_at,
             duration_minutes, active_path, completed_at, change_seq,
             finish_summary_json, created_at, updated_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12)
         ON CONFLICT(id) DO UPDATE SET
            template_id = excluded.template_id,
            template_hash = excluded.template_hash,
            resolved_template_yaml = excluded.resolved_template_yaml,
            started_at = excluded.started_at,
            duration_minutes = excluded.duration_minutes,
            active_path = excluded.active_path,
            completed_at = excluded.completed_at,
            change_seq = excluded.change_seq,
            finish_summary_json = excluded.finish_summary_json,
            created_at = excluded.created_at,
            updated_at = excluded.updated_at",
        params![
            run.id,
            run.template_id,
            run.template_hash,
            run.resolved_template_yaml,
            fmt_ts(run.started_at),
            run.duration_minutes,
            run.active_path,
            run.completed_at.map(fmt_ts),
            run.change_seq,
            summary_json,
            fmt_ts(run.created_at),
            fmt_ts(run.updated_at),
        ],
    )?;
    Ok(())
}

pub(crate) fn delete_run_conn(conn: &Connection, run_id: &str) -> ClientResult<()> {
    conn.execute(
        "DELETE FROM local_meeting_runs WHERE id = ?1",
        params![run_id],
    )?;
    Ok(())
}

pub(crate) fn upsert_event_conn(conn: &Connection, ev: &TimingEvent) -> ClientResult<()> {
    conn.execute(
        "INSERT INTO local_timing_events
            (id, run_id, seq, path, event_type, timestamp, created_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)
         ON CONFLICT(id) DO UPDATE SET
            seq = CASE WHEN excluded.seq > 0 THEN excluded.seq ELSE local_timing_events.seq END,
            created_at = excluded.created_at",
        params![
            ev.id,
            ev.run_id,
            ev.seq,
            ev.path,
            ev.event_type,
            fmt_ts(ev.timestamp),
            fmt_ts(ev.created_at),
        ],
    )?;
    Ok(())
}

pub(crate) fn get_note_conn(conn: &Connection, note_id: &str) -> ClientResult<Option<RunNote>> {
    Ok(query_notes(conn, "id = ?1", params![note_id])?.pop())
}

pub(crate) fn delete_note_conn(conn: &Connection, note_id: &str) -> ClientResult<()> {
    conn.execute(
        "DELETE FROM local_run_notes WHERE id = ?1",
        params![note_id],
    )?;
    Ok(())
}

pub(crate) fn upsert_note_conn(conn: &Connection, note: &RunNote) -> ClientResult<()> {
    conn.execute(
        "INSERT INTO local_run_notes
            (id, run_id, path, kind, body, revision, created_at, updated_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
         ON CONFLICT(id) DO UPDATE SET
            path = excluded.path,
            kind = excluded.kind,
            body = excluded.body,
            revision = excluded.revision,
            updated_at = excluded.updated_at",
        params![
            note.id,
            note.run_id,
            note.path,
            note.kind,
            note.body,
            note.revision,
            fmt_ts(note.created_at),
            fmt_ts(note.updated_at),
        ],
    )?;
    Ok(())
}

pub(crate) fn get_roll_call_conn(
    conn: &Connection,
    run_id: &str,
) -> ClientResult<Option<RunRollCall>> {
    let row = conn
        .query_row(
            "SELECT run_id, data_json, revision, updated_at
             FROM local_run_roll_calls
             WHERE run_id = ?1",
            params![run_id],
            |r| {
                Ok((
                    r.get::<_, String>(0)?,
                    r.get::<_, String>(1)?,
                    r.get::<_, i64>(2)?,
                    r.get::<_, String>(3)?,
                ))
            },
        )
        .optional()?;
    match row {
        None => Ok(None),
        Some((run_id, data_json, revision, updated_at)) => {
            let data: RollCallData = serde_json::from_str(&data_json)
                .map_err(|e| ClientError::InvalidInput(format!("decode roll call JSON: {e}")))?;
            Ok(Some(RunRollCall {
                run_id,
                data,
                revision,
                updated_at: parse_ts(&updated_at)?,
            }))
        }
    }
}

pub(crate) fn upsert_roll_call_conn(conn: &Connection, rc: &RunRollCall) -> ClientResult<()> {
    let data_json = serde_json::to_string(&rc.data)
        .map_err(|e| ClientError::InvalidInput(format!("encode roll call JSON: {e}")))?;
    conn.execute(
        "INSERT INTO local_run_roll_calls (run_id, data_json, revision, updated_at)
         VALUES (?1, ?2, ?3, ?4)
         ON CONFLICT(run_id) DO UPDATE SET
            data_json = excluded.data_json,
            revision = excluded.revision,
            updated_at = excluded.updated_at",
        params![rc.run_id, data_json, rc.revision, fmt_ts(rc.updated_at)],
    )?;
    Ok(())
}

pub(crate) fn upsert_rating_conn(conn: &Connection, rating: &RunRating) -> ClientResult<()> {
    conn.execute(
        "INSERT INTO local_run_ratings (run_id, path, participant, score, updated_at)
         VALUES (?1, ?2, ?3, ?4, ?5)
         ON CONFLICT(run_id, path, participant) DO UPDATE SET
            score = excluded.score,
            updated_at = excluded.updated_at",
        params![
            rating.run_id,
            rating.path,
            rating.participant,
            rating.score,
            fmt_ts(rating.updated_at),
        ],
    )?;
    Ok(())
}

pub(crate) fn replace_ratings_conn(
    conn: &Connection,
    run_id: &str,
    ratings: &[RunRating],
) -> ClientResult<()> {
    conn.execute(
        "DELETE FROM local_run_ratings WHERE run_id = ?1",
        params![run_id],
    )?;
    for rating in ratings {
        upsert_rating_conn(conn, rating)?;
    }
    Ok(())
}

pub(crate) fn delete_rating_conn(
    conn: &Connection,
    run_id: &str,
    path: &str,
    participant: &str,
) -> ClientResult<()> {
    conn.execute(
        "DELETE FROM local_run_ratings WHERE run_id = ?1 AND path = ?2 AND participant = ?3",
        params![run_id, path, participant],
    )?;
    Ok(())
}

pub(crate) fn set_latest_run_id_conn(conn: &Connection, run_id: Option<&str>) -> ClientResult<()> {
    conn.execute(
        "UPDATE local_session_state SET latest_run_id = ?1 WHERE singleton = 1",
        params![run_id],
    )?;
    Ok(())
}

pub(crate) fn set_last_pulled_seq_conn(
    conn: &Connection,
    run_id: &str,
    seq: i64,
) -> ClientResult<()> {
    conn.execute(
        "UPDATE local_meeting_runs
         SET last_pulled_seq = MAX(last_pulled_seq, ?2)
         WHERE id = ?1",
        params![run_id, seq],
    )?;
    Ok(())
}

fn ensure_column(
    conn: &Connection,
    table: &str,
    column: &str,
    alter_sql: &str,
) -> ClientResult<()> {
    let pragma = format!("PRAGMA table_info({table})");
    let mut stmt = conn.prepare(&pragma)?;
    let rows = stmt.query_map([], |r| r.get::<_, String>(1))?;
    for row in rows {
        if row? == column {
            return Ok(());
        }
    }
    conn.execute(alter_sql, [])?;
    Ok(())
}

#[cfg(unix)]
fn create_private_dir(dir: &Path) -> ClientResult<()> {
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(dir)?;
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700))?;
    Ok(())
}

#[cfg(not(unix))]
fn create_private_dir(dir: &Path) -> ClientResult<()> {
    fs::create_dir_all(dir)?;
    Ok(())
}

#[cfg(unix)]
fn ensure_private_file(path: &Path) -> ClientResult<()> {
    use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};
    let file = fs::OpenOptions::new()
        .create(true)
        .write(true)
        .truncate(false)
        .mode(0o600)
        .open(path)?;
    file.set_permissions(fs::Permissions::from_mode(0o600))?;
    Ok(())
}

#[cfg(not(unix))]
fn ensure_private_file(path: &Path) -> ClientResult<()> {
    fs::OpenOptions::new()
        .create(true)
        .write(true)
        .truncate(false)
        .open(path)?;
    Ok(())
}

fn sidecar_path(path: &Path, suffix: &str) -> PathBuf {
    let mut sidecar = path.as_os_str().to_os_string();
    sidecar.push(suffix);
    PathBuf::from(sidecar)
}

fn move_file_preserving_data(src: &Path, dst: &Path) -> ClientResult<()> {
    match fs::rename(src, dst) {
        Ok(()) => Ok(()),
        Err(_) => {
            fs::copy(src, dst)?;
            fs::remove_file(src)?;
            Ok(())
        }
    }
}

#[cfg(unix)]
fn tighten_db_permissions(path: &Path) -> ClientResult<()> {
    use std::os::unix::fs::PermissionsExt;
    fs::set_permissions(path, fs::Permissions::from_mode(0o600))?;
    for suffix in ["-wal", "-shm"] {
        let sidecar_path = sidecar_path(path, suffix);
        if let Err(err) = fs::set_permissions(&sidecar_path, fs::Permissions::from_mode(0o600))
            && err.kind() != std::io::ErrorKind::NotFound
        {
            return Err(err.into());
        }
    }
    Ok(())
}

#[cfg(not(unix))]
fn tighten_db_permissions(_path: &Path) -> ClientResult<()> {
    Ok(())
}

fn query_notes(
    conn: &Connection,
    condition: &str,
    params: impl Params,
) -> ClientResult<Vec<RunNote>> {
    let mut stmt = conn.prepare(&format!(
        "SELECT id, run_id, path, kind, body, revision, created_at, updated_at
         FROM local_run_notes
         WHERE {condition}
         ORDER BY created_at ASC, id ASC"
    ))?;
    let rows = stmt.query_map(params, |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, String>(1)?,
            r.get::<_, Option<String>>(2)?,
            r.get::<_, String>(3)?,
            r.get::<_, String>(4)?,
            r.get::<_, i64>(5)?,
            r.get::<_, String>(6)?,
            r.get::<_, String>(7)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (id, run_id, path, kind, body, revision, created_at, updated_at) = row?;
        out.push(RunNote {
            id,
            run_id,
            path,
            kind,
            body,
            revision,
            created_at: parse_ts(&created_at)?,
            updated_at: parse_ts(&updated_at)?,
        });
    }
    Ok(out)
}

fn query_ops(
    conn: &Connection,
    condition: &str,
    params: impl Params,
) -> ClientResult<Vec<OutboxOp>> {
    let mut stmt = conn.prepare(&format!(
        "SELECT seq, run_id, op_kind, payload_json, created_at, attempts, last_error, status
         FROM outbox_ops
         WHERE {condition}
         ORDER BY seq ASC"
    ))?;
    let rows = stmt.query_map(params, |r| {
        Ok((
            r.get::<_, i64>(0)?,
            r.get::<_, Option<String>>(1)?,
            r.get::<_, String>(2)?,
            r.get::<_, String>(3)?,
            r.get::<_, String>(4)?,
            r.get::<_, i64>(5)?,
            r.get::<_, Option<String>>(6)?,
            r.get::<_, String>(7)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (seq, run_id, op_kind, payload_json, created_at, attempts, last_error, status) = row?;
        out.push(OutboxOp {
            seq,
            run_id,
            op_kind: OutboxOpKind::parse(&op_kind)?,
            payload_json,
            created_at: parse_ts(&created_at)?,
            attempts,
            last_error,
            status: OutboxOpStatus::parse(&status)?,
        });
    }
    Ok(out)
}

/// Every pending or parked operation queued after `after_seq`, oldest first.
pub(crate) fn unsent_ops_conn(conn: &Connection, after_seq: i64) -> ClientResult<Vec<OutboxOp>> {
    query_ops(conn, "seq > ?1", params![after_seq])
}

/// Kinds of change to `run_id` still unsent after `after_seq`.
pub(crate) fn unsent_kinds_conn(
    conn: &Connection,
    run_id: &str,
    after_seq: i64,
) -> ClientResult<HashSet<OutboxOpKind>> {
    let ops = query_ops(conn, "seq > ?1 AND run_id = ?2", params![after_seq, run_id])?;
    Ok(ops.into_iter().map(|op| op.op_kind).collect())
}

pub(crate) fn get_op_conn(conn: &Connection, seq: i64) -> ClientResult<Option<OutboxOp>> {
    Ok(query_ops(conn, "seq = ?1", params![seq])?.pop())
}

pub(crate) fn set_op_payload_conn(
    conn: &Connection,
    seq: i64,
    payload_json: &str,
) -> ClientResult<()> {
    conn.execute(
        "UPDATE outbox_ops SET payload_json = ?2 WHERE seq = ?1",
        params![seq, payload_json],
    )?;
    Ok(())
}

pub(crate) fn delete_op_conn(conn: &Connection, seq: i64) -> ClientResult<()> {
    conn.execute("DELETE FROM outbox_ops WHERE seq = ?1", params![seq])?;
    Ok(())
}

pub(crate) fn delete_run_ops_conn(conn: &Connection, run_id: &str) -> ClientResult<()> {
    conn.execute("DELETE FROM outbox_ops WHERE run_id = ?1", params![run_id])?;
    Ok(())
}

pub(crate) fn delete_meeting_type_conn(conn: &Connection, id: &str) -> ClientResult<()> {
    conn.execute("DELETE FROM local_meeting_types WHERE id = ?1", params![id])?;
    Ok(())
}

pub(crate) fn delete_roll_call_conn(conn: &Connection, run_id: &str) -> ClientResult<()> {
    conn.execute(
        "DELETE FROM local_run_roll_calls WHERE run_id = ?1",
        params![run_id],
    )?;
    Ok(())
}

pub(crate) fn enqueue_op_conn(
    conn: &Connection,
    run_id: Option<&str>,
    kind: OutboxOpKind,
    payload_json: &str,
    created_at: DateTime<Utc>,
) -> ClientResult<i64> {
    conn.execute(
        "INSERT INTO outbox_ops (run_id, op_kind, payload_json, created_at)
         VALUES (?1, ?2, ?3, ?4)",
        params![run_id, kind.as_str(), payload_json, fmt_ts(created_at)],
    )?;
    Ok(conn.last_insert_rowid())
}

type RunRowTuple = (
    String,
    String,
    String,
    String,
    String,
    i32,
    Option<String>,
    Option<String>,
    i64,
    Option<String>,
    String,
    String,
);

fn read_run_tuple(r: &rusqlite::Row<'_>) -> rusqlite::Result<RunRowTuple> {
    Ok((
        r.get(0)?,
        r.get(1)?,
        r.get(2)?,
        r.get(3)?,
        r.get(4)?,
        r.get(5)?,
        r.get(6)?,
        r.get(7)?,
        r.get(8)?,
        r.get(9)?,
        r.get(10)?,
        r.get(11)?,
    ))
}

fn tuple_to_run(row: RunRowTuple) -> ClientResult<MeetingRun> {
    let (
        id,
        template_id,
        template_hash,
        resolved_template_yaml,
        started_at,
        duration_minutes,
        active_path,
        completed_at,
        change_seq,
        finish_summary_json,
        created_at,
        updated_at,
    ) = row;
    let finish_summary = finish_summary_json
        .as_deref()
        .map(serde_json::from_str::<FinishSummary>)
        .transpose()
        .map_err(|e| ClientError::InvalidInput(format!("decode finish summary JSON: {e}")))?;
    Ok(MeetingRun {
        id,
        template_id,
        template_hash,
        resolved_template_yaml,
        started_at: parse_ts(&started_at)?,
        duration_minutes,
        active_path,
        completed_at: completed_at.as_deref().map(parse_ts).transpose()?,
        change_seq,
        finish_summary,
        created_at: parse_ts(&created_at)?,
        updated_at: parse_ts(&updated_at)?,
    })
}

fn fmt_ts(dt: DateTime<Utc>) -> String {
    dt.to_rfc3339_opts(SecondsFormat::Millis, true)
}

fn parse_ts(raw: &str) -> ClientResult<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(raw)
        .map(|dt| dt.with_timezone(&Utc))
        .map_err(|e| ClientError::InvalidInput(format!("invalid timestamp {raw:?}: {e}")))
}
