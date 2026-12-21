import { useId, useState, type SubmitEvent, type RefObject } from "react";
import type { RunNote } from "../../lib/meeting-hud-core";
import { DONE_ROW_PATH } from "./hud-helpers";

export interface HudPanelsProps {
  readonly activePath: string | null;
  readonly activeLabel: string | null;
  readonly noteBody: string;
  readonly spinOffs: readonly RunNote[];
  readonly readOnly: boolean;
  readonly isCompleted: boolean;
  readonly notesRef: RefObject<HTMLTextAreaElement | null>;
  readonly spinOffRef: RefObject<HTMLInputElement | null>;
  readonly onNoteChange: (path: string, body: string) => void;
  readonly onAddSpinOff: (path: string | null, body: string) => void;
}

export function HudPanels({
  activePath,
  activeLabel,
  noteBody,
  spinOffs,
  readOnly,
  isCompleted,
  notesRef,
  spinOffRef,
  onNoteChange,
  onAddSpinOff,
}: HudPanelsProps) {
  const notesId = useId();
  const spinOffId = useId();
  const [spinOffDraft, setSpinOffDraft] = useState("");

  const hasNoteTarget = activePath !== null && activePath !== DONE_ROW_PATH;
  const noteDisabled = readOnly || isCompleted || !hasNoteTarget;
  const spinOffPath = hasNoteTarget ? activePath : null;
  const canCaptureSpinOff = !readOnly && !isCompleted;

  function handleSpinOffSubmit(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const trimmed = spinOffDraft.trim();
    if (trimmed.length === 0 || !canCaptureSpinOff) return;
    onAddSpinOff(spinOffPath, trimmed);
    setSpinOffDraft("");
  }

  return (
    <div className="hud-panels">
      <section className="hud-panel hud-panel-notes" aria-label="Notes">
        <div
          className={`hud-panel-header${hasNoteTarget ? " hud-panel-header--active" : ""}`}
        >
          <label htmlFor={notesId}>
            Notes{activeLabel ? ` · ${activeLabel}` : ""}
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
          onChange={(event) => {
            if (hasNoteTarget) {
              onNoteChange(activePath, event.target.value);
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
                setSpinOffDraft(event.target.value);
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
