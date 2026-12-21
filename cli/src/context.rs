//! What every command needs: the app's host, the local store directory, optional `--api-url`
//! for Done When's own `/api/v1/*` server, the Custd discovery file (`/.well-known/custd.json`
//! for native sign-in), and the signed-in session, if any.

use std::path::PathBuf;
use std::sync::Arc;

use custd_sdk::{HostedAppDiscovery, KeyringTokenStore, NativeSignIn, TokenStore};
use done_when_client::{
    ClientSession, DoneWhenItemsClient, LocalStore, MeetingApiClient, SyncClient,
};

use crate::error::{CliError, CliResult};
use crate::store::Store;

/// The production environment of the Done When app.
pub use done_when_client::DEFAULT_HOST;

pub struct Context {
    /// The app's origin, for example `https://done-when.custd.dev`.
    pub host: String,
    pub config_dir: PathBuf,
    api_url: Option<String>,
    owner_token: Option<String>,
    session: ClientSession,
}

impl Context {
    pub fn new(host: impl Into<String>, config_dir: PathBuf) -> Self {
        Self::with_token_store(host, config_dir, Arc::new(KeyringTokenStore::new()))
    }

    pub fn with_token_store(
        host: impl Into<String>,
        config_dir: PathBuf,
        token_store: Arc<dyn TokenStore>,
    ) -> Self {
        let host = host.into().trim_end_matches('/').to_owned();
        let session = ClientSession::with_token_store(&host, token_store);
        Self {
            host,
            config_dir,
            api_url: None,
            owner_token: None,
            session,
        }
    }

    /// Override the Meeting HUD `/api/v1/*` base URL (independent of Custd discovery host).
    pub fn with_api_url(mut self, api_url: Option<String>) -> Self {
        let cleaned = api_url
            .map(|u| u.trim().trim_end_matches('/').to_owned())
            .filter(|u| !u.is_empty());
        if let Some(ref url) = cleaned {
            self.session = self.session.with_api_base_url(url.clone());
        }
        self.api_url = cleaned;
        self
    }

    /// Attach an owner-link capability token for Meeting HUD API requests.
    pub fn with_owner_token(mut self, owner_token: Option<String>) -> Self {
        let cleaned = owner_token
            .map(|t| t.trim().to_owned())
            .filter(|t| !t.is_empty());
        if let Some(ref tok) = cleaned {
            self.session = self.session.with_owner_token(tok.clone());
        }
        self.owner_token = cleaned;
        self
    }

    pub fn load_store(&self) -> CliResult<Store> {
        Store::load(&self.config_dir).map_err(|e| self.store_error(e))
    }

    pub fn save_store(&self, store: &Store) -> CliResult<()> {
        store
            .save(&self.config_dir)
            .map_err(|e| self.store_error(e))
    }

    fn store_error(&self, error: std::io::Error) -> CliError {
        let message = format!("local store in {}: {error}", self.config_dir.display());
        CliError::Io(std::io::Error::new(error.kind(), message))
    }

    pub fn discovery(&self) -> CliResult<&HostedAppDiscovery> {
        self.session.discovery().map_err(Into::into)
    }

    /// Native sign-in session backed by the app's published `nativeSignIn` client and the
    /// configured credential store (OS keychain by default).
    pub fn native_sign_in(&self) -> CliResult<NativeSignIn> {
        self.session.native_sign_in().map_err(Into::into)
    }

    /// The current access token for this host, refreshed automatically when expiring, or `None`
    /// when nobody is signed in (or the host has no native sign-in / no keyring is present).
    pub fn access_token(&self) -> CliResult<Option<String>> {
        self.session.access_token().map_err(Into::into)
    }

    /// Whether a live signed-in session is available for this host.
    /// Does not fail when Custd discovery is unreachable if an explicit `api_url` was supplied.
    pub fn signed_in(&self) -> CliResult<bool> {
        if self.api_url.is_some() {
            return Ok(self.session.access_token().ok().flatten().is_some());
        }
        self.session.signed_in().map_err(Into::into)
    }

    /// HTTP client for Done When's own `/api/v1/app/*` API, with the signed-in user's token
    /// while the session is valid. Built per call so an expiring session refreshes or stops
    /// being sent: the API refuses an unverifiable user token even beside a valid link.
    pub fn items_client(&self) -> CliResult<DoneWhenItemsClient> {
        self.session.items_client().map_err(Into::into)
    }

    /// HTTP client for the Meeting HUD `/api/v1/*` API.
    /// Does not fail when Custd discovery is unreachable if an explicit `api_url` or
    /// `owner_token` was supplied.
    pub fn meeting_api_client(&self) -> CliResult<MeetingApiClient> {
        if let Some(api_url) = &self.api_url {
            let bearer = if self.owner_token.is_some() {
                None
            } else {
                self.session.access_token().ok().flatten()
            };
            return Ok(MeetingApiClient::new(
                api_url.clone(),
                bearer,
                self.owner_token.clone(),
            ));
        }
        let bearer = match self.session.access_token() {
            Ok(token) => token,
            Err(_) if self.owner_token.is_some() => None,
            Err(err) => return Err(err.into()),
        };
        Ok(MeetingApiClient::new(
            self.session.api_base_url(),
            bearer,
            self.owner_token.clone(),
        ))
    }

    /// Offline-first sync client backed by `<config_dir>/meetings.db`.
    pub fn meeting_sync_client(&self) -> CliResult<SyncClient> {
        let store = LocalStore::open(self.config_dir.join("meetings.db"))?;
        let api = self.meeting_api_client()?;
        Ok(SyncClient::new(store, api))
    }
}

/// One GET of a share-card PNG the app's host serves.
pub fn fetch_card(url: &str) -> CliResult<Vec<u8>> {
    done_when_client::fetch_card(url).map_err(|e| CliError::Fetch(e.to_string()))
}
