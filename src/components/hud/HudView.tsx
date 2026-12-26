import {
  type CSSProperties,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { ActionConfirmDialog } from "../desktop/ActionConfirmDialog";
import { OverlaySettingsPanel } from "../desktop/OverlaySettingsPanel";
import {
  createDesktopBridge,
  exactPatternForSpec,
  formatActionSpec,
  isTauriDesktop,
  machineActionToSpec,
  parseActionPatternInput,
  type ActionSpec,
  type DesktopBridge,
  type OverlaySettings,
  type PlatformCapabilities,
} from "../desktop/desktop-bridge";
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
  createClientId,
  equalizeSectionWeights,
  findSectionAndItem,
  getFirstCheckablePath,
  getNavigablePaths,
  isItemCheckable,
  isTextEntryTarget,
  type SyncStatusState,
} from "./hud-helpers";
import type { ParkedOp } from "../../data/meeting-hud-api";

const LOW_OPACITY_THRESHOLD = 75;
const TRANSPARENT_HTML_CLASS = "desktop-hud-transparent";

interface PendingActionConfirm {
  readonly label: string;
  readonly spec: ActionSpec;
  readonly displayCommand: string;
}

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
  readonly finishPending?: boolean;
  readonly isFinishing?: boolean;
  readonly isDeleting?: boolean;
  readonly syncStatus: SyncStatusState;
  readonly storageWarning?: string | null | undefined;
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
  readonly parkedOps?: readonly ParkedOp[] | undefined;
  readonly onRetryParked?: ((opId: string) => void) | undefined;
  readonly onDismissParked?: ((opId: string) => void) | undefined;
  readonly shareUrl?: string | null | undefined;
  readonly shareBusy?: boolean | undefined;
  readonly shareError?: string | null | undefined;
  readonly onShare?: (() => void) | undefined;
  readonly onRotateShareLink?: (() => void) | undefined;
  readonly desktopBridge?: DesktopBridge | null | undefined;
  readonly onDesktopSyncNow?: (() => void) | undefined;
  readonly desktopSyncBusy?: boolean | undefined;
  readonly desktopSyncStatus?: string | null | undefined;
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
  finishPending = false,
  isFinishing = false,
  isDeleting = false,
  syncStatus,
  storageWarning,
  activePath: controlledActivePath,
  onActivePathChange,
  onToggleComplete,
  onNoteChange,
  onAddSpinOff,
  onRollCallChange,
  onRatingChange,
  onFinish,
  onConfirmCancel,
  parkedOps,
  onRetryParked,
  onDismissParked,
  shareUrl,
  shareBusy,
  shareError,
  onShare,
  onRotateShareLink,
  desktopBridge: providedDesktopBridge,
  onDesktopSyncNow,
  desktopSyncBusy = false,
  desktopSyncStatus,
}: HudViewProps) {
  const isCompleted = Boolean(completedAt);
  const controlsReadOnly = readOnly || isShareView || isCompleted || finishPending;

  const desktopBridge = useMemo<DesktopBridge | null>(() => {
    if (providedDesktopBridge !== undefined) return providedDesktopBridge;
    return isTauriDesktop() ? createDesktopBridge() : null;
  }, [providedDesktopBridge]);

  const [weightsEqualized, setWeightsEqualized] = useState(false);
  const [rollCallOpen, setRollCallOpen] = useState(false);
  const [overlayOpen, setOverlayOpen] = useState(false);
  const [confirmingFinish, setConfirmingFinish] = useState(false);
  const [overlaySettings, setOverlaySettings] =
    useState<OverlaySettings | null>(null);
  const [platformCaps, setPlatformCaps] =
    useState<PlatformCapabilities | null>(null);
  const [desktopError, setDesktopError] = useState<string | null>(null);
  const [actionConfirm, setActionConfirm] =
    useState<PendingActionConfirm | null>(null);
  const [actionStatus, setActionStatus] = useState<string | null>(null);

  const notesRef = useRef<HTMLTextAreaElement | null>(null);
  const spinOffRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (!desktopBridge) return undefined;
    document.documentElement.classList.add(TRANSPARENT_HTML_CLASS);
    document.body.classList.add(TRANSPARENT_HTML_CLASS);
    let active = true;
    void Promise.all([
      desktopBridge.getPlatformCapabilities(),
      desktopBridge.getOverlaySettings(),
    ])
      .then(([caps, settings]) => {
        if (!active) return;
        setPlatformCaps(caps);
        setOverlaySettings(settings);
        setDesktopError(null);
      })
      .catch((err: unknown) => {
        if (!active) return;
        setDesktopError(
          err instanceof Error
            ? err.message
            : "Could not load desktop overlay settings.",
        );
      });
    return () => {
      active = false;
      document.documentElement.classList.remove(TRANSPARENT_HTML_CLASS);
      document.body.classList.remove(TRANSPARENT_HTML_CLASS);
    };
  }, [desktopBridge]);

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
    return getFirstCheckablePath(effectiveBaseTemplate) ?? navigablePaths[0] ?? null;
  }, [events, effectiveBaseTemplate, navigablePaths]);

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
    return getFirstCheckablePath(effectiveBaseTemplate) ?? navigablePaths[0] ?? activePath;
  }, [activePath, effectiveBaseTemplate, navigablePaths, isShareView]);

  const effectiveConfirmingFinish =
    confirmingFinish && !isCompleted && !finishPending;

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
      if (nextPath !== DONE_ROW_PATH) {
        setConfirmingFinish(false);
      }
      if (controlledActivePath === undefined) {
        setInternalActivePath(nextPath);
      }
      if (onActivePathChange) {
        onActivePathChange(nextPath, resolvedActivePath);
      }
    };
  }, [controlledActivePath, onActivePathChange, resolvedActivePath]);

  const handleDoneAndNext = useMemo(() => {
    return (): void => {
      if (controlsReadOnly || !activeInfo) return;
      if (!isItemCheckable(activeInfo.section, activeInfo.item)) return;
      const isDone = completedPaths.has(activeInfo.item.path);
      if (!isDone) {
        onToggleComplete?.(activeInfo.item.path, true);
      }
      const idx = navigablePaths.indexOf(activeInfo.item.path);
      const nextPath = idx >= 0 ? navigablePaths[idx + 1] : undefined;
      if (nextPath) selectPath(nextPath);
    };
  }, [activeInfo, completedPaths, controlsReadOnly, navigablePaths, onToggleComplete, selectPath]);

  const handleRequestFinish = useMemo(() => {
    return (): void => {
      if (controlsReadOnly) return;
      selectPath(DONE_ROW_PATH);
      setConfirmingFinish(true);
    };
  }, [controlsReadOnly, selectPath]);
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
      if (event.repeat) return;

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
        } else if (effectiveConfirmingFinish) {
          event.preventDefault();
          setConfirmingFinish(false);
        } else if (rollCallOpen) {
          event.preventDefault();
          setRollCallOpen(false);
        } else if (overlayOpen) {
          event.preventDefault();
          setOverlayOpen(false);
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
      if (key === "o" && desktopBridge) {
        event.preventDefault();
        setOverlayOpen((prev) => !prev);
        return;
      }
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
        if (resolvedActivePath === DONE_ROW_PATH) {
          if (effectiveConfirmingFinish) {
            setConfirmingFinish(false);
            onFinish?.();
          } else {
            setConfirmingFinish(true);
          }
          return;
        }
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
          if (effectiveConfirmingFinish) {
            setConfirmingFinish(false);
            onFinish?.();
          } else {
            setConfirmingFinish(true);
          }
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
    desktopBridge,
    effectiveConfirmingFinish,
    navigablePaths,
    onFinish,
    onToggleComplete,
    overlayOpen,
    resolvedActivePath,
    rollCallOpen,
    selectPath,
  ]);

  function handleOverlayChange(next: OverlaySettings): void {
    if (!desktopBridge) return;
    const prev = overlaySettings;
    setOverlaySettings(next);
    setDesktopError(null);
    void desktopBridge.saveOverlaySettings(next).catch((err: unknown) => {
      setDesktopError(
        err instanceof Error ? err.message : "Could not save overlay settings.",
      );
    });
    if (prev && prev.alwaysOnTop !== next.alwaysOnTop) {
      void desktopBridge.setAlwaysOnTop(next.alwaysOnTop).catch((err: unknown) => {
        setDesktopError(
          err instanceof Error ? err.message : "Could not update always-on-top.",
        );
      });
    }
    if (prev && prev.clickThrough !== next.clickThrough) {
      void desktopBridge.setClickThrough(next.clickThrough).catch((err: unknown) => {
        setDesktopError(
          err instanceof Error ? err.message : "Could not update click-through.",
        );
      });
    }
  }

  function handleOverlayReset(): void {
    if (!desktopBridge) return;
    setDesktopError(null);
    void desktopBridge
      .resetOverlaySettings()
      .then((reset) => {
        setOverlaySettings(reset);
      })
      .catch((err: unknown) => {
        setDesktopError(
          err instanceof Error
            ? err.message
            : "Could not reset overlay settings.",
        );
      });
  }

  function handleSnapRightQuarter(): void {
    if (!desktopBridge) return;
    setDesktopError(null);
    void desktopBridge.snapRightQuarter().catch((err: unknown) => {
      setDesktopError(
        err instanceof Error ? err.message : "Could not snap window.",
      );
    });
  }

  function executeDesktopAction(
    label: string,
    spec: ActionSpec,
    allowOnce: boolean,
  ): void {
    if (!desktopBridge) return;
    setActionStatus(`Running ${label}…`);
    void desktopBridge
      .runAction(spec, allowOnce)
      .then((result) => {
        setActionStatus(
          result.success
            ? `${label} finished.`
            : `${label} exited with code ${result.exitCode ?? "unknown"}.`,
        );
      })
      .catch((err: unknown) => {
        setActionStatus(
          err instanceof Error ? err.message : `Could not run ${label}.`,
        );
      });
  }

  function handleTriggerAction(label: string, spec: ActionSpec): void {
    if (!desktopBridge || controlsReadOnly) return;
    const displayCommand = formatActionSpec(spec);
    setActionStatus(null);
    void desktopBridge
      .evaluateAction(spec)
      .then((decision) => {
        if (decision === "blocked") {
          setActionStatus(`${label} is blocked by a device rule.`);
          return;
        }
        if (decision === "willAsk") {
          setActionConfirm({ label, spec, displayCommand });
          return;
        }
        executeDesktopAction(label, spec, false);
      })
      .catch((err: unknown) => {
        setActionStatus(
          err instanceof Error ? err.message : `Could not check ${label}.`,
        );
      });
  }

  function handleConfirmAlwaysAllowThis(): void {
    if (!desktopBridge || !actionConfirm) return;
    const { label, spec } = actionConfirm;
    setActionConfirm(null);
    void desktopBridge
      .saveActionRule({
        id: createClientId(),
        effect: "allow",
        pattern: exactPatternForSpec(spec),
      })
      .then(() => {
        executeDesktopAction(label, spec, false);
      })
      .catch((err: unknown) => {
        setActionStatus(
          err instanceof Error ? err.message : "Could not save allow rule.",
        );
      });
  }

  function handleConfirmAlwaysAllowMatching(patternText: string): void {
    if (!desktopBridge || !actionConfirm) return;
    const pattern = parseActionPatternInput(patternText);
    if (!pattern) {
      setActionStatus("Enter a valid wildcard pattern.");
      return;
    }
    const { label, spec } = actionConfirm;
    setActionConfirm(null);
    void desktopBridge
      .saveActionRule({
        id: createClientId(),
        effect: "allow",
        pattern,
      })
      .then(() => {
        executeDesktopAction(label, spec, false);
      })
      .catch((err: unknown) => {
        setActionStatus(
          err instanceof Error ? err.message : "Could not save allow rule.",
        );
      });
  }

  const desktopActions = useMemo(() => {
    if (!desktopBridge || controlsReadOnly) return [];
    const list: { slug: string; label: string; spec: ActionSpec }[] = [];
    for (const section of effectiveBaseTemplate.sections) {
      if (!section.machineAction) continue;
      list.push({
        slug: section.slug,
        label: section.title,
        spec: machineActionToSpec(section.machineAction),
      });
    }
    return list;
  }, [controlsReadOnly, desktopBridge, effectiveBaseTemplate.sections]);

  const isLowOpacity =
    desktopBridge !== null &&
    overlaySettings !== null &&
    overlaySettings.opacity < LOW_OPACITY_THRESHOLD;

  const rootClassName = [
    "hud-root",
    desktopBridge ? "hud-root--desktop" : "",
    isLowOpacity ? "hud-root--translucent" : "",
  ]
    .filter(Boolean)
    .join(" ");

  const rootStyle: CSSProperties | undefined =
    desktopBridge && overlaySettings
      ? ({
          "--hud-bg-color": overlaySettings.backgroundColor,
          "--hud-bg-opacity": String(overlaySettings.opacity),
        } as CSSProperties)
      : undefined;

  const hasParticipants =
    (template.participants?.length ?? 0) > 0 ||
    rollCall.original.length > 0 ||
    rollCall.additional.length > 0;

  return (
    <div className={rootClassName} style={rootStyle}>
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
          showOverlayToggle={desktopBridge !== null}
          overlayOpen={overlayOpen}
          onToggleOverlay={
            desktopBridge
              ? () => {
                  setOverlayOpen((prev) => !prev);
                }
              : undefined
          }
          shareUrl={shareUrl}
          shareBusy={shareBusy}
          shareError={shareError}
          onShare={onShare}
          onRotateShareLink={onRotateShareLink}
        />

        {desktopBridge && overlayOpen ? (
          <div className="hud-overlay-drawer">
            {desktopError ? (
              <p className="desktop-reason" role="alert">
                {desktopError}
              </p>
            ) : null}
            {overlaySettings && platformCaps ? (
              <OverlaySettingsPanel
                settings={overlaySettings}
                capabilities={platformCaps}
                onChange={handleOverlayChange}
                onReset={handleOverlayReset}
                onSnapRightQuarter={handleSnapRightQuarter}
              />
            ) : !desktopError ? (
              <p className="desktop-muted" role="status">
                Loading overlay settings…
              </p>
            ) : null}
          </div>
        ) : null}

        {desktopActions.length > 0 || (desktopBridge && onDesktopSyncNow) ? (
          <div className="hud-action-bar" role="region" aria-label="Meeting actions">
            {desktopBridge && onDesktopSyncNow ? (
              <button
                type="button"
                className="desktop-btn"
                disabled={desktopSyncBusy}
                onClick={onDesktopSyncNow}
              >
                {desktopSyncBusy ? "Syncing…" : "Sync now"}
              </button>
            ) : null}
            {desktopActions.map((entry) => (
              <button
                key={entry.slug}
                type="button"
                className="desktop-btn"
                onClick={() => {
                  handleTriggerAction(entry.label, entry.spec);
                }}
              >
                Run {entry.label}
              </button>
            ))}
            {desktopSyncStatus ? (
              <span className="desktop-muted" role="status">
                {desktopSyncStatus}
              </span>
            ) : null}
            {actionStatus ? (
              <span className="desktop-muted" role="status">
                {actionStatus}
              </span>
            ) : null}
          </div>
        ) : actionStatus ? (
          <div className="hud-action-bar">
            <span className="desktop-muted" role="status">
              {actionStatus}
            </span>
          </div>
        ) : null}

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
              finishPending={finishPending}
              isFinishing={isFinishing}
              confirmingFinish={effectiveConfirmingFinish}
              onSelectPath={selectPath}
              onToggleComplete={(path, nextCompleted) => {
                onToggleComplete?.(path, nextCompleted);
              }}
              onDoneAndNext={handleDoneAndNext}
              onToggleEqualizeWeights={() => {
                setWeightsEqualized((prev) => !prev);
              }}
              onRatingChange={(path, participant, score) => {
                onRatingChange?.(path, participant, score);
              }}
              onRequestFinish={handleRequestFinish}
              onFinish={onFinish}
              onConfirmFinish={() => {
                setConfirmingFinish(false);
                onFinish?.();
              }}
              onCancelConfirmFinish={() => {
                setConfirmingFinish(false);
              }}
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
              isCompleted={isCompleted || finishPending}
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
          isCompleted={isCompleted || finishPending}
          syncStatus={syncStatus}
          isDeleting={isDeleting}
          parkedOps={parkedOps}
          storageWarning={storageWarning}
          onRetryParked={onRetryParked}
          onDismissParked={onDismissParked}
          onConfirmCancel={onConfirmCancel}
        />
      </div>

      {actionConfirm ? (
        <ActionConfirmDialog
          open={true}
          label={actionConfirm.label}
          spec={actionConfirm.spec}
          displayCommand={actionConfirm.displayCommand}
          onRunOnce={() => {
            const { label, spec } = actionConfirm;
            setActionConfirm(null);
            executeDesktopAction(label, spec, true);
          }}
          onAlwaysAllowThis={handleConfirmAlwaysAllowThis}
          onAlwaysAllowMatching={handleConfirmAlwaysAllowMatching}
          onDeny={() => {
            setActionConfirm(null);
          }}
        />
      ) : null}
    </div>
  );
}
