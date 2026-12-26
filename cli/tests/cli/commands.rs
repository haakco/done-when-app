use serde_json::Value;

use crate::support::{FakeApi, USER_TOKEN, run, run_with_store, signed_in_store, temp_config_dir};

const NEVER: i64 = 4_102_444_800;

#[test]
fn counter_journey_keeps_the_owner_link_private() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();

    let new = [
        "new", "counter", "--name", "Pages", "--target", "100", "--unit", "pages", "--start", "3",
    ];
    let (code, out, err) = run(base, &dir, &[&new[..], &["--json"]].concat(), "");
    assert_eq!(code, 0, "{err}");
    let created: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(created["shareUrl"], format!("{base}/c/shr-0"));
    assert_eq!(created["startMeasurementAdded"], true);
    assert!(!out.contains("own-0"));
    let create = &api.requests()[1];
    let sent: Value = serde_json::from_str(&create.body).unwrap();
    assert_eq!(sent["measurementProject"]["startValue"], 3.0);
    assert!(sent["measurementProject"]["startedAt"].is_string());
    assert_eq!(create.header("x-custd-site-key"), None);

    let store = std::fs::read_to_string(dir.join("store.json")).unwrap();
    assert!(store.contains("own-0"));
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mode = std::fs::metadata(dir.join("store.json"))
            .unwrap()
            .permissions()
            .mode();
        assert_eq!(mode & 0o777, 0o600);
    }

    let (_, sparse, _) = run(base, &dir, &["add", "Pages", "20"], "");
    assert!(!sparse.contains("chance by the deadline"), "{sparse}");
    let (code, out, err) = run(base, &dir, &["add", "Pages", "40"], "");
    assert_eq!(code, 0, "{err}");
    assert!(out.contains("Added 1 measurement"), "{out}");
    assert!(out.contains("75% chance by the deadline"), "{out}");
    assert!(out.contains("median 2026-12-02"), "{out}");
    let (code, _, err) = run(base, &dir, &["add", "Pages", "55"], "");
    assert_eq!(code, 0, "{err}");
    let request = api
        .requests()
        .into_iter()
        .rfind(|request| request.method == "POST" && request.target == "/api/v1/app/forecast/runs")
        .unwrap();
    let settings: Value = serde_json::from_str(&request.body).unwrap();
    assert_eq!(settings["method"], "bayesian_linear_regression");
    assert_eq!(settings["forecastFrom"], "2026-11-15T00:00:00Z");
    let (_, out, _) = run(base, &dir, &["show", "Pages"], "");
    assert!(out.contains("Target: 100 pages"), "{out}");

    let (code, out, _) = run(
        base,
        &dir,
        &["show", &format!("{base}/c/shr-0"), "--json"],
        "",
    );
    assert_eq!(code, 0);
    let shown: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(shown["access"], "share");
    assert_eq!(shown["forecast"]["deadlineProbability"], 0.95);

    let (_, out, _) = run(base, &dir, &["list", "--json"], "");
    let listed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(listed["items"][0]["name"], "Pages");
    assert_eq!(listed["items"][0]["access"], "owner");
    assert!(!out.contains("own-0"));

    let (_, out, _) = run(base, &dir, &["share", "Pages"], "");
    assert!(out.contains("/c/shr-0") && !out.contains("own-0"), "{out}");
    let (_, out, _) = run(base, &dir, &["share", "Pages", "--owner"], "");
    assert!(out.contains(&format!("{base}/edit/c/own-0")), "{out}");
}

#[test]
fn a_share_link_cannot_write() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();
    run(
        base,
        &dir,
        &["new", "counter", "--name", "Laps", "--target", "100"],
        "",
    );

    let share = format!("{base}/c/shr-0");
    let (code, _, err) = run(base, &dir, &["add", &share, "4"], "");
    assert_eq!(code, 1);
    assert!(err.contains("read-only share link"), "{err}");
    let (code, _, _) = run(base, &dir, &["complete", "shr-0"], "");
    assert_eq!(code, 1);
    let viewer = temp_config_dir();
    let (code, _, err) = run(base, &viewer, &["share", &share, "--owner"], "");
    assert_eq!((code, err.contains("read-only")), (1, true));
    let (code, _, err) = run(base, &viewer, &["add", &share, "5"], "");
    assert_eq!((code, err.contains("read-only")), (1, true), "{err}");
    assert_eq!(api.count("POST", "/api/v1/app/item/measurements"), 0);
    assert_eq!(api.count("POST", "/api/v1/app/item/complete"), 0);
}

#[test]
fn csv_import_estimate_and_dashboard() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();
    run(
        base,
        &dir,
        &["new", "counter", "--name", "Km", "--target", "100"],
        "",
    );

    let csv = dir.join("km.csv");
    std::fs::write(
        &csv,
        "timestamp,value\n2026-11-01T00:00:00Z,1\n2026-11-02,4\n",
    )
    .unwrap();
    let (code, out, err) = run(
        base,
        &dir,
        &["add", "Km", "--csv", csv.to_str().unwrap(), "--json"],
        "",
    );
    assert_eq!(code, 0, "{err}");
    assert_eq!(serde_json::from_str::<Value>(&out).unwrap()["accepted"], 2);
    let requests = api.requests();
    let measurements = requests
        .iter()
        .rev()
        .find(|r| r.target.ends_with("/measurements"))
        .unwrap();
    let sent: Value = serde_json::from_str(&measurements.body).unwrap();
    assert_eq!(sent["rows"][1]["observedAt"], "2026-11-02T00:00:00Z");
    assert_eq!(sent["rows"][1]["seriesUuid"], "series-1");

    let (code, out, err) = run(
        base,
        &dir,
        &[
            "estimate",
            "-",
            "--low",
            "2026-12-01",
            "--high",
            "2026-12-20",
            "--at",
            "2026-11-01",
            "--json",
        ],
        &format!("{base}/edit/p#own-0\n"),
    );
    assert_eq!(code, 0, "{err}");
    assert!(!out.contains("own-0"));
    let estimate: Value = serde_json::from_str(&out).unwrap();
    let (code, out, err) = run(
        base,
        &dir,
        &["remember", "--json"],
        &format!("{base}/edit/p#own-0\n"),
    );
    assert_eq!(code, 0, "{err}");
    assert!(!out.contains("own-0"));
    assert_eq!(estimate["lowDate"], "2026-12-01T00:00:00Z");
    assert_eq!(estimate["estimatedAt"], "2026-11-01T00:00:00Z");

    let (code, _, err) = run(base, &dir, &["dashboard", "create", "--name", "Board"], "");
    assert_eq!(code, 0, "{err}");
    let (code, out, _) = run(
        base,
        &dir,
        &["dashboard", "add", "Board", "Km", "--json"],
        "",
    );
    assert_eq!(code, 0);
    let entry: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(entry["itemUuid"], "item-0");
    let added = api
        .requests()
        .into_iter()
        .find(|r| r.target.ends_with("/entries"))
        .unwrap();
    assert_eq!(added.body, r#"{"token":"shr-0"}"#);
    let (code, _, _) = run(base, &dir, &["dashboard", "remove", "Board", "item-0"], "");
    assert_eq!(code, 0);
    let (_, out, _) = run(base, &dir, &["show", "Board", "--json"], "");
    assert_eq!(
        serde_json::from_str::<Value>(&out).unwrap()["entries"],
        Value::Array(vec![])
    );
}

#[test]
fn login_uses_native_sign_in_and_keeps_tokens_out_of_store_json() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let token_store = signed_in_store(NEVER as u64);
    // An HTTP issuer is refused by NativeSignIn at the trust boundary before any token exchange.
    let (code, _, err) = run_with_store(&api.base_url, &dir, token_store.clone(), &["login"], "");
    assert_eq!(code, 1);
    assert!(err.contains("HTTPS"), "{err}");
    // Stored credentials live in the SDK TokenStore, never in store.json, and authorize commands.
    assert!(
        !dir.join("store.json").exists(),
        "tokens must stay in the credential store, never in store.json"
    );
    let (code, out, err) =
        run_with_store(&api.base_url, &dir, token_store, &["list", "--json"], "");
    assert_eq!(code, 0, "{err}");
    assert_eq!(
        serde_json::from_str::<Value>(&out).unwrap()["signedIn"],
        true
    );
}

#[test]
fn a_failed_forecast_says_the_measurement_was_stored() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    run(
        &api.base_url,
        &dir,
        &["new", "counter", "--name", "Flaky", "--target", "10"],
        "",
    );
    run(&api.base_url, &dir, &["add", "Flaky", "1"], "");
    run(&api.base_url, &dir, &["add", "Flaky", "2"], "");
    let (code, out, err) = run(&api.base_url, &dir, &["add", "Flaky", "3", "--json"], "");
    let report: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(report["accepted"], 1);
    assert!(report["forecastError"].is_string());
    assert_eq!(code, 1);
    assert!(
        err.contains("1 measurement(s) were stored")
            && err.contains("do not add accepted measurements again"),
        "{err}"
    );
}

#[test]
fn a_signed_in_user_lists_claims_and_reaches_their_items() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();
    let (code, _, err) = run(base, &dir, &["claim", "own-0"], "");
    assert_eq!((code, err.contains("sign in first")), (1, true), "{err}");

    api.add_project("Launch", Some(USER_TOKEN));
    let store = signed_in_store(NEVER as u64);
    run_with_store(
        base,
        &dir,
        store.clone(),
        &["new", "counter", "--name", "Pages", "--target", "100"],
        "",
    );
    let create = api
        .requests()
        .into_iter()
        .find(|r| r.method == "POST" && r.target == "/api/v1/app/items")
        .unwrap();
    assert_eq!(create.header("x-custd-user-token"), Some(USER_TOKEN));

    let (code, out, err) = run_with_store(base, &dir, store.clone(), &["list", "--json"], "");
    assert_eq!(code, 0, "{err}");
    let listed: Value = serde_json::from_str(&out).unwrap();
    let items = listed["items"].as_array().unwrap();
    assert_eq!(items.len(), 2, "{out}");
    assert_eq!(
        (&items[0]["name"], &items[0]["mine"], &items[0]["savedHere"]),
        (
            &Value::from("Pages"),
            &Value::from(true),
            &Value::from(true)
        )
    );
    assert_eq!(
        (&items[1]["name"], &items[1]["kind"], &items[1]["savedHere"]),
        (&Value::from("Launch"), &Value::Null, &Value::from(false))
    );

    let (code, out, err) =
        run_with_store(base, &dir, store.clone(), &["show", "Launch", "--json"], "");
    assert_eq!(code, 0, "{err}");
    let shown: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(
        (&shown["kind"], &shown["access"]),
        (&"project".into(), &"owner".into())
    );
    let read = api
        .requests()
        .into_iter()
        .rfind(|r| r.target.starts_with("/api/v1/app/item?"))
        .unwrap();
    assert_eq!(
        (read.target.as_str(), read.header("authorization")),
        ("/api/v1/app/item?item=item-0", None)
    );

    api.add_project("Shared", None);
    let (code, out, err) = run_with_store(
        base,
        &dir,
        store.clone(),
        &["claim", &format!("{base}/edit/c/own-2"), "--json"],
        "",
    );
    assert_eq!(code, 0, "{err}");
    let claimed: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(
        (&claimed["kind"], &claimed["ownership"]),
        (&"project".into(), &"yours".into()),
        "the series code wins over the /c/ path"
    );
    let (_, out, _) = run_with_store(base, &dir, store.clone(), &["list", "--json"], "");
    assert!(
        out.contains("\"Shared\"") && !out.contains("own-2"),
        "{out}"
    );

    api.add_project("Taken", Some("someone-else"));
    let (code, _, err) = run_with_store(base, &dir, store, &["claim", "own-3"], "");
    assert_eq!((code, err.contains("someone else")), (1, true), "{err}");
}

#[test]
fn an_expired_session_is_not_sent() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let store = signed_in_store(1);
    let (code, _, err) = run_with_store(
        &api.base_url,
        &dir,
        store.clone(),
        &["new", "counter", "--name", "Laps", "--target", "10"],
        "",
    );
    assert_eq!(
        (code, err.contains("sign in again")),
        (1, true),
        "an unusable sign-in is shown, never treated as signed out: {err}"
    );
    assert!(
        api.requests().iter().all(|r| r.method != "POST"),
        "nothing is created under the wrong identity"
    );
    let (code, _, err) = run_with_store(&api.base_url, &dir, store, &["list", "--json"], "");
    assert_eq!((code, err.contains("sign in again")), (1, true), "{err}");
}

#[test]
fn a_keyed_measurement_replays_and_a_partial_import_reports_rejected_rows() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = &api.base_url;
    assert_eq!(
        run(
            base,
            &dir,
            &["new", "counter", "--name", "Partial", "--target", "10"],
            ""
        )
        .0,
        0
    );
    let fixed = [
        "add",
        "Partial",
        "2",
        "--at",
        "2026-11-01",
        "--idempotency-key",
        "batch-1",
        "--json",
    ];
    let (first_code, first, _) = run(base, &dir, &fixed, "");
    let (second_code, second, _) = run(base, &dir, &fixed, "");
    assert_eq!((first_code, second_code), (0, 0));
    let first: Value = serde_json::from_str(&first).unwrap();
    let second: Value = serde_json::from_str(&second).unwrap();
    assert_eq!(
        first["rows"][0]["observationUuid"],
        second["rows"][0]["observationUuid"]
    );
    assert_eq!(api.count("POST", "/api/v1/app/forecast/runs"), 0);
    let requests = api.requests();
    let sent: Value = serde_json::from_str(
        &requests
            .iter()
            .rev()
            .find(|r| r.method == "POST")
            .unwrap()
            .body,
    )
    .unwrap();
    assert_eq!(sent["rows"][0]["idempotencyKey"], "batch-1");

    let csv = dir.join("partial.csv");
    std::fs::write(&csv, "timestamp,value\n2026-11-02,1\n2026-11-03,-1\n").unwrap();
    let (code, out, err) = run(
        base,
        &dir,
        &["add", "Partial", "--csv", csv.to_str().unwrap(), "--json"],
        "",
    );
    assert_eq!(code, 1, "{err}");
    let result: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(result["accepted"], 1);
    assert_eq!(result["rejected"], 1);
    assert_eq!(result["rows"][1]["success"], false);
    assert_eq!(
        api.count("POST", "/api/v1/app/forecast/runs"),
        0,
        "the replay does not add to the measurement count"
    );
    let parse = done_when::ops::parse_csv;
    assert!(parse("bad date,1\n2026-11-01,1").is_err());
    let quoted = parse("date,count\n2026-11-01,\"1,200.5\"\n2026-11-02,7,\n").unwrap();
    assert_eq!((quoted[0].1, quoted[1].1), (1200.5, 7.0));
    for ambiguous in ["2026-11-01,1,200", "2026-11-01,\"1,2\""] {
        assert!(parse(ambiguous).is_err(), "{ambiguous}");
    }
}

#[test]
fn api_url_routes_items_to_own_server_without_discovery_or_site_key() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let mut out = Vec::new();
    let mut err = Vec::new();
    let cli = <done_when::cli::Cli as clap::Parser>::try_parse_from([
        "done-when",
        "--host",
        "http://127.0.0.1:9",
        "--api-url",
        &api.base_url,
        "new",
        "counter",
        "--name",
        "OwnServer",
        "--target",
        "10",
        "--start",
        "1",
        "--json",
    ])
    .unwrap();
    let code = done_when::cli::execute(
        cli,
        dir.to_path_buf(),
        &mut std::io::empty(),
        &mut out,
        &mut err,
    );
    assert_eq!(code, 0, "{}", String::from_utf8_lossy(&err));
    let requests = api.requests();
    assert!(!requests.is_empty());
    assert!(
        requests
            .iter()
            .all(|r| r.header("x-custd-site-key").is_none()),
        "own-server requests must never send X-Custd-Site-Key"
    );
    assert!(
        requests
            .iter()
            .any(|r| r.method == "POST" && r.target == "/api/v1/app/items")
    );
}

#[test]
fn help_hides_owner_token_env_value() {
    let output = std::process::Command::new(env!("CARGO_BIN_EXE_done-when"))
        .arg("--help")
        .env("DONE_WHEN_OWNER_TOKEN", "super-secret-xyz")
        .output()
        .expect("run done-when --help");
    assert!(output.status.success());
    let stdout = String::from_utf8_lossy(&output.stdout);
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        !stdout.contains("super-secret-xyz"),
        "help stdout leaked DONE_WHEN_OWNER_TOKEN:\n{stdout}"
    );
    assert!(
        !stderr.contains("super-secret-xyz"),
        "help stderr leaked DONE_WHEN_OWNER_TOKEN:\n{stderr}"
    );
}

#[test]
fn cli_malformed_date_returns_error_without_panicking() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let (code, _, err) = run(
        &api.base_url,
        &dir,
        &[
            "new",
            "counter",
            "--name",
            "BadDate",
            "--target",
            "10",
            "--deadline",
            "2026-01-0é",
        ],
        "",
    );
    assert_eq!(code, 1);
    assert!(err.contains("not a date"), "{err}");
}

#[test]
fn f69_delete_item_supports_confirmation_yes_flag_and_all_item_kinds() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();

    // Create a counter and a dashboard.
    let (code, _, err) = run(
        base,
        &dir,
        &["new", "counter", "--name", "TempCounter", "--target", "50"],
        "",
    );
    assert_eq!(code, 0, "{err}");
    let (code, _, err) = run(
        base,
        &dir,
        &["dashboard", "create", "--name", "TempBoard"],
        "",
    );
    assert_eq!(code, 0, "{err}");

    // Read-only share link must be refused before deleting.
    let share = format!("{base}/c/shr-0");
    let (code, _, err) = run(base, &dir, &["item", "delete", &share, "--yes"], "");
    assert_eq!(code, 1);
    assert!(err.contains("read-only"), "{err}");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 0);

    // Without --yes, declining confirmation cancels deletion.
    let (code, _, err) = run(base, &dir, &["item", "delete", "TempCounter"], "n\n");
    assert_eq!(code, 1);
    assert!(err.contains("cancelled"), "{err}");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 0);

    // Confirming interactively with `y` deletes the counter and removes it from store.json.
    let (code, out, err) = run(
        base,
        &dir,
        &["item", "delete", "TempCounter", "--json"],
        "y\n",
    );
    assert_eq!(code, 0, "{err}");
    let deleted: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(deleted["deleted"], true);
    assert_eq!(deleted["kind"], "counter");
    assert_eq!(deleted["name"], "TempCounter");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 1);

    // Top-level `done-when delete --yes` deletes a dashboard without prompt.
    let (code, out, err) = run(base, &dir, &["delete", "TempBoard", "--yes", "--json"], "");
    assert_eq!(code, 0, "{err}");
    let deleted_board: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(deleted_board["deleted"], true);
    assert_eq!(deleted_board["kind"], "dashboard");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 2);

    // Local store.json no longer lists deleted items.
    let (code, out, err) = run(base, &dir, &["list", "--json"], "");
    assert_eq!(code, 0, "{err}");
    let listed: Value = serde_json::from_str(&out).unwrap();
    assert!(listed["items"].as_array().unwrap().is_empty(), "{out}");

    // Signed-in owner can delete their own project via `?item=<uuid>`.
    api.add_project("MyProject", Some(USER_TOKEN));
    let store = signed_in_store(NEVER as u64);
    let (code, out, err) = run_with_store(
        base,
        &dir,
        store,
        &["item", "delete", "MyProject", "--yes", "--json"],
        "",
    );
    assert_eq!(code, 0, "{err}");
    let deleted_proj: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(deleted_proj["deleted"], true);
    assert_eq!(deleted_proj["kind"], "project");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 3);
}

fn new_counter(base: &str, dir: &std::path::Path, name: &str) -> (i32, String, String) {
    let args = ["new", "counter", "--name", name, "--target", "10", "--json"];
    run(base, dir, &args, "")
}

#[test]
fn counters_made_at_the_same_time_all_keep_their_owner_link() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let (base, path): (&str, &std::path::Path) = (&api.base_url, &dir);
    std::thread::scope(|scope| {
        for n in 0..12 {
            scope.spawn(move || {
                let (code, _, err) = new_counter(base, path, &format!("c{n}"));
                assert_eq!(code, 0, "{err}");
            });
        }
    });
    let store = std::fs::read_to_string(dir.join("store.json")).unwrap();
    let store: Value = serde_json::from_str(&store).unwrap();
    assert_eq!(store["items"].as_array().unwrap().len(), 12);
}

#[test]
fn nothing_is_created_when_its_owner_link_could_not_be_saved() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    std::fs::create_dir_all(&*dir).unwrap();
    std::fs::write(dir.join("store.json"), "{ broken").unwrap();
    let (code, _, err) = new_counter(&api.base_url, &dir, "Lost");
    assert_eq!((code, err.contains("store.json")), (1, true), "{err}");
    assert_eq!(api.count("POST", "/api/v1/app/items"), 0);
}

#[test]
fn a_name_that_two_items_share_picks_neither() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let base = api.base_url.as_str();
    for _ in 0..2 {
        assert_eq!(new_counter(base, &dir, "pages").0, 0);
    }
    let (code, _, err) = run(base, &dir, &["delete", "pages", "-y"], "");
    assert_eq!(code, 1);
    assert!(err.contains("item-0") && err.contains("item-1"), "{err}");
    assert_eq!(api.count("DELETE", "/api/v1/app/item"), 0);
    let (code, _, err) = run(base, &dir, &["delete", "item-1", "-y"], "");
    assert_eq!(code, 0, "{err}");
    assert_eq!(run(base, &dir, &["show", "pages"], "").0, 0);
}

#[test]
fn a_link_of_another_host_is_never_sent() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let link = "https://elsewhere.example/edit/c/own-0";
    let (code, _, err) = run(&api.base_url, &dir, &["show", link], "");
    assert_eq!((code, err.contains("--host")), (1, true), "{err}");
    assert!(!err.contains("own-0"), "{err}");
    assert!(
        api.requests()
            .iter()
            .all(|r| r.header("authorization").is_none())
    );
}

#[test]
fn a_start_value_that_is_not_recorded_does_not_ask_for_a_second_counter() {
    let api = FakeApi::start();
    let dir = temp_config_dir();
    let args = [
        "new",
        "counter",
        "--name",
        "Partial",
        "--target",
        "10",
        "--start=-5",
        "--json",
    ];
    let (code, out, err) = run(&api.base_url, &dir, &args, "");
    assert_eq!(code, 1);
    assert!(err.contains("do not create the counter again"), "{err}");
    let created: Value = serde_json::from_str(&out).unwrap();
    assert_eq!(created["startMeasurementAdded"], false);
    assert_eq!(created["itemUuid"], "item-0");
}
