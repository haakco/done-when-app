//! Integration tests for realtime grant API routes and `/.well-known/custd.json` discovery.

use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;
use std::sync::{Arc, Mutex};
use std::thread;

use chrono::{Duration, Utc};
use done_when_client::{ClientError, ClientSession, MeetingApiClient};
use serde_json::json;

#[derive(Debug, Clone)]
struct CapturedRequest {
    method: String,
    target: String,
    headers: Vec<(String, String)>,
}

impl CapturedRequest {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers
            .iter()
            .find(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, v)| v.as_str())
    }
}

struct MiniServer {
    base_url: String,
    requests: Arc<Mutex<Vec<CapturedRequest>>>,
}

impl MiniServer {
    fn start<F>(handler: F) -> Self
    where
        F: Fn(&CapturedRequest) -> (u16, String) + Send + Sync + 'static,
    {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind test listener");
        let base_url = format!("http://{}", listener.local_addr().expect("local addr"));
        let requests = Arc::new(Mutex::new(Vec::new()));
        let reqs_clone = Arc::clone(&requests);
        let handler = Arc::new(handler);
        thread::spawn(move || {
            for stream in listener.incoming().flatten() {
                let mut stream = stream;
                let req = read_http_request(&stream);
                reqs_clone.lock().expect("lock requests").push(req.clone());
                let (status, body) = handler(&req);
                let reason = match status {
                    200 => "OK",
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
        });
        Self { base_url, requests }
    }

    fn requests(&self) -> Vec<CapturedRequest> {
        self.requests.lock().expect("lock requests").clone()
    }
}

fn read_http_request(stream: &std::net::TcpStream) -> CapturedRequest {
    let mut reader = BufReader::new(stream.try_clone().expect("clone stream"));
    let mut request_line = String::new();
    let _ = reader.read_line(&mut request_line);
    let mut parts = request_line.split_whitespace();
    let method = parts.next().unwrap_or("").to_owned();
    let target = parts.next().unwrap_or("").to_owned();
    let mut headers = Vec::new();
    loop {
        let mut line = String::new();
        let _ = reader.read_line(&mut line);
        let trimmed = line.trim_end_matches(['\r', '\n']);
        if trimmed.is_empty() {
            break;
        }
        if let Some((name, value)) = trimmed.split_once(':') {
            headers.push((name.trim().to_owned(), value.trim().to_owned()));
        }
    }
    CapturedRequest {
        method,
        target,
        headers,
    }
}

#[test]
fn mints_owner_and_shared_realtime_grants_and_handles_503() {
    let now = Utc::now();
    let expires_at = (now + Duration::minutes(5)).to_rfc3339();
    let server_time = (now + Duration::seconds(90)).to_rfc3339();
    let expires_clone = expires_at.clone();
    let server_time_clone = server_time.clone();

    let server = MiniServer::start(move |req| {
        if req.method == "POST" && req.target == "/api/v1/meeting-runs/run-42/realtime-grant" {
            return (
                200,
                json!({
                    "channel": "run.run-42",
                    "token": "grant-owner-abc",
                    "expiresAt": expires_clone,
                    "serverTime": server_time_clone,
                })
                .to_string(),
            );
        }
        if req.method == "POST" && req.target == "/api/v1/meeting-runs/run-503/realtime-grant" {
            return (
                503,
                json!({
                    "error": "realtime_unavailable",
                    "message": "live updates disabled"
                })
                .to_string(),
            );
        }
        if req.method == "POST" && req.target == "/api/v1/share/shr_public_99/realtime-grant" {
            return (
                200,
                json!({
                    "channel": "run.run-shared-99",
                    "token": "grant-share-xyz",
                    "expiresAt": expires_clone,
                    "serverTime": server_time_clone,
                })
                .to_string(),
            );
        }
        (
            404,
            json!({"error": "not_found", "message": "not found"}).to_string(),
        )
    });

    let owner_api = MeetingApiClient::new(&server.base_url, None, Some("owner-tok-1".into()));
    let grant = owner_api
        .create_run_realtime_grant("run-42")
        .expect("mint owner grant");
    assert_eq!(grant.channel, "run.run-42");
    assert_eq!(grant.token, "grant-owner-abc");
    assert_eq!(grant.expires_at, expires_at);
    assert!(
        owner_api.server_time_offset_ms() > 60_000,
        "server time offset should be recorded from grant response"
    );

    let sdk_grant: custd_sdk::AppRealtimeGrant = grant.into();
    assert_eq!(sdk_grant.token, "grant-owner-abc");
    assert_eq!(sdk_grant.expires_at, expires_at);

    let unavailable = owner_api
        .create_run_realtime_grant("run-503")
        .expect_err("503 should return error");
    assert_eq!(unavailable.http_status(), Some(503));
    assert_eq!(unavailable.problem_code(), Some("realtime_unavailable"));
    assert!(matches!(unavailable, ClientError::Http { status: 503, .. }));

    // Public share grant must omit owner/bearer credentials even when client has tokens.
    let share_grant = owner_api
        .create_shared_run_realtime_grant("shr_public_99")
        .expect("mint share grant");
    assert_eq!(share_grant.channel, "run.run-shared-99");
    assert_eq!(share_grant.token, "grant-share-xyz");

    let captured = server.requests();
    let owner_req = captured
        .iter()
        .find(|r| r.target == "/api/v1/meeting-runs/run-42/realtime-grant")
        .expect("owner grant request");
    assert_eq!(
        owner_req.header("x-donewhen-owner-token"),
        Some("owner-tok-1")
    );

    let share_req = captured
        .iter()
        .find(|r| r.target == "/api/v1/share/shr_public_99/realtime-grant")
        .expect("share grant request");
    assert_eq!(share_req.header("x-donewhen-owner-token"), None);
    assert_eq!(share_req.header("authorization"), None);
}

#[test]
fn discovers_realtime_ws_url_from_well_known_custd_json_and_supports_explicit_override() {
    let server = MiniServer::start(|req| {
        if req.method == "GET" && req.target == "/.well-known/custd.json" {
            return (
                200,
                json!({
                    "apiBaseUrl": "https://custd.example.com/",
                    "host": "https://done-when.example.com",
                    "siteUuid": "site-1",
                    "browserKey": "site_pk_1",
                    "environment": "prod",
                    "identityMode": "cookieless",
                    "capabilities": ["app_data", "realtime"]
                })
                .to_string(),
            );
        }
        (404, json!({"error": "not_found"}).to_string())
    });

    let session = ClientSession::new(&server.base_url);
    assert_eq!(
        session.realtime_ws_url().expect("discover ws url"),
        "wss://custd.example.com/api/v1/realtime"
    );

    let overridden =
        ClientSession::new(&server.base_url).with_realtime_base_url("http://127.0.0.1:4567");
    assert_eq!(
        overridden.realtime_ws_url().expect("override ws url"),
        "ws://127.0.0.1:4567/api/v1/realtime"
    );
}
