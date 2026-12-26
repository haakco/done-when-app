import { useId, useLayoutEffect, useRef, useState, type FocusEvent, type SubmitEvent, type RefObject } from "react";
import { moveCaret } from "../../lib/note-merge";
import type { RunNote } from "../../lib/meeting-hud-core";
import { DONE_ROW_PATH } from "./hud-helpers";

export interface HudPanelsProps {
  readonly activePath: string | null;
  readonly activeLabel: string | null;
  /** The item the meeting moved to on another device while this one stays on its note. */
  readonly meetingMovedTo: string | null;
  readonly onFollowMeeting?: (() => void) | undefined;
  readonly onFocusChange?: ((focused: boolean) => void) | undefined;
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
  meetingMovedTo,
  onFollowMeeting,
  onFocusChange,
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

  // Text merged in from elsewhere must not move the caret away from the words being typed.
  const caretRef = useRef({ path: activePath, body: noteBody, start: 0, end: 0 });
  useLayoutEffect(() => {
    const box = notesRef.current;
    if (!box) return;
    const last = caretRef.current;
    if (last.path === activePath && last.body !== noteBody && document.activeElement === box) {
      box.setSelectionRange(
        moveCaret(last.body, noteBody, last.start),
        moveCaret(last.body, noteBody, last.end),
      );
    }
    caretRef.current = { path: activePath, body: noteBody, start: box.selectionStart, end: box.selectionEnd };
  }, [activePath, noteBody, notesRef]);

  function rememberCaret(box: HTMLTextAreaElement): void {
    caretRef.current = { path: activePath, body: box.value, start: box.selectionStart, end: box.selectionEnd };
  }

  function handleFocus(): void {
    onFocusChange?.(true);
  }

  function handleBlur({ relatedTarget }: FocusEvent): void {
    if (relatedTarget === null || (relatedTarget !== notesRef.current && relatedTarget !== spinOffRef.current)) {
      onFocusChange?.(false);
    }
  }

  function handleSpinOffSubmit(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const trimmed = spinOffDraft.trim();
    if (trimmed.length === 0 || !canCaptureSpinOff) return;
    onAddSpinOff(spinOffPath, trimmed);
    setSpinOffDraft("");
  }

  return (
    <div className="hud-panels">
      {meetingMovedTo !== null ? (
        <div className="hud-meeting-moved" role="status">
          <span>Meeting moved to {meetingMovedTo}</span>
          <button type="button" className="hud-chip hud-chip--select" onClick={onFollowMeeting}>
            Go there
          </button>
        </div>
      ) : null}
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
          onFocus={handleFocus}
          onBlur={handleBlur}
          onSelect={(event) => {
            rememberCaret(event.currentTarget);
          }}
          onChange={(event) => {
            rememberCaret(event.currentTarget);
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
              onFocus={handleFocus}
              onBlur={handleBlur}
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
