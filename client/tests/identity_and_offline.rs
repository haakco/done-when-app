//! Which account work belongs to, and what happens to it while the server is out of reach.

mod support;

use std::io::Write;
use std::net::TcpStream;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use chrono::{DateTime, Utc};
use custd_sdk::{MemoryTokenStore, StoredTokens, TokenStore};
use done_when_client::{
    ClientError, ClientSession, CreateRunRequest, LocalStore, MeetingApiClient, RawHttpHeader,
    RawHttpRequest, RawHttpResponse, RollCallData, SESSION_IDENTITIES_FILE, SyncClient, UnsentWork,
};
use support::{MockServer, NATIVE_CLIENT_ID};

/// JWTs whose only claim is the subject: `alice` and `bob`.
const ALICE: &str = "e30.eyJzdWIiOiJhbGljZSJ9.s";
const BOB: &str = "e30.eyJzdWIiOiJib2IifQ.s";
const OWNER_LINK: &str = "owner-link-token-123456";
const YAML: &str =
    "title: Weekly\ndurationMinutes: 30\nsections:\n  - slug: a\n    title: A\n    weight: 1\n";

struct Computer {
    dir: PathBuf,
    keyring: Arc<MemoryTokenStore>,
    server: MockServer,
}

impl Computer {
    fn new() -> Self {
        let dir = std::env::temp_dir().join(format!("done-when-id-{}", uuid::Uuid::new_v4()));
        std::fs::create_dir_all(&dir).expect("create data dir");
        let server = MockServer::start();
        server.offer_sign_in();
        Self {
            dir,
            keyring: Arc::default(),
            server,
        }
    }

    fn save_sign_in(&self, token: &str, expires_at_unix: u64) {
        let tokens = StoredTokens {
            access_token: token.to_owned(),
            refresh_token: Some("refresh".to_owned()),
            expires_at_unix,
        };
        self.keyring
            .save(NATIVE_CLIENT_ID, &tokens)
            .expect("save sign-in");
    }

    fn sign_in_as(&self, token: &str) {
        self.save_sign_in(token, u64::MAX / 2);
    }

    fn session(&self) -> ClientSession {
        let keyring: Arc<dyn TokenStore> = self.keyring.clone();
        ClientSession::with_token_store(self.server.base_url(), keyring)
            .with_identity_file(self.dir.join(SESSION_IDENTITIES_FILE))
    }

    fn sync(&self, session: &Arc<ClientSession>) -> SyncClient {
        let store = session.open_local_store(&self.dir).expect("open store");
        SyncClient::new(store, MeetingApiClient::from_session_lazy(session.clone()))
    }
}

impl Drop for Computer {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

fn new_run(id: &str) -> CreateRunRequest {
    let start: DateTime<Utc> = "2026-12-20T15:00:00Z".parse().expect("start");
    CreateRunRequest {
        id: id.to_owned(),
        template_id: "weekly".to_owned(),
        template_hash: String::new(),
        resolved_template_yaml: YAML.to_owned(),
        started_at: start,
        duration_minutes: 30,
        initial_event_id: format!("{id}-ev"),
        initial_path: "a/section".to_owned(),
        initial_timestamp: Some(start),
    }
}

fn request(method: &str, path: &str, body: Option<serde_json::Value>) -> RawHttpRequest {
    RawHttpRequest {
        method: method.to_owned(),
        path: path.to_owned(),
        body: body.map(|b| b.to_string()),
        headers: vec![RawHttpHeader {
            name: "X-DoneWhen-Owner-Token".to_owned(),
            value: OWNER_LINK.to_owned(),
        }],
    }
}

fn seed_offline_run(path: &Path, run_id: &str) {
    let store = LocalStore::open(path).expect("open seed store");
    let nowhere = MeetingApiClient::new("http://127.0.0.1:9", None, Some(OWNER_LINK.into()));
    SyncClient::new(store, nowhere)
        .start_run(new_run(run_id))
        .expect("start offline");
}

#[test]
fn a_failed_refresh_is_an_error_and_never_falls_back_to_the_owner_link() {
    let computer = Computer::new();
    computer.save_sign_in(ALICE, 1);
    let session = Arc::new(computer.session());

    assert!(session.access_token().is_err());
    assert!(session.items_client().is_err());
    assert!(
        session
            .raw_request(&request("GET", "/api/v1/library", None))
            .is_err()
    );
    assert!(
        MeetingApiClient::from_session_lazy(session)
            .get_library()
            .is_err()
    );
    assert!(
        computer.server.last_auth_headers().is_empty(),
        "nothing may be sent under another identity"
    );
}

#[test]
fn a_signed_in_request_is_never_sent_as_the_owner_link() {
    let computer = Computer::new();
    computer.sign_in_as(ALICE);
    computer
        .session()
        .raw_request(&request("GET", "/api/v1/library", None))
        .expect("library");
    assert_eq!(
        computer.server.last_auth_headers(),
        [(Some(format!("Bearer {ALICE}")), None)]
    );
}

#[test]
fn an_open_client_refuses_an_account_switched_underneath_it() {
    let computer = Computer::new();
    computer.sign_in_as(ALICE);
    let session = Arc::new(computer.session());
    let mut sync = computer.sync(&session);
    computer.server.set_online(false);
    sync.start_run(new_run("run-a")).expect("start offline");

    computer.server.set_online(true);
    computer.sign_in_as(BOB);
    assert!(matches!(
        session.access_token(),
        Err(ClientError::AccountChanged)
    ));
    assert!(!matches!(sync.flush_outbox(), Ok(report) if report.flushed > 0));
    assert_eq!(computer.server.write_requests(), 0);
    assert_eq!(sync.pending_outbox_count().expect("pending"), 1);
}

#[test]
fn sign_out_checks_the_account_even_when_an_owner_link_is_set() {
    let computer = Computer::new();
    computer.sign_in_as(ALICE);
    let session = Arc::new(computer.session());
    let mut sync = computer.sync(&session);
    computer.server.set_online(false);
    sync.start_run(new_run("run-a")).expect("start offline");
    drop(sync);

    let with_link = computer.session().with_owner_token(OWNER_LINK);
    assert!(matches!(
        with_link.sign_out(&computer.dir, UnsentWork::Keep),
        Err(ClientError::UnsentWork(1))
    ));
    assert!(
        computer
            .keyring
            .load(NATIVE_CLIENT_ID)
            .expect("load")
            .is_some()
    );

    let discarded = with_link
        .sign_out(&computer.dir, UnsentWork::Discard)
        .expect("forced sign-out works offline");
    assert_eq!(discarded, 1);
    assert!(
        computer
            .keyring
            .load(NATIVE_CLIENT_ID)
            .expect("load")
            .is_none()
    );
    assert_eq!(computer.session().account().expect("account"), None);
}

#[test]
fn sign_out_does_not_claim_success_for_a_host_it_never_reached() {
    let computer = Computer::new();
    computer.sign_in_as(ALICE);
    computer.server.set_online(false);
    assert!(
        computer
            .session()
            .sign_out(&computer.dir, UnsentWork::Keep)
            .is_err()
    );
    assert!(
        computer
            .keyring
            .load(NATIVE_CLIENT_ID)
            .expect("load")
            .is_some()
    );
}

#[test]
fn sign_in_asks_for_the_email_scope() {
    let computer = Computer::new();
    let mut asked = String::new();
    let refused = computer.session().sign_in(|url| {
        asked = url.to_owned();
        let query: Vec<(&str, &str)> = url
            .split_once('?')
            .map(|(_, q)| q.split('&').filter_map(|p| p.split_once('=')).collect())
            .unwrap_or_default();
        let value = |key| {
            query
                .iter()
                .find(|(k, _)| *k == key)
                .map(|(_, v)| (*v).to_owned())
                .expect("query value")
        };
        let state = value("state");
        let port: u16 = value("redirect_uri")
            .trim_start_matches("http%3A%2F%2Flocalhost%3A")
            .trim_end_matches("%2Fcallback")
            .parse()
            .expect("callback port");
        std::thread::spawn(move || {
            let mut browser = TcpStream::connect(("127.0.0.1", port)).expect("callback");
            write!(
                browser,
                "GET /callback?state={state}&error=access_denied HTTP/1.1\r\n\r\n"
            )
            .expect("send refusal");
            std::io::copy(&mut browser, &mut std::io::sink()).expect("read answer");
        });
    });
    assert!(refused.is_err());
    assert!(
        asked.contains("scope=openid+profile+email+offline_access"),
        "authorize request must name every scope"
    );
}

#[test]
fn unowned_work_waits_for_a_person_and_is_claimed_once() {
    let computer = Computer::new();
    let oldest = computer.dir.join("meetings.db");
    let anonymous =
        LocalStore::scoped_db_path(&computer.dir, computer.server.base_url(), "anonymous");
    seed_offline_run(&oldest, "run-oldest");
    std::fs::create_dir_all(anonymous.parent().expect("parent")).expect("profile dir");
    seed_offline_run(&anonymous, "run-anonymous");

    computer.sign_in_as(ALICE);
    let session = Arc::new(computer.session());
    let mut store = session.open_local_store(&computer.dir).expect("open");
    assert_eq!(store.pending_outbox_count().expect("pending"), 0);
    let found = session.find_unassigned(&computer.dir).expect("find");
    assert_eq!(found.iter().map(|work| work.unsent).sum::<usize>(), 2);

    for work in &found {
        // The state a crash leaves after copying the data and before removing the file.
        rusqlite::Connection::open(&work.path)
            .and_then(|conn| {
                conn.execute_batch(
                    "CREATE TABLE claim_token (token TEXT NOT NULL);
                     INSERT INTO claim_token VALUES (hex(randomblob(16)));",
                )
            })
            .expect("mark as being claimed");
        let copy = work.path.with_extension("copy");
        std::fs::copy(&work.path, &copy).expect("copy");
        store.claim_unassigned(&work.path).expect("claim");
        std::fs::rename(&copy, &work.path).expect("restore");
        store.claim_unassigned(&work.path).expect("claim again");
        assert!(!work.path.exists());
    }
    let pending = store.pending_outbox_count().expect("pending");
    assert_eq!(pending, 2);
    assert!(store.get_run("run-oldest").expect("run").is_some());
    assert!(store.get_run("run-anonymous").expect("run").is_some());
}

#[test]
fn an_owner_link_picks_up_its_own_file_from_the_earlier_layout() {
    let computer = Computer::new();
    let earlier = LocalStore::scoped_db_path(
        &computer.dir,
        computer.server.base_url(),
        &format!("owner:{OWNER_LINK}"),
    );
    std::fs::create_dir_all(earlier.parent().expect("parent")).expect("profile dir");
    seed_offline_run(&earlier, "run-link");

    let session = computer.session().with_owner_token(OWNER_LINK);
    let store = session.open_local_store(&computer.dir).expect("open");
    assert_eq!(store.pending_outbox_count().expect("pending"), 1);
    assert!(!earlier.exists());
}

#[test]
fn notes_written_on_both_sides_are_merged_and_a_lost_reply_changes_nothing() {
    let computer = Computer::new();
    let server = &computer.server;
    let session = Arc::new(computer.session().with_owner_token(OWNER_LINK));
    let mut here = computer.sync(&session);
    here.start_run(new_run("run-1")).expect("start");
    here.save_note("run-1", "n1", None, "meeting", "one\ntwo\nthree")
        .expect("first save");
    let elsewhere = MeetingApiClient::new(server.base_url(), None, Some(OWNER_LINK.into()));

    server.set_online(false);
    here.save_note("run-1", "n1", None, "meeting", "one here\ntwo\nthree")
        .expect("offline save");
    server.set_online(true);
    let mut other = SyncClient::new(LocalStore::open_in_memory().expect("store"), elsewhere);
    other.pull_run("run-1").expect("pull");
    other
        .save_note("run-1", "n1", None, "meeting", "one\ntwo\nthree there")
        .expect("other side saves");

    let report = here.flush_outbox().expect("flush");
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    let merged = server.note("run-1", "n1").expect("note");
    assert_eq!(merged.body, "one here\ntwo\nthree there");
    assert_eq!(merged.revision, 3);

    server.lose_next_reply();
    here.save_note("run-1", "n1", None, "meeting", "final")
        .expect("save with lost reply");
    let report = here.flush_outbox().expect("flush again");
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    let last = server.note("run-1", "n1").expect("note");
    assert_eq!((last.body.as_str(), last.revision), ("final", 4));
    let local = here.store().get_note("n1").expect("local").expect("note");
    assert_eq!(local.revision, 4);
}

#[test]
fn a_roll_call_changed_on_both_sides_keeps_both_changes() {
    let attendance = |present: &[&str]| {
        let names = |list: &[&str]| list.iter().map(|name| (*name).to_owned()).collect();
        RollCallData {
            original: names(&["Alex", "Blair", "Casey"]),
            present: names(present),
            additional: Vec::new(),
        }
    };
    let computer = Computer::new();
    let server = &computer.server;
    let session = Arc::new(computer.session().with_owner_token(OWNER_LINK));
    let mut here = computer.sync(&session);
    here.start_run(new_run("run-1")).expect("start");
    here.save_roll_call("run-1", attendance(&["Alex", "Blair", "Casey"]))
        .expect("first save");

    server.set_online(false);
    here.save_roll_call("run-1", attendance(&["Blair", "Casey"]))
        .expect("offline save");
    server.set_online(true);
    let elsewhere = MeetingApiClient::new(server.base_url(), None, Some(OWNER_LINK.into()));
    let mut other = SyncClient::new(LocalStore::open_in_memory().expect("store"), elsewhere);
    other.pull_run("run-1").expect("pull");
    other
        .save_roll_call("run-1", attendance(&["Alex", "Blair"]))
        .expect("other side saves");

    let report = here.flush_outbox().expect("flush");
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    other.pull_run("run-1").expect("pull merged");
    for store in [here.store(), other.store()] {
        let merged = store
            .get_roll_call("run-1")
            .expect("read")
            .expect("roll call");
        assert_eq!((merged.data, merged.revision), (attendance(&["Blair"]), 3));
    }
}

#[test]
fn a_run_started_and_deleted_offline_leaves_nothing_to_send() {
    let computer = Computer::new();
    let session = Arc::new(computer.session().with_owner_token(OWNER_LINK));
    let mut sync = computer.sync(&session);
    computer.server.set_online(false);
    sync.start_run(new_run("run-1")).expect("start");
    sync.delete_run("run-1").expect("delete");
    computer.server.set_online(true);
    let report = sync.flush_outbox().expect("flush");
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
}

#[test]
fn a_busy_database_waits_instead_of_losing_the_note() {
    let computer = Computer::new();
    let path = computer.dir.join("busy.db");
    seed_offline_run(&path, "run-1");
    let api = MeetingApiClient::new("http://127.0.0.1:9", None, Some(OWNER_LINK.into()));
    let mut sync = SyncClient::new(LocalStore::open(&path).expect("open"), api);
    let blocker = rusqlite::Connection::open(&path).expect("second connection");
    blocker
        .execute_batch("BEGIN IMMEDIATE")
        .expect("hold the write lock");
    let release = std::thread::spawn(move || {
        std::thread::sleep(std::time::Duration::from_millis(400));
        blocker.execute_batch("COMMIT").expect("release");
    });
    let saved = sync.save_note_local("run-1", "n1", None, "meeting", "kept");
    release.join().expect("join");
    assert_eq!(saved.expect("save waits").body, "kept");
}

#[test]
fn a_sync_keeps_types_and_recent_runs_for_offline_use() {
    let computer = Computer::new();
    let session = Arc::new(computer.session().with_owner_token(OWNER_LINK));
    let api = MeetingApiClient::from_session_lazy(session.clone());
    let req = done_when_client::SaveMeetingTypeRequest {
        title: "Weekly".into(),
        yaml_content: YAML.into(),
        expected_version: None,
    };
    api.save_meeting_type("weekly", &req).expect("type");
    api.create_run(&new_run("run-1")).expect("run");

    computer.sync(&session).pull_library().expect("pull");
    computer.server.set_online(false);
    let store = session.open_local_store(&computer.dir).expect("open");
    let weekly = store.get_meeting_type("weekly").expect("type");
    assert_eq!(weekly.expect("cached type").yaml_content, YAML);
    let run = store.load_run("run-1").expect("run").expect("cached run");
    assert_eq!(run.events.len(), 1);
}

fn body(answer: &RawHttpResponse) -> serde_json::Value {
    serde_json::from_str(&answer.body).expect("json body")
}

#[test]
fn page_writes_made_offline_reach_the_server_on_sync() {
    let computer = Computer::new();
    let session = Arc::new(computer.session().with_owner_token(OWNER_LINK));
    let mut sync = computer.sync(&session);
    let run_path = "/api/v1/meeting-runs/run-1";
    let note_path = format!("{run_path}/notes/n1");
    let create = serde_json::to_value(new_run("run-1")).expect("encode");
    let created = sync
        .api_request(
            &session,
            &request("POST", "/api/v1/meeting-runs", Some(create)),
        )
        .expect("create online");
    assert_eq!(created.status, 201);

    computer.server.set_online(false);
    let note = |text: &str, base: i64| serde_json::json!({"kind": "meeting", "body": text, "baseRevision": base});
    let saved = sync
        .api_request(
            &session,
            &request("PUT", &note_path, Some(note("offline", 0))),
        )
        .expect("saved here");
    assert_eq!(saved.status, 200);
    assert_eq!(body(&saved)["note"]["body"], "offline");
    assert_eq!(sync.pending_outbox_count().expect("pending"), 1);

    computer.server.set_online(true);
    assert_eq!(sync.flush_outbox().expect("flush").flushed, 1);
    let stored = computer.server.note("run-1", "n1").expect("on server");
    assert_eq!(stored.body, "offline");
    let read = sync
        .api_request(&session, &request("GET", run_path, None))
        .expect("read back");
    assert_eq!(body(&read)["notes"][0]["revision"], 1);
}
