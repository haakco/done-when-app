//! Bounded, allowlisted HTTP proxy helpers for native shells talking to a Done When host.

use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::api::OWNER_TOKEN_HEADER;
use crate::error::{ClientError, ClientResult};
use crate::session::ClientSession;

const PROXY_TIMEOUT: Duration = Duration::from_secs(20);
const MAX_PROXY_RESPONSE_BYTES: u64 = 8 << 20;
const CLAIM_OWNER_LINK_PATH: &str = "/api/v1/owner-links/claim";
const DISCOVERY_PATH: &str = "/.well-known/custd.json";

const ALLOWED_METHODS: &[&str] = &["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"];
const ALLOWED_REQUEST_HEADERS: &[&str] = &[
    "content-type",
    "accept",
    "authorization",
    "x-donewhen-owner-token",
    "if-none-match",
    "if-match",
];

/// Relative request handed to [`ClientSession::raw_request`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RawHttpRequest {
    pub method: String,
    pub path: String,
    #[serde(default)]
    pub body: Option<String>,
    #[serde(default)]
    pub headers: Vec<RawHttpHeader>,
}

/// HTTP request header passed through [`ClientSession::raw_request`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RawHttpHeader {
    pub name: String,
    pub value: String,
}

/// Raw HTTP response returned by [`ClientSession::raw_request`], including 4xx/5xx bodies.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RawHttpResponse {
    pub status: u16,
    pub content_type: Option<String>,
    pub body: String,
}

impl RawHttpResponse {
    pub fn is_success(&self) -> bool {
        (200..300).contains(&self.status)
    }
}

impl ClientSession {
    /// Executes an allowlisted relative HTTP request against `self.api_base_url()`.
    ///
    /// Preserves 4xx/5xx status codes and bodies so callers can interpret server JSON error
    /// envelopes directly. While somebody is signed in, the request is theirs or it fails: a
    /// sign-in problem is returned, and an owner-link header never replaces the account. Skips discovery/token lookup for `/.well-known/custd.json` to avoid
    /// recursive discovery requests.
    pub fn raw_request(&self, request: &RawHttpRequest) -> ClientResult<RawHttpResponse> {
        let normalized_method = validate_method(&request.method)?;
        let validated_path = validate_relative_path(&request.path)?;
        let body = request.body.as_deref();
        let mut headers = filter_headers(&request.headers);
        let has_auth_header = headers
            .iter()
            .any(|(name, _)| name.eq_ignore_ascii_case("authorization"));

        if !has_auth_header
            && !is_discovery_path(validated_path)
            && let Some(token) = self.access_token_for_sync()?
        {
            // The account owns the request; an owner link is only sent along to be claimed.
            if validated_path != CLAIM_OWNER_LINK_PATH {
                headers.retain(|(name, _)| !name.eq_ignore_ascii_case(OWNER_TOKEN_HEADER));
            }
            headers.push(("Authorization".to_owned(), format!("Bearer {token}")));
        }

        let url = format!("{}{}", self.api_base_url(), validated_path);
        let config = ureq::Agent::config_builder()
            .http_status_as_error(false)
            .max_redirects(0)
            .timeout_global(Some(PROXY_TIMEOUT))
            .user_agent(custd_sdk::SDK_IDENTITY)
            .build();
        let agent = ureq::Agent::new_with_config(config);

        let mut response = match normalized_method {
            "GET" => apply_headers(agent.get(&url), &headers)
                .call()
                .map_err(map_network_error)?,
            "HEAD" => apply_headers(agent.head(&url), &headers)
                .call()
                .map_err(map_network_error)?,
            "DELETE" => apply_headers(agent.delete(&url), &headers)
                .call()
                .map_err(map_network_error)?,
            "POST" => send_with_optional_body(agent.post(&url), &headers, body)?,
            "PUT" => send_with_optional_body(agent.put(&url), &headers, body)?,
            "PATCH" => send_with_optional_body(agent.patch(&url), &headers, body)?,
            other => {
                return Err(ClientError::InvalidInput(format!(
                    "unsupported HTTP method: {other}"
                )));
            }
        };

        let status = response.status().as_u16();
        let content_type = response
            .headers()
            .get("content-type")
            .and_then(|value| value.to_str().ok())
            .map(ToOwned::to_owned);

        let bytes = if normalized_method == "HEAD" || status == 204 {
            Vec::new()
        } else {
            response
                .body_mut()
                .with_config()
                .limit(MAX_PROXY_RESPONSE_BYTES)
                .read_to_vec()
                .map_err(map_network_error)?
        };
        let body = String::from_utf8(bytes)
            .unwrap_or_else(|err| String::from_utf8_lossy(err.as_bytes()).into_owned());

        Ok(RawHttpResponse {
            status,
            content_type,
            body,
        })
    }
}

fn validate_method(method: &str) -> ClientResult<&'static str> {
    let trimmed = method.trim();
    for allowed in ALLOWED_METHODS {
        if trimmed.eq_ignore_ascii_case(allowed) {
            return Ok(allowed);
        }
    }
    Err(ClientError::InvalidInput(format!(
        "disallowed HTTP method: {trimmed:?}"
    )))
}

fn validate_relative_path(path: &str) -> ClientResult<&str> {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return Err(ClientError::InvalidInput(
            "request path must not be empty".to_owned(),
        ));
    }
    if !trimmed.starts_with('/') || trimmed.starts_with("//") {
        return Err(ClientError::InvalidInput(format!(
            "request path must be a relative path starting with '/': {trimmed:?}"
        )));
    }
    if trimmed.contains('\\') || trimmed.bytes().any(|b| b < 0x20 || b == 0x7f) {
        return Err(ClientError::InvalidInput(
            "request path contains forbidden characters".to_owned(),
        ));
    }

    let path_only = strip_query_and_fragment(trimmed);
    if path_only.contains("://") {
        return Err(ClientError::InvalidInput(
            "request path must not contain a URL scheme".to_owned(),
        ));
    }
    if has_dot_dot_segment(path_only) {
        return Err(ClientError::InvalidInput(
            "request path must not contain '..' traversal segments".to_owned(),
        ));
    }
    Ok(trimmed)
}

fn strip_query_and_fragment(path: &str) -> &str {
    path.split(['?', '#']).next().unwrap_or(path)
}

fn is_discovery_path(path: &str) -> bool {
    strip_query_and_fragment(path).eq_ignore_ascii_case(DISCOVERY_PATH)
}

fn has_dot_dot_segment(path_only: &str) -> bool {
    path_only.split('/').any(|segment| {
        let lower = segment.to_ascii_lowercase();
        let decoded = lower.replace("%2e", ".");
        decoded == ".."
    })
}

fn filter_headers(extra_headers: &[RawHttpHeader]) -> Vec<(String, String)> {
    let mut out = Vec::new();
    for RawHttpHeader { name, value } in extra_headers {
        let trimmed_name = name.trim();
        let trimmed_value = value.trim();
        if trimmed_name.is_empty() || has_header_ctl(trimmed_name) || has_header_ctl(trimmed_value)
        {
            continue;
        }
        let allowed = ALLOWED_REQUEST_HEADERS
            .iter()
            .any(|candidate| trimmed_name.eq_ignore_ascii_case(candidate));
        if allowed {
            out.push((trimmed_name.to_owned(), trimmed_value.to_owned()));
        }
    }
    out
}

fn has_header_ctl(raw: &str) -> bool {
    raw.bytes().any(|b| b < 0x20 || b == 0x7f)
}

fn apply_headers<B>(
    mut req: ureq::RequestBuilder<B>,
    headers: &[(String, String)],
) -> ureq::RequestBuilder<B> {
    for (name, value) in headers {
        req = req.header(name.as_str(), value.as_str());
    }
    req
}

fn send_with_optional_body(
    builder: ureq::RequestBuilder<ureq::typestate::WithBody>,
    headers: &[(String, String)],
    body: Option<&str>,
) -> ClientResult<ureq::http::Response<ureq::Body>> {
    let req = apply_headers(builder, headers);
    match body {
        Some(text) => req.send(text.as_bytes()).map_err(map_network_error),
        None => req.send_empty().map_err(map_network_error),
    }
}

fn map_network_error(err: ureq::Error) -> ClientError {
    ClientError::Network(err.to_string())
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};
    use std::net::TcpListener;
    use std::sync::Arc;
    use std::thread;

    use custd_sdk::MemoryTokenStore;

    use super::*;

    struct CapturedRequest {
        method: String,
        target: String,
        headers: Vec<(String, String)>,
        body: String,
    }

    fn spawn_test_server(
        responses: Vec<(u16, &'static str, &'static str, &'static str)>,
    ) -> (String, thread::JoinHandle<Vec<CapturedRequest>>) {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
        let addr = listener.local_addr().expect("local addr");
        let handle = thread::spawn(move || {
            let mut captured = Vec::new();
            for (status, reason, content_type, body) in responses {
                let (mut stream, _) = listener.accept().expect("accept");
                captured.push(read_http_request(&mut stream));
                let resp = if status == 204 {
                    format!("HTTP/1.1 {status} {reason}\r\nConnection: close\r\n\r\n")
                } else {
                    format!(
                        "HTTP/1.1 {status} {reason}\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                        body.len()
                    )
                };
                stream.write_all(resp.as_bytes()).expect("write response");
                stream.flush().expect("flush");
            }
            captured
        });
        (format!("http://{addr}"), handle)
    }

    fn read_http_request(stream: &mut std::net::TcpStream) -> CapturedRequest {
        let mut buf = Vec::new();
        let mut chunk = [0u8; 4096];
        let header_end = loop {
            let read = stream.read(&mut chunk).expect("read request");
            if read == 0 {
                break buf.len();
            }
            buf.extend_from_slice(&chunk[..read]);
            if let Some(pos) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break pos + 4;
            }
        };
        let header_text = String::from_utf8_lossy(&buf[..header_end]).into_owned();
        let mut lines = header_text.split("\r\n");
        let request_line = lines.next().unwrap_or_default();
        let mut parts = request_line.split_whitespace();
        let method = parts.next().unwrap_or_default().to_owned();
        let target = parts.next().unwrap_or_default().to_owned();
        let mut headers = Vec::new();
        let mut content_length = 0usize;
        for line in lines {
            if line.is_empty() {
                continue;
            }
            if let Some((name, value)) = line.split_once(':') {
                let name = name.trim().to_owned();
                let value = value.trim().to_owned();
                if name.eq_ignore_ascii_case("content-length") {
                    content_length = value.parse().unwrap_or(0);
                }
                headers.push((name, value));
            }
        }
        let mut body_bytes = buf[header_end..].to_vec();
        while body_bytes.len() < content_length {
            let read = stream.read(&mut chunk).expect("read body");
            if read == 0 {
                break;
            }
            body_bytes.extend_from_slice(&chunk[..read]);
        }
        CapturedRequest {
            method,
            target,
            headers,
            body: String::from_utf8_lossy(&body_bytes[..body_bytes.len().min(content_length)])
                .into_owned(),
        }
    }

    fn session_for(base_url: &str) -> ClientSession {
        ClientSession::with_token_store(base_url, Arc::new(MemoryTokenStore::default()))
    }

    fn request(
        method: &str,
        path: &str,
        body: Option<&str>,
        headers: &[(&str, &str)],
    ) -> RawHttpRequest {
        RawHttpRequest {
            method: method.to_owned(),
            path: path.to_owned(),
            body: body.map(ToOwned::to_owned),
            headers: headers
                .iter()
                .map(|(name, value)| RawHttpHeader {
                    name: (*name).to_owned(),
                    value: (*value).to_owned(),
                })
                .collect(),
        }
    }

    #[test]
    fn rejects_invalid_paths_and_methods() {
        let session = session_for("http://127.0.0.1:9");
        for bad_path in [
            "",
            "   ",
            "https://evil.example/api/v1/library",
            "http://evil.example/api/v1/library",
            "//evil.example/api/v1/library",
            "/api\\v1\\library",
            "/api/../secret",
            "/api/%2e%2e/secret",
            "/api/%2E./secret",
            "/..",
            "/proxy/https://evil.example",
        ] {
            let err = session
                .raw_request(&request("GET", bad_path, None, &[]))
                .expect_err(&format!("expected path rejection for {bad_path:?}"));
            assert!(
                matches!(err, ClientError::InvalidInput(_)),
                "unexpected error for {bad_path:?}: {err}"
            );
        }

        for bad_method in ["", "TRACE", "CONNECT", "OPTIONS", "GET\r\nX-Evil: 1"] {
            let err = session
                .raw_request(&request(bad_method, "/api/v1/library", None, &[]))
                .expect_err(&format!("expected method rejection for {bad_method:?}"));
            assert!(
                matches!(err, ClientError::InvalidInput(_)),
                "unexpected error for {bad_method:?}: {err}"
            );
        }
    }

    #[test]
    fn forwards_allowed_methods_and_drops_disallowed_headers() {
        let (base_url, handle) = spawn_test_server(vec![
            (200, "OK", "application/json", r#"{"ok":true}"#),
            (201, "Created", "application/json", r#"{"id":"run-1"}"#),
            (200, "OK", "application/json", r#"{"updated":true}"#),
            (204, "No Content", "", ""),
        ]);
        let session = session_for(&base_url);
        let headers = vec![
            ("X-DoneWhen-Owner-Token", "tok-123"),
            ("Authorization", "Bearer explicit"),
            ("Host", "evil.example"),
            ("Cookie", "sid=should-drop"),
            ("Content-Type", "application/json"),
            ("Content-Length", "9999"),
        ];

        let r_get = session
            .raw_request(&request("GET", "/api/v1/library", None, &headers))
            .expect("GET");
        let r_post = session
            .raw_request(&request(
                "POST",
                "/api/v1/meeting-runs",
                Some(r#"{"a":1}"#),
                &headers,
            ))
            .expect("POST");
        let r_put = session
            .raw_request(&request(
                "PUT",
                "/api/v1/meeting-types/standup",
                Some(r#"{"title":"Standup"}"#),
                &headers,
            ))
            .expect("PUT");
        let r_del = session
            .raw_request(&request(
                "DELETE",
                "/api/v1/meeting-runs/run-1",
                None,
                &headers,
            ))
            .expect("DELETE");

        assert_eq!(r_get.status, 200);
        assert_eq!(r_get.content_type.as_deref(), Some("application/json"));
        assert_eq!(r_get.body, r#"{"ok":true}"#);
        assert_eq!(r_post.status, 201);
        assert_eq!(r_post.body, r#"{"id":"run-1"}"#);
        assert_eq!(r_put.status, 200);
        assert_eq!(r_del.status, 204);
        assert_eq!(r_del.body, "");

        let captured = handle.join().expect("server join");
        assert_eq!(captured.len(), 4);
        assert_eq!(captured[0].method, "GET");
        assert_eq!(captured[1].method, "POST");
        assert_eq!(captured[1].body, r#"{"a":1}"#);
        assert_eq!(captured[2].method, "PUT");
        assert_eq!(captured[2].body, r#"{"title":"Standup"}"#);
        assert_eq!(captured[3].method, "DELETE");

        for req in &captured {
            assert!(
                req.headers.iter().any(
                    |(k, v)| k.eq_ignore_ascii_case("x-donewhen-owner-token") && v == "tok-123"
                )
            );
            assert!(
                req.headers
                    .iter()
                    .any(|(k, v)| k.eq_ignore_ascii_case("authorization")
                        && v == "Bearer explicit")
            );
            assert!(
                !req.headers
                    .iter()
                    .any(|(k, v)| k.eq_ignore_ascii_case("host") && v == "evil.example")
            );
            assert!(
                !req.headers
                    .iter()
                    .any(|(k, _)| k.eq_ignore_ascii_case("cookie"))
            );
        }
    }

    #[test]
    fn preserves_4xx_error_envelopes_without_transport_error() {
        let (base_url, handle) = spawn_test_server(vec![
            (
                404,
                "Not Found",
                "application/json",
                r#"{"error":"not_found","message":"missing run"}"#,
            ),
            (
                409,
                "Conflict",
                "application/json",
                r#"{"error":"run_finished","message":"already done"}"#,
            ),
        ]);
        let session = session_for(&base_url);
        let auth = vec![("Authorization", "Bearer test")];

        let r_404 = session
            .raw_request(&request("GET", "/api/v1/meeting-runs/missing", None, &auth))
            .expect("404 should return RawHttpResponse");
        let r_409 = session
            .raw_request(&request(
                "POST",
                "/api/v1/meeting-runs/done/events",
                Some("{}"),
                &auth,
            ))
            .expect("409 should return RawHttpResponse");

        assert_eq!(r_404.status, 404);
        assert_eq!(r_404.content_type.as_deref(), Some("application/json"));
        assert_eq!(
            r_404.body,
            r#"{"error":"not_found","message":"missing run"}"#
        );
        assert_eq!(r_409.status, 409);
        assert_eq!(
            r_409.body,
            r#"{"error":"run_finished","message":"already done"}"#
        );

        let _ = handle.join().expect("server join");
    }

    #[test]
    fn discovery_path_does_not_trigger_recursive_discovery() {
        let discovery_json = r#"{"app":"done-when","nativeSignIn":null}"#;
        let (base_url, handle) =
            spawn_test_server(vec![(200, "OK", "application/json", discovery_json)]);
        let session = session_for(&base_url);

        let resp = session
            .raw_request(&request("GET", "/.well-known/custd.json", None, &[]))
            .expect("discovery request should succeed in a single round-trip");

        assert_eq!(resp.status, 200);
        assert_eq!(resp.content_type.as_deref(), Some("application/json"));
        assert_eq!(resp.body, discovery_json);

        let captured = handle.join().expect("server join");
        assert_eq!(captured.len(), 1);
        assert_eq!(captured[0].target, "/.well-known/custd.json");
        assert!(
            !captured[0]
                .headers
                .iter()
                .any(|(k, _)| k.eq_ignore_ascii_case("authorization"))
        );
    }
}
