import type { BrowserSignIn } from "@haakco/custd-sdk";
import { APP_ITEM_ERROR_CODES, AppItemError, HOSTED_APP_STATUSES, type HostedApp } from "@haakco/custd-sdk/browser";
import { CUSTD_HOSTED_APP_LOADING, useCustdHostedApp } from "@haakco/custd-react";
import { useMemo } from "react";
import {
  createTauriFetch,
  isTauriDesktop,
} from "../components/desktop/desktop-bridge";
import { DoneWhenItemsClient } from "./items-client";
import { createDoneWhenData, type DoneWhenData } from "./source";

export { explainError, isGone, FORECAST_MIN_MEASUREMENTS, type DoneWhenData } from "./source";
export { DoneWhenItemsClient, defaultItemsApiBaseUrl } from "./items-client";
export type * from "./types";

export type DoneWhenState =
  | { status: "loading" }
  | { status: "unavailable" }
  | { status: "ready"; data: DoneWhenData; itemsClient: DoneWhenItemsClient; signIn: BrowserSignIn | null; app: HostedApp };

const CUSTOM_EVENT = "custom-event";
const ACCESS_TOKEN_REFRESH_MS = 60_000;

/** One client per `HostedApp` instance so every live watcher shares pollers without leaking across SSR requests. */
const clientsByApp = new WeakMap<HostedApp, DoneWhenItemsClient>();

async function liveAccessToken(signIn: BrowserSignIn | null | undefined): Promise<string | undefined> {
  const session = signIn?.currentSession();
  if (!signIn || !session) return undefined;
  if (session.expiresAtMs - ACCESS_TOKEN_REFRESH_MS > Date.now()) return session.accessToken;
  try {
    return (await signIn.refreshSession()).accessToken;
  } catch {
    const ended = !session.refreshToken || signIn.currentSession() === null;
    throw new AppItemError(
      ended ? 401 : null,
      ended ? APP_ITEM_ERROR_CODES.userRefused : APP_ITEM_ERROR_CODES.userCheckUnavailable,
    );
  }
}

function itemsClientFor(app: HostedApp): DoneWhenItemsClient {
  let client = clientsByApp.get(app);
  if (!client) {
    client = new DoneWhenItemsClient({
      userToken: () => liveAccessToken(app.signIn),
      ...(isTauriDesktop() ? { fetch: createTauriFetch() } : {}),
    });
    clientsByApp.set(app, client);
  } else {
    client.setUserTokenProvider(() => liveAccessToken(app.signIn));
  }
  return client;
}

/** Shared `DoneWhenItemsClient` for live hooks once the hosted app is ready. */
export function useDoneWhenItemsClient(): DoneWhenItemsClient | null {
  const hosted = useCustdHostedApp();
  const app = hosted.status === HOSTED_APP_STATUSES.ready ? hosted.app : null;
  return useMemo(() => (app ? itemsClientFor(app) : null), [app]);
}

function dataFor(app: HostedApp, itemsClient: DoneWhenItemsClient): DoneWhenData {
  return createDoneWhenData(itemsClient, (event) => {
    void app.trackAppEvent(CUSTOM_EVENT, { name: event, tag: event });
  });
}

/** The app's data over Done When's own `/api/v1/app/*` API, with sign-in from the hosted app. */
export function useDoneWhen(): DoneWhenState {
  const hosted = useCustdHostedApp();
  const app = hosted.status === HOSTED_APP_STATUSES.ready ? hosted.app : null;
  const itemsClient = useMemo(() => (app ? itemsClientFor(app) : null), [app]);
  const data = useMemo(() => (app && itemsClient ? dataFor(app, itemsClient) : null), [app, itemsClient]);
  if (hosted.status === CUSTD_HOSTED_APP_LOADING) return { status: "loading" };
  if (!app || !itemsClient || !data) return { status: "unavailable" };
  return { status: "ready", data, itemsClient, signIn: app.signIn ?? null, app };
}
