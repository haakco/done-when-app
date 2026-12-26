/**
 * Typed HTTP client and conditional-polling live registry for Done When's own
 * `/api/v1/app/*` API (`server/internal/items/handler.go`).
 *
 * Link tokens travel only in the `Authorization: Bearer <token>` header; signed-in
 * account tokens travel in `X-Custd-User-Token`. No `X-Custd-Site-Key` header is sent.
 */

import {
  APP_ITEM_ERROR_CODES,
  AppItemError,
  type AppAlertDeliveryList,
  type AppAlertRule,
  type AppAlertRuleSpec,
  type AppAlertSettings,
  type AppAlertSlackCreateRequest,
  type AppAlertSubscription,
  type AppAlertWebhook,
  type AppAlertWebhookCreateRequest,
  type AppAlertWebhookCreated,
  type AppConditionalRead,
  type AppEstimateCreateRequest,
  type AppForecastRun,
  type AppForecastRunRequest,
  type AppForecastStory,
  type AppItemAccess,
  type AppItemCreateRequest,
  type AppItemCreated,
  type AppItemLinkRotated,
  type AppItemList,
  type AppItemMeasurementPage,
  type AppItemRead,
  type AppItemRunPage,
  type AppItemSettingsRequest,
  type AppLinkCollectionEntry,
  type AppLinkCollectionEntryAddRequest,
  type AppMeasurementBulkRequest,
  type AppMeasurementBulkResponse,
  type AppModelCalculateRequest,
  type AppModelCalculateResult,
  type AppModelCopyRequest,
  type AppModelRun,
  type AppModelRunRequest,
  type AppModelVersionCreateRequest,
  type AppPlanForecast,
  type AppPlanUpdate,
  type AppProjectCompleteRequest,
  type AppProjectEstimate,
  type AppRunCreateRequest,
} from "@haakco/custd-sdk/browser";

/** Carries the signed-in user's access token beside a link token. */
export const USER_TOKEN_HEADER = "X-Custd-User-Token";

/** Live-read status constants matching Done When's `LiveView` contract. */
export const LIVE_STATUSES = {
  loading: "loading",
  fresh: "fresh",
  empty: "empty",
  stale: "stale",
  offline: "offline",
  error: "error",
} as const;

export const LIVE_DEFAULT_INTERVAL_MS = 5_000;
const LIVE_DEFAULT_MAX_BACKOFF_MS = 60_000;

export type LiveResultState<T> =
  | { status: typeof LIVE_STATUSES.loading }
  | { status: typeof LIVE_STATUSES.empty; lastUpdatedAt: Date }
  | { status: typeof LIVE_STATUSES.fresh; data: T; lastUpdatedAt: Date }
  | { status: typeof LIVE_STATUSES.stale; data: T; error: AppItemError; lastUpdatedAt: Date }
  | { status: typeof LIVE_STATUSES.offline; error: AppItemError; data?: T; lastUpdatedAt?: Date }
  | { status: typeof LIVE_STATUSES.error; error: AppItemError; retrying: boolean; data?: T; lastUpdatedAt?: Date };

export type LiveWatchOptions = {
  item?: string | undefined;
  intervalMs?: number | undefined;
  maxBackoffMs?: number | undefined;
};

export type LiveWatch<T> = {
  getState: () => LiveResultState<T>;
  subscribe: (listener: () => void) => () => void;
  refresh: () => void;
};

type ConditionalLoadResult<T> =
  | AppConditionalRead<T>
  | { status: typeof LIVE_STATUSES.empty };

type LiveReadOptions = {
  item?: string | undefined;
  etag?: string | undefined;
};

type PageOptions = {
  item?: string | undefined;
  after?: string | undefined;
  limit?: number | undefined;
};

type MeasurementListOptions = PageOptions & {
  run?: string | undefined;
};

type RequestSpec = {
  method: string;
  path: string;
  linkToken?: string | undefined;
  item?: string | undefined;
  /** The signed-in person's own plan or dashboard that `item` is read through. */
  via?: string | undefined;
  query?: Record<string, string | undefined> | undefined;
  etag?: string | undefined;
  body?: unknown;
};

export type DoneWhenItemsClientConfig = {
  /** Base URL for Done When's Go server. Defaults to `VITE_API_URL` or same-origin `""`. */
  baseUrl?: string | undefined;
  fetch?: typeof fetch | undefined;
  userToken?: UserTokenProvider | undefined;
};

/** The signed-in person's current token, renewed first when needed; it throws an `AppItemError` when it cannot be. */
type UserTokenProvider = () => string | undefined | Promise<string | undefined>;

/** `expectedVersion` is the latest version the person saw, 0 for none; the server refuses a stale save with 409. */
export type ModelVersionSave = AppModelVersionCreateRequest & { expectedVersion: number };

const ITEMS_PATH = "/api/v1/app/items";
const ITEM_PATH = "/api/v1/app/item";
const FORECAST_PATH = "/api/v1/app/forecast";
const MODELS_PATH = "/api/v1/app/models";
const ALERTS_PATH = `${ITEM_PATH}/alerts`;

const LOADING_STATE: LiveResultState<never> = Object.freeze({ status: LIVE_STATUSES.loading });

/** Reads `VITE_API_URL` safely in browser, SSR, and test runtimes; falls back to same-origin. */
export function defaultItemsApiBaseUrl(): string {
  const env: Record<string, unknown> = import.meta.env;
  const configured = env["VITE_API_URL"];
  return typeof configured === "string" && configured.trim() !== ""
    ? configured.trim().replace(/\/+$/, "")
    : "";
}

function pageHidden(): boolean {
  return typeof document !== "undefined" && document.hidden;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function accessKey(access: AppItemAccess): string {
  return typeof access === "string" ? access : `item:${access.item}`;
}

function ensureArrayField(record: Record<string, unknown>, key: string): void {
  if (record[key] === null) {
    record[key] = [];
  }
}

function normalizeItemRead(value: AppItemRead): AppItemRead {
  if (!isRecord(value)) return value;
  const record: Record<string, unknown> = value;
  ensureArrayField(record, "links");
  if (isRecord(record["measurementProject"])) {
    ensureArrayField(record["measurementProject"], "series");
  }
  if (isRecord(record["estimates"])) {
    ensureArrayField(record["estimates"], "estimates");
  }
  if (isRecord(record["linkCollection"])) {
    ensureArrayField(record["linkCollection"], "entries");
  }
  if (isRecord(record["plan"])) {
    ensureArrayField(record["plan"], "parts");
    const parts = record["plan"]["parts"];
    if (Array.isArray(parts)) {
      for (const part of parts) {
        if (isRecord(part)) ensureArrayField(part, "prerequisites");
      }
    }
  }
  if (isRecord(record["measurementRuns"])) {
    ensureArrayField(record["measurementRuns"], "runs");
  }
  return value;
}

function normalizeForecastRun(value: AppForecastRun): AppForecastRun {
  if (isRecord(value)) ensureArrayField(value, "warnings");
  return value;
}

function normalizeForecastStory(value: AppForecastStory): AppForecastStory {
  if (!isRecord(value)) return value;
  const record: Record<string, unknown> = value;
  ensureArrayField(record, "observations");
  ensureArrayField(record, "snapshots");
  if (Array.isArray(record["snapshots"])) {
    for (const snap of record["snapshots"]) {
      if (isRecord(snap)) ensureArrayField(snap, "warnings");
    }
  }
  if (isRecord(record["delivery"])) {
    ensureArrayField(record["delivery"], "estimates");
  }
  return value;
}

function normalizeModelRun(value: AppModelRun): AppModelRun {
  if (!isRecord(value)) return value;
  const record: Record<string, unknown> = value;
  ensureArrayField(record, "boundInputs");
  ensureArrayField(record, "quantities");
  return value;
}

function normalizeModelCalculate(value: AppModelCalculateResult): AppModelCalculateResult {
  if (isRecord(value)) ensureArrayField(value, "quantities");
  return value;
}

function normalizePlanForecast(value: AppPlanForecast): AppPlanForecast {
  if (!isRecord(value)) return value;
  const record: Record<string, unknown> = value;
  ensureArrayField(record, "missingParts");
  ensureArrayField(record, "observedProgress");
  ensureArrayField(record, "projectedProgress");
  return value;
}

function normalizeAlertSettings(value: AppAlertSettings): AppAlertSettings {
  if (!isRecord(value)) return value;
  const record: Record<string, unknown> = value;
  ensureArrayField(record, "rules");
  ensureArrayField(record, "webhooks");
  return value;
}

function normalizeAlertDeliveries(value: AppAlertDeliveryList): AppAlertDeliveryList {
  if (isRecord(value)) ensureArrayField(value, "deliveries");
  return value;
}

function normalizeItemList(value: AppItemList): AppItemList {
  if (isRecord(value)) ensureArrayField(value, "items");
  return value;
}

function normalizeRunPage(value: AppItemRunPage): AppItemRunPage {
  if (isRecord(value)) ensureArrayField(value, "runs");
  return value;
}

function normalizeMeasurementPage(value: AppItemMeasurementPage): AppItemMeasurementPage {
  if (isRecord(value)) ensureArrayField(value, "rows");
  return value;
}

function normalizeMeasurementBulk(value: AppMeasurementBulkResponse): AppMeasurementBulkResponse {
  if (isRecord(value)) ensureArrayField(value, "results");
  return value;
}

function normalizeItemCreated(value: AppItemCreated): AppItemCreated {
  if (isRecord(value) && isRecord(value.item)) {
    normalizeItemRead(value.item);
  }
  return value;
}

async function problemError(response: Response): Promise<AppItemError> {
  const body: unknown = await response.json().catch(() => null);
  const problem = isRecord(body) ? (body as AppItemError["problem"]) : undefined;
  const code =
    typeof problem?.code === "string" && problem.code !== ""
      ? problem.code
      : `http_${response.status}`;
  return new AppItemError(response.status, code, problem);
}

/** A live read's result; the server answers 204 before the first forecast or model run. */
function liveResult<T>(read: AppConditionalRead<T> | null): ConditionalLoadResult<T> {
  return read ?? { status: LIVE_STATUSES.empty };
}

class LivePoller<T> {
  state: LiveResultState<T> = LOADING_STATE;
  private readonly listeners = new Set<() => void>();
  private failures = 0;
  private inFlight = false;
  private again = false;
  private halted = false;
  private stopped = false;
  private etag: string | undefined;
  private data: { value: T; at: Date } | undefined;
  private timer: ReturnType<typeof setTimeout> | undefined;

  constructor(
    readonly tokenKey: string,
    private readonly load: (etag: string | undefined) => Promise<ConditionalLoadResult<T>>,
    private readonly intervalMs: number,
    private readonly maxBackoffMs: number,
  ) {}

  get idle(): boolean {
    return this.listeners.size === 0;
  }

  private readonly onVisibility = (): void => {
    if (pageHidden()) {
      this.clearTimer();
    } else if (!this.halted) {
      this.pollNow();
    }
  };

  private readonly onOnline = (): void => {
    if (!this.halted) {
      this.pollNow();
    }
  };

  add(listener: () => void): void {
    this.listeners.add(listener);
    if (this.listeners.size > 1) return;
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", this.onVisibility);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("online", this.onOnline);
    }
    if (!pageHidden()) {
      void this.poll();
    }
  }

  remove(listener: () => void): void {
    this.listeners.delete(listener);
    if (this.listeners.size > 0) return;
    this.clearTimer();
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", this.onVisibility);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("online", this.onOnline);
    }
  }

  pollNow(): void {
    this.halted = false;
    if (this.idle || pageHidden()) return;
    this.clearTimer();
    void this.poll();
  }

  stop(): void {
    this.stopped = true;
    this.clearTimer();
  }

  private async poll(): Promise<void> {
    if (this.stopped) return;
    if (this.inFlight) {
      this.again = true;
      return;
    }
    this.inFlight = true;
    try {
      this.succeed(await this.load(this.etag));
    } catch (error) {
      this.fail(error);
    } finally {
      this.inFlight = false;
    }
    if (this.idle) return;
    if (this.again) {
      this.again = false;
      void this.poll();
      return;
    }
    this.schedule();
  }

  private succeed(read: ConditionalLoadResult<T>): void {
    this.failures = 0;
    const at = new Date();
    if (read.status === LIVE_STATUSES.empty) {
      this.etag = undefined;
      this.data = undefined;
      this.publish({ status: LIVE_STATUSES.empty, lastUpdatedAt: at });
      return;
    }
    if (read.status === "modified") {
      this.etag = read.etag ?? undefined;
      this.data = { value: read.data, at };
    } else if (this.data) {
      this.data = { value: this.data.value, at };
    }
    if (this.data) {
      this.publish({ status: LIVE_STATUSES.fresh, data: this.data.value, lastUpdatedAt: at });
    }
  }

  private fail(error: unknown): void {
    this.failures += 1;
    const itemError =
      error instanceof AppItemError
        ? error
        : new AppItemError(null, APP_ITEM_ERROR_CODES.network);
    const kept = this.data ? { data: this.data.value, lastUpdatedAt: this.data.at } : {};
    if (itemError.terminal) {
      this.halted = true;
      this.publish({ status: LIVE_STATUSES.error, error: itemError, retrying: false, ...kept });
    } else if (itemError.status === null) {
      this.publish({ status: LIVE_STATUSES.offline, error: itemError, ...kept });
    } else if (this.data) {
      this.publish({
        status: LIVE_STATUSES.stale,
        error: itemError,
        data: this.data.value,
        lastUpdatedAt: this.data.at,
      });
    } else {
      this.publish({ status: LIVE_STATUSES.error, error: itemError, retrying: true });
    }
  }

  private schedule(): void {
    this.clearTimer();
    if (this.halted || this.stopped || pageHidden()) return;
    const delay = Math.min(
      this.intervalMs * 2 ** this.failures,
      Math.max(this.maxBackoffMs, this.intervalMs),
    );
    this.timer = setTimeout(() => {
      this.timer = undefined;
      void this.poll();
    }, delay);
  }

  private clearTimer(): void {
    if (this.timer !== undefined) {
      clearTimeout(this.timer);
      this.timer = undefined;
    }
  }

  private publish(state: LiveResultState<T>): void {
    this.state = state;
    for (const listener of [...this.listeners]) {
      listener();
    }
  }
}

class LiveRegistry {
  private readonly pollers = new Map<string, LivePoller<unknown>>();

  watch<T>(
    key: string,
    tokenKey: string,
    options: LiveWatchOptions,
    load: (etag: string | undefined) => Promise<ConditionalLoadResult<T>>,
  ): LiveWatch<T> {
    const interval = options.intervalMs ?? LIVE_DEFAULT_INTERVAL_MS;
    const maxBackoff = options.maxBackoffMs ?? LIVE_DEFAULT_MAX_BACKOFF_MS;
    const current = () => this.pollers.get(key) as LivePoller<T> | undefined;
    return {
      getState: () => current()?.state ?? LOADING_STATE,
      subscribe: (listener) => {
        let poller = current();
        if (!poller) {
          poller = new LivePoller<T>(tokenKey, load, interval, maxBackoff);
          this.pollers.set(key, poller);
        }
        const subscribed = poller;
        subscribed.add(listener);
        return () => {
          subscribed.remove(listener);
          if (subscribed.idle && this.pollers.get(key) === (subscribed as LivePoller<unknown>)) {
            this.pollers.delete(key);
          }
        };
      },
      refresh: () => {
        current()?.pollNow();
      },
    };
  }

  refreshAll(): void {
    for (const poller of this.pollers.values()) {
      poller.pollNow();
    }
  }

  /** Stops reading an item that no longer exists. */
  stopToken(tokenKey: string): void {
    for (const poller of this.pollers.values()) {
      if (poller.tokenKey === tokenKey) poller.stop();
    }
  }

  refreshToken(tokenKey: string): void {
    for (const poller of this.pollers.values()) {
      if (poller.tokenKey === tokenKey) {
        poller.pollNow();
      }
    }
  }
}

export class DoneWhenItemsClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private userTokenProvider: UserTokenProvider | undefined;
  private readonly live = new LiveRegistry();

  constructor(config: DoneWhenItemsClientConfig = {}) {
    this.baseUrl = (config.baseUrl ?? defaultItemsApiBaseUrl()).replace(/\/+$/, "");
    this.fetchImpl = config.fetch ?? ((input, init) => globalThis.fetch(input, init));
    this.userTokenProvider = config.userToken;
  }

  setUserTokenProvider(provider: UserTokenProvider | undefined): void {
    this.userTokenProvider = provider;
  }

  // ── Items & links ──────────────────────────────────────────────────────────

  async createItem(request: AppItemCreateRequest): Promise<AppItemCreated> {
    const res = await this.json<AppItemCreated>({
      method: "POST",
      path: ITEMS_PATH,
      body: request,
    });
    return normalizeItemCreated(res);
  }

  async listMyItems(): Promise<AppItemList> {
    const res = await this.json<AppItemList>({
      method: "GET",
      path: ITEMS_PATH,
    });
    return normalizeItemList(res);
  }

  async claim(ownerToken: AppItemAccess): Promise<AppItemRead> {
    const res = await this.json<AppItemRead>({
      method: "POST",
      path: `${ITEM_PATH}/claim`,
      ...this.reach(ownerToken),
    });
    this.live.refreshToken(accessKey(ownerToken));
    return normalizeItemRead(res);
  }

  async readItem(access: AppItemAccess, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppItemRead>> {
    const res = await this.conditional<AppItemRead>(ITEM_PATH, access, options);
    return res.status === "modified" ? { ...res, data: normalizeItemRead(res.data) } : res;
  }

  async updateSettings(access: AppItemAccess, request: AppItemSettingsRequest): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "PATCH", ITEM_PATH, request));
  }

  async deleteItem(access: AppItemAccess): Promise<void> {
    await this.json<null>({ method: "DELETE", path: ITEM_PATH, ...this.reach(access) });
    this.live.stopToken(accessKey(access));
  }

  async addEntry(access: AppItemAccess, request: AppLinkCollectionEntryAddRequest): Promise<AppLinkCollectionEntry> {
    return this.write<AppLinkCollectionEntry>(access, "POST", `${ITEM_PATH}/entries`, request);
  }

  async removeEntry(access: AppItemAccess, entryUuid: string): Promise<void> {
    await this.write<null>(access, "DELETE", `${ITEM_PATH}/entries/${encodeURIComponent(entryUuid)}`);
  }

  async revokeLink(access: AppItemAccess, linkUuid: string): Promise<void> {
    await this.write<null>(access, "DELETE", `${ITEM_PATH}/links/${encodeURIComponent(linkUuid)}`);
  }

  async rotateLink(access: AppItemAccess, linkUuid: string): Promise<AppItemLinkRotated> {
    return this.write<AppItemLinkRotated>(access, "POST", `${ITEM_PATH}/links/${encodeURIComponent(linkUuid)}/rotate`);
  }

  // ── Counters & projects ────────────────────────────────────────────────────

  async addMeasurements(access: AppItemAccess, request: AppMeasurementBulkRequest): Promise<AppMeasurementBulkResponse> {
    const res = await this.write<AppMeasurementBulkResponse>(access, "POST", `${ITEM_PATH}/measurements`, request);
    return normalizeMeasurementBulk(res);
  }

  async importMeasurementsCsv(access: AppItemAccess, csv: string): Promise<AppMeasurementBulkResponse> {
    const res = await this.write<AppMeasurementBulkResponse>(access, "POST", `${ITEM_PATH}/measurements/csv`, { csv });
    return normalizeMeasurementBulk(res);
  }

  async deleteMeasurement(access: AppItemAccess, observationUuid: string): Promise<void> {
    await this.write<null>(
      access,
      "DELETE",
      `${ITEM_PATH}/measurements/${encodeURIComponent(observationUuid)}`,
    );
  }

  async listRuns(access: AppItemAccess, options: PageOptions = {}): Promise<AppItemRunPage> {
    const res = await this.page<AppItemRunPage>(`${ITEM_PATH}/runs`, access, options.item, {
      after: options.after,
      limit: options.limit,
    });
    return normalizeRunPage(res);
  }

  async startRun(access: AppItemAccess, request: AppRunCreateRequest): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "POST", `${ITEM_PATH}/runs`, request));
  }

  async listMeasurements(access: AppItemAccess, options: MeasurementListOptions = {}): Promise<AppItemMeasurementPage> {
    const res = await this.page<AppItemMeasurementPage>(`${ITEM_PATH}/measurements`, access, options.item, {
      after: options.after,
      limit: options.limit,
      run: options.run,
    });
    return normalizeMeasurementPage(res);
  }

  async createEstimate(access: AppItemAccess, request: AppEstimateCreateRequest): Promise<AppProjectEstimate> {
    return this.write<AppProjectEstimate>(access, "POST", `${ITEM_PATH}/estimates`, request);
  }

  async complete(access: AppItemAccess, request: AppProjectCompleteRequest): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "POST", `${ITEM_PATH}/complete`, request));
  }

  async cancel(access: AppItemAccess): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "POST", `${ITEM_PATH}/cancel`));
  }

  async reopen(access: AppItemAccess): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "POST", `${ITEM_PATH}/reopen`));
  }

  // ── Forecasts ──────────────────────────────────────────────────────────────

  async runForecast(access: AppItemAccess, request: AppForecastRunRequest = {}): Promise<AppForecastRun> {
    return normalizeForecastRun(await this.write<AppForecastRun>(access, "POST", `${FORECAST_PATH}/runs`, request));
  }

  async latestForecast(access: AppItemAccess, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppForecastRun> | null> {
    const res = await this.conditionalOrNone<AppForecastRun>(`${FORECAST_PATH}/latest`, access, options);
    return res?.status === "modified" ? { ...res, data: normalizeForecastRun(res.data) } : res;
  }

  async forecastRun(access: AppItemAccess, runUuid: string, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppForecastRun>> {
    const res = await this.conditional<AppForecastRun>(
      `${FORECAST_PATH}/runs/${encodeURIComponent(runUuid)}`,
      access,
      options,
    );
    return res.status === "modified" ? { ...res, data: normalizeForecastRun(res.data) } : res;
  }

  async forecastStory(access: AppItemAccess, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppForecastStory>> {
    const res = await this.conditional<AppForecastStory>(`${FORECAST_PATH}/story`, access, options);
    return res.status === "modified" ? { ...res, data: normalizeForecastStory(res.data) } : res;
  }

  // ── Plans ──────────────────────────────────────────────────────────────────

  async updatePlan(access: AppItemAccess, request: AppPlanUpdate): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "PATCH", `${ITEM_PATH}/plan`, request));
  }

  async planForecast(access: AppItemAccess, options: { item?: string | undefined } = {}): Promise<AppPlanForecast> {
    const res = await this.json<AppPlanForecast>({
      method: "GET",
      path: `${ITEM_PATH}/plan/forecast`,
      ...this.reach(access, options.item),
    });
    return normalizePlanForecast(res);
  }

  // ── Models ─────────────────────────────────────────────────────────────────

  async addModelVersion(access: AppItemAccess, request: ModelVersionSave): Promise<AppItemRead> {
    return normalizeItemRead(await this.write<AppItemRead>(access, "POST", `${ITEM_PATH}/model/versions`, request));
  }

  async copyModel(access: AppItemAccess, request: AppModelCopyRequest = {}): Promise<AppItemCreated> {
    return normalizeItemCreated(await this.write<AppItemCreated>(access, "POST", `${ITEM_PATH}/model/copy`, request));
  }

  async runModel(access: AppItemAccess, request: AppModelRunRequest): Promise<AppModelRun> {
    return normalizeModelRun(await this.write<AppModelRun>(access, "POST", `${MODELS_PATH}/runs`, request));
  }

  async latestModelRun(access: AppItemAccess, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppModelRun> | null> {
    const res = await this.conditionalOrNone<AppModelRun>(`${MODELS_PATH}/latest`, access, options);
    return res?.status === "modified" ? { ...res, data: normalizeModelRun(res.data) } : res;
  }

  async modelRun(access: AppItemAccess, runUuid: string, options: LiveReadOptions = {}): Promise<AppConditionalRead<AppModelRun>> {
    const res = await this.conditional<AppModelRun>(
      `${MODELS_PATH}/runs/${encodeURIComponent(runUuid)}`,
      access,
      options,
    );
    return res.status === "modified" ? { ...res, data: normalizeModelRun(res.data) } : res;
  }

  async calculateModel(access: AppItemAccess, request: AppModelCalculateRequest): Promise<AppModelCalculateResult> {
    const res = await this.json<AppModelCalculateResult>({
      method: "POST",
      path: `${MODELS_PATH}/calculate`,
      body: request,
      ...this.reach(access),
    });
    return normalizeModelCalculate(res);
  }

  // ── Alerts ─────────────────────────────────────────────────────────────────

  async alertSettings(access: AppItemAccess): Promise<AppAlertSettings> {
    const res = await this.json<AppAlertSettings>({ method: "GET", path: ALERTS_PATH, ...this.reach(access) });
    return normalizeAlertSettings(res);
  }

  async alertDeliveries(access: AppItemAccess): Promise<AppAlertDeliveryList> {
    const res = await this.json<AppAlertDeliveryList>({
      method: "GET",
      path: `${ALERTS_PATH}/deliveries`,
      ...this.reach(access),
    });
    return normalizeAlertDeliveries(res);
  }

  addAlertRule(access: AppItemAccess, rule: AppAlertRuleSpec): Promise<AppAlertRule> {
    return this.json<AppAlertRule>({ method: "POST", path: `${ALERTS_PATH}/rules`, body: rule, ...this.reach(access) });
  }

  async removeAlertRule(access: AppItemAccess, ruleUuid: string): Promise<void> {
    await this.json<null>({
      method: "DELETE",
      path: `${ALERTS_PATH}/rules/${encodeURIComponent(ruleUuid)}`,
      ...this.reach(access),
    });
  }

  addAlertWebhook(access: AppItemAccess, request: AppAlertWebhookCreateRequest): Promise<AppAlertWebhookCreated> {
    return this.json<AppAlertWebhookCreated>({
      method: "POST",
      path: `${ALERTS_PATH}/webhooks`,
      body: request,
      ...this.reach(access),
    });
  }

  addAlertSlack(access: AppItemAccess, request: AppAlertSlackCreateRequest): Promise<AppAlertWebhook> {
    return this.json<AppAlertWebhook>({
      method: "POST",
      path: `${ALERTS_PATH}/slack`,
      body: request,
      ...this.reach(access),
    });
  }

  async removeAlertWebhook(access: AppItemAccess, webhookUuid: string): Promise<void> {
    await this.json<null>({
      method: "DELETE",
      path: `${ALERTS_PATH}/webhooks/${encodeURIComponent(webhookUuid)}`,
      ...this.reach(access),
    });
  }

  subscribeAlertEmail(access: AppItemAccess): Promise<AppAlertSubscription> {
    // Matches Go server route: POST /api/v1/app/item/alerts/subscription
    return this.json<AppAlertSubscription>({
      method: "POST",
      path: `${ALERTS_PATH}/subscription`,
      ...this.reach(access),
    });
  }

  async unsubscribeAlertEmail(access: AppItemAccess): Promise<void> {
    await this.json<null>({
      method: "DELETE",
      path: `${ALERTS_PATH}/subscription`,
      ...this.reach(access),
    });
  }

  // ── Live watchers ──────────────────────────────────────────────────────────

  watchItem(access: AppItemAccess, options: LiveWatchOptions = {}): LiveWatch<AppItemRead> {
    return this.live.watch(
      this.liveKey(access, "item", options.item),
      accessKey(access),
      options,
      (etag) => this.readItem(access, { item: options.item, etag }),
    );
  }

  watchLatestForecast(access: AppItemAccess, options: LiveWatchOptions = {}): LiveWatch<AppForecastRun> {
    return this.live.watch(
      this.liveKey(access, "forecast_latest", options.item),
      accessKey(access),
      options,
      (etag) => this.latestForecast(access, { item: options.item, etag }).then(liveResult),
    );
  }

  watchForecastStory(access: AppItemAccess, options: LiveWatchOptions = {}): LiveWatch<AppForecastStory> {
    return this.live.watch(
      this.liveKey(access, "forecast_story", options.item),
      accessKey(access),
      options,
      (etag) => this.forecastStory(access, { item: options.item, etag }),
    );
  }

  watchLatestModelRun(access: AppItemAccess, options: LiveWatchOptions = {}): LiveWatch<AppModelRun> {
    return this.live.watch(
      this.liveKey(access, "model_latest", options.item),
      accessKey(access),
      options,
      (etag) => this.latestModelRun(access, { item: options.item, etag }).then(liveResult),
    );
  }

  refreshAll(): void {
    this.live.refreshAll();
  }

  // ── Internals ──────────────────────────────────────────────────────────────

  private liveKey(access: AppItemAccess, resource: string, item?: string): string {
    return `${resource}\u0000${item ?? ""}\u0000${accessKey(access)}`;
  }

  /** `part` is another item to read through this one: a plan's part or a dashboard's member. */
  private reach(access: AppItemAccess, part?: string): Pick<RequestSpec, "linkToken" | "item" | "via"> {
    if (typeof access === "string") return { linkToken: access, item: part };
    return part && part !== access.item ? { item: part, via: access.item } : { item: access.item };
  }

  /** A link still opens without the account; anything else says that sign-in needs attention. */
  private async userToken(request: RequestSpec): Promise<string | undefined> {
    try {
      return (await this.userTokenProvider?.())?.trim();
    } catch (error) {
      if (request.method === "GET" && request.linkToken) return undefined;
      throw error;
    }
  }

  private async write<T>(access: AppItemAccess, method: string, path: string, body?: unknown): Promise<T> {
    const result = await this.json<T>({ method, path, body, ...this.reach(access) });
    this.live.refreshToken(accessKey(access));
    return result;
  }

  private async conditional<T>(
    path: string,
    access: AppItemAccess,
    options: LiveReadOptions,
  ): Promise<AppConditionalRead<T>> {
    const read = await this.conditionalOrNone<T>(path, access, options);
    if (read === null) throw new AppItemError(204, APP_ITEM_ERROR_CODES.invalidResponse);
    return read;
  }

  /** A conditional read of something that may not exist yet, which the server answers with 204. */
  private async conditionalOrNone<T>(
    path: string,
    access: AppItemAccess,
    options: LiveReadOptions,
  ): Promise<AppConditionalRead<T> | null> {
    const response = await this.send({
      method: "GET",
      path,
      ...this.reach(access, options.item),
      etag: options.etag,
    });
    if (response.status === 204) return null;
    if (response.status === 304) {
      return { status: "not_modified", etag: response.headers.get("etag") ?? options.etag ?? "" };
    }
    const data = (await response.json().catch(() => {
      throw new AppItemError(response.status, APP_ITEM_ERROR_CODES.invalidResponse);
    })) as T;
    return { status: "modified", data, etag: response.headers.get("etag") };
  }

  private page<T>(
    path: string,
    access: AppItemAccess,
    item: string | undefined,
    query: Record<string, string | number | undefined>,
  ): Promise<T> {
    return this.json<T>({
      method: "GET",
      path,
      ...this.reach(access, item),
      query: Object.fromEntries(
        Object.entries(query).map(([name, value]) => [name, value?.toString()]),
      ),
    });
  }

  private async json<T>(request: RequestSpec): Promise<T> {
    const response = await this.send(request);
    if (response.status === 204) {
      return null as T;
    }
    const data = (await response.json().catch(() => {
      throw new AppItemError(response.status, APP_ITEM_ERROR_CODES.invalidResponse);
    })) as T;
    return data;
  }

  private buildUrl(request: RequestSpec): string {
    const fallbackOrigin =
      typeof globalThis.location === "object" && globalThis.location.origin
        ? globalThis.location.origin
        : "http://localhost";
    const url = new URL(`${this.baseUrl}${request.path}`, this.baseUrl || fallbackOrigin);
    if (request.item) {
      url.searchParams.set("item", request.item);
    }
    if (request.via) {
      url.searchParams.set("via", request.via);
    }
    for (const [name, value] of Object.entries(request.query ?? {})) {
      if (value !== undefined) {
        url.searchParams.set(name, value);
      }
    }
    return this.baseUrl === "" ? `${url.pathname}${url.search}` : url.toString();
  }

  private async send(request: RequestSpec): Promise<Response> {
    const headers: Record<string, string> = {};
    if (request.linkToken) {
      headers["Authorization"] = `Bearer ${request.linkToken}`;
    }
    const userToken = await this.userToken(request);
    if (userToken) {
      headers[USER_TOKEN_HEADER] = userToken;
    }
    if (request.etag) {
      headers["If-None-Match"] = request.etag;
    }
    if (request.body !== undefined) {
      headers["Content-Type"] = "application/json";
    }

    const init: RequestInit = {
      method: request.method,
      headers,
      credentials: "omit",
      cache: "no-store",
    };
    if (request.body !== undefined) {
      init.body = JSON.stringify(request.body);
    }

    let response: Response;
    try {
      response = await this.fetchImpl(this.buildUrl(request), init);
    } catch {
      throw new AppItemError(null, APP_ITEM_ERROR_CODES.network);
    }
    if (response.ok || response.status === 304) {
      return response;
    }
    throw await problemError(response);
  }
}
