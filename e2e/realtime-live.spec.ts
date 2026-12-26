import { createHash, randomUUID } from "node:crypto";
import http, { type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo, Socket } from "node:net";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { expect, test, type BrowserContext, type ConsoleMessage, type Page } from "@playwright/test";
import type {
  AppendEventsRequestDto,
  MeetingRunDto,
  RunNoteDto,
  RunRatingDto,
  RunRollCallDto,
  RunSnapshotDto,
  TimingEventDto,
  UpsertNoteRequestDto,
} from "../src/data/meeting-hud-api";
import { OWNER_TOKEN_STORAGE_KEY } from "../src/data/meeting-hud-api";
import { FakeCustd } from "./fake-custd";

const WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
const OWNER_TOKEN = "test-owner-token-realtime-live";
const OWNER_COOKIE = "done_when_owner_token";
const OWNER_HEADER = "x-donewhen-owner-token";

const STANDUP_TYPE_ID = "daily-standup";
const DAILY_STANDUP_YAML = `title: Daily Standup
durationMinutes: 15
participants:
  - Alex
  - Blair
sections:
  - slug: check-in
    title: Check-in
    weight: 1
    todos:
      - slug: alex
        title: Alex update
      - slug: blair
        title: Blair update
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
  shareToken: string;
}

interface IssuedGrant {
  readonly channel: string;
  readonly expiresAtMs: number;
}

interface WsClientConn {
  readonly socket: Socket;
  ready: boolean;
  readonly subscriptions: Map<string, string>; // subscriptionId -> channel
}

function encodeWsFrame(opcode: number, payload: Buffer): Buffer {
  const len = payload.length;
  let header: Buffer;
  if (len < 126) {
    header = Buffer.alloc(2);
    header[0] = 0x80 | (opcode & 0x0f);
    header[1] = len;
  } else if (len <= 0xffff) {
    header = Buffer.alloc(4);
    header[0] = 0x80 | (opcode & 0x0f);
    header[1] = 126;
    header.writeUInt16BE(len, 2);
  } else {
    header = Buffer.alloc(10);
    header[0] = 0x80 | (opcode & 0x0f);
    header[1] = 127;
    header.writeBigUInt64BE(BigInt(len), 2);
  }
  return Buffer.concat([header, payload]);
}

function sendWsJson(socket: Socket, frame: unknown): void {
  if (socket.destroyed || !socket.writable) return;
  const payload = Buffer.from(JSON.stringify(frame), "utf8");
  socket.write(encodeWsFrame(0x01, payload));
}

function closeWsSocket(socket: Socket, code = 1000): void {
  if (socket.destroyed || !socket.writable) return;
  const payload = Buffer.alloc(2);
  payload.writeUInt16BE(code, 0);
  socket.write(encodeWsFrame(0x08, payload));
  socket.end();
}

function tryDecodeWsFrame(
  buf: Buffer,
): { opcode: number; payload: Buffer; bytesConsumed: number } | null {
  if (buf.length < 2) return null;
  const byte0 = buf[0];
  const byte1 = buf[1];
  if (byte0 === undefined || byte1 === undefined) return null;

  const opcode = byte0 & 0x0f;
  const masked = (byte1 & 0x80) !== 0;
  let payloadLen = byte1 & 0x7f;
  let offset = 2;

  if (payloadLen === 126) {
    if (buf.length < offset + 2) return null;
    payloadLen = buf.readUInt16BE(offset);
    offset += 2;
  } else if (payloadLen === 127) {
    if (buf.length < offset + 8) return null;
    const bigLen = buf.readBigUInt64BE(offset);
    payloadLen = Number(bigLen);
    offset += 8;
  }

  let maskKey: Buffer | null = null;
  if (masked) {
    if (buf.length < offset + 4) return null;
    maskKey = buf.subarray(offset, offset + 4);
    offset += 4;
  }

  if (buf.length < offset + payloadLen) return null;
  const rawPayload = buf.subarray(offset, offset + payloadLen);
  const payload = Buffer.allocUnsafe(payloadLen);
  if (maskKey) {
    for (let i = 0; i < payloadLen; i += 1) {
      const b = rawPayload[i] ?? 0;
      const m = maskKey[i & 3] ?? 0;
      payload[i] = b ^ m;
    }
  } else {
    rawPayload.copy(payload);
  }

  return { opcode, payload, bytesConsumed: offset + payloadLen };
}

/**
 * Minimal real RFC 6455 WebSocket server implementing the Custd realtime grant-only protocol:
 * `hello` (with grant) -> `ready`, `subscribe` (with grant + channel) -> `subscribed`,
 * `renew`, `unsubscribe`, and `publish(channel, revision)` -> `channel.changed`.
 */
class LocalRealtimeServer {
  private readonly server: Server;
  private readonly grants = new Map<string, IssuedGrant>();
  private readonly conns = new Set<WsClientConn>();
  private readonly pushedByChannel = new Map<string, number>();
  private readonly getRevision: (channel: string) => number | undefined;
  httpOrigin = "";
  helloCount = 0;

  constructor(getRevision: (channel: string) => number | undefined) {
    this.getRevision = getRevision;
    this.server = http.createServer((_req, res) => {
      res.writeHead(404);
      res.end();
    });
    this.server.on("upgrade", (req: IncomingMessage, socket: Socket) => {
      this.handleUpgrade(req, socket);
    });
  }

  async start(): Promise<string> {
    this.httpOrigin = await listen(this.server);
    return this.httpOrigin;
  }

  issueGrant(channel: string): {
    channel: string;
    token: string;
    expiresAt: string;
    serverTime: string;
  } {
    const now = Date.now();
    const expiresAtMs = now + 5 * 60_000;
    const token = `rtg_${randomUUID().replaceAll("-", "")}`;
    this.grants.set(token, { channel, expiresAtMs });
    return {
      channel,
      token,
      expiresAt: new Date(expiresAtMs).toISOString(),
      serverTime: new Date(now).toISOString(),
    };
  }

  activeSubscriptionCount(channel: string): number {
    let count = 0;
    for (const conn of this.conns) {
      for (const subscribedChannel of conn.subscriptions.values()) {
        if (subscribedChannel === channel) count += 1;
      }
    }
    return count;
  }

  pushedFramesFor(channel: string): number {
    return this.pushedByChannel.get(channel) ?? 0;
  }

  publish(channel: string, revision: number): number {
    let sent = 0;
    for (const conn of this.conns) {
      if (!conn.ready) continue;
      for (const [subscription, subChannel] of conn.subscriptions.entries()) {
        if (subChannel !== channel) continue;
        sendWsJson(conn.socket, {
          type: "channel.changed",
          subscription,
          channel,
          revision,
        });
        sent += 1;
      }
    }
    this.pushedByChannel.set(channel, (this.pushedByChannel.get(channel) ?? 0) + sent);
    return sent;
  }

  async close(): Promise<void> {
    for (const conn of this.conns) {
      conn.socket.destroy();
    }
    this.conns.clear();
    await closeServer(this.server);
  }

  private isValidGrant(token: unknown, requiredChannel?: string): boolean {
    if (typeof token !== "string" || token.length === 0) return false;
    const record = this.grants.get(token);
    if (!record) return false;
    if (record.expiresAtMs <= Date.now()) return false;
    if (requiredChannel !== undefined && record.channel !== requiredChannel) return false;
    return true;
  }

  private handleUpgrade(req: IncomingMessage, socket: Socket): void {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    const wsKey = req.headers["sec-websocket-key"];
    if (!url.pathname.endsWith("/api/v1/realtime") || typeof wsKey !== "string") {
      socket.write("HTTP/1.1 400 Bad Request\r\n\r\n");
      socket.destroy();
      return;
    }

    const accept = createHash("sha1")
      .update(`${wsKey}${WS_GUID}`)
      .digest("base64");
    socket.write(
      [
        "HTTP/1.1 101 Switching Protocols",
        "Upgrade: websocket",
        "Connection: Upgrade",
        `Sec-WebSocket-Accept: ${accept}`,
        "",
        "",
      ].join("\r\n"),
    );

    const conn: WsClientConn = {
      socket,
      ready: false,
      subscriptions: new Map(),
    };
    this.conns.add(conn);

    let buffer: Buffer = Buffer.alloc(0);
    socket.on("data", (chunk: Buffer) => {
      buffer = Buffer.concat([buffer, chunk]);
      for (;;) {
        const frame = tryDecodeWsFrame(buffer);
        if (!frame) break;
        buffer = buffer.subarray(frame.bytesConsumed);
        if (frame.opcode === 0x08) {
          closeWsSocket(socket, 1000);
          break;
        }
        if (frame.opcode === 0x09) {
          socket.write(encodeWsFrame(0x0a, frame.payload));
          continue;
        }
        if (frame.opcode === 0x01) {
          this.handleTextMessage(conn, frame.payload.toString("utf8"));
        }
      }
    });

    const cleanupConn = (): void => {
      this.conns.delete(conn);
    };
    socket.on("close", cleanupConn);
    socket.on("error", cleanupConn);
  }

  private handleTextMessage(conn: WsClientConn, text: string): void {
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch {
      closeWsSocket(conn.socket, 1008);
      return;
    }
    if (typeof parsed !== "object" || parsed === null) {
      closeWsSocket(conn.socket, 1008);
      return;
    }
    const frame = parsed as Record<string, unknown>;
    const type = frame["type"];

    if (type === "hello") {
      if (frame["mode"] !== "app" || !this.isValidGrant(frame["grant"])) {
        closeWsSocket(conn.socket, 1008);
        return;
      }
      conn.ready = true;
      this.helloCount += 1;
      sendWsJson(conn.socket, { type: "ready" });
      return;
    }

    if (!conn.ready) {
      closeWsSocket(conn.socket, 1008);
      return;
    }

    const subscription = typeof frame["subscription"] === "string" ? frame["subscription"] : "";
    if (type === "subscribe") {
      const channel = typeof frame["channel"] === "string" ? frame["channel"] : "";
      if (!subscription || !channel || !this.isValidGrant(frame["grant"], channel)) {
        sendWsJson(conn.socket, { type: "refused", subscription, code: "grant_invalid" });
        return;
      }
      conn.subscriptions.set(subscription, channel);
      const revision = this.getRevision(channel);
      sendWsJson(conn.socket, {
        type: "subscribed",
        subscription,
        channel,
        ...(revision === undefined ? {} : { revision }),
      });
      return;
    }

    if (type === "renew") {
      const channel = conn.subscriptions.get(subscription);
      if (!channel || !this.isValidGrant(frame["grant"], channel)) {
        sendWsJson(conn.socket, { type: "refused", subscription, code: "grant_expired" });
      }
      return;
    }

    if (type === "unsubscribe") {
      conn.subscriptions.delete(subscription);
    }
  }
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function sendJson(res: ServerResponse, status: number, payload: unknown): void {
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Cache-Control": "no-store",
  });
  res.end(JSON.stringify(payload));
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

function decodePart(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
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

async function configureDiscovery(
  context: BrowserContext,
  ssrUrl: string,
  realtimeHttpOrigin: string,
): Promise<void> {
  const discovery = {
    ...new FakeCustd({ origin: ssrUrl }).discovery(),
    apiBaseUrl: realtimeHttpOrigin,
    capabilities: ["app_data"],
  };
  await context.route("**/.well-known/custd.json", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json; charset=utf-8",
      body: JSON.stringify(discovery),
    });
  });
}

async function seedOwnerContext(
  context: BrowserContext,
  ssrUrl: string,
  realtimeHttpOrigin: string,
): Promise<void> {
  await configureDiscovery(context, ssrUrl, realtimeHttpOrigin);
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

function attachPageDiagnostics(page: Page): { pageErrors: string[]; consoleErrors: string[] } {
  const pageErrors: string[] = [];
  const consoleErrors: string[] = [];
  page.on("pageerror", (err: Error) => {
    pageErrors.push(err.message);
  });
  page.on("console", (msg: ConsoleMessage) => {
    if (msg.type() === "error") {
      consoleErrors.push(msg.text());
    }
  });
  return { pageErrors, consoleErrors };
}

test.describe.configure({ mode: "serial" });

test.describe("Meeting HUD real WebSocket push & polling fallback (two browsers)", () => {
  const runs = new Map<string, StoredRun>();
  const shareTokens = new Map<string, string>();
  let realtimeServer: LocalRealtimeServer | undefined;
  let apiServer: Server | undefined;
  let ssrServer: Server | undefined;
  let ssrUrl = "";
  let realtimeOrigin = "";

  function createActiveRun(runId: string): { runId: string; shareToken: string } {
    const startedAt = new Date(Date.now() - 30_000).toISOString();
    const shareToken = `share-${randomUUID().replaceAll("-", "")}`;
    const stored: StoredRun = {
      run: {
        id: runId,
        templateId: STANDUP_TYPE_ID,
        templateHash: sha256(DAILY_STANDUP_YAML),
        resolvedTemplateYaml: DAILY_STANDUP_YAML,
        startedAt,
        durationMinutes: 15,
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
    runs.set(runId, stored);
    shareTokens.set(shareToken, runId);
    return { runId, shareToken };
  }

  test.beforeAll(async () => {
    realtimeServer = new LocalRealtimeServer((channel) => {
      if (!channel.startsWith("run.")) return undefined;
      return runs.get(channel.slice("run.".length))?.run.changeSeq;
    });
    realtimeOrigin = await realtimeServer.start();

    apiServer = http.createServer((req, res) => {
      void (async () => {
        const method = req.method ?? "GET";
        const url = new URL(req.url ?? "/", "http://127.0.0.1");
        const path = url.pathname;
        const nowIso = new Date().toISOString();

        const shareMatch = /^\/api\/v1\/share\/([^/]+)$/.exec(path);
        if (method === "GET" && shareMatch?.[1]) {
          const runId = shareTokens.get(decodePart(shareMatch[1]));
          const stored = runId ? runs.get(runId) : undefined;
          if (!stored) {
            sendError(res, 404, "not_found", "Share link not found.");
            return;
          }
          sendJson(res, 200, buildSnapshot(stored, nowIso));
          return;
        }

        const shareGrantMatch = /^\/api\/v1\/share\/([^/]+)\/realtime-grant$/.exec(path);
        if (method === "POST" && shareGrantMatch?.[1]) {
          const runId = shareTokens.get(decodePart(shareGrantMatch[1]));
          if (!runId || !realtimeServer) {
            sendError(res, 404, "not_found", "Share link not found.");
            return;
          }
          sendJson(res, 200, realtimeServer.issueGrant(`run.${runId}`));
          return;
        }

        const tokenHeader = req.headers[OWNER_HEADER];
        if (typeof tokenHeader !== "string" || tokenHeader.trim() !== OWNER_TOKEN) {
          sendError(res, 401, "unauthorized", "Missing or invalid owner token.");
          return;
        }

        const runMatch = /^\/api\/v1\/meeting-runs\/([^/]+)(?:\/(.+))?$/.exec(path);
        if (runMatch?.[1]) {
          const runId = decodePart(runMatch[1]);
          const subPath = runMatch[2] ?? "";
          const stored = runs.get(runId);
          if (!stored) {
            sendError(res, 404, "not_found", "Meeting run not found.");
            return;
          }

          if (method === "GET" && subPath === "") {
            sendJson(res, 200, buildSnapshot(stored, nowIso));
            return;
          }

          if (method === "POST" && subPath === "realtime-grant") {
            if (!realtimeServer) {
              sendError(res, 503, "realtime_unavailable", "Realtime unavailable.");
              return;
            }
            sendJson(res, 200, realtimeServer.issueGrant(`run.${runId}`));
            return;
          }

          if (method === "POST" && subPath === "events") {
            const body = (await readJsonBody(req)) as AppendEventsRequestDto;
            const existingIds = new Set(stored.events.map((ev) => ev.id));
            let nextActive = stored.run.activePath;
            for (const item of body.events) {
              if (existingIds.has(item.id)) continue;
              existingIds.add(item.id);
              stored.events.push({
                id: item.id,
                runId,
                seq: stored.events.length + 1,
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
            realtimeServer?.publish(`run.${runId}`, stored.run.changeSeq);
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
              revision: body.baseRevision + 1,
              createdAt: prev?.createdAt ?? nowIso,
              updatedAt: nowIso,
            };
            stored.notes.set(noteId, saved);
            stored.run = {
              ...stored.run,
              changeSeq: stored.run.changeSeq + 1,
              updatedAt: nowIso,
            };
            realtimeServer?.publish(`run.${runId}`, stored.run.changeSeq);
            sendJson(res, 200, {
              note: saved,
              changeSeq: stored.run.changeSeq,
              serverTime: nowIso,
            });
            return;
          }
        }

        sendError(res, 404, "not_found", `Unhandled route: ${method} ${path}`);
      })().catch((err: unknown) => {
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
    await realtimeServer?.close();
  });

  test("real WebSocket push propagates event and note mutations across two browsers within 2s while showing Live", async ({
    browser,
  }) => {
    if (!realtimeServer) throw new Error("Realtime server not initialized");
    const runId = `ws-live-${randomUUID()}`;
    const channel = `run.${runId}`;
    const { shareToken } = createActiveRun(runId);

    const ownerContext = await browser.newContext({ reducedMotion: "reduce" });
    const viewerContext = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await seedOwnerContext(ownerContext, ssrUrl, realtimeOrigin);
      await configureDiscovery(viewerContext, ssrUrl, realtimeOrigin);

      const ownerPage = await ownerContext.newPage();
      const viewerPage = await viewerContext.newPage();
      const ownerDiag = attachPageDiagnostics(ownerPage);
      const viewerDiag = attachPageDiagnostics(viewerPage);

      await ownerPage.goto(`${ssrUrl}/meet/run/${runId}`);
      await viewerPage.goto(`${ssrUrl}/meet/share/${shareToken}`);

      await expect(ownerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
      await expect(viewerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();

      // Both browsers establish real WebSocket subscriptions and display Live
      await expect(ownerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "live");
      await expect(ownerPage.locator(".hud-sync-status")).toHaveText("Live");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "live");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveText("Live");
      await expect.poll(() => realtimeServer?.activeSubscriptionCount(channel)).toBe(2);

      // Browser 1 adds a note on Alex -> WebSocket pushes channel.changed -> Browser 2 displays it within 2s
      const pushedBeforeNote = realtimeServer.pushedFramesFor(channel);
      const noteText = `Live WS push note ${runId.slice(0, 8)}`;
      const noteSaved = ownerPage.waitForResponse(
        (res) => res.request().method() === "PUT" && res.url().includes("/notes/") && res.status() === 200,
      );
      await ownerPage.locator("textarea.hud-notes-textarea").fill(noteText);
      await noteSaved;

      await expect(viewerPage.locator("textarea.hud-notes-textarea")).toHaveValue(noteText, {
        timeout: 2_000,
      });
      await expect(viewerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "live");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveText("Live");
      expect(realtimeServer.pushedFramesFor(channel)).toBeGreaterThan(pushedBeforeNote);

      // Browser 1 completes Alex -> WebSocket pushes channel.changed -> Browser 2 updates within 2s
      const pushedBeforeEvent = realtimeServer.pushedFramesFor(channel);
      const eventSaved = ownerPage.waitForResponse(
        (res) => res.request().method() === "POST" && res.url().endsWith("/events") && res.status() === 200,
      );
      await ownerPage.keyboard.press("Escape");
      await ownerPage.keyboard.press("Space");
      await eventSaved;

      await expect(
        viewerPage.getByRole("button", { name: "Mark Alex update incomplete" }),
      ).toHaveAttribute("aria-pressed", "true", { timeout: 2_000 });
      await expect(viewerPage.locator(".hud-sync-status")).toHaveText("Live");
      expect(realtimeServer.pushedFramesFor(channel)).toBeGreaterThan(pushedBeforeEvent);

      expect(ownerDiag.pageErrors).toEqual([]);
      expect(viewerDiag.pageErrors).toEqual([]);
    } finally {
      await ownerContext.close();
      await viewerContext.close();
    }
  });

  test("falls back cleanly to polling across both browsers when WebSocket is blocked", async ({
    browser,
  }) => {
    const runId = `ws-blocked-${randomUUID()}`;
    const { shareToken } = createActiveRun(runId);

    const ownerContext = await browser.newContext({ reducedMotion: "reduce" });
    const viewerContext = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await seedOwnerContext(ownerContext, ssrUrl, realtimeOrigin);
      await configureDiscovery(viewerContext, ssrUrl, realtimeOrigin);

      await ownerContext.route("**/api/v1/realtime*", async (route) => {
        await route.abort("connectionfailed");
      });
      await viewerContext.route("**/api/v1/realtime*", async (route) => {
        await route.abort("connectionfailed");
      });

      const ownerPage = await ownerContext.newPage();
      const viewerPage = await viewerContext.newPage();
      await ownerPage.routeWebSocket(/\/api\/v1\/realtime/, (ws) => {
        void ws.close({ code: 1006, reason: "blocked" });
      });
      await viewerPage.routeWebSocket(/\/api\/v1\/realtime/, (ws) => {
        void ws.close({ code: 1006, reason: "blocked" });
      });

      await ownerPage.goto(`${ssrUrl}/meet/run/${runId}`);
      await viewerPage.goto(`${ssrUrl}/meet/share/${shareToken}`);

      await expect(ownerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();
      await expect(viewerPage.getByRole("heading", { level: 1, name: "Daily Standup" })).toBeVisible();

      // Both owner and share viewer fall back to polling status (never falsely showing Live)
      await expect(ownerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "polling");
      await expect(ownerPage.locator(".hud-sync-status")).toHaveText("Checking every few seconds");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveAttribute("data-sync-status", "polling");
      await expect(viewerPage.locator(".hud-sync-status")).toHaveText("Checking every few seconds");

      // Browser 1 writes a note on Alex and completes Alex -> Browser 2 still receives both via polling fallback
      const noteText = `Polling fallback note ${runId.slice(0, 8)}`;
      const noteSaved = ownerPage.waitForResponse(
        (res) => res.request().method() === "PUT" && res.url().includes("/notes/") && res.status() === 200,
      );
      await ownerPage.locator("textarea.hud-notes-textarea").fill(noteText);
      await noteSaved;
      await expect(viewerPage.locator("textarea.hud-notes-textarea")).toHaveValue(noteText, {
        timeout: 10_000,
      });

      const eventSaved = ownerPage.waitForResponse(
        (res) => res.request().method() === "POST" && res.url().endsWith("/events") && res.status() === 200,
      );
      await ownerPage.keyboard.press("Escape");
      await ownerPage.keyboard.press("Space");
      await eventSaved;

      await expect(
        viewerPage.getByRole("button", { name: "Mark Alex update incomplete" }),
      ).toHaveAttribute("aria-pressed", "true", { timeout: 10_000 });

      // The viewer follows the live item on from Alex, and Alex's note is still there to read
      const alexItem = viewerPage.locator(".hud-leaf-btn", { hasText: "Alex update" });
      await expect(alexItem).not.toHaveAttribute("aria-current", "true");
      await alexItem.click();
      await expect(viewerPage.locator("textarea.hud-notes-textarea")).toHaveValue(noteText);
    } finally {
      await ownerContext.close();
      await viewerContext.close();
    }
  });
});
