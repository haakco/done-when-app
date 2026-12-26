//! Sign-in, meeting requests, offline store and workspace import commands. All of them share one
//! open [`ClientSession`], so the account they work for cannot change underneath the window.

use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, PoisonError};

use done_when_client::{
    ClientError, ClientSession, ImportConflict, ImportFailure, ImportOptions, LocalRunSnapshot,
    MeetingApiClient, MeetingRun, MeetingTypeSummary, OWNER_TOKEN_HEADER, RawHttpRequest,
    RawHttpResponse, SESSION_IDENTITIES_FILE, SyncClient, UnsentWork,
};
use done_when_desktop_logic::{normalize_desktop_host, require_active_host};
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Manager, State};

use crate::{
    active_desktop_host, app_data_dir_path, open_system_browser, run_blocking,
    update_desktop_config,
};

const LIBRARY_PATH: &str = "/api/v1/library";
const ACCOUNT_KEY_PREFIX: &str = "account:sub:";

/// The session the window works in, kept until its host or owner changes.
#[derive(Default)]
pub struct MeetingSessions {
    open: Mutex<Option<Arc<ClientSession>>>,
    is_refreshing_library: AtomicBool,
}

impl MeetingSessions {
    /// The open session when it still fits, otherwise a new one. An owner link only counts while
    /// nobody is signed in; a request without one belongs to whoever the session is open for.
    fn session(
        &self,
        host: &str,
        data_dir: &Path,
        owner_token: Option<&str>,
    ) -> Result<Arc<ClientSession>, ClientError> {
        let mut open = self.open.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(session) = open.as_ref()
            && session.host == host
            && (owner_token.is_none()
                || session.owner_token() == owner_token
                || session.account()?.is_some())
        {
            return Ok(Arc::clone(session));
        }
        let mut session = new_session(host, data_dir);
        if let Some(token) = owner_token
            && session.account()?.is_none()
        {
            session = new_session(host, data_dir).with_owner_token(token);
        }
        let session = Arc::new(session);
        *open = Some(Arc::clone(&session));
        Ok(session)
    }

    fn close(&self) {
        *self.open.lock().unwrap_or_else(PoisonError::into_inner) = None;
    }
}

fn new_session(host: &str, data_dir: &Path) -> ClientSession {
    ClientSession::new(host).with_identity_file(data_dir.join(SESSION_IDENTITIES_FILE))
}

/// Everything one command needs, resolved before it moves to a worker thread.
struct Meetings {
    session: Arc<ClientSession>,
    data_dir: PathBuf,
}

impl Meetings {
    fn sync_client(&self) -> Result<SyncClient, ClientError> {
        let store = self.session.open_local_store(&self.data_dir)?;
        let api = MeetingApiClient::from_session_lazy(Arc::clone(&self.session));
        Ok(SyncClient::new(store, api))
    }

    /// Sends what is still queued here and returns how much stayed behind.
    fn flush(&self) -> Result<usize, ClientError> {
        let store = self.session.open_local_store(&self.data_dir)?;
        if store.pending_outbox_count()? == 0 {
            return Ok(0);
        }
        drop(store);
        Ok(self.sync_client()?.flush_outbox()?.remaining)
    }

    fn session_info(&self) -> Result<DesktopSessionInfo, ClientError> {
        let account = self.session.account()?;
        let signed_in = account.is_some();
        let account_key = account.filter(|key| key.starts_with(ACCOUNT_KEY_PREFIX));
        let sign_in_problem = match self.session.signed_in() {
            Err(err @ (ClientError::SignIn(_) | ClientError::AccountChanged)) => {
                Some(err.to_string())
            }
            _ => None,
        };
        Ok(DesktopSessionInfo {
            host: self.session.host.clone(),
            signed_in,
            auth_available: self
                .session
                .discovery()
                .is_ok_and(|discovery| discovery.native_sign_in.is_some()),
            account_key,
            sign_in_problem,
        })
    }
}

/// Runs `task` on a worker thread with the session for the configured host.
async fn with_meetings<T, F>(
    app: AppHandle,
    owner_token: Option<String>,
    task: F,
) -> Result<T, String>
where
    T: Send + 'static,
    F: FnOnce(&Meetings, &MeetingSessions) -> Result<T, ClientError> + Send + 'static,
{
    run_blocking(move || {
        let host = active_desktop_host(&app)?;
        let data_dir = app_data_dir_path(&app)?;
        let sessions: State<'_, MeetingSessions> = app.state();
        let owner_token = owner_token
            .as_deref()
            .map(str::trim)
            .filter(|t| !t.is_empty());
        sessions
            .session(&host, &data_dir, owner_token)
            .and_then(|session| task(&Meetings { session, data_dir }, &sessions))
            .map_err(|err| err.to_string())
    })
    .await
}

/// Relative API request proxied through `desktop_api_request`.
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopApiRequest {
    /// Host the page built this request for; when present, refused if the app switched hosts.
    #[serde(default)]
    pub host: Option<String>,
    #[serde(flatten)]
    pub raw: RawHttpRequest,
}

/// Session state reported to the desktop WebView for host display and sign-in controls.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopSessionInfo {
    host: String,
    signed_in: bool,
    auth_available: bool,
    /// Tells this account from any other on this computer; never a token.
    account_key: Option<String>,
    /// Why the saved sign-in cannot be used right now, when signing in again is needed.
    sign_in_problem: Option<String>,
}

/// Outcome of `desktop_sign_out`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(
    tag = "status",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
pub enum DesktopSignOutResult {
    SignedOut {
        session: DesktopSessionInfo,
    },
    /// Still signed in: this many changes exist only on this computer.
    UnsentWork {
        count: usize,
    },
}

/// Serializable workspace import result returned by `desktop_import_workspace`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopImportReport {
    types_imported: usize,
    runs_imported: usize,
    skipped_conflicts: Vec<ImportConflict>,
    failures: Vec<ImportFailure>,
}

/// Local SQLite library snapshot returned by `desktop_local_library`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopLocalLibrary {
    types: Vec<MeetingTypeSummary>,
    runs: Vec<MeetingRun>,
    latest_run_id: Option<String>,
    pending_outbox_count: usize,
}

/// Result of flushing the local SQLite outbox and pulling remote state via `desktop_sync_now`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopSyncReport {
    flushed: usize,
    remaining: usize,
    online: bool,
    last_error: Option<String>,
    latest_run_id: Option<String>,
}

/// Changes saved on this computer that belong to no recorded account.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopUnassignedWork {
    unsent: usize,
    /// Whether there is an account or owner link to add them to.
    can_assign: bool,
}

#[tauri::command]
pub async fn set_desktop_host(app: AppHandle, host: String) -> Result<DesktopSessionInfo, String> {
    let normalized = normalize_desktop_host(&host).map_err(|err| err.to_string())?;
    update_desktop_config(&app, |config| config.host = normalized)?;
    app.state::<MeetingSessions>().close();
    desktop_get_session(app).await
}

#[tauri::command]
pub async fn desktop_get_session(app: AppHandle) -> Result<DesktopSessionInfo, String> {
    with_meetings(app, None, |meetings, _| meetings.session_info()).await
}

#[tauri::command]
pub async fn desktop_sign_in(
    app: AppHandle,
    owner_token: Option<String>,
) -> Result<DesktopSessionInfo, String> {
    with_meetings(app, owner_token, |meetings, sessions| {
        // Work made under the owner link is sent under it, before the account takes over.
        if meetings.session.account()?.is_none() && meetings.session.has_owner()? {
            let unsent = meetings.flush()?;
            if unsent > 0 {
                return Err(ClientError::UnsentWork(unsent));
            }
        }
        let mut open_err: Option<String> = None;
        meetings
            .session
            .sign_in(|url| open_err = open_system_browser(url).err())
            .map_err(|err| match open_err {
                Some(browser_err) => ClientError::SignIn(format!("{err} ({browser_err})")),
                None => err,
            })?;
        // The next command opens a session for the account, without the owner link.
        sessions.close();
        meetings.session_info()
    })
    .await
}

#[tauri::command]
pub async fn desktop_sign_out(
    app: AppHandle,
    discard_unsent: Option<bool>,
) -> Result<DesktopSignOutResult, String> {
    let discard = discard_unsent.unwrap_or(false);
    with_meetings(app, None, move |meetings, sessions| {
        let unsent_work = if discard {
            UnsentWork::Discard
        } else {
            // Best effort: whatever cannot be sent now is counted and asked about below.
            let _ = meetings.flush();
            UnsentWork::Keep
        };
        match meetings.session.sign_out(&meetings.data_dir, unsent_work) {
            Ok(_) => {
                sessions.close();
                Ok(DesktopSignOutResult::SignedOut {
                    session: meetings.session_info()?,
                })
            }
            Err(ClientError::UnsentWork(count)) => Ok(DesktopSignOutResult::UnsentWork { count }),
            Err(err) => Err(err),
        }
    })
    .await
}

#[tauri::command]
pub async fn desktop_api_request(
    app: AppHandle,
    request: DesktopApiRequest,
) -> Result<RawHttpResponse, String> {
    let owner_token = request
        .raw
        .headers
        .iter()
        .find(|header| header.name.eq_ignore_ascii_case(OWNER_TOKEN_HEADER))
        .map(|header| header.value.clone());
    let for_refresh = app.clone();
    with_meetings(app, owner_token, move |meetings, _| {
        if let Some(expected_host) = request.host.as_deref() {
            require_active_host(expected_host, &meetings.session.host)
                .map_err(|err| ClientError::InvalidInput(err.to_string()))?;
        }
        let answer = meetings
            .sync_client()?
            .api_request(&meetings.session, &request.raw)?;
        if answer.is_success() && request.raw.path == LIBRARY_PATH {
            refresh_offline_library(for_refresh, meetings);
        }
        Ok(answer)
    })
    .await
}

/// Keeps meeting types and recent runs ready for offline use, one refresh at a time and without
/// holding up the page. A failure needs no message: the next library read tries again.
fn refresh_offline_library(app: AppHandle, meetings: &Meetings) {
    let meetings = Meetings {
        session: Arc::clone(&meetings.session),
        data_dir: meetings.data_dir.clone(),
    };
    tauri::async_runtime::spawn_blocking(move || {
        let sessions: State<'_, MeetingSessions> = app.state();
        if sessions.is_refreshing_library.swap(true, Ordering::AcqRel) {
            return;
        }
        let _ = meetings
            .sync_client()
            .and_then(|mut sync| sync.pull_library());
        sessions
            .is_refreshing_library
            .store(false, Ordering::Release);
    });
}

#[tauri::command]
pub async fn desktop_import_workspace(
    app: AppHandle,
    folder_path: String,
    owner_token: Option<String>,
    force: Option<bool>,
) -> Result<DesktopImportReport, String> {
    let force_overwrite = force.unwrap_or(false);
    with_meetings(app, owner_token, move |meetings, _| {
        let folder = Path::new(folder_path.trim());
        if folder_path.trim().is_empty() || !folder.is_dir() {
            return Err(ClientError::InvalidInput(format!(
                "workspace folder not found: {}",
                folder.display()
            )));
        }
        let options = ImportOptions {
            force: force_overwrite,
            state_path: None,
        };
        let report = meetings
            .session
            .import_workspace_with_options(folder, None, &options)?;
        Ok(DesktopImportReport {
            types_imported: report.types_imported,
            runs_imported: report.runs_imported,
            skipped_conflicts: report.skipped_conflicts,
            failures: [report.failed_types, report.failed_runs].concat(),
        })
    })
    .await
}

#[tauri::command]
pub async fn desktop_local_library(
    app: AppHandle,
    owner_token: Option<String>,
) -> Result<DesktopLocalLibrary, String> {
    with_meetings(app, owner_token, |meetings, _| {
        let store = meetings.session.open_local_store(&meetings.data_dir)?;
        Ok(DesktopLocalLibrary {
            types: store.list_meeting_types()?,
            runs: store.list_runs()?,
            latest_run_id: store.latest_run_id()?,
            pending_outbox_count: store.unsent_outbox_count()?,
        })
    })
    .await
}

#[tauri::command]
pub async fn desktop_local_run(
    app: AppHandle,
    run_id: String,
    owner_token: Option<String>,
) -> Result<Option<LocalRunSnapshot>, String> {
    with_meetings(app, owner_token, move |meetings, _| {
        meetings
            .session
            .open_local_store(&meetings.data_dir)?
            .load_run(run_id.trim())
    })
    .await
}

/// Sends waiting changes and pulls the server's latest library/run state into the local cache.
fn sync_and_refresh(
    sync: &mut SyncClient,
    run_id: Option<&str>,
) -> Result<DesktopSyncReport, ClientError> {
    let flush = sync.flush_outbox()?;
    let mut last_error = flush.last_error;
    if flush.parked > 0 && last_error.is_none() {
        last_error = Some(format!(
            "{} change(s) were refused by the server and kept on this computer.",
            flush.parked
        ));
    }
    if flush.online {
        let library = sync.pull_library().map(|_| ());
        let run = match run_id.map(str::trim).filter(|id| !id.is_empty()) {
            Some(id) => sync.pull_run(id).map(|_| ()),
            None => Ok(()),
        };
        for failure in [library, run].into_iter().filter_map(Result::err) {
            if !failure.is_network() {
                last_error.get_or_insert_with(|| format!("Refresh failed: {failure}"));
            }
        }
    }
    Ok(DesktopSyncReport {
        flushed: flush.flushed,
        remaining: flush.remaining + flush.parked,
        online: flush.online,
        last_error,
        latest_run_id: sync.current_run_id()?,
    })
}

#[tauri::command]
pub async fn desktop_sync_now(
    app: AppHandle,
    run_id: Option<String>,
    owner_token: Option<String>,
) -> Result<DesktopSyncReport, String> {
    with_meetings(app, owner_token, move |meetings, _| {
        let mut sync = meetings.sync_client()?;
        sync_and_refresh(&mut sync, run_id.as_deref())
    })
    .await
}

#[tauri::command]
pub async fn desktop_unassigned_work(
    app: AppHandle,
    owner_token: Option<String>,
) -> Result<DesktopUnassignedWork, String> {
    with_meetings(app, owner_token, |meetings, _| {
        let found = meetings.session.find_unassigned(&meetings.data_dir)?;
        Ok(DesktopUnassignedWork {
            unsent: found.iter().map(|work| work.unsent).sum(),
            can_assign: meetings.session.has_owner()?,
        })
    })
    .await
}

/// Adds the unassigned changes to the current account after the person confirmed they are theirs.
#[tauri::command]
pub async fn desktop_claim_unassigned(
    app: AppHandle,
    owner_token: Option<String>,
) -> Result<(), String> {
    with_meetings(app, owner_token, |meetings, _| {
        if !meetings.session.has_owner()? {
            return Err(ClientError::InvalidInput(
                "sign in first, so these changes have an account to go to".into(),
            ));
        }
        let mut store = meetings.session.open_local_store(&meetings.data_dir)?;
        for work in meetings.session.find_unassigned(&meetings.data_dir)? {
            store.claim_unassigned(&work.path)?;
        }
        Ok(())
    })
    .await
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};
    use std::net::TcpListener;

    use done_when_client::{LocalStore, MeetingApiClient, SyncClient};

    use super::{DesktopApiRequest, MeetingSessions, sync_and_refresh};

    const HOST: &str = "http://127.0.0.1:9";

    /// A server that answers every request with `body`.
    fn server_answering(body: &'static str) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap();
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                let mut stream = stream.unwrap();
                let _ = stream.read(&mut [0; 8192]);
                let _ = write!(
                    stream,
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                    body.len()
                );
            }
        });
        format!("http://{address}")
    }

    #[test]
    fn the_open_session_is_kept_until_the_host_or_owner_link_changes() {
        let dir = std::env::temp_dir().join(format!("dw-sessions-{}", std::process::id()));
        let sessions = MeetingSessions::default();
        let open = |host: &str, token: Option<&str>| {
            sessions
                .session(host, &dir, token)
                .unwrap_or_else(|err| panic!("open session: {err}"))
        };

        let first = open(HOST, Some("link-a"));
        assert_eq!(first.owner_token(), Some("link-a"));
        assert!(std::sync::Arc::ptr_eq(&first, &open(HOST, Some("link-a"))));
        assert!(std::sync::Arc::ptr_eq(&first, &open(HOST, None)));
        assert_eq!(open(HOST, Some("link-b")).owner_token(), Some("link-b"));
        assert_eq!(open("http://127.0.0.1:10", None).owner_token(), None);
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn sync_never_names_a_meeting_this_computer_does_not_hold() {
        let server = server_answering(
            r#"{"latestRunId":"someone-elses","serverTime":"2026-12-26T09:00:00Z"}"#,
        );
        let store = LocalStore::open_in_memory().unwrap();
        let mut sync = SyncClient::new(store, MeetingApiClient::new(server, None, None));
        let report = sync_and_refresh(&mut sync, None).unwrap();
        assert_eq!(report.last_error, None);
        assert!(report.online);
        assert_eq!(report.latest_run_id, None);
    }

    #[test]
    fn desktop_api_request_accepts_optional_host_for_host_switch_guard() {
        let with_host: DesktopApiRequest = serde_json::from_str(
            r#"{"host":"https://a.example","method":"GET","path":"/api/v1/library","headers":[]}"#,
        )
        .expect("with host");
        assert_eq!(with_host.host.as_deref(), Some("https://a.example"));
        assert_eq!(with_host.raw.path, "/api/v1/library");

        let without_host: DesktopApiRequest =
            serde_json::from_str(r#"{"method":"GET","path":"/api/v1/library","headers":[]}"#)
                .expect("without host");
        assert_eq!(without_host.host, None);
        assert_eq!(without_host.raw.path, "/api/v1/library");
    }
}
