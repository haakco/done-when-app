//! Single-owner timeline replay, water-fill pacing, banked/borrowed time,
//! and pace status classification.

use std::collections::{BTreeMap, HashMap, HashSet};

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::run::{TimingEvent, TimingEventType};
use crate::template::{MeetingSection, MeetingTemplate};

/// Milliseconds represented as `f64`, matching `MeetingHUDCore.Millis`.
pub type Millis = f64;

/// Pacing state for a single section.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SectionAllocation {
    pub slug: String,
    pub path: String,
    pub title: String,
    pub weight: f64,
    pub allocated_ms: Millis,
    pub elapsed_ms: Millis,
    pub fair_share_ms: Millis,
    pub is_complete: bool,
    pub is_overdue: bool,
    pub completed_within_pace: Option<bool>,
}

/// Pacing state for a single leaf item or todo.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TodoAllocation {
    pub path: String,
    pub allocated_ms: Millis,
    pub original_allocated_ms: Millis,
    pub elapsed_ms: Millis,
    pub is_complete: bool,
}

/// Full pacing snapshot for a meeting run at a given instant.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PacingState {
    pub total_ms: Millis,
    pub elapsed_ms: Millis,
    pub remaining_ms: Millis,
    pub sections: Vec<SectionAllocation>,
    pub todo_allocations: BTreeMap<String, TodoAllocation>,
    pub banked_ms: Millis,
}

/// Visual pace threshold derived from `elapsed_ms / allocated_ms`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum PaceStatus {
    Normal,
    Amber,
    Danger,
    Pulse,
}

/// Classify pace status for a leaf or section.
pub fn get_pace_status(elapsed_ms: Millis, allocated_ms: Millis, is_active: bool) -> PaceStatus {
    if allocated_ms == 0.0 {
        return PaceStatus::Normal;
    }
    let ratio = elapsed_ms / allocated_ms;
    if ratio <= 1.0 {
        PaceStatus::Normal
    } else if ratio <= 1.25 {
        PaceStatus::Amber
    } else if !is_active {
        PaceStatus::Danger
    } else {
        PaceStatus::Pulse
    }
}

struct SectionWeights {
    scale: f64,
    total: f64,
}

impl SectionWeights {
    fn new(sections: &[&MeetingSection]) -> Self {
        let largest = sections.iter().map(|s| s.weight).fold(0.0_f64, f64::max);
        let scale = if largest > 0.0 { largest } else { 1.0 };
        let total = sections.iter().map(|s| s.weight / scale).sum();
        Self { scale, total }
    }

    fn share(&self, section: &MeetingSection) -> f64 {
        if self.total > 0.0 {
            (section.weight / self.scale) / self.total
        } else {
            0.0
        }
    }
}

fn diff_ms(later: DateTime<Utc>, earlier: DateTime<Utc>) -> Millis {
    let d = later.signed_duration_since(earlier);
    d.num_seconds() as f64 * 1000.0 + d.subsec_nanos() as f64 / 1_000_000.0
}

/// Replay a single-owner timeline clipped to `[started_at, now]`.
///
/// Completion and deactivation transfer ownership back to `<section>/section`
/// when `owner == event.path`; `Uncompleted` leaves ownership unchanged.
pub fn compute_meeting_elapsed_times(
    template: &MeetingTemplate,
    events: &[TimingEvent],
    started_at: DateTime<Utc>,
    now: DateTime<Utc>,
) -> BTreeMap<String, Millis> {
    if now <= started_at {
        return BTreeMap::new();
    }
    let Some(first_path) = template
        .sections
        .iter()
        .find_map(|s| s.items.first().map(|i| i.path.clone()))
    else {
        return BTreeMap::new();
    };

    let mut discussion_by_path: HashMap<&str, &str> = HashMap::new();
    for section in &template.sections {
        let Some(first) = section.items.first() else {
            continue;
        };
        for item in &section.items {
            discussion_by_path.insert(item.path.as_str(), first.path.as_str());
        }
    }

    let first_activation = events
        .iter()
        .position(|e| e.event_type == TimingEventType::Activated);
    let earliest = events
        .iter()
        .map(|e| e.timestamp)
        .min()
        .unwrap_or(started_at);

    let mut ordered: Vec<(usize, &TimingEvent, DateTime<Utc>)> = events
        .iter()
        .enumerate()
        .map(|(index, event)| {
            let time = if Some(index) == first_activation {
                event.timestamp.min(started_at.min(earliest))
            } else {
                event.timestamp
            };
            (index, event, time)
        })
        .collect();
    ordered.sort_by(|a, b| a.2.cmp(&b.2).then_with(|| a.0.cmp(&b.0)));

    let mut owner = first_path.as_str();
    let mut cursor = started_at;
    let mut totals: BTreeMap<String, Millis> = BTreeMap::new();

    for (_, event, timestamp) in ordered {
        if timestamp > now {
            continue;
        }
        let Some(&discussion) = discussion_by_path.get(event.path.as_str()) else {
            continue;
        };
        let boundary = started_at.max(timestamp);
        if boundary > cursor {
            *totals.entry(owner.to_string()).or_insert(0.0) += diff_ms(boundary, cursor);
            cursor = boundary;
        }
        match event.event_type {
            TimingEventType::Activated => owner = event.path.as_str(),
            TimingEventType::Deactivated | TimingEventType::Completed => {
                if owner == event.path.as_str() {
                    owner = discussion;
                }
            }
            TimingEventType::Uncompleted => {}
        }
    }

    *totals.entry(owner.to_string()).or_insert(0.0) += diff_ms(now, cursor);
    totals
}

/// Water-fill level `λ` such that `Σ max(elapsed_i, λ) = pool`.
/// Collapses to `0.0` in overtime when the pool is exhausted.
pub fn water_fill_level(elapsed: &[Millis], pool: Millis) -> Millis {
    let mut desc = elapsed.to_vec();
    desc.sort_by(|a, b| b.total_cmp(a));
    let mut locked_ms = 0.0;
    for (m, &val) in desc.iter().enumerate() {
        let level = (pool - locked_ms) / (desc.len() - m) as f64;
        if level >= val {
            return level;
        }
        locked_ms += val;
    }
    0.0
}

/// Compute the full pacing state for `template` at `now`.
pub fn compute_pacing(
    template: &MeetingTemplate,
    events: &[TimingEvent],
    completed_paths: &HashSet<String>,
    now: DateTime<Utc>,
    started_at: DateTime<Utc>,
) -> PacingState {
    let total_ms = f64::from(template.duration_minutes) * 60_000.0;
    let elapsed_ms = diff_ms(now, started_at).max(0.0);
    let remaining_ms = (total_ms - elapsed_ms).max(0.0);
    let leaf_elapsed = compute_meeting_elapsed_times(template, events, started_at, now);
    let elapsed_for = |path: &str| leaf_elapsed.get(path).copied().unwrap_or(0.0);

    let mut completed_sections: HashSet<&str> = HashSet::new();
    for section in &template.sections {
        let checkable = section.checkable_items();
        if !checkable.is_empty() && checkable.iter().all(|i| completed_paths.contains(&i.path)) {
            completed_sections.insert(&section.slug);
        }
    }

    let all_refs: Vec<&MeetingSection> = template.sections.iter().collect();
    let incomplete_refs: Vec<&MeetingSection> = template
        .sections
        .iter()
        .filter(|s| !completed_sections.contains(s.slug.as_str()))
        .collect();
    let remaining_weights = SectionWeights::new(&incomplete_refs);
    let original_weights = SectionWeights::new(&all_refs);

    let mut future_shares: HashMap<&str, Millis> = HashMap::new();
    let sections: Vec<SectionAllocation> = template
        .sections
        .iter()
        .map(|section| {
            let is_complete = completed_sections.contains(section.slug.as_str());
            let section_elapsed: Millis = section.items.iter().map(|i| elapsed_for(&i.path)).sum();
            let future_share_ms = if is_complete {
                0.0
            } else {
                remaining_weights.share(section) * remaining_ms
            };
            future_shares.insert(&section.slug, future_share_ms);
            let allocated_ms = if is_complete {
                section_elapsed
            } else {
                section_elapsed + future_share_ms
            };
            let fair_share_ms = original_weights.share(section) * total_ms;
            let is_overdue = !is_complete && fair_share_ms > 0.0 && section_elapsed > fair_share_ms;
            let completed_within_pace =
                is_complete.then_some(fair_share_ms == 0.0 || section_elapsed <= fair_share_ms);

            SectionAllocation {
                slug: section.slug.clone(),
                path: section.effective_path().to_string(),
                title: section.title.clone(),
                weight: section.weight,
                allocated_ms,
                elapsed_ms: section_elapsed,
                fair_share_ms,
                is_complete,
                is_overdue,
                completed_within_pace,
            }
        })
        .collect();

    let mut todo_allocations = BTreeMap::new();
    let mut banked_ms = 0.0;

    for (section, section_alloc) in template.sections.iter().zip(&sections) {
        let future_share_ms = future_shares
            .get(section.slug.as_str())
            .copied()
            .unwrap_or(0.0);
        let checkable = section.checkable_items();
        let checkable_paths: HashSet<&str> = checkable.iter().map(|i| i.path.as_str()).collect();
        let original_share = if checkable.is_empty() {
            0.0
        } else {
            section_alloc.fair_share_ms / checkable.len() as f64
        };

        for item in &section.items {
            if !checkable_paths.contains(item.path.as_str()) {
                let item_elapsed = elapsed_for(&item.path);
                todo_allocations.insert(
                    item.path.clone(),
                    TodoAllocation {
                        path: item.path.clone(),
                        allocated_ms: item_elapsed,
                        original_allocated_ms: 0.0,
                        elapsed_ms: item_elapsed,
                        is_complete: false,
                    },
                );
            }
        }

        if checkable.is_empty() {
            continue;
        }

        let incomplete_elapsed: Vec<Millis> = checkable
            .iter()
            .filter(|t| !completed_paths.contains(&t.path))
            .map(|t| elapsed_for(&t.path))
            .collect();
        let pool = future_share_ms + incomplete_elapsed.iter().sum::<Millis>();
        let waterline = water_fill_level(&incomplete_elapsed, pool);

        for todo in checkable {
            let is_complete = completed_paths.contains(&todo.path);
            let todo_elapsed = elapsed_for(&todo.path);
            let todo_allocated = if is_complete {
                todo_elapsed
            } else {
                todo_elapsed.max(waterline)
            };
            banked_ms += if is_complete {
                original_share - todo_elapsed
            } else {
                -(todo_elapsed - original_share).max(0.0)
            };
            todo_allocations.insert(
                todo.path.clone(),
                TodoAllocation {
                    path: todo.path.clone(),
                    allocated_ms: todo_allocated,
                    original_allocated_ms: original_share,
                    elapsed_ms: todo_elapsed,
                    is_complete,
                },
            );
        }
    }

    PacingState {
        total_ms,
        elapsed_ms,
        remaining_ms,
        sections,
        todo_allocations,
        banked_ms,
    }
}

/// Accumulate elapsed time per leaf path independently of single-owner rules.
pub fn compute_leaf_elapsed_times(
    events: &[TimingEvent],
    now: DateTime<Utc>,
) -> BTreeMap<String, Millis> {
    let mut total: BTreeMap<String, Millis> = BTreeMap::new();
    let mut activated_at: HashMap<&str, DateTime<Utc>> = HashMap::new();

    for event in events {
        match event.event_type {
            TimingEventType::Activated => {
                activated_at.insert(event.path.as_str(), event.timestamp);
            }
            TimingEventType::Deactivated | TimingEventType::Completed => {
                if let Some(start) = activated_at.remove(event.path.as_str()) {
                    *total.entry(event.path.clone()).or_insert(0.0) +=
                        diff_ms(event.timestamp, start).max(0.0);
                }
            }
            TimingEventType::Uncompleted => {}
        }
    }

    for (path, start) in activated_at {
        *total.entry(path.to_string()).or_insert(0.0) += diff_ms(now, start).max(0.0);
    }
    total
}

/// Elapsed time for a single leaf path from the event log.
pub fn compute_item_elapsed_ms(events: &[TimingEvent], path: &str, now: DateTime<Utc>) -> Millis {
    let filtered: Vec<TimingEvent> = events.iter().filter(|e| e.path == path).cloned().collect();
    compute_leaf_elapsed_times(&filtered, now)
        .get(path)
        .copied()
        .unwrap_or(0.0)
}

/// Format milliseconds as `M:SS` or `H:MM:SS`.
pub fn format_duration(ms: Millis) -> String {
    let total_sec = (ms / 1000.0).floor();
    if !total_sec.is_finite() || total_sec < 0.0 {
        return format_minutes(ms);
    }
    let sec = total_sec as i64;
    let h = sec / 3600;
    let m = (sec % 3600) / 60;
    let s = sec % 60;
    if h > 0 {
        format!("{h}:{m:02}:{s:02}")
    } else {
        format!("{m}:{s:02}")
    }
}

/// Format milliseconds rounded to the nearest minute (e.g. `15m`).
pub fn format_minutes(ms: Millis) -> String {
    let minutes = (ms / 60_000.0).round();
    if minutes.is_finite() && minutes >= i64::MIN as f64 && minutes <= i64::MAX as f64 {
        format!("{}m", minutes as i64)
    } else {
        format!("{minutes}m")
    }
}
