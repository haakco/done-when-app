import {
  APP_ALERT_ERROR_CODES,
  APP_ITEM_ERROR_CODES,
  type AppAlertDeliveryList,
  type AppAlertRule,
  type AppAlertRuleSpec,
  type AppAlertSettings,
  type AppAlertSubscription,
  type AppAlertWebhookCreated,
  APP_ITEM_KINDS,
  AppItemError,
  type AppItemRead,
  type AppItemRunPage,
  type AppItemMeasurement,
  type AppRunCreateRequest,
  type AppPlanForecast,
  type AppPlanUpdate,
  type AppMeasurementBulkResponse,
  type AppModelCalculateRequest,
  type AppModelCalculateResult,
  type AppModelRunRequest,
} from "@haakco/custd-sdk/browser";
import type { DoneWhenItemsClient, ModelVersionSave } from "./items-client";
import { forgetItem, rememberRecent, rememberShareToken } from "../lib/device";
import { ownerPath, tokenFromPaste } from "../lib/links";
import type { DashboardRow } from "../lib/exports";
import { dashboardRow } from "./dashboard-export";
import { PLAN_ITEM_KIND, itemKindOf, counterCreateRequest, modelCreateRequest, projectCreateRequest } from "./mappers";
import type {
  CounterDraft,
  CreatedItem,
  DashboardDraft,
  DashboardEntry,
  EstimateDraft,
  EstimateImport,
  ImportOutcome,
  ForecastSettings,
  ItemAccess,
  Measurement,
  MeasurementsAdded,
  ModelDraft,
  MyItem,
  ProjectDraft,
} from "./types";

export const MODEL_EVENTS = {
  created: "model-created",
  run: "model-run",
  shared: "model-shared",
} as const;

type ModelEvent = (typeof MODEL_EVENTS)[keyof typeof MODEL_EVENTS];

/** A forecast needs this many measurements. */
export const FORECAST_MIN_MEASUREMENTS = 3;
/** Custd takes at most this many measurements per request. */
const MEASUREMENT_BATCH = 1000;
/** A dashboard download reads this many items at a time. */
const DASHBOARD_READS_AT_ONCE = 5;

type CounterForecastSource = { projectUuid: string; token: string };

/**
 * Every write the app makes, and the reads that are not live. Live item reads go through the
 * SDK's self-refreshing hooks in `live.ts`. Each access is an owner link token, a share link
 * token, or `{ item }` for an item the signed-in user owns.
 */
export type DoneWhenData = {
  /** `rejected` counts start or history rows Custd refused. */
  createCounter(draft: CounterDraft, forecast: ForecastSettings): Promise<CreatedItem & { rejected: number }>;
  addMeasurements(owner: ItemAccess, rows: Measurement[], forecast: ForecastSettings, totalAfter: number): Promise<MeasurementsAdded>;
  deleteMeasurement(owner: ItemAccess, observationUuid: string, forecast: ForecastSettings, remainingAfter: number): Promise<void>;
  /** Every measurement of one run, the current one by default, oldest first. */
  listMeasurements(access: ItemAccess, runUuid?: string): Promise<AppItemMeasurement[]>;
  setForecast(owner: ItemAccess, forecast: ForecastSettings): Promise<void>;
  setRunSimilar(owner: ItemAccess, similar: boolean): Promise<void>;
  reopenCounter(owner: ItemAccess): Promise<void>;
  startCounterRun(owner: ItemAccess, request: AppRunCreateRequest): Promise<AppItemRead>;
  listCounterRuns(access: ItemAccess, after?: string): Promise<AppItemRunPage>;

  createProject(draft: ProjectDraft): Promise<CreatedItem>;
  addEstimate(owner: ItemAccess, estimate: EstimateDraft): Promise<void>;
  /** One request per estimate, in order; stops at the first failure. */
  importEstimates(owner: ItemAccess, estimates: EstimateImport[]): Promise<ImportOutcome>;
  setDeliveryTarget(owner: ItemAccess, deliveryTarget: string): Promise<void>;
  completeProject(owner: ItemAccess, completedAt: string): Promise<void>;
  cancelProject(owner: ItemAccess): Promise<void>;

  trackModelShared(): void;
  createModel(draft: ModelDraft): Promise<CreatedItem>;
  readCounterForecastSource(pasted: string): Promise<CounterForecastSource>;
  copyModel(owner: ItemAccess): Promise<CreatedItem>;
  saveModelVersion(owner: ItemAccess, request: ModelVersionSave): Promise<void>;
  /** Runs the latest version and stores the run every viewer sees. */
  runModel(owner: ItemAccess, request: Omit<AppModelRunRequest, "seed">): Promise<void>;
  /** Calculates a version with overridden inputs without storing a run. */
  calculateModel(access: ItemAccess, request: AppModelCalculateRequest): Promise<AppModelCalculateResult>;

  readPlanPart(pasted: string): Promise<{ item: AppItemRead; token: string }>;
  createPlan(name: string): Promise<CreatedItem>;
  updatePlan(access: ItemAccess, update: AppPlanUpdate): Promise<AppItemRead>;
  planForecast(access: ItemAccess, item?: string): Promise<AppPlanForecast>;

  createDashboard(draft: DashboardDraft): Promise<CreatedItem>;
  /** One summary per dashboard item, read once for a download. */
  dashboardRows(access: ItemAccess, entries: DashboardEntry[]): Promise<DashboardRow[]>;
  addDashboardEntry(owner: ItemAccess, pasted: string): Promise<void>;
  removeDashboardEntry(owner: ItemAccess, entryUuid: string): Promise<void>;

  setExpiry(owner: ItemAccess, seconds: number): Promise<void>;
  /** Deletes the item permanently and forgets it locally. */
  deleteItem(owner: ItemAccess, itemUuid: string): Promise<void>;
  /** Replaces the share link; the old one stops working. Returns the new token. */
  replaceShareLink(owner: ItemAccess, itemUuid: string, linkUuid: string): Promise<string>;
  claim(ownerToken: string): Promise<void>;
  listMyItems(): Promise<MyItem[]>;

  alertSettings(owner: ItemAccess): Promise<AppAlertSettings>;
  alertDeliveries(owner: ItemAccess): Promise<AppAlertDeliveryList>;
  addAlertRule(owner: ItemAccess, rule: AppAlertRuleSpec): Promise<AppAlertRule>;
  removeAlertRule(owner: ItemAccess, ruleUuid: string): Promise<void>;
  addWebhook(owner: ItemAccess, endpoint: string): Promise<AppAlertWebhookCreated>;
  removeWebhook(owner: ItemAccess, webhookUuid: string): Promise<void>;
  subscribeEmail(owner: ItemAccess): Promise<AppAlertSubscription>;
  unsubscribeEmail(owner: ItemAccess): Promise<void>;
};

export function createDoneWhenData(items: DoneWhenItemsClient, trackModel?: (event: ModelEvent) => void): DoneWhenData {
  const created = (
    kind: CreatedItem["kind"],
    result: { item: AppItemRead; ownerToken: string; shareToken: string },
    name: string,
  ): CreatedItem => {
    rememberShareToken(result.item.item.itemUuid, result.shareToken);
    rememberRecent({
      itemUuid: result.item.item.itemUuid,
      kind,
      name,
      role: "owner",
      path: ownerPath(kind, result.ownerToken),
      openedAt: new Date().toISOString(),
    });
    return { kind, itemUuid: result.item.item.itemUuid, ownerToken: result.ownerToken, shareToken: result.shareToken };
  };
  const runForecast = async (owner: ItemAccess, forecast: ForecastSettings) => {
    await items.runForecast(owner, { method: forecast.method, ...(forecast.forecastFrom ? { forecastFrom: forecast.forecastFrom } : {}) });
  };
  /** Sends in batches; a failed batch stops the run and is returned with what already landed. */
  const addRows = async (owner: ItemAccess, rows: Measurement[]): Promise<MeasurementsAdded> => {
    const added: MeasurementsAdded = { accepted: 0, rejected: 0, targetReached: false, failure: null };
    for (let start = 0; start < rows.length; start += MEASUREMENT_BATCH) {
      const batch = rows.slice(start, start + MEASUREMENT_BATCH);
      let response: AppMeasurementBulkResponse;
      try {
        response = await items.addMeasurements(owner, { rows: batch.map((row) => ({ observedAt: row.measuredAt, value: row.value })) });
      } catch (error) {
        if (added.accepted === 0 && added.rejected === 0) throw error;
        return { ...added, failure: error };
      }
      added.accepted += response.accepted;
      added.rejected += response.rejected;
      added.targetReached ||= response.completedTargetUuid !== undefined;
    }
    return added;
  };
  return {
    async createCounter(draft, forecast) {
      const result = await items.createItem(counterCreateRequest(draft));
      const createdItem = created("counter", result, draft.name);
      const startRow: Measurement = { measuredAt: draft.startedAt, value: draft.startValue };
      const startMs = Date.parse(draft.startedAt);
      const hasStartAtSameTime = draft.history.some((row) => Date.parse(row.measuredAt) === startMs);
      const rows =
        draft.history.length === 0
          ? [startRow]
          : hasStartAtSameTime
            ? draft.history
            : [startRow, ...draft.history];
      let added: MeasurementsAdded;
      try {
        added = await addRows(result.ownerToken, rows);
      } catch (error) {
        throw new PartialCreateError(createdItem, "measurements", error);
      }
      if (added.accepted >= FORECAST_MIN_MEASUREMENTS) {
        try {
          await runForecast(result.ownerToken, forecast);
        } catch (error) {
          throw new PartialCreateError(createdItem, "forecast", error);
        }
      }
      // Rows a stopped batch never sent count as not accepted, so the page says to add them again.
      return { ...createdItem, rejected: rows.length - added.accepted };
    },
    async addMeasurements(owner, rows, forecast, totalAfter) {
      const added = await addRows(owner, rows);
      if (added.accepted > 0 && totalAfter >= FORECAST_MIN_MEASUREMENTS) {
        try {
          await runForecast(owner, forecast);
        } catch (error) {
          if (added.failure !== null) {
            return added;
          }
          throw new ForecastAfterSaveError(added.accepted, error);
        }
      }
      return added;
    },
    async deleteMeasurement(owner, observationUuid, forecast, remainingAfter) {
      await items.deleteMeasurement(owner, observationUuid);
      if (remainingAfter >= FORECAST_MIN_MEASUREMENTS) {
        try {
          await runForecast(owner, forecast);
        } catch {
          // Deletion already succeeded; latest forecast refresh will retry on next poll.
        }
      }
    },
    async listMeasurements(access, runUuid) {
      const rows: AppItemMeasurement[] = [];
      let after: string | undefined;
      do {
        const page = await items.listMeasurements(access, { run: runUuid, after, limit: MEASUREMENT_BATCH });
        rows.push(...page.rows);
        after = page.nextCursor;
      } while (after);
      return rows;
    },
    async setForecast(owner, forecast) {
      await items.updateSettings(owner, { project: { forecastMethod: forecast.method } });
      await runForecast(owner, forecast);
    },
    async setRunSimilar(owner, similar) {
      await items.updateSettings(owner, { project: { runSimilar: similar } });
    },
    async reopenCounter(owner) {
      await items.reopen(owner);
    },
    startCounterRun(owner, request) {
      return items.startRun(owner, request);
    },
    listCounterRuns(access, after) {
      return items.listRuns(access, after ? { after } : {});
    },

    async createProject(draft) {
      const result = await items.createItem(projectCreateRequest(draft));
      const createdItem = created("project", result, draft.name);
      if (draft.definitionOfDone || draft.deliveryTarget) {
        try {
          await items.updateSettings(result.ownerToken, {
            project: {
              ...(draft.definitionOfDone ? { definitionOfDone: draft.definitionOfDone } : {}),
              ...(draft.deliveryTarget ? { deliveryTargetDate: draft.deliveryTarget } : {}),
            },
          });
        } catch (error) {
          throw new PartialCreateError(createdItem, "settings", error);
        }
      }
      return createdItem;
    },
    async addEstimate(owner, estimate) {
      await items.createEstimate(owner, { lowDate: estimate.low, highDate: estimate.high, ...(estimate.note ? { note: estimate.note } : {}) });
    },
    async importEstimates(owner, estimates) {
      let landed = 0;
      for (const estimate of estimates) {
        try {
          await items.createEstimate(owner, {
            lowDate: estimate.low,
            highDate: estimate.high,
            ...(estimate.estimatedAt ? { estimatedAt: estimate.estimatedAt } : {}),
            ...(estimate.note ? { note: estimate.note } : {}),
          });
        } catch (error) {
          return { landed, refused: 0, failure: error };
        }
        landed += 1;
      }
      return { landed, refused: 0, failure: null };
    },
    async setDeliveryTarget(owner, deliveryTarget) {
      await items.updateSettings(owner, { project: { deliveryTargetDate: deliveryTarget } });
    },
    async completeProject(owner, completedAt) {
      await items.complete(owner, { completedAt });
    },
    async cancelProject(owner) {
      await items.cancel(owner);
    },

    trackModelShared() {
      trackModel?.(MODEL_EVENTS.shared);
    },
    async createModel(draft) {
      const result = created("model", await items.createItem(modelCreateRequest(draft)), draft.name);
      trackModel?.(MODEL_EVENTS.created);
      return result;
    },
    async readCounterForecastSource(pasted) {
      const token = pastedToken(pasted);
      const read = await items.readItem(token);
      if (read.status !== "modified" || !read.data.measurementProject || itemKindOf(read.data) !== "counter") {
        throw new PastedLinkError("Choose a Done When counter for this linked input.");
      }
      return { projectUuid: read.data.measurementProject.projectUuid, token };
    },
    async copyModel(owner) {
      const copied = await items.copyModel(owner);
      const result = created("model", copied, copied.item.uncertaintyModel?.name ?? "Model");
      trackModel?.(MODEL_EVENTS.created);
      return result;
    },
    async saveModelVersion(owner, request) {
      await items.addModelVersion(owner, request).catch(keepEdits);
    },
    async runModel(owner, request) {
      await items.runModel(owner, { ...request, seed: Math.floor(Math.random() * 2 ** 31) });
      trackModel?.(MODEL_EVENTS.run);
    },
    calculateModel: (access, request) => items.calculateModel(access, request),

    async readPlanPart(pasted) {
      const token = pastedToken(pasted);
      const read = await items.readItem(token);
      if (read.status !== "modified" || read.data.item.kind !== APP_ITEM_KINDS.measurementProject) {
        throw new PastedLinkError("Choose a counter or a project for this plan.");
      }
      return { item: read.data, token };
    },
    async createPlan(name) {
      const request = { kind: PLAN_ITEM_KIND, name } as unknown as Parameters<typeof items.createItem>[0];
      return created("plan", await items.createItem(request), name);
    },
    updatePlan: (access, update) => items.updatePlan(access, update).catch(keepEdits),
    planForecast: (access, item) => items.planForecast(access, item ? { item } : {}),

    async createDashboard(draft) {
      const result = await items.createItem({ kind: APP_ITEM_KINDS.linkCollection, idleExpirySeconds: draft.expiresAfterSeconds });
      const createdItem = created("dashboard", result, "Dashboard");
      for (const pasted of draft.entryRefs) {
        try {
          await items.addEntry(result.ownerToken, { token: pastedToken(pasted) });
        } catch (error) {
          throw new PartialCreateError(createdItem, "entries", error);
        }
      }
      return createdItem;
    },
    async dashboardRows(access, entries) {
      const rows: DashboardRow[] = [];
      for (let start = 0; start < entries.length; start += DASHBOARD_READS_AT_ONCE) {
        const batch = entries.slice(start, start + DASHBOARD_READS_AT_ONCE);
        rows.push(...(await Promise.all(batch.map((entry) => dashboardRow(items, access, entry.itemUuid)))));
      }
      return rows;
    },
    async addDashboardEntry(owner, pasted) {
      await items.addEntry(owner, { token: pastedToken(pasted) });
    },
    async removeDashboardEntry(owner, entryUuid) {
      await items.removeEntry(owner, entryUuid);
    },

    async setExpiry(owner, seconds) {
      await items.updateSettings(owner, { idleExpirySeconds: seconds });
    },
    async deleteItem(owner, itemUuid) {
      await items.deleteItem(owner);
      forgetItem(itemUuid);
    },
    async replaceShareLink(owner, itemUuid, linkUuid) {
      const rotated = await items.rotateLink(owner, linkUuid);
      rememberShareToken(itemUuid, rotated.token);
      return rotated.token;
    },
    async claim(ownerToken) {
      await items.claim(ownerToken);
    },
    async listMyItems() {
      const list = await items.listMyItems();
      return (list.items ?? []).map((item) => ({
        itemUuid: item.itemUuid,
        kind: myItemKind(item.kind),
        name: item.name,
        status: item.status,
        updatedAt: item.updatedAt,
      }));
    },

    alertSettings: (owner) => items.alertSettings(owner),
    alertDeliveries: (owner) => items.alertDeliveries(owner),
    addAlertRule: (owner, rule) => items.addAlertRule(owner, rule),
    removeAlertRule: (owner, ruleUuid) => items.removeAlertRule(owner, ruleUuid),
    addWebhook: (owner, endpoint) => items.addAlertWebhook(owner, { endpoint }),
    removeWebhook: (owner, webhookUuid) => items.removeAlertWebhook(owner, webhookUuid),
    subscribeEmail: (owner) => items.subscribeAlertEmail(owner),
    unsubscribeEmail: (owner) => items.unsubscribeAlertEmail(owner),
  };
}

function myItemKind(kind: string): MyItem["kind"] {
  if (kind === PLAN_ITEM_KIND) return "plan";
  if (kind === APP_ITEM_KINDS.linkCollection) return "dashboard";
  if (kind === APP_ITEM_KINDS.uncertaintyModel) return "model";
  return "item";
}

export class PastedLinkError extends Error {
  constructor(message = "That is not a Done When link. Paste a share link, an owner link or a token.") {
    super(message);
    this.name = "PastedLinkError";
  }
}

export type PartialCreateStep = "measurements" | "forecast" | "settings" | "entries";

export class PartialCreateError extends Error {
  readonly created: CreatedItem;
  readonly step: PartialCreateStep;
  override readonly cause: unknown;

  constructor(created: CreatedItem, step: PartialCreateStep, cause: unknown) {
    super(`Created ${created.kind}, but ${step} failed`);
    this.name = "PartialCreateError";
    this.created = created;
    this.step = step;
    this.cause = cause;
  }
}

export class ForecastAfterSaveError extends Error {
  readonly savedCount: number;
  override readonly cause: unknown;

  constructor(savedCount: number, cause: unknown) {
    super(`Saved ${savedCount === 1 ? "measurement" : `${savedCount} measurements`}, forecast failed`);
    this.name = "ForecastAfterSaveError";
    this.savedCount = savedCount;
    this.cause = cause;
  }
}

/** Someone else saved first: says so without sending the person away from their edits. */
function keepEdits(error: unknown): never {
  if (!(error instanceof AppItemError) || error.status !== 409) throw error;
  throw new AppItemError(error.status, error.code, {
    ...error.problem,
    detail: "Not saved: this changed somewhere else. Your edits are still here. Copy what you need, then load the latest.",
  });
}

function pastedToken(pasted: string): string {
  const token = tokenFromPaste(pasted);
  if (token === null) throw new PastedLinkError();
  return token;
}

const PLAIN_ERRORS: Record<string, string> = {
  [APP_ITEM_ERROR_CODES.network]: "Could not reach Done When. Check your connection and try again.",
  [APP_ITEM_ERROR_CODES.linkRefused]: "This link no longer works. It may have been replaced or the item expired.",
  [APP_ITEM_ERROR_CODES.notFound]: "This item is not here any more. It may have expired after a long time without updates.",
  [APP_ITEM_ERROR_CODES.readOnlyLink]: "This is a view-only link, so it cannot change anything. Use the owner link.",
  [APP_ITEM_ERROR_CODES.createLimited]: "Too many new items from here just now. Wait a minute and try again.",
  [APP_ITEM_ERROR_CODES.measurementLimit]: "This counter is full: it cannot take more measurements.",
  [APP_ITEM_ERROR_CODES.collectionFull]: "This dashboard is full. Remove an item to add another.",
  [APP_ITEM_ERROR_CODES.notCollectable]: "That link cannot go on a dashboard. Paste a counter, project, model or meeting link.",
  [APP_ITEM_ERROR_CODES.wrongKind]: "That link opens a different kind of item.",
  [APP_ITEM_ERROR_CODES.claimed]: "Someone else already keeps this item in their list.",
  [APP_ITEM_ERROR_CODES.userRefused]: "Your sign-in has ended. Sign in again.",
  [APP_ITEM_ERROR_CODES.signInRequired]: "Sign in first.",
  [APP_ITEM_ERROR_CODES.userCheckUnavailable]: "Sign-in could not be checked just now. Try again in a moment.",
  [APP_ITEM_ERROR_CODES.unavailable]: "Done When cannot reach its data service. Reload the page to try again.",
  [APP_ITEM_ERROR_CODES.keyRefused]: "Done When cannot reach its data service. Reload the page to try again.",
  [APP_ALERT_ERROR_CODES.noVerifiedEmail]:
    "Verify your email address first: open the verification email from your sign-in, then come back and try again.",
  [APP_ALERT_ERROR_CODES.emailCheckUnavailable]: "Your email address could not be checked just now. Try again in a moment.",
  [APP_ALERT_ERROR_CODES.limit]: "This item has as many alerts as it can take. Remove one to add another.",
  [APP_ALERT_ERROR_CODES.ruleInvalid]: "That alert setting is not valid. Check the number and try again.",
  [APP_ALERT_ERROR_CODES.deliveryUnavailable]: "Alerts cannot be delivered just now. Try again later.",
};

/** Plain words for a failed call, saying what to do next. Never shows a token. */
export function explainError(error: unknown): string {
  if (error instanceof PastedLinkError) return error.message;
  if (error instanceof PartialCreateError) {
    return `Created your ${error.created.kind} (owner link saved), but initial ${error.step} failed: ${explainError(error.cause)}`;
  }
  if (error instanceof ForecastAfterSaveError) {
    const saved =
      error.savedCount === 1 ? "Saved measurement" : `Saved ${error.savedCount} measurements`;
    return `${saved}, forecast failed: ${explainError(error.cause)}`;
  }
  if (error instanceof AppItemError) {
    // The link that was used is fine here: something it reaches is not, and the server names it.
    if (error.code === APP_ITEM_ERROR_CODES.linkRefused && error.status === 403 && error.problem?.detail) return error.problem.detail;
    const known = PLAIN_ERRORS[error.code];
    if (known) return known;
    if (error.code === APP_ITEM_ERROR_CODES.invalid || error.status === 400 || error.status === 409 || error.status === 422) {
      return error.problem?.detail ?? "Done When could not accept that. Check the values and try again.";
    }
    if (error.status === 429) return "Too many requests just now. Wait a moment and try again.";
  }
  return "Something went wrong. Try again in a moment.";
}

/** The link is gone for good: expired, revoked or never existed. */
export function isGone(error: unknown): boolean {
  return (
    error instanceof AppItemError &&
    (error.code === APP_ITEM_ERROR_CODES.notFound || error.code === APP_ITEM_ERROR_CODES.linkRefused || error.status === 404)
  );
}
