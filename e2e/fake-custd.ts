// An in-memory stand-in for the Custd routes Done When calls: the hosted app discovery file, the
// /api/v1/app/ item, forecast and alert routes, and a PKCE sign-in. Responses use the released
// SDK's DTO types, so a contract change breaks the build here first. One instance holds the state
// for every browser context of a test, so a change in one context shows in another.

import type {
  AppForecastRun,
  AppForecastStory,
  AppItem,
  AppItemCreateRequest,
  AppItemCreated,
  AppItemLink,
  AppItemRead,
  AppItemRunPage,
  AppItemMeasurementPage,
  AppRunCreateRequest,
  AppItemSummary,
  AppLinkCollectionEntry,
  AppMeasurementBulkResponse,
  AppMeasurementProject,
  AppModelCalculateRequest,
  AppModelCalculateResult,
  AppModelQuantity,
  AppModelQuantityResult,
  AppModelRun,
  AppUncertaintyModel,
  AppProjectEstimate,
  AppProjectEstimateList,
  HostedAppDiscovery,
} from "@haakco/custd-sdk/browser";
import type { CurrentAppProfile } from "@haakco/custd-sdk";
import type { AppPlan, AppPlanUpdate } from "@haakco/custd-sdk/browser";
import type { AppAlertDelivery, AppAlertRule, AppAlertRuleSpec, AppAlertSettings, AppAlertWebhook } from "@haakco/custd-sdk/browser";

export type FakeRequest = { method: string; url: string; headers: Record<string, string>; body: string | null };
export type FakeResponse = { status: number; headers: Record<string, string>; body?: string | Uint8Array<ArrayBuffer> };

export const FAKE_SITE_KEY = "site_pk_fake";
export const FAKE_API_PATH = "/__custd";
export const APP_PROFILE_PATH = "/api/v1/app/profile";
const AUTH_PATH = "/__auth";
const DAY_MS = 86_400_000;
const DEFAULT_IDLE = 7 * 86_400;

type Link = AppItemLink & { token: string; itemUuid: string };

type Alerts = { rules: AppAlertRule[]; webhooks: AppAlertWebhook[]; subscribers: Set<string>; deliveries: AppAlertDelivery[] };


type Stored = {
  uuid: string;
  kind: AppItem["kind"];
  version: number;
  idleExpirySeconds: number;
  updatedAt: string;
  ownerUser: string | null;
  project?: AppMeasurementProject;
  plan?: AppPlan;
  /** The link each plan part was added with; parts the owner added from their account have none. */
  partLinks: Map<string, string>;
  model?: AppUncertaintyModel;
  modelRuns: AppModelRun[];
  observations: { observationUuid: string; observedAt: string; value: number }[];
  previousRuns: { project: AppMeasurementProject; observations: Stored["observations"] }[];
  estimates: AppProjectEstimate[];
  entries: AppLinkCollectionEntry[];
  runs: AppForecastRun[];
  alerts: Alerts;
};

type Caller = { item: Stored; role: "owner" | "share"; user: string | null; viaCollection: boolean };

class Problem extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    readonly detail?: string,
  ) {
    super(code);
  }
}

/** Refuses repeated parts, unknown prerequisites and dependency loops, as the server does. */
function refuseBrokenPlanGraph(parts: AppPlanUpdate["parts"]): void {
  const waiting = new Map(parts.map((part) => [part.itemUuid, new Set(part.prerequisites)]));
  const sound =
    waiting.size === parts.length &&
    parts.every(({ prerequisites }) =>
      new Set(prerequisites).size === prerequisites.length && prerequisites.every((id) => waiting.has(id)));
  if (!sound) throw new Problem(400, "app_item_invalid");
  while (waiting.size > 0) {
    const ready = [...waiting].find(([, prerequisites]) => prerequisites.size === 0)?.[0];
    if (ready === undefined) throw new Problem(400, "app_item_invalid");
    waiting.delete(ready);
    for (const prerequisites of waiting.values()) prerequisites.delete(ready);
  }
}

function randomToken(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

const json = (status: number, body: unknown, extra: Record<string, string> = {}): FakeResponse => ({
  status,
  headers: { "content-type": "application/json", ...extra },
  body: JSON.stringify(body),
});

/**
 * `maxMeasurements` is the per-item cap; Custd's is 20,000. `apiOrigin` moves the API off the app's origin;
 * the SDK's profile client reads only an HTTPS API, as Custd serves it.
 */
export type FakeCustdOptions = { origin: string; apiOrigin?: string; signedInUsersHaveVerifiedEmail?: boolean; maxMeasurements?: number };

/** A signed-in person's profile as `/api/v1/app/profile` returns it, with their uploaded PNG photo. */
export type FakeProfile = Omit<CurrentAppProfile, "phoneNumberVerified"> & { photo?: Uint8Array<ArrayBuffer> };

export class FakeCustd {
  private readonly items = new Map<string, Stored>();
  private readonly links = new Map<string, Link>();
  private readonly codes = new Map<string, string>();
  private readonly profiles = new Map<string, FakeProfile>();
  private userCount = 0;
  /** Every request the fake answered, for assertions such as "no token in a URL". */
  readonly requests: FakeRequest[] = [];

  constructor(private readonly options: FakeCustdOptions) {}

  discovery(): HostedAppDiscovery {
    const { origin } = this.options;
    return {
      apiBaseUrl: `${this.options.apiOrigin ?? origin}${FAKE_API_PATH}`,
      host: new URL(origin).host,
      siteUuid: "00000000-0000-4000-8000-000000000001",
      browserKey: FAKE_SITE_KEY,
      environment: "test",
      capabilities: ["app_data", "sign_in"],
      signIn: {
        issuer: origin,
        authorizationEndpoint: `${origin}${AUTH_PATH}/authorize`,
        tokenEndpoint: `${origin}${AUTH_PATH}/token`,
        clientId: "done-when-test",
        audience: "done-when",
        redirectUri: `${origin}/auth/callback`,
      },
    };
  }

  /** Sets the profile of a signed-in user (`user-1` is the first to sign in); others have no fields. */
  setProfile(user: string, profile: FakeProfile): void {
    this.profiles.set(user, profile);
  }

  handle(request: FakeRequest): FakeResponse {
    this.requests.push(request);
    const url = new URL(request.url);
    try {
      if (url.pathname === "/.well-known/custd.json") return json(200, this.discovery());
      if (url.pathname.startsWith(AUTH_PATH)) return this.auth(request, url);
      if (request.method === "OPTIONS") return { status: 204, headers: {} };
      if (url.pathname.startsWith(FAKE_API_PATH)) {
        const path = url.pathname.slice(FAKE_API_PATH.length);
        // The profile is read with the member's own bearer, not the site key.
        if (path.startsWith(APP_PROFILE_PATH)) return this.profile(request, path);
        if (request.headers["x-custd-site-key"] !== FAKE_SITE_KEY) throw new Problem(401, "app_key_refused");
        return this.route(request, url, path);
      }
      // Done When's own Go server serves /api/v1/app/* without X-Custd-Site-Key.
      if (url.pathname.startsWith("/api/v1/app/") && !url.pathname.startsWith(APP_PROFILE_PATH)) {
        return this.route(request, url, url.pathname);
      }
      return json(404, { code: "not_found" });
    } catch (error) {
      if (error instanceof Problem) return json(error.status, { status: error.status, code: error.code, title: error.code, detail: error.detail });
      throw error;
    }
  }

  // ---- Sign-in ----

  private auth(request: FakeRequest, url: URL): FakeResponse {
    if (url.pathname.endsWith("/authorize")) {
      const code = randomToken();
      this.userCount += 1;
      this.codes.set(code, `user-${this.userCount}`);
      const back = new URL(url.searchParams.get("redirect_uri") ?? "");
      back.searchParams.set("code", code);
      back.searchParams.set("state", url.searchParams.get("state") ?? "");
      return { status: 302, headers: { location: back.toString() } };
    }
    const form = new URLSearchParams(request.body ?? "");
    const user = this.codes.get(form.get("code") ?? "") ?? form.get("refresh_token")?.replace(/^refresh-/, "");
    if (!user) return json(400, { error: "invalid_grant" });
    // An unsigned ID token: the app reads only its claims, and Custd's carry the verified sign-in email.
    const claims = { sub: user, sid: `session-${user}`, email: `${user}@example.com`, email_verified: true };
    const idToken = `e30.${Buffer.from(JSON.stringify(claims)).toString("base64url")}.sig`;
    return json(200, {
      access_token: user,
      id_token: idToken,
      token_type: "Bearer",
      expires_in: 3600,
      refresh_token: `refresh-${user}`,
      scope: "openid profile email offline_access",
    });
  }

  // ---- Current profile ----

  private profile(request: FakeRequest, path: string): FakeResponse {
    const user = /^Bearer (\S+)$/.exec(request.headers.authorization ?? "")?.[1];
    if (!user || request.method !== "GET") throw new Problem(401, "app_profile_refused");
    const { photo, ...profile } = this.profiles.get(user) ?? { fields: [] };
    if (path === APP_PROFILE_PATH) return json(200, profile);
    if (!photo) throw new Problem(404, "profile_photo_missing");
    return { status: 200, headers: { "content-type": "image/png" }, body: photo };
  }

  // ---- Routing ----

  private route(request: FakeRequest, url: URL, path: string): FakeResponse {
    const body = request.body ? (JSON.parse(request.body) as Record<string, unknown>) : {};
    const user = request.headers["x-custd-user-token"] ?? null;
    if (path === "/api/v1/app/items" && request.method === "POST") return json(201, this.create(body as AppItemCreateRequest, user));
    if (path === "/api/v1/app/items" && request.method === "GET") return json(200, { items: this.mine(user) });
    const caller = this.caller(request, url, user);
    const key = `${request.method} ${path}`;
    switch (key) {
      case "GET /api/v1/app/item":
        return this.conditional(request, `"${caller.item.version}"`, () => this.read(caller));
      case "PATCH /api/v1/app/item":
        return json(200, this.change(caller, () => { this.settings(caller.item, body); }));
      case "DELETE /api/v1/app/item": {
        const owned = this.owner(caller);
        this.items.delete(owned.uuid);
        for (const [tok, link] of this.links.entries()) {
          if (link.itemUuid === owned.uuid) this.links.delete(tok);
        }
        return { status: 204, headers: {} };
      }
      case "PATCH /api/v1/app/item/plan":
        return json(200, this.change(caller, () => { this.updatePlan(caller, body as AppPlanUpdate); }));
      case "GET /api/v1/app/item/plan/forecast": {
        const plan = caller.item.plan;
        if (!plan) throw new Problem(409, "app_item_wrong_kind");
        const required = plan.parts.filter((part) => part.required);
        const missingParts = required.filter(({ itemUuid }) => {
          const part = this.items.get(itemUuid);
          return !part?.estimates.length && !part?.observations.length;
        }).map(({ itemUuid }) => itemUuid);
        return json(200, {
          revision: plan.revision, asOf: caller.item.updatedAt, horizon: "2036-11-19T00:00:00Z",
          model: "independent_finish_to_start_v1", requiredParts: required.length, completedParts: 0, missingParts,
          ...(required.length && !missingParts.length ? { median: "2026-12-05T00:00:00Z", previousMedian: "2026-12-08T00:00:00Z", deadlineProbability: 0.75 } : {}),
        });
      }
      case "POST /api/v1/app/item/claim":
        return json(200, this.claim(caller));
      case "GET /api/v1/app/item/runs":
        return json(200, this.counterRuns(caller.item, url));
      case "POST /api/v1/app/item/runs":
        return json(201, this.change(caller, () => { this.startCounterRun(caller.item, body as AppRunCreateRequest); }));
      case "GET /api/v1/app/item/measurements":
        return json(200, this.counterMeasurements(caller.item, url));
      case "POST /api/v1/app/item/measurements":
        return json(200, this.measure(caller, body.rows as { observedAt: string; value: number }[]));
      case "POST /api/v1/app/item/estimates":
        return json(201, this.estimate(caller, body as { estimatedAt?: string; lowDate: string; highDate: string; note?: string }));
      case "POST /api/v1/app/item/complete":
        return json(200, this.change(caller, () => { this.complete(caller.item, body.completedAt as string); }));
      case "POST /api/v1/app/item/cancel":
        return json(200, this.change(caller, () => { this.projectOf(caller.item).status = "canceled"; }));
      case "POST /api/v1/app/item/reopen":
        return json(200, this.change(caller, () => { this.reopen(caller.item); }));
      case "POST /api/v1/app/item/entries":
        return json(201, this.addEntry(caller, body.token as string));
      case "POST /api/v1/app/forecast/runs":
        return json(201, this.runForecast(caller, body));
      case "GET /api/v1/app/forecast/latest":
        return this.latest(request, caller);
      case "GET /api/v1/app/forecast/story":
        return this.conditional(request, `"${caller.item.version}"`, () => this.story(caller.item));
      case "POST /api/v1/app/item/model/versions":
        return json(201, this.change(caller, () => {
          if (body.expectedVersion !== undefined && body.expectedVersion !== caller.item.model?.latestVersion) {
            throw new Problem(409, "conflict");
          }
          this.saveVersion(caller.item, body.quantities as AppModelQuantity[], (body.note as string | undefined) ?? "");
        }));
      case "POST /api/v1/app/item/model/copy": {
        const model = this.owner(caller).model;
        if (!model?.version) throw new Problem(409, "app_model_version_missing");
        return json(201, this.create({
          kind: "uncertainty_model",
          uncertaintyModel: { name: `Copy of ${model.name}`, description: model.description, quantities: model.version.quantities },
        }, null));
      }
      case "POST /api/v1/app/models/calculate":
        return json(200, this.calculateModel(caller, body as AppModelCalculateRequest));
      case "POST /api/v1/app/models/runs":
        return json(201, this.runModel(caller, body.sensitivityOutput as string | undefined));
      case "GET /api/v1/app/models/latest": {
        const run = caller.item.modelRuns.at(-1);
        if (!run) return { status: 204, headers: {} };
        return this.conditional(request, `"model-run-${caller.item.modelRuns.length}"`, () => run);
      }
      case "GET /api/v1/app/item/alerts":
        return json(200, this.alertSettings(this.owner(caller)));
      case "GET /api/v1/app/item/alerts/deliveries":
        return json(200, { deliveries: [...this.owner(caller).alerts.deliveries].reverse() });
      case "POST /api/v1/app/item/alerts/rules":
        return json(201, this.addRule(this.owner(caller), body as AppAlertRuleSpec));
      case "POST /api/v1/app/item/alerts/webhooks":
        return json(201, this.addWebhook(this.owner(caller), body.endpoint as string));
      case "POST /api/v1/app/item/alerts/subscription":
        return json(201, this.subscribe(caller));
      case "DELETE /api/v1/app/item/alerts/subscription":
        this.owner(caller).alerts.subscribers.delete(caller.user ?? "");
        return { status: 204, headers: {} };
      default:
        return this.routeWithId(request, path, caller);
    }
  }

  private routeWithId(request: FakeRequest, path: string, caller: Caller): FakeResponse {
    const match = /^\/api\/v1\/app\/item\/(entries|links|measurements|alerts\/rules|alerts\/webhooks)\/([^/]+)(\/rotate)?$/.exec(path);
    if (!match) throw new Problem(404, "not_found");
    const [, collection, id, rotate] = match;
    const owned = this.owner(caller);
    if (collection === "links" && rotate && request.method === "POST") return json(200, this.rotate(owned, id ?? ""));
    if (request.method !== "DELETE") throw new Problem(405, "method_not_allowed");
    this.touch(owned);
    if (collection === "entries") owned.entries = owned.entries.filter((entry) => entry.entryUuid !== id);
    if (collection === "measurements") {
      const before = owned.observations.length;
      owned.observations = owned.observations.filter((obs) => obs.observationUuid !== id);
      if (owned.observations.length === before) throw new Problem(404, "app_item_not_found");
    }
    if (collection === "alerts/rules") owned.alerts.rules = owned.alerts.rules.filter((rule) => rule.ruleUuid !== id);
    if (collection === "alerts/webhooks") owned.alerts.webhooks = owned.alerts.webhooks.filter((hook) => hook.webhookUuid !== id);
    return { status: 204, headers: {} };
  }

  private conditional(request: FakeRequest, etag: string, body: () => unknown): FakeResponse {
    if (request.headers["if-none-match"] === etag) return { status: 304, headers: { etag } };
    return json(200, body(), { etag });
  }

  private caller(request: FakeRequest, url: URL, user: string | null): Caller {
    const bearer = request.headers.authorization?.replace(/^Bearer /, "");
    const itemParam = url.searchParams.get("item");
    if (bearer) {
      const link = this.links.get(bearer);
      const item = link ? this.items.get(link.itemUuid) : undefined;
      if (!link || !item) throw new Problem(401, "app_link_refused");
      if (itemParam && itemParam !== item.uuid) return this.through(item, itemParam, user);
      return { item, role: link.role, user, viaCollection: false };
    }
    if (!user) throw new Problem(401, "app_sign_in_required");
    const item = itemParam ? this.items.get(itemParam) : undefined;
    const via = url.searchParams.get("via");
    if (via && itemParam) {
      const container = this.items.get(via);
      if (container?.ownerUser !== user) throw new Problem(403, "app_link_refused");
      return this.through(container, itemParam, user);
    }
    if (item?.ownerUser === user) return { item, role: "owner", user, viaCollection: false };
    const collection = itemParam
      ? [...this.items.values()].find(
          (candidate) =>
            candidate.ownerUser === user &&
            (candidate.entries.some((entry) => entry.itemUuid === itemParam) ||
              candidate.plan?.parts.some((part) => part.itemUuid === itemParam)),
        )
      : undefined;
    if (collection && itemParam) return this.through(collection, itemParam, user);
    throw new Problem(404, "app_item_not_found");
  }

  /** A plan's part or a dashboard's member, read-only through the plan or dashboard. */
  private through(container: Stored, itemUuid: string, user: string | null): Caller {
    const planPart = container.plan?.parts.some((part) => part.itemUuid === itemUuid);
    const member = container.entries.some((entry) => entry.itemUuid === itemUuid);
    const target = member || planPart ? this.items.get(itemUuid) : undefined;
    if (!target) throw new Problem(404, "app_item_not_found");
    if (planPart && !this.opensPlanPart(container, target, user)) throw new Problem(403, "app_link_refused");
    return { item: target, role: "share", user, viaCollection: true };
  }

  private owner(caller: Caller): Stored {
    if (caller.role !== "owner") throw new Problem(403, "app_link_read_only");
    return caller.item;
  }

  private touch(item: Stored): void {
    item.version += 1;
    item.updatedAt = new Date().toISOString();
  }

  private change(caller: Caller, apply: () => void): AppItemRead {
    const item = this.owner(caller);
    apply();
    this.touch(item);
    return this.read(caller);
  }

  // ---- Items ----

  private create(request: AppItemCreateRequest, user: string | null): AppItemCreated {
    const uuid = crypto.randomUUID();
    const now = new Date().toISOString();
    const item: Stored = {
      uuid,
      kind: request.kind,
      version: 1,
      idleExpirySeconds: request.idleExpirySeconds ?? DEFAULT_IDLE,
      updatedAt: now,
      ownerUser: user,
      observations: [],
      previousRuns: [],
      estimates: [],
      entries: [],
      partLinks: new Map(),
      runs: [],
      modelRuns: [],
      alerts: { rules: [], webhooks: [], subscribers: new Set(), deliveries: [] },
    };
    const maybePlan = request as { kind: string; name?: string };
    if (maybePlan.kind === "plan") item.plan = { revision: 1, parts: [], ...(maybePlan.name ? { name: maybePlan.name } : {}) };
    if (request.kind === "uncertainty_model") {
      const create = request.uncertaintyModel;
      item.model = { modelUuid: crypto.randomUUID(), name: create.name, description: create.description ?? "", latestVersion: 0, createdAt: now, updatedAt: now };
      if (create.quantities) this.saveVersion(item, create.quantities, create.note ?? "");
    }
    if (request.kind === "measurement_project") {
      const create = request.measurementProject;
      item.project = {
        projectUuid: crypto.randomUUID(),
        projectCode: `app-${uuid.slice(0, 8)}`,
        kind: create.kind,
        status: "active",
        name: create.name,
        description: create.description ?? "",
        series: create.series.map((series) => ({ ...series, seriesUuid: crypto.randomUUID() })),
        target: { ...create.target, targetUuid: crypto.randomUUID() },
        delivery: { definitionOfDone: "" },
        run: { similar: true },
        createdAt: now,
        updatedAt: now,
      };
    }
    this.items.set(uuid, item);
    const ownerToken = this.issue(uuid, "owner");
    const shareToken = this.issue(uuid, "share");
    return { item: this.read({ item, role: "owner", user, viaCollection: false }), ownerToken, shareToken };
  }

  private issue(itemUuid: string, role: "owner" | "share"): string {
    const token = randomToken();
    this.links.set(token, { token, itemUuid, role, linkUuid: crypto.randomUUID(), createdAt: new Date().toISOString() });
    return token;
  }

  private rotate(item: Stored, linkUuid: string): { link: AppItemLink; token: string } {
    const old = [...this.links.values()].find((link) => link.itemUuid === item.uuid && link.linkUuid === linkUuid);
    if (!old) throw new Problem(404, "app_item_not_found");
    this.links.delete(old.token);
    const token = this.issue(item.uuid, old.role);
    const link = this.links.get(token);
    this.touch(item);
    return { link: { linkUuid: link?.linkUuid ?? "", role: old.role, createdAt: link?.createdAt ?? "" }, token };
  }

  /** The server's rule: a part opens through the link it was added with, or for the account that owns it. */
  private opensPlanPart(plan: Stored, part: Stored, user: string | null): boolean {
    const token = plan.partLinks.get(part.uuid);
    if (token !== undefined && this.links.get(token)?.itemUuid === part.uuid) return true;
    if (part.ownerUser === null) return false;
    return part.ownerUser === user || (token === undefined && part.ownerUser === plan.ownerUser);
  }

  private updatePlan({ item, user }: Caller, request: AppPlanUpdate): void {
    const { plan } = item;
    if (!plan) throw new Problem(400, "app_item_wrong_kind");
    refuseBrokenPlanGraph(request.parts);
    if (request.expectedRevision !== plan.revision) throw new Problem(409, "conflict");
    const partLinks = new Map<string, string>();
    for (const { itemUuid, linkToken } of request.parts) {
      const part = this.items.get(itemUuid);
      if (!part) throw new Problem(404, "app_item_not_found");
      const inPlan = plan.parts.some((current) => current.itemUuid === itemUuid);
      const token = linkToken ?? (inPlan ? item.partLinks.get(itemUuid) : undefined);
      const allowed = linkToken
        ? this.links.get(linkToken)?.itemUuid === itemUuid
        : (inPlan && this.opensPlanPart(item, part, null)) || (user !== null && part.ownerUser === user);
      if (!allowed) throw new Problem(403, "app_link_refused");
      if (token) partLinks.set(itemUuid, token);
    }
    item.partLinks = partLinks;
    item.plan = {
      revision: plan.revision + 1,
      parts: request.parts.map(({ itemUuid, required, prerequisites }) => ({ itemUuid, required, prerequisites })),
      ...(plan.name ? { name: plan.name } : {}),
      ...(request.deadline ? { deadline: request.deadline } : {}),
    };
  }

  private read(caller: Caller): AppItemRead {
    const { item } = caller;
    const ownership = item.ownerUser === null ? "unowned" : item.ownerUser === caller.user ? "yours" : "other";
    const read: AppItemRead = {
      item: {
        itemUuid: item.uuid,
        kind: item.kind,
        role: caller.role,
        ownership,
        version: item.version,
        idleExpirySeconds: item.idleExpirySeconds,
        updatedAt: item.updatedAt,
        expiresAt: item.ownerUser ? "" : new Date(Date.parse(item.updatedAt) + item.idleExpirySeconds * 1000).toISOString(),
      },
    };
    if (caller.role === "owner") {
      read.links = [...this.links.values()]
        .filter((link) => link.itemUuid === item.uuid)
        .map(({ linkUuid, role, createdAt }) => ({ linkUuid, role, createdAt }));
    }
    if (item.project) {
      read.measurementProject = structuredClone(item.project);
      read.estimates = this.estimateList(item);
      read.measurementRuns = this.counterRuns(item);
    }
    if (item.kind === "link_collection") read.linkCollection = { entries: item.entries };
    if (item.plan) {
      read.plan = structuredClone(item.plan);
    }
    if (item.model) read.uncertaintyModel = structuredClone(item.model);
    return read;
  }

  private mine(user: string | null): AppItemSummary[] {
    if (!user) throw new Problem(401, "app_sign_in_required");
    return [...this.items.values()]
      .filter((item) => item.ownerUser === user)
      .map((item) => {
        const read = this.read({ item, role: "owner", user, viaCollection: false });
        return { ...read.item, name: item.project?.name ?? item.model?.name ?? "", status: item.project?.status ?? "" };
      });
  }

  private claim(caller: Caller): AppItemRead {
    const item = this.owner(caller);
    if (!caller.user) throw new Problem(401, "app_sign_in_required");
    if (item.ownerUser !== null && item.ownerUser !== caller.user) throw new Problem(409, "app_item_claimed");
    item.ownerUser = caller.user;
    this.touch(item);
    return this.read(caller);
  }

  private projectOf(item: Stored): AppMeasurementProject {
    if (!item.project) throw new Problem(409, "app_item_wrong_kind");
    return item.project;
  }

  private settings(item: Stored, body: Record<string, unknown>): void {
    if (typeof body.idleExpirySeconds === "number") item.idleExpirySeconds = body.idleExpirySeconds;
    const change = body.project as Record<string, unknown> | undefined;
    if (!change) return;
    const project = this.projectOf(item);
    if (typeof change.definitionOfDone === "string") project.delivery.definitionOfDone = change.definitionOfDone;
    if (typeof change.deliveryTargetDate === "string") project.delivery.targetDate = change.deliveryTargetDate;
    if (typeof change.forecastMethod === "string") project.run.forecastMethod = change.forecastMethod;
    if (typeof change.runSimilar === "boolean") project.run.similar = change.runSimilar;
  }

  private complete(item: Stored, completedAt: string): void {
    const project = this.projectOf(item);
    project.status = "completed";
    project.delivery.completedAt = completedAt;
    if (project.target) project.target.state = "completed";
  }

  private reopen(item: Stored): void {
    const project = this.projectOf(item);
    project.status = "active";
    if (project.target) project.target.state = "active";
  }

  private counterRuns(item: Stored, url?: URL): AppItemRunPage {
    const current = this.projectOf(item);
    const runs = [current, ...item.previousRuns.map((run) => run.project)];
    const after = url?.searchParams.get("after");
    const offset = after ? runs.findIndex((run) => run.projectUuid === after) + 1 : 0;
    const limit = Number(url?.searchParams.get("limit") ?? 20);
    const page = runs.slice(offset, offset + limit);
    const next = page.at(-1)?.projectUuid;
    return {
      runs: page.map(({ projectUuid, name, status, createdAt }) => ({ runUuid: projectUuid, name, status, createdAt })),
      ...(next && offset + limit < runs.length ? { nextCursor: next } : {}),
    };
  }

  private startCounterRun(item: Stored, request: AppRunCreateRequest): void {
    const previous = this.projectOf(item);
    if ([previous, ...item.previousRuns.map((run) => run.project)].some((run) => run.projectCode === request.projectCode)) {
      throw new Problem(409, "app_item_conflict");
    }
    item.previousRuns.unshift({ project: previous, observations: item.observations });
    item.observations = [];
    item.runs = [];
    const now = new Date().toISOString();
    const forecastMethod = previous.run.forecastMethod;
    const target = previous.target ? {
      targetUuid: crypto.randomUUID(),
      targetCode: previous.target.targetCode,
      name: previous.target.name,
      targetValue: previous.target.targetValue,
      state: "active",
      ...(request.targetDate ? { targetDate: request.targetDate } : {}),
    } : null;
    item.project = {
      projectUuid: crypto.randomUUID(),
      projectCode: request.projectCode,
      kind: previous.kind,
      name: request.name ?? previous.name,
      description: previous.description,
      status: "active",
      series: (previous.series ?? []).map((series) => ({ ...series, seriesUuid: crypto.randomUUID() })),
      ...(target ? { target } : {}),
      delivery: { definitionOfDone: previous.delivery.definitionOfDone },
      run: { seriesRootUuid: previous.run.seriesRootUuid ?? previous.projectUuid, similar: true, ...(forecastMethod ? { forecastMethod } : {}) },
      createdAt: now,
      updatedAt: now,
    };
  }

  private counterMeasurements(item: Stored, url: URL): AppItemMeasurementPage {
    const current = this.projectOf(item);
    const requested = url.searchParams.get("run") ?? current.projectUuid;
    const run = requested === current.projectUuid
      ? { project: current, observations: item.observations }
      : item.previousRuns.find(({ project }) => project.projectUuid === requested);
    if (!run) throw new Problem(404, "app_item_not_found");
    const limit = Number(url.searchParams.get("limit") ?? 100);
    const rows = [...run.observations].sort((a, b) => Date.parse(a.observedAt) - Date.parse(b.observedAt));
    const cursorOf = (row: (typeof rows)[number]) => `${row.observedAt}|${row.observationUuid}`;
    const start = rows.findIndex((row) => cursorOf(row) === url.searchParams.get("after")) + 1;
    const page = rows.slice(start, start + limit);
    const last = page.at(-1);
    return {
      runUuid: requested,
      rows: page.map((row) => ({ ...row, seriesUuid: run.project.series?.[0]?.seriesUuid ?? "" })),
      ...(last && rows.length > start + limit ? { nextCursor: cursorOf(last) } : {}),
    };
  }

  private measure(caller: Caller, rows: { observedAt: string; value: number }[]): AppMeasurementBulkResponse {
    const item = this.owner(caller);
    const project = this.projectOf(item);
    if (item.observations.length + rows.length > (this.options.maxMeasurements ?? 20_000)) throw new Problem(422, "app_item_measurement_limit");
    item.observations.push(...rows.map((row) => ({ observationUuid: crypto.randomUUID(), observedAt: row.observedAt, value: row.value })));
    const response: AppMeasurementBulkResponse = {
      importId: crypto.randomUUID(),
      accepted: rows.length,
      rejected: 0,
      results: rows.map((_, rowIndex) => ({ rowIndex, success: true, observationUuid: crypto.randomUUID() })),
    };
    const target = project.target;
    if (target?.state === "active" && rows.some((row) => row.value >= target.targetValue)) {
      target.state = "completed";
      target.completedAt = new Date().toISOString();
      response.completedTargetUuid = target.targetUuid;
    }
    this.touch(item);
    this.evaluateAlerts(item);
    return response;
  }

  private estimate(caller: Caller, body: { estimatedAt?: string; lowDate: string; highDate: string; note?: string }): AppProjectEstimate {
    const item = this.owner(caller);
    const estimate: AppProjectEstimate = {
      estimateUuid: crypto.randomUUID(),
      estimatedAt: body.estimatedAt ?? new Date().toISOString(),
      lowDate: body.lowDate,
      highDate: body.highDate,
      note: body.note ?? "",
    };
    item.estimates.push(estimate);
    this.touch(item);
    return estimate;
  }

  private estimateList(item: Stored): AppProjectEstimateList {
    const targetDate = item.project?.delivery.targetDate;
    const list: AppProjectEstimateList = { estimates: item.estimates, ...(targetDate ? { deliveryTargetDate: targetDate } : {}) };
    const latest = item.estimates.at(-1);
    if (!latest) return list;
    const low = Date.parse(latest.lowDate);
    const high = Date.parse(latest.highDate);
    const previous = item.estimates.at(-2);
    list.latest = { estimate: latest, ageDays: (Date.now() - Date.parse(latest.estimatedAt)) / DAY_MS };
    if (targetDate) list.latest.chanceByDeliveryTarget = Math.min(1, Math.max(0, (Date.parse(targetDate) - low) / Math.max(high - low, DAY_MS)));
    if (previous) {
      list.latest.movementDays = Math.round(((low + high) / 2 - (Date.parse(previous.lowDate) + Date.parse(previous.highDate)) / 2) / DAY_MS);
    }
    return list;
  }

  private addEntry(caller: Caller, token: string): AppLinkCollectionEntry {
    const item = this.owner(caller);
    const link = this.links.get(token);
    const target = link ? this.items.get(link.itemUuid) : undefined;
    if (!target) throw new Problem(404, "app_item_not_found");
    if (target.kind === "link_collection") throw new Problem(422, "app_item_not_collectable");
    const entry: AppLinkCollectionEntry = {
      entryUuid: crypto.randomUUID(),
      itemUuid: target.uuid,
      kind: target.kind,
      ...(link?.role === "share" ? { shareToken: token } : {}),
      position: item.entries.length,
      createdAt: new Date().toISOString(),
    };
    item.entries.push(entry);
    this.touch(item);
    return entry;
  }

  // ---- Forecasts: a least-squares line through the measurements, enough to drive the pages ----

  private runForecast(caller: Caller, request: { method?: string; forecastFrom?: string }): AppForecastRun {
    const item = this.owner(caller);
    const project = this.projectOf(item);
    const from = request.forecastFrom ? Date.parse(request.forecastFrom) : Number.NEGATIVE_INFINITY;
    const points = item.observations
      .map((row) => ({ t: Date.parse(row.observedAt), v: row.value }))
      .filter((point) => point.t >= from)
      .sort((a, b) => a.t - b.t);
    const run: AppForecastRun = {
      forecastRunUuid: crypto.randomUUID(),
      projectUuid: project.projectUuid,
      status: "completed",
      method: request.method ?? "bayesian_linear_regression",
      generatedAt: new Date().toISOString(),
      inputCount: points.length,
      sampleCount: 1000,
      seed: 1,
      percentiles: {},
      provenance: {},
      ...(request.forecastFrom ? { forecastFrom: request.forecastFrom } : {}),
    };
    const fit = points.length >= 3 ? lineThrough(points) : null;
    const last = points.at(-1);
    const target = project.target;
    if (fit && last && target && fit.slope > 0) {
      const finish = last.t + (target.targetValue - last.v) / fit.slope;
      const spread = Math.max(DAY_MS, (finish - last.t) * 0.25);
      const lower = finish - spread;
      const upper = finish + spread;
      const deadline = target.targetDate ? Date.parse(target.targetDate) : null;
      run.percentiles = { p50: iso(finish), p05: iso(lower), p95: iso(upper) };
      run.counter = {
        completionInterval: { confidence: 0.9, lower: iso(lower), upper: iso(upper) },
        ...(deadline === null ? {} : { deadlineProbability: Math.min(0.99, Math.max(0.01, 0.5 + (deadline - finish) / (4 * spread))) }),
        rate: { perDay: fit.slope * DAY_MS, perHour: (fit.slope * DAY_MS) / 24, perMinute: (fit.slope * DAY_MS) / 1440, perSecond: fit.slope * 1000 },
        pooledRunCount: 1,
        detail: {
          arrivalHistogram: {
            bins: [0, 1, 2, 3, 4, 5].map((index) => ({
              start: iso(lower + (index * (upper - lower)) / 6),
              end: iso(lower + ((index + 1) * (upper - lower)) / 6),
              count: [40, 140, 320, 300, 150, 50][index] ?? 0,
            })),
            neverCount: 0,
          },
          posteriorLines: [0.8, 0.9, 1, 1.1, 1.2].map((factor) => ({
            points: [
              { at: iso(last.t), value: last.v },
              { at: iso(last.t + (target.targetValue - last.v) / (fit.slope * factor)), value: target.targetValue },
            ],
          })),
        },
      };
    }
    item.runs.push(run);
    this.evaluateAlerts(item);
    return run;
  }

  private latest(request: FakeRequest, caller: Caller): FakeResponse {
    const run = caller.item.runs.at(-1);
    if (!run) return { status: 204, headers: {} };
    return this.conditional(request, `"run-${caller.item.runs.length}"`, () => run);
  }

  private story(item: Stored): AppForecastStory {
    const project = this.projectOf(item);
    return {
      projectUuid: project.projectUuid,
      projectName: project.name,
      projectKind: project.kind,
      state: "ready",
      truncated: false,
      target: { available: true, label: project.target?.name ?? "", value: project.target?.targetValue ?? 0, ...(project.target?.targetDate ? { deadline: project.target.targetDate } : {}) },
      observations: item.observations.map(({ observedAt, value }) => ({ observedAt, value })),
      snapshots: [],
      delivery: { estimates: [] },
      presentation: {
        version: 1,
        presetId: "forecast-story",
        renderer: "svg",
        caption: "",
        summary: "",
        nonColorEncoding: "",
        width: 640,
        height: 280,
        layers: [],
        references: [],
        tableColumns: [],
        tableRows: [],
      },
      trust: { state: "ok", evidence: "", observationCount: item.observations.length, snapshotCount: 0 },
      provenance: { owner: "fake", generatedAt: new Date().toISOString() },
    };
  }

  // ---- Models: each input's midpoint and spread, enough to drive the pages ----

  private saveVersion(item: Stored, quantities: AppModelQuantity[], note: string): void {
    const model = item.model;
    if (!model) throw new Problem(409, "app_item_wrong_kind");
    model.latestVersion += 1;
    model.version = { versionUuid: crypto.randomUUID(), versionNumber: model.latestVersion, note, quantities, createdAt: new Date().toISOString() };
  }

  private runModel(caller: Caller, sensitivityOutput: string | undefined): AppModelRun {
    const item = this.owner(caller);
    const version = item.model?.version;
    if (!item.model || !version) throw new Problem(409, "app_model_version_missing");
    const quantities = this.modelQuantities(version.quantities);
    const inputs = version.quantities.filter((quantity) => quantity.kind === "input").map((quantity) => quantity.name);
    const run: AppModelRun = {
      runUuid: crypto.randomUUID(),
      modelUuid: item.model.modelUuid,
      versionNumber: version.versionNumber,
      trigger: "request",
      seed: 1,
      sampleCount: 10000,
      createdAt: new Date().toISOString(),
      quantities,
      boundInputs: [],
      ...(sensitivityOutput
        ? { sensitivityOutput, sensitivity: { output: sensitivityOutput, inputs: inputs.map((name, index) => ({ name, rankCorrelation: 0.8 / (index + 1), share: 1 / inputs.length })) } }
        : {}),
    };
    item.modelRuns.push(run);
    this.touch(item);
    return run;
  }

  private calculateModel(caller: Caller, request: AppModelCalculateRequest): AppModelCalculateResult {
    const model = caller.item.model;
    if (!model?.version) throw new Problem(409, "app_model_version_missing");
    const overrides = new Map((request.inputs ?? []).map(({ name, input }) => [name, input]));
    const quantities = model.version.quantities.map((quantity) =>
      quantity.kind === "input" ? { ...quantity, input: overrides.get(quantity.name) ?? quantity.input } : quantity);
    return {
      modelUuid: model.modelUuid, versionNumber: model.version.versionNumber,
      seed: request.seed ?? 1, sampleCount: request.sampleCount ?? 10000,
      quantities: this.modelQuantities(quantities).filter(({ name }) => request.outputs.includes(name)),
    };
  }

  private modelQuantities(quantities: AppModelQuantity[]): AppModelQuantityResult[] {
    const centre = new Map<string, number>();
    return quantities.map((quantity) => {
      let mid = 0;
      let spread = 0;
      if (quantity.kind === "input" && quantity.input.shape === "point") mid = quantity.input.value;
      if (quantity.kind === "input" && quantity.input.shape === "range") {
        mid = (quantity.input.low + quantity.input.high) / 2;
        spread = (quantity.input.high - quantity.input.low) / 2;
      }
      if (quantity.kind === "formula") {
        // Products and sums of named quantities only; the real engine parses full formulas.
        const values = (quantity.formula.match(/[A-Za-z_]\w*/g) ?? []).map((name) => centre.get(name) ?? 0);
        mid = quantity.formula.includes("*") ? values.reduce((product, value) => product * value, 1) : values.reduce((sum, value) => sum + value, 0);
        spread = Math.abs(mid) * 0.2;
      }
      centre.set(quantity.name, mid);
      return {
        name: quantity.name,
        summary: {
          mean: mid,
          stdDev: spread / 1.645,
          percentiles: { p5: mid - spread, p25: mid - spread / 2, p50: mid, p75: mid + spread / 2, p95: mid + spread },
          histogram: { min: mid - spread, max: mid + spread, counts: [1, 3, 8, 15, 22, 22, 15, 8, 3, 1] },
        },
      };
    });
  }

  // ---- Alerts ----

  private alertSettings(item: Stored): AppAlertSettings {
    return { rules: item.alerts.rules, webhooks: item.alerts.webhooks, deliveryAvailable: true };
  }

  private addRule(item: Stored, spec: AppAlertRuleSpec): AppAlertRule {
    const rule: AppAlertRule = { ...spec, ruleUuid: crypto.randomUUID(), conditionMet: false, crossings: 0, createdAt: new Date().toISOString() };
    item.alerts.rules.push(rule);
    return rule;
  }

  private addWebhook(item: Stored, endpoint: string): { webhook: AppAlertWebhook; signingSecret: string } {
    if (!endpoint.startsWith("https://")) throw new Problem(400, "app_alert_rule_invalid");
    const webhook: AppAlertWebhook = { webhookUuid: crypto.randomUUID(), kind: "webhook", endpoint, createdAt: new Date().toISOString() };
    item.alerts.webhooks.push(webhook);
    return { webhook, signingSecret: `whsec_${randomToken()}` };
  }

  private subscribe(caller: Caller): { subscriptionUuid: string; createdAt: string } {
    const item = this.owner(caller);
    if (!caller.user) throw new Problem(401, "app_sign_in_required");
    if (this.options.signedInUsersHaveVerifiedEmail === false) {
      throw new Problem(422, "app_alert_no_verified_email", "Email alerts need a verified email address on your account. Verify it, then sign in again.");
    }
    item.alerts.subscribers.add(caller.user);
    return { subscriptionUuid: crypto.randomUUID(), createdAt: new Date().toISOString() };
  }

  private evaluateAlerts(item: Stored): void {
    const target = item.project?.target;
    const counter = item.runs.at(-1)?.counter;
    for (const rule of item.alerts.rules) {
      let met = rule.conditionMet;
      if (rule.type === "target_reached") met = target?.state === "completed";
      if (rule.type === "deadline_probability_below" && counter?.deadlineProbability !== undefined) met = counter.deadlineProbability < (rule.threshold ?? 0);
      if (rule.type === "forecast_moved_inside_target" && counter?.completionInterval && target?.targetDate) {
        met = Date.parse(counter.completionInterval.upper) <= Date.parse(target.targetDate);
      }
      if (met && !rule.conditionMet) {
        rule.crossings += 1;
        for (const webhook of item.alerts.webhooks) {
          const now = new Date().toISOString();
          item.alerts.deliveries.push({
            deliveryUuid: crypto.randomUUID(),
            ruleUuid: rule.ruleUuid,
            ruleType: rule.type,
            crossing: rule.crossings,
            channel: "webhook",
            webhookUuid: webhook.webhookUuid,
            outcome: "sent",
            attempts: 1,
            createdAt: now,
            updatedAt: now,
          });
        }
      }
      rule.conditionMet = met;
    }
  }
}

function iso(ms: number): string {
  return new Date(ms).toISOString();
}

function lineThrough(points: { t: number; v: number }[]): { slope: number } {
  const n = points.length;
  const meanT = points.reduce((sum, point) => sum + point.t, 0) / n;
  const meanV = points.reduce((sum, point) => sum + point.v, 0) / n;
  const covariance = points.reduce((sum, point) => sum + (point.t - meanT) * (point.v - meanV), 0);
  const variance = points.reduce((sum, point) => sum + (point.t - meanT) ** 2, 0);
  return { slope: variance === 0 ? 0 : covariance / variance };
}
