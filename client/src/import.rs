//! Idempotent importer for existing Meeting HUD workspaces (`meetings/*.yaml` + `meeting-hud.db`).

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};

use chrono::{DateTime, NaiveDateTime, Utc};
use chrono_tz::Tz;
use done_when_core::{
    RollCall as CoreRollCall, TimingEvent as CoreTimingEvent, TimingEventType, applying_roll_call,
    compute_pacing, get_completed_paths, parse_meeting_yaml, resolve_meeting_yaml,
};
use rusqlite::{Connection, OpenFlags, params};
use serde::{Deserialize, Serialize};

use crate::api::MeetingApiClient;
use crate::dto::{
    AppendEventItem, AppendEventsRequest, CreateRunRequest, FinishRunRequest, FinishSummary,
    RatingUpdate, RollCallData, RunRating, RunSnapshot, SaveMeetingTypeRequest,
    UpdateRatingsRequest, UpsertNoteRequest, UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::identity::write_private_file;
use crate::sync::sha256_hex;

const EVENT_BATCH_SIZE: usize = 500;
const DEFAULT_IMPORT_STATE_FILE: &str = ".done-when-import-state.json";

/// One item that failed during workspace import without aborting remaining items.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportFailure {
    pub item: String,
    pub error: String,
}

/// One item left alone because it was changed or deleted on the server since the last import.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportConflict {
    pub item: String,
    pub reason: String,
}

/// Options controlling workspace import conflict handling and state tracking.
#[derive(Debug, Clone, Default)]
pub struct ImportOptions {
    /// Use this folder's version even when the server copy changed or was deleted since the
    /// last import.
    pub force: bool,
    /// Optional path for the record of what was last imported.
    /// Defaults to `<folder>/.done-when-import-state.json`.
    pub state_path: Option<PathBuf>,
}

/// Counts and per-item failures returned after importing a Meeting HUD workspace.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportReport {
    pub types_imported: usize,
    pub types_skipped: usize,
    pub runs_imported: usize,
    pub runs_skipped: usize,
    pub events_imported: usize,
    pub notes_imported: usize,
    pub ratings_imported: usize,
    pub skipped_conflicts: Vec<ImportConflict>,
    pub failed_types: Vec<ImportFailure>,
    pub failed_runs: Vec<ImportFailure>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ImportedTypeState {
    content_hash: String,
    version: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ImportStateFile {
    /// Keyed by `<base_url>|<type_id>`.
    #[serde(default)]
    types: BTreeMap<String, ImportedTypeState>,
    /// Keyed by `<base_url>|<run_id>`.
    #[serde(default)]
    runs: BTreeMap<String, ImportedRunState>,
}

/// What this folder last contributed to a run.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ImportedRunState {
    #[serde(default)]
    ratings: Vec<RatingUpdate>,
}

struct ExistingType {
    content_hash: String,
    title: String,
    version: i64,
}

/// Everything a run import needs besides the run itself.
struct RunImport<'a> {
    conn: &'a Connection,
    api: &'a MeetingApiClient,
    tz: Tz,
    templates: &'a BTreeMap<String, String>,
    snapshots: &'a HashMap<String, String>,
    force: bool,
}

struct RawLegacyRun {
    id: String,
    template_id: String,
    template_hash: String,
    started_at_raw: String,
    duration_minutes: i32,
    active_path: Option<String>,
    completed_at_raw: Option<String>,
}

struct LegacyRun {
    id: String,
    template_id: String,
    template_hash: String,
    started_at: DateTime<Utc>,
    duration_minutes: i32,
    active_path: Option<String>,
    completed_at: Option<DateTime<Utc>>,
}

struct LegacyEvent {
    id: String,
    path: String,
    event_type: String,
    timestamp: DateTime<Utc>,
}

struct LegacyNote {
    id: String,
    path: Option<String>,
    kind: String,
    body: String,
}

/// Import meeting types from `<folder>/meetings/*.yaml|yml` and runs from optional
/// `<folder>/meeting-hud.db` into the API server. Fault-tolerant and resumable: individual
/// failing files or runs are recorded in `failed_types`/`failed_runs` while valid items
/// proceed, and re-running after fixing errors completes any half-finished runs idempotently.
pub fn import_workspace(
    folder: &Path,
    api: &MeetingApiClient,
    tz: Tz,
) -> ClientResult<ImportReport> {
    import_workspace_with_options(folder, api, tz, &ImportOptions::default())
}

/// Import meeting types and runs with explicit conflict handling (`force`) and state tracking.
pub fn import_workspace_with_options(
    folder: &Path,
    api: &MeetingApiClient,
    tz: Tz,
    options: &ImportOptions,
) -> ClientResult<ImportReport> {
    let mut report = ImportReport::default();
    let template_files = discover_workspace_templates(folder)?;
    let mut existing_types: HashMap<String, ExistingType> = api
        .list_meeting_types()?
        .types
        .into_iter()
        .map(|t| {
            let existing = ExistingType {
                content_hash: t.content_hash,
                title: t.title,
                version: t.version,
            };
            (t.id, existing)
        })
        .collect();

    let state_path = options
        .state_path
        .clone()
        .unwrap_or_else(|| folder.join(DEFAULT_IMPORT_STATE_FILE));
    let mut import_state = load_import_state(&state_path)?;
    let mut state_dirty = false;

    let mut templates: BTreeMap<String, String> = BTreeMap::new();
    for (id, path) in &template_files {
        let item_label = path
            .file_name()
            .and_then(|n| n.to_str())
            .unwrap_or(id.as_str())
            .to_owned();
        let yaml_content = match fs::read_to_string(path) {
            Ok(content) => content,
            Err(err) => {
                report.failed_types.push(ImportFailure {
                    item: item_label,
                    error: err.to_string(),
                });
                continue;
            }
        };
        let parsed = match parse_meeting_yaml(&yaml_content) {
            Ok(parsed) => parsed,
            Err(err) => {
                report.failed_types.push(ImportFailure {
                    item: item_label,
                    error: err.to_string(),
                });
                continue;
            }
        };
        templates.insert(id.clone(), yaml_content.clone());

        let state_key = format!("{}|{id}", api.base_url());
        let hash = sha256_hex(&yaml_content);
        // The list above is one page; ask directly before treating a type as missing.
        let existing = match existing_types.remove(id) {
            Some(existing) => Some(existing),
            None => fetch_existing_type(api, id)?,
        };
        let last_import = import_state.types.get(&state_key);
        if let Some(existing) = &existing
            && existing.content_hash == hash
            && existing.title == parsed.title
        {
            import_state.types.insert(
                state_key,
                ImportedTypeState {
                    content_hash: hash,
                    version: existing.version,
                },
            );
            state_dirty = true;
            report.types_skipped += 1;
            continue;
        }
        let conflict = match (&existing, last_import) {
            (None, None) => None,
            (None, Some(_)) => Some("it was deleted on the server since the last import".into()),
            (Some(now), Some(last))
                if last.content_hash == now.content_hash && last.version == now.version =>
            {
                None
            }
            (Some(now), _) => Some(format!(
                "the server has a different version (v{}) that did not come from this folder",
                now.version
            )),
        };
        if !options.force
            && let Some(reason) = conflict
        {
            report.types_skipped += 1;
            report.skipped_conflicts.push(ImportConflict {
                item: format!("meeting type {id}"),
                reason,
            });
            continue;
        }
        match api.save_meeting_type(
            id,
            &SaveMeetingTypeRequest {
                title: parsed.title,
                yaml_content,
                expected_version: Some(existing.as_ref().map_or(0, |e| e.version)),
            },
        ) {
            Ok(saved) => {
                import_state.types.insert(
                    state_key,
                    ImportedTypeState {
                        content_hash: saved.meeting_type.content_hash,
                        version: saved.meeting_type.version,
                    },
                );
                state_dirty = true;
                report.types_imported += 1;
            }
            Err(err) => report.failed_types.push(ImportFailure {
                item: item_label,
                error: err.to_string(),
            }),
        }
    }

    if state_dirty {
        save_import_state(&state_path, &import_state)?;
    }

    let db_path = folder.join("meeting-hud.db");
    if !db_path.is_file() {
        return Ok(report);
    }

    let conn = Connection::open_with_flags(
        &db_path,
        OpenFlags::SQLITE_OPEN_READ_ONLY | OpenFlags::SQLITE_OPEN_NO_MUTEX,
    )?;
    if !table_exists(&conn, "meeting_runs")? {
        return Ok(report);
    }

    let snapshots = load_template_snapshots(&conn)?;
    let raw_runs = load_raw_runs(&conn)?;

    let import = RunImport {
        conn: &conn,
        api,
        tz,
        templates: &templates,
        snapshots: &snapshots,
        force: options.force,
    };
    for raw_run in raw_runs {
        let run_id = raw_run.id.clone();
        let state_key = format!("{}|{run_id}", api.base_url());
        let last_import = import_state.runs.get(&state_key);
        match import_single_run(&import, raw_run, last_import, &mut report) {
            Ok(Some(state)) => {
                import_state.runs.insert(state_key, state);
                save_import_state(&state_path, &import_state)?;
            }
            Ok(None) => {}
            Err(err) => report.failed_runs.push(ImportFailure {
                item: run_id,
                error: err.to_string(),
            }),
        }
    }

    Ok(report)
}

fn fetch_existing_type(api: &MeetingApiClient, id: &str) -> ClientResult<Option<ExistingType>> {
    match api.get_meeting_type(id) {
        Ok(found) => Ok(Some(ExistingType {
            content_hash: found.meeting_type.content_hash,
            title: found.meeting_type.title,
            version: found.meeting_type.version,
        })),
        Err(ClientError::NotFound(_)) => Ok(None),
        Err(err) => Err(err),
    }
}

/// Imports one run and returns what to remember about it, or `None` when it was left alone.
fn import_single_run(
    import: &RunImport<'_>,
    raw_run: RawLegacyRun,
    last_import: Option<&ImportedRunState>,
    report: &mut ImportReport,
) -> ClientResult<Option<ImportedRunState>> {
    let run = LegacyRun {
        id: raw_run.id,
        template_id: raw_run.template_id,
        template_hash: raw_run.template_hash,
        started_at: parse_legacy_ts(&raw_run.started_at_raw)?,
        duration_minutes: raw_run.duration_minutes,
        active_path: raw_run.active_path,
        completed_at: raw_run
            .completed_at_raw
            .as_deref()
            .map(parse_legacy_ts)
            .transpose()?,
    };

    match import.api.get_run(&run.id, Some(0)) {
        Ok(existing_snap) => {
            resume_existing_run(import, &run, &existing_snap, last_import, report).map(Some)
        }
        Err(ClientError::NotFound(_)) if last_import.is_some() && !import.force => {
            report.runs_skipped += 1;
            report.skipped_conflicts.push(ImportConflict {
                item: format!("run {}", run.id),
                reason: "it was deleted on the server since the last import".into(),
            });
            Ok(None)
        }
        Err(ClientError::NotFound(_)) => import_new_run(import, &run, report).map(Some),
        Err(err) => Err(err),
    }
}

fn import_new_run(
    import: &RunImport<'_>,
    run: &LegacyRun,
    report: &mut ImportReport,
) -> ClientResult<ImportedRunState> {
    let RunImport { conn, api, tz, .. } = *import;
    let raw_yaml = import
        .snapshots
        .get(&run.template_hash)
        .or_else(|| import.templates.get(&run.template_id))
        .ok_or_else(|| {
            ClientError::NotFound(format!(
                "template snapshot {} / template {} not found for run {}",
                run.template_hash, run.template_id, run.id
            ))
        })?;
    let resolved_yaml = resolve_meeting_yaml(raw_yaml, run.started_at, tz)?;
    let parsed_template = parse_meeting_yaml(&resolved_yaml)?;

    let events = load_events(conn, &run.id)?;
    let (initial_id, initial_path, initial_ts, remaining, used_legacy_initial) =
        split_initial_event(run, &parsed_template, &events);

    api.create_run(&CreateRunRequest {
        id: run.id.clone(),
        template_id: run.template_id.clone(),
        template_hash: run.template_hash.clone(),
        resolved_template_yaml: resolved_yaml,
        started_at: run.started_at,
        duration_minutes: run.duration_minutes,
        initial_event_id: initial_id,
        initial_path,
        initial_timestamp: Some(initial_ts),
    })?;
    report.runs_imported += 1;
    if used_legacy_initial {
        report.events_imported += 1;
    }

    for chunk in remaining.chunks(EVENT_BATCH_SIZE) {
        api.append_events(
            &run.id,
            &AppendEventsRequest {
                events: chunk.to_vec(),
            },
        )?;
        report.events_imported += chunk.len();
    }

    let notes = load_notes(conn, &run.id)?;
    for note in notes {
        api.upsert_note(
            &run.id,
            &note.id,
            &UpsertNoteRequest {
                path: note.path,
                kind: note.kind,
                body: note.body,
                base_revision: 0,
            },
        )?;
        report.notes_imported += 1;
    }

    let roll_call = load_roll_call(conn, &run.id)?;
    if let Some(ref rc) = roll_call {
        api.upsert_roll_call(
            &run.id,
            &UpsertRollCallRequest {
                data: rc.clone(),
                base_revision: 0,
            },
        )?;
    }

    let ratings = load_ratings(conn, &run.id)?;
    if !ratings.is_empty() {
        api.update_ratings(
            &run.id,
            &UpdateRatingsRequest {
                ratings: ratings.clone(),
            },
        )?;
        report.ratings_imported += ratings.len();
    }

    if let Some(completed_at) = run.completed_at {
        let summary = build_finish_summary(
            &parsed_template,
            roll_call.as_ref(),
            run,
            &events,
            completed_at,
        )?;
        api.finish_run(
            &run.id,
            &FinishRunRequest {
                completed_at: Some(completed_at),
                summary,
            },
        )?;
    }

    Ok(ImportedRunState { ratings })
}

fn resume_existing_run(
    import: &RunImport<'_>,
    run: &LegacyRun,
    existing_snap: &RunSnapshot,
    last_import: Option<&ImportedRunState>,
    report: &mut ImportReport,
) -> ClientResult<ImportedRunState> {
    let RunImport { conn, api, .. } = *import;
    let events = load_events(conn, &run.id)?;
    let notes = load_notes(conn, &run.id)?;
    let roll_call = load_roll_call(conn, &run.id)?;
    let ratings = load_ratings(conn, &run.id)?;

    let existing_event_ids: HashSet<&str> =
        existing_snap.events.iter().map(|e| e.id.as_str()).collect();
    let missing_events: Vec<AppendEventItem> = events
        .iter()
        .filter(|e| !existing_event_ids.contains(e.id.as_str()))
        .map(|e| AppendEventItem {
            id: e.id.clone(),
            path: e.path.clone(),
            event_type: e.event_type.clone(),
            timestamp: e.timestamp,
        })
        .collect();

    let existing_note_ids: HashSet<&str> =
        existing_snap.notes.iter().map(|n| n.id.as_str()).collect();
    let missing_notes: Vec<LegacyNote> = notes
        .into_iter()
        .filter(|n| !existing_note_ids.contains(n.id.as_str()))
        .collect();

    let needs_roll_call = roll_call.is_some() && existing_snap.roll_call.is_none();

    let plan = plan_ratings(
        ratings,
        &existing_snap.ratings,
        last_import.map_or(&[], |last| last.ratings.as_slice()),
        import.force,
    );
    if plan.kept_on_server > 0 {
        report.skipped_conflicts.push(ImportConflict {
            item: format!("run {}", run.id),
            reason: format!(
                "{} rating(s) were changed on the server since the last import",
                plan.kept_on_server
            ),
        });
    }
    let missing_ratings = plan.to_send;
    let state = ImportedRunState {
        ratings: plan.imported,
    };

    let needs_finish = run.completed_at.is_some() && existing_snap.run.completed_at.is_none();

    let anything_missing = !missing_events.is_empty()
        || !missing_notes.is_empty()
        || needs_roll_call
        || !missing_ratings.is_empty()
        || needs_finish;

    if !anything_missing {
        report.runs_skipped += 1;
        return Ok(state);
    }

    // A finished run still takes notes, but nothing else.
    let only_notes = missing_events.is_empty() && !needs_roll_call && missing_ratings.is_empty();
    if existing_snap.run.completed_at.is_some() && !only_notes {
        return Err(ClientError::RunFinished(format!(
            "run {} is already completed on server with missing items",
            run.id
        )));
    }

    for chunk in missing_events.chunks(EVENT_BATCH_SIZE) {
        api.append_events(
            &run.id,
            &AppendEventsRequest {
                events: chunk.to_vec(),
            },
        )?;
        report.events_imported += chunk.len();
    }

    for note in missing_notes {
        api.upsert_note(
            &run.id,
            &note.id,
            &UpsertNoteRequest {
                path: note.path,
                kind: note.kind,
                body: note.body,
                base_revision: 0,
            },
        )?;
        report.notes_imported += 1;
    }

    if needs_roll_call && let Some(ref rc) = roll_call {
        api.upsert_roll_call(
            &run.id,
            &UpsertRollCallRequest {
                data: rc.clone(),
                base_revision: 0,
            },
        )?;
    }

    if !missing_ratings.is_empty() {
        api.update_ratings(
            &run.id,
            &UpdateRatingsRequest {
                ratings: missing_ratings.clone(),
            },
        )?;
        report.ratings_imported += missing_ratings.len();
    }

    if needs_finish && let Some(completed_at) = run.completed_at {
        let parsed_template = parse_meeting_yaml(&existing_snap.run.resolved_template_yaml)?;
        let summary = build_finish_summary(
            &parsed_template,
            roll_call.as_ref(),
            run,
            &events,
            completed_at,
        )?;
        api.finish_run(
            &run.id,
            &FinishRunRequest {
                completed_at: Some(completed_at),
                summary,
            },
        )?;
    }

    report.runs_imported += 1;
    Ok(state)
}

struct RatingPlan {
    to_send: Vec<RatingUpdate>,
    /// Scores this folder is known to have contributed once `to_send` is saved.
    imported: Vec<RatingUpdate>,
    kept_on_server: usize,
}

/// Sends a score only when the server still holds what this folder last sent (or nothing, the
/// first time). Anything else was changed there, and is kept unless `force` is set.
fn plan_ratings(
    local: Vec<RatingUpdate>,
    server: &[RunRating],
    last: &[RatingUpdate],
    force: bool,
) -> RatingPlan {
    let mut plan = RatingPlan {
        to_send: Vec::new(),
        imported: Vec::new(),
        kept_on_server: 0,
    };
    for rating in local {
        let on_server = server
            .iter()
            .find(|r| r.path == rating.path && r.participant == rating.participant)
            .map(|r| r.score);
        let last_sent = last
            .iter()
            .find(|r| r.path == rating.path && r.participant == rating.participant);
        if on_server == rating.score {
            plan.imported.push(rating);
        } else if force || on_server == last_sent.and_then(|r| r.score) {
            plan.to_send.push(rating.clone());
            plan.imported.push(rating);
        } else {
            plan.kept_on_server += 1;
            plan.imported.extend(last_sent.cloned());
        }
    }
    plan
}

/// Discovers `<folder>/meetings/*.yaml` and `*.yml`, preferring `.yaml` over `.yml` for the same stem.
fn discover_workspace_templates(folder: &Path) -> ClientResult<BTreeMap<String, PathBuf>> {
    let meetings_dir = folder.join("meetings");
    if !meetings_dir.is_dir() {
        return Err(ClientError::InvalidInput(format!(
            "meetings directory not found at {}",
            meetings_dir.display()
        )));
    }
    let mut chosen: BTreeMap<String, (bool, PathBuf)> = BTreeMap::new();
    for entry in fs::read_dir(&meetings_dir)? {
        let entry = entry?;
        let path = entry.path();
        if !entry.file_type()?.is_file() {
            continue;
        }
        let Some(ext) = path.extension().and_then(|e| e.to_str()) else {
            continue;
        };
        let is_yaml = match ext {
            "yaml" => true,
            "yml" => false,
            _ => continue,
        };
        let Some(stem) = path.file_stem().and_then(|s| s.to_str()) else {
            continue;
        };
        let should_replace = match chosen.get(stem) {
            None => true,
            Some((existing_is_yaml, _)) => is_yaml && !*existing_is_yaml,
        };
        if should_replace {
            chosen.insert(stem.to_owned(), (is_yaml, path));
        }
    }

    Ok(chosen
        .into_iter()
        .map(|(stem, (_, path))| (stem, path))
        .collect())
}

fn table_exists(conn: &Connection, table: &str) -> ClientResult<bool> {
    let mut stmt =
        conn.prepare("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?1 LIMIT 1")?;
    let exists = stmt.exists(params![table])?;
    Ok(exists)
}

fn load_template_snapshots(conn: &Connection) -> ClientResult<HashMap<String, String>> {
    if !table_exists(conn, "template_snapshots")? {
        return Ok(HashMap::new());
    }
    let mut stmt = conn.prepare("SELECT hash, content FROM template_snapshots")?;
    let rows = stmt.query_map([], |r| Ok((r.get::<_, String>(0)?, r.get::<_, String>(1)?)))?;
    let mut out = HashMap::new();
    for row in rows {
        let (hash, content) = row?;
        out.insert(hash, content);
    }
    Ok(out)
}

fn load_raw_runs(conn: &Connection) -> ClientResult<Vec<RawLegacyRun>> {
    let mut stmt = conn.prepare(
        "SELECT id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at
         FROM meeting_runs
         ORDER BY rowid ASC",
    )?;
    let rows = stmt.query_map([], |r| {
        Ok(RawLegacyRun {
            id: r.get(0)?,
            template_id: r.get(1)?,
            template_hash: r.get(2)?,
            started_at_raw: r.get(3)?,
            duration_minutes: r.get(4)?,
            active_path: r.get(5)?,
            completed_at_raw: r.get(6)?,
        })
    })?;
    let mut out = Vec::new();
    for row in rows {
        out.push(row?);
    }
    Ok(out)
}

fn load_events(conn: &Connection, run_id: &str) -> ClientResult<Vec<LegacyEvent>> {
    if !table_exists(conn, "timing_events")? {
        return Ok(Vec::new());
    }
    let mut stmt = conn.prepare(
        "SELECT id, path, event_type, timestamp
         FROM timing_events
         WHERE run_id = ?1
         ORDER BY rowid ASC",
    )?;
    let rows = stmt.query_map(params![run_id], |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, String>(1)?,
            r.get::<_, String>(2)?,
            r.get::<_, String>(3)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (id, path, event_type, timestamp) = row?;
        out.push(LegacyEvent {
            id,
            path,
            event_type,
            timestamp: parse_legacy_ts(&timestamp)?,
        });
    }
    Ok(out)
}

fn load_notes(conn: &Connection, run_id: &str) -> ClientResult<Vec<LegacyNote>> {
    if !table_exists(conn, "run_notes")? {
        return Ok(Vec::new());
    }
    let mut stmt = conn.prepare(
        "SELECT id, path, kind, body
         FROM run_notes
         WHERE run_id = ?1
         ORDER BY rowid ASC",
    )?;
    let rows = stmt.query_map(params![run_id], |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, Option<String>>(1)?,
            r.get::<_, String>(2)?,
            r.get::<_, String>(3)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (id, path, kind, body) = row?;
        out.push(LegacyNote {
            id,
            path,
            kind,
            body,
        });
    }
    Ok(out)
}

fn load_roll_call(conn: &Connection, run_id: &str) -> ClientResult<Option<RollCallData>> {
    if !table_exists(conn, "run_roll_call")? {
        return Ok(None);
    }
    let mut stmt = conn.prepare("SELECT data FROM run_roll_call WHERE run_id = ?1")?;
    let mut rows = stmt.query(params![run_id])?;
    let Some(row) = rows.next()? else {
        return Ok(None);
    };
    let raw: String = row.get(0)?;
    let data: RollCallData = serde_json::from_str(&raw)
        .map_err(|e| ClientError::InvalidInput(format!("decode legacy roll call JSON: {e}")))?;
    Ok(Some(data))
}

fn load_ratings(conn: &Connection, run_id: &str) -> ClientResult<Vec<RatingUpdate>> {
    if !table_exists(conn, "run_ratings")? {
        return Ok(Vec::new());
    }
    let mut stmt = conn.prepare(
        "SELECT path, participant, score
         FROM run_ratings
         WHERE run_id = ?1
         ORDER BY rowid ASC",
    )?;
    let rows = stmt.query_map(params![run_id], |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, String>(1)?,
            r.get::<_, i32>(2)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (path, participant, score) = row?;
        out.push(RatingUpdate {
            path,
            participant,
            score: Some(score),
        });
    }
    Ok(out)
}

fn split_initial_event(
    run: &LegacyRun,
    template: &done_when_core::MeetingTemplate,
    events: &[LegacyEvent],
) -> (String, String, DateTime<Utc>, Vec<AppendEventItem>, bool) {
    if let Some(idx) = events.iter().position(|e| e.event_type == "activated") {
        let init = &events[idx];
        let remaining = events
            .iter()
            .enumerate()
            .filter(|(i, _)| *i != idx)
            .map(|(_, e)| AppendEventItem {
                id: e.id.clone(),
                path: e.path.clone(),
                event_type: e.event_type.clone(),
                timestamp: e.timestamp,
            })
            .collect();
        return (
            init.id.clone(),
            init.path.clone(),
            init.timestamp,
            remaining,
            true,
        );
    }
    let fallback_path = run
        .active_path
        .clone()
        .or_else(|| {
            template
                .sections
                .first()
                .and_then(|s| s.items.first().map(|i| i.path.clone()))
        })
        .unwrap_or_else(|| "section/section".into());
    let remaining = events
        .iter()
        .map(|e| AppendEventItem {
            id: e.id.clone(),
            path: e.path.clone(),
            event_type: e.event_type.clone(),
            timestamp: e.timestamp,
        })
        .collect();
    (
        format!("{}-init", run.id),
        fallback_path,
        run.started_at,
        remaining,
        false,
    )
}

fn build_finish_summary(
    template: &done_when_core::MeetingTemplate,
    roll_call: Option<&RollCallData>,
    run: &LegacyRun,
    events: &[LegacyEvent],
    completed_at: DateTime<Utc>,
) -> ClientResult<FinishSummary> {
    let core_rc = roll_call.map(|rc| CoreRollCall {
        original: rc.original.clone(),
        present: rc.present.clone(),
        additional: rc.additional.clone(),
    });
    let materialized = applying_roll_call(template, core_rc.as_ref(), &run.id);
    let mut core_events = Vec::with_capacity(events.len());
    for ev in events {
        core_events.push(CoreTimingEvent {
            id: ev.id.clone(),
            run_id: run.id.clone(),
            path: ev.path.clone(),
            event_type: parse_event_type(&ev.event_type)?,
            timestamp: ev.timestamp,
        });
    }
    let completed = get_completed_paths(&core_events);
    let pacing = compute_pacing(
        &materialized,
        &core_events,
        &completed,
        completed_at,
        run.started_at,
    );
    let section_elapsed_seconds = pacing
        .sections
        .iter()
        .map(|s| (s.slug.clone(), ms_to_seconds(s.elapsed_ms)))
        .collect();
    let leaf_elapsed_seconds = pacing
        .todo_allocations
        .iter()
        .map(|(path, alloc)| (path.clone(), ms_to_seconds(alloc.elapsed_ms)))
        .collect();
    Ok(FinishSummary {
        actual_duration_seconds: ms_to_seconds(pacing.elapsed_ms),
        section_elapsed_seconds,
        leaf_elapsed_seconds,
    })
}

fn ms_to_seconds(ms: f64) -> i64 {
    (ms / 1000.0).round().max(0.0) as i64
}

fn parse_event_type(raw: &str) -> ClientResult<TimingEventType> {
    match raw {
        "activated" => Ok(TimingEventType::Activated),
        "deactivated" => Ok(TimingEventType::Deactivated),
        "completed" => Ok(TimingEventType::Completed),
        "uncompleted" => Ok(TimingEventType::Uncompleted),
        other => Err(ClientError::InvalidInput(format!(
            "invalid legacy event_type: {other}"
        ))),
    }
}

fn parse_legacy_ts(raw: &str) -> ClientResult<DateTime<Utc>> {
    if let Ok(dt) = DateTime::parse_from_rfc3339(raw) {
        return Ok(dt.with_timezone(&Utc));
    }
    if let Ok(naive) = NaiveDateTime::parse_from_str(raw, "%Y-%m-%d %H:%M:%S") {
        return Ok(naive.and_utc());
    }
    Err(ClientError::InvalidInput(format!(
        "invalid legacy timestamp {raw:?}"
    )))
}

fn load_import_state(path: &Path) -> ClientResult<ImportStateFile> {
    let raw = match fs::read(path) {
        Ok(raw) => raw,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
            return Ok(ImportStateFile::default());
        }
        Err(err) => return Err(err.into()),
    };
    serde_json::from_slice(&raw).map_err(|e| {
        ClientError::InvalidInput(format!("read import record {}: {e}", path.display()))
    })
}

fn save_import_state(path: &Path, state: &ImportStateFile) -> ClientResult<()> {
    let json = serde_json::to_vec_pretty(state)
        .map_err(|e| ClientError::InvalidInput(format!("encode import record: {e}")))?;
    write_private_file(path, &json)
}
