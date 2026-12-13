# Meeting HUD Conformance Fixtures

Language-neutral JSON conformance fixtures extracted from
`alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff`
(`Sources/MeetingHUDCore/` and `Tests/MeetingHUDCoreTests/`).

All names, titles, notes, and spin-offs are strictly synthetic
(`Alex`, `Blair`, `Casey`, `Devon`, `Emery`, `Daily Standup`, `Sprint Review`,
`Sprint Retro`, `Weekly Planning`, `Ops Sync`).

## Files

| File | Coverage |
| --- | --- |
| `timing-and-pacing.json` | Single-owner timeline replay, `activated`/`deactivated`/`completed`/`uncompleted` events, water-fill distribution, `weight: 0` capture sections, banked/borrowed time, pre-start edit clipping, overtime collapse, `getPaceStatus` |
| `rail-layout.json` | Normalised rail geometry (`sectionBands`, `leafBlocks`, `fill`, `overFill`, `nowLine`, overtime fraction) and invariants `I1`–`I4` |
| `date-conditions.json` | Bounded RRULE `when` evaluation (`FREQ`, `BYMONTH`, `BYMONTHDAY`, `BYDAY`, `BYSETPOS`), 27 invalid rule rejections, timezone/DST rules, conditional YAML resolution, `nextOccurrence` |
| `participant-order.json` | FNV-1a 32-bit UTF-16 hash vectors, `slugify`, `materializeParticipants` (`random` vs `sequential`), `applyingRollCall`, and active-leaf fallback (`<section>/section`) when an active participant leaves |
| `ratings-and-export.json` | Ratings (`1...10`, `null` clear), notes, spin-offs, and exact `MarkdownExport.render` output + archive relative paths |
| `swift/FixtureConformanceTests.swift` | Swift Testing (`import Testing`) suite asserting `MeetingHUDCore` matches all 5 JSON fixtures |
| `verify-fixtures.mjs` | Zero-dependency Node verification script checking JSON validity, privacy guard, and algorithm parity across all cases |

## Verified Formulas from `MeetingHUDCore`

### 1. Single-Owner Timeline Replay (`Pacing.swift`)

- `computeMeetingElapsedTimes(template, events, startedAt, now)` clips to `[startedAt, now]` and attributes every millisecond to one active owner (`firstPath` at start).
- The first `.activated` event is clamped to `min(event.timestamp, min(startedAt, earliest))`.
- Events are stably sorted by effective timestamp. `.activated` moves ownership to `event.path`; `.deactivated` and `.completed` return ownership to `<section>/section` (`discussionByPath[event.path]`) if `owner == event.path`; `.uncompleted` leaves timeline ownership unchanged.

### 2. Water-Fill Pacing & Banked Time (`Pacing.swift`)

- `totalMs = durationMinutes * 60_000`, `elapsedMs = max(0, now - startedAt)`, `remainingMs = max(0, totalMs - elapsedMs)`.
- Section weights scale by the largest weight before summing (`SectionWeights`).
- Incomplete sections receive `futureShareMs = remainingWeights.share(section) * remainingMs`. Section claim is `elapsedMs` if complete, else `elapsedMs + futureShareMs`.
- If only `weight: 0` sections remain incomplete, `remainingWeights.total == 0`, so `futureShareMs == 0` and unspent clock stays neutral.
- Checkable leaves in a section share `pool = futureShareMs + sum(incompleteElapsed)` via water-fill level $\lambda$ such that $\sum \max(e_i, \lambda) = \text{pool}$ (descending sort; $\lambda = 0$ in overtime).
- `originalAllocatedMs` per checkable leaf is `section.fairShareMs / checkableItems.count` (`.item` leaves have `0`).
- `bankedMs` sums `(originalAllocatedMs - elapsedMs)` for completed checkable leaves and `-max(0, elapsedMs - originalAllocatedMs)` for incomplete checkable leaves.
- `getPaceStatus(elapsedMs, allocatedMs, isActive)`: `0` alloc or `ratio <= 1.0` -> `normal`; `<= 1.25` -> `amber`; `> 1.25` -> `danger` (inactive) or `pulse` (active).

### 3. Rail Geometry & Invariants (`RailLayout.swift`, `RailInvariantTests.swift`)

- All vertical coordinates are normalised by `norm = totalMs > 0 ? totalMs : 1`; `nowLine = elapsedMs / norm`, `overtimeFraction = max(0, nowLine - 1)`.
- For non-`.item` leaves where `elapsedMs > originalAllocatedMs`, `fill` clips at `originalAllocatedMs` and `overFill` spans `[originalAllocatedMs, elapsedMs]`.
- **I1**: Sections start at `0` and are contiguous; in non-overtime with at least one incomplete positive-weight section, the final section bottom equals `1.0` (all-zero weights end at `nowLine`; overtime extends past `1.0`).
- **I2**: Leaf blocks tile their parent section (`first.top == section.top`, contiguous, `last.bottom == section.bottom`).
- **I3**: Sum of `(fill.span + overFill.span) * totalMs` across all leaf blocks equals `elapsedMs`.
- **I4**: In linear flow, the last non-zero filled block meets `nowLine`.
- Every block satisfies `fill.top >= block.top` and `overFill.bottom <= block.bottom`.

### 4. FNV-1a Participant Ordering (`Participants.swift`, `RollCall.swift`)

- `hashStr(s)` computes 32-bit FNV-1a over **UTF-16 code units** (`offset = 0x811c9dc5`, `prime = 0x01000193`, wrapping 32-bit multiplication).
- Sort key is `hashStr("\(runId) \(sectionSlug) \(slug)")`, tie-breaking by `slug` ascending.
- `applyingRollCall` rebuilds only `isParticipant` items from `attendance?.present ?? source.participants` and re-materializes seeded order. If the active leaf disappears (`rebuilt.item(at: activePath) == nil`), `MeetingStore` emits `.deactivated` on `activePath` and `.activated` on `<section>/section`.

### 5. Bounded RRULE & Markdown Export (`DateCondition.swift`, `Schedule.swift`, `MarkdownExport.swift`)

- `DateCondition` accepts only `FREQ` (`DAILY|WEEKLY|MONTHLY|YEARLY`), `BYMONTH`, `BYMONTHDAY`, `BYDAY`, `BYSETPOS` (uppercase keys, optional `RRULE:` prefix), evaluated in Gregorian calendar with the supplied `TimeZone`.
- `nextOccurrence` scans up to 14 days forward in the target `TimeZone`, using strict wall-clock matching (skipping DST spring-forward gaps) and returning the first window whose `end > now`.
- `MarkdownExport.render` writes YAML frontmatter (UTC ISO-8601 with `.SSS'Z'`, `actualDurationMinutes = max(0, round((finishedAt - startedAt) / 60_000))`), `**<title>**  ` + local `Started: HH:MM · Finished: HH:MM · Planned: <P>m · Actual: <A>m`, section headings `# <Title> (<weight>)[ — <dur>][ ✓]`, item lines (`todo`/`rating` use `- [x]` / `- [ ]`; `.item` uses `-`; todo duration suffix is omitted unless `elapsedMs > 5000`), `  > <Name>: <score>/10, ...` for ratings in `template.participants` order, `  > <note line>`, and `## Spin-offs`.

## Running Verification

### Node (Linux / macOS)

```bash
node fixtures/meeting-hud/verify-fixtures.mjs
```

### Swift Testing (macOS `xcode-27` CI)

Linux environments do not include Xcode / Swift Testing for `MeetingHUDCore`. In macOS `xcode-27` CI inside a checkout of `alchemyst/meeting_hud`:

1. Copy `swift/FixtureConformanceTests.swift` into `Tests/MeetingHUDCoreTests/FixtureConformanceTests.swift`.
2. Set `MEETING_HUD_FIXTURES_DIR` to the path of `fixtures/meeting-hud/` (or place the JSON fixtures at `fixtures/meeting-hud/` relative to the workspace root).
3. Run `swift test --filter FixtureConformanceTests` (or `xcodebuild test`).
