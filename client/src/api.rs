//! HTTP client for the Done When `/api/v1/*` API using `ureq` with bounded timeouts.

use std::fmt;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, Ordering};
use std::time::Duration;

use chrono::{DateTime, Utc};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use ureq::http::StatusCode;

use crate::dto::{
    AppendEventsRequest, AppendEventsResponse, ClaimOwnerLinkResponse, CreateRunRequest,
    CreateRunResponse, ErrorResponse, FinishRunRequest, FinishRunResponse,
    ImportMeetingTypesRequest, ImportMeetingTypesResponse, LibraryView, MeetingType,
    MeetingTypeListResponse, MeetingTypeResponse, NoteResponse, OwnerLinkResponse, RatingsResponse,
    RealtimeGrantResponse, RollCallResponse, RunNote, RunResponse, RunRollCall, RunSnapshot,
    SaveMeetingTypeRequest, ShareLinkResponse, UpdateBoundsRequest, UpdateRatingsRequest,
    UpsertNoteRequest, UpsertRollCallRequest,
};
use crate::error::{ClientError, ClientResult};
use crate::session::ClientSession;

/// HTTP header carrying an opaque owner-link capability token.
pub const OWNER_TOKEN_HEADER: &str = "X-DoneWhen-Owner-Token";

pub(crate) const DEFAULT_TIMEOUT: Duration = Duration::from_secs(20);
/// Error code used when an error answer is not Done When's own problem JSON.
/// A meeting holds as many events or notes as the server accepts.
pub(crate) const LIMIT_REACHED_CODE: &str = "limit_reached";
pub(crate) const UNKNOWN_ANSWER_CODE: &str = "unknown_answer";
/// Largest page the server's list routes serve.
const TYPE_PAGE_SIZE: usize = 200;
const MAX_RESPONSE_BYTES: u64 = 16 << 20;

#[derive(Clone, Copy)]
enum AuthMode<'a> {
    None,
    Owner,
    AccountWithOwnerLink(&'a str),
}

type BearerTokenProvider = Arc<dyn Fn() -> ClientResult<Option<String>> + Send + Sync>;

/// Client for the Done When Meeting HUD HTTP API.
/// Tracks the clock offset between the server's `serverTime` field and local wall clock.
pub struct MeetingApiClient {
    base_url: String,
    bearer_token: Option<String>,
    owner_token: Option<String>,
    token_provider: Option<BearerTokenProvider>,
    agent: ureq::Agent,
    server_time_offset_ms: AtomicI64,
}

impl fmt::Debug for MeetingApiClient {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("MeetingApiClient")
            .field("base_url", &self.base_url)
            .field("has_bearer_token", &self.bearer_token.is_some())
            .field("has_owner_token", &self.owner_token.is_some())
            .field("has_token_provider", &self.token_provider.is_some())
            .field(
                "server_time_offset_ms",
                &self.server_time_offset_ms.load(Ordering::Relaxed),
            )
            .finish()
    }
}

impl MeetingApiClient {
    pub fn new(
        base_url: impl Into<String>,
        bearer_token: Option<String>,
        owner_token: Option<String>,
    ) -> Self {
        Self::with_timeout(base_url, bearer_token, owner_token, DEFAULT_TIMEOUT)
    }

    pub fn with_timeout(
        base_url: impl Into<String>,
        bearer_token: Option<String>,
        owner_token: Option<String>,
        timeout: Duration,
    ) -> Self {
        let config = ureq::Agent::config_builder()
            .http_status_as_error(false)
            .max_redirects(0)
            .timeout_global(Some(timeout))
            .user_agent(custd_sdk::SDK_IDENTITY)
            .build();
        Self {
            base_url: base_url.into().trim().trim_end_matches('/').to_owned(),
            bearer_token: normalize_token(bearer_token),
            owner_token: normalize_token(owner_token),
            token_provider: None,
            agent: ureq::Agent::new_with_config(config),
            server_time_offset_ms: AtomicI64::new(0),
        }
    }

    /// Attach a dynamic bearer-token provider invoked on each authenticated request
    /// (and retried once on `401 Unauthorized` when a fresher token is returned).
    pub fn with_token_provider<F>(mut self, provider: F) -> Self
    where
        F: Fn() -> ClientResult<Option<String>> + Send + Sync + 'static,
    {
        self.token_provider = Some(Arc::new(provider));
        self
    }

    /// Construct a client from a `ClientSession`, enforcing a single identity per command:
    /// when an explicit owner token is configured, only that owner token is used and any
    /// signed-in Bearer session is ignored.
    pub fn from_session(session: &ClientSession) -> ClientResult<Self> {
        if let Some(owner) = session.owner_token() {
            return Ok(Self::new(
                session.api_base_url(),
                None,
                Some(owner.to_owned()),
            ));
        }
        let bearer = session.access_token_for_sync()?;
        Ok(Self::new(session.api_base_url(), bearer, None))
    }

    /// Construct a lazy client from an `Arc<ClientSession>` without making any network or
    /// discovery calls up front. When an explicit owner token is configured, only that owner
    /// token is used; otherwise access tokens are fetched and refreshed on demand.
    pub fn from_session_lazy(session: Arc<ClientSession>) -> Self {
        let base_url = session.api_base_url().to_owned();
        if let Some(owner) = session.owner_token() {
            return Self::new(base_url, None, Some(owner.to_owned()));
        }
        let provider_session = Arc::clone(&session);
        Self::new(base_url, None, None).with_token_provider(move || provider_session.access_token())
    }

    pub fn base_url(&self) -> &str {
        &self.base_url
    }

    /// Last measured `serverTime - local_now` offset in milliseconds.
    pub fn server_time_offset_ms(&self) -> i64 {
        self.server_time_offset_ms.load(Ordering::Relaxed)
    }

    /// Estimated current server time using the last observed clock offset.
    pub fn server_now(&self) -> DateTime<Utc> {
        Utc::now() + chrono::Duration::milliseconds(self.server_time_offset_ms())
    }

    fn record_server_time(&self, server_time: DateTime<Utc>) {
        let offset = (server_time - Utc::now()).num_milliseconds();
        self.server_time_offset_ms.store(offset, Ordering::Relaxed);
    }

    pub fn mint_owner_link(&self) -> ClientResult<OwnerLinkResponse> {
        let resp: OwnerLinkResponse = self.post_empty("/api/v1/owner-links", AuthMode::None)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn claim_owner_link(&self, owner_token: &str) -> ClientResult<ClaimOwnerLinkResponse> {
        let resp: ClaimOwnerLinkResponse = self.post_empty(
            "/api/v1/owner-links/claim",
            AuthMode::AccountWithOwnerLink(owner_token),
        )?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn get_library(&self) -> ClientResult<LibraryView> {
        let resp: LibraryView = self.get_json("/api/v1/library", AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    /// Every meeting type of this owner, read page by page.
    pub fn list_meeting_types(&self) -> ClientResult<MeetingTypeListResponse> {
        let mut types = Vec::new();
        loop {
            let path = format!(
                "/api/v1/meeting-types?limit={TYPE_PAGE_SIZE}&offset={}",
                types.len()
            );
            let page: MeetingTypeListResponse = self.get_json(&path, AuthMode::Owner)?;
            self.record_server_time(page.server_time);
            let is_last = page.types.len() < TYPE_PAGE_SIZE;
            types.extend(page.types);
            if is_last {
                return Ok(MeetingTypeListResponse {
                    types,
                    server_time: page.server_time,
                });
            }
        }
    }

    pub fn get_meeting_type(&self, id: &str) -> ClientResult<MeetingTypeResponse> {
        let path = format!("/api/v1/meeting-types/{}", encode_segment(id));
        let resp: MeetingTypeResponse = self.get_json(&path, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn save_meeting_type(
        &self,
        id: &str,
        req: &SaveMeetingTypeRequest,
    ) -> ClientResult<MeetingTypeResponse> {
        let path = format!("/api/v1/meeting-types/{}", encode_segment(id));
        let resp: MeetingTypeResponse = self.send_json("PUT", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn delete_meeting_type(&self, id: &str) -> ClientResult<()> {
        let path = format!("/api/v1/meeting-types/{}", encode_segment(id));
        self.delete_empty(&path, AuthMode::Owner)
    }

    pub fn import_meeting_types(
        &self,
        req: &ImportMeetingTypesRequest,
    ) -> ClientResult<ImportMeetingTypesResponse> {
        let resp: ImportMeetingTypesResponse =
            self.send_json("POST", "/api/v1/meeting-types/import", req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn export_meeting_type(&self, id: &str) -> ClientResult<String> {
        let path = format!("/api/v1/meeting-types/{}/export", encode_segment(id));
        let url = format!("{}{path}", self.base_url);
        let mut resp = self.call_with_auth_retry(AuthMode::Owner, |bearer| {
            let req = self.apply_auth(self.agent.get(&url), AuthMode::Owner, bearer)?;
            req.call().map_err(map_transport_error)
        })?;
        let status = resp.status();
        let bytes = read_body(&mut resp)?;
        if !status.is_success() {
            return Err(map_http_error(status, &bytes));
        }
        String::from_utf8(bytes)
            .map_err(|e| ClientError::InvalidInput(format!("exported YAML is not UTF-8: {e}")))
    }

    pub fn create_run(&self, req: &CreateRunRequest) -> ClientResult<CreateRunResponse> {
        let resp: CreateRunResponse =
            self.send_json("POST", "/api/v1/meeting-runs", req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn get_run(&self, id: &str, since_seq: Option<i64>) -> ClientResult<RunSnapshot> {
        let mut path = format!("/api/v1/meeting-runs/{}", encode_segment(id));
        if let Some(seq) = since_seq {
            path.push_str(&format!("?sinceSeq={seq}"));
        }
        let resp: RunSnapshot = self.get_json(&path, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn update_bounds(&self, id: &str, req: &UpdateBoundsRequest) -> ClientResult<RunResponse> {
        let path = format!("/api/v1/meeting-runs/{}/bounds", encode_segment(id));
        let resp: RunResponse = self.send_json("PATCH", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn append_events(
        &self,
        id: &str,
        req: &AppendEventsRequest,
    ) -> ClientResult<AppendEventsResponse> {
        let path = format!("/api/v1/meeting-runs/{}/events", encode_segment(id));
        let resp: AppendEventsResponse = self.send_json("POST", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn upsert_note(
        &self,
        run_id: &str,
        note_id: &str,
        req: &UpsertNoteRequest,
    ) -> ClientResult<NoteResponse> {
        let path = format!(
            "/api/v1/meeting-runs/{}/notes/{}",
            encode_segment(run_id),
            encode_segment(note_id)
        );
        let resp: NoteResponse = self.send_json("PUT", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn upsert_roll_call(
        &self,
        run_id: &str,
        req: &UpsertRollCallRequest,
    ) -> ClientResult<RollCallResponse> {
        let path = format!("/api/v1/meeting-runs/{}/roll-call", encode_segment(run_id));
        let resp: RollCallResponse = self.send_json("PUT", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn update_ratings(
        &self,
        run_id: &str,
        req: &UpdateRatingsRequest,
    ) -> ClientResult<RatingsResponse> {
        let path = format!("/api/v1/meeting-runs/{}/ratings", encode_segment(run_id));
        let resp: RatingsResponse = self.send_json("PUT", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn finish_run(
        &self,
        run_id: &str,
        req: &FinishRunRequest,
    ) -> ClientResult<FinishRunResponse> {
        let path = format!("/api/v1/meeting-runs/{}/finish", encode_segment(run_id));
        let resp: FinishRunResponse = self.send_json("POST", &path, req, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn create_share_link(&self, run_id: &str) -> ClientResult<ShareLinkResponse> {
        let path = format!("/api/v1/meeting-runs/{}/share-link", encode_segment(run_id));
        let resp: ShareLinkResponse = self.post_empty(&path, AuthMode::Owner)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn create_run_realtime_grant(&self, run_id: &str) -> ClientResult<RealtimeGrantResponse> {
        let path = format!(
            "/api/v1/meeting-runs/{}/realtime-grant",
            encode_segment(run_id)
        );
        let resp: RealtimeGrantResponse = self.post_empty(&path, AuthMode::Owner)?;
        if let Some(server_time) = resp.server_time {
            self.record_server_time(server_time);
        }
        Ok(resp)
    }

    pub fn delete_run(&self, run_id: &str) -> ClientResult<()> {
        let path = format!("/api/v1/meeting-runs/{}", encode_segment(run_id));
        self.delete_empty(&path, AuthMode::Owner)
    }

    pub fn get_shared_run(&self, token: &str, since_seq: Option<i64>) -> ClientResult<RunSnapshot> {
        let mut path = format!("/api/v1/share/{}", encode_segment(token));
        if let Some(seq) = since_seq {
            path.push_str(&format!("?sinceSeq={seq}"));
        }
        let resp: RunSnapshot = self.get_json(&path, AuthMode::None)?;
        self.record_server_time(resp.server_time);
        Ok(resp)
    }

    pub fn create_shared_run_realtime_grant(
        &self,
        share_token: &str,
    ) -> ClientResult<RealtimeGrantResponse> {
        let path = format!(
            "/api/v1/share/{}/realtime-grant",
            encode_segment(share_token)
        );
        let resp: RealtimeGrantResponse = self.post_empty(&path, AuthMode::None)?;
        if let Some(server_time) = resp.server_time {
            self.record_server_time(server_time);
        }
        Ok(resp)
    }

    fn resolve_bearer(&self) -> ClientResult<Option<String>> {
        if let Some(provider) = &self.token_provider {
            match provider() {
                Ok(Some(token)) => return Ok(normalize_token(Some(token))),
                Ok(None) => return Ok(self.bearer_token.clone()),
                Err(err) => return Err(err),
            }
        }
        Ok(self.bearer_token.clone())
    }

    fn call_with_auth_retry<F>(
        &self,
        mode: AuthMode<'_>,
        mut send: F,
    ) -> ClientResult<ureq::http::Response<ureq::Body>>
    where
        F: FnMut(Option<&str>) -> ClientResult<ureq::http::Response<ureq::Body>>,
    {
        let uses_bearer = match mode {
            AuthMode::None => false,
            AuthMode::Owner => self.owner_token.is_none(),
            AuthMode::AccountWithOwnerLink(_) => true,
        };
        let initial_bearer = if uses_bearer {
            self.resolve_bearer()?
        } else {
            None
        };
        let resp = send(initial_bearer.as_deref())?;
        if resp.status().as_u16() == 401 && uses_bearer && self.token_provider.is_some() {
            let refreshed = self.resolve_bearer()?;
            if refreshed.is_some() && refreshed != initial_bearer {
                return send(refreshed.as_deref());
            }
        }
        Ok(resp)
    }

    fn apply_auth<B>(
        &self,
        mut req: ureq::RequestBuilder<B>,
        mode: AuthMode<'_>,
        bearer_override: Option<&str>,
    ) -> ClientResult<ureq::RequestBuilder<B>> {
        match mode {
            AuthMode::None => Ok(req),
            AuthMode::Owner => {
                if let Some(owner) = &self.owner_token {
                    req = req.header(OWNER_TOKEN_HEADER, owner);
                } else if let Some(bearer) = bearer_override {
                    req = req.header("Authorization", &format!("Bearer {bearer}"));
                }
                Ok(req)
            }
            AuthMode::AccountWithOwnerLink(owner_token) => {
                let bearer = bearer_override.ok_or_else(|| {
                    ClientError::Unauthorized("bearer token is required to claim owner link".into())
                })?;
                Ok(req
                    .header("Authorization", &format!("Bearer {bearer}"))
                    .header(OWNER_TOKEN_HEADER, owner_token.trim()))
            }
        }
    }

    fn get_json<T: DeserializeOwned>(&self, path: &str, mode: AuthMode<'_>) -> ClientResult<T> {
        let url = format!("{}{path}", self.base_url);
        let mut resp = self.call_with_auth_retry(mode, |bearer| {
            let req = self.apply_auth(self.agent.get(&url), mode, bearer)?;
            req.call().map_err(map_transport_error)
        })?;
        decode_json_response(&mut resp)
    }

    fn post_empty<T: DeserializeOwned>(&self, path: &str, mode: AuthMode<'_>) -> ClientResult<T> {
        let url = format!("{}{path}", self.base_url);
        let mut resp = self.call_with_auth_retry(mode, |bearer| {
            let req = self.apply_auth(self.agent.post(&url), mode, bearer)?;
            req.send_empty().map_err(map_transport_error)
        })?;
        decode_json_response(&mut resp)
    }

    fn delete_empty(&self, path: &str, mode: AuthMode<'_>) -> ClientResult<()> {
        let url = format!("{}{path}", self.base_url);
        let mut resp = self.call_with_auth_retry(mode, |bearer| {
            let req = self.apply_auth(self.agent.delete(&url), mode, bearer)?;
            req.call().map_err(map_transport_error)
        })?;
        let status = resp.status();
        if status.is_success() {
            return Ok(());
        }
        let bytes = read_body(&mut resp)?;
        Err(map_http_error(status, &bytes))
    }

    fn send_json<B: Serialize, T: DeserializeOwned>(
        &self,
        method: &str,
        path: &str,
        body: &B,
        mode: AuthMode<'_>,
    ) -> ClientResult<T> {
        let payload = serde_json::to_vec(body)
            .map_err(|e| ClientError::InvalidInput(format!("encode request JSON: {e}")))?;
        let url = format!("{}{path}", self.base_url);
        if !matches!(method, "POST" | "PUT" | "PATCH") {
            return Err(ClientError::InvalidInput(format!(
                "unsupported HTTP method {method}"
            )));
        }
        let mut resp = self.call_with_auth_retry(mode, |bearer| {
            let builder = match method {
                "POST" => self.agent.post(&url),
                "PUT" => self.agent.put(&url),
                "PATCH" => self.agent.patch(&url),
                _ => unreachable!(),
            };
            let req = self
                .apply_auth(builder, mode, bearer)?
                .header("Content-Type", "application/json");
            req.send(payload.as_slice()).map_err(map_transport_error)
        })?;
        decode_json_response(&mut resp)
    }
}

pub(crate) fn normalize_token(raw: Option<String>) -> Option<String> {
    raw.map(|t| t.trim().to_owned()).filter(|t| !t.is_empty())
}

pub(crate) fn read_body(resp: &mut ureq::http::Response<ureq::Body>) -> ClientResult<Vec<u8>> {
    resp.body_mut()
        .with_config()
        .limit(MAX_RESPONSE_BYTES)
        .read_to_vec()
        .map_err(map_transport_error)
}

fn decode_json_response<T: DeserializeOwned>(
    resp: &mut ureq::http::Response<ureq::Body>,
) -> ClientResult<T> {
    let status = resp.status();
    let bytes = read_body(resp)?;
    if !status.is_success() {
        return Err(map_http_error(status, &bytes));
    }
    serde_json::from_slice(&bytes).map_err(|e| ClientError::Http {
        status: status.as_u16(),
        code: "invalid_response".into(),
        message: format!("failed to parse JSON response: {e}"),
    })
}

pub(crate) fn map_transport_error(err: ureq::Error) -> ClientError {
    ClientError::Network(err.to_string())
}

/// Authoritative row carried by a `409` for a meeting type, note, or roll-call save.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ConflictRow {
    #[serde(rename = "type")]
    meeting_type: Option<Box<MeetingType>>,
    note: Option<Box<RunNote>>,
    roll_call: Option<Box<RunRollCall>>,
}

fn conflict_error(body: &[u8], message: String) -> ClientError {
    match serde_json::from_slice::<ConflictRow>(body) {
        Ok(ConflictRow {
            note: Some(note), ..
        }) => ClientError::NoteConflict(note),
        Ok(ConflictRow {
            roll_call: Some(roll_call),
            ..
        }) => ClientError::RollCallConflict(roll_call),
        Ok(ConflictRow {
            meeting_type: Some(current),
            ..
        }) => ClientError::MeetingTypeConflict { message, current },
        _ => ClientError::Conflict(message),
    }
}

/// Maps an error answer. Only Done When's own problem JSON becomes `NotFound`, `Conflict`,
/// `NoteConflict`, `RollCallConflict`, `MeetingTypeConflict` or `RunFinished`: the same status
/// from a proxy or sign-in portal says nothing about the data.
fn map_http_error(status: StatusCode, body: &[u8]) -> ClientError {
    let problem = serde_json::from_slice::<ErrorResponse>(body)
        .ok()
        .filter(|problem| !problem.error.is_empty() && !problem.message.is_empty());
    let Some(ErrorResponse {
        error: code,
        message,
    }) = problem
    else {
        let text = String::from_utf8_lossy(body);
        let message = match text.trim() {
            "" => status.canonical_reason().unwrap_or("error"),
            trimmed => trimmed,
        }
        .to_owned();
        return match status.as_u16() {
            401 => ClientError::Unauthorized(message),
            status => ClientError::Http {
                status,
                code: UNKNOWN_ANSWER_CODE.to_owned(),
                message,
            },
        };
    };
    match status.as_u16() {
        401 => ClientError::Unauthorized(message),
        404 => ClientError::NotFound(message),
        409 if code == "run_finished" => ClientError::RunFinished(message),
        409 => conflict_error(body, message),
        status => ClientError::Http {
            status,
            code,
            message,
        },
    }
}

pub(crate) fn encode_segment(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    for byte in raw.bytes() {
        let is_unreserved =
            byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.' | b'~');
        if is_unreserved {
            out.push(char::from(byte));
        } else {
            out.push('%');
            out.push(hex_upper(byte >> 4));
            out.push(hex_upper(byte & 0x0f));
        }
    }
    out
}

fn hex_upper(nibble: u8) -> char {
    match nibble {
        0..=9 => char::from(b'0' + nibble),
        10..=15 => char::from(b'A' + (nibble - 10)),
        _ => '0',
    }
}
