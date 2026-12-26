//! Integration tests for L5 live updates (`custd-sdk` realtime WebSockets + polling fallback)
//! across `done-when meeting follow`, `done-when meeting follow --share`, and `meeting_tui::HudApp`.

use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use clap::Parser;
use done_when::cli::{Cli, execute};
use done_when::meeting_live::{
    LiveMode, LiveWatcherConfig, MeetingFollowEvent, MeetingLiveWatcher, ShutdownMode,
    UpdateSource, WatchTarget,
};
use done_when::meeting_tui::{DisplayTz, HudApp};
use done_when_client::dto::{
    FinishSummary, MeetingRun, RealtimeGrantResponse, RunSnapshot, TimingEvent,
};
use done_when_client::{LocalStore, MeetingApiClient, SyncClient};
use futures_util::{SinkExt, StreamExt};
use serde_json::{Value, json};
use tokio::net::TcpListener as TokioTcpListener;
use tokio::sync::{broadcast, oneshot};
use tokio_tungstenite::accept_async;
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::tungstenite::protocol::CloseFrame;
use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;

use crate::support::temp_config_dir;

const OWNER_TOKEN: &str = "owner-live-test-token-12345";
const SHARE_TOKEN: &str = "shr_live_test_token_67890";

const SAMPLE_YAML: &str = r#"title: Live Standup
durationMinutes: 20
sections:
  - slug: check-in
    title: Check-in
    weight: 2
    todos:
      - slug: wins
        title: Wins
      - slug: blockers
        title: Blockers
  - slug: wrap
    title: Wrap
    weight: 1
    todos:
      - slug: actions
        title: Actions
"#;

#[derive(Debug, Clone)]
struct RecordedHttp {
    method: String,
    target: String,
    headers: Vec<(String, String)>,
}

impl RecordedHttp {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers
            .iter()
            .find(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, v)| v.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum WsBehavior {
    Normal,
    RefuseWith1008,
}

#[derive(Debug, Clone)]
struct WsPushFrame {
    channel: String,
    revision: i64,
}

/// Local tokio-tungstenite WebSocket server speaking Custd's `/api/v1/realtime` protocol.
struct FakeRealtimeWsServer {
    base_url: String,
    push_tx: broadcast::Sender<WsPushFrame>,
    subscribed_channels: Arc<Mutex<Vec<String>>>,
    received_grants: Arc<Mutex<Vec<String>>>,
    connections: Arc<AtomicUsize>,
    shutdown_tx: Option<oneshot::Sender<()>>,
    handle: Option<JoinHandle<()>>,
}

impl FakeRealtimeWsServer {
    fn start(behavior: WsBehavior) -> Self {
        let (addr_tx, addr_rx) = std::sync::mpsc::channel();
        let (push_tx, _) = broadcast::channel::<WsPushFrame>(64);
        let push_tx_server = push_tx.clone();
        let subscribed_channels = Arc::new(Mutex::new(Vec::new()));
        let received_grants = Arc::new(Mutex::new(Vec::new()));
        let connections = Arc::new(AtomicUsize::new(0));
        let sub_clone = Arc::clone(&subscribed_channels);
        let grants_clone = Arc::clone(&received_grants);
        let conns_clone = Arc::clone(&connections);
        let (shutdown_tx, mut shutdown_rx) = oneshot::channel::<()>();

        let handle = thread::spawn(move || {
            let rt = tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("build ws test runtime");
            rt.block_on(async move {
                let listener = TokioTcpListener::bind("127.0.0.1:0")
                    .await
                    .expect("bind ws listener");
                let addr = listener.local_addr().expect("ws local addr");
                let _ = addr_tx.send(addr);

                loop {
                    tokio::select! {
                        biased;
                        _ = &mut shutdown_rx => break,
                        accepted = listener.accept() => {
                            let Ok((stream, _)) = accepted else {
                                break;
                            };
                            conns_clone.fetch_add(1, Ordering::SeqCst);
                            let mut push_rx = push_tx_server.subscribe();
                            let sub_channels = Arc::clone(&sub_clone);
                            let grants = Arc::clone(&grants_clone);
                            tokio::spawn(async move {
                                let Ok(mut ws) = accept_async(stream).await else {
                                    return;
                                };
                                if behavior == WsBehavior::RefuseWith1008 {
                                    let _ = ws.send(Message::Close(Some(CloseFrame {
                                        code: CloseCode::Policy,
                                        reason: "refused by test".into(),
                                    }))).await;
                                    return;
                                }
                                let mut subscribed_sub_id: Option<String> = None;
                                let mut subscribed_channel: Option<String> = None;
                                loop {
                                    tokio::select! {
                                        msg = ws.next() => {
                                            match msg {
                                                Some(Ok(Message::Text(text))) => {
                                                    let Ok(val) = serde_json::from_str::<Value>(&text) else {
                                                        continue;
                                                    };
                                                    match val.get("type").and_then(Value::as_str) {
                                                        Some("hello") => {
                                                            if let Some(g) = val.get("grant").and_then(Value::as_str) {
                                                                grants.lock().expect("lock grants").push(g.to_owned());
                                                            }
                                                            let ready = json!({"type": "ready"}).to_string();
                                                            if ws.send(Message::Text(ready.into())).await.is_err() {
                                                                break;
                                                            }
                                                        }
                                                        Some("subscribe") => {
                                                            let sub_id = val.get("subscription").and_then(Value::as_str).unwrap_or("s1").to_owned();
                                                            let channel = val.get("channel").and_then(Value::as_str).unwrap_or("").to_owned();
                                                            subscribed_sub_id = Some(sub_id.clone());
                                                            subscribed_channel = Some(channel.clone());
                                                            sub_channels.lock().expect("lock channels").push(channel);
                                                            let frame = json!({
                                                                "type": "subscribed",
                                                                "subscription": sub_id,
                                                                "revision": 1
                                                            }).to_string();
                                                            if ws.send(Message::Text(frame.into())).await.is_err() {
                                                                break;
                                                            }
                                                        }
                                                        Some("unsubscribe") => break,
                                                        _ => {}
                                                    }
                                                }
                                                Some(Ok(Message::Close(_))) | Some(Err(_)) | None => break,
                                                _ => {}
                                            }
                                        }
                                        Ok(change) = push_rx.recv() => {
                                            if subscribed_channel.as_deref() == Some(change.channel.as_str())
                                                && let Some(ref sub_id) = subscribed_sub_id
                                            {
                                                let frame = json!({
                                                    "type": "channel.changed",
                                                    "subscription": sub_id,
                                                    "channel": change.channel,
                                                    "revision": change.revision
                                                }).to_string();
                                                if ws.send(Message::Text(frame.into())).await.is_err() {
                                                    break;
                                                }
                                            }
                                        }
                                    }
                                }
                            });
                        }
                    }
                }
            });
        });

        let addr = addr_rx.recv().expect("receive ws addr");
        Self {
            base_url: format!("http://{addr}"),
            push_tx,
            subscribed_channels,
            received_grants,
            connections,
            shutdown_tx: Some(shutdown_tx),
            handle: Some(handle),
        }
    }

    fn push_change(&self, channel: &str, revision: i64) {
        let _ = self.push_tx.send(WsPushFrame {
            channel: channel.to_owned(),
            revision,
        });
    }

    fn wait_for_subscription(&self, channel: &str, timeout: Duration) -> bool {
        let deadline = Instant::now() + timeout;
        while Instant::now() < deadline {
            if self
                .subscribed_channels
                .lock()
                .expect("lock channels")
                .iter()
                .any(|c| c == channel)
            {
                return true;
            }
            thread::sleep(Duration::from_millis(15));
        }
        false
    }

    fn received_grants(&self) -> Vec<String> {
        self.received_grants.lock().expect("lock grants").clone()
    }

    fn connection_count(&self) -> usize {
        self.connections.load(Ordering::SeqCst)
    }
}

impl Drop for FakeRealtimeWsServer {
    fn drop(&mut self) {
        if let Some(tx) = self.shutdown_tx.take() {
            let _ = tx.send(());
        }
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

struct LiveRunState {
    run: MeetingRun,
    events: Vec<TimingEvent>,
    grant_status_503: bool,
    realtime_api_base: String,
    share_token: String,
    failures: Vec<Failure>,
}

/// Answers the next `times` requests whose path ends in `path_end` with an error.
struct Failure {
    path_end: String,
    times: usize,
    status: u16,
    code: &'static str,
}

/// Local HTTP API server serving `/.well-known/custd.json`, owner run endpoints,
/// public share endpoints, and realtime grant endpoints.
struct FakeLiveHttpServer {
    base_url: String,
    state: Arc<Mutex<LiveRunState>>,
    requests: Arc<Mutex<Vec<RecordedHttp>>>,
    stop: Arc<AtomicBool>,
    handle: Option<JoinHandle<()>>,
}

impl FakeLiveHttpServer {
    fn start(run_id: &str, realtime_api_base: String, grant_status_503: bool) -> Self {
        let now = Utc::now();
        let initial_event = TimingEvent {
            id: "ev-init-1".to_owned(),
            run_id: run_id.to_owned(),
            seq: 1,
            path: "check-in/wins".to_owned(),
            event_type: "activated".to_owned(),
            timestamp: now,
            created_at: now,
        };
        let run = MeetingRun {
            id: run_id.to_owned(),
            template_id: "standup".to_owned(),
            template_hash: "hash-live-1".to_owned(),
            resolved_template_yaml: SAMPLE_YAML.to_owned(),
            started_at: now,
            duration_minutes: 20,
            active_path: Some("check-in/wins".to_owned()),
            completed_at: None,
            change_seq: 1,
            finish_summary: None,
            created_at: now,
            updated_at: now,
        };
        let state = Arc::new(Mutex::new(LiveRunState {
            run,
            events: vec![initial_event],
            grant_status_503,
            realtime_api_base,
            share_token: SHARE_TOKEN.to_owned(),
            failures: Vec::new(),
        }));
        let requests = Arc::new(Mutex::new(Vec::new()));
        let stop = Arc::new(AtomicBool::new(false));

        let listener = TcpListener::bind("127.0.0.1:0").expect("bind http listener");
        listener
            .set_nonblocking(true)
            .expect("set nonblocking listener");
        let base_url = format!("http://{}", listener.local_addr().expect("http addr"));
        let state_clone = Arc::clone(&state);
        let reqs_clone = Arc::clone(&requests);
        let stop_clone = Arc::clone(&stop);
        let base_clone = base_url.clone();

        let handle = thread::spawn(move || {
            while !stop_clone.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut stream, _)) => {
                        let _ = stream.set_nonblocking(false);
                        let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                        let req = read_http(&stream);
                        if req.method.is_empty() {
                            continue;
                        }
                        reqs_clone.lock().expect("lock reqs").push(req.clone());
                        let (status, body) = handle_http(
                            &base_clone,
                            &mut state_clone.lock().expect("lock state"),
                            &req,
                        );
                        let reason = match status {
                            200 => "OK",
                            401 => "Unauthorized",
                            404 => "Not Found",
                            503 => "Service Unavailable",
                            _ => "Error",
                        };
                        let resp = format!(
                            "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                            body.len()
                        );
                        let _ = stream.write_all(resp.as_bytes());
                        let _ = stream.flush();
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });

        Self {
            base_url,
            state,
            requests,
            stop,
            handle: Some(handle),
        }
    }

    fn fail(&self, path_end: &str, times: usize, status: u16, code: &'static str) {
        self.state
            .lock()
            .expect("lock state")
            .failures
            .push(Failure {
                path_end: path_end.to_owned(),
                times,
                status,
                code,
            });
    }

    fn append_remote_event(&self, id: &str, path: &str, event_type: &str, next_active: &str) {
        let mut st = self.state.lock().expect("lock state");
        let seq = st.events.iter().map(|e| e.seq).max().unwrap_or(0) + 1;
        let now = Utc::now();
        let run_id = st.run.id.clone();
        st.events.push(TimingEvent {
            id: id.to_owned(),
            run_id,
            seq,
            path: path.to_owned(),
            event_type: event_type.to_owned(),
            timestamp: now,
            created_at: now,
        });
        st.run.active_path = Some(next_active.to_owned());
        st.run.change_seq += 1;
        st.run.updated_at = now;
    }

    fn finish_remote_run(&self) {
        let mut st = self.state.lock().expect("lock state");
        let now = Utc::now();
        st.run.completed_at = Some(now);
        st.run.finish_summary = Some(FinishSummary {
            actual_duration_seconds: 120,
            ..FinishSummary::default()
        });
        st.run.change_seq += 1;
        st.run.updated_at = now;
    }

    fn requests(&self) -> Vec<RecordedHttp> {
        self.requests.lock().expect("lock reqs").clone()
    }
}

impl Drop for FakeLiveHttpServer {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

fn read_http(stream: &std::net::TcpStream) -> RecordedHttp {
    let mut reader = BufReader::new(stream.try_clone().expect("clone stream"));
    let mut line = String::new();
    let _ = reader.read_line(&mut line);
    let mut parts = line.split_whitespace();
    let method = parts.next().unwrap_or("").to_owned();
    let target = parts.next().unwrap_or("").to_owned();
    let mut headers = Vec::new();
    loop {
        let mut h = String::new();
        if reader.read_line(&mut h).unwrap_or(0) == 0 {
            break;
        }
        let trimmed = h.trim_end_matches(['\r', '\n']);
        if trimmed.is_empty() {
            break;
        }
        if let Some((k, v)) = trimmed.split_once(':') {
            headers.push((k.trim().to_owned(), v.trim().to_owned()));
        }
    }
    RecordedHttp {
        method,
        target,
        headers,
    }
}

fn handle_http(base: &str, st: &mut LiveRunState, req: &RecordedHttp) -> (u16, String) {
    let (path, query) = req
        .target
        .split_once('?')
        .map_or((req.target.as_str(), ""), |(p, q)| (p, q));
    let since_seq: Option<i64> = query
        .split('&')
        .find_map(|pair| pair.strip_prefix("sinceSeq="))
        .and_then(|v| v.parse().ok());

    if req.method == "GET" && path == "/.well-known/custd.json" {
        return (
            200,
            json!({
                "apiBaseUrl": st.realtime_api_base,
                "host": base,
                "siteUuid": "site-live",
                "browserKey": "site_pk_live",
                "environment": "test",
                "identityMode": "cookieless",
                "capabilities": ["app_data", "realtime"]
            })
            .to_string(),
        );
    }

    if let Some(failure) = st
        .failures
        .iter_mut()
        .find(|f| f.times > 0 && path.ends_with(&f.path_end))
    {
        failure.times -= 1;
        return (
            failure.status,
            json!({"error": failure.code, "message": "told to fail"}).to_string(),
        );
    }

    let run_path = format!("/api/v1/meeting-runs/{}", st.run.id);
    let run_grant_path = format!("/api/v1/meeting-runs/{}/realtime-grant", st.run.id);
    let share_path = format!("/api/v1/share/{}", st.share_token);
    let share_grant_path = format!("/api/v1/share/{}/realtime-grant", st.share_token);

    if req.method == "GET" && path == run_path {
        if req.header("x-donewhen-owner-token") != Some(OWNER_TOKEN) {
            return (
                401,
                json!({"error": "unauthorized", "message": "owner token required"}).to_string(),
            );
        }
        return (200, snapshot_json(st, since_seq));
    }

    if req.method == "POST" && path == run_grant_path {
        if req.header("x-donewhen-owner-token") != Some(OWNER_TOKEN) {
            return (
                401,
                json!({"error": "unauthorized", "message": "owner token required"}).to_string(),
            );
        }
        return grant_response(st, "grant-owner-live-1");
    }

    if req.method == "GET" && path == share_path {
        return (200, snapshot_json(st, since_seq));
    }

    if req.method == "POST" && path == share_grant_path {
        return grant_response(st, "grant-share-live-1");
    }

    (
        404,
        json!({"error": "not_found", "message": format!("no route for {} {}", req.method, path)})
            .to_string(),
    )
}

fn snapshot_json(st: &LiveRunState, since_seq: Option<i64>) -> String {
    let events = match since_seq {
        Some(seq) => st
            .events
            .iter()
            .filter(|e| e.seq > seq)
            .cloned()
            .collect::<Vec<_>>(),
        None => st.events.clone(),
    };
    let snap = RunSnapshot {
        run: st.run.clone(),
        events,
        notes: Vec::new(),
        roll_call: None,
        ratings: Vec::new(),
        server_time: Utc::now(),
    };
    serde_json::to_string(&snap).expect("encode snapshot")
}

fn grant_response(st: &LiveRunState, token: &str) -> (u16, String) {
    if st.grant_status_503 {
        return (
            503,
            json!({
                "error": "realtime_unavailable",
                "message": "realtime push disabled"
            })
            .to_string(),
        );
    }
    let now: DateTime<Utc> = Utc::now();
    let resp = RealtimeGrantResponse {
        channel: format!("run.{}", st.run.id),
        token: token.to_owned(),
        expires_at: (now + chrono::Duration::minutes(5)).to_rfc3339(),
        server_time: Some(now),
    };
    (200, serde_json::to_string(&resp).expect("encode grant"))
}

fn run_cli_args(args: &[&str], config_dir: &std::path::Path) -> (i32, String, String) {
    let cli = Cli::try_parse_from(args).expect("parse cli args");
    let mut input = std::io::empty();
    let mut out = Vec::new();
    let mut err = Vec::new();
    let code = execute(
        cli,
        config_dir.to_path_buf(),
        &mut input,
        &mut out,
        &mut err,
    );
    (
        code,
        String::from_utf8(out).expect("utf8 stdout"),
        String::from_utf8(err).expect("utf8 stderr"),
    )
}

fn parse_ndjson_events(stdout: &str) -> Vec<MeetingFollowEvent> {
    stdout
        .lines()
        .filter(|l| !l.trim().is_empty())
        .filter_map(|line| serde_json::from_str::<MeetingFollowEvent>(line).ok())
        .collect()
}

/// Test 1: Live push via Custd realtime WebSocket (`ws://127.0.0.1:<port>/api/v1/realtime`),
/// discovered automatically from `/.well-known/custd.json` `apiBaseUrl`, delivers remote
/// events to `done-when meeting follow` within 2 seconds.
#[test]
fn meeting_follow_receives_live_push_updates_and_exits_on_finish() {
    let run_id = "run-live-push-1";
    let channel = format!("run.{run_id}");
    let ws = Arc::new(FakeRealtimeWsServer::start(WsBehavior::Normal));
    let http = Arc::new(FakeLiveHttpServer::start(
        run_id,
        ws.base_url.clone(),
        false,
    ));
    let dir = temp_config_dir();

    let http_driver = Arc::clone(&http);
    let ws_driver = Arc::clone(&ws);
    let channel_driver = channel.clone();
    let driver = thread::spawn(move || {
        assert!(
            ws_driver.wait_for_subscription(&channel_driver, Duration::from_secs(3)),
            "CLI never subscribed on realtime WebSocket"
        );
        http_driver.append_remote_event(
            "ev-remote-2",
            "check-in/wins",
            "completed",
            "check-in/blockers",
        );
        ws_driver.push_change(&channel_driver, 2);

        thread::sleep(Duration::from_millis(120));
        http_driver.finish_remote_run();
        ws_driver.push_change(&channel_driver, 3);
    });

    let started = Instant::now();
    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "--json",
            "meeting",
            "follow",
            run_id,
            "--until-finished",
            "--poll-interval",
            "30",
        ],
        &dir,
    );
    let elapsed = started.elapsed();
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    assert!(
        elapsed < Duration::from_secs(2),
        "live push update + finish should complete within 2s (took {elapsed:?})"
    );
    assert_eq!(ws.received_grants(), vec!["grant-owner-live-1"]);

    let events = parse_ndjson_events(&stdout);
    assert!(
        events.len() >= 3,
        "expected initial + push update + finish NDJSON lines, got: {stdout}"
    );
    assert_eq!(events[0].event, "snapshot");
    assert_eq!(events[0].mode, LiveMode::Live);
    assert_eq!(
        events[0].realtime_url.as_deref(),
        Some(format!(
            "{}/api/v1/realtime",
            ws.base_url.replace("http://", "ws://")
        ))
        .as_deref()
    );

    let push_update = events
        .iter()
        .find(|e| e.new_events.iter().any(|ev| ev.id == "ev-remote-2"))
        .expect("expected push update carrying ev-remote-2");
    assert_eq!(push_update.mode, LiveMode::Live);
    assert_eq!(push_update.source, UpdateSource::Push);
    assert_eq!(
        push_update.active_path.as_deref(),
        Some("check-in/blockers")
    );

    let last = events.last().expect("last event");
    assert_eq!(last.event, "finished");
    assert!(last.finished);
    assert!(last.completed_at.is_some());
}

/// Test 1b: Live push updates feed directly into `HudApp` (`meeting run` TUI) without
/// disrupting an active note editor buffer.
#[test]
fn meeting_tui_hud_applies_live_push_updates_within_two_seconds() {
    let run_id = "run-tui-live-1";
    let channel = format!("run.{run_id}");
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let http = FakeLiveHttpServer::start(run_id, ws.base_url.clone(), false);

    let dir = temp_config_dir();
    std::fs::create_dir_all(&*dir).expect("create temp dir");
    let db_path = dir.join("meetings.db");

    let ui_api = MeetingApiClient::new(&http.base_url, None, Some(OWNER_TOKEN.to_owned()));
    let mut ui_sync = SyncClient::new(LocalStore::open(&db_path).expect("open ui db"), ui_api);
    let snap = ui_sync.pull_run(run_id).expect("initial pull");

    let mut app = HudApp::from_snapshot(snap.clone(), DisplayTz::Named(chrono_tz::UTC), 0)
        .expect("build hud");

    // Start typing a note to prove remote live push never wipes an active draft.
    app.input_mode = Some(done_when::meeting_tui::InputMode::Note {
        path: Some("check-in/wins".to_owned()),
        buffer: "draft in progress".to_owned(),
        opened_with: String::new(),
    });

    let watcher_api = MeetingApiClient::new(&http.base_url, None, Some(OWNER_TOKEN.to_owned()));
    let watcher_sync = SyncClient::new(
        LocalStore::open(&db_path).expect("open watcher db"),
        watcher_api,
    );
    let grant_api = Arc::new(MeetingApiClient::new(
        &http.base_url,
        None,
        Some(OWNER_TOKEN.to_owned()),
    ));
    let mut cfg = LiveWatcherConfig::new(
        Some(format!(
            "{}/api/v1/realtime",
            ws.base_url.replace("http://", "ws://")
        )),
        true,
    );
    cfg.poll_interval = Duration::from_secs(30);
    cfg.shutdown_mode = ShutdownMode::ExplicitOnly;

    let watcher = MeetingLiveWatcher::spawn(
        WatchTarget::OwnerRun {
            run_id: run_id.to_owned(),
            sync: watcher_sync,
        },
        grant_api,
        Some(snap),
        cfg,
    );

    assert!(
        ws.wait_for_subscription(&channel, Duration::from_secs(3)),
        "TUI watcher did not subscribe"
    );

    let push_started = Instant::now();
    http.append_remote_event(
        "ev-browser-2",
        "check-in/wins",
        "completed",
        "check-in/blockers",
    );
    ws.push_change(&channel, 2);

    let deadline = Instant::now() + Duration::from_secs(2);
    while Instant::now() < deadline {
        app.poll_live_updates(&watcher.rx, &ui_sync);
        if app.events.iter().any(|e| e.id == "ev-browser-2") {
            break;
        }
        thread::sleep(Duration::from_millis(20));
    }
    let delivery = push_started.elapsed();
    watcher.close();

    assert!(
        app.events.iter().any(|e| e.id == "ev-browser-2"),
        "TUI did not receive remote event within 2s"
    );
    assert!(delivery < Duration::from_secs(2));
    assert_eq!(app.live_mode, Some(LiveMode::Live));
    assert_eq!(app.active_path(), Some("check-in/blockers"));
    assert_eq!(
        app.input_mode,
        Some(done_when::meeting_tui::InputMode::Note {
            path: Some("check-in/wins".to_owned()),
            buffer: "draft in progress".to_owned(),
            opened_with: String::new(),
        }),
        "active note editor must stay intact across remote updates"
    );
}

/// Test 2a: Polling fallback when `/realtime-grant` returns `503 realtime_unavailable`.
#[test]
fn meeting_follow_falls_back_to_polling_when_grant_returns_503() {
    let run_id = "run-fallback-503";
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let http = Arc::new(FakeLiveHttpServer::start(
        run_id,
        ws.base_url.clone(),
        true, // 503 on /realtime-grant
    ));
    let dir = temp_config_dir();

    let http_driver = Arc::clone(&http);
    let driver = thread::spawn(move || {
        thread::sleep(Duration::from_millis(120));
        http_driver.append_remote_event(
            "ev-poll-503-2",
            "check-in/wins",
            "completed",
            "check-in/blockers",
        );
        thread::sleep(Duration::from_millis(250));
        http_driver.finish_remote_run();
    });

    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "--json",
            "meeting",
            "follow",
            run_id,
            "--until-finished",
            "--poll-interval",
            "0.2",
        ],
        &dir,
    );
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    assert_eq!(
        ws.connection_count(),
        0,
        "should not open a WebSocket when /realtime-grant returned 503"
    );

    let events = parse_ndjson_events(&stdout);
    assert!(events.len() >= 2, "expected polling updates, got: {stdout}");
    assert_eq!(events[0].mode, LiveMode::Polling);
    assert!(
        events.iter().any(|e| e.source == UpdateSource::Poll
            && e.new_events.iter().any(|ev| ev.id == "ev-poll-503-2")),
        "expected polled remote event in output: {stdout}"
    );
    assert!(events.last().expect("last").finished);
}

/// Test 2b: Polling fallback when the WebSocket connection is refused (unreachable port)
/// and when the WebSocket server refuses with Close `1008`.
#[test]
fn meeting_follow_falls_back_to_polling_when_websocket_is_refused_or_closed() {
    // Part 1: WebSocket port is closed / connection refused.
    let closed_listener = TcpListener::bind("127.0.0.1:0").expect("bind ephemeral port");
    let closed_port = closed_listener.local_addr().expect("addr").port();
    drop(closed_listener);

    let run_id_refused = "run-ws-refused";
    let http_refused = Arc::new(FakeLiveHttpServer::start(
        run_id_refused,
        format!("http://127.0.0.1:{closed_port}"),
        false,
    ));
    let dir_refused = temp_config_dir();

    let driver_http = Arc::clone(&http_refused);
    let driver = thread::spawn(move || {
        thread::sleep(Duration::from_millis(150));
        driver_http.append_remote_event(
            "ev-ws-refused-2",
            "check-in/wins",
            "completed",
            "check-in/blockers",
        );
        thread::sleep(Duration::from_millis(250));
        driver_http.finish_remote_run();
    });

    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http_refused.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "--json",
            "meeting",
            "follow",
            run_id_refused,
            "--until-finished",
            "--poll-interval",
            "0.2",
        ],
        &dir_refused,
    );
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    let events = parse_ndjson_events(&stdout);
    assert_eq!(events[0].mode, LiveMode::Polling);
    assert!(
        events.iter().any(|e| e.source == UpdateSource::Poll
            && e.new_events.iter().any(|ev| ev.id == "ev-ws-refused-2")),
        "expected polled event after WS connection refused: {stdout}"
    );
    assert!(events.last().expect("last").finished);

    // Part 2: WebSocket accepts handshake then immediately closes with 1008 policy refusal.
    let run_id_1008 = "run-ws-closed-1008";
    let ws_1008 = FakeRealtimeWsServer::start(WsBehavior::RefuseWith1008);
    let http_1008 = Arc::new(FakeLiveHttpServer::start(
        run_id_1008,
        ws_1008.base_url.clone(),
        false,
    ));
    let dir_1008 = temp_config_dir();

    let driver_http = Arc::clone(&http_1008);
    let driver = thread::spawn(move || {
        thread::sleep(Duration::from_millis(150));
        driver_http.append_remote_event(
            "ev-ws-1008-2",
            "check-in/wins",
            "completed",
            "check-in/blockers",
        );
        thread::sleep(Duration::from_millis(250));
        driver_http.finish_remote_run();
    });

    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http_1008.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "--json",
            "meeting",
            "follow",
            run_id_1008,
            "--until-finished",
            "--poll-interval",
            "0.2",
        ],
        &dir_1008,
    );
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    let events = parse_ndjson_events(&stdout);
    assert!(
        events.iter().any(|e| e.mode == LiveMode::Polling
            && e.source == UpdateSource::Poll
            && e.new_events.iter().any(|ev| ev.id == "ev-ws-1008-2")),
        "expected polling fallback after WS 1008 close: {stdout}"
    );
    assert!(events.last().expect("last").finished);
}

/// Test 2c: `--no-push` forces polling without minting a realtime grant.
#[test]
fn meeting_follow_no_push_skips_grant_and_polls() {
    let run_id = "run-no-push-1";
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let http = Arc::new(FakeLiveHttpServer::start(
        run_id,
        ws.base_url.clone(),
        false,
    ));
    let dir = temp_config_dir();

    let http_driver = Arc::clone(&http);
    let driver = thread::spawn(move || {
        thread::sleep(Duration::from_millis(100));
        http_driver.finish_remote_run();
    });

    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "--json",
            "meeting",
            "follow",
            run_id,
            "--no-push",
            "--until-finished",
            "--poll-interval",
            "0.15",
        ],
        &dir,
    );
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    assert_eq!(ws.connection_count(), 0);
    assert!(
        !http
            .requests()
            .iter()
            .any(|r| r.target.ends_with("/realtime-grant")),
        "--no-push must not call /realtime-grant"
    );
    let events = parse_ndjson_events(&stdout);
    assert_eq!(events[0].mode, LiveMode::Polling);
    assert!(events.last().expect("last").finished);

    // Also verify human-readable text output reports `mode: polling` clearly.
    let (txt_code, txt_out, txt_err) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--owner-token",
            OWNER_TOKEN,
            "meeting",
            "follow",
            run_id,
            "--no-push",
            "--once",
        ],
        &dir,
    );
    assert_eq!(txt_code, 0, "stderr: {txt_err}");
    assert!(
        txt_out.contains("Following Live Standup") && txt_out.contains("mode: polling"),
        "unexpected text output: {txt_out}"
    );
}

/// Test 3: Share-link follow (`--share <token>` and `--share <url>`) uses
/// `/api/v1/share/{token}/realtime-grant` and `/api/v1/share/{token}` without owner credentials.
#[test]
fn meeting_follow_share_link_streams_live_updates_without_owner_credentials() {
    let run_id = "run-shared-live-1";
    let channel = format!("run.{run_id}");
    let ws = Arc::new(FakeRealtimeWsServer::start(WsBehavior::Normal));
    let http = Arc::new(FakeLiveHttpServer::start(
        run_id,
        ws.base_url.clone(),
        false,
    ));
    let dir = temp_config_dir();

    // First verify `--once` with a full share URL prints snapshot and exits without grant/WS.
    let share_url = format!("{}/meet/{SHARE_TOKEN}", http.base_url);
    let (once_code, once_out, once_err) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--json",
            "meeting",
            "follow",
            "--share",
            &share_url,
            "--once",
        ],
        &dir,
    );
    assert_eq!(once_code, 0, "stderr: {once_err}");
    let once_events = parse_ndjson_events(&once_out);
    assert_eq!(once_events.len(), 1);
    assert_eq!(once_events[0].run_id, run_id);

    // Now stream live updates via bare share token with zero owner/bearer credentials.
    let http_driver = Arc::clone(&http);
    let ws_driver = Arc::clone(&ws);
    let channel_driver = channel.clone();
    let driver = thread::spawn(move || {
        assert!(
            ws_driver.wait_for_subscription(&channel_driver, Duration::from_secs(3)),
            "share viewer never subscribed on realtime WebSocket"
        );
        http_driver.append_remote_event(
            "ev-share-2",
            "check-in/wins",
            "completed",
            "check-in/blockers",
        );
        ws_driver.push_change(&channel_driver, 2);

        thread::sleep(Duration::from_millis(120));
        http_driver.finish_remote_run();
        ws_driver.push_change(&channel_driver, 3);
    });

    let started = Instant::now();
    let (code, stdout, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "--json",
            "meeting",
            "follow",
            "--share",
            SHARE_TOKEN,
            "--until-finished",
            "--poll-interval",
            "30",
        ],
        &dir,
    );
    let elapsed = started.elapsed();
    driver.join().expect("join driver");

    assert_eq!(code, 0, "stderr: {stderr}");
    assert!(
        elapsed < Duration::from_secs(2),
        "share live follow should deliver updates within 2s (took {elapsed:?})"
    );
    assert_eq!(ws.received_grants(), vec!["grant-share-live-1"]);

    let reqs = http.requests();
    let share_reqs: Vec<&RecordedHttp> = reqs
        .iter()
        .filter(|r| {
            r.target
                .starts_with(&format!("/api/v1/share/{SHARE_TOKEN}"))
        })
        .collect();
    assert!(
        share_reqs
            .iter()
            .any(|r| r.method == "POST" && r.target.ends_with("/realtime-grant")),
        "expected POST /api/v1/share/{SHARE_TOKEN}/realtime-grant"
    );
    assert!(
        share_reqs
            .iter()
            .any(|r| r.method == "GET" && r.target.contains("sinceSeq=1")),
        "expected incremental GET /api/v1/share/{SHARE_TOKEN}?sinceSeq=1"
    );
    for req in &share_reqs {
        assert_eq!(
            req.header("authorization"),
            None,
            "share requests must not send Authorization header"
        );
        assert_eq!(
            req.header("x-donewhen-owner-token"),
            None,
            "share requests must not send X-DoneWhen-Owner-Token header"
        );
    }

    let events = parse_ndjson_events(&stdout);
    let update = events
        .iter()
        .find(|e| e.new_events.iter().any(|ev| ev.id == "ev-share-2"))
        .expect("expected live push event ev-share-2 for share viewer");
    assert_eq!(update.mode, LiveMode::Live);
    assert_eq!(update.source, UpdateSource::Push);
    assert_eq!(
        update.events.len(),
        2,
        "incremental share pull must merge new event onto initial events"
    );
    assert!(events.last().expect("last").finished);
}

fn follow_args<'a>(host: &'a str, run_id: &'a str) -> Vec<&'a str> {
    vec![
        "done-when",
        "--host",
        host,
        "--owner-token",
        OWNER_TOKEN,
        "--json",
        "meeting",
        "follow",
        run_id,
        "--until-finished",
        "--poll-interval",
        "0.2",
    ]
}

/// One failed grant must not end push for the session, and a failed read after a push must not
/// wait for the slow safety poll.
#[test]
fn a_passing_failure_neither_ends_push_nor_delays_the_update() {
    let run_id = "run-live-flaky";
    let channel = format!("run.{run_id}");
    let ws = Arc::new(FakeRealtimeWsServer::start(WsBehavior::Normal));
    let http = Arc::new(FakeLiveHttpServer::start(
        run_id,
        ws.base_url.clone(),
        false,
    ));
    http.fail("/realtime-grant", 1, 503, "unavailable");
    let dir = temp_config_dir();

    let (http_driver, ws_driver) = (Arc::clone(&http), Arc::clone(&ws));
    let driver = thread::spawn(move || {
        assert!(
            ws_driver.wait_for_subscription(&channel, Duration::from_secs(5)),
            "a single 503 on the grant turned push off"
        );
        thread::sleep(Duration::from_millis(300));
        http_driver.fail(run_id, 1, 500, "internal");
        http_driver.finish_remote_run();
        ws_driver.push_change(&channel, 2);
        Instant::now()
    });
    let (code, stdout, stderr) = run_cli_args(&follow_args(&http.base_url, run_id), &dir);
    let pushed = driver.join().expect("join driver");

    assert_eq!(code, 0, "{stderr}");
    assert!(pushed.elapsed() < Duration::from_secs(3));
    assert!(stderr.contains("told to fail"), "{stderr}");
    let last = parse_ndjson_events(&stdout).pop().expect("an event");
    assert_eq!((last.finished, last.mode), (true, LiveMode::Live));
}

#[test]
fn following_a_deleted_meeting_ends_with_an_error() {
    let run_id = "run-live-deleted";
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let http = Arc::new(FakeLiveHttpServer::start(run_id, ws.base_url.clone(), true));
    let dir = temp_config_dir();
    let http_driver = Arc::clone(&http);
    let driver = thread::spawn(move || {
        thread::sleep(Duration::from_millis(500));
        http_driver.fail(run_id, usize::MAX, 404, "not_found");
    });
    let (code, _, stderr) = run_cli_args(&follow_args(&http.base_url, run_id), &dir);
    driver.join().expect("join driver");
    assert_eq!(code, 1);
    assert!(stderr.contains("stopped following"), "{stderr}");
}

#[test]
fn a_share_link_of_another_host_is_never_sent() {
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let http = FakeLiveHttpServer::start("run-other-host", ws.base_url.clone(), true);
    let dir = temp_config_dir();
    let link = format!("https://elsewhere.example/meet/{SHARE_TOKEN}");
    let (code, _, stderr) = run_cli_args(
        &[
            "done-when",
            "--host",
            &http.base_url,
            "meeting",
            "follow",
            "--share",
            &link,
        ],
        &dir,
    );
    assert_eq!((code, stderr.contains("--host")), (1, true), "{stderr}");
    assert!(
        http.requests()
            .iter()
            .all(|r| !r.target.contains(SHARE_TOKEN))
    );
}

#[test]
fn dropping_the_live_connection_leaves_live_mode_and_polls_promptly() {
    let run_id = "run-live-drop";
    let channel = format!("run.{run_id}");
    let ws = FakeRealtimeWsServer::start(WsBehavior::Normal);
    let ws_url = format!(
        "{}/api/v1/realtime",
        ws.base_url.replace("http://", "ws://")
    );
    let http = FakeLiveHttpServer::start(run_id, ws.base_url.clone(), false);

    let dir = temp_config_dir();
    std::fs::create_dir_all(&*dir).expect("create temp dir");
    let db_path = dir.join("meetings.db");

    let api = MeetingApiClient::new(&http.base_url, None, Some(OWNER_TOKEN.to_owned()));
    let mut sync = SyncClient::new(LocalStore::open(&db_path).expect("open db"), api);
    let snap = sync.pull_run(run_id).expect("initial pull");

    let grant_api = Arc::new(MeetingApiClient::new(
        &http.base_url,
        None,
        Some(OWNER_TOKEN.to_owned()),
    ));
    let mut cfg = LiveWatcherConfig::new(Some(ws_url), true);
    cfg.poll_interval = Duration::from_millis(150);
    cfg.live_safety_poll_interval = Duration::from_secs(60);
    cfg.shutdown_mode = ShutdownMode::ExplicitOnly;

    let watcher = MeetingLiveWatcher::spawn(
        WatchTarget::OwnerRun {
            run_id: run_id.to_owned(),
            sync,
        },
        grant_api,
        Some(snap),
        cfg,
    );

    assert!(
        ws.wait_for_subscription(&channel, Duration::from_secs(3)),
        "watcher did not subscribe"
    );

    let deadline = Instant::now() + Duration::from_secs(3);
    let mut went_live = false;
    while Instant::now() < deadline {
        if let Ok(done_when::meeting_live::LiveUpdate::ModeChanged {
            mode: LiveMode::Live,
            ..
        }) = watcher.rx.recv_timeout(Duration::from_millis(50))
        {
            went_live = true;
            break;
        }
    }
    assert!(went_live, "watcher never entered Live mode");

    // Shut down the WebSocket server to simulate a dropped connection and wait for
    // the watcher to leave Live mode before recording a new remote event.
    drop(ws);

    let drop_deadline = Instant::now() + Duration::from_secs(3);
    let mut left_live = false;
    while Instant::now() < drop_deadline {
        if let Ok(done_when::meeting_live::LiveUpdate::ModeChanged {
            mode: LiveMode::Polling,
            ..
        }) = watcher.rx.recv_timeout(Duration::from_millis(50))
        {
            left_live = true;
            break;
        }
    }
    assert!(
        left_live,
        "watcher stayed in Live mode after the WebSocket dropped"
    );

    http.append_remote_event(
        "ev-after-drop",
        "check-in/wins",
        "completed",
        "check-in/blockers",
    );

    let poll_deadline = Instant::now() + Duration::from_secs(3);
    let mut got_polled_event = false;
    while Instant::now() < poll_deadline {
        if let Ok(done_when::meeting_live::LiveUpdate::Snapshot {
            snapshot,
            mode,
            source,
            ..
        }) = watcher.rx.recv_timeout(Duration::from_millis(50))
            && snapshot.events.iter().any(|e| e.id == "ev-after-drop")
        {
            assert_eq!(mode, LiveMode::Polling);
            assert_eq!(source, UpdateSource::Poll);
            got_polled_event = true;
            break;
        }
    }
    watcher.close();

    assert!(
        got_polled_event,
        "watcher did not switch from 60s safety polling back to prompt polling after drop"
    );
}
