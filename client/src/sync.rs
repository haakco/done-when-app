//! Local-first sync engine combining `LocalStore` and `MeetingApiClient` with a FIFO outbox.

use std::collections::{HashMap, HashSet};

use chrono::{DateTime, Utc};
use done_when_core::merge_note;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::api::MeetingApiClient;
use crate::dto::{
    AppendEventItem, AppendEventsRequest, CreateRunRequest, FinishRunRequest, FinishSummary,
    LibraryView, MeetingRun, MeetingType, MeetingTypeSummary, RatingUpdate, RealtimeGrantResponse,
    RollCallData, RunNote, RunRating, RunRollCall, RunSnapshot, RunSummary, SaveMeetingTypeRequest,
    TimingEvent, UpdateBoundsRequest, UpdateRatingsRequest, UpsertNoteRequest,
    UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::local_store::{
    LocalRunSnapshot, LocalStore, OutboxOp, OutboxOpKind, SentOp, delete_rating_conn,
    delete_run_conn, enqueue_op_conn, get_note_conn, get_roll_call_conn, get_run_conn,
    has_unsent_op_conn, has_unsent_type_op_conn, mark_meeting_type_deleted_conn, op_payload_conn,
    replace_ratings_conn, requeue_op_conn, set_last_pulled_seq_conn, set_latest_run_id_conn,
    set_pulled_change_seq_conn, set_run_change_seq_conn, unsent_ops_conn, upsert_event_conn,
    upsert_meeting_type_conn, upsert_note_if_newer_conn, upsert_rating_conn,
    upsert_roll_call_if_newer_conn, upsert_run_conn, withdraw_run_ops_conn, write_note_conn,
    write_roll_call_conn,
};
use crate::merge::merge_roll_calls;

/// How many of the most recent runs a sync keeps ready for offline use.
const OFFLINE_RUN_LIMIT: usize = 20;
/// How often one flush merges and resends the same edit before leaving it for the next sync.
const MAX_MERGES_PER_FLUSH: usize = 5;

/// Result of replaying pending operations from `outbox_ops`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FlushReport {
    pub flushed: usize,
    pub remaining: usize,
    pub parked: usize,
    pub online: bool,
    pub last_error: Option<String>,
}

#[derive(Debug, Serialize, Deserialize)]
struct SaveMeetingTypePayload {
    id: String,
    req: SaveMeetingTypeRequest,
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

/// A queued note edit. Never more than one per note: later edits replace its text. The base
/// revision is not stored here; it is the local row's revision at the moment of sending.
#[derive(Debug, Serialize, Deserialize)]
struct UpsertNotePayload {
    run_id: String,
    note_id: String,
    req: NoteEdit,
    /// Text the server held when this edit began; empty when it had none.
    #[serde(default)]
    base_body: String,
}

#[derive(Debug, Serialize, Deserialize)]
struct NoteEdit {
    path: Option<String>,
    kind: String,
    body: String,
}

/// A queued roll-call edit, with the same one-per-run rule as [`UpsertNotePayload`].
#[derive(Debug, Serialize, Deserialize)]
struct UpsertRollCallPayload {
    run_id: String,
    req: RollCallEdit,
    /// Roll call the server held when this edit began.
    #[serde(default)]
    base_data: Option<RollCallData>,
}

#[derive(Debug, Serialize, Deserialize)]
struct RollCallEdit {
    data: RollCallData,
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

/// Offline-capable client that persists every mutation locally and replays FIFO to the server.
pub struct SyncClient {
    store: LocalStore,
    api: MeetingApiClient,
}

impl SyncClient {
    pub fn new(store: LocalStore, api: MeetingApiClient) -> Self {
        Self { store, api }
    }

    pub fn store(&self) -> &LocalStore {
        &self.store
    }

    pub fn store_mut(&mut self) -> &mut LocalStore {
        &mut self.store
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
        let saved = self.save_meeting_type_local(id, title, yaml_content)?;
        let _ = self.flush_outbox();
        Ok(self.store.get_meeting_type(id)?.unwrap_or(saved))
    }

    /// Save a meeting type locally and queue it without network I/O.
    pub(crate) fn save_meeting_type_local(
        &mut self,
        id: &str,
        title: &str,
        yaml_content: &str,
    ) -> ClientResult<MeetingType> {
        let now = self.api.server_now();
        let existing = self.store.get_meeting_type(id)?;
        let version = existing.as_ref().map_or(1, |m| m.version + 1);
        let created_at = existing.as_ref().map_or(now, |m| m.created_at);
        let mt = MeetingType {
            id: id.to_owned(),
            title: title.to_owned(),
            yaml_content: yaml_content.to_owned(),
            content_hash: sha256_hex(yaml_content),
            version,
            created_at,
            updated_at: now,
            deleted_at: None,
        };
        let payload = to_json(&SaveMeetingTypePayload {
            id: id.to_owned(),
            req: SaveMeetingTypeRequest {
                title: title.to_owned(),
                yaml_content: yaml_content.to_owned(),
            },
        })?;
        self.store.transaction(|tx| {
            upsert_meeting_type_conn(tx, &mt)?;
            enqueue_op_conn(tx, None, OutboxOpKind::SaveMeetingType, &payload, now)?;
            Ok(())
        })?;
        Ok(mt)
    }

    pub fn delete_meeting_type(&mut self, id: &str) -> ClientResult<()> {
        self.delete_meeting_type_local(id)?;
        let _ = self.flush_outbox();
        Ok(())
    }

    /// Delete a meeting type locally and queue it without network I/O.
    pub(crate) fn delete_meeting_type_local(&mut self, id: &str) -> ClientResult<()> {
        let now = self.api.server_now();
        let payload = to_json(&IdPayload { id: id.to_owned() })?;
        self.store.transaction(|tx| {
            mark_meeting_type_deleted_conn(tx, id, now)?;
            enqueue_op_conn(tx, None, OutboxOpKind::DeleteMeetingType, &payload, now)?;
            Ok(())
        })
    }

    pub fn start_run(&mut self, req: CreateRunRequest) -> ClientResult<LocalRunSnapshot> {
        let started = self.start_run_local(req)?;
        let _ = self.flush_outbox();
        Ok(self.store.load_run(&started.run.id)?.unwrap_or(started))
    }

    /// Start a run locally and queue it without network I/O.
    pub(crate) fn start_run_local(
        &mut self,
        req: CreateRunRequest,
    ) -> ClientResult<LocalRunSnapshot> {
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
        Ok(LocalRunSnapshot {
            run,
            events: vec![init_event],
            notes: Vec::new(),
            roll_call: None,
            ratings: Vec::new(),
        })
    }

    pub fn update_bounds(
        &mut self,
        run_id: &str,
        started_at: DateTime<Utc>,
        duration_minutes: i32,
    ) -> ClientResult<MeetingRun> {
        let updated = self.update_bounds_local(run_id, started_at, duration_minutes)?;
        let _ = self.flush_outbox();
        Ok(self.store.get_run(run_id)?.unwrap_or(updated))
    }

    /// Change a run's planned times locally and queue it without network I/O.
    pub(crate) fn update_bounds_local(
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
        self.store.transaction(|tx| {
            let mut run = require_open_run(tx, run_id)?;
            run.started_at = req.started_at;
            run.duration_minutes = req.duration_minutes;
            run.updated_at = now;
            upsert_run_conn(tx, &run)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpdateBounds, &payload, now)?;
            Ok(run)
        })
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
        let _ = self.flush_outbox();
        Ok(self.store.list_events(run_id).unwrap_or(local_events))
    }

    /// Persist a note locally in SQLite and enqueue it in the outbox without network I/O.
    /// Notes stay editable after a run is finished.
    pub fn save_note_local(
        &mut self,
        run_id: &str,
        note_id: &str,
        path: Option<String>,
        kind: &str,
        body: &str,
    ) -> ClientResult<RunNote> {
        let now = self.api.server_now();
        self.store.transaction(|tx| {
            require_run(tx, run_id)?;
            let existing = get_note_conn(tx, note_id)?;
            let note = RunNote {
                id: note_id.to_owned(),
                run_id: run_id.to_owned(),
                path: path.clone(),
                kind: kind.to_owned(),
                body: body.to_owned(),
                revision: existing.as_ref().map_or(0, |n| n.revision),
                created_at: existing.as_ref().map_or(now, |n| n.created_at),
                updated_at: now,
            };
            write_note_conn(tx, &note)?;
            let queued = unsent_note_op(tx, run_id, note_id, 0)?;
            let base_body = match (&queued, existing) {
                (Some((_, queued)), _) => queued.base_body.clone(),
                (None, Some(synced)) if synced.revision > 0 => synced.body,
                (None, _) => String::new(),
            };
            let payload = to_json(&UpsertNotePayload {
                run_id: run_id.to_owned(),
                note_id: note_id.to_owned(),
                req: NoteEdit {
                    path,
                    kind: kind.to_owned(),
                    body: body.to_owned(),
                },
                base_body,
            })?;
            match queued {
                Some((seq, _)) => requeue_op_conn(tx, seq, &payload)?,
                None => {
                    enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpsertNote, &payload, now)?;
                }
            }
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
        let note = self.save_note_local(run_id, note_id, path, kind, body)?;
        let _ = self.flush_outbox();
        Ok(self
            .store
            .list_notes(run_id)
            .ok()
            .and_then(|notes| notes.into_iter().find(|n| n.id == note_id))
            .unwrap_or(note))
    }

    pub fn save_roll_call(
        &mut self,
        run_id: &str,
        data: RollCallData,
    ) -> ClientResult<RunRollCall> {
        let saved = self.save_roll_call_local(run_id, data)?;
        let _ = self.flush_outbox();
        Ok(self.store.get_roll_call(run_id)?.unwrap_or(saved))
    }

    /// Save attendance locally and queue it without network I/O.
    pub(crate) fn save_roll_call_local(
        &mut self,
        run_id: &str,
        data: RollCallData,
    ) -> ClientResult<RunRollCall> {
        let now = self.api.server_now();
        self.store.transaction(|tx| {
            require_open_run(tx, run_id)?;
            let existing = get_roll_call_conn(tx, run_id)?;
            let rc = RunRollCall {
                run_id: run_id.to_owned(),
                data: data.clone(),
                revision: existing.as_ref().map_or(0, |r| r.revision),
                updated_at: now,
            };
            write_roll_call_conn(tx, &rc)?;
            let queued = unsent_roll_call_op(tx, run_id, 0)?;
            let base_data = match (&queued, existing) {
                (Some((_, queued)), _) => queued.base_data.clone(),
                (None, Some(synced)) if synced.revision > 0 => Some(synced.data),
                (None, _) => None,
            };
            let payload = to_json(&UpsertRollCallPayload {
                run_id: run_id.to_owned(),
                req: RollCallEdit { data },
                base_data,
            })?;
            match queued {
                Some((seq, _)) => requeue_op_conn(tx, seq, &payload)?,
                None => {
                    enqueue_op_conn(
                        tx,
                        Some(run_id),
                        OutboxOpKind::UpsertRollCall,
                        &payload,
                        now,
                    )?;
                }
            }
            Ok(rc)
        })
    }

    pub fn save_ratings(
        &mut self,
        run_id: &str,
        updates: Vec<RatingUpdate>,
    ) -> ClientResult<Vec<RunRating>> {
        self.save_ratings_local(run_id, updates)?;
        let _ = self.flush_outbox();
        self.store.list_ratings(run_id)
    }

    /// Save ratings locally and queue them without network I/O.
    pub(crate) fn save_ratings_local(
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
            let mut run = require_run(tx, run_id)?;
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
        let _ = self.flush_outbox();
        Ok(self.store.get_run(run_id)?.unwrap_or(updated))
    }

    pub fn delete_run(&mut self, run_id: &str) -> ClientResult<()> {
        self.delete_run_local(run_id)?;
        let _ = self.flush_outbox();
        Ok(())
    }

    /// Delete a run locally and queue it without network I/O.
    pub(crate) fn delete_run_local(&mut self, run_id: &str) -> ClientResult<()> {
        let now = self.api.server_now();
        let payload = to_json(&IdPayload {
            id: run_id.to_owned(),
        })?;
        self.store.transaction(|tx| {
            delete_run_conn(tx, run_id)?;
            // Nothing queued for a deleted run matters any more, and a refused change among it
            // must not hold back the deletion.
            withdraw_run_ops_conn(tx, run_id)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::DeleteRun, &payload, now)?;
            Ok(())
        })
    }

    /// Replay queued operations in FIFO `seq ASC` order.
    /// Permanent 4xx refusals park the failing operation, which holds back the operations that
    /// depend on it (see [`Blocked`]) while everything else still goes out. Transient, network
    /// and sign-in errors stop immediately.
    pub fn flush_outbox(&mut self) -> ClientResult<FlushReport> {
        let mut blocked = Blocked::default();
        for op in self.store.list_parked_ops()? {
            blocked.add(&op);
        }
        let mut merges: HashMap<i64, usize> = HashMap::new();
        let mut after_seq = 0;
        let mut flushed = 0usize;
        let mut last_error: Option<String> = None;

        while let Some(op) = self.store.next_pending_op(after_seq)? {
            if blocked.holds_back(&op) {
                after_seq = op.seq;
                continue;
            }
            let err = match self.replay_op(&op) {
                Ok(settled) => {
                    if settled {
                        flushed += 1;
                        after_seq = op.seq;
                    }
                    continue;
                }
                Err(err) => err,
            };
            let tries = merges.entry(op.seq).or_default();
            *tries += 1;
            if *tries <= MAX_MERGES_PER_FLUSH && self.merge_conflict(&op, &err)? {
                continue;
            }
            let msg = err.to_string();
            if is_permanent_refusal(&err) {
                self.store.park_outbox_op(op.seq, &msg)?;
                blocked.add(&op);
                after_seq = op.seq;
                last_error = Some(msg);
                continue;
            }
            self.store.record_outbox_failure(op.seq, &msg)?;
            return self.flush_report(flushed, !err.is_network(), Some(msg));
        }
        self.flush_report(flushed, true, last_error)
    }

    fn flush_report(
        &self,
        flushed: usize,
        online: bool,
        last_error: Option<String>,
    ) -> ClientResult<FlushReport> {
        Ok(FlushReport {
            flushed,
            remaining: self.store.pending_outbox_count()?,
            parked: self.store.parked_outbox_count()?,
            online,
            last_error,
        })
    }

    /// Folds the server's newer row into the queued edit and stores the result before it is
    /// sent again, so a lost reply is recognised as already saved. Returns whether `err` was
    /// such a conflict.
    fn merge_conflict(&mut self, op: &OutboxOp, err: &ClientError) -> ClientResult<bool> {
        match err {
            ClientError::NoteConflict(remote) => self.merge_note(op.seq, remote)?,
            ClientError::RollCallConflict(remote) => self.merge_roll_call(op.seq, remote)?,
            _ => return Ok(false),
        }
        Ok(true)
    }

    fn merge_note(&mut self, seq: i64, remote: &RunNote) -> ClientResult<()> {
        self.store.transaction(|tx| {
            let Some(raw) = op_payload_conn(tx, seq)? else {
                return Ok(());
            };
            let mut payload: UpsertNotePayload = from_json(&raw)?;
            payload.req.body = merge_note(&payload.base_body, &payload.req.body, &remote.body);
            payload.base_body.clone_from(&remote.body);
            requeue_op_conn(tx, seq, &to_json(&payload)?)?;
            if get_run_conn(tx, &payload.run_id)?.is_some() {
                write_note_conn(
                    tx,
                    &RunNote {
                        id: payload.note_id,
                        run_id: payload.run_id,
                        path: payload.req.path,
                        kind: payload.req.kind,
                        body: payload.req.body,
                        ..remote.clone()
                    },
                )?;
            }
            Ok(())
        })
    }

    fn merge_roll_call(&mut self, seq: i64, remote: &RunRollCall) -> ClientResult<()> {
        self.store.transaction(|tx| {
            let Some(raw) = op_payload_conn(tx, seq)? else {
                return Ok(());
            };
            let mut payload: UpsertRollCallPayload = from_json(&raw)?;
            payload.req.data =
                merge_roll_calls(payload.base_data.as_ref(), &remote.data, &payload.req.data);
            payload.base_data = Some(remote.data.clone());
            requeue_op_conn(tx, seq, &to_json(&payload)?)?;
            if get_run_conn(tx, &payload.run_id)?.is_some() {
                write_roll_call_conn(
                    tx,
                    &RunRollCall {
                        data: payload.req.data,
                        ..remote.clone()
                    },
                )?;
            }
            Ok(())
        })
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

    pub fn discard_parked_op(&mut self, id: i64) -> ClientResult<()> {
        self.store.discard_parked_op(id)
    }

    /// Sends one operation and stores the server's answer. Returns `false` when the operation
    /// was edited while it was being sent and must go out again.
    fn replay_op(&mut self, op: &OutboxOp) -> ClientResult<bool> {
        match op.op_kind {
            OutboxOpKind::SaveMeetingType => {
                let payload: SaveMeetingTypePayload = from_json(&op.payload_json)?;
                let resp = self.api.save_meeting_type(&payload.id, &payload.req)?;
                self.store.complete_op(op, |tx, _| {
                    if !has_unsent_type_op_conn(tx, &payload.id, op.seq)? {
                        upsert_meeting_type_conn(tx, &resp.meeting_type)?;
                    }
                    Ok(())
                })
            }
            OutboxOpKind::DeleteMeetingType => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                accept_missing(self.api.delete_meeting_type(&payload.id))?;
                self.store.complete_op(op, |_, _| Ok(()))
            }
            OutboxOpKind::CreateRun => {
                let req: CreateRunRequest = from_json(&op.payload_json)?;
                let (run, events) = match self.api.create_run(&req) {
                    Ok(resp) => (resp.run, resp.events),
                    Err(ClientError::Conflict(_)) => {
                        let snap = self.api.get_run(&req.id, Some(0))?;
                        (snap.run, snap.events)
                    }
                    Err(err) => return Err(err),
                };
                self.complete_run_op(op, &req.id, |tx| {
                    merge_server_run(tx, &run, op.seq)?;
                    upsert_events(tx, &events)
                })
            }
            OutboxOpKind::UpdateBounds => {
                let payload: UpdateBoundsPayload = from_json(&op.payload_json)?;
                let resp = self.api.update_bounds(&payload.run_id, &payload.req)?;
                self.complete_run_op(op, &payload.run_id, |tx| {
                    merge_server_run(tx, &resp.run, op.seq)
                })
            }
            OutboxOpKind::AppendEvents => {
                let payload: AppendEventsPayload = from_json(&op.payload_json)?;
                let resp = self.api.append_events(&payload.run_id, &payload.req)?;
                self.complete_run_op(op, &payload.run_id, |tx| {
                    upsert_events(tx, &resp.events)?;
                    set_run_change_seq_conn(tx, &payload.run_id, resp.change_seq, resp.server_time)
                })
            }
            OutboxOpKind::UpsertNote => self.replay_note(op),
            OutboxOpKind::UpsertRollCall => self.replay_roll_call(op),
            OutboxOpKind::UpdateRatings => {
                let payload: UpdateRatingsPayload = from_json(&op.payload_json)?;
                let resp = self.api.update_ratings(&payload.run_id, &payload.req)?;
                self.complete_run_op(op, &payload.run_id, |tx| {
                    set_run_change_seq_conn(
                        tx,
                        &payload.run_id,
                        resp.change_seq,
                        resp.server_time,
                    )?;
                    if !has_unsent_op_conn(tx, &payload.run_id, op.op_kind, op.seq)? {
                        replace_ratings_conn(tx, &payload.run_id, &resp.ratings)?;
                    }
                    Ok(())
                })
            }
            OutboxOpKind::FinishRun => {
                let payload: FinishRunPayload = from_json(&op.payload_json)?;
                let resp = self.api.finish_run(&payload.run_id, &payload.req)?;
                self.complete_run_op(op, &payload.run_id, |tx| {
                    merge_server_run(tx, &resp.run, op.seq)
                })
            }
            OutboxOpKind::DeleteRun => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                accept_missing(self.api.delete_run(&payload.id))?;
                self.store.complete_op(op, |_, _| Ok(()))
            }
        }
    }

    /// Settles a run operation, storing the answer only while the run still exists locally: it
    /// may have been deleted here before or while the operation was sent.
    fn complete_run_op(
        &mut self,
        op: &OutboxOp,
        run_id: &str,
        apply: impl FnOnce(&rusqlite::Connection) -> ClientResult<()>,
    ) -> ClientResult<bool> {
        self.store.complete_op(op, |tx, _| {
            if get_run_conn(tx, run_id)?.is_some() {
                apply(tx)?;
            }
            Ok(())
        })
    }

    fn replay_note(&mut self, op: &OutboxOp) -> ClientResult<bool> {
        let payload: UpsertNotePayload = from_json(&op.payload_json)?;
        let (run_id, note_id) = (&payload.run_id, &payload.note_id);
        if unsent_note_op(self.store.conn(), run_id, note_id, op.seq)?.is_some() {
            return self.store.complete_op(op, |_, _| Ok(()));
        }
        let base_revision = self.store.get_note(note_id)?.map_or(0, |n| n.revision);
        let resp = self.api.upsert_note(
            run_id,
            note_id,
            &UpsertNoteRequest {
                path: payload.req.path.clone(),
                kind: payload.req.kind.clone(),
                body: payload.req.body.clone(),
                base_revision,
            },
        )?;
        self.store.complete_op(op, |tx, sent| {
            if get_run_conn(tx, run_id)?.is_none() {
                return Ok(());
            }
            set_run_change_seq_conn(tx, run_id, resp.change_seq, resp.server_time)?;
            if sent != SentOp::EditedSince {
                return write_note_conn(tx, &resp.note);
            }
            if let Some(mut local) = get_note_conn(tx, note_id)? {
                local.revision = resp.note.revision;
                write_note_conn(tx, &local)?;
            }
            if let Some(raw) = op_payload_conn(tx, op.seq)? {
                let mut newer: UpsertNotePayload = from_json(&raw)?;
                newer.base_body.clone_from(&resp.note.body);
                requeue_op_conn(tx, op.seq, &to_json(&newer)?)?;
            }
            Ok(())
        })
    }

    fn replay_roll_call(&mut self, op: &OutboxOp) -> ClientResult<bool> {
        let payload: UpsertRollCallPayload = from_json(&op.payload_json)?;
        let run_id = &payload.run_id;
        if unsent_roll_call_op(self.store.conn(), run_id, op.seq)?.is_some() {
            return self.store.complete_op(op, |_, _| Ok(()));
        }
        let base_revision = self.store.get_roll_call(run_id)?.map_or(0, |r| r.revision);
        let resp = self.api.upsert_roll_call(
            run_id,
            &UpsertRollCallRequest {
                data: payload.req.data.clone(),
                base_revision,
            },
        )?;
        self.store.complete_op(op, |tx, sent| {
            if get_run_conn(tx, run_id)?.is_none() {
                return Ok(());
            }
            set_run_change_seq_conn(tx, run_id, resp.change_seq, resp.server_time)?;
            if sent != SentOp::EditedSince {
                return write_roll_call_conn(tx, &resp.roll_call);
            }
            if let Some(mut local) = get_roll_call_conn(tx, run_id)? {
                local.revision = resp.roll_call.revision;
                write_roll_call_conn(tx, &local)?;
            }
            if let Some(raw) = op_payload_conn(tx, op.seq)? {
                let mut newer: UpsertRollCallPayload = from_json(&raw)?;
                newer.base_data = Some(resp.roll_call.data.clone());
                requeue_op_conn(tx, op.seq, &to_json(&newer)?)?;
            }
            Ok(())
        })
    }

    /// Fetch the library overview and keep its meeting types and most recent runs ready for
    /// offline use. Only what changed since the last pull is downloaded.
    pub fn pull_library(&mut self) -> ClientResult<LibraryView> {
        let view = self.api.get_library()?;
        self.pull_types(&view)?;
        self.pull_recent_runs(&view)?;
        if let Some(latest) = &view.latest_run_id
            && self.store.get_run(latest)?.is_some()
        {
            self.store.set_latest_run_id(Some(latest))?;
        }
        Ok(view)
    }

    fn pull_types(&mut self, view: &LibraryView) -> ClientResult<()> {
        for summary in &view.types {
            let local = self.store.get_meeting_type(&summary.id)?;
            let is_current = local.as_ref().is_some_and(|local| {
                local.version == summary.version
                    && local.content_hash == summary.content_hash
                    && local.title == summary.title
                    && local.deleted_at.is_some() == summary.deleted
            });
            // A type that only survives in old runs has no content to fetch.
            if is_current
                || summary.content_hash.is_empty()
                || self.store.has_unsent_meeting_type_op(&summary.id)?
            {
                continue;
            }
            if summary.deleted {
                self.store
                    .mark_meeting_type_deleted(&summary.id, view.server_time)?;
                continue;
            }
            accept_missing(self.pull_meeting_type(&summary.id).map(|_| ()))?;
        }
        if view.lists_every_type() {
            let listed: HashSet<&str> = view.types.iter().map(|t| t.id.as_str()).collect();
            for local in self.store.list_meeting_types()? {
                if !listed.contains(local.id.as_str())
                    && !self.store.has_unsent_meeting_type_op(&local.id)?
                {
                    self.store
                        .mark_meeting_type_deleted(&local.id, view.server_time)?;
                }
            }
        }
        Ok(())
    }

    fn pull_recent_runs(&mut self, view: &LibraryView) -> ClientResult<()> {
        let mut listed: HashMap<&str, &RunSummary> = HashMap::new();
        for run in view
            .current
            .iter()
            .chain(&view.unfinished)
            .chain(&view.completed)
        {
            listed.insert(&run.id, run);
        }
        let mut recent: Vec<&RunSummary> = listed.values().copied().collect();
        recent.sort_by_key(|run| std::cmp::Reverse(run.started_at));
        for run in recent.into_iter().take(OFFLINE_RUN_LIMIT) {
            if self.store.pulled_change_seq(&run.id)? != run.change_seq
                && !self.store.has_unsent_op(&run.id, OutboxOpKind::DeleteRun)?
            {
                accept_missing(self.pull_run(&run.id).map(|_| ()))?;
            }
        }
        if view.lists_every_run() {
            for local in self.store.list_runs()? {
                if !listed.contains_key(local.id.as_str())
                    && !self.store.has_unsent_run_ops(&local.id)?
                {
                    self.store.delete_run(&local.id)?;
                }
            }
        }
        Ok(())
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
        self.apply_snapshot(&snap, newest_seq(&snap, last_pulled))?;
        self.store
            .load_run(run_id)?
            .ok_or_else(|| ClientError::NotFound(format!("run {run_id} missing after pull")))
    }

    /// Stores a snapshot the page fetched. One that starts after a gap is left for the next pull.
    pub(crate) fn cache_snapshot(
        &mut self,
        snap: &RunSnapshot,
        since_seq: i64,
    ) -> ClientResult<()> {
        let last_pulled = self.store.last_pulled_seq(&snap.run.id)?;
        if since_seq > last_pulled {
            return Ok(());
        }
        self.apply_snapshot(snap, newest_seq(snap, last_pulled))
    }

    fn apply_snapshot(&mut self, snap: &RunSnapshot, pulled_seq: i64) -> ClientResult<()> {
        let run_id = &snap.run.id;
        self.store.transaction(|tx| {
            if has_unsent_op_conn(tx, run_id, OutboxOpKind::DeleteRun, 0)? {
                return Ok(());
            }
            merge_server_run(tx, &snap.run, 0)?;
            upsert_events(tx, &snap.events)?;
            for note in &snap.notes {
                if unsent_note_op(tx, run_id, &note.id, 0)?.is_none() {
                    upsert_note_if_newer_conn(tx, note)?;
                }
            }
            if let Some(roll_call) = &snap.roll_call
                && unsent_roll_call_op(tx, run_id, 0)?.is_none()
            {
                upsert_roll_call_if_newer_conn(tx, roll_call)?;
            }
            if !has_unsent_op_conn(tx, run_id, OutboxOpKind::UpdateRatings, 0)? {
                replace_ratings_conn(tx, run_id, &snap.ratings)?;
            }
            set_last_pulled_seq_conn(tx, run_id, pulled_seq)?;
            set_pulled_change_seq_conn(tx, run_id, snap.run.change_seq)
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

fn is_permanent_refusal(err: &ClientError) -> bool {
    match err {
        // Merged and resent; only a run of simultaneous edits leaves one for the next sync.
        ClientError::NoteConflict(_) | ClientError::RollCallConflict(_) => false,
        _ => {
            matches!(err.http_status(), Some(400..=499))
                && !matches!(err.http_status(), Some(401 | 408 | 429))
        }
    }
}

/// Runs whose refused (parked) operations hold back later ones. A note depends only on its run
/// existing, so a refused event or a run finished elsewhere never holds back written text.
#[derive(Debug, Default)]
struct Blocked {
    runs: HashSet<String>,
    uncreated_runs: HashSet<String>,
}

impl Blocked {
    fn add(&mut self, op: &OutboxOp) {
        let Some(run_id) = &op.run_id else {
            return;
        };
        if op.op_kind == OutboxOpKind::CreateRun {
            self.uncreated_runs.insert(run_id.clone());
        }
        if op.op_kind != OutboxOpKind::UpsertNote {
            self.runs.insert(run_id.clone());
        }
    }

    fn holds_back(&self, op: &OutboxOp) -> bool {
        let Some(run_id) = &op.run_id else {
            return false;
        };
        match op.op_kind {
            OutboxOpKind::UpsertNote => self.uncreated_runs.contains(run_id),
            _ => self.runs.contains(run_id),
        }
    }
}

fn newest_seq(snap: &RunSnapshot, at_least: i64) -> i64 {
    snap.events.iter().map(|ev| ev.seq).fold(at_least, i64::max)
}

/// Treats "already gone" as success for deletions and refreshes.
fn accept_missing(result: ClientResult<()>) -> ClientResult<()> {
    match result {
        Err(ClientError::NotFound(_)) => Ok(()),
        other => other,
    }
}

fn unsent_note_op(
    conn: &rusqlite::Connection,
    run_id: &str,
    note_id: &str,
    after_seq: i64,
) -> ClientResult<Option<(i64, UpsertNotePayload)>> {
    for (seq, raw) in unsent_ops_conn(conn, Some(run_id), OutboxOpKind::UpsertNote, after_seq)?
        .into_iter()
        .rev()
    {
        let payload: UpsertNotePayload = from_json(&raw)?;
        if payload.note_id == note_id {
            return Ok(Some((seq, payload)));
        }
    }
    Ok(None)
}

fn unsent_roll_call_op(
    conn: &rusqlite::Connection,
    run_id: &str,
    after_seq: i64,
) -> ClientResult<Option<(i64, UpsertRollCallPayload)>> {
    unsent_ops_conn(conn, Some(run_id), OutboxOpKind::UpsertRollCall, after_seq)?
        .pop()
        .map(|(seq, raw)| Ok((seq, from_json(&raw)?)))
        .transpose()
}

pub(crate) fn upsert_events(
    conn: &rusqlite::Connection,
    events: &[TimingEvent],
) -> ClientResult<()> {
    events.iter().try_for_each(|ev| upsert_event_conn(conn, ev))
}

/// Stores a server `MeetingRun` without overwriting fields that unsent operations queued after
/// `after_seq` still own.
pub(crate) fn merge_server_run(
    conn: &rusqlite::Connection,
    server_run: &MeetingRun,
    after_seq: i64,
) -> ClientResult<()> {
    let unsent = |kind| has_unsent_op_conn(conn, &server_run.id, kind, after_seq);
    let mut merged = server_run.clone();
    if let Some(local) = get_run_conn(conn, &server_run.id)? {
        if unsent(OutboxOpKind::UpdateBounds)? {
            merged.started_at = local.started_at;
            merged.duration_minutes = local.duration_minutes;
        }
        if unsent(OutboxOpKind::FinishRun)? && local.completed_at.is_some() {
            merged.completed_at = local.completed_at;
            merged.finish_summary = local.finish_summary;
        }
        if unsent(OutboxOpKind::AppendEvents)? {
            merged.active_path = local.active_path;
        }
    }
    upsert_run_conn(conn, &merged)
}

fn require_run(conn: &rusqlite::Connection, run_id: &str) -> ClientResult<MeetingRun> {
    get_run_conn(conn, run_id)?
        .ok_or_else(|| ClientError::NotFound(format!("run {run_id} not found locally")))
}

fn require_open_run(conn: &rusqlite::Connection, run_id: &str) -> ClientResult<MeetingRun> {
    let run = require_run(conn, run_id)?;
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
            if let Some((section, _)) = path.split_once('/') {
                run.active_path = Some(format!("{section}/section"));
            }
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
