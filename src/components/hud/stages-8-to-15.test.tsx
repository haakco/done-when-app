import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { MemoryRouter, Route, Routes } from "react-router";
import { createFakeRealtimeChannel } from "@haakco/custd-sdk/testing";
import type { AppItemRead } from "@haakco/custd-sdk/browser";
import {
  MeetingApiError,
  MeetingHudApiClient,
  OWNER_TOKEN_HEADER,
  clearInMemoryOutboxState,
  dismissParkedOp,
  enqueueOrReplaceNoteOp,
  enqueuePendingOp,
  flushPendingOps,
  getOutboxStorageWarning,
  listParkedOps,
  listPendingOps,
  loadNoteDrafts,
  mergeConflictingRollCall,
  noteIdForPath,
  parkPendingOp,
  saveNoteDraft,
  type RunSnapshotDto,
} from "../../data/meeting-hud-api";
import {
  createDesktopBridge,
  normalizeDesktopError,
  type DesktopBridge,
  type DesktopTransport,
} from "../desktop/desktop-bridge";
import { parseMeetingYaml } from "../../lib/meeting-hud-core";
import { MeetingLibraryPage } from "../../pages/MeetingLibraryPage";
import { MeetingHudPage } from "../../pages/MeetingHudPage";
import { MeetingShareHudPage } from "../../pages/MeetingShareHudPage";
import { MeetingSummaryPage } from "../../pages/MeetingSummaryPage";
import { DeleteItemSection } from "../OwnerSettings";
import { MeetingTypePage } from "../../pages/MeetingTypePage";
import { PlanView } from "../../pages/PlanView";
import { HudView } from "./HudView";
import { MeetingOutboxSync } from "./MeetingOutboxSync";
import type { DoneWhenData } from "../../data";

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const QUICK_CREATE_YAML = `title: Quick Sync
durationMinutes: 15
sections:
  - slug: check-in
    title: Check-in
    weight: 1
  - slug: wrap-up
    title: Wrap-up
    weight: 1
`;

const STARTED_AT = "2026-12-26T09:00:00.000Z";

function makeSnapshot(overrides: Partial<RunSnapshotDto> = {}): RunSnapshotDto {
  return {
    run: {
      id: "run-s15",
      templateId: "type-s15",
      templateHash: "h1",
      resolvedTemplateYaml: QUICK_CREATE_YAML,
      startedAt: STARTED_AT,
      durationMinutes: 15,
      activePath: "check-in/section",
      changeSeq: 1,
      createdAt: STARTED_AT,
      updatedAt: STARTED_AT,
      ...overrides.run,
    },
    events: overrides.events ?? [
      {
        id: "ev-init",
        runId: "run-s15",
        seq: 1,
        path: "check-in/section",
        eventType: "activated",
        timestamp: STARTED_AT,
        createdAt: STARTED_AT,
      },
    ],
    notes: overrides.notes ?? [],
    ...(overrides.rollCall ? { rollCall: overrides.rollCall } : {}),
    ratings: overrides.ratings ?? [],
    serverTime: overrides.serverTime ?? STARTED_AT,
  };
}

beforeEach(() => {
  window.localStorage.clear();
  clearInMemoryOutboxState();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  window.localStorage.clear();
  clearInMemoryOutboxState();
});

describe("First-visit /meet anonymous 401 fix & F105", () => {
  it("makes zero GET /api/v1/library calls before owner token mint resolves", async () => {
    const calls: Array<{ method: string; url: string; ownerToken: string | null }> = [];
    let resolveMint!: (res: Response) => void;

    const mockFetch: typeof fetch = (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const method = init?.method ?? "GET";
      const ownerToken = new Headers(init?.headers).get(OWNER_TOKEN_HEADER);
      calls.push({ method, url, ownerToken });
      if (method === "POST" && url.endsWith("/api/v1/owner-links")) {
        return new Promise<Response>((resolve) => {
          resolveMint = resolve;
        });
      }
      if (url.endsWith("/api/v1/library")) {
        return Promise.resolve(
          jsonResp({
            unfinished: [],
            completed: [],
            types: [],
            serverTime: STARTED_AT,
          }),
        );
      }
      return Promise.resolve(jsonResp({}, 404));
    };

    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet"]}>
          <MeetingLibraryPage client={client} desktopBridge={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/api/v1/owner-links"))).toBe(true);
    });
    // ZERO GET /api/v1/library calls may happen before mint resolves!
    expect(calls.filter((c) => c.url.endsWith("/api/v1/library"))).toHaveLength(0);

    act(() => {
      resolveMint(jsonResp({ ownerToken: "minted-tok-42", serverTime: STARTED_AT }, 201));
    });

    await waitFor(() => {
      expect(calls.filter((c) => c.url.endsWith("/api/v1/library"))).toHaveLength(1);
    });
    expect(calls.find((c) => c.url.endsWith("/api/v1/library"))?.ownerToken).toBe("minted-tok-42");
  });
});

describe("F65, F66, F67, F68 HUD UX", () => {
  it("F65 & F68: renders Done, next for section-only agendas and renames Cancel to Delete run", () => {
    const parsed = parseMeetingYaml(QUICK_CREATE_YAML);
    if (!parsed.ok) throw new Error("Expected valid YAML");
    const onToggleComplete = vi.fn();
    const onActivePathChange = vi.fn();

    render(
      <MemoryRouter>
        <HudView
          runId="run-q"
          template={parsed.template}
          startedAt={STARTED_AT}
          durationMinutes={15}
          nowMs={Date.parse(STARTED_AT) + 60_000}
          events={[
            { id: "e1", path: "check-in/section", eventType: "activated", timestamp: STARTED_AT },
          ]}
          notes={[]}
          rollCall={{ original: [], present: [], additional: [] }}
          ratings={{}}
          readOnly={false}
          syncStatus={{ kind: "live", label: "Live" }}
          onToggleComplete={onToggleComplete}
          onActivePathChange={onActivePathChange}
          onConfirmCancel={vi.fn()}
        />
      </MemoryRouter>,
    );

    const doneNextBtn = screen.getByRole("button", { name: "Done, next" });
    fireEvent.click(doneNextBtn);
    expect(onToggleComplete).toHaveBeenCalledWith("check-in/section", true);
    expect(onActivePathChange).toHaveBeenCalledWith("wrap-up/section", "check-in/section");

    // F68: Destructive button is "Delete run", not "Cancel"
    expect(screen.getByRole("button", { name: "Delete run" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
  });

  it("F66: clicking Done — export meeting summary opens confirmation naming open sections/items", () => {
    const parsed = parseMeetingYaml(QUICK_CREATE_YAML);
    if (!parsed.ok) throw new Error("Expected valid YAML");
    const onFinish = vi.fn();

    render(
      <MemoryRouter>
        <HudView
          runId="run-q"
          template={parsed.template}
          startedAt={STARTED_AT}
          durationMinutes={15}
          nowMs={Date.parse(STARTED_AT) + 60_000}
          events={[]}
          notes={[]}
          rollCall={{ original: [], present: [], additional: [] }}
          ratings={{}}
          readOnly={false}
          syncStatus={{ kind: "live", label: "Live" }}
          onFinish={onFinish}
        />
      </MemoryRouter>,
    );

    fireEvent.click(screen.getByRole("button", { name: /Done — export meeting summary/i }));
    expect(onFinish).not.toHaveBeenCalled();

    const dialog = screen.getByRole("alertdialog", { name: "Confirm finish meeting" });
    expect(dialog.textContent).toContain("Check-in");
    expect(dialog.textContent).toContain("Wrap-up");

    fireEvent.click(screen.getByRole("button", { name: "Confirm finish" }));
    expect(onFinish).toHaveBeenCalledTimes(1);
  });

  it("F67: share viewer shows Meeting finished with summary view/download instead of Live", async () => {
    const finishedSnap = makeSnapshot({
      run: {
        id: "run-done",
        templateId: "type-s15",
        templateHash: "h1",
        resolvedTemplateYaml: QUICK_CREATE_YAML,
        startedAt: STARTED_AT,
        durationMinutes: 15,
        completedAt: "2026-12-26T09:12:00.000Z",
        changeSeq: 2,
        createdAt: STARTED_AT,
        updatedAt: "2026-12-26T09:12:00.000Z",
      },
      notes: [
        {
          id: "n1",
          runId: "run-done",
          path: "check-in/section",
          kind: "item",
          body: "Shared summary note",
          revision: 1,
          createdAt: STARTED_AT,
          updatedAt: STARTED_AT,
        },
      ],
    });
    const client = new MeetingHudApiClient({
      fetchImpl: vi.fn(() => Promise.resolve(jsonResp(finishedSnap))),
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/share/tok-done"]}>
          <Routes>
            <Route
              path="/meet/share/:token"
              element={<MeetingShareHudPage client={client} />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getAllByText(/Meeting finished/i).length).toBeGreaterThan(0);
    });
    expect(screen.queryByText(/^Live$/)).toBeNull();
    expect(screen.getByRole("link", { name: "View summary" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Download summary/i })).toBeTruthy();

    fireEvent.click(screen.getByRole("link", { name: "View summary" }));
    const summaryRegion = screen.getByRole("region", { name: "Meeting summary" });
    expect(summaryRegion.textContent).toContain("Shared summary note");
  });
});

describe("F70, F97, F94, F102, F103, F104 client & outbox resilience", () => {
  it("F70: retries 401 on anonymous owner token once using signed-in Bearer token", async () => {
    let bearerReady = false;
    const seenHeaders: Array<{ auth: string | null; owner: string | null }> = [];
    const client = new MeetingHudApiClient({
      ownerToken: "revoked-anon-tok",
      bearerTokenProvider: () => Promise.resolve(bearerReady ? "fresh-bearer-jwt" : undefined),
      fetchImpl: (_input, init) => {
        const h = new Headers(init?.headers);
        seenHeaders.push({ auth: h.get("Authorization"), owner: h.get(OWNER_TOKEN_HEADER) });
        if (h.get("Authorization") === "Bearer fresh-bearer-jwt") {
          return Promise.resolve(
            jsonResp({ unfinished: [], completed: [], types: [], serverTime: STARTED_AT }),
          );
        }
        bearerReady = true;
        return Promise.resolve(jsonResp({ error: "unauthorized", message: "Link claimed" }, 401));
      },
    });

    const lib = await client.getLibrary();
    expect(lib.types).toEqual([]);
    expect(seenHeaders).toEqual([
      { auth: null, owner: "revoked-anon-tok" },
      { auth: "Bearer fresh-bearer-jwt", owner: null },
    ]);
  });

  it("F97: renews expired Bearer token on 401 in flushPendingOps without parking", async () => {
    let currentToken = "expired-jwt";
    const client = new MeetingHudApiClient({
      bearerTokenProvider: (opts) => {
        if (opts?.forceRefresh) currentToken = "renewed-jwt";
        return Promise.resolve(currentToken);
      },
      fetchImpl: (_input, init) => {
        const auth = new Headers(init?.headers).get("Authorization");
        if (auth !== "Bearer renewed-jwt") {
          return Promise.resolve(jsonResp({ error: "unauthorized", message: "Expired" }, 401));
        }
        return Promise.resolve(
          jsonResp({
            note: {
              id: "n1",
              runId: "r1",
              path: "s/a",
              kind: "item",
              body: "saved after refresh",
              revision: 1,
              createdAt: STARTED_AT,
              updatedAt: STARTED_AT,
            },
            changeSeq: 2,
            serverTime: STARTED_AT,
          }),
        );
      },
    });

    enqueuePendingOp({
      opId: "op-401",
      runId: "r1",
      createdAt: STARTED_AT,
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "saved after refresh", revision: 1 },
      },
    });

    const res = await flushPendingOps(client, "r1");
    expect(res).toEqual({ flushed: 1, remaining: 0, parked: 0 });
    expect(listParkedOps("r1")).toEqual([]);
  });

  it("F94: handles 409 Conflict for roll-call and note preserving text typed during in-flight request", async () => {
    const mergedRc = mergeConflictingRollCall(
      { original: ["Alice", "Bob"], present: ["Alice", "Bob", "GuestR"], additional: ["GuestR"] },
      { original: ["Alice", "Bob"], present: ["Bob", "GuestL"], additional: ["GuestL"] },
      { original: ["Alice", "Bob"], present: ["Alice", "Bob"], additional: [] },
    );
    expect(mergedRc.present).toEqual(["Bob", "GuestR", "GuestL"]);
    expect(mergedRc.additional).toEqual(["GuestR", "GuestL"]);

    let putAttempts = 0;
    const sentBodies: string[] = [];

    const client = new MeetingHudApiClient({
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/notes/n1") && init?.method === "PUT") {
          putAttempts += 1;
          const body = JSON.parse(typeof init.body === "string" ? init.body : "{}") as { body: string; revision: number };
          sentBodies.push(body.body);
          if (putAttempts === 1) {
            enqueueOrReplaceNoteOp(
              {
                opId: "op-note-2",
                runId: "r1",
                createdAt: STARTED_AT,
                op: {
                  type: "note",
                  noteId: "n1",
                  payload: { path: "s/a", kind: "item", body: "Device A initial + typed meanwhile", revision: 2 },
                },
              },
              "Device A initial",
            );
            return Promise.resolve(
              jsonResp(
                {
                  error: "conflict",
                  message: "Stale note revision",
                  note: {
                    id: "n1",
                    runId: "r1",
                    path: "s/a",
                    kind: "item",
                    body: "Device B remote text",
                    revision: 2,
                    createdAt: STARTED_AT,
                    updatedAt: STARTED_AT,
                  },
                },
                409,
              ),
            );
          }
          return Promise.resolve(
            jsonResp({
              note: {
                id: "n1",
                runId: "r1",
                path: "s/a",
                kind: "item",
                body: body.body,
                revision: body.revision,
                createdAt: STARTED_AT,
                updatedAt: STARTED_AT,
              },
              changeSeq: 3,
              serverTime: STARTED_AT,
            }),
          );
        }
        return Promise.resolve(jsonResp({}, 404));
      },
    });

    enqueuePendingOp({
      opId: "op-note-1",
      runId: "r1",
      createdAt: STARTED_AT,
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "Device A initial", revision: 2 },
      },
    });

    const result = await flushPendingOps(client, "r1");
    expect(result).toEqual({ flushed: 2, remaining: 0, parked: 0 });
    // The typing lands on top of the merged note: both texts, each once.
    expect(sentBodies.at(-1)).toBe(
      "Device B remote text\n\n--- Unsynced local edit ---\nDevice A initial + typed meanwhile",
    );
  });

  it("F102: queues and flushes in memory with visible warning when localStorage throws QuotaExceededError", async () => {
    const quotaSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("QuotaExceededError", "QuotaExceededError");
    });
    try {
      enqueuePendingOp({
        opId: "op-mem-1",
        runId: "r-mem",
        createdAt: STARTED_AT,
        op: {
          type: "note",
          noteId: "n-mem",
          payload: { path: "s/a", kind: "item", body: "kept in memory", revision: 1 },
        },
      });

      expect(getOutboxStorageWarning()).toMatch(/storage is full or blocked/i);
      expect(listPendingOps("r-mem")).toHaveLength(1);

      const client = new MeetingHudApiClient({
        fetchImpl: () =>
          Promise.resolve(
            jsonResp({
              note: {
                id: "n-mem",
                runId: "r-mem",
                path: "s/a",
                kind: "item",
                body: "kept in memory",
                revision: 1,
                createdAt: STARTED_AT,
                updatedAt: STARTED_AT,
              },
              changeSeq: 2,
              serverTime: STARTED_AT,
            }),
          ),
      });
      const res = await flushPendingOps(client, "r-mem");
      expect(res).toEqual({ flushed: 1, remaining: 0, parked: 0 });
      expect(listPendingOps("r-mem")).toEqual([]);
    } finally {
      quotaSpy.mockRestore();
    }
  });

  it("F103: deduplicates parked ops per note and clears note draft on dismiss", () => {
    saveNoteDraft({
      runId: "r1",
      noteId: "n1",
      path: "s/a",
      kind: "item",
      body: "bad note",
      revision: 1,
      updatedAt: STARTED_AT,
    });
    const err = new MeetingApiError(409, "run_finished", "Run already finished");
    parkPendingOp(
      {
        opId: "op-a",
        runId: "r1",
        createdAt: STARTED_AT,
        op: {
          type: "note",
          noteId: "n1",
          payload: { path: "s/a", kind: "item", body: "bad note", revision: 1 },
        },
      },
      err,
    );
    parkPendingOp(
      {
        opId: "op-b",
        runId: "r1",
        createdAt: STARTED_AT,
        op: {
          type: "note",
          noteId: "n1",
          payload: { path: "s/a", kind: "item", body: "bad note", revision: 2 },
        },
      },
      err,
    );
    // Deduplicated to 1 entry per note!
    expect(listParkedOps("r1")).toHaveLength(1);

    dismissParkedOp("op-b");
    expect(listParkedOps("r1")).toEqual([]);
    // Draft is also cleared so it won't resurrect on reload!
    expect(loadNoteDrafts("r1")).toEqual([]);
  });

  it("F104: noteIdForPath produces collision-free IDs for q1/sales-review vs q1-sales/review", () => {
    const id1 = noteIdForPath("q1/sales-review");
    const id2 = noteIdForPath("q1-sales/review");
    expect(id1).not.toBe(id2);
    expect(id1).toMatch(/^note-[A-Za-z0-9_-]+$/);
    expect(id2).toMatch(/^note-[A-Za-z0-9_-]+$/);
  });
});

describe("F90 & F92 Desktop bridge normalization & wiring", () => {
  it("F92: normalizes Tauri string rejections into real Error instances", async () => {
    expect(normalizeDesktopError("Blocked: denied by rule")).toBeInstanceOf(Error);
    expect(normalizeDesktopError("Blocked: denied by rule").message).toBe(
      "Blocked: denied by rule",
    );

    const transport: DesktopTransport = {
      invoke: () =>
        new Promise((_resolve, reject) => {
          const rejectRaw: (reason: unknown) => void = reject;
          rejectRaw("Blocked: git push is forbidden");
        }),
    };
    const bridge = createDesktopBridge(transport);
    await expect(
      bridge.runAction({ kind: "command", program: "git", args: ["push"] }, false),
    ).rejects.toThrow("Blocked: git push is forbidden");
  });

  it("F90: MeetingLibraryPage wires offline local library, Sync now, Import workspace, and Switch host", async () => {
    const setDesktopHost = vi.fn((host: string) =>
      Promise.resolve({ host, signedIn: true, authAvailable: true }),
    );
    const syncLocalNow = vi.fn(() =>
      Promise.resolve({
        flushed: 2,
        remaining: 0,
        online: true,
        lastError: null,
        latestRunId: "local-run-1",
      }),
    );
    const importMeetingHudFolder = vi.fn(() =>
      Promise.resolve({ typesImported: 3, runsImported: 1 }),
    );
    const getLocalLibrary = vi.fn(() =>
      Promise.resolve({
        types: [
          {
            id: "local-type-1",
            title: "Offline Local Standup",
            contentHash: "h",
            version: 1,
            createdAt: STARTED_AT,
            updatedAt: STARTED_AT,
          },
        ],
        runs: [],
        latestRunId: null,
        pendingOutboxCount: 2,
      }),
    );

    const desktopBridge: DesktopBridge = {
      getDesktopSession: vi.fn(() =>
        Promise.resolve({
          host: "https://done-when.custd.dev",
          signedIn: true,
          authAvailable: true,
        }),
      ),
      setDesktopHost,
      desktopSignIn: vi.fn(() =>
        Promise.resolve({ host: "https://done-when.custd.dev", signedIn: true, authAvailable: true }),
      ),
      desktopSignOut: vi.fn(() =>
        Promise.resolve({ host: "https://done-when.custd.dev", signedIn: false, authAvailable: true }),
      ),
      desktopApiRequest: vi.fn(() =>
        Promise.resolve({ status: 200, contentType: "application/json", body: "{}" }),
      ),
      getDefaultSummaryPath: vi.fn((name: string) => Promise.resolve(`/tmp/${name}`)),
      importMeetingHudFolder,
      getPlatformCapabilities: vi.fn(() =>
        Promise.resolve({
          os: "macos",
          isWayland: false,
          alwaysOnTopSupported: true,
          alwaysOnTopReason: null,
          positioningSupported: true,
          positioningReason: null,
          transparencySupported: true,
          transparencyReason: null,
          clickThroughSupported: true,
          clickThroughReason: null,
          shortcutsSupported: true,
          shortcutsReason: null,
        }),
      ),
      setAlwaysOnTop: vi.fn(() => Promise.resolve()),
      snapRightQuarter: vi.fn(() => Promise.resolve()),
      setClickThrough: vi.fn(() => Promise.resolve()),
      getOverlaySettings: vi.fn(() =>
        Promise.resolve({
          backgroundColor: "#0d1117",
          opacity: 100,
          alwaysOnTop: false,
          clickThrough: false,
        }),
      ),
      saveOverlaySettings: vi.fn((s) => Promise.resolve(s)),
      resetOverlaySettings: vi.fn(() =>
        Promise.resolve({
          backgroundColor: "#0d1117",
          opacity: 100,
          alwaysOnTop: false,
          clickThrough: false,
        }),
      ),
      getActionStore: vi.fn(() => Promise.resolve({ allowEverything: false, rules: [] })),
      setActionDecisions: vi.fn(() => Promise.resolve({ allowEverything: false, rules: [] })),
      deleteActionRule: vi.fn(() => Promise.resolve({ allowEverything: false, rules: [] })),
      setAllowEverything: vi.fn(() => Promise.resolve({ allowEverything: false, rules: [] })),
      reviewAction: vi.fn(() =>
        Promise.resolve({ decision: "willAsk" as const, displayCommand: "", suggestedPattern: "" }),
      ),
      allowMatchingActions: vi.fn(() => Promise.resolve({ allowEverything: false, rules: [] })),
      getActionsInventory: vi.fn(() =>
        Promise.resolve({
          groups: [],
          ruleCoverage: [],
          totalActions: 0,
          willAskCount: 0,
          blockedCount: 0,
          allowedCount: 0,
        }),
      ),
      runAction: vi.fn(() =>
        Promise.resolve({ exitCode: 0, stdout: "", stderr: "", success: true }),
      ),
      saveSummaryMarkdown: vi.fn((path: string) => Promise.resolve(path)),
      revealInFileManager: vi.fn(() => Promise.resolve()),
      getLocalLibrary,
      syncLocalNow,
    };

    // Simulate offline remote fetch -> falls back to desktop_local_library
    const client = new MeetingHudApiClient({
      ownerToken: "tok-offline",
      fetchImpl: () => Promise.reject(new TypeError("Offline")),
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet"]}>
          <MeetingLibraryPage client={client} desktopBridge={desktopBridge} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Offline Local Standup")).toBeTruthy();
    });
    expect(screen.getByText(/2 pending local/i)).toBeTruthy();

    // Sync now
    fireEvent.click(await screen.findByRole("button", { name: "Sync now" }));
    await waitFor(() => {
      expect(syncLocalNow).toHaveBeenCalledTimes(1);
      expect(screen.getByText(/Synced 2 changes/i)).toBeTruthy();
    });

    // Import workspace
    fireEvent.click(screen.getByRole("button", { name: "Import workspace…" }));
    fireEvent.change(screen.getByLabelText("Workspace folder path"), {
      target: { value: "/tmp/my-meetings" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Import folder" }));
    await waitFor(() => {
      expect(importMeetingHudFolder).toHaveBeenCalledWith("/tmp/my-meetings");
      expect(screen.getByText(/Imported 3 types and 1 run/i)).toBeTruthy();
    });

    // Switch host
    fireEvent.click(screen.getByRole("button", { name: "Switch host" }));
    fireEvent.change(screen.getByLabelText("Server host URL"), {
      target: { value: "https://staging.done-when.example" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save host" }));
    await waitFor(() => {
      expect(setDesktopHost).toHaveBeenCalledWith("https://staging.done-when.example");
    });
  });
});

describe("F96, F98, F99, F100, F101 page-level guarantees", () => {
  it("F100: MeetingTypePage preserves dirty YAML on background refresh, sends expectedUpdatedAt, and surfaces 409 cleanly", async () => {
    let remoteVersion = 1;
    let remoteUpdatedAt = "2026-12-26T09:00:00.000Z";
    const savedBodies: Array<{ expectedUpdatedAt?: string }> = [];

    const client = new MeetingHudApiClient({
      ownerToken: "tok-type",
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (init?.method === "PUT" && url.endsWith("/meeting-types/type-1")) {
          const parsed = JSON.parse(typeof init.body === "string" ? init.body : "{}") as { expectedUpdatedAt?: string };
          savedBodies.push(parsed);
          return Promise.resolve(
            jsonResp({ error: "conflict", message: "Meeting type updated elsewhere" }, 409),
          );
        }
        return Promise.resolve(
          jsonResp({
            type: {
              id: "type-1",
              title: "Weekly",
              yamlContent: QUICK_CREATE_YAML.replace("Quick Sync", `Weekly v${remoteVersion}`),
              contentHash: `h${remoteVersion}`,
              version: remoteVersion,
              createdAt: STARTED_AT,
              updatedAt: remoteUpdatedAt,
            },
            serverTime: STARTED_AT,
          }),
        );
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/types/type-1"]}>
          <Routes>
            <Route path="/meet/types/:typeId" element={<MeetingTypePage client={client} />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("YAML definition");
    expect(editor.value).toContain("Weekly v1");

    // User makes a dirty edit
    const editedYaml = QUICK_CREATE_YAML.replace("Quick Sync", "My Unsaved Edit");
    fireEvent.change(editor, { target: { value: editedYaml } });
    expect(editor.value).toContain("My Unsaved Edit");

    // Background refetch brings version 2 -> dirty YAML MUST NOT be overwritten!
    remoteVersion = 2;
    remoteUpdatedAt = "2026-12-26T09:05:00.000Z";
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Load latest" })).toBeTruthy();
    });
    expect(screen.getByLabelText<HTMLTextAreaElement>("YAML definition").value).toContain(
      "My Unsaved Edit",
    );

    // Save sends expectedUpdatedAt of version 1 and surfaces 409 cleanly
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(screen.getByText(/Conflict: this meeting type was updated elsewhere/i)).toBeTruthy();
    });
    expect(savedBodies[0]?.expectedUpdatedAt).toBe("2026-12-26T09:00:00.000Z");
    expect(screen.getByLabelText<HTMLTextAreaElement>("YAML definition").value).toContain(
      "My Unsaved Edit",
    );
  });

  it("F101: PlanView keeps the very first input into Part name without clearing it", () => {
    const planRead: AppItemRead = {
      item: {
        itemUuid: "plan-f101",
        kind: "plan" as unknown as AppItemRead["item"]["kind"],
        role: "owner",
        ownership: "unowned",
        version: 1,
        idleExpirySeconds: 604800,
        expiresAt: "2027-01-01T00:00:00Z",
        updatedAt: STARTED_AT,
      },
      plan: { name: "Editorial launch", revision: 1, parts: [] },
      links: [],
    };
    const data = {
      planForecast: vi.fn(() =>
        Promise.resolve({
          asOf: STARTED_AT,
          horizon: "2027-12-25T00:00:00Z",
          completedParts: 0,
          requiredParts: 0,
          missingParts: [],
          observedProgress: [],
          projectedProgress: [],
        }),
      ),
      listMyItems: vi.fn(() => Promise.resolve([])),
      updatePlan: vi.fn(() => Promise.resolve(planRead)),
    } as unknown as DoneWhenData;
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <CustdHostedAppProvider>
        <QueryClientProvider client={queryClient}>
          <MemoryRouter>
            <PlanView
              data={data}
              access="own-tok"
              read={planRead}
              live={{
                status: "ready",
                data: planRead,
                freshness: "fresh",
                lastUpdatedAt: new Date(STARTED_AT),
                refresh: vi.fn(),
              }}
              showOwnerTools={true}
              ownerRoute={true}
              tv={false}
            />
          </MemoryRouter>
        </QueryClientProvider>
      </CustdHostedAppProvider>,
    );

    const partName = screen.getByLabelText<HTMLInputElement>("Part name");
    fireEvent.input(partName, { target: { value: "Review draft" } });
    fireEvent.change(partName, { target: { value: "Review draft" } });
    expect(partName.value).toBe("Review draft");
  });

  it("F98: offline Finish shows Finish waiting to send, locks editing, and auto-opens summary once synced", async () => {
    let online = false;
    const fakeChannel = createFakeRealtimeChannel({ initialMode: "live" });
    const client = new MeetingHudApiClient({
      ownerToken: "tok-fin",
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.endsWith("/realtime-grant")) {
          return Promise.resolve(jsonResp({ error: "unavailable", message: "off" }, 503));
        }
        if (init?.method === "POST" && url.endsWith("/finish")) {
          if (!online) return Promise.reject(new TypeError("Offline"));
          return Promise.resolve(
            jsonResp({
              run: { ...makeSnapshot().run, completedAt: "2026-12-26T09:10:00.000Z" },
              didComplete: true,
              serverTime: "2026-12-26T09:10:00.000Z",
            }),
          );
        }
        return Promise.resolve(jsonResp(makeSnapshot()));
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/run/run-s15"]}>
          <Routes>
            <Route
              path="/meet/run/:runId"
              element={
                <MeetingHudPage
                  client={client}
                  watchChannel={fakeChannel.watchChannel}
                  desktopBridge={null}
                />
              }
            />
            <Route path="/meet/summary/:runId" element={<div>Summary Opened</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await screen.findByRole("button", { name: /Done — export meeting summary/i });
    fireEvent.click(screen.getByRole("button", { name: /Done — export meeting summary/i }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm finish" }));

    await waitFor(() => {
      expect(screen.getByText("Finish waiting to send")).toBeTruthy();
    });
    // Editing is locked while finish is waiting to send
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: /Notes/i }).disabled).toBe(true);

    // Coming back online flushes finish and opens summary automatically
    online = true;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });
    await waitFor(() => {
      expect(screen.getByText("Summary Opened")).toBeTruthy();
    });
  });

  it("F99: MeetingOutboxSync displays Unsent changes banner and flushes queued ops elsewhere in the app", async () => {
    let failSync = true;
    enqueuePendingOp({
      opId: "op-bg-1",
      runId: "run-bg",
      createdAt: STARTED_AT,
      op: {
        type: "note",
        noteId: "n-bg",
        payload: { path: "check-in/section", kind: "item", body: "bg note", revision: 1 },
      },
    });

    const client = new MeetingHudApiClient({
      ownerToken: "tok-bg",
      fetchImpl: () => {
        if (failSync) return Promise.reject(new TypeError("Offline"));
        return Promise.resolve(
          jsonResp({
            note: {
              id: "n-bg",
              runId: "run-bg",
              path: "check-in/section",
              kind: "item",
              body: "bg note",
              revision: 1,
              createdAt: STARTED_AT,
              updatedAt: STARTED_AT,
            },
            changeSeq: 2,
            serverTime: STARTED_AT,
          }),
        );
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/mine"]}>
          <MeetingOutboxSync client={client} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText(/Unsent changes/i)).toBeTruthy();
    });
    expect(screen.getByRole("link", { name: "Open meeting" })).toBeTruthy();

    failSync = false;
    fireEvent.click(await screen.findByRole("button", { name: "Sync now" }));
    await waitFor(() => {
      expect(screen.queryByText(/Unsent changes/i)).toBeNull();
    });
    expect(listPendingOps("run-bg")).toEqual([]);
  });

  it("F96: preserves local active selection while own selection event is still sending despite remote changeSeq bump", async () => {
    let allowEventPost = false;
    const remoteSnap = makeSnapshot({
      run: {
        id: "run-s15",
        templateId: "type-s15",
        templateHash: "h1",
        resolvedTemplateYaml: QUICK_CREATE_YAML,
        startedAt: STARTED_AT,
        durationMinutes: 15,
        activePath: "check-in/section",
        changeSeq: 1,
        createdAt: STARTED_AT,
        updatedAt: STARTED_AT,
      },
    });
    let currentSnap = remoteSnap;
    const fakeChannel = createFakeRealtimeChannel({ initialMode: "live" });

    const client = new MeetingHudApiClient({
      ownerToken: "tok-f96",
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.endsWith("/realtime-grant")) {
          return Promise.resolve(
            jsonResp({
              channel: "run.run-s15",
              token: "g1",
              expiresAt: "2026-12-26T12:00:00.000Z",
              serverTime: STARTED_AT,
            }),
          );
        }
        if (init?.method === "POST" && url.endsWith("/events")) {
          if (!allowEventPost) {
            return Promise.reject(new TypeError("Still sending"));
          }
          return Promise.resolve(jsonResp({ events: [], changeSeq: 3, serverTime: STARTED_AT }));
        }
        return Promise.resolve(jsonResp(currentSnap));
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/run/run-s15"]}>
          <Routes>
            <Route
              path="/meet/run/:runId"
              element={
                <MeetingHudPage
                  client={client}
                  watchChannel={fakeChannel.watchChannel}
                  desktopBridge={null}
                />
              }
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const wrapUpBtn = await screen.findByRole("button", { name: "Wrap-up" });
    fireEvent.click(wrapUpBtn);
    expect(wrapUpBtn.getAttribute("aria-current")).toBe("true");

    // Another device updates the run (bumping changeSeq to 2 while activePath on server is still check-in/section)
    currentSnap = makeSnapshot({
      run: { ...remoteSnap.run, changeSeq: 2, activePath: "check-in/section" },
    });
    await act(async () => {
      await fakeChannel.emitChange("run.run-s15", 2);
    });

    // Selection MUST stay on Wrap-up while our selection event is still pending!
    expect(screen.getByRole("button", { name: "Wrap-up" }).getAttribute("aria-current")).toBe("true");
    allowEventPost = true;
  });

  it("F94: increments note revision ONCE per debounced save, not once per keystroke", async () => {
    const revisions: number[] = [];
    const fakeChannel = createFakeRealtimeChannel({ initialMode: "live" });
    const client = new MeetingHudApiClient({
      ownerToken: "tok-rev",
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.endsWith("/realtime-grant")) {
          return Promise.resolve(jsonResp({ error: "off", message: "off" }, 503));
        }
        if (init?.method === "PUT" && url.includes("/notes/")) {
          const body = JSON.parse(typeof init.body === "string" ? init.body : "{}") as { body: string; revision: number };
          revisions.push(body.revision);
          return Promise.resolve(
            jsonResp({
              note: {
                id: "n1",
                runId: "run-s15",
                path: "check-in/section",
                kind: "item",
                body: body.body,
                revision: body.revision,
                createdAt: STARTED_AT,
                updatedAt: STARTED_AT,
              },
              changeSeq: 2,
              serverTime: STARTED_AT,
            }),
          );
        }
        return Promise.resolve(jsonResp(makeSnapshot()));
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/run/run-s15"]}>
          <Routes>
            <Route
              path="/meet/run/:runId"
              element={
                <MeetingHudPage
                  client={client}
                  watchChannel={fakeChannel.watchChannel}
                  desktopBridge={null}
                />
              }
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const notes = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: /Notes/i });
    // Simulate 5 rapid keystrokes within one debounce window
    fireEvent.change(notes, { target: { value: "h" } });
    fireEvent.change(notes, { target: { value: "he" } });
    fireEvent.change(notes, { target: { value: "hel" } });
    fireEvent.change(notes, { target: { value: "hell" } });
    fireEvent.change(notes, { target: { value: "hello" } });

    await waitFor(() => {
      expect(revisions).toEqual([1]);
    });
  });

  it("F69: DeleteItemSection confirms before calling deleteItem and navigates to /mine", async () => {
    const deleteItem = vi.fn(() => Promise.resolve());
    const data = { deleteItem } as unknown as DoneWhenData;
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/edit/c#own-1"]}>
          <Routes>
            <Route
              path="/edit/:kind"
              element={
                <DeleteItemSection
                  data={data}
                  access="own-1"
                  kind="counter"
                  itemUuid="u-1"
                  itemName="Pages"
                />
              }
            />
            <Route path="/mine" element={<div>My Items Page</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Delete counter" }));
    expect(deleteItem).not.toHaveBeenCalled();
    expect(screen.getByRole("alertdialog", { name: "Confirm delete counter" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Confirm delete" }));
    await waitFor(() => {
      expect(deleteItem).toHaveBeenCalledWith("own-1", "u-1");
      expect(screen.getByText("My Items Page")).toBeTruthy();
    });
  });

  it("F95: MeetingSummaryPage renders via WithMeetingClient", async () => {
    const finishedSnap = makeSnapshot({
      run: {
        id: "run-sum-f95",
        templateId: "type-s15",
        templateHash: "h1",
        resolvedTemplateYaml: QUICK_CREATE_YAML,
        startedAt: STARTED_AT,
        durationMinutes: 15,
        completedAt: "2026-12-26T09:10:00.000Z",
        changeSeq: 2,
        createdAt: STARTED_AT,
        updatedAt: "2026-12-26T09:10:00.000Z",
      },
    });
    const client = new MeetingHudApiClient({
      bearerToken: "signed-in-jwt",
      fetchImpl: (_input, init) => {
        expect(new Headers(init?.headers).get("Authorization")).toBe("Bearer signed-in-jwt");
        return Promise.resolve(jsonResp(finishedSnap));
      },
    });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/summary/run-sum-f95"]}>
          <Routes>
            <Route
              path="/meet/summary/:runId"
              element={<MeetingSummaryPage client={client} desktopBridge={null} />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole("heading", { level: 1, name: /Finished/ })).toBeTruthy();
    });
  });

  it("the summary uses the roll call that was taken, not the meeting type's names", async () => {
    const snapshot = makeSnapshot({
      run: {
        ...makeSnapshot().run,
        resolvedTemplateYaml: `title: Standup
durationMinutes: 10
participants: [Alex, Blair]
sections:
  - title: Updates
    slug: updates
    weight: 1
    todos:
      - kind: participants
        order: sequential
`,
        completedAt: "2026-12-26T09:10:00.000Z",
      },
      rollCall: {
        runId: "run-s15",
        data: { original: ["Alex", "Blair"], present: ["Alex", "Gina"], additional: ["Gina"] },
        revision: 1,
        updatedAt: STARTED_AT,
      },
    });
    const client = new MeetingHudApiClient({ bearerToken: "t", fetchImpl: () => Promise.resolve(jsonResp(snapshot)) });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={["/meet/summary/run-s15"]}>
          <Routes>
            <Route path="/meet/summary/:runId" element={<MeetingSummaryPage client={client} desktopBridge={null} />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const table = await screen.findByRole("table");
    expect(table.textContent).toContain("Gina");
    expect(table.textContent).not.toContain("Blair");
  });
});
