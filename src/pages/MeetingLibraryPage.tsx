import { useQueryClient } from "@tanstack/react-query";
import { type ChangeEvent, type SubmitEvent, useEffect, useMemo, useState } from "react";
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
  type DesktopSessionInfo,
} from "../components/desktop/desktop-bridge";
import { createClientId } from "../components/hud/hud-helpers";
import {
  createBrowserMeetingClient,
  getOrMintOwnerToken,
  loadStoredOwnerToken,
  meetingQueryKeys,
  useMeetingLibrary,
  useMeetingMutations,
  type LibraryTypeSummaryDto,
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

interface EditableBlock extends QuickMeetingBlock {
  readonly key: string;
}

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

function createBlockKey(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `block-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}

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

function initialBlocks(): EditableBlock[] {
  return [
    { key: "block-open", title: "Opening", minutes: 5 },
    { key: "block-main", title: "Main topic", minutes: 15 },
    { key: "block-wrap", title: "Wrap-up", minutes: 5 },
  ];
}

interface QuickCreateFormProps {
  readonly isPending: boolean;
  readonly error: string | null;
  readonly onSubmit: (title: string, blocks: readonly QuickMeetingBlock[]) => Promise<void>;
}

function QuickCreateForm({ isPending, error, onSubmit }: QuickCreateFormProps) {
  const [title, setTitle] = useState("");
  const [blocks, setBlocks] = useState<EditableBlock[]>(() => initialBlocks());
  const [validationError, setValidationError] = useState<string | null>(null);

  const totalMinutes = blocks.reduce(
    (sum, block) => sum + (Number.isFinite(block.minutes) ? Math.max(0, Math.round(block.minutes)) : 0),
    0,
  );

  function updateBlock(key: string, patch: Partial<QuickMeetingBlock>): void {
    setBlocks((prev) =>
      prev.map((block) => (block.key === key ? { ...block, ...patch } : block)),
    );
  }

  function removeBlock(key: string): void {
    setBlocks((prev) => (prev.length <= 1 ? prev : prev.filter((block) => block.key !== key)));
  }

  function addBlock(): void {
    setBlocks((prev) => [...prev, { key: createBlockKey(), title: "", minutes: 5 }]);
  }

  function handleSubmit(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const trimmedTitle = title.trim();
    if (!trimmedTitle) {
      setValidationError("Enter a meeting title before creating it.");
      return;
    }
    const cleanBlocks = blocks.map((block, index) => ({
      title: block.title.trim() || `Block ${index + 1}`,
      minutes: Number.isFinite(block.minutes) && block.minutes > 0 ? Math.round(block.minutes) : 1,
    }));
    setValidationError(null);
    void onSubmit(trimmedTitle, cleanBlocks);
  }

  const displayError = validationError ?? error;

  return (
    <form className="form" onSubmit={handleSubmit} noValidate>
      <div className="field">
        <label htmlFor="quick-meeting-title">Meeting title</label>
        <input
          id="quick-meeting-title"
          type="text"
          value={title}
          onChange={(e) => { setTitle(e.target.value); }}
          placeholder="Weekly sync"
          aria-invalid={validationError ? "true" : undefined}
          aria-describedby={displayError ? "quick-create-error" : undefined}
        />
      </div>

      <div className="meeting-quick-blocks">
        {blocks.map((block, index) => (
          <div className="meeting-quick-block" key={block.key}>
            <div className="field">
              <label htmlFor={`quick-block-title-${block.key}`}>Block {index + 1} title</label>
              <input
                id={`quick-block-title-${block.key}`}
                type="text"
                value={block.title}
                onChange={(e) => { updateBlock(block.key, { title: e.target.value }); }}
                placeholder={`Block ${index + 1}`}
              />
            </div>
            <div className="field">
              <label htmlFor={`quick-block-min-${block.key}`}>Minutes</label>
              <input
                id={`quick-block-min-${block.key}`}
                type="number"
                min={1}
                step={1}
                className="numeric"
                value={block.minutes}
                onChange={(e) => {
                  const parsed = Number.parseInt(e.target.value, 10);
                  updateBlock(block.key, { minutes: Number.isNaN(parsed) ? 0 : parsed });
                }}
              />
            </div>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => { removeBlock(block.key); }}
              disabled={blocks.length <= 1}
              aria-label={`Remove block ${index + 1}`}
            >
              Remove
            </button>
          </div>
        ))}
      </div>

      <div className="button-row">
        <button type="button" className="button" onClick={addBlock}>
          Add block
        </button>
        <button type="submit" className="button button--primary" disabled={isPending}>
          {isPending ? "Creating…" : `Create meeting (${totalMinutes > 0 ? totalMinutes : 15} min)`}
        </button>
      </div>

      {displayError ? (
        <p id="quick-create-error" className="field__error" role="alert">
          {displayError}
        </p>
      ) : null}
    </form>
  );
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
}

export function MeetingLibraryPage({
  desktopBridge: providedDesktopBridge,
}: MeetingLibraryPageProps = {}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const client = useMemo(() => createBrowserMeetingClient(), []);
  const desktopBridge = useMemo<DesktopBridge | null>(() => {
    if (providedDesktopBridge !== undefined) return providedDesktopBridge;
    return isTauriDesktop() ? createDesktopBridge() : null;
  }, [providedDesktopBridge]);
  const libraryQuery = useMeetingLibrary(client);
  const { saveType } = useMeetingMutations(client);

  const [quickError, setQuickError] = useState<string | null>(null);
  const [importErrors, setImportErrors] = useState<readonly TemplateParseError[]>([]);
  const [importStatus, setImportStatus] = useState<string | null>(null);
  const [tokenError, setTokenError] = useState<string | null>(null);

  const [desktopSession, setDesktopSession] = useState<DesktopSessionInfo | null>(null);
  const [desktopBusy, setDesktopBusy] = useState(false);
  const [desktopError, setDesktopError] = useState<string | null>(null);
  const [actionsOpen, setActionsOpen] = useState(false);
  const [onlyWillAsk, setOnlyWillAsk] = useState(false);
  const [actionStore, setActionStore] = useState<ActionRuleStore>({
    allowEverything: false,
    rules: [],
  });
  const [actionSources, setActionSources] = useState<readonly ActionInventorySource[]>([]);

  useEffect(() => {
    if (!desktopBridge) return undefined;
    let active = true;
    void desktopBridge
      .getDesktopSession()
      .then((session) => {
        if (!active) return;
        setDesktopSession(session);
        setDesktopError(null);
      })
      .catch((err: unknown) => {
        if (!active) return;
        setDesktopError(
          err instanceof Error ? err.message : "Could not load desktop session.",
        );
      });
    return () => {
      active = false;
    };
  }, [desktopBridge]);

  useEffect(() => {
    let active = true;
    if (loadStoredOwnerToken()) return undefined;
    void getOrMintOwnerToken(client)
      .then(() => {
        if (!active) return;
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
    if (!client.getOwnerToken()) {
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

  const library = libraryQuery.data;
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

      {libraryQuery.isPending ? (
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
        <QuickCreateForm
          isPending={saveType.isPending}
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

export default MeetingLibraryPage;
