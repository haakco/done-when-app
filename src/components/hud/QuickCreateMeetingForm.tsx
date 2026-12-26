import { type SubmitEvent, useId, useRef, useState } from "react";
import type { QuickMeetingBlock } from "../../lib/meeting-hud-core";

const MAX_BLOCKS = 128;
const MAX_MINUTES = 28 * 24 * 60;

interface BlockRow {
  readonly id: number;
  readonly title: string;
  readonly minutes: string;
}

type MoveDirection = "up" | "down";

const DEFAULT_BLOCKS: readonly QuickMeetingBlock[] = [
  { title: "Opening", minutes: 5 },
  { title: "Main topic", minutes: 15 },
  { title: "Wrap-up", minutes: 5 },
];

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

export interface QuickCreateMeetingFormProps {
  readonly initialTitle?: string;
  readonly initialBlocks?: readonly QuickMeetingBlock[];
  readonly titleLabel?: string;
  readonly titlePlaceholder?: string;
  readonly submitLabel?: (totalMinutes: number) => string;
  readonly submittingLabel?: string;
  readonly bigSubmitButton?: boolean;
  readonly isSubmitting: boolean;
  readonly error: string | null;
  readonly onSubmit: (
    title: string,
    blocks: readonly QuickMeetingBlock[],
  ) => Promise<void>;
}

/** Canonical timed-block meeting builder shared by NewMeetingPage and MeetingLibraryPage. */
export function QuickCreateMeetingForm({
  initialTitle = "",
  initialBlocks = DEFAULT_BLOCKS,
  titleLabel = "Meeting name",
  titlePlaceholder = "Weekly team sync",
  submitLabel,
  submittingLabel = "Creating…",
  bigSubmitButton = false,
  isSubmitting,
  error,
  onSubmit,
}: QuickCreateMeetingFormProps) {
  const formId = useId();
  const [title, setTitle] = useState(initialTitle);
  const [rows, setRows] = useState<BlockRow[]>(() =>
    (initialBlocks.length > 0 ? initialBlocks : DEFAULT_BLOCKS).map(
      (block, index) => ({
        id: index + 1,
        title: block.title,
        minutes: String(block.minutes),
      }),
    ),
  );
  const nextIdRef = useRef(rows.length + 1);
  const controlsRef = useRef(new Map<string, HTMLElement>());
  const [movedMessage, setMovedMessage] = useState("");
  const [validationError, setValidationError] = useState<string | null>(null);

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

  function handleSubmit(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const trimmedTitle = title.trim();
    if (!trimmedTitle) {
      setValidationError("Enter a meeting name before continuing.");
      return;
    }
    if (rowErrors.some((err) => err !== null)) {
      setValidationError("Fix the block durations before continuing.");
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
      setValidationError("Total duration must be at most 28 days.");
      return;
    }

    setValidationError(null);
    void onSubmit(trimmedTitle, cleanBlocks);
  }

  const displayError = validationError ?? error;
  const titleInputId = `${formId}-title`;
  const errorId = `${formId}-error`;
  const resolvedSubmitLabel = submitLabel
    ? submitLabel(totalMinutes > 0 ? Math.round(totalMinutes) : 15)
    : `Create meeting (${totalMinutes > 0 ? Math.round(totalMinutes) : 15} min)`;

  return (
    <form className="form" onSubmit={handleSubmit} noValidate>
      <div className="field">
        <label htmlFor={titleInputId}>{titleLabel}</label>
        <input
          id={titleInputId}
          type="text"
          required
          maxLength={200}
          value={title}
          placeholder={titlePlaceholder}
          aria-invalid={validationError ? "true" : undefined}
          aria-describedby={displayError ? errorId : undefined}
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
                <label htmlFor={`${formId}-block-title-${row.id}`}>
                  Block {index + 1} title
                </label>
                <input
                  id={`${formId}-block-title-${row.id}`}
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
                    rowErrors[index] ? `${formId}-block-error-${row.id}` : undefined
                  }
                />
              </div>
              <div className="field">
                <label htmlFor={`${formId}-block-minutes-${row.id}`}>Minutes</label>
                <input
                  id={`${formId}-block-minutes-${row.id}`}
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
                    rowErrors[index] ? `${formId}-block-error-${row.id}` : undefined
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
                  id={`${formId}-block-error-${row.id}`}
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

      {displayError ? (
        <p id={errorId} className="field__error" role="alert">
          {displayError}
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
          className={`button button--primary${bigSubmitButton ? " button--big" : ""}`}
          disabled={isSubmitting}
        >
          {isSubmitting ? submittingLabel : resolvedSubmitLabel}
        </button>
      </div>
    </form>
  );
}
