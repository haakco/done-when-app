//! Typed errors for the Done When API client, local store, sync engine, and importer.

use done_when_core::{RatingError, TemplateError, TemplateParseFailure};
use thiserror::Error;

/// Unified error type returned by `done-when-client`.
/// Error messages must never include bearer tokens, owner tokens, or share tokens.
#[derive(Debug, Error)]
pub enum ClientError {
    #[error("network error: {0}")]
    Network(String),

    #[error("http error {status} ({code}): {message}")]
    Http {
        status: u16,
        code: String,
        message: String,
    },

    #[error("run is already finished: {0}")]
    RunFinished(String),

    #[error("conflict: {0}")]
    Conflict(String),

    #[error("not found: {0}")]
    NotFound(String),

    #[error("unauthorized: {0}")]
    Unauthorized(String),

    #[error("local storage error: {0}")]
    Storage(#[from] rusqlite::Error),

    #[error("core domain error: {0}")]
    Core(String),

    #[error("invalid input: {0}")]
    InvalidInput(String),

    #[error("io error: {0}")]
    Io(#[from] std::io::Error),

    #[error("custd sdk error: {0}")]
    Sdk(#[from] custd_sdk::Error),
}

impl ClientError {
    /// Returns `true` when the failure is a transient transport/network condition.
    pub fn is_network(&self) -> bool {
        matches!(self, Self::Network(_))
    }
}

impl From<TemplateError> for ClientError {
    fn from(err: TemplateError) -> Self {
        Self::Core(err.to_string())
    }
}

impl From<TemplateParseFailure> for ClientError {
    fn from(err: TemplateParseFailure) -> Self {
        Self::Core(err.to_string())
    }
}

impl From<RatingError> for ClientError {
    fn from(err: RatingError) -> Self {
        Self::Core(err.to_string())
    }
}

pub type ClientResult<T> = Result<T, ClientError>;
