/**
 * Pure TypeScript, zero-network interactive Meeting HUD example for `/examples/meeting`
 * and `/examples/dashboard`. Prerenders synchronously with no WebAssembly or SDK calls.
 */
import {
  buildFinishSummary,
  buildQuickMeetingYaml,
  parseMeetingYaml,
  type FinishSummary,
  type MeetingTemplate,
  type QuickMeetingBlock,
  type RollCallData,
  type RunNote,
  type TimingEvent,
} from "../lib/meeting-hud-core";

export const SAMPLE_MEETING_TITLE = "Launch review";
export const SAMPLE_MEETING_EXAMPLE_PARAM = "launch-review";
export const SAMPLE_MEETING_DURATION_MINUTES = 15;
export const MEETING_EXAMPLE_START = Date.parse("2026-12-01T10:00:00.000Z");

const MINUTE = 60_000;
const SAMPLE_RUN_ID = "sample-launch-review";

function timeAt(minute: number): string {
  return new Date(MEETING_EXAMPLE_START + minute * MINUTE).toISOString();
}

export const sampleMeetingAgenda: readonly QuickMeetingBlock[] = [
  { title: "Check-in", minutes: 5 },
  { title: "Decide next steps", minutes: 5 },
  { title: "Assign follow-up", minutes: 5 },
] as const;

export const SAMPLE_MEETING_YAML = buildQuickMeetingYaml(
  SAMPLE_MEETING_TITLE,
  sampleMeetingAgenda,
);

function buildSampleTemplate(): MeetingTemplate {
  const parsed = parseMeetingYaml(SAMPLE_MEETING_YAML);
  if (!parsed.ok) {
    throw new Error(
      `Invalid sample meeting YAML: ${parsed.errors.map((e) => e.message).join("; ")}`,
    );
  }
  return parsed.template;
}

export const SAMPLE_MEETING_TEMPLATE: MeetingTemplate = buildSampleTemplate();

export const meetingExampleSteps = [
  { minute: 0, action: "Start sample meeting" },
  { minute: 3, action: "Complete check-in" },
  { minute: 7, action: "Capture note and spin-off" },
  { minute: 13, action: "Finish meeting" },
  { minute: 15, action: "View summary" },
  { minute: 15, action: "Reset sample meeting" },
] as const;

export type MeetingExampleStep = 0 | 1 | 2 | 3 | 4 | 5;
export const LAST_MEETING_EXAMPLE_STEP: MeetingExampleStep = 5;

export function meetingExampleStep(
  value: string | null,
  fallback: MeetingExampleStep = 0,
): MeetingExampleStep {
  if (value === null || !/^[0-5]$/.test(value)) return fallback;
  return Number(value) as MeetingExampleStep;
}

export interface MeetingExampleSnapshot {
  readonly runId: string;
  readonly template: MeetingTemplate;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly nowMs: number;
  readonly completedAt?: string;
  readonly activePath: string;
  readonly events: readonly TimingEvent[];
  readonly notes: readonly RunNote[];
  readonly rollCall: RollCallData;
  readonly summary?: FinishSummary;
  readonly headline: string;
  readonly detail: string;
}

const EMPTY_ROLL_CALL: RollCallData = {
  original: [],
  present: [],
  additional: [],
};

export function meetingExampleState(
  step: MeetingExampleStep,
): MeetingExampleSnapshot {
  const startedAt = timeAt(0);
  const { minute } = meetingExampleSteps[step];
  const nowMs = MEETING_EXAMPLE_START + minute * MINUTE;

  const events: TimingEvent[] = [];
  const notes: RunNote[] = [];

  if (step >= 1) {
    events.push({
      id: "sample-ev-1",
      runId: SAMPLE_RUN_ID,
      path: "check-in/section",
      eventType: "activated",
      timestamp: timeAt(0),
    });
  }

  if (step >= 2) {
    events.push(
      {
        id: "sample-ev-2",
        runId: SAMPLE_RUN_ID,
        path: "check-in/section",
        eventType: "completed",
        timestamp: timeAt(3),
      },
      {
        id: "sample-ev-3",
        runId: SAMPLE_RUN_ID,
        path: "check-in/section",
        eventType: "deactivated",
        timestamp: timeAt(3),
      },
      {
        id: "sample-ev-4",
        runId: SAMPLE_RUN_ID,
        path: "decide-next-steps/section",
        eventType: "activated",
        timestamp: timeAt(3),
      },
    );
  }

  if (step >= 3) {
    notes.push(
      {
        id: "sample-note-decisions",
        runId: SAMPLE_RUN_ID,
        path: "decide-next-steps/section",
        kind: "item",
        body: "Keep the launch date and trim secondary polish.",
        revision: 1,
        createdAt: timeAt(7),
        updatedAt: timeAt(7),
      },
      {
        id: "sample-spinoff-1",
        runId: SAMPLE_RUN_ID,
        path: "decide-next-steps/section",
        kind: "spin-off",
        body: "Finish editing the remaining pages",
        revision: 1,
        createdAt: timeAt(7),
        updatedAt: timeAt(7),
      },
    );
    events.push(
      {
        id: "sample-ev-5",
        runId: SAMPLE_RUN_ID,
        path: "decide-next-steps/section",
        eventType: "deactivated",
        timestamp: timeAt(10),
      },
      {
        id: "sample-ev-6",
        runId: SAMPLE_RUN_ID,
        path: "assign-follow-up/section",
        eventType: "activated",
        timestamp: timeAt(10),
      },
    );
  }

  if (step >= 4) {
    events.push({
      id: "sample-ev-7",
      runId: SAMPLE_RUN_ID,
      path: "assign-follow-up/section",
      eventType: "completed",
      timestamp: timeAt(15),
    });
    const completedAt = timeAt(15);
    const summary = buildFinishSummary(
      SAMPLE_MEETING_TEMPLATE,
      events,
      MEETING_EXAMPLE_START,
      MEETING_EXAMPLE_START + 15 * MINUTE,
    );
    return {
      runId: SAMPLE_RUN_ID,
      template: SAMPLE_MEETING_TEMPLATE,
      startedAt,
      durationMinutes: SAMPLE_MEETING_DURATION_MINUTES,
      nowMs,
      completedAt,
      activePath: "assign-follow-up/section",
      events,
      notes,
      rollCall: EMPTY_ROLL_CALL,
      summary,
      headline: "Finished 15:00 of 15:00",
      detail: "1 note and 1 spin-off captured.",
    };
  }

  if (step === 0) {
    return {
      runId: SAMPLE_RUN_ID,
      template: SAMPLE_MEETING_TEMPLATE,
      startedAt,
      durationMinutes: SAMPLE_MEETING_DURATION_MINUTES,
      nowMs,
      activePath: "check-in/section",
      events,
      notes,
      rollCall: EMPTY_ROLL_CALL,
      headline: "Ready · 15 min agenda",
      detail: "3 timed sections queued.",
    };
  }

  if (step === 1) {
    return {
      runId: SAMPLE_RUN_ID,
      template: SAMPLE_MEETING_TEMPLATE,
      startedAt,
      durationMinutes: SAMPLE_MEETING_DURATION_MINUTES,
      nowMs,
      activePath: "check-in/section",
      events,
      notes,
      rollCall: EMPTY_ROLL_CALL,
      headline: "Running · Check-in",
      detail: "3:00 elapsed of 15:00.",
    };
  }

  if (step === 2) {
    return {
      runId: SAMPLE_RUN_ID,
      template: SAMPLE_MEETING_TEMPLATE,
      startedAt,
      durationMinutes: SAMPLE_MEETING_DURATION_MINUTES,
      nowMs,
      activePath: "decide-next-steps/section",
      events,
      notes,
      rollCall: EMPTY_ROLL_CALL,
      headline: "Running · Decide next steps",
      detail: "Check-in completed 2:00 early.",
    };
  }

  return {
    runId: SAMPLE_RUN_ID,
    template: SAMPLE_MEETING_TEMPLATE,
    startedAt,
    durationMinutes: SAMPLE_MEETING_DURATION_MINUTES,
    nowMs,
    activePath: "assign-follow-up/section",
    events,
    notes,
    rollCall: EMPTY_ROLL_CALL,
    headline: "Running · Assign follow-up",
    detail: "1 note and 1 spin-off captured.",
  };
}
