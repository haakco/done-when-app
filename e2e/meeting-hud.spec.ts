import { createHash, randomUUID } from "node:crypto";
import http, { type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { pathToFileURL } from "node:url";
import { expect, test, type BrowserContext, type ConsoleMessage, type Page } from "@playwright/test";
import type {
  AppendEventsRequestDto,
  CreateRunRequestDto,
  FinishRunRequestDto,
  LibraryTypeSummaryDto,
  MeetingRunDto,
  MeetingTypeDto,
  RunNoteDto,
  RunRatingDto,
  RunRollCallDto,
  RunSnapshotDto,
  RunSummaryDto,
  SaveMeetingTypeRequestDto,
  TimingEventDto,
  UpdateBoundsRequestDto,
  UpdateRatingsRequestDto,
  UpsertNoteRequestDto,
  UpsertRollCallRequestDto,
} from "../src/data/meeting-hud-api";
import { OWNER_TOKEN_STORAGE_KEY } from "../src/data/meeting-hud-api";
import { parseMeetingYaml } from "../src/lib/meeting-hud-core";
import { FakeCustd } from "./fake-custd";

const OWNER_TOKEN = "test-owner-token-daily-standup";
const OWNER_COOKIE = "done_when_owner_token";
const OWNER_HEADER = "x-donewhen-owner-token";

const STANDUP_TYPE_ID = "daily-standup";
const FINISHED_RUN_ID = "finished-standup-run";
const FINISHED_SHARE_TOKEN = "finished-share-token-0123456789abcdef";

const DAILY_STANDUP_YAML = `title: Daily Standup
durationMinutes: 15
participants:
  - Alex
  - Blair
  - Casey
sections:
  - slug: check-in
    title: Check-in
    weight: 1
    todos:
      - slug: alex
        title: Alex update
      - slug: blair
        title: Blair update
  - slug: blockers
    title: Blockers
    weight: 2
    todos:
      - slug: casey
        title: Casey review
      - slug: triage
        title: Triage blockers
  - slug: wrap-up
    title: Wrap-up
    weight: 1
    todos:
      - slug: confirm
        title: Confirm next steps
`;

interface SsrServerModule {
  createSsrServer: (opts: { distDir: string; apiOrigin: string }) => Server;
}

interface StoredRun {
  run: MeetingRunDto;
  events: TimingEventDto[];
  notes: Map<string, RunNoteDto>;
  rollCall?: RunRollCallDto;
  ratings: Map<string, RunRatingDto>;
  shareToken?: string;
}

interface FakeApiState {
  types: Map<string, MeetingTypeDto>;
  runs: Map<string, StoredRun>;
  shareTokens: Map<string, string>;
  noteWrites: { runId: string; noteId: string; body: string; kind: string }[];
  clockMs: () => number;
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function iso(ms: number): string {
  return new Date(ms).toISOString();
}

function sendJson(res: ServerResponse, status: number, payload: unknown): void {
  const body = JSON.stringify(payload);
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Cache-Control": "no-store",
  });
  res.end(body);
}

function sendError(res: ServerResponse, status: number, error: string, message: string): void {
  sendJson(res, status, { error, message });
}

function readJsonBody(req: IncomingMessage): Promise<unknown> {
  return new Promise((resolveBody, rejectBody) => {
    const chunks: Buffer[] = [];
    req.on("data", (chunk: Buffer) => {
      chunks.push(chunk);
    });
    req.on("end", () => {
      const raw = Buffer.concat(chunks).toString("utf8");
      if (raw.length === 0) {
        resolveBody(null);
        return;
      }
      try {
        resolveBody(JSON.parse(raw) as unknown);
      } catch (err) {
        rejectBody(err instanceof Error ? err : new Error("Invalid JSON body"));
      }
    });
    req.on("error", rejectBody);
  });
}

function toRunSummary(run: MeetingRunDto): RunSummaryDto {
  return {
    id: run.id,
    templateId: run.templateId,
    templateHash: run.templateHash,
    startedAt: run.startedAt,
    durationMinutes: run.durationMinutes,
    ...(run.completedAt === undefined ? {} : { completedAt: run.completedAt }),
    changeSeq: run.changeSeq,
    ...(run.finishSummary === undefined ? {} : { finishSummary: run.finishSummary }),
  };
}

function buildSnapshot(stored: StoredRun, nowIso: string): RunSnapshotDto {
  return {
    run: stored.run,
    events: stored.events,
    notes: Array.from(stored.notes.values()),
    ...(stored.rollCall === undefined ? {} : { rollCall: stored.rollCall }),
    ratings: Array.from(stored.ratings.values()),
    serverTime: nowIso,
  };
}

function buildLibrary(state: FakeApiState, nowIso: string) {
  const allRuns = Array.from(state.runs.values()).map((entry) => entry.run);
  const unfinished = allRuns
    .filter((run) => run.completedAt === undefined)
    .sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt));
  const completed = allRuns
    .filter((run) => run.completedAt !== undefined)
    .sort((a, b) => Date.parse(b.completedAt ?? b.startedAt) - Date.parse(a.completedAt ?? a.startedAt));

  const types: LibraryTypeSummaryDto[] = Array.from(state.types.values())
    .filter((entry) => entry.deletedAt === undefined)
    .map((entry) => {
      const runsForType = allRuns.filter((run) => run.templateId === entry.id);
      const doneRuns = runsForType.filter((run) => run.completedAt !== undefined);
      const activeRuns = runsForType.filter((run) => run.completedAt === undefined);
      const durations = doneRuns
        .map((run) => run.finishSummary?.actualDurationSeconds)
        .filter((val): val is number => typeof val === "number");
      const avgDuration =
        durations.length > 0
          ? durations.reduce((sum, val) => sum + val, 0) / durations.length
          : undefined;
      return {
        id: entry.id,
        title: entry.title,
        version: entry.version,
        contentHash: entry.contentHash,
        deleted: false,
        runCount: runsForType.length,
        unfinishedCount: activeRuns.length,
        completedCount: doneRuns.length,
        ...(avgDuration === undefined ? {} : { averageActualDurationSeconds: avgDuration }),
        averageSectionElapsedSeconds: {},
      };
    });

  const current = unfinished[0];
  const latestRun = allRuns.sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt))[0];

  return {
    ...(latestRun === undefined ? {} : { latestRunId: latestRun.id }),
    ...(current === undefined ? {} : { current: toRunSummary(current) }),
    unfinished: unfinished.map(toRunSummary),
    completed: completed.map(toRunSummary),
    types,
    serverTime: nowIso,
  };
}

function seedState(): FakeApiState {
  const now = Date.now();
  const createdAt = iso(now - 2 * 60 * 60_000);
  const startedAt = iso(now - 45 * 60_000);
  const midAt = iso(now - 40 * 60_000);
  const completedAt = iso(now - 30 * 60_000);

  const standupType: MeetingTypeDto = {
    id: STANDUP_TYPE_ID,
    title: "Daily Standup",
    yamlContent: DAILY_STANDUP_YAML,
    contentHash: sha256(DAILY_STANDUP_YAML),
    version: 1,
    createdAt,
    updatedAt: createdAt,
  };

  const finishedEvents: TimingEventDto[] = [
    {
      id: "ev-fin-1",
      runId: FINISHED_RUN_ID,
      seq: 1,
      path: "check-in/alex",
      eventType: "activated",
      timestamp: startedAt,
      createdAt: startedAt,
    },
    {
      id: "ev-fin-2",
      runId: FINISHED_RUN_ID,
      seq: 2,
      path: "check-in/alex",
      eventType: "completed",
      timestamp: midAt,
      createdAt: midAt,
    },
    {
      id: "ev-fin-3",
      runId: FINISHED_RUN_ID,
      seq: 3,
      path: "check-in/alex",
      eventType: "deactivated",
      timestamp: midAt,
      createdAt: midAt,
    },
    {
      id: "ev-fin-4",
      runId: FINISHED_RUN_ID,
      seq: 4,
      path: "blockers/casey",
      eventType: "activated",
      timestamp: midAt,
      createdAt: midAt,
    },
    {
      id: "ev-fin-5",
      runId: FINISHED_RUN_ID,
      seq: 5,
      path: "blockers/casey",
      eventType: "completed",
      timestamp: completedAt,
      createdAt: completedAt,
    },
  ];

  const finishedNotes = new Map<string, RunNoteDto>([
    [
      "note-alex",
      {
        id: "note-alex",
        runId: FINISHED_RUN_ID,
        path: "check-in/alex",
        kind: "item",
        body: "Alex shipped the SSR smoke check",
        revision: 1,
        createdAt: midAt,
        updatedAt: midAt,
      },
    ],
    [
      "spinoff-1",
      {
        id: "spinoff-1",
        runId: FINISHED_RUN_ID,
        path: "blockers/casey",
        kind: "spin-off",
        body: "Casey to check mobile rail sizing",
        revision: 1,
        createdAt: completedAt,
        updatedAt: completedAt,
      },
    ],
  ]);

  const finishedRun: StoredRun = {
    run: {
      id: FINISHED_RUN_ID,
      templateId: STANDUP_TYPE_ID,
      templateHash: standupType.contentHash,
      resolvedTemplateYaml: DAILY_STANDUP_YAML,
      startedAt,
      durationMinutes: 15,
      activePath: "blockers/casey",
      completedAt,
      changeSeq: 7,
      finishSummary: {
        actualDurationSeconds: 900,
        sectionElapsedSeconds: {
          "check-in": 300,
          blockers: 600,
          "wrap-up": 0,
        },
        leafElapsedSeconds: {
          "check-in/alex": 300,
          "blockers/casey": 600,
        },
      },
      createdAt: startedAt,
      updatedAt: completedAt,
    },
    events: finishedEvents,
    notes: finishedNotes,
    ratings: new Map(),
    shareToken: FINISHED_SHARE_TOKEN,
  };

  return {
    types: new Map([[STANDUP_TYPE_ID, standupType]]),
    runs: new Map([[FINISHED_RUN_ID, finishedRun]]),
    shareTokens: new Map([[FINISHED_SHARE_TOKEN, FINISHED_RUN_ID]]),
    noteWrites: [],
    clockMs: () => Date.now(),
  };
}

function createActiveRun(
  state: FakeApiState,
  runId: string,
  startedAtMs: number,
  durationMinutes = 15,
): { runId: string; shareToken: string; startedAtMs: number } {
  const startedAt = iso(startedAtMs);
  const shareToken = `share-${randomUUID().replaceAll("-", "")}`;
  const stored: StoredRun = {
    run: {
      id: runId,
      templateId: STANDUP_TYPE_ID,
      templateHash: sha256(DAILY_STANDUP_YAML),
      resolvedTemplateYaml: DAILY_STANDUP_YAML,
      startedAt,
      durationMinutes,
      activePath: "check-in/alex",
      changeSeq: 1,
      createdAt: startedAt,
      updatedAt: startedAt,
    },
    events: [
      {
        id: `init-${runId}`,
        runId,
        seq: 1,
        path: "check-in/alex",
        eventType: "activated",
        timestamp: startedAt,
        createdAt: startedAt,
      },
    ],
    notes: new Map(),
    ratings: new Map(),
    shareToken,
  };
  state.runs.set(runId, stored);
  state.shareTokens.set(shareToken, runId);
  return { runId, shareToken, startedAtMs };
}

function decodePart(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

async function handleApiRequest(
  req: IncomingMessage,
  res: ServerResponse,
  state: FakeApiState,
): Promise<void> {
  const method = req.method ?? "GET";
  const url = new URL(req.url ?? "/", "http://127.0.0.1");
  const path = url.pathname;
  const nowIso = iso(state.clockMs());

  if (method === "POST" && path === "/api/v1/owner-links") {
    sendJson(res, 201, { ownerToken: OWNER_TOKEN, serverTime: nowIso });
    return;
  }

  const shareMatch = /^\/api\/v1\/share\/([^/]+)$/.exec(path);
  if (method === "GET" && shareMatch?.[1]) {
    const token = decodePart(shareMatch[1]);
    const runId = state.shareTokens.get(token);
    const stored = runId ? state.runs.get(runId) : undefined;
    if (!stored) {
      sendError(res, 404, "not_found", "Share link not found.");
      return;
    }
    sendJson(res, 200, buildSnapshot(stored, nowIso));
    return;
  }

  if (method === "POST" && /^\/api\/v1\/share\/[^/]+\/realtime-grant$/.test(path)) {
    sendError(res, 503, "realtime_unavailable", "Realtime push unavailable.");
    return;
  }

  const tokenHeader = req.headers[OWNER_HEADER];
  if (typeof tokenHeader !== "string" || tokenHeader.trim() !== OWNER_TOKEN) {
    sendError(res, 401, "unauthorized", "Missing or invalid owner token.");
    return;
  }

  if (method === "GET" && path === "/api/v1/library") {
    sendJson(res, 200, buildLibrary(state, nowIso));
    return;
  }

  if (method === "GET" && path === "/api/v1/meeting-types") {
    const types = Array.from(state.types.values())
      .filter((t) => t.deletedAt === undefined)
      .map(({ id, title, contentHash, version, createdAt, updatedAt }) => ({
        id,
        title,
        contentHash,
        version,
        createdAt,
        updatedAt,
      }));
    sendJson(res, 200, { types, serverTime: nowIso });
    return;
  }

  const typeMatch = /^\/api\/v1\/meeting-types\/([^/]+)$/.exec(path);
  if (typeMatch?.[1]) {
    const id = decodePart(typeMatch[1]);
    if (method === "GET") {
      const entry = state.types.get(id);
      if (!entry || entry.deletedAt !== undefined) {
        sendError(res, 404, "not_found", "Meeting type not found.");
        return;
      }
      sendJson(res, 200, { type: entry, serverTime: nowIso });
      return;
    }
    if (method === "PUT") {
      const body = (await readJsonBody(req)) as SaveMeetingTypeRequestDto;
      const existing = state.types.get(id);
      const next: MeetingTypeDto = {
        id,
        title: body.title,
        yamlContent: body.yamlContent,
        contentHash: sha256(body.yamlContent),
        version: (existing?.version ?? 0) + 1,
        createdAt: existing?.createdAt ?? nowIso,
        updatedAt: nowIso,
      };
      state.types.set(id, next);
      sendJson(res, 200, { type: next, serverTime: nowIso });
      return;
    }
    if (method === "DELETE") {
      const existing = state.types.get(id);
      if (existing) {
        state.types.set(id, { ...existing, deletedAt: nowIso, updatedAt: nowIso });
      }
      res.writeHead(204);
      res.end();
      return;
    }
  }

  if (method === "POST" && path === "/api/v1/meeting-runs") {
    const body = (await readJsonBody(req)) as CreateRunRequestDto;
    const initTs = body.initialTimestamp ?? body.startedAt;
    const stored: StoredRun = {
      run: {
        id: body.id,
        templateId: body.templateId,
        templateHash: body.templateHash,
        resolvedTemplateYaml: body.resolvedTemplateYaml,
        startedAt: body.startedAt,
        durationMinutes: body.durationMinutes,
        activePath: body.initialPath,
        changeSeq: 1,
        createdAt: nowIso,
        updatedAt: nowIso,
      },
      events: [
        {
          id: body.initialEventId,
          runId: body.id,
          seq: 1,
          path: body.initialPath,
          eventType: "activated",
          timestamp: initTs,
          createdAt: nowIso,
        },
      ],
      notes: new Map(),
      ratings: new Map(),
    };
    state.runs.set(body.id, stored);
    sendJson(res, 201, { run: stored.run, events: stored.events, serverTime: nowIso });
    return;
  }

  const runActionMatch = /^\/api\/v1\/meeting-runs\/([^/]+)(?:\/(.+))?$/.exec(path);
  if (runActionMatch?.[1]) {
    const runId = decodePart(runActionMatch[1]);
    const subPath = runActionMatch[2] ?? "";
    const stored = state.runs.get(runId);
    if (!stored) {
      sendError(res, 404, "not_found", "Meeting run not found.");
      return;
    }

    if (method === "GET" && subPath === "") {
      sendJson(res, 200, buildSnapshot(stored, nowIso));
      return;
    }

    if (method === "DELETE" && subPath === "") {
      state.runs.delete(runId);
      if (stored.shareToken) {
        state.shareTokens.delete(stored.shareToken);
      }
      res.writeHead(204);
      res.end();
      return;
    }

    if (method === "PATCH" && subPath === "bounds") {
      const body = (await readJsonBody(req)) as UpdateBoundsRequestDto;
      stored.run = {
        ...stored.run,
        startedAt: body.startedAt,
        durationMinutes: body.durationMinutes,
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, { run: stored.run, serverTime: nowIso });
      return;
    }

    if (method === "POST" && subPath === "events") {
      const body = (await readJsonBody(req)) as AppendEventsRequestDto;
      const existingIds = new Set(stored.events.map((ev) => ev.id));
      let nextActive = stored.run.activePath;
      for (const item of body.events) {
        if (existingIds.has(item.id)) continue;
        existingIds.add(item.id);
        const seq = stored.events.length + 1;
        stored.events.push({
          id: item.id,
          runId,
          seq,
          path: item.path,
          eventType: item.eventType,
          timestamp: item.timestamp,
          createdAt: nowIso,
        });
        if (item.eventType === "activated") {
          nextActive = item.path;
        }
      }
      stored.run = {
        ...stored.run,
        ...(nextActive === undefined ? {} : { activePath: nextActive }),
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, {
        events: stored.events,
        changeSeq: stored.run.changeSeq,
        serverTime: nowIso,
      });
      return;
    }

    const noteMatch = /^notes\/([^/]+)$/.exec(subPath);
    if (method === "PUT" && noteMatch?.[1]) {
      const noteId = decodePart(noteMatch[1]);
      const body = (await readJsonBody(req)) as UpsertNoteRequestDto;
      const prev = stored.notes.get(noteId);
      const saved: RunNoteDto = {
        id: noteId,
        runId,
        ...(body.path === undefined ? {} : { path: body.path }),
        kind: body.kind,
        body: body.body,
        revision: (prev?.revision ?? 0) + 1,
        createdAt: prev?.createdAt ?? nowIso,
        updatedAt: nowIso,
      };
      stored.notes.set(noteId, saved);
      state.noteWrites.push({ runId, noteId, body: body.body, kind: body.kind });
      stored.run = {
        ...stored.run,
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, {
        note: saved,
        changeSeq: stored.run.changeSeq,
        serverTime: nowIso,
      });
      return;
    }

    if (method === "PUT" && subPath === "roll-call") {
      const body = (await readJsonBody(req)) as UpsertRollCallRequestDto;
      const saved: RunRollCallDto = {
        runId,
        data: body.data,
        revision: (stored.rollCall?.revision ?? 0) + 1,
        updatedAt: nowIso,
      };
      stored.rollCall = saved;
      stored.run = {
        ...stored.run,
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, {
        rollCall: saved,
        changeSeq: stored.run.changeSeq,
        serverTime: nowIso,
      });
      return;
    }

    if (method === "PUT" && subPath === "ratings") {
      const body = (await readJsonBody(req)) as UpdateRatingsRequestDto;
      for (const update of body.ratings) {
        const key = `${update.path}::${update.participant}`;
        if (update.score === null) {
          stored.ratings.delete(key);
        } else {
          stored.ratings.set(key, {
            runId,
            path: update.path,
            participant: update.participant,
            score: update.score,
            updatedAt: nowIso,
          });
        }
      }
      stored.run = {
        ...stored.run,
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, {
        ratings: Array.from(stored.ratings.values()),
        changeSeq: stored.run.changeSeq,
        serverTime: nowIso,
      });
      return;
    }

    if (method === "POST" && subPath === "finish") {
      const body = (await readJsonBody(req)) as FinishRunRequestDto;
      const didComplete = stored.run.completedAt === undefined;
      const completedAt = stored.run.completedAt ?? body.completedAt ?? nowIso;
      stored.run = {
        ...stored.run,
        completedAt,
        finishSummary: body.summary,
        changeSeq: stored.run.changeSeq + 1,
        updatedAt: nowIso,
      };
      sendJson(res, 200, { run: stored.run, didComplete, serverTime: nowIso });
      return;
    }

    if (method === "POST" && subPath === "share-link") {
      const shareToken = stored.shareToken ?? `share-${randomUUID().replaceAll("-", "")}`;
      stored.shareToken = shareToken;
      state.shareTokens.set(shareToken, runId);
      sendJson(res, 200, { runId, shareToken, serverTime: nowIso });
      return;
    }

    if (method === "POST" && subPath === "realtime-grant") {
      sendError(res, 503, "realtime_unavailable", "Realtime push unavailable.");
      return;
    }
  }

  sendError(res, 404, "not_found", `Unhandled route: ${method} ${path}`);
}

async function configureDiscovery(context: BrowserContext, ssrUrl: string, delayMs = 0): Promise<void> {
  const discovery = new FakeCustd({ origin: ssrUrl }).discovery();
  await context.route("**/.well-known/custd.json", async (route) => {
    await delay(delayMs);
    await route.fulfill({
      status: 200,
      contentType: "application/json; charset=utf-8",
      body: JSON.stringify(discovery),
    });
  });
}

async function seedOwnerContext(context: BrowserContext, ssrUrl: string): Promise<void> {
  await configureDiscovery(context, ssrUrl);
  await context.addCookies([
    {
      name: OWNER_COOKIE,
      value: OWNER_TOKEN,
      url: ssrUrl,
      sameSite: "Lax",
    },
  ]);
  await context.addInitScript(
    ({ key, value }: { key: string; value: string }) => {
      try {
        window.localStorage.setItem(key, value);
      } catch {
        // Ignore storage restrictions.
      }
    },
    { key: OWNER_TOKEN_STORAGE_KEY, value: OWNER_TOKEN },
  );
}

function attachDiagnosticListeners(page: Page): {
  consoleErrors: string[];
  hydrationWarnings: string[];
  pageErrors: string[];
  httpErrors: string[];
} {
  const consoleErrors: string[] = [];
  const hydrationWarnings: string[] = [];
  const pageErrors: string[] = [];
  const httpErrors: string[] = [];

  page.on("console", (msg: ConsoleMessage) => {
    const text = msg.text();
    if (msg.type() === "error") {
      consoleErrors.push(text);
    }
    if (/hydrat|mismatch|did not match|text content does not match/i.test(text)) {
      hydrationWarnings.push(`[${msg.type()}] ${text}`);
    }
  });
  page.on("pageerror", (err: Error) => {
    pageErrors.push(err.message);
  });
  page.on("response", (res) => {
    if (res.status() >= 400) {
      httpErrors.push(`${res.status()} ${res.url()}`);
    }
  });

  return { consoleErrors, hydrationWarnings, pageErrors, httpErrors };
}

async function listen(server: Server): Promise<string> {
  await new Promise<void>((resolveListen, rejectListen) => {
    server.once("error", rejectListen);
    server.listen(0, "127.0.0.1", () => {
      resolveListen();
    });
  });
  const addr = server.address() as AddressInfo;
  return `http://127.0.0.1:${addr.port}`;
}

async function closeServer(server: Server | undefined): Promise<void> {
  if (!server) return;
  await new Promise<void>((resolveClose) => {
    server.close(() => {
      resolveClose();
    });
  });
}

async function assertRailGeometryInvariants(page: Page): Promise<void> {
  const report = await page.evaluate(() => {
    const rail = document.querySelector(".hud-rail");
    if (!rail) {
      return { ok: false, reason: "Missing .hud-rail element" };
    }
    const railRect = rail.getBoundingClientRect();
    const tol = 2.0;

    const overflowPx = document.documentElement.scrollWidth - window.innerWidth;
    if (overflowPx > 1) {
      return {
        ok: false,
        reason: `Horizontal page overflow: scrollWidth=${document.documentElement.scrollWidth} innerWidth=${window.innerWidth}`,
      };
    }

    const sectionEls = Array.from(rail.querySelectorAll("[data-rail-section]"));
    if (sectionEls.length === 0) {
      return { ok: false, reason: "No [data-rail-section] elements rendered" };
    }

    const sections = sectionEls
      .map((el) => ({
        slug: el.getAttribute("data-rail-section") ?? "",
        rect: el.getBoundingClientRect(),
      }))
      .sort((a, b) => a.rect.top - b.rect.top);

    const firstSection = sections[0];
    const lastSection = sections[sections.length - 1];
    if (!firstSection || !lastSection) {
      return { ok: false, reason: "Sections array empty" };
    }

    if (Math.abs(firstSection.rect.top - railRect.top) > tol) {
      return {
        ok: false,
        reason: `I1 violated: first section top (${firstSection.rect.top}) != rail top (${railRect.top})`,
      };
    }
    if (Math.abs(lastSection.rect.bottom - railRect.bottom) > tol) {
      return {
        ok: false,
        reason: `I1 violated: last section bottom (${lastSection.rect.bottom}) != rail bottom (${railRect.bottom})`,
      };
    }

    for (let i = 1; i < sections.length; i += 1) {
      const prev = sections[i - 1];
      const curr = sections[i];
      if (!prev || !curr) continue;
      const gap = curr.rect.top - prev.rect.bottom;
      if (Math.abs(gap) > tol) {
        return {
          ok: false,
          reason: `I1 violated: section gap/overlap of ${gap.toFixed(2)}px between ${prev.slug} and ${curr.slug}`,
        };
      }
    }

    const leafEls = Array.from(rail.querySelectorAll("[data-rail-leaf]"));
    if (leafEls.length === 0) {
      return { ok: false, reason: "No [data-rail-leaf] elements rendered" };
    }

    const leavesBySection = new Map<
      string,
      { path: string; rect: DOMRect; el: Element }[]
    >();
    for (const el of leafEls) {
      const path = el.getAttribute("data-rail-leaf") ?? "";
      const slug = path.split("/")[0] ?? "";
      const list = leavesBySection.get(slug) ?? [];
      list.push({ path, rect: el.getBoundingClientRect(), el });
      leavesBySection.set(slug, list);
    }

    for (const sec of sections) {
      const leaves = (leavesBySection.get(sec.slug) ?? []).sort(
        (a, b) => a.rect.top - b.rect.top,
      );
      if (leaves.length === 0) continue;
      const firstLeaf = leaves[0];
      const lastLeaf = leaves[leaves.length - 1];
      if (!firstLeaf || !lastLeaf) continue;

      if (Math.abs(firstLeaf.rect.top - sec.rect.top) > tol) {
        return {
          ok: false,
          reason: `I2 violated: first leaf ${firstLeaf.path} top (${firstLeaf.rect.top}) != section ${sec.slug} top (${sec.rect.top})`,
        };
      }
      if (Math.abs(lastLeaf.rect.bottom - sec.rect.bottom) > tol) {
        return {
          ok: false,
          reason: `I2 violated: last leaf ${lastLeaf.path} bottom (${lastLeaf.rect.bottom}) != section ${sec.slug} bottom (${sec.rect.bottom})`,
        };
      }

      for (let i = 1; i < leaves.length; i += 1) {
        const prev = leaves[i - 1];
        const curr = leaves[i];
        if (!prev || !curr) continue;
        const gap = curr.rect.top - prev.rect.bottom;
        if (Math.abs(gap) > tol) {
          return {
            ok: false,
            reason: `I2 violated: leaf gap/overlap of ${gap.toFixed(2)}px between ${prev.path} and ${curr.path}`,
          };
        }
      }

      for (const leaf of leaves) {
        const fillEl = leaf.el.querySelector("[data-rail-fill]");
        if (fillEl) {
          const fillRect = fillEl.getBoundingClientRect();
          if (
            fillRect.top < leaf.rect.top - tol ||
            fillRect.bottom > leaf.rect.bottom + tol
          ) {
            return {
              ok: false,
              reason: `I3 violated: fill for ${leaf.path} (${fillRect.top}..${fillRect.bottom}) escapes leaf (${leaf.rect.top}..${leaf.rect.bottom})`,
            };
          }
        }
      }
    }

    const fillCount = rail.querySelectorAll("[data-rail-fill]").length;
    if (fillCount === 0) {
      return { ok: false, reason: "Expected at least one [data-rail-fill] element" };
    }

    const nowEl = rail.querySelector("[data-rail-now]");
    if (!nowEl) {
      return { ok: false, reason: "Missing [data-rail-now] element" };
    }
    const nowRect = nowEl.getBoundingClientRect();
    if (nowRect.top < railRect.top - tol || nowRect.bottom > railRect.bottom + tol) {
      return {
        ok: false,
        reason: `I4 violated: now-line (${nowRect.top}..${nowRect.bottom}) outside rail (${railRect.top}..${railRect.bottom})`,
      };
    }

    const activeFill = rail.querySelector(".hud-rail-fill--active");
    if (activeFill) {
      const activePath = activeFill.getAttribute("data-rail-fill") ?? "";
      const activeOverFill = rail.querySelector(`[data-rail-overfill="${activePath}"]`);
      const targetRect = (activeOverFill ?? activeFill).getBoundingClientRect();
      const nowCenter = (nowRect.top + nowRect.bottom) / 2;
      if (Math.abs(targetRect.bottom - nowCenter) > 4.0) {
        return {
          ok: false,
          reason: `I4 violated: active ${activeOverFill ? "overfill" : "fill"} bottom (${targetRect.bottom}) does not meet now-line (${nowCenter})`,
        };
      }
    }

    return {
      ok: true,
      sectionCount: sections.length,
      leafCount: leafEls.length,
      fillCount,
      railHeight: railRect.height,
    };
  });

  expect(report.ok, "reason" in report ? report.reason : "rail invariants failed").toBe(true);
}

test.describe.configure({ mode: "serial" });

test.describe("Meeting HUD Milestones W1a–W6 (real SSR server)", () => {
  let state: FakeApiState;
  let apiServer: Server | undefined;
  let ssrServer: Server | undefined;
  let ssrUrl = "";

  test.beforeAll(async () => {
    state = seedState();
    apiServer = http.createServer((req, res) => {
      void handleApiRequest(req, res, state).catch((err: unknown) => {
        if (!res.headersSent) {
          sendError(res, 500, "internal_error", err instanceof Error ? err.message : "Server error");
        }
      });
    });
    const apiOrigin = await listen(apiServer);

    const ssrModulePath = resolve("scripts/ssr-server.mjs");
    const ssrMod = (await import(pathToFileURL(ssrModulePath).href)) as SsrServerModule;
    ssrServer = ssrMod.createSsrServer({ distDir: resolve("dist"), apiOrigin });
    ssrUrl = await listen(ssrServer);
  });

  test.afterAll(async () => {
    await closeServer(ssrServer);
    await closeServer(apiServer);
  });

  // Whether sign-in is known before or after a page's own code arrives decides what it renders first.
  for (const { when, delayMs } of [{ when: "early", delayMs: 0 }, { when: "late", delayMs: 1_000 }]) {
  test(`every server-rendered page starts cleanly on a first visit, with sign-in known ${when}`, async ({ browser }) => {
    test.slow();
    const token = "a".repeat(43);
    const routes = [
      "/meet", "/mine", "/api", "/auth/callback",
      "/new/counter", "/new/project", "/new/model", "/new/meeting", "/new/plan", "/new/dashboard",
      `/meet/types/${STANDUP_TYPE_ID}`, `/meet/run/${FINISHED_RUN_ID}`, `/meet/summary/${FINISHED_RUN_ID}`,
      `/meet/share/${FINISHED_SHARE_TOKEN}`,
      `/c/${token}`, `/p/${token}`, `/m/${token}`, `/d/${token}`, `/plan/${token}`, `/edit/c#${token}`, `/embed/model/${token}`,
    ];
    const problems: string[] = [];
    for (const route of routes) {
      const context = await browser.newContext();
      try {
        await configureDiscovery(context, ssrUrl, delayMs);
        const page = await context.newPage();
        const diag = attachDiagnosticListeners(page);
        await page.goto(`${ssrUrl}${route}`, { waitUntil: "networkidle" });
        // The browser itself logs a refused request; a first visit has no right to these items.
        const errors = diag.consoleErrors.filter((text) => !text.startsWith("Failed to load resource"));
        problems.push(...[...errors, ...diag.hydrationWarnings, ...diag.pageErrors].map((text) => `${route}: ${text}`));
      } finally {
        await context.close();
      }
    }
    expect(problems).toEqual([]);
  });
  }

  test("W1a: hybrid SSR responses, static prerender, 404, and clean hydration", async ({ browser }) => {
    const meetRes = await fetch(`${ssrUrl}/meet`, {
      headers: { [OWNER_HEADER]: OWNER_TOKEN },
    });
    expect(meetRes.status).toBe(200);
    const meetHtml = await meetRes.text();
    expect(meetHtml).toContain("<h1");
    expect(meetHtml).toContain("Meetings");
    expect(meetHtml).toContain('id="__DONE_WHEN_SSR_DATA__"');
    expect(meetHtml).toContain("Daily Standup");

    const homeRes = await fetch(`${ssrUrl}/`);
    expect(homeRes.status).toBe(200);
    const homeHtml = await homeRes.text();
    expect(homeHtml).toContain("<h1");
    expect(homeHtml).not.toContain('id="__DONE_WHEN_SSR_DATA__"');

    const missingRes = await fetch(`${ssrUrl}/does-not-exist-xyz`);
    expect(missingRes.status).toBe(404);

    const context = await browser.newContext();
    try {
      await seedOwnerContext(context, ssrUrl);
      const page = await context.newPage();
      const diag = attachDiagnosticListeners(page);

      await page.goto(`${ssrUrl}/meet`);
      await expect(page.getByRole("heading", { level: 1, name: "Meetings" })).toBeVisible();
      await expect(page.getByRole("link", { name: "Daily Standup" })).toBeVisible();

      await page.goto(`${ssrUrl}/meet/summary/${FINISHED_RUN_ID}`);
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();
      await expect(page.getByRole("cell", { name: "Alex shipped the SSR smoke check" })).toBeVisible();

      expect(diag.httpErrors, `http errors: ${diag.httpErrors.join(" | ")}`).toEqual([]);
      expect(diag.consoleErrors, `console errors: ${diag.consoleErrors.join(" | ")}`).toEqual([]);
      expect(diag.hydrationWarnings, `hydration warnings: ${diag.hydrationWarnings.join(" | ")}`).toEqual([]);
      expect(diag.pageErrors, `page errors: ${diag.pageErrors.join(" | ")}`).toEqual([]);
    } finally {
      await context.close();
    }
  });

  test("W2: library type editor shows YAML errors first, saves valid YAML, and starts HUD", async ({ browser }) => {
    const context = await browser.newContext();
    try {
      await seedOwnerContext(context, ssrUrl);
      const page = await context.newPage();

      await page.goto(`${ssrUrl}/meet/types/${STANDUP_TYPE_ID}`);
      const editor = page.locator("#meeting-yaml-editor");
      const saveBtn = page.getByRole("button", { name: "Save", exact: true });

      await expect(editor).toHaveValue(/Daily Standup/);
      await expect(saveBtn).toBeEnabled();

      await editor.fill("title: [\ninvalid: yaml");
      await expect(page.locator("#yaml-editor-errors")).toBeVisible();
      await expect(page.locator("#yaml-editor-errors")).toContainText(/Line \d+, column \d+:/);
      await expect(saveBtn).toBeDisabled();

      const updatedYaml = DAILY_STANDUP_YAML.replace("Confirm next steps", "Confirm action owners");
      expect(parseMeetingYaml(updatedYaml).ok).toBe(true);
      await editor.fill(updatedYaml);
      await expect(page.locator("#yaml-editor-errors")).toHaveCount(0);
      await expect(saveBtn).toBeEnabled();

      await saveBtn.click();
      await expect(page.getByRole("status").filter({ hasText: "Saved version 2." })).toBeVisible();

      await page.getByRole("button", { name: "Set start to now" }).click();
      await page.getByRole("button", { name: "Start & open HUD" }).click();

      await expect(page).toHaveURL(/\/meet\/run\/[^/]+$/);
      await expect(page.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
    } finally {
      await context.close();
    }
  });

  test("W3: HUD agenda and rail invariants I1–I4 hold at 440px and 1280px", async ({ browser }) => {
    const baseMs = Date.now();
    const runId = `rail-run-${randomUUID()}`;
    const startedAtMs = baseMs - 2 * 60_000;
    createActiveRun(state, runId, startedAtMs, 15);
    const prevClock = state.clockMs;
    state.clockMs = () => baseMs;

    const context = await browser.newContext({
      viewport: { width: 440, height: 844 },
      reducedMotion: "reduce",
    });
    try {
      await seedOwnerContext(context, ssrUrl);
      const page = await context.newPage();
      await page.clock.install({ time: baseMs });
      await page.goto(`${ssrUrl}/meet/run/${runId}`);
      await expect(page.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
      await assertRailGeometryInvariants(page);

      await page.setViewportSize({ width: 1280, height: 800 });
      await page.waitForTimeout(100);
      await assertRailGeometryInvariants(page);
    } finally {
      state.clockMs = prevClock;
      await context.close();
    }
  });

  test("W4 & W5: keyboard map, offline note flush, spin-off, summary export, and delete confirm", async ({ browser }) => {
    const runId = `flow-run-${randomUUID()}`;
    createActiveRun(state, runId, Date.now() - 60_000, 15);

    const context = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await seedOwnerContext(context, ssrUrl);
      const page = await context.newPage();

      await page.goto(`${ssrUrl}/meet/run/${runId}`);
      await expect(page.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
      await expect(page.locator('[data-leaf-path="check-in/alex"]')).toHaveAttribute("aria-current", "true");

      // j / k navigation
      await page.keyboard.press("j");
      await expect(page.locator('[data-leaf-path="check-in/blair"]')).toHaveAttribute("aria-current", "true");
      await page.keyboard.press("k");
      await expect(page.locator('[data-leaf-path="check-in/alex"]')).toHaveAttribute("aria-current", "true");

      // Space completes Alex and advances to Blair
      await page.keyboard.press("Space");
      await expect(page.getByRole("button", { name: "Mark Alex update incomplete" })).toHaveAttribute(
        "aria-pressed",
        "true",
      );
      await expect(page.locator('[data-leaf-path="check-in/blair"]')).toHaveAttribute("aria-current", "true");

      // Enter focuses Notes; typing shortcut letters does NOT trigger shortcuts
      await page.keyboard.press("Enter");
      const notesBox = page.locator("textarea.hud-notes-textarea");
      await expect(notesBox).toBeFocused();
      await page.keyboard.type("Check j k r p");
      await expect(notesBox).toHaveValue("Check j k r p");
      await expect(page.locator('[data-leaf-path="check-in/blair"]')).toHaveAttribute("aria-current", "true");
      await expect(page.locator(".hud-weight-chip").first()).toHaveAttribute("aria-pressed", "false");
      await expect(page.locator("input.hud-spinoff-input")).not.toBeFocused();

      // Escape blurs Notes; r equalises weights in memory
      await page.keyboard.press("Escape");
      await expect(notesBox).not.toBeFocused();
      await page.keyboard.press("r");
      await expect(page.locator(".hud-weight-chip").first()).toHaveAttribute("aria-pressed", "true");

      // Wait for initial note debounce to flush while online
      await expect
        .poll(() =>
          state.noteWrites.some((entry) => entry.runId === runId && entry.body === "Check j k r p"),
        )
        .toBe(true);

      // Capture a spin-off with p
      await page.keyboard.press("p");
      const spinOffInput = page.locator("input.hud-spinoff-input");
      await expect(spinOffInput).toBeFocused();
      await spinOffInput.fill("Follow up with Casey");
      await page.keyboard.press("Enter");
      await expect(page.locator(".hud-spinoff-list")).toContainText("Follow up with Casey");
      await expect
        .poll(() =>
          state.noteWrites.some(
            (entry) =>
              entry.runId === runId &&
              entry.kind === "spin-off" &&
              entry.body === "Follow up with Casey",
          ),
        )
        .toBe(true);

      // Offline resilience for Notes
      await context.setOffline(true);
      await page.keyboard.press("Escape");
      await page.keyboard.press("Enter");
      await expect(notesBox).toBeFocused();
      await notesBox.fill("Offline note survived");
      await page.waitForTimeout(700);
      await expect(page.locator(".hud-sync-status")).toHaveAttribute(
        "data-sync-status",
        /offline|pending/,
      );
      expect(
        state.noteWrites.some(
          (entry) => entry.runId === runId && entry.body === "Offline note survived",
        ),
      ).toBe(false);

      await context.setOffline(false);
      await page.evaluate(() => {
        window.dispatchEvent(new Event("online"));
      });
      await expect
        .poll(
          () =>
            state.noteWrites.some(
              (entry) => entry.runId === runId && entry.body === "Offline note survived",
            ),
          { timeout: 10_000 },
        )
        .toBe(true);

      // Reload confirms persisted offline note
      await page.reload();
      await expect(page.locator("textarea.hud-notes-textarea")).toHaveValue("Offline note survived");

      // W5: Finish run -> Confirm finish -> Summary page (F66)
      await page.getByRole("button", { name: /Done — export meeting summary/ }).click();
      await expect(page.getByRole("alertdialog", { name: "Confirm finish meeting" })).toBeVisible();
      await page.getByRole("button", { name: "Confirm finish" }).click();
      await expect(page).toHaveURL(new RegExp(`/meet/summary/${runId}$`));
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();

      await page.locator("#markdown-preview-heading").click();
      const markdownPre = page.locator("pre.meeting-markdown");
      await expect(markdownPre).toContainText("Daily Standup");
      await expect(markdownPre).toContainText("Offline note survived");
      await expect(markdownPre).toContainText("Follow up with Casey");

      await expect(page.getByRole("button", { name: "Copy summary" })).toBeVisible();
      await expect(page.getByRole("button", { name: "Download Markdown (.md)" })).toBeVisible();
      await expect(page.getByRole("button", { name: "Download Excel (.xlsx)" })).toBeVisible();
      await expect(page.getByRole("button", { name: "Download CSV (.csv)" })).toBeVisible();

      await page.getByRole("button", { name: "Delete run" }).click();
      const confirmDialog = page.getByRole("alertdialog", { name: "Confirm delete meeting run" });
      await expect(confirmDialog).toBeVisible();
      expect(state.runs.has(runId)).toBe(true);

      await confirmDialog.getByRole("button", { name: "Confirm delete" }).click();
      await expect(page).toHaveURL(/\/meet$/);
      expect(state.runs.has(runId)).toBe(false);
    } finally {
      await context.close();
    }
  });

  test("W6: two-context share viewer falls back to polling when WebSocket is blocked", async ({ browser }) => {
    const runId = `share-run-${randomUUID()}`;
    const { shareToken } = createActiveRun(state, runId, Date.now() - 30_000, 15);

    const ownerContext = await browser.newContext({ reducedMotion: "reduce" });
    const viewerContext = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await seedOwnerContext(ownerContext, ssrUrl);
      await viewerContext.route("**/api/v1/realtime*", async (route) => {
        await route.abort("connectionfailed");
      });
      const ownerPage = await ownerContext.newPage();
      const viewerPage = await viewerContext.newPage();
      await viewerPage.routeWebSocket(/\/api\/v1\/realtime/, (ws) => {
        void ws.close({ code: 1006, reason: "blocked" });
      });

      await ownerPage.goto(`${ssrUrl}/meet/run/${runId}`);
      await viewerPage.goto(`${ssrUrl}/meet/share/${shareToken}`);

      await expect(ownerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
      await expect(viewerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();

      await expect(viewerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "polling");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveText("Checking every few seconds");

      await expect(viewerPage.getByRole("button", { name: "Delete run" })).toHaveCount(0);
      await expect(viewerPage.getByRole("button", { name: "Cancel" })).toHaveCount(0);
      await expect(viewerPage.getByRole("button", { name: /Done/ })).toHaveCount(0);
      await expect(viewerPage.getByRole("button", { name: "Roll call" })).toHaveCount(0);
      await expect(viewerPage.getByRole("button", { name: "Add spin-off" })).toHaveCount(0);
      await expect(viewerPage.locator("input.hud-spinoff-input")).toHaveCount(0);

      await expect(
        viewerPage.getByRole("button", { name: "Mark Alex update complete" }),
      ).toHaveAttribute("aria-pressed", "false");

      await ownerPage.keyboard.press("Space");
      await expect(
        ownerPage.getByRole("button", { name: "Mark Alex update incomplete" }),
      ).toHaveAttribute("aria-pressed", "true");

      await expect(
        viewerPage.getByRole("button", { name: "Mark Alex update incomplete" }),
      ).toHaveAttribute("aria-pressed", "true", { timeout: 10_000 });
    } finally {
      await ownerContext.close();
      await viewerContext.close();
    }
  });

  test("W7: /new/meeting quick-start form creates a HUD meeting type and opens /meet/run/<id>", async ({ browser }) => {
    const context = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await seedOwnerContext(context, ssrUrl);
      const page = await context.newPage();

      await page.goto(`${ssrUrl}/new/meeting?example=launch-review`);
      await expect(page.getByRole("heading", { level: 1, name: "New meeting" })).toBeVisible();
      await expect(page.getByLabel("Meeting name")).toHaveValue("Launch review");
      await expect(page.getByLabel("Block 1 title")).toHaveValue("Check-in");
      await expect(page.getByLabel("Block 2 title")).toHaveValue("Decide next steps");
      await expect(page.getByLabel("Block 3 title")).toHaveValue("Assign follow-up");

      await page.getByRole("button", { name: "Add block" }).click();
      await page.getByLabel("Block 4 title").fill("Q&A");
      await page.getByRole("button", { name: "Create meeting" }).click();

      await expect(page).toHaveURL(/\/meet\/run\/[^/]+$/);
      await expect(page.getByRole("heading", { level: 1, name: "Launch review" })).toBeVisible();
      await expect(page.getByText("Q&A")).toBeVisible();
    } finally {
      await context.close();
    }
  });
});
