import { randomUUID } from "node:crypto";
import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import type { BrowserContext, ConsoleMessage, Page } from "@playwright/test";
import type { FakeCustd } from "./fake-custd";

export const REAL_SERVER_URL = (process.env.DONE_WHEN_REAL_SERVER_URL ?? "").trim().replace(/\/+$/, "");

/** Where `e2e/local-issuer.ts` runs; the Go server must trust it. */
export const REAL_SERVER_ISSUER_URL = (process.env.DONE_WHEN_REAL_SERVER_ISSUER_URL ?? "").trim().replace(/\/+$/, "");

interface SsrServerModule {
  createSsrServer: (opts: { distDir: string; apiOrigin: string }) => Server;
}

export interface RealServerTarget {
  readonly appUrl: string;
  readonly apiUrl: string;
  readonly close: () => Promise<void>;
}

export interface RealServerDiagnostics {
  readonly pageErrors: string[];
  readonly consoleErrors: string[];
  readonly serverErrors: string[];
  /** Requests the server refused, apart from the 404 that says a counter has no forecast yet. */
  readonly refusals: string[];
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

async function closeServer(server: Server): Promise<void> {
  await new Promise<void>((resolveClose) => {
    server.close(() => {
      resolveClose();
    });
  });
}

/**
 * Resolves `DONE_WHEN_REAL_SERVER_URL` to a browser-navigable app URL backed by the real Go server.
 * - If the URL already serves HTML on `/` (e.g. a live deployed host or running `scripts/ssr-server.mjs`),
 *   uses it directly.
 * - If the URL points directly at the Go `done-when-server` (e.g. `http://127.0.0.1:8080`), verifies
 *   `/readyz` and starts `scripts/ssr-server.mjs` proxying `/api/v1/*` directly to that Go server.
 */
export async function resolveRealServerTarget(rawUrl: string): Promise<RealServerTarget> {
  const baseUrl = rawUrl.replace(/\/+$/, "");

  const rootProbe = await fetch(`${baseUrl}/`).catch(() => null);
  const contentType = rootProbe?.headers.get("content-type") ?? "";
  if (rootProbe?.ok && contentType.includes("text/html")) {
    return {
      appUrl: baseUrl,
      apiUrl: baseUrl,
      close: async () => Promise.resolve(),
    };
  }

  const readyRes = await fetch(`${baseUrl}/readyz`);
  if (!readyRes.ok) {
    throw new Error(`Real Go server at ${baseUrl}/readyz returned ${readyRes.status}; ensure Postgres + done-when-server are running.`);
  }

  const ssrModulePath = resolve("scripts/ssr-server.mjs");
  const ssrMod = (await import(pathToFileURL(ssrModulePath).href)) as SsrServerModule;
  const ssrServer = ssrMod.createSsrServer({ distDir: resolve("dist"), apiOrigin: baseUrl });
  const appUrl = await listen(ssrServer);

  return {
    appUrl,
    apiUrl: baseUrl,
    close: () => closeServer(ssrServer),
  };
}

/**
 * Prepares a Playwright context for a real Go server without mocking any `/api/v1/*` route.
 * Only when running locally without a Custd edge proxy serving `/.well-known/custd.json`, supplies
 * a minimal hosted-app discovery document so `CustdHostedAppProvider` enters the `ready` state.
 */
export async function prepareRealServerContext(context: BrowserContext, appUrl: string): Promise<void> {
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: appUrl });

  const discoveryProbe = await fetch(`${appUrl}/.well-known/custd.json`).catch(() => null);
  if (discoveryProbe?.ok) {
    return;
  }

  const origin = new URL(appUrl).origin;
  const host = new URL(appUrl).host;
  const noopAnalyticsBase = `${origin}/__real_e2e_noop_analytics`;

  await context.route("**/.well-known/custd.json", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json; charset=utf-8",
      body: JSON.stringify({
        apiBaseUrl: noopAnalyticsBase,
        host,
        siteUuid: "00000000-0000-4000-8000-000000000001",
        browserKey: "real-server-e2e",
        environment: "test",
        capabilities: ["app_data"],
      }),
    });
  });

  await context.route(`${noopAnalyticsBase}/**`, async (route) => {
    await route.fulfill({ status: 204 });
  });
}

/**
 * Serves only discovery and the sign-in pages from the fake, and gives signed-in users real access
 * tokens from the local issuer. Every API call still reaches the real server.
 */
export async function routeSignIn(
  context: BrowserContext,
  fake: FakeCustd,
  appUrl: string,
  userPrefix = "user",
): Promise<void> {
  const user = `${userPrefix}-${randomUUID()}`;
  for (const pattern of [`${appUrl}/.well-known/custd.json`, "**/__auth/**"]) {
    await context.route(pattern, async (route) => {
      const request = route.request();
      const { status, headers, body } = fake.handle({
        method: request.method(),
        url: request.url(),
        headers: await request.allHeaders(),
        body: request.postData(),
      });
      const text = typeof body === "string" ? body : "";
      if (status !== 200 || !text.includes('"access_token"')) {
        await route.fulfill({ status, headers, body: text });
        return;
      }
      const issued = await fetch(`${REAL_SERVER_ISSUER_URL}/token?user=${user}`);
      const { accessToken } = (await issued.json()) as { accessToken: string };
      const session = JSON.parse(text) as Record<string, unknown>;
      await route.fulfill({ status, headers, json: { ...session, access_token: accessToken } });
    });
  }
}

export function attachRealServerDiagnostics(page: Page): RealServerDiagnostics {
  const pageErrors: string[] = [];
  const consoleErrors: string[] = [];
  const serverErrors: string[] = [];
  const refusals: string[] = [];

  page.on("pageerror", (err: Error) => {
    pageErrors.push(err.message);
  });
  page.on("console", (msg: ConsoleMessage) => {
    // Refused requests are recorded below, with their address.
    if (msg.type() === "error" && !msg.text().startsWith("Failed to load resource")) {
      consoleErrors.push(msg.text());
    }
  });
  page.on("response", (res) => {
    // Standalone CI runs done-when-server without Custd realtime credentials,
    // so POST .../realtime-grant intentionally returns 503 to engage polling fallback.
    if (res.status() === 503 && res.url().endsWith("/realtime-grant")) {
      return;
    }
    const line = `${res.status()} ${res.request().method()} ${res.url()}`;
    if (res.status() >= 500) {
      serverErrors.push(line);
    } else if (res.status() >= 400 && !(res.status() === 404 && new URL(res.url()).pathname.endsWith("/forecast/latest"))) {
      refusals.push(line);
    }
  });

  return { pageErrors, consoleErrors, serverErrors, refusals };
}
