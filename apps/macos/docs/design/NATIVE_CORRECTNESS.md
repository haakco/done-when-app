# Native correctness decisions — 2026-11-01

The native app follows these lifecycle and persistence rules. When an existing workspace first opens, SQLite seeds its latest-instance pointer from creation order. Creating an instance updates the pointer. Deleting that instance clears it so older unfinished history stays archived. Instance deletion removes its notes, timing events and run in one transaction. Exported Markdown files are independent copies.

## Run bounds and attribution

Pacing and export share a single-owner event replay clipped to `[startedAt, completedAt ?? now]`. Activation transfers ownership; completion/deactivation sends ownership to that section's discussion leaf until the next activation. Before start, elapsed is zero. Changing the start does not mutate any event. Moving it earlier extends the initial owner's interval; moving it later clips earlier spans. Initial future activations created by legacy clients are treated as the baseline preceding user navigation.

SQLite events are read in insertion order, with stable timestamp ordering inside timing replay. Equal-timestamp events therefore retain their action order. The run duration overrides the template default on every restore. Readable YAML snapshots are used when resuming and browsing history. A missing or unreadable snapshot, including a pre-YAML Markdown definition, falls back to the current template. In all cases a genuinely new run reads the current template file.

Completed runs use completedAt for both pacing and export. Historical selection is allowed to inspect notes, but timing, completion, schedule, note and spin-off writes are blocked. Finish is idempotent. CompletedAt is the authoritative stop boundary, including old logs with unclosed activation spans.

## Completion and unused time

A section with no todos uses its synthetic section leaf as a checkable discussion item. A positive section weight gives it a future budget; `weight: 0` gives the section no future share, so it occupies only recorded elapsed time and can remain incomplete. Other non-checkable leaves still consume elapsed time without receiving future shares.

Completing the final agenda item focuses Done and transfers ongoing wrap-up time to section discussion. The clock stops only on explicit Done. Once all positive-weight sections are complete, there are no future claims: unused time is the neutral remainder of the rail. Consequently I1 (claims sum to duration) applies only while unfinished positive-weight sections remain; I2 and I3 continue to hold. Completed section totals can increase when the user continues discussion there, although completed todo spans stay closed until explicitly reactivated.

## Notes and exports

Native TextEditor uses a direct binding with synchronous local persistence and a captured run ID. There is no pending debounce to lose at close/export or carry into another run. Closed runs are read-only.

New native exports include all section time, synthetic-section notes, declared discussion items and their notes. Legacy section-path notes are retained. Multiline item notes are blockquoted line by line. Old exports remain untouched.

## Visual meanings

Section/todo claim geometry remains dynamic and proportional. The baseline comparison is the current configured duration and weights, not a permanently stored original plan. Editing duration or equalizing weights deliberately replans that comparison. Equalisation preserves zero weights and sets positive weights to one. An immutable run-start baseline would require a separate design/schema decision.

Active overdue sections use red styling over their whole claim; skipped incomplete sections use amber. The selected leaf retains a blue outline matching agenda selection even inside an overdue section. Todo overflow is amber while the meeting bank is positive, red when exhausted, matching the row readout. Paragraph clicks select section discussion. The neutral unused region after all work completes is not an unrecorded-time gap.

## Scope and verification

The native app is the sole implementation. Regression tests use temporary workspaces and an injected clock, covering restored duration/completion, start edits across transitions and reloads, pre-start selection, final completion, notes across runs, snapshots and discussion-only sections. Native window/focus acceptance remains a separate manual check.
