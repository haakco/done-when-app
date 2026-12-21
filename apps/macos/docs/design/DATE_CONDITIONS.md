# Date-conditional agenda entries

Add an optional `when` string to any `todos` entry (including `kind: rating` or
`kind: participants`) or non-checkable `items` entry. Without it, the entry is
always included. Sections themselves remain available for discussion, even if
all their conditional entries are excluded. Conditions on sections or the
meeting itself are rejected.

```yaml
- slug: monthly-review
  title: Review monthly group
  when: "FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1"
```

The syntax is a deliberately limited [iCalendar RRULE](https://www.rfc-editor.org/rfc/rfc5545.html#section-3.3.10)
subset, used as a **date predicate**, not as an event scheduler. `RRULE:` is an
optional prefix. Use uppercase keys and values, semicolons between parts, commas
between alternatives, and no whitespace inside the rule. Parts can appear in
any order but cannot repeat. Unsupported or malformed parts fail template
validation, including on entries that would not be shown.

| Part | Supported values |
| --- | --- |
| `FREQ` | Required: `DAILY`, `WEEKLY`, `MONTHLY`, `YEARLY` |
| `BYMONTH` | Month numbers 1–12 |
| `BYMONTHDAY` | 1–31 or -31–-1; -1 is the last day; unavailable with `WEEKLY` |
| `BYDAY` | `MO,TU,WE,TH,FR,SA,SU`; optionally prefixed by a nonzero ordinal -53–53 for `MONTHLY` or `YEARLY` |
| `BYSETPOS` | Nonzero positions -366–366 in the sorted set of matching dates within each month/year; requires `MONTHLY` or `YEARLY` and another BY selector |

Values within one part are alternatives; different parts must all match.
Impossible dates such as February 30 simply do not match. Ordinal weekdays are
relative to the month for `MONTHLY`; for `YEARLY`, they are relative to each
selected month when `BYMONTH` is present, or to the whole year otherwise.
`BYSETPOS` is applied after the other selectors.

There is no `DTSTART` anchor and no implicit weekday or month-day inherited from
the meeting: omitted selectors leave that component unrestricted. For example,
`FREQ=MONTHLY` alone matches every date. `INTERVAL`, `COUNT`, `UNTIL`, `WKST`,
`BYWEEKNO`, `BYYEARDAY` and time-of-day parts are not supported. This does not
change the existing top-level `days`, `startTime` and `endTime` meeting schedule.

## Examples

| Intent | `when` |
| --- | --- |
| Final seven days of every month | `FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1` |
| Seven days before the final seven days | `FREQ=MONTHLY;BYMONTHDAY=-14,-13,-12,-11,-10,-9,-8` |
| Final seven days of a calendar quarter | `FREQ=MONTHLY;BYMONTH=3,6,9,12;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1` |
| Last Friday of every month | `FREQ=MONTHLY;BYDAY=-1FR` |
| Second-last Friday | `FREQ=MONTHLY;BYDAY=-2FR` |
| First Monday in selected months | `FREQ=MONTHLY;BYMONTH=1,4,7,10;BYDAY=1MO` |
| Last weekday of every month | `FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1` |
| Every Monday and Thursday | `FREQ=WEEKLY;BYDAY=MO,TH` |
| An annual date | `FREQ=YEARLY;BYMONTH=11;BYMONTHDAY=15` |

The weekly retro uses the final-seven-days interpretation of “last week”, not
locale-dependent numbered calendar weeks. In a 30-day month the final week is
24–30 and the second-last week is 17–23. Ordinal weekday rules instead apply
only on that weekday, so use them when a specific meeting day is intended.

## Run lifecycle

Conditions use the run's initial start date in the local time zone with a
Gregorian calendar. Scheduled meetings use the selected occurrence's start,
including when it is in the future; ad-hoc meetings use their creation date.

Creation validates the complete source, filters entries, removes their `when`
fields, and saves the resulting YAML under its own content hash in the same
transaction as the run and initial event. Ordinary templates retain their
original snapshot bytes. No SQLite migration is needed.

The resolved snapshot drives the HUD, pacing, navigation, attendance rebuilds,
history details and exports. Crossing midnight, changing the system time zone,
editing the start time or editing the source template does not change an
existing run's agenda. Start a new run to evaluate the conditions again.
Existing snapshots without conditions keep their original agendas. For legacy
runs with missing/unreadable snapshots, the current definition fallback is
resolved against the saved start date in the current time zone; that fallback
cannot recover the original historical agenda.
