import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Link, useLocation } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import {
  MeetingHudApiClient,
  meetingQueryKeys,
} from "../../data/meeting-hud-api";
import {
  dismissParkedOp,
  flushPendingOps,
  getOutboxStorageWarning,
  listParkedOps,
  listPendingOps,
  removePendingOp,
  subscribeOutboxState,
  type PendingOp,
} from "../../data/meeting-outbox";
import { CopyButton } from "../CopyButton";
import { useConfirmFocus } from "../use-confirm-focus";
import { WithMeetingClient } from "./use-meeting-session-client";

const BACKGROUND_DRAIN_MS = 10_000;

interface OutboxSnapshot {
  readonly pending: readonly PendingOp[];
  readonly parked: readonly PendingOp[];
  readonly storageWarning: string | null;
}

function readOutboxSnapshotJson(): string {
  return JSON.stringify({
    pending: listPendingOps(),
    parked: listParkedOps(),
    storageWarning: getOutboxStorageWarning(),
  } satisfies OutboxSnapshot);
}

const EMPTY_OUTBOX_JSON = JSON.stringify({
  pending: [],
  parked: [],
  storageWarning: null,
} satisfies OutboxSnapshot);

const HTTP_NOT_FOUND = 404;

function OutboxDrainerAndBanner({
  client,
  outbox,
}: {
  readonly client: MeetingHudApiClient;
  readonly outbox: OutboxSnapshot;
}) {
  const location = useLocation();
  const queryClient = useQueryClient();
  const [syncing, setSyncing] = useState(false);
  const [confirmingDismiss, setConfirmingDismiss] = useState(false);
  const { safeRef, triggerRef } = useConfirmFocus(confirmingDismiss, () => {
    setConfirmingDismiss(false);
  });
  const drainingRef = useRef(false);

  const onRunHudRoute = /^\/meet\/run\/([^/]+)$/.exec(location.pathname);
  const activeHudRunId = onRunHudRoute?.[1]
    ? decodeURIComponent(onRunHudRoute[1])
    : null;

  const waiting = outbox.pending.filter((op) => !client.isFromOtherAccount(op));
  const otherAccount = outbox.pending.filter((op) => client.isFromOtherAccount(op));
  // Avoid duplicating MeetingHudPage's own drain when the only pending run is open right now.
  const hasBackgroundWork = waiting.some((op) => op.runId !== activeHudRunId);

  /** Sends every run's changes except the open run's, which its own page sends. */
  const drainOtherRuns = useCallback(async (): Promise<void> => {
    if (drainingRef.current) return;
    const runIds = new Set(
      listPendingOps()
        .filter((op) => client.canSend(op))
        .map((op) => op.runId),
    );
    if (activeHudRunId !== null) runIds.delete(activeHudRunId);
    if (runIds.size === 0) return;
    drainingRef.current = true;
    setSyncing(true);
    try {
      let anyFlushed = false;
      for (const runId of runIds) {
        try {
          const { flushed } = await flushPendingOps(client, runId);
          if (flushed > 0) {
            anyFlushed = true;
            await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(runId) });
          }
        } catch {
          // Keep remaining ops queued for retry.
        }
      }
      if (anyFlushed) {
        await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
      }
    } finally {
      drainingRef.current = false;
      setSyncing(false);
    }
  }, [activeHudRunId, client, queryClient]);

  useEffect(() => {
    if (!hasBackgroundWork) return undefined;
    const initialTimer = setTimeout(() => {
      void drainOtherRuns();
    }, 0);

    function handleOnline(): void {
      void drainOtherRuns();
    }
    window.addEventListener("online", handleOnline);
    const interval = setInterval(() => {
      if (typeof navigator === "undefined" || navigator.onLine) {
        void drainOtherRuns();
      }
    }, BACKGROUND_DRAIN_MS);
    return () => {
      clearTimeout(initialTimer);
      window.removeEventListener("online", handleOnline);
      clearInterval(interval);
    };
  }, [drainOtherRuns, hasBackgroundWork]);

  const isElsewhere = (runId: string): boolean => runId !== activeHudRunId;
  const showBanner =
    waiting.some((op) => isElsewhere(op.runId)) ||
    otherAccount.length > 0 ||
    outbox.parked.some((entry) => isElsewhere(entry.runId)) ||
    (activeHudRunId === null && outbox.storageWarning !== null);

  if (!showBanner) return null;

  const stuck = [...outbox.parked, ...otherAccount];
  const stuckText = stuck
    .flatMap((entry) => (entry.op.type === "note" ? [entry.op.edit.value.trim()] : []))
    .filter(Boolean)
    .join("\n\n");
  const openRunId = [
    ...waiting,
    ...outbox.parked.filter((entry) => entry.refusal?.status !== HTTP_NOT_FOUND),
  ].find((op) => isElsewhere(op.runId))?.runId;
  const parts: string[] = [];
  if (waiting.length > 0) parts.push(`${waiting.length} pending`);
  if (outbox.parked.length > 0) parts.push(`${outbox.parked.length} failed`);
  if (otherAccount.length > 0) parts.push(`${otherAccount.length} from another account`);

  return (
    <div
      className="meeting-outbox-banner"
      role={stuck.length > 0 || outbox.storageWarning ? "alert" : "status"}
    >
      <div className="meeting-outbox-banner__inner">
        <span>
          <strong>Unsent changes</strong>
          {parts.length > 0 ? ` (${parts.join(", ")})` : ""}
          {outbox.storageWarning ? ` — ${outbox.storageWarning}` : ""}
        </span>
        <div className="meeting-outbox-banner__actions">
          {waiting.length > 0 ? (
            <button
              type="button"
              className="button"
              disabled={syncing}
              onClick={() => {
                void drainOtherRuns();
              }}
            >
              {syncing ? "Syncing…" : "Sync now"}
            </button>
          ) : null}
          {openRunId ? (
            <Link
              className="button button--quiet"
              to={`/meet/run/${encodeURIComponent(openRunId)}`}
            >
              Open meeting
            </Link>
          ) : null}
          {stuckText ? <CopyButton text={stuckText} label="Copy text" showText={false} /> : null}
          {stuck.length > 0 && !confirmingDismiss ? (
            <button
              ref={triggerRef}
              type="button"
              className="button button--quiet"
              onClick={() => {
                setConfirmingDismiss(true);
              }}
            >
              Dismiss
            </button>
          ) : null}
          {stuck.length > 0 && confirmingDismiss ? (
            <span
              className="meeting-outbox-banner__actions"
              role="alertdialog"
              aria-label="Confirm dismiss unsent changes"
            >
              <span>Delete these unsent changes?</span>
              <button
                type="button"
                className="button button--danger"
                onClick={() => {
                  setConfirmingDismiss(false);
                  for (const op of outbox.parked) dismissParkedOp(op.opId);
                  for (const op of otherAccount) removePendingOp(op.opId);
                }}
              >
                Delete
              </button>
              <button
                ref={safeRef}
                type="button"
                className="button button--quiet"
                onClick={() => {
                  setConfirmingDismiss(false);
                }}
              >
                Keep
              </button>
            </span>
          ) : null}
        </div>
      </div>
    </div>
  );
}

/**
 * App-shell level meeting outbox drainer and "Unsent changes" notice (F99).
 * Renders nothing and mints no tokens when the outbox is empty.
 */
export function MeetingOutboxSync({
  client: providedClient,
}: {
  readonly client?: MeetingHudApiClient | undefined;
} = {}) {
  const snapshotJson = useSyncExternalStore(
    subscribeOutboxState,
    readOutboxSnapshotJson,
    () => EMPTY_OUTBOX_JSON,
  );
  const outbox = JSON.parse(snapshotJson) as OutboxSnapshot;
  if (outbox.pending.length === 0 && outbox.parked.length === 0 && outbox.storageWarning === null) {
    return null;
  }

  return (
    <WithMeetingClient client={providedClient} waiting={null}>
      {(client) => <OutboxDrainerAndBanner client={client} outbox={outbox} />}
    </WithMeetingClient>
  );
}
