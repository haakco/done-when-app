//! Tauri v2 desktop shell exposing window, overlay, action-rule, and summary
//! commands over `done-when-desktop-logic`.

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use done_when_client::{
    ClientSession, DEFAULT_HOST, LocalRunSnapshot, LocalStore, MeetingApiClient, MeetingRun,
    MeetingTypeSummary, RawHttpResponse, SyncClient,
};
use done_when_desktop_logic::{
    ActionDecision, ActionExecutionResult, ActionRule, ActionRuleStore, ActionSpec, DesktopConfig,
    OverlaySettings, authorize_action_execution, evaluate_action as evaluate_spec, execute_action,
    load_action_rule_store, load_overlay_settings, normalize_desktop_host, reset_to_meeting_hud,
    resolve_desktop_host, sanitize_summary_filename, save_action_rule_store, save_desktop_config,
    save_overlay_settings as persist_overlay_settings, set_allow_everything_checked,
    validate_summary_save_path,
};
use serde::{Deserialize, Serialize};
use tauri::menu::{Menu, MenuItem, Submenu};
use tauri::{AppHandle, Emitter, Manager, PhysicalPosition, PhysicalSize, WebviewWindow};

const OVERLAY_FILE_NAME: &str = "overlay-settings.json";
const ACTION_RULES_FILE_NAME: &str = "action-rules.json";
const DESKTOP_CONFIG_FILE_NAME: &str = "desktop-config.json";
const DONE_WHEN_HOST_ENV: &str = "DONE_WHEN_HOST";
const SUMMARY_DIR_NAME: &str = "DoneWhen";
const MENU_ID_DISABLE_CLICK_THROUGH: &str = "disable-click-through";
const CLICK_THROUGH_DISABLED_EVENT: &str = "desktop:click-through-disabled";
const MIN_SNAP_WIDTH: u32 = 440;

/// Session state reported to the desktop WebView for host display and sign-in controls.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopSessionInfo {
    pub host: String,
    pub signed_in: bool,
    pub auth_available: bool,
}

/// Request header forwarded through `desktop_api_request`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopApiHeader {
    pub name: String,
    pub value: String,
}

/// Relative API request proxied through `ClientSession::raw_request`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopApiRequest {
    pub method: String,
    pub path: String,
    #[serde(default)]
    pub body: Option<String>,
    #[serde(default)]
    pub headers: Vec<DesktopApiHeader>,
}

/// Serializable workspace import counts returned by `desktop_import_workspace`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopImportReport {
    pub types_imported: usize,
    pub types_skipped: usize,
    pub runs_imported: usize,
    pub runs_skipped: usize,
    pub events_imported: usize,
    pub notes_imported: usize,
    pub ratings_imported: usize,
}

/// Local SQLite library snapshot returned by `desktop_local_library`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopLocalLibrary {
    pub types: Vec<MeetingTypeSummary>,
    pub runs: Vec<MeetingRun>,
    pub latest_run_id: Option<String>,
    pub pending_outbox_count: usize,
}

/// Result of flushing the local SQLite outbox and pulling remote state via `desktop_sync_now`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopSyncReport {
    pub flushed: usize,
    pub remaining: usize,
    pub online: bool,
    pub last_error: Option<String>,
    pub latest_run_id: Option<String>,
}

/// Platform capability flags reported to the WebView so unsupported features
/// can be shown disabled with a clear reason (K-D6).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PlatformCapabilities {
    pub os: String,
    pub is_wayland: bool,
    pub always_on_top_supported: bool,
    pub always_on_top_reason: Option<String>,
    pub positioning_supported: bool,
    pub positioning_reason: Option<String>,
    pub transparency_supported: bool,
    pub transparency_reason: Option<String>,
    pub click_through_supported: bool,
    pub click_through_reason: Option<String>,
    pub shortcuts_supported: bool,
    pub shortcuts_reason: Option<String>,
}

/// Pure Wayland detection helper based on standard session environment values.
#[must_use]
pub fn detect_wayland(wayland_display: Option<&str>, xdg_session_type: Option<&str>) -> bool {
    if wayland_display.is_some_and(|v| !v.trim().is_empty()) {
        return true;
    }
    xdg_session_type.is_some_and(|v| v.trim().eq_ignore_ascii_case("wayland"))
}

/// Computes `(width, height, x, y)` for right-quarter snap within a monitor work area.
#[must_use]
pub fn compute_right_quarter_rect(
    origin_x: i32,
    origin_y: i32,
    work_width: u32,
    work_height: u32,
) -> (u32, u32, i32, i32) {
    let target_width = (work_width / 4).max(MIN_SNAP_WIDTH).min(work_width);
    let offset_x = work_width.saturating_sub(target_width);
    let x = origin_x.saturating_add(i32::try_from(offset_x).unwrap_or(i32::MAX));
    (target_width, work_height, x, origin_y)
}

fn current_platform_capabilities() -> PlatformCapabilities {
    let os = std::env::consts::OS.to_owned();
    let wayland_display = std::env::var("WAYLAND_DISPLAY").ok();
    let xdg_session_type = std::env::var("XDG_SESSION_TYPE").ok();
    let is_wayland = cfg!(target_os = "linux")
        && detect_wayland(wayland_display.as_deref(), xdg_session_type.as_deref());

    let (always_on_top_supported, always_on_top_reason) = if is_wayland {
        (
            false,
            Some("Wayland compositors restrict always-on-top windows.".to_owned()),
        )
    } else {
        (true, None)
    };

    let (positioning_supported, positioning_reason) = if is_wayland {
        (
            false,
            Some("Wayland compositors control window placement.".to_owned()),
        )
    } else {
        (true, None)
    };

    let (click_through_supported, click_through_reason) = if is_wayland {
        (
            false,
            Some("Wayland click-through depends on compositor support.".to_owned()),
        )
    } else {
        (true, None)
    };

    let (shortcuts_supported, shortcuts_reason) = if cfg!(target_os = "macos") {
        (true, None)
    } else {
        (
            false,
            Some("Runs a macOS Shortcut (available on macOS only).".to_owned()),
        )
    };

    PlatformCapabilities {
        os,
        is_wayland,
        always_on_top_supported,
        always_on_top_reason,
        positioning_supported,
        positioning_reason,
        transparency_supported: true,
        transparency_reason: None,
        click_through_supported,
        click_through_reason,
        shortcuts_supported,
        shortcuts_reason,
    }
}

fn config_file_path(app: &AppHandle, file_name: &str) -> Result<PathBuf, String> {
    let dir = app
        .path()
        .app_config_dir()
        .map_err(|err| format!("failed to resolve app config directory: {err}"))?;
    Ok(dir.join(file_name))
}

fn app_data_dir_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_data_dir()
        .map_err(|err| format!("Failed to resolve app data directory: {err}"))
}

fn open_desktop_local_store(data_dir: &Path, host: &str) -> Result<LocalStore, String> {
    let owner_key = ClientSession::new(host).owner_identity();
    LocalStore::open_scoped(data_dir, host, &owner_key)
        .map_err(|err| format!("Failed to open local database: {err}"))
}

fn allowed_summary_roots(app: &AppHandle) -> Vec<PathBuf> {
    let mut roots = Vec::new();
    if let Ok(dir) = app.path().document_dir() {
        roots.push(dir);
    }
    if let Ok(dir) = app.path().download_dir() {
        roots.push(dir);
    }
    if let Ok(dir) = app.path().app_data_dir() {
        roots.push(dir);
    }
    roots
}

fn active_desktop_host(app: &AppHandle) -> Result<String, String> {
    let path = config_file_path(app, DESKTOP_CONFIG_FILE_NAME)?;
    let env_host = std::env::var(DONE_WHEN_HOST_ENV).ok();
    resolve_desktop_host(env_host.as_deref(), &path, DEFAULT_HOST).map_err(|err| err.to_string())
}

fn probe_session(host: &str) -> DesktopSessionInfo {
    let session = ClientSession::new(host);
    let Ok(discovery) = session.discovery() else {
        return DesktopSessionInfo {
            host: session.host,
            signed_in: false,
            auth_available: false,
        };
    };
    let auth_available = discovery.native_sign_in.is_some();
    let signed_in = auth_available && session.signed_in().unwrap_or(false);
    DesktopSessionInfo {
        host: session.host,
        signed_in,
        auth_available,
    }
}

fn open_system_browser(url: &str) -> Result<(), String> {
    let trimmed = url.trim();
    if !(trimmed.starts_with("https://") || trimmed.starts_with("http://")) {
        return Err("Refusing to open non-HTTP sign-in URL.".to_owned());
    }

    #[cfg(target_os = "macos")]
    {
        Command::new("open")
            .arg(trimmed)
            .spawn()
            .map_err(|err| format!("failed to open browser: {err}"))?;
        Ok(())
    }

    #[cfg(target_os = "windows")]
    {
        Command::new("rundll32")
            .args(["url.dll,FileProtocolHandler", trimmed])
            .spawn()
            .map_err(|err| format!("failed to open browser: {err}"))?;
        Ok(())
    }

    #[cfg(all(unix, not(target_os = "macos")))]
    {
        Command::new("xdg-open")
            .arg(trimmed)
            .spawn()
            .map_err(|err| format!("failed to open browser: {err}"))?;
        Ok(())
    }
}

async fn run_blocking<T, F>(task: F) -> Result<T, String>
where
    T: Send + 'static,
    F: FnOnce() -> Result<T, String> + Send + 'static,
{
    tauri::async_runtime::spawn_blocking(task)
        .await
        .map_err(|err| format!("desktop task failed: {err}"))?
}

#[tauri::command]
async fn set_desktop_host(app: AppHandle, host: String) -> Result<DesktopSessionInfo, String> {
    let normalized = normalize_desktop_host(&host).map_err(|err| err.to_string())?;
    let path = config_file_path(&app, DESKTOP_CONFIG_FILE_NAME)?;
    run_blocking(move || {
        let saved = save_desktop_config(&path, &DesktopConfig { host: normalized })
            .map_err(|err| err.to_string())?;
        Ok(probe_session(&saved.host))
    })
    .await
}

#[tauri::command]
async fn desktop_get_session(app: AppHandle) -> Result<DesktopSessionInfo, String> {
    let host = active_desktop_host(&app)?;
    run_blocking(move || Ok(probe_session(&host))).await
}

#[tauri::command]
async fn desktop_sign_in(app: AppHandle) -> Result<DesktopSessionInfo, String> {
    let host = active_desktop_host(&app)?;
    run_blocking(move || {
        let session = ClientSession::new(host.clone());
        let native = session.native_sign_in().map_err(|err| err.to_string())?;
        let mut open_err: Option<String> = None;
        native
            .sign_in(|url| {
                if let Err(err) = open_system_browser(url) {
                    open_err = Some(err);
                }
            })
            .map_err(|err| match open_err {
                Some(browser_err) => format!("{err} ({browser_err})"),
                None => err.to_string(),
            })?;
        Ok(probe_session(&host))
    })
    .await
}

#[tauri::command]
async fn desktop_sign_out(
    app: AppHandle,
    force: Option<bool>,
) -> Result<DesktopSessionInfo, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    let force_sign_out = force.unwrap_or(false);
    run_blocking(move || {
        let session = ClientSession::new(host.clone());
        let owner_key = session.owner_identity();
        let db_path = LocalStore::scoped_db_path(&data_dir, &host, &owner_key);
        if db_path.is_file() {
            let store = LocalStore::open(&db_path)
                .map_err(|err| format!("Failed to inspect local changes before sign-out: {err}"))?;
            let unsent = store
                .unsent_outbox_count()
                .map_err(|err| format!("Failed to check unsent offline changes: {err}"))?;
            drop(store);
            if unsent > 0 && !force_sign_out {
                return Err(format!(
                    "Blocked: {unsent} unsent offline change(s) have not synced yet. Sync before signing out or confirm force sign-out."
                ));
            }
        }
        let native = session
            .native_sign_in()
            .map_err(|err| format!("Sign-out failed: {err}"))?;
        native
            .sign_out()
            .map_err(|err| format!("Sign-out failed: {err}"))?;
        if db_path.is_file() {
            LocalStore::remove_db_files(&db_path)
                .map_err(|err| format!("Failed to clear local account cache: {err}"))?;
        }
        Ok(probe_session(&host))
    })
    .await
}

#[tauri::command]
async fn desktop_api_request(
    app: AppHandle,
    request: DesktopApiRequest,
) -> Result<RawHttpResponse, String> {
    let host = active_desktop_host(&app)?;
    run_blocking(move || {
        let session = ClientSession::new(host);
        let headers: Vec<(String, String)> = request
            .headers
            .into_iter()
            .map(|header| (header.name, header.value))
            .collect();
        session
            .raw_request(
                &request.method,
                &request.path,
                request.body.as_deref(),
                &headers,
            )
            .map_err(|err| err.to_string())
    })
    .await
}

#[tauri::command]
fn desktop_default_summary_path(
    app: AppHandle,
    suggested_filename: String,
) -> Result<String, String> {
    let base_dir = app
        .path()
        .document_dir()
        .or_else(|_| app.path().download_dir())
        .or_else(|_| app.path().app_data_dir())
        .map_err(|err| format!("failed to resolve summary output directory: {err}"))?;
    let file_name = sanitize_summary_filename(&suggested_filename);
    Ok(base_dir
        .join(SUMMARY_DIR_NAME)
        .join(file_name)
        .to_string_lossy()
        .into_owned())
}

#[tauri::command]
async fn desktop_import_workspace(
    app: AppHandle,
    folder_path: String,
    force: Option<bool>,
) -> Result<DesktopImportReport, String> {
    let trimmed = folder_path.trim().to_owned();
    if trimmed.is_empty() {
        return Err("Workspace folder path must not be empty.".to_owned());
    }
    let host = active_desktop_host(&app)?;
    let force_overwrite = force.unwrap_or(false);
    run_blocking(move || {
        let folder = Path::new(&trimmed);
        if !folder.is_dir() {
            return Err(format!("Workspace folder not found: {}", folder.display()));
        }
        let session = ClientSession::new(host);
        let report = session
            .import_workspace_with_options(
                folder,
                None,
                &done_when_client::ImportOptions {
                    force: force_overwrite,
                    state_path: None,
                },
            )
            .map_err(|err| format!("Import failed: {err}"))?;
        if !report.failed_types.is_empty() || !report.failed_runs.is_empty() {
            let mut details = Vec::new();
            for failure in &report.failed_types {
                details.push(format!("type {}: {}", failure.item, failure.error));
            }
            for failure in &report.failed_runs {
                details.push(format!("run {}: {}", failure.item, failure.error));
            }
            return Err(format!(
                "Import completed with failures: {}",
                details.join("; ")
            ));
        }
        Ok(DesktopImportReport {
            types_imported: report.types_imported,
            types_skipped: report.types_skipped,
            runs_imported: report.runs_imported,
            runs_skipped: report.runs_skipped,
            events_imported: report.events_imported,
            notes_imported: report.notes_imported,
            ratings_imported: report.ratings_imported,
        })
    })
    .await
}

#[tauri::command]
async fn desktop_local_library(app: AppHandle) -> Result<DesktopLocalLibrary, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let store = open_desktop_local_store(&data_dir, &host)?;
        let types = store.list_meeting_types().map_err(|err| err.to_string())?;
        let runs = store.list_runs().map_err(|err| err.to_string())?;
        let latest_run_id = store.latest_run_id().map_err(|err| err.to_string())?;
        let pending_outbox_count = store
            .unsent_outbox_count()
            .map_err(|err| err.to_string())?;
        Ok(DesktopLocalLibrary {
            types,
            runs,
            latest_run_id,
            pending_outbox_count,
        })
    })
    .await
}

#[tauri::command]
async fn desktop_local_run(
    app: AppHandle,
    run_id: String,
) -> Result<Option<LocalRunSnapshot>, String> {
    let trimmed = run_id.trim().to_owned();
    if trimmed.is_empty() {
        return Err("Run ID must not be empty.".to_owned());
    }
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let store = open_desktop_local_store(&data_dir, &host)?;
        store.load_run(&trimmed).map_err(|err| err.to_string())
    })
    .await
}

#[tauri::command]
async fn desktop_sync_now(
    app: AppHandle,
    run_id: Option<String>,
) -> Result<DesktopSyncReport, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let store = open_desktop_local_store(&data_dir, &host)?;
        let session = ClientSession::new(host);
        let api = MeetingApiClient::from_session(&session)
            .map_err(|err| format!("Sync authentication failed: {err}"))?;
        let mut sync = SyncClient::new(store, api);
        let flush = sync
            .flush_outbox()
            .map_err(|err| format!("Sync failed: {err}"))?;
        let mut last_error = flush.last_error;
        if flush.parked > 0 && last_error.is_none() {
            last_error = Some(format!(
                "{} change(s) were refused by the server and parked.",
                flush.parked
            ));
        }
        let mut latest_run_id = sync.current_run_id().map_err(|err| err.to_string())?;
        if flush.online {
            match sync.pull_library() {
                Ok(view) => {
                    if let Some(id) = view.latest_run_id {
                        latest_run_id = Some(id);
                    }
                }
                Err(err) if !err.is_network() && last_error.is_none() => {
                    last_error = Some(format!("Library refresh failed: {err}"));
                }
                Err(_) => {}
            }
            if let Some(target_run_id) = run_id.as_deref().map(str::trim).filter(|s| !s.is_empty())
                && let Err(err) = sync.pull_run(target_run_id)
                && !err.is_network()
                && last_error.is_none()
            {
                last_error = Some(format!("Run refresh failed: {err}"));
            }
        }
        Ok(DesktopSyncReport {
            flushed: flush.flushed,
            remaining: flush.remaining + flush.parked,
            online: flush.online,
            last_error,
            latest_run_id,
        })
    })
    .await
}

#[tauri::command]
fn get_platform_capabilities() -> PlatformCapabilities {
    current_platform_capabilities()
}

#[tauri::command]
fn set_always_on_top(window: WebviewWindow, enabled: bool) -> Result<(), String> {
    let caps = current_platform_capabilities();
    if !caps.always_on_top_supported {
        return Err(caps
            .always_on_top_reason
            .unwrap_or_else(|| "Always-on-top is not supported on this platform.".to_owned()));
    }
    window
        .set_always_on_top(enabled)
        .map_err(|err| format!("failed to update always-on-top: {err}"))
}

#[tauri::command]
fn snap_right_quarter(window: WebviewWindow) -> Result<(), String> {
    let caps = current_platform_capabilities();
    if !caps.positioning_supported {
        return Err(caps.positioning_reason.unwrap_or_else(|| {
            "Window positioning is not supported on this platform.".to_owned()
        }));
    }

    let monitor = window
        .current_monitor()
        .map_err(|err| format!("failed to query current monitor: {err}"))?
        .ok_or_else(|| "no active monitor found for window".to_owned())?;
    let area = monitor.work_area();
    let (width, height, x, y) = compute_right_quarter_rect(
        area.position.x,
        area.position.y,
        area.size.width,
        area.size.height,
    );

    window
        .set_size(PhysicalSize::new(width, height))
        .map_err(|err| format!("failed to resize window: {err}"))?;
    window
        .set_position(PhysicalPosition::new(x, y))
        .map_err(|err| format!("failed to move window: {err}"))
}

#[tauri::command]
fn set_click_through(window: WebviewWindow, enabled: bool) -> Result<(), String> {
    let caps = current_platform_capabilities();
    if !caps.click_through_supported {
        return Err(caps
            .click_through_reason
            .unwrap_or_else(|| "Click-through is not supported on this platform.".to_owned()));
    }
    window
        .set_ignore_cursor_events(enabled)
        .map_err(|err| format!("failed to update click-through: {err}"))
}

#[tauri::command]
fn get_overlay_settings(app: AppHandle) -> Result<OverlaySettings, String> {
    let path = config_file_path(&app, OVERLAY_FILE_NAME)?;
    load_overlay_settings(&path).map_err(|err| err.to_string())
}

#[tauri::command]
fn save_overlay_settings(
    app: AppHandle,
    window: WebviewWindow,
    settings: OverlaySettings,
) -> Result<OverlaySettings, String> {
    let path = config_file_path(&app, OVERLAY_FILE_NAME)?;
    persist_overlay_settings(&path, &settings).map_err(|err| err.to_string())?;
    apply_overlay_window_flags(&window, &settings);
    Ok(settings)
}

#[tauri::command]
fn reset_overlay_settings(
    app: AppHandle,
    window: WebviewWindow,
) -> Result<OverlaySettings, String> {
    let defaults = reset_to_meeting_hud();
    let path = config_file_path(&app, OVERLAY_FILE_NAME)?;
    persist_overlay_settings(&path, &defaults).map_err(|err| err.to_string())?;
    apply_overlay_window_flags(&window, &defaults);
    Ok(defaults)
}

fn apply_overlay_window_flags(window: &WebviewWindow, settings: &OverlaySettings) {
    let caps = current_platform_capabilities();
    if caps.always_on_top_supported {
        let _ = window.set_always_on_top(settings.always_on_top);
    }
    if caps.click_through_supported {
        let _ = window.set_ignore_cursor_events(settings.click_through);
    }
}

#[tauri::command]
fn get_action_store(app: AppHandle) -> Result<ActionRuleStore, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    load_action_rule_store(&path).map_err(|err| err.to_string())
}

#[tauri::command]
fn save_action_rule(app: AppHandle, rule: ActionRule) -> Result<ActionRuleStore, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    if let Some(existing) = store.rules.iter_mut().find(|r| r.id == rule.id) {
        *existing = rule;
    } else {
        store.rules.push(rule);
    }
    save_action_rule_store(&path, &store).map_err(|err| err.to_string())?;
    Ok(store)
}

#[tauri::command]
fn delete_action_rule(app: AppHandle, rule_id: String) -> Result<ActionRuleStore, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    store.rules.retain(|r| r.id != rule_id);
    save_action_rule_store(&path, &store).map_err(|err| err.to_string())?;
    Ok(store)
}

#[tauri::command]
fn set_allow_everything(
    app: AppHandle,
    enabled: bool,
    confirmed: Option<bool>,
) -> Result<ActionRuleStore, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    set_allow_everything_checked(&mut store, enabled, confirmed.unwrap_or(false))
        .map_err(|err| err.to_string())?;
    save_action_rule_store(&path, &store).map_err(|err| err.to_string())?;
    Ok(store)
}

#[tauri::command]
fn evaluate_action(app: AppHandle, spec: ActionSpec) -> Result<ActionDecision, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    Ok(evaluate_spec(&spec, &store))
}

#[tauri::command]
fn run_action(
    app: AppHandle,
    spec: ActionSpec,
    allow_once: bool,
    confirmed: Option<bool>,
) -> Result<ActionExecutionResult, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    authorize_action_execution(&spec, &store, allow_once, confirmed.unwrap_or(false))
        .map_err(|err| err.to_string())?;
    execute_action(&spec).map_err(|err| err.to_string())
}

#[tauri::command]
fn save_summary_markdown(app: AppHandle, path: String, markdown: String) -> Result<(), String> {
    let roots = allowed_summary_roots(&app);
    let target = validate_summary_save_path(&path, &roots).map_err(|err| err.to_string())?;
    if let Some(parent) = target.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent)
            .map_err(|err| format!("failed to create directory {}: {err}", parent.display()))?;
    }
    fs::write(&target, markdown)
        .map_err(|err| format!("failed to write summary {}: {err}", target.display()))
}

#[tauri::command]
fn reveal_in_file_manager(path: String) -> Result<(), String> {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return Err("Path to reveal must not be empty.".to_owned());
    }
    let target = Path::new(trimmed);

    #[cfg(target_os = "macos")]
    {
        Command::new("open")
            .args(["-R", trimmed])
            .spawn()
            .map_err(|err| format!("failed to reveal file in Finder: {err}"))?;
        let _ = target;
        Ok(())
    }

    #[cfg(target_os = "windows")]
    {
        Command::new("explorer")
            .arg(format!("/select,{trimmed}"))
            .spawn()
            .map_err(|err| format!("failed to reveal file in Explorer: {err}"))?;
        let _ = target;
        Ok(())
    }

    #[cfg(all(unix, not(target_os = "macos")))]
    {
        let dir = if target.is_dir() {
            target
        } else {
            target.parent().unwrap_or_else(|| Path::new("."))
        };
        Command::new("xdg-open")
            .arg(dir)
            .spawn()
            .map_err(|err| format!("failed to open file manager: {err}"))?;
        Ok(())
    }
}

fn build_app_menu(app: &AppHandle) -> tauri::Result<Menu<tauri::Wry>> {
    let disable_click_through = MenuItem::with_id(
        app,
        MENU_ID_DISABLE_CLICK_THROUGH,
        "Disable Click-Through",
        true,
        Some("CmdOrCtrl+Shift+K"),
    )?;
    let window_menu = Submenu::with_items(app, "Window", true, &[&disable_click_through])?;

    #[cfg(target_os = "macos")]
    {
        use tauri::menu::PredefinedMenuItem;

        let app_menu = Submenu::with_items(
            app,
            "Done When",
            true,
            &[
                &PredefinedMenuItem::about(app, None, None)?,
                &PredefinedMenuItem::separator(app)?,
                &PredefinedMenuItem::hide(app, None)?,
                &PredefinedMenuItem::hide_others(app, None)?,
                &PredefinedMenuItem::separator(app)?,
                &PredefinedMenuItem::quit(app, None)?,
            ],
        )?;
        Menu::with_items(app, &[&app_menu, &window_menu])
    }

    #[cfg(not(target_os = "macos"))]
    {
        Menu::with_items(app, &[&window_menu])
    }
}

fn disable_click_through_escape_hatch(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.set_ignore_cursor_events(false);
    }
    if let Ok(path) = config_file_path(app, OVERLAY_FILE_NAME)
        && let Ok(mut settings) = load_overlay_settings(&path)
        && settings.click_through
    {
        settings.click_through = false;
        let _ = persist_overlay_settings(&path, &settings);
    }
    let _ = app.emit(CLICK_THROUGH_DISABLED_EVENT, ());
}

/// Starts the Done When Tauri v2 desktop application.
pub fn run() {
    let result = tauri::Builder::default()
        .menu(build_app_menu)
        .on_menu_event(|app, event| {
            if event.id().as_ref() == MENU_ID_DISABLE_CLICK_THROUGH {
                disable_click_through_escape_hatch(app);
            }
        })
        .setup(|app| {
            if let Some(window) = app.get_webview_window("main")
                && let Ok(path) = config_file_path(app.handle(), OVERLAY_FILE_NAME)
                && let Ok(settings) = load_overlay_settings(&path)
            {
                apply_overlay_window_flags(&window, &settings);
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            get_platform_capabilities,
            set_always_on_top,
            snap_right_quarter,
            set_click_through,
            get_overlay_settings,
            save_overlay_settings,
            reset_overlay_settings,
            get_action_store,
            save_action_rule,
            delete_action_rule,
            set_allow_everything,
            evaluate_action,
            run_action,
            save_summary_markdown,
            reveal_in_file_manager,
            set_desktop_host,
            desktop_get_session,
            desktop_sign_in,
            desktop_sign_out,
            desktop_api_request,
            desktop_default_summary_path,
            desktop_import_workspace,
            desktop_local_library,
            desktop_local_run,
            desktop_sync_now
        ])
        .run(tauri::generate_context!());

    if let Err(err) = result {
        eprintln!("done-when-desktop failed to run: {err}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use super::{compute_right_quarter_rect, detect_wayland};

    #[test]
    fn wayland_detection_checks_display_and_session_type() {
        assert!(detect_wayland(Some("wayland-0"), None));
        assert!(detect_wayland(None, Some("wayland")));
        assert!(detect_wayland(None, Some("Wayland")));
        assert!(!detect_wayland(Some("  "), Some("x11")));
        assert!(!detect_wayland(None, None));
    }

    #[test]
    fn right_quarter_snap_respects_min_width_and_work_area() {
        assert_eq!(
            compute_right_quarter_rect(0, 28, 2560, 1412),
            (640, 1412, 1920, 28)
        );
        assert_eq!(
            compute_right_quarter_rect(0, 0, 1280, 720),
            (440, 720, 840, 0)
        );
        assert_eq!(
            compute_right_quarter_rect(100, 0, 400, 600),
            (400, 600, 100, 0)
        );
    }
}
