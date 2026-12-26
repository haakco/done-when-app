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

    // First pull establishes last_pulled_seq=4; second pull uses sinceSeq=4.
    let pulled = sync.pull_run("run-offline-1").expect("initial pull");
    assert_eq!(pulled.events.len(), 4);
    let pulled2 = sync.pull_run("run-offline-1").expect("incremental pull");
    assert_eq!(pulled2.events.len(), 4);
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

#[test]
fn pull_run_uses_last_pulled_seq_and_does_not_skip_other_device_events() {
    let server = MockServer::start();
    let owner_token = "owner-token-1234567890";
    let start: DateTime<Utc> = DateTime::parse_from_rfc3339("2026-12-20T17:00:00Z")
        .expect("parse start")
        .with_timezone(&Utc);

    let api_a = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let store_a = LocalStore::open_in_memory().expect("open store A");
    let mut sync_a = SyncClient::new(store_a, api_a);

    sync_a
        .start_run(CreateRunRequest {
            id: "run-multi-dev".into(),
            template_id: "weekly".into(),
            template_hash: String::new(),
            resolved_template_yaml: SAMPLE_YAML.into(),
            started_at: start,
            duration_minutes: 30,
            initial_event_id: "ev-init".into(),
            initial_path: "updates/section".into(),
            initial_timestamp: Some(start),
        })
        .expect("start run");

    // Another device appends an event (server assigns seq=2).
    let device_b = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    device_b
        .append_events(
            "run-multi-dev",
            &done_when_client::AppendEventsRequest {
                events: vec![AppendEventItem {
                    id: "ev-other-device-1".into(),
                    path: "updates/alex".into(),
                    event_type: "activated".into(),
                    timestamp: start + Duration::seconds(30),
                }],
            },
        )
        .expect("device B append 1");

    // Device A records and flushes its own event BEFORE pulling (server assigns seq=3).
    sync_a
        .record_events(
            "run-multi-dev",
            vec![AppendEventItem {
                id: "ev-device-a-1".into(),
                path: "updates/blair".into(),
                event_type: "activated".into(),
                timestamp: start + Duration::seconds(45),
            }],
        )
        .expect("device A append 1");

    // Pulling must NOT skip seq=2 even though Device A already holds seq=3 locally.
    let pulled = sync_a.pull_run("run-multi-dev").expect("pull 1");
    let ids: Vec<&str> = pulled.events.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(ids, vec!["ev-init", "ev-other-device-1", "ev-device-a-1"]);

    // Second round: last_pulled_seq is now 3. Device B writes seq=4, Device A writes seq=5.
    device_b
        .append_events(
            "run-multi-dev",
            &done_when_client::AppendEventsRequest {
                events: vec![AppendEventItem {
                    id: "ev-other-device-2".into(),
                    path: "updates/alex".into(),
                    event_type: "completed".into(),
                    timestamp: start + Duration::seconds(60),
                }],
            },
        )
        .expect("device B append 2");
    sync_a
        .record_events(
            "run-multi-dev",
            vec![AppendEventItem {
                id: "ev-device-a-2".into(),
                path: "updates/blair".into(),
                event_type: "completed".into(),
                timestamp: start + Duration::seconds(75),
            }],
        )
        .expect("device A append 2");

    let pulled2 = sync_a.pull_run("run-multi-dev").expect("pull 2");
    let ids2: Vec<&str> = pulled2.events.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(
        ids2,
        vec![
            "ev-init",
            "ev-other-device-1",
            "ev-device-a-1",
            "ev-other-device-2",
            "ev-device-a-2",
        ]
    );
    assert!(
        server
            .get_run_queries()
            .iter()
            .any(|q| q == "run-multi-dev?sinceSeq=3"),
        "expected incremental pull from last_pulled_seq=3, got {:?}",
        server.get_run_queries()
    );
}

#[test]
fn refused_op_on_run_a_parks_while_run_b_flushes_and_retry_discard_work() {
    let server = MockServer::start();
    let owner_token = "owner-token-1234567890";
    let start: DateTime<Utc> = DateTime::parse_from_rfc3339("2026-12-20T18:00:00Z")
        .expect("parse start")
        .with_timezone(&Utc);

    let api = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let store = LocalStore::open_in_memory().expect("open store");
    let mut sync = SyncClient::new(store, api);

    // Start two runs online so both exist on server.
    for (run_id, init_id) in [("run-a", "ev-a0"), ("run-b", "ev-b0")] {
        sync.start_run(CreateRunRequest {
            id: run_id.into(),
            template_id: "weekly".into(),
            template_hash: String::new(),
            resolved_template_yaml: SAMPLE_YAML.into(),
            started_at: start,
            duration_minutes: 30,
            initial_event_id: init_id.into(),
            initial_path: "updates/section".into(),
            initial_timestamp: Some(start),
        })
        .expect("start run");
    }

    // Queue mutations offline for both run-a (2 ops) and run-b (1 op).
    server.set_online(false);
    sync.record_events(
        "run-a",
        vec![AppendEventItem {
            id: "ev-a1".into(),
            path: "updates/alex".into(),
            event_type: "activated".into(),
            timestamp: start + Duration::seconds(10),
        }],
    )
    .expect("queue run-a op 1");
    sync.save_note(
        "run-a",
        "note-a1",
        Some("updates/alex".into()),
        "item",
        "blocked behind ev-a1",
    )
    .expect("queue run-a op 2");
    sync.record_events(
        "run-b",
        vec![AppendEventItem {
            id: "ev-b1".into(),
            path: "updates/blair".into(),
            event_type: "activated".into(),
            timestamp: start + Duration::seconds(20),
        }],
    )
    .expect("queue run-b op 1");

    // Server permanently refuses run-a's event append (422), while run-b is healthy.
    server.fail_route(
        "POST",
        "/api/v1/meeting-runs/run-a/events",
        422,
        "invalid_event",
        "refused event on run-a",
    );
    server.set_online(true);

    let report = sync.flush_outbox().expect("flush outbox");
    assert!(report.online);
    assert_eq!(
        report.flushed, 1,
        "run-b op must flush despite run-a refusal"
    );
    assert_eq!(report.parked, 1, "run-a op 1 must be parked");
    assert_eq!(
        report.remaining, 1,
        "run-a op 2 must stay pending to preserve per-run FIFO"
    );

    // Confirm run-b reached the server while run-a's note did NOT jump ahead of ev-a1.
    let verifier = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let snap_b = verifier.get_run("run-b", None).expect("get run-b");
    assert!(snap_b.events.iter().any(|e| e.id == "ev-b1"));
    let snap_a = verifier.get_run("run-a", None).expect("get run-a");
    assert!(
        snap_a.notes.is_empty(),
        "run-a note must not overtake parked event"
    );

    let parked = sync.list_parked_ops().expect("list parked ops");
    assert_eq!(parked.len(), 1);
    assert_eq!(parked[0].run_id.as_deref(), Some("run-a"));
    assert!(
        parked[0]
            .last_error
            .as_deref()
            .unwrap_or("")
            .contains("refused event on run-a")
    );
    let parked_id = parked[0].seq;

    // Clear refusal and retry: both the retried op and run-a's queued note must flush in FIFO order.
    server.clear_fail_route("POST", "/api/v1/meeting-runs/run-a/events");
    let retry_report = sync.retry_parked_op(parked_id).expect("retry parked op");
    assert_eq!(retry_report.flushed, 2);
    assert_eq!(retry_report.parked, 0);
    assert_eq!(retry_report.remaining, 0);
    assert!(sync.list_parked_ops().expect("no parked ops").is_empty());

    let snap_a_after = verifier
        .get_run("run-a", None)
        .expect("get run-a after retry");
    assert!(snap_a_after.events.iter().any(|e| e.id == "ev-a1"));
    assert!(snap_a_after.notes.iter().any(|n| n.id == "note-a1"));

    // Now test discard_parked_op on a newly parked op.
    server.fail_route(
        "PUT",
        "/api/v1/meeting-runs/run-a/notes/note-bad",
        403,
        "forbidden",
        "cannot write note",
    );
    sync.save_note("run-a", "note-bad", None, "meeting", "will park")
        .expect("queue note that parks");
    let parked2 = sync.list_parked_ops().expect("list parked 2");
    assert_eq!(parked2.len(), 1);
    sync.discard_parked_op(parked2[0].seq)
        .expect("discard parked op");
    assert!(
        sync.list_parked_ops()
            .expect("empty after discard")
            .is_empty()
    );
}

#[test]
fn scoped_db_isolates_hosts_and_owners_and_sets_unix_0600_mode() {
    let base = std::env::temp_dir().join(format!("done-when-f30-{}", uuid::Uuid::new_v4()));
    let path_host_a = LocalStore::scoped_db_path(&base, "https://a.example.com", "owner:tok-1");
    let path_host_b = LocalStore::scoped_db_path(&base, "https://b.example.com", "owner:tok-1");
    let path_owner_2 = LocalStore::scoped_db_path(&base, "https://a.example.com", "owner:tok-2");

    assert_ne!(path_host_a, path_host_b);
    assert_ne!(path_host_a, path_owner_2);
    assert_ne!(path_host_b, path_owner_2);
    assert!(
        !path_host_a.to_string_lossy().contains("tok-1"),
        "raw owner key must never appear in db path"
    );

    let store_a = LocalStore::open_scoped(&base, "https://a.example.com", "owner:tok-1")
        .expect("open scoped A");
    let store_b = LocalStore::open_scoped(&base, "https://b.example.com", "owner:tok-1")
        .expect("open scoped B");

    let now = Utc::now();
    store_a
        .upsert_meeting_type(&done_when_client::MeetingType {
            id: "only-in-a".into(),
            title: "Only In A".into(),
            yaml_content: SAMPLE_YAML.into(),
            content_hash: "h1".into(),
            version: 1,
            created_at: now,
            updated_at: now,
            deleted_at: None,
        })
        .expect("insert type in A");

    assert_eq!(store_a.list_meeting_types().expect("list A").len(), 1);
    assert!(
        store_b.list_meeting_types().expect("list B").is_empty(),
        "host B must not see host A data"
    );

    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let db_mode = std::fs::metadata(&path_host_a)
            .expect("stat db")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(db_mode, 0o600, "meetings.db must be 0600, got {db_mode:o}");

        let dir_mode = std::fs::metadata(path_host_a.parent().expect("parent dir"))
            .expect("stat profile dir")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(
            dir_mode, 0o700,
            "profile dir must be 0700, got {dir_mode:o}"
        );
    }

    let _ = std::fs::remove_dir_all(&base);
}

#[test]
fn token_provider_refreshes_expired_bearer_mid_meeting() {
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};

    let server = MockServer::start();
    server.set_required_bearer(Some("fresh-bearer-token"));

    let calls = Arc::new(AtomicUsize::new(0));
    let calls_c = Arc::clone(&calls);
    let api = MeetingApiClient::new(server.base_url(), None, None).with_token_provider(move || {
        let n = calls_c.fetch_add(1, Ordering::SeqCst);
        if n == 0 {
            Ok(Some("expired-bearer-token".to_owned()))
        } else {
            Ok(Some("fresh-bearer-token".to_owned()))
        }
    });

    let view = api
        .get_library()
        .expect("request must refresh expired bearer on 401 and succeed");
    assert!(view.types.is_empty());
    assert!(calls.load(Ordering::SeqCst) >= 2);
}

#[test]
fn local_store_migrates_legacy_outbox_and_runs_schema() {
    let base = std::env::temp_dir().join(format!("done-when-mig-{}", uuid::Uuid::new_v4()));
    std::fs::create_dir_all(&base).expect("create temp dir");
    let db_path = base.join("meetings.db");

    // Seed an older SQLite database lacking `outbox_ops.status` and `local_meeting_runs.last_pulled_seq`.
    let conn = rusqlite::Connection::open(&db_path).expect("open raw sqlite");
    conn.execute_batch(
        "CREATE TABLE local_meeting_runs (
            id TEXT PRIMARY KEY,
            template_id TEXT NOT NULL,
            template_hash TEXT NOT NULL,
            resolved_template_yaml TEXT NOT NULL,
            started_at TEXT NOT NULL,
            duration_minutes INTEGER NOT NULL,
            active_path TEXT,
            completed_at TEXT,
            change_seq INTEGER NOT NULL,
            finish_summary_json TEXT,
            created_at TEXT NOT NULL,
            updated_at TEXT NOT NULL
        );
        CREATE TABLE outbox_ops (
            seq INTEGER PRIMARY KEY AUTOINCREMENT,
            run_id TEXT,
            op_kind TEXT NOT NULL,
            payload_json TEXT NOT NULL,
            created_at TEXT NOT NULL,
            attempts INTEGER NOT NULL DEFAULT 0,
            last_error TEXT
        );
        INSERT INTO local_meeting_runs
            (id, template_id, template_hash, resolved_template_yaml, started_at,
             duration_minutes, active_path, completed_at, change_seq, finish_summary_json,
             created_at, updated_at)
        VALUES
            ('legacy-run', 'weekly', 'h1', 'title: W', '2026-12-20T15:00:00.000Z',
             30, NULL, NULL, 1, NULL, '2026-12-20T15:00:00.000Z', '2026-12-20T15:00:00.000Z');
        INSERT INTO outbox_ops (run_id, op_kind, payload_json, created_at)
        VALUES ('legacy-run', 'delete_run', '{\"id\":\"legacy-run\"}', '2026-12-20T15:00:00.000Z');",
    )
    .expect("seed legacy schema");
    drop(conn);

    let store = LocalStore::open(&db_path).expect("migrate legacy db");
    assert_eq!(store.last_pulled_seq("legacy-run").expect("last_pulled"), 0);
    assert_eq!(store.pending_outbox_count().expect("pending"), 1);
    let ops = store.list_outbox_ops().expect("list pending");
    assert_eq!(ops.len(), 1);
    store
        .park_outbox_op(ops[0].seq, "permanent 400")
        .expect("park migrated op");
    assert_eq!(store.pending_outbox_count().expect("pending 0"), 0);
    assert_eq!(store.parked_outbox_count().expect("parked 1"), 1);
    assert_eq!(store.list_parked_ops().expect("list parked").len(), 1);

    let _ = std::fs::remove_dir_all(&base);
}

#[test]
fn legacy_unsent_work_waits_until_it_is_adopted() {
    let base = std::env::temp_dir().join(format!("done-when-f86-{}", uuid::Uuid::new_v4()));
    std::fs::create_dir_all(&base).expect("create temp dir");
    let legacy_path = base.join("meetings.db");

    // Seed an offline meeting type + pending outbox op in the legacy `<data_dir>/meetings.db` path.
    {
        let legacy_store = LocalStore::open(&legacy_path).expect("open legacy store");
        let api = MeetingApiClient::with_timeout(
            "http://127.0.0.1:1",
            None,
            None,
            std::time::Duration::from_millis(50),
        );
        let mut sync = SyncClient::new(legacy_store, api);
        sync.save_meeting_type("legacy-type", "Legacy Offline Type", SAMPLE_YAML)
            .expect("save offline type in legacy db");
        assert_eq!(sync.pending_outbox_count().expect("pending"), 1);
    }
    assert!(legacy_path.is_file());

    // Nobody knows whose the unsent change is, so signing in must not take it along.
    const HOST: &str = "https://app.example.com";
    let scoped_path = LocalStore::scoped_db_path(&base, HOST, "account:sub:u1");
    let mut store = LocalStore::open_scoped(&base, HOST, "account:sub:u1").expect("open scoped");
    assert!(legacy_path.is_file());
    assert_eq!(store.pending_outbox_count().expect("pending"), 0);

    let stranded = LocalStore::stranded_work(&base, HOST, "account:sub:u1").expect("stranded");
    assert_eq!(stranded.len(), 1);
    assert_eq!(
        (&stranded[0].path, stranded[0].unsent),
        (&legacy_path, 1),
        "the unsent change is kept and can be named"
    );
    assert_eq!(store.adopt(&legacy_path).expect("adopt"), 1);
    assert!(!legacy_path.exists());
    assert_eq!(store.pending_outbox_count().expect("pending"), 1);
    let types = store.list_meeting_types().expect("list adopted types");
    assert_eq!(types[0].id, "legacy-type");
    assert!(
        LocalStore::stranded_work(&base, HOST, "account:sub:u1")
            .expect("stranded")
            .is_empty()
    );
    drop(store);

    // A legacy database without unsent changes is only a cache and moves by itself.
    drop(LocalStore::open(&legacy_path).expect("open legacy store"));
    drop(LocalStore::open_scoped(&base, HOST, "account:sub:u2").expect("open scoped"));
    assert!(!legacy_path.exists());

    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let db_mode = std::fs::metadata(&scoped_path)
            .expect("stat migrated db")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(db_mode, 0o600, "migrated db must keep 0600 permissions");
    }

    let _ = std::fs::remove_dir_all(&base);
}

#[test]
fn f87_partial_sync_and_pull_never_overwrite_pending_finish_notes_or_deleted_types() {
    let server = MockServer::start();
    let owner_token = "owner-token-f87-123456";
    let start: DateTime<Utc> = DateTime::parse_from_rfc3339("2026-12-20T15:00:00Z")
        .expect("parse start")
        .with_timezone(&Utc);

    let api = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    let store = LocalStore::open_in_memory().expect("open store");
    let mut sync = SyncClient::new(store, api);

    // Seed a meeting type online first.
    sync.save_meeting_type("weekly", "Weekly Sync", SAMPLE_YAML)
        .expect("save weekly online");

    // Go offline: create a run, add a note, finish the run, and soft-delete the meeting type.
    server.set_online(false);
    sync.start_run(CreateRunRequest {
        id: "run-f87".into(),
        template_id: "weekly".into(),
        template_hash: String::new(),
        resolved_template_yaml: SAMPLE_YAML.into(),
        started_at: start,
        duration_minutes: 30,
        initial_event_id: "ev-f87-1".into(),
        initial_path: "updates/section".into(),
        initial_timestamp: Some(start),
    })
    .expect("start offline");
    sync.save_note(
        "run-f87",
        "note-f87",
        Some("updates/alex".into()),
        "item",
        "local unsent note",
    )
    .expect("save local note");
    let finished_at = start + Duration::seconds(600);
    let finish_summary = FinishSummary {
        actual_duration_seconds: 600,
        section_elapsed_seconds: BTreeMap::from([("updates".into(), 600)]),
        leaf_elapsed_seconds: BTreeMap::from([("updates/alex".into(), 600)]),
    };
    sync.finish_run("run-f87", Some(finished_at), finish_summary.clone())
        .expect("finish offline");
    sync.delete_meeting_type("weekly")
        .expect("soft-delete meeting type offline");

    // Partial sync failure: CreateRun succeeds, but note upsert (500), finish (422 parked), and delete type (500) fail!
    server.fail_route(
        "PUT",
        "/api/v1/meeting-runs/run-f87/notes/note-f87",
        500,
        "temp",
        "note fail",
    );
    server.fail_route(
        "POST",
        "/api/v1/meeting-runs/run-f87/finish",
        422,
        "invalid_finish",
        "finish refused",
    );
    server.fail_route(
        "DELETE",
        "/api/v1/meeting-types/weekly",
        500,
        "temp",
        "delete fail",
    );
    server.set_online(true);

    // Flush partially succeeds (CreateRun succeeds, note fails and stops before finish/delete).
    let report = sync.flush_outbox().expect("partial flush");
    assert_eq!(report.flushed, 1, "CreateRun flushed");

    // Local finish time & summary MUST NOT have been wiped by CreateRun's server response!
    let local_after_partial = sync
        .load_local_run("run-f87")
        .expect("load local")
        .expect("exists");
    assert_eq!(
        local_after_partial.run.completed_at,
        Some(finished_at),
        "partial sync must preserve local completed_at"
    );
    assert_eq!(
        local_after_partial.run.finish_summary,
        Some(finish_summary.clone()),
        "partial sync must preserve local finish_summary"
    );

    // Now simulate another client writing note-f87 rev 1 on the server while our note-f87 is still unsent.
    let other = MeetingApiClient::new(server.base_url(), None, Some(owner_token.into()));
    server.clear_fail_route("PUT", "/api/v1/meeting-runs/run-f87/notes/note-f87");
    other
        .upsert_note(
            "run-f87",
            "note-f87",
            &done_when_client::UpsertNoteRequest {
                path: Some("updates/alex".into()),
                kind: "item".into(),
                body: "server note rev 1".into(),
                revision: 1,
            },
        )
        .expect("other device writes note rev 1");

    // Pull server snapshot while our local note and finish are still pending!
    let pulled = sync.pull_run("run-f87").expect("pull run");
    assert_eq!(
        pulled.run.completed_at,
        Some(finished_at),
        "pull_run must not overwrite pending local completed_at"
    );
    assert_eq!(
        pulled.run.finish_summary,
        Some(finish_summary.clone()),
        "pull_run must not overwrite pending local finish_summary"
    );
    let note = pulled
        .notes
        .iter()
        .find(|n| n.id == "note-f87")
        .expect("note exists");
    assert_eq!(
        note.body, "local unsent note",
        "pull_run must not overwrite note with pending outbox entry"
    );

    // Now let note flush so FinishRun hits 422 and gets PARKED; pulling again must STILL protect parked finish!
    let report2 = sync.flush_outbox().expect("flush to park finish");
    assert_eq!(report2.parked, 1, "finish op must park");
    let pulled_parked = sync.pull_run("run-f87").expect("pull after park");
    assert_eq!(
        pulled_parked.run.completed_at,
        Some(finished_at),
        "pull_run must not overwrite parked local completed_at"
    );
    assert_eq!(
        pulled_parked.run.finish_summary,
        Some(finish_summary),
        "pull_run must not overwrite parked local finish_summary"
    );

    // Pulling meeting type while DeleteMeetingType is unsent must NOT resurrect the soft-deleted row!
    let server_mt = other
        .get_meeting_type("weekly")
        .expect("weekly still on server")
        .meeting_type;
    sync.store()
        .upsert_meeting_type_if_clean(&server_mt)
        .expect("guarded upsert");
    let local_mt = sync
        .store()
        .get_meeting_type("weekly")
        .expect("get local mt")
        .expect("row present");
    assert!(
        local_mt.deleted_at.is_some(),
        "soft-deleted meeting type with pending delete must not be resurrected"
    );
}

#[test]
fn f83_owner_token_is_not_overridden_by_bearer_session() {
    let server = MockServer::start();
    let owner_token = "owner-token-explicit-123456";
    let api = MeetingApiClient::new(
        server.base_url(),
        Some("signed-in-bearer-token".into()),
        Some(owner_token.into()),
    );
    let _ = api.get_library().expect("get library with owner token");
    let headers = server.last_auth_headers();
    let (auth, owner) = headers.last().expect("recorded request");
    assert_eq!(
        auth.as_deref(),
        None,
        "explicit owner token must NOT send Authorization Bearer"
    );
    assert_eq!(owner.as_deref(), Some(owner_token));
}
