//! Tauri v2 desktop shell exposing window, overlay, action-rule, and summary
//! commands over `done-when-desktop-logic`.

mod meetings;

use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::{Mutex, PoisonError};

use done_when_client::DEFAULT_HOST;
use done_when_desktop_logic::{
    ActionDescription, ActionExecutionResult, ActionRuleStore, ActionSource, ActionSpec,
    ActionsInventory, DesktopConfig, OverlaySettings, actions_inventory as build_actions_inventory,
    approve_action as approve_spec, authorize_action_execution, block_action as block_spec,
    describe_action as describe_spec, execute_action, load_action_rule_store, load_desktop_config,
    load_overlay_settings, reset_to_meeting_hud, resolve_desktop_host, sanitize_export_filename,
    sanitize_summary_filename, save_action_rule_store, save_desktop_config,
    save_overlay_settings as persist_overlay_settings, set_allow_everything_checked,
    validate_summary_save_path, write_new_file,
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
const MAIN_WINDOW_LABEL: &str = "main";
const SUMMARY_DIR_NAME: &str = "DoneWhen";
const MENU_ID_DISABLE_CLICK_THROUGH: &str = "disable-click-through";
const CLICK_THROUGH_DISABLED_EVENT: &str = "desktop:click-through-disabled";
const MIN_SNAP_WIDTH: u32 = 440;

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

pub(crate) fn config_file_path(app: &AppHandle, file_name: &str) -> Result<PathBuf, String> {
    let dir = app
        .path()
        .app_config_dir()
        .map_err(|err| format!("failed to resolve app config directory: {err}"))?;
    Ok(dir.join(file_name))
}

pub(crate) fn app_data_dir_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_data_dir()
        .map_err(|err| format!("Failed to resolve app data directory: {err}"))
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

pub(crate) fn active_desktop_host(app: &AppHandle) -> Result<String, String> {
    let path = config_file_path(app, DESKTOP_CONFIG_FILE_NAME)?;
    let env_host = std::env::var(DONE_WHEN_HOST_ENV).ok();
    resolve_desktop_host(env_host.as_deref(), &path, DEFAULT_HOST).map_err(|err| err.to_string())
}

/// Applies one change to the desktop config file; the lock keeps two commands from losing
/// each other's change.
pub(crate) fn update_desktop_config(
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

pub(crate) fn open_system_browser(url: &str) -> Result<(), String> {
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

pub(crate) async fn run_blocking<T, F>(task: F) -> Result<T, String>
where
    T: Send + 'static,
    F: FnOnce() -> Result<T, String> + Send + 'static,
{
    tauri::async_runtime::spawn_blocking(task)
        .await
        .map_err(|err| format!("desktop task failed: {err}"))?
}

/// The host in use, without a network call, so the page can pick that host's stored work first.
#[tauri::command]
fn desktop_active_host(app: AppHandle) -> Result<String, String> {
    active_desktop_host(&app)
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

/// Loads the saved rules, applies `change` and stores the result.
fn change_action_rules(
    app: &AppHandle,
    change: impl FnOnce(&mut ActionRuleStore) -> Result<(), String>,
) -> Result<(), String> {
    let path = config_file_path(app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    change(&mut store)?;
    save_action_rule_store(&path, &store).map_err(|err| err.to_string())
}

#[tauri::command]
fn approve_action(app: AppHandle, rule_id: String, spec: ActionSpec) -> Result<(), String> {
    change_action_rules(&app, |store| {
        approve_spec(store, rule_id, &spec).map_err(|err| err.to_string())
    })
}

#[tauri::command]
fn block_action(app: AppHandle, rule_id: String, spec: ActionSpec) -> Result<(), String> {
    change_action_rules(&app, |store| {
        block_spec(store, rule_id, &spec).map_err(|err| err.to_string())
    })
}

#[tauri::command]
fn delete_action_rule(app: AppHandle, rule_id: String) -> Result<(), String> {
    change_action_rules(&app, |store| {
        store.rules.retain(|rule| rule.id() != rule_id);
        Ok(())
    })
}

#[tauri::command]
fn set_allow_everything(
    app: AppHandle,
    enabled: bool,
    confirmed: Option<bool>,
) -> Result<(), String> {
    change_action_rules(&app, |store| {
        set_allow_everything_checked(store, enabled, confirmed.unwrap_or(false))
            .map_err(|err| err.to_string())
    })
}

#[tauri::command]
fn describe_action(app: AppHandle, spec: ActionSpec) -> Result<ActionDescription, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    Ok(describe_spec(&spec, &store))
}

#[tauri::command]
fn actions_inventory(
    app: AppHandle,
    sources: Vec<ActionSource>,
    only_will_ask: Option<bool>,
) -> Result<ActionsInventory, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    Ok(build_actions_inventory(
        &sources,
        &store,
        only_will_ask.unwrap_or(false),
    ))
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
        .manage(meetings::MeetingSessions::default())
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
            approve_action,
            block_action,
            delete_action_rule,
            set_allow_everything,
            describe_action,
            actions_inventory,
            run_action,
            save_summary_markdown,
            desktop_save_export,
            reveal_in_file_manager,
            desktop_active_host,
            desktop_default_summary_path,
            meetings::set_desktop_host,
            meetings::desktop_get_session,
            meetings::desktop_sign_in,
            meetings::desktop_sign_out,
            meetings::desktop_api_request,
            meetings::desktop_import_workspace,
            meetings::desktop_local_library,
            meetings::desktop_local_run,
            meetings::desktop_sync_now,
            meetings::desktop_unassigned_work,
            meetings::desktop_claim_unassigned
        ])
        .run(tauri::generate_context!());

    if let Err(err) = result {
        eprintln!("done-when-desktop failed to run: {err}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use super::{
        ActionExecutionResult, ActionSpec, AppHandle, Url, compute_right_quarter_rect,
        detect_wayland, is_app_url, run_action,
    };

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
