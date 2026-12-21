//! Meeting template types, YAML parser/validator, conditional agenda resolver,
//! content hashing, and JSON Schema generator.

use std::collections::HashSet;
use std::fmt;

use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use serde::{Deserialize, Serialize};
use serde_json::{Value as JsonValue, json};
use serde_yaml_ng::{Mapping, Value as YamlValue};
use sha2::{Digest, Sha256};
use thiserror::Error;

use crate::date_condition::{DailyMeetingWindow, DateCondition, Weekday};
use crate::participants::{is_valid_slug, slugify};

/// Kind of leaf inside a meeting section.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum ItemKind {
    Todo,
    Item,
    Rating,
}

impl ItemKind {
    fn as_str(self) -> &'static str {
        match self {
            Self::Todo => "todo",
            Self::Item => "item",
            Self::Rating => "rating",
        }
    }
}

/// A leaf in the meeting tree. `.item` leaves record time but are never
/// checked off; `.todo` and `.rating` leaves are checkable.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingItem {
    pub slug: String,
    pub path: String,
    pub title: String,
    pub kind: ItemKind,
    #[serde(default)]
    pub is_participant: bool,
}

/// Ordering strategy for participant-generated items within a section.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum ParticipantOrder {
    Random,
    Sequential,
}

impl ParticipantOrder {
    fn parse(raw: &str) -> Option<Self> {
        match raw {
            "random" => Some(Self::Random),
            "sequential" => Some(Self::Sequential),
            _ => None,
        }
    }
}

/// External CLI command executed by a `kind: machineAction` section.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CommandAction {
    pub program: String,
    #[serde(default)]
    pub args: Vec<String>,
}

/// Automation action for a `kind: machineAction` section.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum MachineAction {
    Shortcut { shortcut: String },
    Command { command: CommandAction },
}

/// A top-level section in a meeting template.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingSection {
    pub slug: String,
    #[serde(default)]
    pub path: String,
    pub title: String,
    #[serde(default = "default_weight")]
    pub weight: f64,
    #[serde(default)]
    pub paragraphs: Vec<String>,
    #[serde(default)]
    pub items: Vec<MeetingItem>,
    #[serde(default)]
    pub participant_order: Option<ParticipantOrder>,
    #[serde(default)]
    pub machine_action: Option<MachineAction>,
}

fn default_weight() -> f64 {
    1.0
}

impl MeetingSection {
    /// Items that count toward section completion and pacing shares.
    /// Machine action sections have no checkable items; discussion-only
    /// sections fall back to their synthetic section leaf.
    pub fn checkable_items(&self) -> Vec<&MeetingItem> {
        if self.machine_action.is_some() {
            return Vec::new();
        }
        let todos: Vec<&MeetingItem> = self
            .items
            .iter()
            .filter(|i| matches!(i.kind, ItemKind::Todo | ItemKind::Rating))
            .collect();
        if todos.is_empty() {
            self.items.iter().take(1).collect()
        } else {
            todos
        }
    }

    /// Resolved path (`path` if non-empty, otherwise `slug`).
    pub fn effective_path(&self) -> &str {
        if self.path.is_empty() {
            &self.slug
        } else {
            &self.path
        }
    }
}

/// Parsed and validated meeting template.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingTemplate {
    pub title: String,
    #[serde(default)]
    pub participants: Vec<String>,
    pub duration_minutes: u32,
    #[serde(default)]
    pub schedule: Option<DailyMeetingWindow>,
    #[serde(default)]
    pub days: Vec<Weekday>,
    pub sections: Vec<MeetingSection>,
}

impl MeetingTemplate {
    /// Every leaf path in template order.
    pub fn all_paths(&self) -> Vec<&str> {
        self.sections
            .iter()
            .flat_map(|s| s.items.iter().map(|i| i.path.as_str()))
            .collect()
    }

    /// Look up a leaf item by its full `<section>/<item>` path.
    pub fn item_at(&self, path: &str) -> Option<&MeetingItem> {
        self.sections
            .iter()
            .flat_map(|s| s.items.iter())
            .find(|i| i.path == path)
    }
}

/// Single validation or parse error inside a meeting YAML document.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParseError {
    pub line: usize,
    pub message: String,
}

impl fmt::Display for ParseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "line {}: {}", self.line, self.message)
    }
}

/// Collection of errors produced by `parse_meeting_yaml`.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{}", format_parse_errors(&self.errors))]
pub struct TemplateParseFailure {
    pub errors: Vec<ParseError>,
}

fn format_parse_errors(errors: &[ParseError]) -> String {
    errors
        .iter()
        .map(ToString::to_string)
        .collect::<Vec<_>>()
        .join("; ")
}

/// Error returned when resolving conditional YAML templates.
#[derive(Debug, Error)]
pub enum TemplateError {
    #[error(transparent)]
    Parse(#[from] TemplateParseFailure),
    #[error("YAML error: {0}")]
    Yaml(#[from] serde_yaml_ng::Error),
    #[error("invalid date condition: {0}")]
    Condition(#[from] crate::date_condition::InvalidRule),
}

/// First 16 lowercase hex characters of the SHA-256 digest of `content`.
///
/// Matches `MeetingHUDCore`'s `Repository.contentHash`.
pub fn content_hash(content: &str) -> String {
    let digest = Sha256::digest(content.as_bytes());
    let mut hex = String::with_capacity(16);
    for byte in digest.iter().take(8) {
        hex.push_str(&format!("{byte:02x}"));
    }
    hex
}

/// Parse and validate a meeting template from YAML.
pub fn parse_meeting_yaml(raw: &str) -> Result<MeetingTemplate, TemplateParseFailure> {
    let loaded: YamlValue = serde_yaml_ng::from_str(raw).map_err(|err| TemplateParseFailure {
        errors: vec![ParseError {
            line: 1,
            message: format!("YAML syntax error: {err}"),
        }],
    })?;

    let Some(doc) = loaded.as_mapping() else {
        return Err(TemplateParseFailure {
            errors: vec![ParseError {
                line: 1,
                message: r#"Template must be a YAML mapping with "title" and "sections""#.into(),
            }],
        });
    };

    let mut errors = Vec::new();
    if mapping_get(doc, "when").is_some() {
        push_err(
            &mut errors,
            "when belongs on a todo, rating, participants directive or item",
        );
    }

    let title = mapping_str(doc, "title")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    if title.is_empty() {
        push_err(&mut errors, r#"Missing "title""#);
    }

    let roster = parse_roster(mapping_get(doc, "participants"), &mut errors);
    let schedule = parse_window(doc, &mut errors);
    let days = parse_weekdays(mapping_get(doc, "days"), &mut errors);
    let duration = parse_duration(mapping_get(doc, "durationMinutes"), schedule, &mut errors);

    let raw_sections = parse_list_field("sections", doc, &mut errors);
    if raw_sections.is_empty() {
        push_err(&mut errors, "Template must define at least one section");
    }

    let mut sections = Vec::new();
    let mut section_slugs = HashSet::new();
    for entry in raw_sections {
        if let Some(section) = parse_section(entry, &roster, &mut errors) {
            if !section_slugs.insert(section.slug.clone()) {
                push_err(
                    &mut errors,
                    format!(r#"Duplicate slug "{}" in top-level sections"#, section.slug),
                );
            }
            sections.push(section);
        }
    }

    match (errors.is_empty(), duration) {
        (true, Some(duration_minutes)) => Ok(MeetingTemplate {
            title,
            participants: roster,
            duration_minutes,
            schedule,
            days,
            sections,
        }),
        _ => Err(TemplateParseFailure { errors }),
    }
}

/// Freeze conditional `when` entries into a plain YAML snapshot evaluated at `on` in `tz`.
///
/// Validates the entire template (including excluded entries) before filtering.
pub fn resolve_meeting_yaml(raw: &str, on: DateTime<Utc>, tz: Tz) -> Result<String, TemplateError> {
    parse_meeting_yaml(raw)?;
    let mut doc: YamlValue = serde_yaml_ng::from_str(raw)?;
    let Some(root) = doc.as_mapping_mut() else {
        return Ok(raw.to_string());
    };
    let Some(sections) = mapping_get_mut(root, "sections").and_then(YamlValue::as_sequence_mut)
    else {
        return Ok(raw.to_string());
    };

    let mut changed = false;
    for section in sections.iter_mut() {
        let Some(sec_map) = section.as_mapping_mut() else {
            continue;
        };
        for field in ["todos", "items"] {
            let Some(entries) =
                mapping_get_mut(sec_map, field).and_then(YamlValue::as_sequence_mut)
            else {
                continue;
            };
            let mut kept = Vec::with_capacity(entries.len());
            for mut entry in entries.drain(..) {
                let maybe_rule = entry
                    .as_mapping()
                    .and_then(|m| mapping_str(m, "when"))
                    .map(ToOwned::to_owned);
                if let Some(rule) = maybe_rule {
                    changed = true;
                    if !DateCondition::parse(&rule)?.matches(on, tz) {
                        continue;
                    }
                    if let Some(map) = entry.as_mapping_mut() {
                        map.remove(YamlValue::String("when".into()));
                    }
                }
                kept.push(entry);
            }
            *entries = kept;
        }
    }

    if !changed {
        return Ok(raw.to_string());
    }
    Ok(serde_yaml_ng::to_string(&doc)?)
}

/// Resolve conditional entries at `on` in `tz`, then parse into a `MeetingTemplate`.
pub fn parse_meeting_yaml_at(
    raw: &str,
    on: DateTime<Utc>,
    tz: Tz,
) -> Result<MeetingTemplate, TemplateError> {
    let resolved = resolve_meeting_yaml(raw, on, tz)?;
    Ok(parse_meeting_yaml(&resolved)?)
}

/// Return a Draft 2020-12 JSON Schema describing the YAML template format.
pub fn template_json_schema() -> JsonValue {
    json!({
        "$schema": "https://json-schema.org/draft/2020-12/schema",
        "$id": "https://donewhen.app/schemas/meeting-template.schema.json",
        "title": "Done When Meeting Template",
        "type": "object",
        "required": ["title", "sections"],
        "additionalProperties": false,
        "properties": {
            "title": { "type": "string", "minLength": 1 },
            "participants": {
                "type": "array",
                "items": { "type": "string", "minLength": 1 }
            },
            "durationMinutes": { "type": "integer", "minimum": 0 },
            "startTime": { "type": "string", "pattern": "^([01]?[0-9]|2[0-3]):[0-5][0-9]$" },
            "endTime": { "type": "string", "pattern": "^([01]?[0-9]|2[0-3]):[0-5][0-9]$" },
            "days": {
                "type": "array",
                "items": {
                    "type": "string",
                    "enum": ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"]
                }
            },
            "sections": {
                "type": "array",
                "minItems": 1,
                "items": { "$ref": "#/$defs/section" }
            }
        },
        "$defs": {
            "slug": {
                "type": "string",
                "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"
            },
            "rruleWhen": {
                "type": "string",
                "description": "Bounded iCalendar RRULE subset supporting FREQ, BYMONTH, BYMONTHDAY, BYDAY, BYSETPOS."
            },
            "commandAction": {
                "type": "object",
                "required": ["program"],
                "additionalProperties": false,
                "properties": {
                    "program": { "type": "string", "minLength": 1 },
                    "args": {
                        "type": "array",
                        "items": { "type": "string" },
                        "default": []
                    }
                }
            },
            "section": {
                "type": "object",
                "required": ["slug", "title"],
                "additionalProperties": false,
                "properties": {
                    "slug": { "$ref": "#/$defs/slug" },
                    "title": { "type": "string", "minLength": 1 },
                    "weight": { "type": "integer", "minimum": 0, "default": 1 },
                    "description": { "type": "string" },
                    "kind": { "const": "machineAction" },
                    "shortcut": { "type": "string", "minLength": 1 },
                    "command": { "$ref": "#/$defs/commandAction" },
                    "todos": {
                        "type": "array",
                        "items": {
                            "oneOf": [
                                { "$ref": "#/$defs/todoItem" },
                                { "$ref": "#/$defs/ratingTodo" },
                                { "$ref": "#/$defs/participantsDirective" }
                            ]
                        }
                    },
                    "items": {
                        "type": "array",
                        "items": { "$ref": "#/$defs/discussionItem" }
                    }
                },
                "if": {
                    "properties": { "kind": { "const": "machineAction" } },
                    "required": ["kind"]
                },
                "then": {
                    "oneOf": [
                        { "required": ["shortcut"] },
                        { "required": ["command"] }
                    ],
                    "not": {
                        "anyOf": [
                            { "required": ["todos"] },
                            { "required": ["items"] }
                        ]
                    }
                }
            },
            "todoItem": {
                "type": "object",
                "required": ["slug", "title"],
                "additionalProperties": false,
                "properties": {
                    "slug": { "$ref": "#/$defs/slug" },
                    "title": { "type": "string", "minLength": 1 },
                    "when": { "$ref": "#/$defs/rruleWhen" }
                }
            },
            "ratingTodo": {
                "type": "object",
                "required": ["kind", "slug", "title"],
                "additionalProperties": false,
                "properties": {
                    "kind": { "const": "rating" },
                    "slug": { "$ref": "#/$defs/slug" },
                    "title": { "type": "string", "minLength": 1 },
                    "when": { "$ref": "#/$defs/rruleWhen" }
                }
            },
            "participantsDirective": {
                "type": "object",
                "required": ["kind"],
                "additionalProperties": false,
                "properties": {
                    "kind": { "const": "participants" },
                    "order": { "type": "string", "enum": ["random", "sequential"], "default": "sequential" },
                    "when": { "$ref": "#/$defs/rruleWhen" }
                }
            },
            "discussionItem": {
                "type": "object",
                "required": ["slug", "title"],
                "additionalProperties": false,
                "properties": {
                    "slug": { "$ref": "#/$defs/slug", "not": { "const": "section" } },
                    "title": { "type": "string", "minLength": 1 },
                    "when": { "$ref": "#/$defs/rruleWhen" }
                }
            }
        }
    })
}

// ── Internal YAML parsing helpers ─────────────────────────────────────────────

fn push_err(errors: &mut Vec<ParseError>, message: impl Into<String>) {
    errors.push(ParseError {
        line: 1,
        message: message.into(),
    });
}

fn mapping_get<'a>(map: &'a Mapping, key: &str) -> Option<&'a YamlValue> {
    map.get(YamlValue::String(key.to_string()))
}

fn mapping_get_mut<'a>(map: &'a mut Mapping, key: &str) -> Option<&'a mut YamlValue> {
    map.get_mut(YamlValue::String(key.to_string()))
}

fn mapping_str<'a>(map: &'a Mapping, key: &str) -> Option<&'a str> {
    mapping_get(map, key).and_then(YamlValue::as_str)
}

fn yaml_scalar_to_string(v: &YamlValue) -> String {
    match v {
        YamlValue::String(s) => s.clone(),
        YamlValue::Number(n) => {
            if let Some(i) = n.as_i64() {
                i.to_string()
            } else if let Some(u) = n.as_u64() {
                u.to_string()
            } else {
                n.to_string()
            }
        }
        YamlValue::Bool(b) => b.to_string(),
        YamlValue::Null => String::new(),
        other => format!("{other:?}"),
    }
}

fn nonnegative_u32(v: &YamlValue) -> Option<u32> {
    if let Some(u) = v.as_u64() {
        return u32::try_from(u).ok();
    }
    if let Some(i) = v.as_i64() {
        return (i >= 0).then(|| u32::try_from(i).ok()).flatten();
    }
    if let Some(f) = v.as_f64()
        && f.is_finite()
        && f >= 0.0
        && f.fract() == 0.0
        && f <= f64::from(u32::MAX)
    {
        return Some(f as u32);
    }
    None
}

fn parse_list_field<'a>(
    field: &str,
    map: &'a Mapping,
    errors: &mut Vec<ParseError>,
) -> &'a [YamlValue] {
    let Some(raw) = mapping_get(map, field) else {
        return &[];
    };
    let Some(seq) = raw.as_sequence() else {
        push_err(errors, format!(r#""{field}" must be a list"#));
        return &[];
    };
    seq.as_slice()
}

fn to_paragraphs(raw: Option<&YamlValue>) -> Vec<String> {
    let Some(text) = raw.and_then(YamlValue::as_str) else {
        return Vec::new();
    };
    let mut paragraphs = Vec::new();
    let mut current = Vec::new();
    for line in text.split('\n') {
        if line.trim().is_empty() {
            let joined = current.join("\n").trim().to_string();
            if !joined.is_empty() {
                paragraphs.push(joined);
            }
            current.clear();
        } else {
            current.push(line);
        }
    }
    let joined = current.join("\n").trim().to_string();
    if !joined.is_empty() {
        paragraphs.push(joined);
    }
    paragraphs
}

fn parse_roster(raw: Option<&YamlValue>, errors: &mut Vec<ParseError>) -> Vec<String> {
    let Some(raw) = raw else {
        return Vec::new();
    };
    let Some(list) = raw.as_sequence() else {
        push_err(errors, r#""participants" must be a list of names"#);
        return Vec::new();
    };
    let mut names = Vec::new();
    for entry in list {
        let name = entry.as_str().map(|s| s.trim()).unwrap_or("");
        if name.is_empty() {
            push_err(
                errors,
                r#"Each entry in "participants" must be a non-empty name"#,
            );
            continue;
        }
        names.push(name.to_string());
    }
    names
}

fn parse_window(doc: &Mapping, errors: &mut Vec<ParseError>) -> Option<DailyMeetingWindow> {
    let start_val = mapping_get(doc, "startTime");
    let end_val = mapping_get(doc, "endTime");
    if start_val.is_none() && end_val.is_none() {
        return None;
    }
    let (Some(start), Some(end)) = (
        start_val.and_then(YamlValue::as_str),
        end_val.and_then(YamlValue::as_str),
    ) else {
        push_err(
            errors,
            r#"Scheduled meetings need both "startTime" and "endTime" as HH:MM strings"#,
        );
        return None;
    };
    let window = DailyMeetingWindow::new(start, end);
    if window.is_none() {
        push_err(
            errors,
            "Scheduled times must use HH:MM (24h) with endTime after startTime",
        );
    }
    window
}

fn parse_weekdays(raw: Option<&YamlValue>, errors: &mut Vec<ParseError>) -> Vec<Weekday> {
    let Some(raw) = raw else {
        return Vec::new();
    };
    let names: Vec<String> = if let Some(seq) = raw.as_sequence() {
        seq.iter().map(yaml_scalar_to_string).collect()
    } else {
        yaml_scalar_to_string(raw)
            .split(',')
            .map(ToOwned::to_owned)
            .collect()
    };

    let mut days = Vec::new();
    for raw_name in names {
        let name = raw_name.trim();
        if name.is_empty() {
            continue;
        }
        let Some(wd) = Weekday::from_template_name(name) else {
            push_err(errors, format!(r#"Unknown weekday "{name}" in "days""#));
            continue;
        };
        if !days.contains(&wd) {
            days.push(wd);
        }
    }
    days
}

fn parse_duration(
    raw: Option<&YamlValue>,
    window: Option<DailyMeetingWindow>,
    errors: &mut Vec<ParseError>,
) -> Option<u32> {
    let Some(raw) = raw else {
        if window.is_none() {
            push_err(
                errors,
                r#"Missing "durationMinutes" or a valid startTime + endTime"#,
            );
        }
        return window.map(|w| w.duration_minutes());
    };
    let Some(duration) = nonnegative_u32(raw) else {
        push_err(errors, r#""durationMinutes" must be a nonnegative integer"#);
        return None;
    };
    Some(duration)
}

fn validate_when(raw: Option<&YamlValue>, context: &str, errors: &mut Vec<ParseError>) {
    let Some(raw) = raw else {
        return;
    };
    let Some(rule) = raw.as_str() else {
        push_err(errors, format!("{context} when must be an RRULE string"));
        return;
    };
    if let Err(err) = DateCondition::parse(rule) {
        push_err(errors, format!("{context} when: {err}"));
    }
}

fn parse_command_action(
    raw: &YamlValue,
    slug: &str,
    errors: &mut Vec<ParseError>,
) -> Option<CommandAction> {
    let Some(map) = raw.as_mapping() else {
        push_err(
            errors,
            format!(
                "Machine action section {slug} command must be a mapping with program and optional args"
            ),
        );
        return None;
    };
    let program = mapping_str(map, "program")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    if program.is_empty() {
        push_err(
            errors,
            format!("Machine action section {slug} command needs a non-empty program"),
        );
        return None;
    }
    let mut args = Vec::new();
    if let Some(raw_args) = mapping_get(map, "args") {
        let Some(seq) = raw_args.as_sequence() else {
            push_err(
                errors,
                format!("Machine action section {slug} command.args must be a list of strings"),
            );
            return None;
        };
        for arg in seq {
            let Some(s) = arg.as_str() else {
                push_err(
                    errors,
                    format!("Machine action section {slug} command.args entries must be strings"),
                );
                return None;
            };
            args.push(s.to_string());
        }
    }
    Some(CommandAction { program, args })
}

fn parse_machine_action(
    section_map: &Mapping,
    slug: &str,
    errors: &mut Vec<ParseError>,
) -> Option<MachineAction> {
    let kind_val = mapping_get(section_map, "kind");
    let shortcut_val = mapping_get(section_map, "shortcut");
    let command_val = mapping_get(section_map, "command");

    let Some(kind_val) = kind_val else {
        if shortcut_val.is_some() || command_val.is_some() {
            push_err(
                errors,
                format!("Section {slug} needs kind: machineAction to use shortcut or command"),
            );
        }
        return None;
    };

    let kind_str = yaml_scalar_to_string(kind_val);
    if kind_str != "machineAction" {
        push_err(errors, format!("Unknown section kind {kind_str} in {slug}"));
        return None;
    }

    if mapping_get(section_map, "todos").is_some() || mapping_get(section_map, "items").is_some() {
        push_err(
            errors,
            format!("Machine action section {slug} cannot contain todos or items"),
        );
    }

    match (shortcut_val, command_val) {
        (Some(_), Some(_)) => {
            push_err(
                errors,
                format!(
                    "Machine action section {slug} must specify either shortcut or command, not both"
                ),
            );
            None
        }
        (Some(raw_shortcut), None) => {
            let name = raw_shortcut.as_str().map(|s| s.trim()).unwrap_or("");
            if name.is_empty() {
                push_err(
                    errors,
                    format!("Machine action section {slug} needs a non-empty shortcut"),
                );
                None
            } else {
                Some(MachineAction::Shortcut {
                    shortcut: name.to_string(),
                })
            }
        }
        (None, Some(raw_command)) => parse_command_action(raw_command, slug, errors)
            .map(|command| MachineAction::Command { command }),
        (None, None) => {
            push_err(
                errors,
                format!("Machine action section {slug} needs either a shortcut or a command"),
            );
            None
        }
    }
}

fn push_item(
    items: &mut Vec<MeetingItem>,
    section_slug: &str,
    item_slug: &str,
    item_title: &str,
    kind: ItemKind,
    is_participant: bool,
    errors: &mut Vec<ParseError>,
) {
    if item_slug.is_empty() {
        push_err(
            errors,
            format!(
                r#"A {} in section "{section_slug}" is missing "slug""#,
                kind.as_str()
            ),
        );
        return;
    }
    if kind == ItemKind::Item && item_slug == "section" {
        push_err(
            errors,
            r#"Item slug "section" is reserved — use a different slug"#,
        );
        return;
    }
    if !is_valid_slug(item_slug) {
        push_err(
            errors,
            format!(r#"Invalid slug "{item_slug}": must match [a-z0-9]+(-[a-z0-9]+)*"#),
        );
    } else if items.iter().any(|i| i.slug == item_slug) {
        push_err(
            errors,
            format!(r#"Duplicate slug "{item_slug}" in section "{section_slug}""#),
        );
        return;
    }
    if item_title.is_empty() {
        push_err(
            errors,
            format!(
                r#"{} "{item_slug}" in section "{section_slug}" is missing "title""#,
                kind.as_str()
            ),
        );
    }
    items.push(MeetingItem {
        slug: item_slug.to_string(),
        path: format!("{section_slug}/{item_slug}"),
        title: item_title.to_string(),
        kind,
        is_participant,
    });
}

fn add_item(
    items: &mut Vec<MeetingItem>,
    section_slug: &str,
    entry: &YamlValue,
    kind: ItemKind,
    errors: &mut Vec<ParseError>,
) {
    let Some(map) = entry.as_mapping() else {
        push_err(
            errors,
            format!(
                r#"Each {} in section "{section_slug}" must be a mapping with "slug" and "title""#,
                kind.as_str()
            ),
        );
        return;
    };
    let item_slug = mapping_str(map, "slug").unwrap_or("");
    let context_slug = if item_slug.is_empty() { "?" } else { item_slug };
    validate_when(
        mapping_get(map, "when"),
        &format!("Item {section_slug}/{context_slug}"),
        errors,
    );
    let item_title = mapping_str(map, "title").map(|s| s.trim()).unwrap_or("");
    push_item(
        items,
        section_slug,
        item_slug,
        item_title,
        kind,
        false,
        errors,
    );
}

fn parse_section(
    raw: &YamlValue,
    roster: &[String],
    errors: &mut Vec<ParseError>,
) -> Option<MeetingSection> {
    let Some(section_map) = raw.as_mapping() else {
        push_err(
            errors,
            r#"Each section must be a mapping with "slug" and "title""#,
        );
        return None;
    };

    if mapping_get(section_map, "when").is_some() {
        push_err(
            errors,
            "Section conditions are not supported; put when on its items",
        );
    }

    let slug = mapping_str(section_map, "slug").unwrap_or("").to_string();
    let section_title = mapping_str(section_map, "title")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();

    if slug.is_empty() {
        push_err(errors, r#"Section is missing "slug""#);
    } else if !is_valid_slug(&slug) {
        push_err(
            errors,
            format!(r#"Invalid slug "{slug}": must match [a-z0-9]+(-[a-z0-9]+)*"#),
        );
    }
    if section_title.is_empty() {
        let label = if slug.is_empty() { "?" } else { &slug };
        push_err(errors, format!(r#"Section "{label}" is missing "title""#));
    }

    let machine_action = parse_machine_action(section_map, &slug, errors);

    let mut weight = 1.0_f64;
    if let Some(raw_weight) = mapping_get(section_map, "weight") {
        if let Some(val) = nonnegative_u32(raw_weight) {
            weight = f64::from(val);
        } else {
            push_err(
                errors,
                format!(r#"Section "{slug}" weight must be a nonnegative integer"#),
            );
        }
    }

    let mut items = vec![MeetingItem {
        slug: "section".into(),
        path: format!("{slug}/section"),
        title: "Section".into(),
        kind: ItemKind::Item,
        is_participant: false,
    }];

    let mut participant_order = None;
    for entry in parse_list_field("todos", section_map, errors) {
        if let Some(map) = entry.as_mapping()
            && let Some(kind_val) = mapping_get(map, "kind")
        {
            let kind_str = yaml_scalar_to_string(kind_val);
            if kind_str == "rating" {
                if roster.is_empty() {
                    push_err(
                        errors,
                        format!(
                            r#"Section "{slug}" uses a rating but no top-level "participants" are defined"#
                        ),
                    );
                }
                add_item(&mut items, &slug, entry, ItemKind::Rating, errors);
                continue;
            }
            if kind_str != "participants" {
                push_err(
                    errors,
                    format!(
                        r#"Unknown todo kind "{kind_str}" in section "{slug}" (expected "participants")"#
                    ),
                );
                continue;
            }
            validate_when(
                mapping_get(map, "when"),
                &format!("Participants in {slug}"),
                errors,
            );
            if participant_order.is_some() {
                push_err(
                    errors,
                    format!(r#"Section "{slug}" has more than one participants directive"#),
                );
                continue;
            }
            let order = match mapping_get(map, "order") {
                None => ParticipantOrder::Sequential,
                Some(raw_order) => {
                    let s = yaml_scalar_to_string(raw_order);
                    match ParticipantOrder::parse(&s) {
                        Some(parsed) => parsed,
                        None => {
                            push_err(
                                errors,
                                format!(
                                    r#"Invalid participants order "{s}" in section "{slug}" (expected "random" or "sequential")"#
                                ),
                            );
                            ParticipantOrder::Sequential
                        }
                    }
                }
            };
            participant_order = Some(order);
            if roster.is_empty() {
                push_err(
                    errors,
                    format!(
                        r#"Section "{slug}" uses a participants directive but no top-level "participants" are defined"#
                    ),
                );
            }
            for name in roster {
                push_item(
                    &mut items,
                    &slug,
                    &slugify(name),
                    name,
                    ItemKind::Todo,
                    true,
                    errors,
                );
            }
        } else {
            add_item(&mut items, &slug, entry, ItemKind::Todo, errors);
        }
    }

    for entry in parse_list_field("items", section_map, errors) {
        add_item(&mut items, &slug, entry, ItemKind::Item, errors);
    }

    Some(MeetingSection {
        path: slug.clone(),
        slug,
        title: section_title,
        weight,
        paragraphs: to_paragraphs(mapping_get(section_map, "description")),
        items,
        participant_order,
        machine_action,
    })
}
