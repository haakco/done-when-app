/**
 * Pure TypeScript Meeting HUD engine.
 *
 * Parity port of `MeetingHUDCore` (`alchemyst/meeting_hud@c39a787f`) and
 * `core/src/template.rs`. Zero browser-only globals and zero `any` so it runs
 * identically in Node SSR and the browser.
 */

import {
  LineCounter,
  isMap,
  isScalar,
  isSeq,
  parseDocument,
  stringify as stringifyYaml,
  type ParsedNode,
  type Scalar,
  type YAMLMap,
  type YAMLSeq,
} from "yaml";

// ── Domain Types ──────────────────────────────────────────────────────────────

export type ItemKind = "todo" | "item" | "rating";

export type ParticipantOrder = "random" | "sequential";

export type TimingEventType =
  | "activated"
  | "deactivated"
  | "completed"
  | "uncompleted";

export type NoteKind = "item" | "meeting" | "spin-off";

export type PaceStatus = "normal" | "amber" | "danger" | "pulse";

export type RRuleFrequency = "DAILY" | "WEEKLY" | "MONTHLY" | "YEARLY";

export type WeekdayName = "Sun" | "Mon" | "Tue" | "Wed" | "Thu" | "Fri" | "Sat";

export interface CommandAction {
  readonly program: string;
  readonly args: readonly string[];
}

export type MachineAction =
  | { readonly shortcut: string }
  | { readonly command: CommandAction };

export interface MeetingItem {
  readonly slug: string;
  readonly path: string;
  readonly title: string;
  readonly kind: ItemKind;
  readonly isParticipant?: boolean;
}

export interface MeetingSection {
  readonly slug: string;
  readonly path?: string;
  readonly title: string;
  readonly weight: number;
  readonly paragraphs?: readonly string[];
  readonly items: readonly MeetingItem[];
  readonly participantOrder?: ParticipantOrder | undefined;
  readonly machineAction?: MachineAction | undefined;
}

export interface DailyMeetingWindow {
  readonly startTime: string;
  readonly endTime: string;
  readonly durationMinutes: number;
}

export interface MeetingTemplate {
  readonly title: string;
  readonly participants?: readonly string[];
  readonly durationMinutes: number;
  readonly schedule?: DailyMeetingWindow | undefined;
  readonly days?: readonly WeekdayName[];
  readonly sections: readonly MeetingSection[];
}

export interface TemplateParseError {
  readonly line: number;
  readonly column: number;
  readonly message: string;
}

export type ParseMeetingYamlResult =
  | {
      readonly ok: true;
      readonly template: MeetingTemplate;
      readonly resolvedYaml: string;
      readonly contentHash: string;
    }
  | {
      readonly ok: false;
      readonly errors: readonly TemplateParseError[];
    };

export interface TimingEvent {
  readonly id: string;
  readonly runId?: string;
  readonly seq?: number;
  readonly path: string;
  readonly eventType: TimingEventType;
  readonly timestamp: string;
  readonly createdAt?: string;
}

export interface RunNote {
  readonly id: string;
  readonly runId?: string;
  readonly path: string | null;
  readonly kind: NoteKind;
  readonly body: string;
  readonly revision?: number;
  readonly createdAt?: string;
  readonly updatedAt?: string;
}

export interface RollCallData {
  readonly original: readonly string[];
  readonly present: readonly string[];
  readonly additional: readonly string[];
}

export interface RunRating {
  readonly runId?: string;
  readonly path: string;
  readonly participant: string;
  readonly score: number;
  readonly updatedAt?: string;
}

export type RatingsByPath = Readonly<
  Record<string, Readonly<Record<string, number>>>
>;

export interface FallbackTransition {
  readonly deactivatedPath: string;
  readonly activatedPath: string;
}

export interface RollCallFallbackResult {
  readonly template: MeetingTemplate;
  readonly activePath: string;
  readonly fallbackTransition: FallbackTransition | null;
}

export interface GuestValidationResult {
  readonly valid: boolean;
  readonly slug: string;
  readonly name: string;
  readonly reason?: "empty" | "invalid_slug" | "duplicate";
}

export interface SectionAllocation {
  readonly slug: string;
  readonly path: string;
  readonly title: string;
  readonly weight: number;
  readonly allocatedMs: number;
  readonly elapsedMs: number;
  readonly fairShareMs: number;
  readonly isComplete: boolean;
  readonly isOverdue: boolean;
  readonly completedWithinPace: boolean | null;
}

export interface TodoAllocation {
  readonly path: string;
  readonly allocatedMs: number;
  readonly originalAllocatedMs: number;
  readonly elapsedMs: number;
  readonly isComplete: boolean;
}

export interface PacingState {
  readonly totalMs: number;
  readonly elapsedMs: number;
  readonly remainingMs: number;
  readonly sections: readonly SectionAllocation[];
  readonly todoAllocations: Readonly<Record<string, TodoAllocation>>;
  readonly bankedMs: number;
}

export interface Slice {
  readonly top: number;
  readonly bottom: number;
  readonly span: number;
}

export interface SectionRegion {
  readonly slug: string;
  readonly path: string;
  readonly title: string;
  readonly isComplete: boolean;
  readonly isActive: boolean;
  readonly isPastIncomplete: boolean;
  readonly isOverdue: boolean;
  readonly completedWithinPace: boolean | null;
  readonly top: number;
  readonly bottom: number;
  readonly span: number;
}

export interface LeafBlock {
  readonly path: string;
  readonly kind: ItemKind;
  readonly isComplete: boolean;
  readonly isActive: boolean;
  readonly top: number;
  readonly bottom: number;
  readonly span: number;
  readonly fill: Slice;
  readonly overFill: Slice;
}

export interface RailLayout {
  readonly sections: readonly SectionRegion[];
  readonly blocks: readonly LeafBlock[];
  readonly nowLine: number;
}

export interface RailInvariants {
  readonly I1_sectionsTileRail: boolean;
  readonly I1_allZeroSectionsEndAtNowLine: boolean;
  readonly I1_overtimeExtendsPastOne: boolean;
  readonly I2_leavesTileSection: boolean;
  readonly I3_fillEqualsElapsed: boolean;
  readonly I4_lastFillMeetsNowLine: boolean;
  readonly fillFitsInsideBlock: boolean;
}

export interface WeekdaySelector {
  readonly weekday: number; // 1=Sun .. 7=Sat
  readonly ordinal: number | null;
}

export interface DateCondition {
  readonly frequency: RRuleFrequency;
  readonly months: readonly number[];
  readonly monthDays: readonly number[];
  readonly days: readonly WeekdaySelector[];
  readonly positions: readonly number[];
}

export interface ScheduleOccurrence {
  readonly start: number;
  readonly end: number;
}

export interface ExportRunInput {
  readonly id: string;
  readonly templateId: string;
  readonly templateHash: string;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly completedAt: string | null;
}

export interface ExportInput {
  readonly run: ExportRunInput;
  readonly template: MeetingTemplate;
  readonly events: readonly TimingEvent[];
  readonly notes: readonly RunNote[];
  readonly ratings: RatingsByPath;
  readonly finishedAt: string;
}

export interface FinishSummary {
  readonly actualDurationSeconds: number;
  readonly sectionElapsedSeconds: Record<string, number>;
  readonly leafElapsedSeconds: Record<string, number>;
}

export interface QuickMeetingBlock {
  readonly title: string;
  readonly minutes: number;
}

// ── SHA-256 (Pure JS, sync, Node + Browser) ──────────────────────────────────

const SHA256_K: readonly number[] = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1,
  0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3,
  0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786,
  0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147,
  0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13,
  0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
  0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a,
  0x5b9cca4f, 0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
  0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
];

function rotr(value: number, bits: number): number {
  return (value >>> bits) | (value << (32 - bits));
}

/** Synchronous UTF-8 SHA-256 returning a 64-char lowercase hex digest. */
export function computeSha256Hex(text: string): string {
  const bytes = new TextEncoder().encode(text);
  const bitLen = bytes.length * 8;
  const paddedLen = Math.ceil((bytes.length + 9) / 64) * 64;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  const highBits = Math.floor(bitLen / 0x1_0000_0000);
  const lowBits = bitLen >>> 0;
  view.setUint32(paddedLen - 8, highBits, false);
  view.setUint32(paddedLen - 4, lowBits, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;

  const w = new Uint32Array(64);
  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) {
      w[i] = view.getUint32(offset + i * 4, false);
    }
    for (let i = 16; i < 64; i++) {
      const w15 = w[i - 15] ?? 0;
      const w2 = w[i - 2] ?? 0;
      const w16 = w[i - 16] ?? 0;
      const w7 = w[i - 7] ?? 0;
      const s0 = rotr(w15, 7) ^ rotr(w15, 18) ^ (w15 >>> 3);
      const s1 = rotr(w2, 17) ^ rotr(w2, 19) ^ (w2 >>> 10);
      w[i] = (w16 + s0 + w7 + s1) >>> 0;
    }

    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;

    for (let i = 0; i < 64; i++) {
      const s1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
      const ch = (e & f) ^ (~e & g);
      const k = SHA256_K[i] ?? 0;
      const wi = w[i] ?? 0;
      const temp1 = (h + s1 + ch + k + wi) >>> 0;
      const s0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (s0 + maj) >>> 0;

      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }

    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }

  return [h0, h1, h2, h3, h4, h5, h6, h7]
    .map((word) => word.toString(16).padStart(8, "0"))
    .join("");
}

// ── Participants & FNV-1a ────────────────────────────────────────────────────

const SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
const ASCII_ALNUM_RE = /^[a-z0-9]$/;

export function slugify(name: string): string {
  let out = "";
  let pendingHyphen = false;
  for (const ch of name.toLowerCase().trim()) {
    if (ASCII_ALNUM_RE.test(ch)) {
      if (pendingHyphen && out.length > 0) out += "-";
      pendingHyphen = false;
      out += ch;
    } else {
      pendingHyphen = true;
    }
  }
  return out;
}

export function isValidSlug(slug: string): boolean {
  return SLUG_RE.test(slug);
}

/** 32-bit FNV-1a hash over UTF-16 code units. */
export function hashStr(s: string): number {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}

export function participantSortKey(
  runId: string,
  sectionSlug: string,
  slug: string,
): number {
  return hashStr(`${runId} ${sectionSlug} ${slug}`);
}

export function materializeParticipants(
  template: MeetingTemplate,
  runId: string,
): MeetingTemplate {
  if (!template.sections.some((s) => s.participantOrder === "random")) {
    return template;
  }
  return {
    ...template,
    sections: template.sections.map((section) => {
      if (section.participantOrder !== "random") return section;
      const items = [...section.items];
      const indices: number[] = [];
      const block: MeetingItem[] = [];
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
        const nextItem = ordered[k];
        if (nextItem) items[idx] = nextItem;
      });
      return { ...section, items };
    }),
  };
}

export function applyingRollCall(
  source: MeetingTemplate,
  attendance: RollCallData | null,
  runId: string,
): MeetingTemplate {
  const names = attendance ? attendance.present : (source.participants ?? []);
  const sections = source.sections.map((section) => {
    if (!section.participantOrder) return section;
    const old = section.items;
    const firstPartIdx = old.findIndex((i) => i.isParticipant);
    const insertion = firstPartIdx >= 0 ? firstPartIdx : old.length;
    const items = old.filter((i) => !i.isParticipant);
    const generated: MeetingItem[] = names.map((name) => {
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
  return materializeParticipants(
    { ...source, participants: names, sections },
    runId,
  );
}

export function applyRollCallWithActiveFallback(
  source: MeetingTemplate,
  attendance: RollCallData | null,
  runId: string,
  activePath: string,
): RollCallFallbackResult {
  const template = applyingRollCall(source, attendance, runId);
  const exists = template.sections.some((section) =>
    section.items.some((item) => item.path === activePath),
  );
  if (exists) {
    return { template, activePath, fallbackTransition: null };
  }
  const slashIdx = activePath.indexOf("/");
  const sectionSlug = slashIdx >= 0 ? activePath.slice(0, slashIdx) : activePath;
  const dest = `${sectionSlug}/section`;
  return {
    template,
    activePath: dest,
    fallbackTransition: {
      deactivatedPath: activePath,
      activatedPath: dest,
    },
  };
}

export function validateGuestAddition(
  rawName: string,
  existingNames: readonly string[],
): GuestValidationResult {
  const name = rawName.trim();
  const slug = slugify(name);
  if (name.length === 0) {
    return { valid: false, slug, name, reason: "empty" };
  }
  if (slug.length === 0 || !isValidSlug(slug)) {
    return { valid: false, slug, name, reason: "invalid_slug" };
  }
  const existingSlugs = new Set(existingNames.map((entry) => slugify(entry)));
  if (existingSlugs.has(slug)) {
    return { valid: false, slug, name, reason: "duplicate" };
  }
  return { valid: true, slug, name };
}

// ── Pacing & Timeline Replay ─────────────────────────────────────────────────

export function checkableItems(section: MeetingSection): readonly MeetingItem[] {
  if (section.machineAction) return [];
  const todos = section.items.filter(
    (i) => i.kind === "todo" || i.kind === "rating",
  );
  return todos.length === 0 ? section.items.slice(0, 1) : todos;
}

export function getCompletedPaths(events: readonly TimingEvent[]): Set<string> {
  const completed = new Set<string>();
  for (const ev of events) {
    if (ev.eventType === "completed") completed.add(ev.path);
    else if (ev.eventType === "uncompleted") completed.delete(ev.path);
  }
  return completed;
}

export function getLastActivated(events: readonly TimingEvent[]): string | null {
  for (let i = events.length - 1; i >= 0; i--) {
    const ev = events[i];
    if (ev?.eventType === "activated") return ev.path;
  }
  return null;
}

export function isCurrentlyActive(
  events: readonly TimingEvent[],
  path: string,
): boolean {
  let activePath: string | null = null;
  for (const ev of events) {
    if (ev.eventType === "activated") {
      activePath = ev.path;
    } else if (
      (ev.eventType === "deactivated" || ev.eventType === "completed") &&
      activePath === ev.path
    ) {
      activePath = null;
    }
  }
  return activePath === path;
}

export function computeMeetingElapsedTimes(
  template: MeetingTemplate,
  events: readonly TimingEvent[],
  startedAtMs: number,
  nowMs: number,
): Record<string, number> {
  if (nowMs <= startedAtMs) return {};
  const firstSectionWithItems = template.sections.find(
    (s) => s.items.length > 0,
  );
  const firstItem = firstSectionWithItems?.items[0];
  if (!firstItem) return {};
  const firstPath = firstItem.path;

  const discussionByPath = new Map<string, string>();
  for (const section of template.sections) {
    const head = section.items[0];
    if (!head) continue;
    for (const item of section.items) {
      discussionByPath.set(item.path, head.path);
    }
  }

  const firstActivation = events.findIndex((e) => e.eventType === "activated");
  const earliest =
    events.length > 0
      ? Math.min(...events.map((e) => Date.parse(e.timestamp)))
      : startedAtMs;

  const ordered = events.map((event, index) => {
    const rawTime = Date.parse(event.timestamp);
    const time =
      index === firstActivation
        ? Math.min(rawTime, Math.min(startedAtMs, earliest))
        : rawTime;
    return { index, event, time };
  });
  ordered.sort((a, b) =>
    a.time === b.time ? a.index - b.index : a.time - b.time,
  );

  let owner = firstPath;
  let cursor = startedAtMs;
  const totals: Record<string, number> = {};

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
    } else if (
      event.eventType === "deactivated" ||
      event.eventType === "completed"
    ) {
      if (owner === event.path) owner = discussion;
    }
  }
  totals[owner] = (totals[owner] ?? 0) + (nowMs - cursor);
  return totals;
}

export function computeLeafElapsedTimes(
  template: MeetingTemplate,
  events: readonly TimingEvent[],
  startedAtMs: number,
  nowMs: number,
): Record<string, number> {
  return computeMeetingElapsedTimes(template, events, startedAtMs, nowMs);
}

class SectionWeights {
  private readonly scale: number;
  private readonly total: number;

  constructor(sections: readonly MeetingSection[]) {
    const largest =
      sections.length > 0 ? Math.max(...sections.map((s) => s.weight)) : 0;
    this.scale = largest > 0 ? largest : 1;
    this.total = sections.reduce((acc, s) => acc + s.weight / this.scale, 0);
  }

  share(section: MeetingSection): number {
    return this.total > 0 ? section.weight / this.scale / this.total : 0;
  }
}

export function waterFillLevel(
  elapsed: readonly number[],
  pool: number,
): number {
  const desc = [...elapsed].sort((a, b) => b - a);
  let lockedMs = 0;
  for (let m = 0; m < desc.length; m++) {
    const level = (pool - lockedMs) / (desc.length - m);
    const current = desc[m] ?? 0;
    if (level >= current) return level;
    lockedMs += current;
  }
  return 0;
}

export function computePacing(
  template: MeetingTemplate,
  events: readonly TimingEvent[],
  completedPaths: ReadonlySet<string>,
  nowMs: number,
  startedAtMs: number,
): PacingState {
  const totalMs = template.durationMinutes * 60_000;
  const elapsedMs = Math.max(0, nowMs - startedAtMs);
  const remainingMs = Math.max(0, totalMs - elapsedMs);
  const leafElapsed = computeMeetingElapsedTimes(
    template,
    events,
    startedAtMs,
    nowMs,
  );
  const elapsed = (p: string): number => leafElapsed[p] ?? 0;

  const completedSections = new Set<string>();
  for (const section of template.sections) {
    const checkable = checkableItems(section);
    if (
      checkable.length > 0 &&
      checkable.every((i) => completedPaths.has(i.path))
    ) {
      completedSections.add(section.slug);
    }
  }

  const incompleteSections = template.sections.filter(
    (s) => !completedSections.has(s.slug),
  );
  const remainingWeights = new SectionWeights(incompleteSections);
  const originalWeights = new SectionWeights(template.sections);
  const futureShareBySection: Record<string, number> = {};

  const sections: SectionAllocation[] = template.sections.map((section) => {
    const isComplete = completedSections.has(section.slug);
    const sectionElapsed = section.items.reduce(
      (acc, item) => acc + elapsed(item.path),
      0,
    );
    const futureShareMs = isComplete
      ? 0
      : remainingWeights.share(section) * remainingMs;
    futureShareBySection[section.slug] = futureShareMs;
    const allocatedMs = isComplete
      ? sectionElapsed
      : sectionElapsed + futureShareMs;
    const fairShareMs = originalWeights.share(section) * totalMs;
    const isOverdue =
      !isComplete && fairShareMs > 0 && sectionElapsed > fairShareMs;
    const completedWithinPace = isComplete
      ? fairShareMs === 0 || sectionElapsed <= fairShareMs
      : null;

    return {
      slug: section.slug,
      path: section.path ?? section.slug,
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

  const todoAllocations: Record<string, TodoAllocation> = {};
  let bankedMs = 0;

  template.sections.forEach((section, index) => {
    const sectionAlloc = sections[index];
    if (!sectionAlloc) return;
    const futureShareMs = futureShareBySection[section.slug] ?? 0;
    const todoItems = checkableItems(section);
    const todoPathSet = new Set(todoItems.map((i) => i.path));
    const kindItems = section.items.filter((i) => !todoPathSet.has(i.path));
    const todoOriginalShare =
      todoItems.length === 0 ? 0 : sectionAlloc.fairShareMs / todoItems.length;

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
      const todoAllocated = isComplete
        ? todoElapsed
        : Math.max(todoElapsed, waterline);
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

  return {
    totalMs,
    elapsedMs,
    remainingMs,
    sections,
    todoAllocations,
    bankedMs,
  };
}

export function getPaceStatus(
  elapsedMs: number,
  allocatedMs: number,
  isActive: boolean,
): PaceStatus {
  if (allocatedMs === 0) return "normal";
  const ratio = elapsedMs / allocatedMs;
  if (ratio <= 1.0) return "normal";
  if (ratio <= 1.25) return "amber";
  return isActive ? "pulse" : "danger";
}

export function fmtMs(ms: number): string {
  const s = Math.floor(Math.max(0, ms) / 1000);
  const m = Math.floor(s / 60);
  const sec = s % 60;
  return m > 0 ? `${m}m ${sec}s` : `${sec}s`;
}

export function formatDuration(ms: number): string {
  const absSec = Math.floor(Math.abs(ms) / 1000);
  const h = Math.floor(absSec / 3600);
  const m = Math.floor((absSec % 3600) / 60);
  const s = absSec % 60;
  const sign = ms < 0 ? "-" : "";
  if (h > 0) {
    return `${sign}${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}`;
  }
  return `${sign}${m}:${String(s).padStart(2, "0")}`;
}

export function formatMinutes(ms: number): string {
  const totalSec = Math.round(Math.abs(ms) / 1000);
  const mins = Math.round(totalSec / 60);
  return `${ms < 0 ? "-" : ""}${mins}m`;
}

export function formatWeight(w: number): string {
  return Number.isInteger(w) ? String(w) : String(w);
}

// ── Rail Layout & Invariants ─────────────────────────────────────────────────

export function computeRailLayout(
  template: MeetingTemplate,
  pacing: PacingState,
  activePath: string | null,
): RailLayout {
  const norm = pacing.totalMs > 0 ? pacing.totalMs : 1;
  const sections: SectionRegion[] = [];
  const blocks: LeafBlock[] = [];
  let cursorMs = 0;

  const activeSectionIdx =
    activePath === null
      ? -1
      : template.sections.findIndex((s) =>
          s.items.some((i) => i.path === activePath),
        );

  for (const sectionAlloc of pacing.sections) {
    const tplIdx = template.sections.findIndex(
      (s) => s.slug === sectionAlloc.slug,
    );
    if (tplIdx < 0) continue;
    const tpl = template.sections[tplIdx];
    if (!tpl) continue;

    const sectionTop = cursorMs;
    const sectionBottom = cursorMs + sectionAlloc.allocatedMs;
    const isActive =
      activePath !== null && tpl.items.some((i) => i.path === activePath);
    const isPastIncomplete =
      !sectionAlloc.isComplete && !isActive && activeSectionIdx > tplIdx;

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
      const isItemActive = activePath !== null && item.path === activePath;
      const claimMs = alloc?.allocatedMs ?? elapsedMs;
      const fillMs = elapsedMs;
      const originalMs =
        item.kind !== "item" ? (alloc?.originalAllocatedMs ?? 0) : 0;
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
        overFill: {
          top: overTop,
          bottom: overBottom,
          span: overBottom - overTop,
        },
      });

      leafCursorMs += claimMs;
    }

    cursorMs += sectionAlloc.allocatedMs;
  }

  return { sections, blocks, nowLine: pacing.elapsedMs / norm };
}

export function checkRailInvariants(
  rail: RailLayout,
  pacing: PacingState,
  tolerance = 1e-9,
): RailInvariants {
  const firstSec = rail.sections[0];
  const lastSec = rail.sections[rail.sections.length - 1];
  const contiguousSections =
    firstSec !== undefined &&
    Math.abs(firstSec.top) < tolerance &&
    rail.sections.slice(1).every((s, idx) => {
      const prev = rail.sections[idx];
      return prev !== undefined && Math.abs(prev.bottom - s.top) < tolerance;
    });

  const i1 =
    contiguousSections &&
    lastSec !== undefined &&
    Math.abs(lastSec.bottom - 1) < tolerance;
  const i1AllZero =
    lastSec !== undefined &&
    Math.abs(lastSec.bottom - rail.nowLine) < tolerance;
  const i1Overtime = lastSec !== undefined && lastSec.bottom > 1;

  const i2 = rail.sections.every((sec) => {
    const sb = rail.blocks.filter((b) => b.path.startsWith(`${sec.slug}/`));
    const head = sb[0];
    const tail = sb[sb.length - 1];
    if (!head || !tail) return true;
    return (
      Math.abs(head.top - sec.top) < tolerance &&
      Math.abs(tail.bottom - sec.bottom) < tolerance &&
      sb.slice(1).every((b, idx) => {
        const prev = sb[idx];
        return prev !== undefined && Math.abs(prev.bottom - b.top) < tolerance;
      })
    );
  });

  const fillTotalMs =
    rail.blocks.reduce((acc, b) => acc + b.fill.span + b.overFill.span, 0) *
    pacing.totalMs;
  const i3 = Math.abs(fillTotalMs - pacing.elapsedMs) < 1;

  const filledBlocks = rail.blocks.filter(
    (b) => b.fill.span > 0 || b.overFill.span > 0,
  );
  const lastFilled = filledBlocks[filledBlocks.length - 1];
  const i4 = lastFilled
    ? Math.abs(
        Math.max(lastFilled.fill.bottom, lastFilled.overFill.bottom) -
          rail.nowLine,
      ) < tolerance
    : false;

  const fillFitsInsideBlock = rail.blocks.every(
    (b) =>
      b.fill.top >= b.top - tolerance &&
      b.overFill.bottom <= b.bottom + tolerance,
  );

  return {
    I1_sectionsTileRail: i1,
    I1_allZeroSectionsEndAtNowLine: i1AllZero,
    I1_overtimeExtendsPastOne: i1Overtime,
    I2_leavesTileSection: i2,
    I3_fillEqualsElapsed: i3,
    I4_lastFillMeetsNowLine: i4,
    fillFitsInsideBlock,
  };
}

// ── Bounded RRULE Date Conditions & Schedule ─────────────────────────────────

const WEEKDAY_CODES: Readonly<Record<string, number>> = {
  SU: 1,
  MO: 2,
  TU: 3,
  WE: 4,
  TH: 5,
  FR: 6,
  SA: 7,
};

const WEEKDAY_SHORT_MAP: Readonly<Record<string, number>> = {
  Sun: 1,
  Mon: 2,
  Tue: 3,
  Wed: 4,
  Thu: 5,
  Fri: 6,
  Sat: 7,
};

const WEEKDAY_NAME_MAP: Readonly<Record<string, WeekdayName>> = {
  sun: "Sun",
  sunday: "Sun",
  mon: "Mon",
  monday: "Mon",
  tue: "Tue",
  tuesday: "Tue",
  wed: "Wed",
  wednesday: "Wed",
  thu: "Thu",
  thursday: "Thu",
  fri: "Fri",
  friday: "Fri",
  sat: "Sat",
  saturday: "Sat",
};

const WEEKDAY_NUMBER_MAP: Readonly<Record<string, number>> = {
  sun: 1,
  sunday: 1,
  mon: 2,
  monday: 2,
  tue: 3,
  tuesday: 3,
  wed: 4,
  wednesday: 4,
  thu: 5,
  thursday: 5,
  fri: 6,
  friday: 6,
  sat: 7,
  saturday: 7,
};

const SUPPORTED_RRULE_KEYS = new Set([
  "FREQ",
  "BYMONTH",
  "BYMONTHDAY",
  "BYDAY",
  "BYSETPOS",
]);

const VALID_FREQUENCIES = new Set<string>([
  "DAILY",
  "WEEKLY",
  "MONTHLY",
  "YEARLY",
]);

function isRRuleFrequency(value: string): value is RRuleFrequency {
  return VALID_FREQUENCIES.has(value);
}

function parseIntegers(
  raw: string | undefined,
  key: string,
  limit: number,
  signed = true,
): number[] {
  if (raw === undefined) return [];
  return raw.split(",").map((token) => {
    const digits =
      token.startsWith("-") || token.startsWith("+") ? token.slice(1) : token;
    if (!/^[0-9]+$/.test(digits)) {
      throw new Error(`${key} expects nonzero integers`);
    }
    if (!signed && token.startsWith("-")) {
      throw new Error(`${key} must be unsigned`);
    }
    const val = Number(token);
    if (
      !Number.isSafeInteger(val) ||
      val === 0 ||
      val < (signed ? -limit : 1) ||
      val > limit
    ) {
      throw new Error(`${key} out of bounds`);
    }
    return val;
  });
}

export function parseDateCondition(rule: string): DateCondition {
  const body = rule.startsWith("RRULE:") ? rule.slice(6) : rule;
  const parts: Record<string, string> = {};
  for (const part of body.split(";")) {
    const pair = part.split("=");
    const key = pair[0];
    const val = pair[1];
    if (pair.length !== 2 || key === undefined || val === undefined || val.length === 0) {
      throw new Error("Expected KEY=VALUE parts separated by semicolons");
    }
    if (!SUPPORTED_RRULE_KEYS.has(key)) {
      throw new Error(`Unsupported RRULE part: ${key}`);
    }
    if (key in parts) {
      throw new Error(`Duplicate RRULE part: ${key}`);
    }
    parts[key] = val;
  }

  const freq = parts["FREQ"];
  if (freq === undefined || !isRRuleFrequency(freq)) {
    throw new Error("FREQ must be DAILY, WEEKLY, MONTHLY or YEARLY");
  }

  const months = parseIntegers(parts["BYMONTH"], "BYMONTH", 12, false);
  const monthDays = parseIntegers(parts["BYMONTHDAY"], "BYMONTHDAY", 31, true);
  const positions = parseIntegers(parts["BYSETPOS"], "BYSETPOS", 366, true);
  const byDayRaw = parts["BYDAY"];
  if (byDayRaw !== undefined && byDayRaw.length === 0) {
    throw new Error("BYDAY cannot be empty");
  }
  const days: WeekdaySelector[] = (byDayRaw ? byDayRaw.split(",") : []).map(
    (value) => {
      if (value.length < 2) throw new Error("Invalid BYDAY code");
      const code = value.slice(-2);
      const weekday = WEEKDAY_CODES[code];
      if (weekday === undefined) throw new Error("Invalid BYDAY code");
      const prefix = value.slice(0, -2);
      if (prefix.length === 0) {
        return { weekday, ordinal: null };
      }
      const parsed = parseIntegers(prefix, "BYDAY ordinal", 53, true);
      const ordinal = parsed[0];
      if (ordinal === undefined) throw new Error("Invalid BYDAY ordinal");
      return { weekday, ordinal };
    },
  );

  if (freq === "WEEKLY" && monthDays.length > 0) {
    throw new Error("BYMONTHDAY cannot be used with WEEKLY");
  }
  if (
    days.some((d) => d.ordinal !== null) &&
    freq !== "MONTHLY" &&
    freq !== "YEARLY"
  ) {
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

interface ZonedParts {
  readonly year: number;
  readonly month: number;
  readonly day: number;
  readonly weekday: number;
  readonly hour: number;
  readonly minute: number;
  readonly second: number;
}

const dateFormatterCache = new Map<string, Intl.DateTimeFormat>();

function getFormatter(timeZone: string): Intl.DateTimeFormat {
  let fmt = dateFormatterCache.get(timeZone);
  if (!fmt) {
    fmt = new Intl.DateTimeFormat("en-US", {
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
    dateFormatterCache.set(timeZone, fmt);
  }
  return fmt;
}

function getZonedYMD(epochMs: number, timeZone: string): ZonedParts {
  const parts: Record<string, string> = {};
  for (const p of getFormatter(timeZone).formatToParts(new Date(epochMs))) {
    parts[p.type] = p.value;
  }
  const hour = Number(parts["hour"] ?? 0) % 24;
  return {
    year: Number(parts["year"] ?? 0),
    month: Number(parts["month"] ?? 1),
    day: Number(parts["day"] ?? 1),
    weekday: WEEKDAY_SHORT_MAP[parts["weekday"] ?? "Sun"] ?? 1,
    hour,
    minute: Number(parts["minute"] ?? 0),
    second: Number(parts["second"] ?? 0),
  };
}

function daysInMonth(year: number, month: number): number {
  return new Date(Date.UTC(year, month, 0)).getUTCDate();
}

function isLeapYear(year: number): boolean {
  return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
}

function dayOfYear(year: number, month: number, day: number): number {
  const utc = Date.UTC(year, month - 1, day);
  const jan1 = Date.UTC(year, 0, 1);
  return Math.floor((utc - jan1) / 86_400_000) + 1;
}

function weekdayOfYMD(year: number, month: number, day: number): number {
  return new Date(Date.UTC(year, month - 1, day)).getUTCDay() + 1;
}

function matchesSelectorsYMD(
  cond: DateCondition,
  year: number,
  month: number,
  day: number,
): boolean {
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
    }
    return sel.ordinal > 0
      ? Math.floor((day - 1) / 7) + 1 === sel.ordinal
      : -(Math.floor((monthLength - day) / 7) + 1) === sel.ordinal;
  });
}

export function matchesDateCondition(
  cond: DateCondition,
  epochMs: number,
  timeZone: string,
): boolean {
  const { year, month, day } = getZonedYMD(epochMs, timeZone);
  if (!matchesSelectorsYMD(cond, year, month, day)) return false;
  if (cond.positions.length === 0) return true;

  const candidates: string[] = [];
  if (cond.frequency === "YEARLY") {
    for (let m = 1; m <= 12; m++) {
      const len = daysInMonth(year, m);
      for (let d = 1; d <= len; d++) {
        if (matchesSelectorsYMD(cond, year, m, d)) {
          candidates.push(`${year}-${m}-${d}`);
        }
      }
    }
  } else {
    const len = daysInMonth(year, month);
    for (let d = 1; d <= len; d++) {
      if (matchesSelectorsYMD(cond, year, month, d)) {
        candidates.push(`${year}-${month}-${d}`);
      }
    }
  }
  const targetKey = `${year}-${month}-${day}`;
  return cond.positions.some((pos) => {
    const idx = pos > 0 ? pos - 1 : candidates.length + pos;
    return idx >= 0 && idx < candidates.length && candidates[idx] === targetKey;
  });
}

export function evaluateDateCondition(
  rule: string,
  at: number | string | Date,
  timeZone: string,
): boolean {
  const cond = parseDateCondition(rule);
  const epochMs =
    typeof at === "number" ? at : typeof at === "string" ? Date.parse(at) : at.getTime();
  return matchesDateCondition(cond, epochMs, timeZone);
}

function addDaysYMD(
  year: number,
  month: number,
  day: number,
  delta: number,
): { year: number; month: number; day: number } {
  const d = new Date(Date.UTC(year, month - 1, day + delta));
  return {
    year: d.getUTCFullYear(),
    month: d.getUTCMonth() + 1,
    day: d.getUTCDate(),
  };
}

function resolveLocalWallClock(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute: number,
  timeZone: string,
): number | null {
  const approx = Date.UTC(year, month - 1, day, hour, minute, 0);
  const matches: number[] = [];
  for (let offsetMin = -18 * 60; offsetMin <= 18 * 60; offsetMin += 15) {
    const candidate = approx + offsetMin * 60_000;
    const z = getZonedYMD(candidate, timeZone);
    if (
      z.year === year &&
      z.month === month &&
      z.day === day &&
      z.hour === hour &&
      z.minute === minute &&
      z.second === 0
    ) {
      matches.push(candidate);
    }
  }
  return matches.length > 0 ? Math.min(...matches) : null;
}

const TIME_HHMM_RE = /^([01]?[0-9]|2[0-3]):([0-5][0-9])$/;

function parseHHMM(raw: string): { hour: number; minute: number } | null {
  const match = TIME_HHMM_RE.exec(raw.trim());
  if (!match) return null;
  const hour = Number(match[1]);
  const minute = Number(match[2]);
  if (!Number.isInteger(hour) || !Number.isInteger(minute)) return null;
  return { hour, minute };
}

export function nextOccurrence(
  schedule: { readonly startTime: string; readonly endTime: string },
  days: readonly string[],
  nowMs: number,
  timeZone: string,
): ScheduleOccurrence | null {
  const startClock = parseHHMM(schedule.startTime);
  const endClock = parseHHMM(schedule.endTime);
  if (!startClock || !endClock) return null;
  const allowedWeekdays = new Set<number>();
  for (const d of days) {
    const wd = WEEKDAY_NUMBER_MAP[d.trim().toLowerCase()];
    if (wd !== undefined) allowedWeekdays.add(wd);
  }
  const baseYMD = getZonedYMD(nowMs, timeZone);

  for (let offset = 0; offset < 14; offset++) {
    const { year, month, day } = addDaysYMD(
      baseYMD.year,
      baseYMD.month,
      baseYMD.day,
      offset,
    );
    const wd = weekdayOfYMD(year, month, day);
    if (allowedWeekdays.size > 0 && !allowedWeekdays.has(wd)) continue;
    const start = resolveLocalWallClock(
      year,
      month,
      day,
      startClock.hour,
      startClock.minute,
      timeZone,
    );
    const end = resolveLocalWallClock(
      year,
      month,
      day,
      endClock.hour,
      endClock.minute,
      timeZone,
    );
    if (start === null || end === null) continue;
    if (end > nowMs) return { start, end };
  }
  return null;
}

export function nextTemplateOccurrence(
  template: MeetingTemplate,
  nowMs: number,
  timeZone: string,
): ScheduleOccurrence | null {
  if (!template.schedule) return null;
  return nextOccurrence(
    template.schedule,
    template.days ?? [],
    nowMs,
    timeZone,
  );
}

// ── YAML Template Parser & Resolver ──────────────────────────────────────────

function nodePos(
  node: ParsedNode | null | undefined,
  lineCounter: LineCounter,
): { line: number; column: number } {
  const offset = node?.range[0] ?? 0;
  const pos = lineCounter.linePos(offset);
  return { line: pos.line, column: pos.col };
}

function getMapNode(map: YAMLMap, key: string): ParsedNode | undefined {
  const pair = map.items.find(
    (item) => isScalar(item.key) && String(item.key.value) === key,
  );
  return pair?.value as ParsedNode | undefined;
}

function getScalarString(node: ParsedNode | undefined): string | null {
  if (!node || !isScalar(node)) return null;
  if (node.value === null || node.value === undefined) return null;
  if (typeof node.value === "string") return node.value;
  if (typeof node.value === "number" || typeof node.value === "boolean") {
    return String(node.value);
  }
  return null;
}

function getNonNegativeInt(node: ParsedNode | undefined): number | null {
  if (!node || !isScalar(node)) return null;
  if (typeof node.value === "number") {
    return Number.isInteger(node.value) && node.value >= 0 ? node.value : null;
  }
  if (typeof node.value === "string" && /^[0-9]+$/.test(node.value.trim())) {
    const parsed = Number(node.value.trim());
    return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null;
  }
  return null;
}

function toParagraphs(raw: string | null): string[] {
  if (raw === null) return [];
  const paragraphs: string[] = [];
  let current: string[] = [];
  for (const line of raw.split("\n")) {
    if (line.trim().length === 0) {
      const joined = current.join("\n").trim();
      if (joined.length > 0) paragraphs.push(joined);
      current = [];
    } else {
      current.push(line);
    }
  }
  const joined = current.join("\n").trim();
  if (joined.length > 0) paragraphs.push(joined);
  return paragraphs;
}

function pushError(
  errors: TemplateParseError[],
  lineCounter: LineCounter,
  node: ParsedNode | null | undefined,
  message: string,
): void {
  const pos = nodePos(node, lineCounter);
  errors.push({ line: pos.line, column: pos.column, message });
}

function parseListField(
  map: YAMLMap,
  field: string,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): ParsedNode[] {
  const node = getMapNode(map, field);
  if (!node) return [];
  if (!isSeq(node)) {
    pushError(errors, lineCounter, node, `"${field}" must be a list`);
    return [];
  }
  return node.items;
}

function parseRoster(
  node: ParsedNode | undefined,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): string[] {
  if (!node) return [];
  if (!isSeq(node)) {
    pushError(
      errors,
      lineCounter,
      node,
      `"participants" must be a list of names`,
    );
    return [];
  }
  const names: string[] = [];
  for (const entry of node.items) {
    const raw = getScalarString(entry);
    const trimmed = raw ? raw.trim() : "";
    if (trimmed.length === 0) {
      pushError(
        errors,
        lineCounter,
        entry,
        `Each entry in "participants" must be a non-empty name`,
      );
      continue;
    }
    names.push(trimmed);
  }
  return names;
}

function parseScheduleWindow(
  root: YAMLMap,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): DailyMeetingWindow | undefined {
  const startNode = getMapNode(root, "startTime");
  const endNode = getMapNode(root, "endTime");
  if (!startNode && !endNode) return undefined;
  const startStr = getScalarString(startNode);
  const endStr = getScalarString(endNode);
  if (!startStr || !endStr) {
    pushError(
      errors,
      lineCounter,
      startNode ?? endNode,
      `Scheduled meetings need both "startTime" and "endTime" as HH:MM strings`,
    );
    return undefined;
  }
  const startClock = parseHHMM(startStr);
  const endClock = parseHHMM(endStr);
  if (!startClock || !endClock) {
    pushError(
      errors,
      lineCounter,
      startNode,
      `Scheduled times must use HH:MM (24h) with endTime after startTime`,
    );
    return undefined;
  }
  const startTotal = startClock.hour * 60 + startClock.minute;
  const endTotal = endClock.hour * 60 + endClock.minute;
  if (endTotal <= startTotal) {
    pushError(
      errors,
      lineCounter,
      endNode,
      `Scheduled times must use HH:MM (24h) with endTime after startTime`,
    );
    return undefined;
  }
  return {
    startTime: startStr.trim(),
    endTime: endStr.trim(),
    durationMinutes: endTotal - startTotal,
  };
}

function parseWeekdays(
  node: ParsedNode | undefined,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): WeekdayName[] {
  if (!node) return [];
  const rawNames: string[] = [];
  if (isSeq(node)) {
    for (const item of node.items) {
      const s = getScalarString(item);
      if (s !== null) rawNames.push(s);
    }
  } else {
    const s = getScalarString(node);
    if (s !== null) rawNames.push(...s.split(","));
  }
  const days: WeekdayName[] = [];
  for (const rawName of rawNames) {
    const trimmed = rawName.trim();
    if (trimmed.length === 0) continue;
    const wd = WEEKDAY_NAME_MAP[trimmed.toLowerCase()];
    if (!wd) {
      pushError(
        errors,
        lineCounter,
        node,
        `Unknown weekday "${trimmed}" in "days"`,
      );
      continue;
    }
    if (!days.includes(wd)) days.push(wd);
  }
  return days;
}

function validateWhenNode(
  node: ParsedNode | undefined,
  context: string,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): void {
  if (!node) return;
  const rule = getScalarString(node);
  if (rule === null) {
    pushError(errors, lineCounter, node, `${context} when must be an RRULE string`);
    return;
  }
  try {
    parseDateCondition(rule);
  } catch (err) {
    const detail = err instanceof Error ? err.message : String(err);
    pushError(errors, lineCounter, node, `${context} when: ${detail}`);
  }
}

function parseCommandAction(
  node: ParsedNode,
  slug: string,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): CommandAction | undefined {
  if (!isMap(node)) {
    pushError(
      errors,
      lineCounter,
      node,
      `Machine action section "${slug}" command must be a mapping with program and optional args`,
    );
    return undefined;
  }
  const progNode = getMapNode(node, "program");
  const program = (getScalarString(progNode) ?? "").trim();
  if (program.length === 0) {
    pushError(
      errors,
      lineCounter,
      progNode ?? node,
      `Machine action section "${slug}" command needs a non-empty program`,
    );
    return undefined;
  }
  const args: string[] = [];
  const argsNode = getMapNode(node, "args");
  if (argsNode) {
    if (!isSeq(argsNode)) {
      pushError(
        errors,
        lineCounter,
        argsNode,
        `Machine action section "${slug}" command.args must be a list of strings`,
      );
      return undefined;
    }
    for (const argNode of argsNode.items) {
      if (!isScalar(argNode) || typeof argNode.value !== "string") {
        pushError(
          errors,
          lineCounter,
          argNode,
          `Machine action section "${slug}" command.args entries must be strings`,
        );
        return undefined;
      }
      args.push(argNode.value);
    }
  }
  return { program, args };
}

function parseMachineAction(
  sectionMap: YAMLMap,
  slug: string,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): MachineAction | undefined {
  const kindNode = getMapNode(sectionMap, "kind");
  const shortcutNode = getMapNode(sectionMap, "shortcut");
  const commandNode = getMapNode(sectionMap, "command");

  if (!kindNode) {
    if (shortcutNode || commandNode) {
      pushError(
        errors,
        lineCounter,
        shortcutNode ?? commandNode,
        `Section "${slug}" needs kind: machineAction to use shortcut or command`,
      );
    }
    return undefined;
  }

  const kindStr = getScalarString(kindNode) ?? "";
  if (kindStr !== "machineAction") {
    pushError(
      errors,
      lineCounter,
      kindNode,
      `Unknown section kind "${kindStr}" in "${slug}"`,
    );
    return undefined;
  }

  const todosNode = getMapNode(sectionMap, "todos");
  const itemsNode = getMapNode(sectionMap, "items");
  if (todosNode || itemsNode) {
    pushError(
      errors,
      lineCounter,
      todosNode ?? itemsNode,
      `Machine action section "${slug}" cannot contain todos or items`,
    );
  }

  if (shortcutNode && commandNode) {
    pushError(
      errors,
      lineCounter,
      commandNode,
      `Machine action section "${slug}" must specify either shortcut or command, not both`,
    );
    return undefined;
  }
  if (shortcutNode) {
    const shortcut = (getScalarString(shortcutNode) ?? "").trim();
    if (shortcut.length === 0) {
      pushError(
        errors,
        lineCounter,
        shortcutNode,
        `Machine action section "${slug}" needs a non-empty shortcut`,
      );
      return undefined;
    }
    return { shortcut };
  }
  if (commandNode) {
    const command = parseCommandAction(commandNode, slug, lineCounter, errors);
    return command ? { command } : undefined;
  }
  pushError(
    errors,
    lineCounter,
    kindNode,
    `Machine action section "${slug}" needs either a shortcut or a command`,
  );
  return undefined;
}

function pushParsedItem(
  items: MeetingItem[],
  sectionSlug: string,
  itemSlug: string,
  itemTitle: string,
  kind: ItemKind,
  isParticipant: boolean,
  node: ParsedNode,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): void {
  if (itemSlug.length === 0) {
    pushError(
      errors,
      lineCounter,
      node,
      `A ${kind} in section "${sectionSlug}" is missing "slug"`,
    );
    return;
  }
  if (kind === "item" && itemSlug === "section") {
    pushError(
      errors,
      lineCounter,
      node,
      `Item slug "section" is reserved — use a different slug`,
    );
    return;
  }
  if (!isValidSlug(itemSlug)) {
    pushError(
      errors,
      lineCounter,
      node,
      `Invalid slug "${itemSlug}": must match [a-z0-9]+(-[a-z0-9]+)*`,
    );
  } else if (items.some((i) => i.slug === itemSlug)) {
    pushError(
      errors,
      lineCounter,
      node,
      `Duplicate slug "${itemSlug}" in section "${sectionSlug}"`,
    );
    return;
  }
  if (itemTitle.length === 0) {
    pushError(
      errors,
      lineCounter,
      node,
      `${kind} "${itemSlug}" in section "${sectionSlug}" is missing "title"`,
    );
  }
  items.push({
    slug: itemSlug,
    path: `${sectionSlug}/${itemSlug}`,
    title: itemTitle,
    kind,
    isParticipant,
  });
}

function addParsedItem(
  items: MeetingItem[],
  sectionSlug: string,
  entry: ParsedNode,
  kind: ItemKind,
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): void {
  if (!isMap(entry)) {
    pushError(
      errors,
      lineCounter,
      entry,
      `Each ${kind} in section "${sectionSlug}" must be a mapping with "slug" and "title"`,
    );
    return;
  }
  const slug = (getScalarString(getMapNode(entry, "slug")) ?? "").trim();
  const contextSlug = slug.length === 0 ? "?" : slug;
  validateWhenNode(
    getMapNode(entry, "when"),
    `Item ${sectionSlug}/${contextSlug}`,
    lineCounter,
    errors,
  );
  const title = (getScalarString(getMapNode(entry, "title")) ?? "").trim();
  pushParsedItem(
    items,
    sectionSlug,
    slug,
    title,
    kind,
    false,
    entry,
    lineCounter,
    errors,
  );
}

function parseSectionNode(
  entry: ParsedNode,
  roster: readonly string[],
  lineCounter: LineCounter,
  errors: TemplateParseError[],
): MeetingSection | null {
  if (!isMap(entry)) {
    pushError(
      errors,
      lineCounter,
      entry,
      `Each section must be a mapping with "slug" and "title"`,
    );
    return null;
  }
  const whenNode = getMapNode(entry, "when");
  if (whenNode) {
    pushError(
      errors,
      lineCounter,
      whenNode,
      `Section conditions are not supported; put when on its items`,
    );
  }

  const slugNode = getMapNode(entry, "slug");
  const titleNode = getMapNode(entry, "title");
  const slug = (getScalarString(slugNode) ?? "").trim();
  const title = (getScalarString(titleNode) ?? "").trim();

  if (slug.length === 0) {
    pushError(errors, lineCounter, slugNode ?? entry, `Section is missing "slug"`);
  } else if (!isValidSlug(slug)) {
    pushError(
      errors,
      lineCounter,
      slugNode,
      `Invalid slug "${slug}": must match [a-z0-9]+(-[a-z0-9]+)*`,
    );
  }
  if (title.length === 0) {
    const label = slug.length === 0 ? "?" : slug;
    pushError(
      errors,
      lineCounter,
      titleNode ?? entry,
      `Section "${label}" is missing "title"`,
    );
  }

  const machineAction = parseMachineAction(entry, slug, lineCounter, errors);

  let weight = 1;
  const weightNode = getMapNode(entry, "weight");
  if (weightNode) {
    const parsedWeight = getNonNegativeInt(weightNode);
    if (parsedWeight === null) {
      pushError(
        errors,
        lineCounter,
        weightNode,
        `Section "${slug}" weight must be a nonnegative integer`,
      );
    } else {
      weight = parsedWeight;
    }
  }

  const items: MeetingItem[] = [
    {
      slug: "section",
      path: `${slug}/section`,
      title: "Section",
      kind: "item",
      isParticipant: false,
    },
  ];

  let participantOrder: ParticipantOrder | undefined;
  for (const todoNode of parseListField(entry, "todos", lineCounter, errors)) {
    if (isMap(todoNode)) {
      const kindNode = getMapNode(todoNode, "kind");
      if (kindNode) {
        const kindStr = getScalarString(kindNode) ?? "";
        if (kindStr === "rating") {
          if (roster.length === 0) {
            pushError(
              errors,
              lineCounter,
              kindNode,
              `Section "${slug}" uses a rating but no top-level "participants" are defined`,
            );
          }
          addParsedItem(items, slug, todoNode, "rating", lineCounter, errors);
          continue;
        }
        if (kindStr !== "participants") {
          pushError(
            errors,
            lineCounter,
            kindNode,
            `Unknown todo kind "${kindStr}" in section "${slug}" (expected "participants")`,
          );
          continue;
        }
        validateWhenNode(
          getMapNode(todoNode, "when"),
          `Participants in ${slug}`,
          lineCounter,
          errors,
        );
        if (participantOrder !== undefined) {
          pushError(
            errors,
            lineCounter,
            kindNode,
            `Section "${slug}" has more than one participants directive`,
          );
          continue;
        }
        const orderNode = getMapNode(todoNode, "order");
        let order: ParticipantOrder = "sequential";
        if (orderNode) {
          const orderStr = getScalarString(orderNode) ?? "";
          if (orderStr === "random" || orderStr === "sequential") {
            order = orderStr;
          } else {
            pushError(
              errors,
              lineCounter,
              orderNode,
              `Invalid participants order "${orderStr}" in section "${slug}" (expected "random" or "sequential")`,
            );
          }
        }
        participantOrder = order;
        if (roster.length === 0) {
          pushError(
            errors,
            lineCounter,
            kindNode,
            `Section "${slug}" uses a participants directive but no top-level "participants" are defined`,
          );
        }
        for (const name of roster) {
          pushParsedItem(
            items,
            slug,
            slugify(name),
            name,
            "todo",
            true,
            todoNode,
            lineCounter,
            errors,
          );
        }
        continue;
      }
    }
    addParsedItem(items, slug, todoNode, "todo", lineCounter, errors);
  }

  for (const itemNode of parseListField(entry, "items", lineCounter, errors)) {
    addParsedItem(items, slug, itemNode, "item", lineCounter, errors);
  }

  const description = getScalarString(getMapNode(entry, "description"));
  return {
    slug,
    path: slug,
    title,
    weight,
    paragraphs: toParagraphs(description),
    items,
    participantOrder,
    machineAction,
  };
}

export function parseMeetingYaml(yamlText: string): ParseMeetingYamlResult {
  const lineCounter = new LineCounter();
  const doc = parseDocument(yamlText, { lineCounter });
  if (doc.errors.length > 0) {
    return {
      ok: false,
      errors: doc.errors.map((err) => {
        const startPos = err.linePos?.[0];
        return {
          line: startPos?.line ?? 1,
          column: startPos?.col ?? 1,
          message: err.message,
        };
      }),
    };
  }

  const root = doc.contents;
  if (!root || !isMap(root)) {
    return {
      ok: false,
      errors: [
        {
          line: 1,
          column: 1,
          message: `Template must be a YAML mapping with "title" and "sections"`,
        },
      ],
    };
  }

  const errors: TemplateParseError[] = [];
  const rootWhen = getMapNode(root, "when");
  if (rootWhen) {
    pushError(
      errors,
      lineCounter,
      rootWhen,
      `when belongs on a todo, rating, participants directive or item`,
    );
  }

  const titleNode = getMapNode(root, "title");
  const title = (getScalarString(titleNode) ?? "").trim();
  if (title.length === 0) {
    pushError(errors, lineCounter, titleNode ?? root, `Missing "title"`);
  }

  const participants = parseRoster(
    getMapNode(root, "participants"),
    lineCounter,
    errors,
  );
  const schedule = parseScheduleWindow(root, lineCounter, errors);
  const days = parseWeekdays(getMapNode(root, "days"), lineCounter, errors);

  const durationNode = getMapNode(root, "durationMinutes");
  let durationMinutes: number | null = null;
  if (durationNode) {
    durationMinutes = getNonNegativeInt(durationNode);
    if (durationMinutes === null) {
      pushError(
        errors,
        lineCounter,
        durationNode,
        `"durationMinutes" must be a nonnegative integer`,
      );
    }
  } else if (schedule) {
    durationMinutes = schedule.durationMinutes;
  } else {
    pushError(
      errors,
      lineCounter,
      root,
      `Missing "durationMinutes" or a valid startTime + endTime`,
    );
  }

  const rawSections = parseListField(root, "sections", lineCounter, errors);
  if (rawSections.length === 0) {
    pushError(
      errors,
      lineCounter,
      getMapNode(root, "sections") ?? root,
      `Template must define at least one section`,
    );
  }

  const sections: MeetingSection[] = [];
  const sectionSlugs = new Set<string>();
  for (const entry of rawSections) {
    const parsed = parseSectionNode(entry, participants, lineCounter, errors);
    if (parsed) {
      if (sectionSlugs.has(parsed.slug)) {
        pushError(
          errors,
          lineCounter,
          entry,
          `Duplicate slug "${parsed.slug}" in top-level sections`,
        );
      } else {
        sectionSlugs.add(parsed.slug);
      }
      sections.push(parsed);
    }
  }

  if (errors.length > 0 || durationMinutes === null) {
    return { ok: false, errors };
  }

  return {
    ok: true,
    template: {
      title,
      participants,
      durationMinutes,
      schedule,
      days,
      sections,
    },
    resolvedYaml: yamlText,
    contentHash: computeSha256Hex(yamlText),
  };
}

function getScalarWhen(entry: ParsedNode): string | null {
  if (!isMap(entry)) return null;
  return getScalarString(getMapNode(entry, "when"));
}

function filterConditionalSeq(
  seq: YAMLSeq,
  epochMs: number,
  timeZone: string,
): boolean {
  let changed = false;
  const kept: ParsedNode[] = [];
  for (const rawEntry of seq.items as ParsedNode[]) {
    const rule = getScalarWhen(rawEntry);
    if (rule !== null) {
      changed = true;
      if (!evaluateDateCondition(rule, epochMs, timeZone)) {
        continue;
      }
      if (isMap(rawEntry)) {
        rawEntry.delete("when");
      }
    }
    kept.push(rawEntry);
  }
  seq.items = kept;
  return changed;
}

export function resolveMeetingYaml(
  yamlText: string,
  atIso: string,
  timeZone: string,
): string {
  const checked = parseMeetingYaml(yamlText);
  if (!checked.ok) {
    const first = checked.errors[0];
    throw new Error(
      first ? `line ${first.line}: ${first.message}` : "Invalid meeting YAML",
    );
  }
  const epochMs = Date.parse(atIso);
  if (Number.isNaN(epochMs)) {
    throw new Error(`Invalid ISO timestamp: "${atIso}"`);
  }

  const doc = parseDocument(yamlText);
  const root = doc.contents;
  if (!root || !isMap(root)) return yamlText;
  const sectionsNode = getMapNode(root, "sections");
  if (!sectionsNode || !isSeq(sectionsNode)) return yamlText;

  let changed = false;
  for (const secNode of sectionsNode.items) {
    if (!isMap(secNode)) continue;
    for (const field of ["todos", "items"] as const) {
      const listNode = getMapNode(secNode, field);
      if (listNode && isSeq(listNode)) {
        if (filterConditionalSeq(listNode, epochMs, timeZone)) {
          changed = true;
        }
      }
    }
  }

  return changed ? stringifyYaml(doc.toJS() as Record<string, unknown>) : yamlText;
}

export function parseMeetingYamlAt(
  yamlText: string,
  atIso: string,
  timeZone: string,
): ParseMeetingYamlResult {
  const checked = parseMeetingYaml(yamlText);
  if (!checked.ok) return checked;
  let resolvedYaml: string;
  try {
    resolvedYaml = resolveMeetingYaml(yamlText, atIso, timeZone);
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    return { ok: false, errors: [{ line: 1, column: 1, message }] };
  }
  const parsed = parseMeetingYaml(resolvedYaml);
  if (!parsed.ok) return parsed;
  return {
    ok: true,
    template: parsed.template,
    resolvedYaml,
    contentHash: computeSha256Hex(resolvedYaml),
  };
}

export function buildQuickMeetingYaml(
  title: string,
  blocks: readonly QuickMeetingBlock[],
): string {
  const trimmedTitle = title.trim() || "Quick Meeting";
  const usedSlugs = new Set<string>();
  const sections = blocks.map((block, index) => {
    const blockTitle = block.title.trim() || `Block ${index + 1}`;
    const baseSlug = slugify(blockTitle) || `block-${index + 1}`;
    let slug = baseSlug;
    let suffix = 2;
    while (usedSlugs.has(slug)) {
      slug = `${baseSlug}-${suffix}`;
      suffix += 1;
    }
    usedSlugs.add(slug);
    const minutes = Math.max(0, Math.round(block.minutes));
    return {
      slug,
      title: blockTitle,
      weight: minutes > 0 ? minutes : 1,
    };
  });
  const totalMinutes = blocks.reduce(
    (sum, block) => sum + Math.max(0, Math.round(block.minutes)),
    0,
  );
  return stringifyYaml({
    title: trimmedTitle,
    durationMinutes: totalMinutes > 0 ? totalMinutes : 15,
    sections:
      sections.length > 0
        ? sections
        : [{ slug: "agenda", title: "Agenda", weight: 1 }],
  });
}

// ── Ratings, Markdown Export & Finish Summary ────────────────────────────────

export function validateRating(score: number | null): boolean {
  if (score === null) return true;
  return Number.isInteger(score) && score >= 1 && score <= 10;
}

function wallClockUTC(epochMs: number): string {
  const d = new Date(epochMs);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}`;
}

export function archiveRelativePath(templateId: string, startedAtIso: string): string {
  const compact = startedAtIso.replace(/[-:]/g, "").slice(0, 15);
  return `meetings/history/${templateId}-${compact}.md`;
}

/** Scores as "Name: 7/10", in agenda order first, then anyone who has since left the roll call. */
export function ratingText(
  scores: Readonly<Record<string, number>> | undefined,
  order: readonly string[] = [],
): string {
  if (!scores) return "";
  const names = new Set([...order.filter((name) => name in scores), ...Object.keys(scores)]);
  return [...names].map((name) => `${name}: ${scores[name]}/10`).join(", ");
}

/** Notes no agenda row shows: about the whole meeting, or on an item the roll call has since removed. */
export function notesOutsideAgenda(template: MeetingTemplate, notes: readonly RunNote[]): RunNote[] {
  const shown = new Set(
    template.sections.flatMap((section) => [
      section.slug,
      `${section.slug}/section`,
      ...section.items.map((item) => item.path),
    ]),
  );
  return notes.filter(
    (note) =>
      note.kind !== "spin-off" &&
      note.body.trim() !== "" &&
      !(note.kind === "item" && note.path !== null && shown.has(note.path)),
  );
}

export function renderMarkdown(input: ExportInput): string {
  const { run, template, events, notes, ratings, finishedAt } = input;
  const startedAtMs = Date.parse(run.startedAt);
  const finishedAtMs = Date.parse(run.completedAt ?? finishedAt);
  const actualMinutes = Math.max(
    0,
    Math.round((finishedAtMs - startedAtMs) / 60_000),
  );
  const completedPaths = getCompletedPaths(events);
  const spinOffs = notes.filter((n) => n.kind === "spin-off");
  const elapsedByPath = computeMeetingElapsedTimes(
    template,
    events,
    startedAtMs,
    finishedAtMs,
  );

  const lines: string[] = [];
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
      `· Planned: ${run.durationMinutes}m · Actual: ${actualMinutes}m`,
  );
  lines.push("");
  lines.push("---");
  lines.push("");

  for (const section of template.sections) {
    const sectionElapsedMs = section.items.reduce(
      (acc, item) => acc + (elapsedByPath[item.path] ?? 0),
      0,
    );
    const isComplete = checkableItems(section).every((item) =>
      completedPaths.has(item.path),
    );
    const durationStr =
      sectionElapsedMs > 0 ? ` — ${fmtMs(sectionElapsedMs)}` : "";
    const checkStr = isComplete ? " ✓" : "";

    lines.push(
      `# ${section.title} (${formatWeight(section.weight)})${durationStr}${checkStr}`,
    );
    lines.push("");

    for (const paragraph of section.paragraphs ?? []) {
      lines.push(paragraph);
      lines.push("");
    }

    for (const sectionNote of notes) {
      const trimmed = sectionNote.body.trim();
      if (
        (sectionNote.path === section.slug ||
          sectionNote.path === `${section.slug}/section`) &&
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
      const todoDuration =
        todoElapsedMs > 5000 ? ` — ${fmtMs(todoElapsedMs)}` : "";
      const marker = todo.kind !== "item" ? `- [${done ? "x" : " "}]` : "-";
      lines.push(`${marker} ${todo.title}${todoDuration}`);

      if (todo.kind === "rating") {
        const scores = ratingText(ratings[todo.path], template.participants);
        if (scores) lines.push(`  > ${scores}`);
      }

      for (const itemNote of notes) {
        if (itemNote.path !== todo.path || itemNote.kind !== "item" || itemNote.body.trim() === "") continue;
        lines.push(
          itemNote.body
            .trim()
            .split("\n")
            .map((l) => `  > ${l}`)
            .join("\n"),
        );
      }
    }

    lines.push("");
  }

  const otherNotes = notesOutsideAgenda(template, notes);
  if (otherNotes.length > 0) {
    lines.push("## Other notes", "");
    for (const note of otherNotes) {
      const prefix = note.path ? `[${note.path}] ` : "";
      lines.push(`- ${prefix}${note.body.trim()}`);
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

export function buildFinishSummary(
  template: MeetingTemplate,
  events: readonly TimingEvent[],
  startedAtMs: number,
  completedAtMs: number,
): FinishSummary {
  const leafMs = computeMeetingElapsedTimes(
    template,
    events,
    startedAtMs,
    completedAtMs,
  );
  const actualDurationSeconds = Math.max(
    0,
    Math.round((completedAtMs - startedAtMs) / 1000),
  );
  const sectionElapsedSeconds: Record<string, number> = {};
  const leafElapsedSeconds: Record<string, number> = {};

  for (const section of template.sections) {
    let secMs = 0;
    for (const item of section.items) {
      const ms = leafMs[item.path] ?? 0;
      secMs += ms;
      if (ms > 0) {
        leafElapsedSeconds[item.path] = Math.round(ms / 1000);
      }
    }
    sectionElapsedSeconds[section.slug] = Math.round(secMs / 1000);
  }

  return {
    actualDurationSeconds,
    sectionElapsedSeconds,
    leafElapsedSeconds,
  };
}

// Unused helper export guard: keep yaml Scalar type available for consumers if needed.
export type { Scalar };
