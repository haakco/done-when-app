import { APP_ITEM_ERROR_CODES, AppItemError } from "@haakco/custd-sdk/browser";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DoneWhenItemsClient, LIVE_STATUSES } from "./items-client";

type CapturedRequest = { url: string; method: string; headers: Record<string, string>; body: string | null };

function createMockFetch(handler: (req: CapturedRequest) => Response | Promise<Response>) {
  const requests: CapturedRequest[] = [];
  const fetchMock: typeof fetch = async (input, init) => {
    const rawHeaders = (init?.headers ?? {}) as Record<string, string>;
    const headers = Object.fromEntries(
      Object.entries(rawHeaders).map(([key, value]) => [key.toLowerCase(), value]),
    );
    const req: CapturedRequest = {
      url: input instanceof Request ? input.url : input.toString(),
      method: init?.method ?? "GET",
      headers,
      body: typeof init?.body === "string" ? init.body : null,
    };
    requests.push(req);
    return handler(req);
  };
  return { fetchMock, requests };
}

describe("DoneWhenItemsClient", () => {
  afterEach(() => {
    vi.useRealTimers();
    Object.defineProperty(document, "hidden", { value: false, configurable: true });
  });

  it("calls same-origin /api/v1/app/* without X-Custd-Site-Key and forwards link + user tokens", async () => {
    const { fetchMock, requests } = createMockFetch((req) => {
      if (req.url === "/api/v1/app/item" && req.headers["if-none-match"] === '"v1"') {
        return new Response(null, { status: 304, headers: { etag: '"v1"' } });
      }
      return new Response(
        JSON.stringify({
          item: {
            itemUuid: "item-1",
            kind: "measurement_project",
            role: "owner",
            ownership: "yours",
            version: 1,
            idleExpirySeconds: 604800,
            updatedAt: "2026-12-21T00:00:00Z",
            expiresAt: "2026-12-28T00:00:00Z",
          },
          links: null,
          measurementProject: {
            projectUuid: "proj-1",
            projectCode: "p1",
            kind: "deadline_forecast",
            status: "active",
            name: "Pages",
            description: "",
            series: null,
            delivery: { definitionOfDone: "" },
            run: { similar: true },
            createdAt: "2026-12-21T00:00:00Z",
            updatedAt: "2026-12-21T00:00:00Z",
          },
        }),
        { status: 200, headers: { "content-type": "application/json", etag: '"v1"' } },
      );
    });

    const client = new DoneWhenItemsClient({
      baseUrl: "",
      fetch: fetchMock,
      userToken: () => "jwt-user-1",
    });

    const first = await client.readItem("owner-tok-1");
    expect(first.status).toBe("modified");
    if (first.status === "modified") {
      expect(first.etag).toBe('"v1"');
      expect(first.data.links).toEqual([]);
      expect(first.data.measurementProject?.series).toEqual([]);
    }

    const second = await client.readItem("owner-tok-1", { etag: '"v1"' });
    expect(second).toEqual({ status: "not_modified", etag: '"v1"' });

    expect(requests[0]?.url).toBe("/api/v1/app/item");
    expect(requests[0]?.headers["x-custd-site-key"]).toBeUndefined();
    expect(requests[0]?.headers["authorization"]).toBe("Bearer owner-tok-1");
    expect(requests[0]?.headers["x-custd-user-token"]).toBe("jwt-user-1");
    expect(requests[1]?.headers["if-none-match"]).toBe('"v1"');
  });

  it("parses application/problem+json errors into AppItemError", async () => {
    const { fetchMock } = createMockFetch(() =>
      new Response(
        JSON.stringify({
          status: 403,
          code: APP_ITEM_ERROR_CODES.readOnlyLink,
          title: "Read-only link",
          detail: "Use the owner link.",
        }),
        { status: 403, headers: { "content-type": "application/problem+json" } },
      ),
    );
    const client = new DoneWhenItemsClient({ baseUrl: "http://127.0.0.1:8080", fetch: fetchMock });

    const error = await client.reopen("share-tok").catch((err: unknown) => err);
    expect(error).toBeInstanceOf(AppItemError);
    expect(error).toMatchObject({
      status: 403,
      code: APP_ITEM_ERROR_CODES.readOnlyLink,
      problem: { detail: "Use the owner link." },
    });
  });

  it("uses POST for alert email subscription to match the Go server contract", async () => {
    const { fetchMock, requests } = createMockFetch(() =>
      new Response(
        JSON.stringify({ subscriptionUuid: "sub-1", createdAt: "2026-12-21T00:00:00Z" }),
        { status: 201, headers: { "content-type": "application/json" } },
      ),
    );
    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock, userToken: () => "jwt-1" });
    await client.subscribeAlertEmail("owner-tok");
    expect(requests[0]?.method).toBe("POST");
    expect(requests[0]?.url).toBe("/api/v1/app/item/alerts/subscription");
    expect(requests[0]?.headers["x-custd-site-key"]).toBeUndefined();
  });

  it("treats 204 as nothing yet and pauses polling when the tab is hidden", async () => {
    vi.useFakeTimers();
    const { fetchMock, requests } = createMockFetch((req) => {
      if (req.url === "/api/v1/app/models/latest") {
        return new Response(null, { status: 204 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });

    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock });
    const watch = client.watchLatestModelRun("share-tok", { intervalMs: 1_000 });
    const unsubscribe = watch.subscribe(() => {});

    await vi.advanceTimersByTimeAsync(0);
    expect(watch.getState().status).toBe(LIVE_STATUSES.empty);
    expect(requests).toHaveLength(1);

    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(requests).toHaveLength(1);

    Object.defineProperty(document, "hidden", { value: false, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(0);
    expect(requests).toHaveLength(2);

    unsubscribe();
  });

  it("treats 204 as nothing yet for new counters without a forecast", async () => {
    vi.useFakeTimers();
    const { fetchMock, requests } = createMockFetch((req) => {
      if (req.url === "/api/v1/app/forecast/latest") {
        return new Response(null, { status: 204 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });

    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock });
    const watch = client.watchLatestForecast("share-tok", { intervalMs: 1_000 });
    const unsubscribe = watch.subscribe(() => {});

    await vi.advanceTimersByTimeAsync(0);
    expect(watch.getState().status).toBe(LIVE_STATUSES.empty);
    expect(requests).toHaveLength(1);
    unsubscribe();
  });

  it("reads a part through the signed-in person's own plan", async () => {
    const { fetchMock, requests } = createMockFetch(() => new Response("{}", { status: 200 }));
    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock });
    await client.readItem({ item: "plan" }, { item: "part" });
    await client.readItem({ item: "plan" });
    await client.readItem("plan-link", { item: "part" });
    expect(requests.map(({ url }) => url)).toEqual([
      "/api/v1/app/item?item=part&via=plan",
      "/api/v1/app/item?item=plan",
      "/api/v1/app/item?item=part",
    ]);
  });

  it("sends no write unsigned when the account's token cannot be renewed, but still opens links", async () => {
    const { fetchMock, requests } = createMockFetch(() => new Response("{}", { status: 200 }));
    const client = new DoneWhenItemsClient({
      baseUrl: "",
      fetch: fetchMock,
      userToken: () => Promise.reject(new AppItemError(null, "app_user_check_unavailable")),
    });
    await expect(client.deleteItem("own-tok")).rejects.toThrow("app_user_check_unavailable");
    await expect(client.listMyItems()).rejects.toThrow("app_user_check_unavailable");
    expect(requests).toHaveLength(0);
    await client.readItem("share-tok");
    expect(requests[0]?.headers).not.toHaveProperty("x-custd-user-token");
  });

  it("stops reading an item once it is deleted", async () => {
    vi.useFakeTimers();
    let deleted = false;
    const { fetchMock, requests } = createMockFetch((req) => {
      if (req.method === "DELETE") {
        deleted = true;
        return new Response(null, { status: 204 });
      }
      return new Response("{}", { status: deleted ? 404 : 200 });
    });
    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock });
    const watch = client.watchItem("owner-tok", { intervalMs: 1_000 });
    const unsubscribe = watch.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(0);
    await client.deleteItem("owner-tok");
    watch.refresh();
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(requests.map((req) => req.method)).toEqual(["GET", "DELETE"]);
    unsubscribe();
  });

  it("deduplicates watchers for the same item and refreshes immediately on writes", async () => {
    vi.useFakeTimers();
    let version = 1;
    const { fetchMock, requests } = createMockFetch((req) => {
      if (req.method === "PATCH") {
        version += 1;
      }
      const etag = `"v${version}"`;
      if (req.method === "GET" && req.headers["if-none-match"] === etag) {
        return new Response(null, { status: 304, headers: { etag } });
      }
      return new Response(
        JSON.stringify({
          item: {
            itemUuid: "item-1",
            kind: "link_collection",
            role: "owner",
            ownership: "unowned",
            version,
            idleExpirySeconds: 604800,
            updatedAt: "2026-12-21T00:00:00Z",
            expiresAt: "2026-12-28T00:00:00Z",
          },
          linkCollection: { entries: [] },
        }),
        { status: 200, headers: { "content-type": "application/json", etag } },
      );
    });

    const client = new DoneWhenItemsClient({ baseUrl: "", fetch: fetchMock });
    const w1 = client.watchItem("owner-tok", { intervalMs: 60_000 });
    const w2 = client.watchItem("owner-tok", { intervalMs: 60_000 });
    const unsub1 = w1.subscribe(() => {});
    const unsub2 = w2.subscribe(() => {});

    await vi.advanceTimersByTimeAsync(0);
    expect(requests).toHaveLength(1);

    await client.updateSettings("owner-tok", { idleExpirySeconds: 86_400 });
    await vi.advanceTimersByTimeAsync(0);
    const getRequests = requests.filter((r) => r.method === "GET");
    expect(getRequests).toHaveLength(2);
    expect(getRequests[1]?.headers["if-none-match"]).toBe('"v1"');

    const state = w1.getState();
    expect(state.status).toBe(LIVE_STATUSES.fresh);
    if (state.status === LIVE_STATUSES.fresh) {
      expect(state.data.item.version).toBe(2);
    }

    unsub1();
    unsub2();
  });
});
