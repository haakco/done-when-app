import {
  createBrowserMeetingClient,
  type MeetingHudApiClient,
} from "../../data/meeting-hud-api";
import {
  flushPendingOps,
  listParkedOps,
  listPendingOps,
} from "../../data/meeting-outbox";
import type { DesktopBridge, DesktopSessionInfo } from "./desktop-bridge";
import { desktopAccountKey } from "./desktop-session";

export interface SyncResult {
  readonly message: string;
  /** Changes still only on this computer, refused ones included. */
  readonly unsent: number;
  readonly failed: boolean;
}

export function changes(count: number): string {
  return `${count} ${count === 1 ? "change" : "changes"}`;
}

/** Changes on this computer that the server does not have: waiting ones and refused ones. */
export async function countUnsentChanges(bridge: DesktopBridge): Promise<number> {
  const local = await bridge.getLocalLibrary?.();
  return listPendingOps().length + listParkedOps().length + (local?.pendingOutboxCount ?? 0);
}

/** Sends the waiting changes of every meeting. */
export async function sendAllPending(client: MeetingHudApiClient): Promise<void> {
  const runIds = new Set(listPendingOps().map((op) => op.runId));
  for (const runId of runIds) await flushPendingOps(client, runId);
}

/** Sends everything waiting on this computer, then refreshes the offline copy, and says what happened. */
export async function syncDesktop(
  bridge: DesktopBridge,
  sendPending: () => Promise<void>,
  runId?: string,
): Promise<SyncResult> {
  const waitingBefore = listPendingOps().length;
  const refusedBefore = listParkedOps().length;
  await sendPending();
  const waiting = listPendingOps().length;
  const refused = listParkedOps().length;
  const sentHere = Math.max(0, waitingBefore - waiting - (refused - refusedBefore));

  const report = await bridge.syncLocalNow?.(runId);
  const sent = sentHere + (report?.flushed ?? 0);
  const stillWaiting = waiting + (report?.remaining ?? 0);
  const unsent = stillWaiting + refused;
  if (report?.lastError) return { message: report.lastError, unsent, failed: true };
  if (refused > 0) {
    return {
      message: `The server refused ${changes(refused)}. Open the meeting to try again or copy the text.`,
      unsent,
      failed: true,
    };
  }
  if (report?.online === false) {
    return { message: `Offline — ${changes(stillWaiting)} waiting to send.`, unsent, failed: false };
  }
  if (stillWaiting > 0) {
    return { message: `${changes(stillWaiting)} still waiting to send.`, unsent, failed: true };
  }
  return { message: sent > 0 ? `Synced ${changes(sent)}.` : "Up to date.", unsent, failed: false };
}

/** Sends everything waiting on this computer as the signed-in account. */
export function syncAccount(bridge: DesktopBridge, info: DesktopSessionInfo): Promise<SyncResult> {
  const client = createBrowserMeetingClient({
    accountKey: desktopAccountKey(info),
    bearerTokenProvider: () => Promise.resolve(undefined),
  });
  return syncDesktop(bridge, () => sendAllPending(client));
}
