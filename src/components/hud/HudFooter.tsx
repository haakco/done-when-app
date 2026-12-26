import { useState } from "react";
import type { PendingOp } from "../../data/meeting-outbox";
import { ConfirmPanel } from "../ConfirmPanel";
import type { SyncStatusState } from "./hud-helpers";

export interface HudFooterProps {
  readonly readOnly: boolean;
  readonly isCompleted: boolean;
  readonly syncStatus: SyncStatusState;
  readonly isDeleting?: boolean;
  readonly parkedOps?: readonly PendingOp[] | undefined;
  readonly storageWarning?: string | null | undefined;
  readonly onRetryParked?: ((opId: string) => void) | undefined;
  readonly onDismissParked?: ((opId: string) => void) | undefined;
  readonly onConfirmCancel?: (() => void) | undefined;
}

const KEY_HINTS = [
  { key: "j/k", desc: "nav" },
  { key: "spc", desc: "done+next" },
  { key: "↵", desc: "notes" },
  { key: "p", desc: "spin-off" },
  { key: "r", desc: "rebalance" },
] as const;

export function HudFooter({
  readOnly,
  isCompleted,
  syncStatus,
  isDeleting = false,
  parkedOps = [],
  storageWarning = null,
  onRetryParked,
  onDismissParked,
  onConfirmCancel,
}: HudFooterProps) {
  const [confirmingCancel, setConfirmingCancel] = useState(false);
  const firstParked = parkedOps[0];

  return (
    <div className="hud-footer-wrap">
      {!readOnly && storageWarning ? (
        <div className="hud-storage-warning-bar" role="alert">
          <span>{storageWarning}</span>
        </div>
      ) : null}
      {!readOnly && firstParked ? (
        <div className="hud-save-error-bar" role="alert">
          <span className="hud-save-error-text">
            Not saved: {firstParked.refusal?.message}
            {parkedOps.length > 1 ? ` (+${parkedOps.length - 1} more)` : ""}
          </span>
          <span className="hud-save-error-actions">
            {onRetryParked ? (
              <button
                type="button"
                className="hud-chip hud-chip--select"
                onClick={() => {
                  onRetryParked(firstParked.opId);
                }}
              >
                Retry
              </button>
            ) : null}
            {onDismissParked ? (
              <button
                type="button"
                className="hud-chip hud-chip--quiet"
                onClick={() => {
                  onDismissParked(firstParked.opId);
                }}
              >
                Dismiss
              </button>
            ) : null}
          </span>
        </div>
      ) : null}
      <footer className="hud-footer">
      {!readOnly ? (
        <ul className="hud-hints" aria-label="Keyboard shortcuts">
          {KEY_HINTS.map((hint) => (
            <li key={hint.key}>
              <span className="hud-hint-key">{hint.key}</span>
              <span className="hud-hint-desc">{hint.desc}</span>
            </li>
          ))}
        </ul>
      ) : (
        <span className="hud-hint-desc">Read-only view</span>
      )}

      <div className="hud-footer-right">
        <span
          className="hud-sync-status"
          data-sync-status={syncStatus.kind}
          role="status"
          aria-live="polite"
        >
          {syncStatus.label}
        </span>

        {!readOnly && !isCompleted && onConfirmCancel ? (
          confirmingCancel ? (
            <ConfirmPanel
              className="hud-cancel-confirm"
              label="Confirm delete run"
              returnFocusId="hud-delete-run"
              onCancel={() => {
                setConfirmingCancel(false);
              }}
            >
              <span>Delete run?</span>
              <button
                type="button"
                className="hud-chip hud-chip--danger"
                disabled={isDeleting}
                onClick={onConfirmCancel}
              >
                {isDeleting ? "Deleting…" : "Confirm"}
              </button>
              <button
                type="button"
                className="hud-chip hud-chip--quiet"
                disabled={isDeleting}
                onClick={() => {
                  setConfirmingCancel(false);
                }}
              >
                Keep
              </button>
            </ConfirmPanel>
          ) : (
            <button
              id="hud-delete-run"
              type="button"
              className="hud-chip hud-chip--danger"
              onClick={() => {
                setConfirmingCancel(true);
              }}
            >
              Delete run
            </button>
          )
        ) : null}
      </div>
    </footer>
    </div>
  );
}
