use std::fs;
use std::path::PathBuf;
use std::time::{SystemTime, UNIX_EPOCH};

use done_when_desktop_logic::{
    ActionDecision, ActionError, ActionRule, ActionRuleStore, ActionSource, ActionSpec,
    BlockedTarget, DEFAULT_BACKGROUND_COLOR, DEFAULT_OPACITY, DesktopHostError, OverlayError,
    OverlaySettings, actions_inventory, approve_action, authorize_action_execution, block_action,
    describe_action, evaluate_action, execute_action, is_restricted_command,
    load_action_rule_store, load_overlay_settings, reset_to_meeting_hud, save_action_rule_store,
    save_overlay_settings, set_allow_everything_checked, validate_summary_save_path,
};

fn temp_path(name: &str) -> PathBuf {
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    let path = std::env::temp_dir()
        .join(format!("done-when-desktop-logic-{nanos}"))
        .join(name);
    fs::create_dir_all(path.parent().expect("parent")).expect("create temp dir");
    path
}

fn command(program: &str, args: &[&str]) -> ActionSpec {
    ActionSpec::Command {
        program: program.to_owned(),
        args: args.iter().map(|arg| (*arg).to_owned()).collect(),
    }
}

fn approved(specs: &[&ActionSpec]) -> ActionRuleStore {
    let mut store = ActionRuleStore::default();
    for (index, spec) in specs.iter().enumerate() {
        approve_action(&mut store, format!("rule-{index}"), spec).expect("approve");
    }
    store
}

fn load_rules(json: &str) -> ActionRuleStore {
    let path = temp_path("rules.json");
    fs::write(&path, json).expect("write rules");
    let store = load_action_rule_store(&path).expect("load rules");
    let reloaded = load_action_rule_store(&path).expect("load upgraded rules");
    assert_eq!(
        store, reloaded,
        "upgraded rules must be saved once and stay"
    );
    let _ = fs::remove_file(&path);
    store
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

#[cfg(unix)]
#[test]
fn an_approval_covers_only_that_program_file_and_those_arguments() {
    let approved_echo = command("echo", &["*"]);
    let store = approved(&[&approved_echo]);

    assert_eq!(
        evaluate_action(&approved_echo, &store),
        ActionDecision::AllowedByRule,
        "a literal * argument can be approved like any other"
    );
    for other in [
        command("echo", &["hello"]),
        command("echo", &["*", "more"]),
        command("echo", &[]),
        command("/tmp/echo", &["*"]),
    ] {
        assert_eq!(evaluate_action(&other, &store), ActionDecision::WillAsk);
    }
}

#[cfg(unix)]
#[test]
fn always_allowing_a_shell_command_with_a_star_lets_that_command_run() {
    let spec = command("sh", &["-c", "ls *"]);
    let store = approved(&[&spec]);
    assert_eq!(
        evaluate_action(&spec, &store),
        ActionDecision::AllowedByRule
    );
    assert!(authorize_action_execution(&spec, &store, false, false).is_ok());
    assert_eq!(
        evaluate_action(&command("sh", &["-c", "ls -la"]), &store),
        ActionDecision::WillAsk,
        "literal * must not widen into a wildcard"
    );
}

#[test]
fn an_unknown_program_cannot_be_approved() {
    let mut store = ActionRuleStore::default();
    let spec = command("done-when-no-such-program", &[]);
    assert!(matches!(
        approve_action(&mut store, "r".to_owned(), &spec),
        Err(ActionError::ProgramNotFound { .. })
    ));
    assert!(store.rules.is_empty());
}

#[cfg(unix)]
#[test]
fn deny_wins_over_approval_and_allow_everything_at_any_path() {
    let push = command("sh", &["push", "--force"]);
    let mut store = approved(&[&push]);
    store.allow_everything = true;
    block_action(&mut store, "deny".to_owned(), &push).expect("block");

    assert_eq!(evaluate_action(&push, &store), ActionDecision::Blocked);
    assert_eq!(
        evaluate_action(&command("/opt/other/sh", &["push", "--force"]), &store),
        ActionDecision::Blocked
    );
    assert!(matches!(
        authorize_action_execution(&push, &store, true, true),
        Err(ActionError::Blocked)
    ));

    // Even when both an allow and a deny rule exist side-by-side, deny still wins.
    let combined = ActionRuleStore {
        allow_everything: true,
        rules: vec![
            ActionRule::Allow {
                id: "allow".to_owned(),
                action: push.resolved(),
            },
            ActionRule::Deny {
                id: "deny".to_owned(),
                target: BlockedTarget::Command {
                    program: "sh".to_owned(),
                    args: vec!["push".to_owned(), "--force".to_owned()],
                },
            },
        ],
    };
    assert_eq!(evaluate_action(&push, &combined), ActionDecision::Blocked);
}

#[cfg(unix)]
#[test]
fn allowing_a_blocked_action_replaces_its_block_or_names_the_wider_rule() {
    let spec = command("echo", &["hi"]);
    let mut store = ActionRuleStore::default();
    block_action(&mut store, "deny-1".to_owned(), &spec).expect("block");
    assert_eq!(evaluate_action(&spec, &store), ActionDecision::Blocked);

    approve_action(&mut store, "allow-1".to_owned(), &spec).expect("allow replaces exact block");
    assert_eq!(
        evaluate_action(&spec, &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(store.rules.len(), 1);

    store.rules.push(ActionRule::Deny {
        id: "wide".to_owned(),
        target: BlockedTarget::Program {
            program: "echo".to_owned(),
        },
    });
    let before = store.clone();
    let err = approve_action(&mut store, "allow-2".to_owned(), &spec)
        .expect_err("the wider deny rule still wins");
    assert!(
        matches!(err, ActionError::BlockedByOtherRule { ref pattern } if pattern == "echo with any arguments"),
        "{err}"
    );
    assert_eq!(store, before);
}

#[cfg(unix)]
#[test]
fn deny_rule_for_a_program_also_blocks_it_by_path_and_behind_wrappers() {
    let store = ActionRuleStore {
        allow_everything: true,
        rules: vec![ActionRule::Deny {
            id: "no-rm".to_owned(),
            target: BlockedTarget::Program {
                program: "rm".to_owned(),
            },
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

    // An allow rule never widens across paths or wrappers.
    let allow = approved(&[&command("echo", &["hi"])]);
    assert_eq!(
        evaluate_action(&command("/tmp/evil/echo", &["hi"]), &allow),
        ActionDecision::WillAsk
    );
    assert_eq!(
        evaluate_action(&command("env", &["echo", "hi"]), &allow),
        ActionDecision::WillAsk
    );
}

#[cfg(unix)]
#[test]
fn saved_wildcard_allow_rules_are_dropped_and_deny_rules_kept_strictly() {
    let store = load_rules(
        r#"{"allowEverything":false,"rules":[
            {"id":"a1","effect":"allow","pattern":{"kind":"command","program":"echo","argPatterns":["*"]}},
            {"id":"a2","effect":"allow","pattern":{"kind":"command","program":"echo","argPatterns":["hi"]}},
            {"id":"a3","effect":"allow","pattern":{"kind":"shortcut","pattern":"Weekly *"}},
            {"id":"a4","effect":"allow","pattern":{"kind":"exact","action":{"kind":"command","program":"echo","args":["*"]}}},
            {"id":"d1","effect":"deny","pattern":{"kind":"command","program":"rm","argPatterns":["*"]}},
            {"id":"d2","effect":"deny","pattern":{"kind":"shortcut","pattern":"Daily *"}}
        ]}"#,
    );
    let ids: Vec<&str> = store.rules.iter().map(ActionRule::id).collect();
    assert_eq!(ids, ["a2", "a4", "d1", "d2"]);
    assert_eq!(
        evaluate_action(&command("echo", &["hi"]), &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(
        evaluate_action(&command("echo", &["*"]), &store),
        ActionDecision::AllowedByRule
    );
    assert_eq!(
        evaluate_action(&command("echo", &["anything"]), &store),
        ActionDecision::WillAsk
    );
    for blocked in [
        command("rm", &["-rf", "/"]),
        command("/bin/rm", &["x"]),
        command("RM.exe", &[]),
        ActionSpec::Shortcut {
            name: "Weekly Notes".to_owned(),
        },
    ] {
        assert_eq!(evaluate_action(&blocked, &store), ActionDecision::Blocked);
    }
}

#[test]
fn a_wildcard_program_deny_rule_blocks_every_command() {
    let store = load_rules(
        r#"{"rules":[{"id":"d","effect":"deny","pattern":{"kind":"command","program":"py*"}}]}"#,
    );
    assert_eq!(
        evaluate_action(&command("echo", &["hi"]), &store),
        ActionDecision::Blocked
    );
}

#[test]
fn action_rule_store_round_trips_device_local_json() {
    let path = temp_path("rules/actions.json");
    let empty = load_action_rule_store(&path);
    assert!(matches!(empty, Ok(ref s) if !s.allow_everything && s.rules.is_empty()));

    let mut store = approved(&[&ActionSpec::Shortcut {
        name: "Weekly *".to_owned(),
    }]);
    block_action(&mut store, "deny".to_owned(), &command("git", &["push"])).expect("block");
    assert!(save_action_rule_store(&path, &store).is_ok());
    let loaded = load_action_rule_store(&path);
    assert!(matches!(loaded, Ok(ref s) if *s == store));

    if let Some(root) = path.parent().and_then(|p| p.parent()) {
        let _ = fs::remove_dir_all(root);
    }
}

#[cfg(unix)]
#[test]
fn inventory_shows_quoted_commands_rules_and_counts() {
    let source = |type_id: &str, slug: &str, spec: ActionSpec| ActionSource {
        type_id: type_id.to_owned(),
        type_title: type_id.to_uppercase(),
        section_slug: slug.to_owned(),
        section_title: slug.to_owned(),
        spec,
    };
    let hello = command("/bin/echo", &["hello world", "a;b"]);
    let push = command("git", &["push", "--force"]);
    let sources = [
        source("weekly", "hello", hello.clone()),
        source("weekly", "push", push.clone()),
        source(
            "daily",
            "notes",
            ActionSpec::Shortcut {
                name: "Notes".to_owned(),
            },
        ),
    ];
    let mut store = approved(&[&hello]);
    block_action(&mut store, "deny".to_owned(), &push).expect("block");

    let full = actions_inventory(&sources, &store, false);
    assert_eq!(
        (
            full.total_actions,
            full.allowed_count,
            full.blocked_count,
            full.will_ask_count
        ),
        (3, 1, 1, 1)
    );
    assert_eq!(full.groups.len(), 2);
    assert_eq!(
        full.groups[0].sections[0].items[0].display_command,
        r#"/bin/echo "hello world" "a;b""#
    );
    let rules: Vec<(&str, usize)> = full
        .rules
        .iter()
        .map(|rule| (rule.display.as_str(), rule.matched_count))
        .collect();
    assert_eq!(
        rules,
        [
            (r#"/bin/echo "hello world" "a;b""#, 1),
            ("git push --force", 1)
        ]
    );

    let filtered = actions_inventory(&sources, &store, true);
    assert_eq!(filtered.total_actions, 3);
    assert_eq!(filtered.groups.len(), 1);
    assert_eq!(filtered.groups[0].type_id, "daily");
}

#[cfg(unix)]
#[test]
fn shell_metacharacter_stays_one_literal_argument() {
    let output = execute_action(&command("echo", &["hello; echo pwned"]))
        .expect("echo should succeed on unix");
    assert!(output.success);
    assert_eq!(output.exit_code, Some(0));
    assert_eq!(output.stdout.trim_end(), "hello; echo pwned");
}

#[cfg(not(target_os = "macos"))]
#[test]
fn shortcuts_return_unsupported_off_macos() {
    assert!(matches!(
        execute_action(&ActionSpec::Shortcut {
            name: "Weekly Sync".to_owned(),
        }),
        Err(ActionError::UnsupportedPlatform { .. })
    ));
}

#[test]
fn wire_contract_rejects_snake_case_and_unknown_fields_fail_closed() {
    for bad_rule in [
        r#"{"id":"r1","effect":"allow","action":{"kind":"shortcut","name":"Daily"},"extra":1}"#,
        r#"{"id":"r1","effect":"allow","target":{"kind":"everyCommand"}}"#,
    ] {
        assert!(
            serde_json::from_str::<ActionRule>(bad_rule).is_err(),
            "{bad_rule}"
        );
    }
    for bad_store in [
        r#"{"allow_everything":true,"rules":[]}"#,
        r#"{"rules":[{"id":"r1","effect":"allow"}]}"#,
    ] {
        let path = temp_path("bad-rules.json");
        fs::write(&path, bad_store).expect("write");
        assert!(load_action_rule_store(&path).is_err(), "{bad_store}");
        let _ = fs::remove_file(&path);
    }
    let extra_spec_field = r#"{"kind":"command","program":"git","args":["status"],"shell":true}"#;
    assert!(serde_json::from_str::<ActionSpec>(extra_spec_field).is_err());
    let snake_overlay = r##"{"background_color":"#0d1117","opacity":100,"always_on_top":false,"click_through":false}"##;
    assert!(serde_json::from_str::<OverlaySettings>(snake_overlay).is_err());
}

#[test]
fn running_needs_an_approval_or_a_confirmed_run_once() {
    let store = ActionRuleStore::default();
    assert!(matches!(
        authorize_action_execution(&command("  ", &[]), &store, true, true),
        Err(ActionError::EmptyProgram)
    ));
    assert!(matches!(
        authorize_action_execution(
            &ActionSpec::Shortcut {
                name: " ".to_owned()
            },
            &store,
            true,
            true
        ),
        Err(ActionError::EmptyShortcut)
    ));

    let status = command("git", &["status"]);
    for (allow_once, confirmed) in [(false, false), (true, false), (false, true)] {
        assert!(matches!(
            authorize_action_execution(&status, &store, allow_once, confirmed),
            Err(ActionError::ConfirmationRequired)
        ));
    }
    assert!(authorize_action_execution(&status, &store, true, true).is_ok());
}

#[test]
fn allow_everything_needs_confirmation_to_enable() {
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
        let spec = command(program, args);
        assert_eq!(
            evaluate_action(&spec, &allow_all_store),
            ActionDecision::WillAsk,
            "allow_everything must not auto-allow {program} {args:?}"
        );
        assert!(
            matches!(
                authorize_action_execution(&spec, &allow_all_store, false, false),
                Err(ActionError::ConfirmationRequired)
            ),
            "auto-run must be refused for {program} {args:?}"
        );
        assert!(
            authorize_action_execution(&spec, &allow_all_store, true, true).is_ok(),
            "confirmed Run once must succeed for {program} {args:?}"
        );
    }

    // Benign non-interpreter commands wrapped with env remain allowed under allow_everything.
    assert_eq!(
        evaluate_action(
            &command("env", &["GIT_PAGER=cat", "git", "status"]),
            &allow_all_store
        ),
        ActionDecision::AllowedByRule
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

#[cfg(unix)]
#[test]
fn the_shown_command_is_the_program_file_with_every_argument_unambiguous() {
    let store = ActionRuleStore::default();
    let script = describe_action(
        &command("/bin/sh", &["-c", "echo \"hello world\"; rm -f /tmp/x"]),
        &store,
    );
    assert_eq!(script.decision, ActionDecision::WillAsk);
    assert_eq!(
        script.display_command,
        r#"/bin/sh -c "echo \"hello world\"; rm -f /tmp/x""#
    );

    let found = describe_action(&command("sh", &["", "a;b", "$HOME", "plain"]), &store);
    assert!(found.display_command.starts_with('/'), "{found:?}");
    assert!(
        found
            .display_command
            .ends_with(r#"/sh "" "a;b" "$HOME" plain"#),
        "{found:?}"
    );

    let hidden = describe_action(&command("/bin/sh", &["a\u{202e}b\u{1b}"]), &store);
    assert_eq!(hidden.display_command, r#"/bin/sh "a\u{202e}b\u{1b}""#);

    let edge_specs = [
        command("rm", &["-rf", "/tmp/my notes", "~/x"]),
        command("echo", &["\u{a0}", "\u{200b}", "\u{1b}[2J"]),
        command("shortcut:", &["Weekly"]),
        ActionSpec::Shortcut {
            name: " \"odd\\ name\u{200f}".to_owned(),
        },
    ];
    for spec in &edge_specs {
        let shown = describe_action(spec, &store).display_command;
        assert!(
            shown.chars().all(|ch| ch.is_ascii_graphic() || ch == ' '),
            "invisible characters must be written out: {shown:?}"
        );
    }
    assert_eq!(
        command("rm", &["-rf", "/tmp/my notes", "~/x"]).display_command(),
        r#"rm -rf "/tmp/my notes" "~/x""#
    );
}
