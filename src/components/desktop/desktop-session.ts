import { useMemo, useSyncExternalStore } from "react";
import type { SessionView } from "../Session";
import {
  getDesktopBridge,
  isTauriDesktop,
  type DesktopBridge,
  type DesktopSessionInfo,
} from "./desktop-bridge";

export interface DesktopSessionState {
  readonly info: DesktopSessionInfo | null;
  readonly pending: boolean;
  readonly failure: string | null;
}

const LOADING: DesktopSessionState = { info: null, pending: false, failure: null };
const NOT_DESKTOP = () => LOADING;
const noSubscribe = () => () => {};

/** Tells the signed-in account from any other used on this computer. */
export function desktopAccountKey(info: DesktopSessionInfo): string {
  return `${info.host} ${info.accountKey ?? "account"}`;
}

/** Loads the app again, so nothing read or typed for one account or server is kept for the next. */
function restartApp(path?: string): void {
  if (!isTauriDesktop()) return;
  if (path !== undefined) window.history.replaceState(null, "", path);
  window.location.reload();
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "The desktop app did not answer.";
}

/** The one sign-in of the desktop app: the native session, whose token stays in the shell. */
export class DesktopSession {
  private state = LOADING;
  private readonly listeners = new Set<() => void>();

  constructor(
    private readonly bridge: DesktopBridge,
    private readonly restart: (path?: string) => void = restartApp,
  ) {}

  readonly getState = (): DesktopSessionState => this.state;

  readonly subscribe = (listener: () => void): (() => void) => {
    if (this.listeners.size === 0) {
      window.addEventListener("online", this.refresh);
      if (this.state.info === null) this.refresh();
    }
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
      if (this.listeners.size === 0) window.removeEventListener("online", this.refresh);
    };
  };

  readonly refresh = (): void => {
    this.bridge.getDesktopSession().then(
      (info) => {
        this.set({ ...this.state, info });
      },
      (error: unknown) => {
        this.set({ ...this.state, failure: messageOf(error) });
      },
    );
  };

  /** Signs in through the system browser. Meetings made signed out join the account afterwards. */
  async signIn(returnTo?: string): Promise<void> {
    await this.change(() => this.bridge.desktopSignIn(), returnTo);
  }

  async signOut(): Promise<boolean> {
    return this.change(async () => {
      const result = await this.bridge.desktopSignOut(false);
      if (result.status === "unsentWork") {
        throw new Error(
          `${result.count} ${result.count === 1 ? "change" : "changes"} made here could not be sent. Sync or discard before signing out.`,
        );
      }
      return result.session;
    });
  }

  /** Signs out although changes were never sent; `discard` removes them once that worked. */
  async signOutAndDiscard(discard: () => void): Promise<boolean> {
    return this.change(async () => {
      const result = await this.bridge.desktopSignOut(true);
      if (result.status !== "signedOut") {
        throw new Error("Could not sign out.");
      }
      discard();
      return result.session;
    });
  }

  async switchHost(host: string): Promise<boolean> {
    const { setDesktopHost } = this.bridge;
    return setDesktopHost ? this.change(() => setDesktopHost(host)) : false;
  }

  private async change(
    action: () => Promise<DesktopSessionInfo>,
    path?: string,
  ): Promise<boolean> {
    if (this.state.pending) return false;
    this.set({ ...this.state, pending: true, failure: null });
    try {
      const info = await action();
      this.set({ info, pending: false, failure: null });
      this.restart(path);
      return true;
    } catch (error) {
      this.set({ ...this.state, pending: false, failure: messageOf(error) });
      return false;
    }
  }

  private set(state: DesktopSessionState): void {
    this.state = state;
    for (const listener of this.listeners) listener();
  }
}

const sessions = new WeakMap<DesktopBridge, DesktopSession>();

export function desktopSessionFor(bridge: DesktopBridge): DesktopSession {
  const existing = sessions.get(bridge);
  if (existing) return existing;
  const created = new DesktopSession(bridge);
  sessions.set(bridge, created);
  return created;
}

export function useDesktopSessionState(session: DesktopSession | null): DesktopSessionState {
  return useSyncExternalStore(
    session?.subscribe ?? noSubscribe,
    session?.getState ?? NOT_DESKTOP,
    NOT_DESKTOP,
  );
}

/** The app's session while it runs in the desktop shell, or null on the web. */
export function useDesktopSession(): SessionView | null {
  const bridge = getDesktopBridge();
  const session = bridge ? desktopSessionFor(bridge) : null;
  const { info, pending, failure } = useDesktopSessionState(session);
  const account = useMemo(() => {
    if (!info?.signedIn) return null;
    // The shell adds the token to each request itself, so the page never holds one.
    const noToken = () => Promise.resolve("");
    return {
      key: desktopAccountKey(info),
      issuer: info.host,
      apiBaseUrl: info.host,
      accessToken: noToken,
      refreshAccessToken: noToken,
      idToken: undefined,
    };
  }, [info]);
  if (!session) return null;
  return {
    available: info === null || info.signedIn || info.authAvailable,
    loading: info === null && failure === null,
    signedIn: account !== null,
    pending,
    failure,
    account,
    signIn: (returnTo) => {
      void session.signIn(returnTo);
    },
    signOut: () => {
      void session.signOut();
    },
  };
}
