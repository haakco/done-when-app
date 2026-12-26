import { useEffect, useId, useState } from "react";
import type { ActionSpec } from "./desktop-bridge";
import "./desktop.css";

export interface ActionConfirmDialogProps {
  readonly open: boolean;
  readonly label: string;
  readonly spec: ActionSpec;
  readonly displayCommand: string;
  readonly suggestedPattern: string;
  readonly error?: string | null;
  readonly onRunOnce: () => void;
  readonly onAlwaysAllowThis: () => void;
  readonly onAlwaysAllowMatching: (pattern: string) => void;
  readonly onDeny: () => void;
}

export function ActionConfirmDialog({
  open,
  label,
  spec,
  displayCommand,
  suggestedPattern,
  error = null,
  onRunOnce,
  onAlwaysAllowThis,
  onAlwaysAllowMatching,
  onDeny,
}: ActionConfirmDialogProps) {
  const headingId = useId();
  const patternId = useId();
  const [typed, setTyped] = useState<{
    suggestedPattern: string;
    value: string;
  } | null>(null);
  const patternDraft =
    typed?.suggestedPattern === suggestedPattern ? typed.value : suggestedPattern;

  useEffect(() => {
    if (!open) {
      return;
    }
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        onDeny();
      }
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [open, onDeny]);

  if (!open) {
    return null;
  }

  return (
    <div className="desktop-backdrop">
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={headingId}
        className="desktop-modal"
      >
        <div className="desktop-panel-header">
          <h2 id={headingId} className="desktop-panel-title">
            Run action: {label}
          </h2>
        </div>

        <div className="desktop-field">
          <span className="desktop-muted">
            Exact {spec.kind === "shortcut" ? "shortcut" : "command"} to run:
          </span>
          <pre className="desktop-command">{displayCommand}</pre>
        </div>

        <div className="desktop-field">
          <label htmlFor={patternId} className="desktop-label">
            Pattern to always allow (* matches anything)
          </label>
          <input
            id={patternId}
            type="text"
            className="desktop-input"
            value={patternDraft}
            spellCheck={false}
            onChange={(event) => {
              setTyped({ suggestedPattern, value: event.target.value });
            }}
          />
        </div>

        {error ? (
          <p className="desktop-library-error" role="alert">
            {error}
          </p>
        ) : null}

        <div className="desktop-btn-row">
          <button
            type="button"
            className="desktop-btn desktop-btn--primary"
            onClick={onRunOnce}
          >
            Run once
          </button>
          <button
            type="button"
            className="desktop-btn desktop-btn--allow"
            onClick={onAlwaysAllowThis}
          >
            Always allow this
          </button>
          <button
            type="button"
            className="desktop-btn desktop-btn--allow"
            disabled={patternDraft.trim().length === 0}
            onClick={() => {
              onAlwaysAllowMatching(patternDraft.trim());
            }}
          >
            Always allow matching…
          </button>
          <button
            type="button"
            className="desktop-btn desktop-btn--danger"
            onClick={onDeny}
          >
            Don&apos;t allow
          </button>
        </div>
      </div>
    </div>
  );
}
