//! Normalised vertical rail geometry and structural invariant checks (`I1`–`I4`).

use serde::{Deserialize, Serialize};

use crate::pacing::{Millis, PacingState};
use crate::template::{ItemKind, MeetingTemplate};

const NORM_TOLERANCE: f64 = 1e-9;

/// Vertical slice on the rail in normalised coordinates (`0` = start, `1` = end).
#[derive(Debug, Clone, Copy, PartialEq, Serialize, Deserialize)]
pub struct Slice {
    pub top: f64,
    pub bottom: f64,
}

impl Slice {
    pub fn new(top: f64, bottom: f64) -> Self {
        Self { top, bottom }
    }

    pub fn span(&self) -> f64 {
        self.bottom - self.top
    }
}

/// A section's claim region on the normalised rail.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SectionRegion {
    pub slug: String,
    pub path: String,
    pub title: String,
    pub is_complete: bool,
    pub is_active: bool,
    pub is_past_incomplete: bool,
    pub is_overdue: bool,
    pub completed_within_pace: Option<bool>,
    pub top: f64,
    pub bottom: f64,
}

impl SectionRegion {
    pub fn span(&self) -> f64 {
        self.bottom - self.top
    }
}

/// A leaf block inside a section region.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LeafBlock {
    pub path: String,
    pub kind: ItemKind,
    pub is_complete: bool,
    pub is_active: bool,
    pub top: f64,
    pub bottom: f64,
    pub fill: Slice,
    pub over_fill: Slice,
}

impl LeafBlock {
    pub fn span(&self) -> f64 {
        self.bottom - self.top
    }
}

/// Overtime summary derived from `now_line`.
#[derive(Debug, Clone, Copy, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct OvertimeInfo {
    pub is_overtime: bool,
    pub overtime_fraction: f64,
}

/// Complete normalised rail layout projection.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RailLayout {
    pub sections: Vec<SectionRegion>,
    pub blocks: Vec<LeafBlock>,
    pub now_line: f64,
}

impl RailLayout {
    /// Overtime state relative to scheduled end (`1.0`).
    pub fn overtime(&self) -> OvertimeInfo {
        OvertimeInfo {
            is_overtime: self.now_line > 1.0,
            overtime_fraction: (self.now_line - 1.0).max(0.0),
        }
    }
}

/// Results of evaluating rail invariants `I1`–`I4` and containment checks.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RailInvariants {
    pub sections_contiguous_from_zero: bool,
    pub i1_sections_tile_rail: bool,
    pub i1_all_zero_sections_end_at_now_line: bool,
    pub i1_overtime_extends_past_one: bool,
    pub i2_leaves_tile_section: bool,
    pub i3_fill_equals_elapsed: bool,
    pub i4_last_fill_meets_now_line: bool,
    pub fill_fits_inside_block: bool,
}

/// Project `(template, pacing, active_path)` into normalised rail coordinates.
pub fn compute_rail_layout(
    template: &MeetingTemplate,
    pacing: &PacingState,
    active_path: Option<&str>,
) -> RailLayout {
    let norm = if pacing.total_ms > 0.0 {
        pacing.total_ms
    } else {
        1.0
    };
    let mut sections = Vec::with_capacity(pacing.sections.len());
    let mut blocks = Vec::new();
    let mut cursor_ms: Millis = 0.0;

    let active_section_idx = active_path.and_then(|active| {
        template
            .sections
            .iter()
            .position(|s| s.items.iter().any(|i| i.path == active))
    });

    for section_alloc in &pacing.sections {
        let Some((tpl_idx, tpl)) = template
            .sections
            .iter()
            .enumerate()
            .find(|(_, s)| s.slug == section_alloc.slug)
        else {
            continue;
        };

        let section_top = cursor_ms;
        let section_bottom = cursor_ms + section_alloc.allocated_ms;
        let is_active =
            active_path.is_some_and(|active| tpl.items.iter().any(|i| i.path == active));
        let is_past_incomplete = !section_alloc.is_complete
            && !is_active
            && active_section_idx.is_some_and(|idx| idx > tpl_idx);

        sections.push(SectionRegion {
            slug: section_alloc.slug.clone(),
            path: section_alloc.path.clone(),
            title: section_alloc.title.clone(),
            is_complete: section_alloc.is_complete,
            is_active,
            is_past_incomplete,
            is_overdue: section_alloc.is_overdue,
            completed_within_pace: section_alloc.completed_within_pace,
            top: section_top / norm,
            bottom: section_bottom / norm,
        });

        let mut leaf_cursor_ms = section_top;
        for item in &tpl.items {
            let alloc = pacing.todo_allocations.get(&item.path);
            let elapsed_ms = alloc.map_or(0.0, |a| a.elapsed_ms);
            let is_item_complete = alloc.is_some_and(|a| a.is_complete);
            let is_item_active = active_path == Some(item.path.as_str());
            let claim_ms = alloc.map_or(elapsed_ms, |a| a.allocated_ms);
            let original_ms = if item.kind != ItemKind::Item {
                alloc.map_or(0.0, |a| a.original_allocated_ms)
            } else {
                0.0
            };
            let is_over = item.kind != ItemKind::Item && elapsed_ms > original_ms;
            let normal_fill_ms = if is_over { original_ms } else { elapsed_ms };

            let top = leaf_cursor_ms / norm;
            let bottom = (leaf_cursor_ms + claim_ms) / norm;
            let over_top = if is_over {
                top + original_ms / norm
            } else {
                top
            };
            let over_bottom = if is_over {
                top + elapsed_ms / norm
            } else {
                top
            };

            blocks.push(LeafBlock {
                path: item.path.clone(),
                kind: item.kind,
                is_complete: is_item_complete,
                is_active: is_item_active,
                top,
                bottom,
                fill: Slice::new(top, top + normal_fill_ms / norm),
                over_fill: Slice::new(over_top, over_bottom),
            });

            leaf_cursor_ms += claim_ms;
        }

        cursor_ms += section_alloc.allocated_ms;
    }

    RailLayout {
        sections,
        blocks,
        now_line: pacing.elapsed_ms / norm,
    }
}

/// Evaluate rail invariants `I1`–`I4` and block containment.
pub fn check_rail_invariants(layout: &RailLayout, pacing: &PacingState) -> RailInvariants {
    let sections_contiguous_from_zero = layout
        .sections
        .first()
        .is_some_and(|s| s.top.abs() < NORM_TOLERANCE)
        && layout
            .sections
            .windows(2)
            .all(|w| (w[0].bottom - w[1].top).abs() < NORM_TOLERANCE);

    let last_bottom = layout.sections.last().map(|s| s.bottom);
    let i1_sections_tile_rail = sections_contiguous_from_zero
        && last_bottom.is_some_and(|b| (b - 1.0).abs() < NORM_TOLERANCE);
    let i1_all_zero_sections_end_at_now_line =
        last_bottom.is_some_and(|b| (b - layout.now_line).abs() < NORM_TOLERANCE);
    let i1_overtime_extends_past_one = last_bottom.is_some_and(|b| b > 1.0);

    let i2_leaves_tile_section = layout.sections.iter().all(|sec| {
        let prefix = format!("{}/", sec.slug);
        let section_blocks: Vec<&LeafBlock> = layout
            .blocks
            .iter()
            .filter(|b| b.path.starts_with(&prefix))
            .collect();
        let (Some(first), Some(last)) = (section_blocks.first(), section_blocks.last()) else {
            return true;
        };
        (first.top - sec.top).abs() < NORM_TOLERANCE
            && (last.bottom - sec.bottom).abs() < NORM_TOLERANCE
            && section_blocks
                .windows(2)
                .all(|w| (w[0].bottom - w[1].top).abs() < NORM_TOLERANCE)
    });

    let fill_total_ms: f64 = layout
        .blocks
        .iter()
        .map(|b| b.fill.span() + b.over_fill.span())
        .sum::<f64>()
        * pacing.total_ms;
    let i3_fill_equals_elapsed = (fill_total_ms - pacing.elapsed_ms).abs() < 1.0;

    let i4_last_fill_meets_now_line = layout
        .blocks
        .iter()
        .rev()
        .find(|b| b.fill.span() > 0.0 || b.over_fill.span() > 0.0)
        .is_some_and(|b| {
            (b.fill.bottom.max(b.over_fill.bottom) - layout.now_line).abs() < NORM_TOLERANCE
        });

    let fill_fits_inside_block = layout.blocks.iter().all(|b| {
        b.fill.top >= b.top - NORM_TOLERANCE && b.over_fill.bottom <= b.bottom + NORM_TOLERANCE
    });

    RailInvariants {
        sections_contiguous_from_zero,
        i1_sections_tile_rail,
        i1_all_zero_sections_end_at_now_line,
        i1_overtime_extends_past_one,
        i2_leaves_tile_section,
        i3_fill_equals_elapsed,
        i4_last_fill_meets_now_line,
        fill_fits_inside_block,
    }
}
