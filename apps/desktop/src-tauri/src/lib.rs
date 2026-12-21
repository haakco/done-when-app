//! Tauri v2 desktop shell exposing window, overlay, action-rule, and summary
//! commands over `done-when-desktop-logic`.

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

use done_when_desktop_logic::{
    ActionDecision, ActionExecutionResult, ActionRule, ActionRuleStore, ActionSpec,
    OverlaySettings, evaluate_action as evaluate_spec, execute_action, load_action_rule_store,
    load_overlay_settings, reset_to_meeting_hud, save_action_rule_store,
    save_overlay_settings as persist_overlay_settings,
};
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Manager, PhysicalPosition, PhysicalSize, WebviewWindow};

const OVERLAY_FILE_NAME: &str = "overlay-settings.json";
const ACTION_RULES_FILE_NAME: &str = "action-rules.json";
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

fn config_file_path(app: &AppHandle, file_name: &str) -> Result<PathBuf, String> {
    let dir = app
        .path()
        .app_config_dir()
        .map_err(|err| format!("failed to resolve app config directory: {err}"))?;
    Ok(dir.join(file_name))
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
fn set_allow_everything(app: AppHandle, enabled: bool) -> Result<ActionRuleStore, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let mut store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    store.allow_everything = enabled;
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
) -> Result<ActionExecutionResult, String> {
    let path = config_file_path(&app, ACTION_RULES_FILE_NAME)?;
    let store = load_action_rule_store(&path).map_err(|err| err.to_string())?;
    match evaluate_spec(&spec, &store) {
        ActionDecision::Blocked => Err("Action is blocked by a device-local deny rule.".to_owned()),
        ActionDecision::WillAsk if !allow_once => {
            Err("Action requires confirmation before running.".to_owned())
        }
        ActionDecision::AllowedByRule | ActionDecision::WillAsk => {
            execute_action(&spec).map_err(|err| err.to_string())
        }
    }
}

#[tauri::command]
fn save_summary_markdown(path: String, markdown: String) -> Result<(), String> {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return Err("Summary output path must not be empty.".to_owned());
    }
    let target = Path::new(trimmed);
    if let Some(parent) = target.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent)
            .map_err(|err| format!("failed to create directory {}: {err}", parent.display()))?;
    }
    fs::write(target, markdown)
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

/// Starts the Done When Tauri v2 desktop application.
pub fn run() {
    let result = tauri::Builder::default()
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
            reveal_in_file_manager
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
