import { AppItemError } from "@haakco/custd-sdk/browser";
import { describe, expect, it } from "vitest";
import { FakeCustd, type FakeCustdOptions } from "../../e2e/fake-custd";
import { recentItems } from "../lib/device";
import { DoneWhenItemsClient } from "./items-client";
import { toCounter } from "./mappers";
import {
  createDoneWhenData,
  explainError,
  ForecastAfterSaveError,
  MODEL_EVENTS,
  PartialCreateError,
} from "./source";

const ORIGIN = "http://127.0.0.1:4173";
const FORECAST = { method: "bayesian_linear_regression", forecastFrom: null } as const;

function setUp(options: Partial<FakeCustdOptions> = {}, userToken?: string) {
  const fake = new FakeCustd({ origin: ORIGIN, ...options });
  const fetchFake: typeof fetch = (input, init) => {
    const headers = Object.fromEntries(Object.entries((init?.headers ?? {}) as Record<string, string>).map(([key, value]) => [key.toLowerCase(), value]));
    const answer = fake.handle({ method: init?.method ?? "GET", url: input instanceof Request ? input.url : input.toString(), headers, body: (init?.body as string | null | undefined) ?? null });
    return Promise.resolve(new Response(answer.status === 204 || answer.status === 304 ? null : (answer.body ?? null), { status: answer.status, headers: answer.headers }));
  };
  const items = new DoneWhenItemsClient({ baseUrl: ORIGIN, fetch: fetchFake, userToken: () => userToken });
  return { fake, items, data: createDoneWhenData(items) };
}

async function counterRead(items: DoneWhenItemsClient, token: string) {
  const read = await items.readItem(token);
  const story = await items.forecastStory(token);
  const run = await items.latestForecast(token).catch(() => null);
  if (read.status !== "modified" || story.status !== "modified") throw new Error("expected data");
  return toCounter(read.data, story.data.observations, run?.status === "modified" ? run.data : null);
}

const DRAFT = { name: "Pages", unit: "pages", startValue: 0, targetValue: 100, startedAt: "2026-11-01T00:00:00Z", deadline: null, history: [], expiresAfterSeconds: 604800 };

describe("Done When data over the Custd SDK", () => {
  it("tracks model actions without including the model or link in the event", async () => {
    const { items } = setUp();
    const events: string[] = [];
    const data = createDoneWhenData(items, (event) => { events.push(event); });
    const created = await data.createModel({
      name: "Private estimate", description: "", expiresAfterSeconds: 604800,
      quantities: [{ name: "estimate", kind: "input", input: { shape: "point", value: 10 } }],
    });
    await expect(data.runModel(created.shareToken, {})).rejects.toThrow();
    await data.runModel(created.ownerToken, {});
    data.trackModelShared();
    expect(events).toEqual([MODEL_EVENTS.created, MODEL_EVENTS.run, MODEL_EVENTS.shared]);
  });

  it("creates a counter from CSV history and forecasts it at once", async () => {
    const { data, items } = setUp();
    const history = [10, 20, 30].map((value, day) => ({ measuredAt: `2026-11-0${day + 1}T00:00:00Z`, value }));
    const created = await data.createCounter({ ...DRAFT, history }, FORECAST);
    const counter = await counterRead(items, created.shareToken);
    expect(counter).toMatchObject({ name: "Pages", unit: "pages", role: "share", latestValue: 30, startValue: 10, status: "active" });
    expect(counter.forecast?.completionLow).not.toBeNull();
  });

  it("starts from a single value and waits for three measurements before forecasting", async () => {
    const { data, items, fake } = setUp();
    const created = await data.createCounter(DRAFT, FORECAST);
    expect((await counterRead(items, created.ownerToken)).measurements).toEqual([{ measuredAt: DRAFT.startedAt, value: 0 }]);
    await data.addMeasurements(created.ownerToken, [{ measuredAt: "2026-11-02T00:00:00Z", value: 5 }], FORECAST, 2);
    expect(fake.requests.some((request) => request.url.endsWith("/forecast/runs"))).toBe(false);
  });

  it("completes when a measurement reaches the target and reopens on request", async () => {
    const { data, items } = setUp();
    const created = await data.createCounter(DRAFT, FORECAST);
    const added = await data.addMeasurements(created.ownerToken, [{ measuredAt: "2026-11-02T00:00:00Z", value: 100 }], FORECAST, 2);
    expect(added.targetReached).toBe(true);
    expect((await counterRead(items, created.ownerToken)).status).toBe("completed");
    await data.reopenCounter(created.ownerToken);
    expect((await counterRead(items, created.ownerToken)).status).toBe("active");
  });

  it("F57: preserves explicit startValue and startedAt when initial history is provided", async () => {
    const { data, items } = setUp();
    const history = [20, 30, 40].map((value, day) => ({
      measuredAt: `2026-11-0${day + 2}T00:00:00Z`,
      value,
    }));
    const created = await data.createCounter(
      {
        ...DRAFT,
        startValue: 5,
        startedAt: "2026-11-01T00:00:00Z",
        history,
      },
      FORECAST,
    );
    const counter = await counterRead(items, created.ownerToken);
    expect(counter.measurements.map((m) => [m.measuredAt, m.value])).toEqual([
      ["2026-11-01T00:00:00Z", 5],
      ["2026-11-02T00:00:00Z", 20],
      ["2026-11-03T00:00:00Z", 30],
      ["2026-11-04T00:00:00Z", 40],
    ]);
    expect(counter.startValue).toBe(5);
    expect(counter.latestValue).toBe(40);
  });

  it("lists every measurement of a long counter, not only the first page", async () => {
    const { data } = setUp();
    const history = Array.from({ length: 1001 }, (_, minute) => ({
      measuredAt: new Date(Date.UTC(2026, 10, 1, 0, minute)).toISOString(),
      value: minute,
    }));
    const created = await data.createCounter({ ...DRAFT, targetValue: 5000, history }, FORECAST);
    expect((await data.listMeasurements(created.ownerToken)).at(-1)?.value).toBe(1000);
  });

  it("refuses a model save over a newer version and says the edits are kept", async () => {
    const { data } = setUp();
    const quantities = [{ name: "estimate", kind: "input" as const, input: { shape: "point" as const, value: 10 } }];
    const created = await data.createModel({ name: "M", description: "", expiresAfterSeconds: 604800, quantities });
    await data.saveModelVersion(created.ownerToken, { quantities, expectedVersion: 1 });
    const stale = await data.saveModelVersion(created.ownerToken, { quantities, expectedVersion: 1 }).catch((e: unknown) => e);
    expect(explainError(stale)).toMatch(/changed somewhere else. Your edits are still here/);
  });

  it("F61 & F69: deletes a single measurement and deletes an item with local cleanup", async () => {
    window.localStorage.clear();
    const { data, items } = setUp();
    const history = [10, 20, 30].map((value, day) => ({
      measuredAt: `2026-11-0${day + 1}T00:00:00Z`,
      value,
    }));
    const created = await data.createCounter({ ...DRAFT, history }, FORECAST);
    const listed = await data.listMeasurements(created.ownerToken);
    expect(listed).toHaveLength(3);
    const middleUuid = listed[1]?.observationUuid;
    if (!middleUuid) throw new Error("expected observationUuid");

    await data.deleteMeasurement(created.ownerToken, middleUuid, FORECAST, 2);
    const afterDelete = await data.listMeasurements(created.ownerToken);
    expect(afterDelete).toHaveLength(2);
    expect(afterDelete.map((r) => r.value)).toEqual([10, 30]);

    expect(recentItems().some((entry) => entry.itemUuid === created.itemUuid)).toBe(true);
    await data.deleteItem(created.ownerToken, created.itemUuid);
    expect(recentItems().some((entry) => entry.itemUuid === created.itemUuid)).toBe(false);
    await expect(items.readItem(created.ownerToken)).rejects.toThrow();
  });

  it("reports the batches that landed when a later batch is refused", async () => {
    const { data } = setUp({ maxMeasurements: 1500 });
    const created = await data.createCounter(DRAFT, FORECAST);
    const rows = Array.from({ length: 2000 }, (_, index) => ({ measuredAt: new Date(Date.UTC(2026, 10, 2) + index * 60_000).toISOString(), value: index }));
    const added = await data.addMeasurements(created.ownerToken, rows, FORECAST, 2001);
    expect(added.accepted).toBe(1000);
    expect(explainError(added.failure)).toMatch(/counter is full/);
    expect((await data.createCounter({ ...DRAFT, history: rows }, FORECAST)).rejected).toBe(1001);
  });

  it("imports dated estimates in order and reads a dashboard for its download", async () => {
    const { data } = setUp();
    const project = await data.createProject({ name: "Kitchen", definitionOfDone: "Done", deliveryTarget: "2027-01-15T00:00:00Z", expiresAfterSeconds: 604800 });
    const outcome = await data.importEstimates(project.ownerToken, [
      { estimatedAt: "2026-11-01T00:00:00.000Z", low: "2026-12-10T00:00:00.000Z", high: "2027-03-01T00:00:00.000Z", note: "first" },
      { estimatedAt: null, low: "2027-01-02T00:00:00.000Z", high: "2027-01-28T00:00:00.000Z", note: "" },
    ]);
    expect(outcome).toEqual({ landed: 2, refused: 0, failure: null });
    const dashboard = await data.createDashboard({ entryRefs: [project.shareToken], expiresAfterSeconds: 604800 });
    const rows = await data.dashboardRows(dashboard.ownerToken, [{ entryUuid: "e", itemUuid: project.itemUuid }]);
    expect(rows).toMatchObject([{ name: "Kitchen", kind: "project", status: "active", headline: "Likely Jan 2, 2027 – Jan 28, 2027" }]);
  });

  it("refuses writes through a share link with a plain message", async () => {
    const { data } = setUp();
    const created = await data.createCounter(DRAFT, FORECAST);
    const failure = await data.addMeasurements(created.shareToken, [{ measuredAt: "2026-11-02T00:00:00Z", value: 1 }], FORECAST, 2).catch((error: unknown) => error);
    expect(explainError(failure)).toMatch(/view-only link/);
  });

  it("shows what the server says when it cannot email alerts", () => {
    const detail = "Email alert delivery is not configured on this server.";
    const code = "app_alert_channel_unavailable";
    expect(explainError(new AppItemError(503, code, { status: 503, title: "Email alerts unavailable", code, detail }))).toBe(detail);
  });

  it("asks a signed-in owner without a verified address to verify it before email alerts", async () => {
    const { data } = setUp({ signedInUsersHaveVerifiedEmail: false }, "user-1");
    const created = await data.createCounter(DRAFT, FORECAST);
    const failure = await data.subscribeEmail(created.ownerToken).catch((error: unknown) => error);
    expect(explainError(failure)).toMatch(/^Email alerts need a verified email address/);
  });

  it("refuses a pasted value that is not a link before calling Custd", async () => {
    const { data } = setUp();
    const created = await data.createDashboard({ entryRefs: [], expiresAfterSeconds: 604800 });
    await expect(data.addDashboardEntry(created.ownerToken, "not a link")).rejects.toThrow(/not a Done When link/);
  });

  it("keeps the newly created owner link saved in recent items and PartialCreateError when a follow-up step fails", async () => {
    window.localStorage.clear();
    const fake = new FakeCustd({ origin: ORIGIN });
    const fetchFake: typeof fetch = (input, init) => {
      const url = input instanceof Request ? input.url : input.toString();
      if (url.endsWith("/forecast/runs")) {
        return Promise.resolve(
          new Response(JSON.stringify({ code: "unavailable", detail: "forecast engine down" }), {
            status: 503,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      const headers = Object.fromEntries(
        Object.entries((init?.headers ?? {}) as Record<string, string>).map(([key, value]) => [key.toLowerCase(), value]),
      );
      const answer = fake.handle({
        method: init?.method ?? "GET",
        url,
        headers,
        body: (init?.body as string | null | undefined) ?? null,
      });
      return Promise.resolve(
        new Response(answer.status === 204 || answer.status === 304 ? null : (answer.body ?? null), {
          status: answer.status,
          headers: answer.headers,
        }),
      );
    };
    const items = new DoneWhenItemsClient({ baseUrl: ORIGIN, fetch: fetchFake });
    const data = createDoneWhenData(items);
    const history = [10, 20, 30].map((value, day) => ({ measuredAt: `2026-11-0${day + 1}T00:00:00Z`, value }));

    const err = await data.createCounter({ ...DRAFT, history }, FORECAST).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PartialCreateError);
    const partial = err as PartialCreateError;
    expect(partial.created.ownerToken).toBeTruthy();
    expect(partial.step).toBe("forecast");
    expect(recentItems().some((entry) => entry.itemUuid === partial.created.itemUuid && entry.role === "owner")).toBe(true);
    expect(explainError(partial)).toMatch(/created.*forecast failed/i);
  });

  it("reports a saved measurement separately from a failed forecast", async () => {
    const fake = new FakeCustd({ origin: ORIGIN });
    let failForecast = false;
    const fetchFake: typeof fetch = (input, init) => {
      const url = input instanceof Request ? input.url : input.toString();
      if (failForecast && url.endsWith("/forecast/runs")) {
        return Promise.resolve(
          new Response(JSON.stringify({ code: "unavailable", detail: "forecast engine down" }), {
            status: 503,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      const headers = Object.fromEntries(
        Object.entries((init?.headers ?? {}) as Record<string, string>).map(([key, value]) => [key.toLowerCase(), value]),
      );
      const answer = fake.handle({
        method: init?.method ?? "GET",
        url,
        headers,
        body: (init?.body as string | null | undefined) ?? null,
      });
      return Promise.resolve(
        new Response(answer.status === 204 || answer.status === 304 ? null : (answer.body ?? null), {
          status: answer.status,
          headers: answer.headers,
        }),
      );
    };
    const items = new DoneWhenItemsClient({ baseUrl: ORIGIN, fetch: fetchFake });
    const data = createDoneWhenData(items);
    const created = await data.createCounter(DRAFT, FORECAST);

    failForecast = true;
    const err = await data
      .addMeasurements(created.ownerToken, [{ measuredAt: "2026-11-02T00:00:00Z", value: 10 }], FORECAST, 3)
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ForecastAfterSaveError);
    expect(explainError(err)).toMatch(/^Saved measurement, forecast failed:/);
  });
});
