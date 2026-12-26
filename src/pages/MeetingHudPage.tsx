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
  MeetingApiError,
  MeetingHudApiClient,
  clearNoteDraft,
  discardRunOutbox,
  dismissParkedOp,
  enqueueOrReplaceNoteOp,
  enqueueOrReplaceRollCallOp,
  enqueuePendingOp,
  flushPendingOps,
  getOutboxStorageWarning,
  listParkedOps,
  listPendingOps,
  loadNoteDrafts,
  meetingQueryKeys,
  mergeConflictingNoteBodies,
  mergeConflictingRollCall,
  noteIdForPath,
  parkPendingOp,
  retryParkedOp,
  saveNoteDraft,
  subscribeOutboxState,
  useMeetingRun,
  type AppendEventItemDto,
  type ParkedOp,
  type PendingOp,
  type PendingOpPayload,
  type RunSnapshotDto,
  type SavedEdit,
  type SavedRollCall,
  type UpsertNoteRequestDto,
} from "../data/meeting-hud-api";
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
  getFirstCheckablePath,
  getPresenterPath,
} from "../components/hud/hud-helpers";
import "../styles/hud.css";

const NOTE_DEBOUNCE_MS = 400;
const BASE_RETRY_MS = 1000;
const MAX_RETRY_MS = 30_000;

interface PendingDebouncedNote {
  readonly noteId: string;
  readonly path: string;
  readonly body: string;
  /** What the note box showed when this typing started. */
  readonly builtOn: string;
}

/** The server's copy that text typed here is based on. */
interface SyncedNote {
  readonly revision: number;
  readonly body: string;
}

function noteIdentityKey(note: {
  readonly id: string;
  readonly path: string | null;
  readonly kind: string;
}): string {
  return note.kind === "item" && note.path ? `item:${note.path}` : `id:${note.id}`;
}

/** Notes with text the server has not accepted: still typing, queued, or refused. */
function unsentNoteIds(runId: string, typingIds: Iterable<string>): Set<string> {
  const ids = new Set(typingIds);
  for (const { op } of [...listPendingOps(runId), ...listParkedOps(runId).map((parked) => parked.op)]) {
    if (op.type === "note") ids.add(op.noteId);
  }
  return ids;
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
        ? mergeConflictingNoteBodies(serverNote.body, draft.body, draft.baseBody)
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
  const [pendingCount, setPendingCount] = useState(
    () => listPendingOps(runId).length,
  );
  const [parkedOps, setParkedOps] = useState<readonly ParkedOp[]>(() =>
    listParkedOps(runId),
  );
  const [finishPending, setFinishPending] = useState<boolean>(() =>
    listPendingOps(runId).some((entry) => entry.op.type === "finish"),
  );
  const [deletePending, setDeletePending] = useState<boolean>(() =>
    listPendingOps(runId).some((entry) => entry.op.type === "cancel"),
  );
  const [isFinishing, setIsFinishing] = useState(false);
  const [isDeleting, setIsDeleting] = useState(false);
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
    readonly eventId?: string | undefined;
    readonly baseSeq: number;
  } | null>(null);

  const noteTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(
    new Map(),
  );
  const pendingDebouncedNotesRef = useRef<Map<string, PendingDebouncedNote>>(
    new Map(),
  );
  const syncedNotesRef = useRef<Map<string, SyncedNote>>(new Map());
  const syncedRollCallRef = useRef<SavedRollCall | null>(snapshot.rollCall ?? null);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryAttemptsRef = useRef(0);
  const drainPromiseRef = useRef<Promise<void> | null>(null);
  const drainAgainRef = useRef(false);
  const mountedRef = useRef(true);

  const parsedTemplate = useMemo<MeetingTemplate | null>(() => {
    const parsed = parseMeetingYaml(snapshot.run.resolvedTemplateYaml);
    return parsed.ok ? parsed.template : null;
  }, [snapshot.run.resolvedTemplateYaml]);

  const agendaRollCall = useMemo<RollCallData>(() => {
    const original = parsedTemplate?.participants ?? [];
    return { original, present: original, additional: [] };
  }, [parsedTemplate]);

  const rollCall = useMemo<RollCallData>(() => {
    const serverRev = snapshot.rollCall?.revision ?? 0;
    const isUnsent = listPendingOps(runId).some((entry) => entry.op.type === "rollCall");
    if (localRollCall && (isUnsent || localRollCall.revision > serverRev)) {
      return localRollCall.data;
    }
    return snapshot.rollCall?.data ?? agendaRollCall;
  }, [agendaRollCall, localRollCall, runId, snapshot.rollCall]);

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
  const activePath = useMemo(() => {
    if (!localActiveOverride) return serverActivePath;
    if (localActiveOverride.path === DONE_ROW_PATH) {
      return localActiveOverride.path;
    }
    const targetEventId = localActiveOverride.eventId;
    if (targetEventId) {
      const stillPending = listPendingOps(runId).some(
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
  }, [localActiveOverride, runId, serverActivePath, snapshot.events, snapshot.run.changeSeq]);

  const clearRetryTimer = useCallback((): void => {
    if (retryTimerRef.current !== null) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const syncQueueStateFromStorage = useCallback((): void => {
    if (!mountedRef.current) return;
    const pending = listPendingOps(runId);
    setPendingCount(pending.length);
    setParkedOps(listParkedOps(runId));
    setFinishPending(pending.some((entry) => entry.op.type === "finish"));
    setDeletePending(pending.some((entry) => entry.op.type === "cancel"));
  }, [runId]);

  // Shows what the server now holds, keeping anything typed here while it was sending.
  const applySavedEdit = useCallback((edit: SavedEdit): void => {
    if (!mountedRef.current) return;
    if (edit.type === "rollCall") {
      syncedRollCallRef.current = edit.saved;
      setLocalRollCall((prev) => ({
        data: prev
          ? mergeConflictingRollCall(edit.saved.data, prev.data, edit.sent)
          : edit.saved.data,
        revision: edit.saved.revision,
      }));
      return;
    }
    const { noteId, path, kind, sentBody, saved } = edit;
    const onSaved = (body: string): string =>
      mergeConflictingNoteBodies(saved.body, body, sentBody);
    syncedNotesRef.current.set(saved.id, { revision: saved.revision, body: saved.body });
    const typing = pendingDebouncedNotesRef.current.get(noteId);
    if (typing) {
      pendingDebouncedNotesRef.current.delete(noteId);
      pendingDebouncedNotesRef.current.set(saved.id, {
        ...typing,
        noteId: saved.id,
        body: onSaved(typing.body),
        builtOn: onSaved(typing.builtOn),
      });
    }
    setLocalNotes((prev) => {
      const isSaved = (note: RunNote): boolean =>
        note.id === noteId || (kind === "item" && note.kind === "item" && note.path === path);
      return [
        ...prev.filter((note) => !isSaved(note)),
        {
          id: saved.id,
          runId,
          path,
          kind,
          body: onSaved(prev.find(isSaved)?.body ?? sentBody),
          revision: saved.revision,
        },
      ];
    });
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

  const leaveDeletedRun = useCallback(async (): Promise<void> => {
    pendingDebouncedNotesRef.current.clear();
    discardRunOutbox(runId);
    queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
    await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
    if (mountedRef.current) await navigate("/meet");
  }, [navigate, queryClient, runId]);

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
      let finishSynced = false;
      let deleteSynced = false;

      try {
        const shouldDrainAgain = (): boolean => drainAgainRef.current;
        do {
          drainAgainRef.current = false;
          const result = await flushPendingOps(client, runId, { onSaved: applySavedEdit });
          if (result.flushed > 0) {
            hadFlushed = true;
            retryAttemptsRef.current = 0;
            if (mountedRef.current) setIsOffline(false);
          }
          if (result.finished) {
            finishSynced = true;
          }
          if (result.deleted) {
            deleteSynced = true;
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

      if (deleteSynced) {
        await leaveDeletedRun();
        return;
      }
      if (hadFlushed) {
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.run(runId),
        });
      }
      if (finishSynced) {
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.library(),
        });
        if (mountedRef.current) {
          setFinishPending(false);
          await navigate(`/meet/summary/${encodeURIComponent(runId)}`);
        }
        return;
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
    applySavedEdit,
    clearRetryTimer,
    client,
    leaveDeletedRun,
    navigate,
    queryClient,
    runId,
    scheduleBoundedRetry,
    syncQueueStateFromStorage,
  ]);

  useEffect(() => {
    drainQueueRef.current = drainQueue;
  }, [drainQueue]);

  const newPendingOp = useCallback(
    (op: PendingOpPayload): PendingOp => ({
      opId: createClientId(),
      runId,
      createdAt: client.serverNow().toISOString(),
      owner: client.ownerKey,
      op,
    }),
    [client, runId],
  );

  const enqueueOp = useCallback(
    (payload: PendingOpPayload): void => {
      enqueuePendingOp(newPendingOp(payload));
      syncQueueStateFromStorage();
    },
    [newPendingOp, syncQueueStateFromStorage],
  );

  const enqueueNote = useCallback(
    ({ noteId, path, body, builtOn }: PendingDebouncedNote): void => {
      const synced = syncedNotesRef.current.get(noteId);
      const { op } = enqueueOrReplaceNoteOp(
        newPendingOp({
          type: "note",
          noteId,
          payload: { path, kind: "item", body, revision: (synced?.revision ?? 0) + 1 },
          baseBody: synced?.body,
        }),
        builtOn,
      );
      // Another tab's unsent text for this note was merged in: show it here too.
      if (op.type === "note" && op.payload.body !== body && mountedRef.current) {
        const merged = op.payload.body;
        setLocalNotes((prev) =>
          prev.map((note) => (note.id === noteId ? { ...note, body: merged } : note)),
        );
      }
      syncQueueStateFromStorage();
    },
    [newPendingOp, syncQueueStateFromStorage],
  );

  const flushDebouncedNotesToQueue = useCallback((): void => {
    const timers = noteTimersRef.current;
    for (const timer of timers.values()) {
      clearTimeout(timer);
    }
    timers.clear();

    const pendingNotes = pendingDebouncedNotesRef.current;
    if (pendingNotes.size === 0) return;
    for (const typed of pendingNotes.values()) enqueueNote(typed);
    pendingNotes.clear();
    if (mountedRef.current) {
      setDebouncedNoteIds(new Set());
    }
  }, [enqueueNote]);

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
    const existingParkedNoteIds = new Set(
      listParkedOps(runId)
        .filter((entry) => entry.op.op.type === "note")
        .map((entry) => (entry.op.op.type === "note" ? entry.op.op.noteId : "")),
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
      // F103: Do not re-enqueue drafts that are already parked so reloads never multiply parked errors.
      if (existingParkedNoteIds.has(draft.noteId)) {
        continue;
      }
      const baseRevision = draft.baseRevision ?? Math.max(0, draft.revision - 1);
      enqueueOp({
        type: "note",
        noteId: serverNote?.id ?? draft.noteId,
        payload: {
          path: draft.path ?? undefined,
          kind: draft.kind,
          body: draft.body,
          revision: baseRevision + 1,
        },
        baseBody: draft.baseBody,
      });
      queuedAny = true;
    }

    if (queuedAny || listPendingOps(runId).length > 0) {
      void drainQueue();
    }
  }, [drainQueue, enqueueOp, runId, snapshot.notes, snapshot.run.completedAt]);

  // Clear acknowledged localStorage drafts and update revision watermarks when server snapshot catches up (F8)
  useEffect(() => {
    const pendingIds = unsentNoteIds(runId, pendingDebouncedNotesRef.current.keys());

    const serverByKey = new Map<string, { id: string; body: string; revision: number }>();
    for (const n of snapshot.notes) {
      serverByKey.set(
        noteIdentityKey({ id: n.id, path: n.path ?? null, kind: n.kind }),
        { id: n.id, body: n.body, revision: n.revision },
      );
      // Unsent text keeps the copy it was based on, so sending it can tell that another device saved.
      if (!pendingIds.has(n.id) && n.revision > (syncedNotesRef.current.get(n.id)?.revision ?? 0)) {
        syncedNotesRef.current.set(n.id, { revision: n.revision, body: n.body });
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

    const isRollCallUnsent = listPendingOps(runId).some((entry) => entry.op.type === "rollCall");
    if (
      snapshot.rollCall &&
      !isRollCallUnsent &&
      snapshot.rollCall.revision > (syncedRollCallRef.current?.revision ?? 0)
    ) {
      syncedRollCallRef.current = snapshot.rollCall;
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
    const unsentIds = unsentNoteIds(runId, debouncedNoteIds);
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

  // F98: Auto-open summary if the run becomes completed while Finish was waiting to send.
  useEffect(() => {
    if (finishPending && snapshot.run.completedAt) {
      void navigate(`/meet/summary/${encodeURIComponent(runId)}`);
    }
  }, [finishPending, navigate, runId, snapshot.run.completedAt]);

  const isLocked = Boolean(snapshot.run.completedAt) || finishPending || deletePending;

  const handleActivePathChange = useCallback(
    (nextPath: string, prevPath: string | null): void => {
      if (isLocked) return;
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
    [client, isLocked, sendEvents, serverActivePath, snapshot.run.changeSeq],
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

  const handleNoteChange = useCallback(
    (path: string, body: string): void => {
      if (isLocked) return;
      const serverNote = snapshot.notes.find(
        (entry) => entry.kind === "item" && entry.path === path,
      );
      const existing = notes.find(
        (entry) => entry.kind === "item" && entry.path === path,
      );
      // F104: Collision-free URL-safe note ID encoding.
      const noteId = serverNote?.id ?? existing?.id ?? noteIdForPath(path);
      const synced = syncedNotesRef.current.get(noteId) ?? {
        revision: serverNote?.revision ?? 0,
        body: serverNote?.body ?? "",
      };
      syncedNotesRef.current.set(noteId, synced);
      const revision = synced.revision + 1;
      const updatedAt = client.serverNow().toISOString();

      saveNoteDraft({
        runId,
        noteId,
        path,
        kind: "item",
        body,
        revision,
        baseRevision: synced.revision,
        baseBody: synced.body,
        updatedAt,
      });

      pendingDebouncedNotesRef.current.set(noteId, {
        noteId,
        path,
        body,
        builtOn: pendingDebouncedNotesRef.current.get(noteId)?.builtOn ?? existing?.body ?? "",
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
            revision,
            updatedAt,
          },
        ];
      });

      const prevTimer = noteTimersRef.current.get(path);
      if (prevTimer) clearTimeout(prevTimer);

      const timer = setTimeout(() => {
        noteTimersRef.current.delete(path);
        const typed = [...pendingDebouncedNotesRef.current.values()].find(
          (entry) => entry.path === path,
        );
        if (!typed) return;
        pendingDebouncedNotesRef.current.delete(typed.noteId);
        setDebouncedNoteIds(new Set(pendingDebouncedNotesRef.current.keys()));
        enqueueNote(typed);
        void drainQueue();
      }, NOTE_DEBOUNCE_MS);
      noteTimersRef.current.set(path, timer);
    },
    [client, drainQueue, enqueueNote, isLocked, notes, runId, snapshot.notes],
  );

  const handleAddSpinOff = useCallback(
    (path: string | null, body: string): void => {
      if (isLocked) return;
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
    [client, drainQueue, enqueueOp, isLocked, runId],
  );

  const handleRollCallChange = useCallback(
    (next: RollCallData, fallback: FallbackTransition | null): void => {
      if (isLocked) return;
      const synced = syncedRollCallRef.current;
      const revision = (synced?.revision ?? 0) + 1;
      const { op } = enqueueOrReplaceRollCallOp(
        newPendingOp({
          type: "rollCall",
          payload: { data: next, revision },
          baseData: synced?.data ?? agendaRollCall,
        }),
        rollCall,
      );
      setLocalRollCall({ data: op.type === "rollCall" ? op.payload.data : next, revision });
      syncQueueStateFromStorage();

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
    [agendaRollCall, client, drainQueue, isLocked, newPendingOp, rollCall, sendEvents, snapshot.run.changeSeq, syncQueueStateFromStorage],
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
      enqueueOp({ type: "ratings", ratings: [{ path, participant, score }] });
      void drainQueue();
    },
    [drainQueue, enqueueOp, isLocked, snapshot.run.changeSeq],
  );

  const handleFinish = useCallback((): void => {
    if (!template || isFinishing || isLocked) return;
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
        // F98: Still offline / transient backlog — queue finish, lock editing, show "Finish waiting to send"
        enqueueOp({ type: "finish", payload: finishPayload });
        if (mountedRef.current) setFinishPending(true);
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
          if (mountedRef.current) setFinishPending(true);
          scheduleBoundedRetry();
        } else if (err instanceof MeetingApiError) {
          parkPendingOp(newPendingOp({ type: "finish", payload: finishPayload }), err, client.serverNow().toISOString());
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
    isLocked,
    navigate,
    newPendingOp,
    queryClient,
    runId,
    scheduleBoundedRetry,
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
        await leaveDeletedRun();
      } catch (err) {
        if (err instanceof MeetingApiError && err.isNotFound) {
          await leaveDeletedRun();
        } else if (err instanceof MeetingApiError && err.isTransient) {
          if (err.isNetwork && mountedRef.current) setIsOffline(true);
          enqueueOp({ type: "cancel" });
          scheduleBoundedRetry();
        } else if (err instanceof MeetingApiError) {
          parkPendingOp(newPendingOp({ type: "cancel" }), err, client.serverNow().toISOString());
          syncQueueStateFromStorage();
        }
        if (mountedRef.current) setIsDeleting(false);
      }
    })();
  }, [
    client,
    enqueueOp,
    isDeleting,
    leaveDeletedRun,
    newPendingOp,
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
      const dismissed = listParkedOps(runId).find((entry) => entry.op.opId === opId)?.op.op;
      dismissParkedOp(opId);
      if (dismissed?.type === "note") {
        setLocalNotes((prev) => prev.filter((note) => note.id !== dismissed.noteId));
      }
      syncQueueStateFromStorage();
    },
    [runId, syncQueueStateFromStorage],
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
    flushDebouncedNotesToQueue();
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
        syncQueueStateFromStorage();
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
    flushDebouncedNotesToQueue,
    queryClient,
    runId,
    syncQueueStateFromStorage,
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
      finishPending={effectiveFinishPending}
      deletePending={deletePending}
      isFinishing={isFinishing}
      isDeleting={isDeleting}
      syncStatus={syncStatus}
      storageWarning={storageWarning}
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
