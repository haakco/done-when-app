//! Typed errors for the Done When API client, local store, sync engine, and importer.

use done_when_core::{RatingError, TemplateError, TemplateParseFailure};
use thiserror::Error;

use crate::dto::{RunNote, RunRollCall};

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

    /// The server holds a newer note than the one this save was based on.
    #[error("the note changed on the server since it was last synced")]
    NoteConflict(Box<RunNote>),

    /// The server holds a newer roll call than the one this save was based on.
    #[error("the roll call changed on the server since it was last synced")]
    RollCallConflict(Box<RunRollCall>),

    #[error("not found: {0}")]
    NotFound(String),

    #[error("unauthorized: {0}")]
    Unauthorized(String),

    /// This client is signed in, but its credential cannot be used right now.
    #[error("sign-in problem: {0}")]
    SignIn(String),

    /// A different account is signed in than the one this client was opened for.
    #[error(
        "the signed-in account changed while this was open; nothing was sent. Close it and start again"
    )]
    AccountChanged,

    /// Signing out would throw away changes that have not reached the server.
    #[error("{0} change(s) made here have not reached the server yet")]
    UnsentWork(usize),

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

    /// HTTP status code associated with this error, if it originated from an HTTP response.
    pub fn http_status(&self) -> Option<u16> {
        match self {
            Self::Http { status, .. } => Some(*status),
            Self::Unauthorized(_) => Some(401),
            Self::NotFound(_) => Some(404),
            Self::Conflict(_)
            | Self::RunFinished(_)
            | Self::NoteConflict(_)
            | Self::RollCallConflict(_) => Some(409),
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
