//! Device-local action allow/deny rules, inventory, and shell-free execution (K4b).

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Prefix marking a shortcut when formatted for display.
const SHORTCUT_PREFIX: &str = "shortcut:";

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
    #[error("Not saved: no program called {program:?} was found on this computer.")]
    ProgramNotFound { program: String },
    #[error("Invalid action: {0}")]
    InvalidSpec(String),
    #[error("Blocked: action is denied by a device-local deny rule.")]
    Blocked,
    #[error("Still blocked by the deny rule `{pattern}`. Delete that rule first.")]
    BlockedByOtherRule { pattern: String },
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
    /// quoting arguments that contain whitespace, quotes, invisible characters,
    /// or shell metacharacters.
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

/// What a deny rule blocks. Programs are compared by file name, wherever they are installed,
/// including behind command wrappers such as `sudo` or `env`.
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

    /// Returns `true` when this deny target matches solely the exact `spec` (not a wider rule).
    fn is_exact_for(&self, spec: &ActionSpec) -> bool {
        match (self, spec) {
            (Self::Shortcut { name: blocked }, ActionSpec::Shortcut { name }) => blocked == name,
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

    fn covers(&self, spec: &ActionSpec) -> bool {
        match (self, spec) {
            (Self::EveryShortcut, ActionSpec::Shortcut { .. })
            | (Self::EveryCommand, ActionSpec::Command { .. }) => true,
            (Self::Shortcut { name: blocked }, ActionSpec::Shortcut { name }) => blocked == name,
            (Self::Program { program: blocked }, ActionSpec::Command { program, args }) => {
                possible_invocations(program, args)
                    .into_iter()
                    .any(|(name, _)| is_same_program(blocked, name))
            }
            (
                Self::Command {
                    program: blocked,
                    args: blocked_args,
                },
                ActionSpec::Command { program, args },
            ) => possible_invocations(program, args)
                .into_iter()
                .any(|(name, rest)| {
                    is_same_program(blocked, name) && rest == blocked_args.as_slice()
                }),
            _ => false,
        }
    }

    fn display(&self) -> String {
        match self {
            Self::Shortcut { name } => {
                format!("{SHORTCUT_PREFIX} {}", format_shortcut_name(name))
            }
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
    match (normalized_program_stem(a), normalized_program_stem(b)) {
        (Some(left), Some(right)) => left == right,
        _ => false,
    }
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

/// A rule as saved by earlier versions, whose text could contain `*` wildcards or exact patterns.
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
            (ActionEffect::Allow, WildcardPattern::Exact { action }) => match action {
                ActionSpec::Shortcut { name } => Some(ActionRule::Allow {
                    id,
                    action: ActionSpec::Shortcut { name },
                }),
                ActionSpec::Command { program, args } => {
                    let program = resolve_program(&program)?;
                    Some(ActionRule::Allow {
                        id,
                        action: ActionSpec::Command {
                            program: program.to_string_lossy().into_owned(),
                            args,
                        },
                    })
                }
            },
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
            Self::Exact { action } => BlockedTarget::for_spec(&action),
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
/// 1. Any deny rule covering it -> `Blocked` (including by file name and behind wrappers).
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
///
/// Replaces any exact deny rule for `spec`. Fails without changing `store` when a wider deny
/// rule would still block this action.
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
    let mut next = store.clone();
    next.rules.retain(
        |rule| !matches!(rule, ActionRule::Deny { target, .. } if target.is_exact_for(spec)),
    );
    if let Some(rule) = next
        .rules
        .iter()
        .find(|rule| rule.effect() == ActionEffect::Deny && rule.covers(&action))
    {
        return Err(ActionError::BlockedByOtherRule {
            pattern: rule.display(),
        });
    }
    let is_saved = next
        .rules
        .iter()
        .any(|rule| matches!(rule, ActionRule::Allow { action: saved, .. } if *saved == action));
    if !is_saved {
        next.rules.push(ActionRule::Allow { id, action });
    }
    *store = next;
    Ok(())
}

/// Saves a rule that never lets `spec` run, wherever its program is installed.
///
/// Replaces any exact allow rule for `spec`.
pub fn block_action(
    store: &mut ActionRuleStore,
    id: String,
    spec: &ActionSpec,
) -> Result<(), ActionError> {
    validate_action_spec(spec)?;
    let target = BlockedTarget::for_spec(spec);
    let resolved = spec.resolved();
    store
        .rules
        .retain(|rule| !matches!(rule, ActionRule::Allow { action, .. } if *action == resolved));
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
/// `osascript -e`, `powershell -Command`, `caffeinate -t 5 bash`, `xcrun python3`,
/// `uv run python`).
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
/// wrapper such as `env`, `sudo`, `xcrun`, `uv`, or `find -exec`.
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

/// Quotes a program whose own name would read as the shortcut prefix, so the text stays clear.
fn format_program_token(program: &str) -> String {
    let reads_as_prefix = program
        .get(..SHORTCUT_PREFIX.len())
        .is_some_and(|head| head.eq_ignore_ascii_case(SHORTCUT_PREFIX));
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
