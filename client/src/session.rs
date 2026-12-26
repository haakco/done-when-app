//! Host discovery, native sign-in session, and share-card fetching via `custd-sdk`.

use std::fmt;
use std::net::{Ipv4Addr, TcpListener};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock, PoisonError};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use custd_sdk::{
    BrowserLogin, HostedAppDiscovery, HostedAppSignIn, KeyringTokenStore, NativeSignIn,
    StoredTokens, TokenStore, read_hosted_app_discovery,
};

use crate::error::{ClientError, ClientResult};
use crate::identity::{IdentityRecord, KnownIdentity};
use crate::items_api::DoneWhenItemsClient;
use crate::local_store::{LocalStore, UnassignedWork};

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
/// `email` lets the server read the verified address that alerts are sent to.
const SIGN_IN_SCOPES: [&str; 4] = ["openid", "profile", "email", "offline_access"];
/// Local-database owner key used while nobody is signed in and no owner link is set.
pub(crate) const ANONYMOUS_IDENTITY: &str = ANONYMOUS_OWNER_KEY;
const EXPIRED_SIGN_IN: &str =
    "your sign-in has expired; sign in again, or sign out to carry on without an account";
const OPAQUE_ACCOUNT_PREFIX: &str = "account:tok:";

/// The account a session was opened for, fixed on first use.
#[derive(Debug, Clone, PartialEq, Eq)]
enum PinnedAccount {
    Nobody,
    Account(String),
}

impl PinnedAccount {
    fn identity(&self) -> Option<&str> {
        match self {
            Self::Nobody => None,
            Self::Account(identity) => Some(identity),
        }
    }
}

/// What signing out does with changes that have not reached the server.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum UnsentWork {
    Keep,
    Discard,
}

/// Client session holding the app host, optional API base override, owner token,
/// credential store, and lazily cached discovery document.
///
/// A session belongs to one account: the first use fixes it, and a credential for any other
/// account is refused with [`ClientError::AccountChanged`] instead of being used.
pub struct ClientSession {
    /// The app's origin, for example `https://done-when.custd.dev`.
    pub host: String,
    token_store: Arc<dyn TokenStore>,
    api_base_url: Option<String>,
    realtime_base_url: Option<String>,
    owner_token: Option<String>,
    known_client_id: Option<String>,
    discovery: OnceLock<HostedAppDiscovery>,
    /// One instance per session, because it lets only one caller refresh at a time.
    native: OnceLock<NativeSignIn>,
    identities: IdentityRecord,
    pinned: Mutex<Option<PinnedAccount>>,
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
            native: OnceLock::new(),
            identities: IdentityRecord::default(),
            pinned: Mutex::new(None),
        }
    }

    /// Remember which account is signed in per host in `path`, so offline use and a lapsed
    /// sign-in still resolve to that account.
    pub fn with_identity_file(mut self, path: PathBuf) -> Self {
        self.identities = IdentityRecord::at(path);
        self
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

    /// Signs in through the system browser: `announce` gets the address to open. Always asks
    /// again, so a sign-in made before a scope was added gains it by signing in once more.
    pub fn sign_in(&self, announce: impl FnOnce(&str)) -> ClientResult<()> {
        let native = self.discovery()?.native_sign_in.clone().ok_or_else(|| {
            ClientError::InvalidInput(format!("{} does not offer native sign-in", self.host))
        })?;
        // Fails before the browser opens on a computer with nowhere safe to keep the sign-in.
        self.token_store.load(&native.client_id)?;
        let redirect = loopback_redirect()?;
        let app = HostedAppSignIn {
            issuer: native.issuer,
            authorization_endpoint: native.authorization_endpoint,
            token_endpoint: native.token_endpoint,
            end_session_endpoint: native.end_session_endpoint,
            client_id: native.client_id,
            audience: native.audience,
            redirect_uri: redirect.clone(),
            post_logout_redirect_uri: redirect.clone(),
        };
        let scopes = SIGN_IN_SCOPES.map(str::to_owned).to_vec();
        let token = BrowserLogin::new(&app, redirect, scopes).run(announce)?;
        let expires_at = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .saturating_add(token.expires_in);
        self.token_store.save(
            &app.client_id,
            &StoredTokens {
                access_token: token.access_token,
                refresh_token: token.refresh_token,
                expires_at_unix: expires_at.as_secs(),
            },
        )?;
        self.adopt_signed_in_account(app.client_id)
    }

    /// Current access token for this host, refreshed when expiring, or `None` when nobody is
    /// signed in. A sign-in that exists but cannot be used is an error, never `None`, so a
    /// caller cannot fall back to a weaker identity by accident.
    pub fn access_token(&self) -> ClientResult<Option<String>> {
        let account = self.account()?;
        if account.is_none()
            && let Some(client_id) = self.known_or_cached_client_id()
        {
            match self.token_store.load(&client_id) {
                Ok(None) => return Ok(None),
                Ok(Some(_)) => {}
                Err(err) if self.known_client_id.is_none() && is_keyring_service_absent(&err) => {
                    return Ok(None);
                }
                Err(err) => {
                    return Err(ClientError::SignIn(format!(
                        "the saved sign-in could not be read: {err}"
                    )));
                }
            }
        }
        let native = match self.discovery() {
            Ok(discovery) => discovery.native_sign_in.clone(),
            Err(err) if self.can_work_without_discovery(&err) && account.is_none() => {
                return Ok(None);
            }
            Err(err) => return Err(err),
        };
        let Some(native) = native else {
            return Ok(None);
        };
        match (self.token_store.load(&native.client_id), &account) {
            (Ok(Some(_)), _) => {}
            (Err(err), None)
                if self.known_client_id.is_none() && is_keyring_service_absent(&err) =>
            {
                return Ok(None);
            }
            (Err(err), _) => {
                return Err(ClientError::SignIn(format!(
                    "the saved sign-in could not be read: {err}"
                )));
            }
            (Ok(None), None) => return Ok(None),
            (Ok(None), Some(_)) => {
                return Err(ClientError::SignIn(EXPIRED_SIGN_IN.into()));
            }
        }
        let token = self
            .native
            .get_or_init(|| NativeSignIn::from_native(native, Arc::clone(&self.token_store)))
            .access_token()
            .map_err(|err| match err {
                custd_sdk::Error::Transport(msg) => ClientError::Network(msg),
                custd_sdk::Error::InvalidInput(_) => ClientError::SignIn(EXPIRED_SIGN_IN.into()),
                other => ClientError::SignIn(format!("{other}; sign in again")),
            })?;
        if account.as_deref() != Some(account_identity(&token, account.as_deref()).as_str()) {
            return Err(ClientError::AccountChanged);
        }
        Ok(Some(token))
    }

    fn known_or_cached_client_id(&self) -> Option<String> {
        self.discovery
            .get()
            .and_then(discovered_client_id)
            .or_else(|| self.identities.load(&self.host).client_id)
            .or_else(|| self.known_client_id.clone())
    }

    /// Whether a discovery failure still leaves a usable API: either the API lives elsewhere,
    /// or the host answered that it publishes no sign-in at all.
    fn can_work_without_discovery(&self, err: &ClientError) -> bool {
        self.api_base_url.is_some()
            || matches!(err, ClientError::Sdk(custd_sdk::Error::Api(api)) if api.status == 404)
    }

    /// Identity of the signed-in account (`account:...`), or `None` when nobody is signed in.
    /// Works offline, and keeps answering after a sign-in lapses until [`Self::sign_out`].
    pub fn account(&self) -> ClientResult<Option<String>> {
        let mut pinned = self.pinned.lock().unwrap_or_else(PoisonError::into_inner);
        if pinned.is_none() {
            *pinned = Some(match self.resolve_account()? {
                Some(identity) => PinnedAccount::Account(identity),
                None => PinnedAccount::Nobody,
            });
        }
        Ok(pinned
            .as_ref()
            .and_then(PinnedAccount::identity)
            .map(ToOwned::to_owned))
    }

    fn resolve_account(&self) -> ClientResult<Option<String>> {
        let known = self.identities.load(&self.host);
        let discovered = || self.discovery().ok().and_then(discovered_client_id);
        let Some(client_id) = self
            .discovery
            .get()
            .and_then(discovered_client_id)
            .or_else(|| known.client_id.clone())
            .or_else(|| self.known_client_id.clone())
            .or_else(discovered)
        else {
            return Ok(known.account);
        };
        let account = match self.token_store.load(&client_id) {
            Ok(Some(stored)) if !stored.access_token.trim().is_empty() => Some(account_identity(
                &stored.access_token,
                known.account.as_deref(),
            )),
            Ok(Some(_)) => {
                return Err(ClientError::SignIn(
                    "the stored credential has no access token".to_owned(),
                ));
            }
            Ok(None) => known.account,
            Err(err)
                if known.account.is_none()
                    && self.known_client_id.is_none()
                    && is_keyring_service_absent(&err) =>
            {
                None
            }
            Err(err) => {
                return Err(ClientError::SignIn(format!(
                    "the saved sign-in could not be read: {err}"
                )));
            }
        };
        self.identities.save(
            &self.host,
            &KnownIdentity {
                client_id: Some(client_id),
                account: account.clone(),
            },
        )?;
        Ok(account)
    }

    /// Stable owner key of the local database: `owner:<sha256(token)>` for an owner link,
    /// the signed-in [`Self::account`], or `anonymous`.
    pub fn owner_identity(&self) -> ClientResult<String> {
        if let Some(token) = &self.owner_token {
            return Ok(format!("owner:{}", crate::sync::sha256_hex(token)));
        }
        Ok(self
            .account()?
            .unwrap_or_else(|| ANONYMOUS_IDENTITY.to_owned()))
    }

    /// Opens this session's own local database under `data_dir`.
    pub fn open_local_store(&self, data_dir: &Path) -> ClientResult<LocalStore> {
        let mut store =
            LocalStore::open_scoped(data_dir, self.api_base_url(), &self.owner_identity()?)?;
        if let Some(token) = &self.owner_token {
            // An earlier build named this owner link's file after the link itself.
            let earlier = LocalStore::scoped_db_path(
                data_dir,
                self.api_base_url(),
                &format!("owner:{token}"),
            );
            if earlier.is_file() {
                store.claim_unassigned(&earlier)?;
            }
        }
        Ok(store)
    }

    /// Unsent changes under `data_dir` that belong to no recorded account.
    pub fn find_unassigned(&self, data_dir: &Path) -> ClientResult<Vec<UnassignedWork>> {
        LocalStore::find_unassigned(data_dir, self.api_base_url(), &self.owner_identity()?)
    }

    /// Whether this session has an owner to assign work to: an account or an owner link.
    pub fn has_owner(&self) -> ClientResult<bool> {
        Ok(self.owner_token.is_some() || self.account()?.is_some())
    }

    /// Path of this session's own local database under `data_dir`.
    pub fn local_store_path(&self, data_dir: &Path) -> ClientResult<PathBuf> {
        Ok(LocalStore::scoped_db_path(
            data_dir,
            self.api_base_url(),
            &self.owner_identity()?,
        ))
    }

    fn adopt_signed_in_account(&self, client_id: String) -> ClientResult<()> {
        self.identities.save(
            &self.host,
            &KnownIdentity {
                client_id: Some(client_id),
                account: None,
            },
        )?;
        self.set_pinned(None);
        self.account().map(|_| ())
    }

    /// Path of the signed-in account's local database, whatever owner link is also configured.
    pub fn account_store_path(&self, data_dir: &Path) -> ClientResult<Option<PathBuf>> {
        Ok(self
            .account()?
            .map(|account| LocalStore::scoped_db_path(data_dir, self.api_base_url(), &account)))
    }

    /// Signs the account out and removes its local database. Returns how many unsent changes
    /// were discarded; [`UnsentWork::Keep`] refuses instead of discarding any.
    pub fn sign_out(&self, data_dir: &Path, unsent_work: UnsentWork) -> ClientResult<usize> {
        let path = self
            .account_store_path(data_dir)?
            .filter(|path| path.is_file());
        let unsent = match &path {
            Some(path) => LocalStore::open(path)?.unsent_outbox_count()?,
            None => 0,
        };
        if unsent > 0 && unsent_work == UnsentWork::Keep {
            return Err(ClientError::UnsentWork(unsent));
        }
        self.clear_sign_in()?;
        if let Some(path) = path {
            LocalStore::remove_db_files(&path)?;
        }
        Ok(unsent)
    }

    /// Clears the stored sign-in for this host. Works offline once the host has been seen; when
    /// the host is unreachable and was never seen, says so instead of claiming success.
    fn clear_sign_in(&self) -> ClientResult<()> {
        let known = self.identities.load(&self.host);
        let fallback_client_id = known
            .client_id
            .clone()
            .or_else(|| self.known_client_id.clone());
        let discovered = match self.discovery() {
            Ok(discovery) => discovered_client_id(discovery),
            Err(_) if fallback_client_id.is_some() => None,
            Err(err) => return Err(err),
        };
        for client_id in [fallback_client_id.as_ref(), discovered.as_ref()]
            .into_iter()
            .flatten()
        {
            self.token_store
                .clear(client_id)
                .map_err(|err| ClientError::SignIn(err.to_string()))?;
        }
        self.identities.save(
            &self.host,
            &KnownIdentity {
                client_id: discovered.or(fallback_client_id),
                account: None,
            },
        )?;
        self.set_pinned(Some(PinnedAccount::Nobody));
        Ok(())
    }

    fn set_pinned(&self, value: Option<PinnedAccount>) {
        *self.pinned.lock().unwrap_or_else(PoisonError::into_inner) = value;
    }

    /// Current access token for sync operations, classifying transport-level discovery failures
    /// as `ClientError::Network` so offline-first callers can fall back to local cache.
    pub fn access_token_for_sync(&self) -> ClientResult<Option<String>> {
        match self.access_token() {
            Ok(token) => Ok(token),
            Err(ClientError::Sdk(custd_sdk::Error::Transport(msg))) => {
                Err(ClientError::Network(msg))
            }
            Err(err) => Err(err),
        }
    }

    /// Whether a live signed-in session is available for this host.
    pub fn signed_in(&self) -> ClientResult<bool> {
        Ok(self.access_token()?.is_some())
    }

    /// Client for Done When's own `/api/v1/app/*` routes (`api_base_url()`), attaching the
    /// signed-in user's access token when somebody is signed in.
    pub fn items_client(&self) -> ClientResult<DoneWhenItemsClient> {
        let client = DoneWhenItemsClient::new(self.api_base_url());
        Ok(match self.access_token()? {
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
    format!(
        "{OPAQUE_ACCOUNT_PREFIX}{}",
        crate::sync::sha256_hex(token.trim())
    )
}

/// Like [`account_identity_from_token`], but an opaque token keeps the identity recorded at
/// sign-in, because every refresh replaces the token and it names no account itself.
fn account_identity(token: &str, recorded: Option<&str>) -> String {
    let identity = account_identity_from_token(token);
    match recorded {
        Some(recorded)
            if identity.starts_with(OPAQUE_ACCOUNT_PREFIX)
                && recorded.starts_with(OPAQUE_ACCOUNT_PREFIX) =>
        {
            recorded.to_owned()
        }
        _ => identity,
    }
}

/// A free port on this computer for the browser to hand the sign-in back to.
fn loopback_redirect() -> ClientResult<String> {
    let port = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))?
        .local_addr()?
        .port();
    Ok(format!("http://localhost:{port}/callback"))
}

fn discovered_client_id(discovery: &HostedAppDiscovery) -> Option<String> {
    discovery
        .native_sign_in
        .as_ref()
        .map(|native| native.client_id.clone())
}

/// On headless Linux machines with no Secret Service daemon (`org.freedesktop.secrets`), anonymous
/// commands must still work when no account has ever signed in on this host. A locked or failing
/// keyring still fails closed.
fn is_keyring_service_absent(err: &custd_sdk::Error) -> bool {
    let msg = err.to_string();
    msg.contains("org.freedesktop.DBus.Error.ServiceUnknown")
        || msg.contains("org.freedesktop.secrets")
        || msg.contains("Cannot autolaunch D-Bus")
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
        let tmp = std::env::temp_dir();
        for error in [
            locked.access_token().unwrap_err(),
            locked.owner_identity().unwrap_err(),
            locked.items_client().unwrap_err(),
            locked.sign_out(&tmp, UnsentWork::Keep).unwrap_err(),
        ] {
            assert!(matches!(error, ClientError::SignIn(_)), "{error}");
            assert!(!error.is_network());
        }
    }
}
