import { useId, type SubmitEvent, type RefObject } from "react";
import type { RunNote } from "../../lib/meeting-hud-core";

export interface HudPanelsProps {
  /** The item the note box writes to; null when no item is selected. */
  readonly notePath: string | null;
  readonly noteLabel: string | null;
  readonly noteBody: string;
  readonly spinOffs: readonly RunNote[];
  readonly spinOffPath: string | null;
  readonly spinOffDraft: string;
  readonly readOnly: boolean;
  readonly isCompleted: boolean;
  readonly notesRef: RefObject<HTMLTextAreaElement | null>;
  readonly spinOffRef: RefObject<HTMLInputElement | null>;
  readonly onNoteFocus: () => void;
  readonly onNoteBlur: () => void;
  readonly onNoteChange: (path: string, body: string) => void;
  readonly onSpinOffDraftChange: (draft: string) => void;
  readonly onSubmitSpinOff: () => void;
}

export function HudPanels({
  notePath,
  noteLabel,
  noteBody,
  spinOffs,
  spinOffPath,
  spinOffDraft,
  readOnly,
  isCompleted,
  notesRef,
  spinOffRef,
  onNoteFocus,
  onNoteBlur,
  onNoteChange,
  onSpinOffDraftChange,
  onSubmitSpinOff,
}: HudPanelsProps) {
  const notesId = useId();
  const spinOffId = useId();

  const hasNoteTarget = notePath !== null;
  const noteDisabled = readOnly || isCompleted || !hasNoteTarget;
  const canCaptureSpinOff = !readOnly && !isCompleted;

  function handleSpinOffSubmit(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    if (canCaptureSpinOff) onSubmitSpinOff();
  }

  return (
    <div className="hud-panels">
      <section className="hud-panel hud-panel-notes" aria-label="Notes">
        <div
          className={`hud-panel-header${hasNoteTarget ? " hud-panel-header--active" : ""}`}
        >
          <label htmlFor={notesId}>
            Notes{noteLabel ? ` · ${noteLabel}` : ""}
          </label>
        </div>
        <textarea
          ref={notesRef}
          id={notesId}
          className="hud-notes-textarea"
          value={noteBody}
          disabled={noteDisabled}
          placeholder={
            hasNoteTarget
              ? "Capture notes for this item…"
              : "Select an agenda item to take notes…"
          }
          onFocus={onNoteFocus}
          onBlur={onNoteBlur}
          onChange={(event) => {
            if (hasNoteTarget) {
              onNoteChange(notePath, event.target.value);
            }
          }}
        />
      </section>

      <section className="hud-panel hud-panel-spinoffs" aria-label="Spin-offs">
        <div className="hud-panel-header">
          <span>Spin-offs</span>
          <span>{spinOffs.length}</span>
        </div>

        {spinOffs.length === 0 ? (
          <p className="hud-spinoff-empty">No spin-offs captured yet.</p>
        ) : (
          <ul className="hud-spinoff-list">
            {spinOffs.map((entry) => (
              <li key={entry.id} className="hud-spinoff-item">
                {entry.path ? (
                  <span className="hud-spinoff-tag">[{entry.path}]</span>
                ) : null}
                <span>{entry.body}</span>
              </li>
            ))}
          </ul>
        )}

        {!readOnly ? (
          <form className="hud-spinoff-form" onSubmit={handleSpinOffSubmit}>
            <label htmlFor={spinOffId} className="hud-sr-only">
              Capture spin-off
            </label>
            <input
              ref={spinOffRef}
              id={spinOffId}
              type="text"
              className="hud-spinoff-input"
              disabled={!canCaptureSpinOff}
              value={spinOffDraft}
              placeholder={`Capture spin-off [${spinOffPath ?? "meeting"}]…`}
              onChange={(event) => {
                onSpinOffDraftChange(event.target.value);
              }}
            />
            <button
              type="submit"
              className="hud-spinoff-submit"
              aria-label="Add spin-off"
              disabled={!canCaptureSpinOff || spinOffDraft.trim().length === 0}
            >
              ↵
            </button>
          </form>
        ) : null}
      </section>
    </div>
  );
}
