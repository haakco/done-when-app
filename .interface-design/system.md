# Done When design system

The design contract for this app. Extend it; do not fork it. Tokens live in one file,
`src/styles/tokens.css`; components use tokens for colour, type, spacing and motion, never literal colours.

The system has two named surfaces:

- **Paper** — public share pages, summaries, the library, meeting type pages, the finished-run page,
  counters, projects, models, and dashboards.
- **HUD** — the facilitator's live meeting run surface (web, macOS, and desktop clients).

---

## Surface 1: Paper

### Intent

**A finish line you can see coming.** Done When is a quiet, confident tracker for "when will
this be done?": someone counts progress or records estimates, and anyone with the link sees
the answer at a glance. The look is a printed progress chart on warm paper: ink-dark type, big
honest numbers, one vivid finish-line colour for the target and one calm teal for the forecast.
It should feel personal and a little playful, never like an operations console.

- **Users:** an owner tracking one thing (a count, a project, a set of them), and viewers who
  open a share link once or keep it on a screen.
- **Ordinary task:** open a link → read "how far, how fast, when". Second: add a measurement.
- **Not:** Custd's console look (dense, neutral, navigation-heavy) or a copy of done-when.com.

### Layout and density

- One centred column, `--width-page` wide, generous spacing. Item pages start with the title and
  one Share button beside it (it copies the view-only link; owners never share their owner
  link) and the Download menu, then a one-time "Save your owner link" notice for the owner, then one summary card:
  the answer as a headline ("Likely done Nov 19"), one detail line, progress and pace. Then the
  owner's one common write (add a measurement or an estimate), then the chart and the live line.
- Item kinds: counter, project, model, meeting and dashboard share this page shape, the home page's
  "Or" cards, "My items", "Recent on this device" and dashboard tiles. My items starts new workspace items. Dashboard owners can pick recent items with a share link and publish one read-only view of the group.
- Everything else sits behind `.more` disclosures (`<details>`): forecast detail, several
  measurements, forecast settings, runs, alerts, links and expiry. Share and owner pages read
  the same from the top.
- The home page holds the create-counter form itself: two fields (name, target) and "Create
  counter"; the free-text unit and everything else wait behind "More options". A sample forecast beside
  the form uses fixture data. Plan and meeting cards above the form each link to a fictional example
  and the real create flow. The sample dashboard links the two examples. Below the counter:
  standalone project estimates, models and dashboard creation, then "Recent on this device".
- Header: wordmark (home link), "New counter", "New project", "My items", "API" (new dashboard
  starts from home), then the signed-in person's `AccountIdentity`, "Account settings" and "Sign out".
  Skip link to `main`.
- Grids (`.card-grid`, `.field-row`) wrap with `auto-fit`, so narrow screens stack without breakpoints.

### Type

- Body and controls: `--font-body` (system UI stack). Headings and big numbers: `--font-display`
  (system serif stack) — the paper-chart character, with no font download.
- Numbers use `font-variant-numeric: tabular-nums` so live values do not jitter.
- Scale: `--text-sm`, `--text-base`, `--text-lg`, `--text-xl`, `--text-2xl`, `--text-hero`.

### Colour

Light (paper) is the default; dark (night sky ink) follows `prefers-color-scheme`.

| Token | Role |
| --- | --- |
| `--color-paper`, `--color-surface` | Page and card backgrounds |
| `--color-ink`, `--color-ink-muted` | Text; muted text still meets 4.5:1 on paper and surface |
| `--color-line` | Decorative borders and rules (cards, tables); form controls use `--color-ink-muted` for 3:1 |
| `--color-finish` | Target, primary action, focus ring — the finish line |
| `--color-forecast` | Forecast line, band and interval text |
| `--color-done`, `--color-warn`, `--color-stop` | Completed, stale / at risk, canceled / error |

Charts take their colours from the `--custd-chart-*` variables set on `.item`.

Colour is never the only signal: status badges carry a word and a glyph (✓ done, ● active,
✕ canceled, ! stale); progress bars carry their percentage as text; chart series carry labels.

### Depth and shape

Flat paper. Cards are `--color-surface` with a 1px `--color-line` border and `--radius`; no
heavy shadows. The progress bar is a thick rule with a finish tick at the target.

### Motion

- `--motion-fast` (120ms) for hover and press, `--motion-calm` (280ms) for progress changes,
  both on `--ease`.
- `prefers-reduced-motion: reduce` sets both to `0ms`; nothing animates on its own then.
- Live forecast: when a new forecast arrives, the line and band glide to it in 220ms (the SDK
  chart adds its 180ms axis ease, so under 400ms in all), then one polite line says how far it
  moved ("Forecast moved 2 days earlier"). Under reduced motion they jump; the line still shows.
- Moments: a brief banner when a counter reaches its target or its 90% range moves inside the
  deadline, seen while the page is open (never on load). With celebrations on it has a one-shot
  SVG burst; it leaves after 10 s or on "Dismiss". "Celebrations on this device" in the footer
  (and "Turn off celebrations" on the banner) removes the flourish; the plain message stays.
- Nudges are owner-only, one line, and "Not now" holds until the next estimate.

### Components

| Component | Rule |
| --- | --- |
| `Button` (`.button`, `.button--primary`, `.button--quiet`) | Real `<button>` or link; visible focus ring; disabled while a write is pending |
| `Field` (`.field`) | Label above control, hint and error below, error linked with `aria-describedby` and `aria-invalid` |
| `StatusBadge` | Word + glyph + colour |
| `Progress` | `<progress>`-equivalent with `role="progressbar"`, value text, finish tick |
| `CopyButton` | Copies text; result announced in a polite live region; shows the text too |
| `ItemHeader` | Title, status, the Share button, and the owner's one-time owner-link notice (dismissal kept on this device) |
| `AccountIdentity` | Signed in: avatar (uploaded photo, else the sign-in provider's HTTPS photo, else initials on `--color-finish`) and the display name, else given and family name, in muted ink, truncated. Not focusable; read as "Signed in as …". Nothing while it loads, when the read fails, or when the profile holds no name or photo — never the email |
| `RecentList` | Items opened in this browser, newest first, with "you can edit" or "view only"; "Clear this list" |
| Model components | `ModelEditor`, `QuantityHistogram`, `SensitivityView`, `MeasureNextPanel`, `ModelCalculator` from `@haakco/custd-react`; the app styles their markup through `data-custd-*` attributes |
| Charts | `@haakco/custd-react` `ForecastChart`, `ArrivalHistogram`, `ConvergenceStory` in `.chart`, coloured through the `--custd-chart-*` variables mapped to tokens; drawn smaller on phones so labels stay readable |
| `LiveLine` | One quiet line: "Updates by itself", or stale / offline with what happens next |
| `ItemStates` | Loading, not-here, read-only, write error and service-unavailable states, each with a next action |
| `.more` | Disclosure with a finish-colour chevron; 2.75rem tall summary |
| `DownloadMenu` | Beside Share for every viewer: one "Download" disclosure with "Excel (.xlsx)" (every sheet) and "CSV" (the main table); the result in a polite status line |
| `ForecastMove` | Polite status line under the counter chart, glyph ↻ plus the words; empty until the forecast moves |
| `CounterMoments` | Moment banner (`.moment`, `.moment--celebrate` with `.burst`); word and ✓ glyph, never colour alone |
| `StaleEstimateNudge` | Owner's gentle "estimate is N days old" line with "Add an estimate" and "Not now" |
| `GuessFirst` / `GuessResults` | Share-page viewers of an active counter guess first (any number of named guesses on the device), or skip; the forecast stays hidden until then. Once done: who was closest, the forecast as shown at the reveal included. Lazy-loaded |
| `CalibrationCard` | Finished project: ✓/✕ per 90% range and "N of M ranges included the date it was done", in plain words with a small-sample caveat. Lazy-loaded |
| Meeting clock | Tabular countdown and draining track, with done, warn and stop accents. Announce phase changes once and keep the ticking clock quiet. The meeting finish has a separate line from the current block's time. |
| Meeting allocation and history | Upcoming blocks share one bar scale and mark the original duration with a tick. A solid extension shows gained time and a hatched tail shows lost time. Text names the signed change and whether the number is a projection. History shows the starting allocation, actual duration and confirmed changes to later blocks. |
| Big screen (`?tv=1`) | `.page--tv`: no header, footer, actions, disclosures or chart controls; large type; owner tools off; the live line stays. "Leave big screen" appears only on focus |
| `ImportPanel` | Owner tools "Import …": paste or choose a CSV or .xlsx, then a preview (count, bad rows by line, sample table) and one "Import N …" button |

### States

Item pages: loading (a status line naming what is loading), not found or expired (with "start a
new one"), read-only (owner tools absent, one line explaining the link is view-only), write
failed (plain-words error next to the form, draft kept), stale and offline (the live line says
the page shows what it had and retries), data service unavailable (reload). Past numbers on the
create form list bad rows by line number and create nothing until they are fixed. An owner's
import (counter, project, model) previews every row first: a count, each bad row by line and
reason, and the first rows as they will be sent; the owner then imports the good rows and skips
the bad ones, and the result says how many landed and why it stopped, if it did.

### Accessibility

Semantic landmarks and headings, real form labels, visible focus on every control, keyboard
operation, 4.5:1 text contrast and 3:1 for non-text marks in both themes, colour never alone.

### Share cards

`public/share-cards/*.svg` are 1200×630 templates with `{{field}}` placeholders, rendered to PNG
by Custd's share previews (A5). They use the same palette and the serif display type.

---

## Surface 2: HUD

### Intent and users

**A live pacing instrument beside the work.** The HUD is used only while a facilitator runs an
active meeting. It sits in a narrow quarter-width column beside documents, code, or a call, so it is
deliberately dense, always dark, and monospaced — the opposite of Paper.

- **Users:** one facilitator running a meeting (web owner view, macOS app, or GPUI desktop app).
- **Ordinary task:** follow the active agenda item, check off work (`Space`), capture notes (`↵`) and
  spin-offs (`p`), watch remaining time on the rail, and finish (`Done`).
- **Source of truth:** `alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff` (`Sources/MeetingHUD/`).
  Where Paper conventions conflict with `meeting_hud` on this surface, `meeting_hud` wins.

### Layout and density

- Single column, `--hud-width` (`440px`), flush vertical stack with zero rounded corners (`--hud-radius: 0px`)
  and 1 px hairline rules (`--hud-rule`):
  1. `HudHeaderView` (`--hud-surface`, `10px` horizontal × `6px` vertical padding).
  2. Todo progress hairline (`2px` tall).
  3. Main split: scrolling agenda + `Done` row + `Notes` (`86px–150px` tall) + `Spin-offs`
     (`76px–140px` tall) on the left; `ProgressRailView` (`--hud-rail-width: 34px`) pinned on the right
     with a `1px` left border.
  4. Key-hint footer (`--hud-surface`, `10px` horizontal × `3px` vertical padding, `1px` top hairline).
- Spacing scale: `2px` (`--hud-space-1`) leaf vertical padding, `3px` (`--hud-space-2`) panel headers /
  footer padding / clock stack gap, `4px` (`--hud-space-3`) section spacing & header gap, `6px`
  (`--hud-space-4`) row gaps, `10px` (`--hud-space-5`) horizontal inset.
- Native desktop window (`HUDWindowController`): movable by background, optional always-on-top float
  (`pin`), and snap to right quarter of the screen (`visible.width / 4`).

### Type

- Always `--hud-font` (`--font-mono`) with `font-variant-numeric: tabular-nums`.
- Scale:
  - `--hud-text-xs` (`10px`): section headers (uppercase, `font-weight: 600`, `0.08em` tracking),
    weight chip (`×N`), claim/timing readouts, panel headers, spin-off `[path]` tag, key hints, saved
    link, `/10` suffix.
  - `--hud-text-sm` (`11px`): leaf titles, section paragraphs (italic), clock row, chip buttons, `Done`
    row, rating participant names, notes editor, spin-off body & input, error details.
  - `--hud-text-md` (`12px`, `font-weight: 600`): meeting title, error heading.

### Colour meanings and tokens

Always dark (`color-scheme: dark` on the HUD root; never switches to light mode). Colour meanings are fixed:

- **Blue (`--hud-select`) is selection only** — active leaf row, active section edge/title, active
  checkbox outline, active rail block outline, active note label, Roll call / Run / Pin-active chips,
  non-empty spin-off submit.
- **Green (`--hud-done`) is completed within pace** — checked checkboxes, `Done` row & saved link,
  completed-within-pace section edge/elapsed/rail band & checkmark, completed leaf rail fill, positive
  `banked` time.
- **Amber (`--hud-amber`) is over budget while time is banked, or a skipped unfinished section** —
  active todo timing over `originalAllocatedMs` while `bankedMs > 0`, rail leaf overrun while
  `bankedMs > 0`, `borrowed` header delta, `< 25%` remaining time, section pace dot `1.0 < ratio <= 1.25`,
  and `isPastIncomplete` rail section bands.
- **Red (`--hud-danger`) is overdue or the bank is spent** — active todo timing & rail leaf overrun
  when `bankedMs <= 0`, `< 10%` remaining time, `time over +...`, ending time after `endsAt`,
  section pace dot `ratio > 1.25`, completed-over-pace sections, overdue section bands & active rail
  fill, overtime rail overlay & left border, overtime now-line, `Cancel` chip, and error text.
- **White (`--hud-now`) is the now-line** on the rail (clamped to bottom and switched to `--hud-danger`
  in overtime).

| Token | Value | Role |
| --- | --- | --- |
| `--hud-bg` | `#0d1117` | Base HUD background, agenda scroll area, checkmark glyph on `--hud-done` |
| `--hud-surface` | `#161b22` | Header, Notes/Spin-offs panels, footer, chips, error panel, roll-call popover |
| `--hud-border` | `#21262d` | Hairline dividers, chip borders, weight chip border, unchecked border, track |
| `--hud-text` | `#e6edf3` | Title, active/incomplete checkable leaf text, notes/spin-off text, elapsed value |
| `--hud-muted` | `#7d8590` | Secondary labels, dates, completed/item titles, section claims, key-hint keys |
| `--hud-select` | `#58a6ff` | Selection, active markers, action chips (`Roll call`, `Run`, active `Pin`) |
| `--hud-done` | `#3fb950` | Completed within pace, `Done` row, banked time |
| `--hud-warn` | `#d29922` | Secondary warning token from `Theme.swift` (`HUD.warning`) |
| `--hud-amber` | `#e3b341` | Over budget with bank in credit, borrowed ledger, skipped unfinished section, `< 25%` left |
| `--hud-danger` | `#f85149` | Overdue, bank spent, overtime, `< 10%` left, `Cancel`, errors |
| `--hud-now` | `#ffffff` | Rail now-line (with `70%` glow shadow) |
| `--hud-muted-hint` | `rgb(125 133 144 / 0.5)` | Key-hint descriptions, weight chip `×N` |
| `--hud-muted-placeholder` | `rgb(125 133 144 / 0.4)` | Notes placeholder, empty spin-offs, non-checkable dash `–` |
| `--hud-muted-disabled` | `rgb(125 133 144 / 0.3)` | Disabled spin-off submit `↵` |
| `--hud-select-row` / `--hud-select-section` / `--hud-select-fill` | `rgb(88 166 255 / 0.1 \| 0.05 \| 0.6)` | Active leaf row, active section header, progress hairline & active rail leaf fill |
| `--hud-done-soft` / `--hud-done-fill` / `--hud-done-muted` / `--hud-done-border-muted` | `rgb(63 185 80 / 0.05 \| 0.3 \| 0.7 \| 0.5)` | Saved `Done` row, completed rail leaf fill, unfocused `Done` label & border |
| `--hud-amber-band` | `rgb(227 179 65 / 0.18)` | Skipped unfinished section band on rail |
| `--hud-danger-band` / `--hud-danger-band-active` / `--hud-danger-overtime` | `rgb(248 81 73 / 0.15 \| 0.3 \| 0.25)` | Overdue/over-pace rail bands and overtime overlay |
| `--hud-overrun-opacity` | `0.7` | Rail overrun sub-block fill opacity (`--hud-amber` or `--hud-danger`) |
| `--hud-row-hover` | `rgb(22 27 34 / 0.5)` | Leaf row hover background |
| `--hud-row-completed-opacity` | `0.5` | Completed leaf row opacity |
| `--hud-section-inactive-opacity` / `--hud-section-complete-opacity` | `0.75` / `0.6` | Inactive and completed section opacity |
| `--hud-motion-rail` / `--hud-motion-progress` / `--hud-motion-scroll` | `950ms` / `400ms` / `200ms` | Rail tick, progress hairline, and active-row scroll durations (`0ms` under reduced motion) |

### Measured WCAG 2.1 contrast and known exceptions

Measured by compositing each foreground/mark colour over `--hud-bg` (`#0d1117`) and `--hud-surface` (`#161b22`):

| Foreground / mark | On `#0d1117` | On `#161b22` | Status |
| --- | --- | --- | --- |
| `--hud-text` (`#e6edf3`) | `16.02:1` | `14.64:1` | Passes 4.5:1 (`13.93:1` on `--hud-select-row`) |
| `--hud-muted` (`#7d8590`) | `5.07:1` | `4.64:1` | Passes 4.5:1 (`4.41:1` on `--hud-select-row`) |
| `--hud-select` (`#58a6ff`) | `7.49:1` | `6.85:1` | Passes 4.5:1 (`7.04:1` on `--hud-select-section`) |
| `--hud-done` (`#3fb950`) | `7.45:1` | `6.81:1` | Passes 4.5:1 (`7.02:1` on `--hud-done-soft`) |
| `--hud-warn` (`#d29922`) | `7.50:1` | `6.85:1` | Passes 4.5:1 |
| `--hud-amber` (`#e3b341`) | `9.72:1` | `8.89:1` | Passes 4.5:1 (`8.46:1` on `--hud-select-row`) |
| `--hud-danger` (`#f85149`) | `5.65:1` | `5.16:1` | Passes 4.5:1 (`4.91:1` on `--hud-select-row`) |
| `--hud-now` (`#ffffff`) | `18.92:1` | `17.30:1` | Passes 4.5:1 |
| Checkmark `#0d1117` on `#3fb950` | `7.45:1` (on fill) | — | Passes 4.5:1 |
| `--hud-select-fill` (`60%`) | `3.41:1` | `3.30:1` | Passes 3:1 non-text (progress hairline) |
| `--hud-done` at `80%` (rail checkmark) | `5.13:1` | `4.81:1` | Passes 4.5:1 |
| `--hud-danger` at `80%` (rail checkmark) | `3.95:1` | `3.70:1` | Passes 3:1 non-text |
| `--hud-text` at `75%` (inactive section) | `9.24:1` | `8.68:1` | Passes 4.5:1 |
| `--hud-muted` at `75%` (inactive section muted) | `3.36:1` | `3.19:1` | **Known HUD exception** (below 4.5:1 for secondary text) |
| `--hud-done-muted` (`70%`, unfocused Done label) | `4.18:1` | `3.98:1` | **Known HUD exception** (below 4.5:1; rises to `7.45:1` on focus/done) |
| `--hud-done-border-muted` (`50%`, unfocused Done border) | `2.70:1` | `2.65:1` | **Known HUD exception** (below 3:1; rises to `7.45:1` on focus/done) |
| `--hud-muted` at `60%` (complete section opacity) | `2.58:1` | `2.51:1` | **Known HUD exception** (de-emphasised completed section) |
| `--hud-muted-hint` (`50%`: key-hint labels, weight chip `×N`, completed leaf row) | `2.15:1` | `2.12:1` | **Known HUD exception** (Meeting HUD muted hint parity) |
| `--hud-muted-placeholder` (`40%`: placeholders, empty spin-offs, dash `–`) | `1.79:1` | `1.80:1` | **Known HUD exception** (Meeting HUD placeholder parity) |
| `--hud-muted-disabled` (`30%`: disabled spin-off `↵`) | `1.51:1` | `1.53:1` | Disabled control state |
| `--hud-border` (`#21262d`) | `1.24:1` | `1.14:1` | Decorative hairline rules; active checkbox border uses `--hud-select` (`7.49:1`) |

**Known contrast exception policy:** Meeting HUD's visual values win on the HUD surface. Secondary
hints, placeholders, and completed rows intentionally draw at `40–50%` of `--hud-muted` (`1.79:1–2.15:1`),
and unfocused `Done` / inactive section muted states sit below `4.5:1`. This exception is confined to the
HUD surface; Paper keeps `4.5:1` text and `3:1` non-text contrast everywhere.

### Components

| Component | Structure & behaviour |
| --- | --- |
| Header (`HudHeaderView`) | **Identity row:** title (`12px` semibold), run date (`MMM d`, `11px` muted), `Roll call` chip (`--hud-select`, shown when participants exist), `Show meetings` icon chip, `Float`/`Pin` icon chip (native). **Clock row:** `Starting`/`Ready`/`Started` + start time + `Ending` + end time (`--hud-danger` after end); live line with scheduled countdown (`in ...`), `banked`/`borrowed` delta when `\|delta\| >= 30s`, `elapsed`, and `left` (`--hud-muted`, `< 25%` `--hud-amber`, `< 10%` `--hud-danger`) or `time over +...` (`--hud-danger`). |
| Todo progress hairline | `2px` bar under header; `--hud-border` track filled with `--hud-select-fill` to `completed / total`. |
| Section header (`SectionBlockView`) | `2px` left edge (`--hud-border`, `--hud-select` active, `--hud-done` complete within pace, `--hud-danger` complete over pace); `5px` pace dot (`--hud-muted` `<= 1.0`, `--hud-amber` `<= 1.25`, `--hud-danger` `> 1.25` pulsing when active); uppercase tracked title (`10px` semibold); claim in minutes or `Xm ✓`; `×N` weight chip (click equalises non-zero weights). Optional italic section paragraphs and `Run <title>` chip for `machineAction` sections. |
| Leaf row (`ItemRowView`) | Checkable todo (`13×13px` square checkbox, filled `--hud-done` + checkmark + strikethrough when complete, row `opacity: 0.5`) or non-checkable item (`–` mark at `40%` muted). Active row uses `--hud-select-row`. Right-aligned `10px` timing: active incomplete shows `elapsed/original` (`--hud-muted`, or `--hud-amber`/`--hud-danger` when over original per `bankedMs`); hovered incomplete todo shows `~original (±extra)` when `\|extra\| >= 30s`. |
| Rating rows (`RatingItemView`) | For `kind: rating` leaves: indented `30px`, one row per participant with `1..10` stepper, numeric input, and `/10` suffix; disabled when stopped. |
| Done row (`DoneButtonView`) | `1px` top hairline (`60%` border), `13×13px` square checkbox + `Done — export meeting summary` (or `Saved →` + file link + reveal/copy actions on macOS / export actions on web). Reachable via `j`/`k` after the last leaf. |
| Notes panel (`NotesPanelView`) | `86px–150px` tall `--hud-surface` panel with `NOTES · <active leaf>` header and monospace editor saved on every keystroke; `40%` muted placeholder; disabled when stopped or no item active. |
| Spin-off panel (`SpinOffPanelView`) | `76px–140px` tall `--hud-surface` panel with `SPIN-OFFS` + count badge, scrolling `[path] body` list (`30%` border hairlines, italic `40%` muted empty state), and bottom input `Capture spin-off [path]…` + `↵` submit. |
| Progress rail (`ProgressRailView`) | `34px` wide right strip on a `[0, 1]` normalised axis (window-height invariant). Flat sibling `SectionBand` and `LeafBand` layers; overtime overlay grows up from bottom (`min(50%, overtime / total)`); `2px` now-line (`#ffffff`, `#f85149` in overtime). Governed by [RAIL.md](../docs/design/RAIL.md) and [TEMPORAL_LOGIC.md](../docs/design/TEMPORAL_LOGIC.md), enforcing **I1** (sections tile non-overtime rail), **I2** (leaves tile section), **I3** (filled pixels equal elapsed time), and **I4** (linear forward flow lands fill edge at now). |
| Key-hint footer | `--hud-surface` bar with `1px` top hairline, listing `j/k nav`, `spc done+next`, `↵ notes`, `p spin-off`, `r rebalance`, and right-aligned `Cancel` chip (`--hud-danger`) with confirmation before deleting the run. |
| Roll-call popover | `minWidth: 220px`, `12px` padding on `--hud-surface`; `ROLL CALL` header (`--hud-select`), per-participant attendance checkboxes (rebuilding go-around leaves safely), and `Add participant` input + `Add` button with inline `--hud-danger` validation. |

### States

- **Loading:** centred `Initialising…` (`11px` `--hud-muted` on `--hud-bg`).
- **Error:** centred `--hud-surface` panel with `1px` `--hud-border`, `--hud-danger` heading, `✗` message list, and recovery action (`Choose workspace folder…` / reconnect).
- **Pre-start:** `Starting` + countdown `in ...` for scheduled runs; `Ready` for ad-hoc runs.
- **Running:** live 1-second ticks recomputing pacing from append-only events; normal, banked/borrowed, amber/overdue section, and overtime states.
- **Completed / Stopped:** `Done` checked (`Saved →`), editing/roll-call/rating/action controls disabled, read-only snapshot replay.
- **Action step:** `Running…` disabled state while running, error alert on non-zero exit; synced templates prompt before first run with allow rules (decision D6).

### Keyboard map

Single-key shortcuts apply when the HUD is ready, no modal/sheet/date-picker is open, no command/control/option modifier is held, and focus is not in a text input (`Notes`, `Spin-offs`, or form fields):

| Key | Action |
| --- | --- |
| `j` / `Down Arrow` | Select next agenda leaf (or `Done` row after last leaf) |
| `k` / `Up Arrow` | Select previous agenda leaf |
| `Space` | If `Done` is focused, finish & export; otherwise complete active checkable item and advance |
| `Return` / `Enter` | Focus Notes editor |
| `p` | Focus Spin-off input |
| `r` | Equalise non-zero section weights (in memory only) |
| `Escape` (while editing) | Blur Notes / Spin-off input and restore agenda keyboard navigation |

### Motion

- **Rail tick:** `--hud-motion-rail` (`950ms` `linear`) so blocks glide smoothly between 1-second ticks.
- **Todo progress hairline:** `--hud-motion-progress` (`400ms` `ease-out`).
- **Agenda scroll-to-active:** `--hud-motion-scroll` (`200ms` `ease-out`).
- **Overdue active pace dot:** `1000ms` `ease-in-out` infinite alternate pulse (`opacity: 0.35 ↔ 1`).
- **Reduced motion:** `prefers-reduced-motion: reduce` zeroes all `--hud-motion-*` tokens and stops pace-dot pulsing.

### Accessibility (not colour alone)

- The web HUD preserves Done When's **never colour alone** rule:
  - Pace states and section completion pair colour with status text/accessible labels and `✓` on completed sections.
  - Completed todos use a filled checkbox, checkmark glyph, and strikethrough text; non-checkable items show `–`.
  - Header and leaf timings pair colour with explicit words (`banked`, `borrowed`, `left`, `time over +...`).
  - The progress rail exposes one combined accessible summary (`"Meeting pacing"`, `"X:XX elapsed of Y:YY"`), rather than dozens of noisy per-slice focus stops.

---

## Decisions

| Date | Decision |
| --- | --- |
| 2026-11-17 | Own look: warm paper, ink, vermilion finish line, teal forecast; system font stacks only. |
| 2026-11-17 | Plain CSS with tokens in `src/styles/tokens.css`; no CSS framework. |
| 2026-11-17 | Reduced motion zeroes every duration token rather than per-component overrides. |
| 2026-11-17 | Form control borders use `--color-ink-muted`, not `--color-line`, to meet 3:1 non-text contrast. |
| 2026-11-18 | Summary first, one share button, owner tools behind disclosures; the create-counter form lives on the home page. |
| 2026-11-18 | Share sits beside the title; the owner-link notice shows once per item per device; models are a first-class item kind. |
| 2026-11-18 | Grid children get `min-width: 0` and controls `width: 100%`, so long option text never widens the page at 400px. |
| 2026-11-18 | B6: the app eases the forecast's dates itself around the SDK chart; moments fire on transitions seen live; guesses and the celebrations preference stay on the device (no shared guess store yet); big-screen mode is a query flag on any item page. |
| 2026-11-18 | Downloads are built in the browser; the Excel library loads only on use. The first sheet uses the import's column names, so every download imports back. Imports preview first and send only the good rows. |
| 2026-11-30 | The header names who is signed in from the SDK's current-profile read; a failed or empty read shows nothing rather than a guess. |
| 2026-12-13 | Moved design system to `.interface-design/system.md` and added the named **HUD** surface (`--hud-*` tokens, components, rail invariants, keyboard map, motion, and measured WCAG contrast table with documented 40–50% muted-hint exceptions from `alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff`). |
