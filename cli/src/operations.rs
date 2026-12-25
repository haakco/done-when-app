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
    "tenant admin route behind an admin credential; Done When users act through its own /api/v1/app/* API",
);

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
    (
        "record_metadata",
        Deferred("SDK event metadata helper; Done When CLI sends measurements to its own server"),
    ),
    ("CustdClient::create_measurement_project", TENANT_ADMIN),
    ("CustdClient::list_measurement_projects", TENANT_ADMIN),
    ("CustdClient::get_measurement_project", TENANT_ADMIN),
    ("CustdClient::update_measurement_project", TENANT_ADMIN),
    (
        "CustdClient::create_measurement_calibration_exercise",
        TENANT_ADMIN,
    ),
    ("CustdClient::cancel_measurement_project", TENANT_ADMIN),
    ("CustdClient::complete_project", TENANT_ADMIN),
    (
        "CustdClient::create_measurement_decision_model",
        TENANT_ADMIN,
    ),
    (
        "CustdClient::list_measurement_decision_models",
        TENANT_ADMIN,
    ),
    ("CustdClient::get_measurement_decision_model", TENANT_ADMIN),
    (
        "CustdClient::update_measurement_decision_model",
        TENANT_ADMIN,
    ),
    (
        "CustdClient::archive_measurement_decision_model",
        TENANT_ADMIN,
    ),
    ("CustdClient::create_project_estimate", TENANT_ADMIN),
    ("CustdClient::list_project_estimates", TENANT_ADMIN),
    ("CustdClient::get_measurement_import", TENANT_ADMIN),
    ("CustdClient::add_measurement_observations", TENANT_ADMIN),
    (
        "CustdClient::import_measurement_observations_csv",
        TENANT_ADMIN,
    ),
    ("CustdClient::create_measurement_run", TENANT_ADMIN),
    ("CustdClient::create_measurement_series", TENANT_ADMIN),
    ("CustdClient::create_measurement_target", TENANT_ADMIN),
    ("CustdClient::reopen_measurement_target", TENANT_ADMIN),
];

/// Public SDK functions that build clients or convert enums rather than call the API.
/// `with_acting_company` and `with_owning_user` scope system-administrator requests.
pub const NOT_OPERATIONS: &[&str] = &[
    "AppItemProjectUpdateRequestForecastMethod::as_str",
    "BrowserLogin::new",
    "CustdClient::new",
    "CustdClient::with_acting_company",
    "CustdClient::with_owning_user",
];
