//! Device-local overlay settings for the desktop HUD window (K4a / K-D7).

use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Default HUD background color matching Meeting HUD (`--hud-bg`).
pub const DEFAULT_BACKGROUND_COLOR: &str = "#0d1117";

/// Default HUD background opacity (fully opaque).
pub const DEFAULT_OPACITY: u8 = 100;

/// Errors raised while validating, loading, or saving overlay settings.
#[derive(Debug, Error)]
pub enum OverlayError {
    #[error("background color must be exact #RRGGBB hex, got {0:?}")]
    InvalidColor(String),
    #[error("opacity must be between 0 and 100, got {0}")]
    InvalidOpacity(u8),
    #[error("failed to access overlay settings file {path}: {source}")]
    Io {
        path: PathBuf,
        #[source]
        source: std::io::Error,
    },
    #[error("failed to parse or encode overlay settings file {path}: {source}")]
    Json {
        path: PathBuf,
        #[source]
        source: serde_json::Error,
    },
}

/// Per-device appearance and window behavior preferences for the desktop HUD.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct OverlaySettings {
    pub background_color: String,
    pub opacity: u8,
    pub always_on_top: bool,
    pub click_through: bool,
}

impl Default for OverlaySettings {
    fn default() -> Self {
        Self::meeting_hud_default()
    }
}

impl OverlaySettings {
    /// Returns Meeting HUD's default opaque dark overlay settings.
    #[must_use]
    pub fn meeting_hud_default() -> Self {
        Self {
            background_color: DEFAULT_BACKGROUND_COLOR.to_owned(),
            opacity: DEFAULT_OPACITY,
            always_on_top: false,
            click_through: false,
        }
    }

    /// Validates that `background_color` is exact `#RRGGBB` and `opacity` is `0..=100`.
    pub fn validate(&self) -> Result<(), OverlayError> {
        if !is_valid_hex_color(&self.background_color) {
            return Err(OverlayError::InvalidColor(self.background_color.clone()));
        }
        if self.opacity > 100 {
            return Err(OverlayError::InvalidOpacity(self.opacity));
        }
        Ok(())
    }
}

/// Restores overlay settings back to Meeting HUD's defaults.
#[must_use]
pub fn reset_to_meeting_hud() -> OverlaySettings {
    OverlaySettings::meeting_hud_default()
}

/// Loads device-local overlay settings from JSON; returns defaults when the file is missing.
pub fn load_overlay_settings(path: &Path) -> Result<OverlaySettings, OverlayError> {
    let content = match fs::read_to_string(path) {
        Ok(text) => text,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
            return Ok(OverlaySettings::meeting_hud_default());
        }
        Err(source) => {
            return Err(OverlayError::Io {
                path: path.to_path_buf(),
                source,
            });
        }
    };

    let settings: OverlaySettings =
        serde_json::from_str(&content).map_err(|source| OverlayError::Json {
            path: path.to_path_buf(),
            source,
        })?;
    settings.validate()?;
    Ok(settings)
}

/// Validates and writes device-local overlay settings to JSON, creating parent directories.
pub fn save_overlay_settings(path: &Path, settings: &OverlaySettings) -> Result<(), OverlayError> {
    settings.validate()?;
    if let Some(parent) = path.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent).map_err(|source| OverlayError::Io {
            path: parent.to_path_buf(),
            source,
        })?;
    }

    let json = serde_json::to_string_pretty(settings).map_err(|source| OverlayError::Json {
        path: path.to_path_buf(),
        source,
    })?;
    fs::write(path, json).map_err(|source| OverlayError::Io {
        path: path.to_path_buf(),
        source,
    })
}

fn is_valid_hex_color(value: &str) -> bool {
    let bytes = value.as_bytes();
    bytes.len() == 7 && bytes[0] == b'#' && bytes[1..].iter().all(u8::is_ascii_hexdigit)
}
