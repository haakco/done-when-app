// @vitest-environment node
import { describe, expect, it } from "vitest";
import { workbookCsv } from "./exports";
import { meetingWorkbook } from "./meeting-export";
import { parseMeetingYaml, renderMarkdown, type ExportInput, type RunNote } from "./meeting-hud-core";
import { parseCsvTable } from "./table";

const STARTED_AT = "2026-12-26T09:00:00.000Z";
const FINISHED_AT = "2026-12-26T09:10:00.000Z";

function note(id: string, path: string | null, kind: RunNote["kind"], body: string): RunNote {
  return { id, runId: "r1", path, kind, body, revision: 1, createdAt: STARTED_AT, updatedAt: STARTED_AT };
}

function exportInput(): ExportInput {
  const parsed = parseMeetingYaml(`title: Weekly
durationMinutes: 10
participants: [Alex]
sections:
  - title: Plan
    slug: plan
    weight: 1
    todos:
      - title: First
        slug: first
      - kind: rating
        title: Mood
        slug: mood
`);
  if (!parsed.ok) throw new Error("Expected valid YAML");
  return {
    run: { id: "r1", templateId: "t1", templateHash: "h", startedAt: STARTED_AT, durationMinutes: 10, completedAt: FINISHED_AT },
    template: parsed.template,
    events: [],
    notes: [
      note("n1", "plan/section", "item", "section words"),
      note("n2", "plan/first", "item", "=1+1 item words"),
      note("n3", "updates/gone", "item", "words on a removed item"),
      note("n4", null, "meeting", "whole meeting words"),
      note("n5", "plan/first", "spin-off", "@spin words"),
    ],
    ratings: { "plan/mood": { Alex: 7, Gina: 4 } },
    finishedAt: FINISHED_AT,
  };
}

const EVERY_ENTRY = ["section words", "=1+1 item words", "words on a removed item", "whole meeting words", "@spin words", "Alex: 7/10", "Gina: 4/10"];

describe("meeting exports", () => {
  it("holds every note, rating and spin-off in the CSV, guarded against formulas", () => {
    const csv = workbookCsv(meetingWorkbook(exportInput(), {}, "Finished on time"));
    for (const words of EVERY_ENTRY) expect(csv).toContain(words);
    const cells = parseCsvTable(csv).rows.flatMap((row) => row.cells);
    expect(cells).toContain("'=1+1 item words");
    expect(cells).toContain("'@spin words");
    expect(cells.filter((cell) => cell === "section words")).toHaveLength(1);
  });

  it("holds the same words in the Markdown summary", () => {
    const markdown = renderMarkdown(exportInput());
    for (const words of EVERY_ENTRY) expect(markdown).toContain(words);
  });
});
