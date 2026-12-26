//! Tauri v2 desktop shell exposing window, overlay, action-rule, and summary
//! commands over `done-when-desktop-logic`.

use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::{Mutex, PoisonError};

use done_when_client::{
    ANONYMOUS_OWNER_KEY, ClientError, ClientSession, DEFAULT_HOST, LocalRunSnapshot, LocalStore,
    MeetingApiClient, MeetingRun, MeetingTypeSummary, RawHttpResponse, SyncClient,
};
use done_when_desktop_logic::{
    ActionEffect, ActionExecutionResult, ActionInventorySource, ActionReview, ActionRuleStore,
    ActionSpec, ActionsInventory, DesktopConfig, OverlaySettings,
    actions_inventory as build_actions_inventory, allow_matching_pattern,
    authorize_action_execution, execute_action, load_action_rule_store, load_desktop_config,
    load_overlay_settings, normalize_desktop_host, require_active_host, reset_to_meeting_hud,
    resolve_desktop_host, review_action as review_spec, sanitize_export_filename,
    sanitize_summary_filename, save_action_rule_store, save_desktop_config,
    save_overlay_settings as persist_overlay_settings, set_action_decision,
    set_allow_everything_checked, validate_summary_save_path, write_new_file,
};
use serde::{Deserialize, Serialize};
use tauri::menu::{Menu, MenuItem, Submenu};
use tauri::webview::NewWindowResponse;
use tauri::{
    AppHandle, Emitter, Manager, PhysicalPosition, PhysicalSize, Url, WebviewWindow,
    WebviewWindowBuilder,
};

const OVERLAY_FILE_NAME: &str = "overlay-settings.json";
const ACTION_RULES_FILE_NAME: &str = "action-rules.json";
const DESKTOP_CONFIG_FILE_NAME: &str = "desktop-config.json";
const DONE_WHEN_HOST_ENV: &str = "DONE_WHEN_HOST";
const ACCOUNT_KEY_PREFIX: &str = "account:sub:";
const MAIN_WINDOW_LABEL: &str = "main";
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
    /// Tells this account from any other on this computer; never a token.
    pub account_key: Option<String>,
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
    /// Host the page built this request for; refused when the app has switched to another.
    pub host: String,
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

fn open_desktop_local_store(
    data_dir: &Path,
    host: &str,
    session: &ClientSession,
) -> Result<LocalStore, String> {
    let owner_key = session.owner_identity().map_err(|err| err.to_string())?;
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

/// Session for `host` that can read its saved credential without the network once the app has
/// been online with that host.
fn host_session(app: &AppHandle, host: &str) -> Result<ClientSession, String> {
    let path = config_file_path(app, DESKTOP_CONFIG_FILE_NAME)?;
    let config = load_desktop_config(&path, DEFAULT_HOST).map_err(|err| err.to_string())?;
    let client_id = config.client_ids.get(host).cloned();
    Ok(ClientSession::new(host).with_known_client_id(client_id))
}

/// Applies one change to the desktop config file; the lock keeps two commands from losing
/// each other's change.
fn update_desktop_config(
    app: &AppHandle,
    change: impl FnOnce(&mut DesktopConfig),
) -> Result<(), String> {
    static CONFIG_WRITES: Mutex<()> = Mutex::new(());
    let _guard = CONFIG_WRITES.lock().unwrap_or_else(PoisonError::into_inner);
    let path = config_file_path(app, DESKTOP_CONFIG_FILE_NAME)?;
    let saved = load_desktop_config(&path, DEFAULT_HOST).map_err(|err| err.to_string())?;
    let mut next = saved.clone();
    change(&mut next);
    if next != saved {
        save_desktop_config(&path, &next).map_err(|err| err.to_string())?;
    }
    Ok(())
}

fn probe_session(app: &AppHandle, host: &str) -> Result<DesktopSessionInfo, String> {
    let session = host_session(app, host)?;
    let info = |signed_in: bool, auth_available| DesktopSessionInfo {
        host: host.to_owned(),
        signed_in,
        auth_available,
        // A key made from an opaque token changes at every refresh, so it names no account.
        account_key: session
            .account_identity()
            .ok()
            .filter(|key| signed_in && key.starts_with(ACCOUNT_KEY_PREFIX)),
    };
    let native = match session.discovery() {
        Ok(discovery) => discovery.native_sign_in.as_ref(),
        Err(_) => {
            // Offline is not signed out: the saved account still owns the offline work.
            let signed_in = session
                .account_identity()
                .is_ok_and(|owner| owner != ANONYMOUS_OWNER_KEY);
            return Ok(info(signed_in, false));
        }
    };
    let Some(native) = native else {
        return Ok(info(false, false));
    };
    update_desktop_config(app, |config| {
        config
            .client_ids
            .insert(host.to_owned(), native.client_id.clone());
    })?;
    let signed_in = match session.signed_in() {
        Ok(signed_in) => signed_in,
        // The account server is unreachable; the saved credential may still be good.
        Err(err) if err.is_network() => true,
        Err(_) => false,
    };
    Ok(info(signed_in, true))
}

fn open_system_browser(url: &str) -> Result<(), String> {
    let trimmed = url.trim();
    if !(trimmed.starts_with("https://") || trimmed.starts_with("http://")) {
        return Err("Refusing to open a link that is not http or https.".to_owned());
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

/// Whether the main window may load `url`. Only the bundled app may, so a sign-in page or
/// link can never replace it.
#[must_use]
pub fn is_app_url(url: &Url) -> bool {
    match url.scheme() {
        "tauri" => url.host_str() == Some("localhost"),
        // Windows serves the bundled app from this local origin.
        "http" | "https" => cfg!(windows) && url.host_str() == Some("tauri.localhost"),
        "about" => true,
        _ => false,
    }
}

fn open_outside_app(url: &Url) {
    if let Err(err) = open_system_browser(url.as_str()) {
        eprintln!("done-when-desktop did not open a link: {err}");
    }
}

fn open_main_window(app: &tauri::App) -> tauri::Result<WebviewWindow> {
    let config = app
        .config()
        .app
        .windows
        .iter()
        .find(|window| window.label == MAIN_WINDOW_LABEL)
        .ok_or(tauri::Error::WindowNotFound)?;
    WebviewWindowBuilder::from_config(app, config)?
        .on_navigation(|url| {
            let stays_in_app = is_app_url(url);
            if !stays_in_app {
                open_outside_app(url);
            }
            stays_in_app
        })
        .on_new_window(|url, _features| {
            open_outside_app(&url);
            NewWindowResponse::Deny
        })
        .build()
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
    run_blocking(move || {
        update_desktop_config(&app, |config| config.host = normalized)?;
        // `DONE_WHEN_HOST` overrides the saved host, so report the one really in use.
        probe_session(&app, &active_desktop_host(&app)?)
    })
    .await
}

/// The host in use, without a network call, so the page can pick that host's stored work first.
#[tauri::command]
fn desktop_active_host(app: AppHandle) -> Result<String, String> {
    active_desktop_host(&app)
}

#[tauri::command]
async fn desktop_get_session(app: AppHandle) -> Result<DesktopSessionInfo, String> {
    let host = active_desktop_host(&app)?;
    run_blocking(move || probe_session(&app, &host)).await
}

#[tauri::command]
async fn desktop_sign_in(app: AppHandle) -> Result<DesktopSessionInfo, String> {
    let host = active_desktop_host(&app)?;
    run_blocking(move || {
        let session = host_session(&app, &host)?;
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
        probe_session(&app, &host)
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
        let session = host_session(&app, &host)?;
        let db_path = match session.owner_identity() {
            Ok(owner_key) => Some(LocalStore::scoped_db_path(&data_dir, &host, &owner_key)),
            // A broken credential names no account, and signing out is how to recover from it.
            Err(ClientError::SignIn(_)) => None,
            Err(err) => return Err(format!("Sign-out failed: {err}")),
        }
        .filter(|path| path.is_file());
        if let Some(db_path) = &db_path {
            let store = LocalStore::open(db_path)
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
        session
            .sign_out()
            .map_err(|err| format!("Sign-out failed: {err}"))?;
        if let Some(db_path) = &db_path {
            LocalStore::remove_db_files(db_path)
                .map_err(|err| format!("Failed to clear local account cache: {err}"))?;
        }
        probe_session(&app, &host)
    })
    .await
}

#[tauri::command]
async fn desktop_api_request(
    app: AppHandle,
    request: DesktopApiRequest,
) -> Result<RawHttpResponse, String> {
    let host = active_desktop_host(&app)?;
    require_active_host(&request.host, &host).map_err(|err| err.to_string())?;
    run_blocking(move || {
        let session = host_session(&app, &host)?;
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
        let session = host_session(&app, &host)?;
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
        let store = open_desktop_local_store(&data_dir, &host, &host_session(&app, &host)?)?;
        let types = store.list_meeting_types().map_err(|err| err.to_string())?;
        let runs = store.list_runs().map_err(|err| err.to_string())?;
        let latest_run_id = store.latest_run_id().map_err(|err| err.to_string())?;
        let pending_outbox_count = store.unsent_outbox_count().map_err(|err| err.to_string())?;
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
        let store = open_desktop_local_store(&data_dir, &host, &host_session(&app, &host)?)?;
        store.load_run(&trimmed).map_err(|err| err.to_string())
    })
    .await
}

/// Sends the waiting changes, then takes over what the server has.
fn sync_and_refresh(
    sync: &mut SyncClient,
    run_id: Option<&str>,
) -> Result<DesktopSyncReport, String> {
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
    if flush.online {
        if let Err(err) = sync.pull_library()
            && !err.is_network()
            && last_error.is_none()
        {
            last_error = Some(format!("Library refresh failed: {err}"));
        }
        if let Some(target_run_id) = run_id.map(str::trim).filter(|s| !s.is_empty())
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
        latest_run_id: sync.current_run_id().map_err(|err| err.to_string())?,
    })
}

fn stranded_count(data_dir: &Path, host: &str, owner_key: &str) -> Result<usize, String> {
    if owner_key == ANONYMOUS_OWNER_KEY {
        return Ok(0);
    }
    let stranded = LocalStore::stranded_work(data_dir, host, owner_key)
        .map_err(|err| format!("Failed to look for unsent changes: {err}"))?;
    Ok(stranded.iter().map(|work| work.unsent).sum())
}

fn adopt_stranded_work(data_dir: &Path, host: &str, owner_key: &str) -> Result<usize, String> {
    if owner_key == ANONYMOUS_OWNER_KEY {
        return Err("Sign in first, so the changes have an account to go to.".to_owned());
    }
    let stranded = LocalStore::stranded_work(data_dir, host, owner_key)
        .map_err(|err| format!("Failed to look for unsent changes: {err}"))?;
    let mut store = LocalStore::open_scoped(data_dir, host, owner_key)
        .map_err(|err| format!("Failed to open local database: {err}"))?;
    let mut moved = 0;
    for work in &stranded {
        moved += store
            .adopt(&work.path)
            .map_err(|err| format!("Failed to move the unsent changes: {err}"))?;
    }
    Ok(moved)
}

#[tauri::command]
async fn desktop_sync_now(
    app: AppHandle,
    run_id: Option<String>,
) -> Result<DesktopSyncReport, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let session = host_session(&app, &host)?;
        let store = open_desktop_local_store(&data_dir, &host, &session)?;
        let api = MeetingApiClient::from_session(&session)
            .map_err(|err| format!("Sync authentication failed: {err}"))?;
        sync_and_refresh(&mut SyncClient::new(store, api), run_id.as_deref())
    })
    .await
}

/// Unsent changes on this computer that belong to no account: made signed out, or by an older
/// version. They stay where they are until the person moves them in.
#[tauri::command]
async fn desktop_stranded_work(app: AppHandle) -> Result<usize, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let owner_key = host_session(&app, &host)?
            .account_identity()
            .map_err(|err| err.to_string())?;
        stranded_count(&data_dir, &host, &owner_key)
    })
    .await
}

/// Moves that work into the signed-in account, whose next sync sends it.
#[tauri::command]
async fn desktop_adopt_stranded_work(app: AppHandle) -> Result<usize, String> {
    let host = active_desktop_host(&app)?;
    let data_dir = app_data_dir_path(&app)?;
    run_blocking(move || {
        let owner_key = host_session(&app, &host)?
            .account_identity()
            .map_err(|err| err.to_string())?;
        adopt_stranded_work(&data_dir, &host, &owner_key)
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

fn update_action_store(
    app: &AppHandle,
    change: impl FnOnce(&mut ActionRuleStore) -> Result<(), done_when_desktop_logic::ActionError>,
) -> Result<ActionRuleStore, String> {
    let path = config_file_path(app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    change(&mut store).map_err(|err| err.to_string())?;
    save_action_rule_store(&path, &store).map_err(|err| err.to_string())?;
    Ok(store)
}

/// Always allows or blocks exactly these actions. Saves nothing when one cannot be allowed.
#[tauri::command]
fn set_action_decisions(
    app: AppHandle,
    specs: Vec<ActionSpec>,
    effect: ActionEffect,
) -> Result<ActionRuleStore, String> {
    update_action_store(&app, |store| {
        specs
            .iter()
            .try_for_each(|spec| set_action_decision(store, spec, effect))
    })
}

#[tauri::command]
fn allow_matching_actions(
    app: AppHandle,
    spec: ActionSpec,
    pattern: String,
) -> Result<ActionRuleStore, String> {
    update_action_store(&app, |store| allow_matching_pattern(store, &spec, &pattern))
}

#[tauri::command]
fn delete_action_rule(app: AppHandle, rule_id: String) -> Result<ActionRuleStore, String> {
    update_action_store(&app, |store| {
        store.rules.retain(|rule| rule.id != rule_id);
        Ok(())
    })
}

#[tauri::command]
fn set_allow_everything(
    app: AppHandle,
    enabled: bool,
    confirmed: Option<bool>,
) -> Result<ActionRuleStore, String> {
    update_action_store(&app, |store| {
        set_allow_everything_checked(store, enabled, confirmed.unwrap_or(false))
    })
}

#[tauri::command]
fn review_action(app: AppHandle, spec: ActionSpec) -> Result<ActionReview, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    Ok(review_spec(&spec, &store))
}

#[tauri::command]
fn actions_inventory(
    app: AppHandle,
    sources: Vec<ActionInventorySource>,
) -> Result<ActionsInventory, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    Ok(build_actions_inventory(&sources, &store, false))
}

/// Runs an approved action off the main thread, so the window keeps working until it ends.
#[tauri::command]
async fn run_action(
    app: AppHandle,
    spec: ActionSpec,
    allow_once: bool,
    confirmed: Option<bool>,
) -> Result<ActionExecutionResult, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    run_blocking(move || {
        let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
        authorize_action_execution(&spec, &store, allow_once, confirmed.unwrap_or(false))
            .map_err(|err| err.to_string())?;
        execute_action(&spec).map_err(|err| err.to_string())
    })
    .await
}

/// Saves a summary without replacing an existing file and returns the path written.
#[tauri::command]
fn save_summary_markdown(app: AppHandle, path: String, markdown: String) -> Result<String, String> {
    let roots = allowed_summary_roots(&app);
    let target = validate_summary_save_path(&path, &roots).map_err(|err| err.to_string())?;
    let saved = write_new_file(&target, markdown.as_bytes()).map_err(|err| err.to_string())?;
    Ok(saved.to_string_lossy().into_owned())
}

/// Saves an exported document in the Downloads folder and returns the path written.
#[tauri::command]
async fn desktop_save_export(
    app: AppHandle,
    file_name: String,
    bytes: Vec<u8>,
) -> Result<String, String> {
    let name = sanitize_export_filename(&file_name).map_err(|err| err.to_string())?;
    let target = app
        .path()
        .download_dir()
        .map_err(|err| format!("Could not find the Downloads folder: {err}"))?
        .join(name);
    run_blocking(move || {
        let saved = write_new_file(&target, &bytes).map_err(|err| err.to_string())?;
        Ok(saved.to_string_lossy().into_owned())
    })
    .await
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
        // macOS sends Cmd+C, Cmd+V and Cmd+Z to the page only through these menu items.
        let edit_menu = Submenu::with_items(
            app,
            "Edit",
            true,
            &[
                &PredefinedMenuItem::undo(app, None)?,
                &PredefinedMenuItem::redo(app, None)?,
                &PredefinedMenuItem::separator(app)?,
                &PredefinedMenuItem::cut(app, None)?,
                &PredefinedMenuItem::copy(app, None)?,
                &PredefinedMenuItem::paste(app, None)?,
                &PredefinedMenuItem::select_all(app, None)?,
            ],
        )?;
        Menu::with_items(app, &[&app_menu, &edit_menu, &window_menu])
    }

    #[cfg(not(target_os = "macos"))]
    {
        Menu::with_items(app, &[&window_menu])
    }
}

fn disable_click_through_escape_hatch(app: &AppHandle) {
    if let Some(window) = app.get_webview_window(MAIN_WINDOW_LABEL) {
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
            let window = open_main_window(app)?;
            if let Ok(path) = config_file_path(app.handle(), OVERLAY_FILE_NAME)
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
            set_action_decisions,
            allow_matching_actions,
            delete_action_rule,
            set_allow_everything,
            review_action,
            actions_inventory,
            run_action,
            save_summary_markdown,
            desktop_save_export,
            reveal_in_file_manager,
            set_desktop_host,
            desktop_active_host,
            desktop_get_session,
            desktop_sign_in,
            desktop_sign_out,
            desktop_api_request,
            desktop_default_summary_path,
            desktop_import_workspace,
            desktop_local_library,
            desktop_local_run,
            desktop_sync_now,
            desktop_stranded_work,
            desktop_adopt_stranded_work
        ])
        .run(tauri::generate_context!());

    if let Err(err) = result {
        eprintln!("done-when-desktop failed to run: {err}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};
    use std::net::TcpListener;

    use super::{
        ANONYMOUS_OWNER_KEY, ActionExecutionResult, ActionSpec, AppHandle, LocalStore,
        MeetingApiClient, SyncClient, Url, adopt_stranded_work, compute_right_quarter_rect,
        detect_wayland, is_app_url, run_action, stranded_count, sync_and_refresh,
    };

    const HOST: &str = "https://app.example.com";

    /// A server that answers every request with `body`.
    fn server_answering(body: &'static str) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap();
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                let mut stream = stream.unwrap();
                let _ = stream.read(&mut [0; 8192]);
                let _ = write!(
                    stream,
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                    body.len()
                );
            }
        });
        format!("http://{address}")
    }

    #[test]
    fn sync_never_names_a_meeting_this_computer_does_not_hold() {
        let server = server_answering(
            r#"{"latestRunId":"someone-elses","serverTime":"2026-12-26T09:00:00Z"}"#,
        );
        let store = LocalStore::open_in_memory().unwrap();
        let mut sync = SyncClient::new(store, MeetingApiClient::new(server, None, None));
        let report = sync_and_refresh(&mut sync, None).unwrap();
        assert_eq!(report.last_error, None);
        assert!(report.online);
        assert_eq!(report.latest_run_id, None);
    }

    #[test]
    fn work_without_an_account_moves_only_when_asked_and_only_into_an_account() {
        let dir = std::env::temp_dir().join(format!("done-when-stranded-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let anonymous = LocalStore::open_scoped(&dir, HOST, ANONYMOUS_OWNER_KEY).unwrap();
        SyncClient::new(
            anonymous,
            MeetingApiClient::new("http://127.0.0.1:1", None, None),
        )
        .save_meeting_type("t", "Offline", "title: Offline\ndurationMinutes: 30\nsections:\n  - slug: a\n    title: A\n    weight: 1\n")
        .unwrap();

        assert_eq!(stranded_count(&dir, HOST, ANONYMOUS_OWNER_KEY), Ok(0));
        assert!(adopt_stranded_work(&dir, HOST, ANONYMOUS_OWNER_KEY).is_err());

        let account = "account:sub:1";
        assert_eq!(stranded_count(&dir, HOST, account), Ok(1));
        let unsent = || {
            LocalStore::open_scoped(&dir, HOST, account)
                .unwrap()
                .unsent_outbox_count()
                .unwrap()
        };
        assert_eq!(unsent(), 0);
        assert_eq!(adopt_stranded_work(&dir, HOST, account), Ok(1));
        assert_eq!(unsent(), 1);
        assert_eq!(stranded_count(&dir, HOST, account), Ok(0));
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[test]
    fn the_window_never_leaves_the_bundled_app() {
        let app_origin = if cfg!(windows) {
            "http://tauri.localhost/meetings"
        } else {
            "tauri://localhost/meetings"
        };
        assert!(is_app_url(&Url::parse(app_origin).unwrap()));
        for outside in [
            "https://done-when.auth.custd.com/login",
            "https://done-when.custd.dev/",
            "https://tauri.localhost.evil.example/",
            "tauri://evil/",
            "file:///etc/passwd",
            "data:text/html,x",
        ] {
            assert!(!is_app_url(&Url::parse(outside).unwrap()), "{outside}");
        }
    }

    /// A command that returns a plain `Result` runs on the main thread and freezes the window.
    #[test]
    fn running_an_action_does_not_hold_the_main_thread() {
        fn assert_async<C, F>(_command: C)
        where
            C: Fn(AppHandle, ActionSpec, bool, Option<bool>) -> F,
            F: Future<Output = Result<ActionExecutionResult, String>> + Send,
        {
        }
        assert_async(run_action);
    }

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
