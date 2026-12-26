//! The command line: parsing and dispatch.

use std::borrow::Cow;
use std::io::{BufRead, Write};
use std::path::PathBuf;
use std::time::Duration;

use clap::{Args, Parser, Subcommand};

use crate::context::Context;
use crate::error::{CliError, CliResult};
use crate::ops::{self, CounterDraft};
use crate::report::Report;

#[derive(Debug, Parser)]
#[command(
    name = "done-when",
    version,
    about = "Track counters and see when they will be done."
)]
pub struct Cli {
    /// The Done When site to talk to.
    #[arg(long, global = true, env = "DONE_WHEN_HOST", default_value = crate::context::DEFAULT_HOST)]
    pub host: String,
    /// Base URL for Done When's `/api/v1/*` API (defaults to --host).
    #[arg(long, global = true, env = "DONE_WHEN_API_URL")]
    pub api_url: Option<String>,
    /// Owner-link capability token for the Meeting HUD API.
    #[arg(
        long,
        global = true,
        env = "DONE_WHEN_OWNER_TOKEN",
        hide_env_values = true
    )]
    pub owner_token: Option<String>,
    /// Print the result as JSON for scripts.
    #[arg(long, global = true)]
    pub json: bool,
    #[command(subcommand)]
    pub command: Command,
}

#[derive(Debug, Subcommand)]
pub enum Command {
    /// Sign in to a hosted app using your local browser.
    Login,
    /// Sign out of a hosted app and clear local session state.
    #[command(name = "sign-out", visible_alias = "logout")]
    SignOut(SignOutArgs),
    /// Manage authentication sessions.
    #[command(subcommand)]
    Auth(AuthCommand),
    /// Start a new item.
    #[command(subcommand)]
    New(NewCommand),
    /// Add a measurement to a counter, or many from a CSV file (timestamp,value).
    Add(AddArgs),
    /// Show an item: a counter's forecast, a project's estimates, a meeting's agenda.
    Show(ItemArg),
    /// Permanently delete an item (counter, project, plan, model, or dashboard).
    Delete(DeleteArgs),
    /// Manage individual Done When items.
    #[command(subcommand)]
    Item(ItemCommand),
    /// List your items (when signed in) and the items saved on this machine.
    List,
    /// Save an owner link from standard input for this device and its TUI.
    Remember,
    /// Make an item yours with its owner link (sign in first).
    Claim(ItemArg),
    /// Record a dated low/high estimate on a project.
    Estimate(EstimateArgs),
    /// Complete a project on its actual date (default now).
    Complete(CompleteArgs),
    /// Print an item's share link (and its owner link with --owner).
    Share(ShareArgs),
    /// Make and edit dashboards.
    #[command(subcommand)]
    Dashboard(DashboardCommand),
    /// Run a model or read its stored results.
    #[command(subcommand)]
    Model(ModelCommand),
    /// Manage, run, import, and sync Meeting HUD templates and sessions.
    #[command(subcommand)]
    Meeting(MeetingCommand),
    /// Open a live view of a counter's forecast.
    Watch(WatchArgs),
    /// Browse and update counters and projects in the terminal.
    Tui,
    /// Run a stdio MCP server for AI agents.
    Mcp,
}

#[derive(Debug, Subcommand)]
pub enum AuthCommand {
    /// Sign out of the current host and clear local session state.
    #[command(visible_alias = "sign-out")]
    Logout(SignOutArgs),
}

#[derive(Debug, Args)]
pub struct SignOutArgs {
    /// Discard unsent local offline changes and sign out anyway.
    #[arg(long)]
    pub force: bool,
}

#[derive(Debug, Subcommand)]
pub enum ItemCommand {
    /// Permanently delete an item (any item kind).
    Delete(DeleteArgs),
}

#[derive(Debug, Args)]
pub struct DeleteArgs {
    /// A saved item's name or UUID, one of your items' name or UUID, or an owner link (or "-" on stdin).
    pub item: String,
    /// Skip the confirmation prompt and delete immediately.
    #[arg(short = 'y', long)]
    pub yes: bool,
}

#[derive(Debug, Subcommand)]
pub enum ModelCommand {
    /// Show the latest stored model run.
    Show(ItemArg),
    /// Store a run. Use a saved item name or pass the owner link on stdin with `-`.
    Run {
        item: String,
        #[arg(long)]
        seed: Option<i64>,
    },
}

#[derive(Debug, Subcommand)]
pub enum MeetingCommand {
    /// List, inspect, save, export, or delete meeting types.
    Types(MeetingTypesArgs),
    /// Start a new meeting run from a meeting type.
    Start(MeetingStartArgs),
    /// Open the interactive Ratatui HUD for a meeting run.
    Run(MeetingRunArgs),
    /// Stream live updates for a meeting run or public share link.
    Follow(MeetingFollowArgs),
    /// Finish a meeting run and record its elapsed summary.
    Finish(MeetingFinishArgs),
    /// Render the Markdown summary for a meeting run.
    Summary(MeetingSummaryArgs),
    /// Import an existing Meeting HUD workspace folder idempotently.
    Import(MeetingImportArgs),
    /// Flush pending offline changes and pull library state.
    Sync(MeetingSyncArgs),
    /// Inspect, retry, or discard parked offline outbox operations.
    #[command(subcommand)]
    Outbox(MeetingOutboxCommand),
}

#[derive(Debug, Subcommand)]
pub enum MeetingOutboxCommand {
    /// List parked outbox operations refused by the server.
    List,
    /// Move a parked outbox operation back to pending and flush the outbox.
    Retry {
        /// Sequence ID of the parked outbox operation.
        id: i64,
    },
    /// Send the changes saved on this device before you signed in, or by an older version, as you.
    Adopt,
    /// Permanently discard a parked outbox operation.
    Discard {
        /// Sequence ID of the parked outbox operation.
        id: i64,
    },
}

#[derive(Debug, Args)]
pub struct MeetingTypesArgs {
    /// Show full details of one meeting type.
    #[arg(long, conflicts_with_all = ["save", "export", "delete", "file"])]
    pub show: Option<String>,
    /// Create or update a meeting type from --file.
    #[arg(long, requires = "file", conflicts_with_all = ["show", "export", "delete"])]
    pub save: Option<String>,
    /// Path to the YAML template file used with --save.
    #[arg(long, requires = "save")]
    pub file: Option<PathBuf>,
    /// Export raw YAML for a meeting type.
    #[arg(long, conflicts_with_all = ["show", "save", "delete", "file"])]
    pub export: Option<String>,
    /// Delete a meeting type.
    #[arg(long, conflicts_with_all = ["show", "save", "export", "file"])]
    pub delete: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingStartArgs {
    /// Meeting type ID to start.
    pub type_id: String,
    /// Override planned duration in minutes.
    #[arg(long)]
    pub duration: Option<u32>,
    /// Start timestamp in RFC 3339 format (default now).
    #[arg(long)]
    pub started: Option<String>,
    /// IANA timezone used for conditional agenda resolution (default UTC).
    #[arg(long)]
    pub tz: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingRunArgs {
    /// Run ID to open (defaults to the current/latest run).
    pub run_id: Option<String>,
    /// IANA timezone used for display (default system local timezone).
    #[arg(long)]
    pub tz: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingFollowArgs {
    /// Run ID to follow (defaults to the current/latest run unless --share is set).
    #[arg(conflicts_with = "share")]
    pub run_id: Option<String>,
    /// Public share token or URL (`/meet/<token>`) to follow without owner credentials.
    #[arg(long, conflicts_with = "run_id")]
    pub share: Option<String>,
    /// Disable WebSocket push and force polling fallback.
    #[arg(long)]
    pub no_push: bool,
    /// Print the current run state once and exit.
    #[arg(long)]
    pub once: bool,
    /// Exit automatically once the run is completed (`completedAt` is set).
    #[arg(long)]
    pub until_finished: bool,
    /// Fallback polling interval in seconds (default 2).
    #[arg(
        long,
        value_name = "SECS",
        default_value = "2",
        value_parser = crate::meeting_live::parse_poll_interval
    )]
    pub poll_interval: Duration,
    /// IANA timezone used for wall-clock times (default UTC).
    #[arg(long)]
    pub tz: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingFinishArgs {
    /// Run ID to finish (defaults to the current/latest run).
    pub run_id: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingSummaryArgs {
    /// Run ID to summarize (defaults to the current/latest run).
    pub run_id: Option<String>,
    /// IANA timezone used for wall-clock times (default UTC).
    #[arg(long)]
    pub tz: Option<String>,
}

#[derive(Debug, Args)]
pub struct MeetingImportArgs {
    /// Path to the Meeting HUD workspace folder containing `meetings/` (and optional `meeting-hud.db`).
    pub folder: PathBuf,
    /// IANA timezone used to resolve conditional agendas during import.
    #[arg(long, default_value = "UTC")]
    pub tz: String,
    /// Overwrite meeting types even if the server version changed since the last import.
    #[arg(long)]
    pub force: bool,
}

#[derive(Debug, Args)]
pub struct MeetingSyncArgs {
    /// Optional run ID to pull incrementally after flushing the outbox.
    #[arg(long)]
    pub run: Option<String>,
}

#[derive(Debug, Subcommand)]
pub enum NewCommand {
    /// A number counted from a start value to a target.
    Counter(CounterArgs),
}

#[derive(Debug, Args)]
pub struct CounterArgs {
    #[arg(long)]
    pub name: String,
    #[arg(long)]
    pub target: f64,
    /// The unit, for example `pages`.
    #[arg(long)]
    pub unit: Option<String>,
    /// The value now (or at --started).
    #[arg(long)]
    pub start: Option<f64>,
    /// When the start value was true (RFC 3339 or YYYY-MM-DD).
    #[arg(long, requires = "start")]
    pub started: Option<String>,
    /// The date the target should be reached by.
    #[arg(long)]
    pub deadline: Option<String>,
}

#[derive(Debug, Args)]
pub struct ItemArg {
    /// A saved item's name or UUID, one of your items' name or UUID, or a share or owner link.
    pub item: String,
}

#[derive(Debug, Args)]
pub struct AddArgs {
    /// A saved item, link, or "-" to read a capability link from stdin.
    pub item: String,
    #[arg(required_unless_present = "csv", conflicts_with = "csv")]
    pub value: Option<f64>,
    /// When the value was measured (default now).
    #[arg(long, conflicts_with = "csv")]
    pub at: Option<String>,
    #[arg(long)]
    pub csv: Option<PathBuf>,
    /// Stable key for retrying one measurement; use the same key, timestamp and value.
    #[arg(long, requires = "at", conflicts_with = "csv", value_parser = nonempty_key)]
    pub idempotency_key: Option<String>,
}

#[derive(Debug, Args)]
pub struct EstimateArgs {
    /// A saved project, link, or "-" to read a capability link from stdin.
    pub item: String,
    #[arg(long)]
    pub low: String,
    #[arg(long)]
    pub high: String,
    /// When the estimate was made (default now). Estimates cannot be retried automatically.
    #[arg(long)]
    pub at: Option<String>,
    #[arg(long)]
    pub note: Option<String>,
}

#[derive(Debug, Args)]
pub struct CompleteArgs {
    pub item: String,
    #[arg(long)]
    pub at: Option<String>,
}

#[derive(Debug, Args)]
pub struct ShareArgs {
    pub item: String,
    /// Also print the owner link, which can change the item.
    #[arg(long)]
    pub owner: bool,
}

#[derive(Debug, Subcommand)]
pub enum DashboardCommand {
    /// Make a dashboard.
    Create {
        #[arg(long)]
        name: String,
    },
    /// Add an item to a dashboard.
    Add { dashboard: String, item: String },
    /// Remove an entry (entry or item UUID) from a dashboard.
    Remove { dashboard: String, entry: String },
}

#[derive(Debug, Args)]
pub struct WatchArgs {
    pub item: String,
    /// Seconds between refreshes.
    #[arg(long, default_value_t = 5)]
    pub interval: u64,
    /// Never draw the share-card image.
    #[arg(long)]
    pub no_image: bool,
}

/// Runs one parsed command. Results go to `out`, prompts and errors to `err`.
pub fn execute(
    cli: Cli,
    config_dir: PathBuf,
    input: &mut dyn BufRead,
    out: &mut dyn Write,
    err: &mut dyn Write,
) -> i32 {
    let ctx = Context::new(&cli.host, config_dir)
        .with_api_url(cli.api_url)
        .with_owner_token(cli.owner_token);
    match dispatch(&ctx, cli.command, cli.json, input, out, err) {
        Ok(()) => 0,
        Err(error) => {
            let _ = writeln!(err, "done-when: {error}");
            1
        }
    }
}

pub fn dispatch(
    ctx: &Context,
    command: Command,
    json: bool,
    input: &mut dyn BufRead,
    out: &mut dyn Write,
    err: &mut dyn Write,
) -> CliResult<()> {
    match command {
        Command::Login => {
            print(out, json, &ops::login(ctx, err)?)?;
            notice_stranded_work(ctx, err)
        }
        Command::SignOut(args) | Command::Auth(AuthCommand::Logout(args)) => {
            print(out, json, &ops::sign_out(ctx, args.force)?)
        }
        Command::New(NewCommand::Counter(args)) => {
            let report = ops::create_counter(ctx, &args.into())?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        Command::Add(args) => {
            let item = read_write_item(&args.item, input)?;
            let report = add(ctx, &item, &args)?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        Command::Show(args) => print(out, json, &ops::show(ctx, &args.item)?),
        Command::Delete(args) | Command::Item(ItemCommand::Delete(args)) => {
            let item = read_write_item(&args.item, input)?;
            let report = ops::delete_item(ctx, &item, args.yes, input, err)?;
            print(out, json, &report)
        }
        Command::List => print(out, json, &ops::list(ctx)?),
        Command::Remember => print(
            out,
            json,
            &ops::remember(ctx, &read_write_item("-", input)?)?,
        ),
        Command::Claim(args) => print(out, json, &ops::claim(ctx, &args.item)?),
        Command::Estimate(args) => print(
            out,
            json,
            &ops::estimate(
                ctx,
                &read_write_item(&args.item, input)?,
                &args.low,
                &args.high,
                args.note,
                args.at.as_deref(),
            )?,
        ),
        Command::Complete(args) => print(
            out,
            json,
            &ops::complete(ctx, &args.item, args.at.as_deref())?,
        ),
        Command::Share(args) => print(out, json, &ops::share(ctx, &args.item, args.owner)?),
        Command::Dashboard(DashboardCommand::Create { name }) => {
            print(out, json, &ops::create_dashboard(ctx, &name)?)
        }
        Command::Dashboard(DashboardCommand::Add { dashboard, item }) => {
            print(out, json, &ops::dashboard_add(ctx, &dashboard, &item)?)
        }
        Command::Dashboard(DashboardCommand::Remove { dashboard, entry }) => {
            print(out, json, &ops::dashboard_remove(ctx, &dashboard, &entry)?)
        }
        Command::Model(ModelCommand::Show(args)) => {
            let item = read_write_item(&args.item, input)?;
            print(out, json, &ops::show_model_run(ctx, &item)?)
        }
        Command::Model(ModelCommand::Run { item, seed }) => {
            let item = read_write_item(&item, input)?;
            print(out, json, &ops::run_model(ctx, &item, seed)?)
        }
        Command::Meeting(command) => {
            if !matches!(command, MeetingCommand::Follow(_)) {
                notice_stranded_work(ctx, err)?;
            }
            dispatch_meeting(ctx, command, json, out, err)
        }
        Command::Watch(args) => crate::watch::run(
            ctx,
            &args.item,
            Duration::from_secs(args.interval.max(1)),
            !args.no_image,
        ),
        Command::Tui => crate::tui::run(ctx),
        Command::Mcp => crate::mcp::serve(ctx, input, out),
    }
}

/// Says that unsent changes of another identity are on this device; they are never sent unasked.
fn notice_stranded_work(ctx: &Context, err: &mut dyn Write) -> CliResult<()> {
    let unsent: usize = ctx.stranded_work()?.iter().map(|work| work.unsent).sum();
    if unsent > 0 {
        writeln!(
            err,
            "{unsent} change(s) saved on this device before you signed in have not been sent; `done-when meeting outbox adopt` sends them as you."
        )?;
    }
    Ok(())
}

fn dispatch_meeting(
    ctx: &Context,
    command: MeetingCommand,
    json: bool,
    out: &mut dyn Write,
    err: &mut dyn Write,
) -> CliResult<()> {
    match command {
        MeetingCommand::Types(args) => {
            if let Some(id) = args.show {
                print(out, json, &crate::meeting::show_type(ctx, &id)?)
            } else if let (Some(id), Some(file)) = (args.save, args.file) {
                let report = crate::meeting::save_type(ctx, &id, &file)?;
                print(out, json, &report)?;
                report.check_outcome()
            } else if let Some(id) = args.export {
                print(out, json, &crate::meeting::export_type(ctx, &id)?)
            } else if let Some(id) = args.delete {
                let report = crate::meeting::delete_type(ctx, &id)?;
                print(out, json, &report)?;
                report.check_outcome()
            } else {
                print(out, json, &crate::meeting::list_types(ctx)?)
            }
        }
        MeetingCommand::Start(args) => {
            let report = crate::meeting::start_run(
                ctx,
                &args.type_id,
                args.duration,
                args.started.as_deref(),
                args.tz.as_deref(),
            )?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Run(args) => {
            crate::meeting_tui::run(ctx, args.run_id.as_deref(), args.tz.as_deref())
        }
        MeetingCommand::Follow(args) => crate::meeting_live::follow_run(
            ctx,
            &crate::meeting_live::MeetingFollowOptions {
                run_id: args.run_id,
                share: args.share,
                no_push: args.no_push,
                once: args.once,
                until_finished: args.until_finished,
                poll_interval: args.poll_interval,
                tz: args.tz,
            },
            json,
            out,
            err,
        ),
        MeetingCommand::Finish(args) => {
            let report = crate::meeting::finish_run(ctx, args.run_id.as_deref())?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Summary(args) => {
            let report = crate::meeting::summary(ctx, args.run_id.as_deref(), args.tz.as_deref())?;
            print(out, json, &report)?;
            if !report.parked_ops.is_empty() {
                for line in crate::meeting::format_parked_ops_lines(&report.parked_ops) {
                    let _ = writeln!(err, "{line}");
                }
            }
            report.check_outcome()
        }
        MeetingCommand::Import(args) => {
            let report = crate::meeting::import(ctx, &args.folder, &args.tz, args.force)?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Sync(args) => {
            let report = crate::meeting::sync_now(ctx, args.run.as_deref())?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Outbox(MeetingOutboxCommand::List) => {
            print(out, json, &crate::meeting::list_parked_ops(ctx)?)
        }
        MeetingCommand::Outbox(MeetingOutboxCommand::Retry { id }) => {
            let report = crate::meeting::retry_parked_op(ctx, id)?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Outbox(MeetingOutboxCommand::Adopt) => {
            let report = crate::meeting::adopt_stranded(ctx)?;
            print(out, json, &report)?;
            report.check_outcome()
        }
        MeetingCommand::Outbox(MeetingOutboxCommand::Discard { id }) => {
            print(out, json, &crate::meeting::discard_parked_op(ctx, id)?)
        }
    }
}

fn read_write_item<'a>(reference: &'a str, input: &mut dyn BufRead) -> CliResult<Cow<'a, str>> {
    if reference != "-" {
        return Ok(Cow::Borrowed(reference));
    }
    let mut link = String::new();
    input
        .read_line(&mut link)
        .map_err(|error| CliError::Usage(format!("read item link from stdin: {error}")))?;
    let link = link.trim();
    if crate::links::parse_link(link).is_none() {
        return Err(CliError::Usage("expected an item link on stdin".to_owned()));
    }
    Ok(Cow::Owned(link.to_owned()))
}

fn add(ctx: &Context, item: &str, args: &AddArgs) -> CliResult<ops::AddReport> {
    let rows = match (&args.csv, args.value) {
        (Some(path), _) => {
            let text = std::fs::read_to_string(path)
                .map_err(|e| CliError::Usage(format!("read {}: {e}", path.display())))?;
            ops::parse_csv(&text)?
        }
        (None, Some(value)) => {
            let at = args.at.as_deref().map(ops::timestamp).transpose()?;
            vec![(at.unwrap_or_else(crate::time::now_rfc3339), value)]
        }
        (None, None) => return Err(CliError::Usage("give a value or --csv".to_owned())),
    };
    ops::add_measurements(ctx, item, &rows, args.idempotency_key.as_deref())
}

fn nonempty_key(text: &str) -> Result<String, String> {
    if text.trim().is_empty() {
        return Err("idempotency key cannot be blank".to_owned());
    }
    Ok(text.to_owned())
}

fn print(out: &mut dyn Write, json: bool, report: &impl Report) -> CliResult<()> {
    let text = if json {
        serde_json::to_string_pretty(report).map_err(|e| CliError::Usage(e.to_string()))?
    } else {
        report.text()
    };
    writeln!(out, "{text}")?;
    Ok(())
}

impl From<CounterArgs> for CounterDraft {
    fn from(args: CounterArgs) -> Self {
        CounterDraft {
            name: args.name,
            target: args.target,
            unit: args.unit,
            start: args.start,
            started_at: args.started,
            deadline: args.deadline,
        }
    }
}
