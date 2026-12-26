//! Client library for Done When: Custd session discovery, `/api/v1/*` HTTP client,
//! local SQLite cache with FIFO outbox sync, and idempotent Meeting HUD workspace importer.

pub mod api;
pub mod dto;
pub mod error;
pub mod http_proxy;
mod identity;
pub mod import;
pub mod items_api;
pub mod local_store;
mod merge;
mod offline_api;
pub mod session;
pub mod sync;

pub use api::{MeetingApiClient, OWNER_TOKEN_HEADER};
pub use dto::{
    AppendEventItem, AppendEventsRequest, AppendEventsResponse, ClaimOwnerLinkResponse,
    ClaimResult, CreateRunRequest, CreateRunResponse, ErrorResponse, FinishRunRequest,
    FinishRunResponse, FinishSummary, ImportMeetingTypeItem, ImportMeetingTypesRequest,
    ImportMeetingTypesResponse, LibraryTypeSummary, LibraryView, MeetingRun, MeetingType,
    MeetingTypeListResponse, MeetingTypeResponse, MeetingTypeSummary, NoteResponse,
    OwnerLinkResponse, RatingUpdate, RatingsResponse, RollCallData, RollCallResponse, RunNote,
    RunRating, RunResponse, RunRollCall, RunSnapshot, RunSummary, SaveMeetingTypeRequest,
    ShareLinkResponse, StatusResponse, TimingEvent, UpdateBoundsRequest, UpdateRatingsRequest,
    UpsertNoteRequest, UpsertRollCallRequest,
};
pub use error::{ClientError, ClientResult};
pub use http_proxy::{RawHttpHeader, RawHttpRequest, RawHttpResponse};
pub use identity::SESSION_IDENTITIES_FILE;
pub use import::{
    ImportConflict, ImportFailure, ImportOptions, ImportReport, import_workspace,
    import_workspace_with_options,
};
pub use items_api::{
    APP_ITEM_KIND_PLAN, AppItemRead, AppPlanForecast, AppPlanSummary, DoneWhenItemLink,
    DoneWhenItemsClient, USER_TOKEN_HEADER,
};
pub use local_store::{LocalRunSnapshot, LocalStore, OutboxOp, OutboxOpKind, UnassignedWork};
pub use session::{
    ClientSession, DEFAULT_HOST, UnsentWork, account_identity_from_token, fetch_card,
};
pub use sync::{FlushReport, SyncClient};
