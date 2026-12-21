import { type SubmitEvent, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import {
  createBrowserMeetingClient,
  getOrMintOwnerToken,
} from "../data/meeting-hud-api";
import {
  SAMPLE_MEETING_EXAMPLE_PARAM,
  SAMPLE_MEETING_TITLE,
  sampleMeetingAgenda,
} from "../data/meeting-example";
import {
  buildQuickMeetingYaml,
  parseMeetingYaml,
} from "../lib/meeting-hud-core";
import "../styles/meeting-paper.css";

const MAX_BLOCKS = 128;
const MAX_MINUTES = 28 * 24 * 60;

interface BlockRow {
  readonly id: number;
  readonly title: string;
  readonly minutes: string;
}

type MoveDirection = "up" | "down";

function parseMinutes(raw: string): number {
  const normalized = raw.replace(",", ".").trim();
  if (normalized === "") return Number.NaN;
  const value = Number(normalized);
  return Number.isFinite(value) ? value : Number.NaN;
}

function validateRow(row: BlockRow): string | null {
  const minutes = parseMinutes(row.minutes);
  if (Number.isNaN(minutes)) return null;
  if (minutes < 1) return "At least 1 minute.";
  if (minutes > MAX_MINUTES) return "At most 28 days.";
  return null;
}

function formatTotal(totalMinutes: number): string {
  if (totalMinutes <= 0) return "0 min";
  const rounded = Math.round(totalMinutes);
  if (rounded < 60) return `${rounded} min`;
  const hours = Math.floor(rounded / 60);
  const mins = rounded % 60;
  return mins === 0 ? `${hours}h` : `${hours}h ${mins}m`;
}

function createId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `m-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

export function NewMeetingPage() {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const isSample = params.get("example") === SAMPLE_MEETING_EXAMPLE_PARAM;
  const client = useMemo(() => createBrowserMeetingClient(), []);

  const [title, setTitle] = useState(isSample ? SAMPLE_MEETING_TITLE : "");
  const [rows, setRows] = useState<BlockRow[]>(() =>
    isSample
      ? sampleMeetingAgenda.map((block, index) => ({
          id: index + 1,
          title: block.title,
          minutes: String(block.minutes),
        }))
      : [
          { id: 1, title: "Opening", minutes: "5" },
          { id: 2, title: "Main topic", minutes: "15" },
          { id: 3, title: "Wrap-up", minutes: "5" },
        ],
  );
  const nextIdRef = useRef(rows.length + 1);
  const controlsRef = useRef(new Map<string, HTMLElement>());
  const [movedMessage, setMovedMessage] = useState("");
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [isSubmitting, setIsSubmitting] = useState(false);

  const rowErrors = rows.map(validateRow);
  const totalMinutes = rows.reduce((sum, row) => {
    const mins = parseMinutes(row.minutes);
    return sum + (mins > 0 ? mins : 0);
  }, 0);

  function focusLater(key: string): void {
    requestAnimationFrame(() => {
      controlsRef.current.get(key)?.focus();
    });
  }

  function updateRow(id: number, patch: Partial<BlockRow>): void {
    setRows((current) =>
      current.map((row) => (row.id === id ? { ...row, ...patch } : row)),
    );
  }

  function addBlock(): void {
    const id = nextIdRef.current++;
    setRows((current) => [...current, { id, title: "", minutes: "5" }]);
    focusLater(`title-${id}`);
  }

  function removeBlock(index: number): void {
    const target = rows[index + 1] ?? rows[index - 1];
    setRows((current) =>
      current.length <= 1 ? current : current.filter((_, at) => at !== index),
    );
    setMovedMessage(`Removed block ${index + 1}.`);
    if (target) focusLater(`title-${target.id}`);
  }

  function moveBlock(index: number, direction: MoveDirection): void {
    const to = direction === "up" ? index - 1 : index + 1;
    const row = rows[index];
    if (!row || to < 0 || to >= rows.length) return;
    setRows((current) => {
      const next = [...current];
      const [taken] = next.splice(index, 1);
      if (taken) next.splice(to, 0, taken);
      return next;
    });
    setMovedMessage(
      `Moved "${row.title.trim() || `block ${index + 1}`}" to position ${to + 1} of ${rows.length}.`,
    );
    const atEnd =
      (direction === "up" && to === 0) ||
      (direction === "down" && to === rows.length - 1);
    focusLater(
      `${atEnd ? (direction === "up" ? "down" : "up") : direction}-${row.id}`,
    );
  }

  async function handleSubmit(event: SubmitEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    setSubmitError(null);

    const trimmedTitle = title.trim();
    if (!trimmedTitle) {
      setSubmitError("Enter a meeting name before starting.");
      return;
    }

    if (rowErrors.some((err) => err !== null)) {
      setSubmitError("Fix the block durations before starting.");
      return;
    }

    const cleanBlocks = rows.map((row, index) => {
      const parsed = parseMinutes(row.minutes);
      return {
        title: row.title.trim() || `Block ${index + 1}`,
        minutes: Number.isNaN(parsed) || parsed < 1 ? 1 : Math.round(parsed),
      };
    });

    const durationMinutes = cleanBlocks.reduce((sum, b) => sum + b.minutes, 0);
    if (durationMinutes > MAX_MINUTES) {
      setSubmitError("Total duration must be at most 28 days.");
      return;
    }

    const yamlContent = buildQuickMeetingYaml(trimmedTitle, cleanBlocks);
    const parsed = parseMeetingYaml(yamlContent);
    if (!parsed.ok) {
      const first = parsed.errors[0];
      setSubmitError(
        first
          ? `Line ${first.line}, column ${first.column}: ${first.message}`
          : "Could not build meeting template.",
      );
      return;
    }

    setIsSubmitting(true);
    try {
      await getOrMintOwnerToken(client);
      const typeId = createId();
      await client.saveMeetingType(typeId, {
        title: trimmedTitle,
        yamlContent,
      });

      const runId = createId();
      const startedAt = client.serverNow().toISOString();
      const firstSection = parsed.template.sections.find((s) => s.items.length > 0);
      const initialPath = firstSection?.items[0]?.path ?? "agenda/section";

      await client.createRun({
        id: runId,
        templateId: typeId,
        templateHash: parsed.contentHash,
        resolvedTemplateYaml: yamlContent,
        startedAt,
        durationMinutes: durationMinutes > 0 ? durationMinutes : 15,
        initialEventId: createId(),
        initialPath,
        initialTimestamp: startedAt,
      });

      await navigate(`/meet/run/${encodeURIComponent(runId)}`);
    } catch (err) {
      setSubmitError(
        err instanceof Error ? err.message : "Could not start the meeting.",
      );
      setIsSubmitting(false);
    }
  }

  return (
    <div className="meeting-paper">
      <header className="meeting-paper__header">
        <div>
          <h1>New meeting</h1>
          <p className="meeting-paper__subtitle">
            Plan timed blocks and launch straight into the Meeting HUD.
          </p>
        </div>
        <div className="button-row">
          <Link className="button button--quiet" to="/examples/meeting">
            See example
          </Link>
          <Link className="button button--quiet" to="/meet">
            Meeting library
          </Link>
        </div>
      </header>

      <section className="meeting-card" aria-labelledby="quick-start-heading">
        <h2 id="quick-start-heading">Quick-start agenda</h2>
        <form
          className="form"
          onSubmit={(event) => {
            void handleSubmit(event);
          }}
          noValidate
        >
          <div className="field">
            <label htmlFor="meeting-title">Meeting name</label>
            <input
              id="meeting-title"
              type="text"
              required
              maxLength={200}
              value={title}
              placeholder="Weekly team sync"
              onChange={(event) => {
                setTitle(event.target.value);
              }}
            />
          </div>

          <fieldset className="meeting-quick-fieldset">
            <legend>Timed blocks</legend>
            <ol className="meeting-quick-blocks">
              {rows.map((row, index) => (
                <li className="meeting-quick-block" key={row.id}>
                  <div className="field">
                    <label htmlFor={`block-title-${row.id}`}>
                      Block {index + 1} title
                    </label>
                    <input
                      id={`block-title-${row.id}`}
                      type="text"
                      required
                      value={row.title}
                      placeholder={`Block ${index + 1}`}
                      ref={(element) => {
                        if (element) {
                          controlsRef.current.set(`title-${row.id}`, element);
                        } else {
                          controlsRef.current.delete(`title-${row.id}`);
                        }
                      }}
                      onChange={(event) => {
                        updateRow(row.id, { title: event.target.value });
                      }}
                      aria-invalid={rowErrors[index] ? "true" : undefined}
                      aria-describedby={
                        rowErrors[index] ? `block-error-${row.id}` : undefined
                      }
                    />
                  </div>
                  <div className="field">
                    <label htmlFor={`block-minutes-${row.id}`}>Minutes</label>
                    <input
                      id={`block-minutes-${row.id}`}
                      type="text"
                      required
                      inputMode="decimal"
                      className="numeric"
                      value={row.minutes}
                      onChange={(event) => {
                        updateRow(row.id, { minutes: event.target.value });
                      }}
                      aria-invalid={rowErrors[index] ? "true" : undefined}
                      aria-describedby={
                        rowErrors[index] ? `block-error-${row.id}` : undefined
                      }
                    />
                  </div>
                  <div className="meeting-quick-block-actions">
                    <button
                      type="button"
                      className="button button--quiet"
                      disabled={index === 0}
                      aria-label={`Move block ${index + 1} up`}
                      ref={(element) => {
                        if (element) {
                          controlsRef.current.set(`up-${row.id}`, element);
                        } else {
                          controlsRef.current.delete(`up-${row.id}`);
                        }
                      }}
                      onClick={() => {
                        moveBlock(index, "up");
                      }}
                    >
                      ↑
                    </button>
                    <button
                      type="button"
                      className="button button--quiet"
                      disabled={index === rows.length - 1}
                      aria-label={`Move block ${index + 1} down`}
                      ref={(element) => {
                        if (element) {
                          controlsRef.current.set(`down-${row.id}`, element);
                        } else {
                          controlsRef.current.delete(`down-${row.id}`);
                        }
                      }}
                      onClick={() => {
                        moveBlock(index, "down");
                      }}
                    >
                      ↓
                    </button>
                    <button
                      type="button"
                      className="button button--quiet"
                      disabled={rows.length <= 1}
                      aria-label={`Remove block ${index + 1}`}
                      onClick={() => {
                        removeBlock(index);
                      }}
                    >
                      Remove
                    </button>
                  </div>
                  {rowErrors[index] ? (
                    <span
                      id={`block-error-${row.id}`}
                      className="field__error meeting-quick-block-error"
                    >
                      {rowErrors[index]}
                    </span>
                  ) : null}
                </li>
              ))}
            </ol>
            <span className="visually-hidden" role="status">
              {movedMessage}
            </span>
          </fieldset>

          {submitError ? (
            <p className="field__error" role="alert">
              {submitError}
            </p>
          ) : null}

          <div className="button-row">
            <button
              type="button"
              className="button"
              disabled={rows.length >= MAX_BLOCKS}
              onClick={addBlock}
            >
              Add block
            </button>
            <span className="muted small numeric" aria-live="polite">
              Total {formatTotal(totalMinutes)} · {rows.length}{" "}
              {rows.length === 1 ? "block" : "blocks"}
            </span>
          </div>

          <div className="button-row">
            <button
              type="submit"
              className="button button--primary button--big"
              disabled={isSubmitting}
            >
              {isSubmitting ? "Starting…" : "Create meeting"}
            </button>
          </div>
        </form>
      </section>
    </div>
  );
}
