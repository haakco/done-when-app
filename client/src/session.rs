//! Host discovery, native sign-in session, and share-card fetching via `custd-sdk`.

use std::fmt;
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use custd_sdk::{
    HostedAppDiscovery, HostedNativeSignIn, KeyringTokenStore, NativeSignIn, StoredTokens,
    TokenStore, read_hosted_app_discovery,
};

use crate::error::{ClientError, ClientResult};
use crate::items_api::DoneWhenItemsClient;

/// The production environment of the Done When app.
pub const DEFAULT_HOST: &str = "https://done-when.custd.dev";
/// Environment variable overriding the Custd realtime API base URL (or full WebSocket URL).
pub const REALTIME_BASE_URL_ENV: &str = "DONE_WHEN_REALTIME_BASE_URL";
/// Secondary environment variable overriding the Custd API base URL used for realtime discovery.
pub const CUSTD_API_URL_ENV: &str = "CUSTD_API_URL";
const FETCH_TIMEOUT: Duration = Duration::from_secs(20);
const MAX_CARD_BYTES: u64 = 4 << 20;
/// Local database owner key used while nobody is signed in and no owner token is set.
pub const ANONYMOUS_OWNER_KEY: &str = "anonymous";

/// Client session holding the app host, optional API base override, owner token,
/// credential store, and lazily cached discovery document.
pub struct ClientSession {
    /// The app's origin, for example `https://done-when.custd.dev`.
    pub host: String,
    token_store: Arc<dyn TokenStore>,
    api_base_url: Option<String>,
    realtime_base_url: Option<String>,
    owner_token: Option<String>,
    known_client_id: Option<String>,
    discovery: OnceLock<HostedAppDiscovery>,
}

impl fmt::Debug for ClientSession {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ClientSession")
            .field("host", &self.host)
            .field("api_base_url", &self.api_base_url)
            .field("realtime_base_url", &self.realtime_base_url)
            .field("has_owner_token", &self.owner_token.is_some())
            .field("has_discovery", &self.discovery.get().is_some())
            .finish()
    }
}

impl ClientSession {
    pub fn new(host: impl Into<String>) -> Self {
        Self::with_token_store(host, Arc::new(KeyringTokenStore::new()))
    }

    pub fn with_token_store(host: impl Into<String>, token_store: Arc<dyn TokenStore>) -> Self {
        Self {
            host: normalize_origin(&host.into()),
            token_store,
            api_base_url: None,
            realtime_base_url: None,
            owner_token: None,
            known_client_id: None,
            discovery: OnceLock::new(),
        }
    }

    pub fn with_api_base_url(mut self, base_url: impl Into<String>) -> Self {
        let normalized = normalize_origin(&base_url.into());
        self.api_base_url = if normalized.is_empty() {
            None
        } else {
            Some(normalized)
        };
        self
    }

    pub fn with_realtime_base_url(mut self, base_url: impl Into<String>) -> Self {
        let normalized = normalize_origin(&base_url.into());
        self.realtime_base_url = if normalized.is_empty() {
            None
        } else {
            Some(normalized)
        };
        self
    }

    pub fn with_owner_token(mut self, token: impl Into<String>) -> Self {
        let trimmed = token.into().trim().to_owned();
        self.owner_token = if trimmed.is_empty() {
            None
        } else {
            Some(trimmed)
        };
        self
    }

    /// Native sign-in client id seen earlier for this host. It lets the credential store be
    /// read without the network, so an offline session still knows whose data it is.
    pub fn with_known_client_id(mut self, client_id: Option<String>) -> Self {
        self.known_client_id = client_id
            .map(|id| id.trim().to_owned())
            .filter(|id| !id.is_empty());
        self
    }

    /// API origin for `/api/v1/*` requests, defaulting to `host`.
    pub fn api_base_url(&self) -> &str {
        self.api_base_url.as_deref().unwrap_or(&self.host)
    }

    /// Owner-link capability token, if configured.
    pub fn owner_token(&self) -> Option<&str> {
        self.owner_token.as_deref()
    }

    pub fn discovery(&self) -> ClientResult<&HostedAppDiscovery> {
        if let Some(discovery) = self.discovery.get() {
            return Ok(discovery);
        }
        let discovery = read_hosted_app_discovery(&self.host)?;
        Ok(self.discovery.get_or_init(|| discovery))
    }

    /// Resolve the Custd API base URL for realtime WebSocket connections.
    ///
    /// Precedence:
    /// 1. Explicit `with_realtime_base_url(...)` override
    /// 2. `DONE_WHEN_REALTIME_BASE_URL` env var
    /// 3. `CUSTD_API_URL` env var
    /// 4. `apiBaseUrl` from `/.well-known/custd.json` discovery document
    pub fn realtime_base_url(&self) -> ClientResult<String> {
        let env_override =
            resolve_realtime_env_override(self.realtime_base_url.as_deref(), |key| {
                std::env::var(key).ok()
            });
        if let Some(url) = env_override {
            return Ok(url);
        }
        let discovered_api_base = if let Some(api_base) = self.api_base_url.as_deref()
            && self.host == DEFAULT_HOST
            && api_base != self.host
        {
            read_hosted_app_discovery(api_base)?.api_base_url
        } else {
            self.discovery()?.api_base_url.clone()
        };
        let normalized = normalize_origin(&discovered_api_base);
        if normalized.is_empty() {
            return Err(ClientError::InvalidInput(
                "discovery document is missing apiBaseUrl".into(),
            ));
        }
        Ok(normalized)
    }

    /// Derive the Custd realtime WebSocket URL (`ws://` or `wss://.../api/v1/realtime`).
    pub fn realtime_ws_url(&self) -> ClientResult<String> {
        derive_realtime_ws_url(&self.realtime_base_url()?)
    }

    /// Native sign-in session backed by the app's published `nativeSignIn` client and the
    /// configured credential store (OS keychain by default).
    pub fn native_sign_in(&self) -> ClientResult<NativeSignIn> {
        let native = self.discovery()?.native_sign_in.clone().ok_or_else(|| {
            ClientError::InvalidInput(format!("{} does not offer native sign-in", self.host))
        })?;
        Ok(NativeSignIn::from_native(
            native,
            Arc::clone(&self.token_store),
        ))
    }

    /// The host's published native registration; a host without a discovery document offers none.
    fn native_registration(&self) -> ClientResult<Option<&HostedNativeSignIn>> {
        match self.discovery() {
            Ok(discovery) => Ok(discovery.native_sign_in.as_ref()),
            Err(ClientError::Sdk(custd_sdk::Error::Api(error))) if error.status == 404 => Ok(None),
            Err(error) => Err(error),
        }
    }

    /// Native client id for this host: already discovered, remembered from earlier, or read now.
    pub fn client_id(&self) -> ClientResult<Option<String>> {
        if self.discovery.get().is_none() && self.known_client_id.is_some() {
            return Ok(self.known_client_id.clone());
        }
        Ok(self.native_registration()?.map(|n| n.client_id.clone()))
    }

    /// The credential stored for this host. `None` means nobody is signed in; a credential
    /// store that cannot be read is an error, never "signed out".
    fn stored_credential(&self) -> ClientResult<Option<StoredTokens>> {
        let Some(client_id) = self.client_id()? else {
            return Ok(None);
        };
        self.token_store
            .load(&client_id)
            .map_err(|error| ClientError::SignIn(error.to_string()))
    }

    /// Current access token for this host, refreshed automatically when expiring, or `None`
    /// when no credential is stored. Every other failure is returned.
    pub fn access_token(&self) -> ClientResult<Option<String>> {
        if self.stored_credential()?.is_none() {
            return Ok(None);
        }
        match self.native_sign_in()?.access_token() {
            Ok(token) => Ok(Some(token)),
            Err(custd_sdk::Error::Transport(message)) => Err(ClientError::Network(message)),
            Err(error) => Err(ClientError::SignIn(error.to_string())),
        }
    }

    /// Local database owner key for this session: `owner:<sha256(token)>` for an explicit
    /// owner token, otherwise [`Self::account_identity`].
    pub fn owner_identity(&self) -> ClientResult<String> {
        match &self.owner_token {
            Some(token) => Ok(format!("owner:{}", crate::sync::sha256_hex(token))),
            None => self.account_identity(),
        }
    }

    /// Owner key of the signed-in account, ignoring any owner token: `account:sub:<sub>` for
    /// JWT access tokens, `account:tok:<sha256(token)>` for opaque ones, or
    /// [`ANONYMOUS_OWNER_KEY`] when no credential is stored.
    pub fn account_identity(&self) -> ClientResult<String> {
        match self.stored_credential()? {
            None => Ok(ANONYMOUS_OWNER_KEY.to_owned()),
            Some(stored) if stored.access_token.trim().is_empty() => Err(ClientError::SignIn(
                "the stored credential has no access token".to_owned(),
            )),
            Some(stored) => Ok(account_identity_from_token(&stored.access_token)),
        }
    }

    /// Clears the stored sign-in credential for this host, without the network when the client
    /// id is already known.
    pub fn sign_out(&self) -> ClientResult<()> {
        if let Some(client_id) = self.client_id()? {
            self.token_store
                .clear(&client_id)
                .map_err(|error| ClientError::SignIn(error.to_string()))?;
        }
        Ok(())
    }

    /// Whether a live signed-in session is available for this host.
    pub fn signed_in(&self) -> ClientResult<bool> {
        Ok(self.access_token()?.is_some())
    }

    /// Whether this session can only be anonymous: the host cannot say which client it signs in
    /// with, and no sign-in was ever recorded here.
    pub fn never_signed_in(&self, error: &ClientError) -> bool {
        self.known_client_id.is_none() && self.discovery.get().is_none() && error.is_network()
    }

    /// Client for Done When's own `/api/v1/app/*` routes (`api_base_url()`), attaching the
    /// signed-in user's access token when available. With an explicit `api_base_url`, a host
    /// whose discovery is unreachable does not block a machine that never signed in.
    pub fn items_client(&self) -> ClientResult<DoneWhenItemsClient> {
        let client = DoneWhenItemsClient::new(self.api_base_url());
        let user_token = match self.access_token() {
            Err(error) if self.api_base_url.is_some() && self.never_signed_in(&error) => None,
            result => result?,
        };
        Ok(match user_token {
            Some(token) => client.with_user_token(token),
            None => client,
        })
    }

    /// Imports a Meeting HUD workspace folder using this session and an optional IANA timezone
    /// name (defaulting to UTC when omitted or blank).
    pub fn import_workspace_with_tz_name(
        &self,
        folder: &std::path::Path,
        tz_name: Option<&str>,
    ) -> ClientResult<crate::import::ImportReport> {
        self.import_workspace_with_options(
            folder,
            tz_name,
            &crate::import::ImportOptions::default(),
        )
    }

    /// Imports a Meeting HUD workspace folder with explicit `ImportOptions`.
    pub fn import_workspace_with_options(
        &self,
        folder: &std::path::Path,
        tz_name: Option<&str>,
        options: &crate::import::ImportOptions,
    ) -> ClientResult<crate::import::ImportReport> {
        let tz = match tz_name.map(str::trim).filter(|s| !s.is_empty()) {
            Some(name) => name
                .parse::<chrono_tz::Tz>()
                .map_err(|_| ClientError::InvalidInput(format!("unknown IANA timezone: {name}")))?,
            None => chrono_tz::UTC,
        };
        let api = crate::api::MeetingApiClient::from_session(self)?;
        crate::import::import_workspace_with_options(folder, &api, tz, options)
    }
}

/// Derives a stable, secret-free account identity key from an access token.
/// Uses the JWT `sub` claim when present, otherwise a SHA-256 hash of the token.
pub fn account_identity_from_token(token: &str) -> String {
    if let Some(sub) = extract_jwt_subject(token) {
        return format!("account:sub:{sub}");
    }
    format!("account:tok:{}", crate::sync::sha256_hex(token.trim()))
}

fn extract_jwt_subject(token: &str) -> Option<String> {
    let mut parts = token.trim().split('.');
    let _header = parts.next()?;
    let payload = parts.next()?;
    let _sig = parts.next()?;
    if parts.next().is_some() {
        return None;
    }
    let decoded = decode_base64url(payload)?;
    let claims: serde_json::Value = serde_json::from_slice(&decoded).ok()?;
    let sub = claims.get("sub")?.as_str()?.trim();
    if sub.is_empty() {
        None
    } else {
        Some(sub.to_owned())
    }
}

fn decode_base64url(input: &str) -> Option<Vec<u8>> {
    let mut out = Vec::with_capacity(input.len() * 3 / 4);
    let mut buf: u32 = 0;
    let mut bits: u8 = 0;
    for byte in input.bytes() {
        if byte == b'=' {
            break;
        }
        let val = match byte {
            b'A'..=b'Z' => byte - b'A',
            b'a'..=b'z' => byte - b'a' + 26,
            b'0'..=b'9' => byte - b'0' + 52,
            b'-' => 62,
            b'_' => 63,
            _ => return None,
        };
        buf = (buf << 6) | u32::from(val);
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push(((buf >> bits) & 0xff) as u8);
        }
    }
    Some(out)
}

/// One GET of a share-card PNG served by the app's host.
pub fn fetch_card(url: &str) -> ClientResult<Vec<u8>> {
    let config = ureq::Agent::config_builder()
        .max_redirects(0)
        .timeout_global(Some(FETCH_TIMEOUT))
        .user_agent(custd_sdk::SDK_IDENTITY)
        .build();
    let agent = ureq::Agent::new_with_config(config);
    let mut response = agent
        .get(url)
        .call()
        .map_err(|e| ClientError::Network(format!("GET {url}: {e}")))?;
    response
        .body_mut()
        .with_config()
        .limit(MAX_CARD_BYTES)
        .read_to_vec()
        .map_err(|e| ClientError::Network(format!("GET {url}: {e}")))
}

fn resolve_realtime_env_override<F>(explicit: Option<&str>, mut lookup_env: F) -> Option<String>
where
    F: FnMut(&str) -> Option<String>,
{
    if let Some(url) = explicit {
        let normalized = normalize_origin(url);
        if !normalized.is_empty() {
            return Some(normalized);
        }
    }
    for key in [REALTIME_BASE_URL_ENV, CUSTD_API_URL_ENV] {
        if let Some(raw) = lookup_env(key) {
            let normalized = normalize_origin(&raw);
            if !normalized.is_empty() {
                return Some(normalized);
            }
        }
    }
    None
}

fn normalize_origin(raw: &str) -> String {
    raw.trim().trim_end_matches('/').to_owned()
}

/// Convert a Custd API base URL (e.g. `https://custd.com` or `http://127.0.0.1:8080`) or a
/// full realtime URL (`ws://.../api/v1/realtime`) into a canonical WebSocket URL.
pub fn derive_realtime_ws_url(base_url: &str) -> ClientResult<String> {
    let trimmed = normalize_origin(base_url);
    if trimmed.is_empty() {
        return Err(ClientError::InvalidInput(
            "realtime base URL cannot be empty".into(),
        ));
    }
    let origin = trimmed
        .strip_suffix(custd_sdk::APP_REALTIME_PATH)
        .unwrap_or(&trimmed);
    Ok(custd_sdk::app_realtime_url(origin)?)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn derives_realtime_ws_url_from_http_https_and_ws_inputs() {
        assert_eq!(
            derive_realtime_ws_url("https://custd.com/").unwrap(),
            "wss://custd.com/api/v1/realtime"
        );
        assert_eq!(
            derive_realtime_ws_url("http://127.0.0.1:8080").unwrap(),
            "ws://127.0.0.1:8080/api/v1/realtime"
        );
        assert_eq!(
            derive_realtime_ws_url("wss://custd.com/api/v1/realtime").unwrap(),
            "wss://custd.com/api/v1/realtime"
        );
        assert_eq!(
            derive_realtime_ws_url("ws://127.0.0.1:9000/api/v1/realtime/").unwrap(),
            "ws://127.0.0.1:9000/api/v1/realtime"
        );
        assert!(derive_realtime_ws_url("").is_err());
    }

    #[test]
    fn realtime_env_override_precedence_prefers_explicit_then_done_when_then_custd() {
        assert_eq!(
            resolve_realtime_env_override(Some("https://explicit.test/"), |_| {
                Some("https://env.test".into())
            }),
            Some("https://explicit.test".into())
        );
        assert_eq!(
            resolve_realtime_env_override(None, |k| match k {
                REALTIME_BASE_URL_ENV => Some("https://dw-rt.test/".into()),
                CUSTD_API_URL_ENV => Some("https://custd-api.test/".into()),
                _ => None,
            }),
            Some("https://dw-rt.test".into())
        );
        assert_eq!(
            resolve_realtime_env_override(None, |k| match k {
                REALTIME_BASE_URL_ENV => Some("   ".into()),
                CUSTD_API_URL_ENV => Some("https://custd-api.test/".into()),
                _ => None,
            }),
            Some("https://custd-api.test".into())
        );
        assert_eq!(resolve_realtime_env_override(None, |_| None), None);
    }

    struct LockedStore;

    impl TokenStore for LockedStore {
        fn load(&self, _account: &str) -> custd_sdk::Result<Option<StoredTokens>> {
            Err(custd_sdk::Error::Transport("keychain is locked".into()))
        }
        fn save(&self, _account: &str, _tokens: &StoredTokens) -> custd_sdk::Result<()> {
            Err(custd_sdk::Error::Transport("keychain is locked".into()))
        }
        fn clear(&self, _account: &str) -> custd_sdk::Result<()> {
            Err(custd_sdk::Error::Transport("keychain is locked".into()))
        }
    }

    #[test]
    fn only_a_missing_credential_counts_as_signed_out() {
        let session = |store: Arc<dyn TokenStore>| {
            ClientSession::with_token_store("http://127.0.0.1:1", store)
                .with_known_client_id(Some("done-when-native".into()))
        };
        let signed_out = session(Arc::new(custd_sdk::MemoryTokenStore::default()));
        assert_eq!(signed_out.access_token().unwrap(), None);
        assert_eq!(signed_out.owner_identity().unwrap(), ANONYMOUS_OWNER_KEY);

        let locked = session(Arc::new(LockedStore));
        for error in [
            locked.access_token().unwrap_err(),
            locked.owner_identity().unwrap_err(),
            locked.items_client().unwrap_err(),
            locked.sign_out().unwrap_err(),
        ] {
            assert!(matches!(error, ClientError::SignIn(_)), "{error}");
            assert!(!error.is_network());
        }
    }
}
