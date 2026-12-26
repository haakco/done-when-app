//! Integration tests for `done-when meeting` commands against an in-memory `/api/v1/*` server.

use std::collections::{BTreeMap, HashMap};
use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::thread::{self, JoinHandle};
use std::time::Duration;

use chrono::{DateTime, Utc};
use clap::Parser;
use done_when::cli::{Cli, execute};
use done_when_client::dto::{
    AppendEventsResponse, CreateRunResponse, ErrorResponse, FinishRunResponse, FinishSummary,
    LibraryTypeSummary, LibraryView, MeetingRun, MeetingType, MeetingTypeListResponse,
    MeetingTypeResponse, MeetingTypeSummary, NoteResponse, RollCallData, RollCallResponse, RunNote,
    RunRating, RunRollCall, RunSnapshot, RunSummary, TimingEvent,
};
use done_when_core::{
    content_hash, materialize_participants, parse_meeting_yaml, participant_sort_key,
};
use rusqlite::{Connection, params};
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};

const OWNER_TOKEN: &str = "owner-tok-integration-test-012345";
const OWNER_HEADER: &str = "x-donewhen-owner-token";

const STANDUP_YAML: &str = r#"title: Daily Standup
durationMinutes: 15
participants:
  - Alice
  - Bob
  - Carol
  - Dave
sections:
  - slug: go-around
    title: Go-around
    weight: 2
    todos:
      - kind: participants
        order: random
  - slug: wrap
    title: Wrap
    weight: 1
    todos:
      - slug: blockers
        title: Blockers
"#;

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SaveTypeBody {
    title: String,
    yaml_content: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct CreateRunBody {
    id: String,
    template_id: String,
    template_hash: String,
    resolved_template_yaml: String,
    started_at: DateTime<Utc>,
    duration_minutes: i32,
    initial_event_id: String,
    initial_path: String,
    initial_timestamp: Option<DateTime<Utc>>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct AppendEventItemBody {
    id: String,
    path: String,
    event_type: String,
    timestamp: DateTime<Utc>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct AppendEventsBody {
    events: Vec<AppendEventItemBody>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct UpsertNoteBody {
    path: Option<String>,
    kind: String,
    body: String,
    base_revision: i64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct UpsertRollCallBody {
    data: RollCallData,
    base_revision: i64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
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
    fail_routes: HashMap<(String, String), (u16, String, String)>,
    seen_auth: Vec<(Option<String>, Option<String>)>,
}

struct MeetingMockServer {
    base_url: String,
    stop: Arc<AtomicBool>,
    state: Arc<Mutex<ServerState>>,
    handle: Option<JoinHandle<()>>,
}

impl MeetingMockServer {
    fn start() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        let base_url = format!("http://{}", listener.local_addr().unwrap());
        let stop = Arc::new(AtomicBool::new(false));
        let state = Arc::new(Mutex::new(ServerState::default()));

        let stop_c = Arc::clone(&stop);
        let state_c = Arc::clone(&state);
        let base_c = base_url.clone();
        let handle = thread::spawn(move || {
            while !stop_c.load(Ordering::SeqCst) {
                match listener.accept() {
                    Ok((stream, _)) => handle_conn(stream, &base_c, &state_c),
                    Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });
        Self {
            base_url,
            stop,
            state,
            handle: Some(handle),
        }
    }

    fn fail_route(&self, method: &str, path: &str, status: u16, code: &str, msg: &str) {
        self.state.lock().unwrap().fail_routes.insert(
            (method.to_owned(), path.to_owned()),
            (status, code.to_owned(), msg.to_owned()),
        );
    }

    fn seen_auth(&self) -> Vec<(Option<String>, Option<String>)> {
        self.state.lock().unwrap().seen_auth.clone()
    }

    fn clear_seen_auth(&self) {
        self.state.lock().unwrap().seen_auth.clear();
    }
}

impl Drop for MeetingMockServer {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::SeqCst);
        if let Some(h) = self.handle.take() {
            let _ = h.join();
        }
    }
}

struct Request {
    method: String,
    path: String,
    headers: HashMap<String, String>,
    body: Vec<u8>,
}

fn read_request(stream: &mut TcpStream) -> Option<Request> {
    let _ = stream.set_nonblocking(false);
    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
    let mut buf = Vec::new();
    let mut tmp = [0u8; 4096];
    let header_end = loop {
        match stream.read(&mut tmp) {
            Ok(0) => return None,
            Ok(n) => {
                buf.extend_from_slice(&tmp[..n]);
                if let Some(pos) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                    break pos;
                }
            }
            Err(_) => return None,
        }
    };
    let head = String::from_utf8_lossy(&buf[..header_end]).into_owned();
    let mut lines = head.split("\r\n");
    let first = lines.next()?;
    let mut parts = first.split_whitespace();
    let method = parts.next()?.to_owned();
    let target = parts.next()?.to_owned();
    let path = target.split('?').next().unwrap_or(&target).to_owned();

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
    let mut body = buf[header_end + 4..].to_vec();
    while body.len() < content_length {
        match stream.read(&mut tmp) {
            Ok(0) => break,
            Ok(n) => body.extend_from_slice(&tmp[..n]),
            Err(_) => break,
        }
    }
    body.truncate(content_length);
    Some(Request {
        method,
        path,
        headers,
        body,
    })
}

fn write_json<T: serde::Serialize>(stream: &mut TcpStream, status: u16, reason: &str, body: &T) {
    let raw = serde_json::to_vec(body).unwrap();
    let resp = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
        raw.len()
    );
    let _ = stream.write_all(resp.as_bytes());
    let _ = stream.write_all(&raw);
    let _ = stream.flush();
}

fn write_err(stream: &mut TcpStream, status: u16, reason: &str, code: &str, msg: &str) {
    write_json(
        stream,
        status,
        reason,
        &ErrorResponse {
            error: code.to_owned(),
            message: msg.to_owned(),
        },
    );
}

fn sha256_hex(content: &str) -> String {
    let digest = Sha256::digest(content.as_bytes());
    let mut out = String::with_capacity(digest.len() * 2);
    for byte in digest {
        out.push_str(&format!("{byte:02x}"));
    }
    out
}

fn handle_conn(mut stream: TcpStream, base_url: &str, state: &Arc<Mutex<ServerState>>) {
    let Some(req) = read_request(&mut stream) else {
        return;
    };
    if req.method == "GET" && req.path == "/.well-known/custd.json" {
        write_json(
            &mut stream,
            200,
            "OK",
            &serde_json::json!({
                "apiBaseUrl": base_url,
                "host": base_url,
                "siteUuid": "s-1",
                "browserKey": "site_pk_test",
                "environment": "prod",
                "identityMode": "cookieless",
                "capabilities": ["app_data", "sign_in"],
                "nativeSignIn": {
                    "issuer": base_url,
                    "authorizationEndpoint": format!("{base_url}/oauth2/auth"),
                    "tokenEndpoint": format!("{base_url}/oauth2/token"),
                    "endSessionEndpoint": format!("{base_url}/oauth2/sessions/logout"),
                    "deviceEndpoint": format!("{base_url}/oauth2/device/auth"),
                    "clientId": "done-when-native",
                    "audience": "app-native",
                    "redirectUris": ["http://localhost/callback", "http://127.0.0.1/callback"]
                }
            }),
        );
        return;
    }

    let owner_ok = req.headers.get(OWNER_HEADER).map(String::as_str) == Some(OWNER_TOKEN);
    let bearer_ok = req
        .headers
        .get("authorization")
        .is_some_and(|v| v.starts_with("Bearer ") && v.len() > 7);
    {
        let mut st = state.lock().unwrap();
        st.seen_auth.push((
            req.headers.get("authorization").cloned(),
            req.headers.get(OWNER_HEADER).cloned(),
        ));
    }
    if !owner_ok && !bearer_ok {
        write_err(
            &mut stream,
            401,
            "Unauthorized",
            "unauthorized",
            "bad token",
        );
        return;
    }
    if let Some((status, code, msg)) = state
        .lock()
        .unwrap()
        .fail_routes
        .get(&(req.method.clone(), req.path.clone()))
        .cloned()
    {
        write_err(&mut stream, status, "Error", &code, &msg);
        return;
    }

    let segs: Vec<&str> = req.path.trim_matches('/').split('/').collect();
    match (req.method.as_str(), segs.as_slice()) {
        ("GET", ["api", "v1", "library"]) => {
            let st = state.lock().unwrap();
            let now = Utc::now();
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
                    current: None,
                    unfinished,
                    completed,
                    types,
                    server_time: now,
                    limit: None,
                },
            );
        }
        ("GET", ["api", "v1", "meeting-types"]) => {
            let st = state.lock().unwrap();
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
                .collect();
            write_json(
                &mut stream,
                200,
                "OK",
                &MeetingTypeListResponse {
                    types,
                    server_time: Utc::now(),
                },
            );
        }
        ("GET", ["api", "v1", "meeting-types", id]) => {
            let st = state.lock().unwrap();
            match st.types.get(*id) {
                Some(t) if t.deleted_at.is_none() => write_json(
                    &mut stream,
                    200,
                    "OK",
                    &MeetingTypeResponse {
                        meeting_type: t.clone(),
                        server_time: Utc::now(),
                    },
                ),
                _ => write_err(&mut stream, 404, "Not Found", "not_found", "missing type"),
            }
        }
        ("PUT", ["api", "v1", "meeting-types", id]) => {
            let body: SaveTypeBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
            let version = st.types.get(*id).map_or(1, |t| t.version + 1);
            let mt = MeetingType {
                id: (*id).to_owned(),
                title: body.title,
                content_hash: sha256_hex(&body.yaml_content),
                yaml_content: body.yaml_content,
                version,
                created_at: now,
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
        ("POST", ["api", "v1", "meeting-runs"]) => {
            let body: CreateRunBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
            let run = MeetingRun {
                id: body.id.clone(),
                template_id: body.template_id,
                template_hash: body.template_hash,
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
            let ev = TimingEvent {
                id: body.initial_event_id,
                run_id: body.id.clone(),
                seq: 1,
                path: body.initial_path,
                event_type: "activated".to_owned(),
                timestamp: body.initial_timestamp.unwrap_or(body.started_at),
                created_at: now,
            };
            st.runs.insert(body.id.clone(), run.clone());
            st.events.insert(body.id.clone(), vec![ev.clone()]);
            st.latest_run_id = Some(body.id);
            write_json(
                &mut stream,
                201,
                "Created",
                &CreateRunResponse {
                    run,
                    events: vec![ev],
                    server_time: now,
                },
            );
        }
        ("GET", ["api", "v1", "meeting-runs", id]) => {
            let st = state.lock().unwrap();
            let Some(run) = st.runs.get(*id).cloned() else {
                write_err(&mut stream, 404, "Not Found", "not_found", "missing run");
                return;
            };
            write_json(
                &mut stream,
                200,
                "OK",
                &RunSnapshot {
                    run,
                    events: st.events.get(*id).cloned().unwrap_or_default(),
                    notes: st.notes.get(*id).cloned().unwrap_or_default(),
                    roll_call: st.roll_calls.get(*id).cloned(),
                    ratings: st.ratings.get(*id).cloned().unwrap_or_default(),
                    server_time: Utc::now(),
                },
            );
        }
        ("POST", ["api", "v1", "meeting-runs", id, "events"]) => {
            let body: AppendEventsBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
            let list = st.events.entry((*id).to_owned()).or_default();
            let base_seq = list.iter().map(|e| e.seq).max().unwrap_or(0) + 1;
            let mut out = Vec::new();
            for (offset, item) in body.events.into_iter().enumerate() {
                let seq = base_seq + offset as i64;
                let ev = TimingEvent {
                    id: item.id,
                    run_id: (*id).to_owned(),
                    seq,
                    path: item.path,
                    event_type: item.event_type,
                    timestamp: item.timestamp,
                    created_at: now,
                };
                list.push(ev.clone());
                out.push(ev);
            }
            let run = st.runs.get_mut(*id).unwrap();
            run.change_seq += 1;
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
            let body: UpsertNoteBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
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
            st.notes
                .entry((*id).to_owned())
                .or_default()
                .push(note.clone());
            let run = st.runs.get_mut(*id).unwrap();
            run.change_seq += 1;
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &NoteResponse {
                    note,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("PUT", ["api", "v1", "meeting-runs", id, "roll-call"]) => {
            let body: UpsertRollCallBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
            let rc = RunRollCall {
                run_id: (*id).to_owned(),
                data: body.data,
                revision: body.base_revision + 1,
                updated_at: now,
            };
            st.roll_calls.insert((*id).to_owned(), rc.clone());
            let run = st.runs.get_mut(*id).unwrap();
            run.change_seq += 1;
            let change_seq = run.change_seq;
            write_json(
                &mut stream,
                200,
                "OK",
                &RollCallResponse {
                    roll_call: rc,
                    change_seq,
                    server_time: now,
                },
            );
        }
        ("POST", ["api", "v1", "meeting-runs", id, "finish"]) => {
            let body: FinishRunBody = serde_json::from_slice(&req.body).unwrap();
            let mut st = state.lock().unwrap();
            let now = Utc::now();
            let run = st.runs.get_mut(*id).unwrap();
            let did_complete = run.completed_at.is_none();
            if did_complete {
                run.completed_at = Some(body.completed_at.unwrap_or(now));
                run.finish_summary = Some(body.summary);
                run.change_seq += 1;
            }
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
        _ => write_err(&mut stream, 404, "Not Found", "not_found", "unknown route"),
    }
}

fn run_meeting(base: &str, config_dir: &Path, args: &[&str]) -> (i32, String, String) {
    let mut full = vec![
        "done-when",
        "--host",
        base,
        "--api-url",
        base,
        "--owner-token",
        OWNER_TOKEN,
    ];
    full.extend_from_slice(args);
    let cli = Cli::try_parse_from(full).unwrap();
    let (mut out, mut err) = (Vec::new(), Vec::new());
    let code = execute(
        cli,
        config_dir.to_path_buf(),
        &mut std::io::empty(),
        &mut out,
        &mut err,
    );
    (
        code,
        String::from_utf8(out).unwrap(),
        String::from_utf8(err).unwrap(),
    )
}

fn create_synthetic_workspace(run_id: &str) -> crate::support::TempDir {
    let dir = crate::support::temp_config_dir();
    let meetings = dir.join("meetings");
    std::fs::create_dir_all(&meetings).unwrap();
    std::fs::write(meetings.join("standup.yaml"), STANDUP_YAML).unwrap();
    // `.yaml` must take precedence over `.yml` for the same stem.
    std::fs::write(
        meetings.join("standup.yml"),
        "title: Wrong Duplicate\ndurationMinutes: 99\nsections:\n  - slug: s\n    title: S\n",
    )
    .unwrap();

    let db_path = dir.join("meeting-hud.db");
    let conn = Connection::open(&db_path).unwrap();
    conn.execute_batch(
        "CREATE TABLE template_snapshots (hash TEXT PRIMARY KEY, content TEXT NOT NULL);
         CREATE TABLE meeting_runs (
             id TEXT PRIMARY KEY,
             template_id TEXT NOT NULL,
             template_hash TEXT NOT NULL,
             started_at TEXT NOT NULL,
             duration_minutes INTEGER NOT NULL,
             active_path TEXT,
             completed_at TEXT
         );
         CREATE TABLE timing_events (
             id TEXT PRIMARY KEY,
             run_id TEXT NOT NULL,
             path TEXT NOT NULL,
             event_type TEXT NOT NULL,
             timestamp TEXT NOT NULL
         );
         CREATE TABLE run_notes (
             id TEXT PRIMARY KEY,
             run_id TEXT NOT NULL,
             path TEXT,
             kind TEXT NOT NULL,
             body TEXT NOT NULL
         );
         CREATE TABLE run_roll_call (
             run_id TEXT PRIMARY KEY,
             data TEXT NOT NULL
         );",
    )
    .unwrap();

    let tpl_hash = content_hash(STANDUP_YAML);
    conn.execute(
        "INSERT INTO template_snapshots (hash, content) VALUES (?1, ?2)",
        params![tpl_hash, STANDUP_YAML],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at)
         VALUES (?1, 'standup', ?2, '2026-12-01T09:00:00Z', 15, 'go-around/alice', '2026-12-01T09:12:00Z')",
        params![run_id, tpl_hash],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO timing_events (id, run_id, path, event_type, timestamp)
         VALUES ('ev-1', ?1, 'go-around/alice', 'activated', '2026-12-01T09:00:00Z')",
        params![run_id],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO timing_events (id, run_id, path, event_type, timestamp)
         VALUES ('ev-2', ?1, 'wrap/blockers', 'completed', '2026-12-01T09:10:00Z')",
        params![run_id],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO run_notes (id, run_id, path, kind, body)
         VALUES ('n-1', ?1, 'wrap/blockers', 'item', 'Waiting on CI runner')",
        params![run_id],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO run_notes (id, run_id, path, kind, body)
         VALUES ('n-2', ?1, 'go-around/bob', 'spin-off', 'Schedule architecture deep dive')",
        params![run_id],
    )
    .unwrap();
    conn.execute(
        "INSERT INTO run_roll_call (run_id, data)
         VALUES (?1, '{\"original\":[\"Alice\",\"Bob\",\"Carol\",\"Dave\"],\"present\":[\"Alice\",\"Bob\",\"Carol\",\"Dave\"],\"additional\":[]}')",
        params![run_id],
    )
    .unwrap();
    dir
}

#[test]
fn meeting_import_is_idempotent_and_preserves_run_id_and_fnv1a_order() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let legacy_run_id = "legacy-run-2026-12-01";
    let workspace = create_synthetic_workspace(legacy_run_id);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap(), "--json"],
    );
    assert_eq!(code, 0, "{err}");
    assert!(!out.contains(OWNER_TOKEN));
    assert!(!err.contains(OWNER_TOKEN));
    let first: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(first["typesImported"], 1);
    assert_eq!(first["runsImported"], 1);
    assert_eq!(first["eventsImported"], 2);
    assert_eq!(first["notesImported"], 2);

    // Verify run ID preserved and `.yaml` won over `.yml`.
    let parsed = parse_meeting_yaml(STANDUP_YAML).unwrap();
    let materialized = materialize_participants(&parsed, legacy_run_id);
    let expected_order: Vec<&str> = materialized.sections[0]
        .items
        .iter()
        .filter(|i| i.is_participant)
        .map(|i| i.title.as_str())
        .collect();
    let mut manual_slugs = ["alice", "bob", "carol", "dave"];
    manual_slugs.sort_by_key(|s| (participant_sort_key(legacy_run_id, "go-around", s), *s));
    let materialized_slugs: Vec<&str> = materialized.sections[0]
        .items
        .iter()
        .filter(|i| i.is_participant)
        .map(|i| i.slug.as_str())
        .collect();
    assert_eq!(materialized_slugs, manual_slugs);

    // Re-running import must be a no-op.
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap(), "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let second: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(second["typesImported"], 0);
    assert_eq!(second["typesSkipped"], 1);
    assert_eq!(second["runsImported"], 0);
    assert_eq!(second["runsSkipped"], 1);

    // Summary renders exact Markdown with FNV-1a participant order, notes, and spin-offs.
    let (code, md, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "summary", legacy_run_id, "--tz", "UTC"],
    );
    assert_eq!(code, 0, "{err}");
    assert!(md.contains("title: Daily Standup"), "{md}");
    assert!(md.contains("# Go-around (2)"), "{md}");
    assert!(md.contains("# Wrap (1)"), "{md}");
    assert!(md.contains("Waiting on CI runner"), "{md}");
    assert!(md.contains("## Spin-offs"), "{md}");
    assert!(md.contains("Schedule architecture deep dive"), "{md}");

    let positions: Vec<usize> = expected_order
        .iter()
        .map(|name| md.find(&format!("- [ ] {name}")).expect(name))
        .collect();
    let mut sorted_positions = positions.clone();
    sorted_positions.sort();
    assert_eq!(
        positions, sorted_positions,
        "go-around order mismatch:\n{md}"
    );
}

#[test]
fn meeting_types_start_finish_and_sync_round_trip() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let workspace = create_synthetic_workspace("seed-run");

    let (code, _, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap()],
    );
    assert_eq!(code, 0, "{err}");

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "types", "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let listed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(listed["types"][0]["id"], "standup");
    assert_eq!(listed["types"][0]["title"], "Daily Standup");

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "start",
            "standup",
            "--duration",
            "20",
            "--started",
            "2026-12-02T10:00:00Z",
            "--tz",
            "UTC",
            "--json",
        ],
    );
    assert_eq!(code, 0, "{err}");
    let started: Value = serde_json::from_str(&out).unwrap();
    let run_id = started["runId"].as_str().unwrap().to_owned();
    assert_eq!(started["durationMinutes"], 20);
    assert_eq!(started["pendingOps"], 0);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "finish", &run_id, "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let finished: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(finished["runId"], run_id);
    assert_eq!(finished["pendingOps"], 0);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "sync", "--run", &run_id, "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let synced: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(synced["online"], true);
    assert_eq!(synced["remaining"], 0);
    assert_eq!(synced["pulledRunId"], run_id);
    assert!(!out.contains(OWNER_TOKEN));
}

#[test]
fn meeting_commands_work_offline_against_unreachable_host() {
    let config_dir = crate::support::temp_config_dir();
    let unreachable = "http://127.0.0.1:1";

    // Write a template file and save it locally while completely offline (NO --owner-token, NO --api-url!).
    std::fs::create_dir_all(&*config_dir).unwrap();
    let yaml_file = config_dir.join("standup.yaml");
    std::fs::write(&yaml_file, STANDUP_YAML).unwrap();

    let run_offline = |args: &[&str]| {
        let mut full = vec!["done-when", "--host", unreachable];
        full.extend_from_slice(args);
        let cli = Cli::try_parse_from(full).unwrap();
        let (mut out, mut err) = (Vec::new(), Vec::new());
        let code = execute(
            cli,
            config_dir.to_path_buf(),
            &mut std::io::empty(),
            &mut out,
            &mut err,
        );
        (
            code,
            String::from_utf8(out).unwrap(),
            String::from_utf8(err).unwrap(),
        )
    };

    let (code, _, err) = run_offline(&[
        "meeting",
        "types",
        "--save",
        "standup",
        "--file",
        yaml_file.to_str().unwrap(),
    ]);
    assert_eq!(code, 0, "saving type offline must succeed: {err}");

    let (code, out, err) = run_offline(&["meeting", "types", "--json"]);
    assert_eq!(code, 0, "listing local types offline must succeed: {err}");
    let listed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(listed["types"][0]["id"], "standup");

    let (code, out, err) = run_offline(&["meeting", "start", "standup", "--json"]);
    assert_eq!(code, 0, "starting run offline must succeed: {err}");
    let started: Value = serde_json::from_str(&out).unwrap();
    let run_id = started["runId"].as_str().unwrap().to_owned();

    let (code, md, err) = run_offline(&["meeting", "summary", &run_id]);
    assert_eq!(code, 0, "rendering summary offline must succeed: {err}");
    assert!(md.contains("Daily Standup"), "{md}");
}

#[test]
fn meeting_outbox_cli_lists_and_discards_parked_ops() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let ctx = done_when::context::Context::new(&server.base_url, config_dir.to_path_buf())
        .with_api_url(Some(server.base_url.clone()))
        .with_owner_token(Some(OWNER_TOKEN.to_owned()));

    // Seed a parked op in the scoped local DB.
    let mut sync = ctx.meeting_sync_client().unwrap();
    let started = chrono::Utc::now();
    sync.store()
        .upsert_run(&done_when_client::MeetingRun {
            id: "missing-on-server".into(),
            template_id: "standup".into(),
            template_hash: "h".into(),
            resolved_template_yaml: STANDUP_YAML.into(),
            started_at: started,
            duration_minutes: 15,
            active_path: Some("go-around/alice".into()),
            completed_at: None,
            change_seq: 1,
            finish_summary: None,
            created_at: started,
            updated_at: started,
        })
        .unwrap();
    // Updating bounds on a run that does not exist on the server triggers 404 -> parks op.
    sync.update_bounds("missing-on-server", started, 25)
        .unwrap();
    let parked = sync.list_parked_ops().unwrap();
    assert_eq!(parked.len(), 1);
    let op_id = parked[0].seq;
    drop(sync);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "outbox", "list", "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let listed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(listed["parked"].as_array().unwrap().len(), 1);
    assert_eq!(listed["parked"][0]["id"], op_id);

    // F85: Retry while still 404 re-parks cleanly AND exits non-zero (never exits 0 when parked).
    let id_str = op_id.to_string();
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "outbox", "retry", &id_str, "--json"],
    );
    assert_eq!(code, 1, "re-parked retry must exit non-zero: {out}\n{err}");
    let retried: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(retried["parked"], 1);
    assert_eq!(retried["parkedOps"].as_array().unwrap().len(), 1);

    // Discard removes the parked op.
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "outbox", "discard", &id_str, "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let discarded: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(discarded["discarded"], true);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "outbox", "list", "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let after: Value = serde_json::from_str(&out).unwrap();
    assert!(after["parked"].as_array().unwrap().is_empty());
}

fn run_id_of(json: &str) -> String {
    let started: Value = serde_json::from_str(json).unwrap();
    started["runId"].as_str().unwrap().to_owned()
}

/// Saves and starts a meeting while nobody is signed in; returns the run ID.
fn work_signed_out(server: &MeetingMockServer, config_dir: &Path) -> String {
    let yaml = config_dir.join("standup.yaml");
    std::fs::create_dir_all(config_dir).unwrap();
    std::fs::write(&yaml, STANDUP_YAML).unwrap();
    let nobody = Arc::new(custd_sdk::MemoryTokenStore::default());
    let run = |args: &[&str]| {
        run_cli_with_store(&server.base_url, config_dir, nobody.clone(), None, args)
    };
    let save = ["meeting", "types", "--save", "standup", "--file"];
    let (code, out, err) = run(&[&save[..], &[yaml.to_str().unwrap()]].concat());
    assert_eq!(code, 1, "a refused save is not a success: {out}");
    assert!(
        out.contains("Saved on this device only: 1 change(s)"),
        "{out}"
    );
    assert!(err.contains("not signed in"), "{err}");
    let (code, out, _) = run(&["meeting", "start", "standup", "--json"]);
    assert_eq!(code, 1);
    assert_eq!(
        serde_json::from_str::<Value>(&out).unwrap()["pendingOps"],
        2
    );
    run_id_of(&out)
}

#[test]
fn work_saved_while_signed_out_is_sent_only_when_adopted() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let run_id = work_signed_out(&server, &config_dir);

    let alice = make_token_store("eyJhbGciOiJub25lIn0.eyJzdWIiOiJhbGljZSJ9.sig");
    let run = |args: &[&str]| {
        run_cli_with_store(&server.base_url, &config_dir, alice.clone(), None, args)
    };
    let (code, out, err) = run(&["meeting", "sync"]);
    assert_eq!(code, 1, "{out}{err}");
    assert!(
        err.contains("2 meeting change(s)") && err.contains("meeting claim"),
        "{err}"
    );
    assert!(server.state.lock().unwrap().runs.is_empty());

    let (code, out, err) = run(&["meeting", "claim", "--yes", "--json"]);
    assert_eq!(code, 0, "{out}{err}");
    let claimed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(
        (
            &claimed["claimed"],
            &claimed["sync"]["flushed"],
            &claimed["sync"]["remaining"]
        ),
        (&2.into(), &2.into(), &0.into())
    );
    assert!(server.state.lock().unwrap().runs.contains_key(&run_id));

    let (code, out, err) = run(&["meeting", "claim", "--yes"]);
    assert_eq!(
        (code, out.contains("Nothing to add")),
        (0, true),
        "{out}{err}"
    );
}

#[test]
fn an_unreachable_server_keeps_work_and_the_report_says_so() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let workspace = create_synthetic_workspace("seed-run");
    let run = |args: &[&str]| run_meeting(&server.base_url, &config_dir, args);
    let (code, _, err) = run(&["meeting", "import", workspace.to_str().unwrap()]);
    assert_eq!(code, 0, "{err}");

    let yaml = config_dir.join("standup.yaml");
    std::fs::write(&yaml, STANDUP_YAML).unwrap();
    let save = ["meeting", "types", "--save", "standup", "--file"];
    let (code, _, err) = run(&[&save[..], &[yaml.to_str().unwrap()]].concat());
    assert_eq!(code, 0, "{err}");

    // A server that answers 503 is as unreachable as no server at all.
    for (method, path) in [
        ("GET", "/api/v1/library"),
        ("GET", "/api/v1/meeting-types"),
        ("GET", "/api/v1/meeting-types/standup"),
        ("POST", "/api/v1/meeting-runs"),
    ] {
        server.fail_route(method, path, 503, "unavailable", "down for a moment");
    }
    let (code, out, err) = run(&["meeting", "types"]);
    assert_eq!(code, 0, "{err}");
    assert!(out.contains("Daily Standup"), "{out}");
    let (code, out, err) = run(&["meeting", "start", "standup", "--json"]);
    assert_eq!(code, 0, "{err}");
    let run_id = run_id_of(&out);

    // The server knows an older run, but the one just started here is the current one.
    let state = Arc::clone(&server.state);
    state
        .lock()
        .unwrap()
        .fail_routes
        .remove(&("GET".into(), "/api/v1/library".into()));
    let (code, out, err) = run(&["meeting", "finish"]);
    assert_eq!(code, 0, "{err}");
    assert!(out.contains(&run_id), "{out}");
    assert!(
        out.contains("Saved on this device only: 2 change(s)") && out.contains("down for a moment"),
        "{out}"
    );
    let (code, _, err) = run(&["meeting", "finish", &run_id]);
    assert_eq!((code, err.contains("already finished")), (1, true), "{err}");
    let (code, out, _) = run(&["meeting", "sync"]);
    assert_eq!(code, 1, "changes that still wait are not synced: {out}");
}

#[test]
fn a_meeting_longer_than_the_server_accepts_is_refused_before_it_starts() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let workspace = create_synthetic_workspace("seed-run");
    let run = |args: &[&str]| run_meeting(&server.base_url, &config_dir, args);
    assert_eq!(
        run(&["meeting", "import", workspace.to_str().unwrap()]).0,
        0
    );
    let runs = server.state.lock().unwrap().runs.len();
    let (code, _, err) = run(&["meeting", "start", "standup", "--duration", "10081"]);
    assert_eq!((code, err.contains("at most 10080")), (1, true), "{err}");
    assert_eq!(server.state.lock().unwrap().runs.len(), runs);
}

#[test]
fn leaving_the_meeting_screen_sends_what_was_just_saved() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let ctx = done_when::context::Context::new(&server.base_url, config_dir.to_path_buf())
        .with_api_url(Some(server.base_url.clone()))
        .with_owner_token(Some(OWNER_TOKEN.to_owned()));
    let unreachable = done_when_client::MeetingApiClient::with_timeout(
        "http://127.0.0.1:1",
        None,
        None,
        Duration::from_millis(50),
    );
    let mut screen =
        done_when_client::SyncClient::new(ctx.meeting_local_store().unwrap(), unreachable);
    screen
        .save_meeting_type("standup", "Standup", STANDUP_YAML)
        .unwrap();
    assert_eq!(screen.pending_outbox_count().unwrap(), 1);
    let worker = done_when::meeting_tui::SyncWorkerHandle::spawn(
        ctx.meeting_sync_client().unwrap(),
        "run-1".to_owned(),
    );
    worker.flush_and_stop(Duration::from_secs(10));
    assert_eq!(screen.pending_outbox_count().unwrap(), 0);
}

fn make_token_store(access_token: &str) -> Arc<custd_sdk::MemoryTokenStore> {
    let store = Arc::new(custd_sdk::MemoryTokenStore::default());
    custd_sdk::TokenStore::save(
        store.as_ref(),
        "done-when-native",
        &custd_sdk::StoredTokens {
            access_token: access_token.to_owned(),
            refresh_token: None,
            expires_at_unix: 4_102_444_800,
        },
    )
    .unwrap();
    store
}

fn run_cli_with_store(
    base: &str,
    config_dir: &Path,
    token_store: Arc<dyn custd_sdk::TokenStore>,
    extra_owner_token: Option<&str>,
    args: &[&str],
) -> (i32, String, String) {
    let mut full = vec!["done-when", "--host", base];
    if let Some(tok) = extra_owner_token {
        full.extend_from_slice(&["--owner-token", tok]);
    }
    full.extend_from_slice(args);
    let cli = Cli::try_parse_from(full).unwrap();
    let (mut out, mut err) = (Vec::new(), Vec::new());
    let ctx = done_when::context::Context::with_token_store(
        &cli.host,
        config_dir.to_path_buf(),
        token_store,
    )
    .with_api_url(cli.api_url)
    .with_owner_token(cli.owner_token);
    let code = match done_when::cli::dispatch(
        &ctx,
        cli.command,
        cli.json,
        &mut std::io::empty(),
        &mut out,
        &mut err,
    ) {
        Ok(()) => 0,
        Err(error) => {
            let _ = writeln!(err, "done-when: {error}");
            1
        }
    };
    (
        code,
        String::from_utf8(out).unwrap(),
        String::from_utf8(err).unwrap(),
    )
}

#[test]
fn f83_two_accounts_isolated_dbs_owner_token_override_and_sign_out_outbox_guard() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();

    // Two distinct signed-in accounts on the same host (distinct JWT `sub` claims).
    // Payload `{"sub":"alice"}` -> base64url `eyJzdWIiOiJhbGljZSJ9`
    // Payload `{"sub":"bob"}`   -> base64url `eyJzdWIiOiJib2IifQ`
    let alice_store = make_token_store("eyJhbGciOiJub25lIn0.eyJzdWIiOiJhbGljZSJ9.sig");
    let bob_store = make_token_store("eyJhbGciOiJub25lIn0.eyJzdWIiOiJib2IifQ.sig");

    let ctx_alice = done_when::context::Context::with_token_store(
        &server.base_url,
        config_dir.to_path_buf(),
        alice_store.clone(),
    );
    let ctx_bob = done_when::context::Context::with_token_store(
        &server.base_url,
        config_dir.to_path_buf(),
        bob_store.clone(),
    );
    let alice_db = ctx_alice.meeting_db_path().unwrap();
    let bob_db = ctx_bob.meeting_db_path().unwrap();
    assert_ne!(
        alice_db, bob_db,
        "two accounts on the same host MUST get separate SQLite databases"
    );

    // Seed an unsent offline outbox op in Alice's DB.
    {
        let store_a = ctx_alice.meeting_local_store().unwrap();
        let unreachable_api = done_when_client::MeetingApiClient::with_timeout(
            "http://127.0.0.1:1",
            None,
            None,
            Duration::from_millis(50),
        );
        let mut sync_a = done_when_client::SyncClient::new(store_a, unreachable_api);
        sync_a
            .save_meeting_type("alice-only", "Alice Offline Type", STANDUP_YAML)
            .unwrap();
        assert_eq!(sync_a.pending_outbox_count().unwrap(), 1);
    }

    // Bob's DB must have ZERO types and ZERO pending outbox ops!
    {
        let store_b = ctx_bob.meeting_local_store().unwrap();
        assert!(store_b.list_meeting_types().unwrap().is_empty());
        assert_eq!(store_b.pending_outbox_count().unwrap(), 0);
    }

    // Explicit --owner-token MUST override Alice's signed-in Bearer session (single identity!).
    server.clear_seen_auth();
    let (code, _, err) = run_cli_with_store(
        &server.base_url,
        &config_dir,
        alice_store.clone(),
        Some(OWNER_TOKEN),
        &["meeting", "types", "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let seen = server.seen_auth();
    assert!(!seen.is_empty());
    let (auth_hdr, owner_hdr) = seen.last().unwrap();
    assert_eq!(
        auth_hdr.as_deref(),
        None,
        "explicit --owner-token must NEVER send signed-in Authorization Bearer"
    );
    assert_eq!(owner_hdr.as_deref(), Some(OWNER_TOKEN));

    // `done-when auth logout` (without --force) MUST refuse while Alice has unsent offline work!
    let (code, _, err) = run_cli_with_store(
        &server.base_url,
        &config_dir,
        alice_store.clone(),
        None,
        &["auth", "logout"],
    );
    assert_eq!(code, 1, "sign-out must refuse with unsent outbox ops");
    assert!(err.contains("have not reached the server"), "{err}");
    assert!(
        custd_sdk::TokenStore::load(alice_store.as_ref(), "done-when-native")
            .unwrap()
            .is_some(),
        "refused sign-out must keep credentials intact"
    );

    // An owner token in the environment must not hide the account's unsent work.
    let (code, _, err) = run_cli_with_store(
        &server.base_url,
        &config_dir,
        alice_store.clone(),
        Some(OWNER_TOKEN),
        &["sign-out"],
    );
    assert_eq!(
        (code, err.contains("1 offline change(s)")),
        (1, true),
        "{err}"
    );

    // `done-when sign-out --force` succeeds, clears credentials, and removes Alice's local DB.
    let (code, out, err) = run_cli_with_store(
        &server.base_url,
        &config_dir,
        alice_store.clone(),
        None,
        &["sign-out", "--force", "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let sign_out_json: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(sign_out_json["signedOut"], true);
    assert_eq!(sign_out_json["discardedOps"], 1);
    assert!(
        custd_sdk::TokenStore::load(alice_store.as_ref(), "done-when-native")
            .unwrap()
            .is_none(),
        "sign-out must clear stored credentials"
    );
    assert!(
        !alice_db.exists(),
        "sign-out must remove local DB so nothing leaks to next account"
    );
}

#[test]
fn f84_cli_pulls_latest_agenda_and_run_before_start_finish_and_summary() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();

    // 1. CLI saves v1 of `standup` locally & on server.
    std::fs::create_dir_all(&*config_dir).unwrap();
    let yaml_file = config_dir.join("standup.yaml");
    std::fs::write(&yaml_file, STANDUP_YAML).unwrap();
    let (code, _, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "types",
            "--save",
            "standup",
            "--file",
            yaml_file.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{err}");

    // 2. Web edits `standup` on the server to v2 with a brand-new agenda item!
    let v2_yaml = r#"title: Daily Standup v2 From Web
durationMinutes: 25
sections:
  - slug: web-section
    title: Web Section
    weight: 1
    todos:
      - slug: web-item
        title: Web Agenda Item
"#;
    {
        let api = done_when_client::MeetingApiClient::new(
            &server.base_url,
            None,
            Some(OWNER_TOKEN.to_owned()),
        );
        api.save_meeting_type(
            "standup",
            &done_when_client::SaveMeetingTypeRequest {
                title: "Daily Standup v2 From Web".into(),
                yaml_content: v2_yaml.into(),
                expected_version: None,
            },
        )
        .unwrap();
    }

    // 3. CLI starts a new run -> MUST fetch v2 agenda from server instead of using stale v1 cache!
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "start",
            "standup",
            "--started",
            "2026-12-05T09:00:00Z",
            "--json",
        ],
    );
    assert_eq!(code, 0, "{err}");
    let started: Value = serde_json::from_str(&out).unwrap();
    let run_id = started["runId"].as_str().unwrap().to_owned();
    assert_eq!(
        started["title"], "Daily Standup v2 From Web",
        "start_run must fetch current server agenda instead of stale local cache"
    );
    assert_eq!(started["activePath"], "web-section/section");

    // 4. Web appends a completion event and a note directly on the server!
    {
        let api = done_when_client::MeetingApiClient::new(
            &server.base_url,
            None,
            Some(OWNER_TOKEN.to_owned()),
        );
        let t_complete = DateTime::parse_from_rfc3339("2026-12-05T09:10:00Z")
            .unwrap()
            .with_timezone(&Utc);
        api.append_events(
            &run_id,
            &done_when_client::AppendEventsRequest {
                events: vec![done_when_client::AppendEventItem {
                    id: "ev-from-web".into(),
                    path: "web-section/web-item".into(),
                    event_type: "completed".into(),
                    timestamp: t_complete,
                }],
            },
        )
        .unwrap();
        api.upsert_note(
            &run_id,
            "note-from-web",
            &done_when_client::UpsertNoteRequest {
                path: Some("web-section/web-item".into()),
                kind: "item".into(),
                body: "Edited on the web UI".into(),
                base_revision: 0,
            },
        )
        .unwrap();
    }

    // 5. CLI summarizes the run -> MUST pull the web's event and note!
    let (code, md, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "summary", &run_id, "--tz", "UTC"],
    );
    assert_eq!(code, 0, "{err}");
    assert!(
        md.contains("Edited on the web UI"),
        "summary must include note added on web:\n{md}"
    );
    assert!(
        md.contains("- [x] Web Agenda Item"),
        "summary must reflect completion event added on web:\n{md}"
    );

    // 6. Web adds a second note, then CLI finishes the run -> finish must pull web changes too!
    {
        let api = done_when_client::MeetingApiClient::new(
            &server.base_url,
            None,
            Some(OWNER_TOKEN.to_owned()),
        );
        api.upsert_note(
            &run_id,
            "note-from-web-2",
            &done_when_client::UpsertNoteRequest {
                path: None,
                kind: "spin-off".into(),
                body: "Web spin-off before finish".into(),
                base_revision: 0,
            },
        )
        .unwrap();
    }
    let (code, _, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "finish", &run_id, "--json"],
    );
    assert_eq!(code, 0, "{err}");
    let (code, md_after, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "summary", &run_id, "--tz", "UTC"],
    );
    assert_eq!(code, 0, "{err}");
    assert!(
        md_after.contains("Web spin-off before finish"),
        "finish/summary must preserve web spin-off:\n{md_after}"
    );
}

#[test]
fn f85_refused_parked_changes_never_print_synced_and_exit_nonzero() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    std::fs::create_dir_all(&*config_dir).unwrap();
    let yaml_file = config_dir.join("bad.yaml");
    std::fs::write(&yaml_file, STANDUP_YAML).unwrap();

    // Server permanently refuses PUT /api/v1/meeting-types/bad with 422.
    server.fail_route(
        "PUT",
        "/api/v1/meeting-types/bad",
        422,
        "invalid_yaml",
        "server refused template",
    );

    // 1. `meeting types --save` must display the refused/parked op and exit non-zero!
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "types",
            "--save",
            "bad",
            "--file",
            yaml_file.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 1, "refused save must exit non-zero: {out}\n{err}");
    assert!(!out.contains("synced"), "must NEVER print synced:\n{out}");
    assert!(
        out.contains("server refused template") && out.contains("save_meeting_type"),
        "must clearly display refused/parked change:\n{out}"
    );

    // 2. `meeting sync` must also never print "synced", list the refused op, and exit non-zero!
    let (code, out, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "sync"]);
    assert_eq!(
        code, 1,
        "sync with parked ops must exit non-zero: {out}\n{err}"
    );
    assert!(
        !out.contains("synced"),
        "sync must NEVER print synced:\n{out}"
    );
    assert!(
        out.contains("server refused template"),
        "sync must display every refused/parked op:\n{out}"
    );

    // 3. `meeting start` when create_run is refused must never print "synced" and exit non-zero!
    let ok_yaml = config_dir.join("ok.yaml");
    std::fs::write(&ok_yaml, STANDUP_YAML).unwrap();
    let _ = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "types",
            "--save",
            "ok",
            "--file",
            ok_yaml.to_str().unwrap(),
        ],
    );
    server.fail_route(
        "POST",
        "/api/v1/meeting-runs",
        422,
        "invalid_run",
        "run creation refused",
    );
    let (code, out, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "start", "ok"]);
    assert_eq!(
        code, 1,
        "start with refused create_run must exit non-zero: {out}\n{err}"
    );
    assert!(
        !out.contains("synced"),
        "start must NEVER print synced:\n{out}"
    );
    assert!(
        out.contains("run creation refused"),
        "start must display refused op:\n{out}"
    );
}

#[test]
fn f88_cli_import_skips_newer_server_edits_and_exits_nonzero_on_item_failure() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let workspace = crate::support::temp_config_dir();
    let meetings = workspace.join("meetings");
    std::fs::create_dir_all(&meetings).unwrap();
    std::fs::write(meetings.join("standup.yaml"), STANDUP_YAML).unwrap();

    // First import succeeds (exit 0).
    let (code, _, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap()],
    );
    assert_eq!(code, 0, "{err}");

    // Server edits `standup` directly.
    let api = done_when_client::MeetingApiClient::new(
        &server.base_url,
        None,
        Some(OWNER_TOKEN.to_owned()),
    );
    api.save_meeting_type(
        "standup",
        &done_when_client::SaveMeetingTypeRequest {
            title: "Server Newer Standup".into(),
            yaml_content: "title: Server Newer Standup\ndurationMinutes: 20\nsections:\n  - slug: s\n    title: S\n".into(),
            expected_version: None,
        },
    )
    .unwrap();

    // A conflict on its own is reported and exits non-zero.
    let (code, out, _) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap()],
    );
    assert_eq!(code, 1, "{out}");
    assert!(out.contains("Skipped meeting type standup"), "{out}");

    // Add a broken YAML file to test non-zero exit on item failure.
    std::fs::write(meetings.join("broken.yaml"), ":::bad yaml[[[").unwrap();

    // Re-import WITHOUT --force: skips server-edited `standup`, fails `broken.yaml`, exits 1!
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "import", workspace.to_str().unwrap(), "--json"],
    );
    assert_eq!(
        code, 1,
        "import with failed item must exit non-zero: {out}\n{err}"
    );
    let report: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(report["typesImported"], 0);
    assert_eq!(
        report["skippedConflicts"][0]["item"],
        "meeting type standup"
    );
    assert_eq!(report["failedTypes"][0]["item"], "broken.yaml");
    assert_eq!(
        api.get_meeting_type("standup").unwrap().meeting_type.title,
        "Server Newer Standup",
        "newer server edit must not be overwritten without --force"
    );

    // Fix broken.yaml and re-import WITH --force -> overwrites `standup` and exits 0!
    std::fs::remove_file(meetings.join("broken.yaml")).unwrap();
    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &[
            "meeting",
            "import",
            workspace.to_str().unwrap(),
            "--force",
            "--json",
        ],
    );
    assert_eq!(code, 0, "{err}");
    let forced: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(forced["typesImported"], 1);
    assert_eq!(
        api.get_meeting_type("standup").unwrap().meeting_type.title,
        "Daily Standup"
    );
}

#[test]
fn a_refused_note_is_listed_with_its_text() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let ctx = done_when::context::Context::new(&server.base_url, config_dir.to_path_buf())
        .with_api_url(Some(server.base_url.clone()))
        .with_owner_token(Some(OWNER_TOKEN.to_owned()));
    seed_offline_run(&ctx.meeting_db_path().unwrap());
    let mut sync = ctx.meeting_sync_client().unwrap();
    server.fail_route(
        "PUT",
        "/api/v1/meeting-runs/run-offline/notes/n1",
        422,
        "invalid_note",
        "refused",
    );
    sync.save_note("run-offline", "n1", None, "item", "words to keep")
        .unwrap();
    drop(sync);

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "outbox", "list"],
    );
    assert_eq!(code, 0, "{err}");
    assert!(out.contains("words to keep"), "{out}");
}

/// A run started while the server was unreachable.
fn seed_offline_run(path: &Path) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    let store = done_when_client::LocalStore::open(path).unwrap();
    let api = done_when_client::MeetingApiClient::new("http://127.0.0.1:1", None, None);
    let start = Utc::now();
    done_when_client::SyncClient::new(store, api)
        .start_run(done_when_client::CreateRunRequest {
            id: "run-offline".into(),
            template_id: "standup".into(),
            template_hash: String::new(),
            resolved_template_yaml: STANDUP_YAML.into(),
            started_at: start,
            duration_minutes: 15,
            initial_event_id: "run-offline-ev".into(),
            initial_path: "go-around/alice".into(),
            initial_timestamp: Some(start),
        })
        .unwrap();
}

#[test]
fn work_without_an_owner_is_reported_and_only_sent_after_it_is_claimed() {
    let server = MeetingMockServer::start();
    let config_dir = crate::support::temp_config_dir();
    let legacy = config_dir.join("meetings.db");
    seed_offline_run(&legacy);

    let (code, out, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "sync"]);
    assert_eq!(code, 1, "{out}\n{err}");
    assert!(err.contains("done-when meeting claim"), "{out}\n{err}");
    let (_, _, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "types"]);
    assert!(err.contains("done-when meeting claim"), "{err}");

    // No answer to the question changes nothing.
    let (code, _, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "claim"]);
    assert_eq!(code, 1, "{err}");
    assert!(legacy.is_file());

    let (code, out, err) = run_meeting(
        &server.base_url,
        &config_dir,
        &["meeting", "claim", "--yes"],
    );
    assert_eq!(code, 0, "{out}\n{err}");
    assert!(!legacy.exists());
    let api =
        done_when_client::MeetingApiClient::new(&server.base_url, None, Some(OWNER_TOKEN.into()));
    assert!(api.get_run("run-offline", None).is_ok());
    let (code, _, err) = run_meeting(&server.base_url, &config_dir, &["meeting", "sync"]);
    assert_eq!(code, 0, "{err}");
}
