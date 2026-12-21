# Native rail counterexample — 2026-11-06

Initial replay evidence and the agreed follow-up are recorded below. Saved meeting
data and exports were not changed.

The screenshot can be reproduced from today's saved run. Two distinct effects
make shading extend past the white now-line: a small genuine displacement of
elapsed fill, and a much larger section background covering unspent allocation.

## Replay evidence

Read `meeting-hud.db` using SQLite `mode=ro`. Load the weekly-retro run starting
at 2026-11-06 15:17 SAST, its stored YAML snapshot, and timing events in insertion
order. Materialize participants using the run ID and apply the stored 60-minute
duration. Filter the event log to the screenshot time before deriving completion
state; using the meeting's eventual completed state would hide the problem.

The screenshot displays 25:26 elapsed and 34:33 remaining, so the replay uses
25:26.500 as a representative instant within that displayed second. The exact
capture millisecond is unknown. The stored weights and participant order match
the screenshot. At that instant:

| Quantity | Replay value |
| --- | ---: |
| Clock elapsed / sum of leaf fills | 25:26.500 / 25:26.500 |
| First section's actual elapsed | 0:35.045 |
| First section's remaining reserved time | 0:48.221 |
| Current leaf's actual elapsed | 0:50.994 |
| Current leaf's fill start | 25:23.727 |
| Current leaf's fill end | 26:14.721 |
| Retro section / current leaf claim end | 38:18.035 |
| Retro's unspent future share | 12:03.314 |

Rendering these values through the existing SwiftUI `ProgressRailView` with
`ImageRenderer` reproduces the screenshot's rail pattern, including the red
region below now. This is a static rendering reproduction, not a live interaction
or animation acceptance test.

## Cause 1: an earlier incomplete discussion retains a future claim

The first, non-productive-time section has no todos. Native
`MeetingSection.checkableItems` therefore makes its synthetic section item
checkable and budgeted. It is still unchecked in the screenshot and has no
completion event by the capture time.

`computePacing` distributes remaining time to every incomplete section, including
earlier sections that the user has already left. At the replay instant, incomplete
weights sum to 43, so this section reserves `2073.5 / 43 = 48.220930` seconds in
addition to its 35.045 seconds already spent.

`computeRailLayout` lays claims out in agenda order and anchors each elapsed fill
to its claim's top. The first section's unspent 48.221 seconds are consequently
inserted before every later section. The final elapsed fill ends exactly 48.221
seconds beyond now. Elapsed time is conserved; its position is displaced.

Changing only the first section's completion state in the in-memory diagnostic
replay moves the final fill to **25:26.500**, exactly on now. This counterfactual
does not modify the real event log or imply that the application should silently
mark items complete.

A separate synthetic Swift probe reproduces the issue with strictly forward
activity and no corrections or back-jumps:

1. Use a 60-minute meeting with a discussion-only section of weight 1 followed by
   a work section of weight 3 containing one todo.
2. Spend minute 0–1 in discussion, then select the work todo without checking the
   discussion complete.
3. At minute 10, the remaining 50 minutes reserve 12.5 minutes for discussion.
   Total elapsed fill is 10 minutes, but its final edge is at minute 22.5.
4. Marking that discussion complete in the diagnostic state puts the edge at
   minute 10. Both cases conserve exactly 10 minutes of fill.

## Cause 2: overdue status paints the whole section claim

`ProgressRailView.SectionBand` fills a rectangle with height `region.span`, which
is the whole allocation, not just elapsed time. Its overdue-active branch uses
`HUD.danger.opacity(0.3)`. Retro is overdue at capture time: approximately 18:34
spent versus its 16:59 fair share.

That background extends to **38:18**, including approximately **12:03 of future
time after the actual fill ends**. The active leaf's border also extends to the
end of its claim. The actual active fill is a short, stronger red band; the large
darker red tail is the section background. Removing the section layer in a
diagnostic render removes that tail. Marking the earlier discussion complete
alone does not remove future shading.

The user clarified that this light-red section background is acceptable and
should remain. The selection problem is that the active leaf outline also turns
red, obscuring its correspondence with the blue agenda selection.

## Agreed resolution

The user accepts the allocation model: earlier unfinished work can reserve time
before later elapsed fills. For the non-productive-time capture section, the
required configuration is `weight: 0`, so it reserves no future time while
remaining available for interruptions. When unused it has zero height; in the
screenshot replay its claim would be only the 35.045 seconds already spent.
Completing this capture bucket is not required.

The user also accepts light-red shading over the full overdue section claim.
Retain that styling. The selected leaf must have a blue outline mirroring the
agenda checkbox selection even when its fill or section background is red.
The earlier suggestion to remove future-area section tinting is superseded.

Implemented follow-up:

- The YAML schema allows zero weights, and the weekly retro capture section now
  uses zero. Existing runs retain their stored template snapshots.
- Equalisation preserves zero weights and sets only positive weights to one.
- The active rail outline is blue independently of the active fill colour.
- `RAIL.md` distinguishes elapsed fill from background tint, states the
  contiguity condition for I4, and corrects the direction of allocation gaps.
- Tests cover zero-weight parsing, unused capture, elapsed-only accounting,
  forward section transitions, rebalance, completion of all positive-weight
  sections, and the all-zero-weights case.

The initial native suite had 36 passing tests. After these additions, 39 tests
pass. The original replay and synthetic probe established the cause independently
of the live app. Rendering checks remain distinct from keyboard/focus acceptance.

## Repository direction and deferred requests

After a successful real meeting, the user requested retiring the web version.
The native Swift package now lives at the repository root; application source is
under `Sources/`, tests under `Tests/`, and the bundle is `dist/MeetingHUD.app`.
The database and meeting history remain at their existing paths. Retired source
and development plans remain available in Git history.

These feature requests are recorded without implementation:

- [#1 — Open and copy saved meeting summaries](https://github.com/alchemyst/meeting_hud/issues/1)
- [#2 — Run a meeting preparation script from an agenda step](https://github.com/alchemyst/meeting_hud/issues/2)
