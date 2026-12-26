import { useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { ConfirmPanel } from "../components/ConfirmPanel";
import { CopyButton } from "../components/CopyButton";
import {
  createDesktopBridge,
  isTauriDesktop,
  type DesktopBridge,
} from "../components/desktop/desktop-bridge";
import {
  MeetingHudApiClient,
  useMeetingMutations,
  useMeetingRun,
  type RunRatingDto,
} from "../data/meeting-hud-api";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import { exportFileName, workbookCsv, type Workbook } from "../lib/exports";
import {
  computeMeetingElapsedTimes,
  fmtMs,
  formatWeight,
  getCompletedPaths,
  parseMeetingYaml,
  renderMarkdown,
  type RatingsByPath,
  type RunNote,
  type TimingEvent,
} from "../lib/meeting-hud-core";
import { saveFile, writeXlsx } from "../lib/xlsx";
import "../styles/meeting-paper.css";

function formatTimestamp(iso: string): string {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return iso;
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(ms));
}

function toRatingsByPath(ratings: readonly RunRatingDto[]): RatingsByPath {
  const map: Record<string, Record<string, number>> = {};
  for (const entry of ratings) {
    const bucket = (map[entry.path] ??= {});
    bucket[entry.participant] = entry.score;
  }
  return map;
}

function outcomeSentence(isCompleted: boolean, actualMs: number, plannedMs: number): string {
  if (!isCompleted) return "Run in progress";
  const diffMs = actualMs - plannedMs;
  if (Math.abs(diffMs) < 30_000) return "Finished on time";
  if (diffMs < 0) return `Finished ${fmtMs(Math.abs(diffMs))} under plan`;
  return `Finished ${fmtMs(diffMs)} over plan`;
}

function buildRunWorkbook(
  title: string,
  startedAt: string,
  finishedAt: string,
  plannedMinutes: number,
  actualSeconds: number,
  outcome: string,
  rows: readonly {
    readonly section: string;
    readonly item: string;
    readonly kind: string;
    readonly done: boolean;
    readonly elapsedSeconds: number;
    readonly notes: string;
  }[],
): Workbook {
  return {
    sheets: [
      {
        name: "Agenda",
        columns: [
          { header: "Section", kind: "text", width: 24 },
          { header: "Item", kind: "text", width: 32 },
          { header: "Kind", kind: "text", width: 10 },
          { header: "Completed", kind: "auto", width: 12 },
          { header: "Elapsed seconds", kind: "number", width: 16 },
          { header: "Notes", kind: "text", width: 40 },
        ],
        rows: rows.map((row) => [
          row.section,
          row.item,
          row.kind,
          row.done,
          row.elapsedSeconds,
          row.notes,
        ]),
      },
      {
        name: "Summary",
        columns: [
          { header: "Field", kind: "text", width: 24 },
          { header: "Value", kind: "auto", width: 48 },
        ],
        rows: [
          ["Title", title],
          ["Outcome", outcome],
          ["Started at", new Date(startedAt)],
          ["Finished at", new Date(finishedAt)],
          ["Planned minutes", plannedMinutes],
          ["Actual seconds", actualSeconds],
        ],
      },
    ],
  };
}

export interface MeetingSummaryPageProps {
  readonly desktopBridge?: DesktopBridge | null;
  readonly client?: MeetingHudApiClient;
}

function MeetingSummaryPageContent({
  client,
  desktopBridge: providedDesktopBridge,
}: {
  readonly client: MeetingHudApiClient;
  readonly desktopBridge?: DesktopBridge | null | undefined;
}) {
  const { runId } = useParams<{ runId: string }>();
  const navigate = useNavigate();
  const desktopBridge = useMemo<DesktopBridge | null>(() => {
    if (providedDesktopBridge !== undefined) return providedDesktopBridge;
    return isTauriDesktop() ? createDesktopBridge() : null;
  }, [providedDesktopBridge]);
  const { createShareLink, deleteRun } = useMeetingMutations(client);
  const isDeleted = deleteRun.isPending || deleteRun.isSuccess;
  const runQuery = useMeetingRun(client, runId, !isDeleted);

  const [shareUrl, setShareUrl] = useState<string | null>(null);
  const [shareError, setShareError] = useState<string | null>(null);
  const [exportStatus, setExportStatus] = useState<string | null>(null);
  const [savedPath, setSavedPath] = useState<string | null>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const [isSavingFile, setIsSavingFile] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const snapshot = runQuery.data;

  const computed = useMemo(() => {
    if (!snapshot) return null;
    const parsed = parseMeetingYaml(snapshot.run.resolvedTemplateYaml);
    if (!parsed.ok) return { error: parsed.errors[0]?.message ?? "Could not parse run template." };

    const template = parsed.template;
    const events: readonly TimingEvent[] = snapshot.events.map((ev) => ({
      id: ev.id,
      runId: ev.runId,
      seq: ev.seq,
      path: ev.path,
      eventType: ev.eventType,
      timestamp: ev.timestamp,
      createdAt: ev.createdAt,
    }));
    const notes: readonly RunNote[] = snapshot.notes.map((note) => ({
      id: note.id,
      runId: note.runId,
      path: note.path ?? null,
      kind: note.kind,
      body: note.body,
      revision: note.revision,
      createdAt: note.createdAt,
      updatedAt: note.updatedAt,
    }));
    const ratings = toRatingsByPath(snapshot.ratings);
    const startedAtMs = Date.parse(snapshot.run.startedAt);
    const finishedAt = snapshot.run.completedAt ?? snapshot.serverTime;
    const finishedAtMs = Date.parse(finishedAt);
    const plannedMs = snapshot.run.durationMinutes * 60_000;
    const actualMs = Math.max(0, finishedAtMs - startedAtMs);
    const completedPaths = getCompletedPaths(events);
    const elapsedByPath = computeMeetingElapsedTimes(template, events, startedAtMs, finishedAtMs);
    const markdown = renderMarkdown({
      run: {
        id: snapshot.run.id,
        templateId: snapshot.run.templateId,
        templateHash: snapshot.run.templateHash,
        startedAt: snapshot.run.startedAt,
        durationMinutes: snapshot.run.durationMinutes,
        completedAt: snapshot.run.completedAt ?? null,
      },
      template,
      events,
      notes,
      ratings,
      finishedAt,
    });
    const outcome = outcomeSentence(Boolean(snapshot.run.completedAt), actualMs, plannedMs);
    const spinOffs = notes.filter((n) => n.kind === "spin-off");

    const exportRows = template.sections.flatMap((section) => {
      const sectionNotes = notes
        .filter(
          (n) =>
            n.kind === "item" &&
            (n.path === section.slug || n.path === `${section.slug}/section`) &&
            n.body.trim().length > 0,
        )
        .map((n) => n.body.trim())
        .join("\n");
      const items = section.items.filter((item) => item.slug !== "section");
      if (items.length === 0) {
        const secMs = section.items.reduce((acc, item) => acc + (elapsedByPath[item.path] ?? 0), 0);
        return [
          {
            section: section.title,
            item: section.title,
            kind: "section",
            done: completedPaths.has(`${section.slug}/section`),
            elapsedSeconds: Math.round(secMs / 1000),
            notes: sectionNotes,
          },
        ];
      }
      return items.map((item) => {
        const itemNote = notes
          .filter((n) => n.kind === "item" && n.path === item.path && n.body.trim().length > 0)
          .map((n) => n.body.trim())
          .join("\n");
        return {
          section: section.title,
          item: item.title,
          kind: item.kind,
          done: completedPaths.has(item.path),
          elapsedSeconds: Math.round((elapsedByPath[item.path] ?? 0) / 1000),
          notes: itemNote || sectionNotes,
        };
      });
    });

    const workbook = buildRunWorkbook(
      template.title,
      snapshot.run.startedAt,
      finishedAt,
      snapshot.run.durationMinutes,
      Math.round(actualMs / 1000),
      outcome,
      exportRows,
    );

    return {
      template,
      notes,
      ratings,
      finishedAt,
      plannedMs,
      actualMs,
      completedPaths,
      elapsedByPath,
      markdown,
      outcome,
      spinOffs,
      workbook,
    };
  }, [snapshot]);

  if (runQuery.isPending) {
    return (
      <div className="meeting-paper">
        <p role="status" className="muted">
          Loading meeting summary…
        </p>
      </div>
    );
  }

  if (runQuery.isError && !snapshot) {
    return (
      <div className="meeting-paper">
        <h1>Summary unavailable</h1>
        <p>{runQuery.error.message}</p>
        <Link className="button button--primary" to="/meet">
          Back to meetings
        </Link>
      </div>
    );
  }

  if (!snapshot || !computed || "error" in computed) {
    return (
      <div className="meeting-paper">
        <h1>Summary unavailable</h1>
        <p>{computed && "error" in computed ? computed.error : "Meeting run data is missing."}</p>
        <Link className="button button--primary" to="/meet">
          Back to meetings
        </Link>
      </div>
    );
  }

  const {
    template,
    notes,
    ratings,
    finishedAt,
    plannedMs,
    actualMs,
    completedPaths,
    elapsedByPath,
    markdown,
    outcome,
    spinOffs,
    workbook,
  } = computed;
  const exportDate = new Date(finishedAt);

  function handleDownloadMarkdown(): void {
    const fileName = exportFileName(template.title, exportDate, "csv").replace(/\.csv$/, ".md");
    saveFile(new Blob([markdown], { type: "text/markdown;charset=utf-8" }), fileName);
    setExportStatus(`Downloaded ${fileName}.`);
  }

  async function handleSaveToFile(): Promise<void> {
    if (!desktopBridge || isSavingFile) return;
    setFileError(null);
    setIsSavingFile(true);
    try {
      const fileName = exportFileName(template.title, exportDate, "csv").replace(/\.csv$/, ".md");
      const targetPath = await desktopBridge.getDefaultSummaryPath(fileName);
      await desktopBridge.saveSummaryMarkdown(targetPath, markdown);
      setSavedPath(targetPath);
      setExportStatus(`Saved to ${targetPath}.`);
    } catch (err) {
      setFileError(err instanceof Error ? err.message : "Could not save summary file.");
    } finally {
      setIsSavingFile(false);
    }
  }

  async function handleRevealSavedFile(): Promise<void> {
    if (!desktopBridge || !savedPath) return;
    setFileError(null);
    try {
      await desktopBridge.revealInFileManager(savedPath);
    } catch (err) {
      setFileError(err instanceof Error ? err.message : "Could not reveal file.");
    }
  }

  function handleDownloadCsv(): void {
    const fileName = exportFileName(template.title, exportDate, "csv");
    saveFile(new Blob([workbookCsv(workbook)], { type: "text/csv;charset=utf-8" }), fileName);
    setExportStatus(`Downloaded ${fileName}.`);
  }

  async function handleDownloadXlsx(): Promise<void> {
    setExportStatus("Preparing Excel file…");
    try {
      const blob = await writeXlsx(workbook);
      const fileName = exportFileName(template.title, exportDate, "xlsx");
      saveFile(blob, fileName);
      setExportStatus(`Downloaded ${fileName}.`);
    } catch (err) {
      setExportStatus(err instanceof Error ? err.message : "Could not build Excel file.");
    }
  }

  async function handleShare(): Promise<void> {
    if (!runId) return;
    setShareError(null);
    try {
      const res = await createShareLink.mutateAsync(runId);
      const origin = typeof window !== "undefined" ? window.location.origin : "";
      setShareUrl(`${origin}/meet/share/${encodeURIComponent(res.shareToken)}`);
    } catch (err) {
      setShareError(err instanceof Error ? err.message : "Could not create share link.");
    }
  }

  async function handleConfirmDelete(): Promise<void> {
    if (!runId) return;
    setDeleteError(null);
    try {
      await deleteRun.mutateAsync(runId);
      void navigate("/meet");
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : "Could not delete run.");
    }
  }

  return (
    <div className="meeting-paper">
      <header className="meeting-paper__header">
        <div>
          <p className="meeting-paper__subtitle">
            <Link to="/meet">← Meetings</Link> · {template.title}
          </p>
          <h1>{outcome}</h1>
        </div>
        <div className="button-row">
          {!snapshot.run.completedAt ? (
            <Link className="button" to={`/meet/run/${encodeURIComponent(snapshot.run.id)}`}>
              Open HUD
            </Link>
          ) : null}
          <button
            type="button"
            className="button button--primary"
            disabled={createShareLink.isPending}
            onClick={() => { void handleShare(); }}
          >
            {createShareLink.isPending ? "Creating link…" : "Share live view"}
          </button>
          <button
            id="delete-meeting-run"
            type="button"
            className="button button--danger"
            onClick={() => { setConfirmDelete(true); }}
          >
            Delete run
          </button>
        </div>
      </header>

      {shareError ? (
        <p className="field__error" role="alert">
          {shareError}
        </p>
      ) : null}

      {shareUrl ? (
        <div className="meeting-share-panel">
          <strong>Live view link</strong>
          <CopyButton text={shareUrl} label="Copy share link" primary />
        </div>
      ) : null}

      {confirmDelete ? (
        <ConfirmPanel
          className="meeting-confirm"
          label="Confirm delete meeting run"
          returnFocusId="delete-meeting-run"
          onCancel={() => { setConfirmDelete(false); }}
        >
          <p>Delete this meeting run permanently?</p>
          <div className="button-row">
            <button
              type="button"
              className="button button--danger"
              disabled={deleteRun.isPending}
              onClick={() => { void handleConfirmDelete(); }}
            >
              {deleteRun.isPending ? "Deleting…" : "Confirm delete"}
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

      <section
        className={`meeting-card ${snapshot.run.completedAt ? "meeting-card--summary" : "meeting-card--current"}`}
        aria-label="Run timing summary"
      >
        <dl className="meeting-summary-metrics">
          <div>
            <dt>Planned</dt>
            <dd>{fmtMs(plannedMs)}</dd>
          </div>
          <div>
            <dt>Actual</dt>
            <dd>{fmtMs(actualMs)}</dd>
          </div>
          <div>
            <dt>Started</dt>
            <dd>{formatTimestamp(snapshot.run.startedAt)}</dd>
          </div>
          <div>
            <dt>{snapshot.run.completedAt ? "Finished" : "As of"}</dt>
            <dd>{formatTimestamp(finishedAt)}</dd>
          </div>
        </dl>

        <div className="button-row">
          <CopyButton text={markdown} label="Copy summary" showText={false} />
          {desktopBridge ? (
            <button
              type="button"
              className="button button--primary"
              disabled={isSavingFile}
              onClick={() => {
                void handleSaveToFile();
              }}
            >
              {isSavingFile ? "Saving…" : "Save to file…"}
            </button>
          ) : null}
          {desktopBridge && savedPath ? (
            <button
              type="button"
              className="button"
              onClick={() => {
                void handleRevealSavedFile();
              }}
            >
              Reveal in file manager
            </button>
          ) : null}
          <button type="button" className="button" onClick={handleDownloadMarkdown}>
            Download Markdown (.md)
          </button>
          <button type="button" className="button" onClick={() => { void handleDownloadXlsx(); }}>
            Download Excel (.xlsx)
          </button>
          <button type="button" className="button" onClick={handleDownloadCsv}>
            Download CSV (.csv)
          </button>
        </div>
        {fileError ? (
          <p className="field__error" role="alert">
            {fileError}
          </p>
        ) : null}
        {exportStatus ? (
          <p className="status-line" role="status">
            {exportStatus}
          </p>
        ) : null}
      </section>

      <section className="meeting-card" aria-labelledby="sections-breakdown-heading">
        <h2 id="sections-breakdown-heading">Sections & items</h2>
        <div className="table-scroll">
          <table className="meeting-table">
            <thead>
              <tr>
                <th scope="col">Section / Item</th>
                <th scope="col">Status</th>
                <th scope="col" className="meeting-table__num">
                  Elapsed
                </th>
                <th scope="col">Details</th>
              </tr>
            </thead>
            <tbody>
              {template.sections.flatMap((section) => {
                const sectionElapsedMs = section.items.reduce(
                  (acc, item) => acc + (elapsedByPath[item.path] ?? 0),
                  0,
                );
                const sectionNotes = notes
                  .filter(
                    (n) =>
                      n.kind === "item" &&
                      (n.path === section.slug || n.path === `${section.slug}/section`) &&
                      n.body.trim().length > 0,
                  )
                  .map((n) => n.body.trim());
                const sectionRow = (
                  <tr key={`sec:${section.slug}`}>
                    <td data-label="Section / Item">
                      <strong>{section.title}</strong>{" "}
                      <span className="meeting-weight">×{formatWeight(section.weight)}</span>
                    </td>
                    <td data-label="Status">{completedPaths.has(`${section.slug}/section`) ? "✓ Done" : "—"}</td>
                    <td data-label="Elapsed" className="meeting-table__num">{fmtMs(sectionElapsedMs)}</td>
                    <td data-label="Details">{sectionNotes.join(" · ")}</td>
                  </tr>
                );
                const itemRows = section.items
                  .filter((item) => item.slug !== "section")
                  .map((item) => {
                    const itemNotes = notes
                      .filter(
                        (n) => n.kind === "item" && n.path === item.path && n.body.trim().length > 0,
                      )
                      .map((n) => n.body.trim());
                    const ratingBucket = item.kind === "rating" ? ratings[item.path] : undefined;
                    const ratingText = ratingBucket
                      ? Object.entries(ratingBucket)
                          .map(([name, score]) => `${name}: ${score}/10`)
                          .join(", ")
                      : "";
                    const details = [ratingText, ...itemNotes].filter(Boolean).join(" · ");
                    return (
                      <tr key={`item:${item.path}`}>
                        <td data-label="Section / Item">{item.title}</td>
                        <td data-label="Status">
                          {item.kind === "item"
                            ? "Note"
                            : completedPaths.has(item.path)
                              ? "✓ Done"
                              : "Open"}
                        </td>
                        <td data-label="Elapsed" className="meeting-table__num">{fmtMs(elapsedByPath[item.path] ?? 0)}</td>
                        <td data-label="Details">{details}</td>
                      </tr>
                    );
                  });
                return [sectionRow, ...itemRows];
              })}
            </tbody>
          </table>
        </div>
      </section>

      {spinOffs.length > 0 ? (
        <section className="meeting-card" aria-labelledby="spinoffs-heading">
          <h2 id="spinoffs-heading">Spin-offs</h2>
          <ul className="meeting-list">
            {spinOffs.map((sp) => (
              <li className="meeting-list__item" key={sp.id}>
                <span>
                  {sp.path ? <code className="meeting-action-tag">[{sp.path}]</code> : null}{" "}
                  {sp.body}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <section className="meeting-card" aria-labelledby="markdown-preview-heading">
        <details className="more">
          <summary id="markdown-preview-heading">Markdown summary preview</summary>
          <pre className="meeting-markdown">{markdown}</pre>
        </details>
      </section>
    </div>
  );
}

export function MeetingSummaryPage({
  desktopBridge,
  client: providedClient,
}: MeetingSummaryPageProps = {}) {
  return (
    <WithMeetingClient client={providedClient}>
      {(client) => (
        <MeetingSummaryPageContent
          client={client}
          desktopBridge={desktopBridge}
        />
      )}
    </WithMeetingClient>
  );
}

export default MeetingSummaryPage;
