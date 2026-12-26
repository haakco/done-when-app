//! Pure host-configuration and filename-sanitization helpers for the desktop shell.

use std::collections::BTreeMap;
use std::fs;
use std::io::Write;
use std::path::{Component, Path, PathBuf};

use serde::{Deserialize, Serialize};
use thiserror::Error;

const DEFAULT_SUMMARY_BASENAME: &str = "meeting-summary";
const MAX_SUMMARY_BASENAME_LEN: usize = 120;
const DEFAULT_EXPORT_BASENAME: &str = "done-when-export";
/// Document types the app exports; anything else is refused, so a page cannot save a program.
const EXPORT_EXTENSIONS: &[&str] = &["md", "csv", "xlsx", "yaml"];
const MAX_NUMBERED_NAMES: u32 = 1000;

/// Errors raised while validating, loading, or persisting desktop host configuration.
#[derive(Debug, Error)]
pub enum DesktopHostError {
    #[error("{0}")]
    InvalidHost(String),
    #[error("{0}")]
    InvalidSummaryPath(String),
    #[error("Not sent: this request was made for {expected}, but the app now uses {active}.")]
    HostChanged { expected: String, active: String },
    #[error("Cannot save {0:?}: only .md, .csv, .xlsx and .yaml files can be exported.")]
    UnsupportedExport(String),
    #[error("Could not save {path}: {source}")]
    Save {
        path: PathBuf,
        #[source]
        source: std::io::Error,
    },
    #[error("failed to access desktop config file {path}: {source}")]
    Io {
        path: PathBuf,
        #[source]
        source: std::io::Error,
    },
    #[error("failed to parse or encode desktop config file {path}: {source}")]
    Json {
        path: PathBuf,
        #[source]
        source: serde_json::Error,
    },
}

/// Persisted desktop host selection stored under `app_config_dir()/desktop-config.json`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct DesktopConfig {
    pub host: String,
    /// Native sign-in client id seen for each host, so the saved account is still known offline.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub client_ids: BTreeMap<String, String>,
}

/// Validates and normalizes a Done When desktop host URL (no trailing slash).
///
/// Permits `https://...` as well as loopback `http://127.0.0.1` and `http://localhost`.
pub fn normalize_desktop_host(raw: &str) -> Result<String, DesktopHostError> {
    let trimmed = raw.trim().trim_end_matches('/');
    if trimmed.is_empty() {
        return Err(DesktopHostError::InvalidHost(
            "Host URL must not be empty.".to_owned(),
        ));
    }
    if trimmed
        .chars()
        .any(|ch| ch.is_whitespace() || ch.is_control())
        || trimmed.contains(['?', '#', '\\'])
    {
        return Err(DesktopHostError::InvalidHost(format!(
            "Host URL contains invalid characters: {trimmed:?}"
        )));
    }

    let valid = if let Some(rest) = trimmed.strip_prefix("https://") {
        let authority = rest.split('/').next().unwrap_or_default();
        !authority.is_empty()
    } else if let Some(rest) = trimmed
        .strip_prefix("http://127.0.0.1")
        .or_else(|| trimmed.strip_prefix("http://localhost"))
    {
        rest.is_empty() || rest.starts_with(':') || rest.starts_with('/')
    } else {
        false
    };

    if !valid {
        return Err(DesktopHostError::InvalidHost(
            "Host URL must start with https://, http://127.0.0.1, or http://localhost.".to_owned(),
        ));
    }
    Ok(trimmed.to_owned())
}

/// Loads desktop host config from disk, returning `default_host` when the file is missing.
pub fn load_desktop_config(
    path: &Path,
    default_host: &str,
) -> Result<DesktopConfig, DesktopHostError> {
    let content = match fs::read_to_string(path) {
        Ok(text) => text,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
            return Ok(DesktopConfig {
                host: normalize_desktop_host(default_host)?,
                client_ids: BTreeMap::new(),
            });
        }
        Err(source) => {
            return Err(DesktopHostError::Io {
                path: path.to_path_buf(),
                source,
            });
        }
    };
    let parsed: DesktopConfig =
        serde_json::from_str(&content).map_err(|source| DesktopHostError::Json {
            path: path.to_path_buf(),
            source,
        })?;
    Ok(DesktopConfig {
        host: normalize_desktop_host(&parsed.host)?,
        client_ids: parsed.client_ids,
    })
}

/// Validates and writes desktop host config to disk, creating parent directories if needed.
pub fn save_desktop_config(
    path: &Path,
    config: &DesktopConfig,
) -> Result<DesktopConfig, DesktopHostError> {
    let normalized = DesktopConfig {
        host: normalize_desktop_host(&config.host)?,
        client_ids: config.client_ids.clone(),
    };
    if let Some(parent) = path.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent).map_err(|source| DesktopHostError::Io {
            path: parent.to_path_buf(),
            source,
        })?;
    }
    let json =
        serde_json::to_string_pretty(&normalized).map_err(|source| DesktopHostError::Json {
            path: path.to_path_buf(),
            source,
        })?;
    fs::write(path, json).map_err(|source| DesktopHostError::Io {
        path: path.to_path_buf(),
        source,
    })?;
    Ok(normalized)
}

/// Resolves the active host using `env_override` (`DONE_WHEN_HOST`), then config file, then default.
pub fn resolve_desktop_host(
    env_override: Option<&str>,
    config_path: &Path,
    default_host: &str,
) -> Result<String, DesktopHostError> {
    if let Some(raw_env) = env_override.map(str::trim).filter(|s| !s.is_empty()) {
        return normalize_desktop_host(raw_env);
    }
    Ok(load_desktop_config(config_path, default_host)?.host)
}

/// Refuses a request made for another host, so one host's credentials never reach the next.
pub fn require_active_host(expected: &str, active: &str) -> Result<(), DesktopHostError> {
    if expected == active {
        return Ok(());
    }
    Err(DesktopHostError::HostChanged {
        expected: expected.to_owned(),
        active: active.to_owned(),
    })
}

/// Sanitizes a suggested summary filename into a safe single basename ending in `.md`.
#[must_use]
pub fn sanitize_summary_filename(raw: &str) -> String {
    let leaf = safe_leaf(raw);
    let stem = match leaf.rsplit_once('.') {
        Some((stem, ext)) if ext.eq_ignore_ascii_case("md") => stem,
        _ => &leaf,
    };
    format!("{}.md", safe_stem(stem, DEFAULT_SUMMARY_BASENAME))
}

/// Sanitizes an export's file name, keeping its extension and refusing unknown ones.
pub fn sanitize_export_filename(raw: &str) -> Result<String, DesktopHostError> {
    let leaf = safe_leaf(raw);
    let unsupported = || DesktopHostError::UnsupportedExport(raw.to_owned());
    let (stem, ext) = leaf.rsplit_once('.').ok_or_else(unsupported)?;
    let ext = ext.to_ascii_lowercase();
    if !EXPORT_EXTENSIONS.contains(&ext.as_str()) {
        return Err(unsupported());
    }
    Ok(format!(
        "{}.{ext}",
        safe_stem(stem, DEFAULT_EXPORT_BASENAME)
    ))
}

/// The last path segment of `raw` without characters a file name may not hold.
fn safe_leaf(raw: &str) -> String {
    let leaf = raw
        .trim()
        .rsplit(['/', '\\'])
        .next()
        .unwrap_or_default()
        .trim();
    let cleaned: String = leaf
        .chars()
        .filter(|ch| !ch.is_control() && !matches!(ch, '<' | '>' | ':' | '"' | '|' | '?' | '*'))
        .collect();
    cleaned.replace("..", "").trim().to_owned()
}

fn safe_stem(stem: &str, fallback: &str) -> String {
    let bounded: String = stem
        .trim()
        .trim_matches('.')
        .chars()
        .take(MAX_SUMMARY_BASENAME_LEN)
        .collect();
    let trimmed = bounded.trim().trim_matches('.');
    if trimmed.is_empty() {
        fallback.to_owned()
    } else {
        trimmed.to_owned()
    }
}

/// Writes a new file and returns where it went. An existing file is never replaced: the name
/// gets a number instead, as in `summary (2).md`.
pub fn write_new_file(target: &Path, contents: &[u8]) -> Result<PathBuf, DesktopHostError> {
    let failed = |path: &Path, source: std::io::Error| DesktopHostError::Save {
        path: path.to_path_buf(),
        source,
    };
    if let Some(parent) = target.parent() {
        fs::create_dir_all(parent).map_err(|source| failed(parent, source))?;
    }
    for number in 1..=MAX_NUMBERED_NAMES {
        let path = numbered_path(target, number);
        match fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&path)
        {
            Ok(mut file) => {
                return match file.write_all(contents) {
                    Ok(()) => Ok(path),
                    Err(source) => {
                        // The file is ours and incomplete, so leave nothing behind.
                        let _ = fs::remove_file(&path);
                        Err(failed(&path, source))
                    }
                };
            }
            Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => {}
            Err(source) => return Err(failed(&path, source)),
        }
    }
    Err(failed(
        target,
        std::io::Error::from(std::io::ErrorKind::AlreadyExists),
    ))
}

fn numbered_path(target: &Path, number: u32) -> PathBuf {
    if number == 1 {
        return target.to_path_buf();
    }
    let stem = target.file_stem().unwrap_or_default().to_string_lossy();
    let name = match target.extension() {
        Some(ext) => format!("{stem} ({number}).{}", ext.to_string_lossy()),
        None => format!("{stem} ({number})"),
    };
    target.with_file_name(name)
}

/// Validates a destination path for saving a Markdown summary.
///
/// Rejects empty/relative paths, control characters, `..` traversal, non-`.md` files,
/// symlink targets, and any path that resolves outside `allowed_roots`.
pub fn validate_summary_save_path(
    raw_path: &str,
    allowed_roots: &[PathBuf],
) -> Result<PathBuf, DesktopHostError> {
    let trimmed = raw_path.trim();
    if trimmed.is_empty() {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must not be empty.".to_owned(),
        ));
    }
    if trimmed.chars().any(char::is_control) {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path contains control characters.".to_owned(),
        ));
    }
    if allowed_roots.is_empty() {
        return Err(DesktopHostError::InvalidSummaryPath(
            "No allowed summary output directory is available.".to_owned(),
        ));
    }

    let target = Path::new(trimmed);
    if !target.is_absolute() {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must be absolute.".to_owned(),
        ));
    }
    if target
        .components()
        .any(|component| matches!(component, Component::ParentDir))
    {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must not contain '..' traversal.".to_owned(),
        ));
    }

    validate_markdown_filename(target)?;

    if let Ok(meta) = fs::symlink_metadata(target)
        && meta.file_type().is_symlink()
    {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Refusing to overwrite symlink summary target.".to_owned(),
        ));
    }

    let resolved_target = resolve_with_canonical_ancestor(target)?;
    let is_allowed = allowed_roots.iter().any(|root| {
        resolve_with_canonical_ancestor(root).is_ok_and(|resolved_root| {
            resolved_target != resolved_root && resolved_target.starts_with(&resolved_root)
        })
    });
    if !is_allowed {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must be inside Documents, Downloads, or app data.".to_owned(),
        ));
    }

    Ok(resolved_target)
}

fn validate_markdown_filename(target: &Path) -> Result<(), DesktopHostError> {
    let Some(file_name) = target.file_name().and_then(|name| name.to_str()) else {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must include a valid file name.".to_owned(),
        ));
    };
    let has_md_ext = target
        .extension()
        .and_then(|ext| ext.to_str())
        .is_some_and(|ext| ext.eq_ignore_ascii_case("md"));
    let stem = file_name
        .get(..file_name.len().saturating_sub(3))
        .unwrap_or_default()
        .trim_matches('.');
    if !has_md_ext || stem.is_empty() {
        return Err(DesktopHostError::InvalidSummaryPath(
            "Summary output path must be a non-empty .md file name.".to_owned(),
        ));
    }
    Ok(())
}

fn resolve_with_canonical_ancestor(path: &Path) -> Result<PathBuf, DesktopHostError> {
    let mut missing_segments = Vec::new();
    let mut cursor = path;
    while !cursor.exists() {
        let Some(name) = cursor.file_name() else {
            return Err(DesktopHostError::InvalidSummaryPath(
                "Summary output path has no existing root ancestor.".to_owned(),
            ));
        };
        missing_segments.push(name.to_os_string());
        let Some(parent) = cursor.parent() else {
            return Err(DesktopHostError::InvalidSummaryPath(
                "Summary output path has no existing root ancestor.".to_owned(),
            ));
        };
        cursor = parent;
    }

    let mut resolved = fs::canonicalize(cursor).map_err(|err| {
        DesktopHostError::InvalidSummaryPath(format!(
            "Failed to resolve summary path ancestor {}: {err}",
            cursor.display()
        ))
    })?;
    for segment in missing_segments.into_iter().rev() {
        resolved.push(segment);
    }
    Ok(resolved)
}

#[cfg(test)]
mod tests {
    use std::time::{SystemTime, UNIX_EPOCH};

    use super::*;

    fn temp_config_path(label: &str) -> PathBuf {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .expect("clock")
            .as_nanos();
        std::env::temp_dir()
            .join(format!("done-when-desktop-host-{label}-{nanos}"))
            .join("desktop-config.json")
    }

    #[test]
    fn normalize_host_accepts_https_and_loopback_http() {
        assert_eq!(
            normalize_desktop_host("https://done-when.custd.dev/").unwrap(),
            "https://done-when.custd.dev"
        );
        assert_eq!(
            normalize_desktop_host("  http://127.0.0.1:4173/// ").unwrap(),
            "http://127.0.0.1:4173"
        );
        assert_eq!(
            normalize_desktop_host("http://localhost:8080").unwrap(),
            "http://localhost:8080"
        );
        assert_eq!(
            normalize_desktop_host("http://localhost").unwrap(),
            "http://localhost"
        );
    }

    #[test]
    fn normalize_host_rejects_insecure_and_spoofed_urls() {
        for bad in [
            "",
            "   ",
            "http://done-when.custd.dev",
            "http://localhost.evil.example",
            "http://127.0.0.1.evil.example",
            "https://",
            "https:///path",
            "ftp://done-when.custd.dev",
            "https://done-when.custd.dev?x=1",
            "https://done-when.custd.dev#frag",
            "https://done-when.custd.dev\\evil",
            "https://done when.custd.dev",
        ] {
            assert!(
                normalize_desktop_host(bad).is_err(),
                "expected rejection for {bad:?}"
            );
        }
    }

    #[test]
    fn config_round_trips_and_respects_env_override() {
        let path = temp_config_path("roundtrip");
        let default_host = "https://done-when.custd.dev";

        assert_eq!(
            resolve_desktop_host(None, &path, default_host).unwrap(),
            default_host
        );

        let saved = save_desktop_config(
            &path,
            &DesktopConfig {
                host: "http://127.0.0.1:4173/".to_owned(),
                client_ids: BTreeMap::from([("https://a.example".to_owned(), "cid".to_owned())]),
            },
        )
        .unwrap();
        assert_eq!(saved.host, "http://127.0.0.1:4173");
        assert_eq!(
            resolve_desktop_host(None, &path, default_host).unwrap(),
            "http://127.0.0.1:4173"
        );
        assert_eq!(
            resolve_desktop_host(Some("https://staging.example.test/"), &path, default_host)
                .unwrap(),
            "https://staging.example.test"
        );

        if let Some(parent) = path.parent() {
            let _ = fs::remove_dir_all(parent);
        }
    }

    #[test]
    fn sanitize_summary_filename_strips_traversal_and_enforces_md() {
        assert_eq!(sanitize_summary_filename("weekly-sync"), "weekly-sync.md");
        assert_eq!(
            sanitize_summary_filename("weekly-sync.md"),
            "weekly-sync.md"
        );
        assert_eq!(
            sanitize_summary_filename("weekly-sync.MD"),
            "weekly-sync.md"
        );
        assert_eq!(sanitize_summary_filename("../../etc/passwd"), "passwd.md");
        assert_eq!(
            sanitize_summary_filename("dir\\sub\\Report: Q4*.md"),
            "Report Q4.md"
        );
        assert_eq!(sanitize_summary_filename(".."), "meeting-summary.md");
        assert_eq!(sanitize_summary_filename("   "), "meeting-summary.md");
        assert_eq!(sanitize_summary_filename(".md"), "meeting-summary.md");
    }

    #[test]
    fn exports_keep_known_extensions_and_refuse_programs() {
        assert_eq!(
            sanitize_export_filename("../a/Weekly: sync.XLSX").unwrap(),
            "Weekly sync.xlsx"
        );
        assert_eq!(
            sanitize_export_filename(".csv").unwrap(),
            "done-when-export.csv"
        );
        for bad in ["run.command", "x.exe", "noextension", "a.md.app", ""] {
            assert!(sanitize_export_filename(bad).is_err(), "{bad:?}");
        }
    }

    #[test]
    fn saving_twice_keeps_both_files() {
        let target = temp_config_path("saves").with_file_name("Weekly sync.md");
        let first = write_new_file(&target, b"first").unwrap();
        let second = write_new_file(&target, b"second").unwrap();
        let third = write_new_file(&target, b"third").unwrap();
        assert_eq!(first, target);
        assert!(second.ends_with("Weekly sync (2).md"));
        assert!(third.ends_with("Weekly sync (3).md"));
        assert_eq!(fs::read(&first).unwrap(), b"first");
        assert_eq!(fs::read(&second).unwrap(), b"second");
        let _ = fs::remove_dir_all(target.parent().unwrap());
    }

    #[test]
    fn a_request_made_for_another_host_is_refused() {
        assert!(require_active_host("https://a.example", "https://a.example").is_ok());
        let err = require_active_host("https://a.example", "https://b.example").unwrap_err();
        assert!(err.to_string().starts_with("Not sent:"), "{err}");
    }
}
