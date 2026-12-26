// What a meeting's download holds: every item, note, rating and spin-off on the first sheet, so the
// CSV (which is that sheet) carries the same words as the Excel file and the Markdown summary.

import type { SheetCell, Workbook } from "./exports";
import { getCompletedPaths, notesOutsideAgenda, ratingText, type ExportInput } from "./meeting-hud-core";

export function meetingWorkbook(
  input: ExportInput,
  elapsedByPath: Readonly<Record<string, number>>,
  outcome: string,
): Workbook {
  const { run, template, notes, ratings, finishedAt } = input;
  const completed = getCompletedPaths(input.events);
  const titles = new Map<string, readonly [section: string, item: string]>();
  const rows: SheetCell[][] = [];

  for (const section of template.sections) {
    const sectionPath = `${section.slug}/section`;
    const sectionNotes = notes
      .filter((note) => note.kind === "item" && (note.path === section.slug || note.path === sectionPath))
      .map((note) => note.body.trim())
      .filter(Boolean)
      .join("\n");
    titles.set(section.slug, [section.title, section.title]);
    titles.set(sectionPath, [section.title, section.title]);
    const items = section.items.filter((item) => item.slug !== "section");
    if (items.length === 0 || sectionNotes || (elapsedByPath[sectionPath] ?? 0) > 0) {
      rows.push([
        section.title,
        section.title,
        "section",
        completed.has(sectionPath),
        Math.round((elapsedByPath[sectionPath] ?? 0) / 1000),
        "",
        sectionNotes,
      ]);
    }
    for (const item of items) {
      titles.set(item.path, [section.title, item.title]);
      const itemNotes = notes
        .filter((note) => note.kind === "item" && note.path === item.path)
        .map((note) => note.body.trim())
        .filter(Boolean)
        .join("\n");
      rows.push([
        section.title,
        item.title,
        item.kind,
        completed.has(item.path),
        Math.round((elapsedByPath[item.path] ?? 0) / 1000),
        ratingText(ratings[item.path]),
        itemNotes,
      ]);
    }
  }

  for (const note of [...notesOutsideAgenda(template, notes), ...notes.filter((entry) => entry.kind === "spin-off")]) {
    const [section, item] = titles.get(note.path ?? "") ?? ["", note.path ?? ""];
    rows.push([section, item, note.kind === "spin-off" ? "spin-off" : "note", null, null, "", note.body.trim()]);
  }

  return {
    sheets: [
      {
        name: "Agenda",
        columns: [
          { header: "Section", kind: "text", width: 24 },
          { header: "Item", kind: "text", width: 32 },
          { header: "Kind", kind: "text", width: 10 },
          { header: "Completed", kind: "auto", width: 12 },
          { header: "Elapsed seconds", kind: "number", width: 16 },
          { header: "Ratings", kind: "text", width: 28 },
          { header: "Notes", kind: "text", width: 40 },
        ],
        rows,
      },
      {
        name: "Summary",
        columns: [
          { header: "Field", kind: "text", width: 24 },
          { header: "Value", kind: "auto", width: 48 },
        ],
        rows: [
          ["Title", template.title],
          ["Outcome", outcome],
          ["Started at", new Date(run.startedAt)],
          ["Finished at", new Date(finishedAt)],
          ["Planned minutes", run.durationMinutes],
          ["Actual seconds", Math.round(Math.max(0, Date.parse(finishedAt) - Date.parse(run.startedAt)) / 1000)],
        ],
      },
    ],
  };
}
