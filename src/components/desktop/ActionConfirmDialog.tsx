import { useEffect, useId } from "react";
import "./desktop.css";

export interface ActionConfirmDialogProps {
  readonly label: string;
  readonly displayCommand: string;
  readonly error?: string | null;
  readonly onRunOnce: () => void;
  readonly onAlwaysAllowThis: () => void;
  readonly onDeny: () => void;
}

export function ActionConfirmDialog({
  label,
  displayCommand,
  error = null,
  onRunOnce,
  onAlwaysAllowThis,
  onDeny,
}: ActionConfirmDialogProps) {
  const headingId = useId();

  useEffect(() => {
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        onDeny();
      }
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [onDeny]);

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
          <span className="desktop-muted">This runs on your computer:</span>
          <pre className="desktop-command">{displayCommand}</pre>
          <span className="desktop-muted">
            “Always allow this” covers exactly this. Anything different asks
            again.
          </span>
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
