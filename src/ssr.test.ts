// @vitest-environment node
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { spawnSync } from "node:child_process";
import http from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import {
  renderApp,
  SSR_DATA_ELEMENT_ID,
  type SsrRenderOptions,
  type SsrRenderResult,
} from "./entry-server";
import { buildSitemapXml, PUBLIC_ROUTES } from "./public-routes";

interface CreateSsrServerOptions {
  readonly distDir: string;
  readonly apiOrigin: string;
  readonly entryServerPath?: string;
  readonly renderApp?: (urlPath: string, opts: SsrRenderOptions) => Promise<SsrRenderResult>;
  readonly apiTimeoutMs?: number;
  readonly proxyIdleTimeoutMs?: number;
  readonly apiProxyIdleTimeoutMs?: number;
  readonly canonicalOrigin?: string;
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
    mkdirSync(join(distDir, "assets"), { recursive: true });
    mkdirSync(join(distDir, "ssr"), { recursive: true });
    writeFileSync(join(distDir, "app.html"), SHELL_HTML);
    writeFileSync(
      join(distDir, "ssr/entry-server.js"),
      "export async function renderApp() { return { html: '<main>ok</main>', dehydratedStateJson: '{}', title: 'Done When', description: 'Done When', status: 200 }; }\n",
    );
    for (const route of PUBLIC_ROUTES) {
      const target = join(distDir, route.outputFile);
      mkdirSync(dirname(target), { recursive: true });
      writeFileSync(
        target,
        `<!doctype html><html><head><title>${route.title}</title></head><body><h1>Prerendered ${route.path}</h1></body></html>`,
      );
    }
    writeFileSync(join(distDir, "404.html"), "<!doctype html><h1>Custom 404</h1>");
    writeFileSync(join(distDir, "sitemap.xml"), buildSitemapXml(PUBLIC_ROUTES));
    writeFileSync(join(distDir, "assets/app.js"), "console.log('ok');");
  });

  afterAll(async () => {
    await closeServer(apiServer);
    rmSync(distDir, { recursive: true, force: true });
  });

  it("serves /healthz with 200 JSON and security headers", async () => {
    const server = ssrServerModule.createSsrServer({ distDir, apiOrigin });
    const baseUrl = await startServer(server);
    try {
      const res = await fetch(`${baseUrl}/healthz`);
      expect(res.status).toBe(200);
      expect(res.headers.get("content-type")).toContain("application/json");
      expect(res.headers.get("cache-control")).toBe("no-store");
      expect(res.headers.get("x-content-type-options")).toBe("nosniff");
      expect(res.headers.get("x-frame-options")).toBe("DENY");
      expect(await res.json()).toEqual({ status: "ok" });

      const head = await fetch(`${baseUrl}/healthz`, { method: "HEAD" });
      expect(head.status).toBe(200);
      expect(await head.text()).toBe("");
    } finally {
      await closeServer(server);
    }
  });

  it("serves all 7 prerendered public routes, sitemap, and static assets without SSR, and blocks traversal", async () => {
    expect(PUBLIC_ROUTES).toHaveLength(7);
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
      for (const route of PUBLIC_ROUTES) {
        const res = await fetch(`${baseUrl}${route.path}`);
        expect(res.status, `route ${route.path}`).toBe(200);
        expect(res.headers.get("x-content-type-options")).toBe("nosniff");
        expect(res.headers.get("x-frame-options")).toBe("DENY");
        expect(res.headers.get("x-robots-tag")).toBeNull();
        expect(res.headers.get("referrer-policy")).toBeNull();
        expect(await res.text()).toContain(`Prerendered ${route.path}`);
      }

      const asset = await fetch(`${baseUrl}/assets/app.js`);
      expect(asset.status).toBe(200);
      expect(asset.headers.get("content-type")).toContain("application/javascript");
      expect(asset.headers.get("x-content-type-options")).toBe("nosniff");

      const sitemap = await fetch(`${baseUrl}/sitemap.xml`);
      expect(sitemap.status).toBe(200);
      expect(sitemap.headers.get("content-type")).toContain("application/xml");
      const sitemapBody = await sitemap.text();
      for (const route of PUBLIC_ROUTES) {
        expect(sitemapBody).toContain(`<loc>https://done-when.custd.dev${route.path}</loc>`);
      }

      const traversal = await fetch(`${baseUrl}/%2e%2e/package.json`);
      expect(traversal.status).toBe(404);
      expect(traversal.headers.get("x-content-type-options")).toBe("nosniff");

      const unknown = await fetch(`${baseUrl}/does-not-exist`);
      expect(unknown.status).toBe(404);
      expect(unknown.headers.get("x-frame-options")).toBe("DENY");
      expect(await unknown.text()).toContain("Custom 404");

      expect(mockRender).not.toHaveBeenCalled();
    } finally {
      await closeServer(server);
    }
  });

  it("sets X-Robots-Tag, Referrer-Policy, and framing headers per route contract", async () => {
    const mockRender = vi.fn(
      (urlPath: string): Promise<SsrRenderResult> =>
        Promise.resolve({
          html: `<main data-path="${urlPath}"><h1>SSR</h1></main>`,
          dehydratedStateJson: "{}",
          title: "Done When",
          description: "Done When",
          status: 200,
        }),
    );
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin,
      renderApp: mockRender,
    });
    const baseUrl = await startServer(server);
    try {
      const noindexRoutes = [
        "/mine",
        "/meet",
        "/meet/run/run-1",
        "/meet/share/tok-1",
        "/edit/c",
        "/new/counter",
        "/api",
        "/embed/model/tok-1",
      ];
      for (const route of noindexRoutes) {
        const res = await fetch(`${baseUrl}${route}`);
        expect(res.status, route).toBe(200);
        expect(res.headers.get("x-robots-tag"), `${route} X-Robots-Tag`).toBe("noindex");
        expect(res.headers.get("x-content-type-options"), `${route} nosniff`).toBe("nosniff");
      }

      const noReferrerRoutes = [
        "/c/tok-1",
        "/p/tok-1",
        "/m/tok-1",
        "/d/tok-1",
        "/plan/tok-1",
        "/meet/share/tok-1",
        "/edit/c",
        "/embed/model/tok-1",
      ];
      for (const route of noReferrerRoutes) {
        const res = await fetch(`${baseUrl}${route}`);
        expect(res.status, route).toBe(200);
        expect(res.headers.get("referrer-policy"), `${route} Referrer-Policy`).toBe("no-referrer");
        expect(res.headers.get("x-content-type-options"), `${route} nosniff`).toBe("nosniff");
      }

      // Share routes (non-meeting) are indexable and framed-denied.
      for (const shareRoute of ["/c/tok-1", "/p/tok-1", "/m/tok-1", "/d/tok-1", "/plan/tok-1"]) {
        const res = await fetch(`${baseUrl}${shareRoute}`);
        expect(res.headers.get("x-robots-tag"), `${shareRoute} should not be noindex`).toBeNull();
        expect(res.headers.get("x-frame-options"), `${shareRoute} DENY`).toBe("DENY");
      }

      // /embed/model/* allows framing (no X-Frame-Options: DENY) while keeping nosniff.
      const embedRes = await fetch(`${baseUrl}/embed/model/tok-1`);
      expect(embedRes.status).toBe(200);
      expect(embedRes.headers.get("x-frame-options")).toBeNull();
      expect(embedRes.headers.get("x-content-type-options")).toBe("nosniff");
      expect(embedRes.headers.get("x-robots-tag")).toBe("noindex");
      expect(embedRes.headers.get("referrer-policy")).toBe("no-referrer");

      // Non-share dynamic routes do not leak no-referrer unexpectedly and keep X-Frame-Options: DENY.
      for (const appRoute of ["/mine", "/meet", "/new/counter", "/api"]) {
        const res = await fetch(`${baseUrl}${appRoute}`);
        expect(res.headers.get("referrer-policy"), `${appRoute} Referrer-Policy`).toBeNull();
        expect(res.headers.get("x-frame-options"), `${appRoute} DENY`).toBe("DENY");
      }
    } finally {
      await closeServer(server);
    }
  });

  it("answers 502 instead of hanging when the API accepts a request and never replies", async () => {
    const silent = http.createServer(() => undefined);
    const silentUrl = await startServer(silent);
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin: silentUrl,
      renderApp,
      apiProxyIdleTimeoutMs: 100,
    });
    const baseUrl = await startServer(server);
    try {
      const res = await fetch(`${baseUrl}/api/v1/meeting-types`, { signal: AbortSignal.timeout(5000) });
      expect(res.status).toBe(502);
      expect(await res.json()).toMatchObject({ error: "upstream_unavailable" });
    } finally {
      await closeServer(server);
      silent.closeAllConnections();
      await closeServer(silent);
    }
  });

  it("renders non-empty SSR HTML inside #root for /mine, /meet, and share links", async () => {
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin,
      renderApp,
    });
    const baseUrl = await startServer(server);
    try {
      const routes = [
        "/mine",
        "/meet",
        "/c/share-tok-1",
        "/p/share-tok-2",
        "/m/share-tok-3",
        "/d/share-tok-4",
        "/plan/share-tok-5",
        "/meet/share/share-tok-6",
      ];
      for (const route of routes) {
        const res = await fetch(`${baseUrl}${route}`, {
          headers: { "X-DoneWhen-Owner-Token": "tok-ok" },
        });
        expect(res.status, route).toBe(200);
        const html = await res.text();
        expect(html, `${route} should not have empty #root`).not.toContain('<div id="root"></div>');
        const rootMatch = /<div id="root">([\s\S]+?)<\/div>/.exec(html);
        expect(rootMatch?.[1]?.trim().length ?? 0, `${route} #root innerHTML`).toBeGreaterThan(0);
      }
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

  it("F53: /healthz returns 503 when SSR bundle or client HTML template is missing", async () => {
    const emptyDist = mkdtempSync(join(tmpdir(), "done-when-ssr-missing-"));
    try {
      const serverMissingAll = ssrServerModule.createSsrServer({
        distDir: emptyDist,
        apiOrigin,
      });
      const baseMissingAll = await startServer(serverMissingAll);
      try {
        const res = await fetch(`${baseMissingAll}/healthz`);
        expect(res.status).toBe(503);
        const body = (await res.json()) as { status: string; missing: string[] };
        expect(body.status).toBe("unhealthy");
        expect(body.missing).toEqual(
          expect.arrayContaining(["app.html", "index.html", "ssr/entry-server.js"]),
        );
      } finally {
        await closeServer(serverMissingAll);
      }

      // Write HTML templates but leave ssr/entry-server.js missing -> still 503
      writeFileSync(join(emptyDist, "app.html"), SHELL_HTML);
      writeFileSync(join(emptyDist, "index.html"), "<!doctype html><h1>Index</h1>");
      const serverMissingBundle = ssrServerModule.createSsrServer({
        distDir: emptyDist,
        apiOrigin,
      });
      const baseMissingBundle = await startServer(serverMissingBundle);
      try {
        const res = await fetch(`${baseMissingBundle}/healthz`);
        expect(res.status).toBe(503);
        const body = (await res.json()) as { status: string; missing: string[] };
        expect(body.missing).toEqual(["ssr/entry-server.js"]);
      } finally {
        await closeServer(serverMissingBundle);
      }
    } finally {
      rmSync(emptyDist, { recursive: true, force: true });
    }
  });

  it("reports unhealthy, and refuses to start, when the renderer cannot load", async () => {
    const brokenDist = mkdtempSync(join(tmpdir(), "done-when-ssr-broken-"));
    vi.spyOn(console, "error").mockImplementation(() => undefined);
    try {
      mkdirSync(join(brokenDist, "ssr"));
      writeFileSync(join(brokenDist, "app.html"), SHELL_HTML);
      writeFileSync(join(brokenDist, "index.html"), SHELL_HTML);
      writeFileSync(join(brokenDist, "ssr/entry-server.js"), 'import "./gone.js";\nexport const renderApp = 1;');
      const server = ssrServerModule.createSsrServer({ distDir: brokenDist, apiOrigin });
      const baseUrl = await startServer(server);
      try {
        expect((await fetch(`${baseUrl}/healthz`)).status).toBe(503);
      } finally {
        await closeServer(server);
      }
      const started = spawnSync(process.execPath, [resolve("scripts/ssr-server.mjs")], {
        env: { ...process.env, DIST_DIR: brokenDist, PORT: "0" },
        timeout: 10_000,
      });
      expect(started.status).toBe(1);
    } finally {
      vi.restoreAllMocks();
      rmSync(brokenDist, { recursive: true, force: true });
    }
  });

  it("ends a proxied API answer that the upstream cuts short or never sends", async () => {
    const upstream = http.createServer((req, res) => {
      if (req.url === "/api/v1/silent") return;
      res.writeHead(200, { "Content-Length": "100" });
      res.write("half", () => {
        res.destroy();
      });
    });
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin: await startServer(upstream),
      renderApp,
      proxyIdleTimeoutMs: 100,
    });
    const baseUrl = await startServer(server);
    try {
      await expect(fetch(`${baseUrl}/api/v1/cut`).then((res) => res.text())).rejects.toThrow();
      expect((await fetch(`${baseUrl}/api/v1/silent`)).status).toBe(502);
    } finally {
      await closeServer(server);
      upstream.closeAllConnections();
      await closeServer(upstream);
    }
  }, 3_000);

  it("F53: times out slow internal SSR API fetches and falls back to shell without hanging", async () => {
    const timers: ReturnType<typeof setTimeout>[] = [];
    const slowApi = http.createServer((_req, res) => {
      const timer = setTimeout(() => {
        if (!res.writableEnded) {
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(JSON.stringify(FAKE_LIBRARY));
        }
      }, 5_000);
      timers.push(timer);
    });
    const slowApiOrigin = await startServer(slowApi);
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin: slowApiOrigin,
      renderApp,
      apiTimeoutMs: 120,
    });
    const baseUrl = await startServer(server);
    try {
      const started = Date.now();
      const res = await fetch(`${baseUrl}/meet`, {
        headers: { "X-DoneWhen-Owner-Token": "tok-ok" },
      });
      const elapsedMs = Date.now() - started;
      expect(res.status).toBe(200);
      expect(elapsedMs).toBeLessThan(2000);
      const html = await res.text();
      expect(html).not.toContain('<div id="root"></div>');
      expect(html).toContain('"queries":[]');
    } finally {
      for (const timer of timers) clearTimeout(timer);
      await closeServer(server);
      await closeServer(slowApi);
    }
  });

  it("F79: sends X-Robots-Tag: noindex and injects canonical link on done-when-ssr.custd.dev while keeping done-when.custd.dev indexable", async () => {
    const server = ssrServerModule.createSsrServer({
      distDir,
      apiOrigin,
      renderApp,
    });
    const baseUrl = await startServer(server);
    try {
      // Non-canonical SSR host via X-Forwarded-Host on prerendered public route
      const nonCanonicalHome = await fetch(`${baseUrl}/`, {
        headers: { "X-Forwarded-Host": "done-when-ssr.custd.dev" },
      });
      expect(nonCanonicalHome.status).toBe(200);
      expect(nonCanonicalHome.headers.get("x-robots-tag")).toBe("noindex");
      const homeHtml = await nonCanonicalHome.text();
      expect(homeHtml).toContain(
        '<link rel="canonical" href="https://done-when.custd.dev/" />',
      );

      // Non-canonical SSR host on /examples/plan
      const nonCanonicalExample = await fetch(`${baseUrl}/examples/plan`, {
        headers: { "X-Forwarded-Host": "done-when-ssr.custd.dev" },
      });
      expect(nonCanonicalExample.status).toBe(200);
      expect(nonCanonicalExample.headers.get("x-robots-tag")).toBe("noindex");
      expect(await nonCanonicalExample.text()).toContain(
        '<link rel="canonical" href="https://done-when.custd.dev/examples/plan" />',
      );

      // Non-canonical SSR host on dynamic share route (/c/tok-1 is normally indexable)
      const nonCanonicalShare = await fetch(`${baseUrl}/c/tok-1`, {
        headers: { "X-Forwarded-Host": "done-when-ssr.custd.dev" },
      });
      expect(nonCanonicalShare.status).toBe(200);
      expect(nonCanonicalShare.headers.get("x-robots-tag")).toBe("noindex");
      expect(await nonCanonicalShare.text()).toContain(
        '<link rel="canonical" href="https://done-when.custd.dev/c/tok-1" />',
      );

      // Canonical host via X-Forwarded-Host keeps public pages indexable
      const canonicalHome = await fetch(`${baseUrl}/`, {
        headers: { "X-Forwarded-Host": "done-when.custd.dev" },
      });
      expect(canonicalHome.status).toBe(200);
      expect(canonicalHome.headers.get("x-robots-tag")).toBeNull();
    } finally {
      await closeServer(server);
    }
  });
});
