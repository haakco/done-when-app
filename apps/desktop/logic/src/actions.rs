//! Device-local action allow/deny rules, inventory, and shell-free execution (K4b).

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use done_when_core::{MachineAction, MeetingTemplate};
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Prefix marking a shortcut rule pattern in `parse_rule_pattern`.
const SHORTCUT_PREFIX: &str = "shortcut:";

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
];

/// Versioned script interpreter name prefixes (e.g. `python3.12`, `perl5.38`, `ruby3.3`).
const VERSIONED_INTERPRETER_PREFIXES: &[&str] = &["python", "perl", "ruby", "php", "lua", "node"];

const MAX_WRAPPER_DEPTH: usize = 16;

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
            Self::Shortcut { name } => format!("shortcut: {name}"),
            Self::Command { program, args } => {
                let mut parts = Vec::with_capacity(args.len() + 1);
                parts.push(format_display_token(program));
                for arg in args {
                    parts.push(format_display_token(arg));
                }
                parts.join(" ")
            }
        }
    }

    /// Suggests a safe "always allow" pattern matching ONLY this exact command and exact
    /// arguments (never a wildcard such as `bash *`).
    #[must_use]
    pub fn suggested_allow_pattern(&self) -> String {
        self.display_command()
    }
}

/// Builds an exact (wildcard-free) `ActionPattern` matching only `spec`.
#[must_use]
pub fn exact_pattern_for_spec(spec: &ActionSpec) -> ActionPattern {
    match spec {
        ActionSpec::Shortcut { name } => ActionPattern::Shortcut {
            pattern: name.clone(),
        },
        ActionSpec::Command { program, args } => ActionPattern::Command {
            program: program.clone(),
            arg_patterns: args.clone(),
        },
    }
}

/// Returns the suggested "always allow" pattern string for `spec` — exact command and
/// exact quoted arguments only, never a wildcard pattern.
#[must_use]
pub fn suggest_allow_pattern(spec: &ActionSpec) -> String {
    spec.suggested_allow_pattern()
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

/// Exact or `*`-wildcard pattern matched token-by-token against an `ActionSpec`.
#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum ActionPattern {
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
            Self::Shortcut { pattern } => format!("shortcut: {pattern}"),
            Self::Command {
                program,
                arg_patterns,
            } => {
                let mut parts = Vec::with_capacity(arg_patterns.len() + 1);
                parts.push(format_pattern_token(program));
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
/// 1. Any matching `Deny` rule -> `Blocked` (wins over allow rules and `allow_everything`).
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
        if !rule.pattern.matches(spec) {
            continue;
        }
        match rule.effect {
            ActionEffect::Deny => return ActionDecision::Blocked,
            ActionEffect::Allow => allowed = true,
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

/// Inspects `program` and `args` (unwrapping `env`, `nohup`, `nice`, `time`, `timeout`,
/// `sudo`, `doas`, `stdbuf`, `setsid`, `command`, `exec`, `busybox`, `arch`, `caffeinate`,
/// `find -exec`) and returns the restricted shell/interpreter name if one is invoked.
#[must_use]
pub fn restricted_interpreter_name(program: &str, args: &[String]) -> Option<String> {
    let mut current_prog = program.to_owned();
    let mut current_args: Vec<String> = args.to_vec();

    for _ in 0..MAX_WRAPPER_DEPTH {
        let stem = normalized_program_stem(&current_prog)?;
        if is_restricted_stem(&stem) {
            return Some(current_prog);
        }
        if stem == "find"
            && current_args.iter().any(|a| {
                matches!(
                    a.as_str(),
                    "-exec" | "-execdir" | "-ok" | "-okdir"
                )
            })
        {
            return Some(current_prog);
        }
        if stem == "script"
            && current_args
                .iter()
                .any(|a| a == "-c" || a.starts_with("--command"))
        {
            return Some(current_prog);
        }

        match unwrap_command(&stem, &current_args) {
            UnwrapOutcome::Restricted(name) => return Some(name),
            UnwrapOutcome::Wrapped(next_prog, next_args) => {
                current_prog = next_prog;
                current_args = next_args;
            }
            UnwrapOutcome::None => return None,
        }
    }
    // Excessive wrapper nesting fails closed.
    Some(current_prog)
}

enum UnwrapOutcome {
    None,
    Restricted(String),
    Wrapped(String, Vec<String>),
}

fn unwrap_command(stem: &str, args: &[String]) -> UnwrapOutcome {
    match stem {
        "env" => unwrap_env(args),
        "nohup" | "setsid" | "command" | "exec" | "time" | "caffeinate" => {
            unwrap_simple_flags(args)
        }
        "nice" => unwrap_with_value_flags(args, &["-n", "--adjustment"]),
        "stdbuf" => unwrap_with_value_flags(args, &["-i", "-o", "-e", "--input", "--output", "--error"]),
        "sudo" | "doas" => unwrap_sudo(args),
        "timeout" => unwrap_timeout(args),
        "arch" => unwrap_with_value_flags(args, &["-arch", "-e"]),
        "busybox" => {
            if let Some((first, rest)) = args.split_first() {
                UnwrapOutcome::Wrapped(first.clone(), rest.to_vec())
            } else {
                UnwrapOutcome::None
            }
        }
        _ => UnwrapOutcome::None,
    }
}

fn unwrap_env(args: &[String]) -> UnwrapOutcome {
    let mut i = 0;
    let mut after_double_dash = false;
    while i < args.len() {
        let arg = args[i].as_str();
        if !after_double_dash {
            if arg == "--" {
                after_double_dash = true;
                i += 1;
                continue;
            }
            if arg == "-S" || arg == "--split-string" {
                if let Some(split_arg) = args.get(i + 1) {
                    let tokens = split_tokens(split_arg);
                    if let Some((prog, rest)) = tokens.split_first() {
                        let mut combined = rest.to_vec();
                        combined.extend_from_slice(&args[i + 2..]);
                        return UnwrapOutcome::Wrapped(prog.clone(), combined);
                    }
                }
                return UnwrapOutcome::Restricted("env -S".to_owned());
            }
            if let Some(inline) = arg.strip_prefix("-S").filter(|s| !s.is_empty()) {
                let tokens = split_tokens(inline);
                if let Some((prog, rest)) = tokens.split_first() {
                    let mut combined = rest.to_vec();
                    combined.extend_from_slice(&args[i + 1..]);
                    return UnwrapOutcome::Wrapped(prog.clone(), combined);
                }
                return UnwrapOutcome::Restricted("env -S".to_owned());
            }
            if let Some(inline) = arg.strip_prefix("--split-string=") {
                let tokens = split_tokens(inline);
                if let Some((prog, rest)) = tokens.split_first() {
                    let mut combined = rest.to_vec();
                    combined.extend_from_slice(&args[i + 1..]);
                    return UnwrapOutcome::Wrapped(prog.clone(), combined);
                }
                return UnwrapOutcome::Restricted("env --split-string".to_owned());
            }
            if matches!(arg, "-u" | "-C" | "--unset" | "--chdir") {
                i += 2;
                continue;
            }
            if arg.starts_with('-') {
                i += 1;
                continue;
            }
        }
        if arg.contains('=') && !arg.starts_with('=') {
            i += 1;
            continue;
        }
        return UnwrapOutcome::Wrapped(args[i].clone(), args[i + 1..].to_vec());
    }
    UnwrapOutcome::None
}

fn unwrap_simple_flags(args: &[String]) -> UnwrapOutcome {
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            i += 1;
            break;
        }
        if arg.starts_with('-') {
            i += 1;
            continue;
        }
        break;
    }
    if i < args.len() {
        UnwrapOutcome::Wrapped(args[i].clone(), args[i + 1..].to_vec())
    } else {
        UnwrapOutcome::None
    }
}

fn unwrap_with_value_flags(args: &[String], value_flags: &[&str]) -> UnwrapOutcome {
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            i += 1;
            break;
        }
        if value_flags.contains(&arg) {
            i += 2;
            continue;
        }
        if arg.starts_with('-') {
            i += 1;
            continue;
        }
        break;
    }
    if i < args.len() {
        UnwrapOutcome::Wrapped(args[i].clone(), args[i + 1..].to_vec())
    } else {
        UnwrapOutcome::None
    }
}

fn unwrap_sudo(args: &[String]) -> UnwrapOutcome {
    const VALUE_FLAGS: &[&str] = &["-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U", "-D"];
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            i += 1;
            break;
        }
        if VALUE_FLAGS.contains(&arg) {
            i += 2;
            continue;
        }
        if arg.starts_with('-') {
            i += 1;
            continue;
        }
        if arg.contains('=') && !arg.starts_with('=') {
            i += 1;
            continue;
        }
        break;
    }
    if i < args.len() {
        UnwrapOutcome::Wrapped(args[i].clone(), args[i + 1..].to_vec())
    } else {
        UnwrapOutcome::None
    }
}

fn unwrap_timeout(args: &[String]) -> UnwrapOutcome {
    const VALUE_FLAGS: &[&str] = &["-k", "-s", "--kill-after", "--signal"];
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            i += 1;
            break;
        }
        if VALUE_FLAGS.contains(&arg) {
            i += 2;
            continue;
        }
        if arg.starts_with('-') {
            i += 1;
            continue;
        }
        // First non-flag arg is the duration; command follows immediately after it.
        i += 1;
        break;
    }
    if i < args.len() {
        UnwrapOutcome::Wrapped(args[i].clone(), args[i + 1..].to_vec())
    } else {
        UnwrapOutcome::None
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

/// Parses a human-entered pattern such as `"shortcut: Weekly *"` or `"git *"`.
pub fn parse_rule_pattern(input: &str) -> Result<ActionPattern, ActionError> {
    let trimmed = input.trim();
    if trimmed.is_empty() {
        return Err(ActionError::EmptyPattern);
    }

    if let Some(rest) = strip_prefix_ignore_ascii_case(trimmed, SHORTCUT_PREFIX) {
        let pattern = rest.trim();
        if pattern.is_empty() {
            return Err(ActionError::EmptyShortcut);
        }
        return Ok(ActionPattern::Shortcut {
            pattern: pattern.to_owned(),
        });
    }

    let tokens = split_tokens(trimmed);
    let mut iter = tokens.into_iter();
    let Some(program) = iter.next() else {
        return Err(ActionError::EmptyPattern);
    };
    if program.is_empty() {
        return Err(ActionError::EmptyProgram);
    }
    Ok(ActionPattern::Command {
        program,
        arg_patterns: iter.collect(),
    })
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

/// Number of action buttons matched by a given saved rule.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionRuleCoverage {
    pub rule_id: String,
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

/// Builds the grouped Actions inventory across all supplied `(type_id, template)` pairs.
#[must_use]
pub fn actions_inventory(
    templates: &[(String, MeetingTemplate)],
    store: &ActionRuleStore,
    only_will_ask: bool,
) -> ActionsInventory {
    let mut all_specs = Vec::new();
    let mut groups = Vec::new();
    let mut total_actions = 0;
    let mut will_ask_count = 0;
    let mut blocked_count = 0;
    let mut allowed_count = 0;

    for (type_id, template) in templates {
        let mut sections = Vec::new();
        for section in &template.sections {
            let Some(machine_action) = &section.machine_action else {
                continue;
            };
            let spec = ActionSpec::from_machine_action(machine_action);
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
                type_id: type_id.clone(),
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
                type_id: type_id.clone(),
                type_title: template.title.clone(),
                sections,
            });
        }
    }

    let rule_coverage = store
        .rules
        .iter()
        .map(|rule| ActionRuleCoverage {
            rule_id: rule.id.clone(),
            matched_count: all_specs
                .iter()
                .filter(|spec| rule.pattern.matches(spec))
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
    let mut escaped = false;
    let mut in_token = false;

    for ch in input.chars() {
        if escaped {
            match ch {
                'n' => current.push('\n'),
                'r' => current.push('\r'),
                't' => current.push('\t'),
                other => current.push(other),
            }
            escaped = false;
            in_token = true;
            continue;
        }
        match quote {
            Some('"') if ch == '\\' => {
                escaped = true;
                in_token = true;
            }
            Some(q) if ch == q => quote = None,
            Some(_) => {
                current.push(ch);
                in_token = true;
            }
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

    if escaped {
        current.push('\\');
    }
    if in_token {
        tokens.push(current);
    }
    tokens
}

fn needs_quoting(token: &str) -> bool {
    token.is_empty()
        || token.chars().any(|ch| {
            ch.is_whitespace()
                || ch.is_control()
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

fn format_pattern_token(token: &str) -> String {
    if token == "*" {
        return "*".to_owned();
    }
    format_display_token(token)
}
