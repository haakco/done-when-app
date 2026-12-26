import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Link, useNavigate, useParams } from "react-router";
import {
  useChannel,
  type CustdChannelStatus,
  type UseChannelOptions,
} from "@haakco/custd-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  DEFAULT_SHARED_POLL_MS,
  MeetingHudApiClient,
  meetingQueryKeys,
  noteIdForPath,
  useMeetingRun,
  type AppendEventItemDto,
  type RunSnapshotDto,
} from "../data/meeting-hud-api";
import {
  EMPTY_RUN_OUTBOX,
  dismissParkedOp,
  flushPendingOps,
  followSnapshot,
  getOutboxStorageWarning,
  getRunOutbox,
  listPendingOps,
  notesWithUnsent,
  queueNote,
  queueOp,
  queueRollCall,
  retryParkedOp,
  rollCallWithUnsent,
  subscribeOutboxState,
  subscribeSentElsewhere,
  type FlushResult,
} from "../data/meeting-outbox";
import {
  applyingRollCall,
  buildFinishSummary,
  parseMeetingYaml,
  type FallbackTransition,
  type MeetingTemplate,
  type NoteKind,
  type RollCallData,
  type RunNote,
  type TimingEvent,
  type TimingEventType,
} from "../lib/meeting-hud-core";
import {
  getDesktopBridge,
  type DesktopBridge,
  type DesktopLocalRunSnapshot,
} from "../components/desktop/desktop-bridge";
import { sendAllPending, syncDesktop } from "../components/desktop/desktop-sync";
import { absoluteUrl } from "../lib/links";
import { HudView } from "../components/hud/HudView";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import {
  DONE_ROW_PATH,
  computeSyncStatus,
  createClientId,
  deriveRatingsByPath,
  findSectionAndItem,
  getFirstCheckablePath,
  getPresenterPath,
} from "../components/hud/hud-helpers";
import "../styles/hud.css";

const NOTE_DEBOUNCE_MS = 400;
const BASE_RETRY_MS = 1000;
const MAX_RETRY_MS = 30_000;

function localRunToSnapshotDto(local: DesktopLocalRunSnapshot): RunSnapshotDto {
  return {
    run: {
      id: local.run.id,
      templateId: local.run.templateId,
      templateHash: local.run.templateHash,
      resolvedTemplateYaml: local.run.resolvedTemplateYaml,
      startedAt: local.run.startedAt,
      durationMinutes: local.run.durationMinutes,
      ...(local.run.activePath ? { activePath: local.run.activePath } : {}),
      ...(local.run.completedAt ? { completedAt: local.run.completedAt } : {}),
      changeSeq: local.run.changeSeq,
      ...(local.run.finishSummary ? { finishSummary: local.run.finishSummary } : {}),
      createdAt: local.run.createdAt,
      updatedAt: local.run.updatedAt,
    },
    events: local.events.map((ev) => ({
      id: ev.id,
      runId: ev.runId,
      seq: ev.seq,
      path: ev.path,
      eventType: ev.eventType as TimingEventType,
      timestamp: ev.timestamp,
      createdAt: ev.createdAt,
    })),
    notes: local.notes.map((n) => ({
      id: n.id,
      runId: n.runId,
      ...(n.path ? { path: n.path } : {}),
      kind: n.kind as NoteKind,
      body: n.body,
      revision: n.revision,
      createdAt: n.createdAt,
      updatedAt: n.updatedAt,
    })),
    ...(local.rollCall ? { rollCall: local.rollCall } : {}),
    ratings: local.ratings,
    serverTime: new Date().toISOString(),
  };
}

function HudRunWorkspace({
  runId,
  snapshot,
  client,
  channelStatus,
  desktopBridge,
}: {
  readonly runId: string;
  readonly snapshot: RunSnapshotDto;
  readonly client: MeetingHudApiClient;
  readonly channelStatus: CustdChannelStatus;
  readonly desktopBridge?: DesktopBridge | null | undefined;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [nowMs, setNowMs] = useState(() => client.serverNow().getTime());
  const [isOffline, setIsOffline] = useState(() =>
    typeof navigator !== "undefined" ? !navigator.onLine : false,
  );
  const [isSaving, setIsSaving] = useState(false);
  const outbox = useSyncExternalStore(
    subscribeOutboxState,
    useCallback(() => getRunOutbox(runId), [runId]),
    () => EMPTY_RUN_OUTBOX,
  );
  const finishPending = outbox.pending.some((entry) => entry.op.type === "finish");
  // Another tab may send the queued Finish, which leaves the queue before the finished run is read back.
  const [awaitsSummary, setAwaitsSummary] = useState(finishPending);
  if (finishPending && !awaitsSummary) setAwaitsSummary(true);
  const deletePending = outbox.pending.some((entry) => entry.op.type === "cancel");
  const isDeleting = deletePending;
  const [desktopSyncBusy, setDesktopSyncBusy] = useState(false);
  const [desktopSyncStatus, setDesktopSyncStatus] = useState<string | null>(null);
  const storageWarning = useSyncExternalStore(
    subscribeOutboxState,
    getOutboxStorageWarning,
    () => null,
  );

  const [shareUrl, setShareUrl] = useState<string | null>(null);
  const [shareBusy, setShareBusy] = useState(false);
  const [shareError, setShareError] = useState<string | null>(null);

  const [localEvents, setLocalEvents] = useState<TimingEvent[]>([]);
  const [localRatings, setLocalRatings] = useState<{
    readonly baseSeq: number;
    readonly updates: Record<string, Record<string, number | null>>;
  }>({ baseSeq: -1, updates: {} });
  const [localActiveOverride, setLocalActiveOverride] = useState<{
    readonly path: string;
    readonly eventId?: string | undefined;
    readonly baseSeq: number;
  } | null>(null);

  const [notesFocused, setNotesFocused] = useState(false);
  const [writingPath, setWritingPath] = useState<string | null>(null);

  const noteTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryAttemptsRef = useRef(0);
  const drainPromiseRef = useRef<Promise<unknown> | null>(null);
  const drainAgainRef = useRef(false);
  const mountedRef = useRef(true);

  const parsedTemplate = useMemo<MeetingTemplate | null>(() => {
    const parsed = parseMeetingYaml(snapshot.run.resolvedTemplateYaml);
    return parsed.ok ? parsed.template : null;
  }, [snapshot.run.resolvedTemplateYaml]);

  const rollCall = useMemo<RollCallData>(() => {
    const known = rollCallWithUnsent(runId, snapshot.rollCall, outbox);
    if (known) return known;
    const original = parsedTemplate?.participants ?? [];
    return { original, present: original, additional: [] };
  }, [outbox, parsedTemplate, runId, snapshot.rollCall]);

  const template = useMemo<MeetingTemplate | null>(() => {
    if (!parsedTemplate) return null;
    return applyingRollCall(parsedTemplate, rollCall, runId);
  }, [parsedTemplate, rollCall, runId]);

  const serverActivePath = useMemo(() => {
    const presenterPath = getPresenterPath(snapshot.run.activePath, snapshot.events);
    return presenterPath ?? (template ? getFirstCheckablePath(template) : null);
  }, [snapshot.events, snapshot.run.activePath, template]);

  // F96: Preserve user's selected/active item while their own selection/advance event is still sending
  // so incoming updates from another device never make typed text jump to another item.
  const meetingPath = useMemo(() => {
    if (!localActiveOverride) return serverActivePath;
    if (localActiveOverride.path === DONE_ROW_PATH) {
      return localActiveOverride.path;
    }
    const targetEventId = localActiveOverride.eventId;
    if (targetEventId) {
      const stillPending = outbox.pending.some(
        (entry) =>
          entry.op.type === "events" &&
          entry.op.events.some((ev) => ev.id === targetEventId),
      );
      if (stillPending) {
        return localActiveOverride.path;
      }
      const inServerSnapshot = snapshot.events.some(
        (ev) => ev.id === targetEventId,
      );
      if (!inServerSnapshot) {
        return localActiveOverride.path;
      }
    }
    if (snapshot.run.changeSeq <= localActiveOverride.baseSeq) {
      return localActiveOverride.path;
    }
    return serverActivePath;
  }, [localActiveOverride, outbox, serverActivePath, snapshot.events, snapshot.run.changeSeq]);

  // Another device's move never takes the note box away while someone is writing in it.
  const holdsNotes =
    writingPath !== null &&
    template !== null &&
    findSectionAndItem(template, writingPath) !== null &&
    (notesFocused ||
      outbox.pending.some(({ op }) => op.type === "note" && op.path === writingPath));
  const activePath = holdsNotes ? writingPath : meetingPath;

  const clearRetryTimer = useCallback((): void => {
    if (retryTimerRef.current !== null) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const drainQueueRef = useRef<() => Promise<void>>(() => Promise.resolve());

  const scheduleBoundedRetry = useCallback((): void => {
    if (!mountedRef.current || retryTimerRef.current !== null) return;
    const delay = Math.min(
      BASE_RETRY_MS * 2 ** retryAttemptsRef.current,
      MAX_RETRY_MS,
    );
    retryAttemptsRef.current = Math.min(retryAttemptsRef.current + 1, 10);
    retryTimerRef.current = setTimeout(() => {
      retryTimerRef.current = null;
      void drainQueueRef.current();
    }, delay);
  }, []);

  const drainQueue = useCallback(async (): Promise<void> => {
    if (drainPromiseRef.current) {
      drainAgainRef.current = true;
      await drainPromiseRef.current;
      return;
    }

    const total = { flushed: 0, finished: false, cancelled: false };
    const sendQueue = async (): Promise<void> => {
      clearRetryTimer();
      if (listPendingOps(runId).length === 0) return;
      if (mountedRef.current) setIsSaving(true);
      try {
        let result: FlushResult;
        const shouldSendAgain = (): boolean => drainAgainRef.current;
        do {
          drainAgainRef.current = false;
          result = await flushPendingOps(client, runId);
          total.flushed += result.flushed;
          total.finished ||= result.finished;
          total.cancelled ||= result.cancelled;
        } while (shouldSendAgain() && !result.stoppedBy);
        if (total.flushed > 0) retryAttemptsRef.current = 0;
        if (mountedRef.current) setIsOffline(result.stoppedBy?.isNetwork ?? false);
      } finally {
        if (mountedRef.current) setIsSaving(false);
        if (listPendingOps(runId).length > 0) scheduleBoundedRetry();
      }
    };

    drainPromiseRef.current = sendQueue().finally(() => {
      drainPromiseRef.current = null;
    });
    await drainPromiseRef.current;

    // Reading back can wait for the network, so it never holds up the next send.
    if (total.cancelled) {
      queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
    } else if (total.flushed > 0) {
      await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(runId) });
    }
    if (total.cancelled || total.finished) {
      await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
      if (mountedRef.current) {
        await navigate(total.cancelled ? "/meet" : `/meet/summary/${encodeURIComponent(runId)}`);
      }
    }
  }, [clearRetryTimer, client, navigate, queryClient, runId, scheduleBoundedRetry]);

  useEffect(() => {
    drainQueueRef.current = drainQueue;
  }, [drainQueue]);

  useEffect(() => {
    followSnapshot(runId, snapshot);
  }, [runId, snapshot]);

  useEffect(
    () =>
      subscribeSentElsewhere(runId, () => {
        void queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(runId) });
      }),
    [queryClient, runId],
  );
  useEffect(() => {
    mountedRef.current = true;
    void drainQueueRef.current();
    const sendBeforeLeaving = (): void => {
      void drainQueueRef.current();
    };
    window.addEventListener("pagehide", sendBeforeLeaving);
    return () => {
      mountedRef.current = false;
      window.removeEventListener("pagehide", sendBeforeLeaving);
      clearRetryTimer();
      if (noteTimerRef.current !== null) clearTimeout(noteTimerRef.current);
      void drainQueueRef.current();
    };
  }, [clearRetryTimer, runId]);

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
      retryAttemptsRef.current = 0;
      void drainQueue();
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
  }, [drainQueue]);

  const events = useMemo<TimingEvent[]>(() => {
    const seen = new Set<string>();
    const merged: TimingEvent[] = [];
    for (const ev of snapshot.events) {
      if (seen.has(ev.id)) continue;
      seen.add(ev.id);
      merged.push(ev);
    }
    for (const ev of localEvents) {
      if (seen.has(ev.id)) continue;
      seen.add(ev.id);
      merged.push(ev);
    }
    return merged;
  }, [localEvents, snapshot.events]);

  const notes = useMemo<RunNote[]>(
    () => notesWithUnsent(runId, snapshot.notes, outbox),
    [outbox, runId, snapshot.notes],
  );

  const ratings = useMemo(() => {
    const merged = deriveRatingsByPath(snapshot.ratings);
    const hasPendingRatings = outbox.pending.some(
      (entry) => entry.op.type === "ratings",
    );
    if (!hasPendingRatings && snapshot.run.changeSeq > localRatings.baseSeq) {
      return merged;
    }
    for (const [path, bucket] of Object.entries(localRatings.updates)) {
      const existing = merged[path] ?? {};
      const nextBucket: Record<string, number> = {};
      for (const [participant, score] of Object.entries(existing)) {
        if (bucket[participant] !== null) {
          nextBucket[participant] = score;
        }
      }
      for (const [participant, score] of Object.entries(bucket)) {
        if (score !== null) {
          nextBucket[participant] = score;
        }
      }
      merged[path] = nextBucket;
    }
    return merged;
  }, [localRatings, outbox, snapshot.ratings, snapshot.run.changeSeq]);

  const sendEvents = useCallback(
    (items: readonly AppendEventItemDto[]): void => {
      if (items.length === 0) return;
      const optimistic: TimingEvent[] = items.map((item) => ({
        id: item.id,
        runId,
        path: item.path,
        eventType: item.eventType,
        timestamp: item.timestamp,
      }));
      setLocalEvents((prev) => [...prev, ...optimistic]);
      queueOp(runId, { type: "events", events: items }, client.ownerKey);
      void drainQueue();
    },
    [client.ownerKey, drainQueue, runId],
  );

  // F98: Auto-open summary if the run becomes completed while Finish was waiting to send.
  useEffect(() => {
    if (awaitsSummary && snapshot.run.completedAt) {
      void navigate(`/meet/summary/${encodeURIComponent(runId)}`);
    }
  }, [awaitsSummary, navigate, runId, snapshot.run.completedAt]);

  const isLocked = Boolean(snapshot.run.completedAt) || finishPending || deletePending;

  const handleActivePathChange = useCallback(
    (nextPath: string, prevPath: string | null): void => {
      if (isLocked) return;
      setWritingPath(notesFocused ? nextPath : null);
      if (nextPath === DONE_ROW_PATH) {
        setLocalActiveOverride({
          path: nextPath,
          baseSeq: snapshot.run.changeSeq,
        });
        return;
      }
      if (prevPath === DONE_ROW_PATH && nextPath === serverActivePath) {
        setLocalActiveOverride(null);
        return;
      }
      const ts = client.serverNow().toISOString();
      const batch: AppendEventItemDto[] = [];
      if (prevPath && prevPath !== DONE_ROW_PATH && prevPath !== nextPath) {
        batch.push({
          id: createClientId(),
          path: prevPath,
          eventType: "deactivated",
          timestamp: ts,
        });
      }
      const activatedEventId = createClientId();
      batch.push({
        id: activatedEventId,
        path: nextPath,
        eventType: "activated",
        timestamp: ts,
      });
      setLocalActiveOverride({
        path: nextPath,
        eventId: activatedEventId,
        baseSeq: snapshot.run.changeSeq,
      });
      sendEvents(batch);
    },
    [client, isLocked, notesFocused, sendEvents, serverActivePath, snapshot.run.changeSeq],
  );

  const handleToggleComplete = useCallback(
    (path: string, nextCompleted: boolean): void => {
      if (isLocked) return;
      const ts = client.serverNow().toISOString();
      sendEvents([
        {
          id: createClientId(),
          path,
          eventType: nextCompleted ? "completed" : "uncompleted",
          timestamp: ts,
        },
      ]);
    },
    [client, isLocked, sendEvents],
  );

  const handleNotesFocusChange = useCallback(
    (focused: boolean): void => {
      setNotesFocused(focused);
      if (focused) setWritingPath(activePath);
    },
    [activePath],
  );

  const handleFollowMeeting = useCallback((): void => {
    setWritingPath(meetingPath);
  }, [meetingPath]);

  const handleNoteChange = useCallback(
    (path: string, body: string): void => {
      if (isLocked) return;
      const shown = notes.find((note) => note.kind === "item" && note.path === path);
      const noteId = shown?.id ?? noteIdForPath(path);
      setWritingPath(path);
      queueNote({
        runId,
        noteId,
        path,
        kind: "item",
        shown: shown?.body ?? "",
        body,
        fetched: snapshot.notes.find((note) => note.id === noteId),
        owner: client.ownerKey,
      });
      if (noteTimerRef.current !== null) clearTimeout(noteTimerRef.current);
      noteTimerRef.current = setTimeout(() => {
        noteTimerRef.current = null;
        void drainQueue();
      }, NOTE_DEBOUNCE_MS);
    },
    [client.ownerKey, drainQueue, isLocked, notes, runId, snapshot.notes],
  );

  const handleAddSpinOff = useCallback(
    (path: string | null, body: string): void => {
      if (isLocked) return;
      queueNote({
        runId,
        noteId: createClientId(),
        path,
        kind: "spin-off",
        shown: "",
        body,
        owner: client.ownerKey,
      });
      void drainQueue();
    },
    [client.ownerKey, drainQueue, isLocked, runId],
  );

  const handleRollCallChange = useCallback(
    (next: RollCallData, fallback: FallbackTransition | null): void => {
      if (isLocked) return;
      queueRollCall(runId, rollCall, next, snapshot.rollCall, client.ownerKey);

      if (fallback) {
        const ts = client.serverNow().toISOString();
        const activatedEventId = createClientId();
        setLocalActiveOverride({
          path: fallback.activatedPath,
          eventId: activatedEventId,
          baseSeq: snapshot.run.changeSeq,
        });
        sendEvents([
          {
            id: createClientId(),
            path: fallback.deactivatedPath,
            eventType: "deactivated",
            timestamp: ts,
          },
          {
            id: activatedEventId,
            path: fallback.activatedPath,
            eventType: "activated",
            timestamp: ts,
          },
        ]);
      } else {
        void drainQueue();
      }
    },
    [client, drainQueue, isLocked, rollCall, runId, sendEvents, snapshot.rollCall, snapshot.run.changeSeq],
  );

  const handleRatingChange = useCallback(
    (path: string, participant: string, score: number | null): void => {
      if (isLocked) return;
      setLocalRatings((prev) => ({
        baseSeq: snapshot.run.changeSeq,
        updates: {
          ...prev.updates,
          [path]: {
            ...(prev.updates[path] ?? {}),
            [participant]: score,
          },
        },
      }));
      queueOp(runId, { type: "ratings", ratings: [{ path, participant, score }] }, client.ownerKey);
      void drainQueue();
    },
    [client.ownerKey, drainQueue, isLocked, runId, snapshot.run.changeSeq],
  );

  const handleFinish = useCallback((): void => {
    if (!template || isLocked) return;
    const completedAt = client.serverNow();
    // Queued behind everything unsent, so the meeting never finishes without its last changes.
    queueOp(
      runId,
      {
        type: "finish",
        payload: {
          completedAt: completedAt.toISOString(),
          summary: buildFinishSummary(
            template,
            events,
            Date.parse(snapshot.run.startedAt),
            completedAt.getTime(),
          ),
        },
      },
      client.ownerKey,
    );
    void drainQueue();
  }, [client, drainQueue, events, isLocked, runId, snapshot.run.startedAt, template]);

  const handleConfirmCancel = useCallback((): void => {
    if (deletePending) return;
    queueOp(runId, { type: "cancel" }, client.ownerKey);
    void drainQueue();
  }, [client.ownerKey, deletePending, drainQueue, runId]);

  const handleRetryParked = useCallback(
    (opId: string): void => {
      retryParkedOp(opId);
      void drainQueue();
    },
    [drainQueue],
  );

  const handleShare = useCallback((): void => {
    if (shareBusy) return;
    setShareError(null);
    setShareBusy(true);
    void client
      .createShareLink(runId)
      .then((res) => {
        const url = absoluteUrl(`/meet/share/${encodeURIComponent(res.shareToken)}`);
        setShareUrl(url);
        const clipboard =
          typeof navigator !== "undefined"
            ? (navigator.clipboard as Clipboard | undefined)
            : undefined;
        if (clipboard) {
          void clipboard.writeText(url).catch(() => undefined);
        }
      })
      .catch((err: unknown) => {
        setShareError(
          err instanceof Error ? err.message : "Could not create share link.",
        );
      })
      .finally(() => {
        setShareBusy(false);
      });
  }, [client, runId, shareBusy]);

  const handleRotateShareLink = useCallback((): void => {
    if (shareBusy) return;
    setShareError(null);
    setShareBusy(true);
    void client
      .rotateShareLink(runId)
      .then((res) => {
        const url = absoluteUrl(`/meet/share/${encodeURIComponent(res.shareToken)}`);
        setShareUrl(url);
        const clipboard =
          typeof navigator !== "undefined"
            ? (navigator.clipboard as Clipboard | undefined)
            : undefined;
        if (clipboard) {
          void clipboard.writeText(url).catch(() => undefined);
        }
      })
      .catch((err: unknown) => {
        setShareError(
          err instanceof Error ? err.message : "Could not replace share link.",
        );
      })
      .finally(() => {
        setShareBusy(false);
      });
  }, [client, runId, shareBusy]);

  const handleDesktopSyncNow = useCallback((): void => {
    if (!desktopBridge?.syncLocalNow || desktopSyncBusy) return;
    setDesktopSyncBusy(true);
    setDesktopSyncStatus(null);
    if (noteTimerRef.current !== null) {
      clearTimeout(noteTimerRef.current);
      noteTimerRef.current = null;
    }
    void syncDesktop(
      desktopBridge,
      async () => {
        await drainQueue();
        await sendAllPending(client);
      },
      runId,
    )
      .then((result) => {
        if (!mountedRef.current) return;
        setDesktopSyncStatus(result.message);
        void queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.run(runId),
        });
      })
      .catch((err: unknown) => {
        if (!mountedRef.current) return;
        setDesktopSyncStatus(
          err instanceof Error ? err.message : "Could not sync.",
        );
      })
      .finally(() => {
        if (mountedRef.current) setDesktopSyncBusy(false);
      });
  }, [
    client,
    desktopBridge,
    desktopSyncBusy,
    drainQueue,
    queryClient,
    runId,
  ]);

  if (!template) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">Unable to parse meeting template</h1>
            <p className="hud-state-text">
              The saved YAML for this meeting run could not be read.
            </p>
            <div className="hud-state-actions">
              <Link to="/meet" className="hud-chip hud-chip--select">
                Back to meetings
              </Link>
            </div>
          </div>
        </div>
      </div>
    );
  }

  const effectiveFinishPending = finishPending && !snapshot.run.completedAt;
  const syncStatus = computeSyncStatus({
    readOnly: isLocked,
    isCompleted: Boolean(snapshot.run.completedAt),
    finishPending: effectiveFinishPending,
    deletePending,
    isOffline,
    isSaving,
    pendingCount: outbox.pending.length,
    parkedCount: outbox.parked.length,
    channelStatus,
  });

  return (
    <HudView
      runId={runId}
      template={template}
      startedAt={snapshot.run.startedAt}
      durationMinutes={snapshot.run.durationMinutes}
      nowMs={nowMs}
      completedAt={snapshot.run.completedAt}
      events={events}
      notes={notes}
      rollCall={rollCall}
      ratings={ratings}
      readOnly={Boolean(snapshot.run.completedAt)}
      finishPending={effectiveFinishPending}
      deletePending={deletePending}
      isDeleting={isDeleting}
      syncStatus={syncStatus}
      storageWarning={storageWarning}
      activePath={activePath}
      onActivePathChange={handleActivePathChange}
      meetingPath={meetingPath}
      onFollowMeeting={handleFollowMeeting}
      onNotesFocusChange={handleNotesFocusChange}
      onToggleComplete={handleToggleComplete}
      onNoteChange={handleNoteChange}
      onAddSpinOff={handleAddSpinOff}
      onRollCallChange={handleRollCallChange}
      onRatingChange={handleRatingChange}
      onFinish={handleFinish}
      onConfirmCancel={handleConfirmCancel}
      parkedOps={outbox.parked}
      unsentCount={outbox.pending.length}
      onRetryParked={handleRetryParked}
      onDismissParked={dismissParkedOp}
      shareUrl={shareUrl}
      shareBusy={shareBusy}
      shareError={shareError}
      onShare={handleShare}
      onRotateShareLink={handleRotateShareLink}
      desktopBridge={desktopBridge}
      onDesktopSyncNow={desktopBridge?.syncLocalNow ? handleDesktopSyncNow : undefined}
      desktopSyncBusy={desktopSyncBusy}
      desktopSyncStatus={desktopSyncStatus}
    />
  );
}

export interface MeetingHudPageProps {
  readonly watchChannel?: UseChannelOptions<RunSnapshotDto>["watchChannel"];
  readonly client?: MeetingHudApiClient;
  readonly desktopBridge?: DesktopBridge | null;
}

function MeetingHudPageContent({
  client,
  watchChannel,
  desktopBridge: providedDesktopBridge,
}: {
  readonly client: MeetingHudApiClient;
  readonly watchChannel?: UseChannelOptions<RunSnapshotDto>["watchChannel"];
  readonly desktopBridge?: DesktopBridge | null | undefined;
}) {
  const { runId } = useParams<{ runId: string }>();
  const queryClient = useQueryClient();
  const desktopBridge = useMemo<DesktopBridge | null>(() => {
    if (providedDesktopBridge !== undefined) return providedDesktopBridge;
    return getDesktopBridge();
  }, [providedDesktopBridge]);
  const [localSnapshot, setLocalSnapshot] = useState<RunSnapshotDto | null>(null);
  const query = useMeetingRun(client, runId);

  // F90: Fall back to local desktop SQLite run when offline/unavailable in Tauri desktop app.
  useEffect(() => {
    if (!desktopBridge?.getLocalRun || !runId || !query.isError) return undefined;
    let active = true;
    void desktopBridge
      .getLocalRun(runId)
      .then((local) => {
        if (!active || !local) return;
        setLocalSnapshot(localRunToSnapshotDto(local));
      })
      .catch(() => undefined);
    return () => {
      active = false;
    };
  }, [desktopBridge, query.isError, runId]);

  const effectiveSnapshot = query.data ?? localSnapshot;
  const isFinished = Boolean(effectiveSnapshot?.run.completedAt);
  const channelName =
    runId && effectiveSnapshot && !isFinished ? `run.${runId}` : null;

  const channel = useChannel<RunSnapshotDto>(channelName, {
    load: async () => {
      const snapshot = await client.getRun(runId ?? "");
      queryClient.setQueryData(meetingQueryKeys.run(runId ?? ""), snapshot);
      return snapshot;
    },
    getGrant: async () => {
      const grant = await client.createRunRealtimeGrant(runId ?? "");
      return { token: grant.token, expiresAt: grant.expiresAt };
    },
    pollIntervalMs: DEFAULT_SHARED_POLL_MS,
    ...(watchChannel ? { watchChannel } : {}),
  });

  if (!runId) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">Meeting run not found</h1>
            <p className="hud-state-text">No meeting run ID was provided.</p>
            <div className="hud-state-actions">
              <Link to="/meet" className="hud-chip hud-chip--select">
                Back to meetings
              </Link>
            </div>
          </div>
        </div>
      </div>
    );
  }

  if (query.isPaused && !effectiveSnapshot) {
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="status">
            <h1 className="hud-state-heading">You’re offline</h1>
            <p className="hud-state-text">This meeting opens as soon as you’re back online.</p>
            <div className="hud-state-actions">
              <Link to="/meet" className="hud-chip hud-chip--quiet">
                Back to meetings
              </Link>
            </div>
          </div>
        </div>
      </div>
    );
  }

  if (query.isPending && !effectiveSnapshot) {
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

  if (query.isError && !effectiveSnapshot) {
    const isNotFound = query.error.isNotFound;
    return (
      <div className="hud-root">
        <div className="hud-state-wrap">
          <div className="hud-state-panel" role="alert">
            <h1 className="hud-state-heading">
              {isNotFound ? "Meeting run not found" : "Unable to load meeting"}
            </h1>
            <p className="hud-state-text">✗ {query.error.message}</p>
            <div className="hud-state-actions">
              {!isNotFound ? (
                <button
                  type="button"
                  className="hud-chip hud-chip--select"
                  onClick={() => {
                    void query.refetch();
                  }}
                >
                  Retry
                </button>
              ) : null}
              <Link to="/meet" className="hud-chip hud-chip--quiet">
                Back to meetings
              </Link>
            </div>
          </div>
        </div>
      </div>
    );
  }

  if (!effectiveSnapshot) return null;

  return (
    <HudRunWorkspace
      key={effectiveSnapshot.run.id}
      runId={runId}
      snapshot={effectiveSnapshot}
      client={client}
      channelStatus={channel.status}
      desktopBridge={desktopBridge}
    />
  );
}

export function MeetingHudPage({
  watchChannel,
  client: providedClient,
  desktopBridge,
}: MeetingHudPageProps = {}) {
  return (
    <WithMeetingClient client={providedClient}>
      {(client) => (
        <MeetingHudPageContent
          client={client}
          watchChannel={watchChannel}
          desktopBridge={desktopBridge}
        />
      )}
    </WithMeetingClient>
  );
}

export default MeetingHudPage;
