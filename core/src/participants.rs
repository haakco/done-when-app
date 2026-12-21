//! Participant slugification, FNV-1a UTF-16 ordering, roll-call rebuilds,
//! and active-leaf fallback handling.

use std::collections::HashSet;

use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::run::RollCall;
use crate::template::{ItemKind, MeetingItem, MeetingTemplate, ParticipantOrder};

const FNV_OFFSET_BASIS: u32 = 0x811c_9dc5;
const FNV_PRIME: u32 = 0x0100_0193;

/// Active-leaf fallback emitted when roll call removes the currently active participant.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FallbackTransition {
    pub deactivated_path: String,
    pub activated_path: String,
}

/// Error returned when a guest participant name cannot be added to a run.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum GuestError {
    #[error("guest name must not be empty")]
    EmptyName,
    #[error("guest name {0:?} does not produce a valid slug")]
    InvalidSlug(String),
    #[error("guest {0:?} duplicates an existing participant")]
    Duplicate(String),
}

/// Convert a roster name to a stable lowercase hyphen-separated ASCII slug.
pub fn slugify(name: &str) -> String {
    let mut out = String::new();
    let mut pending_hyphen = false;

    for ch in name.trim().to_lowercase().chars() {
        if ch.is_ascii_alphanumeric() {
            if pending_hyphen && !out.is_empty() {
                out.push('-');
            }
            pending_hyphen = false;
            out.push(ch);
        } else {
            pending_hyphen = true;
        }
    }

    out
}

/// Match the meeting schema slug grammar: `[a-z0-9]+(?:-[a-z0-9]+)*`.
pub fn is_valid_slug(slug: &str) -> bool {
    if slug.is_empty() {
        return false;
    }
    slug.split('-').all(|part| {
        !part.is_empty()
            && part
                .bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
    })
}

/// FNV-1a 32-bit hash over UTF-16 code units.
///
/// Matches `MeetingHUDCore.hashStr` exactly so saved runs retain identical
/// participant ordering across Swift, JS, and Rust.
pub fn hash_str(s: &str) -> u32 {
    let mut h = FNV_OFFSET_BASIS;
    for unit in s.encode_utf16() {
        h ^= u32::from(unit);
        h = h.wrapping_mul(FNV_PRIME);
    }
    h
}

/// Per-run, per-section deterministic sort key for a participant slug.
pub fn participant_sort_key(run_id: &str, section_slug: &str, slug: &str) -> u32 {
    hash_str(&format!("{run_id} {section_slug} {slug}"))
}

/// Reorder participant items for sections configured with `participantOrder: random`.
///
/// Pure and idempotent: output depends only on `(participant set, run_id, section_slug)`.
pub fn materialize_participants(template: &MeetingTemplate, run_id: &str) -> MeetingTemplate {
    if !template
        .sections
        .iter()
        .any(|s| s.participant_order == Some(ParticipantOrder::Random))
    {
        return template.clone();
    }

    let mut result = template.clone();
    for section in &mut result.sections {
        if section.participant_order != Some(ParticipantOrder::Random) {
            continue;
        }
        let indices: Vec<usize> = section
            .items
            .iter()
            .enumerate()
            .filter_map(|(i, item)| item.is_participant.then_some(i))
            .collect();
        if indices.len() <= 1 {
            continue;
        }
        let mut ordered: Vec<MeetingItem> =
            indices.iter().map(|&i| section.items[i].clone()).collect();
        ordered.sort_by(|a, b| {
            let ka = participant_sort_key(run_id, &section.slug, &a.slug);
            let kb = participant_sort_key(run_id, &section.slug, &b.slug);
            ka.cmp(&kb).then_with(|| a.slug.cmp(&b.slug))
        });
        for (idx, item) in indices.into_iter().zip(ordered) {
            section.items[idx] = item;
        }
    }
    result
}

/// Rebuild roster-derived items from `source` using `attendance` (or the template
/// roster when `None`), then apply seeded per-run ordering.
pub fn applying_roll_call(
    source: &MeetingTemplate,
    attendance: Option<&RollCall>,
    run_id: &str,
) -> MeetingTemplate {
    let names = attendance
        .map(|rc| rc.present.clone())
        .unwrap_or_else(|| source.participants.clone());

    let sections = source
        .sections
        .iter()
        .map(|section| {
            if section.participant_order.is_none() {
                return section.clone();
            }
            let insertion = section
                .items
                .iter()
                .position(|i| i.is_participant)
                .unwrap_or(section.items.len());
            let mut items: Vec<MeetingItem> = section
                .items
                .iter()
                .filter(|i| !i.is_participant)
                .cloned()
                .collect();
            let generated = names.iter().map(|name| {
                let s = slugify(name);
                MeetingItem {
                    path: format!("{}/{s}", section.slug),
                    slug: s,
                    title: name.clone(),
                    kind: ItemKind::Todo,
                    is_participant: true,
                }
            });
            items.splice(insertion..insertion, generated);
            let mut updated = section.clone();
            updated.items = items;
            updated
        })
        .collect();

    let rebuilt = MeetingTemplate {
        title: source.title.clone(),
        participants: names,
        duration_minutes: source.duration_minutes,
        schedule: source.schedule,
        days: source.days.clone(),
        sections,
    };
    materialize_participants(&rebuilt, run_id)
}

/// Apply roll call and fall back to `<section>/section` if the active leaf disappeared.
pub fn apply_roll_call_with_active_fallback(
    source: &MeetingTemplate,
    attendance: Option<&RollCall>,
    run_id: &str,
    active_path: Option<&str>,
) -> (MeetingTemplate, Option<String>, Option<FallbackTransition>) {
    let rebuilt = applying_roll_call(source, attendance, run_id);
    let Some(active) = active_path else {
        return (rebuilt, None, None);
    };
    if rebuilt.item_at(active).is_some() {
        return (rebuilt, Some(active.to_string()), None);
    }
    let section_slug = active.split('/').next().unwrap_or(active);
    let fallback_path = format!("{section_slug}/section");
    let transition = FallbackTransition {
        deactivated_path: active.to_string(),
        activated_path: fallback_path.clone(),
    };
    (rebuilt, Some(fallback_path), Some(transition))
}

/// Validate a guest addition against the existing roster and slug grammar.
pub fn validate_guest_addition(
    name: &str,
    existing_participants: &[String],
) -> Result<String, GuestError> {
    let trimmed = name.trim();
    if trimmed.is_empty() {
        return Err(GuestError::EmptyName);
    }
    let slug = slugify(trimmed);
    if !is_valid_slug(&slug) {
        return Err(GuestError::InvalidSlug(trimmed.to_string()));
    }
    let existing_slugs: HashSet<String> =
        existing_participants.iter().map(|p| slugify(p)).collect();
    if existing_slugs.contains(&slug) {
        return Err(GuestError::Duplicate(trimmed.to_string()));
    }
    Ok(trimmed.to_string())
}
