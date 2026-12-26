import type { BrowserSignIn, SignInState } from "@haakco/custd-sdk";
import { SIGN_IN_ERROR_CODES, SIGN_IN_STATUSES } from "@haakco/custd-sdk";
import { useCallback, useMemo, useSyncExternalStore } from "react";
import { useDoneWhen } from "../data";
import { useDesktopSession } from "./desktop/desktop-session";

export type SessionView = {
  /** False when this app has sign-in turned off. */
  available: boolean;
  /** True while hosted-app discovery or sign-in restoration is still settling. */
  loading: boolean;
  signedIn: boolean;
  pending: boolean;
  failure: string | null;
  /** What the account controls need; null when signed out or sign-in is off. */
  account: SessionAccount | null;
  signIn: (returnTo?: string) => void;
  signOut: () => void;
};

export type SessionAccount = {
  /** Tells this account from any other that signs in on the same browser. */
  key: string;
  issuer: string;
  /** The Custd API the signed-in person's profile is read from. */
  apiBaseUrl: string;
  /** A current access token, refreshed first when it is about to expire. */
  accessToken: () => Promise<string>;
  /** Forces a token refresh (e.g. after a 401 response). */
  refreshAccessToken: () => Promise<string>;
  /** The sign-in ID token, whose verified email the account menu shows. */
  idToken: string | undefined;
};

/** Refresh this long before expiry, so the issuer never receives a token that lapses in flight. */
const ACCESS_TOKEN_MARGIN_MS = 30_000;

const SIGNED_OUT: SignInState = { status: SIGN_IN_STATUSES.signedOut };
const noSubscribe = () => () => {};

function here(): string {
  return `${window.location.pathname}${window.location.search}${window.location.hash}`;
}

function failureMessage(state: SignInState): string | null {
  if (state.status !== SIGN_IN_STATUSES.error) return null;
  switch (state.error.code) {
    case SIGN_IN_ERROR_CODES.issuerMismatch:
      return "Done When couldn’t verify its sign-in service. You can still open existing items from their links.";
    case SIGN_IN_ERROR_CODES.missingPendingSignIn:
    case SIGN_IN_ERROR_CODES.stateMismatch:
      return "Start sign-in again and finish it in the same browser tab.";
    default:
      return "Try signing in again from My items.";
  }
}

function accountKey(issuer: string, idToken: string | undefined): string {
  const payload = idToken?.split(".")[1];
  if (!payload) return issuer;
  const claims = JSON.parse(atob(payload.replace(/-/g, "+").replace(/_/g, "/"))) as { sub?: string };
  return `${issuer} ${claims.sub ?? ""}`;
}

function sessionAccount(client: BrowserSignIn, issuer: string, apiBaseUrl: string): SessionAccount {
  return {
    key: accountKey(issuer, client.currentSession()?.idToken),
    issuer,
    apiBaseUrl,
    idToken: client.currentSession()?.idToken,
    accessToken: async () => {
      const current = client.currentSession();
      if (current && current.expiresAtMs - ACCESS_TOKEN_MARGIN_MS > Date.now()) return current.accessToken;
      return (await client.refreshSession()).accessToken;
    },
    refreshAccessToken: async () => (await client.refreshSession()).accessToken,
  };
}

/** The signed-in state, or a signed-out one when sign-in is unavailable. */
export function useSession(): SessionView {
  const desktop = useDesktopSession();
  const state = useDoneWhen();
  const client: BrowserSignIn | null = state.status === "ready" ? state.signIn : null;
  const subscribe = useCallback((listener: () => void) => (client ? client.subscribe(listener) : noSubscribe()), [client]);
  const getState = useCallback(() => (client ? client.getState() : SIGNED_OUT), [client]);
  const signInState = useSyncExternalStore(subscribe, getState, getState);
  const issuer = state.status === "ready" ? state.app.discovery.signIn?.issuer : undefined;
  const apiBaseUrl = state.status === "ready" ? state.app.discovery.apiBaseUrl : "";
  const signedIn = signInState.status === SIGN_IN_STATUSES.signedIn;
  // Kept stable across renders so the account menu does not read the profile again each time.
  const account = useMemo(
    () => (client && issuer && signedIn ? sessionAccount(client, issuer, apiBaseUrl) : null),
    [client, issuer, apiBaseUrl, signedIn],
  );
  if (desktop) return desktop;
  return {
    available: client !== null,
    loading: state.status === "loading" || signInState.status === SIGN_IN_STATUSES.signingIn,
    signedIn,
    pending: signInState.status === SIGN_IN_STATUSES.signingIn,
    failure: failureMessage(signInState),
    account,
    signIn: (returnTo) => {
      void client?.signIn({ returnTo: returnTo ?? here() }).catch(() => undefined);
    },
    signOut: () => {
      const result = client?.signOut();
      if (result?.endSessionUrl) window.location.assign(result.endSessionUrl);
    },
  };
}
