use std::collections::BTreeMap;
use std::fs;
use std::path::PathBuf;

use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use done_when_core::{
    DailyMeetingWindow, DateCondition, ExportInput, ItemKind, MeetingItem, MeetingRunSummary,
    MeetingSection, MeetingTemplate, PaceStatus, ParticipantOrder, RollCall, RunNote, TimingEvent,
    Weekday, apply_roll_call_with_active_fallback, archive_relative_path, check_rail_invariants,
    compute_pacing, compute_rail_layout, format_iso_millis, get_completed_paths, get_pace_status,
    hash_str, materialize_participants, next_occurrence, parse_meeting_yaml_at, render_markdown,
    slugify, validate_guest_addition, validate_rating,
};
use serde::Deserialize;

const SOURCE_COMMIT: &str = "c39a787f0bed5aed41779f6b59cbd805f8f477ff";

fn load_fixture<T: for<'de> Deserialize<'de>>(name: &str) -> T {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../fixtures/meeting-hud")
        .join(name);
    let raw = fs::read_to_string(&path)
        .unwrap_or_else(|e| panic!("failed to read fixture {}: {e}", path.display()));
    let value: serde_json::Value =
        serde_json::from_str(&raw).unwrap_or_else(|e| panic!("failed to parse JSON {name}: {e}"));
    assert_eq!(value["schemaVersion"], 1, "{name}: schemaVersion mismatch");
    assert_eq!(
        value["sourceCommit"], SOURCE_COMMIT,
        "{name}: sourceCommit mismatch"
    );
    serde_json::from_value(value).unwrap_or_else(|e| panic!("failed to decode {name}: {e}"))
}

fn parse_utc(raw: &str) -> DateTime<Utc> {
    DateTime::parse_from_rfc3339(raw)
        .unwrap_or_else(|e| panic!("invalid timestamp {raw}: {e}"))
        .with_timezone(&Utc)
}

fn parse_tz(raw: &str) -> Tz {
    raw.parse::<Tz>()
        .unwrap_or_else(|e| panic!("invalid timezone {raw}: {e}"))
}

fn assert_approx(actual: f64, expected: f64, tol: f64, label: &str) {
    let diff = (actual - expected).abs();
    assert!(
        diff <= tol,
        "{label}: expected {expected}, got {actual} (diff={diff}, tol={tol})"
    );
}

// ── 1. Timing and Pacing ──────────────────────────────────────────────────────

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct TimingFixture {
    cases: Vec<TimingCase>,
    pace_status_cases: Vec<PaceStatusCase>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct TimingCase {
    id: String,
    template: MeetingTemplate,
    started_at: String,
    now: String,
    events: Vec<TimingEvent>,
    expected: ExpectedPacing,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedPacing {
    total_ms: f64,
    elapsed_ms: f64,
    remaining_ms: f64,
    banked_ms: f64,
    sections: Vec<ExpectedSectionPacing>,
    todo_allocations: BTreeMap<String, ExpectedTodoAllocation>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedSectionPacing {
    slug: String,
    allocated_ms: f64,
    elapsed_ms: f64,
    fair_share_ms: f64,
    is_complete: bool,
    is_overdue: bool,
    completed_within_pace: Option<bool>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedTodoAllocation {
    allocated_ms: f64,
    original_allocated_ms: f64,
    elapsed_ms: f64,
    is_complete: bool,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct PaceStatusCase {
    elapsed_ms: f64,
    allocated_ms: f64,
    is_active: bool,
    expected: PaceStatus,
}

#[test]
fn conformance_timing_and_pacing() {
    let fixture: TimingFixture = load_fixture("timing-and-pacing.json");
    assert!(!fixture.cases.is_empty());

    for case in &fixture.cases {
        let started_at = parse_utc(&case.started_at);
        let now = parse_utc(&case.now);
        let completed = get_completed_paths(&case.events);
        let pacing = compute_pacing(&case.template, &case.events, &completed, now, started_at);

        assert_approx(
            pacing.total_ms,
            case.expected.total_ms,
            1e-6,
            &format!("{}.totalMs", case.id),
        );
        assert_approx(
            pacing.elapsed_ms,
            case.expected.elapsed_ms,
            1e-6,
            &format!("{}.elapsedMs", case.id),
        );
        assert_approx(
            pacing.remaining_ms,
            case.expected.remaining_ms,
            1e-6,
            &format!("{}.remainingMs", case.id),
        );
        assert_approx(
            pacing.banked_ms,
            case.expected.banked_ms,
            1e-6,
            &format!("{}.bankedMs", case.id),
        );

        assert_eq!(pacing.sections.len(), case.expected.sections.len());
        for (act, exp) in pacing.sections.iter().zip(&case.expected.sections) {
            assert_eq!(act.slug, exp.slug);
            assert_approx(
                act.allocated_ms,
                exp.allocated_ms,
                1e-6,
                &format!("{}.{}.allocatedMs", case.id, exp.slug),
            );
            assert_approx(
                act.elapsed_ms,
                exp.elapsed_ms,
                1e-6,
                &format!("{}.{}.elapsedMs", case.id, exp.slug),
            );
            assert_approx(
                act.fair_share_ms,
                exp.fair_share_ms,
                1e-6,
                &format!("{}.{}.fairShareMs", case.id, exp.slug),
            );
            assert_eq!(act.is_complete, exp.is_complete);
            assert_eq!(act.is_overdue, exp.is_overdue);
            assert_eq!(act.completed_within_pace, exp.completed_within_pace);
        }

        let actual_keys: Vec<&String> = pacing.todo_allocations.keys().collect();
        let expected_keys: Vec<&String> = case.expected.todo_allocations.keys().collect();
        assert_eq!(
            actual_keys, expected_keys,
            "{}.todoAllocations keys",
            case.id
        );

        for (path, exp) in &case.expected.todo_allocations {
            let act = &pacing.todo_allocations[path];
            assert_approx(
                act.allocated_ms,
                exp.allocated_ms,
                1e-6,
                &format!("{}.{}.allocatedMs", case.id, path),
            );
            assert_approx(
                act.original_allocated_ms,
                exp.original_allocated_ms,
                1e-6,
                &format!("{}.{}.originalAllocatedMs", case.id, path),
            );
            assert_approx(
                act.elapsed_ms,
                exp.elapsed_ms,
                1e-6,
                &format!("{}.{}.elapsedMs", case.id, path),
            );
            assert_eq!(act.is_complete, exp.is_complete);
        }
    }

    for sc in &fixture.pace_status_cases {
        assert_eq!(
            get_pace_status(sc.elapsed_ms, sc.allocated_ms, sc.is_active),
            sc.expected,
            "paceStatus({}, {}, {})",
            sc.elapsed_ms,
            sc.allocated_ms,
            sc.is_active
        );
    }
}

// ── 2. Rail Layout & Invariants ───────────────────────────────────────────────

#[derive(Deserialize)]
struct RailFixture {
    cases: Vec<RailCase>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct RailCase {
    id: String,
    template: MeetingTemplate,
    started_at: String,
    now: String,
    active_path: Option<String>,
    events: Vec<TimingEvent>,
    expected: ExpectedRail,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedRail {
    now_line: f64,
    overtime: ExpectedOvertime,
    invariants: ExpectedInvariants,
    section_bands: Vec<ExpectedSectionBand>,
    leaf_blocks: Vec<ExpectedLeafBlock>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedOvertime {
    is_overtime: bool,
    overtime_fraction: f64,
}

#[derive(Deserialize)]
struct ExpectedInvariants {
    #[serde(rename = "I1_sectionsTileRail")]
    i1_sections_tile_rail: bool,
    #[serde(rename = "I1_allZeroSectionsEndAtNowLine")]
    i1_all_zero_sections_end_at_now_line: Option<bool>,
    #[serde(rename = "I1_overtimeExtendsPastOne")]
    i1_overtime_extends_past_one: Option<bool>,
    #[serde(rename = "I2_leavesTileSection")]
    i2_leaves_tile_section: bool,
    #[serde(rename = "I3_fillEqualsElapsed")]
    i3_fill_equals_elapsed: bool,
    #[serde(rename = "I4_lastFillMeetsNowLine")]
    i4_last_fill_meets_now_line: bool,
    #[serde(rename = "fillFitsInsideBlock")]
    fill_fits_inside_block: bool,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedSectionBand {
    slug: String,
    is_complete: bool,
    is_active: bool,
    is_past_incomplete: bool,
    is_overdue: bool,
    completed_within_pace: Option<bool>,
    top: f64,
    bottom: f64,
    span: f64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedSlice {
    top: f64,
    bottom: f64,
    span: f64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedLeafBlock {
    path: String,
    kind: ItemKind,
    is_complete: bool,
    is_active: bool,
    top: f64,
    bottom: f64,
    fill: ExpectedSlice,
    over_fill: ExpectedSlice,
}

#[test]
fn conformance_rail_layout() {
    let fixture: RailFixture = load_fixture("rail-layout.json");
    assert!(!fixture.cases.is_empty());

    for case in &fixture.cases {
        let started_at = parse_utc(&case.started_at);
        let now = parse_utc(&case.now);
        let completed = get_completed_paths(&case.events);
        let pacing = compute_pacing(&case.template, &case.events, &completed, now, started_at);
        let layout = compute_rail_layout(&case.template, &pacing, case.active_path.as_deref());

        assert_approx(
            layout.now_line,
            case.expected.now_line,
            1e-9,
            &format!("{}.nowLine", case.id),
        );
        let ot = layout.overtime();
        assert_eq!(ot.is_overtime, case.expected.overtime.is_overtime);
        assert_approx(
            ot.overtime_fraction,
            case.expected.overtime.overtime_fraction,
            1e-9,
            &format!("{}.overtimeFraction", case.id),
        );

        assert_eq!(layout.sections.len(), case.expected.section_bands.len());
        for (a, e) in layout.sections.iter().zip(&case.expected.section_bands) {
            assert_eq!(a.slug, e.slug);
            assert_eq!(a.is_complete, e.is_complete);
            assert_eq!(a.is_active, e.is_active);
            assert_eq!(a.is_past_incomplete, e.is_past_incomplete);
            assert_eq!(a.is_overdue, e.is_overdue);
            assert_eq!(a.completed_within_pace, e.completed_within_pace);
            assert_approx(a.top, e.top, 1e-9, &format!("{}.{}.top", case.id, e.slug));
            assert_approx(
                a.bottom,
                e.bottom,
                1e-9,
                &format!("{}.{}.bottom", case.id, e.slug),
            );
            assert_approx(
                a.span(),
                e.span,
                1e-9,
                &format!("{}.{}.span", case.id, e.slug),
            );
        }

        assert_eq!(layout.blocks.len(), case.expected.leaf_blocks.len());
        for (a, e) in layout.blocks.iter().zip(&case.expected.leaf_blocks) {
            assert_eq!(a.path, e.path);
            assert_eq!(a.kind, e.kind);
            assert_eq!(a.is_complete, e.is_complete);
            assert_eq!(a.is_active, e.is_active);
            assert_approx(a.top, e.top, 1e-9, &format!("{}.{}.top", case.id, e.path));
            assert_approx(
                a.bottom,
                e.bottom,
                1e-9,
                &format!("{}.{}.bottom", case.id, e.path),
            );
            assert_approx(
                a.fill.top,
                e.fill.top,
                1e-9,
                &format!("{}.{}.fill.top", case.id, e.path),
            );
            assert_approx(
                a.fill.bottom,
                e.fill.bottom,
                1e-9,
                &format!("{}.{}.fill.bottom", case.id, e.path),
            );
            assert_approx(
                a.fill.span(),
                e.fill.span,
                1e-9,
                &format!("{}.{}.fill.span", case.id, e.path),
            );
            assert_approx(
                a.over_fill.top,
                e.over_fill.top,
                1e-9,
                &format!("{}.{}.overFill.top", case.id, e.path),
            );
            assert_approx(
                a.over_fill.bottom,
                e.over_fill.bottom,
                1e-9,
                &format!("{}.{}.overFill.bottom", case.id, e.path),
            );
            assert_approx(
                a.over_fill.span(),
                e.over_fill.span,
                1e-9,
                &format!("{}.{}.overFill.span", case.id, e.path),
            );
        }

        let inv = check_rail_invariants(&layout, &pacing);
        assert!(
            inv.sections_contiguous_from_zero,
            "{}: sections not contiguous from 0",
            case.id
        );
        assert_eq!(
            inv.i1_sections_tile_rail, case.expected.invariants.i1_sections_tile_rail,
            "{}: I1",
            case.id
        );
        if let Some(expected_all_zero) = case
            .expected
            .invariants
            .i1_all_zero_sections_end_at_now_line
        {
            assert_eq!(
                inv.i1_all_zero_sections_end_at_now_line, expected_all_zero,
                "{}: I1 allZero",
                case.id
            );
        }
        if let Some(expected_ot) = case.expected.invariants.i1_overtime_extends_past_one {
            assert_eq!(
                inv.i1_overtime_extends_past_one, expected_ot,
                "{}: I1 overtime",
                case.id
            );
        }
        assert_eq!(
            inv.i2_leaves_tile_section, case.expected.invariants.i2_leaves_tile_section,
            "{}: I2",
            case.id
        );
        assert_eq!(
            inv.i3_fill_equals_elapsed, case.expected.invariants.i3_fill_equals_elapsed,
            "{}: I3",
            case.id
        );
        assert_eq!(
            inv.i4_last_fill_meets_now_line, case.expected.invariants.i4_last_fill_meets_now_line,
            "{}: I4",
            case.id
        );
        assert_eq!(
            inv.fill_fits_inside_block, case.expected.invariants.fill_fits_inside_block,
            "{}: fillFitsInsideBlock",
            case.id
        );
    }
}

// ── 3. Date Conditions & Schedules ────────────────────────────────────────────

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct DateFixture {
    valid_rule_checks: Vec<ValidRuleCase>,
    invalid_rules: Vec<String>,
    conditional_agenda_resolution_cases: Vec<ConditionalCase>,
    schedule_occurrence_cases: Vec<ScheduleCase>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ValidRuleCase {
    id: String,
    rule: String,
    time_zone: String,
    checks: Vec<RuleTimestampCheck>,
}

#[derive(Deserialize)]
struct RuleTimestampCheck {
    timestamp: String,
    matches: bool,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ConditionalCase {
    id: String,
    yaml: String,
    time_zone: String,
    evaluations: Vec<ConditionalEvaluation>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ConditionalEvaluation {
    timestamp: Option<String>,
    resolve_on: Option<String>,
    now: Option<String>,
    expected_occurrence_start: Option<String>,
    expected_occurrence_end: Option<String>,
    expected_all_paths: Vec<String>,
    expected_checkable_paths: Option<Vec<String>>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ScheduleCase {
    id: String,
    time_zone: String,
    start_time: String,
    end_time: String,
    days: Vec<String>,
    now: String,
    expected_start: String,
    expected_end: String,
}

#[test]
fn conformance_date_conditions() {
    let fixture: DateFixture = load_fixture("date-conditions.json");
    assert_eq!(
        fixture.invalid_rules.len(),
        27,
        "expected all 27 invalid rule vectors"
    );

    for vc in &fixture.valid_rule_checks {
        let cond = DateCondition::parse(&vc.rule)
            .unwrap_or_else(|e| panic!("{} failed to parse: {e}", vc.id));
        let tz = parse_tz(&vc.time_zone);
        for chk in &vc.checks {
            let dt = parse_utc(&chk.timestamp);
            assert_eq!(
                cond.matches(dt, tz),
                chk.matches,
                "{} @ {} ({})",
                vc.id,
                chk.timestamp,
                vc.time_zone
            );
        }
    }

    for bad in &fixture.invalid_rules {
        assert!(
            DateCondition::parse(bad).is_err(),
            "expected invalid rule to be rejected: {bad:?}"
        );
    }

    for sc in &fixture.schedule_occurrence_cases {
        let window = DailyMeetingWindow::new(&sc.start_time, &sc.end_time)
            .unwrap_or_else(|| panic!("{}: invalid window", sc.id));
        let days: Vec<Weekday> = sc
            .days
            .iter()
            .map(|d| Weekday::from_template_name(d).expect("valid weekday"))
            .collect();
        let occ = next_occurrence(&window, &days, parse_utc(&sc.now), parse_tz(&sc.time_zone))
            .unwrap_or_else(|| panic!("{}: expected occurrence", sc.id));
        assert_eq!(
            format_iso_millis(occ.start),
            sc.expected_start,
            "{}.start",
            sc.id
        );
        assert_eq!(format_iso_millis(occ.end), sc.expected_end, "{}.end", sc.id);
    }

    for cc in &fixture.conditional_agenda_resolution_cases {
        let tz = parse_tz(&cc.time_zone);
        let base_template = done_when_core::parse_meeting_yaml(&cc.yaml)
            .unwrap_or_else(|e| panic!("{}: failed to parse YAML: {e}", cc.id));

        for ev in &cc.evaluations {
            let target = if let Some(now_str) = &ev.now {
                let occ = done_when_core::next_template_occurrence(
                    &base_template,
                    parse_utc(now_str),
                    tz,
                )
                .unwrap_or_else(|| panic!("{}: expected occurrence", cc.id));
                assert_eq!(
                    Some(format_iso_millis(occ.start)),
                    ev.expected_occurrence_start,
                    "{}.occurrenceStart",
                    cc.id
                );
                assert_eq!(
                    Some(format_iso_millis(occ.end)),
                    ev.expected_occurrence_end,
                    "{}.occurrenceEnd",
                    cc.id
                );
                occ.start
            } else {
                parse_utc(
                    ev.timestamp
                        .as_deref()
                        .or(ev.resolve_on.as_deref())
                        .expect("evaluation timestamp"),
                )
            };

            let resolved = parse_meeting_yaml_at(&cc.yaml, target, tz)
                .unwrap_or_else(|e| panic!("{}: resolve failed: {e}", cc.id));
            let all_paths: Vec<String> = resolved
                .all_paths()
                .into_iter()
                .map(str::to_string)
                .collect();
            assert_eq!(all_paths, ev.expected_all_paths, "{}: allPaths", cc.id);

            if let Some(expected_checkable) = &ev.expected_checkable_paths {
                let checkable: Vec<String> = resolved
                    .sections
                    .iter()
                    .flat_map(|s| s.checkable_items())
                    .map(|i| i.path.clone())
                    .collect();
                assert_eq!(&checkable, expected_checkable, "{}: checkablePaths", cc.id);
            }
        }
    }
}

// ── 4. Participant Order & Roll Call ──────────────────────────────────────────

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ParticipantFixture {
    hash_vectors: Vec<HashVector>,
    slugify_cases: Vec<SlugifyCase>,
    materialize_cases: Vec<MaterializeCase>,
    roll_call_rebuild_cases: Vec<RollCallRebuildCase>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct HashVector {
    input: String,
    expected_hash: u32,
}

#[derive(Deserialize)]
struct SlugifyCase {
    input: String,
    expected: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MaterializeTemplateSpec {
    title: String,
    duration_minutes: u32,
    participants: Vec<String>,
    sections: Vec<MaterializeSectionSpec>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MaterializeSectionSpec {
    slug: String,
    title: String,
    weight: f64,
    participant_order: Option<ParticipantOrder>,
    #[serde(default)]
    fixed_prefix_todos: Vec<FixedTodoSpec>,
}

#[derive(Deserialize)]
struct FixedTodoSpec {
    slug: String,
    title: String,
    #[serde(default = "default_todo_kind")]
    kind: ItemKind,
}

fn default_todo_kind() -> ItemKind {
    ItemKind::Todo
}

fn build_template(spec: &MaterializeTemplateSpec) -> MeetingTemplate {
    let sections = spec
        .sections
        .iter()
        .map(|s| {
            let mut items = vec![MeetingItem {
                slug: "section".into(),
                path: format!("{}/section", s.slug),
                title: "Section".into(),
                kind: ItemKind::Item,
                is_participant: false,
            }];
            for todo in &s.fixed_prefix_todos {
                items.push(MeetingItem {
                    slug: todo.slug.clone(),
                    path: format!("{}/{}", s.slug, todo.slug),
                    title: todo.title.clone(),
                    kind: todo.kind,
                    is_participant: false,
                });
            }
            if s.participant_order.is_some() {
                for name in &spec.participants {
                    let slug = slugify(name);
                    items.push(MeetingItem {
                        path: format!("{}/{slug}", s.slug),
                        slug,
                        title: name.clone(),
                        kind: ItemKind::Todo,
                        is_participant: true,
                    });
                }
            }
            MeetingSection {
                slug: s.slug.clone(),
                path: s.slug.clone(),
                title: s.title.clone(),
                weight: s.weight,
                paragraphs: Vec::new(),
                items,
                participant_order: s.participant_order,
                machine_action: None,
            }
        })
        .collect();

    MeetingTemplate {
        title: spec.title.clone(),
        participants: spec.participants.clone(),
        duration_minutes: spec.duration_minutes,
        schedule: None,
        days: Vec::new(),
        sections,
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MaterializeCase {
    id: String,
    run_id: String,
    template: MaterializeTemplateSpec,
    expected_section_item_slugs: BTreeMap<String, Vec<String>>,
    expected_section_item_paths: BTreeMap<String, Vec<String>>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct RollCallRebuildCase {
    run_id: String,
    template: MaterializeTemplateSpec,
    steps: Vec<RollCallStep>,
    rejected_guest_additions: Vec<String>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct RollCallStep {
    roll_call: Option<RollCall>,
    initial_active_path: Option<String>,
    previous_active_path: Option<String>,
    expected_participants: Vec<String>,
    expected_section_item_paths: Vec<String>,
    expected_active_path: String,
    expected_fallback_transition: Option<ExpectedFallback>,
}

#[derive(Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExpectedFallback {
    deactivated_path: String,
    activated_path: String,
}

#[test]
fn conformance_participant_order() {
    let fixture: ParticipantFixture = load_fixture("participant-order.json");

    for hv in &fixture.hash_vectors {
        assert_eq!(
            hash_str(&hv.input),
            hv.expected_hash,
            "hashStr({:?})",
            hv.input
        );
    }

    for sc in &fixture.slugify_cases {
        assert_eq!(slugify(&sc.input), sc.expected, "slugify({:?})", sc.input);
    }

    for mc in &fixture.materialize_cases {
        let base = build_template(&mc.template);
        let mat = materialize_participants(&base, &mc.run_id);
        for sec in &mat.sections {
            let slugs: Vec<String> = sec.items.iter().map(|i| i.slug.clone()).collect();
            let paths: Vec<String> = sec.items.iter().map(|i| i.path.clone()).collect();
            assert_eq!(
                slugs, mc.expected_section_item_slugs[&sec.slug],
                "{}.{}.slugs",
                mc.id, sec.slug
            );
            assert_eq!(
                paths, mc.expected_section_item_paths[&sec.slug],
                "{}.{}.paths",
                mc.id, sec.slug
            );
        }
    }

    for rc in &fixture.roll_call_rebuild_cases {
        let base = build_template(&rc.template);
        for step in &rc.steps {
            let active_in = step
                .initial_active_path
                .as_deref()
                .or(step.previous_active_path.as_deref());
            let (rebuilt, active_out, fallback) = apply_roll_call_with_active_fallback(
                &base,
                step.roll_call.as_ref(),
                &rc.run_id,
                active_in,
            );
            assert_eq!(rebuilt.participants, step.expected_participants);
            let paths: Vec<String> = rebuilt.sections[0]
                .items
                .iter()
                .map(|i| i.path.clone())
                .collect();
            assert_eq!(paths, step.expected_section_item_paths);
            assert_eq!(
                active_out.as_deref(),
                Some(step.expected_active_path.as_str())
            );

            let mapped_fallback = fallback.map(|f| ExpectedFallback {
                deactivated_path: f.deactivated_path,
                activated_path: f.activated_path,
            });
            assert_eq!(mapped_fallback, step.expected_fallback_transition);
        }

        for bad_guest in &rc.rejected_guest_additions {
            assert!(
                validate_guest_addition(bad_guest, &rc.template.participants).is_err(),
                "expected guest {bad_guest:?} to be rejected"
            );
        }
    }
}

// ── 5. Ratings and Markdown Export ────────────────────────────────────────────

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExportFixture {
    rating_validation_cases: Vec<RatingValidationCase>,
    export_cases: Vec<ExportCase>,
}

#[derive(Deserialize)]
struct RatingValidationCase {
    score: Option<i64>,
    valid: bool,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ExportCase {
    id: String,
    wall_clock_time_zone: String,
    run: MeetingRunSummary,
    finished_at: String,
    template: MeetingTemplate,
    events: Vec<TimingEvent>,
    notes: Vec<RunNote>,
    ratings: BTreeMap<String, BTreeMap<String, i64>>,
    expected_relative_path: String,
    expected_markdown: String,
}

#[test]
fn conformance_ratings_and_export() {
    let fixture: ExportFixture = load_fixture("ratings-and-export.json");

    for rv in &fixture.rating_validation_cases {
        assert_eq!(
            validate_rating(rv.score).is_ok(),
            rv.valid,
            "rating validation for {:?}",
            rv.score
        );
    }

    for ec in &fixture.export_cases {
        let input = ExportInput {
            run: &ec.run,
            template: &ec.template,
            events: &ec.events,
            notes: &ec.notes,
            ratings: &ec.ratings,
            finished_at: parse_utc(&ec.finished_at),
            wall_clock_tz: parse_tz(&ec.wall_clock_time_zone),
        };
        let md = render_markdown(&input);
        assert_eq!(md, ec.expected_markdown, "{}: markdown mismatch", ec.id);
        assert_eq!(
            archive_relative_path(&ec.run),
            ec.expected_relative_path,
            "{}: relativePath mismatch",
            ec.id
        );
    }
}
