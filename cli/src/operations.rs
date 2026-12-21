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
        Deferred(
            "SDK event metadata helper; Done When CLI sends measurements through DoneWhenItemsClient",
        ),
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

/// Public SDK functions that build clients rather than call the API. `with_acting_company`
/// names a tenant for system-administrator cleanup jobs.
pub const NOT_OPERATIONS: &[&str] = &[
    "BrowserLogin::new",
    "CustdClient::new",
    "CustdClient::with_acting_company",
];
