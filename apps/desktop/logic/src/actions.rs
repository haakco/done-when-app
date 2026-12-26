//! Device-local action allow/deny rules, inventory, and shell-free execution (K4b).

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use done_when_core::MachineAction;
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Prefix marking a shortcut rule pattern in `parse_rule_pattern`.
const SHORTCUT_PREFIX: &str = "shortcut:";

/// Prefix marking a rule that matches one exact action, where `*` is an ordinary character.
const EXACT_PREFIX: &str = "exactly:";

/// Shell interpreters blocked from automatic/wildcard execution unless explicitly allowed.
const SHELL_INTERPRETERS: &[&str] = &[
    "sh",
    "bash",
    "rbash",
    "zsh",
    "dash",
    "ash",
    "ksh",
    "mksh",
    "csh",
    "tcsh",
    "fish",
    "cmd",
    "powershell",
    "pwsh",
    "nu",
    "elvish",
    "ion",
    "osh",
    "ysh",
];

/// Script interpreters and code-execution launchers treated like shells for rule safety.
const SCRIPT_INTERPRETERS: &[&str] = &[
    "python",
    "python2",
    "python3",
    "pypy",
    "pypy3",
    "node",
    "nodejs",
    "deno",
    "bun",
    "perl",
    "perl5",
    "ruby",
    "irb",
    "php",
    "lua",
    "luajit",
    "awk",
    "gawk",
    "mawk",
    "nawk",
    "tclsh",
    "wish",
    "rscript",
    "osascript",
    "wscript",
    "cscript",
    "mshta",
    "rundll32",
    "expect",
    "groovy",
    "jjs",
    "jshell",
    "xargs",
    "watch",
    "eval",
    "su",
    "runuser",
    "npx",
    "pnpx",
    "bunx",
    "uvx",
];

/// Programs that run the command given in their arguments.
const COMMAND_WRAPPERS: &[&str] = &[
    "env",
    "nohup",
    "setsid",
    "command",
    "exec",
    "time",
    "caffeinate",
    "nice",
    "ionice",
    "stdbuf",
    "sudo",
    "doas",
    "timeout",
    "arch",
    "busybox",
    "toybox",
    "xcrun",
    "uv",
];

/// Versioned script interpreter name prefixes (e.g. `python3.12`, `perl5.38`, `ruby3.3`).
const VERSIONED_INTERPRETER_PREFIXES: &[&str] = &["python", "perl", "ruby", "php", "lua", "node"];

/// Errors raised while parsing, storing, or executing desktop actions.
#[derive(Debug, Error)]
pub enum ActionError {
    #[error("Invalid action: command program must not be empty.")]
    EmptyProgram,
    #[error("Invalid action: shortcut name must not be empty.")]
    EmptyShortcut,
    #[error("Invalid rule: action rule pattern must not be empty.")]
    EmptyPattern,
    #[error("Invalid action: {0}")]
    InvalidSpec(String),
    #[error("Blocked: action is denied by a device-local deny rule.")]
    Blocked,
    #[error("Confirmation required: approve this action before running it.")]
    ConfirmationRequired,
    #[error(
        "Blocked: shell or interpreter {program:?} requires explicit confirmation or an exact device-local allow rule."
    )]
    ShellInterpreterNotAllowed { program: String },
    #[error("Still blocked by the deny rule `{pattern}`. Delete that rule first.")]
    BlockedByOtherRule { pattern: String },
    #[error("This pattern does not match the action you are approving.")]
    PatternDoesNotMatch,
    #[error(
        "Shells and interpreters can only be always allowed with an exact command, without `*`."
    )]
    WildcardInterpreterRule,
    #[error("Unsupported: {action} is not supported on this platform.")]
    UnsupportedPlatform { action: &'static str },
    #[error("Failed to access action rules file {path}: {source}")]
    Io {
        path: PathBuf,
        #[source]
        source: std::io::Error,
    },
    #[error("Failed to parse or encode action rules file {path}: {source}")]
    Json {
        path: PathBuf,
        #[source]
        source: serde_json::Error,
    },
    #[error("Execution failed: could not execute program {program:?}: {source}")]
    Spawn {
        program: String,
        #[source]
        source: std::io::Error,
    },
}

/// Concrete action declared by a `kind: machineAction` meeting section.
#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum ActionSpec {
    Shortcut { name: String },
    Command { program: String, args: Vec<String> },
}

impl ActionSpec {
    /// Converts a core template `MachineAction` into a desktop `ActionSpec`.
    #[must_use]
    pub fn from_machine_action(action: &MachineAction) -> Self {
        match action {
            MachineAction::Shortcut { shortcut } => Self::Shortcut {
                name: shortcut.clone(),
            },
            MachineAction::Command { command } => Self::Command {
                program: command.program.clone(),
                args: command.args.clone(),
            },
        }
    }

    /// Formats the action for display in prompts and the Actions list,
    /// quoting arguments that contain whitespace, quotes, or shell metacharacters.
    #[must_use]
    pub fn display_command(&self) -> String {
        match self {
            Self::Shortcut { name } => {
                format!("{SHORTCUT_PREFIX} {}", format_shortcut_name(name))
            }
            Self::Command { program, args } => {
                let mut parts = Vec::with_capacity(args.len() + 1);
                parts.push(format_program_token(program));
                for arg in args {
                    parts.push(format_display_token(arg));
                }
                parts.join(" ")
            }
        }
    }
}

/// Returns the "always allow" pattern text offered for `spec`. It parses back to a rule that
/// matches only this command, and is never a wildcard.
#[must_use]
pub fn suggest_allow_pattern(spec: &ActionSpec) -> String {
    let command = spec.display_command();
    if command.contains('*') {
        format!("{EXACT_PREFIX} {command}")
    } else {
        command
    }
}

/// Effect of a saved allow/deny rule.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ActionEffect {
    Allow,
    Deny,
}

/// Decision computed by evaluating an `ActionSpec` against device-local rules.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ActionDecision {
    AllowedByRule,
    WillAsk,
    Blocked,
}

/// One exact action, or a `*`-wildcard pattern matched token-by-token against an `ActionSpec`.
#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum ActionPattern {
    /// Matches this action and nothing else; `*` is an ordinary character here.
    Exact {
        action: ActionSpec,
    },
    Shortcut {
        pattern: String,
    },
    Command {
        program: String,
        #[serde(default)]
        arg_patterns: Vec<String>,
    },
}

impl ActionPattern {
    /// Returns `true` when this pattern matches `spec` token-by-token.
    #[must_use]
    pub fn matches(&self, spec: &ActionSpec) -> bool {
        match (self, spec) {
            (Self::Exact { action }, spec) => action == spec,
            (Self::Shortcut { pattern }, ActionSpec::Shortcut { name }) => {
                wildcard_match(pattern, name)
            }
            (
                Self::Command {
                    program: pat_program,
                    arg_patterns,
                },
                ActionSpec::Command { program, args },
            ) => wildcard_match(pat_program, program) && match_args(arg_patterns, args),
            _ => false,
        }
    }

    /// Formats the pattern for display in rules views, preserving standalone `*` wildcards
    /// while quoting arguments that contain whitespace, quotes, or shell metacharacters.
    #[must_use]
    pub fn display_pattern(&self) -> String {
        match self {
            Self::Exact { action } => format!("{EXACT_PREFIX} {}", action.display_command()),
            Self::Shortcut { pattern } => {
                format!("{SHORTCUT_PREFIX} {}", format_shortcut_name(pattern))
            }
            Self::Command {
                program,
                arg_patterns,
            } => {
                let mut parts = Vec::with_capacity(arg_patterns.len() + 1);
                parts.push(if program == "*" {
                    "*".to_owned()
                } else {
                    format_program_token(program)
                });
                for pat in arg_patterns {
                    parts.push(format_pattern_token(pat));
                }
                parts.join(" ")
            }
        }
    }
}

/// Single saved device-local action rule.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ActionRule {
    pub id: String,
    pub effect: ActionEffect,
    pub pattern: ActionPattern,
}

/// Per-device store of allow/deny rules. Never synced from Done When servers.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ActionRuleStore {
    #[serde(default)]
    pub allow_everything: bool,
    #[serde(default)]
    pub rules: Vec<ActionRule>,
}

/// Loads device-local action rules from JSON; returns an empty default store when missing.
pub fn load_action_rule_store(path: &Path) -> Result<ActionRuleStore, ActionError> {
    let content = match fs::read_to_string(path) {
        Ok(text) => text,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
            return Ok(ActionRuleStore::default());
        }
        Err(source) => {
            return Err(ActionError::Io {
                path: path.to_path_buf(),
                source,
            });
        }
    };

    serde_json::from_str(&content).map_err(|source| ActionError::Json {
        path: path.to_path_buf(),
        source,
    })
}

/// Writes device-local action rules to JSON, creating parent directories as needed.
pub fn save_action_rule_store(path: &Path, store: &ActionRuleStore) -> Result<(), ActionError> {
    if let Some(parent) = path.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent).map_err(|source| ActionError::Io {
            path: parent.to_path_buf(),
            source,
        })?;
    }

    let json = serde_json::to_string_pretty(store).map_err(|source| ActionError::Json {
        path: path.to_path_buf(),
        source,
    })?;
    fs::write(path, json).map_err(|source| ActionError::Io {
        path: path.to_path_buf(),
        source,
    })
}

/// Evaluates an action against device-local rules.
///
/// Precedence:
/// 1. Any matching `Deny` rule -> `Blocked` (wins over allow rules and `allow_everything`). A
///    deny rule naming a bare program also blocks it by path and behind wrappers such as `sudo`.
/// 2. Shell/interpreter commands (including wrapped invocations such as `env bash -c` or
///    `python3 -c`) require an **exact** (wildcard-free) `Allow` rule to return
///    `AllowedByRule`; otherwise they return `WillAsk` (never auto-allowed by wildcards or
///    `allow_everything`).
/// 3. For other actions: any matching `Allow` rule or `store.allow_everything` -> `AllowedByRule`.
/// 4. Otherwise -> `WillAsk`.
#[must_use]
pub fn evaluate_action(spec: &ActionSpec, store: &ActionRuleStore) -> ActionDecision {
    let mut allowed = false;
    for rule in &store.rules {
        match rule.effect {
            ActionEffect::Deny if deny_matches(&rule.pattern, spec) => {
                return ActionDecision::Blocked;
            }
            ActionEffect::Allow if rule.pattern.matches(spec) => allowed = true,
            ActionEffect::Deny | ActionEffect::Allow => {}
        }
    }

    if is_restricted_command(spec) {
        return if has_exact_allow_rule(spec, store) {
            ActionDecision::AllowedByRule
        } else {
            ActionDecision::WillAsk
        };
    }

    if allowed || store.allow_everything {
        ActionDecision::AllowedByRule
    } else {
        ActionDecision::WillAsk
    }
}

/// Validates that an `ActionSpec` has a non-empty target and no NUL bytes.
pub fn validate_action_spec(spec: &ActionSpec) -> Result<(), ActionError> {
    match spec {
        ActionSpec::Shortcut { name } => {
            if name.trim().is_empty() {
                return Err(ActionError::EmptyShortcut);
            }
            if name.contains('\0') {
                return Err(ActionError::InvalidSpec(
                    "shortcut name must not contain NUL bytes".to_owned(),
                ));
            }
            Ok(())
        }
        ActionSpec::Command { program, args } => {
            if program.trim().is_empty() {
                return Err(ActionError::EmptyProgram);
            }
            if program.contains('\0') {
                return Err(ActionError::InvalidSpec(
                    "command program must not contain NUL bytes".to_owned(),
                ));
            }
            if args.iter().any(|arg| arg.contains('\0')) {
                return Err(ActionError::InvalidSpec(
                    "command arguments must not contain NUL bytes".to_owned(),
                ));
            }
            Ok(())
        }
    }
}

/// Returns `true` when `program` refers to a shell or script interpreter binary.
#[must_use]
pub fn is_shell_interpreter(program: &str) -> bool {
    let Some(stem) = normalized_program_stem(program) else {
        return false;
    };
    is_restricted_stem(&stem)
}

/// Returns `true` when `spec` invokes a shell, script interpreter, or wrapper around one
/// (for example `env sh -c`, `env bash -c`, `python3 -c`, `node -e`, `perl -e`, `ruby -e`,
/// `osascript -e`, `powershell -Command`).
#[must_use]
pub fn is_restricted_command(spec: &ActionSpec) -> bool {
    match spec {
        ActionSpec::Command { program, args } => {
            restricted_interpreter_name(program, args).is_some()
        }
        ActionSpec::Shortcut { .. } => false,
    }
}

/// Returns the shell or interpreter that `program` with `args` would run, directly or through a
/// wrapper such as `env`, `sudo`, `xcrun` or `find -exec`.
#[must_use]
pub fn restricted_interpreter_name(program: &str, args: &[String]) -> Option<String> {
    possible_invocations(program, args)
        .into_iter()
        .find(|(name, rest)| is_restricted_invocation(name, rest))
        .map(|(name, _)| name.to_owned())
}

/// The command itself and, for a wrapper, every argument position that could start the wrapped
/// command. Wrapper options are not interpreted, so an unknown option can never hide a command.
fn possible_invocations<'a>(program: &'a str, args: &'a [String]) -> Vec<(&'a str, &'a [String])> {
    let mut found = vec![(program, args)];
    let is_wrapper = normalized_program_stem(program)
        .is_some_and(|stem| COMMAND_WRAPPERS.contains(&stem.as_str()));
    if is_wrapper {
        found.extend(
            args.iter()
                .enumerate()
                .map(|(index, arg)| (arg.as_str(), &args[index + 1..])),
        );
    }
    found
}

fn is_restricted_invocation(program: &str, args: &[String]) -> bool {
    let Some(stem) = normalized_program_stem(program) else {
        return false;
    };
    match stem.as_str() {
        "find" => args
            .iter()
            .any(|a| matches!(a.as_str(), "-exec" | "-execdir" | "-ok" | "-okdir")),
        "script" => args.iter().any(|a| a == "-c" || a.starts_with("--command")),
        // `env -S` builds a command line from one string, including variables.
        "env" => args.iter().any(|a| is_env_split_string_flag(a)),
        "uv" => args.iter().any(|a| a == "run"),
        other => is_restricted_stem(other),
    }
}

fn is_env_split_string_flag(arg: &str) -> bool {
    if let Some(long) = arg.strip_prefix("--") {
        // GNU `env` accepts any unambiguous abbreviation of `--split-string`.
        let name = long.split('=').next().unwrap_or(long);
        return !name.is_empty() && "split-string".starts_with(name);
    }
    arg.strip_prefix('-')
        .is_some_and(|flags| flags.contains('S'))
}

/// Deny rules fail closed: a bare program name also matches that program by path, and the
/// command inside a wrapper is checked as well.
fn deny_matches(pattern: &ActionPattern, spec: &ActionSpec) -> bool {
    if pattern.matches(spec) {
        return true;
    }
    let ActionSpec::Command { program, args } = spec else {
        return false;
    };
    possible_invocations(program, args)
        .into_iter()
        .any(|(name, rest)| match pattern {
            ActionPattern::Exact {
                action:
                    ActionSpec::Command {
                        program: denied,
                        args: denied_args,
                    },
            } => rest == denied_args.as_slice() && denied_program_matches(denied, name, str::eq),
            ActionPattern::Command {
                program: denied,
                arg_patterns,
            } => {
                match_args(arg_patterns, rest)
                    && denied_program_matches(denied, name, wildcard_match)
            }
            ActionPattern::Exact { .. } | ActionPattern::Shortcut { .. } => false,
        })
}

fn denied_program_matches(denied: &str, program: &str, eq: fn(&str, &str) -> bool) -> bool {
    if eq(denied, program) {
        return true;
    }
    if denied.contains(['/', '\\']) {
        return false;
    }
    match (
        normalized_program_stem(denied),
        normalized_program_stem(program),
    ) {
        (Some(denied), Some(program)) => eq(&denied, &program),
        _ => false,
    }
}

fn normalized_program_stem(program: &str) -> Option<String> {
    let trimmed = program.trim();
    if trimmed.is_empty() {
        return None;
    }
    let leaf = trimmed.rsplit(['/', '\\']).next().unwrap_or(trimmed);
    let lower = leaf.to_ascii_lowercase();
    let stem = lower
        .strip_suffix(".exe")
        .or_else(|| lower.strip_suffix(".cmd"))
        .or_else(|| lower.strip_suffix(".bat"))
        .or_else(|| lower.strip_suffix(".com"))
        .or_else(|| lower.strip_suffix(".ps1"))
        .or_else(|| lower.strip_suffix(".sh"))
        .unwrap_or(&lower);
    Some(stem.to_owned())
}

fn is_restricted_stem(stem: &str) -> bool {
    if SHELL_INTERPRETERS.contains(&stem) || SCRIPT_INTERPRETERS.contains(&stem) {
        return true;
    }
    for prefix in VERSIONED_INTERPRETER_PREFIXES {
        if let Some(rest) = stem.strip_prefix(prefix)
            && !rest.is_empty()
            && rest.chars().all(|c| c.is_ascii_digit() || c == '.')
        {
            return true;
        }
    }
    false
}

fn is_exact_pattern(pattern: &ActionPattern) -> bool {
    match pattern {
        ActionPattern::Exact { .. } => true,
        ActionPattern::Command {
            program,
            arg_patterns,
        } => !program.contains('*') && arg_patterns.iter().all(|arg| !arg.contains('*')),
        ActionPattern::Shortcut { pattern } => !pattern.contains('*'),
    }
}

fn has_exact_allow_rule(spec: &ActionSpec, store: &ActionRuleStore) -> bool {
    store.rules.iter().any(|rule| {
        rule.effect == ActionEffect::Allow
            && is_exact_pattern(&rule.pattern)
            && rule.pattern.matches(spec)
    })
}

/// Validates and authorizes executing `spec` against `store`, failing closed on
/// invalid specs, deny rules, unapproved shell/interpreter commands, or missing confirmation.
///
/// Confirmed one-time approval (`allow_once == true && confirmed == true`) permits executing
/// a shell or interpreter command once (unless blocked by a `Deny` rule), whereas automatic
/// execution via `allow_everything` or wildcard rules (such as `bash *`) is always refused.
pub fn authorize_action_execution(
    spec: &ActionSpec,
    store: &ActionRuleStore,
    allow_once: bool,
    confirmed: bool,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    let decision = evaluate_action(spec, store);
    if decision == ActionDecision::Blocked {
        return Err(ActionError::Blocked);
    }
    if let ActionSpec::Command { program, args } = spec
        && let Some(restricted) = restricted_interpreter_name(program, args)
    {
        if has_exact_allow_rule(spec, store) || (allow_once && confirmed) {
            return Ok(());
        }
        if allow_once && !confirmed {
            return Err(ActionError::ConfirmationRequired);
        }
        return Err(ActionError::ShellInterpreterNotAllowed {
            program: restricted,
        });
    }
    if decision == ActionDecision::WillAsk && !(allow_once && confirmed) {
        return Err(ActionError::ConfirmationRequired);
    }
    Ok(())
}

/// Updates `store.allow_everything`, requiring `confirmed == true` when enabling.
pub fn set_allow_everything_checked(
    store: &mut ActionRuleStore,
    enabled: bool,
    confirmed: bool,
) -> Result<(), ActionError> {
    if enabled && !confirmed {
        return Err(ActionError::ConfirmationRequired);
    }
    store.allow_everything = enabled;
    Ok(())
}

/// Sets the saved decision for exactly `spec`, replacing any earlier decision for it.
///
/// Fails without changing `store` when a wider deny rule would still block an allowed action.
pub fn set_action_decision(
    store: &mut ActionRuleStore,
    spec: &ActionSpec,
    effect: ActionEffect,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    let mut next = store.clone();
    next.rules
        .retain(|rule| !(is_exact_pattern(&rule.pattern) && rule.pattern.matches(spec)));
    if effect == ActionEffect::Allow
        && let Some(rule) = next
            .rules
            .iter()
            .find(|rule| rule.effect == ActionEffect::Deny && deny_matches(&rule.pattern, spec))
    {
        return Err(ActionError::BlockedByOtherRule {
            pattern: rule.pattern.display_pattern(),
        });
    }
    push_rule(
        &mut next,
        effect,
        ActionPattern::Exact {
            action: spec.clone(),
        },
    );
    *store = next;
    Ok(())
}

/// Saves the pattern a person typed while approving `spec` as an allow rule.
pub fn allow_matching_pattern(
    store: &mut ActionRuleStore,
    spec: &ActionSpec,
    pattern_text: &str,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    let pattern = parse_rule_pattern(pattern_text)?;
    if !pattern.matches(spec) {
        return Err(ActionError::PatternDoesNotMatch);
    }
    if is_restricted_command(spec) && !is_exact_pattern(&pattern) {
        return Err(ActionError::WildcardInterpreterRule);
    }
    push_rule(store, ActionEffect::Allow, pattern);
    Ok(())
}

fn push_rule(store: &mut ActionRuleStore, effect: ActionEffect, pattern: ActionPattern) {
    let exists = store
        .rules
        .iter()
        .any(|rule| rule.effect == effect && rule.pattern == pattern);
    if exists {
        return;
    }
    let mut number = store.rules.len() + 1;
    while store
        .rules
        .iter()
        .any(|rule| rule.id == format!("rule-{number}"))
    {
        number += 1;
    }
    store.rules.push(ActionRule {
        id: format!("rule-{number}"),
        effect,
        pattern,
    });
}

/// Parses a human-entered pattern such as `"shortcut: Weekly *"`, `"git *"` or
/// `"exactly: rm *"`, where `exactly:` turns `*` into an ordinary character.
pub fn parse_rule_pattern(input: &str) -> Result<ActionPattern, ActionError> {
    let trimmed = input.trim();
    if trimmed.is_empty() {
        return Err(ActionError::EmptyPattern);
    }
    if let Some(rest) = strip_prefix_ignore_ascii_case(trimmed, EXACT_PREFIX) {
        return Ok(ActionPattern::Exact {
            action: parse_action_text(rest.trim())?,
        });
    }
    Ok(match parse_action_text(trimmed)? {
        ActionSpec::Shortcut { name } => ActionPattern::Shortcut { pattern: name },
        ActionSpec::Command { program, args } => ActionPattern::Command {
            program,
            arg_patterns: args,
        },
    })
}

/// Reads the text written by [`ActionSpec::display_command`].
fn parse_action_text(text: &str) -> Result<ActionSpec, ActionError> {
    if let Some(rest) = strip_prefix_ignore_ascii_case(text, SHORTCUT_PREFIX) {
        let rest = rest.trim();
        let name = match split_tokens(rest).as_slice() {
            [only] if rest.starts_with('"') => only.clone(),
            _ => rest.to_owned(),
        };
        if name.is_empty() {
            return Err(ActionError::EmptyShortcut);
        }
        return Ok(ActionSpec::Shortcut { name });
    }

    let mut tokens = split_tokens(text).into_iter();
    let Some(program) = tokens.next() else {
        return Err(ActionError::EmptyPattern);
    };
    if program.is_empty() {
        return Err(ActionError::EmptyProgram);
    }
    Ok(ActionSpec::Command {
        program,
        args: tokens.collect(),
    })
}

/// What the confirmation dialog needs to show about one action.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionReview {
    pub decision: ActionDecision,
    pub display_command: String,
    pub suggested_pattern: String,
}

/// Describes `spec` for the confirmation dialog.
#[must_use]
pub fn review_action(spec: &ActionSpec, store: &ActionRuleStore) -> ActionReview {
    ActionReview {
        decision: evaluate_action(spec, store),
        display_command: spec.display_command(),
        suggested_pattern: suggest_allow_pattern(spec),
    }
}

/// A meeting type whose action buttons are listed on the Actions screen.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ActionInventorySource {
    pub type_id: String,
    pub type_title: String,
    pub sections: Vec<ActionInventorySection>,
}

/// One `kind: machineAction` section of an [`ActionInventorySource`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ActionInventorySection {
    pub slug: String,
    pub title: String,
    pub machine_action: MachineAction,
}

/// One action button entry inside the Actions inventory screen.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionInventoryItem {
    pub type_id: String,
    pub section_slug: String,
    pub section_title: String,
    pub label: String,
    pub spec: ActionSpec,
    pub display_command: String,
    pub decision: ActionDecision,
}

/// Section-level grouping of action buttons inside a meeting type.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionSectionGroup {
    pub section_slug: String,
    pub section_title: String,
    pub items: Vec<ActionInventoryItem>,
}

/// Meeting-type grouping of action buttons in the Actions list.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionTypeGroup {
    pub type_id: String,
    pub type_title: String,
    pub sections: Vec<ActionSectionGroup>,
}

/// Display text of a saved rule and the number of action buttons it matches.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionRuleCoverage {
    pub rule_id: String,
    pub label: String,
    pub matched_count: usize,
}

/// Complete Actions inventory with rule coverage counts and decision summary totals.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionsInventory {
    pub groups: Vec<ActionTypeGroup>,
    pub rule_coverage: Vec<ActionRuleCoverage>,
    pub total_actions: usize,
    pub will_ask_count: usize,
    pub blocked_count: usize,
    pub allowed_count: usize,
}

/// Builds the grouped Actions inventory across all supplied meeting types.
#[must_use]
pub fn actions_inventory(
    sources: &[ActionInventorySource],
    store: &ActionRuleStore,
    only_will_ask: bool,
) -> ActionsInventory {
    let mut all_specs = Vec::new();
    let mut groups = Vec::new();
    let mut total_actions = 0;
    let mut will_ask_count = 0;
    let mut blocked_count = 0;
    let mut allowed_count = 0;

    for source in sources {
        let mut sections = Vec::new();
        for section in &source.sections {
            let spec = ActionSpec::from_machine_action(&section.machine_action);
            let decision = evaluate_action(&spec, store);
            total_actions += 1;
            match decision {
                ActionDecision::WillAsk => will_ask_count += 1,
                ActionDecision::Blocked => blocked_count += 1,
                ActionDecision::AllowedByRule => allowed_count += 1,
            }
            all_specs.push(spec.clone());

            if only_will_ask && decision != ActionDecision::WillAsk {
                continue;
            }

            let item = ActionInventoryItem {
                type_id: source.type_id.clone(),
                section_slug: section.slug.clone(),
                section_title: section.title.clone(),
                label: section.title.clone(),
                display_command: spec.display_command(),
                spec,
                decision,
            };
            sections.push(ActionSectionGroup {
                section_slug: section.slug.clone(),
                section_title: section.title.clone(),
                items: vec![item],
            });
        }

        if !sections.is_empty() {
            groups.push(ActionTypeGroup {
                type_id: source.type_id.clone(),
                type_title: source.type_title.clone(),
                sections,
            });
        }
    }

    let rule_coverage = store
        .rules
        .iter()
        .map(|rule| ActionRuleCoverage {
            rule_id: rule.id.clone(),
            label: rule.pattern.display_pattern(),
            matched_count: all_specs
                .iter()
                .filter(|spec| match rule.effect {
                    ActionEffect::Deny => deny_matches(&rule.pattern, spec),
                    ActionEffect::Allow => rule.pattern.matches(spec),
                })
                .count(),
        })
        .collect();

    ActionsInventory {
        groups,
        rule_coverage,
        total_actions,
        will_ask_count,
        blocked_count,
        allowed_count,
    }
}

/// Result captured from executing a command or macOS Shortcut.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionExecutionResult {
    pub exit_code: Option<i32>,
    pub stdout: String,
    pub stderr: String,
    pub success: bool,
}

/// Executes `program` with `args` directly via `std::process::Command` with NO shell.
pub fn execute_command(
    program: &str,
    args: &[String],
) -> Result<ActionExecutionResult, ActionError> {
    if program.trim().is_empty() {
        return Err(ActionError::EmptyProgram);
    }

    let output = Command::new(program)
        .args(args)
        .output()
        .map_err(|source| ActionError::Spawn {
            program: program.to_owned(),
            source,
        })?;

    Ok(ActionExecutionResult {
        exit_code: output.status.code(),
        stdout: String::from_utf8_lossy(&output.stdout).into_owned(),
        stderr: String::from_utf8_lossy(&output.stderr).into_owned(),
        success: output.status.success(),
    })
}

/// Executes a named macOS Shortcut via `shortcuts run <name>`; unsupported elsewhere.
pub fn execute_shortcut(name: &str) -> Result<ActionExecutionResult, ActionError> {
    if name.trim().is_empty() {
        return Err(ActionError::EmptyShortcut);
    }
    #[cfg(target_os = "macos")]
    {
        execute_command("shortcuts", &["run".to_owned(), name.to_owned()])
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = name;
        Err(ActionError::UnsupportedPlatform {
            action: "macOS Shortcuts",
        })
    }
}

/// Dispatches an `ActionSpec` to either `execute_command` or `execute_shortcut`.
pub fn execute_action(spec: &ActionSpec) -> Result<ActionExecutionResult, ActionError> {
    match spec {
        ActionSpec::Command { program, args } => execute_command(program, args),
        ActionSpec::Shortcut { name } => execute_shortcut(name),
    }
}

fn match_args(patterns: &[String], args: &[String]) -> bool {
    if let Some((last, prefix)) = patterns.split_last()
        && last == "*"
    {
        if args.len() < prefix.len() {
            return false;
        }
        return prefix
            .iter()
            .zip(args.iter())
            .all(|(pat, arg)| wildcard_match(pat, arg));
    }

    if patterns.len() != args.len() {
        return false;
    }
    patterns
        .iter()
        .zip(args.iter())
        .all(|(pat, arg)| wildcard_match(pat, arg))
}

fn wildcard_match(pattern: &str, text: &str) -> bool {
    let pat: Vec<char> = pattern.chars().collect();
    let txt: Vec<char> = text.chars().collect();
    let mut p = 0;
    let mut t = 0;
    let mut star_p: Option<usize> = None;
    let mut star_t = 0;

    while t < txt.len() {
        if p < pat.len() && pat[p] == '*' {
            star_p = Some(p);
            star_t = t;
            p += 1;
        } else if p < pat.len() && pat[p] == txt[t] {
            p += 1;
            t += 1;
        } else if let Some(sp) = star_p {
            p = sp + 1;
            star_t += 1;
            t = star_t;
        } else {
            return false;
        }
    }

    while p < pat.len() && pat[p] == '*' {
        p += 1;
    }
    p == pat.len()
}

fn strip_prefix_ignore_ascii_case<'a>(input: &'a str, prefix: &str) -> Option<&'a str> {
    let head = input.get(..prefix.len())?;
    if head.eq_ignore_ascii_case(prefix) {
        input.get(prefix.len()..)
    } else {
        None
    }
}

fn split_tokens(input: &str) -> Vec<String> {
    let mut tokens = Vec::new();
    let mut current = String::new();
    let mut quote: Option<char> = None;
    let mut in_token = false;
    let mut chars = input.chars();

    while let Some(ch) = chars.next() {
        match quote {
            Some('"') if ch == '\\' => push_escaped(&mut current, &mut chars),
            Some(q) if ch == q => quote = None,
            Some(_) => current.push(ch),
            None if ch == '\'' || ch == '"' => {
                quote = Some(ch);
                in_token = true;
            }
            None if ch.is_whitespace() => {
                if in_token {
                    tokens.push(std::mem::take(&mut current));
                    in_token = false;
                }
            }
            None => {
                current.push(ch);
                in_token = true;
            }
        }
    }

    if in_token {
        tokens.push(current);
    }
    tokens
}

/// Decodes one escape written by [`quote_token`]; the backslash is already consumed.
fn push_escaped(current: &mut String, chars: &mut std::str::Chars<'_>) {
    match chars.next() {
        Some('n') => current.push('\n'),
        Some('r') => current.push('\r'),
        Some('t') => current.push('\t'),
        Some('u') => {
            let rest = chars.as_str();
            let decoded = rest
                .strip_prefix('{')
                .and_then(|body| body.split_once('}'))
                .and_then(|(hex, after)| {
                    let ch = char::from_u32(u32::from_str_radix(hex, 16).ok()?)?;
                    Some((ch, after))
                });
            if let Some((ch, after)) = decoded {
                current.push(ch);
                *chars = after.chars();
            } else {
                current.push('u');
            }
        }
        Some(other) => current.push(other),
        None => current.push('\\'),
    }
}

/// Characters a person cannot see, or that change how the text around them is drawn.
fn is_invisible(ch: char) -> bool {
    ch.is_control()
        || (ch.is_whitespace() && ch != ' ')
        || matches!(
            ch,
            '\u{ad}'
                | '\u{34f}'
                | '\u{61c}'
                | '\u{115f}'..='\u{1160}'
                | '\u{17b4}'..='\u{17b5}'
                | '\u{180b}'..='\u{180f}'
                | '\u{200b}'..='\u{200f}'
                | '\u{202a}'..='\u{202e}'
                | '\u{2060}'..='\u{206f}'
                | '\u{2800}'
                | '\u{3164}'
                | '\u{fe00}'..='\u{fe0f}'
                | '\u{feff}'
                | '\u{ffa0}'
                | '\u{fff9}'..='\u{fffb}'
                | '\u{e0000}'..='\u{e0fff}'
        )
}

fn needs_quoting(token: &str) -> bool {
    token.is_empty()
        || token.chars().any(|ch| {
            ch == ' '
                || is_invisible(ch)
                || matches!(
                    ch,
                    '\'' | '"'
                        | '\\'
                        | ';'
                        | '|'
                        | '&'
                        | '$'
                        | '`'
                        | '('
                        | ')'
                        | '<'
                        | '>'
                        | '{'
                        | '}'
                        | '['
                        | ']'
                        | '*'
                        | '?'
                        | '#'
                        | '~'
                        | '!'
                )
        })
}

fn quote_token(token: &str) -> String {
    let mut out = String::with_capacity(token.len() + 2);
    out.push('"');
    for ch in token.chars() {
        match ch {
            '\\' => out.push_str("\\\\"),
            '"' => out.push_str("\\\""),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            other if is_invisible(other) => out.extend(other.escape_unicode()),
            other => out.push(other),
        }
    }
    out.push('"');
    out
}

fn format_display_token(token: &str) -> String {
    if needs_quoting(token) {
        quote_token(token)
    } else {
        token.to_owned()
    }
}

/// Quotes a program whose own name would read as a rule prefix, so the text stays unambiguous.
fn format_program_token(program: &str) -> String {
    let reads_as_prefix = [SHORTCUT_PREFIX, EXACT_PREFIX]
        .iter()
        .any(|prefix| strip_prefix_ignore_ascii_case(program, prefix).is_some());
    if reads_as_prefix {
        quote_token(program)
    } else {
        format_display_token(program)
    }
}

/// Shortcut names read best unquoted; quote one only when its exact text would be unclear.
fn format_shortcut_name(name: &str) -> String {
    let unclear = name.trim() != name
        || name.starts_with('"')
        || name.contains('\\')
        || name.chars().any(is_invisible);
    if unclear {
        quote_token(name)
    } else {
        name.to_owned()
    }
}

fn format_pattern_token(token: &str) -> String {
    if token == "*" {
        return "*".to_owned();
    }
    format_display_token(token)
}
