//! What every command needs: the app's host, the local store directory, optional `--api-url`
//! for Done When's own `/api/v1/*` server, the Custd discovery file (`/.well-known/custd.json`
//! for native sign-in), and the signed-in session, if any.

use std::path::PathBuf;
use std::sync::Arc;

use custd_sdk::{HostedAppDiscovery, KeyringTokenStore, TokenStore};
use done_when_client::{
    ClientSession, DoneWhenItemsClient, LocalStore, MeetingApiClient, SESSION_IDENTITIES_FILE,
    SyncClient, UnassignedWork, UnsentWork,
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
    realtime_url: Option<String>,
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
        let session = Arc::new(
            ClientSession::with_token_store(&host, Arc::clone(&token_store))
                .with_identity_file(config_dir.join(SESSION_IDENTITIES_FILE)),
        );
        Self {
            host,
            config_dir,
            api_url: None,
            realtime_url: None,
            owner_token: None,
            token_store,
            session,
        }
    }

    fn rebuild_session(&mut self) {
        let mut session =
            ClientSession::with_token_store(&self.host, Arc::clone(&self.token_store))
                .with_identity_file(self.config_dir.join(SESSION_IDENTITIES_FILE));
        if let Some(ref url) = self.api_url {
            session = session.with_api_base_url(url.clone());
        }
        if let Some(ref url) = self.realtime_url {
            session = session.with_realtime_base_url(url.clone());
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

    /// Override the Custd realtime base URL (or full WebSocket URL).
    pub fn with_realtime_url(mut self, realtime_url: Option<String>) -> Self {
        let cleaned = realtime_url
            .map(|u| u.trim().trim_end_matches('/').to_owned())
            .filter(|u| !u.is_empty());
        self.realtime_url = cleaned;
        self.rebuild_session();
        self
    }

    /// Base URL for Done When's `/api/v1/*` HTTP API.
    pub fn api_base_url(&self) -> &str {
        self.session.api_base_url()
    }

    /// Resolve the Custd realtime WebSocket URL (`ws://` or `wss://.../api/v1/realtime`)
    /// from explicit overrides, env vars (`DONE_WHEN_REALTIME_BASE_URL` / `CUSTD_API_URL`),
    /// or `/.well-known/custd.json` `apiBaseUrl`.
    pub fn realtime_ws_url(&self) -> CliResult<String> {
        self.session.realtime_ws_url().map_err(Into::into)
    }

    /// Anonymous HTTP client for public `/api/v1/share/*` endpoints (no owner credentials).
    pub fn public_meeting_api_client(&self) -> MeetingApiClient {
        MeetingApiClient::new(self.session.api_base_url(), None, None)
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

    pub fn update_store(&self, change: impl FnOnce(&mut Store)) -> CliResult<()> {
        Store::update(&self.config_dir, change).map_err(|e| self.store_error(e))
    }

    fn store_error(&self, error: std::io::Error) -> CliError {
        let message = format!("local store in {}: {error}", self.config_dir.display());
        CliError::Io(std::io::Error::new(error.kind(), message))
    }

    pub fn discovery(&self) -> CliResult<&HostedAppDiscovery> {
        self.session.discovery().map_err(Into::into)
    }

    /// Signs in through the system browser; `announce` gets the address to open.
    pub fn sign_in(&self, announce: impl FnOnce(&str)) -> CliResult<()> {
        self.session.sign_in(announce).map_err(Into::into)
    }

    /// Signs the account out and removes its local copy, returning how many unsent changes
    /// were discarded.
    pub fn sign_out(&self, unsent_work: UnsentWork) -> CliResult<usize> {
        self.session
            .sign_out(&self.config_dir, unsent_work)
            .map_err(Into::into)
    }

    /// Whether a live signed-in session is available for this host.
    pub fn signed_in(&self) -> CliResult<bool> {
        self.session.signed_in().map_err(Into::into)
    }

    /// HTTP client for Done When's own `/api/v1/app/*` API, with the signed-in user's token
    /// while the session is valid. Built per call so an expiring session refreshes or stops
    /// being sent: the API refuses an unverifiable user token even beside a valid link.
    pub fn items_client(&self) -> CliResult<DoneWhenItemsClient> {
        self.session.items_client().map_err(Into::into)
    }

    /// Isolated local SQLite database path of the owner link or account in use.
    pub fn meeting_db_path(&self) -> CliResult<PathBuf> {
        self.session
            .local_store_path(&self.config_dir)
            .map_err(Into::into)
    }

    /// Local SQLite store of the owner link or account in use.
    pub fn meeting_local_store(&self) -> CliResult<LocalStore> {
        self.session
            .open_local_store(&self.config_dir)
            .map_err(Into::into)
    }

    /// Unsent meeting changes on this computer that belong to no recorded account.
    pub fn unassigned_work(&self) -> CliResult<Vec<UnassignedWork>> {
        self.session
            .find_unassigned(&self.config_dir)
            .map_err(Into::into)
    }

    /// Whether an owner link or a signed-in account is in use.
    pub fn has_owner(&self) -> CliResult<bool> {
        self.session.has_owner().map_err(Into::into)
    }

    /// HTTP client for the Meeting HUD `/api/v1/*` API, enforcing a single identity per
    /// command: when `--owner-token` / `DONE_WHEN_OWNER_TOKEN` is set, ONLY that owner token
    /// is used and any signed-in Bearer session is ignored.
    pub fn meeting_api_client(&self) -> CliResult<MeetingApiClient> {
        if self.owner_token.is_some() {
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
    /// network or discovery calls when cached or using an owner token.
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
