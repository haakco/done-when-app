import { type SubmitEvent, useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { ConfirmPanel } from "../components/ConfirmPanel";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import { getFirstCheckablePath } from "../components/hud/hud-helpers";
import {
  MeetingApiError,
  MeetingHudApiClient,
  getOrMintOwnerToken,
  useMeetingMutations,
  type MeetingTypeDto,
  useMeetingType,
} from "../data/meeting-hud-api";
import { hostStorage } from "../lib/app-host";
import { saveFile } from "../lib/xlsx";
import {
  formatWeight,
  parseMeetingYaml,
  parseMeetingYamlAt,
  slugify,
  type MachineAction,
  type MeetingSection,
  type MeetingTemplate,
} from "../lib/meeting-hud-core";
import "../styles/meeting-paper.css";

function toDateTimeLocalValue(date: Date): string {
  const pad = (n: number): string => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function fromDateTimeLocalValue(value: string): Date | null {
  if (!value) return null;
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? null : parsed;
}

function formatLocalTimestamp(date: Date): string {
  return new Intl.DateTimeFormat(undefined, {
    weekday: "short",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date);
}

function describeMachineAction(action: MachineAction): string {
  if ("shortcut" in action) {
    return `Shortcut: ${action.shortcut}`;
  }
  const args = action.command.args.length > 0 ? ` ${action.command.args.join(" ")}` : "";
  return `Command: ${action.command.program}${args}`;
}

function AgendaPreview({ template }: { readonly template: MeetingTemplate }) {
  const actionSections: readonly MeetingSection[] = template.sections.filter(
    (section) => section.machineAction !== undefined,
  );

  return (
    <div className="meeting-card">
      <h2>Live preview</h2>
      <div className="meeting-list__meta">
        <strong>{template.title}</strong>
        <ul className="meeting-stats">
          <li>Duration: {template.durationMinutes} min</li>
          {template.schedule ? (
            <li>
              Schedule: {template.schedule.startTime}–{template.schedule.endTime}
            </li>
          ) : null}
          {template.days && template.days.length > 0 ? (
            <li>Days: {template.days.join(", ")}</li>
          ) : null}
        </ul>
      </div>

      {template.participants && template.participants.length > 0 ? (
        <div>
          <h3>Roster</h3>
          <p className="muted small">{template.participants.join(", ")}</p>
        </div>
      ) : null}

      <div>
        <h3>Sections</h3>
        <ul className="meeting-preview-sections">
          {template.sections.map((section) => {
            const visibleItems = section.items.filter((item) => item.slug !== "section");
            return (
              <li className="meeting-preview-section" key={section.slug}>
                <div className="meeting-preview-section__head">
                  <span className="meeting-preview-section__title">{section.title}</span>
                  <span className="meeting-weight">×{formatWeight(section.weight)}</span>
                </div>
                {section.paragraphs?.map((paragraph, idx) => (
                  <p className="muted small" key={idx}>
                    {paragraph}
                  </p>
                ))}
                {visibleItems.length > 0 ? (
                  <ul className="meeting-preview-items">
                    {visibleItems.map((item) => (
                      <li key={item.path}>
                        {item.kind === "todo" ? "☐ " : item.kind === "rating" ? "★ " : "– "}
                        {item.title}
                        {item.kind === "rating" ? " (1–10)" : ""}
                      </li>
                    ))}
                  </ul>
                ) : null}
              </li>
            );
          })}
        </ul>
      </div>

      {actionSections.length > 0 ? (
        <div>
          <h3>Actions (read-only)</h3>
          <p className="muted small">
            Actions run on desktop clients only and are shown here for reference.
          </p>
          <ul className="meeting-actions-list">
            {actionSections.map((section) =>
              section.machineAction ? (
                <li key={section.slug}>
                  <strong>{section.title}</strong>
                  <code className="meeting-action-tag">
                    {describeMachineAction(section.machineAction)}
                  </code>
                </li>
              ) : null,
            )}
          </ul>
        </div>
      ) : null}
    </div>
  );
}

type TypeBase = Pick<MeetingTypeDto, "id" | "version" | "updatedAt" | "title" | "yamlContent">;

/** Unsaved edits and the saved version they started from, kept until the tab closes. */
interface TypeDraft {
  readonly base: TypeBase;
  readonly title: string;
  readonly yaml: string;
}

function typeBase({ id, version, updatedAt, title, yamlContent }: MeetingTypeDto): TypeBase {
  return { id, version, updatedAt, title, yamlContent };
}

const typeDraftKey = (typeId: string): string => `done-when:draft:meeting-type:${typeId}`;

function readTypeDraft(typeId: string): TypeDraft | null {
  try {
    const stored = hostStorage(window.sessionStorage).getItem(typeDraftKey(typeId));
    return stored ? (JSON.parse(stored) as TypeDraft) : null;
  } catch {
    return null;
  }
}

function saveTypeDraft(typeId: string, draft: TypeDraft | null): void {
  try {
    const storage = hostStorage(window.sessionStorage);
    if (draft) storage.setItem(typeDraftKey(typeId), JSON.stringify(draft));
    else storage.removeItem(typeDraftKey(typeId));
  } catch {
    // Storage unavailable; the edits stay on the page only.
  }
}

export interface MeetingTypePageProps {
  readonly client?: MeetingHudApiClient;
}

function MeetingTypePageContent({
  client,
}: {
  readonly client: MeetingHudApiClient;
}) {
  const { typeId } = useParams<{ typeId: string }>();
  const navigate = useNavigate();
  const { saveType, deleteType, createRun } = useMeetingMutations(client);
  const isDeleted = deleteType.isPending || deleteType.isSuccess;
  const typeQuery = useMeetingType(client, typeId, !isDeleted);

  const [baseType, setBaseType] = useState<TypeBase | null>(null);
  const [titleDraft, setTitleDraft] = useState("");
  const [yamlDraft, setYamlDraft] = useState("");
  const [saveStatus, setSaveStatus] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [conflictActive, setConflictActive] = useState(false);

  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const [startLocal, setStartLocal] = useState(() => toDateTimeLocalValue(new Date()));
  const [startTouched, setStartTouched] = useState(false);
  const [durationDraft, setDurationDraft] = useState("30");
  const [startError, setStartError] = useState<string | null>(null);

  const serverType = typeQuery.data?.type;
  const isDirty =
    baseType !== null &&
    (titleDraft !== baseType.title || yamlDraft !== baseType.yamlContent);
  useEffect(() => {
    if (!isDirty) return undefined;
    const warnBeforeLeaving = (event: BeforeUnloadEvent): void => { event.preventDefault(); };
    window.addEventListener("beforeunload", warnBeforeLeaving);
    return () => { window.removeEventListener("beforeunload", warnBeforeLeaving); };
  }, [isDirty]);
  const serverChanged =
    serverType !== undefined &&
    baseType !== null &&
    baseType.id === serverType.id &&
    (baseType.version !== serverType.version ||
      baseType.updatedAt !== serverType.updatedAt);

  // Never reset a dirty/edited YAML form on background refresh (F100).
  if (serverType && (!baseType || baseType.id !== serverType.id || (!isDirty && serverChanged))) {
    const draft = baseType?.id === serverType.id ? null : readTypeDraft(serverType.id);
    const yaml = draft?.yaml ?? serverType.yamlContent;
    setBaseType(draft?.base ?? typeBase(serverType));
    setTitleDraft(draft?.title ?? serverType.title);
    setYamlDraft(yaml);
    setConflictActive(false);
    const parsedInitial = parseMeetingYaml(yaml);
    if (parsedInitial.ok) {
      setDurationDraft(String(parsedInitial.template.durationMinutes));
    }
  }

  function editType(title: string, yaml: string): void {
    setTitleDraft(title);
    setYamlDraft(yaml);
    setSaveStatus(null);
    if (!baseType) return;
    const changed = title !== baseType.title || yaml !== baseType.yamlContent;
    saveTypeDraft(baseType.id, changed ? { base: baseType, title, yaml } : null);
  }

  function handleLoadLatest(): void {
    if (!serverType) {
      void typeQuery.refetch();
      return;
    }
    saveTypeDraft(serverType.id, null);
    setBaseType(typeBase(serverType));
    setTitleDraft(serverType.title);
    setYamlDraft(serverType.yamlContent);
    setConflictActive(false);
    setSaveError(null);
    setSaveStatus(null);
    const parsedLatest = parseMeetingYaml(serverType.yamlContent);
    if (parsedLatest.ok) {
      setDurationDraft(String(parsedLatest.template.durationMinutes));
    }
  }

  const parsed = useMemo(() => parseMeetingYaml(yamlDraft), [yamlDraft]);
  const startDate = useMemo(() => fromDateTimeLocalValue(startLocal), [startLocal]);
  const parsedDuration = Number.parseInt(durationDraft, 10);
  const plannedEnd = useMemo(() => {
    if (!startDate || Number.isNaN(parsedDuration) || parsedDuration <= 0) return null;
    return new Date(startDate.getTime() + parsedDuration * 60_000);
  }, [startDate, parsedDuration]);

  async function handleSave(event: SubmitEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (!typeId || !parsed.ok) return;
    setSaveError(null);
    setSaveStatus(null);
    try {
      if (!client.hasBearerAuth() && !client.getOwnerToken()) {
        await getOrMintOwnerToken(client);
      }
      const nextTitle = titleDraft.trim() || parsed.template.title;
      const saved = await saveType.mutateAsync({
        id: typeId,
        payload: {
          title: nextTitle,
          yamlContent: yamlDraft,
          ...(baseType?.updatedAt ? { expectedUpdatedAt: baseType.updatedAt } : {}),
        },
      });
      saveTypeDraft(saved.type.id, null);
      setBaseType(typeBase(saved.type));
      setTitleDraft(saved.type.title);
      setConflictActive(false);
      setSaveStatus(`Saved version ${saved.type.version}.`);
    } catch (err) {
      if (err instanceof MeetingApiError && err.isConflict) {
        setConflictActive(true);
        setSaveError(
          "Conflict: this meeting type was updated elsewhere. Load the latest version or copy your edits before saving.",
        );
        void typeQuery.refetch();
        return;
      }
      setSaveError(err instanceof Error ? err.message : "Could not save meeting type.");
    }
  }

  function handleExportYaml(): void {
    const fileSlug = slugify(titleDraft || serverType?.title || "meeting") || "meeting";
    setSaveError(null);
    saveFile(new Blob([yamlDraft], { type: "text/yaml;charset=utf-8" }), `${fileSlug}.yaml`).then(
      setSaveStatus,
      (err: unknown) => {
        setSaveError(err instanceof Error ? err.message : "Could not save the YAML file.");
      },
    );
  }

  async function handleConfirmDelete(): Promise<void> {
    if (!typeId) return;
    setDeleteError(null);
    try {
      await deleteType.mutateAsync(typeId);
      saveTypeDraft(typeId, null);
      void navigate("/meet");
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : "Could not delete meeting type.");
    }
  }

  async function handleStartMeeting(event: SubmitEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (!typeId) return;
    setStartError(null);

    const effectiveStartDate = startTouched ? startDate : client.serverNow();
    if (!effectiveStartDate) {
      setStartError("Enter a valid start date and time.");
      return;
    }
    if (Number.isNaN(parsedDuration) || parsedDuration <= 0) {
      setStartError("Duration must be at least 1 minute.");
      return;
    }

    const startIso = effectiveStartDate.toISOString();
    const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
    const resolved = parseMeetingYamlAt(yamlDraft, startIso, timeZone);
    if (!resolved.ok) {
      const first = resolved.errors[0];
      setStartError(
        first ? `Line ${first.line}, column ${first.column}: ${first.message}` : "Invalid YAML.",
      );
      return;
    }

    const initialPath = getFirstCheckablePath(resolved.template) ?? "agenda/section";
    const runId = crypto.randomUUID();
    const initialEventId = crypto.randomUUID();

    try {
      if (!client.hasBearerAuth() && !client.getOwnerToken()) {
        await getOrMintOwnerToken(client);
      }
      await createRun.mutateAsync({
        id: runId,
        templateId: typeId,
        templateHash: resolved.contentHash,
        resolvedTemplateYaml: resolved.resolvedYaml,
        startedAt: startIso,
        durationMinutes: parsedDuration,
        initialEventId,
        initialPath,
        initialTimestamp: startIso,
      });
      void navigate(`/meet/run/${encodeURIComponent(runId)}`);
    } catch (err) {
      setStartError(err instanceof Error ? err.message : "Could not start meeting run.");
    }
  }

  if (typeQuery.isPending) {
    return (
      <div className="meeting-paper">
        <p role="status" className="muted">
          Loading meeting type…
        </p>
      </div>
    );
  }

  if (typeQuery.isError && !serverType) {
    return (
      <div className="meeting-paper">
        <h1>Meeting type not found</h1>
        <p>{typeQuery.error.message}</p>
        <Link className="button button--primary" to="/meet">
          Back to meetings
        </Link>
      </div>
    );
  }

  return (
    <div className="meeting-paper">
      <header className="meeting-paper__header">
        <div>
          <p className="meeting-paper__subtitle">
            <Link to="/meet">← Meetings</Link>
          </p>
          <h1>{titleDraft || serverType?.title || "Meeting type"}</h1>
        </div>
        <div className="button-row">
          <button type="button" className="button" onClick={handleExportYaml}>
            Export YAML
          </button>
          <button
            id="delete-meeting-type"
            type="button"
            className="button button--danger"
            onClick={() => { setConfirmDelete(true); }}
          >
            Delete type
          </button>
        </div>
      </header>

      {confirmDelete ? (
        <ConfirmPanel
          className="meeting-confirm"
          label="Confirm delete meeting type"
          returnFocusId="delete-meeting-type"
          onCancel={() => { setConfirmDelete(false); }}
        >
          <p>Delete this meeting type? Past run summaries stay readable.</p>
          <div className="button-row">
            <button
              type="button"
              className="button button--danger"
              disabled={deleteType.isPending}
              onClick={() => { void handleConfirmDelete(); }}
            >
              {deleteType.isPending ? "Deleting…" : "Confirm delete"}
            </button>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => { setConfirmDelete(false); }}
            >
              Cancel
            </button>
          </div>
          {deleteError ? <p className="field__error">{deleteError}</p> : null}
        </ConfirmPanel>
      ) : null}

      <section className="meeting-card meeting-card--current" aria-labelledby="start-meeting-heading">
        <h2 id="start-meeting-heading">Start meeting</h2>
        <form className="form" onSubmit={(e) => { void handleStartMeeting(e); }} noValidate>
          <div className="field-row">
            <div className="field">
              <label htmlFor="meeting-start-local">Start time</label>
              <input
                id="meeting-start-local"
                type="datetime-local"
                className="numeric"
                value={startLocal}
                onChange={(e) => {
                  setStartLocal(e.target.value);
                  setStartTouched(true);
                }}
              />
            </div>
            <div className="field">
              <label htmlFor="meeting-start-duration">Duration (minutes)</label>
              <input
                id="meeting-start-duration"
                type="number"
                min={1}
                step={1}
                className="numeric"
                value={durationDraft}
                onChange={(e) => { setDurationDraft(e.target.value); }}
              />
            </div>
          </div>

          <p className="meeting-paper__subtitle numeric">
            Planned end: {plannedEnd ? formatLocalTimestamp(plannedEnd) : "Enter a valid start and duration"}
          </p>

          <div className="button-row">
            <button
              type="button"
              className="button"
              onClick={() => {
                setStartLocal(toDateTimeLocalValue(new Date()));
                setStartTouched(false);
              }}
            >
              Set start to now
            </button>
            <button
              type="submit"
              className="button button--primary"
              disabled={!parsed.ok || createRun.isPending}
            >
              {createRun.isPending ? "Starting…" : "Start & open HUD"}
            </button>
          </div>

          {isDirty ? (
            <p className="muted small">
              This meeting starts with your unsaved changes. Save them to keep them for next time.
            </p>
          ) : null}

          {startError ? (
            <p className="field__error" role="alert">
              {startError}
            </p>
          ) : null}
        </form>
      </section>

      <div className="meeting-editor-grid">
        <section className="meeting-card" aria-labelledby="yaml-editor-heading">
          <h2 id="yaml-editor-heading">Agenda YAML</h2>

          {(isDirty && serverChanged) || conflictActive ? (
            <div className="notice notice--warn" role="alert">
              <p>
                {conflictActive
                  ? "This meeting type changed on another device while you were editing. Your unsaved edits are kept below."
                  : "A newer version of this meeting type was loaded in the background. Your unsaved edits are kept below."}
              </p>
              <button
                type="button"
                className="button"
                onClick={handleLoadLatest}
              >
                Load latest
              </button>
            </div>
          ) : null}

          {!parsed.ok ? (
            <div className="meeting-errors" role="alert" id="yaml-editor-errors">
              <p className="meeting-errors__title">
                Fix {parsed.errors.length === 1 ? "this error" : `these ${parsed.errors.length} errors`} before saving:
              </p>
              <ul className="meeting-errors__list">
                {parsed.errors.map((err, idx) => (
                  <li key={`${err.line}:${err.column}:${idx}`}>
                    Line {err.line}, column {err.column}: {err.message}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          <form className="form" onSubmit={(e) => { void handleSave(e); }} noValidate>
            <div className="field">
              <label htmlFor="meeting-type-title">Title</label>
              <input
                id="meeting-type-title"
                type="text"
                value={titleDraft}
                onChange={(e) => { editType(e.target.value, yamlDraft); }}
              />
            </div>

            <div className="field">
              <label htmlFor="meeting-yaml-editor">YAML definition</label>
              <textarea
                id="meeting-yaml-editor"
                className="meeting-yaml-textarea"
                spellCheck={false}
                value={yamlDraft}
                onChange={(e) => {
                  editType(titleDraft, e.target.value);
                }}
                aria-invalid={!parsed.ok ? "true" : undefined}
                aria-describedby={!parsed.ok ? "yaml-editor-errors" : undefined}
              />
            </div>

            <div className="button-row">
              <button
                type="submit"
                className="button button--primary"
                disabled={!parsed.ok || saveType.isPending}
              >
                {saveType.isPending ? "Saving…" : "Save"}
              </button>
              <span
                className={`status-line ${saveError ? "status-line--failed" : ""}`}
                role="status"
              >
                {saveError ?? saveStatus ?? ""}
              </span>
            </div>
          </form>
        </section>

        {parsed.ok ? (
          <AgendaPreview template={parsed.template} />
        ) : (
          <section className="meeting-card meeting-card--warn">
            <h2>Live preview</h2>
            <p className="meeting-empty">Fix the YAML errors above to preview the agenda.</p>
          </section>
        )}
      </div>
    </div>
  );
}

export function MeetingTypePage({ client: providedClient }: MeetingTypePageProps = {}) {
  return (
    <WithMeetingClient client={providedClient}>
      {(client) => <MeetingTypePageContent client={client} />}
    </WithMeetingClient>
  );
}

export default MeetingTypePage;
