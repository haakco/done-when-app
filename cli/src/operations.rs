//! The operation map: every API operation the Custd Rust SDK exposes, and the command that uses
//! it or the reason it is deferred. `tests/operations.rs` fails when the SDK gains an operation
//! that is missing here.

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Coverage {
    /// The commands (and MCP tools) that call it.
    Command(&'static str),
    /// Why no command calls it yet.
    Deferred(&'static str),
}

use Coverage::{Command, Deferred};

const TENANT_ADMIN: Coverage = Deferred(
    "tenant admin route behind an admin credential; Done When users act through the app item routes",
);
const MEETING_STEP: Coverage =
    Deferred("meetings are read-only here (show, list); the web meeting page runs them live");
const OWN_SERVER: Coverage =
    Deferred("served by Done When's own Go server via done_when_client::DoneWhenItemsClient");

pub const OPERATIONS: &[(&str, Coverage)] = &[
    ("BrowserLogin::run", Command("login")),
    (
        "DeviceLogin::run",
        Deferred("hosted app sign-in uses NativeSignIn browser PKCE"),
    ),
    (
        "DeviceLogin::refresh",
        Command("automatic token refresh via NativeSignIn::access_token"),
    ),
    (
        "device_user_code_groups",
        Deferred("device codes do not grant hosted application authority"),
    ),
    (
        "read_hosted_app_discovery",
        Command("every command that calls the API, once per run"),
    ),
    ("AppClient::list_my_items", OWN_SERVER),
    ("AppLink::claim", OWN_SERVER),
    ("AppLink::forecast_story", OWN_SERVER),
    ("AppLink::plan_forecast", OWN_SERVER),
    ("AppLink::run_model", OWN_SERVER),
    ("AppLink::latest_model_run", OWN_SERVER),
    ("AppLink::update_meeting_minutes", MEETING_STEP),
    (
        "AppLink::update_plan",
        Deferred("edit dependencies on the web plan page"),
    ),
    ("AppLink::start_meeting", MEETING_STEP),
    ("AppLink::advance_meeting", MEETING_STEP),
    ("AppLink::end_meeting", MEETING_STEP),
    ("AppLink::alert_settings", OWN_SERVER),
    ("AppLink::alert_deliveries", OWN_SERVER),
    ("AppLink::add_alert_rule", OWN_SERVER),
    ("AppLink::remove_alert_rule", OWN_SERVER),
    ("AppLink::add_alert_webhook", OWN_SERVER),
    ("AppLink::add_alert_slack", OWN_SERVER),
    ("AppLink::remove_alert_webhook", OWN_SERVER),
    ("AppLink::subscribe_alert_email", OWN_SERVER),
    ("AppLink::unsubscribe_alert_email", OWN_SERVER),
    ("AppClient::create_item", OWN_SERVER),
    ("AppLink::read", OWN_SERVER),
    ("AppLink::add_measurements", OWN_SERVER),
    (
        "AppLink::import_measurements_csv",
        Deferred(
            "add --csv reads the app's timestamp,value CSV and sends add_measurements; the server CSV needs seriesUuid,observedAt,value headers",
        ),
    ),
    ("AppLink::create_estimate", OWN_SERVER),
    ("AppLink::complete", OWN_SERVER),
    (
        "AppLink::cancel",
        Deferred("not in the B7 command set; the web owner page cancels"),
    ),
    (
        "AppLink::reopen",
        Deferred("not in the B7 command set; the web owner page reopens"),
    ),
    ("AppLink::add_entry", OWN_SERVER),
    ("AppLink::remove_entry", OWN_SERVER),
    (
        "AppLink::revoke_link",
        Deferred("link management stays on the web owner page"),
    ),
    (
        "AppLink::rotate_link",
        Deferred("link management stays on the web owner page"),
    ),
    ("AppLink::run_forecast", OWN_SERVER),
    ("AppLink::latest_forecast", OWN_SERVER),
    (
        "AppLink::forecast_run",
        Deferred("the commands read the latest run only"),
    ),
    (
        "record_metadata",
        Deferred("SDK event metadata helper; Done When CLI sends measurements through AppLink"),
    ),
    ("CustdClient::create_measurement_project", TENANT_ADMIN),
    ("CustdClient::list_measurement_projects", TENANT_ADMIN),
    ("CustdClient::get_measurement_project", TENANT_ADMIN),
    ("CustdClient::add_measurement_observations", TENANT_ADMIN),
    (
        "CustdClient::import_measurement_observations_csv",
        TENANT_ADMIN,
    ),
    ("CustdClient::create_project_estimate", TENANT_ADMIN),
    ("CustdClient::list_project_estimates", TENANT_ADMIN),
    ("CustdClient::complete_project", TENANT_ADMIN),
    ("CustdClient::run_measurement_forecast", TENANT_ADMIN),
    ("CustdClient::get_measurement_forecast_run", TENANT_ADMIN),
];

/// Public SDK functions that build clients rather than call the API. `with_user_token` is
/// applied to every app client while a session is valid; `owned_item` reaches "my items";
/// `with_acting_company` names a tenant for system-administrator cleanup jobs.
pub const NOT_OPERATIONS: &[&str] = &[
    "BrowserLogin::new",
    "AppClient::new",
    "AppClient::from_discovery",
    "AppClient::with_user_token",
    "AppClient::link",
    "AppClient::owned_item",
    "CustdClient::new",
    "CustdClient::with_acting_company",
];
