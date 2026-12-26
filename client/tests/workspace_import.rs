mod support;

use std::fs;
use std::path::PathBuf;

use chrono_tz::UTC;
use done_when_client::import::{ImportOptions, import_workspace_with_options};
use done_when_client::{MeetingApiClient, RatingUpdate, UpdateRatingsRequest, import_workspace};
use done_when_core::{materialize_participants, parse_meeting_yaml};
use rusqlite::{Connection, params};
use support::MockServer;
use uuid::Uuid;

struct TempDir(PathBuf);

impl TempDir {
    fn new(label: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("done-when-{label}-{}", Uuid::new_v4()));
        fs::create_dir_all(&dir).expect("create temp dir");
        Self(dir)
    }

    fn path(&self) -> &std::path::Path {
        &self.0
    }
}

impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

const STANDUP_YAML: &str = r#"title: Standup (YAML Wins)
durationMinutes: 20
participants:
  - Alex
  - Blair
  - Casey
sections:
  - slug: updates
    title: Updates
    weight: 2
    todos:
      - kind: participants
        order: random
  - slug: pulse
    title: Pulse
    weight: 1
    todos:
      - slug: score
        title: Score
        kind: rating
"#;

const STANDUP_YML_LOSER: &str = r#"title: Standup (Should Lose)
durationMinutes: 15
participants:
  - Alex
sections:
  - slug: updates
    title: Updates
    weight: 1
"#;

const RETRO_YML: &str = r#"title: Retro
durationMinutes: 30
participants:
  - Alex
  - Blair
sections:
  - slug: discuss
    title: Discuss
    weight: 1
"#;

const LEGACY_SCHEMA_SQL: &str = r#"
CREATE TABLE meeting_runs (
  id TEXT PRIMARY KEY,
  template_id TEXT NOT NULL,
  template_hash TEXT NOT NULL,
  started_at TEXT NOT NULL,
  duration_minutes INTEGER NOT NULL,
  active_path TEXT,
  completed_at TEXT,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE timing_events (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES meeting_runs(id),
  path TEXT NOT NULL,
  event_type TEXT NOT NULL CHECK(event_type IN ('activated','deactivated','completed','uncompleted')),
  timestamp TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE run_notes (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES meeting_runs(id),
  path TEXT,
  kind TEXT NOT NULL CHECK(kind IN ('item','meeting','spin-off')),
  body TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE run_roll_call (
  run_id TEXT PRIMARY KEY REFERENCES meeting_runs(id),
  data TEXT NOT NULL
);
CREATE TABLE run_ratings (
  run_id TEXT NOT NULL REFERENCES meeting_runs(id),
  path TEXT NOT NULL,
  participant TEXT NOT NULL,
  score INTEGER NOT NULL CHECK(score BETWEEN 1 AND 10),
  PRIMARY KEY (run_id, path, participant)
);
CREATE TABLE template_snapshots (
  hash TEXT PRIMARY KEY,
  template_id TEXT NOT NULL,
  content TEXT NOT NULL,
  saved_at TEXT NOT NULL DEFAULT (datetime('now'))
);
"#;

#[test]
fn workspace_import_preserves_ids_prefers_yaml_and_is_idempotent() {
    let dir = TempDir::new("import");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("standup.yaml"), STANDUP_YAML).expect("write standup.yaml");
    fs::write(meetings.join("standup.yml"), STANDUP_YML_LOSER).expect("write standup.yml");
    fs::write(meetings.join("retro.yml"), RETRO_YML).expect("write retro.yml");

    let run_id = "run-legacy-2026-12-19";
    let snapshot_hash = "snap-hash-standup-01";
    let db_path = dir.path().join("meeting-hud.db");
    let conn = Connection::open(&db_path).expect("create legacy db");
    conn.execute_batch(LEGACY_SCHEMA_SQL)
        .expect("apply legacy schema");

    conn.execute(
        "INSERT INTO template_snapshots (hash, template_id, content) VALUES (?1, ?2, ?3)",
        params![snapshot_hash, "standup", STANDUP_YAML],
    )
    .expect("insert snapshot");
    conn.execute(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)",
        params![
            run_id,
            "standup",
            snapshot_hash,
            "2026-12-19T14:00:00.000Z",
            20,
            "updates/section",
            "2026-12-19T14:18:00.000Z"
        ],
    )
    .expect("insert run");

    let events = [
        (
            "le-1",
            "updates/section",
            "activated",
            "2026-12-19T14:00:00.000Z",
        ),
        (
            "le-2",
            "updates/alex",
            "activated",
            "2026-12-19T14:01:00.000Z",
        ),
        (
            "le-3",
            "updates/alex",
            "completed",
            "2026-12-19T14:05:00.000Z",
        ),
        (
            "le-4",
            "updates/blair",
            "activated",
            "2026-12-19T14:05:10.000Z",
        ),
        (
            "le-5",
            "updates/blair",
            "completed",
            "2026-12-19T14:10:00.000Z",
        ),
    ];
    for (id, path, kind, ts) in events {
        conn.execute(
            "INSERT INTO timing_events (id, run_id, path, event_type, timestamp) VALUES (?1, ?2, ?3, ?4, ?5)",
            params![id, run_id, path, kind, ts],
        )
        .expect("insert event");
    }

    conn.execute(
        "INSERT INTO run_notes (id, run_id, path, kind, body) VALUES (?1, ?2, ?3, ?4, ?5)",
        params![
            "ln-1",
            run_id,
            "updates/alex",
            "item",
            "Alex shipped parser"
        ],
    )
    .expect("insert item note");
    conn.execute(
        "INSERT INTO run_notes (id, run_id, path, kind, body) VALUES (?1, ?2, ?3, ?4, ?5)",
        params![
            "ln-2",
            run_id,
            Option::<String>::None,
            "spin-off",
            "Pair on benchmarks"
        ],
    )
    .expect("insert spin-off note");
    conn.execute(
        "INSERT INTO run_roll_call (run_id, data) VALUES (?1, ?2)",
        params![
            run_id,
            r#"{"original":["Alex","Blair","Casey"],"present":["Alex","Blair","Casey"],"additional":[]}"#
        ],
    )
    .expect("insert roll call");

    for (participant, score) in [("Alex", 9), ("Blair", 8), ("Casey", 7)] {
        conn.execute(
            "INSERT INTO run_ratings (run_id, path, participant, score) VALUES (?1, ?2, ?3, ?4)",
            params![run_id, "pulse/score", participant, score],
        )
        .expect("insert rating");
    }
    drop(conn);

    let server = MockServer::start();
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-import-123456".into()),
    );

    let report = import_workspace(dir.path(), &api, UTC).expect("first import");
    assert_eq!(report.types_imported, 2);
    assert_eq!(report.types_skipped, 0);
    assert_eq!(report.runs_imported, 1);
    assert_eq!(report.runs_skipped, 0);
    assert_eq!(report.events_imported, 5);
    assert_eq!(report.notes_imported, 2);
    assert_eq!(report.ratings_imported, 3);

    // .yaml wins over .yml for the same stem.
    let listed = api.list_meeting_types().expect("list meeting types");
    let standup = listed
        .types
        .iter()
        .find(|t| t.id == "standup")
        .expect("standup imported");
    assert_eq!(standup.title, "Standup (YAML Wins)");
    assert!(listed.types.iter().any(|t| t.id == "retro"));

    // Run ID, events, notes, roll call, ratings, finish summary, and FNV-1a order preserved.
    let snap = api.get_run(run_id, None).expect("get imported run");
    assert_eq!(snap.run.id, run_id);
    assert_eq!(snap.run.template_id, "standup");
    assert_eq!(snap.run.template_hash, snapshot_hash);
    assert!(snap.run.completed_at.is_some());
    assert!(snap.run.finish_summary.is_some());

    let event_ids: Vec<&str> = snap.events.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(event_ids, vec!["le-1", "le-2", "le-3", "le-4", "le-5"]);
    assert_eq!(snap.notes.len(), 2);
    assert!(snap.notes.iter().any(|n| n.kind == "spin-off"));
    assert_eq!(snap.ratings.len(), 3);
    let rc = snap.roll_call.expect("roll call imported");
    assert_eq!(rc.data.present, vec!["Alex", "Blair", "Casey"]);

    let expected_tpl = parse_meeting_yaml(STANDUP_YAML).expect("parse expected yaml");
    let imported_tpl =
        parse_meeting_yaml(&snap.run.resolved_template_yaml).expect("parse imported yaml");
    let expected_order: Vec<String> = materialize_participants(&expected_tpl, run_id).sections[0]
        .items
        .iter()
        .filter(|i| i.is_participant)
        .map(|i| i.slug.clone())
        .collect();
    let imported_order: Vec<String> = materialize_participants(&imported_tpl, &snap.run.id)
        .sections[0]
        .items
        .iter()
        .filter(|i| i.is_participant)
        .map(|i| i.slug.clone())
        .collect();
    assert_eq!(imported_order, expected_order);

    // Rerun must import nothing and send zero write requests.
    server.reset_write_requests();
    let rerun = import_workspace(dir.path(), &api, UTC).expect("second import");
    assert_eq!(rerun.types_imported, 0);
    assert_eq!(rerun.types_skipped, 2);
    assert_eq!(rerun.runs_imported, 0);
    assert_eq!(rerun.runs_skipped, 1);
    assert_eq!(rerun.events_imported, 0);
    assert_eq!(rerun.notes_imported, 0);
    assert_eq!(rerun.ratings_imported, 0);
    assert!(rerun.failed_types.is_empty());
    assert!(rerun.failed_runs.is_empty());
    assert_eq!(server.write_requests(), 0);
}

#[test]
fn workspace_import_reports_failures_continues_and_resumes_half_finished_runs() {
    let dir = TempDir::new("import-resumable");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("standup.yaml"), STANDUP_YAML).expect("write valid standup.yaml");
    fs::write(meetings.join("broken.yaml"), ":::not valid yaml[[[").expect("write broken.yaml");

    let db_path = dir.path().join("meeting-hud.db");
    let conn = Connection::open(&db_path).expect("create legacy db");
    conn.execute_batch(LEGACY_SCHEMA_SQL)
        .expect("apply legacy schema");

    let snap_hash = "snap-hash-resumable";
    conn.execute(
        "INSERT INTO template_snapshots (hash, template_id, content) VALUES (?1, ?2, ?3)",
        params![snap_hash, "standup", STANDUP_YAML],
    )
    .expect("insert snapshot");

    // Run 1 will fail midway (on note upsert) -> half-finished on server.
    // Run 2 is valid and should still import on pass 1!
    // Run 3 has a missing template snapshot -> reported in failed_runs without blocking Run 2.
    conn.execute(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at)
         VALUES ('run-half', 'standup', ?1, '2026-12-19T14:00:00.000Z', 20, 'updates/section', '2026-12-19T14:15:00.000Z')",
        params![snap_hash],
    )
    .expect("insert run-half");
    conn.execute(
        "INSERT INTO timing_events (id, run_id, path, event_type, timestamp)
         VALUES ('rh-ev-1', 'run-half', 'updates/section', 'activated', '2026-12-19T14:00:00.000Z')",
        [],
    )
    .expect("insert rh-ev-1");
    conn.execute(
        "INSERT INTO run_notes (id, run_id, path, kind, body)
         VALUES ('rh-note-1', 'run-half', 'updates/alex', 'item', 'Must survive resume')",
        [],
    )
    .expect("insert rh-note-1");

    conn.execute(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at)
         VALUES ('run-missing-tpl', 'missing', 'no-such-hash', '2026-12-19T15:00:00.000Z', 20, 'updates/section', NULL)",
        [],
    )
    .expect("insert run-missing-tpl");

    conn.execute(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, active_path, completed_at)
         VALUES ('run-good', 'standup', ?1, '2026-12-19T16:00:00.000Z', 20, 'updates/section', '2026-12-19T16:10:00.000Z')",
        params![snap_hash],
    )
    .expect("insert run-good");
    conn.execute(
        "INSERT INTO timing_events (id, run_id, path, event_type, timestamp)
         VALUES ('rg-ev-1', 'run-good', 'updates/section', 'activated', '2026-12-19T16:00:00.000Z')",
        [],
    )
    .expect("insert rg-ev-1");

    let server = MockServer::start();
    // Simulate failure halfway through `run-half` (after create_run succeeds, note upsert fails).
    server.fail_route(
        "PUT",
        "/api/v1/meeting-runs/run-half/notes/rh-note-1",
        500,
        "transient",
        "boom on note",
    );
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-import-123456".into()),
    );

    let pass1 = import_workspace(dir.path(), &api, UTC).expect("pass 1 completes with report");
    assert_eq!(pass1.types_imported, 1, "valid standup.yaml must import");
    assert_eq!(pass1.failed_types.len(), 1);
    assert_eq!(pass1.failed_types[0].item, "broken.yaml");

    assert_eq!(pass1.failed_runs.len(), 2);
    let failed_run_ids: Vec<&str> = pass1.failed_runs.iter().map(|f| f.item.as_str()).collect();
    assert!(failed_run_ids.contains(&"run-half"));
    assert!(failed_run_ids.contains(&"run-missing-tpl"));

    // Valid run-good was imported despite earlier failures!
    let good_snap = api.get_run("run-good", None).expect("run-good imported");
    assert!(good_snap.run.completed_at.is_some());

    // run-half exists on server but is half-finished (missing note + completed_at).
    let half_before = api.get_run("run-half", None).expect("run-half created");
    assert!(half_before.notes.is_empty());
    assert!(half_before.run.completed_at.is_none());

    // Someone rated on the server since the first pass: that rating is newer than the old file's.
    conn.execute(
        "INSERT INTO run_ratings (run_id, path, participant, score) VALUES ('run-half', 'updates/alex', 'Alex', 3)",
        [],
    )
    .expect("insert rh rating");
    let rated = RatingUpdate {
        path: "updates/alex".into(),
        participant: "Alex".into(),
        score: Some(9),
    };
    api.update_ratings(
        "run-half",
        &UpdateRatingsRequest {
            ratings: vec![rated],
        },
    )
    .expect("rate on the server");

    // Fix broken.yaml, clear transient server failure, and add missing template so re-run completes cleanly!
    fs::write(meetings.join("broken.yaml"), RETRO_YML).expect("fix broken.yaml");
    fs::write(meetings.join("missing.yaml"), RETRO_YML).expect("add missing.yaml");
    server.clear_fail_route("PUT", "/api/v1/meeting-runs/run-half/notes/rh-note-1");

    let pass2 = import_workspace(dir.path(), &api, UTC).expect("pass 2 resumes cleanly");
    assert!(pass2.failed_types.is_empty(), "{:?}", pass2.failed_types);
    assert!(pass2.failed_runs.is_empty(), "{:?}", pass2.failed_runs);
    assert_eq!(pass2.types_imported, 2);
    assert_eq!(pass2.types_skipped, 1);
    assert_eq!(pass2.notes_imported, 1);
    assert_eq!(pass2.ratings_imported, 0);

    let half_after = api.get_run("run-half", None).expect("run-half completed");
    assert_eq!(half_after.notes.len(), 1);
    assert_eq!(half_after.notes[0].body, "Must survive resume");
    assert!(half_after.run.completed_at.is_some());
    assert_eq!(half_after.ratings[0].score, 9);
    assert!(api.get_run("run-missing-tpl", None).is_ok());

    // Third pass must be a pure idempotent no-op with zero writes.
    server.reset_write_requests();
    let pass3 = import_workspace(dir.path(), &api, UTC).expect("pass 3 no-op");
    assert_eq!(pass3.types_imported, 0);
    assert_eq!(pass3.runs_imported, 0);
    assert_eq!(pass3.runs_skipped, 3);
    assert!(pass3.failed_types.is_empty());
    assert!(pass3.failed_runs.is_empty());
    assert_eq!(server.write_requests(), 0);
}

#[test]
fn f88_workspace_import_skips_newer_server_edits_unless_forced() {
    let dir = TempDir::new("import-f88");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("standup.yaml"), STANDUP_YAML).expect("write standup.yaml");

    let server = MockServer::start();
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-f88-123456".into()),
    );

    // Initial import succeeds.
    let first = import_workspace(dir.path(), &api, UTC).expect("first import");
    assert_eq!(first.types_imported, 1);

    // Someone edits `standup` on the server (v2).
    let server_updated_yaml = r#"title: Standup Edited On Server
durationMinutes: 25
sections:
  - slug: updates
    title: Server Updates
    weight: 1
"#;
    api.save_meeting_type(
        "standup",
        &done_when_client::SaveMeetingTypeRequest {
            title: "Standup Edited On Server".into(),
            yaml_content: server_updated_yaml.into(),
            expected_version: None,
        },
    )
    .expect("edit on server");

    // Re-running import WITHOUT --force must skip `standup` and preserve the server's newer edit!
    server.reset_write_requests();
    let second = import_workspace(dir.path(), &api, UTC).expect("second import");
    assert_eq!(second.types_imported, 0);
    assert_eq!(second.types_skipped, 1);
    assert_eq!(second.skipped_conflicts.len(), 1);
    assert_eq!(second.skipped_conflicts[0].item, "meeting type standup");
    assert_eq!(server.write_requests(), 0);

    let on_server = api.get_meeting_type("standup").expect("get standup");
    assert_eq!(on_server.meeting_type.title, "Standup Edited On Server");

    // Re-running import WITH force: true must overwrite the server copy.
    let forced = done_when_client::import::import_workspace_with_options(
        dir.path(),
        &api,
        UTC,
        &done_when_client::import::ImportOptions {
            force: true,
            state_path: None,
        },
    )
    .expect("forced import");
    assert_eq!(forced.types_imported, 1);
    assert!(forced.skipped_conflicts.is_empty());

    let after_force = api.get_meeting_type("standup").expect("get after force");
    assert_eq!(after_force.meeting_type.title, "Standup (YAML Wins)");
}

#[test]
fn import_sees_an_agenda_beyond_the_first_page() {
    let dir = TempDir::new("import-pages");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("zz-last.yaml"), STANDUP_YAML).expect("write agenda");

    let server = MockServer::start();
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-pages-1234".into()),
    );
    let save = |id: &str| {
        let req = done_when_client::SaveMeetingTypeRequest {
            title: "On the server".into(),
            yaml_content: RETRO_YML.into(),
            expected_version: Some(0),
        };
        api.save_meeting_type(id, &req).expect("seed agenda");
    };
    (0..200).for_each(|n| save(&format!("a-{n:03}")));
    save("zz-last");

    assert_eq!(api.list_meeting_types().expect("list").types.len(), 201);
    let report = import_workspace(dir.path(), &api, UTC).expect("import");
    assert_eq!(report.types_imported, 0);
    assert_eq!(report.skipped_conflicts.len(), 1);
}

#[test]
fn reimport_leaves_a_type_deleted_on_the_server_deleted_unless_forced() {
    let dir = TempDir::new("import-deleted-type");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("standup.yaml"), STANDUP_YAML).expect("write standup.yaml");
    let server = MockServer::start();
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-del-123456".into()),
    );
    import_workspace(dir.path(), &api, UTC).expect("first import");
    api.delete_meeting_type("standup")
        .expect("delete on server");

    server.reset_write_requests();
    let second = import_workspace(dir.path(), &api, UTC).expect("second import");
    assert_eq!(second.skipped_conflicts.len(), 1, "{second:?}");
    assert_eq!(server.write_requests(), 0);
    assert!(api.get_meeting_type("standup").is_err());
}

#[test]
fn reimport_keeps_a_rating_changed_on_the_server_unless_forced() {
    let dir = TempDir::new("import-ratings");
    let meetings = dir.path().join("meetings");
    fs::create_dir_all(&meetings).expect("create meetings dir");
    fs::write(meetings.join("standup.yaml"), STANDUP_YAML).expect("write standup.yaml");
    let conn = Connection::open(dir.path().join("meeting-hud.db")).expect("create legacy db");
    conn.execute_batch(LEGACY_SCHEMA_SQL)
        .expect("apply legacy schema");
    conn.execute_batch(
        "INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes)
         VALUES ('run-1', 'standup', 'none', '2026-12-19T14:00:00.000Z', 20);
         INSERT INTO run_ratings VALUES ('run-1', 'pulse/score', 'Alex', 4);",
    )
    .expect("seed run");

    let server = MockServer::start();
    let api = MeetingApiClient::new(
        server.base_url(),
        None,
        Some("owner-token-ratings-123456".into()),
    );
    let score = || api.get_run("run-1", None).expect("run").ratings[0].score;
    let first = import_workspace(dir.path(), &api, UTC).expect("first import");
    assert_eq!((first.runs_imported, score()), (1, 4), "{first:?}");

    api.update_ratings(
        "run-1",
        &UpdateRatingsRequest {
            ratings: vec![RatingUpdate {
                path: "pulse/score".into(),
                participant: "Alex".into(),
                score: Some(9),
            }],
        },
    )
    .expect("rate on the web");
    let second = import_workspace(dir.path(), &api, UTC).expect("second import");
    assert_eq!(second.skipped_conflicts.len(), 1, "{second:?}");
    assert_eq!(score(), 9);

    let options = ImportOptions {
        force: true,
        state_path: None,
    };
    import_workspace_with_options(dir.path(), &api, UTC, &options).expect("forced import");
    assert_eq!(score(), 4);
}
