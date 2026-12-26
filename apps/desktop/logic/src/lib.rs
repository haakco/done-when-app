//! Pure domain logic for the Done When Tauri desktop app:
//! - Device-local overlay settings (`overlay`)
//! - Device-local action allow/deny rules, inventory, and shell-free execution (`actions`)
//! - Desktop host validation/persistence and summary filename sanitization (`desktop_host`)

pub mod actions;
pub mod desktop_host;
pub mod overlay;

pub use actions::{
    ActionDecision, ActionDescription, ActionEffect, ActionError, ActionExecutionResult,
    ActionInventoryItem, ActionRule, ActionRuleStore, ActionRuleSummary, ActionSectionGroup,
    ActionSource, ActionSpec, ActionTypeGroup, ActionsInventory, BlockedTarget, actions_inventory,
    approve_action, authorize_action_execution, block_action, describe_action, evaluate_action,
    execute_action, is_restricted_command, load_action_rule_store, restricted_interpreter_name,
    save_action_rule_store, set_allow_everything_checked,
};
pub use desktop_host::{
    DesktopConfig, DesktopHostError, load_desktop_config, normalize_desktop_host,
    require_active_host, resolve_desktop_host, sanitize_export_filename, sanitize_summary_filename,
    save_desktop_config, validate_summary_save_path, write_new_file,
};
pub use overlay::{
    DEFAULT_BACKGROUND_COLOR, DEFAULT_OPACITY, OverlayError, OverlaySettings,
    load_overlay_settings, reset_to_meeting_hud, save_overlay_settings,
};
