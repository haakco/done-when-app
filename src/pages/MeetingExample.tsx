import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { HudView } from "../components/hud/HudView";
import {
  LAST_MEETING_EXAMPLE_STEP,
  SAMPLE_MEETING_EXAMPLE_PARAM,
  meetingExampleState,
  meetingExampleStep,
  meetingExampleSteps,
} from "../data/meeting-example";
import { fmtMs } from "../lib/meeting-hud-core";
import "../styles/hud.css";
import "../styles/meeting-paper.css";

function formatSeconds(seconds: number | undefined): string {
  if (seconds === undefined || !Number.isFinite(seconds)) return "0:00";
  return fmtMs(Math.max(0, seconds) * 1000);
}

export default function MeetingExample() {
  const [params, setParams] = useSearchParams();
  const [readOnly, setReadOnly] = useState(false);
  const step = meetingExampleStep(params.get("meetingStep"));
  const state = meetingExampleState(step);
  const { action } = meetingExampleSteps[step];
  const showingSummary = step === LAST_MEETING_EXAMPLE_STEP;

  function advance(): void {
    setParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.set("meetingStep", String(showingSummary ? 0 : step + 1));
        return next;
      },
      { replace: true },
    );
  }

  return (
    <article className="meeting-paper" aria-labelledby="sample-meeting-title">
      <header className="meeting-paper__header">
        <div>
          <p className="small muted">Sample meeting · Meeting HUD</p>
          <h1 id="sample-meeting-title">{state.template.title}</h1>
          <p className="meeting-paper__subtitle">
            Step through a timed 15-minute launch review. Nothing is saved or sent over the network.
          </p>
        </div>
      </header>

      {readOnly ? (
        <p className="notice">
          Read-only view. Share viewers follow the Meeting HUD pacing, notes and spin-offs without editing.
        </p>
      ) : null}

      <div className="button-row">
        {!readOnly ? (
          <button
            type="button"
            className="button button--primary"
            onClick={advance}
          >
            {action}
          </button>
        ) : null}
        <button
          type="button"
          className="button"
          aria-pressed={readOnly}
          onClick={() => {
            setReadOnly((current) => !current);
          }}
        >
          Show read-only view
        </button>
      </div>

      {showingSummary && state.summary ? (
        <section
          className="meeting-card meeting-card--summary"
          aria-labelledby="sample-summary-heading"
        >
          <h2 id="sample-summary-heading">Meeting summary</h2>
          <dl className="meeting-summary-metrics">
            <div>
              <dt>Planned</dt>
              <dd>{state.durationMinutes}:00</dd>
            </div>
            <div>
              <dt>Actual</dt>
              <dd>{formatSeconds(state.summary.actualDurationSeconds)}</dd>
            </div>
            <div>
              <dt>Sections</dt>
              <dd>{state.template.sections.length}</dd>
            </div>
            <div>
              <dt>Spin-offs</dt>
              <dd>{state.notes.filter((n) => n.kind === "spin-off").length}</dd>
            </div>
          </dl>

          <table className="meeting-table">
            <thead>
              <tr>
                <th scope="col">Section</th>
                <th scope="col" className="meeting-table__num">
                  Time
                </th>
              </tr>
            </thead>
            <tbody>
              {state.template.sections.map((section) => (
                <tr key={section.slug}>
                  <td>{section.title}</td>
                  <td className="meeting-table__num">
                    {formatSeconds(state.summary?.sectionElapsedSeconds[section.slug])}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>

          <div>
            <h3>Captured note</h3>
            <p className="meeting-markdown">
              {state.notes.find((n) => n.kind === "item")?.body ?? "—"}
            </p>
          </div>

          <div>
            <h3>Follow-up spin-off</h3>
            <p>
              <Link
                to={{
                  pathname: "/examples/plan",
                  search: params.toString(),
                  hash: "#example-part-pages",
                }}
              >
                Finish editing the remaining pages
              </Link>
            </p>
          </div>
        </section>
      ) : (
        <div className="meeting-example-hud">
          <HudView
            runId={state.runId}
            template={state.template}
            headingTag="h2"
            startedAt={state.startedAt}
            durationMinutes={state.durationMinutes}
            nowMs={state.nowMs}
            completedAt={state.completedAt}
            events={state.events}
            notes={state.notes}
            rollCall={state.rollCall}
            ratings={{}}
            readOnly={readOnly || Boolean(state.completedAt)}
            isShareView={readOnly}
            activePath={state.activePath}
            syncStatus={{
              kind: readOnly ? "polling" : "live",
              label: readOnly ? "Read-only sample" : "Live (sample)",
            }}
          />
        </div>
      )}

      <div className="button-row">
        <Link
          className="button button--primary"
          to={`/new/meeting?example=${SAMPLE_MEETING_EXAMPLE_PARAM}`}
        >
          Use this agenda
        </Link>
        <Link to="/new/meeting">Start a blank meeting</Link>
        <Link
          to={{
            pathname: "/examples/dashboard",
            search: params.toString(),
          }}
        >
          See the sample dashboard
        </Link>
      </div>
    </article>
  );
}
