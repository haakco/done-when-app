import type { AppWebSocket, AppWebSocketFactory } from "@haakco/custd-sdk";
import type {
  FinishSummary,
  MachineAction,
  RollCallData,
} from "../../lib/meeting-hud-core";

export const CLICK_THROUGH_DISABLED_EVENT = "desktop:click-through-disabled";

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

export type ActionPattern =
  | { readonly kind: "shortcut"; readonly pattern: string }
  | {
      readonly kind: "command";
      readonly program: string;
      readonly argPatterns: readonly string[];
    };

export interface ActionRule {
  readonly id: string;
  readonly effect: ActionEffect;
  readonly pattern: ActionPattern;
}

export interface ActionRuleStore {
  readonly allowEverything: boolean;
  readonly rules: readonly ActionRule[];
}

export interface ActionInventoryItem {
  readonly typeId: string;
  readonly sectionSlug: string;
  readonly sectionTitle: string;
  readonly label: string;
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

export interface ActionRuleCoverage {
  readonly ruleId: string;
  readonly matchedCount: number;
}

export interface ActionsInventory {
  readonly groups: readonly ActionTypeGroup[];
  readonly ruleCoverage: readonly ActionRuleCoverage[];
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
}

interface TauriInternals {
  invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T>;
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
}

export interface DesktopApiHeader {
  readonly name: string;
  readonly value: string;
}

export interface DesktopApiRequest {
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
  readonly typesImported?: number;
  readonly typesSkipped?: number;
  readonly runsImported?: number;
  readonly runsSkipped?: number;
  readonly eventsImported?: number;
  readonly notesImported?: number;
  readonly ratingsImported?: number;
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
  desktopSignOut(): Promise<DesktopSessionInfo>;
  desktopApiRequest(request: DesktopApiRequest): Promise<DesktopApiResponse>;
  getDefaultSummaryPath(suggestedFilename: string): Promise<string>;
  importMeetingHudFolder(folderPath: string): Promise<DesktopImportReport>;
  getPlatformCapabilities(): Promise<PlatformCapabilities>;
  setAlwaysOnTop(enabled: boolean): Promise<void>;
  snapRightQuarter(): Promise<void>;
  setClickThrough(enabled: boolean): Promise<void>;
  getOverlaySettings(): Promise<OverlaySettings>;
  saveOverlaySettings(settings: OverlaySettings): Promise<OverlaySettings>;
  resetOverlaySettings(): Promise<OverlaySettings>;
  getActionStore(): Promise<ActionRuleStore>;
  saveActionRule(rule: ActionRule): Promise<ActionRuleStore>;
  deleteActionRule(ruleId: string): Promise<ActionRuleStore>;
  setAllowEverything(
    enabled: boolean,
    confirmed?: boolean,
  ): Promise<ActionRuleStore>;
  evaluateAction(spec: ActionSpec): Promise<ActionDecision>;
  runAction(
    spec: ActionSpec,
    allowOnce: boolean,
    confirmed?: boolean,
  ): Promise<ActionExecutionResult>;
  saveSummaryMarkdown(path: string, markdown: string): Promise<void>;
  revealInFileManager(path: string): Promise<void>;
  readonly getLocalLibrary?: () => Promise<DesktopLocalLibrary>;
  readonly getLocalRun?: (
    runId: string,
  ) => Promise<DesktopLocalRunSnapshot | null>;
  readonly syncLocalNow?: (runId?: string) => Promise<DesktopSyncReport>;
}

export interface DesktopBridgeWithLocalSync extends DesktopBridge {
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
  };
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
  return {
    getDesktopSession: () =>
      invokeNormalized<DesktopSessionInfo>(transport, "desktop_get_session"),
    setDesktopHost: (host) =>
      invokeNormalized<DesktopSessionInfo>(transport, "set_desktop_host", {
        host,
      }),
    desktopSignIn: () =>
      invokeNormalized<DesktopSessionInfo>(transport, "desktop_sign_in"),
    desktopSignOut: () =>
      invokeNormalized<DesktopSessionInfo>(transport, "desktop_sign_out"),
    desktopApiRequest: (request) =>
      invokeNormalized<DesktopApiResponse>(transport, "desktop_api_request", {
        request,
      }),
    getDefaultSummaryPath: (suggestedFilename) =>
      invokeNormalized<string>(transport, "desktop_default_summary_path", {
        suggestedFilename,
      }),
    importMeetingHudFolder: (folderPath) =>
      invokeNormalized<DesktopImportReport>(
        transport,
        "desktop_import_workspace",
        {
          folderPath,
        },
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
    getActionStore: () =>
      invokeNormalized<ActionRuleStore>(transport, "get_action_store"),
    saveActionRule: (rule) =>
      invokeNormalized<ActionRuleStore>(transport, "save_action_rule", {
        rule,
      }),
    deleteActionRule: (ruleId) =>
      invokeNormalized<ActionRuleStore>(transport, "delete_action_rule", {
        ruleId,
      }),
    setAllowEverything: (enabled, confirmed = enabled) =>
      invokeNormalized<ActionRuleStore>(transport, "set_allow_everything", {
        enabled,
        confirmed,
      }),
    evaluateAction: (spec) =>
      invokeNormalized<ActionDecision>(transport, "evaluate_action", { spec }),
    runAction: (spec, allowOnce, confirmed = allowOnce) =>
      invokeNormalized<ActionExecutionResult>(transport, "run_action", {
        spec,
        allowOnce,
        confirmed,
      }),
    saveSummaryMarkdown: (path, markdown) =>
      invokeVoid(transport, "save_summary_markdown", { path, markdown }),
    revealInFileManager: (path) =>
      invokeVoid(transport, "reveal_in_file_manager", { path }),
    getLocalLibrary: () =>
      invokeNormalized<DesktopLocalLibrary>(transport, "desktop_local_library"),
    getLocalRun: (runId) =>
      invokeNormalized<DesktopLocalRunSnapshot | null>(
        transport,
        "desktop_local_run",
        {
          runId,
        },
      ),
    syncLocalNow: (runId) =>
      invokeNormalized<DesktopSyncReport>(
        transport,
        "desktop_sync_now",
        runId !== undefined ? { runId } : {},
      ),
  };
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

export function formatPatternLabel(pattern: ActionPattern): string {
  if (pattern.kind === "shortcut") {
    return `shortcut: ${pattern.pattern}`;
  }
  return pattern.argPatterns.length > 0
    ? `${pattern.program} ${pattern.argPatterns.join(" ")}`
    : pattern.program;
}

export function suggestWildcardPattern(spec: ActionSpec): string {
  if (spec.kind === "shortcut") {
    const firstWord = spec.name.trim().split(/\s+/)[0] ?? "";
    return firstWord ? `shortcut: ${firstWord} *` : `shortcut: ${spec.name}`;
  }
  return `${spec.program} *`;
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

export function formatActionSpec(spec: ActionSpec): string {
  if (spec.kind === "shortcut") {
    return `shortcut: ${spec.name}`;
  }
  return spec.args.length > 0
    ? `${spec.program} ${spec.args.join(" ")}`
    : spec.program;
}

export function exactPatternForSpec(spec: ActionSpec): ActionPattern {
  if (spec.kind === "shortcut") {
    return { kind: "shortcut", pattern: spec.name };
  }
  return {
    kind: "command",
    program: spec.program,
    argPatterns: [...spec.args],
  };
}

export function parseActionPatternInput(input: string): ActionPattern | null {
  const trimmed = input.trim();
  if (!trimmed) return null;
  if (trimmed.toLowerCase().startsWith("shortcut:")) {
    const pattern = trimmed.slice("shortcut:".length).trim();
    return pattern ? { kind: "shortcut", pattern } : null;
  }
  const parts = trimmed.split(/\s+/).filter(Boolean);
  const program = parts[0];
  if (!program) return null;
  return {
    kind: "command",
    program,
    argPatterns: parts.slice(1),
  };
}

function wildcardMatch(pattern: string, text: string): boolean {
  if (pattern === "*") return true;
  if (!pattern.includes("*")) return pattern === text;
  const escaped = pattern
    .split("*")
    .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
    .join(".*");
  return new RegExp(`^${escaped}$`).test(text);
}

function matchArgs(
  argPatterns: readonly string[],
  args: readonly string[],
): boolean {
  if (argPatterns.length === 0) return args.length === 0;
  let pi = 0;
  let ai = 0;
  while (pi < argPatterns.length && ai < args.length) {
    const pat = argPatterns[pi] ?? "";
    const arg = args[ai] ?? "";
    if (pat === "*" && pi === argPatterns.length - 1) return true;
    if (!wildcardMatch(pat, arg)) return false;
    pi += 1;
    ai += 1;
  }
  return (
    pi === argPatterns.length && ai === args.length
  ) || (pi === argPatterns.length - 1 && argPatterns[pi] === "*" && ai === args.length);
}

function patternMatchesSpec(pattern: ActionPattern, spec: ActionSpec): boolean {
  if (pattern.kind === "shortcut" && spec.kind === "shortcut") {
    return wildcardMatch(pattern.pattern, spec.name);
  }
  if (pattern.kind === "command" && spec.kind === "command") {
    return (
      wildcardMatch(pattern.program, spec.program) &&
      matchArgs(pattern.argPatterns, spec.args)
    );
  }
  return false;
}

export function evaluateActionWithStore(
  spec: ActionSpec,
  store: ActionRuleStore,
): ActionDecision {
  let allowed = false;
  for (const rule of store.rules) {
    if (!patternMatchesSpec(rule.pattern, spec)) continue;
    if (rule.effect === "deny") return "blocked";
    allowed = true;
  }
  return allowed || store.allowEverything ? "allowedByRule" : "willAsk";
}

export interface ActionInventorySource {
  readonly typeId: string;
  readonly typeTitle: string;
  readonly sections: readonly {
    readonly slug: string;
    readonly title: string;
    readonly machineAction?: MachineAction | undefined;
  }[];
}

export function buildActionsInventory(
  sources: readonly ActionInventorySource[],
  store: ActionRuleStore,
  onlyWillAsk: boolean,
): ActionsInventory {
  const allItems: ActionInventoryItem[] = [];
  const groups: ActionTypeGroup[] = [];
  let totalActions = 0;
  let willAskCount = 0;
  let blockedCount = 0;
  let allowedCount = 0;

  for (const source of sources) {
    const sections: ActionSectionGroup[] = [];
    for (const section of source.sections) {
      if (!section.machineAction) continue;
      const spec = machineActionToSpec(section.machineAction);
      const decision = evaluateActionWithStore(spec, store);
      const item: ActionInventoryItem = {
        typeId: source.typeId,
        sectionSlug: section.slug,
        sectionTitle: section.title,
        label: section.title,
        spec,
        displayCommand: formatActionSpec(spec),
        decision,
      };
      allItems.push(item);
      totalActions += 1;
      if (decision === "willAsk") willAskCount += 1;
      else if (decision === "blocked") blockedCount += 1;
      else allowedCount += 1;

      if (onlyWillAsk && decision !== "willAsk") continue;
      sections.push({
        sectionSlug: section.slug,
        sectionTitle: section.title,
        items: [item],
      });
    }
    if (sections.length > 0) {
      groups.push({
        typeId: source.typeId,
        typeTitle: source.typeTitle,
        sections,
      });
    }
  }

  const ruleCoverage: ActionRuleCoverage[] = store.rules.map((rule) => ({
    ruleId: rule.id,
    matchedCount: allItems.filter((item) =>
      patternMatchesSpec(rule.pattern, item.spec),
    ).length,
  }));

  return {
    groups,
    ruleCoverage,
    totalActions,
    willAskCount,
    blockedCount,
    allowedCount,
  };
}

function asStrictRecord(
  value: unknown,
  label: string,
  allowedKeys: readonly string[],
): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`${label} must be a JSON object`);
  }
  const record = value as Record<string, unknown>;
  const allowed = new Set(allowedKeys);
  for (const key of Object.keys(record)) {
    if (!allowed.has(key)) {
      throw new Error(`Unknown field "${key}" in ${label}`);
    }
  }
  return record;
}

function asString(value: unknown, label: string): string {
  if (typeof value !== "string") {
    throw new Error(`${label} must be a string`);
  }
  return value;
}

function asStringArray(value: unknown, label: string): readonly string[] {
  if (!Array.isArray(value) || value.some((item) => typeof item !== "string")) {
    throw new Error(`${label} must be an array of strings`);
  }
  return value as readonly string[];
}

function asBoolean(value: unknown, label: string): boolean {
  if (typeof value !== "boolean") {
    throw new Error(`${label} must be a boolean`);
  }
  return value;
}

export function parseActionSpecWire(value: unknown): ActionSpec {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error("ActionSpec must be a JSON object");
  }
  const kind = (value as Record<string, unknown>)["kind"];
  if (kind === "shortcut") {
    const rec = asStrictRecord(value, "ActionSpec.shortcut", ["kind", "name"]);
    return { kind: "shortcut", name: asString(rec["name"], "ActionSpec.name") };
  }
  if (kind === "command") {
    const rec = asStrictRecord(value, "ActionSpec.command", [
      "kind",
      "program",
      "args",
    ]);
    return {
      kind: "command",
      program: asString(rec["program"], "ActionSpec.program"),
      args: asStringArray(rec["args"], "ActionSpec.args"),
    };
  }
  throw new Error(`Unknown ActionSpec kind: ${String(kind)}`);
}

export function parseActionPatternWire(value: unknown): ActionPattern {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error("ActionPattern must be a JSON object");
  }
  const kind = (value as Record<string, unknown>)["kind"];
  if (kind === "shortcut") {
    const rec = asStrictRecord(value, "ActionPattern.shortcut", [
      "kind",
      "pattern",
    ]);
    return {
      kind: "shortcut",
      pattern: asString(rec["pattern"], "ActionPattern.pattern"),
    };
  }
  if (kind === "command") {
    const rec = asStrictRecord(value, "ActionPattern.command", [
      "kind",
      "program",
      "argPatterns",
    ]);
    return {
      kind: "command",
      program: asString(rec["program"], "ActionPattern.program"),
      argPatterns:
        rec["argPatterns"] === undefined
          ? []
          : asStringArray(rec["argPatterns"], "ActionPattern.argPatterns"),
    };
  }
  throw new Error(`Unknown ActionPattern kind: ${String(kind)}`);
}

export function parseActionRuleWire(value: unknown): ActionRule {
  const rec = asStrictRecord(value, "ActionRule", ["id", "effect", "pattern"]);
  const effect = rec["effect"];
  if (effect !== "allow" && effect !== "deny") {
    throw new Error(`Unknown ActionRule effect: ${String(effect)}`);
  }
  return {
    id: asString(rec["id"], "ActionRule.id"),
    effect,
    pattern: parseActionPatternWire(rec["pattern"]),
  };
}

export function parseActionRuleStoreWire(value: unknown): ActionRuleStore {
  const rec = asStrictRecord(value, "ActionRuleStore", [
    "allowEverything",
    "rules",
  ]);
  const rawRules = rec["rules"] ?? [];
  if (!Array.isArray(rawRules)) {
    throw new Error("ActionRuleStore.rules must be an array");
  }
  return {
    allowEverything:
      rec["allowEverything"] === undefined
        ? false
        : asBoolean(rec["allowEverything"], "ActionRuleStore.allowEverything"),
    rules: rawRules.map((rule) => parseActionRuleWire(rule)),
  };
}

export function parseOverlaySettingsWire(value: unknown): OverlaySettings {
  const rec = asStrictRecord(value, "OverlaySettings", [
    "backgroundColor",
    "opacity",
    "alwaysOnTop",
    "clickThrough",
  ]);
  const opacity = rec["opacity"];
  if (typeof opacity !== "number" || !Number.isInteger(opacity)) {
    throw new Error("OverlaySettings.opacity must be an integer");
  }
  return {
    backgroundColor: asString(
      rec["backgroundColor"],
      "OverlaySettings.backgroundColor",
    ),
    opacity,
    alwaysOnTop: asBoolean(rec["alwaysOnTop"], "OverlaySettings.alwaysOnTop"),
    clickThrough: asBoolean(
      rec["clickThrough"],
      "OverlaySettings.clickThrough",
    ),
  };
}
