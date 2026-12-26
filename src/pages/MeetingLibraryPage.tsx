import { useQueryClient } from "@tanstack/react-query";
import { type ChangeEvent, type SubmitEvent, useCallback, useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { ActionsListModal } from "../components/desktop/ActionsListModal";
import {
  buildActionsInventory,
  createDesktopBridge,
  exactPatternForSpec,
  isTauriDesktop,
  type ActionInventoryItem,
  type ActionInventorySource,
  type ActionRuleStore,
  type DesktopBridge,
  type DesktopLocalLibrary,
  type DesktopSessionInfo,
} from "../components/desktop/desktop-bridge";
import { QuickCreateMeetingForm } from "../components/hud/QuickCreateMeetingForm";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import { createClientId } from "../components/hud/hud-helpers";
import {
  MeetingHudApiClient,
  getOrMintOwnerToken,
  loadStoredOwnerToken,
  meetingQueryKeys,
  useMeetingLibrary,
  useMeetingMutations,
  type LibraryTypeSummaryDto,
  type LibraryViewDto,
  type RunSummaryDto,
} from "../data/meeting-hud-api";
import {
  buildQuickMeetingYaml,
  fmtMs,
  parseMeetingYaml,
  type QuickMeetingBlock,
  type TemplateParseError,
} from "../lib/meeting-hud-core";
import "../styles/meeting-paper.css";

const DEFAULT_STARTER_YAML = `title: New Meeting
durationMinutes: 30
sections:
  - slug: check-in
    title: Check-in
    weight: 1
  - slug: agenda
    title: Agenda
    weight: 4
  - slug: wrap-up
    title: Wrap-up
    weight: 1
`;

function formatDateTime(iso: string): string {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return iso;
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(ms));
}

function formatSeconds(seconds: number | undefined): string {
  if (seconds === undefined || !Number.isFinite(seconds)) return "—";
  return fmtMs(Math.max(0, seconds) * 1000);
}

function localLibraryToViewDto(local: DesktopLocalLibrary): LibraryViewDto {
  const runs: RunSummaryDto[] = local.runs.map((run) => ({
    id: run.id,
    templateId: run.templateId,
    templateHash: run.templateHash,
    startedAt: run.startedAt,
    durationMinutes: run.durationMinutes,
    ...(run.completedAt ? { completedAt: run.completedAt } : {}),
    changeSeq: run.changeSeq,
    ...(run.finishSummary ? { finishSummary: run.finishSummary } : {}),
  }));
  const unfinished = runs
    .filter((run) => !run.completedAt)
    .sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt));
  const completed = runs
    .filter((run) => Boolean(run.completedAt))
    .sort(
      (a, b) =>
        Date.parse(b.completedAt ?? b.startedAt) -
        Date.parse(a.completedAt ?? a.startedAt),
    );
  const current =
    (local.latestRunId
      ? unfinished.find((run) => run.id === local.latestRunId)
      : undefined) ?? unfinished[0];
  const types: LibraryTypeSummaryDto[] = local.types.map((t) => {
    const forType = runs.filter((r) => r.templateId === t.id);
    const done = forType.filter((r) => Boolean(r.completedAt));
    const active = forType.filter((r) => !r.completedAt);
    return {
      id: t.id,
      title: t.title,
      version: t.version,
      contentHash: t.contentHash,
      deleted: false,
      runCount: forType.length,
      unfinishedCount: active.length,
      completedCount: done.length,
      averageSectionElapsedSeconds: {},
    };
  });
  return {
    ...(local.latestRunId ? { latestRunId: local.latestRunId } : {}),
    ...(current ? { current } : {}),
    unfinished,
    completed,
    types,
    serverTime: new Date().toISOString(),
  };
}

interface TypeCardProps {
  readonly item: LibraryTypeSummaryDto;
}

function MeetingTypeCard({ item }: TypeCardProps) {
  const sectionEntries = Object.entries(item.averageSectionElapsedSeconds);
  return (
    <li className="meeting-type-card">
      <h3 className="meeting-type-card__title">
        <Link to={`/meet/types/${encodeURIComponent(item.id)}`}>{item.title}</Link>
        {item.deleted ? <span className="muted small"> (deleted)</span> : null}
      </h3>
      <ul className="meeting-stats">
        <li>
          {item.runCount} {item.runCount === 1 ? "run" : "runs"}
        </li>
        <li>{item.completedCount} completed</li>
        {item.unfinishedCount > 0 ? <li>{item.unfinishedCount} active</li> : null}
        {item.averageActualDurationSeconds !== undefined ? (
          <li>Avg {formatSeconds(item.averageActualDurationSeconds)}</li>
        ) : null}
      </ul>
      {sectionEntries.length > 0 ? (
        <dl className="meeting-section-averages">
          {sectionEntries.map(([slug, avgSec]) => (
            <div className="meeting-section-averages__row" key={slug}>
              <dt>{slug}</dt>
              <dd>{formatSeconds(avgSec)}</dd>
            </div>
          ))}
        </dl>
      ) : null}
    </li>
  );
}

function RunRow({
  run,
  title,
  actionLabel,
  actionTo,
}: {
  readonly run: RunSummaryDto;
  readonly title: string;
  readonly actionLabel: string;
  readonly actionTo: string;
}) {
  return (
    <li className="meeting-list__item">
      <div className="meeting-list__meta">
        <strong>{title}</strong>
        <span className="muted small numeric">
          {formatDateTime(run.completedAt ?? run.startedAt)} · Planned {run.durationMinutes}m
          {run.finishSummary ? ` · Actual ${formatSeconds(run.finishSummary.actualDurationSeconds)}` : ""}
        </span>
      </div>
      <Link className="button" to={actionTo}>
        {actionLabel}
      </Link>
    </li>
  );
}

export interface MeetingLibraryPageProps {
  readonly desktopBridge?: DesktopBridge | null;
  readonly client?: MeetingHudApiClient;
}

function MeetingLibraryPageContent({
  client,
  desktopBridge: providedDesktopBridge,
}: {
  readonly client: MeetingHudApiClient;
  readonly desktopBridge?: DesktopBridge | null | undefined;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const desktopBridge = useMemo<DesktopBridge | null>(() => {
    if (providedDesktopBridge !== undefined) return providedDesktopBridge;
    return isTauriDesktop() ? createDesktopBridge() : null;
  }, [providedDesktopBridge]);
  // Gate /api/v1/library until Bearer or anonymous owner token is present so first visit never logs a 401.
  const [ownerTokenReady, setOwnerTokenReady] = useState(
    () => client.hasBearerAuth() || Boolean(client.getOwnerToken() || loadStoredOwnerToken()),
  );
  const authReady =
    ownerTokenReady || client.hasBearerAuth() || Boolean(client.getOwnerToken());
  const libraryQuery = useMeetingLibrary(client, authReady);
  const { saveType } = useMeetingMutations(client);

  const [quickError, setQuickError] = useState<string | null>(null);
  const [importErrors, setImportErrors] = useState<readonly TemplateParseError[]>([]);
  const [importStatus, setImportStatus] = useState<string | null>(null);
  const [tokenError, setTokenError] = useState<string | null>(null);

  const [desktopSession, setDesktopSession] = useState<DesktopSessionInfo | null>(null);
  const [desktopLocalLibrary, setDesktopLocalLibrary] = useState<DesktopLocalLibrary | null>(null);
  const [desktopBusy, setDesktopBusy] = useState(false);
  const [desktopSyncBusy, setDesktopSyncBusy] = useState(false);
  const [desktopStatus, setDesktopStatus] = useState<string | null>(null);
  const [desktopError, setDesktopError] = useState<string | null>(null);
  const [hostFormOpen, setHostFormOpen] = useState(false);
  const [hostDraft, setHostDraft] = useState("");
  const [workspaceFormOpen, setWorkspaceFormOpen] = useState(false);
  const [workspacePath, setWorkspacePath] = useState("");
  const [actionsOpen, setActionsOpen] = useState(false);
  const [onlyWillAsk, setOnlyWillAsk] = useState(false);
  const [actionStore, setActionStore] = useState<ActionRuleStore>({
    allowEverything: false,
    rules: [],
  });
  const [actionSources, setActionSources] = useState<readonly ActionInventorySource[]>([]);

  const refreshDesktopLocalLibrary = useCallback(async (): Promise<void> => {
    if (!desktopBridge?.getLocalLibrary) return;
    try {
      const local = await desktopBridge.getLocalLibrary();
      setDesktopLocalLibrary(local);
    } catch {
      // Keep remote library view if local SQLite cache is unavailable.
    }
  }, [desktopBridge]);

  useEffect(() => {
    if (!desktopBridge) return undefined;
    let active = true;
    void desktopBridge
      .getDesktopSession()
      .then((session) => {
        if (!active) return;
        setDesktopSession(session);
        setHostDraft(session.host);
        setDesktopError(null);
      })
      .catch((err: unknown) => {
        if (!active) return;
        setDesktopError(
          err instanceof Error ? err.message : "Could not load desktop session.",
        );
      });
    if (desktopBridge.getLocalLibrary) {
      void desktopBridge
        .getLocalLibrary()
        .then((local) => {
          if (!active) return;
          setDesktopLocalLibrary(local);
        })
        .catch(() => undefined);
    }
    return () => {
      active = false;
    };
  }, [desktopBridge]);

  useEffect(() => {
    let active = true;
    if (client.hasBearerAuth()) return undefined;
    const existing = client.getOwnerToken() ?? loadStoredOwnerToken();
    if (existing) {
      client.setOwnerToken(existing);
      return undefined;
    }
    void getOrMintOwnerToken(client)
      .then(() => {
        if (!active) return;
        setOwnerTokenReady(true);
        void queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
      })
      .catch((err: unknown) => {
        if (!active) return;
        setTokenError(
          err instanceof Error ? err.message : "Could not initialize a browser owner token.",
        );
      });
    return () => {
      active = false;
    };
  }, [client, queryClient]);

  async function saveAndOpenType(title: string, yamlContent: string): Promise<void> {
    if (!client.hasBearerAuth() && !client.getOwnerToken()) {
      await getOrMintOwnerToken(client);
    }
    const id = crypto.randomUUID();
    const saved = await saveType.mutateAsync({
      id,
      payload: { title, yamlContent },
    });
    void navigate(`/meet/types/${encodeURIComponent(saved.type.id)}`);
  }

  async function handleQuickCreate(
    title: string,
    blocks: readonly QuickMeetingBlock[],
  ): Promise<void> {
    setQuickError(null);
    const yamlContent = buildQuickMeetingYaml(title, blocks);
    try {
      await saveAndOpenType(title, yamlContent);
    } catch (err) {
      setQuickError(err instanceof Error ? err.message : "Could not save meeting type.");
    }
  }

  async function handleImportFile(event: ChangeEvent<HTMLInputElement>): Promise<void> {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (!file) return;
    setImportErrors([]);
    setImportStatus(null);
    try {
      const yamlText = await file.text();
      const parsed = parseMeetingYaml(yamlText);
      if (!parsed.ok) {
        setImportErrors(parsed.errors);
        return;
      }
      setImportStatus(`Importing "${parsed.template.title}"…`);
      await saveAndOpenType(parsed.template.title, yamlText);
    } catch (err) {
      setImportStatus(null);
      setImportErrors([
        {
          line: 1,
          column: 1,
          message: err instanceof Error ? err.message : "Could not read or import YAML file.",
        },
      ]);
    }
  }

  async function handleNewBlankYaml(): Promise<void> {
    setImportErrors([]);
    setImportStatus("Creating blank YAML template…");
    try {
      await saveAndOpenType("New Meeting", DEFAULT_STARTER_YAML);
    } catch (err) {
      setImportStatus(null);
      setImportErrors([
        {
          line: 1,
          column: 1,
          message: err instanceof Error ? err.message : "Could not create blank YAML template.",
        },
      ]);
    }
  }

  const fallbackLocalLibrary = useMemo(
    () => (desktopLocalLibrary ? localLibraryToViewDto(desktopLocalLibrary) : undefined),
    [desktopLocalLibrary],
  );
  const library = libraryQuery.data ?? (libraryQuery.isError ? fallbackLocalLibrary : undefined);
  const showingOfflineCache = !libraryQuery.data && Boolean(fallbackLocalLibrary);
  const typeTitles = useMemo(() => {
    const map = new Map<string, string>();
    for (const item of library?.types ?? []) {
      map.set(item.id, item.title);
    }
    return map;
  }, [library?.types]);

  const inventory = useMemo(
    () => buildActionsInventory(actionSources, actionStore, onlyWillAsk),
    [actionSources, actionStore, onlyWillAsk],
  );

  async function handleDesktopAuthToggle(): Promise<void> {
    if (!desktopBridge || !desktopSession || desktopBusy) return;
    setDesktopBusy(true);
    setDesktopError(null);
    try {
      const next = desktopSession.signedIn
        ? await desktopBridge.desktopSignOut()
        : await desktopBridge.desktopSignIn();
      setDesktopSession(next);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
      ]);
    } catch (err) {
      setDesktopError(
        err instanceof Error
          ? err.message
          : desktopSession.signedIn
            ? "Could not sign out."
            : "Could not sign in.",
      );
    } finally {
      setDesktopBusy(false);
    }
  }

  async function handleDesktopSyncNow(): Promise<void> {
    if (!desktopBridge?.syncLocalNow || desktopSyncBusy) return;
    setDesktopSyncBusy(true);
    setDesktopError(null);
    setDesktopStatus(null);
    try {
      const report = await desktopBridge.syncLocalNow();
      if (report.lastError) {
        setDesktopError(report.lastError);
      } else if (!report.online) {
        setDesktopStatus(
          `Offline — ${report.remaining} local ${report.remaining === 1 ? "change" : "changes"} pending.`,
        );
      } else {
        setDesktopStatus(
          report.flushed > 0
            ? `Synced ${report.flushed} ${report.flushed === 1 ? "change" : "changes"}.`
            : "Up to date.",
        );
      }
      await Promise.all([
        refreshDesktopLocalLibrary(),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
      ]);
    } catch (err) {
      setDesktopError(
        err instanceof Error ? err.message : "Could not sync local changes.",
      );
    } finally {
      setDesktopSyncBusy(false);
    }
  }

  async function handleDesktopSwitchHost(event: SubmitEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (!desktopBridge?.setDesktopHost || desktopBusy) return;
    const trimmed = hostDraft.trim();
    if (!trimmed) {
      setDesktopError("Enter a host URL.");
      return;
    }
    setDesktopBusy(true);
    setDesktopError(null);
    setDesktopStatus(null);
    try {
      const next = await desktopBridge.setDesktopHost(trimmed);
      setDesktopSession(next);
      setHostDraft(next.host);
      setHostFormOpen(false);
      setDesktopStatus(`Switched host to ${next.host}.`);
      await Promise.all([
        refreshDesktopLocalLibrary(),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
      ]);
    } catch (err) {
      setDesktopError(
        err instanceof Error ? err.message : "Could not switch desktop host.",
      );
    } finally {
      setDesktopBusy(false);
    }
  }

  async function handleDesktopImportWorkspace(event: SubmitEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (!desktopBridge || desktopBusy) return;
    const trimmed = workspacePath.trim();
    if (!trimmed) {
      setDesktopError("Enter a workspace folder path.");
      return;
    }
    setDesktopBusy(true);
    setDesktopError(null);
    setDesktopStatus(null);
    try {
      const report = await desktopBridge.importMeetingHudFolder(trimmed);
      const typesCount = report.typesImported ?? 0;
      const runsCount = report.runsImported ?? 0;
      setWorkspaceFormOpen(false);
      setWorkspacePath("");
      setDesktopStatus(
        `Imported ${typesCount} ${typesCount === 1 ? "type" : "types"} and ${runsCount} ${runsCount === 1 ? "run" : "runs"}.`,
      );
      await Promise.all([
        refreshDesktopLocalLibrary(),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
      ]);
    } catch (err) {
      setDesktopError(
        err instanceof Error ? err.message : "Could not import workspace folder.",
      );
    } finally {
      setDesktopBusy(false);
    }
  }

  async function handleOpenActions(): Promise<void> {
    if (!desktopBridge) return;
    setDesktopError(null);
    setActionsOpen(true);
    try {
      const store = await desktopBridge.getActionStore();
      setActionStore(store);
      const types = library?.types ?? [];
      const fetched = await Promise.allSettled(
        types.map((t) => client.getMeetingType(t.id)),
      );
      const sources: ActionInventorySource[] = [];
      for (const res of fetched) {
        if (res.status !== "fulfilled") continue;
        const parsed = parseMeetingYaml(res.value.type.yamlContent);
        if (!parsed.ok) continue;
        sources.push({
          typeId: res.value.type.id,
          typeTitle: res.value.type.title,
          sections: parsed.template.sections,
        });
      }
      setActionSources(sources);
    } catch (err) {
      setDesktopError(
        err instanceof Error ? err.message : "Could not load desktop actions.",
      );
    }
  }

  function saveRuleForItems(
    items: readonly ActionInventoryItem[],
    effect: "allow" | "deny",
  ): void {
    if (!desktopBridge || items.length === 0) return;
    void (async () => {
      try {
        let latest = actionStore;
        for (const item of items) {
          latest = await desktopBridge.saveActionRule({
            id: createClientId(),
            effect,
            pattern: exactPatternForSpec(item.spec),
          });
        }
        setActionStore(latest);
      } catch (err) {
        setDesktopError(
          err instanceof Error ? err.message : "Could not save action rule.",
        );
      }
    })();
  }

  function handleDeleteRule(ruleId: string): void {
    if (!desktopBridge) return;
    void desktopBridge
      .deleteActionRule(ruleId)
      .then((next) => {
        setActionStore(next);
      })
      .catch((err: unknown) => {
        setDesktopError(
          err instanceof Error ? err.message : "Could not delete action rule.",
        );
      });
  }

  function handleSetAllowEverything(enabled: boolean): void {
    if (!desktopBridge) return;
    void desktopBridge
      .setAllowEverything(enabled)
      .then((next) => {
        setActionStore(next);
      })
      .catch((err: unknown) => {
        setDesktopError(
          err instanceof Error ? err.message : "Could not update action setting.",
        );
      });
  }

  const titleFor = (templateId: string): string => typeTitles.get(templateId) ?? "Meeting";
  const currentRun = library?.current;
  const otherUnfinished = (library?.unfinished ?? []).filter((run) => run.id !== currentRun?.id);

  return (
    <div className="meeting-paper">
      {desktopBridge ? (
        <div className="desktop-library-bar" role="region" aria-label="Desktop session">
          <div className="desktop-library-meta">
            <span>{desktopSession ? desktopSession.host : "Connecting…"}</span>
            {desktopSession ? (
              <span
                className={
                  desktopSession.signedIn
                    ? "desktop-badge desktop-badge--allowed"
                    : "desktop-badge desktop-badge--ask"
                }
              >
                {desktopSession.signedIn ? "Signed in" : "Signed out"}
              </span>
            ) : null}
            {desktopLocalLibrary && desktopLocalLibrary.pendingOutboxCount > 0 ? (
              <span className="desktop-badge desktop-badge--ask">
                {desktopLocalLibrary.pendingOutboxCount} pending local
              </span>
            ) : null}
          </div>
          <div className="desktop-btn-row">
            {desktopSession ? (
              <button
                type="button"
                className="desktop-btn desktop-btn--primary"
                disabled={
                  desktopBusy ||
                  (!desktopSession.signedIn && !desktopSession.authAvailable)
                }
                onClick={() => {
                  void handleDesktopAuthToggle();
                }}
              >
                {desktopBusy
                  ? "Working…"
                  : desktopSession.signedIn
                    ? "Sign out"
                    : "Sign in"}
              </button>
            ) : null}
            {desktopBridge.syncLocalNow ? (
              <button
                type="button"
                className="desktop-btn"
                disabled={desktopSyncBusy}
                onClick={() => {
                  void handleDesktopSyncNow();
                }}
              >
                {desktopSyncBusy ? "Syncing…" : "Sync now"}
              </button>
            ) : null}
            <button
              type="button"
              className="desktop-btn"
              onClick={() => {
                setWorkspaceFormOpen((prev) => !prev);
                setHostFormOpen(false);
              }}
            >
              Import workspace…
            </button>
            {desktopBridge.setDesktopHost ? (
              <button
                type="button"
                className="desktop-btn"
                onClick={() => {
                  setHostFormOpen((prev) => !prev);
                  setWorkspaceFormOpen(false);
                }}
              >
                Switch host
              </button>
            ) : null}
            <button
              type="button"
              className="desktop-btn"
              onClick={() => {
                void handleOpenActions();
              }}
            >
              Actions…
            </button>
          </div>
          {hostFormOpen && desktopBridge.setDesktopHost ? (
            <form
              className="desktop-btn-row"
              onSubmit={(e) => {
                void handleDesktopSwitchHost(e);
              }}
            >
              <label htmlFor="desktop-host-input" className="visually-hidden">
                Server host URL
              </label>
              <input
                id="desktop-host-input"
                type="url"
                className="desktop-input"
                placeholder="https://done-when.custd.dev"
                value={hostDraft}
                onChange={(e) => {
                  setHostDraft(e.target.value);
                }}
              />
              <button type="submit" className="desktop-btn desktop-btn--primary" disabled={desktopBusy}>
                Save host
              </button>
              <button
                type="button"
                className="desktop-btn"
                onClick={() => {
                  setHostFormOpen(false);
                }}
              >
                Cancel
              </button>
            </form>
          ) : null}
          {workspaceFormOpen ? (
            <form
              className="desktop-btn-row"
              onSubmit={(e) => {
                void handleDesktopImportWorkspace(e);
              }}
            >
              <label htmlFor="desktop-workspace-input" className="visually-hidden">
                Workspace folder path
              </label>
              <input
                id="desktop-workspace-input"
                type="text"
                className="desktop-input"
                placeholder="/path/to/meeting-hud-folder"
                value={workspacePath}
                onChange={(e) => {
                  setWorkspacePath(e.target.value);
                }}
              />
              <button type="submit" className="desktop-btn desktop-btn--primary" disabled={desktopBusy}>
                Import folder
              </button>
              <button
                type="button"
                className="desktop-btn"
                onClick={() => {
                  setWorkspaceFormOpen(false);
                }}
              >
                Cancel
              </button>
            </form>
          ) : null}
          {desktopStatus ? (
            <p className="desktop-muted" role="status">
              {desktopStatus}
            </p>
          ) : null}
          {desktopError ? (
            <p className="desktop-library-error" role="alert">
              {desktopError}
            </p>
          ) : null}
        </div>
      ) : null}

      <header className="meeting-paper__header">
        <div>
          <h1>Meetings</h1>
          <p className="meeting-paper__subtitle">
            Run timed agendas in the HUD and review finished summaries here.
          </p>
        </div>
        <Link className="button button--quiet" to="/examples/meeting">
          See example
        </Link>
      </header>

      {tokenError ? (
        <div className="notice notice--warn" role="alert">
          <p>Owner setup warning: {tokenError}</p>
        </div>
      ) : null}

      {showingOfflineCache ? (
        <div className="notice notice--warn" role="status">
          <p>Offline — showing local desktop library cache.</p>
        </div>
      ) : null}

      {libraryQuery.isPending && !library ? (
        <p role="status" className="muted">
          Loading meetings…
        </p>
      ) : null}

      {libraryQuery.isError && !library ? (
        <section className="meeting-card meeting-card--warn" aria-labelledby="meetings-error-heading">
          <h2 id="meetings-error-heading">Could not load meetings</h2>
          <p>{libraryQuery.error.message}</p>
          <div className="button-row">
            <button
              type="button"
              className="button button--primary"
              onClick={() => { void libraryQuery.refetch(); }}
            >
              Try again
            </button>
          </div>
        </section>
      ) : null}

      {currentRun ? (
        <section className="meeting-card meeting-card--current" aria-labelledby="current-run-heading">
          <div className="meeting-paper__header">
            <div>
              <h2 id="current-run-heading">Current run</h2>
              <p className="meeting-paper__subtitle numeric">
                {titleFor(currentRun.templateId)} · Started {formatDateTime(currentRun.startedAt)} · Planned{" "}
                {currentRun.durationMinutes}m
              </p>
            </div>
            <span className="badge badge--active">● active</span>
          </div>
          <div className="button-row">
            <Link
              className="button button--primary"
              to={`/meet/run/${encodeURIComponent(currentRun.id)}`}
            >
              Open HUD
            </Link>
          </div>
        </section>
      ) : null}

      {otherUnfinished.length > 0 ? (
        <section className="meeting-card" aria-labelledby="unfinished-runs-heading">
          <h2 id="unfinished-runs-heading">Unfinished runs</h2>
          <ul className="meeting-list">
            {otherUnfinished.map((run) => (
              <RunRow
                key={run.id}
                run={run}
                title={titleFor(run.templateId)}
                actionLabel="Open HUD"
                actionTo={`/meet/run/${encodeURIComponent(run.id)}`}
              />
            ))}
          </ul>
        </section>
      ) : null}

      {library ? (
        <section className="meeting-card" aria-labelledby="meeting-types-heading">
          <h2 id="meeting-types-heading">Meeting types</h2>
          {library.types.length === 0 ? (
            <p className="meeting-empty">
              No meeting types yet. Use Quick create below or import a YAML agenda to get started.
            </p>
          ) : (
            <ul className="meeting-grid">
              {library.types.map((item) => (
                <MeetingTypeCard key={item.id} item={item} />
              ))}
            </ul>
          )}
        </section>
      ) : null}

      {library && library.completed.length > 0 ? (
        <section className="meeting-card" aria-labelledby="completed-runs-heading">
          <h2 id="completed-runs-heading">Completed runs</h2>
          <ul className="meeting-list">
            {library.completed.map((run) => (
              <RunRow
                key={run.id}
                run={run}
                title={titleFor(run.templateId)}
                actionLabel="View summary"
                actionTo={`/meet/summary/${encodeURIComponent(run.id)}`}
              />
            ))}
          </ul>
        </section>
      ) : null}

      <section className="meeting-card" aria-labelledby="quick-create-heading">
        <h2 id="quick-create-heading">Quick create</h2>
        <p className="meeting-paper__subtitle">
          Add a title and timed blocks to build a reusable agenda right away.
        </p>
        <QuickCreateMeetingForm
          titleLabel="Meeting title"
          titlePlaceholder="Weekly sync"
          isSubmitting={saveType.isPending}
          error={quickError}
          onSubmit={handleQuickCreate}
        />

        <details className="more">
          <summary>Import YAML or start from a blank template</summary>
          <div className="form">
            {importErrors.length > 0 ? (
              <div className="meeting-errors" role="alert">
                <p className="meeting-errors__title">Fix these YAML errors and try again:</p>
                <ul className="meeting-errors__list">
                  {importErrors.map((err, idx) => (
                    <li key={`${err.line}:${err.column}:${idx}`}>
                      Line {err.line}, column {err.column}: {err.message}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
            <div className="field">
              <label htmlFor="meeting-yaml-import">Import YAML file (.yaml or .yml)</label>
              <input
                id="meeting-yaml-import"
                className="meeting-file-input"
                type="file"
                accept=".yaml,.yml,text/yaml,text/plain"
                onChange={(e) => { void handleImportFile(e); }}
              />
            </div>
            <div className="button-row">
              <button
                type="button"
                className="button"
                onClick={() => { void handleNewBlankYaml(); }}
                disabled={saveType.isPending}
              >
                New blank YAML type
              </button>
              {importStatus ? (
                <span className="status-line" role="status">
                  {importStatus}
                </span>
              ) : null}
            </div>
          </div>
        </details>
      </section>

      {desktopBridge ? (
        <ActionsListModal
          open={actionsOpen}
          inventory={inventory}
          store={actionStore}
          onlyWillAsk={onlyWillAsk}
          onToggleOnlyWillAsk={setOnlyWillAsk}
          onAllowItem={(item) => {
            saveRuleForItems([item], "allow");
          }}
          onBlockItem={(item) => {
            saveRuleForItems([item], "deny");
          }}
          onBulkAllow={(items) => {
            saveRuleForItems(items, "allow");
          }}
          onDeleteRule={handleDeleteRule}
          onSetAllowEverything={handleSetAllowEverything}
          onClose={() => {
            setActionsOpen(false);
          }}
        />
      ) : null}
    </div>
  );
}

export function MeetingLibraryPage({
  desktopBridge,
  client: providedClient,
}: MeetingLibraryPageProps = {}) {
  return (
    <WithMeetingClient client={providedClient}>
      {(client) => (
        <MeetingLibraryPageContent
          client={client}
          desktopBridge={desktopBridge}
        />
      )}
    </WithMeetingClient>
  );
}

export default MeetingLibraryPage;
