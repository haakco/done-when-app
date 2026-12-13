//! What every command needs: the app's host, the local store directory, the app's discovery
//! file (`/.well-known/custd.json`, which names its API origin, Site key and sign-in) and the
//! signed-in session, if any.

use std::cell::OnceCell;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use custd_sdk::{
    AppClient, HostedAppDiscovery, KeyringTokenStore, NativeSignIn, TokenStore,
    read_hosted_app_discovery,
};

use crate::error::{CliError, CliResult};
use crate::store::Store;

/// The production environment of the Done When app.
pub const DEFAULT_HOST: &str = "https://done-when.custd.dev";
const FETCH_TIMEOUT: Duration = Duration::from_secs(20);
const MAX_CARD_BYTES: u64 = 4 << 20;

pub struct Context {
    /// The app's origin, for example `https://done-when.custd.dev`.
    pub host: String,
    pub config_dir: PathBuf,
    token_store: Arc<dyn TokenStore>,
    discovery: OnceCell<HostedAppDiscovery>,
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
        Self {
            host: host.into().trim_end_matches('/').to_owned(),
            config_dir,
            token_store,
            discovery: OnceCell::new(),
        }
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
        if let Some(discovery) = self.discovery.get() {
            return Ok(discovery);
        }
        let discovery = read_hosted_app_discovery(&self.host)?;
        Ok(self.discovery.get_or_init(|| discovery))
    }

    /// Native sign-in session backed by the app's published `nativeSignIn` client and the
    /// configured credential store (OS keychain by default).
    pub fn native_sign_in(&self) -> CliResult<NativeSignIn> {
        let native = self.discovery()?.native_sign_in.clone().ok_or_else(|| {
            CliError::Usage(format!("{} does not offer native sign-in", self.host))
        })?;
        Ok(NativeSignIn::from_native(
            native,
            Arc::clone(&self.token_store),
        ))
    }

    /// The current access token for this host, refreshed automatically when expiring, or `None`
    /// when nobody is signed in (or the host has no native sign-in / no keyring is present).
    pub fn access_token(&self) -> CliResult<Option<String>> {
        let Some(native) = self.discovery()?.native_sign_in.clone() else {
            return Ok(None);
        };
        let session = NativeSignIn::from_native(native, Arc::clone(&self.token_store));
        Ok(session.access_token().ok())
    }

    /// Whether a live signed-in session is available for this host.
    pub fn signed_in(&self) -> CliResult<bool> {
        Ok(self.access_token()?.is_some())
    }

    /// The SDK's app client, with the signed-in user's token while the session is valid. It is
    /// built per call, so a session that expires during `watch` or `mcp` refreshes or stops being
    /// sent: the API refuses a request whose user token it cannot verify, even beside a valid link.
    pub fn app(&self) -> CliResult<AppClient> {
        let app = AppClient::from_discovery(self.discovery()?, &self.host);
        Ok(match self.access_token()? {
            Some(token) => app.with_user_token(token),
            None => app,
        })
    }
}

/// One GET of a share-card PNG the app's host serves.
pub fn fetch_card(url: &str) -> CliResult<Vec<u8>> {
    let config = ureq::Agent::config_builder()
        .max_redirects(0)
        .timeout_global(Some(FETCH_TIMEOUT))
        .user_agent(custd_sdk::SDK_IDENTITY)
        .build();
    let agent = ureq::Agent::new_with_config(config);
    let mut response = agent
        .get(url)
        .call()
        .map_err(|e| CliError::Fetch(format!("GET {url}: {e}")))?;
    response
        .body_mut()
        .with_config()
        .limit(MAX_CARD_BYTES)
        .read_to_vec()
        .map_err(|e| CliError::Fetch(format!("GET {url}: {e}")))
}
