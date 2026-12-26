import { useHydrated } from "../../lib/use-hydrated";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router";
import {
  formatDuration,
  type PacingState,
  type RollCallData,
} from "../../lib/meeting-hud-core";
import {
  DELTA_THRESHOLD_MS,
  computeRemainingReadout,
  formatClockTime,
  formatShortDate,
} from "./hud-helpers";
import { RollCallPopover } from "./RollCallPopover";

export interface HudHeaderProps {
  readonly title: string;
  readonly headingTag?: "h1" | "h2";
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly nowMs: number;
  readonly completedAt?: string | undefined;
  readonly isScheduled?: boolean;
  readonly pacing: PacingState;
  readonly completedTodos: number;
  readonly totalTodos: number;
  readonly readOnly: boolean;
  readonly hasParticipants: boolean;
  readonly rollCall: RollCallData;
  readonly rollCallOpen: boolean;
  readonly onToggleRollCall: () => void;
  readonly onRollCallChange: (next: RollCallData) => void;
  readonly showOverlayToggle?: boolean | undefined;
  readonly overlayOpen?: boolean | undefined;
  readonly onToggleOverlay?: (() => void) | undefined;
  readonly shareUrl?: string | null | undefined;
  readonly shareBusy?: boolean | undefined;
  readonly shareError?: string | null | undefined;
  readonly onShare?: (() => void) | undefined;
  readonly onRotateShareLink?: (() => void) | undefined;
}

export function HudHeader({
  title,
  headingTag = "h1",
  startedAt,
  durationMinutes,
  nowMs,
  completedAt,
  isScheduled = false,
  pacing,
  completedTodos,
  totalTodos,
  readOnly,
  hasParticipants,
  rollCall,
  rollCallOpen,
  onToggleRollCall,
  onRollCallChange,
  showOverlayToggle = false,
  overlayOpen = false,
  onToggleOverlay,
  shareUrl,
  shareBusy = false,
  shareError,
  onShare,
  onRotateShareLink,
}: HudHeaderProps) {
  const rollCallBtnRef = useRef<HTMLButtonElement | null>(null);
  const shareBtnRef = useRef<HTMLButtonElement | null>(null);
  const shareDialogRef = useRef<HTMLDivElement | null>(null);
  const [shareOpen, setShareOpen] = useState(false);
  const [copiedNotice, setCopiedNotice] = useState(false);

  useEffect(() => {
    if (!shareOpen) return undefined;
    shareDialogRef.current?.focus();
    function onKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        event.stopPropagation();
        setShareOpen(false);
        shareBtnRef.current?.focus();
      }
    }
    window.addEventListener("keydown", onKeyDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [shareOpen]);

  function handleShareClick(): void {
    if (shareOpen) {
      setShareOpen(false);
      return;
    }
    setShareOpen(true);
    setCopiedNotice(false);
    onShare?.();
  }

  function handleCopyShareUrl(): void {
    if (!shareUrl || typeof navigator === "undefined") return;
    const clipboard = navigator.clipboard as Clipboard | undefined;
    if (!clipboard) return;
    void clipboard.writeText(shareUrl).then(() => {
      setCopiedNotice(true);
    }).catch(() => undefined);
  }
  const startedAtMs = Date.parse(startedAt);
  const endsAtMs = startedAtMs + durationMinutes * 60_000;
  const isCompleted = Boolean(completedAt);
  const hydrated = useHydrated();
  const isPreStart = !Number.isNaN(startedAtMs) && nowMs < startedAtMs;
  const pastEnd = !Number.isNaN(endsAtMs) && nowMs > endsAtMs;

  const startLabel = isPreStart
    ? isScheduled
      ? "Starting"
      : "Ready"
    : "Started";

  const remaining = computeRemainingReadout(
    pacing.totalMs,
    pacing.elapsedMs,
    pacing.remainingMs,
  );
  const showBankDelta = Math.abs(pacing.bankedMs) >= DELTA_THRESHOLD_MS;
  const isBanked = pacing.bankedMs >= 0;
  const progressRatio =
    totalTodos > 0 ? Math.min(1, completedTodos / totalTodos) : 0;

  function closePopover(): void {
    onToggleRollCall();
    rollCallBtnRef.current?.focus();
  }

  return (
    <>
      <header className="hud-header">
        <div className="hud-header-top">
          {headingTag === "h2" ? (
            <h2 className="hud-title">{title}</h2>
          ) : (
            <h1 className="hud-title">{title}</h1>
          )}
          <span className="hud-date">{formatShortDate(startedAt)}</span>
          <div className="hud-header-actions">
            {!readOnly && onShare ? (
              <div className="hud-rollcall-anchor">
                <button
                  ref={shareBtnRef}
                  type="button"
                  className="hud-chip hud-chip--select"
                  aria-expanded={shareOpen}
                  aria-haspopup="dialog"
                  onClick={handleShareClick}
                >
                  Share
                </button>
                {shareOpen ? (
                  <div
                    ref={shareDialogRef}
                    tabIndex={-1}
                    className="hud-popover"
                    role="dialog"
                    aria-label="Share live view"
                  >
                    <div className="hud-popover-head">
                      <h2 className="hud-popover-title">Share live view</h2>
                      <button
                        type="button"
                        className="hud-chip hud-chip--quiet"
                        onClick={() => {
                          setShareOpen(false);
                          shareBtnRef.current?.focus();
                        }}
                      >
                        Close
                      </button>
                    </div>
                    {shareBusy && !shareUrl ? (
                      <p className="hud-tone-muted" role="status">
                        Loading link…
                      </p>
                    ) : null}
                    {shareUrl ? (
                      <div className="hud-share-body">
                        <code className="hud-share-url">{shareUrl}</code>
                        <div className="hud-popover-row">
                          <button
                            type="button"
                            className="hud-chip hud-chip--select"
                            onClick={handleCopyShareUrl}
                          >
                            {copiedNotice ? "Copied" : "Copy link"}
                          </button>
                          {onRotateShareLink ? (
                            <button
                              type="button"
                              className="hud-chip hud-chip--quiet"
                              disabled={shareBusy}
                              onClick={() => {
                                setCopiedNotice(false);
                                onRotateShareLink();
                              }}
                            >
                              {shareBusy ? "Replacing…" : "Replace link"}
                            </button>
                          ) : null}
                        </div>
                      </div>
                    ) : null}
                    {shareError ? (
                      <p className="hud-field-error" role="alert">
                        {shareError}
                      </p>
                    ) : null}
                  </div>
                ) : null}
              </div>
            ) : null}
            {hasParticipants && !readOnly && !isCompleted ? (
              <div className="hud-rollcall-anchor">
                <button
                  ref={rollCallBtnRef}
                  type="button"
                  className="hud-chip hud-chip--select"
                  aria-expanded={rollCallOpen}
                  aria-haspopup="dialog"
                  onClick={onToggleRollCall}
                >
                  Roll call
                </button>
                {rollCallOpen ? (
                  <RollCallPopover
                    rollCall={rollCall}
                    onChange={onRollCallChange}
                    onClose={closePopover}
                  />
                ) : null}
              </div>
            ) : null}
            {showOverlayToggle && onToggleOverlay ? (
              <button
                type="button"
                className={`hud-chip${overlayOpen ? " hud-chip--select" : ""}`}
                aria-expanded={overlayOpen}
                onClick={onToggleOverlay}
              >
                Overlay
              </button>
            ) : null}
            {!readOnly ? (
              <Link to="/meet" className="hud-chip hud-chip--quiet">
                Meetings
              </Link>
            ) : null}
          </div>
        </div>

        <div className="hud-clock-row">
          <div className="hud-clock-bounds">
            <span>
              {startLabel}{" "}
              {hydrated && !Number.isNaN(startedAtMs) ? formatClockTime(startedAtMs) : "--:--"}
            </span>
            <span className={pastEnd ? "hud-tone-danger" : undefined}>
              Ending{" "}
              {hydrated && !Number.isNaN(endsAtMs) ? formatClockTime(endsAtMs) : "--:--"}
            </span>
          </div>

          <div className="hud-clock-live">
            {isPreStart && isScheduled ? (
              <span className="hud-tone-muted">
                in {formatDuration(startedAtMs - nowMs)}
              </span>
            ) : null}
            {showBankDelta ? (
              <span
                className={isBanked ? "hud-tone-done" : "hud-tone-amber"}
              >
                {isBanked ? "banked" : "borrowed"}{" "}
                {formatDuration(Math.abs(pacing.bankedMs))}
              </span>
            ) : null}
            <span className="hud-tone-text">
              {formatDuration(pacing.elapsedMs)} elapsed
            </span>
            <span className={remaining.toneClass}>{remaining.text}</span>
          </div>
        </div>
      </header>

      <div
        className="hud-progress-track"
        role="progressbar"
        aria-label="Completed agenda items"
        aria-valuemin={0}
        aria-valuemax={totalTodos}
        aria-valuenow={completedTodos}
        aria-valuetext={`${completedTodos} of ${totalTodos} done`}
      >
        <div
          className="hud-progress-fill"
          style={{ width: `${(progressRatio * 100).toFixed(2)}%` }}
        />
      </div>
    </>
  );
}
