import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { createHash } from "node:crypto";
import { describe, expect, it } from "vitest";
import {
  applyRollCallWithActiveFallback,
  archiveRelativePath,
  buildFinishSummary,
  buildQuickMeetingYaml,
  checkRailInvariants,
  checkableItems,
  computeLeafElapsedTimes,
  computePacing,
  computeRailLayout,
  computeSha256Hex,
  evaluateDateCondition,
  formatDuration,
  formatMinutes,
  getCompletedPaths,
  getLastActivated,
  getPaceStatus,
  hashStr,
  isCurrentlyActive,
  materializeParticipants,
  nextOccurrence,
  nextTemplateOccurrence,
  parseDateCondition,
  parseMeetingYaml,
  parseMeetingYamlAt,
  renderMarkdown,
  slugify,
  validateGuestAddition,
  validateRating,
  type ExportRunInput,
  type MeetingItem,
  type MeetingSection,
  type MeetingTemplate,
  type PaceStatus,
  type ParticipantOrder,
  type RatingsByPath,
  type RollCallData,
  type RunNote,
  type TimingEvent,
} from "./meeting-hud-core";

const FIXTURES_DIR = resolve(process.cwd(), "fixtures/meeting-hud");

function loadFixture(filename: string): unknown {
  const raw = readFileSync(resolve(FIXTURES_DIR, filename), "utf8");
  return JSON.parse(raw) as unknown;
}

function expectClose(actual: number, expected: number, tolerance = 1e-6): void {
  expect(Math.abs(actual - expected)).toBeLessThanOrEqual(tolerance);
}

// ── Fixture Interfaces ───────────────────────────────────────────────────────

interface TimingFixture {
  readonly cases: readonly {
    readonly id: string;
    readonly template: MeetingTemplate;
    readonly startedAt: string;
    readonly now: string;
    readonly events: readonly TimingEvent[];
    readonly expected: {
      readonly totalMs: number;
      readonly elapsedMs: number;
      readonly remainingMs: number;
      readonly bankedMs: number;
      readonly sections: readonly {
        readonly slug: string;
        readonly allocatedMs: number;
        readonly elapsedMs: number;
        readonly fairShareMs: number;
        readonly isComplete: boolean;
        readonly isOverdue: boolean;
        readonly completedWithinPace: boolean | null;
      }[];
      readonly todoAllocations: Readonly<
        Record<
          string,
          {
            readonly allocatedMs: number;
            readonly originalAllocatedMs: number;
            readonly elapsedMs: number;
            readonly isComplete: boolean;
          }
        >
      >;
    };
  }[];
  readonly paceStatusCases: readonly {
    readonly elapsedMs: number;
    readonly allocatedMs: number;
    readonly isActive: boolean;
    readonly expected: PaceStatus;
  }[];
}

interface RailFixture {
  readonly cases: readonly {
    readonly id: string;
    readonly template: MeetingTemplate;
    readonly startedAt: string;
    readonly now: string;
    readonly activePath: string;
    readonly events: readonly TimingEvent[];
    readonly expected: {
      readonly nowLine: number;
      readonly overtime: {
        readonly isOvertime: boolean;
        readonly overtimeFraction: number;
      };
      readonly invariants: {
        readonly I1_sectionsTileRail: boolean;
        readonly I1_allZeroSectionsEndAtNowLine?: boolean;
        readonly I1_overtimeExtendsPastOne?: boolean;
        readonly I2_leavesTileSection: boolean;
        readonly I3_fillEqualsElapsed: boolean;
        readonly I4_lastFillMeetsNowLine: boolean;
        readonly fillFitsInsideBlock: boolean;
      };
      readonly sectionBands: readonly {
        readonly slug: string;
        readonly isComplete: boolean;
        readonly isActive: boolean;
        readonly isPastIncomplete: boolean;
        readonly isOverdue: boolean;
        readonly completedWithinPace: boolean | null;
        readonly top: number;
        readonly bottom: number;
        readonly span: number;
      }[];
      readonly leafBlocks: readonly {
        readonly path: string;
        readonly kind: string;
        readonly isComplete: boolean;
        readonly isActive: boolean;
        readonly top: number;
        readonly bottom: number;
        readonly fill: { readonly top: number; readonly bottom: number; readonly span: number };
        readonly overFill: { readonly top: number; readonly bottom: number; readonly span: number };
      }[];
    };
  }[];
}

interface DateConditionsFixture {
  readonly validRuleChecks: readonly {
    readonly id: string;
    readonly rule: string;
    readonly timeZone: string;
    readonly checks: readonly {
      readonly timestamp: string;
      readonly matches: boolean;
    }[];
  }[];
  readonly invalidRules: readonly string[];
  readonly conditionalAgendaResolutionCases: readonly {
    readonly id: string;
    readonly yaml: string;
    readonly timeZone: string;
    readonly evaluations: readonly {
      readonly timestamp?: string;
      readonly resolveOn?: string;
      readonly now?: string;
      readonly expectedOccurrenceStart?: string;
      readonly expectedOccurrenceEnd?: string;
      readonly expectedAllPaths: readonly string[];
      readonly expectedCheckablePaths?: readonly string[];
    }[];
  }[];
  readonly scheduleOccurrenceCases: readonly {
    readonly id: string;
    readonly timeZone: string;
    readonly startTime: string;
    readonly endTime: string;
    readonly days: readonly string[];
    readonly now: string;
    readonly expectedStart: string;
    readonly expectedEnd: string;
  }[];
}

interface ParticipantSectionSpec {
  readonly slug: string;
  readonly title: string;
  readonly weight: number;
  readonly participantOrder?: ParticipantOrder;
  readonly fixedPrefixTodos?: readonly {
    readonly slug: string;
    readonly title: string;
    readonly kind?: "todo" | "item" | "rating";
  }[];
}

interface ParticipantFixture {
  readonly hashVectors: readonly {
    readonly input: string;
    readonly expectedHash: number;
  }[];
  readonly slugifyCases: readonly {
    readonly input: string;
    readonly expected: string;
  }[];
  readonly materializeCases: readonly {
    readonly id: string;
    readonly runId: string;
    readonly template: {
      readonly title: string;
      readonly durationMinutes: number;
      readonly participants: readonly string[];
      readonly sections: readonly ParticipantSectionSpec[];
    };
    readonly expectedSectionItemSlugs: Readonly<Record<string, readonly string[]>>;
    readonly expectedSectionItemPaths: Readonly<Record<string, readonly string[]>>;
  }[];
  readonly rollCallRebuildCases: readonly {
    readonly id: string;
    readonly runId: string;
    readonly template: {
      readonly title: string;
      readonly durationMinutes: number;
      readonly participants: readonly string[];
      readonly sections: readonly ParticipantSectionSpec[];
    };
    readonly steps: readonly {
      readonly rollCall: RollCallData | null;
      readonly initialActivePath?: string;
      readonly previousActivePath?: string;
      readonly expectedParticipants: readonly string[];
      readonly expectedSectionItemPaths: readonly string[];
      readonly expectedActivePath: string;
      readonly expectedFallbackTransition: {
        readonly deactivatedPath: string;
        readonly activatedPath: string;
      } | null;
    }[];
    readonly rejectedGuestAdditions: readonly string[];
  }[];
}

interface RatingsExportFixture {
  readonly ratingValidationCases: readonly {
    readonly score: number | null;
    readonly valid: boolean;
  }[];
  readonly exportCases: readonly {
    readonly id: string;
    readonly run: ExportRunInput;
    readonly finishedAt: string;
    readonly template: MeetingTemplate;
    readonly events: readonly TimingEvent[];
    readonly notes: readonly RunNote[];
    readonly ratings: RatingsByPath;
    readonly expectedRelativePath: string;
    readonly expectedMarkdown: string;
  }[];
}

function buildSectionFromSpec(
  spec: ParticipantSectionSpec,
  participants: readonly string[],
): MeetingSection {
  const items: MeetingItem[] = [
    {
      slug: "section",
      path: `${spec.slug}/section`,
      title: "Section",
      kind: "item",
      isParticipant: false,
    },
  ];
  for (const todo of spec.fixedPrefixTodos ?? []) {
    items.push({
      slug: todo.slug,
      path: `${spec.slug}/${todo.slug}`,
      title: todo.title,
      kind: todo.kind ?? "todo",
      isParticipant: false,
    });
  }
  if (spec.participantOrder) {
    for (const name of participants) {
      const s = slugify(name);
      items.push({
        slug: s,
        path: `${spec.slug}/${s}`,
        title: name,
        kind: "todo",
        isParticipant: true,
      });
    }
  }
  return {
    slug: spec.slug,
    path: spec.slug,
    title: spec.title,
    weight: spec.weight,
    participantOrder: spec.participantOrder,
    items,
  };
}

// ── Suite 1: Timing & Pacing ─────────────────────────────────────────────────

describe("timing-and-pacing fixture conformance", () => {
  const fixture = loadFixture("timing-and-pacing.json") as TimingFixture;

  it("matches every pacing case exactly", () => {
    for (const c of fixture.cases) {
      const startedAtMs = Date.parse(c.startedAt);
      const nowMs = Date.parse(c.now);
      const completed = getCompletedPaths(c.events);
      const pacing = computePacing(c.template, c.events, completed, nowMs, startedAtMs);

      expectClose(pacing.totalMs, c.expected.totalMs);
      expectClose(pacing.elapsedMs, c.expected.elapsedMs);
      expectClose(pacing.remainingMs, c.expected.remainingMs);
      expectClose(pacing.bankedMs, c.expected.bankedMs);

      expect(pacing.sections.length).toBe(c.expected.sections.length);
      for (let i = 0; i < pacing.sections.length; i++) {
        const actual = pacing.sections[i];
        const expected = c.expected.sections[i];
        if (!actual || !expected) throw new Error(`${c.id}: missing section at ${i}`);
        expect(actual.slug).toBe(expected.slug);
        expectClose(actual.allocatedMs, expected.allocatedMs);
        expectClose(actual.elapsedMs, expected.elapsedMs);
        expectClose(actual.fairShareMs, expected.fairShareMs);
        expect(actual.isComplete).toBe(expected.isComplete);
        expect(actual.isOverdue).toBe(expected.isOverdue);
        expect(actual.completedWithinPace).toBe(expected.completedWithinPace);
      }

      expect(Object.keys(pacing.todoAllocations).sort()).toEqual(
        Object.keys(c.expected.todoAllocations).sort(),
      );
      for (const [path, expAlloc] of Object.entries(c.expected.todoAllocations)) {
        const actAlloc = pacing.todoAllocations[path];
        if (!actAlloc) throw new Error(`${c.id}: missing todoAllocation for ${path}`);
        expectClose(actAlloc.allocatedMs, expAlloc.allocatedMs);
        expectClose(actAlloc.originalAllocatedMs, expAlloc.originalAllocatedMs);
        expectClose(actAlloc.elapsedMs, expAlloc.elapsedMs);
        expect(actAlloc.isComplete).toBe(expAlloc.isComplete);
      }
    }
  });

  it("matches every paceStatusCase", () => {
    for (const sc of fixture.paceStatusCases) {
      expect(getPaceStatus(sc.elapsedMs, sc.allocatedMs, sc.isActive)).toBe(sc.expected);
    }
  });
});

// ── Suite 2: Rail Layout & Invariants ────────────────────────────────────────

describe("rail-layout fixture conformance", () => {
  const fixture = loadFixture("rail-layout.json") as RailFixture;

  it("matches every rail band, leaf block, fill slice, and invariant I1-I4", () => {
    for (const c of fixture.cases) {
      const startedAtMs = Date.parse(c.startedAt);
      const nowMs = Date.parse(c.now);
      const completed = getCompletedPaths(c.events);
      const pacing = computePacing(c.template, c.events, completed, nowMs, startedAtMs);
      const rail = computeRailLayout(c.template, pacing, c.activePath);

      expectClose(rail.nowLine, c.expected.nowLine, 1e-9);
      expect(rail.nowLine > 1).toBe(c.expected.overtime.isOvertime);
      expectClose(Math.max(0, rail.nowLine - 1), c.expected.overtime.overtimeFraction, 1e-9);

      expect(rail.sections.length).toBe(c.expected.sectionBands.length);
      for (let i = 0; i < rail.sections.length; i++) {
        const actual = rail.sections[i];
        const expected = c.expected.sectionBands[i];
        if (!actual || !expected) throw new Error(`${c.id}: missing sectionBand ${i}`);
        expect(actual.slug).toBe(expected.slug);
        expect(actual.isComplete).toBe(expected.isComplete);
        expect(actual.isActive).toBe(expected.isActive);
        expect(actual.isPastIncomplete).toBe(expected.isPastIncomplete);
        expect(actual.isOverdue).toBe(expected.isOverdue);
        expect(actual.completedWithinPace).toBe(expected.completedWithinPace);
        expectClose(actual.top, expected.top, 1e-9);
        expectClose(actual.bottom, expected.bottom, 1e-9);
        expectClose(actual.span, expected.span, 1e-9);
      }

      expect(rail.blocks.length).toBe(c.expected.leafBlocks.length);
      for (let i = 0; i < rail.blocks.length; i++) {
        const actual = rail.blocks[i];
        const expected = c.expected.leafBlocks[i];
        if (!actual || !expected) throw new Error(`${c.id}: missing leafBlock ${i}`);
        expect(actual.path).toBe(expected.path);
        expect(actual.kind).toBe(expected.kind);
        expect(actual.isComplete).toBe(expected.isComplete);
        expect(actual.isActive).toBe(expected.isActive);
        expectClose(actual.top, expected.top, 1e-9);
        expectClose(actual.bottom, expected.bottom, 1e-9);
        expectClose(actual.fill.top, expected.fill.top, 1e-9);
        expectClose(actual.fill.bottom, expected.fill.bottom, 1e-9);
        expectClose(actual.fill.span, expected.fill.span, 1e-9);
        expectClose(actual.overFill.top, expected.overFill.top, 1e-9);
        expectClose(actual.overFill.bottom, expected.overFill.bottom, 1e-9);
        expectClose(actual.overFill.span, expected.overFill.span, 1e-9);
      }

      const inv = checkRailInvariants(rail, pacing);
      expect(inv.I1_sectionsTileRail).toBe(c.expected.invariants.I1_sectionsTileRail);
      if (c.expected.invariants.I1_allZeroSectionsEndAtNowLine !== undefined) {
        expect(inv.I1_allZeroSectionsEndAtNowLine).toBe(
          c.expected.invariants.I1_allZeroSectionsEndAtNowLine,
        );
      }
      if (c.expected.invariants.I1_overtimeExtendsPastOne !== undefined) {
        expect(inv.I1_overtimeExtendsPastOne).toBe(
          c.expected.invariants.I1_overtimeExtendsPastOne,
        );
      }
      expect(inv.I2_leavesTileSection).toBe(c.expected.invariants.I2_leavesTileSection);
      expect(inv.I3_fillEqualsElapsed).toBe(c.expected.invariants.I3_fillEqualsElapsed);
      expect(inv.I4_lastFillMeetsNowLine).toBe(c.expected.invariants.I4_lastFillMeetsNowLine);
      expect(inv.fillFitsInsideBlock).toBe(c.expected.invariants.fillFitsInsideBlock);
    }
  });
});

// ── Suite 3: Date Conditions & Schedules ─────────────────────────────────────

describe("date-conditions fixture conformance", () => {
  const fixture = loadFixture("date-conditions.json") as DateConditionsFixture;

  it("matches every valid RRULE check", () => {
    for (const vc of fixture.validRuleChecks) {
      for (const chk of vc.checks) {
        expect(evaluateDateCondition(vc.rule, chk.timestamp, vc.timeZone)).toBe(
          chk.matches,
        );
      }
    }
  });

  it("rejects all 27 invalid RRULE vectors", () => {
    expect(fixture.invalidRules.length).toBe(27);
    for (const badRule of fixture.invalidRules) {
      expect(() => parseDateCondition(badRule)).toThrow();
    }
  });

  it("matches every scheduleOccurrenceCase including DST rules", () => {
    for (const sc of fixture.scheduleOccurrenceCases) {
      const occ = nextOccurrence(
        { startTime: sc.startTime, endTime: sc.endTime },
        sc.days,
        Date.parse(sc.now),
        sc.timeZone,
      );
      expect(occ).not.toBeNull();
      if (!occ) continue;
      expect(new Date(occ.start).toISOString()).toBe(sc.expectedStart);
      expect(new Date(occ.end).toISOString()).toBe(sc.expectedEnd);
    }
  });

  it("resolves conditional YAML agendas via parseMeetingYamlAt and nextTemplateOccurrence", () => {
    for (const cc of fixture.conditionalAgendaResolutionCases) {
      const baseParsed = parseMeetingYaml(cc.yaml);
      expect(baseParsed.ok).toBe(true);
      if (!baseParsed.ok) continue;

      for (const ev of cc.evaluations) {
        let targetIso: string;
        if (ev.now) {
          const occ = nextTemplateOccurrence(
            baseParsed.template,
            Date.parse(ev.now),
            cc.timeZone,
          );
          expect(occ).not.toBeNull();
          if (!occ) continue;
          expect(new Date(occ.start).toISOString()).toBe(ev.expectedOccurrenceStart);
          expect(new Date(occ.end).toISOString()).toBe(ev.expectedOccurrenceEnd);
          targetIso = new Date(occ.start).toISOString();
        } else {
          targetIso = ev.timestamp ?? ev.resolveOn ?? "";
        }

        const resolved = parseMeetingYamlAt(cc.yaml, targetIso, cc.timeZone);
        expect(resolved.ok).toBe(true);
        if (!resolved.ok) continue;

        const allPaths = resolved.template.sections.flatMap((s) =>
          s.items.map((item) => item.path),
        );
        expect(allPaths).toEqual(ev.expectedAllPaths);

        if (ev.expectedCheckablePaths) {
          const checkable = resolved.template.sections.flatMap((s) =>
            checkableItems(s).map((item) => item.path),
          );
          expect(checkable).toEqual(ev.expectedCheckablePaths);
        }
      }
    }
  });
});

// ── Suite 4: Participant Ordering & Roll Call ────────────────────────────────

describe("participant-order fixture conformance", () => {
  const fixture = loadFixture("participant-order.json") as ParticipantFixture;

  it("matches every FNV-1a UTF-16 hash vector", () => {
    for (const hv of fixture.hashVectors) {
      expect(hashStr(hv.input)).toBe(hv.expectedHash);
    }
  });

  it("matches every slugifyCase", () => {
    for (const sc of fixture.slugifyCases) {
      expect(slugify(sc.input)).toBe(sc.expected);
    }
  });

  it("matches every materializeCase", () => {
    for (const mc of fixture.materializeCases) {
      const base: MeetingTemplate = {
        title: mc.template.title,
        participants: mc.template.participants,
        durationMinutes: mc.template.durationMinutes,
        sections: mc.template.sections.map((s) =>
          buildSectionFromSpec(s, mc.template.participants),
        ),
      };
      const materialized = materializeParticipants(base, mc.runId);
      for (const sec of materialized.sections) {
        expect(sec.items.map((i) => i.slug)).toEqual(
          mc.expectedSectionItemSlugs[sec.slug],
        );
        expect(sec.items.map((i) => i.path)).toEqual(
          mc.expectedSectionItemPaths[sec.slug],
        );
      }
    }
  });

  it("matches every roll-call rebuild, active-leaf fallback, and rejected guest", () => {
    for (const rc of fixture.rollCallRebuildCases) {
      const base: MeetingTemplate = {
        title: rc.template.title,
        participants: rc.template.participants,
        durationMinutes: rc.template.durationMinutes,
        sections: rc.template.sections.map((s) =>
          buildSectionFromSpec(s, rc.template.participants),
        ),
      };
      for (const step of rc.steps) {
        const previousActive =
          step.initialActivePath ?? step.previousActivePath ?? "";
        const result = applyRollCallWithActiveFallback(
          base,
          step.rollCall,
          rc.runId,
          previousActive,
        );
        expect(result.template.participants).toEqual(step.expectedParticipants);
        const firstSection = result.template.sections[0];
        if (!firstSection) throw new Error("Expected section 0");
        expect(firstSection.items.map((i) => i.path)).toEqual(
          step.expectedSectionItemPaths,
        );
        expect(result.activePath).toBe(step.expectedActivePath);
        expect(result.fallbackTransition).toEqual(step.expectedFallbackTransition);
      }

      for (const badGuest of rc.rejectedGuestAdditions) {
        expect(
          validateGuestAddition(badGuest, rc.template.participants).valid,
        ).toBe(false);
      }
    }
  });
});

// ── Suite 5: Ratings & Markdown Export ───────────────────────────────────────

describe("ratings-and-export fixture conformance", () => {
  const fixture = loadFixture("ratings-and-export.json") as RatingsExportFixture;

  it("matches every ratingValidationCase", () => {
    for (const rv of fixture.ratingValidationCases) {
      expect(validateRating(rv.score)).toBe(rv.valid);
    }
  });

  it("renders exact Markdown and archive relative paths", () => {
    for (const ec of fixture.exportCases) {
      const md = renderMarkdown({
        run: ec.run,
        template: ec.template,
        events: ec.events,
        notes: ec.notes,
        ratings: ec.ratings,
        finishedAt: ec.finishedAt,
      });
      expect(md).toBe(ec.expectedMarkdown);
      expect(archiveRelativePath(ec.run.templateId, ec.run.startedAt)).toBe(
        ec.expectedRelativePath,
      );
    }
  });
});

// ── Parser, Quick-Create, SHA-256 & Helpers ──────────────────────────────────

describe("parseMeetingYaml, quick-create, SHA-256, and finish summary", () => {
  it("computes SHA-256 hex matching Node crypto.createHash", () => {
    for (const sample of ["", "hello", "title: Standup\ndurationMinutes: 15\n", "café ☕"]) {
      const expected = createHash("sha256").update(sample, "utf8").digest("hex");
      expect(computeSha256Hex(sample)).toBe(expected);
    }
  });

  it("parses machineAction with shortcut and command", () => {
    const yaml = [
      "title: Ops Standup",
      "durationMinutes: 20",
      "participants: [Alex, Blair]",
      "sections:",
      "  - slug: launch",
      "    title: Launch",
      "    weight: 0",
      "    kind: machineAction",
      "    shortcut: Start Recording",
      "  - slug: notify",
      "    title: Notify",
      "    weight: 0",
      "    kind: machineAction",
      "    command:",
      "      program: /usr/local/bin/notify",
      '      args: ["--room", "ops"]',
      "  - slug: checkin",
      "    title: Check-in",
      "    weight: 1",
      "    todos:",
      "      - kind: participants",
      "        order: random",
      "      - kind: rating",
      "        slug: mood",
      "        title: Mood",
    ].join("\n");

    const res = parseMeetingYaml(yaml);
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    expect(res.contentHash).toBe(
      createHash("sha256").update(yaml, "utf8").digest("hex"),
    );
    expect(res.template.sections[0]?.machineAction).toEqual({
      shortcut: "Start Recording",
    });
    expect(res.template.sections[1]?.machineAction).toEqual({
      command: { program: "/usr/local/bin/notify", args: ["--room", "ops"] },
    });
    expect(res.template.sections[2]?.participantOrder).toBe("random");
    expect(
      res.template.sections[2]?.items.find((i) => i.slug === "mood")?.kind,
    ).toBe("rating");
  });

  it("reports line and column for YAML syntax and validation errors", () => {
    const badSyntax = "title: Broken\nsections:\n  - slug: ok\n    title: [unterminated";
    const syntaxRes = parseMeetingYaml(badSyntax);
    expect(syntaxRes.ok).toBe(false);
    if (!syntaxRes.ok) {
      expect(syntaxRes.errors[0]?.line).toBeGreaterThanOrEqual(1);
      expect(syntaxRes.errors[0]?.column).toBeGreaterThanOrEqual(1);
    }

    const badStruct = "title: Test\ndurationMinutes: 10\nsections:\n  - slug: BAD_SLUG\n    title: One\n";
    const structRes = parseMeetingYaml(badStruct);
    expect(structRes.ok).toBe(false);
    if (!structRes.ok) {
      expect(structRes.errors[0]?.line).toBe(4);
      expect(structRes.errors[0]?.column).toBeGreaterThanOrEqual(1);
    }
  });

  it("round-trips buildQuickMeetingYaml cleanly", () => {
    const yaml = buildQuickMeetingYaml("Friday Demo", [
      { title: "Context", minutes: 5 },
      { title: "Demos", minutes: 20 },
      { title: "Demos", minutes: 10 },
    ]);
    const parsed = parseMeetingYaml(yaml);
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    expect(parsed.template.title).toBe("Friday Demo");
    expect(parsed.template.durationMinutes).toBe(35);
    expect(parsed.template.sections.map((s) => s.slug)).toEqual([
      "context",
      "demos",
      "demos-2",
    ]);
  });

  it("builds FinishSummary and supports timeline helpers", () => {
    const parsed = parseMeetingYaml(
      [
        "title: Sync",
        "durationMinutes: 10",
        "sections:",
        "  - slug: a",
        "    title: A",
        "    todos:",
        "      - slug: one",
        "        title: One",
        "  - slug: b",
        "    title: B",
        "    todos:",
        "      - slug: two",
        "        title: Two",
      ].join("\n"),
    );
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;

    const events: TimingEvent[] = [
      { id: "e1", path: "a/one", eventType: "activated", timestamp: "2026-10-30T09:00:00.000Z" },
      { id: "e2", path: "a/one", eventType: "completed", timestamp: "2026-10-30T09:02:00.000Z" },
      { id: "e3", path: "b/two", eventType: "activated", timestamp: "2026-10-30T09:02:00.000Z" },
    ];
    const startMs = Date.parse("2026-10-30T09:00:00.000Z");
    const endMs = Date.parse("2026-10-30T09:05:30.000Z");

    expect(getLastActivated(events)).toBe("b/two");
    expect(isCurrentlyActive(events, "b/two")).toBe(true);
    expect(isCurrentlyActive(events, "a/one")).toBe(false);
    expect(computeLeafElapsedTimes(parsed.template, events, startMs, endMs)).toEqual({
      "a/one": 120_000,
      "b/two": 210_000,
    });
    expect(buildFinishSummary(parsed.template, events, startMs, endMs)).toEqual({
      actualDurationSeconds: 330,
      sectionElapsedSeconds: { a: 120, b: 210 },
      leafElapsedSeconds: { "a/one": 120, "b/two": 210 },
    });
    expect(formatDuration(3_665_000)).toBe("1:01:05");
    expect(formatDuration(-65_000)).toBe("-1:05");
    expect(formatMinutes(120_000)).toBe("2m");
  });
});
