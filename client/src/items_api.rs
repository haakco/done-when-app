//! HTTP client for Done When's own Go server `/api/v1/app/*` routes.
//!
//! Authenticates with `Authorization: Bearer <linkToken>` for link-scoped calls and
//! `X-Custd-User-Token` for signed-in user identity (no `X-Custd-Site-Key` header).

use std::fmt;
use std::time::Duration;

use custd_sdk::{
    AppForecastStory, AppItemCreate, AppItemCreated, AppItemList, AppLinkCollectionEntry,
    AppMeasurementProjectCreate, AppModelRun, AppModelRunRequest, AppReadOptions, Conditional,
    MeasurementForecastRun, MeasurementForecastRunRequest, MeasurementObservationBulk,
    MeasurementObservationImport, ProjectComplete, ProjectEstimate, ProjectEstimateCreate,
};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use ureq::http::StatusCode;

use crate::api::{
    DEFAULT_TIMEOUT, encode_segment, map_transport_error, normalize_token, read_body,
};
use crate::error::{ClientError, ClientResult};

/// Item kind string for Done When plan items.
pub const APP_ITEM_KIND_PLAN: &str = "plan";

/// A new counter. The start value decides which way it counts, so it travels with the creation.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CounterCreate {
    pub kind: String,
    pub measurement_project: CounterProjectCreate,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CounterProjectCreate {
    #[serde(flatten)]
    pub project: AppMeasurementProjectCreate,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub start_value: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub started_at: Option<String>,
}

/// Summary fields of a Done When plan returned on `/api/v1/app/item`.
#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AppPlanSummary {
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub revision: i64,
    #[serde(default)]
    pub deadline: Option<String>,
}

/// Item read payload returned by Done When's `/api/v1/app/item` routes, extending
/// `custd_sdk::AppItemRead` with Done When's own `plan` summary.
#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AppItemRead {
    #[serde(flatten)]
    pub base: custd_sdk::AppItemRead,
    #[serde(default)]
    pub plan: Option<AppPlanSummary>,
}

impl std::ops::Deref for AppItemRead {
    type Target = custd_sdk::AppItemRead;

    fn deref(&self) -> &Self::Target {
        &self.base
    }
}

/// Forecast returned by Done When's `/api/v1/app/item/plan/forecast` route.
#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AppPlanForecast {
    pub revision: i64,
    pub as_of: String,
    pub horizon: String,
    pub model: String,
    pub required_parts: u32,
    pub completed_parts: u32,
    pub missing_parts: Vec<String>,
    pub median: Option<String>,
    pub lower: Option<String>,
    pub upper: Option<String>,
    pub deadline_probability: Option<f64>,
    pub horizon_miss_fraction: Option<f64>,
}

/// HTTP header carrying the signed-in user's access token beside (or instead of) a link token.
pub const USER_TOKEN_HEADER: &str = "X-Custd-User-Token";

const ITEMS_PATH: &str = "/api/v1/app/items";
const ITEM_PATH: &str = "/api/v1/app/item";
const FORECAST_PATH: &str = "/api/v1/app/forecast";
const MODEL_RUNS_PATH: &str = "/api/v1/app/models";
const NO_BODY: Option<&()> = None;

/// Client for Done When's own `/api/v1/app/*` item, forecast, plan, and model endpoints.
#[derive(Clone)]
pub struct DoneWhenItemsClient {
    base_url: String,
    user_token: Option<String>,
    agent: ureq::Agent,
}

impl fmt::Debug for DoneWhenItemsClient {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("DoneWhenItemsClient")
            .field("base_url", &self.base_url)
            .field("has_user_token", &self.user_token.is_some())
            .finish()
    }
}

/// One item as Done When's `/api/v1/app/*` routes reach it: through a link token, or as the
/// signed-in owner via `?item=<uuid>`.
#[derive(Clone)]
pub struct DoneWhenItemLink<'a> {
    client: &'a DoneWhenItemsClient,
    access: ItemAccess,
}

impl fmt::Debug for DoneWhenItemLink<'_> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let mut debug = f.debug_struct("DoneWhenItemLink");
        match &self.access {
            ItemAccess::Link(_) => debug.field("token", &"<redacted>"),
            ItemAccess::Owned(item_uuid) => debug.field("item", item_uuid),
        };
        debug.finish()
    }
}

#[derive(Clone)]
enum ItemAccess {
    Link(String),
    Owned(String),
}

#[derive(Serialize)]
struct AddEntryBody<'a> {
    token: &'a str,
}

#[derive(Debug, Deserialize)]
struct ProblemBody {
    #[serde(default)]
    code: String,
    #[serde(default)]
    title: String,
    #[serde(default)]
    detail: String,
}

impl DoneWhenItemsClient {
    pub fn new(base_url: impl Into<String>) -> Self {
        Self::with_timeout(base_url, DEFAULT_TIMEOUT)
    }

    pub fn with_timeout(base_url: impl Into<String>, timeout: Duration) -> Self {
        let config = ureq::Agent::config_builder()
            .http_status_as_error(false)
            .max_redirects(0)
            .timeout_global(Some(timeout))
            .user_agent(custd_sdk::SDK_IDENTITY)
            .build();
        Self {
            base_url: base_url.into().trim().trim_end_matches('/').to_owned(),
            user_token: None,
            agent: ureq::Agent::new_with_config(config),
        }
    }

    /// Sends the signed-in user's access token (`X-Custd-User-Token`) on every call.
    #[must_use]
    pub fn with_user_token(mut self, token: impl Into<String>) -> Self {
        self.user_token = normalize_token(Some(token.into()));
        self
    }

    pub fn base_url(&self) -> &str {
        &self.base_url
    }

    /// Creates an item with its owner and share links.
    pub fn create_item(&self, request: &AppItemCreate) -> ClientResult<AppItemCreated> {
        let mut resp = self.send("POST", ITEMS_PATH, None, Some(request), None)?;
        decode_json(&mut resp)
    }

    /// Creates a counter with its owner and share links.
    pub fn create_counter(&self, request: &CounterCreate) -> ClientResult<AppItemCreated> {
        let mut resp = self.send("POST", ITEMS_PATH, None, Some(request), None)?;
        decode_json(&mut resp)
    }

    /// Lists the live items owned by the signed-in user.
    pub fn list_my_items(&self) -> ClientResult<AppItemList> {
        let mut resp = self.send("GET", ITEMS_PATH, None, NO_BODY, None)?;
        decode_json(&mut resp)
    }

    /// Accesses an item using its owner or share link token.
    pub fn link(&self, token: impl Into<String>) -> DoneWhenItemLink<'_> {
        DoneWhenItemLink {
            client: self,
            access: ItemAccess::Link(token.into()),
        }
    }

    /// Accesses an item owned by the signed-in user via `?item=<uuid>`.
    pub fn owned_item(&self, item_uuid: impl Into<String>) -> DoneWhenItemLink<'_> {
        DoneWhenItemLink {
            client: self,
            access: ItemAccess::Owned(item_uuid.into()),
        }
    }

    fn send<B: Serialize>(
        &self,
        method: &str,
        path: &str,
        link_token: Option<&str>,
        body: Option<&B>,
        if_none_match: Option<&str>,
    ) -> ClientResult<ureq::http::Response<ureq::Body>> {
        let url = format!("{}{path}", self.base_url);
        let apply = |mut req: ureq::RequestBuilder<ureq::typestate::WithoutBody>| {
            if let Some(token) = link_token.map(str::trim).filter(|t| !t.is_empty()) {
                req = req.header("Authorization", &format!("Bearer {token}"));
            }
            if let Some(user_token) = &self.user_token {
                req = req.header(USER_TOKEN_HEADER, user_token);
            }
            if let Some(etag) = if_none_match {
                req = req.header("If-None-Match", etag);
            }
            req
        };
        let apply_body = |mut req: ureq::RequestBuilder<ureq::typestate::WithBody>| {
            if let Some(token) = link_token.map(str::trim).filter(|t| !t.is_empty()) {
                req = req.header("Authorization", &format!("Bearer {token}"));
            }
            if let Some(user_token) = &self.user_token {
                req = req.header(USER_TOKEN_HEADER, user_token);
            }
            if let Some(etag) = if_none_match {
                req = req.header("If-None-Match", etag);
            }
            req
        };
        let resp = match (method, body) {
            ("GET", None) => apply(self.agent.get(&url))
                .call()
                .map_err(map_transport_error)?,
            ("DELETE", None) => apply(self.agent.delete(&url))
                .call()
                .map_err(map_transport_error)?,
            ("POST", None) => apply_body(self.agent.post(&url))
                .send_empty()
                .map_err(map_transport_error)?,
            ("POST", Some(payload)) => {
                let bytes = encode_json(payload)?;
                apply_body(self.agent.post(&url))
                    .header("Content-Type", "application/json")
                    .send(bytes.as_slice())
                    .map_err(map_transport_error)?
            }
            ("PATCH", Some(payload)) => {
                let bytes = encode_json(payload)?;
                apply_body(self.agent.patch(&url))
                    .header("Content-Type", "application/json")
                    .send(bytes.as_slice())
                    .map_err(map_transport_error)?
            }
            (other, _) => {
                return Err(ClientError::InvalidInput(format!(
                    "unsupported HTTP method {other}"
                )));
            }
        };
        Ok(resp)
    }
}

impl DoneWhenItemLink<'_> {
    pub fn read(&self, options: &AppReadOptions) -> ClientResult<Conditional<AppItemRead>> {
        self.read_conditional(ITEM_PATH, options)
    }

    pub fn claim(&self) -> ClientResult<AppItemRead> {
        self.write("POST", "/claim", NO_BODY)
    }

    /// Permanently deletes this item (any item kind) via `DELETE /api/v1/app/item`.
    pub fn delete(&self) -> ClientResult<()> {
        let path = self.target(ITEM_PATH, None);
        let mut resp = self
            .client
            .send("DELETE", &path, self.token(), NO_BODY, None)?;
        let status = resp.status();
        if status.is_success() {
            return Ok(());
        }
        let bytes = read_body(&mut resp)?;
        Err(map_problem_error(status, &bytes))
    }

    pub fn plan_forecast(&self) -> ClientResult<AppPlanForecast> {
        let path = self.target(&format!("{ITEM_PATH}/plan/forecast"), None);
        let mut resp = self
            .client
            .send("GET", &path, self.token(), NO_BODY, None)?;
        decode_json(&mut resp)
    }

    pub fn add_measurements(
        &self,
        request: &MeasurementObservationBulk,
    ) -> ClientResult<MeasurementObservationImport> {
        let import: MeasurementObservationImport =
            self.write("POST", "/measurements", Some(request))?;
        validate_import(import, request.rows.len())
    }

    pub fn create_estimate(
        &self,
        request: &ProjectEstimateCreate,
    ) -> ClientResult<ProjectEstimate> {
        self.write("POST", "/estimates", Some(request))
    }

    pub fn complete(&self, request: &ProjectComplete) -> ClientResult<AppItemRead> {
        self.write("POST", "/complete", Some(request))
    }

    pub fn add_entry(&self, token: &str) -> ClientResult<AppLinkCollectionEntry> {
        self.write("POST", "/entries", Some(&AddEntryBody { token }))
    }

    pub fn remove_entry(&self, entry_uuid: &str) -> ClientResult<()> {
        let path = self.target(
            &format!("{ITEM_PATH}/entries/{}", encode_segment(entry_uuid)),
            None,
        );
        let mut resp = self
            .client
            .send("DELETE", &path, self.token(), NO_BODY, None)?;
        let status = resp.status();
        if status.is_success() {
            return Ok(());
        }
        let bytes = read_body(&mut resp)?;
        Err(map_problem_error(status, &bytes))
    }

    pub fn run_forecast(
        &self,
        request: &MeasurementForecastRunRequest,
    ) -> ClientResult<MeasurementForecastRun> {
        let path = self.target(&format!("{FORECAST_PATH}/runs"), None);
        let mut resp = self
            .client
            .send("POST", &path, self.token(), Some(request), None)?;
        decode_json(&mut resp)
    }

    pub fn forecast_story(
        &self,
        options: &AppReadOptions,
    ) -> ClientResult<Conditional<AppForecastStory>> {
        self.read_conditional(&format!("{FORECAST_PATH}/story"), options)
    }

    /// The latest forecast, or `None` when the item has none yet.
    pub fn latest_forecast(
        &self,
        options: &AppReadOptions,
    ) -> ClientResult<Option<Conditional<MeasurementForecastRun>>> {
        self.read_latest(&format!("{FORECAST_PATH}/latest"), options)
    }

    pub fn run_model(&self, request: &AppModelRunRequest) -> ClientResult<AppModelRun> {
        let path = self.target(&format!("{MODEL_RUNS_PATH}/runs"), None);
        let mut resp = self
            .client
            .send("POST", &path, self.token(), Some(request), None)?;
        decode_json(&mut resp)
    }

    /// The latest model run, or `None` when the model has not been run yet.
    pub fn latest_model_run(
        &self,
        options: &AppReadOptions,
    ) -> ClientResult<Option<Conditional<AppModelRun>>> {
        self.read_latest(&format!("{MODEL_RUNS_PATH}/latest"), options)
    }

    fn write<B: Serialize, T: DeserializeOwned>(
        &self,
        method: &str,
        suffix: &str,
        body: Option<&B>,
    ) -> ClientResult<T> {
        let path = self.target(&format!("{ITEM_PATH}{suffix}"), None);
        let mut resp = self.client.send(method, &path, self.token(), body, None)?;
        decode_json(&mut resp)
    }

    fn token(&self) -> Option<&str> {
        match &self.access {
            ItemAccess::Link(token) => Some(token),
            ItemAccess::Owned(_) => None,
        }
    }

    fn target(&self, path: &str, item: Option<&str>) -> String {
        let owned = match &self.access {
            ItemAccess::Owned(item_uuid) => Some(item_uuid.as_str()),
            ItemAccess::Link(_) => None,
        };
        match item.or(owned) {
            Some(item) => format!("{path}?item={}", encode_segment(item)),
            None => path.to_owned(),
        }
    }

    fn read_conditional<T: DeserializeOwned>(
        &self,
        path: &str,
        options: &AppReadOptions,
    ) -> ClientResult<Conditional<T>> {
        self.read_latest(path, options)?.ok_or_else(|| {
            ClientError::InvalidInput(format!("the server sent no content for {path}"))
        })
    }

    /// Like [`Self::read_conditional`], with `204 No Content` meaning "none yet".
    fn read_latest<T: DeserializeOwned>(
        &self,
        path: &str,
        options: &AppReadOptions,
    ) -> ClientResult<Option<Conditional<T>>> {
        let path = self.target(path, options.item.as_deref());
        let mut resp = self.client.send(
            "GET",
            &path,
            self.token(),
            NO_BODY,
            options.if_none_match.as_deref(),
        )?;
        if resp.status() == StatusCode::NOT_MODIFIED {
            return Ok(Some(Conditional::NotModified));
        }
        if resp.status() == StatusCode::NO_CONTENT {
            return Ok(None);
        }
        let etag = resp
            .headers()
            .get("etag")
            .and_then(|v| v.to_str().ok())
            .map(str::to_owned);
        Ok(Some(Conditional::Modified {
            etag,
            value: decode_json(&mut resp)?,
        }))
    }
}

fn encode_json<B: Serialize>(body: &B) -> ClientResult<Vec<u8>> {
    serde_json::to_vec(body)
        .map_err(|e| ClientError::InvalidInput(format!("encode request JSON: {e}")))
}

fn decode_json<T: DeserializeOwned>(
    resp: &mut ureq::http::Response<ureq::Body>,
) -> ClientResult<T> {
    let status = resp.status();
    let bytes = read_body(resp)?;
    if !status.is_success() {
        return Err(map_problem_error(status, &bytes));
    }
    serde_json::from_slice(&bytes).map_err(|e| ClientError::Http {
        status: status.as_u16(),
        code: "invalid_response".into(),
        message: format!("failed to parse JSON response: {e}"),
    })
}

fn map_problem_error(status: StatusCode, body: &[u8]) -> ClientError {
    let parsed = serde_json::from_slice::<ProblemBody>(body).ok();
    let code = parsed
        .as_ref()
        .map(|p| p.code.trim())
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        .unwrap_or_else(|| format!("http_{}", status.as_u16()));
    let message = match parsed {
        Some(p) if !p.title.trim().is_empty() && !p.detail.trim().is_empty() => {
            format!("{}: {}", p.title.trim(), p.detail.trim())
        }
        Some(p) if !p.detail.trim().is_empty() => p.detail.trim().to_owned(),
        Some(p) if !p.title.trim().is_empty() => p.title.trim().to_owned(),
        _ => {
            let text = String::from_utf8_lossy(body);
            let trimmed = text.trim();
            if trimmed.is_empty() {
                status.canonical_reason().unwrap_or("error").to_owned()
            } else {
                trimmed.to_owned()
            }
        }
    };
    ClientError::Http {
        status: status.as_u16(),
        code,
        message,
    }
}

fn validate_import(
    import: MeasurementObservationImport,
    submitted_rows: usize,
) -> ClientResult<MeasurementObservationImport> {
    if import.results.len() != submitted_rows {
        return Err(ClientError::Http {
            status: 200,
            code: "invalid_response".into(),
            message: format!(
                "measurement result count {} does not match submitted row count {submitted_rows}",
                import.results.len()
            ),
        });
    }
    let missing = import
        .results
        .iter()
        .position(|r| r.success && r.observation_uuid.as_deref().unwrap_or("").is_empty());
    if let Some(index) = missing {
        return Err(ClientError::Http {
            status: 200,
            code: "invalid_response".into(),
            message: format!("measurement result {index} missing observationUuid"),
        });
    }
    Ok(import)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn maps_problem_json_and_preserves_code_and_status() {
        let body = br#"{"status":409,"code":"app_item_claimed","title":"Already claimed","detail":"owned by another account"}"#;
        let err = map_problem_error(StatusCode::CONFLICT, body);
        assert_eq!(err.http_status(), Some(409));
        assert_eq!(err.problem_code(), Some("app_item_claimed"));
        assert!(
            err.to_string()
                .contains("Already claimed: owned by another account")
        );
    }

    #[test]
    fn validate_import_rejects_count_mismatch_and_missing_uuid() {
        let empty = MeasurementObservationImport {
            import_id: "imp-1".into(),
            accepted: 0,
            rejected: 0,
            completed_target_uuid: None,
            results: vec![],
        };
        assert!(validate_import(empty, 1).is_err());

        let missing_uuid: MeasurementObservationImport = serde_json::from_str(
            r#"{"importId":"imp-1","accepted":1,"rejected":0,"results":[{"rowIndex":0,"success":true,"status":201}]}"#,
        )
        .expect("valid JSON");
        assert!(validate_import(missing_uuid, 1).is_err());
    }
}
