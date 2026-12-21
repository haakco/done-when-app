// @vitest-environment node
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import http from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import {
  renderApp,
  SSR_DATA_ELEMENT_ID,
  type SsrRenderOptions,
  type SsrRenderResult,
} from "./entry-server";

interface CreateSsrServerOptions {
  readonly distDir: string;
  readonly apiOrigin: string;
  readonly entryServerPath?: string;
  readonly renderApp?: (urlPath: string, opts: SsrRenderOptions) => Promise<SsrRenderResult>;
}

interface SsrServerModule {
  readonly SSR_DATA_ELEMENT_ID: string;
  readonly createSsrServer: (opts: CreateSsrServerOptions) => http.Server;
}

const SHELL_HTML = [
  "<!doctype html>",
  '<html lang="en">',
  "<head>",
  '  <meta charset="UTF-8" />',
  '  <meta name="description" content="Default description" />',
  "  <title>Default Title</title>",
  "</head>",
  "<body>",
  '  <div id="root"></div>',
  "</body>",
  "</html>",
].join("\n");

const FAKE_LIBRARY = {
  latestRunId: "run-1",
  unfinished: [],
  completed: [
    {
      id: "run-1",
      templateId: "type-1",
      templateHash: "abc",
      startedAt: "2026-12-20T10:00:00.000Z",
      durationMinutes: 15,
      completedAt: "2026-12-20T10:14:00.000Z",
      changeSeq: 2,
      finishSummary: {
        actualDurationSeconds: 840,
        sectionElapsedSeconds: { check_in: 840 },
        leafElapsedSeconds: {},
      },
    },
  ],
  types: [
    {
      id: "type-1",
      title: "Sprint Review <script>alert(1)</script>",
      version: 1,
      contentHash: "abc",
      deleted: false,
      runCount: 1,
      unfinishedCount: 0,
      completedCount: 1,
      averageActualDurationSeconds: 840,
      averageSectionElapsedSeconds: { check_in: 840 },
    },
  ],
  serverTime: "2026-12-20T10:15:00.000Z",
};

const FAKE_RUN_SNAPSHOT = {
  run: {
    id: "run-1",
    templateId: "type-2",
    templateHash: "def",
    resolvedTemplateYaml: [
      "title: Daily Standup",
      "durationMinutes: 15",
      "sections:",
      "  - slug: updates",
      "    title: Updates",
      "    weight: 1",
    ].join("\n"),
    startedAt: "2026-12-20T09:00:00.000Z",
    durationMinutes: 15,
    completedAt: "2026-12-20T09:12:00.000Z",
    changeSeq: 1,
    createdAt: "2026-12-20T09:00:00.000Z",
    updatedAt: "2026-12-20T09:12:00.000Z",
  },
  events: [
    {
      id: "ev-1",
      runId: "run-1",
      seq: 1,
      path: "updates/section",
      eventType: "completed",
      timestamp: "2026-12-20T09:12:00.000Z",
      createdAt: "2026-12-20T09:12:00.000Z",
    },
  ],
  notes: [],
  ratings: [],
  serverTime: "2026-12-20T09:12:00.000Z",
};

async function startServer(server: http.Server): Promise<string> {
  await new Promise<void>((resolveListen, rejectListen) => {
    server.once("error", rejectListen);
    server.listen(0, "127.0.0.1", () => {
      resolveListen();
    });
  });
  const addr = server.address() as AddressInfo;
  return `http://127.0.0.1:${addr.port}`;
}

async function closeServer(server: http.Server): Promise<void> {
  await new Promise<void>((resolveClose) => {
    server.close(() => {
      resolveClose();
    });
  });
}

describe("hybrid SSR server & entry-server", () => {
  let apiServer: http.Server;
  let apiOrigin: string;
  let distDir: string;
  let ssrServerModule: SsrServerModule;
  let lastApiHeaders: http.IncomingHttpHeaders = {};

  beforeAll(async () => {
    const modUrl = pathToFileURL(resolve(process.cwd(), "scripts/ssr-server.mjs")).href;
    ssrServerModule = (await import(modUrl)) as SsrServerModule;

    apiServer = http.createServer((req, res) => {
      lastApiHeaders = req.headers;
      const url = req.url ?? "/";
      if (url === "/api/v1/library") {
        if (req.headers["x-donewhen-owner-token"] === "unauthorized-token") {
          res.writeHead(401, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ error: "unauthorized", message: "No access" }));
          return;
        }
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify(FAKE_LIBRARY));
        return;
      }
      if (url === "/api/v1/meeting-runs/run-1") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify(FAKE_RUN_SNAPSHOT));
        return;
      }
      if (url === "/api/v1/app/item") {
        const etag = '"item-v7"';
        if (req.headers["if-none-match"] === etag) {
          res.writeHead(304, { ETag: etag });
          res.end();
          return;
        }
        res.writeHead(200, { "Content-Type": "application/json", ETag: etag });
        res.end(JSON.stringify({ item: { itemUuid: "item-7", version: 7 } }));
        return;
      }
      res.writeHead(404, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: "not_found", message: "Missing" }));
    });
    apiOrigin = await startServer(apiServer);

    distDir = mkdtempSync(join(tmpdir(), "done-when-ssr-"));
    mkdirSync(join(distDir, "examples/meeting"), { recursive: true });
    mkdirSync(join(distDir, "assets"), { recursive: true });
    writeFileSync(join(distDir, "app.html"), SHELL_HTML);
    writeFileSync(join(distDir, "index.html"), "<!doctype html><h1>Prerendered Home</h1>");
    writeFileSync(
      join(distDir, "examples/meeting/index.html"),
      "<!doctype html><h1>Prerendered Meeting Example</h1>",
    );
    writeFileSync(join(distDir, "404.html"), "<!doctype html><h1>Custom 404</h1>");
    writeFileSync(join(distDir, "sitemap.xml"), "<urlset></urlset>");
    writeFileSync(join(distDir, "assets/app.js"), "console.log('ok');");
  });

  afterAll(async () => {
    await closeServer(apiServer);
    rmSync(distDir, { recursive: true, force: true });
  });

  it("serves prerendered public routes, sitemap, and static assets without SSR, and blocks traversal", async () => {
    const mockRender = vi.fn<
      (urlPath: string, opts: SsrRenderOptions) => Promise<SsrRenderResult>
    >();
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin,
      renderApp: mockRender,
    });
    const baseUrl = await startServer(server);
    try {
      const home = await fetch(`${baseUrl}/`);
      expect(home.status).toBe(200);
      expect(await home.text()).toContain("Prerendered Home");

      const example = await fetch(`${baseUrl}/examples/meeting`);
      expect(example.status).toBe(200);
      expect(await example.text()).toContain("Prerendered Meeting Example");

      const asset = await fetch(`${baseUrl}/assets/app.js`);
      expect(asset.status).toBe(200);
      expect(asset.headers.get("content-type")).toContain("application/javascript");

      const sitemap = await fetch(`${baseUrl}/sitemap.xml`);
      expect(sitemap.status).toBe(200);
      expect(sitemap.headers.get("content-type")).toContain("application/xml");

      const traversal = await fetch(`${baseUrl}/%2e%2e/package.json`);
      expect(traversal.status).toBe(404);

      const unknown = await fetch(`${baseUrl}/does-not-exist`);
      expect(unknown.status).toBe(404);
      expect(await unknown.text()).toContain("Custom 404");

      expect(mockRender).not.toHaveBeenCalled();
    } finally {
      await closeServer(server);
    }
  });

  it("reverse-proxies /api/v1 requests with auth and owner-token headers intact", async () => {
    const server = ssrServerModule.createSsrServer({ distDir, apiOrigin });
    const baseUrl = await startServer(server);
    try {
      const res = await fetch(`${baseUrl}/api/v1/library`, {
        headers: {
          Authorization: "Bearer test-jwt",
          "X-DoneWhen-Owner-Token": "tok-123",
        },
      });
      expect(res.status).toBe(200);
      const body = (await res.json()) as typeof FAKE_LIBRARY;
      expect(body.types[0]?.title).toContain("Sprint Review");
      expect(lastApiHeaders.authorization).toBe("Bearer test-jwt");
      expect(lastApiHeaders["x-donewhen-owner-token"]).toBe("tok-123");

      const itemRes = await fetch(`${baseUrl}/api/v1/app/item`, {
        headers: {
          Authorization: "Bearer share-tok-7",
          "X-Custd-User-Token": "user-jwt-7",
        },
      });
      expect(itemRes.status).toBe(200);
      expect(itemRes.headers.get("etag")).toBe('"item-v7"');
      expect(lastApiHeaders.authorization).toBe("Bearer share-tok-7");
      expect(lastApiHeaders["x-custd-user-token"]).toBe("user-jwt-7");

      const notModRes = await fetch(`${baseUrl}/api/v1/app/item`, {
        headers: {
          Authorization: "Bearer share-tok-7",
          "If-None-Match": '"item-v7"',
        },
      });
      expect(notModRes.status).toBe(304);
      expect(notModRes.headers.get("etag")).toBe('"item-v7"');
    } finally {
      await closeServer(server);
    }
  });

  it("injects SSR HTML, meta tags, and XSS-escaped dehydrated state, forwarding cookie owner token", async () => {
    const mockRender = vi.fn(
      (urlPath: string, opts: SsrRenderOptions): Promise<SsrRenderResult> => {
        expect(urlPath).toBe("/meet?tab=recent");
        expect(opts.authHeader).toBe("Bearer abc");
        expect(opts.ownerToken).toBe("cookie-tok-99");
        return Promise.resolve({
          html: "<main><h1>Meetings</h1></main>",
          dehydratedStateJson: JSON.stringify({ note: "<script>alert(1)</script>" }),
          title: "Meetings — Done When",
          description: "Meetings description",
          status: 200,
        });
      },
    );
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin,
      renderApp: mockRender,
    });
    const baseUrl = await startServer(server);
    try {
      const res = await fetch(`${baseUrl}/meet?tab=recent`, {
        headers: {
          Authorization: "Bearer abc",
          Cookie: "other=1; done_when_owner_token=cookie-tok-99",
        },
      });
      expect(res.status).toBe(200);
      const html = await res.text();
      expect(html).toContain("<title>Meetings — Done When</title>");
      expect(html).toContain('<meta name="description" content="Meetings description" />');
      expect(html).toContain('<div id="root"><main><h1>Meetings</h1></main></div>');
      expect(html).toContain(
        `<script id="${ssrServerModule.SSR_DATA_ELEMENT_ID}" type="application/json">`,
      );
      expect(html).not.toContain("<script>alert(1)</script>");
      expect(html).toContain("\\u003cscript>alert(1)\\u003c/script>");
      expect(mockRender).toHaveBeenCalledTimes(1);
    } finally {
      await closeServer(server);
    }
  });

  it("prefetches library and summary state via HTTP API in renderApp, escaping < and surviving 401/404", async () => {
    const libraryResult = await renderApp("/meet", {
      apiBaseUrl: apiOrigin,
      ownerToken: "tok-ok",
    });
    expect(libraryResult.status).toBe(200);
    expect(libraryResult.dehydratedStateJson).toContain("Sprint Review");
    expect(libraryResult.dehydratedStateJson).not.toContain("<script>");
    expect(libraryResult.dehydratedStateJson).toContain("\\u003cscript>");
    expect(SSR_DATA_ELEMENT_ID).toBe("__DONE_WHEN_SSR_DATA__");

    const summaryResult = await renderApp("/meet/summary/run-1", {
      apiBaseUrl: apiOrigin,
      ownerToken: "tok-ok",
    });
    expect(summaryResult.status).toBe(200);
    expect(summaryResult.dehydratedStateJson).toContain("Daily Standup");

    const unauthResult = await renderApp("/meet", {
      apiBaseUrl: apiOrigin,
      ownerToken: "unauthorized-token",
    });
    expect(unauthResult.status).toBe(200);
    expect(unauthResult.dehydratedStateJson).toContain('"queries":[]');

    const missingRouteResult = await renderApp("/completely-unknown", {
      apiBaseUrl: apiOrigin,
    });
    expect(missingRouteResult.status).toBe(404);
  });
});
