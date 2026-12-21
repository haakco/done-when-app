//! Typed DTOs for meeting runs, timing events, notes, roll call, and ratings.

use std::collections::HashSet;

use chrono::{DateTime, Duration, SecondsFormat, Utc};
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Lifecycle event recorded for a meeting agenda leaf.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum TimingEventType {
    Activated,
    Deactivated,
    Completed,
    Uncompleted,
}

/// Immutable timing event in a run's append-only log.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TimingEvent {
    pub id: String,
    pub run_id: String,
    pub path: String,
    pub event_type: TimingEventType,
    pub timestamp: DateTime<Utc>,
}

/// Classification of a note captured during a meeting run.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum NoteKind {
    #[serde(rename = "item")]
    Item,
    #[serde(rename = "meeting")]
    Meeting,
    #[serde(rename = "spin-off")]
    SpinOff,
}

/// Note attached to an item, section, meeting, or recorded as a spin-off.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RunNote {
    pub id: String,
    pub run_id: String,
    #[serde(default)]
    pub path: Option<String>,
    pub kind: NoteKind,
    pub body: String,
}

/// Saved attendance override for a single run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RollCall {
    pub original: Vec<String>,
    pub present: Vec<String>,
    #[serde(default)]
    pub additional: Vec<String>,
}

/// A participant's rating for a rating leaf (`None` clears an existing score).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Rating {
    pub path: String,
    pub participant: String,
    #[serde(default)]
    pub score: Option<i64>,
}

/// Validation failure for a session rating score.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Error)]
#[error("rating score {score} must be between 1 and 10")]
pub struct RatingError {
    pub score: i64,
}

/// Validate a rating score: `None` clears the score; `Some(v)` must be in `1..=10`.
pub fn validate_rating(score: Option<i64>) -> Result<(), RatingError> {
    match score {
        None => Ok(()),
        Some(1..=10) => Ok(()),
        Some(other) => Err(RatingError { score: other }),
    }
}

/// Metadata summary of a meeting run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingRunSummary {
    pub id: String,
    pub template_id: String,
    pub template_hash: String,
    pub started_at: DateTime<Utc>,
    pub duration_minutes: u32,
    #[serde(default)]
    pub active_path: Option<String>,
    #[serde(default)]
    pub completed_at: Option<DateTime<Utc>>,
}

impl MeetingRunSummary {
    /// Scheduled end timestamp derived from `started_at + duration_minutes`.
    pub fn ends_at(&self) -> DateTime<Utc> {
        self.started_at + Duration::minutes(i64::from(self.duration_minutes))
    }
}

/// Format a UTC timestamp as `YYYY-MM-DDTHH:MM:SS.SSSZ`.
pub fn format_iso_millis(dt: DateTime<Utc>) -> String {
    dt.to_rfc3339_opts(SecondsFormat::Millis, true)
}

/// Compact UTC timestamp (`YYYYMMDDTHHMMSS`) used in archive filenames.
pub fn compact_utc_stamp(dt: DateTime<Utc>) -> String {
    dt.format("%Y%m%dT%H%M%S").to_string()
}

/// Most recent activation timestamp for `path`, if any.
pub fn get_last_activated(events: &[TimingEvent], path: &str) -> Option<DateTime<Utc>> {
    events
        .iter()
        .rev()
        .find(|ev| ev.path == path && ev.event_type == TimingEventType::Activated)
        .map(|ev| ev.timestamp)
}

/// Whether the most recent event for `path` is `Activated`.
pub fn is_currently_active(events: &[TimingEvent], path: &str) -> bool {
    events
        .iter()
        .rev()
        .find(|ev| ev.path == path)
        .is_some_and(|ev| ev.event_type == TimingEventType::Activated)
}

/// Set of leaf paths whose latest completion state is completed.
pub fn get_completed_paths(events: &[TimingEvent]) -> HashSet<String> {
    let mut completed = HashSet::new();
    for event in events {
        match event.event_type {
            TimingEventType::Completed => {
                completed.insert(event.path.clone());
            }
            TimingEventType::Uncompleted => {
                completed.remove(&event.path);
            }
            TimingEventType::Activated | TimingEventType::Deactivated => {}
        }
    }
    completed
}
