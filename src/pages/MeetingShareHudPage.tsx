import { useEffect, useMemo, useState } from "react";
import { useParams } from "react-router";
import { useChannel, type UseChannelOptions } from "@haakco/custd-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  DEFAULT_SHARED_POLL_MS,
  MeetingHudApiClient,
  createBrowserMeetingClient,
  meetingQueryKeys,
  useSharedMeetingRun,
  type RunSnapshotDto,
} from "../data/meeting-hud-api";
import {
  applyingRollCall,
  parseMeetingYaml,
  type RollCallData,
  type RunNote,
} from "../lib/meeting-hud-core";
import { HudView } from "../components/hud/HudView";
import {
  computeSyncStatus,
  deriveRatingsByPath,
} from "../components/hud/hud-helpers";
import "../styles/hud.css";

export interface MeetingShareHudPageProps {
  readonly watchChannel?: UseChannelOptions<RunSnapshotDto>["watchChannel"];
  readonly client?: MeetingHudApiClient;
}

export function MeetingShareHudPage({
  watchChannel,
  client: providedClient,
}: MeetingShareHudPageProps = {}) {
  const { token } = useParams<{ token: string }>();
  const queryClient = useQueryClient();
  const client = useMemo(
    () => providedClient ?? createBrowserMeetingClient(),
    [providedClient],
  );
  const query = useSharedMeetingRun(client, token, undefined, false);
  const channelName = token && query.data ? `run.${query.data.run.id}` : null;
  const channel = useChannel<RunSnapshotDto>(channelName, {
    load: async () => {
      const snapshot = await client.getSharedRun(token ?? "");
      queryClient.setQueryData(meetingQueryKeys.sharedRun(token ?? ""), snapshot);
      return snapshot;
    },
    getGrant: async () => {
      const grant = await client.createSharedRunRealtimeGrant(token ?? "");
      return { token: grant.token, expiresAt: grant.expiresAt };
    },
    pollIntervalMs: DEFAULT_SHARED_POLL_MS,
    ...(watchChannel ? { watchChannel } : {}),
  });
  const [nowMs, setNowMs] = useState(() => client.serverNow().getTime());
  const [isOffline, setIsOffline] = useState(() =>
    typeof navigator !== "undefined" ? !navigator.onLine : false,
  );

  useEffect(() => {
    const interval = setInterval(() => {
      setNowMs(client.serverNow().getTime());
    }, 1000);
    return () => {
      clearInterval(interval);
    };
  }, [client]);

  useEffect(() => {
    function handleOnline(): void {
      setIsOffline(false);
    }
    function handleOffline(): void {
      setIsOffline(true);
    }
    window.addEventListener("online", handleOnline);
    window.addEventListener("offline", handleOffline);
    return () => {
      window.removeEventListener("online", handleOnline);
      window.removeEventListener("offline", handleOffline);
    };
  }, []);

  const template = useMemo(() => {
    if (!query.data) return null;
    const parsed = parseMeetingYaml(query.data.run.resolvedTemplateYaml);
    if (!parsed.ok) return null;
    const rollCall: RollCallData | null = query.data.rollCall
      ? query.data.rollCall.data
      : null;
    return applyingRollCall(parsed.template, rollCall, query.data.run.id);
  }, [query.data]);

  if (!token) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">Share link invalid</h1>
            <p className="hud-state-text">No share token was provided.</p>
          </div>
        </div>
      </div>
    );
  }

  if (query.isPending) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <p className="hud-state-loading" role="status">
            Initialising…
          </p>
        </div>
      </div>
    );
  }

  if (!query.data || !template) {
    const message = query.error
      ? query.error.message
      : "This shared meeting run could not be loaded.";
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">Shared meeting unavailable</h1>
            <p className="hud-state-text">✗ {message}</p>
            <div className="hud-state-actions">
              <button
                type="button"
                className="hud-chip hud-chip--select"
                onClick={() => {
                  void query.refetch();
                }}
              >
                Retry
              </button>
            </div>
          </div>
        </div>
      </div>
    );
  }

  const snapshot = query.data;
  const rollCall: RollCallData = snapshot.rollCall
    ? snapshot.rollCall.data
    : {
        original: template.participants ?? [],
        present: template.participants ?? [],
        additional: [],
      };
  const notes: RunNote[] = snapshot.notes.map((n) => ({
    id: n.id,
    runId: n.runId,
    path: n.path ?? null,
    kind: n.kind,
    body: n.body,
    revision: n.revision,
    createdAt: n.createdAt,
    updatedAt: n.updatedAt,
  }));
  const ratings = deriveRatingsByPath(snapshot.ratings);
  const syncStatus = computeSyncStatus({
    readOnly: true,
    isShareView: true,
    isOffline,
    isStale: query.isRefetchError,
    pendingCount: 0,
    channelStatus: channel.status,
  });

  return (
    <HudView
      runId={snapshot.run.id}
      template={template}
      startedAt={snapshot.run.startedAt}
      durationMinutes={snapshot.run.durationMinutes}
      nowMs={nowMs}
      completedAt={snapshot.run.completedAt}
      events={snapshot.events}
      notes={notes}
      rollCall={rollCall}
      ratings={ratings}
      readOnly
      isShareView
      syncStatus={syncStatus}
    />
  );
}

export default MeetingShareHudPage;
