//! What the outbox does when the server and this device disagree: nothing is lost, nothing
//! newer is overwritten, and one refused change never stops the rest.

mod support;

use std::path::PathBuf;
use std::thread;

use chrono::{DateTime, Utc};
use done_when_client::{
    AppendEventItem, ClientResult, CreateRunRequest, FinishSummary, LocalStore, MeetingApiClient,
    OutboxOpKind, RollCallData, SaveMeetingTypeRequest, SyncClient, UpsertNoteRequest,
    UpsertRollCallRequest,
};
use support::MockServer;

const OWNER: &str = "owner-token-conflicts-1";
const RUN: &str = "run-1";
const YAML: &str =
    "title: Weekly\ndurationMinutes: 30\nsections:\n  - slug: s\n    title: S\n    weight: 1\n";

fn api(server: &MockServer) -> MeetingApiClient {
    MeetingApiClient::new(server.base_url(), None, Some(OWNER.into()))
}

fn device(server: &MockServer) -> SyncClient {
    SyncClient::new(LocalStore::open_in_memory().unwrap(), api(server))
}

fn run_request() -> CreateRunRequest {
    let start: DateTime<Utc> = "2026-12-20T15:00:00Z".parse().unwrap();
    CreateRunRequest {
        id: RUN.into(),
        template_id: "weekly".into(),
        template_hash: String::new(),
        resolved_template_yaml: YAML.into(),
        started_at: start,
        duration_minutes: 30,
        initial_event_id: "ev-1".into(),
        initial_path: "s/section".into(),
        initial_timestamp: Some(start),
    }
}

/// A device with one run that has already reached the server.
fn device_with_run(server: &MockServer) -> SyncClient {
    let mut sync = device(server);
    sync.start_run(run_request()).unwrap();
    assert_eq!(sync.last_flush().unwrap().flushed, 1);
    sync
}

fn note(sync: &mut SyncClient, body: &str) {
    sync.save_note(RUN, "n1", None, "meeting", body).unwrap();
}

fn web_note(server: &MockServer, revision: i64, body: &str) {
    let req = UpsertNoteRequest {
        path: None,
        kind: "meeting".into(),
        body: body.into(),
        revision,
    };
    api(server).upsert_note(RUN, "n1", &req).unwrap();
}

fn bodies(sync: &SyncClient) -> Vec<String> {
    let mut out: Vec<String> = sync
        .store()
        .list_notes(RUN)
        .unwrap()
        .into_iter()
        .map(|n| n.body)
        .collect();
    out.sort();
    out
}

fn server_bodies(server: &MockServer) -> Vec<String> {
    let snap = api(server).get_run(RUN, None).unwrap();
    let mut out: Vec<String> = snap.notes.into_iter().map(|n| n.body).collect();
    out.sort();
    out
}

fn present(names: &[&str]) -> RollCallData {
    RollCallData {
        original: vec!["Alex".into(), "Blair".into()],
        present: names.iter().map(|n| (*n).to_owned()).collect(),
        additional: vec![],
    }
}

fn save_type(server: &MockServer, yaml: &str) {
    let req = SaveMeetingTypeRequest {
        title: "Weekly".into(),
        yaml_content: yaml.into(),
        expected_version: None,
    };
    api(server).save_meeting_type("weekly", &req).unwrap();
}

fn server_yaml(server: &MockServer) -> String {
    let resp = api(server).get_meeting_type("weekly").unwrap();
    resp.meeting_type.yaml_content
}

#[test]
fn a_lost_answer_is_a_success_on_retry() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);

    server.lose_next_answer();
    note(&mut sync, "typed once");
    assert_eq!(sync.last_flush().unwrap().remaining, 1);
    server.lose_next_answer();
    sync.save_roll_call(RUN, present(&["Alex"])).unwrap();
    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0));
    assert_eq!(server_bodies(&server), ["typed once"]);

    server.lose_next_answer();
    sync.save_meeting_type("weekly", "Weekly", YAML).unwrap();
    assert_eq!(sync.last_flush().unwrap().remaining, 1);
    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0));
}

#[test]
fn a_note_changed_elsewhere_keeps_both_texts_and_the_run_goes_on() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    note(&mut sync, "shared");

    server.set_online(false);
    for body in ["mine 1", "mine 2", "mine 3"] {
        note(&mut sync, body);
    }
    let started_at = sync.store().get_run(RUN).unwrap().unwrap().started_at;
    sync.update_bounds(RUN, started_at, 45).unwrap();
    server.set_online(true);
    web_note(&server, 2, "from the web");

    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    assert_eq!(server_bodies(&server), ["from the web", "mine 3"]);
    assert_eq!(bodies(&sync), ["from the web", "mine 3"]);
    let run = api(&server).get_run(RUN, None).unwrap().run;
    assert_eq!(run.duration_minutes, 45);
}

#[test]
fn a_note_edited_from_older_text_becomes_a_second_note() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    note(&mut sync, "shared");
    web_note(&server, 2, "from the web");
    sync.pull_run(RUN).unwrap();

    sync.save_note_local(RUN, "n1", 1, None, "meeting", "edited from revision 1")
        .unwrap();
    sync.flush_outbox().unwrap();
    let both = ["edited from revision 1", "from the web"];
    assert_eq!(server_bodies(&server), both);
    assert_eq!(bodies(&sync), both);
}

#[test]
fn a_refused_note_does_not_hold_back_the_run_or_later_text() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    let route = "/api/v1/meeting-runs/run-1/notes/n1";
    server.fail_route("PUT", route, 400, "invalid_input", "refused");
    note(&mut sync, "refused text");
    sync.save_roll_call(RUN, present(&["Alex"])).unwrap();
    let report = sync.last_flush().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 1));

    server.clear_fail_route("PUT", route);
    note(&mut sync, "better text");
    let report = sync.last_flush().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0));
    assert_eq!(server_bodies(&server), ["better text"]);
}

#[test]
fn a_roll_call_changed_elsewhere_is_replaced_only_on_request() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    server.set_online(false);
    sync.save_roll_call(RUN, present(&["Alex"])).unwrap();
    sync.save_roll_call(RUN, present(&["Alex", "Blair"]))
        .unwrap();
    server.set_online(true);
    let web = UpsertRollCallRequest {
        data: present(&["Blair"]),
        revision: 1,
    };
    api(&server).upsert_roll_call(RUN, &web).unwrap();
    let on_server = || {
        let snap = api(&server).get_run(RUN, None).unwrap();
        snap.roll_call.unwrap().data.present
    };

    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 1));
    sync.save_roll_call(RUN, present(&[])).unwrap();
    assert_eq!(on_server(), ["Blair"], "a new save must not slip past");
    assert_eq!(sync.parked_outbox_count().unwrap(), 1);

    let parked = sync.list_parked_ops().unwrap()[0].seq;
    assert_eq!(sync.retry_parked_op(parked).unwrap().parked, 0);
    assert!(on_server().is_empty());
}

#[test]
fn an_agenda_changed_elsewhere_is_never_overwritten_unseen() {
    let server = MockServer::start();
    let mut sync = device(&server);
    let version = |n: u32| YAML.replace("30", &n.to_string());
    sync.save_meeting_type("weekly", "Weekly", YAML).unwrap();

    server.set_online(false);
    sync.save_meeting_type("weekly", "Weekly", &version(31))
        .unwrap();
    sync.save_meeting_type("weekly", "Weekly", &version(32))
        .unwrap();
    server.set_online(true);
    save_type(&server, &version(99));

    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 1));
    assert!(report.last_error.unwrap().contains("version 2"));
    sync.save_meeting_type("weekly", "Weekly", &version(33))
        .unwrap();
    assert_eq!(server_yaml(&server), version(99));

    let parked = sync.list_parked_ops().unwrap();
    assert_eq!(parked.len(), 1);
    sync.discard_parked_op(parked[0].seq).unwrap();
    let local = sync.store().get_meeting_type("weekly").unwrap().unwrap();
    assert_eq!(
        local.yaml_content,
        version(99),
        "discard takes the server's"
    );

    // A chain of offline saves still goes through when nobody else changed the agenda.
    server.set_online(false);
    for n in [41, 42] {
        sync.save_meeting_type("weekly", "Weekly", &version(n))
            .unwrap();
    }
    server.set_online(true);
    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    assert_eq!(server_yaml(&server), version(42));
}

#[test]
fn a_newer_agenda_save_drops_the_refused_one_it_replaces() {
    let server = MockServer::start();
    let mut sync = device(&server);
    let route = "/api/v1/meeting-types/weekly";
    sync.save_meeting_type("weekly", "Weekly", YAML).unwrap();
    server.fail_route("PUT", route, 422, "invalid_yaml", "refused");
    sync.save_meeting_type("weekly", "Weekly", "bad").unwrap();
    assert_eq!(sync.parked_outbox_count().unwrap(), 1);
    server.clear_fail_route("PUT", route);

    let fixed = YAML.replace("30", "35");
    sync.save_meeting_type("weekly", "Weekly", &fixed).unwrap();
    let report = sync.last_flush().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    assert_eq!(server_yaml(&server), fixed);
}

#[test]
fn deleting_a_run_with_unsent_work_does_not_stop_sync() {
    let server = MockServer::start();
    let mut sync = device(&server);
    server.set_online(false);
    sync.start_run(run_request()).unwrap();
    note(&mut sync, "soon gone");
    sync.delete_run(RUN).unwrap();
    sync.save_meeting_type("weekly", "Weekly", YAML).unwrap();
    server.set_online(true);

    let report = sync.flush_outbox().unwrap();
    assert_eq!((report.remaining, report.parked), (0, 0), "{report:?}");
    assert_eq!(server_yaml(&server), YAML);
    assert!(sync.store().get_run(RUN).unwrap().is_none());
}

#[test]
fn only_done_when_itself_can_refuse_a_change() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    let route = "/api/v1/meeting-runs/run-1/notes/n1";
    // A proxy's own page: no Done When error code.
    server.fail_route("PUT", route, 403, "", "Sign in to the guest network");
    note(&mut sync, "typed on hotel wifi");
    let report = sync.last_flush().unwrap();
    assert_eq!((report.remaining, report.parked), (1, 0));
    server.clear_fail_route("PUT", route);
    assert_eq!(sync.flush_outbox().unwrap().remaining, 0);
}

#[test]
fn an_older_snapshot_never_undoes_a_newer_one() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    let old = server.freeze_run(RUN);
    let started_at = sync.store().get_run(RUN).unwrap().unwrap().started_at;
    sync.update_bounds(RUN, started_at, 50).unwrap();
    note(&mut sync, "newer");

    server.serve_frozen(old);
    let snap = sync.pull_run(RUN).unwrap();
    assert_eq!(snap.run.duration_minutes, 50);
    assert_eq!(snap.notes.len(), 1);
}

#[test]
fn completing_the_active_item_leaves_nothing_active() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    let started_at = sync.store().get_run(RUN).unwrap().unwrap().started_at;
    let event = AppendEventItem {
        id: "ev-2".into(),
        path: "s/section".into(),
        event_type: "completed".into(),
        timestamp: started_at,
    };
    sync.record_events_local(RUN, vec![event]).unwrap();
    assert_eq!(
        sync.store().get_run(RUN).unwrap().unwrap().active_path,
        None
    );
}

#[test]
fn an_unsent_run_stays_current_when_the_library_is_pulled() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    server.fail_route("POST", "/api/v1/meeting-runs", 422, "invalid_input", "no");
    let mut second = run_request();
    second.id = "run-2".into();
    second.initial_event_id = "ev-other".into();
    sync.start_run(second).unwrap();
    sync.pull_library().unwrap();
    assert_eq!(sync.current_run_id().unwrap().as_deref(), Some("run-2"));
}

struct TempDb(PathBuf);

impl TempDb {
    fn new() -> Self {
        let dir = std::env::temp_dir().join(format!("done-when-conf-{}", uuid::Uuid::new_v4()));
        Self(dir)
    }

    fn open(&self, server: &MockServer) -> SyncClient {
        let store = LocalStore::open(self.0.join("meetings.db")).unwrap();
        SyncClient::new(store, api(server))
    }
}

impl Drop for TempDb {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

#[test]
fn concurrent_writers_and_senders_share_one_database() {
    let server = MockServer::start();
    let db = TempDb::new();
    db.open(&server).start_run(run_request()).unwrap();
    server.set_online(false);
    let results: Vec<ClientResult<()>> = thread::scope(|scope| {
        let writers: Vec<_> = (0..6)
            .map(|writer| {
                let mut sync = db.open(&server);
                scope.spawn(move || {
                    (0..15).try_for_each(|n| {
                        let id = format!("n-{writer}-{n}");
                        sync.save_note_local(RUN, &id, 0, None, "meeting", &id)
                            .map(|_| ())
                    })
                })
            })
            .collect();
        writers.into_iter().map(|w| w.join().unwrap()).collect()
    });
    for result in results {
        result.unwrap();
    }

    server.set_online(true);
    server.reset_write_requests();
    let flushed: usize = thread::scope(|scope| {
        let senders: Vec<_> = (0..3)
            .map(|_| {
                let mut sync = db.open(&server);
                scope.spawn(move || sync.flush_outbox().unwrap().flushed)
            })
            .collect();
        senders.into_iter().map(|s| s.join().unwrap()).sum()
    });
    assert_eq!((flushed, server.write_requests()), (90, 90));
    let sync = db.open(&server);
    assert!(
        !sync
            .store()
            .has_unsent_op(RUN, OutboxOpKind::UpsertNote)
            .unwrap()
    );
}

#[test]
fn a_full_meeting_refuses_more_events_but_can_still_finish() {
    let server = MockServer::start();
    let mut sync = device_with_run(&server);
    let events = format!("/api/v1/meeting-runs/{RUN}/events");
    server.fail_route(
        "POST",
        &events,
        422,
        "limit_reached",
        "a meeting holds at most 10000 events",
    );
    let event = AppendEventItem {
        id: "one-too-many".into(),
        path: "a/b".into(),
        event_type: "completed".into(),
        timestamp: Utc::now(),
    };
    sync.record_events_local(RUN, vec![event]).unwrap();
    let summary = FinishSummary::default();
    sync.finish_run(RUN, None, summary).unwrap();
    let parked = sync.list_parked_ops().unwrap();
    assert_eq!(parked.len(), 1);
    let reason = parked[0].last_error.as_deref().unwrap();
    assert!(reason.contains("at most 10000 events"), "{reason}");
    let run = api(&server).get_run(RUN, None).unwrap().run;
    assert!(run.completed_at.is_some());
}
