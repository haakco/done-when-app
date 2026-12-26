import type { AppWebSocket, AppWebSocketFactory } from "@haakco/custd-sdk";
import type {
  FinishSummary,
  MachineAction,
  RollCallData,
} from "../../lib/meeting-hud-core";
import { getDesktopHost } from "../../lib/app-host";
import { loadStoredOwnerToken } from "../../data/meeting-hud-api";
import { createClientId } from "../hud/hud-helpers";

const CLICK_THROUGH_DISABLED_EVENT = "desktop:click-through-disabled";

export interface PlatformCapabilities {
  readonly os: string;
  readonly isWayland: boolean;
  readonly alwaysOnTopSupported: boolean;
  readonly alwaysOnTopReason: string | null;
  readonly positioningSupported: boolean;
  readonly positioningReason: string | null;
  readonly transparencySupported: boolean;
  readonly transparencyReason: string | null;
  readonly clickThroughSupported: boolean;
  readonly clickThroughReason: string | null;
  readonly shortcutsSupported: boolean;
  readonly shortcutsReason: string | null;
}

export interface OverlaySettings {
  readonly backgroundColor: string;
  readonly opacity: number;
  readonly alwaysOnTop: boolean;
  readonly clickThrough: boolean;
}

export type ActionSpec =
  | { readonly kind: "shortcut"; readonly name: string }
  | {
      readonly kind: "command";
      readonly program: string;
      readonly args: readonly string[];
    };

export type ActionEffect = "allow" | "deny";

export type ActionDecision = "allowedByRule" | "willAsk" | "blocked";

/** What a person needs to see before an action runs, worked out by the desktop shell. */
export interface ActionDescription {
  readonly decision: ActionDecision;
  /** Full command with the program's own path, quoted so every argument is unambiguous. */
  readonly displayCommand: string;
}

/** One action button of a meeting type. */
export interface ActionSource {
  readonly typeId: string;
  readonly typeTitle: string;
  readonly sectionSlug: string;
  readonly sectionTitle: string;
  readonly spec: ActionSpec;
}

export interface ActionInventoryItem {
  readonly typeId: string;
  readonly sectionSlug: string;
  readonly sectionTitle: string;
  readonly spec: ActionSpec;
  readonly displayCommand: string;
  readonly decision: ActionDecision;
}

export interface ActionSectionGroup {
  readonly sectionSlug: string;
  readonly sectionTitle: string;
  readonly items: readonly ActionInventoryItem[];
}

export interface ActionTypeGroup {
  readonly typeId: string;
  readonly typeTitle: string;
  readonly sections: readonly ActionSectionGroup[];
}

export interface ActionRuleSummary {
  readonly ruleId: string;
  readonly effect: ActionEffect;
  readonly display: string;
  readonly matchedCount: number;
}

export interface ActionsInventory {
  readonly groups: readonly ActionTypeGroup[];
  readonly rules: readonly ActionRuleSummary[];
  readonly allowEverything: boolean;
  readonly totalActions: number;
  readonly willAskCount: number;
  readonly blockedCount: number;
  readonly allowedCount: number;
}

export interface ActionExecutionResult {
  readonly exitCode: number | null;
  readonly stdout: string;
  readonly stderr: string;
  readonly success: boolean;
}

export interface DesktopTransport {
  invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T>;
  /** Calls `handler` for each event the shell sends; resolves to a function that stops it. */
  readonly listen?: (event: string, handler: () => void) => Promise<() => void>;
}

interface TauriInternals {
  invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T>;
  transformCallback(handler: () => void): number;
}

function getTauriInternals(): TauriInternals | null {
  if (typeof window === "undefined") {
    return null;
  }
  const candidate = (window as { __TAURI_INTERNALS__?: TauriInternals })
    .__TAURI_INTERNALS__;
  if (candidate && typeof candidate.invoke === "function") {
    return candidate;
  }
  return null;
}

export function isTauriDesktop(): boolean {
  return getTauriInternals() !== null;
}

export interface DesktopSessionInfo {
  readonly host: string;
  readonly signedIn: boolean;
  readonly authAvailable: boolean;
  /** Tells this account from any other on this computer; never a token. */
  readonly accountKey?: string | null;
  /** Why the saved sign-in cannot be used, when signing in again is needed. */
  readonly signInProblem?: string | null;
}

export type DesktopSignOutResult =
  | { readonly status: "signedOut"; readonly session: DesktopSessionInfo }
  | { readonly status: "unsentWork"; readonly count: number };

/** Changes saved on this computer that belong to no recorded account. */
export interface DesktopUnassignedWork {
  readonly unsent: number;
  readonly canAssign: boolean;
}

export interface DesktopApiHeader {
  readonly name: string;
  readonly value: string;
}

export interface DesktopApiRequest {
  /** The server this page was opened for; the shell refuses the request once it uses another. */
  readonly host: string;
  readonly method: string;
  readonly path: string;
  readonly body?: string | null;
  readonly headers: readonly DesktopApiHeader[];
}

export interface DesktopApiResponse {
  readonly status: number;
  readonly contentType: string | null;
  readonly body: string;
}

export interface DesktopImportReport {
  readonly typesImported: number;
  readonly runsImported: number;
  readonly skippedConflicts: readonly {
    readonly item: string;
    readonly reason: string;
  }[];
  readonly failures: readonly {
    readonly item: string;
    readonly error: string;
  }[];
}

export interface DesktopLocalMeetingTypeSummary {
  readonly id: string;
  readonly title: string;
  readonly contentHash: string;
  readonly version: number;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface DesktopLocalMeetingRun {
  readonly id: string;
  readonly templateId: string;
  readonly templateHash: string;
  readonly resolvedTemplateYaml: string;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly activePath?: string | null;
  readonly completedAt?: string | null;
  readonly changeSeq: number;
  readonly finishSummary?: FinishSummary | null;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface DesktopLocalTimingEvent {
  readonly id: string;
  readonly runId: string;
  readonly seq: number;
  readonly path: string;
  readonly eventType: string;
  readonly timestamp: string;
  readonly createdAt: string;
}

export interface DesktopLocalRunNote {
  readonly id: string;
  readonly runId: string;
  readonly path?: string | null;
  readonly kind: string;
  readonly body: string;
  readonly revision: number;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface DesktopLocalRunRollCall {
  readonly runId: string;
  readonly data: RollCallData;
  readonly revision: number;
  readonly updatedAt: string;
}

export interface DesktopLocalRunRating {
  readonly runId: string;
  readonly path: string;
  readonly participant: string;
  readonly score: number;
  readonly updatedAt: string;
}

export interface DesktopLocalRunSnapshot {
  readonly run: DesktopLocalMeetingRun;
  readonly events: readonly DesktopLocalTimingEvent[];
  readonly notes: readonly DesktopLocalRunNote[];
  readonly rollCall: DesktopLocalRunRollCall | null;
  readonly ratings: readonly DesktopLocalRunRating[];
}

export interface DesktopLocalLibrary {
  readonly types: readonly DesktopLocalMeetingTypeSummary[];
  readonly runs: readonly DesktopLocalMeetingRun[];
  readonly latestRunId: string | null;
  readonly pendingOutboxCount: number;
}

export interface DesktopSyncReport {
  readonly flushed: number;
  readonly remaining: number;
  readonly online: boolean;
  readonly lastError: string | null;
  readonly latestRunId: string | null;
}

export interface DesktopBridge {
  getDesktopSession(): Promise<DesktopSessionInfo>;
  readonly setDesktopHost?: (host: string) => Promise<DesktopSessionInfo>;
  desktopSignIn(): Promise<DesktopSessionInfo>;
  desktopSignOut(discardUnsent?: boolean): Promise<DesktopSignOutResult>;
  getUnassignedWork(): Promise<DesktopUnassignedWork>;
  claimUnassignedWork(): Promise<void>;
  desktopApiRequest(request: DesktopApiRequest): Promise<DesktopApiResponse>;
  getDefaultSummaryPath(suggestedFilename: string): Promise<string>;
  importMeetingHudFolder(
    folderPath: string,
    force: boolean,
  ): Promise<DesktopImportReport>;
  getPlatformCapabilities(): Promise<PlatformCapabilities>;
  setAlwaysOnTop(enabled: boolean): Promise<void>;
  snapRightQuarter(): Promise<void>;
  setClickThrough(enabled: boolean): Promise<void>;
  getOverlaySettings(): Promise<OverlaySettings>;
  saveOverlaySettings(settings: OverlaySettings): Promise<OverlaySettings>;
  resetOverlaySettings(): Promise<OverlaySettings>;
  describeAction(spec: ActionSpec): Promise<ActionDescription>;
  getActionsInventory(
    sources: readonly ActionSource[],
    onlyWillAsk: boolean,
  ): Promise<ActionsInventory>;
  approveAction(spec: ActionSpec): Promise<void>;
  blockAction(spec: ActionSpec): Promise<void>;
  deleteActionRule(ruleId: string): Promise<void>;
  setAllowEverything(enabled: boolean, confirmed?: boolean): Promise<void>;
  runAction(
    spec: ActionSpec,
    allowOnce: boolean,
    confirmed?: boolean,
  ): Promise<ActionExecutionResult>;
  /** Resolves to the path written, which gets a number when the name is taken. */
  saveSummaryMarkdown(path: string, markdown: string): Promise<string>;
  revealInFileManager(path: string): Promise<void>;
  readonly onClickThroughDisabled?: (
    handler: () => void,
  ) => Promise<() => void>;
  readonly getLocalLibrary?: () => Promise<DesktopLocalLibrary>;
  readonly getLocalRun?: (
    runId: string,
  ) => Promise<DesktopLocalRunSnapshot | null>;
  readonly syncLocalNow?: (runId?: string) => Promise<DesktopSyncReport>;
}

export interface DesktopBridgeWithLocalSync extends DesktopBridge {
  getActiveHost(): Promise<string>;
  /** Saves a document in the Downloads folder and resolves to the path written. */
  saveExport(fileName: string, bytes: Uint8Array): Promise<string>;
  setDesktopHost(host: string): Promise<DesktopSessionInfo>;
  getLocalLibrary(): Promise<DesktopLocalLibrary>;
  getLocalRun(runId: string): Promise<DesktopLocalRunSnapshot | null>;
  syncLocalNow(runId?: string): Promise<DesktopSyncReport>;
}

/** Normalizes Tauri string rejections and unknown throwables into real Error instances in one place (F92). */
export function normalizeDesktopError(
  err: unknown,
  fallback = "Desktop operation failed.",
): Error {
  if (err instanceof Error) return err;
  if (typeof err === "string") {
    const trimmed = err.trim();
    return new Error(trimmed.length > 0 ? trimmed : fallback);
  }
  if (
    typeof err === "object" &&
    err !== null &&
    "message" in err &&
    typeof (err as { message?: unknown }).message === "string"
  ) {
    const trimmed = (err as { message: string }).message.trim();
    return new Error(trimmed.length > 0 ? trimmed : fallback);
  }
  return new Error(fallback);
}

function invokeNormalized<T>(
  transport: DesktopTransport,
  cmd: string,
  args?: Record<string, unknown>,
): Promise<T> {
  return transport.invoke<T>(cmd, args).catch((err: unknown) => {
    throw normalizeDesktopError(err);
  });
}

function createWindowTransport(): DesktopTransport {
  return {
    invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
      const internals = getTauriInternals();
      if (!internals) {
        return Promise.reject(
          new Error("Tauri desktop runtime is not available."),
        );
      }
      return internals.invoke<T>(cmd, args).catch((err: unknown) => {
        throw normalizeDesktopError(err);
      });
    },
    async listen(event, handler): Promise<() => void> {
      const internals = getTauriInternals();
      if (!internals) {
        throw new Error("Tauri desktop runtime is not available.");
      }
      const eventId = await internals.invoke<number>("plugin:event|listen", {
        event,
        target: { kind: "Any" },
        handler: internals.transformCallback(handler),
      });
      return () => {
        void internals
          .invoke("plugin:event|unlisten", { event, eventId })
          .catch(() => undefined);
      };
    },
  };
}

/** While nobody is signed in, work on this computer belongs to the page's owner link. */
function ownerArgs(): { readonly ownerToken: string | null } {
  return { ownerToken: loadStoredOwnerToken() };
}

async function invokeVoid(
  transport: DesktopTransport,
  cmd: string,
  args?: Record<string, unknown>,
): Promise<void> {
  await invokeNormalized<unknown>(transport, cmd, args);
}

export function createDesktopBridge(
  transport: DesktopTransport = createWindowTransport(),
): DesktopBridgeWithLocalSync {
  const { listen } = transport;
  return {
    getActiveHost: () => invokeNormalized<string>(transport, "desktop_active_host"),
    getDesktopSession: () =>
      invokeNormalized<DesktopSessionInfo>(transport, "desktop_get_session"),
    setDesktopHost: (host) =>
      invokeNormalized<DesktopSessionInfo>(transport, "set_desktop_host", {
        host,
      }),
    desktopSignIn: () =>
      invokeNormalized<DesktopSessionInfo>(
        transport,
        "desktop_sign_in",
        ownerArgs(),
      ),
    desktopSignOut: (discardUnsent = false) =>
      invokeNormalized<DesktopSignOutResult>(transport, "desktop_sign_out", {
        discardUnsent,
      }),
    getUnassignedWork: () =>
      invokeNormalized<DesktopUnassignedWork>(
        transport,
        "desktop_unassigned_work",
        ownerArgs(),
      ),
    claimUnassignedWork: () =>
      invokeVoid(transport, "desktop_claim_unassigned", ownerArgs()),
    desktopApiRequest: (request) =>
      invokeNormalized<DesktopApiResponse>(transport, "desktop_api_request", {
        request,
      }),
    getDefaultSummaryPath: (suggestedFilename) =>
      invokeNormalized<string>(transport, "desktop_default_summary_path", {
        suggestedFilename,
      }),
    importMeetingHudFolder: (folderPath, force) =>
      invokeNormalized<DesktopImportReport>(
        transport,
        "desktop_import_workspace",
        { folderPath, force, ...ownerArgs() },
      ),
    getPlatformCapabilities: () =>
      invokeNormalized<PlatformCapabilities>(
        transport,
        "get_platform_capabilities",
      ),
    setAlwaysOnTop: (enabled) =>
      invokeVoid(transport, "set_always_on_top", { enabled }),
    snapRightQuarter: () => invokeVoid(transport, "snap_right_quarter"),
    setClickThrough: (enabled) =>
      invokeVoid(transport, "set_click_through", { enabled }),
    getOverlaySettings: () =>
      invokeNormalized<OverlaySettings>(transport, "get_overlay_settings"),
    saveOverlaySettings: (settings) =>
      invokeNormalized<OverlaySettings>(transport, "save_overlay_settings", {
        settings,
      }),
    resetOverlaySettings: () =>
      invokeNormalized<OverlaySettings>(transport, "reset_overlay_settings"),
    describeAction: (spec) =>
      invokeNormalized<ActionDescription>(transport, "describe_action", {
        spec,
      }),
    getActionsInventory: (sources, onlyWillAsk) =>
      invokeNormalized<ActionsInventory>(transport, "actions_inventory", {
        sources,
        onlyWillAsk,
      }),
    approveAction: (spec) =>
      invokeVoid(transport, "approve_action", {
        ruleId: createClientId(),
        spec,
      }),
    blockAction: (spec) =>
      invokeVoid(transport, "block_action", {
        ruleId: createClientId(),
        spec,
      }),
    deleteActionRule: (ruleId) =>
      invokeVoid(transport, "delete_action_rule", { ruleId }),
    setAllowEverything: (enabled, confirmed = enabled) =>
      invokeVoid(transport, "set_allow_everything", { enabled, confirmed }),
    runAction: (spec, allowOnce, confirmed = allowOnce) =>
      invokeNormalized<ActionExecutionResult>(transport, "run_action", {
        spec,
        allowOnce,
        confirmed,
      }),
    saveSummaryMarkdown: (path, markdown) =>
      invokeNormalized<string>(transport, "save_summary_markdown", {
        path,
        markdown,
      }),
    saveExport: (fileName, bytes) =>
      invokeNormalized<string>(transport, "desktop_save_export", {
        fileName,
        bytes: Array.from(bytes),
      }),
    revealInFileManager: (path) =>
      invokeVoid(transport, "reveal_in_file_manager", { path }),
    getLocalLibrary: () =>
      invokeNormalized<DesktopLocalLibrary>(
        transport,
        "desktop_local_library",
        ownerArgs(),
      ),
    getLocalRun: (runId) =>
      invokeNormalized<DesktopLocalRunSnapshot | null>(
        transport,
        "desktop_local_run",
        { runId, ...ownerArgs() },
      ),
    syncLocalNow: (runId) =>
      invokeNormalized<DesktopSyncReport>(
        transport,
        "desktop_sync_now",
        { runId: runId ?? null, ...ownerArgs() },
      ),
    ...(listen
      ? {
          onClickThroughDisabled: (handler: () => void) =>
            listen(CLICK_THROUGH_DISABLED_EVENT, handler),
        }
      : {}),
  };
}

let sharedBridge: DesktopBridgeWithLocalSync | null = null;

/** The desktop shell, or null on the web. One object, so everything shares one sign-in state. */
export function getDesktopBridge(): DesktopBridgeWithLocalSync | null {
  if (!isTauriDesktop()) return null;
  sharedBridge ??= createDesktopBridge();
  return sharedBridge;
}

function isProxiedPath(pathname: string): boolean {
  return (
    pathname.startsWith("/api/") ||
    pathname.startsWith("/.well-known/custd.json")
  );
}

function resolveProxiedPath(input: RequestInfo | URL): string | null {
  const raw =
    typeof input === "string"
      ? input
      : input instanceof URL
        ? input.href
        : input.url;

  if (raw.startsWith("/")) {
    if (raw.startsWith("//")) return null;
    try {
      const parsed = new URL(raw, "http://localhost");
      return isProxiedPath(parsed.pathname)
        ? `${parsed.pathname}${parsed.search}`
        : null;
    } catch {
      return null;
    }
  }

  const origin =
    typeof window !== "undefined" ? window.location.origin : null;
  if (!origin) return null;
  try {
    const parsed = new URL(raw);
    if (parsed.origin !== origin) return null;
    return isProxiedPath(parsed.pathname)
      ? `${parsed.pathname}${parsed.search}`
      : null;
  } catch {
    return null;
  }
}

function collectHeaders(
  input: RequestInfo | URL,
  init?: RequestInit,
): DesktopApiHeader[] {
  const merged = new Headers(
    input instanceof Request ? input.headers : undefined,
  );
  if (init?.headers) {
    new Headers(init.headers).forEach((value, name) => {
      merged.set(name, value);
    });
  }
  const headers: DesktopApiHeader[] = [];
  merged.forEach((value, name) => {
    headers.push({ name, value });
  });
  return headers;
}

export function createTauriFetch(
  transport: DesktopTransport = createWindowTransport(),
): typeof fetch {
  return async (
    input: RequestInfo | URL,
    init?: RequestInit,
  ): Promise<Response> => {
    const proxiedPath = resolveProxiedPath(input);
    if (proxiedPath === null) {
      return globalThis.fetch(input, init);
    }

    const method = (
      init?.method ?? (input instanceof Request ? input.method : "GET")
    ).toUpperCase();
    const headers = collectHeaders(input, init);

    let body: string | null = null;
    if (typeof init?.body === "string") {
      body = init.body;
    } else if (
      init?.body === undefined &&
      input instanceof Request &&
      method !== "GET" &&
      method !== "HEAD"
    ) {
      const text = await input.clone().text();
      body = text.length > 0 ? text : null;
    }

    const request: DesktopApiRequest = {
      host: getDesktopHost() ?? "",
      method,
      path: proxiedPath,
      body,
      headers,
    };
    const res = await invokeNormalized<DesktopApiResponse>(
      transport,
      "desktop_api_request",
      { request },
    );
    const responseBody =
      res.status === 204 || res.status === 304 || method === "HEAD"
        ? null
        : res.body;
    const responseHeaders: Record<string, string> = {};
    if (res.contentType) {
      responseHeaders["Content-Type"] = res.contentType;
    }
    return new Response(responseBody, {
      status: res.status,
      headers: responseHeaders,
    });
  };
}

export type DesktopWebSocketLike = AppWebSocket | WebSocket;

export type DesktopWebSocketConstructor = new (url: string) => DesktopWebSocketLike;

export function createDesktopWebSocketFactory(
  WebSocketCtor: DesktopWebSocketConstructor | null | undefined = typeof WebSocket === "function"
    ? WebSocket
    : undefined,
): AppWebSocketFactory | null {
  if (typeof WebSocketCtor !== "function") {
    return null;
  }
  return (url: string): AppWebSocket => {
    const ws = new WebSocketCtor(url);
    let onopen: AppWebSocket["onopen"] = null;
    let onmessage: AppWebSocket["onmessage"] = null;
    let onclose: AppWebSocket["onclose"] = null;
    let onerror: AppWebSocket["onerror"] = null;
    ws.onopen = (ev: unknown) => {
      onopen?.(ev);
    };
    ws.onmessage = (ev: { data: unknown }) => {
      onmessage?.({ data: ev.data });
    };
    ws.onclose = (ev: { code: number }) => {
      onclose?.({ code: ev.code });
    };
    ws.onerror = (ev: unknown) => {
      onerror?.(ev);
    };
    return {
      get readyState() {
        return ws.readyState;
      },
      get onopen() {
        return onopen;
      },
      set onopen(handler) {
        onopen = handler;
      },
      get onmessage() {
        return onmessage;
      },
      set onmessage(handler) {
        onmessage = handler;
      },
      get onclose() {
        return onclose;
      },
      set onclose(handler) {
        onclose = handler;
      },
      get onerror() {
        return onerror;
      },
      set onerror(handler) {
        onerror = handler;
      },
      send: (data: string) => {
        ws.send(data);
      },
      close: (code?: number, reason?: string) => {
        ws.close(code, reason);
      },
    };
  };
}

export function formatOverlayBackground(
  backgroundColor: string,
  opacity: number,
): string {
  const clamped = Math.max(0, Math.min(100, Math.round(opacity)));
  return `color-mix(in srgb, ${backgroundColor} ${clamped}%, transparent)`;
}

export function machineActionToSpec(action: MachineAction): ActionSpec {
  if ("shortcut" in action) {
    return { kind: "shortcut", name: action.shortcut };
  }
  return {
    kind: "command",
    program: action.command.program,
    args: action.command.args,
  };
}
