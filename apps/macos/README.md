# Meeting HUD

A native macOS HUD for facilitating meetings: a weighted agenda, live pacing rail,
per-item notes, spin-offs, and Markdown summaries. Built with SwiftUI and SQLite.
The repository contains the native app only; the retired web implementation is
available in Git history.

## Build and run

The app runs on macOS 15 or later. Development uses Xcode 27.2, pinned in
`.xcode-version` for local verification and CI. Bundling the layered icon
requires an Xcode with Icon Composer asset support and also uses `rsvg-convert` and ImageMagick (`magick`). `just` is optional.

```sh
just check MeetingHUDCore # compile only the core
just test ScheduleTests   # iterate on one suite
just verify        # lint, full native tests, optimized build
just validate      # repository YAML templates through the native parser
just build         # build and sign dist/MeetingHUD.app
just run           # build and open the app
just install-hooks # use Swift checks for commits and pushes
```

Without `just`, use `swift test`, `Scripts/bundle.sh release`, and
`open dist/MeetingHUD.app`. Open `Package.swift` in Xcode to work on the app.
`swift run MeetingHUD` runs it directly with terminal logging.

The bundle contains the layered `Assets.car` icon and an `.icns` fallback, and is
ad-hoc signed for local use. Distribution signing and notarization are separate.

## Meeting library

Choose a meeting type in the sidebar to see its agenda, previous instances, and average recorded time per section across completed instances. Select **Start meeting** to create an instance, adjust its actual start and planned end, then choose **Open HUD**. Closing the HUD keeps the instance current. **Done** in the HUD finishes it and exports the summary.

The workspace has one current instance across all meeting types. For existing databases, the most recently created instance is current if unfinished. Older unfinished instances remain available for inspection and are excluded from timing averages.

## Account sync and local cache

The app signs in to Done When using OAuth 2.0 Authorization Code + PKCE
(`donewhen://callback`) and stores tokens in the macOS Keychain. Meeting types,
runs, timing events, notes, roll calls, and ratings sync in the background via
an ordered SQLite outbox (`sync_outbox`), so typing and pacing never block on
the network. If the session expires or returns `401`, tokens are cleared and the
app returns to the signed-out screen without deleting local SQLite data.

Local storage lives in Application Support (`DoneWhen/meeting-hud.db`,
`DoneWhen/meetings/*.yaml`, and `DoneWhen/meetings/history/`).

Use **Import folder…** in the Meetings library to import a legacy workspace
folder containing `meetings/*.yaml` (`.yaml` wins over `.yml` for the same stem)
and an optional `meeting-hud.db`. Imports preserve exact run IDs, filename type
IDs, and FNV-1a participant ordering, and can be re-run idempotently. Use
**Export meeting type…** to save a meeting type definition back to YAML.

## macOS Shortcuts

Template-declared `machineAction` shortcuts never run automatically on load,
preview, or restore. Clicking a shortcut button prompts **Run once**,
**Always allow this**, or **Don't allow**, stored per device in `UserDefaults`.

## Date-conditional agenda items

Todos, ratings, participant directives and discussion items accept `when` rules:

```yaml
- slug: monthly-review
  title: Review monthly group
  when: "FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1"
```

This includes the item only in the final seven days of the month. Use
`FREQ=MONTHLY;BYDAY=-1FR` for the last Friday, or `BYDAY=-2FR` for the second-last
Friday. Conditions are evaluated once against the new run's start date and
saved with its agenda. See [date conditions](docs/design/DATE_CONDITIONS.md) for
the supported RRULE subset, quarterly examples and snapshot behavior.

## Pacing and selection

Positive section weights divide the remaining time. Set `weight: 0` for an
optional capture section that should reserve no future time: it occupies zero
rail height when unused and grows only by time actually spent there. Equalising
weights preserves zeros and sets positive weights to one.

The blue outline on the rail identifies the selected agenda item, including
inside overdue sections. The light-red section background indicates overdue
status across the whole allocation; stronger leaf fills represent elapsed time.
See [rail rules](docs/design/RAIL.md) and [timing rules](docs/design/TEMPORAL_LOGIC.md).

## Controls

| Key | Action |
| --- | --- |
| `j` / `↓`, `k` / `↑` | Next / previous item |
| Space | Toggle completion and advance; export when Done has focus |
| Return | Focus notes |
| `p` | Focus spin-off capture |
| `r` | Equalise positive section weights |
| Escape | Leave text editing |
| Cmd-N | Start a new run |
| Shift-Cmd-T | Toggle floating above other windows |
| Option-Cmd-Right | Snap to the right quarter of the screen |

## Repository layout

| Path | Purpose |
| --- | --- |
| `Package.swift`, `Package.resolved` | Swift package and pinned dependencies |
| `Sources/MeetingHUD` | SwiftUI views, application lifecycle and keyboard handling |
| `Sources/MeetingHUDCore` | YAML parsing, timing, pacing, SQLite and Markdown export |
| `Tests/MeetingHUDCoreTests`, `Tests/MeetingHUDTests` | Domain, lifecycle and native keyboard regression tests |
| `Resources` | App metadata, layered icon sources and previews |
| `Scripts` | App and icon builds |
| `meetings` | YAML definitions, editor schema and local exported history |
| `docs/design` | Rail, temporal and lifecycle rules, investigations and roadmap |

## Verification

`swift test` compiles the app and runs the native suite. Tests that write meetings
or SQLite records use temporary workspaces. `just validate` runs template tests
with the same parser used by the app; the JSON schema remains available to YAML
editors. The optional hooks check staged whitespace on commit and run the full
verification gate before push. GitHub Actions runs the same `Scripts/check.sh`
gate as `just verify`, using the Xcode version in `.xcode-version` on the
`xcode-27` Apple Silicon runner. The gate checks the selected Xcode version
before linting, testing and building, so toolchain drift is caught locally.

This private app prioritizes iteration for its owner's current development
environment. Older compiler compatibility is not a development requirement.
When upgrading Xcode, update `.xcode-version` and check that the selected GitHub
runner includes that version. Use `DEVELOPER_DIR` or `xcode-select` to select it
locally, and run `just verify` before pushing.

See [AGENTS.md](AGENTS.md) for the domain map and focused test commands, and the [native Swift review](docs/design/SWIFT_REVIEW.md) for findings and remaining gaps.

`just snapshot` builds and renders the HUD offscreen using local cached data
or a disposable sample meeting. ImageRenderer does not exercise keyboard/focus
and cannot render every AppKit control; live interaction checks remain separate.

Current behavior is recorded in [CURRENT_STATE.md](CURRENT_STATE.md), with deferred
work in [TODO.md](TODO.md) and the [native roadmap](docs/design/NATIVE_ROADMAP.md).
