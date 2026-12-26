import { describe, expect, it } from "vitest";
import type { AppItemRead } from "@haakco/custd-sdk/browser";
import { toCounter, withConvergence } from "./mappers";
import { counterSummary, projectSummary } from "../lib/forecast-text";
import type { Counter, ItemMeta, Project } from "./types";

const META: ItemMeta = { itemUuid: "i", role: "share", ownership: "unowned", idleExpirySeconds: 60, expiresAt: "", updatedAt: "", links: [] };

describe("withConvergence", () => {
  it("orders estimates and reports width and midpoint movement", () => {
    const estimates = withConvergence([
      { estimatedAt: "2026-11-05T00:00:00Z", lowDate: "2027-01-02T00:00:00Z", highDate: "2027-01-28T00:00:00Z", note: "" },
      { estimatedAt: "2026-10-01T00:00:00Z", lowDate: "2026-12-10T00:00:00Z", highDate: "2027-03-01T00:00:00Z", note: "" },
    ]);
    expect(estimates.map(({ widthDays, movementDays }) => [widthDays, movementDays])).toEqual([
      [81, undefined],
      [26, -4],
    ]);
  });
});

describe("summaries", () => {
  const counter: Counter = {
    ...META,
    name: "Laps",
    unit: "",
    targetValue: 10,
    deadline: "2026-12-01T00:00:00Z",
    status: "active",
    completedAt: null,
    measurements: [],
    measurementsTruncated: false,
    startValue: 0,
    latestValue: 0,
    progressPercent: null,
    forecast: null,
    method: "bayesian_linear_regression",
    runSimilar: true,
    seriesRootUuid: null,
  };

  it("leads a counter with when it is done, or what is still needed", () => {
    expect(counterSummary(counter).detail).toBe("Add 3 more measurements to see when you will finish.");
    const measured = { ...counter, measurements: [1, 2, 3].map((value) => ({ measuredAt: "2026-11-01T00:00:00Z", value })) };
    const forecast = {
      method: "bayesian_linear_regression",
      generatedAt: "",
      inputCount: 3,
      completionMedian: "2026-11-20T00:00:00Z",
      completionLow: "2026-11-18T00:00:00Z",
      completionHigh: "2026-11-25T00:00:00Z",
      deadlineProbability: 0.86,
      forecastFrom: null,
      posteriorLines: [],
      histogram: null,
      pooledRunCount: 1,
      warnings: [],
    };
    expect(counterSummary({ ...measured, forecast })).toEqual({
      headline: "Likely done Nov 20, 2026",
      detail: "90% sure: Nov 18, 2026 – Nov 25, 2026 · 86% chance by the Dec 1, 2026 deadline.",
    });
    expect(counterSummary({ ...measured, status: "completed", latestValue: 10 }).headline).toBe("Target reached");
  });

  it("leads a project with its latest range, chance and change", () => {
    const project: Project = {
      ...META,
      name: "Kitchen",
      definitionOfDone: "",
      deliveryTarget: "2027-01-15T00:00:00Z",
      estimates: [{ estimatedAt: "2026-11-05T00:00:00Z", low: "2027-01-02T00:00:00Z", high: "2027-01-28T00:00:00Z", note: "", widthDays: 26, movementDays: -13 }],
      latest: { chanceByTarget: 0.5, ageDays: 1, movementDays: -13 },
      status: "active",
      completedAt: null,
    };
    expect(projectSummary(project)).toEqual({
      headline: "Likely Jan 2, 2027 – Jan 28, 2027",
      detail: "50% chance by the Jan 15, 2027 target · 13 days earlier than last time.",
    });
  });
});

describe("F57 toCounter canonical progress and start value", () => {
  const baseRead: AppItemRead = {
    item: {
      itemUuid: "counter-1",
      kind: "measurement_project",
      role: "owner",
      ownership: "unowned",
      version: 2,
      idleExpirySeconds: 604800,
      expiresAt: "2027-01-01T00:00:00Z",
      updatedAt: "2026-12-01T00:00:00Z",
    },
    measurementProject: {
      projectUuid: "proj-1",
      projectCode: "p1",
      kind: "deadline_forecast",
      status: "active",
      name: "Pages",
      description: "",
      series: [
        {
          seriesUuid: "s1",
          seriesCode: "value",
          name: "pages",
          unitSlug: "unitless",
          completionDirection: "increase",
          source: "manual",
        },
      ],
      target: {
        targetUuid: "t1",
        targetCode: "done",
        name: "Pages",
        targetValue: 100,
        state: "active",
      },
      delivery: { definitionOfDone: "" },
      run: { similar: true, forecastMethod: "bayesian_linear_regression" },
      createdAt: "2026-11-01T00:00:00Z",
      updatedAt: "2026-12-01T00:00:00Z",
    },
    counterProgress: { current: 75, percent: 75 },
    links: [],
  };

  it("uses canonical server counterProgress.percent and does not treat oldest loaded observation as startValue when truncated", () => {
    const mapped = toCounter(
      baseRead,
      [
        { observedAt: "2026-11-20T00:00:00Z", value: 50 },
        { observedAt: "2026-12-01T00:00:00Z", value: 75 },
      ],
      null,
      true,
    );
    expect(mapped.progressPercent).toBe(75);
    expect(mapped.startValue).toBe(0);
    expect(mapped.latestValue).toBe(75);
  });

  it("uses explicit startValue when present and falls back cleanly when counterProgress is absent", () => {
    if (!baseRead.measurementProject) throw new Error("expected measurementProject");
    const readWithExplicitStart = {
      ...baseRead,
      counterProgress: undefined,
      measurementProject: {
        ...baseRead.measurementProject,
        startValue: 20,
      },
    } as unknown as AppItemRead;
    const mapped = toCounter(
      readWithExplicitStart,
      [
        { observedAt: "2026-11-20T00:00:00Z", value: 60 },
        { observedAt: "2026-12-01T00:00:00Z", value: 80 },
      ],
      null,
      false,
    );
    expect(mapped.progressPercent).toBeNull();
    expect(mapped.startValue).toBe(20);
  });
});
