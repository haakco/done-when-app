import { useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { ConfirmPanel } from "../components/ConfirmPanel";
import { CopyButton } from "../components/CopyButton";
import {
  getDesktopBridge,
  type DesktopBridge,
} from "../components/desktop/desktop-bridge";
import {
  MeetingHudApiClient,
  useMeetingMutations,
  useMeetingRun,
} from "../data/meeting-hud-api";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import { exportFileName, workbookCsv } from "../lib/exports";
import { absoluteUrl } from "../lib/links";
import { meetingWorkbook } from "../lib/meeting-export";
import { deriveRatingsByPath } from "../components/hud/hud-helpers";
import {
  applyingRollCall,
  computeMeetingElapsedTimes,
  fmtMs,
  formatWeight,
  getCompletedPaths,
  notesOutsideAgenda,
  parseMeetingYaml,
  ratingText,
  renderMarkdown,
  type ExportInput,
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

function outcomeSentence(isCompleted: boolean, actualMs: number, plannedMs: number): string {
  if (!isCompleted) return "Run in progress";
  const diffMs = actualMs - plannedMs;
  if (Math.abs(diffMs) < 30_000) return "Finished on time";
  if (diffMs < 0) return `Finished ${fmtMs(Math.abs(diffMs))} under plan`;
  return `Finished ${fmtMs(diffMs)} over plan`;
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
    return getDesktopBridge();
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

    const template = applyingRollCall(parsed.template, snapshot.rollCall?.data ?? null, snapshot.run.id);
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
    const ratings = deriveRatingsByPath(snapshot.ratings);
    const startedAtMs = Date.parse(snapshot.run.startedAt);
    const finishedAt = snapshot.run.completedAt ?? snapshot.serverTime;
    const finishedAtMs = Date.parse(finishedAt);
    const plannedMs = snapshot.run.durationMinutes * 60_000;
    const actualMs = Math.max(0, finishedAtMs - startedAtMs);
    const completedPaths = getCompletedPaths(events);
    const elapsedByPath = computeMeetingElapsedTimes(template, events, startedAtMs, finishedAtMs);
    const exportInput: ExportInput = {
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
    };
    const markdown = renderMarkdown(exportInput);
    const outcome = outcomeSentence(Boolean(snapshot.run.completedAt), actualMs, plannedMs);
    const spinOffs = notes.filter((n) => n.kind === "spin-off");

    const otherNotes = notesOutsideAgenda(template, notes);
    const workbook = meetingWorkbook(exportInput, elapsedByPath, outcome);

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
      otherNotes,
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
    otherNotes,
    spinOffs,
    workbook,
  } = computed;
  const exportDate = new Date(finishedAt);

  async function saveExport(blob: Blob, fileName: string): Promise<void> {
    try {
      setExportStatus(await saveFile(blob, fileName));
    } catch (err) {
      setExportStatus(err instanceof Error ? err.message : "Could not save the file.");
    }
  }

  function handleDownloadMarkdown(): void {
    const fileName = exportFileName(template.title, exportDate, "csv").replace(/\.csv$/, ".md");
    void saveExport(new Blob([markdown], { type: "text/markdown;charset=utf-8" }), fileName);
  }

  async function handleSaveToFile(): Promise<void> {
    if (!desktopBridge || isSavingFile) return;
    setFileError(null);
    setIsSavingFile(true);
    try {
      const fileName = exportFileName(template.title, exportDate, "csv").replace(/\.csv$/, ".md");
      const targetPath = await desktopBridge.getDefaultSummaryPath(fileName);
      const saved = await desktopBridge.saveSummaryMarkdown(targetPath, markdown);
      setSavedPath(saved);
      setExportStatus(`Saved to ${saved}.`);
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
    void saveExport(new Blob([workbookCsv(workbook)], { type: "text/csv;charset=utf-8" }), fileName);
  }

  async function handleDownloadXlsx(): Promise<void> {
    setExportStatus("Preparing Excel file…");
    try {
      const blob = await writeXlsx(workbook);
      const fileName = exportFileName(template.title, exportDate, "xlsx");
      setExportStatus(await saveFile(blob, fileName));
    } catch (err) {
      setExportStatus(err instanceof Error ? err.message : "Could not build Excel file.");
    }
  }

  async function handleShare(): Promise<void> {
    if (!runId) return;
    setShareError(null);
    try {
      const res = await createShareLink.mutateAsync(runId);
      setShareUrl(absoluteUrl(`/meet/share/${encodeURIComponent(res.shareToken)}`));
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
                    const details = [ratingText(ratings[item.path], template.participants), ...itemNotes].filter(Boolean).join(" · ");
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

      {otherNotes.length > 0 ? (
        <section className="meeting-card" aria-labelledby="other-notes-heading">
          <h2 id="other-notes-heading">Other notes</h2>
          <ul className="meeting-list">
            {otherNotes.map((note) => (
              <li className="meeting-list__item" key={note.id}>
                <span>
                  {note.path ? <code className="meeting-action-tag">[{note.path}]</code> : null} {note.body}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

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
