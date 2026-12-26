import { useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router";
import { ConfirmPanel } from "../ConfirmPanel";
import {
  formatDuration,
  formatMinutes,
  formatWeight,
  getPaceStatus,
  validateRating,
  type MeetingItem,
  type MeetingSection,
  type MeetingTemplate,
  type PacingState,
  type RatingsByPath,
  type SectionAllocation,
} from "../../lib/meeting-hud-core";
import {
  DELTA_THRESHOLD_MS,
  DONE_ROW_PATH,
  PACE_STATUS_LABEL,
  formatMachineAction,
  getDonePath,
  getOpenCheckableLabels,
  getVisibleLeaves,
  isItemCheckable,
} from "./hud-helpers";

export interface HudAgendaProps {
  readonly runId: string;
  readonly template: MeetingTemplate;
  readonly pacing: PacingState;
  readonly completedPaths: ReadonlySet<string>;
  readonly activePath: string | null;
  readonly ratings: RatingsByPath;
  readonly weightsEqualized: boolean;
  readonly readOnly: boolean;
  readonly isCompleted: boolean;
  /** Set while a finish or delete waits to be sent; editing is locked until then. */
  readonly waitingMessage?: string | null;
  readonly finishPending?: boolean;
  readonly unsentCount?: number;
  readonly refusedCount?: number;
  readonly confirmingFinish?: boolean;
  /** Names of what could not be saved, so nobody finishes without knowing. */
  readonly unsavedLabels?: readonly string[];
  readonly onRetryUnsaved?: (() => void) | undefined;
  readonly onSelectPath: (path: string) => void;
  readonly onToggleComplete: (path: string, nextCompleted: boolean) => void;
  readonly onDoneAndNext?: (() => void) | undefined;
  readonly onToggleEqualizeWeights: () => void;
  readonly onRatingChange: (
    path: string,
    participant: string,
    score: number | null,
  ) => void;
  readonly onRequestFinish?: (() => void) | undefined;
  readonly onFinish?: (() => void) | undefined;
  readonly onConfirmFinish?: (() => void) | undefined;
  readonly onCancelConfirmFinish: () => void;
}

interface RatingRowsProps {
  readonly path: string;
  readonly participants: readonly string[];
  readonly pathRatings: Readonly<Record<string, number>> | undefined;
  readonly disabled: boolean;
  readonly onRatingChange: (
    path: string,
    participant: string,
    score: number | null,
  ) => void;
}

function omitKey(
  record: Readonly<Record<string, string>>,
  key: string,
): Record<string, string> {
  const next: Record<string, string> = {};
  for (const [k, v] of Object.entries(record)) {
    if (k !== key) next[k] = v;
  }
  return next;
}

function RatingRows({
  path,
  participants,
  pathRatings,
  disabled,
  onRatingChange,
}: RatingRowsProps) {
  const baseId = useId();
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});

  // Saved when the box is left, so "10" is never saved as "1" on the way, and other devices' scores show again.
  function handleCommit(participant: string): void {
    const raw = drafts[participant];
    if (raw === undefined) return;
    const trimmed = raw.trim();
    const num = trimmed === "" ? null : Number(trimmed);
    if (!validateRating(num)) {
      setErrors((prev) => ({
        ...prev,
        [participant]: "Enter a whole number from 1 to 10.",
      }));
      return;
    }
    setDrafts((prev) => omitKey(prev, participant));
    setErrors((prev) => omitKey(prev, participant));
    if (num !== (pathRatings?.[participant] ?? null)) onRatingChange(path, participant, num);
  }

  function handleClear(participant: string): void {
    setDrafts((prev) => omitKey(prev, participant));
    setErrors((prev) => omitKey(prev, participant));
    onRatingChange(path, participant, null);
  }

  return (
    <div className="hud-ratings">
      {participants.map((participant) => {
        const inputId = `${baseId}-${participant}`;
        const errId = `${inputId}-err`;
        const stored = pathRatings?.[participant];
        const value =
          drafts[participant] ?? (stored !== undefined ? String(stored) : "");
        const errorMsg = errors[participant];
        return (
          <div key={participant} className="hud-rating-row">
            <label htmlFor={inputId} className="hud-rating-name">
              {participant}
            </label>
            <div className="hud-rating-control">
              <input
                id={inputId}
                type="number"
                min={1}
                max={10}
                step={1}
                inputMode="numeric"
                className="hud-rating-input"
                disabled={disabled}
                value={value}
                aria-invalid={errorMsg !== undefined ? "true" : undefined}
                aria-describedby={errorMsg !== undefined ? errId : undefined}
                onChange={(event) => {
                  const raw = event.target.value;
                  setDrafts((prev) => ({ ...prev, [participant]: raw }));
                }}
                onBlur={() => {
                  handleCommit(participant);
                }}
                onKeyDown={(event) => {
                  if (event.key === "Enter") handleCommit(participant);
                }}
              />
              <span className="hud-rating-suffix">/10</span>
              <button
                type="button"
                className="hud-rating-clear"
                disabled={disabled || (stored === undefined && value === "")}
                aria-label={`Clear rating for ${participant}`}
                onClick={() => {
                  handleClear(participant);
                }}
              >
                Clear
              </button>
            </div>
            {errorMsg !== undefined ? (
              <p id={errId} className="hud-field-error" role="alert">
                {errorMsg}
              </p>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}

interface LeafRowProps {
  readonly section: MeetingSection;
  readonly item: MeetingItem;
  readonly isActive: boolean;
  readonly isDone: boolean;
  readonly readOnly: boolean;
  readonly isCompleted: boolean;
  readonly pacing: PacingState;
  readonly participants: readonly string[];
  readonly pathRatings: Readonly<Record<string, number>> | undefined;
  readonly onSelectPath: (path: string) => void;
  readonly onToggleComplete: (path: string, nextCompleted: boolean) => void;
  readonly onDoneAndNext?: (() => void) | undefined;
  readonly onRatingChange: (
    path: string,
    participant: string,
    score: number | null,
  ) => void;
}

function LeafRow({
  section,
  item,
  isActive,
  isDone,
  readOnly,
  isCompleted,
  pacing,
  participants,
  pathRatings,
  onSelectPath,
  onToggleComplete,
  onDoneAndNext,
  onRatingChange,
}: LeafRowProps) {
  const rowRef = useRef<HTMLLIElement | null>(null);
  const [hovered, setHovered] = useState(false);

  useEffect(() => {
    if (isActive && rowRef.current && typeof rowRef.current.scrollIntoView === "function") {
      rowRef.current.scrollIntoView({ block: "nearest" });
    }
  }, [isActive]);

  const checkable = isItemCheckable(section, item);
  const alloc = pacing.todoAllocations[item.path];
  const elapsedMs = alloc?.elapsedMs ?? 0;
  const originalMs = alloc?.originalAllocatedMs ?? 0;
  const extraMs = originalMs > 0 ? elapsedMs - originalMs : 0;

  let timingText = "";
  let timingToneClass = "hud-tone-muted";
  if (isActive && !isDone && originalMs > 0) {
    timingText = `${formatDuration(elapsedMs)}/${formatDuration(originalMs)}`;
    if (elapsedMs > originalMs) {
      timingToneClass =
        pacing.bankedMs > 0 ? "hud-tone-amber" : "hud-tone-danger";
    }
  } else if (hovered && !isDone && checkable && Math.abs(extraMs) >= DELTA_THRESHOLD_MS) {
    const sign = extraMs >= 0 ? "+" : "-";
    timingText = `~${formatDuration(originalMs)} (${sign}${formatDuration(Math.abs(extraMs))})`;
  } else if (isDone && elapsedMs > 0) {
    timingText = formatDuration(elapsedMs);
  }

  const rowClasses = ["hud-leaf-row"];
  if (isActive) rowClasses.push("hud-leaf-row--active");
  if (isDone) rowClasses.push("hud-leaf-row--completed");

  return (
    <li ref={rowRef}>
      <div className={rowClasses.join(" ")}>
        {checkable ? (
          <button
            type="button"
            className={`hud-check-btn${isDone ? " hud-check-btn--done" : ""}`}
            disabled={readOnly || isCompleted}
            aria-label={`Mark ${item.title} ${isDone ? "incomplete" : "complete"}`}
            aria-pressed={isDone}
            onClick={() => {
              onToggleComplete(item.path, !isDone);
            }}
          >
            {isDone ? "✓" : ""}
          </button>
        ) : (
          <span className="hud-item-dash" aria-hidden="true">
            –
          </span>
        )}
        <button
          type="button"
          data-leaf-path={item.path}
          aria-current={isActive ? "true" : undefined}
          className={`hud-leaf-btn${item.kind === "item" ? " hud-leaf-btn--item" : ""}`}
          onMouseEnter={() => {
            setHovered(true);
          }}
          onMouseLeave={() => {
            setHovered(false);
          }}
          onFocus={() => {
            setHovered(true);
          }}
          onBlur={() => {
            setHovered(false);
          }}
          onClick={() => {
            onSelectPath(item.path);
          }}
        >
          <span className="hud-leaf-title">{item.title}</span>
          {timingText ? (
            <span className={`hud-leaf-timing ${timingToneClass}`}>
              {timingText}
            </span>
          ) : null}
        </button>
        {isActive && !readOnly && !isCompleted && onDoneAndNext ? (
          <button
            type="button"
            className="hud-chip hud-chip--select hud-done-next-btn"
            onClick={onDoneAndNext}
          >
            {getDonePath(section, item) ? "Done, next" : "Next"}
          </button>
        ) : null}
      </div>
      {item.kind === "rating" && participants.length > 0 ? (
        <RatingRows
          path={item.path}
          participants={participants}
          pathRatings={pathRatings}
          disabled={readOnly || isCompleted}
          onRatingChange={onRatingChange}
        />
      ) : null}
    </li>
  );
}

function sectionClassName(
  alloc: SectionAllocation | undefined,
  isActive: boolean,
): string {
  const classes = ["hud-section"];
  if (isActive) {
    classes.push("hud-section--active");
  } else if (alloc?.isComplete) {
    classes.push(
      alloc.completedWithinPace === false
        ? "hud-section--complete-over"
        : "hud-section--complete",
    );
  } else {
    classes.push("hud-section--inactive");
  }
  return classes.join(" ");
}

function countChanges(count: number): string {
  return count === 1 ? "1 change is" : `${count} changes are`;
}

export function HudAgenda({
  runId,
  template,
  pacing,
  completedPaths,
  activePath,
  ratings,
  weightsEqualized,
  readOnly,
  isCompleted,
  waitingMessage = null,
  finishPending = false,
  unsentCount = 0,
  refusedCount = 0,
  confirmingFinish = false,
  unsavedLabels = [],
  onRetryUnsaved,
  onSelectPath,
  onToggleComplete,
  onDoneAndNext,
  onToggleEqualizeWeights,
  onRatingChange,
  onRequestFinish,
  onFinish,
  onConfirmFinish,
  onCancelConfirmFinish,
}: HudAgendaProps) {
  const doneRef = useRef<HTMLDivElement | null>(null);
  const retryRef = useRef<HTMLButtonElement | null>(null);
  const hasUnsaved = unsavedLabels.length > 0;
  const effectiveWaitingMessage =
    waitingMessage ?? (finishPending ? "Finish waiting to send. Editing is locked until synced." : null);
  const doneActive = activePath === DONE_ROW_PATH || confirmingFinish;
  const openLabels = getOpenCheckableLabels(template, completedPaths);
  const editingLocked = readOnly || isCompleted || effectiveWaitingMessage !== null;

  useEffect(() => {
    if (doneActive && doneRef.current && typeof doneRef.current.scrollIntoView === "function") {
      doneRef.current.scrollIntoView({ block: "nearest" });
    }
  }, [doneActive]);

  // With refused notes, put focus on Retry saving first so nothing is lost by accident.
  useEffect(() => {
    if (confirmingFinish && hasUnsaved) retryRef.current?.focus();
  }, [confirmingFinish, hasUnsaved]);

  const allocBySlug = new Map<string, SectionAllocation>();
  for (const alloc of pacing.sections) {
    allocBySlug.set(alloc.slug, alloc);
  }
  const participants = template.participants ?? [];

  return (
    <div className="hud-agenda-scroll" role="region" aria-label="Meeting agenda">
      {template.sections.map((section) => {
        const alloc = allocBySlug.get(section.slug);
        const visibleLeaves = getVisibleLeaves(section);
        const implicitLeaf = section.items[0];
        const isSectionActive =
          activePath !== null &&
          section.items.some((entry) => entry.path === activePath);
        const paceStatus = getPaceStatus(
          alloc?.elapsedMs ?? 0,
          alloc?.fairShareMs ?? 0,
          isSectionActive,
        );
        const claimText = alloc?.isComplete
          ? `${formatMinutes(alloc.elapsedMs)} ✓`
          : formatMinutes(alloc?.allocatedMs ?? 0);
        const claimClass = alloc?.isComplete
          ? alloc.completedWithinPace === false
            ? "hud-section-claim hud-section-claim--over"
            : "hud-section-claim hud-section-claim--done"
          : "hud-section-claim";

        const implicitCheckable =
          implicitLeaf !== undefined &&
          (visibleLeaves.length === 0 || implicitLeaf.slug === "section") &&
          isItemCheckable(section, implicitLeaf);
        const implicitDone =
          implicitLeaf !== undefined && completedPaths.has(implicitLeaf.path);
        const implicitActive =
          implicitLeaf !== undefined && activePath === implicitLeaf.path;

        return (
          <section
            key={section.slug}
            className={sectionClassName(alloc, isSectionActive)}
            aria-label={section.title}
          >
            <div className="hud-section-header">
              <span
                className="hud-pace-dot"
                data-pace-status={paceStatus}
                aria-hidden="true"
              />
              <span className="hud-sr-only">
                {PACE_STATUS_LABEL[paceStatus]}
              </span>

              {implicitCheckable ? (
                <button
                  type="button"
                  className={`hud-check-btn${implicitDone ? " hud-check-btn--done" : ""}`}
                  disabled={editingLocked}
                  aria-label={`Mark ${section.title} ${implicitDone ? "incomplete" : "complete"}`}
                  aria-pressed={implicitDone}
                  onClick={() => {
                    onToggleComplete(implicitLeaf.path, !implicitDone);
                  }}
                >
                  {implicitDone ? "✓" : ""}
                </button>
              ) : null}

              <h2 className="hud-section-title">
                {visibleLeaves.length === 0 && implicitLeaf ? (
                  <button
                    type="button"
                    data-leaf-path={implicitLeaf.path}
                    aria-current={implicitActive ? "true" : undefined}
                    className="hud-section-title-btn"
                    onClick={() => {
                      onSelectPath(implicitLeaf.path);
                    }}
                  >
                    {section.title}
                  </button>
                ) : (
                  section.title
                )}
              </h2>

              {implicitCheckable && implicitActive && !editingLocked && onDoneAndNext ? (
                <button
                  type="button"
                  className="hud-chip hud-chip--select hud-done-next-btn"
                  onClick={onDoneAndNext}
                >
                  Done, next
                </button>
              ) : null}

              <span className={claimClass}>{claimText}</span>

              <button
                type="button"
                className="hud-weight-chip"
                aria-pressed={weightsEqualized}
                aria-label={`Equalise section weights (current weight ${formatWeight(section.weight)})`}
                onClick={onToggleEqualizeWeights}
              >
                ×{formatWeight(section.weight)}
              </button>
            </div>

            {section.paragraphs?.map((para, index) => (
              <p key={index} className="hud-section-para">
                {para}
              </p>
            ))}

            {section.machineAction ? (
              <div className="hud-machine-action">
                <span className="hud-machine-action-cmd">
                  {formatMachineAction(section.machineAction)}
                </span>
                <span>read-only on web</span>
              </div>
            ) : null}

            {visibleLeaves.length > 0 ? (
              <ul className="hud-leaf-list">
                {visibleLeaves.map((item) => (
                  <LeafRow
                    key={item.path}
                    section={section}
                    item={item}
                    isActive={activePath === item.path}
                    isDone={completedPaths.has(item.path)}
                    readOnly={readOnly}
                    isCompleted={isCompleted || effectiveWaitingMessage !== null}
                    pacing={pacing}
                    participants={participants}
                    pathRatings={ratings[item.path]}
                    onSelectPath={onSelectPath}
                    onToggleComplete={onToggleComplete}
                    onDoneAndNext={onDoneAndNext}
                    onRatingChange={onRatingChange}
                  />
                ))}
              </ul>
            ) : null}
          </section>
        );
      })}

      {!readOnly ? (
        <div
          ref={doneRef}
          data-done-row="true"
          className={`hud-done-row${doneActive ? " hud-done-row--active" : ""}${isCompleted ? " hud-done-row--saved" : ""}`}
        >
          {isCompleted ? (
            <>
              <span className="hud-done-box hud-done-box--checked" aria-hidden="true">
                ✓
              </span>
              <Link
                to={`/meet/summary/${encodeURIComponent(runId)}`}
                className="hud-saved-link"
              >
                Saved → View meeting summary
              </Link>
            </>
          ) : effectiveWaitingMessage !== null ? (
            <div className="hud-done-confirm" role="status">
              <span>{effectiveWaitingMessage}</span>
            </div>
          ) : confirmingFinish ? (
            <ConfirmPanel
              className="hud-done-confirm"
              label="Confirm finish meeting"
              returnFocusId="hud-finish"
              onCancel={onCancelConfirmFinish}
            >
              <span>
                {hasUnsaved ? (
                  <strong>{`Not saved: ${unsavedLabels.join(", ")}. The summary will miss this. `}</strong>
                ) : null}
                {openLabels.length > 0
                  ? `Still open (${openLabels.length}): ${openLabels.join(", ")}. Finish meeting anyway?`
                  : "Finish meeting and export summary?"}
                {unsentCount > 0
                  ? ` ${countChanges(unsentCount)} not saved yet. Finish when saved sends everything first, then finishes.`
                  : ""}
                {!hasUnsaved && refusedCount > 0
                  ? ` ${countChanges(refusedCount)} refused and will be missing from the summary. Keep going to retry or dismiss below.`
                  : ""}
              </span>
              <div className="hud-done-confirm-actions">
                {hasUnsaved ? (
                  <button
                    ref={retryRef}
                    type="button"
                    className="hud-chip hud-chip--select"
                    onClick={onRetryUnsaved}
                  >
                    Retry saving
                  </button>
                ) : null}
                <button
                  type="button"
                  className={hasUnsaved ? "hud-chip hud-chip--quiet" : "hud-chip hud-chip--select"}
                  onClick={onConfirmFinish ?? onFinish}
                >
                  {unsentCount > 0 ? "Finish when saved" : "Confirm finish"}
                </button>
                <button
                  type="button"
                  className="hud-chip hud-chip--quiet"
                  onClick={onCancelConfirmFinish}
                >
                  Keep going
                </button>
              </div>
            </ConfirmPanel>
          ) : (
            <button
              id="hud-finish"
              type="button"
              className="hud-done-btn"
              aria-current={doneActive ? "true" : undefined}
              onClick={onRequestFinish ?? onFinish}
            >
              <span className="hud-done-box" aria-hidden="true" />
              <span>Done — export meeting summary</span>
            </button>
          )}
        </div>
      ) : null}
    </div>
  );
}
