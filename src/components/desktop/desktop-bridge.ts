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

export interface DesktopBridge {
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
  setAllowEverything(enabled: boolean): Promise<ActionRuleStore>;
  evaluateAction(spec: ActionSpec): Promise<ActionDecision>;
  runAction(
    spec: ActionSpec,
    allowOnce: boolean,
  ): Promise<ActionExecutionResult>;
  saveSummaryMarkdown(path: string, markdown: string): Promise<void>;
  revealInFileManager(path: string): Promise<void>;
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
      return internals.invoke<T>(cmd, args);
    },
  };
}

async function invokeVoid(
  transport: DesktopTransport,
  cmd: string,
  args?: Record<string, unknown>,
): Promise<void> {
  await transport.invoke<unknown>(cmd, args);
}

export function createDesktopBridge(
  transport: DesktopTransport = createWindowTransport(),
): DesktopBridge {
  return {
    getPlatformCapabilities: () =>
      transport.invoke<PlatformCapabilities>("get_platform_capabilities"),
    setAlwaysOnTop: (enabled) =>
      invokeVoid(transport, "set_always_on_top", { enabled }),
    snapRightQuarter: () => invokeVoid(transport, "snap_right_quarter"),
    setClickThrough: (enabled) =>
      invokeVoid(transport, "set_click_through", { enabled }),
    getOverlaySettings: () =>
      transport.invoke<OverlaySettings>("get_overlay_settings"),
    saveOverlaySettings: (settings) =>
      transport.invoke<OverlaySettings>("save_overlay_settings", { settings }),
    resetOverlaySettings: () =>
      transport.invoke<OverlaySettings>("reset_overlay_settings"),
    getActionStore: () => transport.invoke<ActionRuleStore>("get_action_store"),
    saveActionRule: (rule) =>
      transport.invoke<ActionRuleStore>("save_action_rule", { rule }),
    deleteActionRule: (ruleId) =>
      transport.invoke<ActionRuleStore>("delete_action_rule", { ruleId }),
    setAllowEverything: (enabled) =>
      transport.invoke<ActionRuleStore>("set_allow_everything", { enabled }),
    evaluateAction: (spec) =>
      transport.invoke<ActionDecision>("evaluate_action", { spec }),
    runAction: (spec, allowOnce) =>
      transport.invoke<ActionExecutionResult>("run_action", {
        spec,
        allowOnce,
      }),
    saveSummaryMarkdown: (path, markdown) =>
      invokeVoid(transport, "save_summary_markdown", { path, markdown }),
    revealInFileManager: (path) =>
      invokeVoid(transport, "reveal_in_file_manager", { path }),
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
