use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use done_when_core::{
    CommandAction, ItemKind, MachineAction, ParticipantOrder, content_hash, parse_meeting_yaml,
    resolve_meeting_yaml, template_json_schema,
};

#[test]
fn parse_template_with_shortcut_and_command_machine_actions() {
    let yaml = r#"
title: Ops Sync
participants: [Alex, Blair]
durationMinutes: 30
sections:
  - slug: setup-shortcut
    title: Shortcut Setup
    kind: machineAction
    weight: 0
    shortcut: Standup Setup
  - slug: setup-cmd
    title: Command Setup
    kind: machineAction
    weight: 0
    command:
      program: notify-send
      args: ["Standup", "Starting"]
  - slug: standup
    title: Standup
    description: |
      First paragraph.

      Second paragraph.
    todos:
      - kind: participants
        order: random
      - slug: blockers
        title: Blockers
      - kind: rating
        slug: score
        title: Score
    items:
      - slug: notes
        title: Context
"#;

    let tpl = parse_meeting_yaml(yaml).expect("template should parse");
    assert_eq!(tpl.title, "Ops Sync");
    assert_eq!(tpl.duration_minutes, 30);
    assert_eq!(tpl.sections.len(), 3);

    assert_eq!(
        tpl.sections[0].machine_action,
        Some(MachineAction::Shortcut {
            shortcut: "Standup Setup".into()
        })
    );
    assert!(tpl.sections[0].checkable_items().is_empty());

    assert_eq!(
        tpl.sections[1].machine_action,
        Some(MachineAction::Command {
            command: CommandAction {
                program: "notify-send".into(),
                args: vec!["Standup".into(), "Starting".into()],
            }
        })
    );
    assert!(tpl.sections[1].checkable_items().is_empty());

    let standup = &tpl.sections[2];
    assert_eq!(
        standup.paragraphs,
        vec!["First paragraph.", "Second paragraph."]
    );
    assert_eq!(standup.participant_order, Some(ParticipantOrder::Random));
    assert_eq!(standup.items[0].slug, "section");
    assert_eq!(standup.items[0].kind, ItemKind::Item);
    assert_eq!(standup.items[1].slug, "alex");
    assert!(standup.items[1].is_participant);
    assert_eq!(standup.items[4].kind, ItemKind::Rating);
    assert_eq!(standup.items[5].kind, ItemKind::Item);
}

#[test]
fn parse_template_command_without_args_defaults_empty() {
    let yaml = r#"
title: Quick Hook
durationMinutes: 5
sections:
  - slug: run
    title: Run
    kind: machineAction
    command:
      program: /usr/bin/true
"#;
    let tpl = parse_meeting_yaml(yaml).expect("command without args should parse");
    assert_eq!(
        tpl.sections[0].machine_action,
        Some(MachineAction::Command {
            command: CommandAction {
                program: "/usr/bin/true".into(),
                args: Vec::new(),
            }
        })
    );
}

#[test]
fn parse_template_rejects_invalid_machine_actions_and_structure() {
    let cases = [
        (
            "both shortcut and command",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    kind: machineAction
    shortcut: Run
    command:
      program: echo
"#,
        ),
        (
            "neither shortcut nor command",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    kind: machineAction
"#,
        ),
        (
            "empty command program",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    kind: machineAction
    command:
      program: "   "
"#,
        ),
        (
            "machineAction with todos",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    kind: machineAction
    command:
      program: echo
    todos:
      - slug: a
        title: A
"#,
        ),
        (
            "command without machineAction kind",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    command:
      program: echo
"#,
        ),
        (
            "top-level when",
            r#"
title: Bad
durationMinutes: 10
when: FREQ=DAILY
sections:
  - slug: s
    title: S
"#,
        ),
        (
            "reserved item slug section",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    items:
      - slug: section
        title: Nope
"#,
        ),
        (
            "rating without participants",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: S
    todos:
      - kind: rating
        slug: r
        title: Rate
"#,
        ),
        (
            "duplicate section slug",
            r#"
title: Bad
durationMinutes: 10
sections:
  - slug: s
    title: One
  - slug: s
    title: Two
"#,
        ),
    ];

    for (label, yaml) in cases {
        assert!(
            parse_meeting_yaml(yaml).is_err(),
            "expected failure for case: {label}"
        );
    }
}

#[test]
fn resolve_yaml_validates_excluded_invalid_conditions() {
    let yaml = r#"
title: Bad Condition
durationMinutes: 15
sections:
  - slug: s
    title: S
    todos:
      - slug: broken
        title: Broken
        when: FREQ=HOURLY
"#;
    let dt = DateTime::parse_from_rfc3339("2026-11-01T10:00:00Z")
        .unwrap()
        .with_timezone(&Utc);
    let tz: Tz = "UTC".parse().unwrap();
    assert!(resolve_meeting_yaml(yaml, dt, tz).is_err());
}

#[test]
fn content_hash_is_16_hex_chars_sha256_prefix() {
    let h = content_hash("hello");
    assert_eq!(h.len(), 16);
    assert_eq!(h, "2cf24dba5fb0a30e");
}

#[test]
fn json_schema_documents_template_and_command_action() {
    let schema = template_json_schema();
    assert_eq!(
        schema["$schema"],
        "https://json-schema.org/draft/2020-12/schema"
    );
    assert_eq!(schema["type"], "object");
    let section_props = &schema["$defs"]["section"]["properties"];
    assert_eq!(section_props["kind"]["const"], "machineAction");
    assert_eq!(section_props["command"]["$ref"], "#/$defs/commandAction");
    assert_eq!(
        schema["$defs"]["commandAction"]["required"],
        serde_json::json!(["program"])
    );
    assert_eq!(
        schema["$defs"]["commandAction"]["properties"]["args"]["type"],
        "array"
    );
    let then_one_of = schema["$defs"]["section"]["then"]["oneOf"]
        .as_array()
        .expect("oneOf for shortcut/command");
    assert_eq!(then_one_of.len(), 2);
}
