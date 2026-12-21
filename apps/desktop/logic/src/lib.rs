//! Pure domain logic for the Done When Tauri desktop app:
//! - Device-local overlay settings (`overlay`)
//! - Device-local action allow/deny rules, inventory, and shell-free execution (`actions`)

pub mod actions;
pub mod overlay;

pub use actions::{
    ActionDecision, ActionEffect, ActionError, ActionExecutionResult, ActionInventoryItem,
    ActionPattern, ActionRule, ActionRuleCoverage, ActionRuleStore, ActionSectionGroup, ActionSpec,
    ActionTypeGroup, ActionsInventory, actions_inventory, evaluate_action, execute_action,
    execute_command, execute_shortcut, load_action_rule_store, parse_rule_pattern,
    save_action_rule_store,
};
pub use overlay::{
    DEFAULT_BACKGROUND_COLOR, DEFAULT_OPACITY, OverlayError, OverlaySettings,
    load_overlay_settings, reset_to_meeting_hud, save_overlay_settings,
};
