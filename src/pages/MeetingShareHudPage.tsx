import { useEffect, useMemo, useState } from "react";
import { useParams } from "react-router";
import { useChannel, type UseChannelOptions } from "@haakco/custd-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  DEFAULT_SHARED_POLL_MS,
  MeetingApiError,
  MeetingHudApiClient,
  createBrowserMeetingClient,
  meetingQueryKeys,
  useSharedMeetingRun,
  type RunSnapshotDto,
} from "../data/meeting-hud-api";
import { exportFileName } from "../lib/exports";
import {
  applyingRollCall,
  parseMeetingYaml,
  renderMarkdown,
  type RollCallData,
  type RunNote,
} from "../lib/meeting-hud-core";
import { saveFile } from "../lib/xlsx";
import { HudView } from "../components/hud/HudView";
import {
  computeSyncStatus,
  deriveRatingsByPath,
  getFirstCheckablePath,
  getPresenterPath,
} from "../components/hud/hud-helpers";
import { useHydrated } from "../lib/use-hydrated";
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
  const isFinished = Boolean(query.data?.run.completedAt);
  // The link worked before and is refused now: it was replaced, or the meeting was deleted.
  const [linkGone, setLinkGone] = useState(false);
  const isLinkGone = linkGone || Boolean(query.error?.isNotFound);
  const channelName =
    token && query.data && !isFinished && !isLinkGone ? `run.${query.data.run.id}` : null;
  const channel = useChannel<RunSnapshotDto>(channelName, {
    load: async () => {
      const snapshot = await client.getSharedRun(token ?? "").catch((err: unknown) => {
        if (err instanceof MeetingApiError && err.isNotFound) setLinkGone(true);
        throw err;
      });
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
  const hydrated = useHydrated();
  const [nowMs, setNowMs] = useState(() => client.serverNow().getTime());
  const [isOffline, setIsOffline] = useState(() =>
    typeof navigator !== "undefined" ? !navigator.onLine : false,
  );
  const [showSummary, setShowSummary] = useState(false);
  const [saveStatus, setSaveStatus] = useState<string | null>(null);
  // A viewer can look at another item until the presenter moves on.
  const [picked, setPicked] = useState<{ path: string; presenterPath: string | null } | null>(null);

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

  const finishedMarkdown = useMemo(() => {
    const completedAt = query.data?.run.completedAt;
    if (!query.data || !template || !completedAt) return null;
    const snap = query.data;
    const notes: readonly RunNote[] = snap.notes.map((n) => ({
      id: n.id,
      runId: n.runId,
      path: n.path ?? null,
      kind: n.kind,
      body: n.body,
      revision: n.revision,
      createdAt: n.createdAt,
      updatedAt: n.updatedAt,
    }));
    return renderMarkdown({
      run: {
        id: snap.run.id,
        templateId: snap.run.templateId,
        templateHash: snap.run.templateHash,
        startedAt: snap.run.startedAt,
        durationMinutes: snap.run.durationMinutes,
        completedAt,
      },
      template,
      events: snap.events,
      notes,
      ratings: deriveRatingsByPath(snap.ratings),
      finishedAt: completedAt,
    });
  }, [query.data, template]);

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

  if (isLinkGone) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">This link no longer works</h1>
            <p className="hud-state-text">
              It was replaced or the meeting was removed. Ask the person who shared it for a new link.
            </p>
          </div>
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
  const presenterPath =
    getPresenterPath(snapshot.run.activePath, snapshot.events) ?? getFirstCheckablePath(template);
  const activePath = picked?.presenterPath === presenterPath ? picked.path : presenterPath;
  const syncStatus = computeSyncStatus({
    readOnly: true,
    isShareView: true,
    isCompleted: Boolean(snapshot.run.completedAt),
    isOffline,
    isStale: query.isRefetchError,
    pendingCount: 0,
    channelStatus: channel.status,
  });

  function handleDownloadSummary(): void {
    if (!finishedMarkdown || !template) return;
    const finishedDate = new Date(snapshot.run.completedAt ?? snapshot.serverTime);
    const fileName = exportFileName(template.title, finishedDate, "csv").replace(/\.csv$/, ".md");
    saveFile(new Blob([finishedMarkdown], { type: "text/markdown;charset=utf-8" }), fileName).then(
      setSaveStatus,
      (err: unknown) => {
        setSaveStatus(err instanceof Error ? err.message : "Could not save the summary.");
      },
    );
  }

  return (
    <>
      {snapshot.run.completedAt ? (
        <div className="hud-finished-banner" role="status">
          <div className="hud-finished-banner-inner">
            <span className="hud-finished-label">
              ✓ Meeting finished{saveStatus ? ` — ${saveStatus}` : ""}
            </span>
            <div className="hud-finished-actions">
              <a
                href="#shared-meeting-summary"
                className="hud-chip hud-chip--select"
                onClick={(event) => {
                  event.preventDefault();
                  setShowSummary((prev) => !prev);
                }}
              >
                {showSummary ? "Hide summary" : "View summary"}
              </a>
              <button
                type="button"
                className="hud-chip"
                onClick={handleDownloadSummary}
              >
                Download summary (.md)
              </button>
            </div>
          </div>
          {showSummary && finishedMarkdown ? (
            <section
              id="shared-meeting-summary"
              className="hud-finished-summary"
              aria-label="Meeting summary"
            >
              <pre className="hud-finished-markdown">{finishedMarkdown}</pre>
            </section>
          ) : null}
        </div>
      ) : null}
      <HudView
        runId={snapshot.run.id}
        template={template}
        startedAt={snapshot.run.startedAt}
        durationMinutes={snapshot.run.durationMinutes}
        nowMs={hydrated ? nowMs : Date.parse(snapshot.serverTime)}
        completedAt={snapshot.run.completedAt}
        events={snapshot.events}
        activePath={activePath}
        onActivePathChange={(path) => {
          setPicked({ path, presenterPath });
        }}
        notes={notes}
        rollCall={rollCall}
        ratings={ratings}
        readOnly
        isShareView
        syncStatus={syncStatus}
      />
    </>
  );
}

export default MeetingShareHudPage;
