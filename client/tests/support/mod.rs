#![allow(dead_code)]

use std::collections::{BTreeMap, HashMap};
use std::io::{Read, Write};
use std::net::{Shutdown, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::thread::{self, JoinHandle};
use std::time::Duration;

use chrono::{DateTime, Utc};
use done_when_client::dto::{
    AppendEventsResponse, CreateRunResponse, ErrorResponse, FinishRunResponse, FinishSummary,
    LibraryTypeSummary, LibraryView, MeetingRun, MeetingType, MeetingTypeListResponse,
    MeetingTypeResponse, MeetingTypeSummary, NoteResponse, RollCallData, RollCallResponse, RunNote,
    RunRating, RunResponse, RunRollCall, RunSnapshot, RunSummary, TimingEvent,
};
use serde::Deserialize;
use sha2::{Digest, Sha256};

const OWNER_TOKEN_HEADER: &str = "x-donewhen-owner-token";

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct SaveMeetingTypeBody {
    #[serde(default)]
    title: String,
    yaml_content: String,
    expected_version: Option<i64>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct CreateRunBody {
    id: String,
    template_id: String,
    #[serde(default)]
    template_hash: String,
    resolved_template_yaml: String,
    started_at: DateTime<Utc>,
    duration_minutes: i32,
    initial_event_id: String,
    initial_path: String,
    initial_timestamp: Option<DateTime<Utc>>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct UpdateBoundsBody {
    started_at: DateTime<Utc>,
    duration_minutes: i32,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct AppendEventItemBody {
    id: String,
    path: String,
    event_type: String,
    timestamp: DateTime<Utc>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct AppendEventsBody {
    events: Vec<AppendEventItemBody>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct UpsertNoteBody {
    path: Option<String>,
    kind: String,
    body: String,
    base_revision: i64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct UpsertRollCallBody {
    data: RollCallData,
    base_revision: i64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct RatingUpdateBody {
    path: String,
    participant: String,
    score: Option<i32>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct UpdateRatingsBody {
    ratings: Vec<RatingUpdateBody>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct FinishRunBody {
    completed_at: Option<DateTime<Utc>>,
    summary: FinishSummary,
}

#[derive(Default)]
struct ServerState {
    types: BTreeMap<String, MeetingType>,
    runs: HashMap<String, MeetingRun>,
    events: HashMap<String, Vec<TimingEvent>>,
    notes: HashMap<String, Vec<RunNote>>,
    roll_calls: HashMap<String, RunRollCall>,
    ratings: HashMap<String, Vec<RunRating>>,
    latest_run_id: Option<String>,
    get_run_queries: Vec<String>,
    clock_offset_secs: i64,
    next_create_conflict: bool,
    lose_next_answer: bool,
    lose_next_reply: bool,
    frozen_run: Option<RunSnapshot>,
    fail_routes: HashMap<(String, String), (u16, String, String)>,
    required_bearer: Option<String>,
    last_auth_headers: Vec<(Option<String>, Option<String>)>,
    offers_sign_in: bool,
}

impl ServerState {
    fn now(&self) -> DateTime<Utc> {
        Utc::now() + chrono::Duration::seconds(self.clock_offset_secs)
    }
}

pub struct MockServer {
    addr: String,
    online: Arc<AtomicBool>,
    stop: Arc<AtomicBool>,
    write_requests: Arc<AtomicUsize>,
    state: Arc<Mutex<ServerState>>,
    handle: Option<JoinHandle<()>>,
}

impl MockServer {
    pub fn start() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind mock listener");
        listener
            .set_nonblocking(true)
            .expect("set listener nonblocking");
        let addr = format!("http://{}", listener.local_addr().expect("local addr"));
        let online = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let write_requests = Arc::new(AtomicUsize::new(0));
        let state = Arc::new(Mutex::new(ServerState::default()));

        let online_c = Arc::clone(&online);
        let stop_c = Arc::clone(&stop);
        let writes_c = Arc::clone(&write_requests);
        let state_c = Arc::clone(&state);

        let handle = thread::spawn(move || {
            while !stop_c.load(Ordering::SeqCst) {
                match listener.accept() {
                    Ok((stream, _)) => {
                        if !online_c.load(Ordering::SeqCst) {
                            let _ = stream.shutdown(Shutdown::Both);
                            continue;
                        }
                        let writes = Arc::clone(&writes_c);
                        let st = Arc::clone(&state_c);
                        handle_connection(stream, writes, st);
                    }
                    Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });

        Self {
            addr,
            online,
            stop,
            write_requests,
            state,
            handle: Some(handle),
        }
    }

    pub fn base_url(&self) -> &str {
        &self.addr
    }

    pub fn set_online(&self, online: bool) {
        self.online.store(online, Ordering::SeqCst);
    }

    pub fn set_clock_offset_secs(&self, secs: i64) {
        self.state.lock().expect("lock state").clock_offset_secs = secs;
    }

    pub fn force_next_create_conflict(&self, value: bool) {
        self.state.lock().expect("lock state").next_create_conflict = value;
    }

    /// Applies the next write but drops its answer, as a broken connection does.
    pub fn lose_next_answer(&self) {
        self.state.lock().expect("lock state").lose_next_answer = true;
    }

    /// Handles the next request but drops the connection before answering.
    pub fn lose_next_reply(&self) {
        self.state.lock().expect("lock state").lose_next_reply = true;
    }

    /// The run as the server would answer it now, for [`Self::serve_frozen`].
    pub fn freeze_run(&self, id: &str) -> RunSnapshot {
        let st = self.state.lock().expect("lock state");
        RunSnapshot {
            run: st.runs[id].clone(),
            events: st.events.get(id).cloned().unwrap_or_default(),
            notes: st.notes.get(id).cloned().unwrap_or_default(),
            roll_call: st.roll_calls.get(id).cloned(),
            ratings: st.ratings.get(id).cloned().unwrap_or_default(),
            server_time: st.now(),
        }
    }

    /// Answers the next read of a run with an older snapshot, as a slow request does.
    pub fn serve_frozen(&self, snapshot: RunSnapshot) {
        self.state.lock().expect("lock state").frozen_run = Some(snapshot);
    }

    pub fn fail_route(&self, method: &str, path: &str, status: u16, code: &str, message: &str) {
        self.state.lock().expect("lock state").fail_routes.insert(
            (method.to_owned(), path.to_owned()),
            (status, code.to_owned(), message.to_owned()),
        );
    }

    pub fn clear_fail_route(&self, method: &str, path: &str) {
        self.state
            .lock()
            .expect("lock state")
            .fail_routes
            .remove(&(method.to_owned(), path.to_owned()));
    }

    pub fn set_required_bearer(&self, token: Option<&str>) {
        self.state.lock().expect("lock state").required_bearer = token.map(ToOwned::to_owned);
    }

    /// Publishes a native sign-in whose token endpoint nothing listens on.
    pub fn offer_sign_in(&self) {
        self.state.lock().expect("lock state").offers_sign_in = true;
    }

    pub fn note(&self, run_id: &str, note_id: &str) -> Option<RunNote> {
        let st = self.state.lock().expect("lock state");
        st.notes
            .get(run_id)?
            .iter()
            .find(|n| n.id == note_id)
            .cloned()
    }

    pub fn write_requests(&self) -> usize {
        self.write_requests.load(Ordering::SeqCst)
    }

    pub fn reset_write_requests(&self) {
        self.write_requests.store(0, Ordering::SeqCst);
    }

    pub fn get_run_queries(&self) -> Vec<String> {
        self.state
            .lock()
            .expect("lock state")
            .get_run_queries
            .clone()
    }

    pub fn last_auth_headers(&self) -> Vec<(Option<String>, Option<String>)> {
        self.state
            .lock()
            .expect("lock state")
            .last_auth_headers
            .clone()
    }
}

impl Drop for MockServer {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::SeqCst);
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

pub const NATIVE_CLIENT_ID: &str = "native-client";

fn discovery_body(offers_sign_in: bool) -> serde_json::Value {
    let mut body = serde_json::json!({
        "apiBaseUrl": "", "host": "", "siteUuid": "s", "browserKey": "k",
        "environment": "test", "identityMode": "cookieless"
    });
    if offers_sign_in {
        let issuer = "https://127.0.0.1:9";
        body["nativeSignIn"] = serde_json::json!({
            "issuer": issuer,
            "authorizationEndpoint": format!("{issuer}/oauth2/auth"),
            "tokenEndpoint": format!("{issuer}/oauth2/token"),
            "endSessionEndpoint": format!("{issuer}/logout"),
            "deviceEndpoint": format!("{issuer}/device"),
            "clientId": NATIVE_CLIENT_ID,
            "audience": "app-native"
        });
    }
    body
}

struct ParsedRequest {
    method: String,
    path: String,
    query: String,
    headers: HashMap<String, String>,
    body: Vec<u8>,
}

fn read_request(stream: &mut TcpStream) -> Option<ParsedRequest> {
    let _ = stream.set_nonblocking(false);
    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
    let mut buf = Vec::new();
    let mut tmp = [0u8; 4096];
    let header_end = loop {
        match stream.read(&mut tmp) {
            Ok(0) => return None,
            Ok(n) => {
                buf.extend_from_slice(&tmp[..n]);
                if let Some(pos) = find_header_end(&buf) {
                    break pos;
                }
            }
            Err(_) => return None,
        }
    };

    let head = String::from_utf8_lossy(&buf[..header_end]).to_string();
    let mut lines = head.split("\r\n");
    let request_line = lines.next()?;
    let mut parts = request_line.split_whitespace();
    let method = parts.next()?.to_owned();
    let target = parts.next()?.to_owned();
    let (path, query) = match target.split_once('?') {
        Some((p, q)) => (p.to_owned(), q.to_owned()),
        None => (target, String::new()),
    };

    let mut headers = HashMap::new();
    let mut content_length = 0usize;
    for line in lines {
        if let Some((k, v)) = line.split_once(':') {
            let key = k.trim().to_ascii_lowercase();
            let val = v.trim().to_owned();
            if key == "content-length" {
                content_length = val.parse().unwrap_or(0);
            }
            headers.insert(key, val);
        }
    }

    let body_start = header_end + 4;
    let mut body = buf[body_start..].to_vec();
    while body.len() < content_length {
        match stream.read(&mut tmp) {
            Ok(0) => break,
            Ok(n) => body.extend_from_slice(&tmp[..n]),
            Err(_) => break,
        }
    }
    body.truncate(content_length);

    Some(ParsedRequest {
        method,
        path,
        query,
        headers,
        body,
    })
}

fn find_header_end(buf: &[u8]) -> Option<usize> {
    buf.windows(4).position(|w| w == b"\r\n\r\n")
}

fn write_json<T: serde::Serialize>(stream: &mut TcpStream, status: u16, reason: &str, body: &T) {
    let raw = serde_json::to_vec(body).expect("serialize mock response");
    let resp = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json; charset=utf-8\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
        raw.len()
    );
    let _ = stream.write_all(resp.as_bytes());
    let _ = stream.write_all(&raw);
    let _ = stream.flush();
}

fn write_no_content(stream: &mut TcpStream) {
    let _ = stream.write_all(b"HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n");
    let _ = stream.flush();
}

fn write_err(stream: &mut TcpStream, status: u16, reason: &str, code: &str, message: &str) {
    write_json(
        stream,
        status,
        reason,
        &ErrorResponse {
            error: code.into(),
            message: message.into(),
        },
    );
}

fn query_number(query: &str, name: &str) -> Option<usize> {
    query
        .split('&')
        .filter_map(|pair| pair.split_once('='))
        .find(|(key, _)| *key == name)
        .and_then(|(_, value)| value.parse().ok())
}

/// A 409 answer carrying the row the server holds, as `field`.
fn write_conflict<T: serde::Serialize>(
    stream: &mut TcpStream,
    field: &str,
    current: Option<&T>,
    now: DateTime<Utc>,
) {
    let mut body = serde_json::json!({
        "error": "conflict", "message": "stale write", "changeSeq": 0, "serverTime": now,
    });
    if let Some(row) = current {
        body[field] = serde_json::to_value(row).expect("serialize current row");
    }
    write_json(stream, 409, "Conflict", &body);
}

fn sha256_hex(content: &str) -> String {
    let digest = Sha256::digest(content.as_bytes());
    let mut out = String::with_capacity(digest.len() * 2);
    for byte in digest {
        out.push_str(&format!("{byte:02x}"));
    }
    out
}

fn require_auth(req: &ParsedRequest) -> bool {
    req.headers
        .get("authorization")
        .is_some_and(|v| v.starts_with("Bearer ") && v.len() > 7)
        || req
            .headers
            .get(OWNER_TOKEN_HEADER)
            .is_some_and(|v| v.len() >= 16)
}

fn handle_connection(
    mut stream: TcpStream,
    writes: Arc<AtomicUsize>,
    state: Arc<Mutex<ServerState>>,
) {
    let Some(req) = read_request(&mut stream) else {
        return;
    };

    if req.path == "/.well-known/custd.json" {
        let st = state.lock().expect("lock state");
        write_json(&mut stream, 200, "OK", &discovery_body(st.offers_sign_in));
        return;
    }

    if matches!(req.method.as_str(), "POST" | "PUT" | "PATCH" | "DELETE") {
        writes.fetch_add(1, Ordering::SeqCst);
    }

    {
        let mut st = state.lock().expect("lock state");
        st.last_auth_headers.push((
            req.headers.get("authorization").cloned(),
            req.headers.get(OWNER_TOKEN_HEADER).cloned(),
        ));
    }

    if !require_auth(&req) {
        write_err(
            &mut stream,
            401,
            "Unauthorized",
            "unauthorized",
            "missing auth",
        );
        return;
    }

    {
        let st = state.lock().expect("lock state");
        if let Some(ref required) = st.required_bearer {
            let expected = format!("Bearer {required}");
            if req.headers.get("authorization").map(String::as_str) != Some(expected.as_str()) {
                write_err(
                    &mut stream,
                    401,
                    "Unauthorized",
                    "token_expired",
                    "bearer token expired",
                );
                return;
            }
        }
        if let Some((status, code, msg)) =
            st.fail_routes.get(&(req.method.clone(), req.path.clone()))
        {
            write_err(&mut stream, *status, "Error", code, msg);
            return;
        }
    }

    if std::mem::take(&mut state.lock().expect("lock state").lose_next_reply)
        || (req.method != "GET"
            && std::mem::take(&mut state.lock().expect("lock state").lose_next_answer))
    {
        let _ = stream.shutdown(Shutdown::Write);
    }

    let segments: Vec<&str> = req.path.trim_matches('/').split('/').collect();
    match (req.method.as_str(), segments.as_slice()) {
        ("GET", ["api", "v1", "library"]) => {
            let st = state.lock().expect("lock state");
            let now = st.now();
            let mut unfinished = Vec::new();
            let mut completed = Vec::new();
            for run in st.runs.values() {
                let s = RunSummary {
                    id: run.id.clone(),
                    template_id: run.template_id.clone(),
                    template_hash: run.template_hash.clone(),
                    started_at: run.started_at,
                    duration_minutes: run.duration_minutes,
                    completed_at: run.completed_at,
                    change_seq: run.change_seq,
                    finish_summary: run.finish_summary.clone(),
                };
                if run.completed_at.is_some() {
                    completed.push(s);
                } else {
                    unfinished.push(s);
                }
            }
            let current = st
                .latest_run_id
                .as_ref()
                .and_then(|id| st.runs.get(id))
                .map(|run| RunSummary {
                    id: run.id.clone(),
                    template_id: run.template_id.clone(),
                    template_hash: run.template_hash.clone(),
                    started_at: run.started_at,
                    duration_minutes: run.duration_minutes,
                    completed_at: run.completed_at,
                    change_seq: run.change_seq,
                    finish_summary: run.finish_summary.clone(),
                });
            let types = st
                .types
                .values()
                .filter(|t| t.deleted_at.is_none())
                .map(|t| LibraryTypeSummary {
                    id: t.id.clone(),
                    title: t.title.clone(),
                    version: t.version,
                    content_hash: t.content_hash.clone(),
                    deleted: false,
                    run_count: 0,
                    unfinished_count: 0,
                    completed_count: 0,
                    average_actual_duration_seconds: None,
                    average_section_elapsed_seconds: BTreeMap::new(),
                })
                .collect();
            write_json(
                &mut stream,
                200,
                "OK",
                &LibraryView {
                    latest_run_id: st.latest_run_id.clone(),
                    current,
                    unfinished,
                    completed,
                    types,
                    server_time: now,
                    limit: Some(100),
                },
            );
        }
        ("GET", ["api", "v1", "meeting-types"]) => {
            let st = state.lock().expect("lock state");
            let types = st
                .types
                .values()
                .filter(|t| t.deleted_at.is_none())
                .map(|t| MeetingTypeSummary {
                    id: t.id.clone(),
                    title: t.title.clone(),
                    content_hash: t.content_hash.clone(),
                    version: t.version,
                    created_at: t.created_at,
                    updated_at: t.updated_at,
                })
                .skip(query_number(&req.query, "offset").unwrap_or(0))
                .take(query_number(&req.query, "limit").unwrap_or(100).min(200))
                .collect();
            write_json(
                &mut stream,
                200,
                "OK",
                &MeetingTypeListResponse {
                    types,
                    server_time: st.now(),
                },
            );
        }
        ("GET", ["api", "v1", "meeting-types", id]) => {
            let st = state.lock().expect("lock state");
            match st.types.get(*id) {
                Some(t) if t.deleted_at.is_none() => write_json(
                    &mut stream,
                    200,
                    "OK",
                    &MeetingTypeResponse {
                        meeting_type: t.clone(),
                        server_time: st.now(),
                    },
                ),
                _ => write_err(&mut stream, 404, "Not Found", "not_found", "not found"),
            }
        }
        ("PUT", ["api", "v1", "meeting-types", id]) => {
            let Ok(body) = serde_json::from_slice::<SaveMeetingTypeBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let hash = sha256_hex(&body.yaml_content);
            let current = st.types.get(*id).filter(|mt| mt.deleted_at.is_none());
            if let Some(expected) = body.expected_version
                && expected != current.map_or(0, |mt| mt.version)
            {
                write_conflict(&mut stream, "type", current, now);
                return;
            }
            if let Some(existing) = st.types.get(*id)
                && existing.deleted_at.is_none()
                && existing.content_hash == hash
                && existing.title == body.title
            {
                let resp = MeetingTypeResponse {
                    meeting_type: existing.clone(),
                    server_time: now,
                };
                write_json(&mut stream, 200, "OK", &resp);
                return;
            }
            let (version, created_at) = st
                .types
                .get(*id)
                .map_or((1, now), |e| (e.version + 1, e.created_at));
            let mt = MeetingType {
                id: (*id).to_owned(),
                title: body.title,
                yaml_content: body.yaml_content,
                content_hash: hash,
                version,
                created_at,
                updated_at: now,
                deleted_at: None,
            };
            st.types.insert((*id).to_owned(), mt.clone());
            write_json(
                &mut stream,
                200,
                "OK",
                &MeetingTypeResponse {
                    meeting_type: mt,
                    server_time: now,
                },
            );
        }
        ("DELETE", ["api", "v1", "meeting-types", id]) => {
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            match st.types.get_mut(*id) {
                Some(t) if t.deleted_at.is_none() => {
                    t.deleted_at = Some(now);
                    t.updated_at = now;
                    write_no_content(&mut stream);
                }
                _ => write_err(&mut stream, 404, "Not Found", "not_found", "not found"),
            }
        }
        ("POST", ["api", "v1", "meeting-runs"]) => {
            let Ok(body) = serde_json::from_slice::<CreateRunBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            if st.next_create_conflict {
                st.next_create_conflict = false;
                write_err(
                    &mut stream,
                    409,
                    "Conflict",
                    "conflict",
                    "run id already exists",
                );
                return;
            }
            let now = st.now();
            if let Some(existing) = st.runs.get(&body.id) {
                let events = st.events.get(&body.id).cloned().unwrap_or_default();
                write_json(
                    &mut stream,
                    201,
                    "Created",
                    &CreateRunResponse {
                        run: existing.clone(),
                        events,
                        server_time: now,
                    },
                );
                return;
            }
            let hash = if body.template_hash.trim().is_empty() {
                sha256_hex(&body.resolved_template_yaml)
            } else {
                body.template_hash
            };
            let run = MeetingRun {
                id: body.id.clone(),
                template_id: body.template_id,
                template_hash: hash,
                resolved_template_yaml: body.resolved_template_yaml,
                started_at: body.started_at,
                duration_minutes: body.duration_minutes,
                active_path: Some(body.initial_path.clone()),
                completed_at: None,
                change_seq: 1,
                finish_summary: None,
                created_at: now,
                updated_at: now,
            };
            let init_ev = TimingEvent {
                id: body.initial_event_id,
                run_id: body.id.clone(),
                seq: 1,
                path: body.initial_path,
                event_type: "activated".into(),
                timestamp: body.initial_timestamp.unwrap_or(body.started_at),
                created_at: now,
            };
            st.runs.insert(body.id.clone(), run.clone());
            st.events.insert(body.id.clone(), vec![init_ev.clone()]);
            st.latest_run_id = Some(body.id);
            write_json(
                &mut stream,
                201,
                "Created",
                &CreateRunResponse {
                    run,
                    events: vec![init_ev],
                    server_time: now,
                },
            );
        }
        ("GET", ["api", "v1", "meeting-runs", id]) => {
            let mut st = state.lock().expect("lock state");
            st.get_run_queries.push(if req.query.is_empty() {
                (*id).to_owned()
            } else {
                format!("{id}?{}", req.query)
            });
            if let Some(old) = st.frozen_run.take() {
                write_json(&mut stream, 200, "OK", &old);
                return;
            }
            let since = query_number(&req.query, "sinceSeq")
                .and_then(|seq| i64::try_from(seq).ok())
                .unwrap_or(0);
            let Some(run) = st.runs.get(*id).cloned() else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            let events = st
                .events
                .get(*id)
                .map(|evs| evs.iter().filter(|e| e.seq > since).cloned().collect())
                .unwrap_or_default();
            let notes = st.notes.get(*id).cloned().unwrap_or_default();
            let roll_call = st.roll_calls.get(*id).cloned();
            let ratings = st.ratings.get(*id).cloned().unwrap_or_default();
            write_json(
                &mut stream,
                200,
                "OK",
                &RunSnapshot {
                    run,
                    events,
                    notes,
                    roll_call,
                    ratings,
                    server_time: st.now(),
                },
            );
        }
        ("PATCH", ["api", "v1", "meeting-runs", id, "bounds"]) => {
            let Ok(body) = serde_json::from_slice::<UpdateBoundsBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let Some(run) = st.runs.get_mut(*id) else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            if run.completed_at.is_some() {
                write_err(&mut stream, 409, "Conflict", "run_finished", "run finished");
                return;
            }
            run.started_at = body.started_at;
            run.duration_minutes = body.duration_minutes;
            run.change_seq += 1;
            run.updated_at = now;
            let cloned = run.clone();
            write_json(
                &mut stream,
                200,
                "OK",
                &RunResponse {
                    run: cloned,
                    server_time: now,
                },
            );
        }
        ("POST", ["api", "v1", "meeting-runs", id, "events"]) => {
            let Ok(body) = serde_json::from_slice::<AppendEventsBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let Some(completed) = st.runs.get(*id).map(|r| r.completed_at.is_some()) else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            if completed {
                write_err(&mut stream, 409, "Conflict", "run_finished", "run finished");
                return;
            }
            let list = st.events.entry((*id).to_owned()).or_default();
            let mut next_seq = list.iter().map(|e| e.seq).max().unwrap_or(0);
            let mut out = Vec::with_capacity(body.events.len());
            let mut wrote = false;
            for item in body.events {
                if let Some(existing) = list.iter().find(|e| e.id == item.id) {
                    out.push(existing.clone());
                    continue;
                }
                next_seq += 1;
                let ev = TimingEvent {
                    id: item.id,
                    run_id: (*id).to_owned(),
                    seq: next_seq,
                    path: item.path,
                    event_type: item.event_type,
                    timestamp: item.timestamp,
                    created_at: now,
                };
                list.push(ev.clone());
                out.push(ev);
                wrote = true;
            }
            let run = st.runs.get_mut(*id).expect("run exists");
            if wrote {
                run.change_seq += 1;
                run.updated_at = now;
            }
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &AppendEventsResponse {
                    events: out,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("PUT", ["api", "v1", "meeting-runs", id, "notes", note_id]) => {
            let Ok(body) = serde_json::from_slice::<UpsertNoteBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            if !st.runs.contains_key(*id) {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            }
            let notes = st.notes.entry((*id).to_owned()).or_default();
            let (saved, wrote) = if let Some(existing) = notes.iter_mut().find(|n| n.id == *note_id)
            {
                let is_same = existing.path == body.path
                    && existing.kind == body.kind
                    && existing.body == body.body;
                if !is_same && body.base_revision != existing.revision {
                    let conflict = serde_json::json!({
                        "error": "revision_conflict",
                        "message": "the note was changed elsewhere",
                        "note": existing,
                    });
                    write_json(&mut stream, 409, "Conflict", &conflict);
                    return;
                }
                if !is_same {
                    existing.path = body.path;
                    existing.kind = body.kind;
                    existing.body = body.body;
                    existing.revision += 1;
                    existing.updated_at = now;
                }
                (existing.clone(), !is_same)
            } else {
                let note = RunNote {
                    id: (*note_id).to_owned(),
                    run_id: (*id).to_owned(),
                    path: body.path,
                    kind: body.kind,
                    body: body.body,
                    revision: body.base_revision + 1,
                    created_at: now,
                    updated_at: now,
                };
                notes.push(note.clone());
                (note, true)
            };
            let run = st.runs.get_mut(*id).expect("run exists");
            if wrote {
                run.change_seq += 1;
                run.updated_at = now;
            }
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &NoteResponse {
                    note: saved,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("PUT", ["api", "v1", "meeting-runs", id, "roll-call"]) => {
            let Ok(body) = serde_json::from_slice::<UpsertRollCallBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let Some(completed) = st.runs.get(*id).map(|r| r.completed_at.is_some()) else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            if completed {
                write_err(&mut stream, 409, "Conflict", "run_finished", "run finished");
                return;
            }
            let existing = st.roll_calls.get(*id).cloned();
            let is_same = existing.as_ref().is_some_and(|rc| rc.data == body.data);
            if let Some(existing) = &existing
                && !is_same
                && body.base_revision != existing.revision
            {
                let conflict = serde_json::json!({
                    "error": "revision_conflict",
                    "message": "the roll call was changed elsewhere",
                    "rollCall": existing,
                });
                write_json(&mut stream, 409, "Conflict", &conflict);
                return;
            }
            let (saved, wrote) = match existing {
                Some(existing) if is_same => (existing, false),
                _ => {
                    let rc = RunRollCall {
                        run_id: (*id).to_owned(),
                        data: body.data,
                        revision: body.base_revision + 1,
                        updated_at: now,
                    };
                    st.roll_calls.insert((*id).to_owned(), rc.clone());
                    (rc, true)
                }
            };
            let run = st.runs.get_mut(*id).expect("run exists");
            if wrote {
                run.change_seq += 1;
                run.updated_at = now;
            }
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &RollCallResponse {
                    roll_call: saved,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("PUT", ["api", "v1", "meeting-runs", id, "ratings"]) => {
            let Ok(body) = serde_json::from_slice::<UpdateRatingsBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let Some(completed) = st.runs.get(*id).map(|r| r.completed_at.is_some()) else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            if completed {
                write_err(&mut stream, 409, "Conflict", "run_finished", "run finished");
                return;
            }
            let list = st.ratings.entry((*id).to_owned()).or_default();
            for u in body.ratings {
                list.retain(|r| !(r.path == u.path && r.participant == u.participant));
                if let Some(score) = u.score {
                    list.push(RunRating {
                        run_id: (*id).to_owned(),
                        path: u.path,
                        participant: u.participant,
                        score,
                        updated_at: now,
                    });
                }
            }
            list.sort_by(|a, b| {
                a.path
                    .cmp(&b.path)
                    .then_with(|| a.participant.cmp(&b.participant))
            });
            let ratings = list.clone();
            let run = st.runs.get_mut(*id).expect("run exists");
            run.change_seq += 1;
            run.updated_at = now;
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &done_when_client::dto::RatingsResponse {
                    ratings,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("POST", ["api", "v1", "meeting-runs", id, "finish"]) => {
            let Ok(body) = serde_json::from_slice::<FinishRunBody>(&req.body) else {
                write_err(&mut stream, 400, "Bad Request", "invalid_json", "bad body");
                return;
            };
            let mut st = state.lock().expect("lock state");
            let now = st.now();
            let Some(run) = st.runs.get_mut(*id) else {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            };
            let did_complete = if run.completed_at.is_none() {
                run.completed_at = Some(body.completed_at.unwrap_or(now));
                run.finish_summary = Some(body.summary);
                run.change_seq += 1;
                run.updated_at = now;
                true
            } else {
                false
            };
            let cloned = run.clone();
            write_json(
                &mut stream,
                200,
                "OK",
                &FinishRunResponse {
                    run: cloned,
                    did_complete,
                    server_time: now,
                },
            );
        }
        ("DELETE", ["api", "v1", "meeting-runs", id]) => {
            let mut st = state.lock().expect("lock state");
            if st.runs.remove(*id).is_none() {
                write_err(&mut stream, 404, "Not Found", "not_found", "run not found");
                return;
            }
            st.events.remove(*id);
            st.notes.remove(*id);
            st.roll_calls.remove(*id);
            st.ratings.remove(*id);
            if st.latest_run_id.as_deref() == Some(*id) {
                st.latest_run_id = None;
            }
            write_no_content(&mut stream);
        }
        _ => write_err(
            &mut stream,
            404,
            "Not Found",
            "not_found",
            "route not found",
        ),
    }
}
