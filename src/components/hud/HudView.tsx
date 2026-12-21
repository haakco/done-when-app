import { useEffect, useMemo, useRef, useState } from "react";
import {
  applyRollCallWithActiveFallback,
  checkableItems,
  computePacing,
  computeRailLayout,
  getCompletedPaths,
  getLastActivated,
  type FallbackTransition,
  type MeetingTemplate,
  type RatingsByPath,
  type RollCallData,
  type RunNote,
  type TimingEvent,
} from "../../lib/meeting-hud-core";
import { HudAgenda } from "./HudAgenda";
import { HudFooter } from "./HudFooter";
import { HudHeader } from "./HudHeader";
import { HudPanels } from "./HudPanels";
import { ProgressRail } from "./ProgressRail";
import {
  DONE_ROW_PATH,
  equalizeSectionWeights,
  findSectionAndItem,
  getNavigablePaths,
  isItemCheckable,
  isTextEntryTarget,
  type SyncStatusState,
} from "./hud-helpers";

export interface HudViewProps {
  readonly runId: string;
  readonly template: MeetingTemplate;
  readonly headingTag?: "h1" | "h2";
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly nowMs: number;
  readonly completedAt?: string | undefined;
  readonly events: readonly TimingEvent[];
  readonly notes: readonly RunNote[];
  readonly rollCall: RollCallData;
  readonly ratings: RatingsByPath;
  readonly readOnly: boolean;
  readonly isShareView?: boolean;
  readonly isFinishing?: boolean;
  readonly isDeleting?: boolean;
  readonly syncStatus: SyncStatusState;
  readonly activePath?: string | null | undefined;
  readonly onActivePathChange?: ((nextPath: string, prevPath: string | null) => void) | undefined;
  readonly onToggleComplete?: ((path: string, nextCompleted: boolean) => void) | undefined;
  readonly onNoteChange?: ((path: string, body: string) => void) | undefined;
  readonly onAddSpinOff?: ((path: string | null, body: string) => void) | undefined;
  readonly onRollCallChange?:
    | ((next: RollCallData, fallback: FallbackTransition | null) => void)
    | undefined;
  readonly onRatingChange?:
    | ((path: string, participant: string, score: number | null) => void)
    | undefined;
  readonly onFinish?: (() => void) | undefined;
  readonly onConfirmCancel?: (() => void) | undefined;
}

export function HudView({
  runId,
  template,
  headingTag = "h1",
  startedAt,
  durationMinutes,
  nowMs,
  completedAt,
  events,
  notes,
  rollCall,
  ratings,
  readOnly,
  isShareView = false,
  isFinishing = false,
  isDeleting = false,
  syncStatus,
  activePath: controlledActivePath,
  onActivePathChange,
  onToggleComplete,
  onNoteChange,
  onAddSpinOff,
  onRollCallChange,
  onRatingChange,
  onFinish,
  onConfirmCancel,
}: HudViewProps) {
  const isCompleted = Boolean(completedAt);
  const controlsReadOnly = readOnly || isShareView || isCompleted;

  const [weightsEqualized, setWeightsEqualized] = useState(false);
  const [rollCallOpen, setRollCallOpen] = useState(false);

  const notesRef = useRef<HTMLTextAreaElement | null>(null);
  const spinOffRef = useRef<HTMLInputElement | null>(null);

  const effectiveBaseTemplate = useMemo<MeetingTemplate>(() => {
    const withDuration: MeetingTemplate = {
      ...template,
      durationMinutes,
    };
    return weightsEqualized
      ? equalizeSectionWeights(withDuration)
      : withDuration;
  }, [template, durationMinutes, weightsEqualized]);

  const navigablePaths = useMemo(
    () => getNavigablePaths(effectiveBaseTemplate, !isShareView && !isCompleted),
    [effectiveBaseTemplate, isShareView, isCompleted],
  );

  const initialPath = useMemo(() => {
    const fromEvents = getLastActivated(events);
    if (fromEvents) return fromEvents;
    return navigablePaths[0] ?? null;
  }, [events, navigablePaths]);

  const [internalActivePath, setInternalActivePath] = useState<string | null>(
    initialPath,
  );
  const activePath =
    controlledActivePath !== undefined
      ? controlledActivePath
      : internalActivePath;

  const resolvedActivePath = useMemo(() => {
    if (activePath && navigablePaths.includes(activePath)) return activePath;
    if (activePath === DONE_ROW_PATH && !isShareView) return DONE_ROW_PATH;
    return navigablePaths[0] ?? activePath;
  }, [activePath, navigablePaths, isShareView]);

  const startedAtMs = Date.parse(startedAt);
  const effectiveNowMs = completedAt ? Date.parse(completedAt) : nowMs;
  const completedPaths = useMemo(() => getCompletedPaths(events), [events]);

  const pacing = useMemo(
    () =>
      computePacing(
        effectiveBaseTemplate,
        events,
        completedPaths,
        Number.isNaN(effectiveNowMs) ? 0 : effectiveNowMs,
        Number.isNaN(startedAtMs) ? 0 : startedAtMs,
      ),
    [effectiveBaseTemplate, events, completedPaths, effectiveNowMs, startedAtMs],
  );

  const railLayout = useMemo(
    () =>
      computeRailLayout(
        effectiveBaseTemplate,
        pacing,
        resolvedActivePath === DONE_ROW_PATH ? null : resolvedActivePath,
      ),
    [effectiveBaseTemplate, pacing, resolvedActivePath],
  );

  const { completedTodos, totalTodos } = useMemo(() => {
    let total = 0;
    let done = 0;
    for (const section of effectiveBaseTemplate.sections) {
      for (const item of checkableItems(section)) {
        total += 1;
        if (completedPaths.has(item.path)) done += 1;
      }
    }
    return { completedTodos: done, totalTodos: total };
  }, [effectiveBaseTemplate, completedPaths]);

  const activeInfo = useMemo(
    () => findSectionAndItem(effectiveBaseTemplate, resolvedActivePath),
    [effectiveBaseTemplate, resolvedActivePath],
  );

  const activeNoteBody = useMemo(() => {
    if (!resolvedActivePath || resolvedActivePath === DONE_ROW_PATH) return "";
    const match = notes.find(
      (entry) => entry.kind === "item" && entry.path === resolvedActivePath,
    );
    return match?.body ?? "";
  }, [notes, resolvedActivePath]);

  const spinOffs = useMemo(
    () => notes.filter((entry) => entry.kind === "spin-off"),
    [notes],
  );

  const selectPath = useMemo(() => {
    return (nextPath: string): void => {
      if (nextPath === resolvedActivePath) return;
      if (controlledActivePath === undefined) {
        setInternalActivePath(nextPath);
      }
      if (onActivePathChange) {
        onActivePathChange(nextPath, resolvedActivePath);
      }
    };
  }, [controlledActivePath, onActivePathChange, resolvedActivePath]);

  const handleRollCallChange = (next: RollCallData): void => {
    const result = applyRollCallWithActiveFallback(
      template,
      next,
      runId,
      resolvedActivePath ?? "",
    );
    if (result.fallbackTransition) {
      if (controlledActivePath === undefined) {
        setInternalActivePath(result.activePath);
      }
    }
    onRollCallChange?.(next, result.fallbackTransition);
  };

  useEffect(() => {
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.ctrlKey || event.metaKey || event.altKey) return;

      const target = event.target;
      if (event.key === "Escape") {
        if (
          target === notesRef.current ||
          target === spinOffRef.current ||
          (target instanceof HTMLElement &&
            isTextEntryTarget(target) &&
            target.closest(".hud-panels"))
        ) {
          event.preventDefault();
          (target as HTMLElement).blur();
        } else if (rollCallOpen) {
          event.preventDefault();
          setRollCallOpen(false);
        }
        return;
      }

      if (rollCallOpen) return;
      if (
        typeof document !== "undefined" &&
        document.querySelector('[role="dialog"]')
      ) {
        return;
      }
      if (isTextEntryTarget(target)) return;

      const key = event.key;
      if (key === "j" || key === "ArrowDown") {
        if (navigablePaths.length === 0) return;
        event.preventDefault();
        const idx = resolvedActivePath
          ? navigablePaths.indexOf(resolvedActivePath)
          : -1;
        const nextIdx = Math.min(navigablePaths.length - 1, idx + 1);
        const nextPath = navigablePaths[nextIdx];
        if (nextPath) selectPath(nextPath);
        return;
      }

      if (key === "k" || key === "ArrowUp") {
        if (navigablePaths.length === 0) return;
        event.preventDefault();
        const idx = resolvedActivePath
          ? navigablePaths.indexOf(resolvedActivePath)
          : 0;
        const prevIdx = Math.max(0, idx - 1);
        const prevPath = navigablePaths[prevIdx];
        if (prevPath) selectPath(prevPath);
        return;
      }

      if (key === "r") {
        event.preventDefault();
        setWeightsEqualized((prev) => !prev);
        return;
      }

      if (controlsReadOnly) return;

      if (key === "Enter") {
        if (
          target instanceof HTMLElement &&
          (target.closest("button:not([data-leaf-path])") ||
            target.closest("a"))
        ) {
          return;
        }
        event.preventDefault();
        notesRef.current?.focus();
        return;
      }

      if (key === "p") {
        if (
          target instanceof HTMLElement &&
          (target.closest("button:not([data-leaf-path])") ||
            target.closest("a"))
        ) {
          return;
        }
        event.preventDefault();
        spinOffRef.current?.focus();
        return;
      }

      if (key === " ") {
        if (
          target instanceof HTMLElement &&
          (target.closest("button:not([data-leaf-path])") ||
            target.closest("a"))
        ) {
          return;
        }
        event.preventDefault();
        if (resolvedActivePath === DONE_ROW_PATH) {
          onFinish?.();
          return;
        }
        if (activeInfo && isItemCheckable(activeInfo.section, activeInfo.item)) {
          const isDone = completedPaths.has(activeInfo.item.path);
          onToggleComplete?.(activeInfo.item.path, !isDone);
          if (!isDone) {
            const idx = navigablePaths.indexOf(activeInfo.item.path);
            const nextPath = idx >= 0 ? navigablePaths[idx + 1] : undefined;
            if (nextPath) selectPath(nextPath);
          }
        }
      }
    }

    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [
    activeInfo,
    completedPaths,
    controlsReadOnly,
    navigablePaths,
    onFinish,
    onToggleComplete,
    resolvedActivePath,
    rollCallOpen,
    selectPath,
  ]);

  const hasParticipants =
    (template.participants?.length ?? 0) > 0 ||
    rollCall.original.length > 0 ||
    rollCall.additional.length > 0;

  return (
    <div className="hud-root">
      <div className="hud-shell">
        <HudHeader
          title={template.title}
          headingTag={headingTag}
          startedAt={startedAt}
          durationMinutes={durationMinutes}
          nowMs={effectiveNowMs}
          completedAt={completedAt}
          isScheduled={Boolean(template.schedule)}
          pacing={pacing}
          completedTodos={completedTodos}
          totalTodos={totalTodos}
          readOnly={isShareView}
          hasParticipants={hasParticipants}
          rollCall={rollCall}
          rollCallOpen={rollCallOpen}
          onToggleRollCall={() => {
            setRollCallOpen((prev) => !prev);
          }}
          onRollCallChange={handleRollCallChange}
        />

        <div className="hud-body">
          <div className="hud-main-col">
            <HudAgenda
              runId={runId}
              template={effectiveBaseTemplate}
              pacing={pacing}
              completedPaths={completedPaths}
              activePath={resolvedActivePath}
              ratings={ratings}
              weightsEqualized={weightsEqualized}
              readOnly={isShareView}
              isCompleted={isCompleted}
              isFinishing={isFinishing}
              onSelectPath={selectPath}
              onToggleComplete={(path, nextCompleted) => {
                onToggleComplete?.(path, nextCompleted);
              }}
              onToggleEqualizeWeights={() => {
                setWeightsEqualized((prev) => !prev);
              }}
              onRatingChange={(path, participant, score) => {
                onRatingChange?.(path, participant, score);
              }}
              onFinish={onFinish}
            />

            <HudPanels
              activePath={resolvedActivePath}
              activeLabel={
                activeInfo
                  ? activeInfo.item.slug === "section"
                    ? activeInfo.section.title
                    : activeInfo.item.title
                  : null
              }
              noteBody={activeNoteBody}
              spinOffs={spinOffs}
              readOnly={isShareView}
              isCompleted={isCompleted}
              notesRef={notesRef}
              spinOffRef={spinOffRef}
              onNoteChange={(path, body) => {
                onNoteChange?.(path, body);
              }}
              onAddSpinOff={(path, body) => {
                onAddSpinOff?.(path, body);
              }}
            />
          </div>

          <ProgressRail layout={railLayout} pacing={pacing} />
        </div>

        <HudFooter
          readOnly={isShareView}
          isCompleted={isCompleted}
          syncStatus={syncStatus}
          isDeleting={isDeleting}
          onConfirmCancel={onConfirmCancel}
        />
      </div>
    </div>
  );
}
