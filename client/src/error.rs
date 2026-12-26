//! Typed errors for the Done When API client, local store, sync engine, and importer.

use done_when_core::{RatingError, TemplateError, TemplateParseFailure};
use thiserror::Error;

use crate::dto::{MeetingType, RunNote, RunRollCall};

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

    /// The server holds something else, returned in `current` when it said what.
    #[error("conflict: {message}")]
    Conflict {
        message: String,
        current: Option<Box<CurrentRow>>,
    },

    #[error("not found: {0}")]
    NotFound(String),

    #[error("unauthorized: {0}")]
    Unauthorized(String),

    /// A credential is stored but cannot be used. Never raised for "nobody is signed in".
    #[error("your sign-in cannot be used, sign in again: {0}")]
    SignIn(String),

    #[error("local storage error: {0}")]
    Storage(#[from] rusqlite::Error),

    #[error("core domain error: {0}")]
    Core(String),

    #[error("invalid input: {0}")]
    InvalidInput(String),

    #[error("io error: {0}")]
    Io(#[from] std::io::Error),

    #[error("custd sdk error: {0}")]
    Sdk(custd_sdk::Error),
}

/// The server's own row, sent with a 409 answer.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CurrentRow {
    MeetingType(MeetingType),
    Note(RunNote),
    RollCall(RunRollCall),
}

impl ClientError {
    /// Returns `true` when the server could not be reached or cannot answer right now
    /// (transport failure, 408, 429 or 5xx), so the same request may work later.
    pub fn is_network(&self) -> bool {
        matches!(self, Self::Network(_))
            || self
                .http_status()
                .is_some_and(|status| matches!(status, 408 | 429 | 500..=599))
    }

    /// HTTP status code associated with this error, if it originated from an HTTP response.
    pub fn http_status(&self) -> Option<u16> {
        match self {
            Self::Http { status, .. } => Some(*status),
            Self::Unauthorized(_) => Some(401),
            Self::NotFound(_) => Some(404),
            Self::Conflict { .. } | Self::RunFinished(_) => Some(409),
            Self::Sdk(custd_sdk::Error::Api(error)) => Some(error.status),
            _ => None,
        }
    }

    /// Problem error code returned by the server, when present.
    pub fn problem_code(&self) -> Option<&str> {
        match self {
            Self::Http { code, .. } => Some(code.as_str()),
            _ => None,
        }
    }
}

impl From<custd_sdk::Error> for ClientError {
    fn from(err: custd_sdk::Error) -> Self {
        match err {
            custd_sdk::Error::Transport(message) => Self::Network(message),
            other => Self::Sdk(other),
        }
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
