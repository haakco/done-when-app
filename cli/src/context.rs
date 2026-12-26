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
    token_store: Arc<dyn TokenStore>,
    session: Arc<ClientSession>,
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
        let session = Arc::new(ClientSession::with_token_store(
            &host,
            Arc::clone(&token_store),
        ));
        Self {
            host,
            config_dir,
            api_url: None,
            owner_token: None,
            token_store,
            session,
        }
    }

    fn rebuild_session(&mut self) {
        let mut session =
            ClientSession::with_token_store(&self.host, Arc::clone(&self.token_store));
        if let Some(ref url) = self.api_url {
            session = session.with_api_base_url(url.clone());
        }
        if let Some(ref tok) = self.owner_token {
            session = session.with_owner_token(tok.clone());
        }
        self.session = Arc::new(session);
    }

    /// Override the Meeting HUD `/api/v1/*` base URL (independent of Custd discovery host).
    pub fn with_api_url(mut self, api_url: Option<String>) -> Self {
        let cleaned = api_url
            .map(|u| u.trim().trim_end_matches('/').to_owned())
            .filter(|u| !u.is_empty());
        self.api_url = cleaned;
        self.rebuild_session();
        self
    }

    /// Attach an owner-link capability token for Meeting HUD API requests.
    pub fn with_owner_token(mut self, owner_token: Option<String>) -> Self {
        let cleaned = owner_token
            .map(|t| t.trim().to_owned())
            .filter(|t| !t.is_empty());
        self.owner_token = cleaned;
        self.rebuild_session();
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

    /// Isolated local SQLite database path scoped by `(api_base_url, owner_key)`.
    /// Computed strictly locally without making any network or discovery calls.
    pub fn meeting_db_path(&self) -> PathBuf {
        let owner_key = match &self.owner_token {
            Some(tok) => format!("owner:{tok}"),
            None => "account".to_owned(),
        };
        LocalStore::scoped_db_path(&self.config_dir, self.session.api_base_url(), &owner_key)
    }

    /// Open the scoped local SQLite store immediately without any network or discovery call.
    pub fn meeting_local_store(&self) -> CliResult<LocalStore> {
        Ok(LocalStore::open(self.meeting_db_path())?)
    }

    /// HTTP client for the Meeting HUD `/api/v1/*` API.
    /// Does not perform discovery or token refresh until a network call is actually made,
    /// and refreshes bearer tokens automatically on each request during long meetings.
    pub fn meeting_api_client(&self) -> CliResult<MeetingApiClient> {
        if self.api_url.is_some() && self.owner_token.is_some() {
            return Ok(MeetingApiClient::new(
                self.session.api_base_url(),
                None,
                self.owner_token.clone(),
            ));
        }
        Ok(MeetingApiClient::from_session_lazy(Arc::clone(
            &self.session,
        )))
    }

    /// Offline-first sync client opening the scoped local SQLite store first with zero
    /// network or discovery calls.
    pub fn meeting_sync_client(&self) -> CliResult<SyncClient> {
        let store = self.meeting_local_store()?;
        let api = self.meeting_api_client()?;
        Ok(SyncClient::new(store, api))
    }
}

/// One GET of a share-card PNG the app's host serves.
pub fn fetch_card(url: &str) -> CliResult<Vec<u8>> {
    done_when_client::fetch_card(url).map_err(|e| CliError::Fetch(e.to_string()))
}
