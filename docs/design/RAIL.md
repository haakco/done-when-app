<!-- Provenance: copied from alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff (docs/design/RAIL.md). -->

# Progress Rail Design

> Lifecycle and persistence rules: [NATIVE_CORRECTNESS.md](NATIVE_CORRECTNESS.md).
> Zero-weight and selection clarification: 2026-11-06.


The narrow vertical strip on the right edge of the HUD. This document covers the rail's visual model and rendering rules. For the time-attribution and allocation philosophy that the rail visualises, see `TEMPORAL_LOGIC.md`.

---

## Part 1 — Informational philosophy

### The rail is a [0, 1] coordinate system

The rail's vertical extent maps to the meeting's duration: position `0` is `startedAt`, position `1` is `startedAt + durationMinutes`. Every visual element is positioned in this normalised space; `computeRailLayout` produces fractional coordinates, and `ProgressRailView` multiplies them by the current rail height. The rail is therefore window-size-invariant by construction.

### Two readings on one axis

The rail carries two interlocking views, both at the same scale:

**As a clock.** A white horizontal line ("now") marks `elapsedMs / totalMs`. At meeting start it sits at the top; at the scheduled end it sits at the bottom. In overtime it clamps to the bottom and a red overlay grows further.

**As an allocation budget.** The rail is divided vertically into section bands. Each band's height is the section's *claim* on the timeline: how much time the section gets, in total, from the meeting's perspective right now.

### The rail and the section list show the same numbers

A section's tooltip in the list reads `49m`; the section's band on the rail is exactly `49 × scale_factor` pixels tall. Any divergence between the two is a bug. The list and the rail are different projections of the same pacing state, not separate data sources.

---

## Part 2 — Invariants

These are the invariants enforced by `computeRailLayout` and asserted by `RailInvariantTests.swift`.

**I1 — Sections tile the rail (in non-overtime).**
`Σ sections[i].allocatedMs = totalMs`. Section bands are contiguous and ordered.
This requires at least one incomplete section with positive weight.
Otherwise claims cover elapsed time and the unused remainder stays neutral.

**I2 — Leaves tile their section.**
Within each section, leaf claims sum to the section's claim. Leaves are contiguous, ordered, and stay inside their section's region.

**I3 — Filled pixels equal elapsed time.**
`Σ (fill.span + overFill.span) × totalMs = elapsedMs` across the whole rail.
This measures elapsed-fill slices, excluding section background tints and borders.

**I4 — Linear flow: fill coincides with now.**
If activity moves strictly forward (section item → t1 → t1 checked → t2 → t2 checked → next section, with no back-jumps) and no earlier block retains unspent allocation, the bottom of the last filled block sits exactly at the now-line. A capture section with `weight: 0` needs no completion to satisfy this condition: its claim equals its elapsed time.

I4 is a consequence of I3 plus contiguity. An earlier incomplete block with unspent allocation creates a gap before later fills, pushing the final filled edge beyond now by the total length of those gaps. This is allocation order, not extra elapsed time. The statement applies to the unclipped model; overtime is handled separately below.

---

## Part 3 — Rendering rules

These mirror `Sources/MeetingHUDCore/Pacing/RailLayout.swift` and
`Sources/MeetingHUD/ProgressRailView.swift`.

### Section claim

`pacing.sections[i].allocatedMs` is the section's claim. For complete sections this is `elapsedMs` (locked). For incomplete sections it is `elapsedMs + futureShareMs`. The view renders each section at `section.top × railHeight` with height `(section.bottom − section.top) × railHeight`.

A section with `weight: 0` reserves no future time: its claim is `elapsedMs`,
including zero when unused. Equalisation preserves zero weights.

Section background tints communicate status over the full claim. Light red on an
overdue section is intentional and may extend past now. The selected leaf's blue
outline mirrors agenda selection, independently of overdue/overrun fill colours.

### Leaf claim

Each leaf's claim is computed in `Pacing.swift` (`TodoAllocation.allocatedMs`) and read directly by `RailLayout.swift`:

- Non-checkable discussion item: `claim = elapsedMs`; no future share.
- A section without todos uses its synthetic discussion leaf as a checkable item, receiving future share only when its section has positive weight.
- Completed todo: `claim = elapsedMs` (locked at completion).
- Incomplete todo: `claim = max(elapsedMs, λ)`, where `λ` is the water-fill level over the section's incomplete-todo pool (`futureShareMs + Σ elapsed of incomplete todos`). See `TEMPORAL_LOGIC.md` for the water-fill model.

By construction, the sum of leaf claims within a section equals the section's claim, so sub-blocks tile their section region exactly — and an in-progress todo's block holds a constant height while its fill rises through it, growing only once the todo overruns the waterline.

### Fill

A leaf's fill height equals its `elapsedMs`, unconditionally — including todos that were touched and then deselected without completing. The fill is anchored to the top of its block, growing downward. Claims never drop below elapsed, so the fill always fits inside its block; it reaches 100% of the block exactly when the leaf is at or over its waterline.

### Flat view geometry

Section bands and leaf blocks are siblings in a top-aligned `ZStack`. Every
position and height uses the same rail height, avoiding nested percentage
calculations that could leave gaps within sections.

### Overtime

In overtime, `nowLine > 1` and section claims may sum to > 1. The renderer clamps the now-line position to `100%` for display and renders a red overlay growing upward from the bottom proportional to `min(50%, overtimeMs / totalMs × 100%)`.
