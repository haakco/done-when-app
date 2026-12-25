import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { MemoryRouter, Route, Routes } from "react-router";
import { APP_ITEM_ERROR_CODES, AppItemError } from "@haakco/custd-sdk/browser";
import { ErrorBoundary } from "../ErrorBoundary";
import { DoneWhenItemsClient } from "../../data/items-client";
import { useItemRead } from "../../data/live";
import { PartialCreateError } from "../../data/source";
import { ItemFailed } from "../ItemStates";
import { MeetingTypePage } from "../../pages/MeetingTypePage";
import { MeetingLibraryPage } from "../../pages/MeetingLibraryPage";
import { NewMeetingPage } from "../../pages/NewMeetingPage";
import { GuardedPlanView } from "../../pages/ItemPage";
import { MeetingHudApiClient } from "../../data/meeting-hud-api";
import type { DoneWhenData } from "../../data";
import type { AppItemRead } from "@haakco/custd-sdk/browser";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe("F1 ErrorBoundary", () => {
  it("catches render errors, shows readable recovery UI with Retry and home link, and resets on Retry", () => {
    const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
    let shouldThrow = true;

    function FlakyChild() {
      if (shouldThrow) {
        throw new Error("Boom in render");
      }
      return <p>Recovered content</p>;
    }

    try {
      render(
        <ErrorBoundary>
          <FlakyChild />
        </ErrorBoundary>,
      );

      expect(screen.getByRole("alert")).toBeTruthy();
      expect(screen.getByText(/Something went wrong/i)).toBeTruthy();
      expect(screen.getByText(/Boom in render/i)).toBeTruthy();
      expect(screen.getByRole("link", { name: /home/i }).getAttribute("href")).toBe("/");

      shouldThrow = false;
      fireEvent.click(screen.getByRole("button", { name: /Retry/i }));
      expect(screen.getByText("Recovered content")).toBeTruthy();
    } finally {
      consoleError.mockRestore();
    }
  });
});

describe("F27 live polling 401 token refresh", () => {
  it("refreshes an expiring token on 401 and retries before stopping live updates", async () => {
    let token = "expired-token";
    let requestCount = 0;

    const mockFetch: typeof fetch = (_input, init) => {
      requestCount += 1;
      const headers = new Headers(init?.headers);
      if (headers.get("X-Custd-User-Token") !== "fresh-token") {
        return Promise.resolve(
          new Response(
            JSON.stringify({ code: APP_ITEM_ERROR_CODES.userRefused, detail: "expired" }),
            { status: 401, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      return Promise.resolve(
        new Response(
          JSON.stringify({
            item: {
              itemUuid: "item-1",
              kind: "measurement_project",
              role: "owner",
              ownership: "account",
              idleExpirySeconds: 604800,
              expiresAt: "2027-01-01T00:00:00Z",
              updatedAt: "2026-12-25T00:00:00Z",
            },
            measurementProject: {
              projectUuid: "proj-1",
              name: "Refreshed Counter",
              unit: "pages",
              targetValue: 100,
              status: "active",
              forecastMethod: "bayesian_linear_regression",
              runSimilar: false,
              series: [],
            },
            links: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    };

    const client = new DoneWhenItemsClient({
      baseUrl: "http://127.0.0.1:4173",
      fetch: mockFetch,
      userToken: () => token,
    });
    const refreshAuth = vi.fn(() => {
      token = "fresh-token";
      return Promise.resolve(true);
    });

    function Probe() {
      const view = useItemRead({ item: "item-1" }, { client, refreshAuth, intervalMs: 60_000 });
      if (view.status === "loading") return <p>Loading</p>;
      if (view.status === "error") return <ItemFailed error={view.error} what="item" retry={view.refresh} />;
      return <p>Loaded: {view.data.measurementProject?.name}</p>;
    }

    render(
      <CustdHostedAppProvider>
        <MemoryRouter>
          <Probe />
        </MemoryRouter>
      </CustdHostedAppProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Loaded: Refreshed Counter")).toBeTruthy();
    });
    expect(refreshAuth).toHaveBeenCalledTimes(1);
    expect(requestCount).toBe(2);
  });

  it("exposes retry handler when 401 persists after refresh fails", async () => {
    const mockFetch: typeof fetch = () =>
      Promise.resolve(
        new Response(
          JSON.stringify({ code: APP_ITEM_ERROR_CODES.userRefused, detail: "expired" }),
          { status: 401, headers: { "Content-Type": "application/json" } },
        ),
      );
    const client = new DoneWhenItemsClient({
      baseUrl: "http://127.0.0.1:4173",
      fetch: mockFetch,
      userToken: () => "bad",
    });
    const refreshAuth = vi.fn(() => Promise.resolve(false));

    function Probe() {
      const view = useItemRead({ item: "item-2" }, { client, refreshAuth, intervalMs: 60_000 });
      if (view.status === "loading") return <p>Loading</p>;
      if (view.status === "error") {
        expect(view.error).toBeInstanceOf(AppItemError);
        return <ItemFailed error={view.error} what="item" retry={view.refresh} />;
      }
      return <p>Loaded</p>;
    }

    render(
      <CustdHostedAppProvider>
        <MemoryRouter>
          <Probe />
        </MemoryRouter>
      </CustdHostedAppProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole("button", { name: /Try again/i })).toBeTruthy();
    });
    expect(refreshAuth).toHaveBeenCalledTimes(1);
  });
});

describe("F41 MeetingTypePage starts clock when Start is clicked", () => {
  it("uses the click-time timestamp instead of form-open time when Start is clicked", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.setSystemTime(new Date("2026-12-25T10:00:00.000Z"));

    const createdPayloads: Array<{ startedAt: string; initialPath: string }> = [];
    const mockFetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (url.endsWith("/meeting-types/type-1")) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              type: {
                id: "type-1",
                title: "Standup",
                yamlContent: `title: Standup\ndurationMinutes: 15\nsections:\n  - slug: intro\n    title: Intro\n    weight: 0\n    kind: machineAction\n    shortcut: Open Doc\n  - slug: updates\n    title: Updates\n    weight: 1\n    todos:\n      - slug: alice\n        title: Alice\n`,
                contentHash: "h1",
                version: 1,
                createdAt: "2026-12-25T09:00:00.000Z",
                updatedAt: "2026-12-25T09:00:00.000Z",
              },
              serverTime: "2026-12-25T10:00:00.000Z",
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      if (init?.method === "POST" && url.endsWith("/meeting-runs")) {
        const parsed = JSON.parse(typeof init.body === "string" ? init.body : "{}") as { startedAt: string; initialPath: string };
        createdPayloads.push(parsed);
        return Promise.resolve(
          new Response(
            JSON.stringify({
              run: {
                id: "run-new",
                templateId: "type-1",
                templateHash: "h1",
                resolvedTemplateYaml: "",
                startedAt: parsed.startedAt,
                durationMinutes: 15,
                changeSeq: 1,
                createdAt: parsed.startedAt,
                updatedAt: parsed.startedAt,
              },
              events: [],
              serverTime: parsed.startedAt,
            }),
            { status: 201, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      return Promise.resolve(
        new Response(JSON.stringify({ ownerToken: "tok-1", serverTime: "2026-12-25T10:00:00.000Z" }), {
          status: 201,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });

    const client = new MeetingHudApiClient({ ownerToken: "tok-1", fetchImpl: mockFetch });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <MemoryRouter initialEntries={["/meet/types/type-1"]}>
            <Routes>
              <Route path="/meet/types/:typeId" element={<MeetingTypePage client={client} />} />
              <Route path="/meet/run/:runId" element={<div>HUD Route</div>} />
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>,
      );

      await waitFor(() => {
        expect(screen.getByRole("button", { name: /Start & open HUD/i })).toBeTruthy();
      });

      // Wait 5 minutes before clicking Start
      act(() => {
        vi.setSystemTime(new Date("2026-12-25T10:05:00.000Z"));
      });

      fireEvent.click(screen.getByRole("button", { name: /Start & open HUD/i }));

      await waitFor(() => {
        expect(screen.getByText("HUD Route")).toBeTruthy();
      });
      expect(createdPayloads).toHaveLength(1);
      expect(createdPayloads[0]?.startedAt).toBe("2026-12-25T10:05:00.000Z");
      // Also starts on the first real checkable item (F6)
      expect(createdPayloads[0]?.initialPath).toBe("updates/alice");
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("F41 canonical QuickCreateMeetingForm shared by NewMeetingPage and MeetingLibraryPage", () => {
  it("renders the same timed-block controls in both NewMeetingPage and MeetingLibraryPage", async () => {
    const mockFetch: typeof fetch = () =>
      Promise.resolve(
        new Response(
          JSON.stringify({
            unfinished: [],
            completed: [],
            types: [],
            serverTime: "2026-12-25T10:00:00.000Z",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    const client = new MeetingHudApiClient({ ownerToken: "tok-1", fetchImpl: mockFetch });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    const newPage = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <NewMeetingPage client={client} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getByRole("button", { name: "Add block" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Move block 1 down" })).toBeTruthy();
    newPage.unmount();

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <MeetingLibraryPage client={client} desktopBridge={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Add block" })).toBeTruthy();
    });
    expect(screen.getByRole("button", { name: "Move block 1 down" })).toBeTruthy();
  });
});

describe("F27 GuardedPlanView preserves unsaved plan edits across background refetches", () => {
  it("keeps unsaved deadline edits when background polling bumps plan.revision", () => {
    const makePlanRead = (revision: number, deadline?: string): AppItemRead => ({
      item: {
        itemUuid: "plan-1",
        kind: "plan" as unknown as AppItemRead["item"]["kind"],
        role: "owner",
        ownership: "unowned",
        version: 1,
        idleExpirySeconds: 604800,
        expiresAt: "2027-01-01T00:00:00Z",
        updatedAt: "2026-12-25T00:00:00Z",
      },
      plan: {
        name: "Launch Plan",
        revision,
        ...(deadline ? { deadline } : {}),
        parts: [],
      },
      links: [],
    });

    const data = {
      planForecast: vi.fn(() =>
        Promise.resolve({
          asOf: "2026-12-25T00:00:00Z",
          horizon: "2027-12-25T00:00:00Z",
          completedParts: 0,
          requiredParts: 0,
          missingParts: [],
          observedProgress: [],
          projectedProgress: [],
        }),
      ),
      listMyItems: vi.fn(() => Promise.resolve([])),
      updatePlan: vi.fn(() => Promise.resolve(makePlanRead(3, "2027-06-01T23:59:59Z"))),
    } as unknown as DoneWhenData;

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const live = {
      status: "ready" as const,
      data: makePlanRead(1),
      freshness: "fresh" as const,
      lastUpdatedAt: new Date("2026-12-25T00:00:00Z"),
      refresh: vi.fn(),
    };

    const { rerender } = render(
      <CustdHostedAppProvider>
        <QueryClientProvider client={queryClient}>
          <MemoryRouter>
            <GuardedPlanView
              data={data}
              access="own-tok"
              read={makePlanRead(1)}
              live={live}
              showOwnerTools={true}
              ownerRoute={true}
              tv={false}
            />
          </MemoryRouter>
        </QueryClientProvider>
      </CustdHostedAppProvider>,
    );

    const deadlineInput = screen.getByLabelText<HTMLInputElement>("Deadline");
    fireEvent.change(deadlineInput, { target: { value: "2027-06-01" } });
    expect(deadlineInput.value).toBe("2027-06-01");

    // Simulate background refetch bumping plan.revision to 2
    rerender(
      <CustdHostedAppProvider>
        <QueryClientProvider client={queryClient}>
          <MemoryRouter>
            <GuardedPlanView
              data={data}
              access="own-tok"
              read={makePlanRead(2, "2027-03-01T23:59:59Z")}
              live={{ ...live, data: makePlanRead(2, "2027-03-01T23:59:59Z") }}
              showOwnerTools={true}
              ownerRoute={true}
              tv={false}
            />
          </MemoryRouter>
        </QueryClientProvider>
      </CustdHostedAppProvider>,
    );

    // Unsaved edit MUST survive the background revision bump!
    expect(screen.getByLabelText<HTMLInputElement>("Deadline").value).toBe("2027-06-01");
    expect(screen.getByRole("button", { name: "Load latest" })).toBeTruthy();
  });
});

describe("PartialCreateError sanity", () => {
  it("carries created ownerToken for recovery UI", () => {
    const err = new PartialCreateError(
      { kind: "project", itemUuid: "u1", ownerToken: "own-tok-1", shareToken: "shr-tok-1" },
      "settings",
      new Error("network"),
    );
    expect(err.created.ownerToken).toBe("own-tok-1");
  });
});
