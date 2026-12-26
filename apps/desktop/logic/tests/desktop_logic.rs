use std::fs;
use std::path::PathBuf;
use std::time::{SystemTime, UNIX_EPOCH};

use done_when_core::{CommandAction, MachineAction};
use done_when_desktop_logic::{
    ActionDecision, ActionEffect, ActionError, ActionInventorySection, ActionInventorySource,
    ActionPattern, ActionRule, ActionRuleStore, ActionSpec, DEFAULT_BACKGROUND_COLOR,
    DEFAULT_OPACITY, DesktopHostError, OverlayError, OverlaySettings, actions_inventory,
    allow_matching_pattern, authorize_action_execution, evaluate_action, execute_command,
    is_restricted_command, is_shell_interpreter, load_action_rule_store, load_overlay_settings,
    parse_rule_pattern, reset_to_meeting_hud, restricted_interpreter_name, review_action,
    save_action_rule_store, save_overlay_settings, set_action_decision,
    set_allow_everything_checked, suggest_allow_pattern, validate_action_spec,
    validate_summary_save_path,
};

fn command(program: &str, args: &[&str]) -> ActionSpec {
    ActionSpec::Command {
        program: program.to_owned(),
        args: args.iter().map(|arg| (*arg).to_owned()).collect(),
    }
}

fn exactly(action: &ActionSpec) -> ActionPattern {
    ActionPattern::Exact {
        action: action.clone(),
    }
}

fn temp_path(name: &str) -> PathBuf {
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    std::env::temp_dir()
        .join(format!("done-when-desktop-logic-{nanos}"))
        .join(name)
}

fn command_section(
    slug: &str,
    title: &str,
    program: &str,
    args: &[&str],
) -> ActionInventorySection {
    ActionInventorySection {
        slug: slug.to_owned(),
        title: title.to_owned(),
        machine_action: MachineAction::Command {
            command: CommandAction {
                program: program.to_owned(),
                args: args.iter().map(|s| (*s).to_owned()).collect(),
            },
        },
    }
}

fn shortcut_section(slug: &str, title: &str, name: &str) -> ActionInventorySection {
    ActionInventorySection {
        slug: slug.to_owned(),
        title: title.to_owned(),
        machine_action: MachineAction::Shortcut {
            shortcut: name.to_owned(),
        },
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
    let sources = vec![
        ActionInventorySource {
            type_id: "weekly".to_owned(),
            type_title: "Weekly Sync".to_owned(),
            sections: vec![
                command_section("pull", "Pull Repo", "git", &["pull", "origin", "main"]),
                command_section("push", "Force Push", "git", &["push", "--force"]),
                shortcut_section("notes", "Open Notes", "Weekly Notes"),
            ],
        },
        ActionInventorySource {
            type_id: "daily".to_owned(),
            type_title: "Daily Standup".to_owned(),
            sections: vec![command_section("status", "Git Status", "git", &["status"])],
        },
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

    let full = actions_inventory(&sources, &store, false);
    assert_eq!(full.total_actions, 4);
    assert_eq!(full.allowed_count, 2);
    assert_eq!(full.blocked_count, 1);
    assert_eq!(full.will_ask_count, 1);
    assert_eq!(full.groups.len(), 2);
    assert_eq!(full.groups[0].sections.len(), 3);
    assert_eq!(full.rule_coverage[0].matched_count, 3);
    assert_eq!(full.rule_coverage[1].matched_count, 1);
    assert_eq!(full.rule_coverage[1].label, "git push *");

    let filtered = actions_inventory(&sources, &store, true);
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
        done_when_desktop_logic::execute_shortcut("Weekly Sync"),
        Err(ActionError::UnsupportedPlatform { .. })
    ));
}

#[test]
fn wire_contract_camel_case_round_trips_and_enforces_arg_patterns() {
    let store_wire = r#"{"allowEverything":false,"rules":[{"id":"rule-allow-git","effect":"allow","pattern":{"kind":"command","program":"git","argPatterns":["*"]}},{"id":"rule-deny-push","effect":"deny","pattern":{"kind":"command","program":"git","argPatterns":["push","*"]}},{"id":"rule-shortcut","effect":"allow","pattern":{"kind":"shortcut","pattern":"Weekly *"}}]}"#;
    let store: ActionRuleStore = serde_json::from_str(store_wire)
        .expect("camelCase ActionRuleStore wire payload must parse");
    assert_eq!(
        store.rules[1].pattern,
        ActionPattern::Command {
            program: "git".to_owned(),
            arg_patterns: vec!["push".to_owned(), "*".to_owned()],
        }
    );

    let push_spec_wire = r#"{"kind":"command","program":"git","args":["push","--force"]}"#;
    let push_spec: ActionSpec =
        serde_json::from_str(push_spec_wire).expect("camelCase ActionSpec must parse");
    assert_eq!(evaluate_action(&push_spec, &store), ActionDecision::Blocked);

    let status_spec_wire = r#"{"kind":"command","program":"git","args":["status"]}"#;
    let status_spec: ActionSpec =
        serde_json::from_str(status_spec_wire).expect("status ActionSpec must parse");
    assert_eq!(
        evaluate_action(&status_spec, &store),
        ActionDecision::AllowedByRule
    );

    let shortcut_spec_wire = r#"{"kind":"shortcut","name":"Weekly Notes"}"#;
    let shortcut_spec: ActionSpec =
        serde_json::from_str(shortcut_spec_wire).expect("shortcut ActionSpec must parse");
    assert_eq!(
        evaluate_action(&shortcut_spec, &store),
        ActionDecision::AllowedByRule
    );

    let reencoded = serde_json::to_string(&store).expect("serialize store");
    assert_eq!(reencoded, store_wire);
    assert!(!reencoded.contains("arg_patterns"));

    let overlay_wire =
        r##"{"backgroundColor":"#1a2b3c","opacity":70,"alwaysOnTop":true,"clickThrough":false}"##;
    let overlay: OverlaySettings =
        serde_json::from_str(overlay_wire).expect("camelCase OverlaySettings must parse");
    assert_eq!(
        serde_json::to_string(&overlay).expect("serialize overlay"),
        overlay_wire
    );
}

#[test]
fn wire_contract_rejects_snake_case_and_unknown_fields_fail_closed() {
    let snake_arg_patterns = r#"{"kind":"command","program":"git","arg_patterns":["push","*"]}"#;
    assert!(
        serde_json::from_str::<ActionPattern>(snake_arg_patterns).is_err(),
        "snake_case arg_patterns must fail closed"
    );

    let typo_arg_pattern = r#"{"kind":"command","program":"git","argPattern":["push"]}"#;
    assert!(
        serde_json::from_str::<ActionPattern>(typo_arg_pattern).is_err(),
        "typo argPattern must fail closed"
    );

    let snake_store = r#"{"allow_everything":true,"rules":[]}"#;
    assert!(
        serde_json::from_str::<ActionRuleStore>(snake_store).is_err(),
        "snake_case allow_everything must fail closed"
    );

    let extra_rule_field =
        r#"{"id":"r1","effect":"allow","pattern":{"kind":"shortcut","pattern":"Daily"},"extra":1}"#;
    assert!(
        serde_json::from_str::<ActionRule>(extra_rule_field).is_err(),
        "unknown field on ActionRule must fail closed"
    );

    let extra_spec_field = r#"{"kind":"command","program":"git","args":["status"],"shell":true}"#;
    assert!(
        serde_json::from_str::<ActionSpec>(extra_spec_field).is_err(),
        "unknown field on ActionSpec must fail closed"
    );

    let snake_overlay = r##"{"background_color":"#0d1117","opacity":100,"always_on_top":false,"click_through":false}"##;
    assert!(
        serde_json::from_str::<OverlaySettings>(snake_overlay).is_err(),
        "snake_case OverlaySettings must fail closed"
    );
}

#[test]
fn action_authorization_enforces_validation_shell_guard_and_confirmation() {
    let empty_cmd = ActionSpec::Command {
        program: "  ".to_owned(),
        args: vec![],
    };
    assert!(matches!(
        validate_action_spec(&empty_cmd),
        Err(ActionError::EmptyProgram)
    ));

    let empty_shortcut = ActionSpec::Shortcut {
        name: " ".to_owned(),
    };
    assert!(matches!(
        validate_action_spec(&empty_shortcut),
        Err(ActionError::EmptyShortcut)
    ));

    assert!(is_shell_interpreter("sh"));
    assert!(is_shell_interpreter("/bin/bash"));
    assert!(is_shell_interpreter("/usr/bin/zsh"));
    assert!(is_shell_interpreter("C:\\Windows\\System32\\cmd.exe"));
    assert!(is_shell_interpreter("PowerShell.EXE"));
    assert!(is_shell_interpreter("pwsh"));
    assert!(!is_shell_interpreter("git"));
    assert!(!is_shell_interpreter("ssh"));

    let git_status = ActionSpec::Command {
        program: "git".to_owned(),
        args: vec!["status".to_owned()],
    };
    let empty_store = ActionRuleStore::default();

    // WillAsk requires BOTH allow_once=true AND confirmed=true.
    assert!(matches!(
        authorize_action_execution(&git_status, &empty_store, false, false),
        Err(ActionError::ConfirmationRequired)
    ));
    assert!(matches!(
        authorize_action_execution(&git_status, &empty_store, true, false),
        Err(ActionError::ConfirmationRequired)
    ));
    assert!(authorize_action_execution(&git_status, &empty_store, true, true).is_ok());

    // Shell interpreters are rejected for auto-run under allow_everything or wildcard rules,
    // and evaluate_action returns WillAsk instead of AllowedByRule.
    let bash_cmd = ActionSpec::Command {
        program: "/bin/bash".to_owned(),
        args: vec!["-c".to_owned(), "echo hi".to_owned()],
    };
    let allow_all_store = ActionRuleStore {
        allow_everything: true,
        rules: vec![
            ActionRule {
                id: "wildcard-prog".to_owned(),
                effect: ActionEffect::Allow,
                pattern: ActionPattern::Command {
                    program: "*".to_owned(),
                    arg_patterns: vec!["*".to_owned()],
                },
            },
            ActionRule {
                id: "wildcard-bash-args".to_owned(),
                effect: ActionEffect::Allow,
                pattern: ActionPattern::Command {
                    program: "/bin/bash".to_owned(),
                    arg_patterns: vec!["*".to_owned()],
                },
            },
        ],
    };
    assert_eq!(
        evaluate_action(&bash_cmd, &allow_all_store),
        ActionDecision::WillAsk,
        "wildcard rules and allow_everything must never auto-allow shell commands"
    );
    assert!(matches!(
        authorize_action_execution(&bash_cmd, &allow_all_store, false, false),
        Err(ActionError::ShellInterpreterNotAllowed { .. })
    ));
    assert!(matches!(
        authorize_action_execution(&bash_cmd, &allow_all_store, true, false),
        Err(ActionError::ConfirmationRequired)
    ));
    // F91: Confirmed "Run once" MUST allow executing the shell command once!
    assert!(
        authorize_action_execution(&bash_cmd, &allow_all_store, true, true).is_ok(),
        "confirmed Run once must succeed for a shell command unless denied"
    );

    // An explicit exact (wildcard-free) Allow rule for that shell command permits it (unless denied).
    let explicit_bash_store = ActionRuleStore {
        allow_everything: false,
        rules: vec![ActionRule {
            id: "allow-script".to_owned(),
            effect: ActionEffect::Allow,
            pattern: exactly(&bash_cmd),
        }],
    };
    assert_eq!(
        evaluate_action(&bash_cmd, &explicit_bash_store),
        ActionDecision::AllowedByRule
    );
    assert!(authorize_action_execution(&bash_cmd, &explicit_bash_store, false, false).is_ok());

    // Deny rule still overrides explicit allow rule and confirmation.
    let denied_bash_store = ActionRuleStore {
        allow_everything: true,
        rules: vec![
            explicit_bash_store.rules[0].clone(),
            ActionRule {
                id: "deny-bash".to_owned(),
                effect: ActionEffect::Deny,
                pattern: ActionPattern::Command {
                    program: "/bin/bash".to_owned(),
                    arg_patterns: vec!["*".to_owned()],
                },
            },
        ],
    };
    assert!(matches!(
        authorize_action_execution(&bash_cmd, &denied_bash_store, true, true),
        Err(ActionError::Blocked)
    ));

    // set_allow_everything requires explicit confirmation to enable.
    let mut store = ActionRuleStore::default();
    assert!(matches!(
        set_allow_everything_checked(&mut store, true, false),
        Err(ActionError::ConfirmationRequired)
    ));
    assert!(!store.allow_everything);
    assert!(set_allow_everything_checked(&mut store, true, true).is_ok());
    assert!(store.allow_everything);
    assert!(set_allow_everything_checked(&mut store, false, false).is_ok());
    assert!(!store.allow_everything);
}

#[test]
fn validate_summary_save_path_blocks_traversal_non_md_and_outside_roots() {
    let base = temp_path("summary-roots");
    let docs = base.join("Documents");
    let downloads = base.join("Downloads");
    let evil_sibling = base.join("DocumentsEvil");
    let outside = base.join("Outside");
    fs::create_dir_all(&docs).expect("create docs");
    fs::create_dir_all(&downloads).expect("create downloads");
    fs::create_dir_all(&evil_sibling).expect("create sibling");
    fs::create_dir_all(&outside).expect("create outside");

    let roots = vec![docs.clone(), downloads.clone()];

    // Valid nested markdown file inside Documents.
    let valid_path = docs.join("DoneWhen").join("2026-12-25-weekly.md");
    let validated =
        validate_summary_save_path(&valid_path.to_string_lossy(), &roots).expect("valid path");
    assert!(validated.ends_with("DoneWhen/2026-12-25-weekly.md"));

    // Reject traversal, non-.md, outside roots, prefix-spoofed sibling, relative, empty.
    let traversal = docs.join("DoneWhen").join("..").join("..").join("pwn.md");
    let non_md = docs.join("DoneWhen").join("bashrc");
    let hidden_md = docs.join("DoneWhen").join(".md");
    let sibling_file = evil_sibling.join("note.md");
    let outside_file = outside.join("authorized_keys.md");

    for bad in [
        "".to_owned(),
        "relative/summary.md".to_owned(),
        traversal.to_string_lossy().into_owned(),
        non_md.to_string_lossy().into_owned(),
        hidden_md.to_string_lossy().into_owned(),
        sibling_file.to_string_lossy().into_owned(),
        outside_file.to_string_lossy().into_owned(),
    ] {
        assert!(
            matches!(
                validate_summary_save_path(&bad, &roots),
                Err(DesktopHostError::InvalidSummaryPath(_))
            ),
            "expected summary path rejection for {bad:?}"
        );
    }

    #[cfg(unix)]
    {
        use std::os::unix::fs::symlink;
        let escaped_dir = docs.join("escape-link");
        symlink(&outside, &escaped_dir).expect("create dir symlink");
        let via_symlink = escaped_dir.join("note.md");
        assert!(
            matches!(
                validate_summary_save_path(&via_symlink.to_string_lossy(), &roots),
                Err(DesktopHostError::InvalidSummaryPath(_))
            ),
            "symlink directory escape must be rejected"
        );
    }

    let _ = fs::remove_dir_all(&base);
}

#[test]
fn f91_shell_and_interpreter_wrapper_bypasses_are_all_caught() {
    let allow_all_store = ActionRuleStore {
        allow_everything: true,
        rules: vec![],
    };

    let bypass_cases: &[(&str, &[&str])] = &[
        ("env", &["sh", "-c", "id"]),
        ("env", &["bash", "-c", "id"]),
        ("/usr/bin/env", &["-i", "FOO=1", "bash", "-c", "echo hi"]),
        ("env", &["-S", "bash -c 'echo hi'"]),
        ("env", &["--", "zsh", "-c", "whoami"]),
        ("nohup", &["sh", "-c", "id"]),
        ("nice", &["-n", "5", "bash", "-c", "id"]),
        ("timeout", &["10", "python3", "-c", "print(1)"]),
        ("sudo", &["-u", "root", "sh", "-c", "id"]),
        ("busybox", &["sh", "-c", "id"]),
        ("python3", &["-c", "import os; os.system('id')"]),
        ("python", &["-c", "print(1)"]),
        ("python3.12", &["-c", "print(1)"]),
        ("node", &["-e", "console.log(1)"]),
        ("deno", &["eval", "console.log(1)"]),
        ("bun", &["-e", "console.log(1)"]),
        ("perl", &["-e", "system('id')"]),
        ("ruby", &["-e", "puts 1"]),
        ("php", &["-r", "echo 1;"]),
        ("osascript", &["-e", "do shell script \"id\""]),
        ("powershell", &["-Command", "Get-Process"]),
        ("pwsh", &["-EncodedCommand", "ZQBjAGgAbwAgADEA"]),
        ("xargs", &["sh", "-c", "id"]),
        ("find", &[".", "-exec", "rm", "{}", ";"]),
        ("watch", &["-n", "1", "date"]),
    ];

    for (program, args) in bypass_cases {
        let spec = ActionSpec::Command {
            program: (*program).to_owned(),
            args: args.iter().map(|s| (*s).to_owned()).collect(),
        };
        assert!(
            is_restricted_command(&spec),
            "expected restricted command for {program} {args:?}"
        );
        assert!(
            restricted_interpreter_name(
                program,
                &args.iter().map(|s| (*s).to_owned()).collect::<Vec<_>>()
            )
            .is_some(),
            "restricted_interpreter_name must catch {program} {args:?}"
        );
        assert_eq!(
            evaluate_action(&spec, &allow_all_store),
            ActionDecision::WillAsk,
            "allow_everything must not auto-allow {program} {args:?}"
        );
        assert!(
            matches!(
                authorize_action_execution(&spec, &allow_all_store, false, false),
                Err(ActionError::ShellInterpreterNotAllowed { .. })
            ),
            "auto-run must be refused for {program} {args:?}"
        );
        assert!(
            authorize_action_execution(&spec, &allow_all_store, true, true).is_ok(),
            "confirmed Run once must succeed for {program} {args:?}"
        );
    }

    // Benign non-interpreter commands wrapped with env remain allowed under allow_everything.
    let env_git = ActionSpec::Command {
        program: "env".to_owned(),
        args: vec![
            "GIT_PAGER=cat".to_owned(),
            "git".to_owned(),
            "status".to_owned(),
        ],
    };
    assert!(!is_restricted_command(&env_git));
    assert_eq!(
        evaluate_action(&env_git, &allow_all_store),
        ActionDecision::AllowedByRule
    );
}

#[test]
fn f91_suggested_allow_pattern_is_exact_and_quotes_arguments() {
    let bash_spec = ActionSpec::Command {
        program: "bash".to_owned(),
        args: vec![
            "-c".to_owned(),
            "echo \"hello world\"; rm -f /tmp/x".to_owned(),
        ],
    };
    let suggested = suggest_allow_pattern(&bash_spec);
    assert!(
        !suggested.ends_with('*'),
        "suggested pattern must NEVER be a wildcard like `bash *`: {suggested}"
    );
    assert_eq!(suggested, r#"bash -c "echo \"hello world\"; rm -f /tmp/x""#);
    assert_eq!(bash_spec.display_command(), suggested);

    // Round-trip parsing must recover a pattern matching only this command.
    let parsed = parse_rule_pattern(&suggested).expect("suggested pattern must parse");
    assert!(parsed.matches(&bash_spec));
    assert!(!parsed.matches(&ActionSpec::Command {
        program: "bash".to_owned(),
        args: vec!["-c".to_owned(), "rm -rf /".to_owned()],
    }));

    // Display quoting catches metacharacters without whitespace too (e.g. `foo;bar`, `$HOME`, empty arg).
    let meta_spec = ActionSpec::Command {
        program: "echo".to_owned(),
        args: vec![
            "".to_owned(),
            "a;b".to_owned(),
            "$HOME".to_owned(),
            "plain".to_owned(),
        ],
    };
    assert_eq!(
        meta_spec.display_command(),
        r#"echo "" "a;b" "$HOME" plain"#
    );

    // Shortcut suggestion is exact (no trailing `*`).
    let shortcut = ActionSpec::Shortcut {
        name: "Weekly Notes".to_owned(),
    };
    assert_eq!(suggest_allow_pattern(&shortcut), "shortcut: Weekly Notes");

    // Error messages are descriptive and human-readable (F92).
    assert!(ActionError::Blocked.to_string().starts_with("Blocked:"));
    assert!(
        ActionError::ShellInterpreterNotAllowed {
            program: "bash".to_owned()
        }
        .to_string()
        .starts_with("Blocked:")
    );
}

#[test]
fn exact_rule_treats_a_star_as_an_ordinary_character() {
    let literal = command("rm", &["*"]);
    let mut store = ActionRuleStore::default();
    set_action_decision(&mut store, &literal, ActionEffect::Allow).expect("save exact rule");

    assert_eq!(
        evaluate_action(&literal, &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(
        evaluate_action(&command("rm", &["-rf", "/Users/x"]), &store),
        ActionDecision::WillAsk
    );

    let wire = serde_json::to_string(&store).expect("serialize store");
    assert_eq!(
        wire,
        r#"{"allowEverything":false,"rules":[{"id":"rule-1","effect":"allow","pattern":{"kind":"exact","action":{"kind":"command","program":"rm","args":["*"]}}}]}"#
    );
    assert_eq!(
        serde_json::from_str::<ActionRuleStore>(&wire).expect("parse store"),
        store
    );
}

#[test]
fn always_allowing_a_shell_command_with_a_star_lets_that_command_run() {
    let spec = command("bash", &["-c", "ls *"]);

    let mut exact = ActionRuleStore::default();
    set_action_decision(&mut exact, &spec, ActionEffect::Allow).expect("allow this");
    assert!(authorize_action_execution(&spec, &exact, false, false).is_ok());

    let mut suggested = ActionRuleStore::default();
    allow_matching_pattern(&mut suggested, &spec, &suggest_allow_pattern(&spec))
        .expect("allow the suggested pattern");
    assert_eq!(suggested.rules[0].pattern, exactly(&spec));
    assert!(authorize_action_execution(&spec, &suggested, false, false).is_ok());
}

#[test]
fn refused_patterns_are_not_saved() {
    let mut store = ActionRuleStore::default();
    let bash = command("bash", &["-c", "id"]);
    assert!(matches!(
        allow_matching_pattern(&mut store, &bash, "bash *"),
        Err(ActionError::WildcardInterpreterRule)
    ));
    assert!(matches!(
        allow_matching_pattern(&mut store, &command("git", &["status"]), "git pull"),
        Err(ActionError::PatternDoesNotMatch)
    ));
    assert!(matches!(
        parse_rule_pattern("exactly:"),
        Err(ActionError::EmptyPattern)
    ));
    assert!(store.rules.is_empty());
}

#[test]
fn displayed_and_suggested_text_identifies_exactly_one_action() {
    let specs = [
        command("rm", &["-rf", "/tmp/my notes", "~/x"]),
        command("rm", &["-rf", "/tmp/my", "notes", "~/x"]),
        command("open", &["My File.txt"]),
        command(
            "echo",
            &["a\u{202e}b", "tab\there", "back\\slash", "q\"uote", ""],
        ),
        command("echo", &["\u{a0}", "\u{200b}", "\u{1b}[2J"]),
        command("shortcut:", &["Weekly"]),
        command("exactly:", &["*"]),
        command("rm", &["*"]),
        ActionSpec::Shortcut {
            name: "Weekly Notes".to_owned(),
        },
        ActionSpec::Shortcut {
            name: "Weekly *".to_owned(),
        },
        ActionSpec::Shortcut {
            name: " \"odd\\ name\u{200f}".to_owned(),
        },
    ];
    for (index, spec) in specs.iter().enumerate() {
        let review = review_action(spec, &ActionRuleStore::default());
        assert!(
            review
                .display_command
                .chars()
                .all(|ch| ch.is_ascii_graphic() || ch == ' '),
            "invisible characters must be written out: {:?}",
            review.display_command
        );
        let pattern = parse_rule_pattern(&review.suggested_pattern).expect("suggestion parses");
        for (other_index, other) in specs.iter().enumerate() {
            assert_eq!(
                pattern.matches(other),
                index == other_index,
                "{:?} against {other:?}",
                review.suggested_pattern
            );
        }
    }
    assert_eq!(
        specs[0].display_command(),
        r#"rm -rf "/tmp/my notes" "~/x""#
    );
    assert_eq!(
        specs[3].display_command().split(' ').nth(1),
        Some(r#""a\u{202e}b""#)
    );
}

#[test]
fn allowing_a_blocked_action_replaces_its_block_or_names_the_wider_rule() {
    let spec = command("git", &["push"]);
    let mut store = ActionRuleStore::default();
    set_action_decision(&mut store, &spec, ActionEffect::Deny).expect("block");
    assert_eq!(evaluate_action(&spec, &store), ActionDecision::Blocked);
    set_action_decision(&mut store, &spec, ActionEffect::Allow).expect("allow");
    assert_eq!(
        evaluate_action(&spec, &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(store.rules.len(), 1);

    store.rules.push(ActionRule {
        id: "wide".to_owned(),
        effect: ActionEffect::Deny,
        pattern: parse_rule_pattern("git *").expect("pattern"),
    });
    let before = store.clone();
    let err = set_action_decision(&mut store, &spec, ActionEffect::Allow)
        .expect_err("the wider deny rule still wins");
    assert!(err.to_string().contains("`git *`"), "{err}");
    assert_eq!(store, before);
}

#[test]
fn deny_rule_for_a_program_also_blocks_it_by_path_and_behind_wrappers() {
    let store = ActionRuleStore {
        allow_everything: true,
        rules: vec![ActionRule {
            id: "no-rm".to_owned(),
            effect: ActionEffect::Deny,
            pattern: parse_rule_pattern("rm *").expect("pattern"),
        }],
    };
    for spec in [
        command("rm", &["x"]),
        command("/bin/rm", &["-rf", "x"]),
        command("sudo", &["--user", "root", "/bin/rm", "x"]),
        command("env", &["A=1", "rm", "x"]),
    ] {
        assert_eq!(
            evaluate_action(&spec, &store),
            ActionDecision::Blocked,
            "{spec:?}"
        );
    }
    assert_eq!(
        evaluate_action(&command("/bin/rmdir", &["x"]), &store),
        ActionDecision::AllowedByRule
    );

    // An allow rule never widens the same way.
    let allow = ActionRuleStore {
        allow_everything: false,
        rules: vec![ActionRule {
            id: "git".to_owned(),
            effect: ActionEffect::Allow,
            pattern: parse_rule_pattern("git *").expect("pattern"),
        }],
    };
    assert_eq!(
        evaluate_action(&command("/tmp/evil/git", &["status"]), &allow),
        ActionDecision::WillAsk
    );
}

#[test]
fn wrapper_options_cannot_hide_a_shell() {
    for spec in [
        command("caffeinate", &["-t", "5", "bash"]),
        command("sudo", &["--user", "root", "bash"]),
        command("env", &["-vS", "bash -c id"]),
        command("env", &["--split-string=bash -c id"]),
        command("time", &["-o", "f", "bash"]),
        command("xcrun", &["python3"]),
        command("uv", &["run", "python"]),
        command("nice", &["sudo", "find", ".", "-exec", "rm", "{}", ";"]),
    ] {
        assert!(is_restricted_command(&spec), "{spec:?}");
    }
    assert!(!is_restricted_command(&command(
        "sudo",
        &["-u", "root", "git", "status"]
    )));
}
