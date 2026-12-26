//! Done When on the command line: commands, a live terminal view (`watch`) and a stdio MCP
//! server (`mcp`), calling Done When's own `/api/v1/app/*` server with Custd native sign-in.

pub mod cli;
pub mod context;
pub mod error;
pub mod links;
pub mod mcp;
pub mod meeting;
pub mod meeting_live;
pub mod meeting_tui;
pub mod operations;
pub mod ops;
pub mod report;
pub mod signals;
pub mod store;
pub mod time;
pub mod tui;
pub mod watch;
