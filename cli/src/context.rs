//! What every command needs: the app's host, the local store directory, optional `--api-url`
//! for Done When's own `/api/v1/*` server, the Custd discovery file (`/.well-known/custd.json`
//! for native sign-in), and the signed-in session, if any.

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use custd_sdk::{HostedAppDiscovery, KeyringTokenStore, NativeSignIn, TokenStore};
use done_when_client::{
    ANONYMOUS_OWNER_KEY, ClientResult, ClientSession, DoneWhenItemsClient, LocalStore,
    MeetingApiClient, StrandedWork, SyncClient,
};
use serde::{Deserialize, Serialize};

use crate::error::{CliError, CliResult};
use crate::store::Store;

const SESSION_IDENTITIES_FILE: &str = "session-identities.json";

#[derive(Debug, Default, Serialize, Deserialize)]
struct SessionIdentityCache {
    /// Maps normalized host origin -> native sign-in `client_id` (never stores tokens).
    #[serde(default)]
    client_ids: BTreeMap<String, String>,
}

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
                .with_known_client_id(load_cached_client_id(&config_dir, &host)),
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
                .with_known_client_id(load_cached_client_id(&self.config_dir, &self.host));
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

    /// Native sign-in session backed by the app's published `nativeSignIn` client and the
    /// configured credential store (OS keychain by default).
    pub fn native_sign_in(&self) -> CliResult<NativeSignIn> {
        self.session.native_sign_in().map_err(Into::into)
    }

    /// Whether a live signed-in session is available for this host. With an explicit `api_url`
    /// an unreachable discovery host does not fail a machine that never signed in.
    pub fn signed_in(&self) -> CliResult<bool> {
        match self.session.signed_in() {
            Err(error) if self.api_url.is_some() && self.session.never_signed_in(&error) => {
                Ok(false)
            }
            result => result.map_err(Into::into),
        }
    }

    /// HTTP client for Done When's own `/api/v1/app/*` API, with the signed-in user's token
    /// while the session is valid. Built per call so an expiring session refreshes or stops
    /// being sent: the API refuses an unverifiable user token even beside a valid link.
    pub fn items_client(&self) -> CliResult<DoneWhenItemsClient> {
        self.session.items_client().map_err(Into::into)
    }

    /// Local database owner key for this context: the owner token's, else the account's.
    pub fn meeting_owner_key(&self) -> CliResult<String> {
        self.known_identity(self.session.owner_identity())
    }

    /// `login` records the client id, so a host that cannot be reached and has none recorded
    /// was never signed in to here: that is anonymous, not an error.
    fn known_identity(&self, identity: ClientResult<String>) -> CliResult<String> {
        let owner_key = match identity {
            Err(error) if self.session.never_signed_in(&error) => {
                return Ok(ANONYMOUS_OWNER_KEY.to_owned());
            }
            result => result?,
        };
        if let Ok(Some(client_id)) = self.session.client_id()
            && load_cached_client_id(&self.config_dir, &self.host).as_deref()
                != Some(client_id.as_str())
        {
            save_cached_client_id(&self.config_dir, &self.host, &client_id);
        }
        Ok(owner_key)
    }

    /// Record the native `client_id` just signed in with, so offline commands and sign-out can
    /// read or clear the credential store without the network.
    pub fn record_session_client_id(&self, client_id: &str) {
        save_cached_client_id(&self.config_dir, &self.host, client_id);
    }

    /// Clear the stored sign-in credential for `self.host`.
    pub fn clear_sign_in_credentials(&self) -> CliResult<()> {
        self.session.sign_out().map_err(Into::into)
    }

    /// Local database of the signed-in account, whatever owner token is set.
    pub fn account_db_path(&self) -> CliResult<PathBuf> {
        let owner_key = self.known_identity(self.session.account_identity())?;
        Ok(self.scoped_db_path(&owner_key))
    }

    fn scoped_db_path(&self, owner_key: &str) -> PathBuf {
        LocalStore::scoped_db_path(&self.config_dir, self.session.api_base_url(), owner_key)
    }

    /// Isolated local SQLite database path scoped by `(api_base_url, owner_identity)`.
    pub fn meeting_db_path(&self) -> CliResult<PathBuf> {
        Ok(self.scoped_db_path(&self.meeting_owner_key()?))
    }

    /// Open the scoped local SQLite store, migrating a legacy `meetings.db` on first open.
    pub fn meeting_local_store(&self) -> CliResult<LocalStore> {
        let owner_key = self.meeting_owner_key()?;
        Ok(LocalStore::open_scoped(
            &self.config_dir,
            self.session.api_base_url(),
            &owner_key,
        )?)
    }

    /// Unsent changes on this device that the current identity does not own.
    pub fn stranded_work(&self) -> CliResult<Vec<StrandedWork>> {
        let owner_key = self.meeting_owner_key()?;
        Ok(LocalStore::stranded_work(
            &self.config_dir,
            self.session.api_base_url(),
            &owner_key,
        )?)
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

fn load_cached_client_id(config_dir: &Path, host: &str) -> Option<String> {
    let raw = fs::read_to_string(config_dir.join(SESSION_IDENTITIES_FILE)).ok()?;
    let cache: SessionIdentityCache = serde_json::from_str(&raw).ok()?;
    cache.client_ids.get(host).cloned()
}

fn save_cached_client_id(config_dir: &Path, host: &str, client_id: &str) {
    let path = config_dir.join(SESSION_IDENTITIES_FILE);
    let mut cache: SessionIdentityCache = fs::read_to_string(&path)
        .ok()
        .and_then(|raw| serde_json::from_str(&raw).ok())
        .unwrap_or_default();
    cache
        .client_ids
        .insert(host.to_owned(), client_id.to_owned());
    let _ = fs::create_dir_all(config_dir);
    if let Ok(bytes) = serde_json::to_vec_pretty(&cache) {
        let _ = write_private_metadata(&path, &bytes);
    }
}

#[cfg(unix)]
fn write_private_metadata(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    use std::io::Write;
    use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};
    let mut file = fs::OpenOptions::new()
        .write(true)
        .create(true)
        .truncate(true)
        .mode(0o600)
        .open(path)?;
    file.set_permissions(fs::Permissions::from_mode(0o600))?;
    file.write_all(bytes)
}

#[cfg(not(unix))]
fn write_private_metadata(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    fs::write(path, bytes)
}

/// One GET of a share-card PNG the app's host serves.
pub fn fetch_card(url: &str) -> CliResult<Vec<u8>> {
    done_when_client::fetch_card(url).map_err(|e| CliError::Fetch(e.to_string()))
}
