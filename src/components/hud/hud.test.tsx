import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { createFakeRealtimeChannel } from "@haakco/custd-sdk/testing";
import {
  MeetingHudApiClient,
  type RunSnapshotDto,
} from "../../data/meeting-hud-api";
import type {
  DesktopBridge,
  OverlaySettings,
  PlatformCapabilities,
} from "../desktop/desktop-bridge";
import { MeetingHudPage } from "../../pages/MeetingHudPage";
import { MeetingShareHudPage } from "../../pages/MeetingShareHudPage";
import {
  computePacing,
  computeRailLayout,
  getCompletedPaths,
  parseMeetingYaml,
  type FallbackTransition,
  type MeetingTemplate,
  type RollCallData,
  type TimingEvent,
} from "../../lib/meeting-hud-core";
import { HudView, type HudViewProps } from "./HudView";
import { ProgressRail } from "./ProgressRail";
import { DONE_ROW_PATH } from "./hud-helpers";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

const SAMPLE_YAML = `
title: Weekly Sync
durationMinutes: 30
participants:
  - Alice
  - Bob
sections:
  - slug: check-in
    title: Check-in
    weight: 3
    todos:
      - kind: participants
        order: sequential
      - slug: pulse
        title: Team pulse
        kind: rating
  - slug: work
    title: Deep work
    weight: 1
    description: Focus on shipping milestones.
    todos:
      - slug: review
        title: Review PRs
    items:
      - slug: fyi
        title: FYI note
  - slug: wrap
    title: Wrap
    weight: 0
    kind: machineAction
    shortcut: Open Notes
`;

function loadSampleTemplate(): MeetingTemplate {
  const parsed = parseMeetingYaml(SAMPLE_YAML);
  if (!parsed.ok) {
    throw new Error(parsed.errors.map((e) => e.message).join("; "));
  }
  return parsed.template;
}

const STARTED_AT = "2026-12-21T10:00:00.000Z";
const NOW_MS = Date.parse("2026-12-21T10:10:00.000Z");

function renderHud(overrides: Partial<HudViewProps> = {}) {
  const template = overrides.template ?? loadSampleTemplate();
  const events: readonly TimingEvent[] = overrides.events ?? [
    {
      id: "ev-1",
      path: "check-in/alice",
      eventType: "activated",
      timestamp: STARTED_AT,
    },
  ];
  const rollCall: RollCallData = overrides.rollCall ?? {
    original: ["Alice", "Bob"],
    present: ["Alice", "Bob"],
    additional: [],
  };

  const result = render(
    <MemoryRouter>
      <HudView
        runId="run-1"
        template={template}
        startedAt={STARTED_AT}
        durationMinutes={30}
        nowMs={NOW_MS}
        events={events}
        notes={[]}
        rollCall={rollCall}
        ratings={{}}
        readOnly={false}
        syncStatus={{ kind: "live", label: "Live" }}
        {...overrides}
      />
    </MemoryRouter>,
  );

  return {
    ...result,
    template,
    leafBtn: (path: string) => {
      const el = result.container.querySelector(`[data-leaf-path="${path}"]`);
      if (!el) throw new Error(`Missing leaf button for ${path}`);
      return el;
    },
  };
}

describe("HudView keyboard navigation and shortcuts", () => {
  it("navigates leaves with j/k/ArrowDown/ArrowUp onto the Done row", () => {
    const { leafBtn } = renderHud();

    expect(leafBtn("check-in/alice").getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "j" });
    expect(leafBtn("check-in/bob").getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "ArrowDown" });
    expect(leafBtn("check-in/pulse").getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "k" });
    expect(leafBtn("check-in/bob").getAttribute("aria-current")).toBe("true");

    // Jump forward to Done row
    for (let i = 0; i < 6; i++) {
      fireEvent.keyDown(window, { key: "ArrowDown" });
    }
    expect(
      screen
        .getByRole("button", { name: /Done — export meeting summary/i })
        .getAttribute("aria-current"),
    ).toBe("true");

    fireEvent.keyDown(window, { key: "ArrowUp" });
    expect(leafBtn("wrap/section").getAttribute("aria-current")).toBe("true");
  });

  it("completes active checkable item on Space and advances, and finishes on Done row", () => {
    const onToggleComplete = vi.fn();
    const onFinish = vi.fn();
    const { leafBtn } = renderHud({ onToggleComplete, onFinish });

    fireEvent.keyDown(window, { key: " " });
    expect(onToggleComplete).toHaveBeenCalledWith("check-in/alice", true);
    expect(leafBtn("check-in/bob").getAttribute("aria-current")).toBe("true");

    // Navigate to Done row and press Space
    cleanup();
    renderHud({
      onToggleComplete,
      onFinish,
      activePath: DONE_ROW_PATH,
    });
    fireEvent.keyDown(window, { key: " " });
    expect(onFinish).toHaveBeenCalledTimes(1);
  });

  it("focuses Notes on Enter, Spin-off on p, suppresses shortcuts while typing, and blurs on Escape", () => {
    const { leafBtn } = renderHud();

    fireEvent.keyDown(window, { key: "Enter" });
    const notesBox = screen.getByRole("textbox", { name: /Notes/i });
    expect(document.activeElement).toBe(notesBox);

    // j/p/r must be suppressed while typing in Notes
    fireEvent.keyDown(notesBox, { key: "j" });
    expect(leafBtn("check-in/alice").getAttribute("aria-current")).toBe("true");
    fireEvent.keyDown(notesBox, { key: "p" });
    expect(document.activeElement).toBe(notesBox);

    // Escape blurs Notes so navigation resumes
    fireEvent.keyDown(notesBox, { key: "Escape" });
    expect(document.activeElement).not.toBe(notesBox);

    fireEvent.keyDown(window, { key: "p" });
    const spinOffInput = screen.getByLabelText(/Capture spin-off/i);
    expect(document.activeElement).toBe(spinOffInput);

    // Suppressed in spin-off input too
    fireEvent.keyDown(spinOffInput, { key: "r" });
    expect(screen.getAllByText("×3").length).toBeGreaterThan(0);

    fireEvent.keyDown(spinOffInput, { key: "Escape" });
    expect(document.activeElement).not.toBe(spinOffInput);

    // Now j navigates again
    fireEvent.keyDown(window, { key: "j" });
    expect(leafBtn("check-in/bob").getAttribute("aria-current")).toBe("true");
  });

  it("ignores shortcuts when Ctrl, Meta, or Alt modifiers are held", () => {
    const { leafBtn } = renderHud();

    fireEvent.keyDown(window, { key: "j", ctrlKey: true });
    fireEvent.keyDown(window, { key: "j", metaKey: true });
    fireEvent.keyDown(window, { key: "j", altKey: true });
    expect(leafBtn("check-in/alice").getAttribute("aria-current")).toBe("true");
  });

  it("toggles in-memory section weight equalisation with r without persisting to localStorage", () => {
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    renderHud();

    const initialWeights = screen.getAllByRole("button", {
      name: /Equalise section weights/i,
    });
    expect(initialWeights.map((el) => el.textContent)).toEqual([
      "×3",
      "×1",
      "×0",
    ]);

    fireEvent.keyDown(window, { key: "r" });
    const equalisedWeights = screen.getAllByRole("button", {
      name: /Equalise section weights/i,
    });
    expect(equalisedWeights.map((el) => el.textContent)).toEqual([
      "×1",
      "×1",
      "×0",
    ]);

    fireEvent.keyDown(window, { key: "r" });
    const restoredWeights = screen.getAllByRole("button", {
      name: /Equalise section weights/i,
    });
    expect(restoredWeights.map((el) => el.textContent)).toEqual([
      "×3",
      "×1",
      "×0",
    ]);
    expect(setItemSpy).not.toHaveBeenCalled();
    setItemSpy.mockRestore();
  });
});

describe("Roll call popover and fallback transition", () => {
  it("emits active-leaf fallback when the active participant is unchecked and validates guests", () => {
    let capturedFallback: FallbackTransition | null = null;
    const onRollCallChange = vi.fn(
      (_next: RollCallData, fallback: FallbackTransition | null) => {
        capturedFallback = fallback;
      },
    );

    renderHud({ onRollCallChange });

    fireEvent.click(screen.getByRole("button", { name: "Roll call" }));
    expect(screen.getByRole("dialog", { name: "Roll call" })).toBeTruthy();

    // Unchecking Alice (the active leaf) falls back to check-in/section
    fireEvent.click(screen.getByRole("checkbox", { name: "Alice" }));
    expect(onRollCallChange).toHaveBeenCalledTimes(1);
    expect(capturedFallback).toEqual({
      deactivatedPath: "check-in/alice",
      activatedPath: "check-in/section",
    });

    // Empty guest shows validation error
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    expect(screen.getByRole("alert").textContent).toMatch(/Enter a participant/i);

    // Duplicate guest shows validation error
    fireEvent.change(screen.getByLabelText("Add participant"), {
      target: { value: "alice" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    expect(screen.getByRole("alert").textContent).toMatch(/already/i);
  });
});

describe("Ratings, machineAction, and share read-only view", () => {
  it("validates ratings between 1 and 10 and allows clearing", () => {
    const onRatingChange = vi.fn();
    renderHud({
      onRatingChange,
      ratings: { "check-in/pulse": { Alice: 8 } },
    });

    const aliceInput = screen.getByLabelText("Alice", {
      selector: "input[type='number']",
    });
    expect((aliceInput as HTMLInputElement).value).toBe("8");

    fireEvent.change(aliceInput, { target: { value: "11" } });
    expect(aliceInput.getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByRole("alert").textContent).toMatch(/1 to 10/i);
    expect(onRatingChange).not.toHaveBeenCalled();

    fireEvent.change(aliceInput, { target: { value: "6" } });
    expect(onRatingChange).toHaveBeenCalledWith("check-in/pulse", "Alice", 6);

    fireEvent.click(
      screen.getByRole("button", { name: "Clear rating for Alice" }),
    );
    expect(onRatingChange).toHaveBeenCalledWith(
      "check-in/pulse",
      "Alice",
      null,
    );
  });

  it("renders machineAction read-only without a Run button", () => {
    renderHud();
    expect(screen.getByText(/Shortcut: Open Notes/i)).toBeTruthy();
    expect(screen.getByText(/read-only on web/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Run/i })).toBeNull();
  });

  it("omits write controls in share view and shows polling status", () => {
    renderHud({
      readOnly: true,
      isShareView: true,
      syncStatus: { kind: "polling", label: "Checking every few seconds" },
    });

    expect(screen.queryByRole("button", { name: "Roll call" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: /Done — export/i }),
    ).toBeNull();
    expect(screen.queryByRole("link", { name: "Meetings" })).toBeNull();
    expect(screen.queryByLabelText(/Capture spin-off/i)).toBeNull();
    expect(screen.getByText("Checking every few seconds")).toBeTruthy();
  });
});

describe("ProgressRail", () => {
  it("renders one combined accessible summary and data-rail markers including overtime", () => {
    const template = loadSampleTemplate();
    const events: TimingEvent[] = [
      {
        id: "ev-1",
        path: "check-in/alice",
        eventType: "activated",
        timestamp: STARTED_AT,
      },
    ];
    const startedAtMs = Date.parse(STARTED_AT);
    const overtimeNowMs = startedAtMs + 35 * 60_000;
    const pacing = computePacing(
      template,
      events,
      getCompletedPaths(events),
      overtimeNowMs,
      startedAtMs,
    );
    const layout = computeRailLayout(template, pacing, "check-in/alice");

    const { container } = render(
      <ProgressRail layout={layout} pacing={pacing} />,
    );

    const rail = screen.getByRole("img", {
      name: "Meeting pacing: 35:00 elapsed of 30:00",
    });
    expect(rail).toBeTruthy();
    expect(container.querySelector('[data-rail-section="check-in"]')).toBeTruthy();
    expect(
      container.querySelector('[data-rail-leaf="check-in/alice"]'),
    ).toBeTruthy();
    expect(
      container.querySelector('[data-rail-fill="check-in/alice"]'),
    ).toBeTruthy();
    expect(container.querySelector('[data-rail-now="true"]')).toBeTruthy();
    expect(container.querySelector('[data-rail-overtime="true"]')).toBeTruthy();
  });
});

function makeRunSnapshot(completed: boolean): RunSnapshotDto {
  return {
    run: {
      id: "run-rt-1",
      templateId: "weekly-sync",
      templateHash: "abc123",
      resolvedTemplateYaml: SAMPLE_YAML,
      startedAt: STARTED_AT,
      durationMinutes: 30,
      activePath: "check-in/alice",
      changeSeq: completed ? 2 : 1,
      createdAt: STARTED_AT,
      updatedAt: STARTED_AT,
    },
    events: completed
      ? [
          {
            id: "ev-1",
            runId: "run-rt-1",
            seq: 1,
            path: "check-in/alice",
            eventType: "activated",
            timestamp: STARTED_AT,
            createdAt: STARTED_AT,
          },
          {
            id: "ev-2",
            runId: "run-rt-1",
            seq: 2,
            path: "check-in/alice",
            eventType: "completed",
            timestamp: STARTED_AT,
            createdAt: STARTED_AT,
          },
        ]
      : [
          {
            id: "ev-1",
            runId: "run-rt-1",
            seq: 1,
            path: "check-in/alice",
            eventType: "activated",
            timestamp: STARTED_AT,
            createdAt: STARTED_AT,
          },
        ],
    notes: [],
    ratings: [],
    serverTime: STARTED_AT,
  };
}

describe("MeetingHudPage and MeetingShareHudPage realtime channel", () => {
  it("refetches on push notification and displays Live in owner view", async () => {
    let completed = false;
    const fakeChannel = createFakeRealtimeChannel({ initialMode: "live" });
    const mockFetch = vi.fn((input: RequestInfo | URL) => {
      const url =
        typeof input === "string"
          ? input
          : input instanceof URL
            ? input.href
            : input.url;
      if (url.endsWith("/realtime-grant")) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              channel: "run.run-rt-1",
              token: "grant-1",
              expiresAt: "2026-12-21T12:00:00.000Z",
              serverTime: STARTED_AT,
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      return Promise.resolve(
        new Response(JSON.stringify(makeRunSnapshot(completed)), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });
    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/run/run-rt-1"]}>
          <Routes>
            <Route
              path="/meet/run/:runId"
              element={
                <MeetingHudPage
                  client={client}
                  watchChannel={fakeChannel.watchChannel}
                />
              }
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Weekly Sync")).toBeTruthy();
    });
    expect(fakeChannel.watchedChannels()).toEqual(["run.run-rt-1"]);
    await waitFor(() => {
      const status = document.querySelector(".hud-sync-status");
      expect(status?.getAttribute("data-sync-status")).toBe("live");
      expect(status?.textContent).toBe("Live");
    });

    const toggle = screen.getByRole("button", { name: "Mark Alice complete" });
    expect(toggle.getAttribute("aria-pressed")).toBe("false");

    completed = true;
    await act(async () => {
      await fakeChannel.emitChange("run.run-rt-1", 2);
    });

    await waitFor(() => {
      expect(
        screen
          .getByRole("button", { name: "Mark Alice incomplete" })
          .getAttribute("aria-pressed"),
      ).toBe("true");
    });
  });

  it("switches share view between Live and Checking every few seconds on fallback", async () => {
    let completed = false;
    const fakeChannel = createFakeRealtimeChannel({ initialMode: "polling" });
    const mockFetch = vi.fn((input: RequestInfo | URL) => {
      const url =
        typeof input === "string"
          ? input
          : input instanceof URL
            ? input.href
            : input.url;
      if (url.endsWith("/realtime-grant")) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              channel: "run.run-rt-1",
              token: "share-grant-1",
              expiresAt: "2026-12-21T12:00:00.000Z",
              serverTime: STARTED_AT,
            }),
            { status: 503, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      return Promise.resolve(
        new Response(JSON.stringify(makeRunSnapshot(completed)), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });
    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/meet/share/tok-123"]}>
          <Routes>
            <Route
              path="/meet/share/:token"
              element={
                <MeetingShareHudPage
                  client={client}
                  watchChannel={fakeChannel.watchChannel}
                />
              }
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Weekly Sync")).toBeTruthy();
    });
    await waitFor(() => {
      const status = document.querySelector(".hud-sync-status");
      expect(status?.getAttribute("data-sync-status")).toBe("polling");
      expect(status?.textContent).toBe("Checking every few seconds");
    });

    // Polling fallback picks up changes
    completed = true;
    await act(async () => {
      await fakeChannel.drop("run.run-rt-1");
    });

    await waitFor(() => {
      expect(
        screen
          .getByRole("button", { name: "Mark Alice incomplete" })
          .getAttribute("aria-pressed"),
      ).toBe("true");
    });

    // Reconnecting transitions cleanly back to Live
    await act(async () => {
      await fakeChannel.reconnect("run.run-rt-1", 3);
    });

    await waitFor(() => {
      const status = document.querySelector(".hud-sync-status");
      expect(status?.getAttribute("data-sync-status")).toBe("live");
      expect(status?.textContent).toBe("Live");
    });
  });
});

const DESKTOP_SUPPORTED_CAPS: PlatformCapabilities = {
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

const DESKTOP_WAYLAND_CAPS: PlatformCapabilities = {
  os: "linux",
  isWayland: true,
  alwaysOnTopSupported: false,
  alwaysOnTopReason: "Wayland restricts always-on-top.",
  positioningSupported: false,
  positioningReason: "Wayland controls window placement.",
  transparencySupported: false,
  transparencyReason: "Compositor transparency unavailable.",
  clickThroughSupported: false,
  clickThroughReason: "Wayland click-through unavailable.",
  shortcutsSupported: false,
  shortcutsReason: "macOS only.",
};

const INITIAL_OVERLAY_SETTINGS: OverlaySettings = {
  backgroundColor: "#0d1117",
  opacity: 100,
  alwaysOnTop: false,
  clickThrough: false,
};

function makeDesktopBridge(
  capabilities: PlatformCapabilities = DESKTOP_SUPPORTED_CAPS,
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
    getDefaultSummaryPath: vi.fn((name: string) =>
      Promise.resolve(`/tmp/${name}`),
    ),
    importMeetingHudFolder: vi.fn(() => Promise.resolve({})),
    getPlatformCapabilities: vi.fn(() => Promise.resolve(capabilities)),
    setAlwaysOnTop: vi.fn(() => Promise.resolve()),
    snapRightQuarter: vi.fn(() => Promise.resolve()),
    setClickThrough: vi.fn(() => Promise.resolve()),
    getOverlaySettings: vi.fn(() => Promise.resolve(INITIAL_OVERLAY_SETTINGS)),
    saveOverlaySettings: vi.fn((next: OverlaySettings) =>
      Promise.resolve(next),
    ),
    resetOverlaySettings: vi.fn(() =>
      Promise.resolve(INITIAL_OVERLAY_SETTINGS),
    ),
    getActionStore: vi.fn(() =>
      Promise.resolve({ allowEverything: false, rules: [] }),
    ),
    saveActionRule: vi.fn(() =>
      Promise.resolve({ allowEverything: false, rules: [] }),
    ),
    deleteActionRule: vi.fn(() =>
      Promise.resolve({ allowEverything: false, rules: [] }),
    ),
    setAllowEverything: vi.fn(() =>
      Promise.resolve({ allowEverything: false, rules: [] }),
    ),
    evaluateAction: vi.fn(() => Promise.resolve("willAsk" as const)),
    runAction: vi.fn(() =>
      Promise.resolve({ exitCode: 0, stdout: "", stderr: "", success: true }),
    ),
    saveSummaryMarkdown: vi.fn(() => Promise.resolve()),
    revealInFileManager: vi.fn(() => Promise.resolve()),
  };
}

function renderDesktopHudPage(desktopBridge: DesktopBridge) {
  const fakeChannel = createFakeRealtimeChannel({ initialMode: "live" });
  const mockFetch = vi.fn((input: RequestInfo | URL) => {
    const url =
      typeof input === "string"
        ? input
        : input instanceof URL
          ? input.href
          : input.url;
    if (url.endsWith("/realtime-grant")) {
      return Promise.resolve(
        new Response(
          JSON.stringify({
            channel: "run.run-rt-1",
            token: "grant-1",
            expiresAt: "2026-12-21T12:00:00.000Z",
            serverTime: STARTED_AT,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    }
    return Promise.resolve(
      new Response(JSON.stringify(makeRunSnapshot(false)), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
  });
  const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/meet/run/run-rt-1"]}>
        <Routes>
          <Route
            path="/meet/run/:runId"
            element={
              <MeetingHudPage
                client={client}
                watchChannel={fakeChannel.watchChannel}
                desktopBridge={desktopBridge}
              />
            }
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("MeetingHudPage desktop overlay integration", () => {
  it("toggles Overlay settings with button and 'o' key, suppresses 'o' in notes, and updates CSS vars", async () => {
    const saveOverlaySettings = vi.fn((next: OverlaySettings) =>
      Promise.resolve(next),
    );
    const bridge = {
      ...makeDesktopBridge(DESKTOP_SUPPORTED_CAPS),
      saveOverlaySettings,
    };
    const { container, unmount } = renderDesktopHudPage(bridge);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Overlay" })).toBeTruthy();
    });
    expect(
      document.documentElement.classList.contains("desktop-hud-transparent"),
    ).toBe(true);

    // Open with button
    fireEvent.click(screen.getByRole("button", { name: "Overlay" }));
    await waitFor(() => {
      expect(screen.getByText("Overlay settings")).toBeTruthy();
    });

    // Update opacity and colour -> live CSS vars + translucent class + saveOverlaySettings
    fireEvent.change(screen.getByLabelText("Background opacity"), {
      target: { value: "50" },
    });
    fireEvent.change(screen.getByLabelText("Background colour hex value"), {
      target: { value: "#112233" },
    });

    const hudRoot = container.querySelector(".hud-root") as HTMLElement;
    expect(hudRoot.classList.contains("hud-root--translucent")).toBe(true);
    expect(hudRoot.style.getPropertyValue("--hud-bg-opacity")).toBe("50");
    expect(hudRoot.style.getPropertyValue("--hud-bg-color")).toBe("#112233");
    expect(saveOverlaySettings).toHaveBeenCalledWith({
      ...INITIAL_OVERLAY_SETTINGS,
      opacity: 50,
    });

    // Close with 'o' key
    fireEvent.keyDown(window, { key: "o" });
    expect(screen.queryByText("Overlay settings")).toBeNull();

    // Suppress 'o' while typing inside Notes textarea
    const notesBox = screen.getByRole("textbox", { name: /Notes/i });
    fireEvent.keyDown(notesBox, { key: "o" });
    expect(screen.queryByText("Overlay settings")).toBeNull();

    // Clean up removes transparent class
    unmount();
    expect(
      document.documentElement.classList.contains("desktop-hud-transparent"),
    ).toBe(false);
  });

  it("disables unsupported overlay controls with Wayland reasons", async () => {
    const bridge = makeDesktopBridge(DESKTOP_WAYLAND_CAPS);
    renderDesktopHudPage(bridge);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Overlay" })).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("button", { name: "Overlay" }));

    await waitFor(() => {
      expect(screen.getByText("Overlay settings")).toBeTruthy();
    });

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

    expect(screen.getByText("Wayland restricts always-on-top.")).toBeTruthy();
    expect(screen.getByText("Wayland controls window placement.")).toBeTruthy();
    expect(screen.getByText("Wayland click-through unavailable.")).toBeTruthy();
  });
});
