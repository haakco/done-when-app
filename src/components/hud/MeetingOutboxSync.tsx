import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Link, useLocation } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import {
  MeetingHudApiClient,
  flushPendingOps,
  getOutboxStorageWarning,
  listParkedOps,
  listPendingOps,
  meetingQueryKeys,
  subscribeOutboxState,
} from "../../data/meeting-hud-api";
import { WithMeetingClient } from "./use-meeting-session-client";

const BACKGROUND_DRAIN_MS = 10_000;

interface OutboxSummary {
  readonly pendingCount: number;
  readonly parkedCount: number;
  readonly runIds: readonly string[];
  readonly storageWarning: string | null;
}

function readOutboxSnapshotJson(): string {
  const pending = listPendingOps();
  const parked = listParkedOps();
  const runIds = Array.from(
    new Set([
      ...pending.map((op) => op.runId),
      ...parked.map((entry) => entry.op.runId),
    ]),
  );
  return JSON.stringify({
    pendingCount: pending.length,
    parkedCount: parked.length,
    runIds,
    storageWarning: getOutboxStorageWarning(),
  } satisfies OutboxSummary);
}

const EMPTY_OUTBOX_JSON = JSON.stringify({
  pendingCount: 0,
  parkedCount: 0,
  runIds: [],
  storageWarning: null,
} satisfies OutboxSummary);

function OutboxDrainerAndBanner({
  client,
  summary,
}: {
  readonly client: MeetingHudApiClient;
  readonly summary: OutboxSummary;
}) {
  const location = useLocation();
  const queryClient = useQueryClient();
  const [syncing, setSyncing] = useState(false);
  const drainingRef = useRef(false);

  const drainAllRuns = useCallback(async (): Promise<void> => {
    if (drainingRef.current) return;
    const pending = listPendingOps();
    if (pending.length === 0) return;
    drainingRef.current = true;
    setSyncing(true);
    try {
      const runIds = Array.from(new Set(pending.map((op) => op.runId)));
      let anyFlushed = false;
      for (const runId of runIds) {
        try {
          const result = await flushPendingOps(client, runId);
          if (result.flushed > 0) {
            anyFlushed = true;
            await queryClient.invalidateQueries({
              queryKey: meetingQueryKeys.run(runId),
            });
          }
        } catch {
          // Keep remaining ops queued for retry.
        }
      }
      if (anyFlushed) {
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.library(),
        });
      }
    } finally {
      drainingRef.current = false;
      setSyncing(false);
    }
  }, [client, queryClient]);

  const onRunHudRoute = /^\/meet\/run\/([^/]+)$/.exec(location.pathname);
  const activeHudRunId = onRunHudRoute?.[1]
    ? decodeURIComponent(onRunHudRoute[1])
    : null;

  useEffect(() => {
    if (summary.pendingCount === 0) return undefined;
    // Avoid duplicating MeetingHudPage's own drain when the only pending run is open right now.
    const hasOtherRuns = summary.runIds.some((id) => id !== activeHudRunId);
    if (!hasOtherRuns && activeHudRunId !== null) return undefined;

    const initialTimer = setTimeout(() => {
      void drainAllRuns();
    }, 0);

    function handleOnline(): void {
      void drainAllRuns();
    }
    window.addEventListener("online", handleOnline);
    const interval = setInterval(() => {
      if (typeof navigator === "undefined" || navigator.onLine) {
        void drainAllRuns();
      }
    }, BACKGROUND_DRAIN_MS);
    return () => {
      clearTimeout(initialTimer);
      window.removeEventListener("online", handleOnline);
      clearInterval(interval);
    };
  }, [activeHudRunId, drainAllRuns, summary.pendingCount, summary.runIds]);

  const otherRunIds = summary.runIds.filter((id) => id !== activeHudRunId);
  const showBanner =
    otherRunIds.length > 0 ||
    (activeHudRunId === null &&
      (summary.pendingCount > 0 ||
        summary.parkedCount > 0 ||
        summary.storageWarning !== null));

  if (!showBanner) return null;

  const firstRunId = otherRunIds[0] ?? summary.runIds[0];
  const parts: string[] = [];
  if (summary.pendingCount > 0) {
    parts.push(`${summary.pendingCount} pending`);
  }
  if (summary.parkedCount > 0) {
    parts.push(`${summary.parkedCount} failed`);
  }

  return (
    <div
      className="meeting-outbox-banner"
      role={summary.parkedCount > 0 || summary.storageWarning ? "alert" : "status"}
    >
      <div className="meeting-outbox-banner__inner">
        <span>
          <strong>Unsent changes</strong>
          {parts.length > 0 ? ` (${parts.join(", ")})` : ""}
          {summary.storageWarning ? ` — ${summary.storageWarning}` : ""}
        </span>
        <div className="meeting-outbox-banner__actions">
          {summary.pendingCount > 0 ? (
            <button
              type="button"
              className="button"
              disabled={syncing}
              onClick={() => {
                void drainAllRuns();
              }}
            >
              {syncing ? "Syncing…" : "Sync now"}
            </button>
          ) : null}
          {firstRunId ? (
            <Link
              className="button button--quiet"
              to={`/meet/run/${encodeURIComponent(firstRunId)}`}
            >
              Open meeting
            </Link>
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
  const summary = JSON.parse(snapshotJson) as OutboxSummary;
  const hasWork =
    summary.pendingCount > 0 ||
    summary.parkedCount > 0 ||
    summary.storageWarning !== null;

  if (!hasWork) return null;

  return (
    <WithMeetingClient client={providedClient}>
      {(client) => <OutboxDrainerAndBanner client={client} summary={summary} />}
    </WithMeetingClient>
  );
}
