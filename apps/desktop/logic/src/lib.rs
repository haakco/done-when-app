//! Pure domain logic for the Done When Tauri desktop app:
//! - Device-local overlay settings (`overlay`)
//! - Device-local action allow/deny rules, inventory, and shell-free execution (`actions`)
//! - Desktop host validation/persistence and summary filename sanitization (`desktop_host`)

pub mod actions;
pub mod desktop_host;
pub mod overlay;

pub use actions::{
    ActionDecision, ActionEffect, ActionError, ActionExecutionResult, ActionInventoryItem,
    ActionPattern, ActionRule, ActionRuleCoverage, ActionRuleStore, ActionSectionGroup, ActionSpec,
    ActionTypeGroup, ActionsInventory, actions_inventory, authorize_action_execution,
    evaluate_action, execute_action, execute_command, execute_shortcut, is_shell_interpreter,
    load_action_rule_store, parse_rule_pattern, save_action_rule_store,
    set_allow_everything_checked, validate_action_spec,
};
pub use desktop_host::{
    DesktopConfig, DesktopHostError, load_desktop_config, normalize_desktop_host,
    resolve_desktop_host, sanitize_summary_filename, save_desktop_config,
    validate_summary_save_path,
};
pub use overlay::{
    DEFAULT_BACKGROUND_COLOR, DEFAULT_OPACITY, OverlayError, OverlaySettings,
    load_overlay_settings, reset_to_meeting_hud, save_overlay_settings,
};
