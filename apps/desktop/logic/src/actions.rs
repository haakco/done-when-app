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
    "zsh",
    "dash",
    "ash",
    "ksh",
    "csh",
    "tcsh",
    "fish",
    "cmd",
    "powershell",
    "pwsh",
];

/// Errors raised while parsing, storing, or executing desktop actions.
#[derive(Debug, Error)]
pub enum ActionError {
    #[error("command program must not be empty")]
    EmptyProgram,
    #[error("shortcut name must not be empty")]
    EmptyShortcut,
    #[error("action rule pattern must not be empty")]
    EmptyPattern,
    #[error("invalid action specification: {0}")]
    InvalidSpec(String),
    #[error("action is blocked by a device-local deny rule")]
    Blocked,
    #[error("action requires explicit confirmation before running")]
    ConfirmationRequired,
    #[error(
        "shell interpreter {program:?} is blocked unless explicitly allowed by a device-local rule"
    )]
    ShellInterpreterNotAllowed { program: String },
    #[error("{action} is not supported on this platform")]
    UnsupportedPlatform { action: &'static str },
    #[error("failed to access action rules file {path}: {source}")]
    Io {
        path: PathBuf,
        #[source]
        source: std::io::Error,
    },
    #[error("failed to parse or encode action rules file {path}: {source}")]
    Json {
        path: PathBuf,
        #[source]
        source: serde_json::Error,
    },
    #[error("failed to execute program {program:?}: {source}")]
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

    /// Formats the action for display in prompts and the Actions list.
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
/// 2. Any matching `Allow` rule -> `AllowedByRule`.
/// 3. `store.allow_everything` -> `AllowedByRule`.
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

/// Returns `true` when `program` refers to a shell interpreter binary.
#[must_use]
pub fn is_shell_interpreter(program: &str) -> bool {
    let trimmed = program.trim();
    if trimmed.is_empty() {
        return false;
    }
    let leaf = trimmed.rsplit(['/', '\\']).next().unwrap_or(trimmed);
    let lower = leaf.to_ascii_lowercase();
    let stem = lower
        .strip_suffix(".exe")
        .or_else(|| lower.strip_suffix(".cmd"))
        .or_else(|| lower.strip_suffix(".bat"))
        .unwrap_or(&lower);
    SHELL_INTERPRETERS.contains(&stem)
}

fn has_explicit_allow_rule(spec: &ActionSpec, store: &ActionRuleStore) -> bool {
    store.rules.iter().any(|rule| {
        if rule.effect != ActionEffect::Allow || !rule.pattern.matches(spec) {
            return false;
        }
        match &rule.pattern {
            ActionPattern::Command { program, .. } => !program.contains('*'),
            ActionPattern::Shortcut { pattern } => !pattern.contains('*'),
        }
    })
}

/// Validates and authorizes executing `spec` against `store`, failing closed on
/// invalid specs, deny rules, unapproved shell interpreters, or missing confirmation.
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
    if let ActionSpec::Command { program, .. } = spec
        && is_shell_interpreter(program)
        && !has_explicit_allow_rule(spec, store)
    {
        return Err(ActionError::ShellInterpreterNotAllowed {
            program: program.clone(),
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
    let mut in_token = false;

    for ch in input.chars() {
        match quote {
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

    if in_token {
        tokens.push(current);
    }
    tokens
}

fn format_display_token(token: &str) -> String {
    if token.is_empty() || token.chars().any(char::is_whitespace) {
        format!("{token:?}")
    } else {
        token.to_owned()
    }
}
