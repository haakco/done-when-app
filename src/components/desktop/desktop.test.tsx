import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import {
  MeetingHudApiClient,
  type RunSnapshotDto,
} from "../../data/meeting-hud-api";
import { MeetingSummaryPage } from "../../pages/MeetingSummaryPage";
import {
  createDesktopBridge,
  createTauriFetch,
  evaluateActionWithStore,
  isTauriDesktop,
  parseActionRuleStoreWire,
  parseActionSpecWire,
  parseOverlaySettingsWire,
  type ActionRuleStore,
  type ActionsInventory,
  type DesktopApiResponse,
  type DesktopBridge,
  type DesktopTransport,
  type OverlaySettings,
  type PlatformCapabilities,
} from "./desktop-bridge";
import { OverlaySettingsPanel } from "./OverlaySettingsPanel";
import { ActionsListModal } from "./ActionsListModal";
import { ActionConfirmDialog } from "./ActionConfirmDialog";

afterEach(() => {
  cleanup();
});

const SUPPORTED_CAPS: PlatformCapabilities = {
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
};

const WAYLAND_CAPS: PlatformCapabilities = {
  os: "linux",
  isWayland: true,
  alwaysOnTopSupported: false,
  alwaysOnTopReason: "Wayland compositors restrict always-on-top windows.",
  positioningSupported: false,
  positioningReason: "Wayland compositors control window placement.",
  transparencySupported: false,
  transparencyReason: "Compositor transparency is unavailable.",
  clickThroughSupported: false,
  clickThroughReason: "Wayland click-through depends on compositor support.",
  shortcutsSupported: false,
  shortcutsReason: "Runs a macOS Shortcut (available on macOS only).",
};

const SAMPLE_SETTINGS: OverlaySettings = {
  backgroundColor: "#0d1117",
  opacity: 100,
  alwaysOnTop: false,
  clickThrough: false,
};

const SAMPLE_STORE: ActionRuleStore = {
  allowEverything: false,
  rules: [
    {
      id: "rule-git",
      effect: "allow",
      pattern: { kind: "command", program: "git", argPatterns: ["*"] },
    },
    {
      id: "rule-deny",
      effect: "deny",
      pattern: {
        kind: "command",
        program: "git",
        argPatterns: ["push", "*"],
      },
    },
  ],
};

const SAMPLE_INVENTORY: ActionsInventory = {
  totalActions: 3,
  allowedCount: 1,
  blockedCount: 1,
  willAskCount: 1,
  ruleCoverage: [
    { ruleId: "rule-git", matchedCount: 2 },
    { ruleId: "rule-deny", matchedCount: 1 },
  ],
  groups: [
    {
      typeId: "weekly",
      typeTitle: "Weekly Sync",
      sections: [
        {
          sectionSlug: "pull",
          sectionTitle: "Pull Repo",
          items: [
            {
              typeId: "weekly",
              sectionSlug: "pull",
              sectionTitle: "Pull Repo",
              label: "Pull Repo",
              spec: {
                kind: "command",
                program: "git",
                args: ["pull", "origin", "main"],
              },
              displayCommand: "git pull origin main",
              decision: "allowedByRule",
            },
          ],
        },
        {
          sectionSlug: "notes",
          sectionTitle: "Open Notes",
          items: [
            {
              typeId: "weekly",
              sectionSlug: "notes",
              sectionTitle: "Open Notes",
              label: "Open Notes",
              spec: { kind: "shortcut", name: "Weekly Notes" },
              displayCommand: "shortcut: Weekly Notes",
              decision: "willAsk",
            },
          ],
        },
      ],
    },
    {
      typeId: "daily",
      typeTitle: "Daily Standup",
      sections: [
        {
          sectionSlug: "push",
          sectionTitle: "Push",
          items: [
            {
              typeId: "daily",
              sectionSlug: "push",
              sectionTitle: "Push",
              label: "Force Push",
              spec: { kind: "command", program: "git", args: ["push", "-f"] },
              displayCommand: "git push -f",
              decision: "blocked",
            },
          ],
        },
      ],
    },
  ],
};

describe("desktop bridge", () => {
  it("reports non-Tauri environment in jsdom and invokes injectable transport", async () => {
    expect(isTauriDesktop()).toBe(false);
    const calls: { cmd: string; args: Record<string, unknown> | undefined }[] =
      [];
    const transport: DesktopTransport = {
      invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
        calls.push({ cmd, args });
        return Promise.resolve("willAsk") as Promise<T>;
      },
    };
    const bridge = createDesktopBridge(transport);
    const decision = await bridge.evaluateAction({
      kind: "command",
      program: "git",
      args: ["status"],
    });
    expect(decision).toBe("willAsk");
    expect(calls).toEqual([
      {
        cmd: "evaluate_action",
        args: { spec: { kind: "command", program: "git", args: ["status"] } },
      },
    ]);
  });

  it("passes explicit confirmation flags for runAction and setAllowEverything and wires local SQLite commands", async () => {
    const calls: { cmd: string; args: Record<string, unknown> | undefined }[] =
      [];
    const transport: DesktopTransport = {
      invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
        calls.push({ cmd, args });
        if (cmd === "desktop_local_library") {
          return Promise.resolve({
            types: [],
            runs: [],
            latestRunId: null,
            pendingOutboxCount: 0,
          }) as Promise<T>;
        }
        if (cmd === "desktop_local_run") {
          return Promise.resolve(null) as Promise<T>;
        }
        if (cmd === "desktop_sync_now") {
          return Promise.resolve({
            flushed: 1,
            remaining: 0,
            online: true,
            lastError: null,
            latestRunId: "run-1",
          }) as Promise<T>;
        }
        if (cmd === "set_allow_everything") {
          return Promise.resolve(SAMPLE_STORE) as Promise<T>;
        }
        return Promise.resolve({
          exitCode: 0,
          stdout: "",
          stderr: "",
          success: true,
        }) as Promise<T>;
      },
    };

    const bridge = createDesktopBridge(transport);
    await bridge.runAction(
      { kind: "command", program: "git", args: ["status"] },
      true,
    );
    await bridge.runAction(
      { kind: "command", program: "git", args: ["status"] },
      true,
      false,
    );
    await bridge.setAllowEverything(true);
    await bridge.setAllowEverything(true, false);
    const localLib = await bridge.getLocalLibrary();
    const localRun = await bridge.getLocalRun("run-1");
    const syncReport = await bridge.syncLocalNow("run-1");

    expect(localLib.pendingOutboxCount).toBe(0);
    expect(localRun).toBeNull();
    expect(syncReport.flushed).toBe(1);
    expect(calls).toEqual([
      {
        cmd: "run_action",
        args: {
          spec: { kind: "command", program: "git", args: ["status"] },
          allowOnce: true,
          confirmed: true,
        },
      },
      {
        cmd: "run_action",
        args: {
          spec: { kind: "command", program: "git", args: ["status"] },
          allowOnce: true,
          confirmed: false,
        },
      },
      {
        cmd: "set_allow_everything",
        args: { enabled: true, confirmed: true },
      },
      {
        cmd: "set_allow_everything",
        args: { enabled: true, confirmed: false },
      },
      {
        cmd: "desktop_local_library",
        args: undefined,
      },
      {
        cmd: "desktop_local_run",
        args: { runId: "run-1" },
      },
      {
        cmd: "desktop_sync_now",
        args: { runId: "run-1" },
      },
    ]);
  });

  it("matches Rust camelCase wire contract and rejects unknown/snake_case fields fail-closed", () => {
    const storeWire =
      '{"allowEverything":false,"rules":[{"id":"rule-allow-git","effect":"allow","pattern":{"kind":"command","program":"git","argPatterns":["*"]}},{"id":"rule-deny-push","effect":"deny","pattern":{"kind":"command","program":"git","argPatterns":["push","*"]}},{"id":"rule-shortcut","effect":"allow","pattern":{"kind":"shortcut","pattern":"Weekly *"}}]}';
    const parsedStore = parseActionRuleStoreWire(JSON.parse(storeWire));
    expect(JSON.stringify(parsedStore)).toBe(storeWire);

    const pushSpec = parseActionSpecWire(
      JSON.parse('{"kind":"command","program":"git","args":["push","--force"]}'),
    );
    const statusSpec = parseActionSpecWire(
      JSON.parse('{"kind":"command","program":"git","args":["status"]}'),
    );
    expect(evaluateActionWithStore(pushSpec, parsedStore)).toBe("blocked");
    expect(evaluateActionWithStore(statusSpec, parsedStore)).toBe(
      "allowedByRule",
    );

    const overlayWire =
      '{"backgroundColor":"#1a2b3c","opacity":70,"alwaysOnTop":true,"clickThrough":false}';
    const parsedOverlay = parseOverlaySettingsWire(JSON.parse(overlayWire));
    expect(JSON.stringify(parsedOverlay)).toBe(overlayWire);

    // Reject snake_case & unknown fields fail-closed.
    expect(() =>
      parseActionRuleStoreWire(
        JSON.parse(
          '{"allowEverything":false,"rules":[{"id":"r1","effect":"deny","pattern":{"kind":"command","program":"git","arg_patterns":["push","*"]}}]}',
        ),
      ),
    ).toThrow(/unknown field/i);
    expect(() =>
      parseActionRuleStoreWire(
        JSON.parse('{"allow_everything":true,"rules":[]}'),
      ),
    ).toThrow(/unknown field/i);
    expect(() =>
      parseActionSpecWire(
        JSON.parse(
          '{"kind":"command","program":"git","args":["status"],"shell":true}',
        ),
      ),
    ).toThrow(/unknown field/i);
    expect(() =>
      parseOverlaySettingsWire(
        JSON.parse(
          '{"background_color":"#0d1117","opacity":100,"alwaysOnTop":false,"clickThrough":false}',
        ),
      ),
    ).toThrow(/unknown field/i);
  });
});

describe("OverlaySettingsPanel", () => {
  it("updates opacity live, activates low-opacity text edge, and resets", () => {
    const onChange = vi.fn<(next: OverlaySettings) => void>();
    const onReset = vi.fn();

    const { rerender } = render(
      <OverlaySettingsPanel
        settings={SAMPLE_SETTINGS}
        capabilities={SUPPORTED_CAPS}
        onChange={onChange}
        onReset={onReset}
      />,
    );

    expect(
      screen.getByTestId("overlay-preview").getAttribute("data-low-opacity"),
    ).toBe("false");

    const slider = screen.getByLabelText("Background opacity");
    fireEvent.change(slider, { target: { value: "50" } });
    expect(onChange).toHaveBeenCalledWith({
      ...SAMPLE_SETTINGS,
      opacity: 50,
    });

    rerender(
      <OverlaySettingsPanel
        settings={{ ...SAMPLE_SETTINGS, opacity: 50 }}
        capabilities={SUPPORTED_CAPS}
        onChange={onChange}
        onReset={onReset}
      />,
    );

    expect(
      screen.getByTestId("overlay-preview").getAttribute("data-low-opacity"),
    ).toBe("true");
    expect(screen.getByTestId("overlay-opacity-value").textContent).toBe("50%");

    fireEvent.click(
      screen.getByRole("button", { name: "Reset to Meeting HUD" }),
    );
    expect(onReset).toHaveBeenCalledTimes(1);

    expect(
      screen.getByText(
        /Press Ctrl\+Shift\+K \/ Cmd\+Shift\+K or use the app menu to exit click-through/i,
      ),
    ).toBeTruthy();
  });

  it("disables unsupported controls with visible reasons on Wayland", () => {
    render(
      <OverlaySettingsPanel
        settings={SAMPLE_SETTINGS}
        capabilities={WAYLAND_CAPS}
        onChange={vi.fn()}
        onReset={vi.fn()}
        onSnapRightQuarter={vi.fn()}
      />,
    );

    expect(
      screen.getByLabelText<HTMLInputElement>("Background opacity").disabled,
    ).toBe(true);
    expect(
      screen.getByLabelText<HTMLInputElement>("Always on top").disabled,
    ).toBe(true);
    expect(
      screen.getByLabelText<HTMLInputElement>("Click-through empty area")
        .disabled,
    ).toBe(true);
    expect(
      screen.getByRole<HTMLButtonElement>("button", {
        name: "Snap to right quarter",
      }).disabled,
    ).toBe(true);

    expect(
      screen.getByText("Compositor transparency is unavailable."),
    ).toBeTruthy();
    expect(
      screen.getByText("Wayland compositors restrict always-on-top windows."),
    ).toBeTruthy();
    expect(
      screen.getByText("Wayland compositors control window placement."),
    ).toBeTruthy();
  });
});

describe("ActionsListModal", () => {
  it("groups actions, filters will ask, supports bulk allow, and displays rule coverage", () => {
    const onToggleOnlyWillAsk = vi.fn<(next: boolean) => void>();
    const onBulkAllow = vi.fn();
    const onDeleteRule = vi.fn();

    render(
      <ActionsListModal
        open={true}
        inventory={SAMPLE_INVENTORY}
        store={SAMPLE_STORE}
        onlyWillAsk={false}
        onToggleOnlyWillAsk={onToggleOnlyWillAsk}
        onAllowItem={vi.fn()}
        onBlockItem={vi.fn()}
        onBulkAllow={onBulkAllow}
        onDeleteRule={onDeleteRule}
        onSetAllowEverything={vi.fn()}
        onClose={vi.fn()}
      />,
    );

    expect(screen.getByText("Weekly Sync")).toBeTruthy();
    expect(screen.getByText("Daily Standup")).toBeTruthy();
    expect(screen.getByText("2 buttons")).toBeTruthy();
    expect(screen.getByText("1 button")).toBeTruthy();

    fireEvent.click(screen.getByLabelText("Will ask (1)"));
    expect(onToggleOnlyWillAsk).toHaveBeenCalledWith(true);

    fireEvent.click(screen.getByLabelText("Open Notes"));
    fireEvent.click(screen.getByRole("button", { name: "Allow selected (1)" }));
    expect(onBulkAllow).toHaveBeenCalledTimes(1);

    const deleteButtons = screen.getAllByRole("button", { name: "Delete" });
    const firstDelete = deleteButtons[0];
    if (!firstDelete) {
      throw new Error("Expected delete button");
    }
    fireEvent.click(firstDelete);
    expect(onDeleteRule).toHaveBeenCalledWith("rule-git");
  });

  it("requires confirmation to turn on allow everything and renders warning badge", () => {
    const onSetAllowEverything = vi.fn<(enabled: boolean) => void>();

    const { rerender } = render(
      <ActionsListModal
        open={true}
        inventory={SAMPLE_INVENTORY}
        store={SAMPLE_STORE}
        onlyWillAsk={false}
        onToggleOnlyWillAsk={vi.fn()}
        onAllowItem={vi.fn()}
        onBlockItem={vi.fn()}
        onBulkAllow={vi.fn()}
        onDeleteRule={vi.fn()}
        onSetAllowEverything={onSetAllowEverything}
        onClose={vi.fn()}
      />,
    );

    expect(screen.queryByText("all actions allowed")).toBeNull();
    fireEvent.click(screen.getByLabelText("Allow everything"));
    expect(onSetAllowEverything).not.toHaveBeenCalled();

    fireEvent.click(
      screen.getByRole("button", { name: "Confirm allow everything" }),
    );
    expect(onSetAllowEverything).toHaveBeenCalledWith(true);

    rerender(
      <ActionsListModal
        open={true}
        inventory={SAMPLE_INVENTORY}
        store={{ ...SAMPLE_STORE, allowEverything: true }}
        onlyWillAsk={false}
        onToggleOnlyWillAsk={vi.fn()}
        onAllowItem={vi.fn()}
        onBlockItem={vi.fn()}
        onBulkAllow={vi.fn()}
        onDeleteRule={vi.fn()}
        onSetAllowEverything={onSetAllowEverything}
        onClose={vi.fn()}
      />,
    );

    expect(screen.getByText("all actions allowed")).toBeTruthy();
  });
});

describe("ActionConfirmDialog", () => {
  it("shows exact command and wires all four confirmation buttons", () => {
    const onRunOnce = vi.fn();
    const onAlwaysAllowThis = vi.fn();
    const onAlwaysAllowMatching = vi.fn<(pattern: string) => void>();
    const onDeny = vi.fn();

    render(
      <ActionConfirmDialog
        open={true}
        label="Pull Repo"
        spec={{
          kind: "command",
          program: "git",
          args: ["pull", "origin", "main"],
        }}
        displayCommand="git pull origin main"
        onRunOnce={onRunOnce}
        onAlwaysAllowThis={onAlwaysAllowThis}
        onAlwaysAllowMatching={onAlwaysAllowMatching}
        onDeny={onDeny}
      />,
    );

    expect(screen.getByText("git pull origin main")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Run once" }));
    expect(onRunOnce).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "Always allow this" }));
    expect(onAlwaysAllowThis).toHaveBeenCalledTimes(1);

    const patternInput = screen.getByLabelText(
      "Wildcard pattern for matching allow",
    );
    fireEvent.change(patternInput, { target: { value: "git pull *" } });
    fireEvent.click(
      screen.getByRole("button", { name: "Always allow matching…" }),
    );
    expect(onAlwaysAllowMatching).toHaveBeenCalledWith("git pull *");

    fireEvent.click(screen.getByRole("button", { name: "Don't allow" }));
    expect(onDeny).toHaveBeenCalledTimes(1);
  });
});

function createMockDesktopBridge(
  overrides: Partial<DesktopBridge> = {},
): DesktopBridge {
  return {
    getDesktopSession: vi.fn(() =>
      Promise.resolve({
        host: "https://donewhen.example",
        signedIn: true,
        authAvailable: true,
      }),
    ),
    desktopSignIn: vi.fn(() =>
      Promise.resolve({
        host: "https://donewhen.example",
        signedIn: true,
        authAvailable: true,
      }),
    ),
    desktopSignOut: vi.fn(() =>
      Promise.resolve({
        host: "https://donewhen.example",
        signedIn: false,
        authAvailable: true,
      }),
    ),
    desktopApiRequest: vi.fn(() =>
      Promise.resolve({ status: 200, contentType: "application/json", body: "{}" }),
    ),
    getDefaultSummaryPath: vi.fn((suggestedFilename: string) =>
      Promise.resolve(`/Users/test/Meetings/${suggestedFilename}`),
    ),
    importMeetingHudFolder: vi.fn(() => Promise.resolve({})),
    getPlatformCapabilities: vi.fn(() => Promise.resolve(SUPPORTED_CAPS)),
    setAlwaysOnTop: vi.fn(() => Promise.resolve()),
    snapRightQuarter: vi.fn(() => Promise.resolve()),
    setClickThrough: vi.fn(() => Promise.resolve()),
    getOverlaySettings: vi.fn(() => Promise.resolve(SAMPLE_SETTINGS)),
    saveOverlaySettings: vi.fn((settings: OverlaySettings) =>
      Promise.resolve(settings),
    ),
    resetOverlaySettings: vi.fn(() => Promise.resolve(SAMPLE_SETTINGS)),
    getActionStore: vi.fn(() => Promise.resolve(SAMPLE_STORE)),
    saveActionRule: vi.fn(() => Promise.resolve(SAMPLE_STORE)),
    deleteActionRule: vi.fn(() => Promise.resolve(SAMPLE_STORE)),
    setAllowEverything: vi.fn(() => Promise.resolve(SAMPLE_STORE)),
    evaluateAction: vi.fn(() => Promise.resolve("willAsk" as const)),
    runAction: vi.fn(() =>
      Promise.resolve({ exitCode: 0, stdout: "ok", stderr: "", success: true }),
    ),
    saveSummaryMarkdown: vi.fn(() => Promise.resolve()),
    revealInFileManager: vi.fn(() => Promise.resolve()),
    ...overrides,
  };
}

describe("createTauriFetch", () => {
  it("intercepts relative /api/* and /.well-known/custd.json requests and handles 204/404/409", async () => {
    const responses = new Map<string, DesktopApiResponse>([
      [
        "GET /api/v1/library",
        {
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ ok: true }),
        },
      ],
      [
        "GET /.well-known/custd.json",
        {
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ app: "done-when" }),
        },
      ],
      [
        "DELETE /api/v1/meeting-runs/run-1",
        { status: 204, contentType: null, body: "" },
      ],
      [
        "GET /api/v1/meeting-runs/missing",
        {
          status: 404,
          contentType: "application/json",
          body: JSON.stringify({ error: "not_found", message: "Missing" }),
        },
      ],
      [
        "POST /api/v1/meeting-runs/done/events",
        {
          status: 409,
          contentType: "application/json",
          body: JSON.stringify({ error: "run_finished", message: "Finished" }),
        },
      ],
    ]);
    const invokeCalls: { cmd: string; args: Record<string, unknown> | undefined }[] = [];
    const transport: DesktopTransport = {
      invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
        invokeCalls.push({ cmd, args });
        const req = args?.["request"] as { method: string; path: string };
        const res = responses.get(`${req.method} ${req.path}`);
        if (!res) {
          return Promise.reject(new Error(`Unexpected request ${req.method} ${req.path}`));
        }
        return Promise.resolve(res) as Promise<T>;
      },
    };
    const tauriFetch = createTauriFetch(transport);

    const okRes = await tauriFetch("/api/v1/library", {
      headers: { Authorization: "Bearer tok-1" },
    });
    expect(okRes.status).toBe(200);
    expect(await okRes.json()).toEqual({ ok: true });

    const wellKnownRes = await tauriFetch("/.well-known/custd.json");
    expect(wellKnownRes.status).toBe(200);
    expect(await wellKnownRes.json()).toEqual({ app: "done-when" });

    const noContentRes = await tauriFetch("/api/v1/meeting-runs/run-1", {
      method: "DELETE",
    });
    expect(noContentRes.status).toBe(204);
    expect(await noContentRes.text()).toBe("");

    const notFoundRes = await tauriFetch("/api/v1/meeting-runs/missing");
    expect(notFoundRes.status).toBe(404);
    expect(await notFoundRes.json()).toEqual({
      error: "not_found",
      message: "Missing",
    });

    const conflictRes = await tauriFetch("/api/v1/meeting-runs/done/events", {
      method: "POST",
      body: JSON.stringify({ events: [] }),
      headers: { "Content-Type": "application/json" },
    });
    expect(conflictRes.status).toBe(409);

    expect(invokeCalls[0]).toEqual({
      cmd: "desktop_api_request",
      args: {
        request: {
          method: "GET",
          path: "/api/v1/library",
          body: null,
          headers: [{ name: "authorization", value: "Bearer tok-1" }],
        },
      },
    });
  });

  it("passes non-API external URLs through to globalThis.fetch", async () => {
    const transport: DesktopTransport = {
      invoke: vi.fn(() => Promise.reject(new Error("Should not invoke Tauri"))),
    };
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response("external", { status: 200 }));
    try {
      const tauriFetch = createTauriFetch(transport);
      const res = await tauriFetch("https://cdn.example.com/asset.js");
      expect(await res.text()).toBe("external");
      expect(fetchSpy).toHaveBeenCalledTimes(1);
    } finally {
      fetchSpy.mockRestore();
    }
  });
});

describe("MeetingSummaryPage desktop file export", () => {
  it("saves summary markdown to default path and reveals the saved file", async () => {
    const snapshot: RunSnapshotDto = {
      run: {
        id: "run-sum-1",
        templateId: "weekly-sync",
        templateHash: "hash-1",
        resolvedTemplateYaml: `title: Weekly Sync\ndurationMinutes: 30\nsections:\n  - slug: check-in\n    title: Check-in\n    weight: 1\n`,
        startedAt: "2026-12-21T10:00:00.000Z",
        durationMinutes: 30,
        completedAt: "2026-12-21T10:25:00.000Z",
        changeSeq: 2,
        createdAt: "2026-12-21T10:00:00.000Z",
        updatedAt: "2026-12-21T10:25:00.000Z",
      },
      events: [],
      notes: [],
      ratings: [],
      serverTime: "2026-12-21T10:25:00.000Z",
    };
    const client = new MeetingHudApiClient({
      fetchImpl: vi.fn(() =>
        Promise.resolve(
          new Response(JSON.stringify(snapshot), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        ),
      ),
    });
    const getDefaultSummaryPath = vi.fn((suggestedFilename: string) =>
      Promise.resolve(`/Users/test/Meetings/${suggestedFilename}`),
    );
    const saveSummaryMarkdown = vi.fn<
      (path: string, markdown: string) => Promise<void>
    >(() => Promise.resolve());
    const revealInFileManager = vi.fn<(path: string) => Promise<void>>(() =>
      Promise.resolve(),
    );
    const desktopBridge = createMockDesktopBridge({
      getDefaultSummaryPath,
      saveSummaryMarkdown,
      revealInFileManager,
    });
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/summary/run-sum-1"]}>
          <Routes>
            <Route
              path="/meet/summary/:runId"
              element={
                <MeetingSummaryPage
                  client={client}
                  desktopBridge={desktopBridge}
                />
              }
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Save to file…" })).toBeTruthy();
    });
    expect(
      screen.queryByRole("button", { name: "Reveal in file manager" }),
    ).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Save to file…" }));

    await waitFor(() => {
      expect(getDefaultSummaryPath).toHaveBeenCalledTimes(1);
      expect(saveSummaryMarkdown).toHaveBeenCalledTimes(1);
      expect(
        screen.getByRole("button", { name: "Reveal in file manager" }),
      ).toBeTruthy();
    });

    const saveCalls = saveSummaryMarkdown.mock.calls;
    const savedPath = saveCalls[0]?.[0];
    expect(savedPath).toMatch(/^\/Users\/test\/Meetings\/.*\.md$/);
    expect(saveCalls[0]?.[1]).toContain("title: Weekly Sync");
    expect(saveCalls[0]?.[1]).toContain("# Check-in");

    fireEvent.click(
      screen.getByRole("button", { name: "Reveal in file manager" }),
    );
    await waitFor(() => {
      expect(revealInFileManager).toHaveBeenCalledWith(savedPath);
    });
  });
});
