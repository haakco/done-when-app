// Self-refreshing reads over Done When's own `/api/v1/app/*` API (conditional polling with
// If-None-Match / ETag, paused in hidden tabs) mapped to the shapes the pages render. Several
// reads of one item combine into one freshness state.

import type { AppItemError, AppItemRead, AppModelRun } from "@haakco/custd-sdk/browser";
import { useMemo, useSyncExternalStore } from "react";
import { useDoneWhenItemsClient } from "./index";
import {
  LIVE_STATUSES,
  type DoneWhenItemsClient,
  type LiveResultState,
  type LiveWatch,
  type LiveWatchOptions,
} from "./items-client";
import { toCounter, toDashboard, toModel, toProject } from "./mappers";
import type { Counter, Dashboard, ItemAccess, Model, Project } from "./types";

/** How fresh what is on screen is, worst first: the page shows one line for it. */
export type Freshness = "fresh" | "stale" | "offline";

export type LiveView<T> =
  | { status: "loading" }
  | { status: "error"; error: AppItemError; refresh: () => void }
  | { status: "ready"; data: T; freshness: Freshness; lastUpdatedAt: Date | null; refresh: () => void };

const LIVE_IDLE = "idle" as const;

type HookResult<T> = (LiveResultState<T> | { status: typeof LIVE_IDLE }) & { refresh: () => void };

type Options = {
  item?: string | undefined;
  intervalMs?: number | undefined;
  maxBackoffMs?: number | undefined;
  client?: DoneWhenItemsClient | undefined;
};

const IDLE_STATE: { status: typeof LIVE_IDLE } = { status: LIVE_IDLE };
const LOADING_STATE: LiveResultState<never> = { status: LIVE_STATUSES.loading };
const noSubscription = () => () => {};
const noRefresh = () => {};

function dataOf<T>(live: HookResult<T>): T | undefined {
  return "data" in live ? live.data : undefined;
}

function freshnessOf(lives: readonly HookResult<unknown>[]): Freshness {
  if (lives.some((live) => live.status === LIVE_STATUSES.offline)) return "offline";
  if (lives.some((live) => live.status === LIVE_STATUSES.stale || live.status === LIVE_STATUSES.error)) return "stale";
  return "fresh";
}

function lastUpdatedOf(live: HookResult<unknown>): Date | null {
  return "lastUpdatedAt" in live ? (live.lastUpdatedAt ?? null) : null;
}

function useLiveResource<T>(
  access: ItemAccess | null,
  options: Options,
  watchOf: (client: DoneWhenItemsClient, target: ItemAccess, opts: LiveWatchOptions) => LiveWatch<T>,
): HookResult<T> {
  const contextClient = useDoneWhenItemsClient();
  const client = options.client ?? contextClient;
  const { item, intervalMs, maxBackoffMs } = options;
  const linkToken = typeof access === "string" ? access : undefined;
  const ownedItem = typeof access === "object" && access ? access.item : undefined;
  const fallback: LiveResultState<T> | { status: typeof LIVE_IDLE } =
    !linkToken && !ownedItem ? IDLE_STATE : LOADING_STATE;

  const watch = useMemo(() => {
    const target: ItemAccess | undefined = linkToken || (ownedItem ? { item: ownedItem } : undefined);
    if (!client || !target) return null;
    return watchOf(client, target, { item, intervalMs, maxBackoffMs });
  }, [client, linkToken, ownedItem, item, intervalMs, maxBackoffMs, watchOf]);

  const getState = watch ? watch.getState : () => fallback;
  const state = useSyncExternalStore(watch ? watch.subscribe : noSubscription, getState, getState);
  const refresh = watch ? watch.refresh : noRefresh;
  return useMemo(() => ({ ...state, refresh }), [state, refresh]);
}

function watchItem(client: DoneWhenItemsClient, access: ItemAccess, options: LiveWatchOptions) {
  return client.watchItem(access, options);
}

function watchForecastStory(client: DoneWhenItemsClient, access: ItemAccess, options: LiveWatchOptions) {
  return client.watchForecastStory(access, options);
}

function watchLatestForecast(client: DoneWhenItemsClient, access: ItemAccess, options: LiveWatchOptions) {
  return client.watchLatestForecast(access, options);
}

function watchLatestModelRun(client: DoneWhenItemsClient, access: ItemAccess, options: LiveWatchOptions) {
  return client.watchLatestModelRun(access, options);
}

/** The item a link opens. A refusal without data (expired, revoked, mistyped) is an error. */
export function useItemRead(access: ItemAccess | null, options: Options = {}): LiveView<AppItemRead> {
  const live = useLiveResource(access, options, watchItem);
  const data = dataOf(live);
  return useMemo((): LiveView<AppItemRead> => {
    if (data === undefined) {
      if (live.status === LIVE_STATUSES.error || live.status === LIVE_STATUSES.offline) {
        return { status: "error", error: live.error, refresh: live.refresh };
      }
      return { status: "loading" };
    }
    return { status: "ready", data, freshness: freshnessOf([live]), lastUpdatedAt: lastUpdatedOf(live), refresh: live.refresh };
  }, [live, data]);
}

/** A counter: its item, measurements (from the forecast story) and latest forecast. */
export function useCounter(access: ItemAccess, read: AppItemRead, options: Options = {}): LiveView<Counter> {
  const story = useLiveResource(access, options, watchForecastStory);
  const forecast = useLiveResource(access, options, watchLatestForecast);
  const storyData = dataOf(story);
  const forecastData = dataOf(forecast);
  return useMemo((): LiveView<Counter> => {
    if (storyData === undefined) {
      if (story.status === LIVE_STATUSES.error || story.status === LIVE_STATUSES.offline) {
        return { status: "error", error: story.error, refresh: story.refresh };
      }
      return { status: "loading" };
    }
    const counter = toCounter(read, storyData.observations ?? [], forecastData ?? null, storyData.truncated);
    const refresh = () => {
      story.refresh();
      forecast.refresh();
    };
    const lives = forecast.status === LIVE_IDLE ? [story] : [story, forecast];
    return { status: "ready", data: counter, freshness: freshnessOf(lives), lastUpdatedAt: lastUpdatedOf(story), refresh };
  }, [read, story, forecast, storyData, forecastData]);
}

export function projectOf(read: AppItemRead): Project {
  return toProject(read);
}

export function dashboardOf(read: AppItemRead): Dashboard {
  return toDashboard(read);
}

export function modelOf(read: AppItemRead): Model {
  return toModel(read);
}

/** The model's latest run, kept fresh; null until the first run exists. */
export function useModelRun(access: ItemAccess, options: Options = {}): LiveView<AppModelRun | null> {
  const live = useLiveResource(access, options, watchLatestModelRun);
  const data = dataOf(live);
  return useMemo((): LiveView<AppModelRun | null> => {
    if (live.status === LIVE_STATUSES.empty) {
      return { status: "ready", data: null, freshness: "fresh", lastUpdatedAt: live.lastUpdatedAt, refresh: live.refresh };
    }
    if (data === undefined) {
      if (live.status === LIVE_STATUSES.error || live.status === LIVE_STATUSES.offline) {
        return { status: "error", error: live.error, refresh: live.refresh };
      }
      return { status: "loading" };
    }
    return { status: "ready", data, freshness: freshnessOf([live]), lastUpdatedAt: lastUpdatedOf(live), refresh: live.refresh };
  }, [live, data]);
}
