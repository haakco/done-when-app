//! Serves the web page's meeting requests inside a native shell: they go to the server while it
//! is reachable, and into the local store and outbox when it is not.

use serde::Serialize;
use serde::de::DeserializeOwned;

use crate::dto::{
    AppendEventsRequest, AppendEventsResponse, CreateRunRequest, CreateRunResponse, ErrorResponse,
    FinishRunRequest, FinishRunResponse, MeetingTypeResponse, NoteResponse, RatingsResponse,
    RollCallData, RollCallResponse, RunResponse, RunSnapshot, SaveMeetingTypeRequest,
    UpdateBoundsRequest, UpdateRatingsRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::http_proxy::{RawHttpRequest, RawHttpResponse};
use crate::local_store::{
    get_run_conn, replace_ratings_conn, set_run_change_seq_conn, upsert_note_if_newer_conn,
    upsert_roll_call_if_newer_conn,
};
use crate::session::ClientSession;
use crate::sync::{SyncClient, merge_server_run, upsert_events};

/// A meeting change the page asked for, understood well enough to be stored offline.
enum MeetingWrite {
    SaveType(String, SaveMeetingTypeRequest),
    DeleteType(String),
    CreateRun(CreateRunRequest),
    Bounds(String, UpdateBoundsRequest),
    Events(String, AppendEventsRequest),
    Note(String, String, NoteWrite),
    RollCall(String, RollCallWrite),
    Ratings(String, UpdateRatingsRequest),
    Finish(String, FinishRunRequest),
    DeleteRun(String),
}

#[derive(serde::Deserialize)]
#[serde(rename_all = "camelCase")]
struct NoteWrite {
    path: Option<String>,
    kind: String,
    body: String,
    base_revision: Option<i64>,
}

#[derive(serde::Deserialize)]
#[serde(rename_all = "camelCase")]
struct RollCallWrite {
    data: RollCallData,
    base_revision: Option<i64>,
}

enum MeetingRead {
    Library,
    Type(String),
    Run { id: String, since_seq: i64 },
}

impl SyncClient {
    /// Answers one page request. Reads and writes for meetings keep the local store current;
    /// while the server cannot be reached a write is stored and queued, and the answer has the
    /// same shape the server would have sent. Everything else is passed straight through.
    pub fn api_request(
        &mut self,
        session: &ClientSession,
        request: &RawHttpRequest,
    ) -> ClientResult<RawHttpResponse> {
        let path = request.path.split('?').next().unwrap_or_default();
        let segments = path
            .strip_prefix("/api/v1/")
            .unwrap_or_default()
            .split('/')
            .map(decode_segment)
            .collect::<ClientResult<Vec<_>>>()?;
        let segments: Vec<&str> = segments.iter().map(String::as_str).collect();
        if request.method.eq_ignore_ascii_case("GET") {
            return match parse_read(&segments, &request.path) {
                Some(read) => self.read(session, request, &read),
                None => session.raw_request(request),
            };
        }
        match parse_write(&request.method, &segments, request.body.as_deref())? {
            Some(write) => self.write(session, request, write),
            None => session.raw_request(request),
        }
    }

    fn read(
        &mut self,
        session: &ClientSession,
        request: &RawHttpRequest,
        read: &MeetingRead,
    ) -> ClientResult<RawHttpResponse> {
        if self.store().pending_outbox_count()? > 0 {
            self.flush_outbox()?;
        }
        let answer = session.raw_request(request);
        match read {
            MeetingRead::Library => answer,
            MeetingRead::Type(id) => {
                if let Ok(answer) = &answer
                    && answer.is_success()
                {
                    let fetched: MeetingTypeResponse = decode(&answer.body)?;
                    self.store()
                        .upsert_meeting_type_if_clean(&fetched.meeting_type)?;
                }
                let use_local = matches!(&answer, Err(err) if err.is_network())
                    || self.store().has_unsent_meeting_type_op(id)?;
                match self.store().get_meeting_type(id)? {
                    Some(meeting_type) if use_local && meeting_type.deleted_at.is_none() => {
                        ok(&MeetingTypeResponse {
                            meeting_type,
                            server_time: self.api().server_now(),
                        })
                    }
                    _ => answer,
                }
            }
            MeetingRead::Run { id, since_seq } => {
                let answer = answer?;
                if !answer.is_success() {
                    return Ok(answer);
                }
                let snapshot: RunSnapshot = decode(&answer.body)?;
                self.cache_snapshot(&snapshot, *since_seq)?;
                if !self.store().has_unsent_run_ops(id)? {
                    return Ok(answer);
                }
                match self.store().load_run(id)? {
                    Some(local) => ok(&RunSnapshot {
                        run: local.run,
                        events: local.events,
                        notes: local.notes,
                        roll_call: local.roll_call,
                        ratings: local.ratings,
                        server_time: snapshot.server_time,
                    }),
                    None => Ok(answer),
                }
            }
        }
    }

    fn write(
        &mut self,
        session: &ClientSession,
        request: &RawHttpRequest,
        write: MeetingWrite,
    ) -> ClientResult<RawHttpResponse> {
        // Earlier queued changes go first, so the server sees them in the order they were made.
        if self.is_queued_behind(&write)? {
            self.flush_outbox()?;
        }
        if self.is_queued_behind(&write)? {
            let answer = self.store_offline(write);
            self.flush_outbox()?;
            return local_answer(answer);
        }
        match session.raw_request(request) {
            Ok(answer) => {
                if answer.is_success() {
                    self.cache_write(&write, &answer.body)?;
                }
                Ok(answer)
            }
            Err(err) if err.is_network() => match self.store_offline(write) {
                // The meeting was never opened on this computer, so there is nothing to add to.
                Err(ClientError::NotFound(_)) => Err(err),
                answer => local_answer(answer),
            },
            Err(err) => Err(err),
        }
    }

    fn is_queued_behind(&self, write: &MeetingWrite) -> ClientResult<bool> {
        match write {
            MeetingWrite::SaveType(id, _) | MeetingWrite::DeleteType(id) => {
                self.store().has_unsent_meeting_type_op(id)
            }
            MeetingWrite::CreateRun(req) => self.store().has_unsent_run_ops(&req.id),
            MeetingWrite::Bounds(id, _)
            | MeetingWrite::Events(id, _)
            | MeetingWrite::Note(id, _, _)
            | MeetingWrite::RollCall(id, _)
            | MeetingWrite::Ratings(id, _)
            | MeetingWrite::Finish(id, _)
            | MeetingWrite::DeleteRun(id) => self.store().has_unsent_run_ops(id),
        }
    }

    /// Stores `write` in the local database and outbox and answers as the server would.
    fn store_offline(&mut self, write: MeetingWrite) -> ClientResult<RawHttpResponse> {
        let server_time = self.api().server_now();
        match write {
            MeetingWrite::SaveType(id, req) => ok(&MeetingTypeResponse {
                meeting_type: self.save_meeting_type_local(&id, &req.title, &req.yaml_content)?,
                server_time,
            }),
            MeetingWrite::DeleteType(id) => {
                self.delete_meeting_type_local(&id)?;
                Ok(no_content())
            }
            MeetingWrite::CreateRun(req) => {
                let local = self.start_run_local(req)?;
                ok(&CreateRunResponse {
                    run: local.run,
                    events: local.events,
                    server_time,
                })
            }
            MeetingWrite::Bounds(id, req) => ok(&RunResponse {
                run: self.update_bounds_local(&id, req.started_at, req.duration_minutes)?,
                server_time,
            }),
            MeetingWrite::Events(id, req) => {
                let sent: Vec<String> = req.events.iter().map(|ev| ev.id.clone()).collect();
                let mut events = self.record_events_local(&id, req.events)?;
                events.retain(|ev| sent.contains(&ev.id));
                ok(&AppendEventsResponse {
                    events,
                    change_seq: self.local_change_seq(&id)?,
                    server_time,
                })
            }
            MeetingWrite::Note(run_id, note_id, req) => {
                if let Some(current) = self.store().get_note(&note_id)?
                    && is_stale(req.base_revision, current.revision)
                    && current.body != req.body
                {
                    return Err(ClientError::NoteConflict(Box::new(current)));
                }
                ok(&NoteResponse {
                    note: self
                        .save_note_local(&run_id, &note_id, req.path, &req.kind, &req.body)?,
                    change_seq: self.local_change_seq(&run_id)?,
                    server_time,
                })
            }
            MeetingWrite::RollCall(run_id, req) => {
                if let Some(current) = self.store().get_roll_call(&run_id)?
                    && is_stale(req.base_revision, current.revision)
                    && current.data != req.data
                {
                    return Err(ClientError::RollCallConflict(Box::new(current)));
                }
                ok(&RollCallResponse {
                    roll_call: self.save_roll_call_local(&run_id, req.data)?,
                    change_seq: self.local_change_seq(&run_id)?,
                    server_time,
                })
            }
            MeetingWrite::Ratings(run_id, req) => ok(&RatingsResponse {
                ratings: self.save_ratings_local(&run_id, req.ratings)?,
                change_seq: self.local_change_seq(&run_id)?,
                server_time,
            }),
            MeetingWrite::Finish(run_id, req) => ok(&FinishRunResponse {
                run: self.finish_run_local(&run_id, req.completed_at, req.summary)?,
                did_complete: true,
                server_time,
            }),
            MeetingWrite::DeleteRun(run_id) => {
                self.delete_run_local(&run_id)?;
                Ok(no_content())
            }
        }
    }

    /// Mirrors a change the server just accepted into the local store.
    fn cache_write(&mut self, write: &MeetingWrite, body: &str) -> ClientResult<()> {
        match write {
            MeetingWrite::SaveType(..) => {
                let saved: MeetingTypeResponse = decode(body)?;
                self.store().upsert_meeting_type(&saved.meeting_type)
            }
            MeetingWrite::DeleteType(id) => self
                .store()
                .mark_meeting_type_deleted(id, self.api().server_now()),
            MeetingWrite::DeleteRun(id) => self.store().delete_run(id),
            MeetingWrite::CreateRun(_) => {
                let created: CreateRunResponse = decode(body)?;
                self.store().upsert_run(&created.run)?;
                self.cache_run_change(&created.run.id, |tx| upsert_events(tx, &created.events))?;
                self.store().set_latest_run_id(Some(&created.run.id))
            }
            MeetingWrite::Bounds(id, _) => {
                let changed: RunResponse = decode(body)?;
                self.cache_run_change(id, |tx| merge_server_run(tx, &changed.run, 0).map(|_| ()))
            }
            MeetingWrite::Finish(id, _) => {
                let finished: FinishRunResponse = decode(body)?;
                self.cache_run_change(id, |tx| merge_server_run(tx, &finished.run, 0).map(|_| ()))
            }
            MeetingWrite::Events(id, _) => {
                let saved: AppendEventsResponse = decode(body)?;
                self.cache_run_change(id, |tx| {
                    upsert_events(tx, &saved.events)?;
                    set_run_change_seq_conn(tx, id, saved.change_seq, saved.server_time)
                })
            }
            MeetingWrite::Note(id, _, _) => {
                let saved: NoteResponse = decode(body)?;
                self.cache_run_change(id, |tx| upsert_note_if_newer_conn(tx, &saved.note))
            }
            MeetingWrite::RollCall(id, _) => {
                let saved: RollCallResponse = decode(body)?;
                self.cache_run_change(id, |tx| {
                    upsert_roll_call_if_newer_conn(tx, &saved.roll_call)
                })
            }
            MeetingWrite::Ratings(id, _) => {
                let saved: RatingsResponse = decode(body)?;
                self.cache_run_change(id, |tx| replace_ratings_conn(tx, id, &saved.ratings))
            }
        }
    }

    fn cache_run_change(
        &mut self,
        run_id: &str,
        apply: impl FnOnce(&rusqlite::Connection) -> ClientResult<()>,
    ) -> ClientResult<()> {
        self.store_mut().transaction(|tx| {
            if get_run_conn(tx, run_id)?.is_some() {
                apply(tx)?;
            }
            Ok(())
        })
    }

    fn local_change_seq(&self, run_id: &str) -> ClientResult<i64> {
        Ok(self
            .store()
            .get_run(run_id)?
            .map_or(0, |run| run.change_seq))
    }
}

fn is_stale(base_revision: Option<i64>, current: i64) -> bool {
    base_revision.is_some_and(|base| base != current)
}

fn parse_read(segments: &[&str], path: &str) -> Option<MeetingRead> {
    match segments {
        ["library"] => Some(MeetingRead::Library),
        ["meeting-types", id] => Some(MeetingRead::Type((*id).to_owned())),
        ["meeting-runs", id] => Some(MeetingRead::Run {
            id: (*id).to_owned(),
            since_seq: path
                .split_once("sinceSeq=")
                .and_then(|(_, rest)| rest.split('&').next())
                .and_then(|raw| raw.parse().ok())
                .unwrap_or(0),
        }),
        _ => None,
    }
}

fn parse_write(
    method: &str,
    segments: &[&str],
    body: Option<&str>,
) -> ClientResult<Option<MeetingWrite>> {
    let body = body.unwrap_or_default();
    let method = method.trim().to_ascii_uppercase();
    Ok(Some(match (method.as_str(), segments) {
        ("POST", ["meeting-runs"]) => MeetingWrite::CreateRun(decode(body)?),
        // Fixed route next to the ones addressed by id.
        (_, ["meeting-types", "import"]) => return Ok(None),
        ("PUT", ["meeting-types", id]) => MeetingWrite::SaveType((*id).into(), decode(body)?),
        ("DELETE", ["meeting-types", id]) => MeetingWrite::DeleteType((*id).into()),
        ("PATCH", ["meeting-runs", id, "bounds"]) => {
            MeetingWrite::Bounds((*id).into(), decode(body)?)
        }
        ("POST", ["meeting-runs", id, "events"]) => {
            MeetingWrite::Events((*id).into(), decode(body)?)
        }
        ("PUT", ["meeting-runs", id, "notes", note_id]) => {
            MeetingWrite::Note((*id).into(), (*note_id).into(), decode(body)?)
        }
        ("PUT", ["meeting-runs", id, "roll-call"]) => {
            MeetingWrite::RollCall((*id).into(), decode(body)?)
        }
        ("PUT", ["meeting-runs", id, "ratings"]) => {
            MeetingWrite::Ratings((*id).into(), decode(body)?)
        }
        ("POST", ["meeting-runs", id, "finish"]) => {
            MeetingWrite::Finish((*id).into(), decode(body)?)
        }
        ("DELETE", ["meeting-runs", id]) => MeetingWrite::DeleteRun((*id).into()),
        _ => return Ok(None),
    }))
}

fn local_answer(answer: ClientResult<RawHttpResponse>) -> ClientResult<RawHttpResponse> {
    #[derive(Serialize)]
    #[serde(rename_all = "camelCase")]
    struct Conflict<T> {
        #[serde(flatten)]
        error: ErrorResponse,
        #[serde(flatten)]
        row: T,
    }
    #[derive(Serialize)]
    struct NoteRow {
        note: Box<crate::dto::RunNote>,
    }
    #[derive(Serialize)]
    #[serde(rename_all = "camelCase")]
    struct RollCallRow {
        roll_call: Box<crate::dto::RunRollCall>,
    }
    let error = |err: &ClientError, code: &str| ErrorResponse {
        error: code.to_owned(),
        message: err.to_string(),
    };
    match answer {
        Err(err @ ClientError::RunFinished(_)) => json(409, &error(&err, "run_finished")),
        Err(ref err @ ClientError::NoteConflict(ref note)) => json(
            409,
            &Conflict {
                error: error(err, "conflict"),
                row: NoteRow { note: note.clone() },
            },
        ),
        Err(ref err @ ClientError::RollCallConflict(ref roll_call)) => json(
            409,
            &Conflict {
                error: error(err, "conflict"),
                row: RollCallRow {
                    roll_call: roll_call.clone(),
                },
            },
        ),
        other => other,
    }
}

fn ok<T: Serialize>(body: &T) -> ClientResult<RawHttpResponse> {
    json(200, body)
}

fn no_content() -> RawHttpResponse {
    RawHttpResponse {
        status: 204,
        content_type: None,
        body: String::new(),
    }
}

fn json<T: Serialize>(status: u16, body: &T) -> ClientResult<RawHttpResponse> {
    Ok(RawHttpResponse {
        status,
        content_type: Some("application/json".to_owned()),
        body: serde_json::to_string(body)
            .map_err(|e| ClientError::InvalidInput(format!("encode local response: {e}")))?,
    })
}

fn decode<T: DeserializeOwned>(body: &str) -> ClientResult<T> {
    serde_json::from_str(body)
        .map_err(|e| ClientError::InvalidInput(format!("unexpected meeting data: {e}")))
}

fn decode_segment(raw: &str) -> ClientResult<String> {
    let bytes = raw.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        let escaped = (bytes[i] == b'%')
            .then(|| raw.get(i + 1..i + 3))
            .flatten()
            .and_then(|hex| u8::from_str_radix(hex, 16).ok());
        out.push(escaped.unwrap_or(bytes[i]));
        i += if escaped.is_some() { 3 } else { 1 };
    }
    String::from_utf8(out)
        .map_err(|_| ClientError::InvalidInput("request path is not valid UTF-8".into()))
}
