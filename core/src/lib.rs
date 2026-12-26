//! Core domain logic for Done When, kept free of OS-specific dependencies
//! so it compiles cleanly for native and `wasm32-unknown-unknown` targets.

pub mod date_condition;
pub mod export;
pub mod note_merge;
pub mod pacing;
pub mod participants;
pub mod rail;
pub mod run;
pub mod template;

pub use date_condition::{
    DailyMeetingWindow, DateCondition, DaySelector, Frequency, InvalidRule, Occurrence, Weekday,
    next_occurrence, next_template_occurrence, time_to_minutes,
};
pub use export::{ExportInput, archive_relative_path, fmt_ms, format_weight, render_markdown};
pub use note_merge::merge_note;
pub use pacing::{
    Millis, PaceStatus, PacingState, SectionAllocation, TodoAllocation, compute_item_elapsed_ms,
    compute_leaf_elapsed_times, compute_meeting_elapsed_times, compute_pacing, format_duration,
    format_minutes, get_pace_status, water_fill_level,
};
pub use participants::{
    FallbackTransition, GuestError, apply_roll_call_with_active_fallback, applying_roll_call,
    hash_str, is_valid_slug, materialize_participants, participant_sort_key, slugify,
    validate_guest_addition,
};
pub use rail::{
    LeafBlock, OvertimeInfo, RailInvariants, RailLayout, SectionRegion, Slice,
    check_rail_invariants, compute_rail_layout,
};
pub use run::{
    MeetingRunSummary, NoteKind, Rating, RatingError, RollCall, RunNote, TimingEvent,
    TimingEventType, compact_utc_stamp, format_iso_millis, get_completed_paths, get_last_activated,
    is_currently_active, validate_rating,
};
pub use template::{
    CommandAction, ItemKind, MachineAction, MeetingItem, MeetingSection, MeetingTemplate,
    ParseError, ParticipantOrder, TemplateError, TemplateParseFailure, content_hash,
    parse_meeting_yaml, parse_meeting_yaml_at, resolve_meeting_yaml, template_json_schema,
};
