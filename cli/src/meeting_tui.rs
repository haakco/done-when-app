//! Interactive Ratatui HUD TUI for running a meeting with live pacing, rail strip, notes,
//! spin-offs, in-memory weight equalisation, and offline-first sync.

use std::collections::HashSet;
use std::io::{self, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, mpsc};
use std::thread;
use std::time::{Duration, Instant};

use chrono::{DateTime, Local, Utc};
use chrono_tz::Tz;
use done_when_client::dto::{AppendEventItem, MeetingRun, RunNote, TimingEvent};
use done_when_client::{LocalRunSnapshot, SyncClient};
use done_when_core::{
    ItemKind, MeetingTemplate, PaceStatus, PacingState, RailLayout, compute_pacing,
    compute_rail_layout, format_duration, get_completed_paths, get_pace_status,
};
use ratatui::Frame;
use ratatui::crossterm::event::{
    self, DisableBracketedPaste, EnableBracketedPaste, Event, KeyCode, KeyEvent, KeyEventKind,
    KeyModifiers,
};
use ratatui::crossterm::execute;
use ratatui::layout::{Constraint, Layout, Rect};
use ratatui::style::{Color, Modifier, Style};
use ratatui::text::{Line, Span};
use ratatui::widgets::{Block, Borders, Paragraph, Wrap};
use uuid::Uuid;

use crate::context::Context;
use crate::error::{CliError, CliResult};
use crate::meeting::{
    build_finish_summary, load_run_snapshot, materialize_for_run, parse_tz, to_core_events,
};
use crate::meeting_live::{
    LiveMode, LiveUpdate, LiveWatcherConfig, MeetingLiveWatcher, UpdateSource, WatchTarget,
};
use crate::signals;

const TICK_INTERVAL: Duration = Duration::from_millis(250);
/// How long closing the HUD waits for just-saved work to be sent.
const EXIT_FLUSH_WAIT: Duration = Duration::from_secs(5);
const FINISHED_MESSAGE: &str = "Meeting already finished";

/// Display timezone for HUD wall-clock times (system local by default, or explicit IANA zone).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DisplayTz {
    Local,
    Named(Tz),
}

impl DisplayTz {
    pub fn parse(raw: Option<&str>) -> CliResult<Self> {
        match raw {
            None => Ok(Self::Local),
            Some(name) => Ok(Self::Named(parse_tz(Some(name))?)),
        }
    }

    pub fn format_time(self, dt: DateTime<Utc>) -> String {
        match self {
            Self::Local => dt.with_timezone(&Local).format("%H:%M").to_string(),
            Self::Named(tz) => dt.with_timezone(&tz).format("%H:%M").to_string(),
        }
    }

    pub fn format_clock(self, dt: DateTime<Utc>) -> String {
        match self {
            Self::Local => dt.with_timezone(&Local).format("%H:%M:%S %:z").to_string(),
            Self::Named(tz) => dt.with_timezone(&tz).format("%H:%M:%S %Z").to_string(),
        }
    }
}

/// Sync state displayed in the HUD footer.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SyncStatus {
    Synced,
    Pending(usize),
    Offline(usize),
    Parked(usize),
}

impl SyncStatus {
    fn from_counts(pending: usize, parked: usize, online: bool) -> Self {
        if parked > 0 {
            Self::Parked(parked)
        } else if pending == 0 {
            Self::Synced
        } else if online {
            Self::Pending(pending)
        } else {
            Self::Offline(pending)
        }
    }

    pub fn label(self) -> String {
        match self {
            Self::Synced => "synced".to_owned(),
            Self::Pending(n) => format!("pending: {n}"),
            Self::Offline(n) => format!("offline (pending: {n})"),
            Self::Parked(n) => format!("refused/parked: {n}"),
        }
    }
}

/// Command sent from the UI thread to the background HTTP sync worker.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SyncCommand {
    Flush,
    Shutdown,
}

/// Status update emitted by the background HTTP sync worker back to the UI thread.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SyncUpdate {
    pub flushed: usize,
    pub remaining: usize,
    pub parked: usize,
    pub online: bool,
    pub last_error: Option<String>,
}

/// Handle to a background sync worker thread that drains the SQLite outbox over HTTP
/// without blocking TUI input when the server stalls.
pub struct SyncWorkerHandle {
    pub tx: mpsc::Sender<SyncCommand>,
    pub rx: mpsc::Receiver<SyncUpdate>,
}

impl SyncWorkerHandle {
    /// Spawn a background worker owning its own `SyncClient` over the same WAL SQLite DB.
    pub fn spawn(mut worker_sync: SyncClient) -> Self {
        let (cmd_tx, cmd_rx) = mpsc::channel::<SyncCommand>();
        let (upd_tx, upd_rx) = mpsc::channel::<SyncUpdate>();
        let _ = thread::Builder::new()
            .name("done-when-tui-sync".to_owned())
            .spawn(move || {
                while let Ok(cmd) = cmd_rx.recv() {
                    if cmd == SyncCommand::Shutdown {
                        break;
                    }
                    // Coalesce bursty flush triggers while a flush is about to start.
                    let mut shutdown_after = false;
                    while let Ok(next) = cmd_rx.try_recv() {
                        if next == SyncCommand::Shutdown {
                            shutdown_after = true;
                        }
                    }
                    let update = match worker_sync.flush_outbox() {
                        Ok(report) => SyncUpdate {
                            flushed: report.flushed,
                            remaining: report.remaining,
                            parked: report.parked,
                            online: report.online,
                            last_error: report.last_error,
                        },
                        Err(err) => SyncUpdate {
                            flushed: 0,
                            remaining: worker_sync.pending_outbox_count().unwrap_or(0),
                            parked: worker_sync.parked_outbox_count().unwrap_or(0),
                            online: !err.is_network(),
                            last_error: Some(err.to_string()),
                        },
                    };
                    if upd_tx.send(update).is_err() || shutdown_after {
                        break;
                    }
                }
            });
        Self {
            tx: cmd_tx,
            rx: upd_rx,
        }
    }

    /// Trigger an asynchronous flush without blocking.
    pub fn trigger_flush(&self) {
        let _ = self.tx.send(SyncCommand::Flush);
    }

    /// Send what is still waiting and stop the worker, giving up after `wait`.
    pub fn flush_and_stop(self, wait: Duration) {
        let deadline = Instant::now() + wait;
        let _ = self.tx.send(SyncCommand::Flush);
        let _ = self.tx.send(SyncCommand::Shutdown);
        // The worker drops its sender when it is done.
        while self
            .rx
            .recv_timeout(deadline.saturating_duration_since(Instant::now()))
            .is_ok()
        {}
    }
}

/// Active text-capture mode in the HUD footer.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum InputMode {
    Note {
        /// The note as it was when the editor opened; later changes to it are a conflict.
        edited: Option<(String, i64)>,
        path: Option<String>,
        buffer: String,
    },
    SpinOff {
        path: Option<String>,
        buffer: String,
    },
}

/// One selectable leaf item row in the agenda pane.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LeafRow {
    pub section_index: usize,
    pub section_slug: String,
    pub path: String,
    pub title: String,
    pub kind: ItemKind,
    pub is_checkable: bool,
}

/// Pure, testable state for the live Meeting HUD terminal UI.
pub struct HudApp {
    pub run: MeetingRun,
    pub template: MeetingTemplate,
    original_weights: Vec<f64>,
    pub equalised_weights: bool,
    pub events: Vec<TimingEvent>,
    pub notes: Vec<RunNote>,
    pub selected: usize,
    pub input_mode: Option<InputMode>,
    pub sync_status: SyncStatus,
    pub live_mode: Option<LiveMode>,
    pub message: Option<String>,
    pub tz: DisplayTz,
    pub finished: bool,
    rows: Vec<LeafRow>,
    roll_call: Option<done_when_client::dto::RunRollCall>,
    ratings: Vec<done_when_client::dto::RunRating>,
    sync_tx: Option<mpsc::Sender<SyncCommand>>,
}

impl HudApp {
    /// Build a `HudApp` from a loaded run snapshot and initial outbox count.
    pub fn from_snapshot(
        snap: LocalRunSnapshot,
        tz: DisplayTz,
        pending_ops: usize,
    ) -> CliResult<Self> {
        let template = materialize_for_run(
            &snap.run.resolved_template_yaml,
            snap.roll_call.as_ref().map(|r| &r.data),
            &snap.run.id,
            snap.run.duration_minutes,
        )?;
        let original_weights = template.sections.iter().map(|s| s.weight).collect();
        let rows = collect_rows(&template);
        let selected = snap
            .run
            .active_path
            .as_deref()
            .and_then(|active| rows.iter().position(|r| r.path == active))
            .unwrap_or(0);
        let finished = snap.run.completed_at.is_some();

        Ok(Self {
            run: snap.run,
            template,
            original_weights,
            equalised_weights: false,
            events: snap.events,
            notes: snap.notes,
            selected,
            input_mode: None,
            sync_status: SyncStatus::from_counts(pending_ops, 0, true),
            live_mode: None,
            message: None,
            tz,
            finished,
            rows,
            roll_call: snap.roll_call,
            ratings: snap.ratings,
            sync_tx: None,
        })
    }

    /// Attach a background sync worker channel so HTTP flushes never block TUI input.
    pub fn set_sync_channel(&mut self, tx: mpsc::Sender<SyncCommand>) {
        self.sync_tx = Some(tx);
    }

    /// Apply any completed background sync updates without blocking.
    pub fn poll_sync_updates(&mut self, rx: &mpsc::Receiver<SyncUpdate>) {
        while let Ok(update) = rx.try_recv() {
            self.sync_status =
                SyncStatus::from_counts(update.remaining, update.parked, update.online);
            if self.input_mode.is_some() {
                continue;
            }
            if update.parked > 0 {
                self.message = Some(format!(
                    "{} change(s) refused/parked{}",
                    update.parked,
                    update
                        .last_error
                        .as_deref()
                        .map(|e| format!(": {e}"))
                        .unwrap_or_default()
                ));
            } else if !update.online {
                self.message = Some(format!("Offline — {} pending", update.remaining));
            } else if update.flushed > 0 {
                self.message = Some(format!("Synced {} op(s)", update.flushed));
            }
        }
    }

    /// Merge a remote snapshot received from the live watcher into the HUD state without
    /// disrupting any active note/spin-off input buffer or in-memory weight equalisation.
    pub fn apply_remote_snapshot(&mut self, snap: LocalRunSnapshot) {
        if self.finished && snap.run.completed_at.is_none() {
            // Read before the meeting was finished here; a finished meeting never reopens.
            return;
        }
        let template_changed = snap.run.resolved_template_yaml != self.run.resolved_template_yaml
            || snap.roll_call != self.roll_call
            || snap.run.duration_minutes != self.run.duration_minutes;

        if template_changed
            && let Ok(mut template) = materialize_for_run(
                &snap.run.resolved_template_yaml,
                snap.roll_call.as_ref().map(|r| &r.data),
                &snap.run.id,
                snap.run.duration_minutes,
            )
        {
            self.original_weights = template.sections.iter().map(|s| s.weight).collect();
            if self.equalised_weights {
                for section in &mut template.sections {
                    section.weight = 1.0;
                }
            }
            self.rows = collect_rows(&template);
            self.template = template;
            self.selected = self.selected.min(self.rows.len());
        }

        self.finished = snap.run.completed_at.is_some();
        self.run = snap.run;
        self.events = snap.events;
        self.notes = snap.notes;
        self.roll_call = snap.roll_call;
        self.ratings = snap.ratings;
    }

    /// Drain live updates pushed by [`MeetingLiveWatcher`] without blocking TUI input.
    pub fn poll_live_updates(&mut self, rx: &mpsc::Receiver<LiveUpdate>) {
        while let Ok(update) = rx.try_recv() {
            match update {
                LiveUpdate::ModeChanged { mode, .. } => {
                    self.live_mode = Some(mode);
                }
                LiveUpdate::Snapshot {
                    snapshot,
                    mode,
                    source,
                    ..
                } => {
                    self.live_mode = Some(mode);
                    self.apply_remote_snapshot(*snapshot);
                    if self.input_mode.is_none() && source == UpdateSource::Push {
                        self.message = Some("Live update received".to_owned());
                    }
                }
                LiveUpdate::Error { .. } => {}
            }
        }
    }

    /// Handle one crossterm terminal event (key press or bracketed paste).
    /// Returns `true` when the HUD should exit.
    pub fn handle_event(&mut self, ev: Event, now: DateTime<Utc>, sync: &mut SyncClient) -> bool {
        match ev {
            Event::Key(key) => self.handle_key(key, now, sync),
            Event::Paste(text) => {
                self.handle_paste(&text);
                false
            }
            _ => false,
        }
    }

    /// Insert pasted text into the active note/spin-off buffer without firing shortcuts.
    /// When not editing text, pasted text is ignored so shortcuts are never triggered.
    pub fn handle_paste(&mut self, text: &str) {
        let Some(InputMode::Note { buffer, .. } | InputMode::SpinOff { buffer, .. }) =
            &mut self.input_mode
        else {
            return;
        };
        let normalized = text.replace("\r\n", "\n").replace('\r', "\n");
        for ch in normalized.chars() {
            match ch {
                '\t' => buffer.push(' '),
                '\n' => buffer.push(ch),
                _ if ch.is_control() => {}
                _ => buffer.push(ch),
            }
        }
    }

    pub fn rows(&self) -> &[LeafRow] {
        &self.rows
    }

    /// Active leaf path from the latest timing event, falling back to `run.active_path`.
    pub fn active_path(&self) -> Option<&str> {
        self.run.active_path.as_deref()
    }

    /// Current row count including the trailing Done row.
    fn total_rows(&self) -> usize {
        self.rows.len() + 1
    }

    /// Handle one keyboard event. Returns `true` when the HUD should exit.
    pub fn handle_key(&mut self, key: KeyEvent, now: DateTime<Utc>, sync: &mut SyncClient) -> bool {
        if key.kind != KeyEventKind::Press {
            return false;
        }
        if key.code == KeyCode::Char('c') && key.modifiers.contains(KeyModifiers::CONTROL) {
            // F89: Save any in-progress note/spin-off durably to local storage/outbox before exit,
            // and stay open when that fails so the text is not lost.
            return self.save_open_input(sync);
        }

        if self.input_mode.is_some() {
            self.handle_input_key(key, sync);
            return false;
        }

        match key.code {
            KeyCode::Char('q') | KeyCode::Esc => return true,
            KeyCode::Char('j') | KeyCode::Down => {
                let max_idx = self.total_rows().saturating_sub(1);
                self.selected = (self.selected + 1).min(max_idx);
            }
            KeyCode::Char('k') | KeyCode::Up => {
                self.selected = self.selected.saturating_sub(1);
            }
            KeyCode::Char(' ') => self.handle_space(now, sync),
            KeyCode::Char('n') => self.open_note_editor(),
            KeyCode::Enter => {
                if self.selected >= self.rows.len() {
                    self.finish_meeting(now, sync);
                } else {
                    self.open_note_editor();
                }
            }
            KeyCode::Char('p') => self.open_spin_off_editor(),
            KeyCode::Char('r') => self.toggle_equalise_weights(),
            KeyCode::Char('s') => self.flush_sync(sync),
            _ => {}
        }
        false
    }

    fn handle_input_key(&mut self, key: KeyEvent, sync: &mut SyncClient) {
        match key.code {
            KeyCode::Esc => {
                self.input_mode = None;
                self.message = Some("Cancelled".to_owned());
            }
            KeyCode::Enter => {
                self.save_open_input(sync);
            }
            KeyCode::Backspace => {
                if let Some(InputMode::Note { buffer, .. } | InputMode::SpinOff { buffer, .. }) =
                    &mut self.input_mode
                {
                    buffer.pop();
                }
            }
            KeyCode::Char(ch) if !ch.is_control() => {
                if let Some(InputMode::Note { buffer, .. } | InputMode::SpinOff { buffer, .. }) =
                    &mut self.input_mode
                {
                    buffer.push(ch);
                }
            }
            _ => {}
        }
    }

    fn open_spin_off_editor(&mut self) {
        if self.finished {
            self.message = Some(FINISHED_MESSAGE.to_owned());
            return;
        }
        self.input_mode = Some(InputMode::SpinOff {
            path: self.rows.get(self.selected).map(|r| r.path.clone()),
            buffer: String::new(),
        });
        self.message = None;
    }

    fn open_note_editor(&mut self) {
        if self.finished {
            self.message = Some(FINISHED_MESSAGE.to_owned());
            return;
        }
        let path = self.rows.get(self.selected).map(|r| r.path.clone());
        let existing = self
            .notes
            .iter()
            .find(|n| n.kind == "item" && n.path == path);
        self.input_mode = Some(InputMode::Note {
            edited: existing.map(|n| (n.id.clone(), n.revision)),
            buffer: existing.map(|n| n.body.clone()).unwrap_or_default(),
            path,
        });
        self.message = None;
    }

    /// Saves the open editor and closes it; on failure it stays open with its text.
    /// Returns whether nothing is left to save.
    fn save_open_input(&mut self, sync: &mut SyncClient) -> bool {
        let Some(mode) = self.input_mode.take() else {
            return true;
        };
        match self.commit_input(&mode, sync) {
            Ok(()) => true,
            Err(err) => {
                self.input_mode = Some(mode);
                self.message = Some(format!("Not saved: {err}"));
                self.refresh_sync_status(sync, true);
                false
            }
        }
    }

    fn commit_input(&mut self, mode: &InputMode, sync: &mut SyncClient) -> CliResult<()> {
        let (path, kind, body, edited) = match mode {
            InputMode::Note {
                edited,
                path,
                buffer,
            } => {
                let trimmed = buffer.trim().to_owned();
                if trimmed.is_empty() {
                    self.message = Some("Note cancelled (empty)".to_owned());
                    return Ok(());
                }
                (path, "item", trimmed, edited.clone())
            }
            InputMode::SpinOff { path, buffer } => {
                let trimmed = buffer.trim().to_owned();
                if trimmed.is_empty() {
                    self.message = Some("Spin-off cancelled (empty)".to_owned());
                    return Ok(());
                }
                (path, "spin-off", trimmed, None)
            }
        };

        let is_edit = edited.is_some();
        let (note_id, revision) = edited.unwrap_or_else(|| (Uuid::new_v4().to_string(), 0));
        let saved =
            sync.save_note_local(&self.run.id, &note_id, revision, path.clone(), kind, &body)?;
        let label = if kind == "spin-off" {
            "Spin-off saved"
        } else if is_edit && saved.id != note_id {
            "The note changed while you typed; yours is saved as a second note"
        } else {
            "Note saved"
        };
        if let Some(slot) = self.notes.iter_mut().find(|n| n.id == saved.id) {
            *slot = saved;
        } else {
            self.notes.push(saved);
        }
        self.message = Some(label.to_owned());
        self.trigger_background_sync(sync);
        Ok(())
    }

    fn handle_space(&mut self, now: DateTime<Utc>, sync: &mut SyncClient) {
        if self.finished {
            self.message = Some(FINISHED_MESSAGE.to_owned());
            return;
        }
        if self.selected >= self.rows.len() {
            self.finish_meeting(now, sync);
            return;
        }

        let completed = self.completed_paths();
        let row = self.rows[self.selected].clone();
        let mut to_record = Vec::new();

        if row.is_checkable && !completed.contains(&row.path) {
            to_record.push(AppendEventItem {
                id: Uuid::new_v4().to_string(),
                path: row.path.clone(),
                event_type: "completed".to_owned(),
                timestamp: now,
            });
        }

        let next_incomplete = self
            .rows
            .iter()
            .enumerate()
            .skip(self.selected + 1)
            .find(|(_, r)| r.is_checkable && !completed.contains(&r.path) && r.path != row.path)
            .map(|(idx, _)| idx);

        if let Some(next_idx) = next_incomplete {
            let next_path = self.rows[next_idx].path.clone();
            to_record.push(AppendEventItem {
                id: Uuid::new_v4().to_string(),
                path: next_path.clone(),
                event_type: "activated".to_owned(),
                timestamp: now,
            });
            self.selected = next_idx;
            self.run.active_path = Some(next_path);
        } else {
            self.selected = self.rows.len();
        }

        if to_record.is_empty() {
            self.message = Some("All items complete — press Space to finish".to_owned());
            return;
        }

        match sync.record_events_local(&self.run.id, to_record) {
            Ok(updated_events) => {
                self.events = updated_events;
                if let Some(run) = sync.store().get_run(&self.run.id).ok().flatten() {
                    if let Ok(dur) = u32::try_from(run.duration_minutes)
                        && dur > 0
                    {
                        self.template.duration_minutes = dur;
                    }
                    self.run = run;
                }
                self.message = Some(format!("Completed {}", row.title));
                self.trigger_background_sync(sync);
            }
            Err(err) => {
                self.message = Some(format!("Could not record event: {err}"));
                self.refresh_sync_status(sync, !err.is_network());
            }
        }
    }

    fn finish_meeting(&mut self, now: DateTime<Utc>, sync: &mut SyncClient) {
        if self.finished {
            self.message = Some(FINISHED_MESSAGE.to_owned());
            return;
        }
        let snap = LocalRunSnapshot {
            run: self.run.clone(),
            events: self.events.clone(),
            notes: self.notes.clone(),
            roll_call: self.roll_call.clone(),
            ratings: self.ratings.clone(),
        };
        let summary = match build_finish_summary(&snap, now) {
            Ok(s) => s,
            Err(err) => {
                self.message = Some(format!("Could not compute finish summary: {err}"));
                return;
            }
        };
        match sync.finish_run_local(&self.run.id, Some(now), summary) {
            Ok(finished) => {
                self.run = finished;
                self.finished = true;
                self.message = Some("Meeting finished".to_owned());
                self.trigger_background_sync(sync);
            }
            Err(err) => {
                self.message = Some(format!("Finish failed: {err}"));
                self.refresh_sync_status(sync, !err.is_network());
            }
        }
    }

    /// Toggle equal section weights strictly in memory without persisting to DB or server.
    fn toggle_equalise_weights(&mut self) {
        self.equalised_weights = !self.equalised_weights;
        for (idx, section) in self.template.sections.iter_mut().enumerate() {
            if self.equalised_weights {
                section.weight = 1.0;
            } else if let Some(&original) = self.original_weights.get(idx) {
                section.weight = original;
            }
        }
        self.message = Some(if self.equalised_weights {
            "Weights equalised (in memory)".to_owned()
        } else {
            "Template weights restored".to_owned()
        });
    }

    fn trigger_background_sync(&mut self, sync: &SyncClient) {
        self.refresh_sync_status(sync, true);
        if let Some(tx) = &self.sync_tx {
            let _ = tx.send(SyncCommand::Flush);
        }
    }

    fn flush_sync(&mut self, sync: &mut SyncClient) {
        if let Some(tx) = &self.sync_tx {
            let _ = tx.send(SyncCommand::Flush);
            self.message = Some("Syncing…".to_owned());
            return;
        }
        match sync.flush_outbox() {
            Ok(report) => {
                self.sync_status =
                    SyncStatus::from_counts(report.remaining, report.parked, report.online);
                self.message = Some(if !report.online {
                    format!("Offline — {} pending", report.remaining)
                } else if report.parked > 0 {
                    format!("{} change(s) refused/parked", report.parked)
                } else if report.flushed > 0 {
                    format!("Synced {} op(s)", report.flushed)
                } else {
                    "Up to date".to_owned()
                });
            }
            Err(err) => {
                self.message = Some(format!("Sync failed: {err}"));
            }
        }
    }

    fn refresh_sync_status(&mut self, sync: &SyncClient, online: bool) {
        let pending = sync.pending_outbox_count().unwrap_or(0);
        let parked = sync.parked_outbox_count().unwrap_or(0);
        self.sync_status = SyncStatus::from_counts(pending, parked, online);
    }

    fn completed_paths(&self) -> HashSet<String> {
        to_core_events(&self.events)
            .map(|evs| get_completed_paths(&evs))
            .unwrap_or_default()
    }

    /// Compute pacing and rail layout at `now` using current (possibly equalised) weights.
    pub fn compute_view_state(&self, now: DateTime<Utc>) -> (PacingState, RailLayout) {
        let core_events = to_core_events(&self.events).unwrap_or_default();
        let completed = get_completed_paths(&core_events);
        let pacing = compute_pacing(
            &self.template,
            &core_events,
            &completed,
            now,
            self.run.started_at,
        );
        let rail = compute_rail_layout(&self.template, &pacing, self.active_path());
        (pacing, rail)
    }

    /// Render the HUD header, agenda pane, right-side vertical rail, and footer.
    pub fn render(&self, frame: &mut Frame, now: DateTime<Utc>) {
        let effective_now = self.run.completed_at.unwrap_or(now);
        let (pacing, rail) = self.compute_view_state(effective_now);
        let completed = self.completed_paths();

        let footer_height = if self.input_mode.is_some() { 5 } else { 3 };
        let [header_area, body_area, footer_area] = Layout::vertical([
            Constraint::Length(4),
            Constraint::Min(4),
            Constraint::Length(footer_height),
        ])
        .areas(frame.area());

        let [agenda_area, rail_area] =
            Layout::horizontal([Constraint::Min(24), Constraint::Length(14)]).areas(body_area);

        self.render_header(frame, header_area, &pacing, effective_now);
        self.render_agenda(frame, agenda_area, &pacing, &completed);
        self.render_rail(frame, rail_area, &rail);
        self.render_footer(frame, footer_area);
    }

    fn render_header(
        &self,
        frame: &mut Frame,
        area: Rect,
        pacing: &PacingState,
        now: DateTime<Utc>,
    ) {
        let banked_label = format_banked(pacing.banked_ms);
        let equal_tag = if self.equalised_weights {
            " · [equalised]"
        } else {
            ""
        };
        let done_tag = if self.finished { " · [finished]" } else { "" };
        let clock_label = self.tz.format_clock(now);
        let planned_end = self.run.started_at
            + chrono::Duration::minutes(i64::from(self.template.duration_minutes));
        let end_label = self.tz.format_time(planned_end);
        let text = format!(
            "{}{equal_tag}{done_tag} · {clock_label} · Ends {end_label}\nElapsed {} / {} · Remaining {} · {banked_label}",
            self.template.title,
            format_duration(pacing.elapsed_ms),
            format_duration(pacing.total_ms),
            format_duration(pacing.remaining_ms),
        );
        let block = Block::default().borders(Borders::ALL).title("Meeting HUD");
        frame.render_widget(
            Paragraph::new(text).block(block).wrap(Wrap { trim: true }),
            area,
        );
    }

    fn render_agenda(
        &self,
        frame: &mut Frame,
        area: Rect,
        pacing: &PacingState,
        completed: &HashSet<String>,
    ) {
        let mut lines: Vec<Line<'static>> = Vec::new();
        let mut row_idx = 0usize;
        let mut selected_line = 0usize;

        for (sec_idx, section) in self.template.sections.iter().enumerate() {
            let sec_alloc = pacing.sections.get(sec_idx);
            let sec_status = match sec_alloc {
                Some(a) if a.is_complete => "[done]",
                Some(a) if a.is_overdue => "[over]",
                _ => "[open]",
            };
            let sec_elapsed = sec_alloc.map_or(0.0, |a| a.elapsed_ms);
            lines.push(Line::from(vec![Span::styled(
                format!(
                    "== {} (w:{}) {} {}",
                    section.title,
                    format_weight_short(section.weight),
                    format_duration(sec_elapsed),
                    sec_status
                ),
                Style::default().add_modifier(Modifier::BOLD),
            )]));

            for item in &section.items {
                let is_selected = row_idx == self.selected;
                if is_selected {
                    selected_line = lines.len();
                }
                let marker = if is_selected { ">" } else { " " };
                let is_done = completed.contains(&item.path);
                let is_active = self.active_path() == Some(item.path.as_str());
                let glyph = match (item.kind, is_done) {
                    (ItemKind::Item, _) => "•",
                    (_, true) => "x",
                    (_, false) => " ",
                };
                let (elapsed_ms, alloc_ms) = pacing
                    .todo_allocations
                    .get(&item.path)
                    .map_or((0.0, 0.0), |a| (a.elapsed_ms, a.allocated_ms));
                let pace_word = if is_done {
                    "done"
                } else {
                    pace_label(get_pace_status(elapsed_ms, alloc_ms, is_active))
                };
                let note_count = self
                    .notes
                    .iter()
                    .filter(|n| n.path.as_deref() == Some(item.path.as_str()))
                    .count();
                let note_tag = if note_count > 0 {
                    format!(" [{note_count}n]")
                } else {
                    String::new()
                };
                let active_tag = if is_active { " *" } else { "" };
                let content = format!(
                    "{marker} [{glyph}] {}  {} [{pace_word}]{active_tag}{note_tag}",
                    item.title,
                    format_duration(elapsed_ms)
                );
                let style = if is_selected {
                    Style::default()
                        .fg(Color::Black)
                        .bg(Color::Cyan)
                        .add_modifier(Modifier::BOLD)
                } else if is_active {
                    Style::default().fg(Color::Yellow)
                } else {
                    Style::default()
                };
                lines.push(Line::from(Span::styled(content, style)));
                row_idx += 1;
            }
        }

        let done_selected = self.selected >= self.rows.len();
        if done_selected {
            selected_line = lines.len();
        }
        let done_marker = if done_selected { ">" } else { " " };
        let done_label = if self.finished {
            format!("{done_marker} [done] Meeting finished")
        } else {
            format!("{done_marker} [done] Finish meeting (Space)")
        };
        let done_style = if done_selected {
            Style::default()
                .fg(Color::Black)
                .bg(Color::Green)
                .add_modifier(Modifier::BOLD)
        } else {
            Style::default()
        };
        lines.push(Line::from(Span::styled(done_label, done_style)));

        let visible_rows = usize::from(area.height.saturating_sub(2)).max(1);
        let scroll_top = selected_line.saturating_sub(visible_rows.saturating_sub(1));
        let displayed: Vec<Line<'static>> = lines
            .into_iter()
            .skip(scroll_top)
            .take(visible_rows)
            .collect();

        let block = Block::default().borders(Borders::ALL).title("Agenda");
        frame.render_widget(Paragraph::new(displayed).block(block), area);
    }

    fn render_rail(&self, frame: &mut Frame, area: Rect, rail: &RailLayout) {
        let block = Block::default().borders(Borders::ALL).title("Rail");
        let inner = block.inner(area);
        frame.render_widget(block, area);

        let height = usize::from(inner.height);
        if height == 0 || inner.width == 0 {
            return;
        }
        let scale = rail.sections.last().map_or(1.0, |s| s.bottom).max(1.0);
        let now_row = ((rail.now_line / scale) * height as f64)
            .floor()
            .clamp(0.0, (height - 1) as f64) as usize;

        let mut lines = Vec::with_capacity(height);
        for row in 0..height {
            let norm = ((row as f64) + 0.5) / height as f64 * scale;
            let block_opt = rail
                .blocks
                .iter()
                .find(|b| norm >= b.top && norm < b.bottom);
            let cell = match block_opt {
                Some(b) if norm >= b.over_fill.top && norm < b.over_fill.bottom => "▓▓▓▓",
                Some(b) if norm >= b.fill.top && norm < b.fill.bottom => "████",
                Some(b) if b.is_complete => "▒▒▒▒",
                Some(_) => "░░░░",
                None => "····",
            };
            let sec_tag = rail
                .sections
                .iter()
                .find(|s| {
                    let top_row = ((s.top / scale) * height as f64) as usize;
                    row == top_row
                })
                .map(|s| s.slug.chars().take(4).collect::<String>())
                .unwrap_or_default();
            let now_mark = if row == now_row { ">" } else { " " };
            lines.push(Line::from(format!("{now_mark}{cell} {sec_tag}")));
        }

        frame.render_widget(Paragraph::new(lines), inner);
    }

    fn render_footer(&self, frame: &mut Frame, area: Rect) {
        let sync_label = match self.live_mode {
            Some(mode) => format!("{} · {}", mode.as_str(), self.sync_status.label()),
            None => self.sync_status.label(),
        };
        // An open editor shows a message only when its text could not be saved.
        let failure = self
            .message
            .as_deref()
            .map(|message| format!("{message}\n"))
            .unwrap_or_default();
        let text = match &self.input_mode {
            Some(InputMode::Note { path, buffer, .. }) => {
                let target = path.as_deref().unwrap_or("meeting");
                format!(
                    "{failure}Note ({target}): {buffer}_\nEnter Save · Esc Cancel · {sync_label}"
                )
            }
            Some(InputMode::SpinOff { path, buffer }) => {
                let target = path.as_deref().unwrap_or("meeting");
                format!(
                    "{failure}Spin-off ({target}): {buffer}_\nEnter Save · Esc Cancel · {sync_label}"
                )
            }
            None => {
                let hints =
                    "j/k Move · Space Done · n Note · p Spin-off · r Equalise · s Sync · q Quit";
                match &self.message {
                    Some(msg) => format!("{msg} · {sync_label}\n{hints}"),
                    None => format!("{sync_label}\n{hints}"),
                }
            }
        };
        let block = Block::default().borders(Borders::ALL);
        frame.render_widget(
            Paragraph::new(text).block(block).wrap(Wrap { trim: true }),
            area,
        );
    }
}

/// Launch the interactive Ratatui Meeting HUD terminal UI for `run_id` (or latest run).
pub fn run(ctx: &Context, run_id: Option<&str>, tz_raw: Option<&str>) -> CliResult<()> {
    let tz = DisplayTz::parse(tz_raw)?;
    let mut sync = ctx.meeting_sync_client()?;
    let snap = load_run_snapshot(&mut sync, run_id)?;
    let pending = sync.pending_outbox_count()?;
    let parked = sync.parked_outbox_count()?;
    let mut app = HudApp::from_snapshot(snap.clone(), tz, pending)?;
    app.sync_status = SyncStatus::from_counts(pending, parked, true);

    let worker = SyncWorkerHandle::spawn(ctx.meeting_sync_client()?);
    app.set_sync_channel(worker.tx.clone());
    if pending > 0 {
        worker.trigger_flush();
    }

    let live_watcher = if !app.finished {
        let watcher_sync = ctx.meeting_sync_client()?;
        let grant_api = Arc::new(ctx.meeting_api_client()?);
        let realtime_ws_url = ctx.realtime_ws_url().ok();
        let cfg = LiveWatcherConfig::new(realtime_ws_url, true);
        Some(MeetingLiveWatcher::spawn(
            WatchTarget::OwnerRun {
                run_id: app.run.id.clone(),
                sync: watcher_sync,
            },
            grant_api,
            Some(snap),
            cfg,
        ))
    } else {
        None
    };

    let stop = signals::stop_requested()?;
    let mut terminal = ratatui::try_init()?;
    let _ = execute!(io::stdout(), EnableBracketedPaste);
    let result = run_loop(
        &mut terminal,
        &mut app,
        &mut sync,
        &stop,
        &read_terminal_events()?,
        &worker.rx,
        live_watcher.as_ref().map(|w| &w.rx),
    );
    // A signal or a lost terminal ends the loop with the editor still open.
    let saved = app.save_open_input(&mut sync);
    let _ = execute!(io::stdout(), DisableBracketedPaste);
    let _ = ratatui::try_restore();
    if let Some(watcher) = live_watcher {
        watcher.shutdown();
    }
    if !saved {
        return Err(CliError::Usage(app.message.unwrap_or_default()));
    }
    if sync.pending_outbox_count()? > 0 {
        worker.flush_and_stop(EXIT_FLUSH_WAIT);
    }
    let waiting = sync.pending_outbox_count()?;
    if waiting > 0 {
        // The terminal may be gone, so a failed write is not an error of its own.
        let _ = writeln!(
            io::stderr(),
            "{waiting} change(s) are saved on this device only; `done-when meeting sync` sends them."
        );
    }
    result
}

/// Reads the terminal on its own thread. Reading from a terminal that was closed never returns,
/// and the HUD must still save its work then.
fn read_terminal_events() -> io::Result<mpsc::Receiver<io::Result<Event>>> {
    let (tx, rx) = mpsc::channel();
    thread::Builder::new()
        .name("done-when-tui-input".to_owned())
        .spawn(move || {
            loop {
                let ev = event::read();
                let failed = ev.is_err();
                if tx.send(ev).is_err() || failed {
                    break;
                }
            }
        })?;
    Ok(rx)
}

fn run_loop(
    terminal: &mut ratatui::DefaultTerminal,
    app: &mut HudApp,
    sync: &mut SyncClient,
    stop: &AtomicBool,
    terminal_rx: &mpsc::Receiver<io::Result<Event>>,
    sync_rx: &mpsc::Receiver<SyncUpdate>,
    live_rx: Option<&mpsc::Receiver<LiveUpdate>>,
) -> CliResult<()> {
    while !stop.load(Ordering::Relaxed) {
        app.poll_sync_updates(sync_rx);
        if let Some(rx) = live_rx {
            app.poll_live_updates(rx);
        }
        let now = sync.api().server_now();
        terminal.draw(|frame| app.render(frame, now))?;
        let ev = match terminal_rx.recv_timeout(TICK_INTERVAL) {
            Ok(ev) => ev?,
            Err(mpsc::RecvTimeoutError::Timeout) => continue,
            Err(mpsc::RecvTimeoutError::Disconnected) => break,
        };
        if app.handle_event(ev, sync.api().server_now(), sync) {
            break;
        }
    }
    Ok(())
}

fn collect_rows(template: &MeetingTemplate) -> Vec<LeafRow> {
    let mut rows = Vec::new();
    for (section_index, section) in template.sections.iter().enumerate() {
        let checkable_paths: HashSet<&str> = section
            .checkable_items()
            .into_iter()
            .map(|i| i.path.as_str())
            .collect();
        for item in &section.items {
            rows.push(LeafRow {
                section_index,
                section_slug: section.slug.clone(),
                path: item.path.clone(),
                title: item.title.clone(),
                kind: item.kind,
                is_checkable: checkable_paths.contains(item.path.as_str()),
            });
        }
    }
    rows
}

fn pace_label(status: PaceStatus) -> &'static str {
    match status {
        PaceStatus::Normal => "ok",
        PaceStatus::Amber => "warn",
        PaceStatus::Danger => "over",
        PaceStatus::Pulse => "pulse",
    }
}

fn format_banked(banked_ms: f64) -> String {
    if banked_ms >= 0.0 {
        format!("+{} banked", format_duration(banked_ms))
    } else {
        format!("-{} over", format_duration(-banked_ms))
    }
}

fn format_weight_short(weight: f64) -> String {
    if weight.is_finite() && weight.fract() == 0.0 {
        format!("{}", weight as i64)
    } else {
        format!("{weight:.1}")
    }
}

#[cfg(test)]
mod tests {
    use chrono::TimeZone;
    use done_when_client::dto::CreateRunRequest;
    use done_when_client::{LocalStore, MeetingApiClient};
    use ratatui::Terminal;
    use ratatui::backend::TestBackend;

    use super::*;

    const SAMPLE_YAML: &str = r#"title: Weekly Sync
durationMinutes: 30
sections:
  - slug: check-in
    title: Check-in
    weight: 3
    todos:
      - slug: wins
        title: Wins
      - slug: blockers
        title: Blockers
  - slug: wrap
    title: Wrap
    weight: 1
    todos:
      - slug: actions
        title: Actions
"#;

    fn press(code: KeyCode) -> KeyEvent {
        KeyEvent::new(code, KeyModifiers::NONE)
    }

    fn setup() -> Result<(HudApp, SyncClient, DateTime<Utc>), Box<dyn std::error::Error>> {
        let store = LocalStore::open_in_memory()?;
        // Unreachable port keeps tests fast and fully offline.
        let api = MeetingApiClient::with_timeout(
            "http://127.0.0.1:1",
            None,
            None,
            Duration::from_millis(50),
        );
        let mut sync = SyncClient::new(store, api);
        let started = Utc.with_ymd_and_hms(2026, 12, 1, 9, 0, 0).single();
        let started = match started {
            Some(dt) => dt,
            None => return Err("invalid sample date".into()),
        };
        let snap = sync.start_run(CreateRunRequest {
            id: "run-tui-test".to_owned(),
            template_id: "weekly".to_owned(),
            template_hash: "hash-1".to_owned(),
            resolved_template_yaml: SAMPLE_YAML.to_owned(),
            started_at: started,
            duration_minutes: 30,
            initial_event_id: "ev-init".to_owned(),
            initial_path: "check-in/wins".to_owned(),
            initial_timestamp: Some(started),
        })?;
        let pending = sync.pending_outbox_count()?;
        let app = HudApp::from_snapshot(snap, DisplayTz::Named(chrono_tz::UTC), pending)?;
        Ok((app, sync, started))
    }

    fn render_to_string(
        app: &HudApp,
        now: DateTime<Utc>,
    ) -> Result<String, Box<dyn std::error::Error>> {
        let backend = TestBackend::new(80, 24);
        let mut terminal = Terminal::new(backend)?;
        terminal.draw(|frame| app.render(frame, now))?;
        let buf = terminal.backend().buffer();
        let mut out = String::new();
        for y in 0..buf.area.height {
            for x in 0..buf.area.width {
                out.push_str(buf[(x, y)].symbol());
            }
            out.push('\n');
        }
        Ok(out)
    }

    #[test]
    fn navigation_and_space_complete_and_advance() -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        let wins_idx = app
            .rows()
            .iter()
            .position(|r| r.path == "check-in/wins")
            .ok_or("missing check-in/wins")?;
        let blockers_idx = app
            .rows()
            .iter()
            .position(|r| r.path == "check-in/blockers")
            .ok_or("missing check-in/blockers")?;
        let actions_idx = app
            .rows()
            .iter()
            .position(|r| r.path == "wrap/actions")
            .ok_or("missing wrap/actions")?;
        assert_eq!(app.selected, wins_idx);

        assert!(!app.handle_key(press(KeyCode::Char('j')), started, &mut sync));
        assert_eq!(app.selected, blockers_idx);
        assert!(!app.handle_key(press(KeyCode::Char('k')), started, &mut sync));
        assert_eq!(app.selected, wins_idx);

        let t1 = started + chrono::Duration::minutes(2);
        assert!(!app.handle_key(press(KeyCode::Char(' ')), t1, &mut sync));
        assert_eq!(app.selected, blockers_idx);
        assert!(app.completed_paths().contains("check-in/wins"));

        let t2 = started + chrono::Duration::minutes(5);
        assert!(!app.handle_key(press(KeyCode::Char(' ')), t2, &mut sync));
        assert_eq!(app.selected, actions_idx);
        assert!(app.completed_paths().contains("check-in/blockers"));

        let t3 = started + chrono::Duration::minutes(8);
        assert!(!app.handle_key(press(KeyCode::Char(' ')), t3, &mut sync));
        assert_eq!(app.selected, app.rows().len());
        assert!(app.completed_paths().contains("wrap/actions"));

        let t4 = started + chrono::Duration::minutes(9);
        assert!(!app.handle_key(press(KeyCode::Char(' ')), t4, &mut sync));
        assert!(app.finished);
        Ok(())
    }

    #[test]
    fn equalise_weights_is_in_memory_only() -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        let outbox_before = sync.pending_outbox_count()?;
        let yaml_before = app.run.resolved_template_yaml.clone();
        assert_eq!(app.template.sections[0].weight, 3.0);
        assert_eq!(app.template.sections[1].weight, 1.0);

        assert!(!app.handle_key(press(KeyCode::Char('r')), started, &mut sync));
        assert!(app.equalised_weights);
        assert_eq!(app.template.sections[0].weight, 1.0);
        assert_eq!(app.template.sections[1].weight, 1.0);
        assert_eq!(sync.pending_outbox_count()?, outbox_before);
        assert_eq!(app.run.resolved_template_yaml, yaml_before);
        let stored_run = sync.store().get_run(&app.run.id)?;
        assert_eq!(
            stored_run.map(|r| r.resolved_template_yaml),
            Some(yaml_before)
        );

        assert!(!app.handle_key(press(KeyCode::Char('r')), started, &mut sync));
        assert!(!app.equalised_weights);
        assert_eq!(app.template.sections[0].weight, 3.0);
        assert_eq!(app.template.sections[1].weight, 1.0);
        Ok(())
    }

    #[test]
    fn typing_in_note_and_spinoff_blocks_shortcuts_and_esc_cancels()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        let initial_selected = app.selected;
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut sync));
        assert!(matches!(app.input_mode, Some(InputMode::Note { .. })));

        // Every single-key shortcut must land in the text buffer instead of firing.
        for ch in ['j', 'k', 'r', 'p', 's', 'q', ' '] {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut sync));
        }
        assert_eq!(app.selected, initial_selected);
        assert!(!app.equalised_weights);
        assert!(!app.finished);
        match &app.input_mode {
            Some(InputMode::Note { buffer, .. }) => assert_eq!(buffer, "jkrpsq "),
            _ => return Err("expected note input mode".into()),
        }

        // Esc cancels without saving.
        assert!(!app.handle_key(press(KeyCode::Esc), started, &mut sync));
        assert!(app.input_mode.is_none());
        assert!(app.notes.is_empty());

        // Enter saves a spin-off note with shortcut characters intact.
        assert!(!app.handle_key(press(KeyCode::Char('p')), started, &mut sync));
        for ch in "follow up".chars() {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut sync));
        }
        assert!(!app.handle_key(press(KeyCode::Enter), started, &mut sync));
        assert!(app.input_mode.is_none());
        assert_eq!(app.notes.len(), 1);
        assert_eq!(app.notes[0].kind, "spin-off");
        assert_eq!(app.notes[0].body, "follow up");
        Ok(())
    }

    #[test]
    fn renders_header_agenda_rail_and_footer_sync_status() -> Result<(), Box<dyn std::error::Error>>
    {
        let (app, _sync, started) = setup()?;
        let now = started + chrono::Duration::minutes(5);
        let screen = render_to_string(&app, now)?;
        assert!(screen.contains("Weekly Sync"), "{screen}");
        assert!(screen.contains("Rail"), "{screen}");
        assert!(screen.contains("Wins"), "{screen}");
        assert!(screen.contains("[ok]"), "{screen}");
        assert!(screen.contains("pending:"), "{screen}");
        Ok(())
    }

    #[test]
    fn uses_run_duration_instead_of_template_default() -> Result<(), Box<dyn std::error::Error>> {
        let store = LocalStore::open_in_memory()?;
        let api = MeetingApiClient::with_timeout(
            "http://127.0.0.1:1",
            None,
            None,
            Duration::from_millis(50),
        );
        let mut sync = SyncClient::new(store, api);
        let started = Utc
            .with_ymd_and_hms(2026, 12, 1, 9, 0, 0)
            .single()
            .ok_or("invalid sample date")?;
        // SAMPLE_YAML declares durationMinutes: 30, but the run was created with 45 minutes.
        let snap = sync.start_run(CreateRunRequest {
            id: "run-duration-override".to_owned(),
            template_id: "weekly".to_owned(),
            template_hash: "hash-1".to_owned(),
            resolved_template_yaml: SAMPLE_YAML.to_owned(),
            started_at: started,
            duration_minutes: 45,
            initial_event_id: "ev-init".to_owned(),
            initial_path: "check-in/wins".to_owned(),
            initial_timestamp: Some(started),
        })?;
        let app = HudApp::from_snapshot(snap, DisplayTz::Named(chrono_tz::UTC), 1)?;
        let (pacing, _) = app.compute_view_state(started + chrono::Duration::minutes(5));
        assert_eq!(
            pacing.total_ms,
            45.0 * 60_000.0,
            "HUD pacing must use run.duration_minutes (45m), not template YAML default (30m)"
        );
        Ok(())
    }

    #[test]
    fn editing_existing_note_populates_buffer_and_preserves_text()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        // Create initial note on selected item.
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut sync));
        for ch in "initial".chars() {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut sync));
        }
        assert!(!app.handle_key(press(KeyCode::Enter), started, &mut sync));
        assert_eq!(app.notes.len(), 1);
        assert_eq!(app.notes[0].body, "initial");

        // Re-opening note editor must pre-populate existing note body.
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut sync));
        match &app.input_mode {
            Some(InputMode::Note { buffer, .. }) => {
                assert_eq!(buffer, "initial", "existing note text must be pre-loaded");
            }
            _ => return Err("expected note input mode".into()),
        }
        for ch in " updated".chars() {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut sync));
        }
        assert!(!app.handle_key(press(KeyCode::Enter), started, &mut sync));
        assert_eq!(app.notes.len(), 1);
        assert_eq!(app.notes[0].body, "initial updated");
        Ok(())
    }

    #[test]
    fn display_tz_defaults_to_system_local_and_header_renders_clock()
    -> Result<(), Box<dyn std::error::Error>> {
        assert_eq!(DisplayTz::parse(None)?, DisplayTz::Local);
        assert_eq!(
            DisplayTz::parse(Some("UTC"))?,
            DisplayTz::Named(chrono_tz::UTC)
        );
        let (app, _sync, started) = setup()?;
        let now = started + chrono::Duration::minutes(5);
        let screen = render_to_string(&app, now)?;
        assert!(screen.contains("09:05:00 UTC"), "{screen}");
        assert!(screen.contains("Ends 09:30"), "{screen}");
        Ok(())
    }

    #[test]
    fn f89_bracketed_paste_inserts_multiline_note_without_firing_shortcuts()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        let initial_selected = app.selected;

        // Pasting outside note mode must NOT trigger shortcuts like `q`, `j`, `r`, or ` `.
        assert!(!app.handle_event(Event::Paste("qjr ".to_owned()), started, &mut sync));
        assert_eq!(app.selected, initial_selected);
        assert!(!app.equalised_weights);
        assert!(!app.finished);

        // Open note editor and paste multi-line text containing shortcut chars (`q`, `j`, `r`, ` `).
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut sync));
        assert!(!app.handle_event(
            Event::Paste("line 1 with q j k\r\nline 2 with r s  space".to_owned()),
            started,
            &mut sync
        ));
        assert_eq!(app.selected, initial_selected);
        assert!(!app.equalised_weights);
        match &app.input_mode {
            Some(InputMode::Note { buffer, .. }) => {
                assert_eq!(buffer, "line 1 with q j k\nline 2 with r s  space");
            }
            _ => return Err("expected note input mode".into()),
        }
        assert!(!app.handle_key(press(KeyCode::Enter), started, &mut sync));
        assert_eq!(app.notes.len(), 1);
        assert_eq!(
            app.notes[0].body,
            "line 1 with q j k\nline 2 with r s  space"
        );
        Ok(())
    }

    #[test]
    fn f89_ctrl_c_flushes_in_progress_note_to_local_store_before_exiting()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, started) = setup()?;
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut sync));
        for ch in "urgent draft note".chars() {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut sync));
        }

        // Pressing Ctrl+C must exit AND persist the note locally in SQLite + outbox!
        let ctrl_c = KeyEvent::new(KeyCode::Char('c'), KeyModifiers::CONTROL);
        assert!(app.handle_key(ctrl_c, started, &mut sync));

        let stored_notes = sync.store().list_notes(&app.run.id)?;
        assert_eq!(stored_notes.len(), 1);
        assert_eq!(stored_notes[0].body, "urgent draft note");
        assert!(
            sync.pending_outbox_count()? >= 2,
            "note must be durably enqueued in outbox"
        );
        Ok(())
    }

    #[test]
    fn f89_background_sync_worker_keeps_tui_responsive_against_stalled_server()
    -> Result<(), Box<dyn std::error::Error>> {
        use std::net::TcpListener;
        use std::time::Instant;

        // Bind a TCP listener that accepts connections and stalls without responding.
        let listener = TcpListener::bind("127.0.0.1:0")?;
        let addr = listener.local_addr()?;
        let _stalled = thread::spawn(move || {
            if let Ok((_stream, _)) = listener.accept() {
                thread::sleep(Duration::from_secs(5));
            }
        });

        let dir = std::env::temp_dir().join(format!("done-when-f89-{}", Uuid::new_v4()));
        std::fs::create_dir_all(&dir)?;
        let db_path = dir.join("meetings.db");

        let started = Utc
            .with_ymd_and_hms(2026, 12, 1, 9, 0, 0)
            .single()
            .ok_or("invalid date")?;
        let base_url = format!("http://{addr}");

        let ui_store = LocalStore::open(&db_path)?;
        let ui_api = MeetingApiClient::with_timeout(&base_url, None, None, Duration::from_secs(20));
        let mut ui_sync = SyncClient::new(ui_store, ui_api);

        // Seed run directly into SQLite so setup doesn't wait on the stalled server.
        ui_sync.store().upsert_run(&MeetingRun {
            id: "run-stalled".to_owned(),
            template_id: "weekly".to_owned(),
            template_hash: "hash-1".to_owned(),
            resolved_template_yaml: SAMPLE_YAML.to_owned(),
            started_at: started,
            duration_minutes: 30,
            active_path: Some("check-in/wins".to_owned()),
            completed_at: None,
            change_seq: 1,
            finish_summary: None,
            created_at: started,
            updated_at: started,
        })?;
        let snap = ui_sync
            .load_local_run("run-stalled")?
            .ok_or("missing seeded run")?;
        let mut app = HudApp::from_snapshot(snap, DisplayTz::Named(chrono_tz::UTC), 0)?;

        let worker_store = LocalStore::open(&db_path)?;
        let worker_api =
            MeetingApiClient::with_timeout(&base_url, None, None, Duration::from_secs(3));
        let worker = SyncWorkerHandle::spawn(SyncClient::new(worker_store, worker_api));
        app.set_sync_channel(worker.tx.clone());

        // Trigger a Space completion + note save while the server is stalled: UI must stay instant!
        let t0 = Instant::now();
        assert!(!app.handle_key(press(KeyCode::Char(' ')), started, &mut ui_sync));
        assert!(!app.handle_key(press(KeyCode::Char('n')), started, &mut ui_sync));
        for ch in "fast note".chars() {
            assert!(!app.handle_key(press(KeyCode::Char(ch)), started, &mut ui_sync));
        }
        assert!(!app.handle_key(press(KeyCode::Enter), started, &mut ui_sync));
        let elapsed = t0.elapsed();
        assert!(
            elapsed < Duration::from_millis(500),
            "TUI input must never freeze on a stalled server (took {elapsed:?})"
        );
        assert_eq!(ui_sync.store().list_notes("run-stalled")?.len(), 1);
        let t0 = Instant::now();
        worker.flush_and_stop(Duration::from_millis(200));
        assert!(
            t0.elapsed() < Duration::from_secs(1),
            "leaving must not wait for a stalled server"
        );
        let _ = std::fs::remove_dir_all(&dir);
        Ok(())
    }

    fn open_draft(
        app: &mut HudApp,
        sync: &mut SyncClient,
        now: DateTime<Utc>,
        text: &str,
    ) -> Result<(), Box<dyn std::error::Error>> {
        assert!(!app.handle_key(press(KeyCode::Char('n')), now, sync));
        app.handle_paste(text);
        assert_eq!(buffer_of(app)?, text);
        Ok(())
    }

    fn buffer_of(app: &HudApp) -> Result<&str, Box<dyn std::error::Error>> {
        match &app.input_mode {
            Some(InputMode::Note { buffer, .. } | InputMode::SpinOff { buffer, .. }) => Ok(buffer),
            None => Err("no open editor".into()),
        }
    }

    #[test]
    fn text_that_cannot_be_saved_stays_in_the_open_editor() -> Result<(), Box<dyn std::error::Error>>
    {
        let (mut app, mut sync, now) = setup()?;
        let long = "x".repeat(512 * 1024 + 1);
        open_draft(&mut app, &mut sync, now, &long)?;
        let ctrl_c = KeyEvent::new(KeyCode::Char('c'), KeyModifiers::CONTROL);
        for key in [press(KeyCode::Enter), ctrl_c] {
            assert!(!app.handle_key(key, now, &mut sync), "must not exit");
            assert_eq!(buffer_of(&app)?.len(), long.len());
            assert!(render_to_string(&app, now)?.contains("Not saved"));
        }
        assert!(!app.handle_key(press(KeyCode::Backspace), now, &mut sync));
        assert!(app.handle_key(ctrl_c, now, &mut sync));
        assert_eq!(
            sync.store().list_notes(&app.run.id)?[0].body.len(),
            512 * 1024
        );
        Ok(())
    }

    #[test]
    fn a_finished_meeting_opens_no_editor_and_never_reopens()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, now) = setup()?;
        let before = sync.load_local_run(&app.run.id)?.ok_or("missing run")?;
        app.finish_meeting(now, &mut sync);
        app.apply_remote_snapshot(before);
        assert!(app.finished && app.run.completed_at.is_some());
        for key in ['n', 'p'] {
            assert!(!app.handle_key(press(KeyCode::Char(key)), now, &mut sync));
            assert!(app.input_mode.is_none());
            assert_eq!(app.message.as_deref(), Some(FINISHED_MESSAGE));
        }
        Ok(())
    }

    #[test]
    fn a_note_changed_elsewhere_while_typing_keeps_both_texts()
    -> Result<(), Box<dyn std::error::Error>> {
        let (mut app, mut sync, now) = setup()?;
        open_draft(&mut app, &mut sync, now, "first")?;
        assert!(!app.handle_key(press(KeyCode::Enter), now, &mut sync));

        assert!(!app.handle_key(press(KeyCode::Char('n')), now, &mut sync));
        app.handle_paste(" and mine");
        let note = app.notes[0].clone();
        sync.save_note_local(
            &app.run.id,
            &note.id,
            note.revision,
            note.path,
            "item",
            "theirs",
        )?;
        let snap = sync.load_local_run(&app.run.id)?.ok_or("missing run")?;
        app.apply_remote_snapshot(snap);
        assert!(!app.handle_key(press(KeyCode::Enter), now, &mut sync));

        let mut bodies: Vec<_> = sync
            .store()
            .list_notes(&app.run.id)?
            .into_iter()
            .map(|note| note.body)
            .collect();
        bodies.sort();
        assert_eq!(bodies, ["first and mine", "theirs"]);
        assert_eq!(app.notes.len(), 2);
        Ok(())
    }
}
