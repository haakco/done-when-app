#!/usr/bin/env node
process.exit(1);
/**
 * Standalone verification script for `fixtures/meeting-hud/`.
 *
 * Re-implements the exact algorithms of `alchemyst/meeting_hud@c39a787f0bed5aed41779f6b59cbd805f8f477ff`
 * in zero-dependency Node ESM and checks:
 *   1. Valid JSON & schema completeness across all 5 fixture files
 *   2. Strict synthetic-names privacy check
 *   3. Exact numerical/behavioral conformance for pacing, rail invariants,
 *      bounded RRULE date conditions & schedules, FNV-1a participant ordering,
 *      roll call fallback, ratings, and Markdown export.
 */

import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const SOURCE_COMMIT = "c39a787f0bed5aed41779f6b59cbd805f8f477ff";

function readJson(name) {
  const fullPath = path.join(__dirname, name);
  const raw = fs.readFileSync(fullPath, "utf8");
  const parsed = JSON.parse(raw);
  assert.equal(parsed.schemaVersion, 1, `${name}: expected schemaVersion === 1`);
  assert.equal(parsed.sourceCommit, SOURCE_COMMIT, `${name}: sourceCommit mismatch`);
  return { raw, parsed };
}

function approxEqual(actual, expected, tol = 1e-9, label = "") {
  assert.ok(
    Math.abs(actual - expected) <= tol,
    `${label}: expected ${expected}, got ${actual} (diff=${Math.abs(actual - expected)})`
  );
}

// ── Privacy check ─────────────────────────────────────────────────────────────

const DISALLOWED_NAMES = [
  "carl",
  "chris",
  "dallas",
  "heidi",
  "alice",
  "bob",
  "alchemyst",
  "haakco",
];

function checkPrivacy(filename, rawText) {
  const lower = rawText.toLowerCase();
  for (const forbidden of DISALLOWED_NAMES) {
    const re = new RegExp(`\\b${forbidden}\\b`, "i");
    assert.ok(!re.test(lower), `${filename}: contains disallowed name "${forbidden}"`);
  }
}

// ── Participants & FNV-1a ─────────────────────────────────────────────────────

function slugify(name) {
  let out = "";
  let pendingHyphen = false;
  for (const ch of name.toLowerCase().trim()) {
    if (/^[a-z0-9]$/.test(ch)) {
      if (pendingHyphen && out.length > 0) out += "-";
      pendingHyphen = false;
      out += ch;
    } else {
      pendingHyphen = true;
    }
  }
  return out;
}

function isValidSlug(slug) {
  return /^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(slug);
}

function hashStr(s) {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}

function participantSortKey(runId, sectionSlug, slug) {
  return hashStr(`${runId} ${sectionSlug} ${slug}`);
}

function materializeParticipants(template, runId) {
  if (!template.sections.some((s) => s.participantOrder === "random")) return template;
  return {
    ...template,
    sections: template.sections.map((section) => {
      if (section.participantOrder !== "random") return section;
      const items = [...section.items];
      const indices = [];
      const block = [];
      items.forEach((item, i) => {
        if (item.isParticipant) {
          indices.push(i);
          block.push(item);
        }
      });
      if (block.length <= 1) return section;
      const ordered = [...block].sort((a, b) => {
        const ka = participantSortKey(runId, section.slug, a.slug);
        const kb = participantSortKey(runId, section.slug, b.slug);
        if (ka !== kb) return ka - kb;
        return a.slug < b.slug ? -1 : a.slug > b.slug ? 1 : 0;
      });
      indices.forEach((idx, k) => {
        items[idx] = ordered[k];
      });
      return { ...section, items };
    }),
  };
}

function buildSectionItems(sectionSpec, participants) {
  const items = [
    { slug: "section", path: `${sectionSpec.slug}/section`, title: "Section", kind: "item", isParticipant: false },
  ];
  for (const todo of sectionSpec.fixedPrefixTodos ?? []) {
    items.push({
      slug: todo.slug,
      path: `${sectionSpec.slug}/${todo.slug}`,
      title: todo.title,
      kind: todo.kind ?? "todo",
      isParticipant: false,
    });
  }
  if (sectionSpec.participantOrder) {
    for (const name of participants) {
      const s = slugify(name);
      items.push({
        slug: s,
        path: `${sectionSpec.slug}/${s}`,
        title: name,
        kind: "todo",
        isParticipant: true,
      });
    }
  }
  return items;
}

function applyingRollCall(source, attendance, runId) {
  const names = attendance?.present ?? source.participants;
  const sections = source.sections.map((section) => {
    if (!section.participantOrder) return section;
    const old = section.items;
    const firstPartIdx = old.findIndex((i) => i.isParticipant);
    const insertion = firstPartIdx >= 0 ? firstPartIdx : old.length;
    const items = old.filter((i) => !i.isParticipant);
    const generated = names.map((name) => {
      const s = slugify(name);
      return {
        slug: s,
        path: `${section.slug}/${s}`,
        title: name,
        kind: "todo",
        isParticipant: true,
      };
    });
    items.splice(insertion, 0, ...generated);
    return { ...section, items };
  });
  return materializeParticipants({ ...source, participants: names, sections }, runId);
}

// ── Pacing & Rail ─────────────────────────────────────────────────────────────

function checkableItems(section) {
  if (section.machineAction) return [];
  const todos = section.items.filter((i) => i.kind === "todo" || i.kind === "rating");
  return todos.length === 0 ? section.items.slice(0, 1) : todos;
}

function getCompletedPaths(events) {
  const completed = new Set();
  for (const ev of events) {
    if (ev.eventType === "completed") completed.add(ev.path);
    else if (ev.eventType === "uncompleted") completed.delete(ev.path);
  }
  return completed;
}

function computeMeetingElapsedTimes(template, events, startedAtMs, nowMs) {
  if (nowMs <= startedAtMs) return {};
  const firstSectionWithItems = template.sections.find((s) => s.items.length > 0);
  if (!firstSectionWithItems) return {};
  const firstPath = firstSectionWithItems.items[0].path;

  const discussionByPath = new Map();
  for (const section of template.sections) {
    if (section.items.length === 0) continue;
    const discussion = section.items[0].path;
    for (const item of section.items) {
      discussionByPath.set(item.path, discussion);
    }
  }

  const firstActivation = events.findIndex((e) => e.eventType === "activated");
  const earliest = events.length > 0
    ? Math.min(...events.map((e) => Date.parse(e.timestamp)))
    : startedAtMs;

  const ordered = events.map((event, index) => {
    const rawTime = Date.parse(event.timestamp);
    const time = index === firstActivation ? Math.min(rawTime, Math.min(startedAtMs, earliest)) : rawTime;
    return { index, event, time };
  });
  ordered.sort((a, b) => (a.time === b.time ? a.index - b.index : a.time - b.time));

  let owner = firstPath;
  let cursor = startedAtMs;
  const totals = {};

  for (const { event, time } of ordered) {
    if (time > nowMs) continue;
    const discussion = discussionByPath.get(event.path);
    if (!discussion) continue;
    const boundary = Math.max(startedAtMs, time);
    if (boundary > cursor) {
      totals[owner] = (totals[owner] ?? 0) + (boundary - cursor);
      cursor = boundary;
    }
    if (event.eventType === "activated") {
      owner = event.path;
    } else if (event.eventType === "deactivated" || event.eventType === "completed") {
      if (owner === event.path) owner = discussion;
    }
  }
  totals[owner] = (totals[owner] ?? 0) + (nowMs - cursor);
  return totals;
}

class SectionWeights {
  constructor(sections) {
    const largest = sections.length > 0 ? Math.max(...sections.map((s) => s.weight)) : 0;
    this.scale = largest > 0 ? largest : 1;
    this.total = sections.reduce((acc, s) => acc + s.weight / this.scale, 0);
  }
  share(section) {
    return this.total > 0 ? (section.weight / this.scale) / this.total : 0;
  }
}

function waterFillLevel(elapsed, pool) {
  const desc = [...elapsed].sort((a, b) => b - a);
  let lockedMs = 0;
  for (let m = 0; m < desc.length; m++) {
    const level = (pool - lockedMs) / (desc.length - m);
    if (level >= desc[m]) return level;
    lockedMs += desc[m];
  }
  return 0;
}

function computePacing(template, events, completedPaths, nowMs, startedAtMs) {
  const totalMs = template.durationMinutes * 60_000;
  const elapsedMs = Math.max(0, nowMs - startedAtMs);
  const remainingMs = Math.max(0, totalMs - elapsedMs);
  const leafElapsed = computeMeetingElapsedTimes(template, events, startedAtMs, nowMs);
  const elapsed = (p) => leafElapsed[p] ?? 0;

  const completedSections = new Set();
  for (const section of template.sections) {
    const checkable = checkableItems(section);
    if (checkable.length > 0 && checkable.every((i) => completedPaths.has(i.path))) {
      completedSections.add(section.slug);
    }
  }

  const incompleteSections = template.sections.filter((s) => !completedSections.has(s.slug));
  const remainingWeights = new SectionWeights(incompleteSections);
  const originalWeights = new SectionWeights(template.sections);
  const futureShareBySection = {};

  const sections = template.sections.map((section) => {
    const isComplete = completedSections.has(section.slug);
    const sectionElapsed = section.items.reduce((acc, item) => acc + elapsed(item.path), 0);
    const futureShareMs = isComplete ? 0 : remainingWeights.share(section) * remainingMs;
    futureShareBySection[section.slug] = futureShareMs;
    const allocatedMs = isComplete ? sectionElapsed : sectionElapsed + futureShareMs;
    const fairShareMs = originalWeights.share(section) * totalMs;
    const isOverdue = !isComplete && fairShareMs > 0 && sectionElapsed > fairShareMs;
    const completedWithinPace = isComplete ? fairShareMs === 0 || sectionElapsed <= fairShareMs : null;

    return {
      slug: section.slug,
      path: section.slug,
      title: section.title,
      weight: section.weight,
      allocatedMs,
      elapsedMs: sectionElapsed,
      fairShareMs,
      isComplete,
      isOverdue,
      completedWithinPace,
    };
  });

  const todoAllocations = {};
  let bankedMs = 0;

  template.sections.forEach((section, index) => {
    const sectionAlloc = sections[index];
    const futureShareMs = futureShareBySection[section.slug] ?? 0;
    const todoItems = checkableItems(section);
    const todoPathSet = new Set(todoItems.map((i) => i.path));
    const kindItems = section.items.filter((i) => !todoPathSet.has(i.path));
    const todoOriginalShare = todoItems.length === 0 ? 0 : sectionAlloc.fairShareMs / todoItems.length;

    for (const item of kindItems) {
      const itemElapsed = elapsed(item.path);
      todoAllocations[item.path] = {
        path: item.path,
        allocatedMs: itemElapsed,
        originalAllocatedMs: 0,
        elapsedMs: itemElapsed,
        isComplete: false,
      };
    }

    if (todoItems.length === 0) return;

    const incompleteElapsed = todoItems
      .filter((t) => !completedPaths.has(t.path))
      .map((t) => elapsed(t.path));
    const pool = futureShareMs + incompleteElapsed.reduce((a, b) => a + b, 0);
    const waterline = waterFillLevel(incompleteElapsed, pool);

    for (const todo of todoItems) {
      const isComplete = completedPaths.has(todo.path);
      const todoElapsed = elapsed(todo.path);
      const todoAllocated = isComplete ? todoElapsed : Math.max(todoElapsed, waterline);
      bankedMs += isComplete
        ? todoOriginalShare - todoElapsed
        : -Math.max(0, todoElapsed - todoOriginalShare);
      todoAllocations[todo.path] = {
        path: todo.path,
        allocatedMs: todoAllocated,
        originalAllocatedMs: todoOriginalShare,
        elapsedMs: todoElapsed,
        isComplete,
      };
    }
  });

  return { totalMs, elapsedMs, remainingMs, sections, todoAllocations, bankedMs };
}

function getPaceStatus(elapsedMs, allocatedMs, isActive) {
  if (allocatedMs === 0) return "normal";
  const ratio = elapsedMs / allocatedMs;
  if (ratio <= 1.0) return "normal";
  if (ratio <= 1.25) return "amber";
  if (!isActive) return "danger";
  return "pulse";
}

function computeRailLayout(template, pacing, activePath) {
  const norm = pacing.totalMs > 0 ? pacing.totalMs : 1;
  const sections = [];
  const blocks = [];
  let cursorMs = 0;

  const activeSectionIdx = template.sections.findIndex((s) => s.items.some((i) => i.path === activePath));

  for (const sectionAlloc of pacing.sections) {
    const tplIdx = template.sections.findIndex((s) => s.slug === sectionAlloc.slug);
    if (tplIdx < 0) continue;
    const tpl = template.sections[tplIdx];

    const sectionTop = cursorMs;
    const sectionBottom = cursorMs + sectionAlloc.allocatedMs;
    const isActive = tpl.items.some((i) => i.path === activePath);
    const isPastIncomplete = !sectionAlloc.isComplete && !isActive && activeSectionIdx > tplIdx;

    sections.push({
      slug: sectionAlloc.slug,
      path: sectionAlloc.path,
      title: sectionAlloc.title,
      isComplete: sectionAlloc.isComplete,
      isActive,
      isPastIncomplete,
      isOverdue: sectionAlloc.isOverdue,
      completedWithinPace: sectionAlloc.completedWithinPace,
      top: sectionTop / norm,
      bottom: sectionBottom / norm,
      span: (sectionBottom - sectionTop) / norm,
    });

    let leafCursorMs = sectionTop;
    for (const item of tpl.items) {
      const alloc = pacing.todoAllocations[item.path];
      const elapsedMs = alloc?.elapsedMs ?? 0;
      const isItemComplete = alloc?.isComplete ?? false;
      const isItemActive = item.path === activePath;
      const claimMs = alloc?.allocatedMs ?? elapsedMs;
      const fillMs = elapsedMs;
      const originalMs = item.kind !== "item" ? (alloc?.originalAllocatedMs ?? 0) : 0;
      const isOver = item.kind !== "item" && fillMs > originalMs;
      const normalFillMs = isOver ? originalMs : fillMs;

      const top = leafCursorMs / norm;
      const bottom = (leafCursorMs + claimMs) / norm;
      const fillTop = top;
      const fillBottom = top + normalFillMs / norm;
      const overTop = isOver ? top + originalMs / norm : top;
      const overBottom = isOver ? top + fillMs / norm : top;

      blocks.push({
        path: item.path,
        kind: item.kind,
        isComplete: isItemComplete,
        isActive: isItemActive,
        top,
        bottom,
        span: bottom - top,
        fill: { top: fillTop, bottom: fillBottom, span: fillBottom - fillTop },
        overFill: { top: overTop, bottom: overBottom, span: overBottom - overTop },
      });

      leafCursorMs += claimMs;
    }

    cursorMs += sectionAlloc.allocatedMs;
  }

  return { sections, blocks, nowLine: pacing.elapsedMs / norm };
}

// ── DateCondition & Schedule ──────────────────────────────────────────────────

const WEEKDAY_CODES = { SU: 1, MO: 2, TU: 3, WE: 4, TH: 5, FR: 6, SA: 7 };
const WEEKDAY_SHORT = { Sun: 1, Mon: 2, Tue: 3, Wed: 4, Thu: 5, Fri: 6, Sat: 7 };

function parseIntegers(raw, key, limit, signed = true) {
  if (raw === undefined) return [];
  return raw.split(",").map((token) => {
    const digits = token.startsWith("-") || token.startsWith("+") ? token.slice(1) : token;
    if (!/^[0-9]+$/.test(digits)) {
      throw new Error(`${key} expects nonzero integers`);
    }
    if (!signed && token.startsWith("-")) {
      throw new Error(`${key} must be unsigned`);
    }
    const val = Number(token);
    if (!Number.isSafeInteger(val) || val === 0 || val < (signed ? -limit : 1) || val > limit) {
      throw new Error(`${key} out of bounds`);
    }
    return val;
  });
}

function parseDateCondition(rule) {
  const body = rule.startsWith("RRULE:") ? rule.slice(6) : rule;
  const parts = {};
  const supported = new Set(["FREQ", "BYMONTH", "BYMONTHDAY", "BYDAY", "BYSETPOS"]);
  for (const part of body.split(";")) {
    const pair = part.split("=");
    if (pair.length !== 2 || pair[1].length === 0) {
      throw new Error("Expected KEY=VALUE parts separated by semicolons");
    }
    const [key, val] = pair;
    if (!supported.has(key)) throw new Error(`Unsupported RRULE part: ${key}`);
    if (key in parts) throw new Error(`Duplicate RRULE part: ${key}`);
    parts[key] = val;
  }
  const freq = parts.FREQ;
  if (!["DAILY", "WEEKLY", "MONTHLY", "YEARLY"].includes(freq)) {
    throw new Error("FREQ must be DAILY, WEEKLY, MONTHLY or YEARLY");
  }
  const months = parseIntegers(parts.BYMONTH, "BYMONTH", 12, false);
  const monthDays = parseIntegers(parts.BYMONTHDAY, "BYMONTHDAY", 31, true);
  const positions = parseIntegers(parts.BYSETPOS, "BYSETPOS", 366, true);
  const days = (parts.BYDAY ? parts.BYDAY.split(",") : []).map((value) => {
    const code = value.slice(-2);
    const weekday = WEEKDAY_CODES[code];
    if (!weekday || value.length < 2) throw new Error("Invalid BYDAY code");
    const prefix = value.slice(0, -2);
    const ordinal = prefix.length === 0 ? null : parseIntegers(prefix, "BYDAY ordinal", 53, true)[0];
    return { weekday, ordinal };
  });

  if (freq === "WEEKLY" && monthDays.length > 0) {
    throw new Error("BYMONTHDAY cannot be used with WEEKLY");
  }
  if (days.some((d) => d.ordinal !== null) && freq !== "MONTHLY" && freq !== "YEARLY") {
    throw new Error("Ordinal BYDAY needs MONTHLY or YEARLY");
  }
  if (positions.length > 0) {
    if (freq !== "MONTHLY" && freq !== "YEARLY") {
      throw new Error("BYSETPOS is supported only with MONTHLY or YEARLY");
    }
    if (months.length === 0 && monthDays.length === 0 && days.length === 0) {
      throw new Error("BYSETPOS needs another BY selector");
    }
  }
  return { frequency: freq, months, monthDays, days, positions };
}

function getZonedYMD(epochMs, timeZone) {
  const fmt = new Intl.DateTimeFormat("en-US", {
    timeZone,
    year: "numeric",
    month: "numeric",
    day: "numeric",
    weekday: "short",
    hour: "numeric",
    minute: "numeric",
    second: "numeric",
    hour12: false,
  });
  const parts = Object.fromEntries(fmt.formatToParts(new Date(epochMs)).map((p) => [p.type, p.value]));
  const hour = Number(parts.hour) % 24;
  return {
    year: Number(parts.year),
    month: Number(parts.month),
    day: Number(parts.day),
    weekday: WEEKDAY_SHORT[parts.weekday],
    hour,
    minute: Number(parts.minute),
    second: Number(parts.second),
  };
}

function daysInMonth(year, month) {
  return new Date(Date.UTC(year, month, 0)).getUTCDate();
}

function isLeapYear(year) {
  return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
}

function dayOfYear(year, month, day) {
  const utc = Date.UTC(year, month - 1, day);
  const jan1 = Date.UTC(year, 0, 1);
  return Math.floor((utc - jan1) / 86_400_000) + 1;
}

function weekdayOfYMD(year, month, day) {
  return new Date(Date.UTC(year, month - 1, day)).getUTCDay() + 1; // 1=Sun..7=Sat
}

function matchesSelectorsYMD(cond, year, month, day) {
  if (cond.months.length > 0 && !cond.months.includes(month)) return false;
  const monthLength = daysInMonth(year, month);
  if (
    cond.monthDays.length > 0 &&
    !cond.monthDays.some((md) => (md > 0 ? md : monthLength + md + 1) === day)
  ) {
    return false;
  }
  if (cond.days.length === 0) return true;
  const wd = weekdayOfYMD(year, month, day);
  return cond.days.some((sel) => {
    if (sel.weekday !== wd) return false;
    if (sel.ordinal === null) return true;
    if (cond.frequency === "YEARLY" && cond.months.length === 0) {
      const index = dayOfYear(year, month, day);
      const count = isLeapYear(year) ? 366 : 365;
      return sel.ordinal > 0
        ? Math.floor((index - 1) / 7) + 1 === sel.ordinal
        : -(Math.floor((count - index) / 7) + 1) === sel.ordinal;
    } else {
      const index = day;
      const count = monthLength;
      return sel.ordinal > 0
        ? Math.floor((index - 1) / 7) + 1 === sel.ordinal
        : -(Math.floor((count - index) / 7) + 1) === sel.ordinal;
    }
  });
}

function matchesDateCondition(cond, epochMs, timeZone) {
  const { year, month, day } = getZonedYMD(epochMs, timeZone);
  if (!matchesSelectorsYMD(cond, year, month, day)) return false;
  if (cond.positions.length === 0) return true;

  const candidates = [];
  if (cond.frequency === "YEARLY") {
    for (let m = 1; m <= 12; m++) {
      const len = daysInMonth(year, m);
      for (let d = 1; d <= len; d++) {
        if (matchesSelectorsYMD(cond, year, m, d)) candidates.push(`${year}-${m}-${d}`);
      }
    }
  } else {
    const len = daysInMonth(year, month);
    for (let d = 1; d <= len; d++) {
      if (matchesSelectorsYMD(cond, year, month, d)) candidates.push(`${year}-${month}-${d}`);
    }
  }
  const targetKey = `${year}-${month}-${day}`;
  return cond.positions.some((pos) => {
    const idx = pos > 0 ? pos - 1 : candidates.length + pos;
    return idx >= 0 && idx < candidates.length && candidates[idx] === targetKey;
  });
}

function addDaysYMD(year, month, day, delta) {
  const d = new Date(Date.UTC(year, month - 1, day + delta));
  return { year: d.getUTCFullYear(), month: d.getUTCMonth() + 1, day: d.getUTCDate() };
}

function resolveLocalWallClock(year, month, day, hour, minute, timeZone) {
  // Search around the UTC guess for an instant whose zoned components match exactly
  // (Foundation matchingPolicy: .strict, repeatedTimePolicy: .first).
  const approx = Date.UTC(year, month - 1, day, hour, minute, 0);
  const matches = [];
  for (let offsetMin = -18 * 60; offsetMin <= 18 * 60; offsetMin += 15) {
    const candidate = approx + offsetMin * 60_000;
    const z = getZonedYMD(candidate, timeZone);
    if (z.year === year && z.month === month && z.day === day && z.hour === hour && z.minute === minute && z.second === 0) {
      matches.push(candidate);
    }
  }
  return matches.length > 0 ? Math.min(...matches) : null;
}

function nextOccurrence(schedule, days, nowMs, timeZone) {
  const [sh, sm] = schedule.startTime.split(":").map(Number);
  const [eh, em] = schedule.endTime.split(":").map(Number);
  const dayNames = { sun: 1, mon: 2, tue: 3, wed: 4, thu: 5, fri: 6, sat: 7 };
  const allowedWeekdays = new Set(days.map((d) => dayNames[d.toLowerCase()]));
  const baseYMD = getZonedYMD(nowMs, timeZone);

  for (let offset = 0; offset < 14; offset++) {
    const { year, month, day } = addDaysYMD(baseYMD.year, baseYMD.month, baseYMD.day, offset);
    const wd = weekdayOfYMD(year, month, day);
    if (allowedWeekdays.size > 0 && !allowedWeekdays.has(wd)) continue;
    const start = resolveLocalWallClock(year, month, day, sh, sm, timeZone);
    const end = resolveLocalWallClock(year, month, day, eh, em, timeZone);
    if (start === null || end === null) continue;
    if (end > nowMs) return { start, end };
  }
  return null;
}

// ── MarkdownExport ────────────────────────────────────────────────────────────

function fmtMs(ms) {
  const s = Math.floor(ms / 1000);
  const m = Math.floor(s / 60);
  const sec = s % 60;
  return m > 0 ? `${m}m ${sec}s` : `${sec}s`;
}

function wallClockUTC(epochMs) {
  const d = new Date(epochMs);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}`;
}

function formatWeight(w) {
  return Number.isInteger(w) ? String(w) : String(w);
}

function renderMarkdown({ run, template, events, notes, ratings, finishedAt }) {
  const startedAtMs = Date.parse(run.startedAt);
  const finishedAtMs = Date.parse(run.completedAt ?? finishedAt);
  const actualMinutes = Math.max(0, Math.round((finishedAtMs - startedAtMs) / 60_000));
  const completedPaths = getCompletedPaths(events);
  const spinOffs = notes.filter((n) => n.kind === "spin-off");
  const elapsedByPath = computeMeetingElapsedTimes(template, events, startedAtMs, finishedAtMs);

  const lines = [];
  lines.push("---");
  lines.push(`title: ${template.title}`);
  lines.push(`startedAt: ${new Date(startedAtMs).toISOString()}`);
  lines.push(`finishedAt: ${new Date(finishedAtMs).toISOString()}`);
  lines.push(`plannedDurationMinutes: ${run.durationMinutes}`);
  lines.push(`actualDurationMinutes: ${actualMinutes}`);
  lines.push("---");
  lines.push("");

  lines.push(`**${template.title}**  `);
  lines.push(
    `Started: ${wallClockUTC(startedAtMs)} · Finished: ${wallClockUTC(finishedAtMs)} ` +
      `· Planned: ${run.durationMinutes}m · Actual: ${actualMinutes}m`
  );
  lines.push("");
  lines.push("---");
  lines.push("");

  for (const section of template.sections) {
    const sectionElapsedMs = section.items.reduce((acc, item) => acc + (elapsedByPath[item.path] ?? 0), 0);
    const isComplete = checkableItems(section).every((item) => completedPaths.has(item.path));
    const durationStr = sectionElapsedMs > 0 ? ` — ${fmtMs(sectionElapsedMs)}` : "";
    const checkStr = isComplete ? " ✓" : "";

    lines.push(`# ${section.title} (${formatWeight(section.weight)})${durationStr}${checkStr}`);
    lines.push("");

    for (const paragraph of section.paragraphs ?? []) {
      lines.push(paragraph);
      lines.push("");
    }

    for (const sectionNote of notes) {
      const trimmed = sectionNote.body.trim();
      if (
        (sectionNote.path === section.slug || sectionNote.path === `${section.slug}/section`) &&
        sectionNote.kind === "item" &&
        trimmed.length > 0
      ) {
        lines.push(`**Notes:** ${trimmed}`);
        lines.push("");
      }
    }

    for (const todo of section.items) {
      if (todo.slug === "section") continue;
      const done = completedPaths.has(todo.path);
      const todoElapsedMs = elapsedByPath[todo.path] ?? 0;
      const todoDuration = todoElapsedMs > 5000 ? ` — ${fmtMs(todoElapsedMs)}` : "";
      const marker = todo.kind !== "item" ? `- [${done ? "x" : " "}]` : "-";
      lines.push(`${marker} ${todo.title}${todoDuration}`);

      if (todo.kind === "rating") {
        const scores = (template.participants ?? [])
          .map((name) => {
            const val = ratings?.[todo.path]?.[name];
            return val !== undefined ? `${name}: ${val}/10` : null;
          })
          .filter(Boolean);
        if (scores.length > 0) lines.push(`  > ${scores.join(", ")}`);
      }

      const itemNote = notes.find(
        (n) => n.path === todo.path && n.kind === "item" && n.body.trim().length > 0
      );
      if (itemNote) {
        lines.push(
          itemNote.body
            .trim()
            .split("\n")
            .map((l) => `  > ${l}`)
            .join("\n")
        );
      }
    }

    lines.push("");
  }

  if (spinOffs.length > 0) {
    lines.push("---");
    lines.push("");
    lines.push("## Spin-offs");
    lines.push("");
    for (const sp of spinOffs) {
      const prefix = sp.path ? `[${sp.path}] ` : "";
      lines.push(`- ${prefix}${sp.body}`);
    }
    lines.push("");
  }

  return lines.join("\n");
}

// ── Verification Runners ──────────────────────────────────────────────────────

let totalChecks = 0;

function verifyTimingAndPacing() {
  const { raw, parsed } = readJson("timing-and-pacing.json");
  checkPrivacy("timing-and-pacing.json", raw);
  assert.ok(Array.isArray(parsed.cases) && parsed.cases.length >= 6);

  for (const c of parsed.cases) {
    const startedAtMs = Date.parse(c.startedAt);
    const nowMs = Date.parse(c.now);
    const completed = getCompletedPaths(c.events);
    const pacing = computePacing(c.template, c.events, completed, nowMs, startedAtMs);

    approxEqual(pacing.totalMs, c.expected.totalMs, 1e-6, `${c.id}.totalMs`);
    approxEqual(pacing.elapsedMs, c.expected.elapsedMs, 1e-6, `${c.id}.elapsedMs`);
    approxEqual(pacing.remainingMs, c.expected.remainingMs, 1e-6, `${c.id}.remainingMs`);
    approxEqual(pacing.bankedMs, c.expected.bankedMs, 1e-6, `${c.id}.bankedMs`);

    assert.equal(pacing.sections.length, c.expected.sections.length, `${c.id}.sections.length`);
    for (let i = 0; i < pacing.sections.length; i++) {
      const act = pacing.sections[i];
      const exp = c.expected.sections[i];
      assert.equal(act.slug, exp.slug, `${c.id}.section[${i}].slug`);
      approxEqual(act.allocatedMs, exp.allocatedMs, 1e-6, `${c.id}.${exp.slug}.allocatedMs`);
      approxEqual(act.elapsedMs, exp.elapsedMs, 1e-6, `${c.id}.${exp.slug}.elapsedMs`);
      approxEqual(act.fairShareMs, exp.fairShareMs, 1e-6, `${c.id}.${exp.slug}.fairShareMs`);
      assert.equal(act.isComplete, exp.isComplete, `${c.id}.${exp.slug}.isComplete`);
      assert.equal(act.isOverdue, exp.isOverdue, `${c.id}.${exp.slug}.isOverdue`);
      assert.equal(act.completedWithinPace, exp.completedWithinPace, `${c.id}.${exp.slug}.completedWithinPace`);
    }

    assert.deepEqual(
      Object.keys(pacing.todoAllocations).sort(),
      Object.keys(c.expected.todoAllocations).sort(),
      `${c.id}.todoAllocations keys`
    );
    for (const [p, expAlloc] of Object.entries(c.expected.todoAllocations)) {
      const actAlloc = pacing.todoAllocations[p];
      approxEqual(actAlloc.allocatedMs, expAlloc.allocatedMs, 1e-6, `${c.id}.${p}.allocatedMs`);
      approxEqual(actAlloc.originalAllocatedMs, expAlloc.originalAllocatedMs, 1e-6, `${c.id}.${p}.originalAllocatedMs`);
      approxEqual(actAlloc.elapsedMs, expAlloc.elapsedMs, 1e-6, `${c.id}.${p}.elapsedMs`);
      assert.equal(actAlloc.isComplete, expAlloc.isComplete, `${c.id}.${p}.isComplete`);
    }
    totalChecks++;
  }

  for (const sc of parsed.paceStatusCases) {
    assert.equal(
      getPaceStatus(sc.elapsedMs, sc.allocatedMs, sc.isActive),
      sc.expected,
      `paceStatus(${sc.elapsedMs}, ${sc.allocatedMs}, ${sc.isActive})`
    );
    totalChecks++;
  }
}

function verifyRailLayout() {
  const { raw, parsed } = readJson("rail-layout.json");
  checkPrivacy("rail-layout.json", raw);
  assert.ok(Array.isArray(parsed.cases) && parsed.cases.length >= 4);

  for (const c of parsed.cases) {
    const startedAtMs = Date.parse(c.startedAt);
    const nowMs = Date.parse(c.now);
    const completed = getCompletedPaths(c.events);
    const pacing = computePacing(c.template, c.events, completed, nowMs, startedAtMs);
    const rail = computeRailLayout(c.template, pacing, c.activePath);

    approxEqual(rail.nowLine, c.expected.nowLine, 1e-9, `${c.id}.nowLine`);
    assert.equal(rail.nowLine > 1, c.expected.overtime.isOvertime, `${c.id}.isOvertime`);
    approxEqual(Math.max(0, rail.nowLine - 1), c.expected.overtime.overtimeFraction, 1e-9, `${c.id}.overtimeFraction`);

    assert.equal(rail.sections.length, c.expected.sectionBands.length);
    for (let i = 0; i < rail.sections.length; i++) {
      const a = rail.sections[i];
      const e = c.expected.sectionBands[i];
      assert.equal(a.slug, e.slug);
      assert.equal(a.isComplete, e.isComplete, `${c.id}.${e.slug}.isComplete`);
      assert.equal(a.isActive, e.isActive, `${c.id}.${e.slug}.isActive`);
      assert.equal(a.isPastIncomplete, e.isPastIncomplete, `${c.id}.${e.slug}.isPastIncomplete`);
      assert.equal(a.isOverdue, e.isOverdue, `${c.id}.${e.slug}.isOverdue`);
      assert.equal(a.completedWithinPace, e.completedWithinPace);
      approxEqual(a.top, e.top, 1e-9, `${c.id}.${e.slug}.top`);
      approxEqual(a.bottom, e.bottom, 1e-9, `${c.id}.${e.slug}.bottom`);
      approxEqual(a.span, e.span, 1e-9, `${c.id}.${e.slug}.span`);
    }

    assert.equal(rail.blocks.length, c.expected.leafBlocks.length);
    for (let i = 0; i < rail.blocks.length; i++) {
      const a = rail.blocks[i];
      const e = c.expected.leafBlocks[i];
      assert.equal(a.path, e.path);
      assert.equal(a.kind, e.kind);
      assert.equal(a.isComplete, e.isComplete);
      assert.equal(a.isActive, e.isActive);
      approxEqual(a.top, e.top, 1e-9, `${c.id}.${e.path}.top`);
      approxEqual(a.bottom, e.bottom, 1e-9, `${c.id}.${e.path}.bottom`);
      approxEqual(a.fill.top, e.fill.top, 1e-9, `${c.id}.${e.path}.fill.top`);
      approxEqual(a.fill.bottom, e.fill.bottom, 1e-9, `${c.id}.${e.path}.fill.bottom`);
      approxEqual(a.fill.span, e.fill.span, 1e-9, `${c.id}.${e.path}.fill.span`);
      approxEqual(a.overFill.top, e.overFill.top, 1e-9, `${c.id}.${e.path}.overFill.top`);
      approxEqual(a.overFill.bottom, e.overFill.bottom, 1e-9, `${c.id}.${e.path}.overFill.bottom`);
      approxEqual(a.overFill.span, e.overFill.span, 1e-9, `${c.id}.${e.path}.overFill.span`);
    }

    // Check invariants directly
    const contiguousSections =
      Math.abs(rail.sections[0].top) < 1e-9 &&
      rail.sections.slice(1).every((s, idx) => Math.abs(rail.sections[idx].bottom - s.top) < 1e-9);
    assert.ok(contiguousSections, `${c.id}: sections must start at 0 and be contiguous`);

    const i1 = contiguousSections && Math.abs(rail.sections[rail.sections.length - 1].bottom - 1) < 1e-9;
    assert.equal(i1, c.expected.invariants.I1_sectionsTileRail, `${c.id}: I1 mismatch`);

    if (c.expected.invariants.I1_allZeroSectionsEndAtNowLine) {
      approxEqual(rail.sections[rail.sections.length - 1].bottom, rail.nowLine, 1e-9, `${c.id}: allZero ends at nowLine`);
    }
    if (c.expected.invariants.I1_overtimeExtendsPastOne) {
      assert.ok(rail.sections[rail.sections.length - 1].bottom > 1, `${c.id}: overtime bottom > 1`);
    }

    const i2 = rail.sections.every((sec) => {
      const sb = rail.blocks.filter((b) => b.path.startsWith(`${sec.slug}/`));
      if (sb.length === 0) return true;
      return (
        Math.abs(sb[0].top - sec.top) < 1e-9 &&
        Math.abs(sb[sb.length - 1].bottom - sec.bottom) < 1e-9 &&
        sb.slice(1).every((b, idx) => Math.abs(sb[idx].bottom - b.top) < 1e-9)
      );
    });
    assert.equal(i2, c.expected.invariants.I2_leavesTileSection, `${c.id}: I2 mismatch`);

    const fillTotalMs =
      rail.blocks.reduce((acc, b) => acc + b.fill.span + b.overFill.span, 0) * pacing.totalMs;
    const i3 = Math.abs(fillTotalMs - pacing.elapsedMs) < 1;
    assert.equal(i3, c.expected.invariants.I3_fillEqualsElapsed, `${c.id}: I3 mismatch`);

    const filledBlocks = rail.blocks.filter((b) => b.fill.span > 0 || b.overFill.span > 0);
    const lastFilled = filledBlocks[filledBlocks.length - 1];
    const i4 = lastFilled ? Math.abs(Math.max(lastFilled.fill.bottom, lastFilled.overFill.bottom) - rail.nowLine) < 1e-9 : false;
    assert.equal(i4, c.expected.invariants.I4_lastFillMeetsNowLine, `${c.id}: I4 mismatch`);

    const fits = rail.blocks.every(
      (b) => b.fill.top >= b.top - 1e-9 && b.overFill.bottom <= b.bottom + 1e-9
    );
    assert.equal(fits, c.expected.invariants.fillFitsInsideBlock, `${c.id}: fillFitsInsideBlock`);

    totalChecks++;
  }
}

function verifyDateConditions() {
  const { raw, parsed } = readJson("date-conditions.json");
  checkPrivacy("date-conditions.json", raw);

  for (const vc of parsed.validRuleChecks) {
    const cond = parseDateCondition(vc.rule);
    for (const chk of vc.checks) {
      const actual = matchesDateCondition(cond, Date.parse(chk.timestamp), vc.timeZone);
      assert.equal(actual, chk.matches, `${vc.id} @ ${chk.timestamp} (${vc.timeZone})`);
      totalChecks++;
    }
  }

  for (const badRule of parsed.invalidRules) {
    assert.throws(() => parseDateCondition(badRule), `Expected invalid rule to throw: ${JSON.stringify(badRule)}`);
    totalChecks++;
  }

  for (const sc of parsed.scheduleOccurrenceCases) {
    const occ = nextOccurrence(
      { startTime: sc.startTime, endTime: sc.endTime },
      sc.days,
      Date.parse(sc.now),
      sc.timeZone
    );
    assert.ok(occ !== null, `${sc.id}: expected occurrence`);
    assert.equal(new Date(occ.start).toISOString(), sc.expectedStart, `${sc.id}.start`);
    assert.equal(new Date(occ.end).toISOString(), sc.expectedEnd, `${sc.id}.end`);
    totalChecks++;
  }

  // Minimal YAML evaluator for the structured conditionalAgendaResolutionCases
  for (const cc of parsed.conditionalAgendaResolutionCases) {
    // Parse participants & items from the clean YAML fixtures
    const lines = cc.yaml.split("\n");
    const participantsLine = lines.find((l) => l.startsWith("participants:"));
    const participants = participantsLine
      ? participantsLine.match(/\[(.*)\]/)?.[1].split(",").map((s) => s.trim()) ?? []
      : [];
    const startMatch = cc.yaml.match(/startTime:\s*'([^']+)'/);
    const endMatch = cc.yaml.match(/endTime:\s*'([^']+)'/);
    const daysMatch = cc.yaml.match(/days:\s*\[([^\]]+)\]/);

    // Extract section slug 's' entries for todos and items
    function resolveEntries(targetMs) {
      const resolvedPaths = ["s/section"];
      const checkable = [];
      let currentBlock = null;
      let currentEntry = null;
      const entries = [];
      for (const line of lines) {
        if (/^\s{4}todos:\s*$/.test(line)) currentBlock = "todos";
        else if (/^\s{4}items:\s*$/.test(line)) currentBlock = "items";
        else if (/^\s{6}-\s+/.test(line)) {
          if (currentEntry) entries.push(currentEntry);
          currentEntry = { block: currentBlock };
          const kv = line.replace(/^\s{6}-\s+/, "").split(/:\s(.+)/);
          currentEntry[kv[0].trim()] = kv[1].trim();
        } else if (currentEntry && /^\s{8}\S/.test(line)) {
          const kv = line.trim().split(/:\s(.+)/);
          currentEntry[kv[0].trim()] = kv[1].trim();
        }
      }
      if (currentEntry) entries.push(currentEntry);

      for (const e of entries) {
        if (e.when) {
          const cond = parseDateCondition(e.when);
          if (!matchesDateCondition(cond, targetMs, cc.timeZone)) continue;
        }
        if (e.kind === "participants") {
          for (const p of participants) {
            const pathStr = `s/${slugify(p)}`;
            resolvedPaths.push(pathStr);
            checkable.push(pathStr);
          }
        } else {
          const pathStr = `s/${e.slug}`;
          resolvedPaths.push(pathStr);
          if (e.block === "todos") checkable.push(pathStr);
        }
      }
      if (checkable.length === 0) checkable.push("s/section");
      return { resolvedPaths, checkable };
    }

    for (const ev of cc.evaluations) {
      let targetMs;
      if (ev.now && startMatch && endMatch) {
        const occ = nextOccurrence(
          { startTime: startMatch[1], endTime: endMatch[1] },
          daysMatch ? daysMatch[1].split(",").map((s) => s.trim()) : [],
          Date.parse(ev.now),
          cc.timeZone
        );
        assert.ok(occ !== null);
        assert.equal(new Date(occ.start).toISOString(), ev.expectedOccurrenceStart);
        assert.equal(new Date(occ.end).toISOString(), ev.expectedOccurrenceEnd);
        targetMs = occ.start;
      } else {
        targetMs = Date.parse(ev.timestamp ?? ev.resolveOn);
      }
      const { resolvedPaths, checkable } = resolveEntries(targetMs);
      assert.deepEqual(resolvedPaths, ev.expectedAllPaths, `${cc.id}: allPaths mismatch`);
      if (ev.expectedCheckablePaths) {
        assert.deepEqual(checkable, ev.expectedCheckablePaths, `${cc.id}: checkablePaths mismatch`);
      }
      totalChecks++;
    }
  }
}

function verifyParticipantOrder() {
  const { raw, parsed } = readJson("participant-order.json");
  checkPrivacy("participant-order.json", raw);

  for (const hv of parsed.hashVectors) {
    assert.equal(hashStr(hv.input), hv.expectedHash, `hashStr(${JSON.stringify(hv.input)})`);
    totalChecks++;
  }

  for (const sc of parsed.slugifyCases) {
    assert.equal(slugify(sc.input), sc.expected, `slugify(${JSON.stringify(sc.input)})`);
    totalChecks++;
  }

  for (const mc of parsed.materializeCases) {
    const baseTemplate = {
      title: mc.template.title,
      participants: mc.template.participants,
      durationMinutes: mc.template.durationMinutes,
      sections: mc.template.sections.map((s) => ({
        ...s,
        items: buildSectionItems(s, mc.template.participants),
      })),
    };
    const mat = materializeParticipants(baseTemplate, mc.runId);
    for (const sec of mat.sections) {
      assert.deepEqual(sec.items.map((i) => i.slug), mc.expectedSectionItemSlugs[sec.slug], `${mc.id}.${sec.slug}.slugs`);
      assert.deepEqual(sec.items.map((i) => i.path), mc.expectedSectionItemPaths[sec.slug], `${mc.id}.${sec.slug}.paths`);
    }
    totalChecks++;
  }

  for (const rc of parsed.rollCallRebuildCases) {
    const baseTemplate = {
      title: rc.template.title,
      participants: rc.template.participants,
      durationMinutes: rc.template.durationMinutes,
      sections: rc.template.sections.map((s) => ({
        ...s,
        items: buildSectionItems(s, rc.template.participants),
      })),
    };
    for (const step of rc.steps) {
      const rebuilt = applyingRollCall(baseTemplate, step.rollCall, rc.runId);
      assert.deepEqual(rebuilt.participants, step.expectedParticipants);
      assert.deepEqual(rebuilt.sections[0].items.map((i) => i.path), step.expectedSectionItemPaths);

      let activePath = step.initialActivePath ?? step.previousActivePath;
      let fallback = null;
      const itemExists = rebuilt.sections.some((s) => s.items.some((i) => i.path === activePath));
      if (!itemExists) {
        const secSlug = activePath.split("/")[0];
        const dest = `${secSlug}/section`;
        fallback = { deactivatedPath: activePath, activatedPath: dest };
        activePath = dest;
      }
      assert.equal(activePath, step.expectedActivePath);
      assert.deepEqual(fallback, step.expectedFallbackTransition);
      totalChecks++;
    }

    const existingSlugs = new Set(rc.template.participants.map(slugify));
    for (const badGuest of rc.rejectedGuestAdditions) {
      const trimmed = badGuest.trim();
      const s = slugify(trimmed);
      const valid = trimmed.length > 0 && s.length > 0 && isValidSlug(s) && !existingSlugs.has(s);
      assert.equal(valid, false, `Expected guest "${badGuest}" to be rejected`);
      totalChecks++;
    }
  }
}

function verifyRatingsAndExport() {
  const { raw, parsed } = readJson("ratings-and-export.json");
  checkPrivacy("ratings-and-export.json", raw);

  for (const rv of parsed.ratingValidationCases) {
    const valid = rv.score === null || (Number.isInteger(rv.score) && rv.score >= 1 && rv.score <= 10);
    assert.equal(valid, rv.valid, `rating score ${rv.score}`);
    totalChecks++;
  }

  for (const ec of parsed.exportCases) {
    const md = renderMarkdown({
      run: ec.run,
      template: ec.template,
      events: ec.events,
      notes: ec.notes,
      ratings: ec.ratings,
      finishedAt: ec.finishedAt,
    });
    assert.equal(md, ec.expectedMarkdown, `${ec.id}: MarkdownExport output mismatch`);

    const compact = ec.run.startedAt.replace(/[-:]/g, "").slice(0, 15);
    const relPath = `meetings/history/${ec.run.templateId}-${compact}.md`;
    assert.equal(relPath, ec.expectedRelativePath, `${ec.id}: relativePath mismatch`);
    totalChecks++;
  }
}

verifyTimingAndPacing();
verifyRailLayout();
verifyDateConditions();
verifyParticipantOrder();
verifyRatingsAndExport();

console.log(
  `OK: verified 5 fixture suites against MeetingHUDCore (${SOURCE_COMMIT.slice(0, 8)}): ${totalChecks} checks passed, 0 failures.`
);
