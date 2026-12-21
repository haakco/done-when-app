use std::fs;
use std::path::PathBuf;
use std::time::{SystemTime, UNIX_EPOCH};

use done_when_core::{CommandAction, MachineAction, MeetingSection, MeetingTemplate};
use done_when_desktop_logic::{
    ActionDecision, ActionEffect, ActionError, ActionPattern, ActionRule, ActionRuleStore,
    ActionSpec, DEFAULT_BACKGROUND_COLOR, DEFAULT_OPACITY, OverlayError, OverlaySettings,
    actions_inventory, evaluate_action, execute_command, execute_shortcut, load_action_rule_store,
    load_overlay_settings, parse_rule_pattern, reset_to_meeting_hud, save_action_rule_store,
    save_overlay_settings,
};

fn temp_path(name: &str) -> PathBuf {
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    std::env::temp_dir()
        .join(format!("done-when-desktop-logic-{nanos}"))
        .join(name)
}

fn sample_template(title: &str, sections: Vec<MeetingSection>) -> MeetingTemplate {
    MeetingTemplate {
        title: title.to_owned(),
        participants: Vec::new(),
        duration_minutes: 30,
        schedule: None,
        days: Vec::new(),
        sections,
    }
}

fn command_section(slug: &str, title: &str, program: &str, args: &[&str]) -> MeetingSection {
    MeetingSection {
        slug: slug.to_owned(),
        path: slug.to_owned(),
        title: title.to_owned(),
        weight: 0.0,
        paragraphs: Vec::new(),
        items: Vec::new(),
        participant_order: None,
        machine_action: Some(MachineAction::Command {
            command: CommandAction {
                program: program.to_owned(),
                args: args.iter().map(|s| (*s).to_owned()).collect(),
            },
        }),
    }
}

fn shortcut_section(slug: &str, title: &str, name: &str) -> MeetingSection {
    MeetingSection {
        slug: slug.to_owned(),
        path: slug.to_owned(),
        title: title.to_owned(),
        weight: 0.0,
        paragraphs: Vec::new(),
        items: Vec::new(),
        participant_order: None,
        machine_action: Some(MachineAction::Shortcut {
            shortcut: name.to_owned(),
        }),
    }
}

#[test]
fn overlay_defaults_and_reset_match_meeting_hud() {
    let defaults = OverlaySettings::meeting_hud_default();
    assert_eq!(defaults.background_color, DEFAULT_BACKGROUND_COLOR);
    assert_eq!(defaults.background_color, "#0d1117");
    assert_eq!(defaults.opacity, DEFAULT_OPACITY);
    assert_eq!(defaults.opacity, 100);
    assert!(!defaults.always_on_top);
    assert!(!defaults.click_through);
    assert_eq!(reset_to_meeting_hud(), defaults);
}

#[test]
fn overlay_validation_rejects_bad_hex_and_opacity() {
    let bad_color = OverlaySettings {
        background_color: "0d1117".to_owned(),
        ..OverlaySettings::meeting_hud_default()
    };
    assert!(matches!(
        bad_color.validate(),
        Err(OverlayError::InvalidColor(_))
    ));

    let short_color = OverlaySettings {
        background_color: "#0d1".to_owned(),
        ..OverlaySettings::meeting_hud_default()
    };
    assert!(matches!(
        short_color.validate(),
        Err(OverlayError::InvalidColor(_))
    ));

    let bad_opacity = OverlaySettings {
        opacity: 101,
        ..OverlaySettings::meeting_hud_default()
    };
    assert!(matches!(
        bad_opacity.validate(),
        Err(OverlayError::InvalidOpacity(101))
    ));
}

#[test]
fn overlay_settings_missing_file_returns_default_and_round_trips() {
    let path = temp_path("nested/overlay.json");
    let loaded = load_overlay_settings(&path);
    assert!(matches!(loaded, Ok(ref s) if *s == OverlaySettings::meeting_hud_default()));

    let custom = OverlaySettings {
        background_color: "#1a2b3c".to_owned(),
        opacity: 65,
        always_on_top: true,
        click_through: false,
    };
    assert!(save_overlay_settings(&path, &custom).is_ok());

    let round_tripped = load_overlay_settings(&path);
    assert!(matches!(round_tripped, Ok(ref s) if *s == custom));

    if let Some(root) = path.parent().and_then(|p| p.parent()) {
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn exact_and_wildcard_patterns_match_tokens() {
    let git_any = parse_rule_pattern("git *");
    assert!(matches!(
        git_any,
        Ok(ActionPattern::Command { ref program, ref arg_patterns })
            if program == "git" && arg_patterns == &vec!["*".to_owned()]
    ));

    let Ok(git_pattern) = git_any else {
        panic!("expected git pattern");
    };
    assert!(git_pattern.matches(&ActionSpec::Command {
        program: "git".to_owned(),
        args: Vec::new(),
    }));
    assert!(git_pattern.matches(&ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["status".to_owned()],
    }));
    assert!(git_pattern.matches(&ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["pull".to_owned(), "origin".to_owned(), "main".to_owned()],
    }));
    assert!(!git_pattern.matches(&ActionSpec::Command {
        program: "gitk".to_owned(),
        args: vec!["status".to_owned()],
    }));

    let shortcut_pattern = parse_rule_pattern("shortcut: Weekly *");
    let Ok(shortcut_pat) = shortcut_pattern else {
        panic!("expected shortcut pattern");
    };
    assert!(shortcut_pat.matches(&ActionSpec::Shortcut {
        name: "Weekly Sync".to_owned(),
    }));
    assert!(!shortcut_pat.matches(&ActionSpec::Shortcut {
        name: "Daily Standup".to_owned(),
    }));
}

#[test]
fn deny_wins_over_allow_and_allow_everything() {
    let git_status = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["status".to_owned()],
    };
    let git_push = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["push".to_owned(), "--force".to_owned()],
    };

    let store = ActionRuleStore {
        allow_everything: true,
        rules: vec![
            ActionRule {
                id: "allow-git".to_owned(),
                effect: ActionEffect::Allow,
                pattern: ActionPattern::Command {
                    program: "git".to_owned(),
                    arg_patterns: vec!["*".to_owned()],
                },
            },
            ActionRule {
                id: "deny-push".to_owned(),
                effect: ActionEffect::Deny,
                pattern: ActionPattern::Command {
                    program: "git".to_owned(),
                    arg_patterns: vec!["push".to_owned(), "*".to_owned()],
                },
            },
        ],
    };

    assert_eq!(
        evaluate_action(&git_status, &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(evaluate_action(&git_push, &store), ActionDecision::Blocked);
}

#[test]
fn changed_command_or_args_falls_back_to_will_ask() {
    let store = ActionRuleStore {
        allow_everything: false,
        rules: vec![ActionRule {
            id: "exact-status".to_owned(),
            effect: ActionEffect::Allow,
            pattern: ActionPattern::Command {
                program: "git".to_owned(),
                arg_patterns: vec!["status".to_owned()],
            },
        }],
    };

    let original = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["status".to_owned()],
    };
    let changed_arg = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["reset".to_owned()],
    };
    let extra_arg = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["status".to_owned(), "--short".to_owned()],
    };

    assert_eq!(
        evaluate_action(&original, &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(
        evaluate_action(&changed_arg, &store),
        ActionDecision::WillAsk
    );
    assert_eq!(evaluate_action(&extra_arg, &store), ActionDecision::WillAsk);
}

#[test]
fn action_rule_store_round_trips_device_local_json() {
    let path = temp_path("rules/actions.json");
    let empty = load_action_rule_store(&path);
    assert!(matches!(empty, Ok(ref s) if !s.allow_everything && s.rules.is_empty()));

    let store = ActionRuleStore {
        allow_everything: false,
        rules: vec![ActionRule {
            id: "rule-1".to_owned(),
            effect: ActionEffect::Allow,
            pattern: ActionPattern::Shortcut {
                pattern: "Weekly *".to_owned(),
            },
        }],
    };
    assert!(save_action_rule_store(&path, &store).is_ok());
    let loaded = load_action_rule_store(&path);
    assert!(matches!(loaded, Ok(ref s) if *s == store));

    if let Some(root) = path.parent().and_then(|p| p.parent()) {
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn inventory_groups_counts_coverage_and_filters_will_ask() {
    let templates = vec![
        (
            "weekly".to_owned(),
            sample_template(
                "Weekly Sync",
                vec![
                    command_section("pull", "Pull Repo", "git", &["pull", "origin", "main"]),
                    command_section("push", "Force Push", "git", &["push", "--force"]),
                    shortcut_section("notes", "Open Notes", "Weekly Notes"),
                ],
            ),
        ),
        (
            "daily".to_owned(),
            sample_template(
                "Daily Standup",
                vec![command_section("status", "Git Status", "git", &["status"])],
            ),
        ),
    ];

    let store = ActionRuleStore {
        allow_everything: false,
        rules: vec![
            ActionRule {
                id: "allow-git".to_owned(),
                effect: ActionEffect::Allow,
                pattern: ActionPattern::Command {
                    program: "git".to_owned(),
                    arg_patterns: vec!["*".to_owned()],
                },
            },
            ActionRule {
                id: "deny-push".to_owned(),
                effect: ActionEffect::Deny,
                pattern: ActionPattern::Command {
                    program: "git".to_owned(),
                    arg_patterns: vec!["push".to_owned(), "*".to_owned()],
                },
            },
        ],
    };

    let full = actions_inventory(&templates, &store, false);
    assert_eq!(full.total_actions, 4);
    assert_eq!(full.allowed_count, 2);
    assert_eq!(full.blocked_count, 1);
    assert_eq!(full.will_ask_count, 1);
    assert_eq!(full.groups.len(), 2);
    assert_eq!(full.groups[0].sections.len(), 3);
    assert_eq!(full.rule_coverage[0].matched_count, 3);
    assert_eq!(full.rule_coverage[1].matched_count, 1);

    let filtered = actions_inventory(&templates, &store, true);
    assert_eq!(filtered.total_actions, 4);
    assert_eq!(filtered.groups.len(), 1);
    assert_eq!(filtered.groups[0].type_id, "weekly");
    assert_eq!(filtered.groups[0].sections.len(), 1);
    assert_eq!(filtered.groups[0].sections[0].section_slug, "notes");
    assert_eq!(filtered.rule_coverage[0].matched_count, 3);
}

#[cfg(unix)]
#[test]
fn shell_metacharacter_stays_one_literal_argument() {
    let result = execute_command("echo", &["hello; echo pwned".to_owned()]);
    let Ok(output) = result else {
        panic!("echo should succeed on unix");
    };
    assert!(output.success);
    assert_eq!(output.exit_code, Some(0));
    assert_eq!(output.stdout.trim_end(), "hello; echo pwned");
}

#[test]
fn empty_program_is_rejected() {
    assert!(matches!(
        execute_command("   ", &[]),
        Err(ActionError::EmptyProgram)
    ));
}

#[cfg(not(target_os = "macos"))]
#[test]
fn shortcuts_return_unsupported_off_macos() {
    assert!(matches!(
        execute_shortcut("Weekly Sync"),
        Err(ActionError::UnsupportedPlatform { .. })
    ));
}
