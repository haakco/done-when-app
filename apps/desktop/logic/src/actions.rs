//! Device-local action allow/deny rules, inventory, and shell-free execution (K4b).

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Shell interpreters that "allow everything" still asks about.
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
    #[error("Not saved: no program called {program:?} was found on this computer.")]
    ProgramNotFound { program: String },
    #[error("Invalid action: {0}")]
    InvalidSpec(String),
    #[error("Blocked: action is denied by a device-local deny rule.")]
    Blocked,
    #[error("Confirmation required: approve this action before running it.")]
    ConfirmationRequired,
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

    /// The same action with its program as the absolute path it runs from, so that what is
    /// shown, approved and executed is one and the same file. Unchanged when it is not found.
    #[must_use]
    pub fn resolved(&self) -> Self {
        match self {
            Self::Shortcut { .. } => self.clone(),
            Self::Command { program, args } => Self::Command {
                program: resolve_program(program).map_or_else(
                    || program.clone(),
                    |path| path.to_string_lossy().into_owned(),
                ),
                args: args.clone(),
            },
        }
    }
}

/// Finds the file `program` runs from: a path as given, or the first match on `PATH`.
fn resolve_program(program: &str) -> Option<PathBuf> {
    let name = Path::new(program.trim());
    let candidates: Vec<PathBuf> = if name.components().count() > 1 {
        vec![std::path::absolute(name).ok()?]
    } else {
        let path_var = std::env::var_os("PATH")?;
        std::env::split_paths(&path_var)
            .filter(|dir| dir.is_absolute())
            .map(|dir| dir.join(name))
            .collect()
    };
    candidates
        .into_iter()
        .flat_map(with_executable_suffixes)
        .find(|path| is_executable(path))
}

#[cfg(windows)]
fn with_executable_suffixes(path: PathBuf) -> Vec<PathBuf> {
    if path.extension().is_some() {
        return vec![path];
    }
    ["exe", "com", "bat", "cmd"]
        .iter()
        .map(|suffix| path.with_extension(suffix))
        .collect()
}

#[cfg(not(windows))]
fn with_executable_suffixes(path: PathBuf) -> Vec<PathBuf> {
    vec![path]
}

#[cfg(unix)]
fn is_executable(path: &Path) -> bool {
    use std::os::unix::fs::PermissionsExt;
    path.metadata()
        .is_ok_and(|meta| meta.is_file() && meta.permissions().mode() & 0o111 != 0)
}

#[cfg(not(unix))]
fn is_executable(path: &Path) -> bool {
    path.is_file()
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

/// What a deny rule blocks. Programs are compared by file name, wherever they are installed.
#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum BlockedTarget {
    Shortcut {
        name: String,
    },
    EveryShortcut,
    /// One program with exactly these arguments.
    Command {
        program: String,
        args: Vec<String>,
    },
    /// One program whatever its arguments.
    Program {
        program: String,
    },
    EveryCommand,
}

impl BlockedTarget {
    fn for_spec(spec: &ActionSpec) -> Self {
        match spec {
            ActionSpec::Shortcut { name } => Self::Shortcut { name: name.clone() },
            ActionSpec::Command { program, args } => Self::Command {
                program: file_name(program).to_owned(),
                args: args.clone(),
            },
        }
    }

    fn covers(&self, spec: &ActionSpec) -> bool {
        match (self, spec) {
            (Self::EveryShortcut, ActionSpec::Shortcut { .. })
            | (Self::EveryCommand, ActionSpec::Command { .. }) => true,
            (Self::Shortcut { name: blocked }, ActionSpec::Shortcut { name }) => blocked == name,
            (Self::Program { program: blocked }, ActionSpec::Command { program, .. }) => {
                is_same_program(blocked, program)
            }
            (
                Self::Command {
                    program: blocked,
                    args: blocked_args,
                },
                ActionSpec::Command { program, args },
            ) => is_same_program(blocked, program) && blocked_args == args,
            _ => false,
        }
    }

    fn display(&self) -> String {
        match self {
            Self::Shortcut { name } => format!("shortcut: {name}"),
            Self::EveryShortcut => "every shortcut".to_owned(),
            Self::Command { program, args } => ActionSpec::Command {
                program: program.clone(),
                args: args.clone(),
            }
            .display_command(),
            Self::Program { program } => {
                format!("{} with any arguments", format_display_token(program))
            }
            Self::EveryCommand => "every command".to_owned(),
        }
    }
}

fn is_same_program(a: &str, b: &str) -> bool {
    normalized_program_stem(a) == normalized_program_stem(b)
}

/// Single saved device-local action rule.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(
    tag = "effect",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum ActionRule {
    /// Runs exactly this program file with exactly these arguments without asking.
    Allow {
        id: String,
        action: ActionSpec,
    },
    Deny {
        id: String,
        target: BlockedTarget,
    },
}

impl ActionRule {
    #[must_use]
    pub fn id(&self) -> &str {
        match self {
            Self::Allow { id, .. } | Self::Deny { id, .. } => id,
        }
    }

    fn effect(&self) -> ActionEffect {
        match self {
            Self::Allow { .. } => ActionEffect::Allow,
            Self::Deny { .. } => ActionEffect::Deny,
        }
    }

    fn display(&self) -> String {
        match self {
            Self::Allow { action, .. } => action.display_command(),
            Self::Deny { target, .. } => target.display(),
        }
    }

    /// `spec` must already be [`ActionSpec::resolved`].
    fn covers(&self, spec: &ActionSpec) -> bool {
        match self {
            Self::Allow { action, .. } => action == spec,
            Self::Deny { target, .. } => target.covers(spec),
        }
    }
}

/// A rule as saved by earlier versions, whose text could contain `*` wildcards.
#[derive(Debug, Deserialize)]
struct WildcardRule {
    id: String,
    effect: ActionEffect,
    pattern: WildcardPattern,
}

#[derive(Debug, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
enum WildcardPattern {
    Shortcut {
        pattern: String,
    },
    Command {
        program: String,
        #[serde(default)]
        arg_patterns: Vec<String>,
    },
}

impl WildcardRule {
    /// Keeps a deny rule in its strictest reading. An allow rule is kept only when it was exact;
    /// anything wider is dropped, so the action asks again.
    fn upgrade(self) -> Option<ActionRule> {
        let Self {
            id,
            effect,
            pattern,
        } = self;
        match (effect, pattern) {
            (ActionEffect::Deny, pattern) => Some(ActionRule::Deny {
                id,
                target: pattern.strictest(),
            }),
            (ActionEffect::Allow, WildcardPattern::Shortcut { pattern }) => {
                (!pattern.contains('*')).then_some(ActionRule::Allow {
                    id,
                    action: ActionSpec::Shortcut { name: pattern },
                })
            }
            (
                ActionEffect::Allow,
                WildcardPattern::Command {
                    program,
                    arg_patterns,
                },
            ) => {
                let is_exact =
                    !program.contains('*') && arg_patterns.iter().all(|arg| !arg.contains('*'));
                let program = resolve_program(&program).filter(|_| is_exact)?;
                Some(ActionRule::Allow {
                    id,
                    action: ActionSpec::Command {
                        program: program.to_string_lossy().into_owned(),
                        args: arg_patterns,
                    },
                })
            }
        }
    }
}

impl WildcardPattern {
    fn strictest(self) -> BlockedTarget {
        match self {
            Self::Shortcut { pattern } if pattern.contains('*') => BlockedTarget::EveryShortcut,
            Self::Shortcut { pattern } => BlockedTarget::Shortcut { name: pattern },
            Self::Command { program, .. } if file_name(&program).contains('*') => {
                BlockedTarget::EveryCommand
            }
            Self::Command {
                program,
                arg_patterns,
            } => {
                let program = file_name(&program).to_owned();
                if arg_patterns.iter().any(|arg| arg.contains('*')) {
                    BlockedTarget::Program { program }
                } else {
                    BlockedTarget::Command {
                        program,
                        args: arg_patterns,
                    }
                }
            }
        }
    }
}

/// The rules file as found on disk, whichever version wrote it.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct SavedRules {
    #[serde(default)]
    allow_everything: bool,
    #[serde(default)]
    rules: Vec<SavedRule>,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum SavedRule {
    Current(ActionRule),
    Wildcard(WildcardRule),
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
/// Rules saved by earlier versions are upgraded in the file once.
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

    let saved: SavedRules = serde_json::from_str(&content).map_err(|source| ActionError::Json {
        path: path.to_path_buf(),
        source,
    })?;
    let has_wildcard_rules = saved
        .rules
        .iter()
        .any(|rule| matches!(rule, SavedRule::Wildcard(_)));
    let store = ActionRuleStore {
        allow_everything: saved.allow_everything,
        rules: saved
            .rules
            .into_iter()
            .filter_map(|rule| match rule {
                SavedRule::Current(rule) => Some(rule),
                SavedRule::Wildcard(rule) => rule.upgrade(),
            })
            .collect(),
    };
    if has_wildcard_rules {
        save_action_rule_store(path, &store)?;
    }
    Ok(store)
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
/// 1. Any deny rule covering it -> `Blocked`.
/// 2. An approval of exactly this program file and these arguments -> `AllowedByRule`.
/// 3. `allow_everything` -> `AllowedByRule`, except for recognised shells and interpreters.
/// 4. Otherwise -> `WillAsk`.
#[must_use]
pub fn evaluate_action(spec: &ActionSpec, store: &ActionRuleStore) -> ActionDecision {
    let spec = spec.resolved();
    let covering: Vec<ActionEffect> = store
        .rules
        .iter()
        .filter(|rule| rule.covers(&spec))
        .map(ActionRule::effect)
        .collect();
    if covering.contains(&ActionEffect::Deny) {
        ActionDecision::Blocked
    } else if !covering.is_empty() || (store.allow_everything && !is_restricted_command(&spec)) {
        ActionDecision::AllowedByRule
    } else {
        ActionDecision::WillAsk
    }
}

/// Saves an approval for exactly `spec`, tied to the program file it runs from today.
pub fn approve_action(
    store: &mut ActionRuleStore,
    id: String,
    spec: &ActionSpec,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    if let ActionSpec::Command { program, .. } = spec
        && resolve_program(program).is_none()
    {
        return Err(ActionError::ProgramNotFound {
            program: program.clone(),
        });
    }
    let action = spec.resolved();
    let is_saved = store
        .rules
        .iter()
        .any(|rule| matches!(rule, ActionRule::Allow { action: saved, .. } if *saved == action));
    if !is_saved {
        store.rules.push(ActionRule::Allow { id, action });
    }
    Ok(())
}

/// Saves a rule that never lets `spec` run, wherever its program is installed.
pub fn block_action(
    store: &mut ActionRuleStore,
    id: String,
    spec: &ActionSpec,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    let target = BlockedTarget::for_spec(spec);
    let is_saved = store
        .rules
        .iter()
        .any(|rule| matches!(rule, ActionRule::Deny { target: saved, .. } if *saved == target));
    if !is_saved {
        store.rules.push(ActionRule::Deny { id, target });
    }
    Ok(())
}

/// What a person needs to see before an action runs.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionDescription {
    pub decision: ActionDecision,
    /// Full command with the program's own path, quoted so every argument is unambiguous.
    pub display_command: String,
}

#[must_use]
pub fn describe_action(spec: &ActionSpec, store: &ActionRuleStore) -> ActionDescription {
    ActionDescription {
        decision: evaluate_action(spec, store),
        display_command: spec.resolved().display_command(),
    }
}

/// Validates that an `ActionSpec` has a non-empty target and no NUL bytes.
fn validate_action_spec(spec: &ActionSpec) -> Result<(), ActionError> {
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

/// Returns `true` when `spec` invokes a shell, script interpreter, or wrapper around one
/// (for example `env sh -c`, `env bash -c`, `python3 -c`, `node -e`, `perl -e`, `ruby -e`,
/// `osascript -e`, `powershell -Command`).
fn is_restricted_command(spec: &ActionSpec) -> bool {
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
fn restricted_interpreter_name(program: &str, args: &[String]) -> Option<String> {
    let mut current_prog = program.to_owned();
    let mut current_args: Vec<String> = args.to_vec();

    for _ in 0..MAX_WRAPPER_DEPTH {
        let stem = normalized_program_stem(&current_prog)?;
        if is_restricted_stem(&stem) {
            return Some(current_prog);
        }
        if stem == "find"
            && current_args
                .iter()
                .any(|a| matches!(a.as_str(), "-exec" | "-execdir" | "-ok" | "-okdir"))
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
        "stdbuf" => {
            unwrap_with_value_flags(args, &["-i", "-o", "-e", "--input", "--output", "--error"])
        }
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

fn file_name(program: &str) -> &str {
    let trimmed = program.trim();
    trimmed.rsplit(['/', '\\']).next().unwrap_or(trimmed)
}

fn normalized_program_stem(program: &str) -> Option<String> {
    if program.trim().is_empty() {
        return None;
    }
    let lower = file_name(program).to_ascii_lowercase();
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

/// Validates and authorizes executing `spec` against `store`, failing closed on
/// invalid specs, deny rules, unapproved shell/interpreter commands, or missing confirmation.
///
/// Confirmed one-time approval (`allow_once == true && confirmed == true`) permits executing
/// a shell or interpreter command once (unless blocked by a `Deny` rule), whereas automatic
/// execution via `allow_everything` is refused for them.
pub fn authorize_action_execution(
    spec: &ActionSpec,
    store: &ActionRuleStore,
    allow_once: bool,
    confirmed: bool,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    match evaluate_action(spec, store) {
        ActionDecision::Blocked => Err(ActionError::Blocked),
        ActionDecision::AllowedByRule => Ok(()),
        ActionDecision::WillAsk if allow_once && confirmed => Ok(()),
        ActionDecision::WillAsk => Err(ActionError::ConfirmationRequired),
    }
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

/// One action button of a meeting type, as the page knows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionSource {
    pub type_id: String,
    pub type_title: String,
    pub section_slug: String,
    pub section_title: String,
    pub spec: ActionSpec,
}

/// One action button entry inside the Actions inventory screen.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionInventoryItem {
    pub type_id: String,
    pub section_slug: String,
    pub section_title: String,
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

/// A saved rule as listed on the Actions screen.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionRuleSummary {
    pub rule_id: String,
    pub effect: ActionEffect,
    pub display: String,
    /// How many of the listed action buttons this rule decides about.
    pub matched_count: usize,
}

/// Everything the Actions screen shows.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActionsInventory {
    pub groups: Vec<ActionTypeGroup>,
    pub rules: Vec<ActionRuleSummary>,
    pub allow_everything: bool,
    pub total_actions: usize,
    pub will_ask_count: usize,
    pub blocked_count: usize,
    pub allowed_count: usize,
}

/// Builds the grouped Actions inventory across all supplied action buttons.
#[must_use]
pub fn actions_inventory(
    sources: &[ActionSource],
    store: &ActionRuleStore,
    only_will_ask: bool,
) -> ActionsInventory {
    let mut groups: Vec<ActionTypeGroup> = Vec::new();
    let mut decisions = Vec::with_capacity(sources.len());
    for source in sources {
        let ActionDescription {
            decision,
            display_command,
        } = describe_action(&source.spec, store);
        decisions.push(decision);
        if only_will_ask && decision != ActionDecision::WillAsk {
            continue;
        }
        let section = ActionSectionGroup {
            section_slug: source.section_slug.clone(),
            section_title: source.section_title.clone(),
            items: vec![ActionInventoryItem {
                type_id: source.type_id.clone(),
                section_slug: source.section_slug.clone(),
                section_title: source.section_title.clone(),
                spec: source.spec.clone(),
                display_command,
                decision,
            }],
        };
        match groups.iter_mut().find(|g| g.type_id == source.type_id) {
            Some(group) => group.sections.push(section),
            None => groups.push(ActionTypeGroup {
                type_id: source.type_id.clone(),
                type_title: source.type_title.clone(),
                sections: vec![section],
            }),
        }
    }

    let resolved: Vec<ActionSpec> = sources.iter().map(|s| s.spec.resolved()).collect();
    let count = |wanted| decisions.iter().filter(|d| **d == wanted).count();
    ActionsInventory {
        groups,
        rules: store
            .rules
            .iter()
            .map(|rule| ActionRuleSummary {
                rule_id: rule.id().to_owned(),
                effect: rule.effect(),
                display: rule.display(),
                matched_count: resolved.iter().filter(|spec| rule.covers(spec)).count(),
            })
            .collect(),
        allow_everything: store.allow_everything,
        total_actions: sources.len(),
        will_ask_count: count(ActionDecision::WillAsk),
        blocked_count: count(ActionDecision::Blocked),
        allowed_count: count(ActionDecision::AllowedByRule),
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
fn execute_command(program: &str, args: &[String]) -> Result<ActionExecutionResult, ActionError> {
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
fn execute_shortcut(name: &str) -> Result<ActionExecutionResult, ActionError> {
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

/// Runs `spec` from the same program file it was shown and approved with.
pub fn execute_action(spec: &ActionSpec) -> Result<ActionExecutionResult, ActionError> {
    match spec.resolved() {
        ActionSpec::Command { program, args } => execute_command(&program, &args),
        ActionSpec::Shortcut { name } => execute_shortcut(&name),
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

/// Characters that print nothing or reorder the text around them, and so could hide what runs.
fn is_invisible(ch: char) -> bool {
    ch.is_control()
        || matches!(ch, '\u{200b}'..='\u{200f}' | '\u{202a}'..='\u{202e}' | '\u{2060}'..='\u{2069}' | '\u{feff}')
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
