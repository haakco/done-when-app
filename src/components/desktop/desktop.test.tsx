import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import {
  createDesktopBridge,
  isTauriDesktop,
  type ActionRuleStore,
  type ActionsInventory,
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
