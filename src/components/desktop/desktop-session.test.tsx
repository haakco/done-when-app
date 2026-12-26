import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  MeetingHudApiClient,
  loadStoredOwnerToken,
  saveStoredOwnerToken,
} from "../../data/meeting-hud-api";
import {
  clearInMemoryOutboxState,
  listParkedOps,
  listPendingOps,
  queueNote as queueOutboxNote,
} from "../../data/meeting-outbox";
import { setDesktopHost } from "../../lib/app-host";
import { rememberRecent, recentItems } from "../../lib/device";
import { absoluteUrl } from "../../lib/links";
import { parseMeetingYaml } from "../../lib/meeting-hud-core";
import { saveFile } from "../../lib/xlsx";
import { HudView } from "../hud/HudView";
import { DesktopAccountControl } from "./DesktopAccountControl";
import { DesktopActions } from "./DesktopActions";
import { createDesktopBridge, createTauriFetch, type DesktopBridge } from "./desktop-bridge";
import { DesktopSession, useDesktopSession } from "./desktop-session";
import { sendAllPending, syncDesktop } from "./desktop-sync";

const HOST_A = "https://a.example";
const HOST_B = "https://b.example";

interface Shell {
  readonly bridge: DesktopBridge;
  readonly calls: { cmd: string; args: Record<string, unknown> | undefined }[];
  readonly emit: () => void;
}

/** A desktop shell that answers each command from `answers`; an Error answer is refused. */
function fakeShell(answers: Record<string, unknown> = {}): Shell {
  const calls: Shell["calls"] = [];
  let handler: (() => void) | null = null;
  const all: Record<string, unknown> = {
    desktop_get_session: { host: HOST_A, signedIn: true, authAvailable: true, accountKey: "account:sub:1" },
    desktop_sign_out: { status: "signedOut", session: { host: HOST_A, signedIn: false, authAvailable: true } },
    desktop_unassigned_work: { unsent: 0, canAssign: true },
    desktop_claim_unassigned: undefined,
    desktop_local_library: { types: [], runs: [], latestRunId: null, pendingOutboxCount: 0 },
    desktop_sync_now: { flushed: 0, remaining: 0, online: true, lastError: null, latestRunId: null },
    ...answers,
  };
  const bridge = createDesktopBridge({
    invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
      calls.push({ cmd, args });
      const answer = all[cmd];
      return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer as T);
    },
    listen: (_event, next) => {
      handler = next;
      return Promise.resolve(() => {
        handler = null;
      });
    },
  });
  return { bridge, calls, emit: () => handler?.() };
}

function queueNote(runId: string): void {
  queueOutboxNote({
    runId,
    noteId: "n1",
    path: "a/b",
    kind: "item",
    shown: "",
    body: "hello",
  });
}

function clientAnswering(status: number): MeetingHudApiClient {
  return new MeetingHudApiClient({
    ownerToken: "t",
    fetchImpl: () =>
      Promise.resolve(
        new Response(
          JSON.stringify(
            status < 300
              ? { note: { id: "n1", body: "hello", revision: 1 }, changeSeq: 1, serverTime: "2026-12-26T09:00:00.000Z" }
              : { error: "bad", message: "Refused" },
          ),
          { status, headers: { "Content-Type": "application/json" } },
        ),
      ),
  });
}

beforeEach(() => {
  window.localStorage.clear();
  clearInMemoryOutboxState();
  setDesktopHost(HOST_A);
});

afterEach(() => {
  cleanup();
  setDesktopHost(null);
  clearInMemoryOutboxState();
  Reflect.deleteProperty(window, "__TAURI_INTERNALS__");
});

describe("one server at a time", () => {
  it("shares links on the chosen server, not the app's own address", () => {
    expect(absoluteUrl("/meet/share/x")).toBe("https://a.example/meet/share/x");
    setDesktopHost(null);
    expect(absoluteUrl("/meet/share/x")).toBe(`${window.location.origin}/meet/share/x`);
  });

  it("never reads one server's owner link, unsent changes or recent items on another", () => {
    saveStoredOwnerToken("secret-a");
    queueNote("run-a");
    rememberRecent({
      itemUuid: "i",
      kind: "counter",
      name: "A",
      role: "owner",
      path: "/edit/c#secret",
      openedAt: "2026-12-26T09:00:00.000Z",
    });

    setDesktopHost(HOST_B);
    expect(loadStoredOwnerToken()).toBeNull();
    expect(listPendingOps()).toEqual([]);
    expect(recentItems()).toEqual([]);

    setDesktopHost(HOST_A);
    expect(loadStoredOwnerToken()).toBe("secret-a");
    expect(listPendingOps()).toHaveLength(1);
    expect(recentItems()).toHaveLength(1);
  });

  it("names the server each request was made for", async () => {
    const invoke = vi.fn(() => Promise.resolve({ status: 200, contentType: null, body: "" }));
    await createTauriFetch({ invoke: invoke as never })("/api/v1/library");
    expect(invoke).toHaveBeenCalledWith("desktop_api_request", {
      request: expect.objectContaining({ host: HOST_A }) as unknown,
    });
  });
});

describe("desktop sign-in", () => {
  it("signs in through the shell and gives pages an account without a token", async () => {
    const invoke = vi.fn((cmd: string) =>
      Promise.resolve({
        host: HOST_A,
        signedIn: cmd === "desktop_sign_in",
        authAvailable: true,
        accountKey: cmd === "desktop_sign_in" ? "account:sub:1" : null,
      }),
    );
    Object.assign(window, { __TAURI_INTERNALS__: { invoke, transformCallback: () => 1 } });
    const { result } = renderHook(() => useDesktopSession());
    await waitFor(() => {
      expect(result.current?.loading).toBe(false);
    });
    expect(result.current?.account).toBeNull();

    act(() => {
      result.current?.signIn();
    });
    await waitFor(() => {
      expect(result.current?.signedIn).toBe(true);
    });
    expect(invoke).toHaveBeenCalledWith("desktop_sign_in", { ownerToken: null });
    expect(result.current?.account?.key).toBe("https://a.example account:sub:1");
    expect(await result.current?.account?.accessToken()).toBe("");
  });

  it("starts the app again after a change and keeps the page after a failure", async () => {
    const restart = vi.fn();
    const ok = fakeShell({ set_desktop_host: { host: HOST_B, signedIn: false, authAvailable: true } });
    expect(await new DesktopSession(ok.bridge, restart).switchHost(HOST_B)).toBe(true);
    expect(restart).toHaveBeenCalledTimes(1);

    const failing = new DesktopSession(
      fakeShell({ desktop_sign_in: new Error("No browser") }).bridge,
      restart,
    );
    await failing.signIn();
    expect(failing.getState().failure).toBe("No browser");
    expect(restart).toHaveBeenCalledTimes(1);
  });
});

function renderAccount(shell: Shell): void {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <DesktopAccountControl bridge={shell.bridge} />
    </QueryClientProvider>,
  );
}

describe("unsent changes without an account", () => {
  const did = (shell: Shell, name: string) => shell.calls.some(({ cmd }) => cmd === name);
  const waiting = {
    desktop_unassigned_work: { unsent: 2, canAssign: true },
    desktop_claim_unassigned: undefined,
    desktop_sync_now: { flushed: 2, remaining: 0, online: true, lastError: null, latestRunId: null },
  };

  it("are shown, and sent only after the person moves them in", async () => {
    const shell = fakeShell(waiting);
    renderAccount(shell);
    fireEvent.click(await screen.findByRole("button", { name: "2 changes without an account" }));
    expect(screen.getByRole("alertdialog").textContent).toContain("sends them to https://a.example as you");
    fireEvent.click(screen.getByRole("button", { name: "Not now" }));
    expect(did(shell, "desktop_claim_unassigned")).toBe(false);
    expect(did(shell, "desktop_sync_now")).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "2 changes without an account" }));
    fireEvent.click(screen.getByRole("button", { name: "Move 2 changes into my account" }));
    expect((await screen.findByRole("status")).textContent).toBe("Synced 2 changes.");
    expect(did(shell, "desktop_claim_unassigned")).toBe(true);
    expect(screen.queryByRole("button", { name: /without an account/ })).toBeNull();
  });

  it("stay offered when moving them fails", async () => {
    const shell = fakeShell({ ...waiting, desktop_claim_unassigned: new Error("Disk is full") });
    renderAccount(shell);
    fireEvent.click(await screen.findByRole("button", { name: "2 changes without an account" }));
    fireEvent.click(screen.getByRole("button", { name: "Move 2 changes into my account" }));
    expect((await screen.findByRole("alert")).textContent).toBe("Disk is full");
    expect(did(shell, "desktop_sync_now")).toBe(false);
    expect(screen.getByRole("button", { name: "Move 2 changes into my account" })).toBeTruthy();
  });

  it("are not offered while signed out", async () => {
    const shell = fakeShell({
      ...waiting,
      desktop_get_session: { host: HOST_A, signedIn: false, authAvailable: true },
    });
    renderAccount(shell);
    await screen.findByRole("button", { name: "Sign in" });
    expect(did(shell, "desktop_unassigned_work")).toBe(false);
  });
});

describe("signing out with unsent changes", () => {
  it("says what is lost, and discards only when told to", async () => {
    queueNote("run-1");
    const shell = fakeShell();
    renderAccount(shell);
    fireEvent.click(await screen.findByRole("button", { name: "Sign out" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("1 change to your meetings on https://a.example exists only");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(shell.calls.some(({ cmd }) => cmd === "desktop_sign_out")).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete 1 change and sign out" }));
    await waitFor(() => {
      expect(listPendingOps()).toEqual([]);
    });
    expect(shell.calls).toContainEqual({ cmd: "desktop_sign_out", args: { discardUnsent: true } });
  });

  it("keeps the changes when signing out fails", async () => {
    queueNote("run-1");
    const shell = fakeShell({ desktop_sign_out: new Error("Keychain is locked") });
    renderAccount(shell);
    fireEvent.click(await screen.findByRole("button", { name: "Sign out" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete 1 change and sign out" }));
    expect(await screen.findByText("Keychain is locked")).toBeTruthy();
    expect(listPendingOps()).toHaveLength(1);
  });

  it("signs out at once when nothing is waiting", async () => {
    const shell = fakeShell();
    renderAccount(shell);
    fireEvent.click(await screen.findByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("button", { name: "Sign in" })).toBeTruthy();
    expect(shell.calls).toContainEqual({ cmd: "desktop_sign_out", args: { discardUnsent: false } });
  });
});

describe("Sync now", () => {
  it("sends this window's own queue and counts it", async () => {
    queueNote("run-1");
    const client = clientAnswering(200);
    const result = await syncDesktop(fakeShell().bridge, () => sendAllPending(client));
    expect(result).toEqual({ message: "Synced 1 change.", unsent: 0, failed: false });
  });

  it("does not report refused changes as synced", async () => {
    queueNote("run-1");
    const client = clientAnswering(400);
    const result = await syncDesktop(fakeShell().bridge, () => sendAllPending(client));
    expect(listParkedOps()).toHaveLength(1);
    expect(result).toMatchObject({ unsent: 1, failed: true });
    expect(result.message).toContain("refused 1 change");
  });
});

describe("saving files", () => {
  it("writes exports through the shell and says where they went", async () => {
    const invoke = vi.fn(() => Promise.resolve("/Users/me/Downloads/x (2).csv"));
    Object.assign(window, { __TAURI_INTERNALS__: { invoke, transformCallback: () => 1 } });
    expect(await saveFile(new Blob(["ab"]), "x.csv")).toBe("Saved to /Users/me/Downloads/x (2).csv.");
    expect(invoke).toHaveBeenCalledWith("desktop_save_export", { fileName: "x.csv", bytes: [97, 98] });
  });
});

const TEMPLATE = `title: Weekly
durationMinutes: 30
sections:
  - slug: notes
    title: Open Notes
    weight: 1
    kind: machineAction
    command:
      program: open
      args: ["My File.txt"]
`;

const OVERLAY = { backgroundColor: "#0d1117", opacity: 100, alwaysOnTop: false, clickThrough: true };

function renderHud(shell: Shell): void {
  const parsed = parseMeetingYaml(TEMPLATE);
  if (!parsed.ok) throw new Error(JSON.stringify(parsed.errors));
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <HudView
          runId="r"
          template={parsed.template}
          startedAt="2026-12-26T09:00:00.000Z"
          durationMinutes={30}
          nowMs={Date.parse("2026-12-26T09:01:00.000Z")}
          events={[]}
          notes={[]}
          rollCall={{ original: [], present: [], additional: [] }}
          ratings={{}}
          readOnly={false}
          syncStatus={{ kind: "synced", label: "Synced" } as never}
          desktopBridge={shell.bridge}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const CAPABILITIES = {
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

describe("the meeting window", () => {
  it("shows click-through off after the menu shortcut turned it off", async () => {
    const shell = fakeShell({
      get_platform_capabilities: CAPABILITIES,
      get_overlay_settings: OVERLAY,
    });
    renderHud(shell);
    fireEvent.click(await screen.findByRole("button", { name: "Overlay" }));
    const box = await screen.findByLabelText<HTMLInputElement>("Click-through empty area");
    expect(box.checked).toBe(true);
    act(() => {
      shell.emit();
    });
    expect(box.checked).toBe(false);
  });

  it("shows the shell's own wording and keeps the question open when a rule is refused", async () => {
    const shell = fakeShell({
      get_platform_capabilities: CAPABILITIES,
      get_overlay_settings: OVERLAY,
      describe_action: {
        decision: "willAsk",
        displayCommand: 'open "My File.txt"',
      },
      approve_action: new Error("Still blocked by the deny rule `open *`."),
    });
    renderHud(shell);
    fireEvent.click(await screen.findByRole("button", { name: "Run Open Notes" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain('open "My File.txt"');
    fireEvent.click(screen.getByRole("button", { name: "Always allow this" }));
    await waitFor(() => {
      expect(screen.getByRole("dialog").textContent).toContain("Still blocked by the deny rule");
    });
    expect(shell.calls.some(({ cmd }) => cmd === "run_action")).toBe(false);
  });
});

describe("the actions list", () => {
  it("shows a refused change inside the dialog", async () => {
    const spec = { kind: "command", program: "git", args: ["push"] };
    const shell = fakeShell({
      actions_inventory: {
        groups: [
          {
            typeId: "t",
            typeTitle: "Weekly",
            sections: [
              {
                sectionSlug: "s",
                sectionTitle: "Push",
                items: [
                  {
                    typeId: "t",
                    sectionSlug: "s",
                    sectionTitle: "Push",
                    spec,
                    displayCommand: "git push",
                    decision: "blocked",
                  },
                ],
              },
            ],
          },
        ],
        rules: [{ ruleId: "r1", effect: "deny", display: "git push", matchedCount: 1 }],
        allowEverything: false,
        totalActions: 1,
        willAskCount: 0,
        blockedCount: 1,
        allowedCount: 0,
      },
      approve_action: new Error("Still blocked by the deny rule `git *`."),
    });
    const client = new MeetingHudApiClient({ fetchImpl: () => Promise.reject(new TypeError("Offline")) });
    render(<DesktopActions bridge={shell.bridge} client={client} typeIds={[]} onClose={vi.fn()} />);
    fireEvent.click(await screen.findByRole("button", { name: "Allow" }));
    await waitFor(() => {
      expect(screen.getByRole("dialog").textContent).toContain("Still blocked by the deny rule");
    });
    expect(shell.calls).toContainEqual({
      cmd: "approve_action",
      args: expect.objectContaining({ spec }) as unknown,
    });
  });
});
