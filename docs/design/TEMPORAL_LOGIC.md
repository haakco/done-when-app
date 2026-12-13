<!-- Provenance: copied from alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff (docs/design/TEMPORAL_LOGIC.md). -->

# Temporal Logic

> Lifecycle and persistence rules: [NATIVE_CORRECTNESS.md](NATIVE_CORRECTNESS.md).
> Zero-weight clarification: 2026-11-06.


How Meeting HUD attributes, tracks, and re-allocates time. This document is the philosophy; `RAIL.md` covers how the rail visualises this state, and `Sources/MeetingHUDCore/Pacing/Pacing.swift` is the implementation.

---

## No time goes unrecorded

For every instant that a meeting is running, that instant must be attributed to exactly one leaf in the meeting tree. There is no "idle time" bucket. Three rules enforce this:

1. **Every section has a synthetic `section` item of `kind: 'item'`** at `items[0]`. Parsing inserts it automatically; it is not declared in the YAML.
2. **A new run seeds the first leaf no later than now.** Replay extends its ownership back to a backdated start and clips it at a future scheduled start. There is no gap between the meeting start and attributed time.
3. **The active leaf cannot be unset while the meeting is running.** Switching to a different leaf records `deactivated` for the previous leaf at the same instant as `activated` for the new one — adjacency is enforced by construction.

A completed run (the user clicks Done) stops recording further time. Until then, time flows to the selected leaf or its section discussion during a completion transition. Equal-time events retain insertion order.

## Time is computed from events, never stored

`Pacing.swift` derives elapsed times by replaying the event log within `[startedAt, completedAt ?? now]`. There is no persistent "elapsed counter" anywhere; everything is recomputed from `(events, now, startedAt)`. The events are the source of truth, and they are append-only.

This means:
- Changing `startedAt` clips or extends replayed ownership; stored events are unchanged.
- Late-arriving events (in principle — we don't queue any) would also recompute consistently.
- Editing or deleting an event is unsupported by design; corrections go through new events (e.g., `deactivated` + `activated` to "rewind").

## Allocation is recomputed every tick

The pacing module re-derives all allocations on every `tick()` from the live `remainingMs`. There is no "lock in" of a section's budget at any moment except completion.

The model:
- `totalMs = template.durationMinutes × 60_000`.
- `elapsedMs = now − startedAt`, clamped to ≥ 0.
- `remainingMs = max(0, totalMs − elapsedMs)`.
- Each incomplete section gets a share of `remainingMs` proportional to its `weight`:

  `section.futureShareMs = (section.weight / Σ incomplete weights) × remainingMs`

- The section's **claim** on the timeline (what `pacing.sections[i].allocatedMs` returns) is `elapsedMs + futureShareMs` for incomplete sections and `elapsedMs` for complete ones.

`weight: 0` is valid for a capture section that should reserve no future time.
Its claim equals its elapsed time, including zero when unused, regardless of
completion. If all incomplete weights are zero, all future shares are zero and
the unused rail remainder stays neutral. Equalisation changes only
positive weights to one, preserving zero-weight capture sections.

Because `futureShareMs` is computed from the live remaining clock, every section's claim "breathes" with time. If one section is running long, others see their share shrink in real time without any explicit "rebalance" step. The same logic handles the case where a section completes — its weight drops out of the denominator and the freed time naturally redistributes.

## How completed work locks in

When a section is complete (all its checkable leaves are completed), its weight is removed from future allocations and `allocatedMs` becomes `elapsedMs`. Discussion-only sections use their synthetic section leaf as the completion control. Completed sections receive no future share, but their elapsed total can grow if discussion continues there before Done.

Within an incomplete section, completed todos similarly lock to their elapsed time. They no longer participate in the section's future-share distribution.

## Incomplete todos share a pool, within a section

An incomplete section's incomplete checkable leaves (todos, or the synthetic leaf of a discussion-only section) share a pool: `futureShareMs` plus the time already spent inside incomplete todos. Non-checkable discussion items do not receive future shares — their claim on the timeline is purely their elapsed time.

The pool is distributed by **water-filling**: every incomplete todo's claim is `max(elapsedMs, λ)`, where the waterline `λ` is chosen so the claims sum exactly to the pool. Consequences:

- A todo under the waterline claims `λ` — the same block height as its untouched siblings. As time flows into it, its elapsed grows but its claim **holds steady**: the time it consumes comes out of its own future portion, not out of new territory. (Exactly constant when its section is the only incomplete one; with several incomplete sections the waterline breathes slowly as the remaining clock redistributes.)
- Once a todo's elapsed exceeds the waterline, its claim is its elapsed time — it grows with the clock, and the remaining todos' waterline drops accordingly.
- In overtime the pool collapses to the elapsed time already spent: untouched todos claim zero and overrun todos claim exactly their elapsed.

This is intentional: when one todo overruns, the visualisation makes the cost visible by compressing the still-to-come todos — but until then, time flowing through a todo fills a fixed block rather than inflating it.

Which todo is *active* (selected in the UI) does not enter the allocation at all; activity only determines where elapsed time accrues via the event log.

## Banked time

Separate from the breathing dynamic allocations, `pacing.bankedMs` keeps a stable meeting-wide ledger against the *original* plan:

- A completed todo deposits `originalAllocatedMs − elapsedMs` (negative if it ran over).
- An incomplete todo withdraws any elapsed beyond its original — so a todo running over its budget drains the bank live, 1:1 with the clock.
- Items never touch the bank; their overhead is socialised via `remainingMs` only.

The bank is therefore constant while the current todo is within its original budget, no matter how the dynamic claims breathe. Because the ledger is meeting-wide, it is displayed once, in the header, as `X:XX banked` / `X:XX borrowed`. The active row's timing readout stages its colour on the same ledger: muted while within the original allocation, amber once over the original but still in credit, red once the bank is spent.

## Overtime

A meeting enters overtime when `elapsedMs > totalMs`. At that point `remainingMs = 0` and all future shares collapse. Incomplete sections still have non-zero `allocatedMs` equal to their `elapsedMs`. The rail reflects this — sections sum to more than `totalMs` and the renderer shows an overtime overlay.

Editing the end time increases the run duration and can pull the meeting back out of overtime; allocations are recomputed from the same event log.
