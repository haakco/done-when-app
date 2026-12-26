//! Local-first sync engine combining `LocalStore` and `MeetingApiClient` with a FIFO outbox.

use std::collections::HashSet;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::api::MeetingApiClient;
use crate::dto::{
    AppendEventItem, AppendEventsRequest, CreateRunRequest, FinishRunRequest, FinishSummary,
    LibraryView, MeetingRun, MeetingType, MeetingTypeSummary, RatingUpdate, RealtimeGrantResponse,
    RollCallData, RunNote, RunRating, RunRollCall, RunSnapshot, SaveMeetingTypeRequest,
    TimingEvent, UpdateBoundsRequest, UpdateRatingsRequest, UpsertNoteRequest,
    UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::local_store::{
    LocalRunSnapshot, LocalStore, OutboxOp, OutboxOpKind, delete_rating_conn, delete_run_conn,
    enqueue_op_conn, get_note_revision_conn, get_roll_call_conn, get_run_conn,
    mark_meeting_type_deleted_conn, set_last_pulled_seq_conn, set_latest_run_id_conn,
    upsert_event_conn, upsert_meeting_type_conn, upsert_note_if_newer_conn, upsert_rating_conn,
    upsert_roll_call_if_newer_conn, upsert_run_conn,
};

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
        let _ = self.flush_outbox();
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
        let _ = self.flush_outbox();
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
        let _ = self.flush_outbox();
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
        let _ = self.flush_outbox();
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
        let _ = self.flush_outbox();
        Ok(self.store.list_events(run_id).unwrap_or(local_events))
    }

    /// Persist a note locally in SQLite and enqueue it in the outbox without network I/O.
    pub fn save_note_local(
        &mut self,
        run_id: &str,
        note_id: &str,
        path: Option<String>,
        kind: &str,
        body: &str,
    ) -> ClientResult<RunNote> {
        let now = self.api.server_now();
        let note = self.store.transaction(|tx| {
            let _ = require_open_run(tx, run_id)?;
            let next_rev = get_note_revision_conn(tx, note_id)?.map_or(1, |r| r + 1);
            let note = RunNote {
                id: note_id.to_owned(),
                run_id: run_id.to_owned(),
                path: path.clone(),
                kind: kind.to_owned(),
                body: body.to_owned(),
                revision: next_rev,
                created_at: now,
                updated_at: now,
            };
            upsert_note_if_newer_conn(tx, &note)?;
            let payload = to_json(&UpsertNotePayload {
                run_id: run_id.to_owned(),
                note_id: note_id.to_owned(),
                req: UpsertNoteRequest {
                    path,
                    kind: kind.to_owned(),
                    body: body.to_owned(),
                    revision: next_rev,
                },
            })?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::UpsertNote, &payload, now)?;
            Ok(note)
        })?;
        Ok(note)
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
        let now = self.api.server_now();
        let rc = self.store.transaction(|tx| {
            let _ = require_open_run(tx, run_id)?;
            let next_rev = get_roll_call_conn(tx, run_id)?.map_or(1, |r| r.revision + 1);
            let rc = RunRollCall {
                run_id: run_id.to_owned(),
                data: data.clone(),
                revision: next_rev,
                updated_at: now,
            };
            upsert_roll_call_if_newer_conn(tx, &rc)?;
            let payload = to_json(&UpsertRollCallPayload {
                run_id: run_id.to_owned(),
                req: UpsertRollCallRequest {
                    data,
                    revision: next_rev,
                },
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
        let _ = self.flush_outbox();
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
            let _ = require_open_run(tx, run_id)?;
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
        let _ = self.flush_outbox();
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
        let _ = self.flush_outbox();
        Ok(self.store.get_run(run_id)?.unwrap_or(updated))
    }

    pub fn delete_run(&mut self, run_id: &str) -> ClientResult<()> {
        let now = self.api.server_now();
        let payload = to_json(&IdPayload {
            id: run_id.to_owned(),
        })?;
        self.store.transaction(|tx| {
            delete_run_conn(tx, run_id)?;
            enqueue_op_conn(tx, Some(run_id), OutboxOpKind::DeleteRun, &payload, now)?;
            Ok(())
        })?;
        let _ = self.flush_outbox();
        Ok(())
    }

    /// Replay queued operations in FIFO `seq ASC` order.
    /// Permanent 4xx refusals park the failing operation (blocking later ops for the same run)
    /// while continuing to flush other runs. Transient/network/auth errors stop immediately.
    pub fn flush_outbox(&mut self) -> ClientResult<FlushReport> {
        let ops = self.store.list_outbox_ops()?;
        let mut blocked_runs: HashSet<String> = self.store.parked_run_ids()?.into_iter().collect();
        let mut flushed = 0usize;
        let mut last_error: Option<String> = None;

        for op in ops {
            if let Some(run_id) = op.run_id.as_deref()
                && blocked_runs.contains(run_id)
            {
                continue;
            }
            match self.replay_op(&op) {
                Ok(()) => {
                    self.store.remove_outbox_op(op.seq)?;
                    flushed += 1;
                }
                Err(err) if is_permanent_refusal(&err) => {
                    let msg = err.to_string();
                    self.store.park_outbox_op(op.seq, &msg)?;
                    if let Some(run_id) = op.run_id {
                        blocked_runs.insert(run_id);
                    }
                    last_error = Some(msg);
                }
                Err(err) => {
                    let msg = err.to_string();
                    self.store.record_outbox_failure(op.seq, &msg)?;
                    return Ok(FlushReport {
                        flushed,
                        remaining: self.store.pending_outbox_count()?,
                        parked: self.store.parked_outbox_count()?,
                        online: !err.is_network(),
                        last_error: Some(msg),
                    });
                }
            }
        }
        Ok(FlushReport {
            flushed,
            remaining: self.store.pending_outbox_count()?,
            parked: self.store.parked_outbox_count()?,
            online: true,
            last_error,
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

    fn replay_op(&mut self, op: &OutboxOp) -> ClientResult<()> {
        match op.op_kind {
            OutboxOpKind::SaveMeetingType => {
                let payload: SaveMeetingTypePayload = from_json(&op.payload_json)?;
                let resp = self.api.save_meeting_type(&payload.id, &payload.req)?;
                if !self
                    .store
                    .has_unsent_meeting_type_op_after(&payload.id, Some(op.seq))?
                {
                    self.store.upsert_meeting_type(&resp.meeting_type)?;
                }
                Ok(())
            }
            OutboxOpKind::DeleteMeetingType => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                match self.api.delete_meeting_type(&payload.id) {
                    Ok(()) | Err(ClientError::NotFound(_)) => Ok(()),
                    Err(e) => Err(e),
                }
            }
            OutboxOpKind::CreateRun => {
                let req: CreateRunRequest = from_json(&op.payload_json)?;
                match self.api.create_run(&req) {
                    Ok(resp) => {
                        self.merge_server_run_preserving_unsent(&resp.run, Some(op.seq))?;
                        for ev in &resp.events {
                            self.store.upsert_event(ev)?;
                        }
                        Ok(())
                    }
                    Err(ClientError::Conflict(_)) => {
                        let snap = self.api.get_run(&req.id, Some(0))?;
                        self.apply_snapshot(&snap, None)?;
                        Ok(())
                    }
                    Err(e) => Err(e),
                }
            }
            OutboxOpKind::UpdateBounds => {
                let payload: UpdateBoundsPayload = from_json(&op.payload_json)?;
                let resp = self.api.update_bounds(&payload.run_id, &payload.req)?;
                self.merge_server_run_preserving_unsent(&resp.run, Some(op.seq))?;
                Ok(())
            }
            OutboxOpKind::AppendEvents => {
                let payload: AppendEventsPayload = from_json(&op.payload_json)?;
                let resp = self.api.append_events(&payload.run_id, &payload.req)?;
                for ev in &resp.events {
                    self.store.upsert_event(ev)?;
                }
                self.store.set_run_change_seq(
                    &payload.run_id,
                    resp.change_seq,
                    resp.server_time,
                )?;
                Ok(())
            }
            OutboxOpKind::UpsertNote => {
                let payload: UpsertNotePayload = from_json(&op.payload_json)?;
                let resp = self
                    .api
                    .upsert_note(&payload.run_id, &payload.note_id, &payload.req)?;
                if !self.store.has_unsent_note_op(
                    &payload.run_id,
                    &payload.note_id,
                    Some(op.seq),
                )? {
                    self.store.upsert_note_if_newer(&resp.note)?;
                }
                self.store.set_run_change_seq(
                    &payload.run_id,
                    resp.change_seq,
                    resp.server_time,
                )?;
                Ok(())
            }
            OutboxOpKind::UpsertRollCall => {
                let payload: UpsertRollCallPayload = from_json(&op.payload_json)?;
                let resp = self.api.upsert_roll_call(&payload.run_id, &payload.req)?;
                if !self.store.has_unsent_op_after(
                    &payload.run_id,
                    OutboxOpKind::UpsertRollCall,
                    op.seq,
                )? {
                    self.store.upsert_roll_call_if_newer(&resp.roll_call)?;
                }
                self.store.set_run_change_seq(
                    &payload.run_id,
                    resp.change_seq,
                    resp.server_time,
                )?;
                Ok(())
            }
            OutboxOpKind::UpdateRatings => {
                let payload: UpdateRatingsPayload = from_json(&op.payload_json)?;
                let resp = self.api.update_ratings(&payload.run_id, &payload.req)?;
                self.store.set_run_change_seq(
                    &payload.run_id,
                    resp.change_seq,
                    resp.server_time,
                )?;
                if !self.store.has_unsent_op_after(
                    &payload.run_id,
                    OutboxOpKind::UpdateRatings,
                    op.seq,
                )? {
                    self.store.replace_ratings(&payload.run_id, &resp.ratings)?;
                }
                Ok(())
            }
            OutboxOpKind::FinishRun => {
                let payload: FinishRunPayload = from_json(&op.payload_json)?;
                let resp = self.api.finish_run(&payload.run_id, &payload.req)?;
                self.merge_server_run_preserving_unsent(&resp.run, Some(op.seq))?;
                Ok(())
            }
            OutboxOpKind::DeleteRun => {
                let payload: IdPayload = from_json(&op.payload_json)?;
                match self.api.delete_run(&payload.id) {
                    Ok(()) | Err(ClientError::NotFound(_)) => Ok(()),
                    Err(e) => Err(e),
                }
            }
        }
    }

    /// Merge a server `MeetingRun` into local SQLite without overwriting fields owned by
    /// still-unsent (pending or parked) local outbox entries.
    fn merge_server_run_preserving_unsent(
        &self,
        server_run: &MeetingRun,
        after_seq: Option<i64>,
    ) -> ClientResult<()> {
        let run_id = &server_run.id;
        let has_delete = match after_seq {
            Some(seq) => self
                .store
                .has_unsent_op_after(run_id, OutboxOpKind::DeleteRun, seq)?,
            None => self.store.has_unsent_op(run_id, OutboxOpKind::DeleteRun)?,
        };
        if has_delete {
            return Ok(());
        }
        let has_bounds = match after_seq {
            Some(seq) => self
                .store
                .has_unsent_op_after(run_id, OutboxOpKind::UpdateBounds, seq)?,
            None => self
                .store
                .has_unsent_op(run_id, OutboxOpKind::UpdateBounds)?,
        };
        let has_finish = match after_seq {
            Some(seq) => self
                .store
                .has_unsent_op_after(run_id, OutboxOpKind::FinishRun, seq)?,
            None => self.store.has_unsent_op(run_id, OutboxOpKind::FinishRun)?,
        };
        let has_events = match after_seq {
            Some(seq) => self
                .store
                .has_unsent_op_after(run_id, OutboxOpKind::AppendEvents, seq)?,
            None => self
                .store
                .has_unsent_op(run_id, OutboxOpKind::AppendEvents)?,
        };

        let mut merged = server_run.clone();
        if let Some(local) = self.store.get_run(run_id)? {
            if has_bounds {
                merged.started_at = local.started_at;
                merged.duration_minutes = local.duration_minutes;
            }
            if has_finish && local.completed_at.is_some() {
                merged.completed_at = local.completed_at;
                merged.finish_summary = local.finish_summary;
            }
            if has_events {
                merged.active_path = local.active_path;
            }
        }
        self.store.upsert_run(&merged)
    }

    /// Fetch the library overview from the server and update the cached latest run ID.
    pub fn pull_library(&mut self) -> ClientResult<LibraryView> {
        let view = self.api.get_library()?;
        if let Some(latest) = &view.latest_run_id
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

    fn apply_snapshot(&mut self, snap: &RunSnapshot, pulled_seq: Option<i64>) -> ClientResult<()> {
        let run_id = &snap.run.id;
        if self.store.has_unsent_op(run_id, OutboxOpKind::DeleteRun)? {
            return Ok(());
        }
        let has_unsent_ratings = self
            .store
            .has_unsent_op(run_id, OutboxOpKind::UpdateRatings)?;
        let has_unsent_bounds = self
            .store
            .has_unsent_op(run_id, OutboxOpKind::UpdateBounds)?;
        let has_unsent_finish = self.store.has_unsent_op(run_id, OutboxOpKind::FinishRun)?;
        let has_unsent_events = self
            .store
            .has_unsent_op(run_id, OutboxOpKind::AppendEvents)?;
        let has_unsent_roll_call = self
            .store
            .has_unsent_op(run_id, OutboxOpKind::UpsertRollCall)?;

        let mut protected_notes = HashSet::new();
        for note in &snap.notes {
            if self.store.has_unsent_note_op(run_id, &note.id, None)? {
                protected_notes.insert(note.id.clone());
            }
        }

        self.store.transaction(|tx| {
            let mut merged_run = snap.run.clone();
            if let Some(local) = get_run_conn(tx, run_id)? {
                if has_unsent_bounds {
                    merged_run.started_at = local.started_at;
                    merged_run.duration_minutes = local.duration_minutes;
                }
                if has_unsent_finish && local.completed_at.is_some() {
                    merged_run.completed_at = local.completed_at;
                    merged_run.finish_summary = local.finish_summary;
                }
                if has_unsent_events {
                    merged_run.active_path = local.active_path;
                }
            }
            upsert_run_conn(tx, &merged_run)?;
            for ev in &snap.events {
                upsert_event_conn(tx, ev)?;
            }
            for note in &snap.notes {
                if !protected_notes.contains(&note.id) {
                    upsert_note_if_newer_conn(tx, note)?;
                }
            }
            if !has_unsent_roll_call && let Some(rc) = &snap.roll_call {
                upsert_roll_call_if_newer_conn(tx, rc)?;
            }
            if let Some(seq) = pulled_seq
                && seq > 0
            {
                set_last_pulled_seq_conn(tx, run_id, seq)?;
            }
            Ok(())
        })?;
        if !has_unsent_ratings {
            self.store.replace_ratings(run_id, &snap.ratings)?;
        }
        Ok(())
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
    match err.http_status() {
        Some(status @ 400..=499) => !matches!(status, 401 | 408 | 429),
        _ => false,
    }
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
