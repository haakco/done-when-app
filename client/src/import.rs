//! Idempotent importer for existing Meeting HUD workspaces (`meetings/*.yaml` + `meeting-hud.db`).

use std::collections::{BTreeMap, HashMap};
use std::fs;
use std::path::Path;

use chrono::{DateTime, NaiveDateTime, Utc};
use chrono_tz::Tz;
use done_when_core::{
    RollCall as CoreRollCall, TimingEvent as CoreTimingEvent, TimingEventType, applying_roll_call,
    compute_pacing, get_completed_paths, parse_meeting_yaml, resolve_meeting_yaml,
};
use rusqlite::{Connection, OpenFlags, params};

use crate::api::MeetingApiClient;
use crate::dto::{
    AppendEventItem, AppendEventsRequest, CreateRunRequest, FinishRunRequest, FinishSummary,
    RatingUpdate, RollCallData, SaveMeetingTypeRequest, UpdateRatingsRequest, UpsertNoteRequest,
    UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::sync::sha256_hex;

const EVENT_BATCH_SIZE: usize = 500;

/// Counts returned after importing a Meeting HUD workspace.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ImportReport {
    pub types_imported: usize,
    pub types_skipped: usize,
    pub runs_imported: usize,
    pub runs_skipped: usize,
    pub events_imported: usize,
    pub notes_imported: usize,
    pub ratings_imported: usize,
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
/// `<folder>/meeting-hud.db` into the API server. Safe to re-run without duplicating writes.
pub fn import_workspace(
    folder: &Path,
    api: &MeetingApiClient,
    tz: Tz,
) -> ClientResult<ImportReport> {
    let mut report = ImportReport::default();
    let templates = load_workspace_templates(folder)?;
    let existing_types: HashMap<String, (String, String)> = api
        .list_meeting_types()?
        .types
        .into_iter()
        .map(|t| (t.id, (t.content_hash, t.title)))
        .collect();

    for (id, yaml_content) in &templates {
        let parsed = parse_meeting_yaml(yaml_content)?;
        let hash = sha256_hex(yaml_content);
        if let Some((existing_hash, existing_title)) = existing_types.get(id)
            && existing_hash == &hash
            && existing_title == &parsed.title
        {
            report.types_skipped += 1;
            continue;
        }
        api.save_meeting_type(
            id,
            &SaveMeetingTypeRequest {
                title: parsed.title,
                yaml_content: yaml_content.clone(),
            },
        )?;
        report.types_imported += 1;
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
    let runs = load_runs(&conn)?;

    for run in runs {
        match api.get_run(&run.id, Some(0)) {
            Ok(_) => {
                report.runs_skipped += 1;
                continue;
            }
            Err(ClientError::NotFound(_)) => {}
            Err(err) => return Err(err),
        }

        let raw_yaml = snapshots
            .get(&run.template_hash)
            .or_else(|| templates.get(&run.template_id))
            .ok_or_else(|| {
                ClientError::NotFound(format!(
                    "template snapshot {} / template {} not found for run {}",
                    run.template_hash, run.template_id, run.id
                ))
            })?;
        let resolved_yaml = resolve_meeting_yaml(raw_yaml, run.started_at, tz)?;
        let parsed_template = parse_meeting_yaml(&resolved_yaml)?;

        let events = load_events(&conn, &run.id)?;
        let (initial_id, initial_path, initial_ts, remaining, used_legacy_initial) =
            split_initial_event(&run, &parsed_template, &events);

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

        let notes = load_notes(&conn, &run.id)?;
        for note in notes {
            api.upsert_note(
                &run.id,
                &note.id,
                &UpsertNoteRequest {
                    path: note.path,
                    kind: note.kind,
                    body: note.body,
                    revision: 1,
                },
            )?;
            report.notes_imported += 1;
        }

        let roll_call = load_roll_call(&conn, &run.id)?;
        if let Some(ref rc) = roll_call {
            api.upsert_roll_call(
                &run.id,
                &UpsertRollCallRequest {
                    data: rc.clone(),
                    revision: 1,
                },
            )?;
        }

        let ratings = load_ratings(&conn, &run.id)?;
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
                &run,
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
    }

    Ok(report)
}

/// Reads `<folder>/meetings/*.yaml` and `*.yml`, preferring `.yaml` over `.yml` for the same stem.
fn load_workspace_templates(folder: &Path) -> ClientResult<BTreeMap<String, String>> {
    let meetings_dir = folder.join("meetings");
    if !meetings_dir.is_dir() {
        return Err(ClientError::InvalidInput(format!(
            "meetings directory not found at {}",
            meetings_dir.display()
        )));
    }
    let mut chosen: BTreeMap<String, (bool, std::path::PathBuf)> = BTreeMap::new();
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

    let mut templates = BTreeMap::new();
    for (stem, (_, path)) in chosen {
        let content = fs::read_to_string(&path)?;
        templates.insert(stem, content);
    }
    Ok(templates)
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

fn load_runs(conn: &Connection) -> ClientResult<Vec<LegacyRun>> {
    let mut stmt = conn.prepare(
        "SELECT id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at
         FROM meeting_runs
         ORDER BY rowid ASC",
    )?;
    let rows = stmt.query_map([], |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, String>(1)?,
            r.get::<_, String>(2)?,
            r.get::<_, String>(3)?,
            r.get::<_, i32>(4)?,
            r.get::<_, Option<String>>(5)?,
            r.get::<_, Option<String>>(6)?,
        ))
    })?;
    let mut out = Vec::new();
    for row in rows {
        let (
            id,
            template_id,
            template_hash,
            started_at,
            duration_minutes,
            active_path,
            completed_at,
        ) = row?;
        out.push(LegacyRun {
            id,
            template_id,
            template_hash,
            started_at: parse_legacy_ts(&started_at)?,
            duration_minutes,
            active_path,
            completed_at: completed_at.as_deref().map(parse_legacy_ts).transpose()?,
        });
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
