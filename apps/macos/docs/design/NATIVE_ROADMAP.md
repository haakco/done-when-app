# Native macOS direction — 2026-11-01

Status: future design notes, **not implemented**. Swift is the intended primary development direction. Keep the compact HUD, but use standard macOS windows and commands for setup, history and analysis. These notes capture the user's ideas; they do not authorize executing scripts or deleting existing runs.

## Meeting library and explicit start

The current selector starts or resumes a run as a side effect of choosing a template. Opening the app can create an unwanted meeting, and changing meeting type happens with a clock already running. This produces abandoned, half-started records.

Proposed flow:

1. A top-level library window shows meeting definitions and existing runs, with unfinished runs clearly visible.
2. Cmd-N opens a new-meeting setup window. Choose the meeting type, review its start/end and attendance, then explicitly begin.
3. Selecting or previewing a template creates no run and starts no timer. Cancelling setup creates no history record.
4. Begin creates exactly one run and opens its compact HUD. An explicit actual/nominal start can still be backdated for a meeting already in progress.
5. Each open meeting window owns its own run, selection, focus and clock. Reopening a run focuses its existing window rather than duplicating it.
6. Completed runs open as historical records. Unfinished runs offer Resume and an explicit disposition; do not silently discard or finish them.

This replaces the current load-starts-run behavior. Decide the final labels and whether start is a button or default setup action when implementing.

Implementation direction: typed SwiftUI window scenes keyed by run ID, a lightweight setup model separate from persisted runs, and scene-scoped commands/focus. The existing app-wide store and NotificationCenter keyboard broadcast are unsuitable for independent windows. Keep one repository service for workspace access; give each HUD its own observable session model. No need to replace SQLite with SwiftData merely to obtain native windows.

## Meeting-start preparation

Optional per-template startup action: launch Linear and Monday and open relevant Confluence pages before the retro. Prefer declarative application/URL lists for common cases; support an explicit user-configured script where needed.

The November 6 request specifies a YAML-configured script with an explicit Run button on an agenda step ([#2](https://github.com/alchemyst/meeting_hud/issues/2)). Loading, previewing or restoring a meeting must not execute it. Show failure/output without losing the meeting. Define retry and working-directory behavior when implementing.

## Completion and summary handoff

Replace the plain printed export path with a compact file affordance: document icon/name, click to open, Show in Finder, and Copy Summary. Copy is especially useful because the immediate next step is usually pasting the summary into Granola.

Use NSWorkspace to open/reveal files and NSPasteboard for copying. Copy the generated summary, not its pathname. Keep the closed HUD small; a separate summary window can provide preview and follow-up actions. Decide plain Markdown versus rich-text clipboard behavior during implementation. Ensure export filenames distinguish two runs with the same scheduled start.

## Roll call

Use the template's participant roster as the starting list. At setup/meeting start, uncheck absent people. Exclude them from subsequent participant-generated agenda lists and randomization.

Attendance belongs to the run, not the template. Persist the attendance snapshot and preserve deterministic ordering for that run. Changes to attendance after work has begun need explicit handling so existing timing and notes remain accessible, rather than silently deleting completed work or changing identities.

## History, summary statistics and cleanup

Provide a native history/stats window across instances of a meeting: planned/actual duration, section/item time, completion and attendance where available. Label older/incomplete data honestly; unfinished runs are not evidence of many hours of discussion.

The top-level library should surface unfinished/possibly abandoned runs with their start, last recorded activity, notes, completion progress and status. Support inspection, selection and deletion of old runs, with an explicit review of what will be removed and recoverability/backup. Decide whether exports are retained independently of DB deletion. Do not automatically delete runs based only on age or missing completedAt.

Before cleanup, produce an inventory distinguishing untouched auto-created runs, runs with activity, and runs containing notes. No live DB cleanup was performed in the November 1 correctness work.

## Small native simplifications

- Direct note bindings to the local repository avoid delayed saves crossing run boundaries. Implemented as a correctness fix on November 1.
- Native alerts for failed keyboard exports keep errors visible. Implemented on November 1.
- Setup, template choice, history and statistics belong in ordinary windows, allowing the HUD header to shrink without redesigning the agenda or rail.
- Use window-scoped commands and focus rather than a global key monitor and broadcast notifications when adding multi-window support.
- Prefer standard Buttons/Toggle controls and accessibility actions where they can replace nested tap gestures without changing the visual treatment; verify pointer and keyboard behavior together.
- Keep the normalized pacing/layout model as independent domain logic.

## Suggested order

First stabilize current-run timing and note ownership (November 1 fixes). Next implement the library/setup/run-window boundary to stop creating unwanted history. Then summary handoff and roll call, followed by startup actions and history/statistics/cleanup. This is a proposed sequence, not authorization to implement the deferred features now.
