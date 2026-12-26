//! Meeting HUD commands backed by `done-when-core` and `done-when-client`.

use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use done_when_client::dto::{
    CreateRunRequest, FinishSummary, MeetingType, MeetingTypeSummary, RollCallData,
    RunNote as DtoRunNote, RunRating as DtoRunRating, TimingEvent as DtoTimingEvent,
};
use done_when_client::import::{ImportConflict, ImportFailure, ImportOptions};
use done_when_client::{
    ClientError, FlushReport, LocalRunSnapshot, OutboxOpKind, SyncClient,
    import_workspace_with_options,
};
use done_when_core::{
    ExportInput, MeetingRunSummary, MeetingTemplate, NoteKind, RollCall as CoreRollCall,
    RunNote as CoreRunNote, TimingEvent as CoreTimingEvent, TimingEventType, applying_roll_call,
    compute_pacing, content_hash, get_completed_paths, materialize_participants,
    parse_meeting_yaml, parse_meeting_yaml_at, render_markdown, resolve_meeting_yaml,
};
use serde::Serialize;
use uuid::Uuid;

use crate::context::Context;
use crate::error::{CliError, CliResult};
use crate::report::Report;

/// Longest meeting the server accepts: one week.
const MAX_DURATION_MINUTES: i32 = 10_080;

/// Whether a change saved on this device also reached the server.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SyncOutcome {
    pub pending_ops: usize,
    /// Why changes still wait on this device.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sync_error: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub parked_ops: Vec<ParkedOpSummary>,
    #[serde(skip)]
    needs_sign_in: bool,
}

impl SyncOutcome {
    fn of(sync: &SyncClient) -> CliResult<Self> {
        let pending_ops = sync.pending_outbox_count()?;
        let flush = sync.last_flush().filter(|_| pending_ops > 0);
        Ok(Self {
            pending_ops,
            sync_error: flush.and_then(|flush| flush.last_error.clone()),
            parked_ops: collect_parked_ops(sync)?,
            needs_sign_in: flush.is_some_and(|flush| flush.needs_sign_in),
        })
    }

    fn badge(&self) -> String {
        match (self.parked_ops.len(), self.pending_ops) {
            (0, 0) => "synced".to_owned(),
            (0, pending) => format!("pending: {pending}"),
            (parked, 0) => format!("refused/parked: {parked}"),
            (parked, pending) => format!("refused/parked: {parked}, pending: {pending}"),
        }
    }

    fn append_text(&self, out: &mut String) {
        if self.pending_ops > 0 {
            out.push_str(&format!(
                "\nSaved on this device only: {} change(s) wait to be sent",
                self.pending_ops
            ));
            if let Some(error) = &self.sync_error {
                out.push_str(&format!(" ({error})"));
            }
        }
        append_parked_ops_text(out, &self.parked_ops);
    }

    /// Work that waits for the network is a success; work the server refused is not.
    fn check(&self) -> CliResult<()> {
        if self.needs_sign_in {
            return Err(CliError::Usage(format!(
                "not signed in: {} change(s) are saved on this device only; run `done-when login`, then `done-when meeting claim`",
                self.pending_ops
            )));
        }
        check_parked_ops(&self.parked_ops)
    }
}

/// List of meeting types (local cache or server).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTypesReport {
    pub types: Vec<MeetingTypeSummary>,
}

impl Report for MeetingTypesReport {
    fn text(&self) -> String {
        if self.types.is_empty() {
            return "No meeting types yet.".to_owned();
        }
        self.types
            .iter()
            .map(|t| format!("{:<24} v{:<3} {}", t.id, t.version, t.title))
            .collect::<Vec<_>>()
            .join("\n")
    }
}

/// Full details of one meeting type (show / save).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTypeDetailReport {
    #[serde(rename = "type")]
    pub meeting_type: MeetingType,
    /// What became of a save; absent when the type was only read.
    #[serde(flatten, skip_serializing_if = "Option::is_none")]
    pub sync: Option<SyncOutcome>,
}

impl MeetingTypeDetailReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        self.sync.as_ref().map_or(Ok(()), SyncOutcome::check)
    }
}

impl Report for MeetingTypeDetailReport {
    fn text(&self) -> String {
        let mut out = format!(
            "{} — {} (v{}, hash {})\n{}",
            self.meeting_type.id,
            self.meeting_type.title,
            self.meeting_type.version,
            short_hash(&self.meeting_type.content_hash),
            self.meeting_type.yaml_content
        );
        if let Some(sync) = &self.sync {
            sync.append_text(&mut out);
        }
        out
    }
}

/// Exported raw YAML for a meeting type.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingExportReport {
    pub id: String,
    pub yaml_content: String,
}

impl Report for MeetingExportReport {
    fn text(&self) -> String {
        self.yaml_content.clone()
    }
}

/// Confirmation of meeting type deletion.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingDeleteReport {
    pub id: String,
    pub deleted: bool,
    #[serde(flatten)]
    pub sync: SyncOutcome,
}

impl MeetingDeleteReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        self.sync.check()
    }
}

impl Report for MeetingDeleteReport {
    fn text(&self) -> String {
        let mut out = format!("Deleted meeting type {}", self.id);
        self.sync.append_text(&mut out);
        out
    }
}

/// Result of starting a meeting run.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingStartReport {
    pub run_id: String,
    pub template_id: String,
    pub title: String,
    pub started_at: DateTime<Utc>,
    pub duration_minutes: i32,
    pub active_path: String,
    #[serde(flatten)]
    pub sync: SyncOutcome,
}

impl MeetingStartReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        self.sync.check()
    }
}

impl Report for MeetingStartReport {
    fn text(&self) -> String {
        let mut out = format!(
            "Started {} ({})\nRun ID: {}\nDuration: {}m · Active: {} · {}",
            self.title,
            self.template_id,
            self.run_id,
            self.duration_minutes,
            self.active_path,
            self.sync.badge()
        );
        self.sync.append_text(&mut out);
        out
    }
}

/// Result of finishing a meeting run.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingFinishReport {
    pub run_id: String,
    pub completed_at: DateTime<Utc>,
    pub actual_duration_seconds: i64,
    #[serde(flatten)]
    pub sync: SyncOutcome,
}

impl MeetingFinishReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        self.sync.check()
    }
}

impl Report for MeetingFinishReport {
    fn text(&self) -> String {
        let mins = self.actual_duration_seconds / 60;
        let secs = self.actual_duration_seconds % 60;
        let mut out = format!(
            "Finished meeting run {} ({}m {:02}s) · {}",
            self.run_id,
            mins,
            secs,
            self.sync.badge()
        );
        self.sync.append_text(&mut out);
        out
    }
}

/// Rendered Markdown summary for a meeting run.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingSummaryReport {
    pub run_id: String,
    pub template_id: String,
    pub markdown: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub parked_ops: Vec<ParkedOpSummary>,
}

impl MeetingSummaryReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        check_parked_ops(&self.parked_ops)
    }
}

impl Report for MeetingSummaryReport {
    fn text(&self) -> String {
        self.markdown.clone()
    }
}

/// Counts and per-item failures returned after importing a Meeting HUD workspace.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingImportReport {
    pub types_imported: usize,
    pub types_skipped: usize,
    pub runs_imported: usize,
    pub runs_skipped: usize,
    pub events_imported: usize,
    pub notes_imported: usize,
    pub ratings_imported: usize,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub skipped_conflicts: Vec<ImportConflict>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub failed_types: Vec<ImportFailure>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub failed_runs: Vec<ImportFailure>,
}

impl MeetingImportReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        if !self.failed_types.is_empty() || !self.failed_runs.is_empty() {
            return Err(CliError::Usage(format!(
                "import finished with {} failed type(s) and {} failed run(s)",
                self.failed_types.len(),
                self.failed_runs.len()
            )));
        }
        if !self.skipped_conflicts.is_empty() {
            return Err(CliError::Usage(format!(
                "{} item(s) were left as they are on the server; run the import again with `--force` to use this folder's version",
                self.skipped_conflicts.len()
            )));
        }
        Ok(())
    }
}

impl Report for MeetingImportReport {
    fn text(&self) -> String {
        let mut lines = vec![format!(
            "Imported {} type(s) ({} skipped), {} run(s) ({} skipped), {} event(s), {} note(s), {} rating(s).",
            self.types_imported,
            self.types_skipped,
            self.runs_imported,
            self.runs_skipped,
            self.events_imported,
            self.notes_imported,
            self.ratings_imported
        )];
        for conflict in &self.skipped_conflicts {
            lines.push(format!("Skipped {}: {}", conflict.item, conflict.reason));
        }
        for failure in &self.failed_types {
            lines.push(format!("Failed type {}: {}", failure.item, failure.error));
        }
        for failure in &self.failed_runs {
            lines.push(format!("Failed run {}: {}", failure.item, failure.error));
        }
        lines.join("\n")
    }
}

/// Result of flushing the offline outbox and pulling library state.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingSyncReport {
    pub flushed: usize,
    pub remaining: usize,
    pub parked: usize,
    pub online: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_error: Option<String>,
    pub types_count: usize,
    pub runs_count: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pulled_run_id: Option<String>,
    /// Unsent changes on this computer that belong to no recorded account.
    pub unassigned: usize,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub parked_ops: Vec<ParkedOpSummary>,
}

impl MeetingSyncReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        check_parked_ops(&self.parked_ops)?;
        if self.remaining > 0 {
            return Err(CliError::Usage(format!(
                "{} change(s) are still saved on this device only",
                self.remaining
            )));
        }
        if self.unassigned > 0 {
            return Err(CliError::Usage(unassigned_message(self.unassigned)));
        }
        Ok(())
    }
}

impl Report for MeetingSyncReport {
    fn text(&self) -> String {
        let status = if !self.online {
            format!("offline (pending: {})", self.remaining)
        } else if self.parked > 0 {
            format!("refused/parked: {}", self.parked)
        } else if self.remaining > 0 {
            format!("pending: {}", self.remaining)
        } else if self.unassigned > 0 {
            format!(
                "incomplete (not assigned to an account: {})",
                self.unassigned
            )
        } else {
            "synced".to_owned()
        };
        let mut line = format!(
            "Sync {status} · flushed {} · {} type(s) · {} run(s)",
            self.flushed, self.types_count, self.runs_count
        );
        if self.remaining > 0 && self.parked > 0 {
            line.push_str(&format!(" · pending {}", self.remaining));
        }
        if let Some(ref run_id) = self.pulled_run_id {
            line.push_str(&format!(" · pulled {run_id}"));
        }
        if let Some(ref err) = self.last_error {
            line.push_str(&format!("\nLast error: {err}"));
        }
        append_parked_ops_text(&mut line, &self.parked_ops);
        line
    }
}

/// One parked outbox operation displayed by `done-when meeting outbox list`.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ParkedOpSummary {
    pub id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub run_id: Option<String>,
    pub op_kind: String,
    pub attempts: i64,
    pub created_at: DateTime<Utc>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_error: Option<String>,
    /// What a refused note says, so its text is never out of reach.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
}

/// Unsent changes that were assigned to the account or owner link in use.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingClaimReport {
    pub claimed: usize,
    pub sync: Option<MeetingSyncReport>,
}

impl MeetingClaimReport {
    pub fn check_outcome(&self) -> CliResult<()> {
        self.sync
            .as_ref()
            .map_or(Ok(()), MeetingSyncReport::check_outcome)
    }
}

impl Report for MeetingClaimReport {
    fn text(&self) -> String {
        match &self.sync {
            Some(sync) => format!("Added {} change(s).\n{}", self.claimed, sync.text()),
            None => "Nothing to add: every change here already belongs to an account.".to_owned(),
        }
    }
}

/// List of parked outbox operations.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingOutboxListReport {
    /// Changes that wait for the server; they are sent by the next command.
    pub pending: usize,
    pub parked: Vec<ParkedOpSummary>,
}

impl Report for MeetingOutboxListReport {
    fn text(&self) -> String {
        let waiting =
            (self.pending > 0).then(|| format!("{} change(s) wait to be sent.", self.pending));
        if self.parked.is_empty() {
            return waiting.unwrap_or_else(|| "No parked outbox operations.".to_owned());
        }
        self.parked
            .iter()
            .map(|op| {
                let run = op.run_id.as_deref().unwrap_or("-");
                let err = op.last_error.as_deref().unwrap_or("unknown error");
                let mut line = format!(
                    "#{} [{}] run={} ({} attempts): {}",
                    op.id, op.op_kind, run, op.attempts, err
                );
                if let Some(text) = &op.text {
                    line.push_str("\n    ");
                    line.push_str(&text.replace('\n', "\n    "));
                }
                line
            })
            .chain(waiting)
            .collect::<Vec<_>>()
            .join("\n")
    }
}

/// Confirmation of discarding a parked outbox operation.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingOutboxDiscardReport {
    pub id: i64,
    pub discarded: bool,
}

impl Report for MeetingOutboxDiscardReport {
    fn text(&self) -> String {
        format!("Discarded parked outbox operation #{}", self.id)
    }
}

/// List all meeting types after a sync, so what is listed is also usable offline.
pub fn list_types(ctx: &Context) -> CliResult<MeetingTypesReport> {
    let mut sync = ctx.meeting_sync_client()?;
    if sync.pending_outbox_count()? > 0 {
        sync.flush_outbox()?;
    }
    match sync.pull_library() {
        Ok(_) => {}
        Err(err) if err.is_network() => {}
        Err(err) => return Err(err.into()),
    }
    Ok(MeetingTypesReport {
        types: sync.list_local_types()?,
    })
}

/// Show one meeting type by ID (caching locally when fetched from server, without
/// overwriting unsent local edits or soft-deletes).
pub fn show_type(ctx: &Context, id: &str) -> CliResult<MeetingTypeDetailReport> {
    let mut sync = ctx.meeting_sync_client()?;
    match sync.pull_meeting_type(id) {
        Ok(meeting_type) => Ok(MeetingTypeDetailReport {
            meeting_type,
            sync: None,
        }),
        Err(err) if err.is_network() => {
            let local = load_live_local_type(&sync, id)?.ok_or(err)?;
            Ok(MeetingTypeDetailReport {
                meeting_type: local,
                sync: None,
            })
        }
        Err(err) => Err(err.into()),
    }
}

/// Validate and save a meeting type YAML file via the offline-first sync client.
pub fn save_type(ctx: &Context, id: &str, file: &Path) -> CliResult<MeetingTypeDetailReport> {
    let yaml_content = fs::read_to_string(file)
        .map_err(|e| CliError::Usage(format!("read {}: {e}", file.display())))?;
    let parsed = parse_meeting_yaml(&yaml_content)
        .map_err(|e| CliError::Usage(format!("invalid meeting YAML: {e}")))?;
    let mut sync = ctx.meeting_sync_client()?;
    let meeting_type = sync.save_meeting_type(id, &parsed.title, &yaml_content)?;
    Ok(MeetingTypeDetailReport {
        meeting_type,
        sync: Some(SyncOutcome::of(&sync)?),
    })
}

/// Export one meeting type as raw YAML (server first, local cache fallback when offline).
pub fn export_type(ctx: &Context, id: &str) -> CliResult<MeetingExportReport> {
    let sync = ctx.meeting_sync_client()?;
    match sync.api().export_meeting_type(id) {
        Ok(yaml_content) => Ok(MeetingExportReport {
            id: id.to_owned(),
            yaml_content,
        }),
        Err(err) if err.is_network() => {
            let local = load_live_local_type(&sync, id)?.ok_or(err)?;
            Ok(MeetingExportReport {
                id: id.to_owned(),
                yaml_content: local.yaml_content,
            })
        }
        Err(err) => Err(err.into()),
    }
}

/// Delete a meeting type via the offline-first sync client.
pub fn delete_type(ctx: &Context, id: &str) -> CliResult<MeetingDeleteReport> {
    let mut sync = ctx.meeting_sync_client()?;
    sync.delete_meeting_type(id)?;
    Ok(MeetingDeleteReport {
        id: id.to_owned(),
        deleted: true,
        sync: SyncOutcome::of(&sync)?,
    })
}

/// Start a new meeting run, fetching the latest agenda from the server when online
/// (and falling back to the local cache when offline or when local edits are pending).
pub fn start_run(
    ctx: &Context,
    type_id: &str,
    duration_override: Option<u32>,
    started_raw: Option<&str>,
    tz_raw: Option<&str>,
) -> CliResult<MeetingStartReport> {
    let tz = parse_tz(tz_raw)?;
    let started_at = parse_started(started_raw)?;
    let mut sync = ctx.meeting_sync_client()?;

    if sync.store().has_unsent_meeting_type_op(type_id)? {
        let _ = sync.flush_outbox();
    }

    let mt = match sync.pull_meeting_type(type_id) {
        Ok(latest) => latest,
        Err(err) if err.is_network() => load_live_local_type(&sync, type_id)?.ok_or(err)?,
        Err(err) => return Err(err.into()),
    };

    let resolved_yaml = resolve_meeting_yaml(&mt.yaml_content, started_at, tz)
        .map_err(|e| CliError::Usage(format!("resolve meeting YAML: {e}")))?;
    let parsed = parse_meeting_yaml_at(&resolved_yaml, started_at, tz)
        .map_err(|e| CliError::Usage(format!("parse resolved meeting YAML: {e}")))?;
    let run_id = Uuid::new_v4().to_string();
    let materialized = materialize_participants(&parsed, &run_id);

    let duration_minutes = duration_override.unwrap_or(materialized.duration_minutes);
    if duration_minutes == 0 {
        return Err(CliError::Usage(
            "duration must be at least 1 minute".to_owned(),
        ));
    }
    let duration_i32 = i32::try_from(duration_minutes)
        .ok()
        .filter(|minutes| *minutes <= MAX_DURATION_MINUTES)
        .ok_or_else(|| {
            CliError::Usage(format!(
                "duration must be at most {MAX_DURATION_MINUTES} minutes (one week)"
            ))
        })?;
    let initial_path = materialized
        .all_paths()
        .first()
        .copied()
        .ok_or_else(|| CliError::Usage("meeting template has no agenda items".to_owned()))?
        .to_owned();
    let initial_event_id = Uuid::new_v4().to_string();
    let template_hash = if mt.content_hash.is_empty() {
        content_hash(&mt.yaml_content)
    } else {
        mt.content_hash.clone()
    };

    let snap = sync.start_run(CreateRunRequest {
        id: run_id.clone(),
        template_id: mt.id.clone(),
        template_hash,
        resolved_template_yaml: resolved_yaml,
        started_at,
        duration_minutes: duration_i32,
        initial_event_id,
        initial_path: initial_path.clone(),
        initial_timestamp: Some(started_at),
    })?;
    Ok(MeetingStartReport {
        run_id: snap.run.id,
        template_id: mt.id,
        title: materialized.title,
        started_at: snap.run.started_at,
        duration_minutes: snap.run.duration_minutes,
        active_path: snap.run.active_path.unwrap_or(initial_path),
        sync: SyncOutcome::of(&sync)?,
    })
}

/// Finish a meeting run after pulling the latest server changes, computing elapsed seconds
/// via `done_when_core::compute_pacing`.
pub fn finish_run(ctx: &Context, run_id: Option<&str>) -> CliResult<MeetingFinishReport> {
    let mut sync = ctx.meeting_sync_client()?;
    let snap = load_run_snapshot(&mut sync, run_id)?;
    if let Some(completed_at) = snap.run.completed_at {
        return Err(CliError::Usage(format!(
            "meeting run {} is already finished ({})",
            snap.run.id,
            completed_at.to_rfc3339()
        )));
    }
    let now = sync.api().server_now();
    let summary = build_finish_summary(&snap, now)?;
    let actual_duration_seconds = summary.actual_duration_seconds;
    let finished = sync.finish_run(&snap.run.id, Some(now), summary)?;
    Ok(MeetingFinishReport {
        run_id: finished.id,
        completed_at: finished.completed_at.unwrap_or(now),
        actual_duration_seconds,
        sync: SyncOutcome::of(&sync)?,
    })
}

/// Render a meeting run's exact Markdown summary via `done_when_core::render_markdown`,
/// pulling latest server changes first when online.
pub fn summary(
    ctx: &Context,
    run_id: Option<&str>,
    tz_raw: Option<&str>,
) -> CliResult<MeetingSummaryReport> {
    let tz = parse_tz(tz_raw)?;
    let mut sync = ctx.meeting_sync_client()?;
    let snap = load_run_snapshot(&mut sync, run_id)?;
    let template = materialize_for_run(
        &snap.run.resolved_template_yaml,
        snap.roll_call.as_ref().map(|rc| &rc.data),
        &snap.run.id,
        snap.run.duration_minutes,
    )?;
    let core_events = to_core_events(&snap.events)?;
    let core_notes = to_core_notes(&snap.notes)?;
    let ratings = to_core_ratings(&snap.ratings);
    let run_summary = to_core_run_summary(&snap.run);
    let finished_at = snap.run.completed_at.unwrap_or_else(Utc::now);

    let markdown = render_markdown(&ExportInput {
        run: &run_summary,
        template: &template,
        events: &core_events,
        notes: &core_notes,
        ratings: &ratings,
        finished_at,
        wall_clock_tz: tz,
    });
    let parked_ops = collect_parked_ops(&sync)?;

    Ok(MeetingSummaryReport {
        run_id: snap.run.id,
        template_id: snap.run.template_id,
        markdown,
        parked_ops,
    })
}

/// Import a Meeting HUD workspace folder into the configured API server.
pub fn import(
    ctx: &Context,
    folder: &Path,
    tz_raw: &str,
    force: bool,
) -> CliResult<MeetingImportReport> {
    let tz = parse_tz(Some(tz_raw))?;
    let api = ctx.meeting_api_client()?;
    let options = ImportOptions {
        force,
        state_path: Some(ctx.config_dir.join("import-state.json")),
    };
    let report = import_workspace_with_options(folder, &api, tz, &options)?;
    Ok(MeetingImportReport {
        types_imported: report.types_imported,
        types_skipped: report.types_skipped,
        runs_imported: report.runs_imported,
        runs_skipped: report.runs_skipped,
        events_imported: report.events_imported,
        notes_imported: report.notes_imported,
        ratings_imported: report.ratings_imported,
        skipped_conflicts: report.skipped_conflicts,
        failed_types: report.failed_types,
        failed_runs: report.failed_runs,
    })
}

/// Flush offline outbox operations and pull library (and optional run snapshot).
pub fn sync_now(ctx: &Context, run_id: Option<&str>) -> CliResult<MeetingSyncReport> {
    let mut sync = ctx.meeting_sync_client()?;
    let flush = sync.flush_outbox()?;
    let mut online = flush.online;
    let mut last_error = flush.last_error;
    let mut pulled_run_id = None;

    let (types_count, runs_count) = match sync.pull_library() {
        Ok(view) => (
            view.types.len(),
            view.unfinished.len() + view.completed.len(),
        ),
        Err(err) if err.is_network() => {
            online = false;
            if last_error.is_none() {
                last_error = Some(err.to_string());
            }
            (
                sync.list_local_types()?.len(),
                sync.list_local_runs()?.len(),
            )
        }
        Err(err) => return Err(err.into()),
    };

    if let Some(id) = run_id {
        match sync.pull_run(id) {
            Ok(snap) => pulled_run_id = Some(snap.run.id),
            Err(err) if err.is_network() => {
                online = false;
                if last_error.is_none() {
                    last_error = Some(err.to_string());
                }
            }
            Err(err) => return Err(err.into()),
        }
    }

    let parked_ops = collect_parked_ops(&sync)?;
    Ok(MeetingSyncReport {
        flushed: flush.flushed,
        remaining: sync.pending_outbox_count()?,
        parked: parked_ops.len(),
        online,
        last_error,
        types_count,
        runs_count,
        pulled_run_id,
        unassigned: count_unassigned(ctx)?,
        parked_ops,
    })
}

fn count_unassigned(ctx: &Context) -> CliResult<usize> {
    Ok(ctx.unassigned_work()?.iter().map(|work| work.unsent).sum())
}

fn unassigned_message(unsent: usize) -> String {
    format!(
        "{unsent} meeting change(s) on this computer were made before an account was recorded, so they have not been sent; run `done-when meeting claim` to add them to the account in use"
    )
}

/// Warning for commands that would otherwise look complete while older work waits here.
pub fn unassigned_warning(ctx: &Context) -> CliResult<Option<String>> {
    let unsent = count_unassigned(ctx)?;
    Ok((unsent > 0).then(|| unassigned_message(unsent)))
}

/// Assigns changes made before an account was recorded to the owner link or account in use,
/// after a person confirms they are theirs, and sends them.
pub fn claim(
    ctx: &Context,
    yes: bool,
    input: &mut dyn std::io::BufRead,
    prompt: &mut dyn std::io::Write,
) -> CliResult<MeetingClaimReport> {
    let found = ctx.unassigned_work()?;
    let claimed = found.iter().map(|work| work.unsent).sum();
    if claimed == 0 {
        return Ok(MeetingClaimReport {
            claimed,
            sync: None,
        });
    }
    if !ctx.has_owner()? {
        return Err(CliError::Usage(
            "sign in first with `done-when login` (or pass --owner-token), then run `done-when meeting claim` again"
                .to_owned(),
        ));
    }
    let question = format!(
        "Add {claimed} unsent meeting change(s) made on this computer to the account you are using now on {}? Only do this if they are yours.",
        ctx.host
    );
    if !yes && !crate::ops::confirm(&question, input, prompt)? {
        return Err(CliError::Usage(
            "nothing was changed; pass --yes to add them without this question".to_owned(),
        ));
    }
    let mut store = ctx.meeting_local_store()?;
    for work in &found {
        store.claim_unassigned(&work.path)?;
    }
    drop(store);
    Ok(MeetingClaimReport {
        claimed,
        sync: Some(sync_now(ctx, None)?),
    })
}

/// List parked outbox operations purely from the local SQLite store (no network required).
pub fn list_parked_ops(ctx: &Context) -> CliResult<MeetingOutboxListReport> {
    let store = ctx.meeting_local_store()?;
    Ok(MeetingOutboxListReport {
        pending: store.pending_outbox_count()?,
        parked: parked_ops_from_store(&store)?,
    })
}

/// Move a parked outbox operation back to pending and flush the outbox.
pub fn retry_parked_op(ctx: &Context, id: i64) -> CliResult<MeetingSyncReport> {
    let mut sync = ctx.meeting_sync_client()?;
    let flush = sync.retry_parked_op(id)?;
    flush_report(ctx, &sync, flush)
}

fn flush_report(
    ctx: &Context,
    sync: &SyncClient,
    flush: FlushReport,
) -> CliResult<MeetingSyncReport> {
    let parked_ops = collect_parked_ops(sync)?;
    Ok(MeetingSyncReport {
        flushed: flush.flushed,
        remaining: flush.remaining,
        parked: parked_ops.len(),
        online: flush.online,
        last_error: flush.last_error,
        types_count: sync.list_local_types()?.len(),
        runs_count: sync.list_local_runs()?.len(),
        pulled_run_id: None,
        unassigned: count_unassigned(ctx)?,
        parked_ops,
    })
}

/// Permanently discard a parked change and take the server's copy back when it is reachable.
pub fn discard_parked_op(ctx: &Context, id: i64) -> CliResult<MeetingOutboxDiscardReport> {
    ctx.meeting_sync_client()?.discard_parked_op(id)?;
    Ok(MeetingOutboxDiscardReport {
        id,
        discarded: true,
    })
}

/// Resolve a run snapshot, flushing pending outbox ops and pulling the latest server state
/// when online before falling back to local cache offline.
pub(crate) fn load_run_snapshot(
    sync: &mut SyncClient,
    run_id: Option<&str>,
) -> CliResult<LocalRunSnapshot> {
    let _ = sync.flush_outbox();
    let id = match run_id {
        Some(explicit) => explicit.to_owned(),
        None => {
            // A run the server has never seen cannot be its latest one.
            let remote_latest = if sync.current_run_is_unsent()? {
                None
            } else {
                sync.pull_library().ok().and_then(|view| view.latest_run_id)
            };
            match remote_latest.or(sync.current_run_id()?) {
                Some(found) => found,
                None => {
                    return Err(CliError::Usage(
                        "no active meeting run; pass a run ID or run `done-when meeting start`"
                            .to_owned(),
                    ));
                }
            }
        }
    };

    if sync.store().has_unsent_op(&id, OutboxOpKind::CreateRun)? {
        return Ok(sync
            .load_local_run(&id)?
            .ok_or_else(|| ClientError::NotFound(format!("run {id} not found locally")))?);
    }
    match sync.pull_run(&id) {
        Ok(fresh) => {
            let _ = sync.store().set_latest_run_id(Some(&fresh.run.id));
            Ok(fresh)
        }
        Err(err) if err.is_network() => Ok(sync.load_local_run(&id)?.ok_or(err)?),
        Err(err) => Err(err.into()),
    }
}

pub(crate) fn format_parked_ops_lines(parked: &[ParkedOpSummary]) -> Vec<String> {
    parked
        .iter()
        .map(|op| {
            let run = op.run_id.as_deref().unwrap_or("-");
            let err = op.last_error.as_deref().unwrap_or("unknown error");
            format!(
                "Refused/parked #{} [{}] run={} ({} attempts): {}",
                op.id, op.op_kind, run, op.attempts, err
            )
        })
        .collect()
}

fn append_parked_ops_text(out: &mut String, parked: &[ParkedOpSummary]) {
    for line in format_parked_ops_lines(parked) {
        out.push('\n');
        out.push_str(&line);
    }
}

fn check_parked_ops(parked: &[ParkedOpSummary]) -> CliResult<()> {
    if parked.is_empty() {
        return Ok(());
    }
    Err(CliError::Usage(format!(
        "{} outbox change(s) were refused by the server and parked; run `done-when meeting outbox list` to inspect, retry, or discard them",
        parked.len()
    )))
}

fn parked_ops_from_store(store: &done_when_client::LocalStore) -> CliResult<Vec<ParkedOpSummary>> {
    Ok(store
        .list_parked_ops()?
        .into_iter()
        .map(|op| ParkedOpSummary {
            text: op.note_text(),
            id: op.seq,
            run_id: op.run_id,
            op_kind: op.op_kind.as_str().to_owned(),
            attempts: op.attempts,
            created_at: op.created_at,
            last_error: op.last_error,
        })
        .collect())
}

fn collect_parked_ops(sync: &SyncClient) -> CliResult<Vec<ParkedOpSummary>> {
    parked_ops_from_store(sync.store())
}

/// Compute `FinishSummary` (actual duration + section/leaf elapsed seconds) via core pacing.
pub(crate) fn build_finish_summary(
    snap: &LocalRunSnapshot,
    now: DateTime<Utc>,
) -> CliResult<FinishSummary> {
    let template = materialize_for_run(
        &snap.run.resolved_template_yaml,
        snap.roll_call.as_ref().map(|rc| &rc.data),
        &snap.run.id,
        snap.run.duration_minutes,
    )?;
    let core_events = to_core_events(&snap.events)?;
    let completed = get_completed_paths(&core_events);
    let pacing = compute_pacing(
        &template,
        &core_events,
        &completed,
        now,
        snap.run.started_at,
    );
    Ok(FinishSummary {
        actual_duration_seconds: ms_to_seconds(pacing.elapsed_ms),
        section_elapsed_seconds: pacing
            .sections
            .iter()
            .map(|s| (s.slug.clone(), ms_to_seconds(s.elapsed_ms)))
            .collect(),
        leaf_elapsed_seconds: pacing
            .todo_allocations
            .iter()
            .map(|(path, alloc)| (path.clone(), ms_to_seconds(alloc.elapsed_ms)))
            .collect(),
    })
}

pub(crate) fn parse_tz(raw: Option<&str>) -> CliResult<Tz> {
    match raw {
        None => Ok(chrono_tz::UTC),
        Some(name) => name
            .trim()
            .parse::<Tz>()
            .map_err(|_| CliError::Usage(format!("unknown IANA timezone: {name}"))),
    }
}

pub(crate) fn to_core_roll_call(data: &RollCallData) -> CoreRollCall {
    CoreRollCall {
        original: data.original.clone(),
        present: data.present.clone(),
        additional: data.additional.clone(),
    }
}

pub(crate) fn to_core_events(events: &[DtoTimingEvent]) -> CliResult<Vec<CoreTimingEvent>> {
    events
        .iter()
        .map(|ev| {
            let event_type = match ev.event_type.as_str() {
                "activated" => TimingEventType::Activated,
                "deactivated" => TimingEventType::Deactivated,
                "completed" => TimingEventType::Completed,
                "uncompleted" => TimingEventType::Uncompleted,
                other => {
                    return Err(CliError::Client(ClientError::InvalidInput(format!(
                        "invalid timing event type: {other}"
                    ))));
                }
            };
            Ok(CoreTimingEvent {
                id: ev.id.clone(),
                run_id: ev.run_id.clone(),
                path: ev.path.clone(),
                event_type,
                timestamp: ev.timestamp,
            })
        })
        .collect()
}

pub(crate) fn to_core_notes(notes: &[DtoRunNote]) -> CliResult<Vec<CoreRunNote>> {
    notes
        .iter()
        .map(|n| {
            let kind = match n.kind.as_str() {
                "item" => NoteKind::Item,
                "meeting" => NoteKind::Meeting,
                "spin-off" => NoteKind::SpinOff,
                other => {
                    return Err(CliError::Client(ClientError::InvalidInput(format!(
                        "invalid note kind: {other}"
                    ))));
                }
            };
            Ok(CoreRunNote {
                id: n.id.clone(),
                run_id: n.run_id.clone(),
                path: n.path.clone(),
                kind,
                body: n.body.clone(),
            })
        })
        .collect()
}

pub(crate) fn to_core_ratings(ratings: &[DtoRunRating]) -> BTreeMap<String, BTreeMap<String, i64>> {
    let mut out: BTreeMap<String, BTreeMap<String, i64>> = BTreeMap::new();
    for r in ratings {
        out.entry(r.path.clone())
            .or_default()
            .insert(r.participant.clone(), i64::from(r.score));
    }
    out
}

pub(crate) fn to_core_run_summary(run: &done_when_client::dto::MeetingRun) -> MeetingRunSummary {
    let duration_minutes = u32::try_from(run.duration_minutes.max(0)).unwrap_or(0);
    MeetingRunSummary {
        id: run.id.clone(),
        template_id: run.template_id.clone(),
        template_hash: run.template_hash.clone(),
        started_at: run.started_at,
        duration_minutes,
        active_path: run.active_path.clone(),
        completed_at: run.completed_at,
    }
}

pub(crate) fn materialize_for_run(
    resolved_yaml: &str,
    roll_call: Option<&RollCallData>,
    run_id: &str,
    run_duration_minutes: i32,
) -> CliResult<MeetingTemplate> {
    let parsed = parse_meeting_yaml(resolved_yaml)
        .map_err(|e| CliError::Usage(format!("parse run template YAML: {e}")))?;
    let core_rc = roll_call.map(to_core_roll_call);
    let mut materialized = applying_roll_call(&parsed, core_rc.as_ref(), run_id);
    if let Ok(duration) = u32::try_from(run_duration_minutes)
        && duration > 0
    {
        materialized.duration_minutes = duration;
    }
    Ok(materialized)
}

fn load_live_local_type(sync: &SyncClient, id: &str) -> CliResult<Option<MeetingType>> {
    Ok(sync
        .store()
        .get_meeting_type(id)?
        .filter(|mt| mt.deleted_at.is_none()))
}

fn parse_started(raw: Option<&str>) -> CliResult<DateTime<Utc>> {
    match raw {
        None => Ok(Utc::now()),
        Some(text) => DateTime::parse_from_rfc3339(text.trim())
            .map(|dt| dt.with_timezone(&Utc))
            .map_err(|e| CliError::Usage(format!("invalid --started timestamp: {e}"))),
    }
}

fn ms_to_seconds(ms: f64) -> i64 {
    (ms / 1000.0).round().max(0.0) as i64
}

fn short_hash(hash: &str) -> &str {
    hash.get(..12).unwrap_or(hash)
}
