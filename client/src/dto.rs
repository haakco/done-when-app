//! CamelCase JSON DTOs matching `server/internal/api/dto.go` and `server/internal/model/model.go`.

use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

/// Standard JSON error envelope returned by the server.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ErrorResponse {
    #[serde(default)]
    pub error: String,
    #[serde(default)]
    pub message: String,
}

/// Health and readiness response payload.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct StatusResponse {
    pub status: String,
    pub server_time: DateTime<Utc>,
}

/// Response from `POST /api/v1/owner-links`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct OwnerLinkResponse {
    pub owner_token: String,
    pub server_time: DateTime<Utc>,
}

/// Summary of records transferred from an owner link to an authenticated account.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ClaimResult {
    pub moved_types: i64,
    pub skipped_conflict_types: i64,
    pub moved_runs: i64,
    pub updated_session_state: bool,
}

/// Response from `POST /api/v1/owner-links/claim`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ClaimOwnerLinkResponse {
    pub result: ClaimResult,
    pub server_time: DateTime<Utc>,
}

/// Reusable meeting agenda template owned by an account or owner link.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingType {
    pub id: String,
    pub title: String,
    pub yaml_content: String,
    pub content_hash: String,
    pub version: i64,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub deleted_at: Option<DateTime<Utc>>,
}

/// Meeting type summary without YAML content.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTypeSummary {
    pub id: String,
    pub title: String,
    pub content_hash: String,
    pub version: i64,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

/// Response from `GET /api/v1/meeting-types`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTypeListResponse {
    #[serde(default)]
    pub types: Vec<MeetingTypeSummary>,
    pub server_time: DateTime<Utc>,
}

/// Response from `GET` / `PUT /api/v1/meeting-types/{id}`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTypeResponse {
    #[serde(rename = "type")]
    pub meeting_type: MeetingType,
    pub server_time: DateTime<Utc>,
}

/// Request body for `PUT /api/v1/meeting-types/{id}`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SaveMeetingTypeRequest {
    pub title: String,
    pub yaml_content: String,
    /// Server version this content was edited from; `0` means the type must not exist yet. The
    /// server answers 409 with its current copy on a mismatch.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_version: Option<i64>,
}

/// One entry in `POST /api/v1/meeting-types/import`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportMeetingTypeItem {
    pub id: String,
    pub title: String,
    pub yaml_content: String,
}

/// Request body for `POST /api/v1/meeting-types/import`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportMeetingTypesRequest {
    pub items: Vec<ImportMeetingTypeItem>,
}

/// Response from `POST /api/v1/meeting-types/import`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ImportMeetingTypesResponse {
    #[serde(default)]
    pub types: Vec<MeetingType>,
    pub server_time: DateTime<Utc>,
}

/// Client-computed elapsed seconds recorded when finishing a run.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FinishSummary {
    pub actual_duration_seconds: i64,
    #[serde(default)]
    pub section_elapsed_seconds: BTreeMap<String, i64>,
    #[serde(default)]
    pub leaf_elapsed_seconds: BTreeMap<String, i64>,
}

/// One execution of a resolved meeting template.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingRun {
    pub id: String,
    pub template_id: String,
    pub template_hash: String,
    pub resolved_template_yaml: String,
    pub started_at: DateTime<Utc>,
    pub duration_minutes: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub active_path: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    pub change_seq: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub finish_summary: Option<FinishSummary>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

/// One append-only timing event in a meeting run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TimingEvent {
    pub id: String,
    pub run_id: String,
    pub seq: i64,
    pub path: String,
    pub event_type: String,
    pub timestamp: DateTime<Utc>,
    pub created_at: DateTime<Utc>,
}

/// Item, meeting, or spin-off note with revision concurrency control.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunNote {
    pub id: String,
    pub run_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<String>,
    pub kind: String,
    pub body: String,
    pub revision: i64,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

/// Attendance adjustments for a meeting run.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RollCallData {
    #[serde(default)]
    pub original: Vec<String>,
    #[serde(default)]
    pub present: Vec<String>,
    #[serde(default)]
    pub additional: Vec<String>,
}

/// Revisioned roll call state for a meeting run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunRollCall {
    pub run_id: String,
    pub data: RollCallData,
    pub revision: i64,
    pub updated_at: DateTime<Utc>,
}

/// Persisted 1..10 score for a participant on a rating path.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunRating {
    pub run_id: String,
    pub path: String,
    pub participant: String,
    pub score: i32,
    pub updated_at: DateTime<Utc>,
}

/// Rating mutation (`score: None` clears an existing score).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RatingUpdate {
    pub path: String,
    pub participant: String,
    pub score: Option<i32>,
}

/// Request body for `POST /api/v1/meeting-runs`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CreateRunRequest {
    pub id: String,
    pub template_id: String,
    pub template_hash: String,
    pub resolved_template_yaml: String,
    pub started_at: DateTime<Utc>,
    pub duration_minutes: i32,
    pub initial_event_id: String,
    pub initial_path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub initial_timestamp: Option<DateTime<Utc>>,
}

/// Response from `POST /api/v1/meeting-runs`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CreateRunResponse {
    pub run: MeetingRun,
    #[serde(default)]
    pub events: Vec<TimingEvent>,
    pub server_time: DateTime<Utc>,
}

/// Request body for `PATCH /api/v1/meeting-runs/{id}/bounds`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UpdateBoundsRequest {
    pub started_at: DateTime<Utc>,
    pub duration_minutes: i32,
}

/// Response from `PATCH /api/v1/meeting-runs/{id}/bounds`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunResponse {
    pub run: MeetingRun,
    pub server_time: DateTime<Utc>,
}

/// One timing event in `POST /api/v1/meeting-runs/{id}/events`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AppendEventItem {
    pub id: String,
    pub path: String,
    pub event_type: String,
    pub timestamp: DateTime<Utc>,
}

/// Request body for `POST /api/v1/meeting-runs/{id}/events`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AppendEventsRequest {
    pub events: Vec<AppendEventItem>,
}

/// Response from `POST /api/v1/meeting-runs/{id}/events`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AppendEventsResponse {
    #[serde(default)]
    pub events: Vec<TimingEvent>,
    pub change_seq: i64,
    pub server_time: DateTime<Utc>,
}

/// Request body for `PUT /api/v1/meeting-runs/{id}/notes/{noteId}`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UpsertNoteRequest {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<String>,
    pub kind: String,
    pub body: String,
    /// Revision last received from the server (`0` when the server has none yet).
    pub base_revision: i64,
}

/// Response from `PUT /api/v1/meeting-runs/{id}/notes/{noteId}`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct NoteResponse {
    pub note: RunNote,
    pub change_seq: i64,
    pub server_time: DateTime<Utc>,
}

/// Request body for `PUT /api/v1/meeting-runs/{id}/roll-call`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UpsertRollCallRequest {
    pub data: RollCallData,
    /// Revision last received from the server (`0` when the server has none yet).
    pub base_revision: i64,
}

/// Response from `PUT /api/v1/meeting-runs/{id}/roll-call`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RollCallResponse {
    pub roll_call: RunRollCall,
    pub change_seq: i64,
    pub server_time: DateTime<Utc>,
}

/// Request body for `PUT /api/v1/meeting-runs/{id}/ratings`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UpdateRatingsRequest {
    pub ratings: Vec<RatingUpdate>,
}

/// Response from `PUT /api/v1/meeting-runs/{id}/ratings`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RatingsResponse {
    #[serde(default)]
    pub ratings: Vec<RunRating>,
    pub change_seq: i64,
    pub server_time: DateTime<Utc>,
}

/// Request body for `POST /api/v1/meeting-runs/{id}/finish`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FinishRunRequest {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    pub summary: FinishSummary,
}

/// Response from `POST /api/v1/meeting-runs/{id}/finish`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FinishRunResponse {
    pub run: MeetingRun,
    pub did_complete: bool,
    pub server_time: DateTime<Utc>,
}

/// Response from `POST /api/v1/meeting-runs/{id}/share-link`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ShareLinkResponse {
    pub run_id: String,
    pub share_token: String,
    pub server_time: DateTime<Utc>,
}

/// Response from `POST /api/v1/meeting-runs/{id}/realtime-grant` and
/// `POST /api/v1/share/{token}/realtime-grant`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RealtimeGrantResponse {
    #[serde(default)]
    pub channel: String,
    pub token: String,
    pub expires_at: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub server_time: Option<DateTime<Utc>>,
}

impl From<RealtimeGrantResponse> for custd_sdk::AppRealtimeGrant {
    fn from(grant: RealtimeGrantResponse) -> Self {
        Self {
            token: grant.token,
            expires_at: grant.expires_at,
        }
    }
}

/// Full readable projection of a meeting run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunSnapshot {
    pub run: MeetingRun,
    #[serde(default)]
    pub events: Vec<TimingEvent>,
    #[serde(default)]
    pub notes: Vec<RunNote>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub roll_call: Option<RunRollCall>,
    #[serde(default)]
    pub ratings: Vec<RunRating>,
    pub server_time: DateTime<Utc>,
}

/// Summary of a meeting run inside `LibraryView`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunSummary {
    pub id: String,
    pub template_id: String,
    pub template_hash: String,
    pub started_at: DateTime<Utc>,
    pub duration_minutes: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    pub change_seq: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub finish_summary: Option<FinishSummary>,
}

/// Aggregate run counts and section averages for one meeting type.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LibraryTypeSummary {
    pub id: String,
    pub title: String,
    pub version: i64,
    pub content_hash: String,
    pub deleted: bool,
    pub run_count: i64,
    pub unfinished_count: i64,
    pub completed_count: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub average_actual_duration_seconds: Option<f64>,
    #[serde(default)]
    pub average_section_elapsed_seconds: BTreeMap<String, f64>,
}

/// Library overview grouping runs into Current / Unfinished / Completed and per-type averages.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LibraryView {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub latest_run_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub current: Option<RunSummary>,
    #[serde(default)]
    pub unfinished: Vec<RunSummary>,
    #[serde(default)]
    pub completed: Vec<RunSummary>,
    #[serde(default)]
    pub types: Vec<LibraryTypeSummary>,
    /// Page size the server applied to each list; absent when it does not say.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limit: Option<usize>,
    pub server_time: DateTime<Utc>,
}

impl LibraryView {
    /// Whether `types` is the whole list rather than one page of it.
    pub fn lists_every_type(&self) -> bool {
        self.limit.is_some_and(|limit| self.types.len() < limit)
    }

    /// Whether the run lists are complete rather than one page of them.
    pub fn lists_every_run(&self) -> bool {
        self.limit
            .is_some_and(|limit| self.unfinished.len() < limit && self.completed.len() < limit)
    }
}
