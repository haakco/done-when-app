import {
  formatDuration,
  type PacingState,
  type RailLayout,
} from "../../lib/meeting-hud-core";

export interface ProgressRailProps {
  readonly layout: RailLayout;
  readonly pacing: PacingState;
}

function pct(value: number): string {
  return `${(value * 100).toFixed(3)}%`;
}

export function ProgressRail({ layout, pacing }: ProgressRailProps) {
  const isOvertime = pacing.totalMs > 0 && pacing.elapsedMs > pacing.totalMs;
  const overtimeRatio = isOvertime
    ? Math.min(0.5, (pacing.elapsedMs - pacing.totalMs) / pacing.totalMs)
    : 0;
  const scale = 1 - overtimeRatio;
  const lastSectionBottom =
    layout.sections[layout.sections.length - 1]?.bottom ?? 1;
  const normMax = lastSectionBottom > 1 ? lastSectionBottom : 1;
  const contentScale = scale / normMax;

  const nowPos = isOvertime
    ? 1
    : Math.max(0, Math.min(1, layout.nowLine)) * contentScale;
  const overfillClass =
    pacing.bankedMs > 0
      ? "hud-rail-overfill hud-rail-overfill--amber"
      : "hud-rail-overfill hud-rail-overfill--danger";

  const summary = `Meeting pacing: ${formatDuration(pacing.elapsedMs)} elapsed of ${formatDuration(pacing.totalMs)}`;

  return (
    <div
      className={`hud-rail${isOvertime ? " hud-rail--overtime" : ""}`}
      role="img"
      aria-label={summary}
    >
      {layout.sections.map((section) => {
        const classes = ["hud-rail-section"];
        if (section.isActive) classes.push("hud-rail-section--active");
        if (section.isComplete) {
          classes.push(
            section.completedWithinPace === false
              ? "hud-rail-section--over-pace"
              : "hud-rail-section--complete",
          );
        } else if (section.isOverdue) {
          classes.push("hud-rail-section--overdue");
        } else if (section.isPastIncomplete) {
          classes.push("hud-rail-section--past-incomplete");
        }
        return (
          <div
            key={section.slug}
            aria-hidden="true"
            data-rail-section={section.slug}
            className={classes.join(" ")}
            style={{
              top: pct(section.top * contentScale),
              height: pct(Math.max(0, section.span * contentScale)),
            }}
          />
        );
      })}

      {layout.blocks.map((block) => {
        const leafClasses = ["hud-rail-leaf"];
        if (block.isActive) leafClasses.push("hud-rail-leaf--active");
        const fillClasses = ["hud-rail-fill"];
        if (block.isActive) fillClasses.push("hud-rail-fill--active");
        const hasFill = block.fill.span > 0;
        const hasOverFill = block.overFill.span > 0;
        return (
          <div
            key={block.path}
            aria-hidden="true"
            data-rail-leaf={block.path}
            className={leafClasses.join(" ")}
            style={{
              top: pct(block.top * contentScale),
              height: pct(Math.max(0, block.span * contentScale)),
            }}
          >
            {hasFill && block.span > 0 ? (
              <div
                data-rail-fill={block.path}
                className={fillClasses.join(" ")}
                style={{
                  top: pct((block.fill.top - block.top) / block.span),
                  height: pct(Math.max(0, block.fill.span / block.span)),
                }}
              />
            ) : null}
            {hasOverFill && block.span > 0 ? (
              <div
                data-rail-overfill={block.path}
                className={overfillClass}
                style={{
                  top: pct((block.overFill.top - block.top) / block.span),
                  height: pct(Math.max(0, block.overFill.span / block.span)),
                }}
              />
            ) : null}
          </div>
        );
      })}

      {isOvertime ? (
        <div
          aria-hidden="true"
          data-rail-overtime="true"
          className="hud-rail-overtime"
          style={{ height: pct(overtimeRatio) }}
        />
      ) : null}

      <div
        aria-hidden="true"
        data-rail-now="true"
        className={`hud-rail-now${isOvertime ? " hud-rail-now--overtime" : ""}`}
        style={{ top: pct(nowPos) }}
      />
    </div>
  );
}
