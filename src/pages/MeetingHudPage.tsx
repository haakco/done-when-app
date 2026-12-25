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
  createBrowserMeetingClient,
  enqueuePendingOp,
  flushPendingOps,
  listPendingOps,
  loadNoteDrafts,
  meetingQueryKeys,
  saveNoteDraft,
  useMeetingRun,
  type AppendEventItemDto,
  type RunSnapshotDto,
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
import {
  DONE_ROW_PATH,
  computeSyncStatus,
  createClientId,
  deriveRatingsByPath,
} from "../components/hud/hud-helpers";
import "../styles/hud.css";

const NOTE_DEBOUNCE_MS = 400;

function mergeNotesWithDrafts(
  runId: string,
  serverNotes: readonly RunNote[],
  localNotes: readonly RunNote[],
): RunNote[] {
  const byKey = new Map<string, RunNote>();
  const noteKey = (note: { id: string; path: string | null; kind: string }) =>
    note.kind === "item" && note.path ? `item:${note.path}` : `id:${note.id}`;

  for (const n of serverNotes) {
    byKey.set(noteKey(n), n);
  }
  for (const draft of loadNoteDrafts(runId)) {
    byKey.set(
      noteKey({ id: draft.noteId, path: draft.path, kind: draft.kind }),
      {
        id: draft.noteId,
        runId: draft.runId,
        path: draft.path,
        kind: draft.kind,
        body: draft.body,
        revision: draft.revision,
        updatedAt: draft.updatedAt,
      },
    );
  }
  for (const n of localNotes) {
    byKey.set(noteKey(n), n);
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
  const [isFinishing, setIsFinishing] = useState(false);
  const [isDeleting, setIsDeleting] = useState(false);

  const [localEvents, setLocalEvents] = useState<TimingEvent[]>([]);
  const [localNotes, setLocalNotes] = useState<RunNote[]>([]);
  const [localRollCall, setLocalRollCall] = useState<RollCallData | null>(null);
  const [localRatings, setLocalRatings] = useState<
    Record<string, Record<string, number | null>>
  >({});
  const [activePath, setActivePath] = useState<string | null>(() => {
    return snapshot.run.activePath ?? getLastActivated(snapshot.events);
  });

  const noteTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(
    new Map(),
  );
  const noteRevRef = useRef<Map<string, number>>(new Map());
  const rollCallRevRef = useRef<number>(snapshot.rollCall?.revision ?? 0);

  useEffect(() => {
    const timers = noteTimersRef.current;
    return () => {
      for (const timer of timers.values()) {
        clearTimeout(timer);
      }
      timers.clear();
    };
  }, []);

  useEffect(() => {
    const interval = setInterval(() => {
      setNowMs(client.serverNow().getTime());
    }, 1000);
    return () => {
      clearInterval(interval);
    };
  }, [client]);

  const flushQueue = useCallback(async (): Promise<void> => {
    if (listPendingOps(runId).length === 0) return;
    try {
      const result = await flushPendingOps(client, runId);
      setPendingCount(result.remaining);
      if (result.flushed > 0) {
        setIsOffline(false);
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.run(runId),
        });
      }
    } catch (err) {
      if (err instanceof MeetingApiError && err.isNetwork) {
        setIsOffline(true);
      }
      setPendingCount(listPendingOps(runId).length);
    }
  }, [client, queryClient, runId]);

  useEffect(() => {
    let active = true;
    const initial = listPendingOps(runId);
    if (initial.length > 0) {
      void flushPendingOps(client, runId)
        .then(async (result) => {
          if (!active) return;
          setPendingCount(result.remaining);
          if (result.flushed > 0) {
            setIsOffline(false);
            await queryClient.invalidateQueries({
              queryKey: meetingQueryKeys.run(runId),
            });
          }
        })
        .catch((err: unknown) => {
          if (!active) return;
          if (err instanceof MeetingApiError && err.isNetwork) {
            setIsOffline(true);
          }
          setPendingCount(listPendingOps(runId).length);
        });
    }

    function handleOnline(): void {
      setIsOffline(false);
      void flushQueue();
    }
    function handleOffline(): void {
      setIsOffline(true);
    }
    window.addEventListener("online", handleOnline);
    window.addEventListener("offline", handleOffline);
    return () => {
      active = false;
      window.removeEventListener("online", handleOnline);
      window.removeEventListener("offline", handleOffline);
    };
  }, [client, flushQueue, queryClient, runId]);

  const parsedTemplate = useMemo<MeetingTemplate | null>(() => {
    const parsed = parseMeetingYaml(snapshot.run.resolvedTemplateYaml);
    return parsed.ok ? parsed.template : null;
  }, [snapshot.run.resolvedTemplateYaml]);

  const rollCall = useMemo<RollCallData>(() => {
    if (localRollCall) return localRollCall;
    if (snapshot.rollCall) return snapshot.rollCall.data;
    const original = parsedTemplate?.participants ?? [];
    return { original, present: original, additional: [] };
  }, [localRollCall, parsedTemplate, snapshot.rollCall]);

  const template = useMemo<MeetingTemplate | null>(() => {
    if (!parsedTemplate) return null;
    return applyingRollCall(parsedTemplate, rollCall, runId);
  }, [parsedTemplate, rollCall, runId]);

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
    return mergeNotesWithDrafts(runId, serverNotes, localNotes);
  }, [localNotes, runId, snapshot.notes]);

  const ratings = useMemo(() => {
    const merged = deriveRatingsByPath(snapshot.ratings);
    for (const [path, bucket] of Object.entries(localRatings)) {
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
  }, [localRatings, snapshot.ratings]);

  const sendEvents = useCallback(
    async (items: readonly AppendEventItemDto[]): Promise<void> => {
      if (items.length === 0) return;
      const optimistic: TimingEvent[] = items.map((item) => ({
        id: item.id,
        runId,
        path: item.path,
        eventType: item.eventType,
        timestamp: item.timestamp,
      }));
      setLocalEvents((prev) => [...prev, ...optimistic]);
      setIsSaving(true);
      try {
        await client.appendEvents(runId, items);
        setIsOffline(false);
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.run(runId),
        });
      } catch (err) {
        if (err instanceof MeetingApiError && err.isNetwork) {
          setIsOffline(true);
          enqueuePendingOp({
            opId: createClientId(),
            runId,
            createdAt: client.serverNow().toISOString(),
            op: { type: "events", events: items },
          });
          setPendingCount(listPendingOps(runId).length);
        }
      } finally {
        setIsSaving(false);
      }
    },
    [client, queryClient, runId],
  );

  const handleActivePathChange = useCallback(
    (nextPath: string, prevPath: string | null): void => {
      setActivePath(nextPath);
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
      void sendEvents(batch);
    },
    [client, sendEvents, snapshot.run.completedAt],
  );

  const handleToggleComplete = useCallback(
    (path: string, nextCompleted: boolean): void => {
      if (snapshot.run.completedAt) return;
      const ts = client.serverNow().toISOString();
      void sendEvents([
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
      const existing = notes.find(
        (entry) => entry.kind === "item" && entry.path === path,
      );
      const noteId = existing?.id ?? `note-${path.replace(/[^a-z0-9-]/gi, "-")}`;
      const baseRev = noteRevRef.current.get(noteId) ?? existing?.revision ?? 0;
      const nextRev = baseRev + 1;
      noteRevRef.current.set(noteId, nextRev);
      const updatedAt = client.serverNow().toISOString();

      saveNoteDraft({
        runId,
        noteId,
        path,
        kind: "item",
        body,
        revision: nextRev,
        updatedAt,
      });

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
        const payload = {
          path,
          kind: "item" as const,
          body,
          revision: nextRev,
        };
        setIsSaving(true);
        client
          .upsertNote(runId, noteId, payload)
          .then(() => {
            clearNoteDraft(runId, noteId);
            setIsOffline(false);
          })
          .catch((err: unknown) => {
            if (err instanceof MeetingApiError && err.isNetwork) {
              setIsOffline(true);
              enqueuePendingOp({
                opId: createClientId(),
                runId,
                createdAt: client.serverNow().toISOString(),
                op: { type: "note", noteId, payload },
              });
              setPendingCount(listPendingOps(runId).length);
            }
          })
          .finally(() => {
            setIsSaving(false);
          });
      }, NOTE_DEBOUNCE_MS);
      noteTimersRef.current.set(noteId, timer);
    },
    [client, notes, runId, snapshot.run.completedAt],
  );

  const handleAddSpinOff = useCallback(
    (path: string | null, body: string): void => {
      if (snapshot.run.completedAt) return;
      const noteId = createClientId();
      const updatedAt = client.serverNow().toISOString();
      const payload = {
        path: path ?? undefined,
        kind: "spin-off" as const,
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
      setIsSaving(true);
      client
        .upsertNote(runId, noteId, payload)
        .then(() => {
          setIsOffline(false);
          return queryClient.invalidateQueries({
            queryKey: meetingQueryKeys.run(runId),
          });
        })
        .catch((err: unknown) => {
          if (err instanceof MeetingApiError && err.isNetwork) {
            setIsOffline(true);
            enqueuePendingOp({
              opId: createClientId(),
              runId,
              createdAt: updatedAt,
              op: { type: "note", noteId, payload },
            });
            setPendingCount(listPendingOps(runId).length);
          }
        })
        .finally(() => {
          setIsSaving(false);
        });
    },
    [client, queryClient, runId, snapshot.run.completedAt],
  );

  const handleRollCallChange = useCallback(
    (next: RollCallData, fallback: FallbackTransition | null): void => {
      if (snapshot.run.completedAt) return;
      setLocalRollCall(next);
      const nextRev = rollCallRevRef.current + 1;
      rollCallRevRef.current = nextRev;
      const payload = { data: next, revision: nextRev };

      setIsSaving(true);
      client
        .upsertRollCall(runId, payload)
        .then(() => {
          setIsOffline(false);
        })
        .catch((err: unknown) => {
          if (err instanceof MeetingApiError && err.isNetwork) {
            setIsOffline(true);
            enqueuePendingOp({
              opId: createClientId(),
              runId,
              createdAt: client.serverNow().toISOString(),
              op: { type: "rollCall", payload },
            });
            setPendingCount(listPendingOps(runId).length);
          }
        })
        .finally(() => {
          setIsSaving(false);
        });

      if (fallback) {
        const ts = client.serverNow().toISOString();
        setActivePath(fallback.activatedPath);
        void sendEvents([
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
      }
    },
    [client, runId, sendEvents, snapshot.run.completedAt],
  );

  const handleRatingChange = useCallback(
    (path: string, participant: string, score: number | null): void => {
      if (snapshot.run.completedAt) return;
      setLocalRatings((prev) => ({
        ...prev,
        [path]: {
          ...(prev[path] ?? {}),
          [participant]: score,
        },
      }));
      const update = [{ path, participant, score }];
      setIsSaving(true);
      client
        .updateRatings(runId, update)
        .then(() => {
          setIsOffline(false);
        })
        .catch((err: unknown) => {
          if (err instanceof MeetingApiError && err.isNetwork) {
            setIsOffline(true);
            enqueuePendingOp({
              opId: createClientId(),
              runId,
              createdAt: client.serverNow().toISOString(),
              op: { type: "ratings", ratings: update },
            });
            setPendingCount(listPendingOps(runId).length);
          }
        })
        .finally(() => {
          setIsSaving(false);
        });
    },
    [client, runId, snapshot.run.completedAt],
  );

  const handleFinish = useCallback((): void => {
    if (!template || isFinishing || snapshot.run.completedAt) return;
    setIsFinishing(true);
    const completedAtMs = client.serverNow().getTime();
    const startedAtMs = Date.parse(snapshot.run.startedAt);
    const summary = buildFinishSummary(
      template,
      events,
      startedAtMs,
      completedAtMs,
    );
    client
      .finishRun(runId, {
        completedAt: new Date(completedAtMs).toISOString(),
        summary,
      })
      .then(async () => {
        await Promise.all([
          queryClient.invalidateQueries({
            queryKey: meetingQueryKeys.run(runId),
          }),
          queryClient.invalidateQueries({
            queryKey: meetingQueryKeys.library(),
          }),
        ]);
        await navigate(`/meet/summary/${encodeURIComponent(runId)}`);
      })
      .catch(() => {
        setIsFinishing(false);
      });
  }, [
    client,
    events,
    isFinishing,
    navigate,
    queryClient,
    runId,
    snapshot.run.completedAt,
    snapshot.run.startedAt,
    template,
  ]);

  const handleConfirmCancel = useCallback((): void => {
    if (isDeleting) return;
    setIsDeleting(true);
    client
      .deleteRun(runId)
      .then(async () => {
        queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
        await queryClient.invalidateQueries({
          queryKey: meetingQueryKeys.library(),
        });
        await navigate("/meet");
      })
      .catch(() => {
        setIsDeleting(false);
      });
  }, [client, isDeleting, navigate, queryClient, runId]);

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
      desktopBridge={desktopBridge}
    />
  );
}

export interface MeetingHudPageProps {
  readonly watchChannel?: UseChannelOptions<RunSnapshotDto>["watchChannel"];
  readonly client?: MeetingHudApiClient;
  readonly desktopBridge?: DesktopBridge | null;
}

export function MeetingHudPage({
  watchChannel,
  client: providedClient,
  desktopBridge,
}: MeetingHudPageProps = {}) {
  const { runId } = useParams<{ runId: string }>();
  const queryClient = useQueryClient();
  const client = useMemo(
    () => providedClient ?? createBrowserMeetingClient(),
    [providedClient],
  );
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

export default MeetingHudPage;
