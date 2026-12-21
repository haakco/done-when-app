mod support;

use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use done_when_client::{
    AppendEventItem, CreateRunRequest, FinishSummary, LocalStore, MeetingApiClient, RatingUpdate,
    RollCallData, SyncClient,
};
use support::MockServer;

const SAMPLE_YAML: &str = r#"title: Weekly Sync
durationMinutes: 30
participants:
  - Alex
  - Blair
sections:
  - slug: updates
    title: Updates
    weight: 2
    todos:
      - kind: participants
        order: sequential
  - slug: pulse
    title: Pulse
    weight: 1
    todos:
      - slug: morale
        title: Morale
        kind: rating
"#;

#[test]
fn offline_mutations_replay_fifo_and_flush_idempotently() {
    let server = MockServer::start();
    server.set_clock_offset_secs(120);
    let owner_token = "owner-token-1234567890";

    let api = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let store = LocalStore::open_in_memory().expect("open local store");
    let mut sync = SyncClient::new(store, api);

    let start: DateTime<Utc> = DateTime::parse_from_rfc3339("2026-12-20T15:00:00Z")
        .expect("parse start")
        .with_timezone(&Utc);

    let started = sync
        .start_run(CreateRunRequest {
            id: "run-offline-1".into(),
            template_id: "weekly".into(),
            template_hash: String::new(),
            resolved_template_yaml: SAMPLE_YAML.into(),
            started_at: start,
            duration_minutes: 30,
            initial_event_id: "ev-1".into(),
            initial_path: "updates/section".into(),
            initial_timestamp: Some(start),
        })
        .expect("start run online");
    assert_eq!(started.run.id, "run-offline-1");
    assert_eq!(sync.pending_outbox_count().expect("outbox count"), 0);
    assert_eq!(started.events[0].seq, 1);
    assert!(
        sync.api().server_time_offset_ms() > 100_000,
        "expected server clock offset to be tracked"
    );

    // Cut network and execute full meeting workflow locally.
    server.set_online(false);

    sync.record_events(
        "run-offline-1",
        vec![
            AppendEventItem {
                id: "ev-2".into(),
                path: "updates/alex".into(),
                event_type: "activated".into(),
                timestamp: start + Duration::seconds(60),
            },
            AppendEventItem {
                id: "ev-3".into(),
                path: "updates/alex".into(),
                event_type: "completed".into(),
                timestamp: start + Duration::seconds(180),
            },
        ],
    )
    .expect("record offline batch 1");

    sync.record_events(
        "run-offline-1",
        vec![AppendEventItem {
            id: "ev-4".into(),
            path: "updates/blair".into(),
            event_type: "activated".into(),
            timestamp: start + Duration::seconds(190),
        }],
    )
    .expect("record offline batch 2");

    // Multiple revisions of the same note + a spin-off note.
    let n1 = sync
        .save_note(
            "run-offline-1",
            "note-1",
            Some("updates/alex".into()),
            "item",
            "draft 1",
        )
        .expect("note rev 1");
    let n2 = sync
        .save_note(
            "run-offline-1",
            "note-1",
            Some("updates/alex".into()),
            "item",
            "draft 2",
        )
        .expect("note rev 2");
    let n3 = sync
        .save_note(
            "run-offline-1",
            "note-1",
            Some("updates/alex".into()),
            "item",
            "final note body",
        )
        .expect("note rev 3");
    assert_eq!((n1.revision, n2.revision, n3.revision), (1, 2, 3));

    sync.save_note(
        "run-offline-1",
        "spin-1",
        None,
        "spin-off",
        "Follow up on API",
    )
    .expect("spin-off note");

    // Multiple roll call revisions.
    let rc1 = sync
        .save_roll_call(
            "run-offline-1",
            RollCallData {
                original: vec!["Alex".into(), "Blair".into()],
                present: vec!["Alex".into()],
                additional: vec![],
            },
        )
        .expect("roll call rev 1");
    let rc2 = sync
        .save_roll_call(
            "run-offline-1",
            RollCallData {
                original: vec!["Alex".into(), "Blair".into()],
                present: vec!["Alex".into(), "Blair".into(), "Casey".into()],
                additional: vec!["Casey".into()],
            },
        )
        .expect("roll call rev 2");
    assert_eq!((rc1.revision, rc2.revision), (1, 2));

    // Ratings: set Alex & Blair, then clear Blair and update Alex.
    sync.save_ratings(
        "run-offline-1",
        vec![
            RatingUpdate {
                path: "pulse/morale".into(),
                participant: "Alex".into(),
                score: Some(7),
            },
            RatingUpdate {
                path: "pulse/morale".into(),
                participant: "Blair".into(),
                score: Some(6),
            },
        ],
    )
    .expect("ratings batch 1");
    sync.save_ratings(
        "run-offline-1",
        vec![
            RatingUpdate {
                path: "pulse/morale".into(),
                participant: "Alex".into(),
                score: Some(9),
            },
            RatingUpdate {
                path: "pulse/morale".into(),
                participant: "Blair".into(),
                score: None,
            },
        ],
    )
    .expect("ratings batch 2");

    let finish_summary = FinishSummary {
        actual_duration_seconds: 900,
        section_elapsed_seconds: BTreeMap::from([("updates".into(), 600), ("pulse".into(), 300)]),
        leaf_elapsed_seconds: BTreeMap::from([("updates/alex".into(), 120)]),
    };
    let finished_at = start + Duration::seconds(900);
    sync.finish_run("run-offline-1", Some(finished_at), finish_summary.clone())
        .expect("finish run offline");

    let pending = sync.pending_outbox_count().expect("pending count");
    assert!(pending > 0, "expected queued offline ops, got {pending}");

    // Restore network and flush.
    server.set_online(true);
    let report = sync.flush_outbox().expect("flush outbox");
    assert!(report.online);
    assert_eq!(report.remaining, 0);
    assert_eq!(report.flushed, pending);
    assert_eq!(report.last_error, None);

    // Verify server holds every event in order, highest note revision, roll call, ratings, and finish summary.
    let verifier = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let snap = verifier
        .get_run("run-offline-1", None)
        .expect("get synced run");

    let event_ids: Vec<&str> = snap.events.iter().map(|e| e.id.as_str()).collect();
    let event_seqs: Vec<i64> = snap.events.iter().map(|e| e.seq).collect();
    assert_eq!(event_ids, vec!["ev-1", "ev-2", "ev-3", "ev-4"]);
    assert_eq!(event_seqs, vec![1, 2, 3, 4]);

    let note = snap
        .notes
        .iter()
        .find(|n| n.id == "note-1")
        .expect("note-1 on server");
    assert_eq!(note.revision, 3);
    assert_eq!(note.body, "final note body");
    let spin = snap
        .notes
        .iter()
        .find(|n| n.id == "spin-1")
        .expect("spin-1 on server");
    assert_eq!(spin.kind, "spin-off");

    let rc = snap.roll_call.expect("roll call on server");
    assert_eq!(rc.revision, 2);
    assert_eq!(rc.data.additional, vec!["Casey".to_string()]);

    assert_eq!(snap.ratings.len(), 1);
    assert_eq!(snap.ratings[0].participant, "Alex");
    assert_eq!(snap.ratings[0].score, 9);

    assert_eq!(snap.run.completed_at, Some(finished_at));
    assert_eq!(snap.run.finish_summary, Some(finish_summary));

    // Verify local events received server-assigned seqs.
    let local = sync
        .load_local_run("run-offline-1")
        .expect("load local")
        .expect("local exists");
    let local_seqs: Vec<i64> = local.events.iter().map(|e| e.seq).collect();
    assert_eq!(local_seqs, vec![1, 2, 3, 4]);

    // Second flush must send zero write requests.
    server.reset_write_requests();
    let report2 = sync.flush_outbox().expect("second flush");
    assert_eq!(report2.flushed, 0);
    assert_eq!(report2.remaining, 0);
    assert!(report2.online);
    assert_eq!(server.write_requests(), 0);

    // Incremental pull uses sinceSeq=4.
    let pulled = sync.pull_run("run-offline-1").expect("incremental pull");
    assert_eq!(pulled.events.len(), 4);
    assert!(
        server
            .get_run_queries()
            .iter()
            .any(|q| q == "run-offline-1?sinceSeq=4")
    );
}

#[test]
fn create_run_conflict_verifies_existing_run_and_clears_outbox() {
    let server = MockServer::start();
    let owner_token = "owner-token-1234567890";
    let start: DateTime<Utc> = DateTime::parse_from_rfc3339("2026-12-20T16:00:00Z")
        .expect("parse start")
        .with_timezone(&Utc);

    let seed_api = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    seed_api
        .create_run(&CreateRunRequest {
            id: "run-dup-1".into(),
            template_id: "weekly".into(),
            template_hash: String::new(),
            resolved_template_yaml: SAMPLE_YAML.into(),
            started_at: start,
            duration_minutes: 30,
            initial_event_id: "ev-dup-1".into(),
            initial_path: "updates/section".into(),
            initial_timestamp: Some(start),
        })
        .expect("seed existing run");

    server.force_next_create_conflict(true);
    let api = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let store = LocalStore::open_in_memory().expect("open store");
    let mut sync = SyncClient::new(store, api);

    sync.start_run(CreateRunRequest {
        id: "run-dup-1".into(),
        template_id: "weekly".into(),
        template_hash: String::new(),
        resolved_template_yaml: SAMPLE_YAML.into(),
        started_at: start,
        duration_minutes: 30,
        initial_event_id: "ev-dup-1".into(),
        initial_path: "updates/section".into(),
        initial_timestamp: Some(start),
    })
    .expect("start_run reconciles conflict");

    assert_eq!(sync.pending_outbox_count().expect("outbox empty"), 0);
    let local = sync
        .load_local_run("run-dup-1")
        .expect("load local")
        .expect("local run present");
    assert_eq!(local.events[0].seq, 1);
}
