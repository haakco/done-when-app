//! Bounded RRULE date-condition parsing/evaluation and same-day schedule
//! window occurrence scanning in an explicit IANA timezone.

use std::collections::HashMap;

use chrono::{DateTime, Datelike, Days, LocalResult, NaiveDate, TimeZone, Utc};
use chrono_tz::Tz;
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::template::MeetingTemplate;

/// Recurrence frequencies accepted by `DateCondition`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "UPPERCASE")]
pub enum Frequency {
    Daily,
    Weekly,
    Monthly,
    Yearly,
}

impl Frequency {
    fn parse(raw: &str) -> Option<Self> {
        match raw {
            "DAILY" => Some(Self::Daily),
            "WEEKLY" => Some(Self::Weekly),
            "MONTHLY" => Some(Self::Monthly),
            "YEARLY" => Some(Self::Yearly),
            _ => None,
        }
    }
}

/// Gregorian weekday numbered 1 (Sunday) through 7 (Saturday), matching Foundation.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Weekday {
    Sunday = 1,
    Monday = 2,
    Tuesday = 3,
    Wednesday = 4,
    Thursday = 5,
    Friday = 6,
    Saturday = 7,
}

impl Weekday {
    /// Parse a template weekday name (short or full, case-insensitive).
    pub fn from_template_name(name: &str) -> Option<Self> {
        match name.to_ascii_lowercase().as_str() {
            "sun" | "sunday" => Some(Self::Sunday),
            "mon" | "monday" => Some(Self::Monday),
            "tue" | "tuesday" => Some(Self::Tuesday),
            "wed" | "wednesday" => Some(Self::Wednesday),
            "thu" | "thursday" => Some(Self::Thursday),
            "fri" | "friday" => Some(Self::Friday),
            "sat" | "saturday" => Some(Self::Saturday),
            _ => None,
        }
    }

    fn from_rrule_code(code: &str) -> Option<Self> {
        match code {
            "SU" => Some(Self::Sunday),
            "MO" => Some(Self::Monday),
            "TU" => Some(Self::Tuesday),
            "WE" => Some(Self::Wednesday),
            "TH" => Some(Self::Thursday),
            "FR" => Some(Self::Friday),
            "SA" => Some(Self::Saturday),
            _ => None,
        }
    }

    fn from_chrono(wd: chrono::Weekday) -> Self {
        match wd {
            chrono::Weekday::Sun => Self::Sunday,
            chrono::Weekday::Mon => Self::Monday,
            chrono::Weekday::Tue => Self::Tuesday,
            chrono::Weekday::Wed => Self::Wednesday,
            chrono::Weekday::Thu => Self::Thursday,
            chrono::Weekday::Fri => Self::Friday,
            chrono::Weekday::Sat => Self::Saturday,
        }
    }
}

/// A `BYDAY` selector with an optional signed ordinal (e.g. `-1FR`, `1MO`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DaySelector {
    pub weekday: Weekday,
    pub ordinal: Option<i32>,
}

/// Error returned when parsing an invalid bounded RRULE string.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct InvalidRule {
    pub message: String,
}

impl InvalidRule {
    fn new(message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
        }
    }
}

/// A date predicate using the bounded subset of iCalendar RRULE:
/// `FREQ`, `BYMONTH`, `BYMONTHDAY`, `BYDAY`, and `BYSETPOS`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DateCondition {
    frequency: Frequency,
    months: Vec<i32>,
    month_days: Vec<i32>,
    days: Vec<DaySelector>,
    positions: Vec<i32>,
}

impl DateCondition {
    /// Parse a bounded RRULE string (optional `RRULE:` prefix, uppercase keys).
    pub fn parse(rule: &str) -> Result<Self, InvalidRule> {
        let body = rule.strip_prefix("RRULE:").unwrap_or(rule);
        let parts = parse_parts(body)?;

        let frequency = parts
            .get("FREQ")
            .and_then(|raw| Frequency::parse(raw))
            .ok_or_else(|| InvalidRule::new("FREQ must be DAILY, WEEKLY, MONTHLY or YEARLY"))?;

        let months = parse_integers(parts.get("BYMONTH").copied(), "BYMONTH", 12, false)?;
        let month_days = parse_integers(parts.get("BYMONTHDAY").copied(), "BYMONTHDAY", 31, true)?;
        let positions = parse_integers(parts.get("BYSETPOS").copied(), "BYSETPOS", 366, true)?;
        let days = parse_byday(parts.get("BYDAY").copied())?;

        validate_combinations(frequency, &months, &month_days, &days, &positions)?;

        Ok(Self {
            frequency,
            months,
            month_days,
            days,
            positions,
        })
    }

    /// Evaluate the condition against `instant` interpreted in Gregorian `tz`.
    pub fn matches(&self, instant: DateTime<Utc>, tz: Tz) -> bool {
        let local_date = instant.with_timezone(&tz).date_naive();
        if !self.matches_selectors(local_date) {
            return false;
        }
        if self.positions.is_empty() {
            return true;
        }

        let candidates = self.collect_period_candidates(local_date);
        let len = candidates.len() as i32;
        self.positions.iter().any(|&pos| {
            let idx = if pos > 0 { pos - 1 } else { len + pos };
            if idx < 0 || idx >= len {
                return false;
            }
            candidates[idx as usize] == local_date
        })
    }

    fn collect_period_candidates(&self, target: NaiveDate) -> Vec<NaiveDate> {
        let mut candidates = Vec::new();
        let (start_month, end_month) = if self.frequency == Frequency::Yearly {
            (1, 12)
        } else {
            (target.month(), target.month())
        };
        let year = target.year();
        for month in start_month..=end_month {
            let len = days_in_month(year, month);
            for day in 1..=len {
                if let Some(d) = NaiveDate::from_ymd_opt(year, month, day)
                    && self.matches_selectors(d)
                {
                    candidates.push(d);
                }
            }
        }
        candidates
    }

    fn matches_selectors(&self, date: NaiveDate) -> bool {
        let year = date.year();
        let month = date.month();
        let day = date.day() as i32;

        if !self.months.is_empty() && !self.months.contains(&(month as i32)) {
            return false;
        }
        let month_len = days_in_month(year, month) as i32;
        if !self.month_days.is_empty()
            && !self
                .month_days
                .iter()
                .any(|&md| (if md > 0 { md } else { month_len + md + 1 }) == day)
        {
            return false;
        }
        if self.days.is_empty() {
            return true;
        }
        let wd = Weekday::from_chrono(date.weekday());
        self.days.iter().any(|sel| {
            if sel.weekday != wd {
                return false;
            }
            let Some(ordinal) = sel.ordinal else {
                return true;
            };
            let (index, count) = if self.frequency == Frequency::Yearly && self.months.is_empty() {
                (
                    date.ordinal() as i32,
                    if is_leap_year(year) { 366 } else { 365 },
                )
            } else {
                (day, month_len)
            };
            if ordinal > 0 {
                (index - 1) / 7 + 1 == ordinal
            } else {
                -((count - index) / 7 + 1) == ordinal
            }
        })
    }
}

fn parse_parts(body: &str) -> Result<HashMap<&str, &str>, InvalidRule> {
    const SUPPORTED: &[&str] = &["FREQ", "BYMONTH", "BYMONTHDAY", "BYDAY", "BYSETPOS"];
    let mut parts = HashMap::new();
    for part in body.split(';') {
        let mut iter = part.split('=');
        let key = iter.next();
        let val = iter.next();
        let extra = iter.next();
        let (Some(key), Some(val), None) = (key, val, extra) else {
            return Err(InvalidRule::new(
                "Expected KEY=VALUE parts separated by semicolons",
            ));
        };
        if val.is_empty() {
            return Err(InvalidRule::new(
                "Expected KEY=VALUE parts separated by semicolons",
            ));
        }
        if !SUPPORTED.contains(&key) {
            return Err(InvalidRule::new(format!("Unsupported RRULE part: {key}")));
        }
        if parts.insert(key, val).is_some() {
            return Err(InvalidRule::new(format!("Duplicate RRULE part: {key}")));
        }
    }
    Ok(parts)
}

fn parse_integers(
    raw: Option<&str>,
    key: &str,
    limit: i32,
    signed: bool,
) -> Result<Vec<i32>, InvalidRule> {
    let Some(raw) = raw else {
        return Ok(Vec::new());
    };
    let min = if signed { -limit } else { 1 };
    raw.split(',')
        .map(|token| {
            let digits = token
                .strip_prefix('-')
                .or_else(|| token.strip_prefix('+'))
                .unwrap_or(token);
            if digits.is_empty() || !digits.bytes().all(|b| b.is_ascii_digit()) {
                return Err(InvalidRule::new(format!(
                    "{key} expects nonzero integers in {min}...{limit}"
                )));
            }
            if !signed && token.starts_with('-') {
                return Err(InvalidRule::new(format!(
                    "{key} expects nonzero integers in {min}...{limit}"
                )));
            }
            let value = token.parse::<i32>().map_err(|_| {
                InvalidRule::new(format!("{key} expects nonzero integers in {min}...{limit}"))
            })?;
            if value == 0 || value < min || value > limit {
                return Err(InvalidRule::new(format!(
                    "{key} expects nonzero integers in {min}...{limit}"
                )));
            }
            Ok(value)
        })
        .collect()
}

fn parse_byday(raw: Option<&str>) -> Result<Vec<DaySelector>, InvalidRule> {
    let Some(raw) = raw else {
        return Ok(Vec::new());
    };
    raw.split(',')
        .map(|value| {
            let bytes = value.as_bytes();
            if bytes.len() < 2 {
                return Err(InvalidRule::new(
                    "BYDAY needs weekday codes MO, TU, WE, TH, FR, SA or SU",
                ));
            }
            let split_at = bytes.len() - 2;
            let (prefix, suffix) = (
                std::str::from_utf8(&bytes[..split_at])
                    .map_err(|_| InvalidRule::new("BYDAY needs valid ASCII weekday codes"))?,
                std::str::from_utf8(&bytes[split_at..])
                    .map_err(|_| InvalidRule::new("BYDAY needs valid ASCII weekday codes"))?,
            );
            let weekday = Weekday::from_rrule_code(suffix).ok_or_else(|| {
                InvalidRule::new("BYDAY needs weekday codes MO, TU, WE, TH, FR, SA or SU")
            })?;
            let ordinal = if prefix.is_empty() {
                None
            } else {
                parse_integers(Some(prefix), "BYDAY ordinal", 53, true)?
                    .into_iter()
                    .next()
            };
            Ok(DaySelector { weekday, ordinal })
        })
        .collect()
}

fn validate_combinations(
    frequency: Frequency,
    months: &[i32],
    month_days: &[i32],
    days: &[DaySelector],
    positions: &[i32],
) -> Result<(), InvalidRule> {
    if frequency == Frequency::Weekly && !month_days.is_empty() {
        return Err(InvalidRule::new("BYMONTHDAY cannot be used with WEEKLY"));
    }
    if days.iter().any(|d| d.ordinal.is_some())
        && frequency != Frequency::Monthly
        && frequency != Frequency::Yearly
    {
        return Err(InvalidRule::new("Ordinal BYDAY needs MONTHLY or YEARLY"));
    }
    if !positions.is_empty() {
        if frequency != Frequency::Monthly && frequency != Frequency::Yearly {
            return Err(InvalidRule::new(
                "BYSETPOS is supported only with MONTHLY or YEARLY",
            ));
        }
        if months.is_empty() && month_days.is_empty() && days.is_empty() {
            return Err(InvalidRule::new("BYSETPOS needs another BY selector"));
        }
    }
    Ok(())
}

fn is_leap_year(year: i32) -> bool {
    (year % 4 == 0 && year % 100 != 0) || year % 400 == 0
}

fn days_in_month(year: i32, month: u32) -> u32 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if is_leap_year(year) => 29,
        2 => 28,
        _ => 0,
    }
}

/// Same-day wall-clock meeting window. Templates without one are ad hoc.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DailyMeetingWindow {
    pub start_minutes: u32,
    pub end_minutes: u32,
}

impl DailyMeetingWindow {
    /// Construct a validated same-day window (`end_time > start_time`).
    pub fn new(start_time: &str, end_time: &str) -> Option<Self> {
        let start = time_to_minutes(start_time)?;
        let end = time_to_minutes(end_time)?;
        (end > start).then_some(Self {
            start_minutes: start,
            end_minutes: end,
        })
    }

    pub fn duration_minutes(&self) -> u32 {
        self.end_minutes - self.start_minutes
    }
}

/// Parse `"HH:MM"` (24h, 1 or 2 hour digits) into minutes since midnight.
pub fn time_to_minutes(t: &str) -> Option<u32> {
    let mut parts = t.split(':');
    let hour_str = parts.next()?;
    let min_str = parts.next()?;
    if parts.next().is_some() {
        return None;
    }
    if !(1..=2).contains(&hour_str.len()) || min_str.len() != 2 {
        return None;
    }
    if !hour_str.bytes().all(|b| b.is_ascii_digit()) || !min_str.bytes().all(|b| b.is_ascii_digit())
    {
        return None;
    }
    let hour = hour_str.parse::<u32>().ok()?;
    let minute = min_str.parse::<u32>().ok()?;
    (hour <= 23 && minute <= 59).then_some(hour * 60 + minute)
}

/// Concrete UTC interval for a scheduled meeting occurrence.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct Occurrence {
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
}

/// Resolve a local wall-clock minute on `date` in `tz` using strict matching
/// (skipping DST spring-forward gaps) and first occurrence on repeated times.
fn resolve_local_wall_clock(date: NaiveDate, minutes: u32, tz: Tz) -> Option<DateTime<Utc>> {
    let hour = minutes / 60;
    let minute = minutes % 60;
    match tz.with_ymd_and_hms(date.year(), date.month(), date.day(), hour, minute, 0) {
        LocalResult::Single(dt) => Some(dt.with_timezone(&Utc)),
        LocalResult::Ambiguous(first, _second) => Some(first.with_timezone(&Utc)),
        LocalResult::None => None,
    }
}

/// Scan up to 14 days forward in `tz` and return the first window whose `end > now`.
pub fn next_occurrence(
    window: &DailyMeetingWindow,
    days: &[Weekday],
    now: DateTime<Utc>,
    tz: Tz,
) -> Option<Occurrence> {
    let base_date = now.with_timezone(&tz).date_naive();

    for offset in 0..14u64 {
        let Some(date) = base_date.checked_add_days(Days::new(offset)) else {
            continue;
        };
        let wd = Weekday::from_chrono(date.weekday());
        if !days.is_empty() && !days.contains(&wd) {
            continue;
        }
        let Some(start) = resolve_local_wall_clock(date, window.start_minutes, tz) else {
            continue;
        };
        let Some(end) = resolve_local_wall_clock(date, window.end_minutes, tz) else {
            continue;
        };
        if end > now {
            return Some(Occurrence { start, end });
        }
    }
    None
}

/// Convenience wrapper for `next_occurrence` on a `MeetingTemplate`.
pub fn next_template_occurrence(
    template: &MeetingTemplate,
    now: DateTime<Utc>,
    tz: Tz,
) -> Option<Occurrence> {
    let window = template.schedule.as_ref()?;
    next_occurrence(window, &template.days, now, tz)
}
