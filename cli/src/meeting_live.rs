//! Live updates over Custd realtime WebSockets (`custd_sdk::RealtimeChannelSubscriber`)
//! with automatic polling fallback, shared by `done-when meeting run` (TUI) and
//! `done-when meeting follow`.

use std::collections::{HashMap, HashSet};
use std::io::Write;
use std::sync::{Arc, Mutex, mpsc};
use std::thread::{self, JoinHandle};
use std::time::Duration;

use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use custd_sdk::{
    AppRealtimeGrant, ChannelChange, RealtimeChannelConfig, RealtimeChannelState,
    RealtimeChannelSubscriber,
};
use done_when_client::dto::{MeetingRun, RealtimeGrantResponse, RunNote, RunSnapshot, TimingEvent};
use done_when_client::{ClientError, ClientResult, LocalRunSnapshot, MeetingApiClient, SyncClient};
use done_when_core::get_completed_paths;
use serde::{Deserialize, Serialize};
use tokio::sync::{mpsc as tokio_mpsc, oneshot, watch};

use crate::context::Context;
use crate::error::{CliError, CliResult};
use crate::links::{Access, ItemKind, parse_link};
use crate::meeting::{load_run_snapshot, materialize_for_run, parse_tz, to_core_events};
use crate::ops::require_host;

/// Default polling interval while push is unavailable or disabled.
pub const DEFAULT_FALLBACK_POLL_INTERVAL: Duration = Duration::from_secs(2);
/// Safety polling interval while WebSocket push is connected and live.
pub const DEFAULT_LIVE_SAFETY_POLL_INTERVAL: Duration = Duration::from_secs(60);
/// Default time to wait for initial WebSocket `subscribed` before falling back to polling.
pub const DEFAULT_CONNECT_GRACE: Duration = Duration::from_millis(800);
const MIN_POLL_INTERVAL: Duration = Duration::from_millis(100);
const MAX_POLL_INTERVAL: Duration = Duration::from_secs(3600);

/// Active live update transport mode.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum LiveMode {
    Live,
    Polling,
}

impl LiveMode {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Live => "live",
            Self::Polling => "polling",
        }
    }
}

/// Source that triggered a snapshot emission.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum UpdateSource {
    Initial,
    Push,
    Poll,
}

impl UpdateSource {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Initial => "initial",
            Self::Push => "push",
            Self::Poll => "poll",
        }
    }
}

/// How the watcher handles process shutdown signals.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ShutdownMode {
    /// Only stop when `shutdown()` / `close()` is called (used by TUI and tests).
    ExplicitOnly,
    /// Stop on explicit shutdown or OS Ctrl+C signal (used by `meeting follow`).
    ExplicitOrCtrlC,
}

/// Configuration for [`MeetingLiveWatcher`].
#[derive(Debug, Clone)]
pub struct LiveWatcherConfig {
    /// Resolved `ws://` or `wss://` realtime URL; `None` forces polling.
    pub realtime_ws_url: Option<String>,
    /// Whether WebSocket push is enabled (`false` for `--no-push`).
    pub push_enabled: bool,
    /// Polling cadence while in `Polling` mode.
    pub poll_interval: Duration,
    /// Safety polling cadence while in `Live` mode.
    pub live_safety_poll_interval: Duration,
    /// Grace period for initial WebSocket handshake + `subscribed` before falling back.
    pub connect_grace: Duration,
    /// Shutdown signal policy.
    pub shutdown_mode: ShutdownMode,
}

impl LiveWatcherConfig {
    pub fn new(realtime_ws_url: Option<String>, push_enabled: bool) -> Self {
        Self {
            realtime_ws_url,
            push_enabled,
            poll_interval: DEFAULT_FALLBACK_POLL_INTERVAL,
            live_safety_poll_interval: DEFAULT_LIVE_SAFETY_POLL_INTERVAL,
            connect_grace: DEFAULT_CONNECT_GRACE,
            shutdown_mode: ShutdownMode::ExplicitOnly,
        }
    }
}

/// Target run watched by [`MeetingLiveWatcher`].
pub enum WatchTarget {
    /// Owner run synced through local SQLite (`SyncClient::pull_run`).
    OwnerRun { run_id: String, sync: SyncClient },
    /// Public share-link run fetched anonymously (`MeetingApiClient::get_shared_run`).
    SharedRun {
        share_token: String,
        run_id: String,
        api: MeetingApiClient,
        last_seq: i64,
        cached_snapshot: Option<Box<LocalRunSnapshot>>,
    },
}

impl WatchTarget {
    fn grant_target(&self) -> GrantTarget {
        match self {
            Self::OwnerRun { run_id, .. } => GrantTarget::OwnerRun(run_id.clone()),
            Self::SharedRun { share_token, .. } => GrantTarget::SharedRun(share_token.clone()),
        }
    }

    fn default_channel(&self) -> String {
        match self {
            Self::OwnerRun { run_id, .. } | Self::SharedRun { run_id, .. } => {
                format!("run.{run_id}")
            }
        }
    }

    fn pull(&mut self) -> ClientResult<LocalRunSnapshot> {
        match self {
            Self::OwnerRun { run_id, sync } => sync.pull_run(run_id),
            Self::SharedRun {
                share_token,
                api,
                last_seq,
                cached_snapshot,
                ..
            } => {
                let since_seq = (*last_seq > 0).then_some(*last_seq);
                let snap = api.get_shared_run(share_token, since_seq)?;
                let max_seq = snap
                    .events
                    .iter()
                    .map(|e| e.seq)
                    .max()
                    .unwrap_or(*last_seq)
                    .max(*last_seq);
                *last_seq = max_seq;
                let merged = merge_shared_snapshot(cached_snapshot.as_deref(), snap);
                *cached_snapshot = Some(Box::new(merged.clone()));
                Ok(merged)
            }
        }
    }
}

#[derive(Debug, Clone)]
enum GrantTarget {
    OwnerRun(String),
    SharedRun(String),
}

impl GrantTarget {
    fn mint_grant(&self, api: &MeetingApiClient) -> ClientResult<RealtimeGrantResponse> {
        match self {
            Self::OwnerRun(run_id) => api.create_run_realtime_grant(run_id),
            Self::SharedRun(share_token) => api.create_shared_run_realtime_grant(share_token),
        }
    }
}

/// Update emitted from [`MeetingLiveWatcher`] to its consumer.
#[derive(Debug, Clone)]
pub enum LiveUpdate {
    ModeChanged {
        mode: LiveMode,
        reason: Option<String>,
    },
    Snapshot {
        snapshot: Box<LocalRunSnapshot>,
        mode: LiveMode,
        source: UpdateSource,
        revision: Option<i64>,
    },
    Error {
        message: String,
        /// The meeting is gone or closed to this reader, so asking again cannot help.
        ended: bool,
    },
}

/// Background watcher driving Custd realtime WebSocket subscriptions with automatic
/// polling fallback on a dedicated single-threaded Tokio runtime.
pub struct MeetingLiveWatcher {
    pub rx: mpsc::Receiver<LiveUpdate>,
    shutdown_tx: Mutex<Option<oneshot::Sender<()>>>,
    thread: Option<JoinHandle<()>>,
}

impl MeetingLiveWatcher {
    /// Spawn a background watcher thread for `target`.
    pub fn spawn(
        target: WatchTarget,
        grant_api: Arc<MeetingApiClient>,
        initial_snapshot: Option<LocalRunSnapshot>,
        config: LiveWatcherConfig,
    ) -> Self {
        let (upd_tx, upd_rx) = mpsc::channel::<LiveUpdate>();
        let (shutdown_tx, shutdown_rx) = oneshot::channel::<()>();

        let thread = thread::Builder::new()
            .name("done-when-live-watcher".to_owned())
            .spawn(move || {
                let runtime = match tokio::runtime::Builder::new_current_thread()
                    .enable_all()
                    .build()
                {
                    Ok(rt) => rt,
                    Err(err) => {
                        let _ = upd_tx.send(LiveUpdate::Error {
                            message: format!("failed to start live runtime: {err}"),
                            ended: true,
                        });
                        return;
                    }
                };
                runtime.block_on(run_watcher(
                    target,
                    grant_api,
                    initial_snapshot,
                    config,
                    upd_tx,
                    shutdown_rx,
                ));
            })
            .ok();

        Self {
            rx: upd_rx,
            shutdown_tx: Mutex::new(Some(shutdown_tx)),
            thread,
        }
    }

    /// Signal the watcher to stop without blocking.
    pub fn shutdown(&self) {
        if let Ok(mut guard) = self.shutdown_tx.lock()
            && let Some(tx) = guard.take()
        {
            let _ = tx.send(());
        }
    }

    /// Signal the watcher to stop and wait for clean WebSocket teardown.
    pub fn close(mut self) {
        self.shutdown();
        if let Some(handle) = self.thread.take() {
            let _ = handle.join();
        }
    }
}

impl Drop for MeetingLiveWatcher {
    fn drop(&mut self) {
        self.shutdown();
    }
}

enum GrantSignal {
    Ok,
    Unavailable(String),
    Transient(String),
}

async fn run_watcher(
    target: WatchTarget,
    grant_api: Arc<MeetingApiClient>,
    mut last_snapshot: Option<LocalRunSnapshot>,
    config: LiveWatcherConfig,
    upd_tx: mpsc::Sender<LiveUpdate>,
    mut shutdown_rx: oneshot::Receiver<()>,
) {
    let grant_target = target.grant_target();
    let default_channel = target.default_channel();
    let target = Arc::new(Mutex::new(target));

    let mut mode: Option<LiveMode> = None;
    let mut subscriber: Option<RealtimeChannelSubscriber> = None;
    let mut state_rx: Option<watch::Receiver<RealtimeChannelState>> = None;
    let (grant_sig_tx, mut grant_sig_rx) = tokio_mpsc::unbounded_channel::<GrantSignal>();
    let mut connect_grace_deadline: Option<tokio::time::Instant> = None;

    if !config.push_enabled {
        set_mode(
            &mut mode,
            LiveMode::Polling,
            Some("push disabled".into()),
            &upd_tx,
        );
    } else if let Some(ws_url) = config.realtime_ws_url.clone() {
        let preflight = preflight_grant(&grant_api, &grant_target, &mut shutdown_rx).await;
        match preflight {
            PreflightGrant::Shutdown => return,
            PreflightGrant::Grant(grant) => {
                let channel = if grant.channel.trim().is_empty() {
                    default_channel
                } else {
                    grant.channel.clone()
                };
                let sub = spawn_subscriber(
                    ws_url,
                    channel,
                    Some(AppRealtimeGrant::from(grant)),
                    Arc::clone(&grant_api),
                    grant_target.clone(),
                    grant_sig_tx.clone(),
                );
                state_rx = Some(sub.state_changes());
                subscriber = Some(sub);
                connect_grace_deadline = Some(tokio::time::Instant::now() + config.connect_grace);
            }
            PreflightGrant::Unavailable(reason) => {
                set_mode(&mut mode, LiveMode::Polling, Some(reason), &upd_tx);
            }
            PreflightGrant::Transient(reason) => {
                set_mode(&mut mode, LiveMode::Polling, Some(reason), &upd_tx);
                let sub = spawn_subscriber(
                    ws_url,
                    default_channel,
                    None,
                    Arc::clone(&grant_api),
                    grant_target.clone(),
                    grant_sig_tx.clone(),
                );
                state_rx = Some(sub.state_changes());
                subscriber = Some(sub);
            }
        }
    } else {
        set_mode(
            &mut mode,
            LiveMode::Polling,
            Some("realtime endpoint unavailable".into()),
            &upd_tx,
        );
    }

    let mut next_poll = match mode {
        Some(LiveMode::Live) => tokio::time::Instant::now() + config.live_safety_poll_interval,
        Some(LiveMode::Polling) => tokio::time::Instant::now() + config.poll_interval,
        None => tokio::time::Instant::now() + config.poll_interval.max(config.connect_grace),
    };

    loop {
        let ctrl_c_fut = async {
            if config.shutdown_mode == ShutdownMode::ExplicitOrCtrlC {
                let _ = tokio::signal::ctrl_c().await;
            } else {
                std::future::pending::<()>().await;
            }
        };

        let grace_fut = async {
            match connect_grace_deadline {
                Some(deadline) => tokio::time::sleep_until(deadline).await,
                None => std::future::pending::<()>().await,
            }
        };

        let mut pulled = Pulled::Fresh;
        tokio::select! {
            biased;
            _ = &mut shutdown_rx => {
                close_subscriber(&mut subscriber).await;
                return;
            }
            () = ctrl_c_fut => {
                close_subscriber(&mut subscriber).await;
                return;
            }
            sub_state = recv_subscriber_state(&mut state_rx) => {
                match sub_state {
                    Some(RealtimeChannelState::Live) => {
                        connect_grace_deadline = None;
                        set_mode(&mut mode, LiveMode::Live, None, &upd_tx);
                        next_poll = tokio::time::Instant::now() + config.live_safety_poll_interval;
                    }
                    Some(RealtimeChannelState::Down) => {
                        connect_grace_deadline = None;
                        set_mode(
                            &mut mode,
                            LiveMode::Polling,
                            Some("realtime connection lost".into()),
                            &upd_tx,
                        );
                        next_poll = tokio::time::Instant::now() + config.poll_interval;
                    }
                    Some(RealtimeChannelState::Connecting) => {}
                    None => {
                        state_rx = None;
                    }
                }
            }
            sub_event = recv_subscriber(&mut subscriber) => {
                match sub_event {
                    Some(change) => {
                        connect_grace_deadline = None;
                        set_mode(&mut mode, LiveMode::Live, None, &upd_tx);
                        next_poll = tokio::time::Instant::now() + config.live_safety_poll_interval;
                        pulled = pull_and_emit(
                            &target,
                            &mut last_snapshot,
                            LiveMode::Live,
                            UpdateSource::Push,
                            change.revision,
                            &upd_tx,
                            &mut shutdown_rx,
                        )
                        .await;
                    }
                    None => {
                        subscriber = None;
                        state_rx = None;
                        connect_grace_deadline = None;
                        set_mode(
                            &mut mode,
                            LiveMode::Polling,
                            Some("realtime connection closed".into()),
                            &upd_tx,
                        );
                        next_poll = tokio::time::Instant::now() + config.poll_interval;
                    }
                }
            }
            Some(sig) = grant_sig_rx.recv() => {
                match sig {
                    GrantSignal::Ok => {}
                    GrantSignal::Unavailable(reason) => {
                        close_subscriber(&mut subscriber).await;
                        state_rx = None;
                        connect_grace_deadline = None;
                        set_mode(&mut mode, LiveMode::Polling, Some(reason), &upd_tx);
                        next_poll = tokio::time::Instant::now() + config.poll_interval;
                    }
                    GrantSignal::Transient(reason) => {
                        if mode != Some(LiveMode::Polling) {
                            connect_grace_deadline = None;
                            set_mode(&mut mode, LiveMode::Polling, Some(reason), &upd_tx);
                            next_poll = tokio::time::Instant::now() + config.poll_interval;
                        }
                    }
                }
            }
            () = grace_fut => {
                connect_grace_deadline = None;
                if mode != Some(LiveMode::Live) {
                    set_mode(
                        &mut mode,
                        LiveMode::Polling,
                        Some("realtime socket did not connect in time".into()),
                        &upd_tx,
                    );
                    next_poll = tokio::time::Instant::now() + config.poll_interval;
                    pulled = pull_and_emit(
                        &target,
                        &mut last_snapshot,
                        LiveMode::Polling,
                        UpdateSource::Poll,
                        None,
                        &upd_tx,
                        &mut shutdown_rx,
                    )
                    .await;
                }
            }
            () = tokio::time::sleep_until(next_poll) => {
                let active_mode = mode.unwrap_or(LiveMode::Polling);
                let interval = match active_mode {
                    LiveMode::Live => config.live_safety_poll_interval,
                    LiveMode::Polling => config.poll_interval,
                };
                next_poll = tokio::time::Instant::now() + interval;
                pulled = pull_and_emit(
                    &target,
                    &mut last_snapshot,
                    active_mode,
                    UpdateSource::Poll,
                    None,
                    &upd_tx,
                    &mut shutdown_rx,
                )
                .await;
            }
        }
        match pulled {
            Pulled::Fresh => {}
            // Also while live: the change that was announced has not been read yet.
            Pulled::Failed => next_poll = tokio::time::Instant::now() + config.poll_interval,
            Pulled::Stopped => {
                close_subscriber(&mut subscriber).await;
                return;
            }
        }
    }
}

enum PreflightGrant {
    Grant(RealtimeGrantResponse),
    Unavailable(String),
    Transient(String),
    Shutdown,
}

async fn preflight_grant(
    api: &Arc<MeetingApiClient>,
    target: &GrantTarget,
    shutdown_rx: &mut oneshot::Receiver<()>,
) -> PreflightGrant {
    let api_clone = Arc::clone(api);
    let target_clone = target.clone();
    let handle = tokio::task::spawn_blocking(move || target_clone.mint_grant(&api_clone));
    let result = tokio::select! {
        biased;
        _ = shutdown_rx => return PreflightGrant::Shutdown,
        res = handle => res,
    };
    match result {
        Ok(Ok(grant)) => PreflightGrant::Grant(grant),
        Ok(Err(err)) if is_realtime_unavailable(&err) => {
            PreflightGrant::Unavailable(err.to_string())
        }
        Ok(Err(err)) => PreflightGrant::Transient(err.to_string()),
        Err(join_err) => PreflightGrant::Transient(join_err.to_string()),
    }
}

fn spawn_subscriber(
    ws_url: String,
    channel: String,
    preflight_grant: Option<AppRealtimeGrant>,
    api: Arc<MeetingApiClient>,
    target: GrantTarget,
    sig_tx: tokio_mpsc::UnboundedSender<GrantSignal>,
) -> RealtimeChannelSubscriber {
    let initial_grant = Arc::new(Mutex::new(preflight_grant));
    let config = RealtimeChannelConfig::new(ws_url, channel);
    RealtimeChannelSubscriber::spawn(config, move || {
        let initial_grant = Arc::clone(&initial_grant);
        let api = Arc::clone(&api);
        let target = target.clone();
        let sig_tx = sig_tx.clone();
        async move {
            if let Ok(mut guard) = initial_grant.lock()
                && let Some(cached) = guard.take()
            {
                return Ok(cached);
            }
            let result = tokio::task::spawn_blocking(move || target.mint_grant(&api))
                .await
                .map_err(|e| format!("grant task failed: {e}"))?;
            match result {
                Ok(grant) => {
                    let _ = sig_tx.send(GrantSignal::Ok);
                    Ok(AppRealtimeGrant::from(grant))
                }
                Err(err) => {
                    let msg = err.to_string();
                    if is_realtime_unavailable(&err) {
                        let _ = sig_tx.send(GrantSignal::Unavailable(msg.clone()));
                    } else {
                        let _ = sig_tx.send(GrantSignal::Transient(msg.clone()));
                    }
                    Err(msg)
                }
            }
        }
    })
}

async fn recv_subscriber(sub: &mut Option<RealtimeChannelSubscriber>) -> Option<ChannelChange> {
    match sub {
        Some(active) => active.recv().await,
        None => std::future::pending::<Option<ChannelChange>>().await,
    }
}

async fn recv_subscriber_state(
    state_rx: &mut Option<watch::Receiver<RealtimeChannelState>>,
) -> Option<RealtimeChannelState> {
    match state_rx {
        Some(rx) => rx.changed().await.ok().map(|()| *rx.borrow()),
        None => std::future::pending::<Option<RealtimeChannelState>>().await,
    }
}

async fn close_subscriber(sub: &mut Option<RealtimeChannelSubscriber>) {
    if let Some(active) = sub.take() {
        active.close().await;
    }
}

enum Pulled {
    Fresh,
    /// The snapshot may be out of date until the next pull.
    Failed,
    /// Shutdown fired or the receiver hung up.
    Stopped,
}

impl Pulled {
    fn failed(upd_tx: &mpsc::Sender<LiveUpdate>, message: String, ended: bool) -> Self {
        match upd_tx.send(LiveUpdate::Error { message, ended }) {
            Ok(()) => Self::Failed,
            Err(_) => Self::Stopped,
        }
    }
}

/// Pulls the latest snapshot and emits it when changed.
async fn pull_and_emit(
    target: &Arc<Mutex<WatchTarget>>,
    last_snapshot: &mut Option<LocalRunSnapshot>,
    mode: LiveMode,
    source: UpdateSource,
    revision: Option<i64>,
    upd_tx: &mpsc::Sender<LiveUpdate>,
    shutdown_rx: &mut oneshot::Receiver<()>,
) -> Pulled {
    let target_clone = Arc::clone(target);
    let handle = tokio::task::spawn_blocking(move || {
        let mut guard = target_clone
            .lock()
            .map_err(|_| ClientError::InvalidInput("watcher target lock poisoned".into()))?;
        guard.pull()
    });
    let res = tokio::select! {
        biased;
        _ = shutdown_rx => return Pulled::Stopped,
        res = handle => res,
    };
    match res {
        Ok(Ok(snap)) => {
            if last_snapshot.as_ref() == Some(&snap) {
                return Pulled::Fresh;
            }
            *last_snapshot = Some(snap.clone());
            let update = LiveUpdate::Snapshot {
                snapshot: Box::new(snap),
                mode,
                source,
                revision,
            };
            if upd_tx.send(update).is_err() {
                Pulled::Stopped
            } else {
                Pulled::Fresh
            }
        }
        Ok(Err(err)) => Pulled::failed(upd_tx, err.to_string(), is_ended(&err)),
        Err(join_err) => Pulled::failed(upd_tx, join_err.to_string(), false),
    }
}

/// Whether the meeting was deleted, its share link was revoked or access to it was refused.
fn is_ended(err: &ClientError) -> bool {
    matches!(err, ClientError::SignIn(_))
        || matches!(err.http_status(), Some(401 | 403 | 404 | 410))
}

fn set_mode(
    current: &mut Option<LiveMode>,
    next: LiveMode,
    reason: Option<String>,
    upd_tx: &mpsc::Sender<LiveUpdate>,
) {
    if *current != Some(next) {
        *current = Some(next);
        let _ = upd_tx.send(LiveUpdate::ModeChanged { mode: next, reason });
    }
}

/// Whether the server says it has no live updates at all. Any other refusal may pass, so the
/// subscriber keeps asking while polling fills in.
fn is_realtime_unavailable(err: &ClientError) -> bool {
    err.http_status() == Some(501) || err.problem_code() == Some("realtime_unavailable")
}

/// Merge an incremental `RunSnapshot` from `/api/v1/share/{token}?sinceSeq=...` into the
/// previously cached full `LocalRunSnapshot`.
pub(crate) fn merge_shared_snapshot(
    previous: Option<&LocalRunSnapshot>,
    incoming: RunSnapshot,
) -> LocalRunSnapshot {
    let mut events_by_id: HashMap<String, TimingEvent> = HashMap::new();
    if let Some(prev) = previous {
        for ev in &prev.events {
            events_by_id.insert(ev.id.clone(), ev.clone());
        }
    }
    for ev in incoming.events {
        events_by_id.insert(ev.id.clone(), ev);
    }
    let mut events: Vec<TimingEvent> = events_by_id.into_values().collect();
    events.sort_by(|a, b| {
        a.seq
            .cmp(&b.seq)
            .then_with(|| a.timestamp.cmp(&b.timestamp))
            .then_with(|| a.id.cmp(&b.id))
    });
    LocalRunSnapshot {
        run: incoming.run,
        events,
        notes: incoming.notes,
        roll_call: incoming.roll_call,
        ratings: incoming.ratings,
    }
}

// ── `done-when meeting follow` ───────────────────────────────────────────────

/// Options for `done-when meeting follow`.
#[derive(Debug, Clone)]
pub struct MeetingFollowOptions {
    pub run_id: Option<String>,
    pub share: Option<String>,
    pub no_push: bool,
    pub once: bool,
    pub until_finished: bool,
    pub poll_interval: Duration,
    pub tz: Option<String>,
}

/// NDJSON payload emitted per snapshot or update by `done-when meeting follow --json`.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingFollowEvent {
    pub event: String,
    pub run_id: String,
    pub mode: LiveMode,
    pub source: UpdateSource,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub realtime_url: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub revision: Option<i64>,
    pub change_seq: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub active_path: Option<String>,
    pub completed_count: usize,
    pub total_checkable: usize,
    pub events_count: usize,
    pub notes_count: usize,
    pub finished: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub new_events: Vec<TimingEvent>,
    pub run: MeetingRun,
    pub events: Vec<TimingEvent>,
    pub notes: Vec<RunNote>,
}

/// NDJSON payload emitted when transport mode transitions mid-stream.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MeetingFollowModeEvent {
    pub event: String,
    pub run_id: String,
    pub mode: LiveMode,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub realtime_url: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}

/// Run `done-when meeting follow` for an owner run or public `--share` link.
pub fn follow_run(
    ctx: &Context,
    options: &MeetingFollowOptions,
    json: bool,
    out: &mut dyn Write,
    err: &mut dyn Write,
) -> CliResult<()> {
    follow_run_with_shutdown(ctx, options, ShutdownMode::ExplicitOrCtrlC, json, out, err)
}

/// Internal entry point allowing tests to select `ShutdownMode::ExplicitOnly`.
pub fn follow_run_with_shutdown(
    ctx: &Context,
    options: &MeetingFollowOptions,
    shutdown_mode: ShutdownMode,
    json: bool,
    out: &mut dyn Write,
    err: &mut dyn Write,
) -> CliResult<()> {
    let tz = parse_tz(options.tz.as_deref())?;
    let (initial_snap, target, grant_api) = load_follow_target(ctx, options)?;
    let run_id = initial_snap.run.id.clone();

    let realtime_ws_url = if options.no_push {
        None
    } else {
        ctx.realtime_ws_url().ok()
    };

    if options.once || (options.until_finished && initial_snap.run.completed_at.is_some()) {
        let ev = build_follow_event(
            "snapshot",
            &initial_snap,
            LiveMode::Polling,
            UpdateSource::Initial,
            None,
            None,
            Vec::new(),
        )?;
        write_follow_event(&ev, &initial_snap, tz, json, out)?;
        return Ok(());
    }

    let connect_grace = options
        .poll_interval
        .clamp(Duration::from_millis(250), DEFAULT_CONNECT_GRACE);
    let mut watcher_cfg = LiveWatcherConfig::new(realtime_ws_url.clone(), !options.no_push);
    watcher_cfg.poll_interval = options.poll_interval;
    watcher_cfg.connect_grace = connect_grace;
    watcher_cfg.shutdown_mode = shutdown_mode;

    let watcher =
        MeetingLiveWatcher::spawn(target, grant_api, Some(initial_snap.clone()), watcher_cfg);

    let mut current_mode = LiveMode::Polling;
    let mut buffered_update: Option<LiveUpdate> = None;
    let mode_wait = connect_grace + Duration::from_millis(200);
    match watcher.rx.recv_timeout(mode_wait) {
        Ok(LiveUpdate::ModeChanged { mode, .. }) => {
            current_mode = mode;
        }
        Ok(other) => {
            buffered_update = Some(other);
        }
        Err(mpsc::RecvTimeoutError::Timeout | mpsc::RecvTimeoutError::Disconnected) => {}
    }

    let mut sink = FollowSink {
        run_id: &run_id,
        realtime_ws_url: &realtime_ws_url,
        current_mode,
        seen_event_ids: initial_snap.events.iter().map(|e| e.id.clone()).collect(),
        until_finished: options.until_finished,
        tz,
        json,
        out,
        err,
    };

    let initial_ev = build_follow_event(
        "snapshot",
        &initial_snap,
        sink.current_mode,
        UpdateSource::Initial,
        (sink.current_mode == LiveMode::Live)
            .then(|| realtime_ws_url.clone())
            .flatten(),
        None,
        Vec::new(),
    )?;
    write_follow_event(&initial_ev, &initial_snap, sink.tz, sink.json, sink.out)?;

    if let Some(pending) = buffered_update
        && sink.handle(pending)?
    {
        watcher.close();
        return Ok(());
    }

    while let Ok(update) = watcher.rx.recv() {
        if sink.handle(update)? {
            watcher.close();
            return Ok(());
        }
    }

    watcher.close();
    Ok(())
}

struct FollowSink<'a> {
    run_id: &'a str,
    realtime_ws_url: &'a Option<String>,
    current_mode: LiveMode,
    seen_event_ids: HashSet<String>,
    until_finished: bool,
    tz: Tz,
    json: bool,
    out: &'a mut dyn Write,
    err: &'a mut dyn Write,
}

impl FollowSink<'_> {
    fn handle(&mut self, update: LiveUpdate) -> CliResult<bool> {
        match update {
            LiveUpdate::ModeChanged { mode, reason } => {
                if self.current_mode != mode {
                    self.current_mode = mode;
                    write_mode_event(
                        self.run_id,
                        mode,
                        self.realtime_ws_url.as_deref(),
                        reason,
                        self.json,
                        self.out,
                    )?;
                }
                Ok(false)
            }
            LiveUpdate::Snapshot {
                snapshot,
                mode,
                source,
                revision,
            } => {
                let snapshot = *snapshot;
                self.current_mode = mode;
                let mut new_events = Vec::new();
                for ev in &snapshot.events {
                    if self.seen_event_ids.insert(ev.id.clone()) {
                        new_events.push(ev.clone());
                    }
                }
                let event_name = if snapshot.run.completed_at.is_some() {
                    "finished"
                } else {
                    "update"
                };
                let follow_ev = build_follow_event(
                    event_name,
                    &snapshot,
                    mode,
                    source,
                    (mode == LiveMode::Live)
                        .then(|| self.realtime_ws_url.clone())
                        .flatten(),
                    revision,
                    new_events,
                )?;
                write_follow_event(&follow_ev, &snapshot, self.tz, self.json, self.out)?;
                Ok(self.until_finished && snapshot.run.completed_at.is_some())
            }
            LiveUpdate::Error {
                message,
                ended: true,
            } => Err(CliError::Usage(format!("stopped following: {message}"))),
            LiveUpdate::Error { message, .. } => {
                let _ = writeln!(self.err, "done-when: live refresh warning: {message}");
                Ok(false)
            }
        }
    }
}

fn load_follow_target(
    ctx: &Context,
    options: &MeetingFollowOptions,
) -> CliResult<(LocalRunSnapshot, WatchTarget, Arc<MeetingApiClient>)> {
    if let Some(raw_share) = options.share.as_deref() {
        let token = parse_share_token(raw_share)?;
        require_host(ctx, raw_share)?;
        let api = ctx.public_meeting_api_client();
        let snap = api.get_shared_run(&token, None)?;
        let last_seq = snap.events.iter().map(|e| e.seq).max().unwrap_or(0);
        let local = merge_shared_snapshot(None, snap);
        let run_id = local.run.id.clone();
        let grant_api = Arc::new(ctx.public_meeting_api_client());
        let target = WatchTarget::SharedRun {
            share_token: token,
            run_id,
            api,
            last_seq,
            cached_snapshot: Some(Box::new(local.clone())),
        };
        return Ok((local, target, grant_api));
    }

    let mut sync = ctx.meeting_sync_client()?;
    let snap = load_run_snapshot(&mut sync, options.run_id.as_deref())?;
    let run_id = snap.run.id.clone();
    let grant_api = Arc::new(ctx.meeting_api_client()?);
    let target = WatchTarget::OwnerRun { run_id, sync };
    Ok((snap, target, grant_api))
}

fn build_follow_event(
    event_name: &str,
    snap: &LocalRunSnapshot,
    mode: LiveMode,
    source: UpdateSource,
    realtime_url: Option<String>,
    revision: Option<i64>,
    new_events: Vec<TimingEvent>,
) -> CliResult<MeetingFollowEvent> {
    let template = materialize_for_run(
        &snap.run.resolved_template_yaml,
        snap.roll_call.as_ref().map(|r| &r.data),
        &snap.run.id,
        snap.run.duration_minutes,
    )?;
    let total_checkable: usize = template
        .sections
        .iter()
        .map(|s| s.checkable_items().len())
        .sum();
    let completed_count = to_core_events(&snap.events)
        .map(|evs| get_completed_paths(&evs).len())
        .unwrap_or(0);

    Ok(MeetingFollowEvent {
        event: event_name.to_owned(),
        run_id: snap.run.id.clone(),
        mode,
        source,
        realtime_url,
        revision,
        change_seq: snap.run.change_seq,
        active_path: snap.run.active_path.clone(),
        completed_count,
        total_checkable,
        events_count: snap.events.len(),
        notes_count: snap.notes.len(),
        finished: snap.run.completed_at.is_some(),
        completed_at: snap.run.completed_at,
        new_events,
        run: snap.run.clone(),
        events: snap.events.clone(),
        notes: snap.notes.clone(),
    })
}

fn write_follow_event(
    ev: &MeetingFollowEvent,
    snap: &LocalRunSnapshot,
    tz: Tz,
    json: bool,
    out: &mut dyn Write,
) -> CliResult<()> {
    if json {
        let line = serde_json::to_string(ev).map_err(|e| CliError::Usage(e.to_string()))?;
        writeln!(out, "{line}")?;
        out.flush()?;
        return Ok(());
    }

    let mode_label = match (&ev.mode, &ev.realtime_url) {
        (LiveMode::Live, Some(url)) => format!("mode: live ({url})"),
        (LiveMode::Live, None) => "mode: live".to_owned(),
        (LiveMode::Polling, _) => "mode: polling".to_owned(),
    };
    let active = ev.active_path.as_deref().unwrap_or("-");

    if ev.source == UpdateSource::Initial {
        let title = materialize_for_run(
            &snap.run.resolved_template_yaml,
            snap.roll_call.as_ref().map(|r| &r.data),
            &snap.run.id,
            snap.run.duration_minutes,
        )
        .map(|t| t.title)
        .unwrap_or_else(|_| snap.run.template_id.clone());
        writeln!(out, "Following {title} ({})", ev.run_id)?;
        writeln!(
            out,
            "{mode_label} · Active: {active} · Done: {}/{} · Events: {} · Notes: {}{}",
            ev.completed_count,
            ev.total_checkable,
            ev.events_count,
            ev.notes_count,
            if ev.finished { " · finished" } else { "" }
        )?;
        out.flush()?;
        return Ok(());
    }

    let ts = snap
        .run
        .completed_at
        .unwrap_or(snap.run.updated_at)
        .with_timezone(&tz)
        .format("%H:%M:%S %Z");
    let event_summary = if ev.new_events.is_empty() {
        String::new()
    } else {
        let joined = ev
            .new_events
            .iter()
            .map(|e| format!("{} {}", e.event_type, e.path))
            .collect::<Vec<_>>()
            .join(", ");
        format!(" · {joined}")
    };
    writeln!(
        out,
        "[{ts}] {} ({}, {mode_label}, seq {}){event_summary} · Active: {active} · Done: {}/{}",
        ev.event,
        ev.source.as_str(),
        ev.change_seq,
        ev.completed_count,
        ev.total_checkable
    )?;
    out.flush()?;
    Ok(())
}

fn write_mode_event(
    run_id: &str,
    mode: LiveMode,
    realtime_url: Option<&str>,
    reason: Option<String>,
    json: bool,
    out: &mut dyn Write,
) -> CliResult<()> {
    if json {
        let payload = MeetingFollowModeEvent {
            event: "mode".to_owned(),
            run_id: run_id.to_owned(),
            mode,
            realtime_url: (mode == LiveMode::Live)
                .then(|| realtime_url.map(ToOwned::to_owned))
                .flatten(),
            reason,
        };
        let line = serde_json::to_string(&payload).map_err(|e| CliError::Usage(e.to_string()))?;
        writeln!(out, "{line}")?;
        out.flush()?;
        return Ok(());
    }
    let detail = match (mode, realtime_url, reason) {
        (LiveMode::Live, Some(url), _) => format!("live ({url})"),
        (LiveMode::Live, None, _) => "live".to_owned(),
        (LiveMode::Polling, _, Some(r)) => format!("polling ({r})"),
        (LiveMode::Polling, _, None) => "polling".to_owned(),
    };
    writeln!(out, "[mode] {detail}")?;
    out.flush()?;
    Ok(())
}

/// Extract a meeting share token from either a bare token (`shr_...`) or a share URL
/// (`https://done-when.custd.dev/meet/<token>` or `/share/<token>`).
pub fn parse_share_token(raw: &str) -> CliResult<String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err(CliError::Usage("share token cannot be empty".to_owned()));
    }
    if let Some(link) = parse_link(trimmed)
        && matches!(link.kind, None | Some(ItemKind::Meeting))
    {
        if link.access == Some(Access::Owner) {
            return Err(CliError::Usage(
                "that is an owner link, which can change the meeting; give its share link"
                    .to_owned(),
            ));
        }
        return Ok(link.token);
    }
    if let Some(rest) = trimmed
        .strip_prefix("https://")
        .or_else(|| trimmed.strip_prefix("http://"))
    {
        let without_query = rest.split(['?', '#']).next().unwrap_or(rest);
        let path = without_query
            .split_once('/')
            .map(|(_, p)| p.trim_end_matches('/'))
            .unwrap_or("");
        if let Some(tok) = path
            .strip_prefix("meet/")
            .or_else(|| path.strip_prefix("share/"))
            .or_else(|| path.strip_prefix("api/v1/share/"))
            && !tok.is_empty()
            && !tok.contains('/')
            && tok
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        {
            return Ok(tok.to_owned());
        }
    }
    Err(CliError::Usage(format!(
        "invalid meeting share token or URL: {trimmed}"
    )))
}

/// Parse `--poll-interval <secs>` accepting positive integer or fractional seconds (0.1..=3600).
pub fn parse_poll_interval(raw: &str) -> Result<Duration, String> {
    let secs: f64 = raw
        .trim()
        .parse()
        .map_err(|_| format!("invalid poll interval `{raw}`: expected seconds (e.g. 2)"))?;
    if !secs.is_finite() || secs <= 0.0 {
        return Err("poll interval must be greater than 0 seconds".to_owned());
    }
    let dur = Duration::from_secs_f64(secs);
    if dur < MIN_POLL_INTERVAL {
        return Err("poll interval must be at least 0.1 seconds".to_owned());
    }
    if dur > MAX_POLL_INTERVAL {
        return Err("poll interval must be at most 3600 seconds".to_owned());
    }
    Ok(dur)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_share_tokens_and_urls() {
        assert_eq!(parse_share_token("shr_abc-123").unwrap(), "shr_abc-123");
        assert_eq!(
            parse_share_token("https://done-when.custd.dev/meet/shr_xyz").unwrap(),
            "shr_xyz"
        );
        assert_eq!(
            parse_share_token("http://127.0.0.1:8080/meet/shr_xyz?foo=1").unwrap(),
            "shr_xyz"
        );
        assert_eq!(
            parse_share_token("https://done-when.custd.dev/share/shr_xyz").unwrap(),
            "shr_xyz"
        );
        let owner = parse_share_token("https://done-when.custd.dev/edit/meet#own_1").unwrap_err();
        assert!(owner.to_string().contains("owner link"));
        assert!(!owner.to_string().contains("own_1"));
        assert!(parse_share_token("").is_err());
        assert!(parse_share_token("two words").is_err());
        assert!(parse_share_token("https://done-when.custd.dev/c/not-a-meeting").is_err());
    }

    #[test]
    fn parses_poll_interval_seconds() {
        assert_eq!(parse_poll_interval("2").unwrap(), Duration::from_secs(2));
        assert_eq!(
            parse_poll_interval("0.25").unwrap(),
            Duration::from_millis(250)
        );
        assert!(parse_poll_interval("0").is_err());
        assert!(parse_poll_interval("-1").is_err());
        assert!(parse_poll_interval("0.01").is_err());
        assert!(parse_poll_interval("abc").is_err());
    }
}
