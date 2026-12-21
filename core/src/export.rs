//! Markdown history export matching `MeetingHUDCore`'s `MarkdownExport.render`.

use std::collections::BTreeMap;

use chrono::{DateTime, Timelike, Utc};
use chrono_tz::Tz;

use crate::pacing::{Millis, compute_meeting_elapsed_times};
use crate::run::{
    MeetingRunSummary, NoteKind, RunNote, TimingEvent, compact_utc_stamp, format_iso_millis,
    get_completed_paths,
};
use crate::template::{ItemKind, MeetingTemplate};

/// Inputs required to render a meeting run summary to Markdown.
#[derive(Debug, Clone)]
pub struct ExportInput<'a> {
    pub run: &'a MeetingRunSummary,
    pub template: &'a MeetingTemplate,
    pub events: &'a [TimingEvent],
    pub notes: &'a [RunNote],
    pub ratings: &'a BTreeMap<String, BTreeMap<String, i64>>,
    pub finished_at: DateTime<Utc>,
    pub wall_clock_tz: Tz,
}

/// Default repo-relative archive path for a run summary.
pub fn archive_relative_path(run: &MeetingRunSummary) -> String {
    format!(
        "meetings/history/{}-{}.md",
        run.template_id,
        compact_utc_stamp(run.started_at)
    )
}

/// Render a meeting run as Markdown with YAML frontmatter, section summaries,
/// notes, ratings, and spin-offs.
pub fn render_markdown(input: &ExportInput<'_>) -> String {
    let started_at = input.run.started_at;
    let finished_at = input.run.completed_at.unwrap_or(input.finished_at);
    let diff = finished_at.signed_duration_since(started_at);
    let diff_ms = diff.num_seconds() as f64 * 1000.0 + diff.subsec_nanos() as f64 / 1_000_000.0;
    let actual_minutes = (diff_ms / 60_000.0).round().max(0.0) as i64;
    let completed_paths = get_completed_paths(input.events);
    let spin_offs: Vec<&RunNote> = input
        .notes
        .iter()
        .filter(|n| n.kind == NoteKind::SpinOff)
        .collect();
    let elapsed_by_path =
        compute_meeting_elapsed_times(input.template, input.events, started_at, finished_at);

    let mut lines: Vec<String> = Vec::new();
    lines.push("---".into());
    lines.push(format!("title: {}", input.template.title));
    lines.push(format!("startedAt: {}", format_iso_millis(started_at)));
    lines.push(format!("finishedAt: {}", format_iso_millis(finished_at)));
    lines.push(format!(
        "plannedDurationMinutes: {}",
        input.run.duration_minutes
    ));
    lines.push(format!("actualDurationMinutes: {actual_minutes}"));
    lines.push("---".into());
    lines.push(String::new());

    lines.push(format!("**{}**  ", input.template.title));
    lines.push(format!(
        "Started: {} · Finished: {} · Planned: {}m · Actual: {}m",
        wall_clock(started_at, input.wall_clock_tz),
        wall_clock(finished_at, input.wall_clock_tz),
        input.run.duration_minutes,
        actual_minutes
    ));
    lines.push(String::new());
    lines.push("---".into());
    lines.push(String::new());

    for section in &input.template.sections {
        let section_elapsed_ms: Millis = section
            .items
            .iter()
            .map(|i| elapsed_by_path.get(&i.path).copied().unwrap_or(0.0))
            .sum();
        // Match Swift `allSatisfy`: an empty checkable list (e.g. machineAction) renders ✓.
        let is_complete = section
            .checkable_items()
            .iter()
            .all(|item| completed_paths.contains(&item.path));
        let duration_str = if section_elapsed_ms > 0.0 {
            format!(" — {}", fmt_ms(section_elapsed_ms))
        } else {
            String::new()
        };
        let check_str = if is_complete { " ✓" } else { "" };

        lines.push(format!(
            "# {} ({}){duration_str}{check_str}",
            section.title,
            format_weight(section.weight)
        ));
        lines.push(String::new());

        for paragraph in &section.paragraphs {
            lines.push(paragraph.clone());
            lines.push(String::new());
        }

        let section_path = section.effective_path();
        let section_item_path = format!("{}/section", section.slug);
        for note in input.notes {
            let trimmed = note.body.trim();
            if note.kind == NoteKind::Item
                && !trimmed.is_empty()
                && (note.path.as_deref() == Some(section_path)
                    || note.path.as_deref() == Some(section_item_path.as_str()))
            {
                lines.push(format!("**Notes:** {trimmed}"));
                lines.push(String::new());
            }
        }

        for item in &section.items {
            if item.slug == "section" {
                continue;
            }
            let done = completed_paths.contains(&item.path);
            let item_elapsed_ms = elapsed_by_path.get(&item.path).copied().unwrap_or(0.0);
            let item_duration = if item_elapsed_ms > 5000.0 {
                format!(" — {}", fmt_ms(item_elapsed_ms))
            } else {
                String::new()
            };
            let marker = if item.kind != ItemKind::Item {
                if done { "- [x]" } else { "- [ ]" }
            } else {
                "-"
            };
            lines.push(format!("{marker} {}{item_duration}", item.title));

            if item.kind == ItemKind::Rating
                && let Some(item_ratings) = input.ratings.get(&item.path)
            {
                let scores: Vec<String> = input
                    .template
                    .participants
                    .iter()
                    .filter_map(|name| item_ratings.get(name).map(|v| format!("{name}: {v}/10")))
                    .collect();
                if !scores.is_empty() {
                    lines.push(format!("  > {}", scores.join(", ")));
                }
            }

            if let Some(note) = input.notes.iter().find(|n| {
                n.path.as_deref() == Some(item.path.as_str())
                    && n.kind == NoteKind::Item
                    && !n.body.trim().is_empty()
            }) {
                let quoted = note
                    .body
                    .trim()
                    .split('\n')
                    .map(|l| format!("  > {l}"))
                    .collect::<Vec<_>>()
                    .join("\n");
                lines.push(quoted);
            }
        }

        lines.push(String::new());
    }

    if !spin_offs.is_empty() {
        lines.push("---".into());
        lines.push(String::new());
        lines.push("## Spin-offs".into());
        lines.push(String::new());
        for sp in spin_offs {
            let prefix = sp
                .path
                .as_deref()
                .map(|p| format!("[{p}] "))
                .unwrap_or_default();
            lines.push(format!("- {prefix}{}", sp.body));
        }
        lines.push(String::new());
    }

    lines.join("\n")
}

/// Format milliseconds as `Mm Ss` (or `Ss` when under one minute), floored.
pub fn fmt_ms(ms: Millis) -> String {
    let s = (ms / 1000.0).floor() as i64;
    let m = s / 60;
    let sec = s % 60;
    if m > 0 {
        format!("{m}m {sec}s")
    } else {
        format!("{sec}s")
    }
}

/// Format section weights cleanly without trailing `.0` for whole numbers.
pub fn format_weight(weight: f64) -> String {
    if weight.is_finite()
        && weight.fract() == 0.0
        && weight >= i64::MIN as f64
        && weight <= i64::MAX as f64
    {
        format!("{}", weight as i64)
    } else {
        format!("{weight}")
    }
}

fn wall_clock(dt: DateTime<Utc>, tz: Tz) -> String {
    let local = dt.with_timezone(&tz);
    format!("{:02}:{:02}", local.hour(), local.minute())
}
