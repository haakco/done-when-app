import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import {
  useChannel,
  type CustdChannelStatus,
  type UseChannelOptions,
} from "@haakco/custd-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  DEFAULT_SHARED_POLL_MS,
  MeetingApiError,
  MeetingHudApiClient,
  clearNoteDraft,
  dismissParkedOp,
  enqueueOrReplaceNoteOp,
  enqueuePendingOp,
  flushPendingOps,
  listParkedOps,
  listPendingOps,
  loadNoteDrafts,
  meetingQueryKeys,
  mergeConflictingNoteBodies,
  parkPendingOp,
  retryParkedOp,
  saveNoteDraft,
  useMeetingRun,
  type AppendEventItemDto,
  type ParkedOp,
  type PendingOp,
  type PendingOpPayload,
  type RunSnapshotDto,
  type UpsertNoteRequestDto,
} from "../data/meeting-hud-api";
import {
  applyingRollCall,
  buildFinishSummary,
  getLastActivated,
  parseMeetingYaml,
  type FallbackTransition,
  type MeetingTemplate,
  type RollCallData,
  type RunNote,
  type TimingEvent,
} from "../lib/meeting-hud-core";
import type { DesktopBridge } from "../components/desktop/desktop-bridge";
import { HudView } from "../components/hud/HudView";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import {
  DONE_ROW_PATH,
  computeSyncStatus,
  createClientId,
  deriveRatingsByPath,
  getFirstCheckablePath,
} from "../components/hud/hud-helpers";
import "../styles/hud.css";

const NOTE_DEBOUNCE_MS = 400;
const BASE_RETRY_MS = 1000;
const MAX_RETRY_MS = 30_000;

interface PendingDebouncedNote {
  readonly noteId: string;
  readonly path: string;
  readonly body: string;
  readonly revision: number;
  readonly baseRevision: number;
  readonly updatedAt: string;
}

function noteIdentityKey(note: {
  readonly id: string;
  readonly path: string | null;
  readonly kind: string;
}): string {
  return note.kind === "item" && note.path ? `item:${note.path}` : `id:${note.id}`;
}

function mergeNotesWithDrafts(
  runId: string,
  serverNotes: readonly RunNote[],
  localNotes: readonly RunNote[],
  unsentNoteIds: ReadonlySet<string>,
): RunNote[] {
  const byKey = new Map<string, RunNote>();

  for (const n of serverNotes) {
    byKey.set(noteIdentityKey(n), n);
  }

  for (const draft of loadNoteDrafts(runId)) {
    const key = noteIdentityKey({
      id: draft.noteId,
      path: draft.path,
      kind: draft.kind,
    });
    const serverNote = byKey.get(key);
    const serverRev = serverNote?.revision ?? 0;
    const isAcknowledged =
      serverNote !== undefined &&
      !unsentNoteIds.has(draft.noteId) &&
      (serverNote.body === draft.body || serverRev >= draft.revision);
    if (isAcknowledged) continue;

    const draftBase = draft.baseRevision ?? Math.max(0, draft.revision - 1);
    const body =
      serverNote && serverRev > draftBase && serverNote.body !== draft.body
        ? mergeConflictingNoteBodies(serverNote.body, draft.body)
        : draft.body;

    byKey.set(key, {
      id: serverNote?.id ?? draft.noteId,
      runId: draft.runId,
      path: draft.path,
      kind: draft.kind,
      body,
      revision: Math.max(draft.revision, serverRev),
      updatedAt: draft.updatedAt,
    });
  }

  for (const n of localNotes) {
    const key = noteIdentityKey(n);
    const serverNote = byKey.get(key);
    const serverRev = serverNote?.revision ?? 0;
    const localRev = n.revision ?? 0;
    const isAcknowledged =
      serverNote !== undefined &&
      !unsentNoteIds.has(n.id) &&
      (serverNote.body === n.body || serverRev >= localRev);
    if (isAcknowledged) continue;
    byKey.set(key, n);
  }

  return Array.from(byKey.values());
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
  const [pendingCount, setPendingCount] = useState(
    () => listPendingOps(runId).length,
  );
  const [parkedOps, setParkedOps] = useState<readonly ParkedOp[]>(() =>
    listParkedOps(runId),
  );
  const [isFinishing, setIsFinishing] = useState(false);
  const [isDeleting, setIsDeleting] = useState(false);

  const [shareUrl, setShareUrl] = useState<string | null>(null);
  const [shareBusy, setShareBusy] = useState(false);
  const [shareError, setShareError] = useState<string | null>(null);

  const [localEvents, setLocalEvents] = useState<TimingEvent[]>([]);
  const [localNotes, setLocalNotes] = useState<RunNote[]>([]);
  const [debouncedNoteIds, setDebouncedNoteIds] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [localRollCall, setLocalRollCall] = useState<{
    readonly data: RollCallData;
    readonly revision: number;
  } | null>(null);
  const [localRatings, setLocalRatings] = useState<{
    readonly baseSeq: number;
    readonly updates: Record<string, Record<string, number | null>>;
  }>({ baseSeq: -1, updates: {} });
  const [localActiveOverride, setLocalActiveOverride] = useState<{
    readonly path: string;
    readonly baseSeq: number;
  } | null>(null);

  const noteTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(
    new Map(),
  );
  const pendingDebouncedNotesRef = useRef<Map<string, PendingDebouncedNote>>(
    new Map(),
  );
  const noteRevRef = useRef<Map<string, number>>(new Map());
  const rollCallRevRef = useRef<number>(snapshot.rollCall?.revision ?? 0);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryAttemptsRef = useRef(0);
  const drainPromiseRef = useRef<Promise<void> | null>(null);
  const drainAgainRef = useRef(false);
  const mountedRef = useRef(true);

  const parsedTemplate = useMemo<MeetingTemplate | null>(() => {
    const parsed = parseMeetingYaml(snapshot.run.resolvedTemplateYaml);
    return parsed.ok ? parsed.template : null;
  }, [snapshot.run.resolvedTemplateYaml]);

  const rollCall = useMemo<RollCallData>(() => {
    const serverRev = snapshot.rollCall?.revision ?? 0;
    if (localRollCall && localRollCall.revision > serverRev) {
      return localRollCall.data;
    }
    if (snapshot.rollCall) return snapshot.rollCall.data;
    const original = parsedTemplate?.participants ?? [];
    return { original, present: original, additional: [] };
  }, [localRollCall, parsedTemplate, snapshot.rollCall]);

  const template = useMemo<MeetingTemplate | null>(() => {
    if (!parsedTemplate) return null;
    return applyingRollCall(parsedTemplate, rollCall, runId);
  }, [parsedTemplate, rollCall, runId]);

  const serverActivePath = useMemo(() => {
    const fromRun = snapshot.run.activePath?.trim();
    if (fromRun) return fromRun;
    const fromEvents = getLastActivated(snapshot.events);
    if (fromEvents) return fromEvents;
    return template ? getFirstCheckablePath(template) : null;
  }, [snapshot.events, snapshot.run.activePath, template]);

  const activePath = useMemo(() => {
    if (
      localActiveOverride &&
      (localActiveOverride.path === DONE_ROW_PATH ||
        snapshot.run.changeSeq <= localActiveOverride.baseSeq)
    ) {
      return localActiveOverride.path;
    }
    return serverActivePath;
  }, [localActiveOverride, serverActivePath, snapshot.run.changeSeq]);

  const clearRetryTimer = useCallback((): void => {
    if (retryTimerRef.current !== null) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const syncQueueStateFromStorage = useCallback((): void => {
    if (!mountedRef.current) return;
    setPendingCount(listPendingOps(runId).length);
    setParkedOps(listParkedOps(runId));
  }, [runId]);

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

    const runDrain = async (): Promise<void> => {
      clearRetryTimer();
      if (listPendingOps(runId).length === 0) {
        syncQueueStateFromStorage();
        return;
      }

      if (mountedRef.current) setIsSaving(true);
      let hadFlushed = false;
      let hadTransientRemaining = false;

      try {
        const shouldDrainAgain = (): boolean => drainAgainRef.current;
        do {
          drainAgainRef.current = false;
          const result = await flushPendingOps(client, runId, {
            onNoteConflict: (entry, mergedBody, latest) => {
              if (!mountedRef.current) return;
              queryClient.setQueryData(meetingQueryKeys.run(runId), latest);
              if (entry.op.type === "note") {
                const targetId = entry.op.noteId;
                setLocalNotes((prev) =>
                  prev.map((note) =>
                    note.id === targetId ? { ...note, body: mergedBody } : note,
                  ),
                );
              }
            },
          });
          if (result.flushed > 0) {
            hadFlushed = true;
            retryAttemptsRef.current = 0;
            if (mountedRef.current) setIsOffline(false);
          }
          if (result.remaining > 0) {
            hadTransientRemaining = true;
            if (mountedRef.current && typeof navigator !== "undefined" && !navigator.onLine) {
              setIsOffline(true);
            }
          }
          syncQueueStateFromStorage();
        } while (shouldDrainAgain() && !hadTransientRemaining && listPendingOps(runId).length > 0);
      } catch (err) {
        if (err instanceof MeetingApiError && err.isNetwork && mountedRef.current) {
          setIsOffline(true);
        }
        syncQueueStateFromStorage();
      } finally {
        if (mountedRef.current) setIsSaving(false);
      }

      if (hadFlushed) {
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.run(runId),
        });
      }
      if (hadTransientRemaining || listPendingOps(runId).length > 0) {
        scheduleBoundedRetry();
      }
    };

    const promise = runDrain().finally(() => {
      drainPromiseRef.current = null;
    });
    drainPromiseRef.current = promise;
    await promise;
  }, [
    clearRetryTimer,
    client,
    queryClient,
    runId,
    scheduleBoundedRetry,
    syncQueueStateFromStorage,
  ]);

  useEffect(() => {
    drainQueueRef.current = drainQueue;
  }, [drainQueue]);

  const enqueueOp = useCallback(
    (payload: PendingOpPayload): PendingOp => {
      const entry: PendingOp = {
        opId: createClientId(),
        runId,
        createdAt: client.serverNow().toISOString(),
        op: payload,
      };
      if (payload.type === "note") {
        enqueueOrReplaceNoteOp(entry);
      } else {
        enqueuePendingOp(entry);
      }
      syncQueueStateFromStorage();
      return entry;
    },
    [client, runId, syncQueueStateFromStorage],
  );

  const flushDebouncedNotesToQueue = useCallback((): void => {
    const timers = noteTimersRef.current;
    for (const timer of timers.values()) {
      clearTimeout(timer);
    }
    timers.clear();

    const pendingNotes = pendingDebouncedNotesRef.current;
    if (pendingNotes.size === 0) return;
    for (const draft of pendingNotes.values()) {
      const payload: UpsertNoteRequestDto = {
        path: draft.path,
        kind: "item",
        body: draft.body,
        revision: draft.revision,
      };
      enqueueOp({ type: "note", noteId: draft.noteId, payload });
    }
    pendingNotes.clear();
    if (mountedRef.current) {
      setDebouncedNoteIds(new Set());
    }
  }, [enqueueOp]);

  // Re-send any persisted drafts from localStorage on mount/load (F3) and reconcile with server (F8)
  const restoredDraftsRef = useRef(false);
  useEffect(() => {
    if (restoredDraftsRef.current || snapshot.run.completedAt) return;
    restoredDraftsRef.current = true;

    const existingPendingNoteIds = new Set(
      listPendingOps(runId)
        .filter((entry) => entry.op.type === "note")
        .map((entry) => (entry.op.type === "note" ? entry.op.noteId : "")),
    );
    const drafts = loadNoteDrafts(runId);
    let queuedAny = false;

    for (const draft of drafts) {
      const serverNote = snapshot.notes.find(
        (n) =>
          n.id === draft.noteId ||
          (draft.kind === "item" && n.kind === "item" && n.path === draft.path),
      );
      if (serverNote && serverNote.body === draft.body) {
        clearNoteDraft(runId, draft.noteId);
        continue;
      }
      if (existingPendingNoteIds.has(draft.noteId)) {
        queuedAny = true;
        continue;
      }
      const serverRev = serverNote?.revision ?? 0;
      const draftBase = draft.baseRevision ?? Math.max(0, draft.revision - 1);
      const bodyToSend =
        serverNote && serverRev > draftBase && serverNote.body !== draft.body
          ? mergeConflictingNoteBodies(serverNote.body, draft.body)
          : draft.body;
      const targetId = serverNote?.id ?? draft.noteId;
      const nextRev = Math.max(serverRev, draft.revision) + (serverNote && serverRev >= draft.revision ? 1 : 0);
      noteRevRef.current.set(targetId, nextRev);
      enqueueOp({
        type: "note",
        noteId: targetId,
        payload: {
          path: draft.path ?? undefined,
          kind: draft.kind,
          body: bodyToSend,
          revision: nextRev,
        },
      });
      queuedAny = true;
    }

    if (queuedAny || listPendingOps(runId).length > 0) {
      void drainQueue();
    }
  }, [drainQueue, enqueueOp, runId, snapshot.notes, snapshot.run.completedAt]);

  // Clear acknowledged localStorage drafts and update revision watermarks when server snapshot catches up (F8)
  useEffect(() => {
    const pendingIds = new Set<string>(pendingDebouncedNotesRef.current.keys());
    for (const op of listPendingOps(runId)) {
      if (op.op.type === "note") pendingIds.add(op.op.noteId);
    }

    const serverByKey = new Map<string, { id: string; body: string; revision: number }>();
    for (const n of snapshot.notes) {
      serverByKey.set(
        noteIdentityKey({ id: n.id, path: n.path ?? null, kind: n.kind }),
        { id: n.id, body: n.body, revision: n.revision },
      );
      const prevKnownRev = noteRevRef.current.get(n.id) ?? 0;
      if (n.revision > prevKnownRev) {
        noteRevRef.current.set(n.id, n.revision);
      }
    }

    for (const draft of loadNoteDrafts(runId)) {
      if (pendingIds.has(draft.noteId)) continue;
      const serverNote = serverByKey.get(
        noteIdentityKey({ id: draft.noteId, path: draft.path, kind: draft.kind }),
      );
      if (
        serverNote &&
        (serverNote.body === draft.body || serverNote.revision >= draft.revision)
      ) {
        clearNoteDraft(runId, draft.noteId);
      }
    }

    if (snapshot.rollCall && snapshot.rollCall.revision > rollCallRevRef.current) {
      rollCallRevRef.current = snapshot.rollCall.revision;
    }
  }, [runId, snapshot.notes, snapshot.rollCall]);

  useEffect(() => {
    mountedRef.current = true;
    const handleBeforeLeave = (): void => {
      flushDebouncedNotesToQueue();
      if (listPendingOps(runId).length > 0) {
        void drainQueueRef.current();
      }
    };
    window.addEventListener("pagehide", handleBeforeLeave);
    window.addEventListener("beforeunload", handleBeforeLeave);
    return () => {
      mountedRef.current = false;
      window.removeEventListener("pagehide", handleBeforeLeave);
      window.removeEventListener("beforeunload", handleBeforeLeave);
      clearRetryTimer();
      flushDebouncedNotesToQueue();
      if (listPendingOps(runId).length > 0) {
        void flushPendingOps(client, runId).catch(() => undefined);
      }
    };
  }, [clearRetryTimer, client, flushDebouncedNotesToQueue, runId]);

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

  const notes = useMemo<RunNote[]>(() => {
    const unsentIds = new Set<string>(debouncedNoteIds);
    for (const op of listPendingOps(runId)) {
      if (op.op.type === "note") unsentIds.add(op.op.noteId);
    }
    const serverNotes: RunNote[] = snapshot.notes.map((n) => ({
      id: n.id,
      runId: n.runId,
      path: n.path ?? null,
      kind: n.kind,
      body: n.body,
      revision: n.revision,
      createdAt: n.createdAt,
      updatedAt: n.updatedAt,
    }));
    return mergeNotesWithDrafts(runId, serverNotes, localNotes, unsentIds);
  }, [debouncedNoteIds, localNotes, runId, snapshot.notes]);

  const ratings = useMemo(() => {
    const merged = deriveRatingsByPath(snapshot.ratings);
    const hasPendingRatings = listPendingOps(runId).some(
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
  }, [localRatings, runId, snapshot.ratings, snapshot.run.changeSeq]);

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
      enqueueOp({ type: "events", events: items });
      void drainQueue();
    },
    [drainQueue, enqueueOp, runId],
  );

  const handleActivePathChange = useCallback(
    (nextPath: string, prevPath: string | null): void => {
      setLocalActiveOverride({
        path: nextPath,
        baseSeq: snapshot.run.changeSeq,
      });
      if (snapshot.run.completedAt || nextPath === DONE_ROW_PATH) return;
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
      batch.push({
        id: createClientId(),
        path: nextPath,
        eventType: "activated",
        timestamp: ts,
      });
      sendEvents(batch);
    },
    [client, sendEvents, snapshot.run.changeSeq, snapshot.run.completedAt],
  );

  const handleToggleComplete = useCallback(
    (path: string, nextCompleted: boolean): void => {
      if (snapshot.run.completedAt) return;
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
    [client, sendEvents, snapshot.run.completedAt],
  );

  const handleNoteChange = useCallback(
    (path: string, body: string): void => {
      if (snapshot.run.completedAt) return;
      const serverNote = snapshot.notes.find(
        (entry) => entry.kind === "item" && entry.path === path,
      );
      const existing = notes.find(
        (entry) => entry.kind === "item" && entry.path === path,
      );
      const noteId =
        serverNote?.id ??
        existing?.id ??
        `note-${path.replace(/[^a-z0-9-]/gi, "-")}`;
      const serverRev = serverNote?.revision ?? 0;
      const prevPending = pendingDebouncedNotesRef.current.get(noteId);
      const baseRevision = prevPending?.baseRevision ?? serverRev;
      const currentRev = Math.max(
        noteRevRef.current.get(noteId) ?? 0,
        serverRev,
        existing?.revision ?? 0,
      );
      const nextRev = currentRev + 1;
      noteRevRef.current.set(noteId, nextRev);
      const updatedAt = client.serverNow().toISOString();

      saveNoteDraft({
        runId,
        noteId,
        path,
        kind: "item",
        body,
        revision: nextRev,
        baseRevision,
        updatedAt,
      });

      pendingDebouncedNotesRef.current.set(noteId, {
        noteId,
        path,
        body,
        revision: nextRev,
        baseRevision,
        updatedAt,
      });
      setDebouncedNoteIds(new Set(pendingDebouncedNotesRef.current.keys()));

      setLocalNotes((prev) => {
        const rest = prev.filter(
          (entry) => !(entry.kind === "item" && entry.path === path),
        );
        return [
          ...rest,
          {
            id: noteId,
            runId,
            path,
            kind: "item",
            body,
            revision: nextRev,
            updatedAt,
          },
        ];
      });

      const prevTimer = noteTimersRef.current.get(noteId);
      if (prevTimer) clearTimeout(prevTimer);

      const timer = setTimeout(() => {
        noteTimersRef.current.delete(noteId);
        const latest = pendingDebouncedNotesRef.current.get(noteId);
        if (!latest) return;
        pendingDebouncedNotesRef.current.delete(noteId);
        setDebouncedNoteIds(new Set(pendingDebouncedNotesRef.current.keys()));
        enqueueOp({
          type: "note",
          noteId: latest.noteId,
          payload: {
            path: latest.path,
            kind: "item",
            body: latest.body,
            revision: latest.revision,
          },
        });
        void drainQueue();
      }, NOTE_DEBOUNCE_MS);
      noteTimersRef.current.set(noteId, timer);
    },
    [client, drainQueue, enqueueOp, notes, runId, snapshot.notes, snapshot.run.completedAt],
  );

  const handleAddSpinOff = useCallback(
    (path: string | null, body: string): void => {
      if (snapshot.run.completedAt) return;
      const noteId = createClientId();
      const updatedAt = client.serverNow().toISOString();
      const payload: UpsertNoteRequestDto = {
        path: path ?? undefined,
        kind: "spin-off",
        body,
        revision: 1,
      };
      setLocalNotes((prev) => [
        ...prev,
        {
          id: noteId,
          runId,
          path,
          kind: "spin-off",
          body,
          revision: 1,
          updatedAt,
        },
      ]);
      enqueueOp({ type: "note", noteId, payload });
      void drainQueue();
    },
    [client, drainQueue, enqueueOp, runId, snapshot.run.completedAt],
  );

  const handleRollCallChange = useCallback(
    (next: RollCallData, fallback: FallbackTransition | null): void => {
      if (snapshot.run.completedAt) return;
      const nextRev = rollCallRevRef.current + 1;
      rollCallRevRef.current = nextRev;
      setLocalRollCall({ data: next, revision: nextRev });
      enqueueOp({ type: "rollCall", payload: { data: next, revision: nextRev } });

      if (fallback) {
        const ts = client.serverNow().toISOString();
        setLocalActiveOverride({
          path: fallback.activatedPath,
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
            id: createClientId(),
            path: fallback.activatedPath,
            eventType: "activated",
            timestamp: ts,
          },
        ]);
      } else {
        void drainQueue();
      }
    },
    [client, drainQueue, enqueueOp, sendEvents, snapshot.run.changeSeq, snapshot.run.completedAt],
  );

  const handleRatingChange = useCallback(
    (path: string, participant: string, score: number | null): void => {
      if (snapshot.run.completedAt) return;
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
      enqueueOp({ type: "ratings", ratings: [{ path, participant, score }] });
      void drainQueue();
    },
    [drainQueue, enqueueOp, snapshot.run.changeSeq, snapshot.run.completedAt],
  );

  const handleFinish = useCallback((): void => {
    if (!template || isFinishing || snapshot.run.completedAt) return;
    setIsFinishing(true);

    void (async () => {
      // Flush all debounced note edits AND queued ops before finishing (F3)
      flushDebouncedNotesToQueue();
      await drainQueue();

      const completedAtMs = client.serverNow().getTime();
      const startedAtMs = Date.parse(snapshot.run.startedAt);
      const summary = buildFinishSummary(
        template,
        events,
        startedAtMs,
        completedAtMs,
      );
      const finishPayload = {
        completedAt: new Date(completedAtMs).toISOString(),
        summary,
      };

      if (listPendingOps(runId).length > 0) {
        // Still offline / transient backlog: queue finish after pending ops
        enqueueOp({ type: "finish", payload: finishPayload });
        scheduleBoundedRetry();
        if (mountedRef.current) setIsFinishing(false);
        return;
      }

      try {
        await client.finishRun(runId, finishPayload);
        await Promise.all([
          queryClient.invalidateQueries({
            queryKey: meetingQueryKeys.run(runId),
          }),
          queryClient.invalidateQueries({
            queryKey: meetingQueryKeys.library(),
          }),
        ]);
        await navigate(`/meet/summary/${encodeURIComponent(runId)}`);
      } catch (err) {
        if (err instanceof MeetingApiError && err.isTransient) {
          if (err.isNetwork && mountedRef.current) setIsOffline(true);
          enqueueOp({ type: "finish", payload: finishPayload });
          scheduleBoundedRetry();
        } else if (err instanceof MeetingApiError) {
          const op: PendingOp = {
            opId: createClientId(),
            runId,
            createdAt: client.serverNow().toISOString(),
            op: { type: "finish", payload: finishPayload },
          };
          parkPendingOp(op, err, client.serverNow().toISOString());
          syncQueueStateFromStorage();
        }
        if (mountedRef.current) setIsFinishing(false);
      }
    })();
  }, [
    client,
    drainQueue,
    enqueueOp,
    events,
    flushDebouncedNotesToQueue,
    isFinishing,
    navigate,
    queryClient,
    runId,
    scheduleBoundedRetry,
    snapshot.run.completedAt,
    snapshot.run.startedAt,
    syncQueueStateFromStorage,
    template,
  ]);

  const handleConfirmCancel = useCallback((): void => {
    if (isDeleting) return;
    setIsDeleting(true);

    void (async () => {
      try {
        await client.deleteRun(runId);
        queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.library(),
        });
        await navigate("/meet");
      } catch (err) {
        if (err instanceof MeetingApiError && err.isTransient) {
          if (err.isNetwork && mountedRef.current) setIsOffline(true);
          enqueueOp({ type: "cancel" });
          scheduleBoundedRetry();
        } else if (err instanceof MeetingApiError) {
          const op: PendingOp = {
            opId: createClientId(),
            runId,
            createdAt: client.serverNow().toISOString(),
            op: { type: "cancel" },
          };
          parkPendingOp(op, err, client.serverNow().toISOString());
          syncQueueStateFromStorage();
        }
        if (mountedRef.current) setIsDeleting(false);
      }
    })();
  }, [
    client,
    enqueueOp,
    isDeleting,
    navigate,
    queryClient,
    runId,
    scheduleBoundedRetry,
    syncQueueStateFromStorage,
  ]);

  const handleRetryParked = useCallback(
    (opId: string): void => {
      const retried = retryParkedOp(opId);
      syncQueueStateFromStorage();
      if (retried) {
        void drainQueue();
      }
    },
    [drainQueue, syncQueueStateFromStorage],
  );

  const handleDismissParked = useCallback(
    (opId: string): void => {
      dismissParkedOp(opId);
      syncQueueStateFromStorage();
    },
    [syncQueueStateFromStorage],
  );

  const handleShare = useCallback((): void => {
    if (shareBusy) return;
    setShareError(null);
    setShareBusy(true);
    void client
      .createShareLink(runId)
      .then((res) => {
        const origin = typeof window !== "undefined" ? window.location.origin : "";
        const url = `${origin}/meet/share/${encodeURIComponent(res.shareToken)}`;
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
        const origin = typeof window !== "undefined" ? window.location.origin : "";
        const url = `${origin}/meet/share/${encodeURIComponent(res.shareToken)}`;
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

  const syncStatus = computeSyncStatus({
    readOnly: Boolean(snapshot.run.completedAt),
    isOffline,
    isSaving,
    pendingCount,
    parkedCount: parkedOps.length,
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
      isFinishing={isFinishing}
      isDeleting={isDeleting}
      syncStatus={syncStatus}
      activePath={activePath}
      onActivePathChange={handleActivePathChange}
      onToggleComplete={handleToggleComplete}
      onNoteChange={handleNoteChange}
      onAddSpinOff={handleAddSpinOff}
      onRollCallChange={handleRollCallChange}
      onRatingChange={handleRatingChange}
      onFinish={handleFinish}
      onConfirmCancel={handleConfirmCancel}
      parkedOps={parkedOps}
      onRetryParked={handleRetryParked}
      onDismissParked={handleDismissParked}
      shareUrl={shareUrl}
      shareBusy={shareBusy}
      shareError={shareError}
      onShare={handleShare}
      onRotateShareLink={handleRotateShareLink}
      desktopBridge={desktopBridge}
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
  desktopBridge,
}: {
  readonly client: MeetingHudApiClient;
  readonly watchChannel?: UseChannelOptions<RunSnapshotDto>["watchChannel"];
  readonly desktopBridge?: DesktopBridge | null | undefined;
}) {
  const { runId } = useParams<{ runId: string }>();
  const queryClient = useQueryClient();
  const query = useMeetingRun(client, runId);
  const channel = useChannel<RunSnapshotDto>(runId ? `run.${runId}` : null, {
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

  if (query.isError) {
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

  return (
    <HudRunWorkspace
      key={query.data.run.id}
      runId={runId}
      snapshot={query.data}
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
