//! Local-first sync engine combining `LocalStore` and `MeetingApiClient` with a FIFO outbox.

use std::collections::HashSet;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::api::{MeetingApiClient, UNKNOWN_ANSWER_CODE};
use crate::dto::{
    AppendEventItem, AppendEventsRequest, CreateRunRequest, FinishRunRequest, FinishSummary,
    LibraryView, MeetingRun, MeetingType, MeetingTypeSummary, RatingUpdate, RealtimeGrantResponse,
    RollCallData, RunNote, RunRating, RunRollCall, RunSnapshot, SaveMeetingTypeRequest,
    TimingEvent, UpdateBoundsRequest, UpdateRatingsRequest, UpsertNoteRequest,
    UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult, CurrentRow};
use crate::local_store::{
    LocalRunSnapshot, LocalStore, OutboxOp, OutboxOpKind, OutboxOpStatus, delete_meeting_type_conn,
    delete_note_conn, delete_op_conn, delete_rating_conn, delete_roll_call_conn, delete_run_conn,
    delete_run_ops_conn, enqueue_op_conn, get_meeting_type_conn, get_note_conn, get_op_conn,
    get_roll_call_conn, get_run_conn, mark_meeting_type_deleted_conn, replace_ratings_conn,
    set_last_pulled_seq_conn, set_latest_run_id_conn, set_op_payload_conn, unsent_kinds_conn,
    unsent_ops_conn, upsert_event_conn, upsert_meeting_type_conn, upsert_note_conn,
    upsert_rating_conn, upsert_roll_call_conn, upsert_run_conn,
};

/// How often one operation may be rewritten to follow the server before it is parked.
/// Longest meeting note the server stores.
const MAX_NOTE_BYTES: usize = 512 * 1024;
const MAX_REWRITES: u32 = 3;

/// Result of replaying pending operations from `outbox_ops`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FlushReport {
    pub flushed: usize,
    pub remaining: usize,
    pub parked: usize,
    pub online: bool,
    /// The server or the stored credential refused this identity; only signing in helps.
    pub needs_sign_in: bool,
    pub last_error: Option<String>,
}

#[derive(Debug, Serialize, Deserialize)]
struct SaveMeetingTypePayload {
    id: String,
    req: SaveMeetingTypeRequest,
    /// The server holds another version; this copy waits for the person to choose.
    #[serde(default)]
    conflict: bool,
}

#[derive(Debug, Serialize, Deserialize)]
struct IdPayload {
    id: String,
}

#[derive(Debug, Serialize, Deserialize)]
struct UpdateBoundsPayload {
    run_id: String,
    req: UpdateBoundsRequest,
}

#[derive(Debug, Serialize, Deserialize)]
struct AppendEventsPayload {
    run_id: String,
    req: AppendEventsRequest,
}

#[derive(Debug, Serialize, Deserialize)]
struct UpsertNotePayload {
    run_id: String,
    note_id: String,
    req: UpsertNoteRequest,
}

#[derive(Debug, Serialize, Deserialize)]
struct UpsertRollCallPayload {
    run_id: String,
    req: UpsertRollCallRequest,
    /// The server holds another roll call; this copy waits for the person to choose.
    #[serde(default)]
    conflict: bool,
}

#[derive(Debug, Serialize, Deserialize)]
struct UpdateRatingsPayload {
    run_id: String,
    req: UpdateRatingsRequest,
}

#[derive(Debug, Serialize, Deserialize)]
struct FinishRunPayload {
    run_id: String,
    req: FinishRunRequest,
}

/// What became of one operation sent to the server.
enum Replay {
    Done,
    /// The operation was rewritten to follow the server's row and must be sent again.
    Rewritten,
}

/// Offline-capable client that persists every mutation locally and replays FIFO to the server.
pub struct SyncClient {
    store: LocalStore,
    api: MeetingApiClient,
    last_flush: Option<FlushReport>,
}

impl SyncClient {
    pub fn new(store: LocalStore, api: MeetingApiClient) -> Self {
        Self {
            store,
            api,
            last_flush: None,
        }
    }

    pub fn store(&self) -> &LocalStore {
        &self.store
    }

    /// What the most recent attempt to send queued changes achieved. A saving method succeeds
    /// once the change is stored on this device; this says whether it also reached the server.
    pub fn last_flush(&self) -> Option<&FlushReport> {
        self.last_flush.as_ref()
    }

    pub fn api(&self) -> &MeetingApiClient {
        &self.api
    }

    pub fn save_meeting_type(
        &mut self,
        id: &str,
        title: &str,
        yaml_content: &str,
    ) -> ClientResult<MeetingType> {
        let now = self.api.server_now();
        let mt = self.store.transaction(|tx| {
            let existing = get_meeting_type_conn(tx, id)?;
            let last_unsent = unsent_ops_conn(tx, 0)?
                .into_iter()
                .rfind(|op| op.targets_type(id));
            let mt = MeetingType {
                id: id.to_owned(),
                title: title.to_owned(),
                yaml_content: yaml_content.to_owned(),
                content_hash: sha256_hex(yaml_content),
                version: existing.as_ref().map_or(1, |m| m.version + 1),
                created_at: existing.as_ref().map_or(now, |m| m.created_at),
                updated_at: now,
                deleted_at: None,
            };
            upsert_meeting_type_conn(tx, &mt)?;
            if let Some(op) = &last_unsent
                && op.op_kind == OutboxOpKind::SaveMeetingType
            {
                let mut waiting: SaveMeetingTypePayload = from_json(&op.payload_json)?;
                if waiting.conflict {
                    waiting.req.title = title.to_owned();
                    waiting.req.yaml_content = yaml_content.to_owned();
                    set_op_payload_conn(tx, op.seq, &to_json(&waiting)?)?;
                    return Ok(mt);
                }
            }
            let payload = to_json(&SaveMeetingTypePayload {
                id: id.to_owned(),
                req: SaveMeetingTypeRequest {
                    title: title.to_owned(),
                    yaml_content: yaml_content.to_owned(),
                    expected_version: Some(base_type_version(
                        existing.as_ref(),
                        last_unsent.as_ref(),
                    )?),
                },
                conflict: false,
            })?;
            enqueue_op_conn(tx, None, OutboxOpKind::SaveMeetingType, &payload, now)?;
            Ok(mt)
        })?;
        self.try_flush();
        Ok(self.store.get_meeting_type(id)?.unwrap_or(mt))
    }

    pub fn delete_meeting_type(&mut self, id: &str) -> ClientResult<()> {
        let now = self.api.server_now();
        let payload = to_json(&IdPayload { id: id.to_owned() })?;
        self.store.transaction(|tx| {
            mark_meeting_type_deleted_conn(tx, id, now)?;
            enqueue_op_conn(tx, None, OutboxOpKind::DeleteMeetingType, &payload, now)?;
            Ok(())
        })?;
        self.try_flush();
        Ok(())
    }

    pub fn start_run(&mut self, req: CreateRunRequest) -> ClientResult<LocalRunSnapshot> {
        let now = self.api.server_now();
        let init_ts = req.initial_timestamp.unwrap_or(req.started_at);
        let template_hash = if req.template_hash.trim().is_empty() {
            sha256_hex(&req.resolved_template_yaml)
        } else {
            req.template_hash.clone()
        };
        let run = MeetingRun {
            id: req.id.clone(),
            template_id: req.template_id.clone(),
            template_hash,
            resolved_template_yaml: req.resolved_template_yaml.clone(),
            started_at: req.started_at,
            duration_minutes: req.duration_minutes,
            active_path: Some(req.initial_path.clone()),
            completed_at: None,
            change_seq: 1,
            finish_summary: None,
            created_at: now,
            updated_at: now,
        };
        let init_event = TimingEvent {
            id: req.initial_event_id.clone(),
            run_id: req.id.clone(),
            seq: 0,
            path: req.initial_path.clone(),
            event_type: "activated".into(),
            timestamp: init_ts,
            created_at: now,
        };
        let payload = to_json(&req)?;
        self.store.transaction(|tx| {
            upsert_run_conn(tx, &run)?;
            upsert_event_conn(tx, &init_event)?;
            set_latest_run_id_conn(tx, Some(&run.id))?;
            enqueue_op_conn(tx, Some(&run.id), OutboxOpKind::CreateRun, &payload, now)?;
            Ok(())
        })?;
        self.try_flush();
        Ok(self.store.load_run(&run.id)?.unwrap_or(LocalRunSnapshot {
            run,
            events: vec![init_event],
            notes: Vec::new(),
            roll_call: None,
            ratings: Vec::new(),
        }))
    }

    pub fn update_bounds(
        &mut self,
        run_id: &str,
        started_at: DateTime<Utc>,
        duration_minutes: i32,
    ) -> ClientResult<MeetingRun> {
        let now = self.api.server_now();
        let req = UpdateBoundsRequest {
            started_at,
            duration_minutes,
        };
        let payload = to_json(&UpdateBoundsPayload {
            run_id: run_id.to_owned(),
            req: req.clone(),
        })?;
        let updated = self.store.transaction(|tx| {
            let mut run = require_open_run(tx, run_id)?;
            run.started_at = req.started_at;
            run.duration_minutes = req.duration_minutes;
            run.updated_at = now;
            upsert_run_conn(tx, &run)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpdateBounds, &payload, now)?;
            Ok(run)
        })?;
        self.try_flush();
        Ok(self.store.get_run(run_id)?.unwrap_or(updated))
    }

    /// Record timing events locally in SQLite and enqueue them in the outbox without
    /// performing any synchronous network I/O (ideal for responsive TUIs).
    pub fn record_events_local(
        &mut self,
        run_id: &str,
        events: Vec<AppendEventItem>,
    ) -> ClientResult<Vec<TimingEvent>> {
        if events.is_empty() {
            return Err(ClientError::InvalidInput("events cannot be empty".into()));
        }
        let now = self.api.server_now();
        let payload = to_json(&AppendEventsPayload {
            run_id: run_id.to_owned(),
            req: AppendEventsRequest {
                events: events.clone(),
            },
        })?;
        let local_events = self.store.transaction(|tx| {
            let mut run = require_open_run(tx, run_id)?;
            let mut inserted = Vec::with_capacity(events.len());
            for item in &events {
                let ev = TimingEvent {
                    id: item.id.clone(),
                    run_id: run_id.to_owned(),
                    seq: 0,
                    path: item.path.clone(),
                    event_type: item.event_type.clone(),
                    timestamp: item.timestamp,
                    created_at: now,
                };
                upsert_event_conn(tx, &ev)?;
                apply_active_path(&mut run, &item.path, &item.event_type);
                inserted.push(ev);
            }
            run.updated_at = now;
            upsert_run_conn(tx, &run)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::AppendEvents, &payload, now)?;
            Ok(inserted)
        })?;
        Ok(self.store.list_events(run_id).unwrap_or(local_events))
    }

    pub fn record_events(
        &mut self,
        run_id: &str,
        events: Vec<AppendEventItem>,
    ) -> ClientResult<Vec<TimingEvent>> {
        let local_events = self.record_events_local(run_id, events)?;
        self.try_flush();
        Ok(self.store.list_events(run_id).unwrap_or(local_events))
    }

    /// Persist a note locally in SQLite and enqueue it in the outbox without network I/O.
    ///
    /// `edited_from` is the revision whose text the person started from (`0` for a new note).
    /// When the stored note has moved on since, the text is saved as a second note, so neither
    /// version is lost.
    pub fn save_note_local(
        &mut self,
        run_id: &str,
        note_id: &str,
        edited_from: i64,
        path: Option<String>,
        kind: &str,
        body: &str,
    ) -> ClientResult<RunNote> {
        if body.len() > MAX_NOTE_BYTES {
            return Err(ClientError::InvalidInput(format!(
                "the note is {} bytes; at most {MAX_NOTE_BYTES} can be saved",
                body.len()
            )));
        }
        if body.contains('\0') {
            return Err(ClientError::InvalidInput(
                "the note contains a character that cannot be saved (NUL)".to_owned(),
            ));
        }
        let now = self.api.server_now();
        self.store.transaction(|tx| {
            require_open_run(tx, run_id)?;
            let stored = get_note_conn(tx, note_id)?.map_or(0, |note| note.revision);
            let last_unsent = unsent_ops_conn(tx, 0)?
                .into_iter()
                .rfind(|op| op.targets_note(run_id, note_id));
            let (id, revision) = if stored != edited_from {
                (second_note_id(note_id, &format!("{now}{body}")), 1)
            } else if last_unsent.is_some_and(|op| op.status == OutboxOpStatus::Parked) {
                (note_id.to_owned(), stored)
            } else {
                (note_id.to_owned(), stored + 1)
            };
            let note = RunNote {
                id,
                run_id: run_id.to_owned(),
                path,
                kind: kind.to_owned(),
                body: body.to_owned(),
                revision,
                created_at: now,
                updated_at: now,
            };
            upsert_note_conn(tx, &note)?;
            let payload = to_json(&note_payload(&note))?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpsertNote, &payload, now)?;
            Ok(note)
        })
    }

    pub fn save_note(
        &mut self,
        run_id: &str,
        note_id: &str,
        path: Option<String>,
        kind: &str,
        body: &str,
    ) -> ClientResult<RunNote> {
        let current = get_note_conn(self.store.conn(), note_id)?.map_or(0, |note| note.revision);
        let note = self.save_note_local(run_id, note_id, current, path, kind, body)?;
        self.try_flush();
        Ok(get_note_conn(self.store.conn(), &note.id)?.unwrap_or(note))
    }

    pub fn save_roll_call(
        &mut self,
        run_id: &str,
        data: RollCallData,
    ) -> ClientResult<RunRollCall> {
        let now = self.api.server_now();
        let rc = self.store.transaction(|tx| {
            require_open_run(tx, run_id)?;
            let stored = get_roll_call_conn(tx, run_id)?.map_or(0, |r| r.revision);
            let last_unsent = unsent_ops_conn(tx, 0)?
                .into_iter()
                .rfind(|op| op.targets_roll_call(run_id));
            let is_parked = last_unsent
                .as_ref()
                .is_some_and(|op| op.status == OutboxOpStatus::Parked);
            let rc = RunRollCall {
                run_id: run_id.to_owned(),
                data: data.clone(),
                revision: if is_parked { stored } else { stored + 1 },
                updated_at: now,
            };
            upsert_roll_call_conn(tx, &rc)?;
            if let Some(op) = &last_unsent {
                let mut waiting: UpsertRollCallPayload = from_json(&op.payload_json)?;
                if waiting.conflict {
                    waiting.req.data = data;
                    set_op_payload_conn(tx, op.seq, &to_json(&waiting)?)?;
                    return Ok(rc);
                }
            }
            let payload = to_json(&UpsertRollCallPayload {
                run_id: run_id.to_owned(),
                req: UpsertRollCallRequest {
                    data,
                    revision: rc.revision,
                },
                conflict: false,
            })?;
            enqueue_op_conn(
                tx,
                Some(run_id),
                OutboxOpKind::UpsertRollCall,
                &payload,
                now,
            )?;
            Ok(rc)
        })?;
        self.try_flush();
        Ok(self.store.get_roll_call(run_id)?.unwrap_or(rc))
    }

    pub fn save_ratings(
        &mut self,
        run_id: &str,
        updates: Vec<RatingUpdate>,
    ) -> ClientResult<Vec<RunRating>> {
        if updates.is_empty() {
            return Err(ClientError::InvalidInput("ratings cannot be empty".into()));
        }
        let now = self.api.server_now();
        let payload = to_json(&UpdateRatingsPayload {
            run_id: run_id.to_owned(),
            req: UpdateRatingsRequest {
                ratings: updates.clone(),
            },
        })?;
        self.store.transaction(|tx| {
            require_open_run(tx, run_id)?;
            for u in &updates {
                match u.score {
                    Some(score) => {
                        upsert_rating_conn(
                            tx,
                            &RunRating {
                                run_id: run_id.to_owned(),
                                path: u.path.clone(),
                                participant: u.participant.clone(),
                                score,
                                updated_at: now,
                            },
                        )?;
                    }
                    None => delete_rating_conn(tx, run_id, &u.path, &u.participant)?,
                }
            }
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpdateRatings, &payload, now)?;
            Ok(())
        })?;
        self.try_flush();
        self.store.list_ratings(run_id)
    }

    /// Finish a run locally in SQLite and enqueue `FinishRun` in the outbox without network I/O.
    pub fn finish_run_local(
        &mut self,
        run_id: &str,
        completed_at: Option<DateTime<Utc>>,
        summary: FinishSummary,
    ) -> ClientResult<MeetingRun> {
        let now = self.api.server_now();
        let done_at = completed_at.unwrap_or(now);
        let payload = to_json(&FinishRunPayload {
            run_id: run_id.to_owned(),
            req: FinishRunRequest {
                completed_at: Some(done_at),
                summary: summary.clone(),
            },
        })?;
        let updated = self.store.transaction(|tx| {
            let mut run = get_run_conn(tx, run_id)?
                .ok_or_else(|| ClientError::NotFound(format!("run {run_id} not found locally")))?;
            if run.completed_at.is_none() {
                run.completed_at = Some(done_at);
                run.finish_summary = Some(summary);
                run.updated_at = now;
                upsert_run_conn(tx, &run)?;
            }
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::FinishRun, &payload, now)?;
            Ok(run)
        })?;
        Ok(updated)
    }

    pub fn finish_run(
        &mut self,
        run_id: &str,
        completed_at: Option<DateTime<Utc>>,
        summary: FinishSummary,
    ) -> ClientResult<MeetingRun> {
        let updated = self.finish_run_local(run_id, completed_at, summary)?;
        self.try_flush();
        Ok(self.store.get_run(run_id)?.unwrap_or(updated))
    }

    /// Deletes a run here and queues its deletion. Its other unsent changes go with it.
    pub fn delete_run(&mut self, run_id: &str) -> ClientResult<()> {
        let now = self.api.server_now();
        let payload = to_json(&IdPayload {
            id: run_id.to_owned(),
        })?;
        self.store.transaction(|tx| {
            delete_run_conn(tx, run_id)?;
            delete_run_ops_conn(tx, run_id)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::DeleteRun, &payload, now)?;
            Ok(())
        })?;
        self.try_flush();
        Ok(())
    }

    /// Sends queued changes after a local save. A failure stays readable in [`Self::last_flush`]:
    /// the save itself has already succeeded.
    fn try_flush(&mut self) {
        if let Err(error) = self.flush_outbox() {
            self.last_flush = Some(FlushReport {
                flushed: 0,
                remaining: self.store.pending_outbox_count().unwrap_or(0),
                parked: self.store.parked_outbox_count().unwrap_or(0),
                online: true,
                needs_sign_in: false,
                last_error: Some(error.to_string()),
            });
        }
    }

    /// Replay queued operations in FIFO `seq ASC` order, one process at a time per database.
    /// Refusals by Done When park the failing operation (holding back later ones for the same
    /// run) while other runs continue. Transient, network and sign-in errors stop the flush.
    pub fn flush_outbox(&mut self) -> ClientResult<FlushReport> {
        let mut report = FlushReport {
            flushed: 0,
            remaining: 0,
            parked: 0,
            online: true,
            needs_sign_in: false,
            last_error: None,
        };
        match self.store.lock_flush()? {
            Some(_lock) => self.replay_pending(&mut report)?,
            None => report.last_error = Some(BUSY_FLUSH_MESSAGE.to_owned()),
        }
        report.remaining = self.store.pending_outbox_count()?;
        report.parked = self.store.parked_outbox_count()?;
        self.last_flush = Some(report.clone());
        Ok(report)
    }

    fn replay_pending(&mut self, report: &mut FlushReport) -> ClientResult<()> {
        let mut blocked_runs: HashSet<String> = self.store.blocked_run_ids()?.into_iter().collect();
        let mut after_seq = 0;
        let mut rewrites = 0;

        while let Some(op) = self.store.next_pending_op(after_seq)? {
            if let Some(run_id) = op.run_id.as_deref()
                && blocked_runs.contains(run_id)
            {
                after_seq = op.seq;
                continue;
            }
            match self.replay_op(&op) {
                Ok(Replay::Rewritten) if rewrites < MAX_REWRITES => {
                    rewrites += 1;
                    continue;
                }
                Ok(Replay::Rewritten) => {
                    let message = "the server keeps changing this entry".to_owned();
                    self.store.park_outbox_op(op.seq, &message)?;
                    report.last_error = Some(message);
                }
                Ok(Replay::Done) => {
                    self.store.remove_sent_op(&op)?;
                    report.flushed += 1;
                }
                Err(err) if must_park(&err) => {
                    let message = err.to_string();
                    self.store.park_outbox_op(op.seq, &message)?;
                    if op.blocks_run()
                        && let Some(run_id) = op.run_id
                    {
                        blocked_runs.insert(run_id);
                    }
                    report.last_error = Some(message);
                }
                Err(err) => {
                    let message = err.to_string();
                    self.store.record_outbox_failure(op.seq, &message)?;
                    report.online = !err.is_network();
                    report.needs_sign_in =
                        matches!(err, ClientError::Unauthorized(_) | ClientError::SignIn(_));
                    report.last_error = Some(message);
                    return Ok(());
                }
            }
            after_seq = op.seq;
            rewrites = 0;
        }
        Ok(())
    }

    pub fn list_parked_ops(&self) -> ClientResult<Vec<OutboxOp>> {
        self.store.list_parked_ops()
    }

    pub fn parked_outbox_count(&self) -> ClientResult<usize> {
        self.store.parked_outbox_count()
    }

    pub fn retry_parked_op(&mut self, id: i64) -> ClientResult<FlushReport> {
        self.store.retry_parked_op(id)?;
        self.flush_outbox()
    }

    /// Drops a refused change. The local copy goes with it unless a later change still builds
    /// on it, so the server's version is what the next edit starts from.
    pub fn discard_parked_op(&mut self, id: i64) -> ClientResult<()> {
        let op = self.store.transaction(|tx| {
            let op = get_op_conn(tx, id)?
                .filter(|op| op.status == OutboxOpStatus::Parked)
                .ok_or_else(|| ClientError::NotFound(format!("parked outbox op {id} not found")))?;
            delete_op_conn(tx, id)?;
            forget_discarded_copy(tx, &op)?;
            Ok(op)
        })?;
        // The server's copy also arrives with the next pull, so being offline is fine here.
        if let Some(run_id) = &op.run_id {
            let _ = self.pull_run(run_id);
        } else if let Ok(payload) = from_json::<IdPayload>(&op.payload_json) {
            let _ = self.pull_meeting_type(&payload.id);
        }
        Ok(())
    }

    fn replay_op(&mut self, op: &OutboxOp) -> ClientResult<Replay> {
        match op.op_kind {
            OutboxOpKind::SaveMeetingType => return self.replay_meeting_type(op),
            OutboxOpKind::UpsertNote => return self.replay_note(op),
            OutboxOpKind::UpsertRollCall => return self.replay_roll_call(op),
            OutboxOpKind::DeleteMeetingType => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                ok_if_missing(self.api.delete_meeting_type(&payload.id))?;
            }
            OutboxOpKind::DeleteRun => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                ok_if_missing(self.api.delete_run(&payload.id))?;
            }
            OutboxOpKind::CreateRun => {
                let req: CreateRunRequest = from_json(&op.payload_json)?;
                match self.api.create_run(&req) {
                    Ok(resp) => {
                        self.apply_run(&resp.run, op.seq)?;
                        self.apply_run_answer(&req.id, 0, resp.server_time, |tx| {
                            resp.events
                                .iter()
                                .try_for_each(|ev| upsert_event_conn(tx, ev))
                        })?;
                    }
                    Err(ClientError::Conflict { .. }) => {
                        let snap = self.api.get_run(&req.id, Some(0))?;
                        self.apply_snapshot(&snap, None)?;
                    }
                    Err(e) => return Err(e),
                }
            }
            OutboxOpKind::UpdateBounds => {
                let payload: UpdateBoundsPayload = from_json(&op.payload_json)?;
                let resp = self.api.update_bounds(&payload.run_id, &payload.req)?;
                self.apply_run(&resp.run, op.seq)?;
            }
            OutboxOpKind::FinishRun => {
                let payload: FinishRunPayload = from_json(&op.payload_json)?;
                let resp = self.api.finish_run(&payload.run_id, &payload.req)?;
                self.apply_run(&resp.run, op.seq)?;
            }
            OutboxOpKind::AppendEvents => {
                let payload: AppendEventsPayload = from_json(&op.payload_json)?;
                let resp = self.api.append_events(&payload.run_id, &payload.req)?;
                self.apply_run_answer(&payload.run_id, resp.change_seq, resp.server_time, |tx| {
                    resp.events
                        .iter()
                        .try_for_each(|ev| upsert_event_conn(tx, ev))
                })?;
            }
            OutboxOpKind::UpdateRatings => {
                let payload: UpdateRatingsPayload = from_json(&op.payload_json)?;
                let run_id = &payload.run_id;
                let resp = self.api.update_ratings(run_id, &payload.req)?;
                self.apply_run_answer(run_id, resp.change_seq, resp.server_time, |tx| {
                    if unsent_kinds_conn(tx, run_id, op.seq)?.contains(&OutboxOpKind::UpdateRatings)
                    {
                        return Ok(());
                    }
                    replace_ratings_conn(tx, run_id, &resp.ratings)
                })?;
            }
        }
        Ok(Replay::Done)
    }

    fn replay_meeting_type(&mut self, op: &OutboxOp) -> ClientResult<Replay> {
        let payload: SaveMeetingTypePayload = from_json(&op.payload_json)?;
        let (message, server) = match self.api.save_meeting_type(&payload.id, &payload.req) {
            Ok(resp) => {
                self.accept_meeting_type(op, &payload.id, &resp.meeting_type)?;
                return Ok(Replay::Done);
            }
            Err(ClientError::Conflict { message, current }) => match current.as_deref() {
                Some(CurrentRow::MeetingType(mt)) => (message, Some(mt.clone())),
                _ => (message, None),
            },
            Err(err) => return Err(err),
        };
        // The answer to an earlier send was lost, or the other device saved the same content.
        if let Some(mt) = &server
            && mt.title == payload.req.title
            && mt.yaml_content == payload.req.yaml_content
        {
            self.accept_meeting_type(op, &payload.id, mt)?;
            return Ok(Replay::Done);
        }
        let server_version = server.map_or(0, |mt| mt.version);
        if self.hold_meeting_type(op, payload, server_version)? {
            return Ok(Replay::Done);
        }
        let holds = match server_version {
            0 => "it no longer exists on the server".to_owned(),
            version => format!("the server now holds version {version}"),
        };
        Err(ClientError::Conflict {
            message: format!(
                "{message}: {holds}. This device's copy is kept: retry the change to replace the server's, or discard it"
            ),
            current: None,
        })
    }

    /// Stores the server's accepted copy, drops older refused saves it replaces, and lets the
    /// next queued save build on it.
    fn accept_meeting_type(
        &mut self,
        op: &OutboxOp,
        id: &str,
        mt: &MeetingType,
    ) -> ClientResult<()> {
        self.store.transaction(|tx| {
            let mut later = None;
            for other in unsent_ops_conn(tx, 0)? {
                if !other.targets_type(id) || other.seq == op.seq {
                    continue;
                }
                if other.seq > op.seq {
                    later = Some(other);
                    break;
                }
                if other.op_kind == OutboxOpKind::SaveMeetingType {
                    delete_op_conn(tx, other.seq)?;
                }
            }
            match later {
                None => upsert_meeting_type_conn(tx, mt),
                Some(next) if next.op_kind == OutboxOpKind::SaveMeetingType => {
                    let mut payload: SaveMeetingTypePayload = from_json(&next.payload_json)?;
                    payload.req.expected_version = Some(mt.version);
                    set_op_payload_conn(tx, next.seq, &to_json(&payload)?)
                }
                Some(_) => Ok(()),
            }
        })
    }

    /// Folds later saves of the same agenda into the refused one, so none of them can overwrite
    /// the server's copy unseen. Returns `true` when a later delete makes the save pointless.
    fn hold_meeting_type(
        &mut self,
        op: &OutboxOp,
        mut payload: SaveMeetingTypePayload,
        server_version: i64,
    ) -> ClientResult<bool> {
        self.store.transaction(|tx| {
            let later: Vec<OutboxOp> = unsent_ops_conn(tx, op.seq)?
                .into_iter()
                .filter(|other| other.targets_type(&payload.id))
                .collect();
            if later
                .iter()
                .any(|other| other.op_kind == OutboxOpKind::DeleteMeetingType)
            {
                return Ok(true);
            }
            for other in later {
                payload = from_json(&other.payload_json)?;
                delete_op_conn(tx, other.seq)?;
            }
            payload.req.expected_version = Some(server_version);
            payload.conflict = true;
            set_op_payload_conn(tx, op.seq, &to_json(&payload)?)?;
            Ok(false)
        })
    }

    fn replay_note(&mut self, op: &OutboxOp) -> ClientResult<Replay> {
        let payload: UpsertNotePayload = from_json(&op.payload_json)?;
        let (run_id, note_id) = (&payload.run_id, &payload.note_id);
        match self.api.upsert_note(run_id, note_id, &payload.req) {
            Ok(resp) => {
                self.apply_run_answer(run_id, resp.change_seq, resp.server_time, |tx| {
                    upsert_note_unless_edited(tx, op, &resp.note)
                })?;
                self.store.transaction(|tx| {
                    drop_replaced_notes(tx, op, &payload)?;
                    renumber_notes(tx, op.seq, &payload, note_id, resp.note.revision + 1)
                })?;
                Ok(Replay::Done)
            }
            Err(ClientError::Conflict { message, current }) => match current.as_deref() {
                Some(CurrentRow::Note(server)) => {
                    self.keep_both_notes(op, &payload, server)?;
                    Ok(Replay::Rewritten)
                }
                _ => Err(ClientError::Conflict {
                    message,
                    current: None,
                }),
            },
            Err(err) => Err(err),
        }
    }

    /// The server's note is not the one this edit started from: the server's text stays under
    /// its id, and this device's text, with every later edit of it, becomes a second note.
    fn keep_both_notes(
        &mut self,
        op: &OutboxOp,
        payload: &UpsertNotePayload,
        server: &RunNote,
    ) -> ClientResult<()> {
        let (run_id, note_id) = (&payload.run_id, &payload.note_id);
        let id = match server.revision {
            // Nothing is stored there: only the numbering was off.
            0 => note_id.clone(),
            _ => second_note_id(note_id, &format!("{}{}", op.seq, op.created_at)),
        };
        self.store.transaction(|tx| {
            let mut own = payload.req.clone();
            own.revision = 1;
            set_op_payload_conn(
                tx,
                op.seq,
                &to_json(&UpsertNotePayload {
                    run_id: run_id.clone(),
                    note_id: id.clone(),
                    req: own,
                })?,
            )?;
            renumber_notes(tx, op.seq, payload, &id, 2)?;
            if id == *note_id || get_run_conn(tx, run_id)?.is_none() {
                return Ok(());
            }
            if let Some(local) = get_note_conn(tx, note_id)? {
                upsert_note_conn(tx, &RunNote { id, ..local })?;
            }
            upsert_note_conn(tx, server)
        })
    }

    fn replay_roll_call(&mut self, op: &OutboxOp) -> ClientResult<Replay> {
        let payload: UpsertRollCallPayload = from_json(&op.payload_json)?;
        let run_id = payload.run_id.clone();
        let (message, server) = match self.api.upsert_roll_call(&run_id, &payload.req) {
            Ok(resp) => {
                self.apply_run_answer(&run_id, resp.change_seq, resp.server_time, |tx| {
                    match next_roll_call(tx, op)? {
                        None => upsert_roll_call_conn(tx, &resp.roll_call),
                        Some((next, mut later)) => {
                            later.req.revision = resp.roll_call.revision + 1;
                            set_op_payload_conn(tx, next, &to_json(&later)?)
                        }
                    }
                })?;
                return Ok(Replay::Done);
            }
            Err(ClientError::Conflict { message, current }) => match current.as_deref() {
                Some(CurrentRow::RollCall(server)) => (message, server.revision),
                _ => {
                    return Err(ClientError::Conflict {
                        message,
                        current: None,
                    });
                }
            },
            Err(err) => return Err(err),
        };
        self.hold_roll_call(op, payload, server)?;
        if server == 0 {
            return Ok(Replay::Rewritten);
        }
        Err(ClientError::Conflict {
            message: format!(
                "{message}: the roll call was changed on another device. This device's copy is kept: retry the change to replace the other one, or discard it"
            ),
            current: None,
        })
    }

    /// Folds later roll calls into the refused one and rebases it on the server's revision, so
    /// only the person's explicit retry can replace the other device's roll call.
    fn hold_roll_call(
        &mut self,
        op: &OutboxOp,
        mut payload: UpsertRollCallPayload,
        server_revision: i64,
    ) -> ClientResult<()> {
        self.store.transaction(|tx| {
            while let Some((seq, later)) = next_roll_call(tx, op)? {
                payload.req.data = later.req.data;
                delete_op_conn(tx, seq)?;
            }
            payload.req.revision = server_revision + 1;
            payload.conflict = server_revision > 0;
            set_op_payload_conn(tx, op.seq, &to_json(&payload)?)
        })
    }

    /// Applies an answer about one part of a run. The run may have been deleted here while the
    /// request was under way, and a newer snapshot may have arrived; neither is overwritten.
    fn apply_run_answer(
        &mut self,
        run_id: &str,
        change_seq: i64,
        server_time: DateTime<Utc>,
        apply: impl FnOnce(&rusqlite::Transaction<'_>) -> ClientResult<()>,
    ) -> ClientResult<()> {
        self.store.transaction(|tx| {
            let Some(mut run) = get_run_conn(tx, run_id)? else {
                return Ok(());
            };
            if change_seq != 0 && change_seq < run.change_seq {
                return Ok(());
            }
            apply(tx)?;
            run.change_seq = run.change_seq.max(change_seq);
            run.updated_at = server_time;
            upsert_run_conn(tx, &run)
        })
    }

    /// Applies the server's run row returned for the operation `seq`.
    fn apply_run(&mut self, server_run: &MeetingRun, seq: i64) -> ClientResult<()> {
        self.store.transaction(|tx| {
            if get_run_conn(tx, &server_run.id)?.is_none() {
                return Ok(());
            }
            let unsent = unsent_kinds_conn(tx, &server_run.id, seq)?;
            merge_run(tx, server_run, &unsent)?;
            Ok(())
        })
    }

    /// Whether this device's current run has not reached the server yet. The server then cannot
    /// know about it, so its own latest run must not take its place.
    pub fn current_run_is_unsent(&self) -> ClientResult<bool> {
        match self.store.latest_run_id()? {
            Some(run_id) => self.store.has_unsent_op(&run_id, OutboxOpKind::CreateRun),
            None => Ok(false),
        }
    }

    /// Fetch the library overview from the server and update the cached latest run ID.
    pub fn pull_library(&mut self) -> ClientResult<LibraryView> {
        let view = self.api.get_library()?;
        if let Some(latest) = &view.latest_run_id
            && !self.current_run_is_unsent()?
            && self.store.get_run(latest)?.is_some()
        {
            self.store.set_latest_run_id(Some(latest))?;
        }
        Ok(view)
    }

    /// Fetch the latest meeting type from the server without overwriting unsent local mutations.
    pub fn pull_meeting_type(&mut self, id: &str) -> ClientResult<MeetingType> {
        if self.store.has_unsent_meeting_type_op(id)? {
            return self
                .store
                .get_meeting_type(id)?
                .filter(|mt| mt.deleted_at.is_none())
                .ok_or_else(|| {
                    ClientError::NotFound(format!("meeting type {id} is deleted locally"))
                });
        }
        let resp = self.api.get_meeting_type(id)?;
        self.store
            .upsert_meeting_type_if_clean(&resp.meeting_type)?;
        Ok(resp.meeting_type)
    }

    /// Fetch a run snapshot incrementally using the server-confirmed `last_pulled_seq`.
    pub fn pull_run(&mut self, run_id: &str) -> ClientResult<LocalRunSnapshot> {
        let last_pulled = self.store.last_pulled_seq(run_id)?;
        let since_seq = (last_pulled > 0).then_some(last_pulled);
        let snap = self.api.get_run(run_id, since_seq)?;
        let pulled_max = snap
            .events
            .iter()
            .map(|e| e.seq)
            .max()
            .unwrap_or(last_pulled)
            .max(last_pulled);
        self.apply_snapshot(&snap, Some(pulled_max))?;
        self.store
            .load_run(run_id)?
            .ok_or_else(|| ClientError::NotFound(format!("run {run_id} missing after pull")))
    }

    /// Applies a pulled snapshot without touching anything still unsent. One that is older than
    /// what is stored is ignored: a slow answer must never undo a newer one.
    fn apply_snapshot(&mut self, snap: &RunSnapshot, pulled_seq: Option<i64>) -> ClientResult<()> {
        let run_id = &snap.run.id;
        self.store.transaction(|tx| {
            let unsent = unsent_kinds_conn(tx, run_id, 0)?;
            if unsent.contains(&OutboxOpKind::DeleteRun) || !merge_run(tx, &snap.run, &unsent)? {
                return Ok(());
            }
            for ev in &snap.events {
                upsert_event_conn(tx, ev)?;
            }
            let unsent_ops = unsent_ops_conn(tx, 0)?;
            for note in &snap.notes {
                if !unsent_ops
                    .iter()
                    .any(|op| op.targets_note(run_id, &note.id))
                {
                    upsert_note_conn(tx, note)?;
                }
            }
            if !unsent.contains(&OutboxOpKind::UpsertRollCall)
                && let Some(rc) = &snap.roll_call
            {
                upsert_roll_call_conn(tx, rc)?;
            }
            if !unsent.contains(&OutboxOpKind::UpdateRatings) {
                replace_ratings_conn(tx, run_id, &snap.ratings)?;
            }
            match pulled_seq {
                Some(seq) if seq > 0 => set_last_pulled_seq_conn(tx, run_id, seq),
                _ => Ok(()),
            }
        })
    }

    pub fn pending_outbox_count(&self) -> ClientResult<usize> {
        self.store.pending_outbox_count()
    }

    pub fn current_run_id(&self) -> ClientResult<Option<String>> {
        self.store.latest_run_id()
    }

    pub fn load_local_run(&self, run_id: &str) -> ClientResult<Option<LocalRunSnapshot>> {
        self.store.load_run(run_id)
    }

    pub fn list_local_types(&self) -> ClientResult<Vec<MeetingTypeSummary>> {
        self.store.list_meeting_types()
    }

    pub fn list_local_runs(&self) -> ClientResult<Vec<MeetingRun>> {
        self.store.list_runs()
    }

    pub fn create_run_realtime_grant(&self, run_id: &str) -> ClientResult<RealtimeGrantResponse> {
        self.api.create_run_realtime_grant(run_id)
    }
}

const BUSY_FLUSH_MESSAGE: &str = "another Done When process is sending changes; try again shortly";

/// Whether an operation can only succeed after the person acts: Done When itself refused it, or
/// this device cannot read it. An error from anything in between (a proxy, a sign-in portal)
/// says nothing about the change, so it stays queued.
fn must_park(err: &ClientError) -> bool {
    match err {
        ClientError::NotFound(_) | ClientError::Conflict { .. } | ClientError::RunFinished(_) => {
            true
        }
        ClientError::Http { status: 413, .. } => true,
        ClientError::Http { status, code, .. } => {
            (400..500).contains(status) && !err.is_network() && code != UNKNOWN_ANSWER_CODE
        }
        ClientError::Storage(error) => !matches!(
            error.sqlite_error_code(),
            Some(rusqlite::ErrorCode::DatabaseBusy | rusqlite::ErrorCode::DatabaseLocked)
        ),
        ClientError::InvalidInput(_) | ClientError::Core(_) => true,
        _ => false,
    }
}

fn ok_if_missing(result: ClientResult<()>) -> ClientResult<()> {
    match result {
        Err(ClientError::NotFound(_)) => Ok(()),
        other => other,
    }
}

/// Merges a server run into the local row, keeping what unsent operations own. Returns `false`
/// when the server's row is older than the stored one.
fn merge_run(
    conn: &rusqlite::Connection,
    server_run: &MeetingRun,
    unsent: &HashSet<OutboxOpKind>,
) -> ClientResult<bool> {
    let mut merged = server_run.clone();
    if let Some(local) = get_run_conn(conn, &server_run.id)? {
        if server_run.change_seq < local.change_seq {
            return Ok(false);
        }
        if unsent.contains(&OutboxOpKind::UpdateBounds) {
            merged.started_at = local.started_at;
            merged.duration_minutes = local.duration_minutes;
        }
        if unsent.contains(&OutboxOpKind::FinishRun) && local.completed_at.is_some() {
            merged.completed_at = local.completed_at;
            merged.finish_summary = local.finish_summary;
        }
        if unsent.contains(&OutboxOpKind::AppendEvents) {
            merged.active_path = local.active_path;
        }
    }
    upsert_run_conn(conn, &merged)?;
    Ok(true)
}

/// Version the server will hold when a new save of this agenda is sent: queued saves count up
/// from the server's version, a refused one never counted, and a deleted agenda is gone.
fn base_type_version(
    existing: Option<&MeetingType>,
    last_unsent: Option<&OutboxOp>,
) -> ClientResult<i64> {
    let stored = existing
        .filter(|mt| mt.deleted_at.is_none())
        .map_or(0, |mt| mt.version);
    match last_unsent {
        Some(op)
            if op.op_kind == OutboxOpKind::SaveMeetingType
                && op.status == OutboxOpStatus::Parked =>
        {
            let refused: SaveMeetingTypePayload = from_json(&op.payload_json)?;
            Ok(refused.req.expected_version.unwrap_or(stored - 1).max(0))
        }
        _ => Ok(stored),
    }
}

fn note_payload(note: &RunNote) -> UpsertNotePayload {
    UpsertNotePayload {
        run_id: note.run_id.clone(),
        note_id: note.id.clone(),
        req: UpsertNoteRequest {
            path: note.path.clone(),
            kind: note.kind.clone(),
            body: note.body.clone(),
            revision: note.revision,
        },
    }
}

/// Id of the second note that keeps this device's text beside the server's.
fn second_note_id(note_id: &str, salt: &str) -> String {
    let digest = sha256_hex(&format!("{note_id}\0{salt}"));
    format!("note-{}", &digest[..32])
}

fn upsert_note_unless_edited(
    conn: &rusqlite::Connection,
    op: &OutboxOp,
    note: &RunNote,
) -> ClientResult<()> {
    let edited = unsent_ops_conn(conn, op.seq)?
        .iter()
        .any(|other| other.targets_note(&note.run_id, &note.id));
    if edited {
        return Ok(());
    }
    upsert_note_conn(conn, note)
}

/// Drops refused earlier texts of a note once a newer one is stored on the server.
fn drop_replaced_notes(
    conn: &rusqlite::Connection,
    op: &OutboxOp,
    payload: &UpsertNotePayload,
) -> ClientResult<()> {
    for other in unsent_ops_conn(conn, 0)? {
        if other.seq < op.seq && other.targets_note(&payload.run_id, &payload.note_id) {
            delete_op_conn(conn, other.seq)?;
        }
    }
    Ok(())
}

/// Points every edit of the note queued after `after_seq` at `id`, numbered from `revision`.
fn renumber_notes(
    conn: &rusqlite::Connection,
    after_seq: i64,
    payload: &UpsertNotePayload,
    id: &str,
    mut revision: i64,
) -> ClientResult<()> {
    for other in unsent_ops_conn(conn, after_seq)? {
        if !other.targets_note(&payload.run_id, &payload.note_id) {
            continue;
        }
        let mut later: UpsertNotePayload = from_json(&other.payload_json)?;
        later.note_id = id.to_owned();
        later.req.revision = revision;
        set_op_payload_conn(conn, other.seq, &to_json(&later)?)?;
        revision += 1;
    }
    Ok(())
}

/// The next roll call queued after `op` for the same run.
fn next_roll_call(
    conn: &rusqlite::Connection,
    op: &OutboxOp,
) -> ClientResult<Option<(i64, UpsertRollCallPayload)>> {
    let Some(run_id) = op.run_id.as_deref() else {
        return Ok(None);
    };
    unsent_ops_conn(conn, op.seq)?
        .into_iter()
        .find(|other| other.targets_roll_call(run_id))
        .map(|other| Ok((other.seq, from_json(&other.payload_json)?)))
        .transpose()
}

/// Removes the local copy a discarded change left behind, unless a later change builds on it.
/// A change this device cannot read left no copy it can name.
fn forget_discarded_copy(conn: &rusqlite::Connection, op: &OutboxOp) -> ClientResult<()> {
    let unsent = unsent_ops_conn(conn, 0)?;
    let has_later = |targets: &dyn Fn(&OutboxOp) -> bool| unsent.iter().any(targets);
    match op.op_kind {
        OutboxOpKind::SaveMeetingType => {
            if let Ok(IdPayload { id }) = from_json(&op.payload_json)
                && !has_later(&|other| other.targets_type(&id))
            {
                delete_meeting_type_conn(conn, &id)?;
            }
        }
        OutboxOpKind::UpsertNote => {
            if let Ok(UpsertNotePayload {
                run_id, note_id, ..
            }) = from_json(&op.payload_json)
                && !has_later(&|other| other.targets_note(&run_id, &note_id))
            {
                delete_note_conn(conn, &note_id)?;
            }
        }
        OutboxOpKind::UpsertRollCall => {
            if let Some(run_id) = &op.run_id
                && !has_later(&|other| other.targets_roll_call(run_id))
            {
                delete_roll_call_conn(conn, run_id)?;
            }
        }
        _ => {}
    }
    Ok(())
}

fn require_open_run(conn: &rusqlite::Connection, run_id: &str) -> ClientResult<MeetingRun> {
    let run = get_run_conn(conn, run_id)?
        .ok_or_else(|| ClientError::NotFound(format!("run {run_id} not found locally")))?;
    if run.completed_at.is_some() {
        return Err(ClientError::RunFinished(format!(
            "run {run_id} is already completed"
        )));
    }
    Ok(run)
}

fn apply_active_path(run: &mut MeetingRun, path: &str, event_type: &str) {
    match event_type {
        "activated" => run.active_path = Some(path.to_owned()),
        "deactivated" | "completed" if run.active_path.as_deref() == Some(path) => {
            run.active_path = None;
        }
        _ => {}
    }
}

fn to_json<T: Serialize>(value: &T) -> ClientResult<String> {
    serde_json::to_string(value)
        .map_err(|e| ClientError::InvalidInput(format!("encode outbox payload: {e}")))
}

fn from_json<T: for<'de> Deserialize<'de>>(raw: &str) -> ClientResult<T> {
    serde_json::from_str(raw)
        .map_err(|e| ClientError::InvalidInput(format!("decode outbox payload: {e}")))
}

pub(crate) fn sha256_hex(content: &str) -> String {
    let digest = Sha256::digest(content.as_bytes());
    let mut out = String::with_capacity(digest.len() * 2);
    for byte in digest {
        out.push_str(&format!("{byte:02x}"));
    }
    out
}
