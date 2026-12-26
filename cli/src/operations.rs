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
const SERVER_CAPABILITY: Coverage = Deferred(
    "server-side Custd hosted-app capability called by done-when-server with its machine credential, not by the end-user CLI",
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
    (
        "CustdClient::check_application_authority",
        SERVER_CAPABILITY,
    ),
    ("AppClient::check_application_authority", SERVER_CAPABILITY),
    ("AppClient::check_principal_authority", SERVER_CAPABILITY),
    (
        "AppClient::check_environment_principal_authority",
        SERVER_CAPABILITY,
    ),
    ("AppFilesClient::upload", SERVER_CAPABILITY),
    ("AppFilesClient::replace_content", SERVER_CAPABILITY),
    ("AppFilesClient::list", SERVER_CAPABILITY),
    ("AppFilesClient::get", SERVER_CAPABILITY),
    ("AppFilesClient::delete", SERVER_CAPABILITY),
    ("AppFilesClient::create_download_grant", SERVER_CAPABILITY),
    ("AppFilesClient::download", SERVER_CAPABILITY),
    ("AppFilesClient::lookup_idempotency_keys", SERVER_CAPABILITY),
    ("AppFilesClient::bulk_import", SERVER_CAPABILITY),
    ("AppFilesClient::get_usage", SERVER_CAPABILITY),
    ("AppFilesClient::set_quota", SERVER_CAPABILITY),
    ("AppFilesClient::export_organisation", SERVER_CAPABILITY),
    ("AppNotificationsClient::send", SERVER_CAPABILITY),
    ("AppNotificationsClient::cancel", SERVER_CAPABILITY),
    ("AppNotificationsClient::get_status", SERVER_CAPABILITY),
    ("AppNotificationsClient::create_template", SERVER_CAPABILITY),
    ("AppNotificationsClient::list_templates", SERVER_CAPABILITY),
    ("AppNotificationsClient::get_template", SERVER_CAPABILITY),
    (
        "AppNotificationsClient::get_template_version",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::preview_template",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::preview_template_by_key",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::get_sms_provider",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::upsert_sms_provider",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::list_captured_messages",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::get_captured_message",
        SERVER_CAPABILITY,
    ),
    (
        "AppNotificationsClient::clear_captured_messages",
        SERVER_CAPABILITY,
    ),
    ("AppRealtimeClient::publish_changes", SERVER_CAPABILITY),
    ("AppRealtimeClient::create_grant", SERVER_CAPABILITY),
    ("AppRealtimeClient::get_status", SERVER_CAPABILITY),
    ("AppProcessingClient::get_config", SERVER_CAPABILITY),
    ("AppProcessingClient::update_config", SERVER_CAPABILITY),
    ("AppProcessingClient::create_job", SERVER_CAPABILITY),
    ("AppProcessingClient::list_jobs", SERVER_CAPABILITY),
    ("AppProcessingClient::get_job", SERVER_CAPABILITY),
    ("AppProcessingClient::merge_candidates", SERVER_CAPABILITY),
    ("AppProcessingClient::get_status", SERVER_CAPABILITY),
    ("AppProcessingClient::get_usage", SERVER_CAPABILITY),
    ("AppAuditClient::record_events", SERVER_CAPABILITY),
    (
        "AppAuditClient::record_environment_events",
        SERVER_CAPABILITY,
    ),
    ("AppAuditClient::list_events", SERVER_CAPABILITY),
    ("AppAuditClient::list_org_events", SERVER_CAPABILITY),
    ("AppAuditClient::get_event", SERVER_CAPABILITY),
    ("AppUsageClient::record", SERVER_CAPABILITY),
    ("AppUsageClient::record_environment", SERVER_CAPABILITY),
    ("AppUsageClient::list", SERVER_CAPABILITY),
    ("AppUsageClient::get_current_tenant", SERVER_CAPABILITY),
];

/// Public SDK functions that build clients or convert enums rather than call the API.
/// `with_acting_company` and `with_owning_user` scope system-administrator requests.
pub const NOT_OPERATIONS: &[&str] = &[
    "AppClient::api_keys",
    "AppClient::audit",
    "AppClient::entitlements",
    "AppClient::environment_id",
    "AppClient::feature_flags",
    "AppClient::files",
    "AppClient::imports",
    "AppClient::inbox",
    "AppClient::jobs",
    "AppClient::notifications",
    "AppClient::pdf",
    "AppClient::processing",
    "AppClient::realtime",
    "AppClient::search",
    "AppClient::teams",
    "AppClient::usage",
    "AppClient::verifier",
    "AppClient::verifier_with_config",
    "AppClient::webhooks",
    "AppClient::with_application_audience",
    "AppClient::with_environment_id",
    "AppClient::with_issuer",
    "AppItemProjectUpdateRequestForecastMethod::as_str",
    "BrowserLogin::new",
    "CustdClient::app",
    "CustdClient::base_url",
    "CustdClient::environment",
    "CustdClient::environment_id",
    "CustdClient::from_environment",
    "CustdClient::from_environment_map",
    "CustdClient::new",
    "CustdClient::with_acting_company",
    "CustdClient::with_client_credentials",
    "CustdClient::with_owning_user",
];
