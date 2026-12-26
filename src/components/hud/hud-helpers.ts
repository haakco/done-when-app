/**
 * Pure helpers shared across HUD components and pages.
 * Uses meeting-hud-core types and logic directly — no duplicated algorithms.
 */

import type { CustdChannelStatus } from "@haakco/custd-react";
import {
  checkableItems,
  formatDuration,
  getLastActivated,
  type MachineAction,
  type MeetingItem,
  type MeetingSection,
  type MeetingTemplate,
  type PaceStatus,
  type TimingEvent,
} from "../../lib/meeting-hud-core";
import type { RunRatingDto } from "../../data/meeting-hud-api";

export const DONE_ROW_PATH = "__done__";
export const DELTA_THRESHOLD_MS = 30_000;

export type SyncStatusKind =
  | "live"
  | "saving"
  | "pending"
  | "finish-pending"
  | "delete-pending"
  | "finished"
  | "offline"
  | "polling"
  | "stale"
  | "not-saved";

export interface SyncStatusState {
  readonly kind: SyncStatusKind;
  readonly label: string;
}

export const PACE_STATUS_LABEL: Readonly<Record<PaceStatus, string>> = {
  normal: "on pace",
  amber: "slightly over pace",
  danger: "over pace",
  pulse: "over pace",
};

export function equalizeSectionWeights(
  template: MeetingTemplate,
): MeetingTemplate {
  return {
    ...template,
    sections: template.sections.map((section) =>
      section.weight > 0 ? { ...section, weight: 1 } : section,
    ),
  };
}

export function getVisibleLeaves(
  section: MeetingSection,
): readonly MeetingItem[] {
  return section.items.filter((item) => item.slug !== "section");
}

export function getNavigablePaths(
  template: MeetingTemplate,
  includeDone: boolean,
): string[] {
  const paths: string[] = [];
  for (const section of template.sections) {
    const visible = getVisibleLeaves(section);
    if (visible.length > 0) {
      for (const item of visible) {
        paths.push(item.path);
      }
    } else if (section.items[0]) {
      paths.push(section.items[0].path);
    }
  }
  if (includeDone) {
    paths.push(DONE_ROW_PATH);
  }
  return paths;
}

export function getFirstCheckablePath(
  template: MeetingTemplate,
): string | null {
  for (const section of template.sections) {
    const checkable = checkableItems(section);
    const first = checkable[0];
    if (first) return first.path;
  }
  for (const section of template.sections) {
    const first = section.items[0];
    if (first) return first.path;
  }
  return null;
}

/** The item the presenter is on, as last recorded for the run. */
export function getPresenterPath(
  activePath: string | undefined,
  events: readonly TimingEvent[],
): string | null {
  return activePath?.trim() || getLastActivated(events);
}

/** What an agenda path is called on screen, or null when the agenda has no such row. */
export function getPathLabel(template: MeetingTemplate, path: string | null): string | null {
  const found = findSectionAndItem(template, path);
  if (!found) return null;
  return found.item.slug === "section" ? found.section.title : found.item.title;
}

export function findSectionAndItem(
  template: MeetingTemplate,
  path: string | null,
): { section: MeetingSection; item: MeetingItem } | null {
  if (!path || path === DONE_ROW_PATH) return null;
  for (const section of template.sections) {
    const item = section.items.find((entry) => entry.path === path);
    if (item) return { section, item };
  }
  return null;
}

export function isItemCheckable(
  section: MeetingSection,
  item: MeetingItem,
): boolean {
  if (section.machineAction) return false;
  if (item.kind === "todo" || item.kind === "rating") return true;
  return checkableItems(section).some((entry) => entry.path === item.path);
}

/**
 * The path that finishing `item` marks done. A section made only of discussion points is one
 * checkbox, so its last point completes the section and the earlier ones only move on (null).
 */
export function getDonePath(section: MeetingSection, item: MeetingItem): string | null {
  if (isItemCheckable(section, item)) return item.path;
  const sectionBox = checkableItems(section).find((entry) => entry.slug === "section");
  return sectionBox && getVisibleLeaves(section).at(-1)?.path === item.path ? sectionBox.path : null;
}

/** Returns display labels for all checkable sections/items that are not yet completed. */
export function getOpenCheckableLabels(
  template: MeetingTemplate,
  completedPaths: ReadonlySet<string>,
): string[] {
  const labels: string[] = [];
  for (const section of template.sections) {
    for (const item of checkableItems(section)) {
      if (!completedPaths.has(item.path)) {
        labels.push(item.slug === "section" ? section.title : item.title);
      }
    }
  }
  return labels;
}

export function deriveRatingsByPath(
  ratings: readonly RunRatingDto[],
): Record<string, Record<string, number>> {
  const map: Record<string, Record<string, number>> = {};
  for (const entry of ratings) {
    const bucket = map[entry.path] ?? {};
    bucket[entry.participant] = entry.score;
    map[entry.path] = bucket;
  }
  return map;
}

const MONTH_NAMES = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
] as const;

export function formatShortDate(iso: string): string {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return "";
  const d = new Date(ms);
  const month = MONTH_NAMES[d.getMonth()] ?? "";
  return `${month} ${d.getDate()}`;
}

export function formatClockTime(ms: number): string {
  const d = new Date(ms);
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

export function createClientId(): string {
  if (
    typeof crypto !== "undefined" &&
    typeof crypto.randomUUID === "function"
  ) {
    return crypto.randomUUID();
  }
  return `hud-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

export function formatMachineAction(action: MachineAction): string {
  if ("shortcut" in action) {
    return `Shortcut: ${action.shortcut}`;
  }
  const args = action.command.args.join(" ");
  return args.length > 0
    ? `${action.command.program} ${args}`
    : action.command.program;
}

export function isTextEntryTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}

export function computeRemainingReadout(
  totalMs: number,
  elapsedMs: number,
  remainingMs: number,
): { text: string; toneClass: "hud-tone-muted" | "hud-tone-amber" | "hud-tone-danger" } {
  if (totalMs > 0 && elapsedMs > totalMs) {
    const overtimeMs = elapsedMs - totalMs;
    return {
      text: `time over +${formatDuration(overtimeMs)}`,
      toneClass: "hud-tone-danger",
    };
  }
  const ratio = totalMs > 0 ? remainingMs / totalMs : 1;
  const toneClass =
    ratio < 0.1
      ? "hud-tone-danger"
      : ratio < 0.25
        ? "hud-tone-amber"
        : "hud-tone-muted";
  return {
    text: `${formatDuration(remainingMs)} left`,
    toneClass,
  };
}

export function computeSyncStatus(options: {
  readonly readOnly: boolean;
  readonly isShareView?: boolean;
  readonly isCompleted?: boolean;
  readonly finishPending?: boolean;
  readonly deletePending?: boolean;
  readonly isOffline: boolean;
  readonly isStale?: boolean;
  readonly isSaving?: boolean;
  readonly pendingCount: number;
  readonly parkedCount?: number;
  readonly saveError?: string | null;
  readonly channelStatus?: CustdChannelStatus;
}): SyncStatusState {
  if (options.isShareView) {
    if (options.isCompleted) {
      return { kind: "finished", label: "Meeting finished" };
    }
    if (options.isOffline || options.isStale || options.channelStatus === "error") {
      return { kind: "stale", label: "Stale — retrying" };
    }
    if (options.channelStatus === "live") {
      return { kind: "live", label: "Live" };
    }
    return { kind: "polling", label: "Checking every few seconds" };
  }
  if (options.deletePending) {
    return { kind: "delete-pending", label: "Delete waiting to send" };
  }
  if (options.finishPending) {
    return { kind: "finish-pending", label: "Finish waiting to send" };
  }
  if (options.isCompleted) {
    return { kind: "finished", label: "Meeting finished" };
  }
  const parked = options.parkedCount ?? 0;
  if (parked > 0 || options.saveError) {
    return {
      kind: "not-saved",
      label: parked > 1 ? `Not saved (${parked})` : "Not saved",
    };
  }
  if (options.isOffline) {
    return { kind: "offline", label: "Offline — saved locally" };
  }
  if (options.pendingCount > 0) {
    return {
      kind: "pending",
      label: `Pending sync (${options.pendingCount})`,
    };
  }
  if (options.isSaving) {
    return { kind: "saving", label: "Saving…" };
  }
  if (options.isStale || options.channelStatus === "error") {
    return { kind: "stale", label: "Stale — retrying" };
  }
  if (options.channelStatus === "live") {
    return { kind: "live", label: "Live" };
  }
  return { kind: "polling", label: "Checking every few seconds" };
}
