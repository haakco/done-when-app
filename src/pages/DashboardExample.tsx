import { Link, useSearchParams } from "react-router";
import { meetingExampleState, meetingExampleStep } from "../data/meeting-example";
import plan from "../data/plan-example.json";
import { formatDate } from "../lib/dates";
import { DashboardTile } from "./DashboardView";
import { modelExampleBaseline, modelExampleName } from "./ModelExample";
import { projectExampleBaseline, projectExampleName } from "./ProjectExample";

export default function DashboardExample() {
  const [params] = useSearchParams();
  const step = meetingExampleStep(params.get("meetingStep"), 5);
  const meeting = meetingExampleState(step);
  const forecast = params.get("estimate") === "long" ? plan.preview : plan.baseline;
  const search = params.toString();
  return (
    <article className="item" aria-labelledby="sample-dashboard-title">
      <p className="small muted">Sample dashboard · Fictional workspace</p>
      <h1 id="sample-dashboard-title">Website launch dashboard</h1>
      <p>See the launch forecast, review, site checks and materials budget together.</p>
      {!search ? <p className="small muted">Showing the baseline plan and finished launch review.</p> : null}
      <ul className="card-grid dashboard-grid" aria-label="Sample dashboard items">
        <DashboardTile name="Launch the new site" kind="Plan">
          <p className="entry__headline">Likely done {formatDate(forecast.median)}</p>
          <p className="small">{Math.round(forecast.deadlineProbability * 100)}% chance by {formatDate(plan.inputs.deadline)}</p>
          <Link to={{ pathname: "/examples/plan", search }}>Try the launch plan</Link>
        </DashboardTile>
        <DashboardTile name={meeting.template.title} kind="Meeting">
          <p className="entry__headline">{meeting.headline}</p>
          {meeting.detail ? <p className="small">{meeting.detail}</p> : null}
          <Link to={{ pathname: "/examples/meeting", search }}>Try the sample meeting</Link>
        </DashboardTile>
        <DashboardTile name={projectExampleName} kind="Project estimate">
          <p className="entry__headline">Likely {projectExampleBaseline}</p>
          <Link to="/examples/project">Try the project estimate</Link>
        </DashboardTile>
        <DashboardTile name={modelExampleName} kind="Model">
          <p className="entry__headline">{modelExampleBaseline}</p>
          <Link to="/examples/model">Try the cost model</Link>
        </DashboardTile>
      </ul>
      <Link className="button button--primary" to="/new/dashboard">Make your own dashboard</Link>
    </article>
  );
}
