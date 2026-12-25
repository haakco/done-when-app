import { CustdHostedAppProvider } from "@haakco/custd-react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render } from "@testing-library/react";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { createElement } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it } from "vitest";
import { App } from "./App";
import {
  assertRenderedPublicHtml,
  assertValidPublicRoutes,
  buildSitemapXml,
  DEFAULT_DESCRIPTION,
  DEFAULT_TITLE,
  injectPrerenderedRoute,
  PUBLIC_ORIGIN,
  PUBLIC_ROUTES,
  publicRouteFor,
} from "./public-routes";

const root = resolve(import.meta.dirname, "..");

type Card = { cardTemplate: string; title: string; description?: string };
type RoutingRules = {
  indexFile: string;
  notFoundPage: string;
  spaFallbacks: { prefix: string; file: string }[];
  headers: { route: string; headers: { name: string; value: string }[] }[];
  cache: { match: string; mode: string }[];
  shareableRoutes: (Card & { route: string; kind: string })[];
  siteCard: Card;
};

/**
 * Card fields Custd's share previews fill (services/app-delivery/internal/preview/item_read.go).
 */
const ITEM_FIELDS = new Set(["name", "description", "unit", "target", "deliveryTarget", "estimateLow", "estimateHigh", "chance", "itemCount", "percent", "quantityCount", "resultRange"]);
const SITE_FIELDS = new Set(["title", "description"]);
const FIELD = /\{\{\s*([A-Za-z][A-Za-z0-9_.-]*)\s*\}\}/g;

function fieldsOf(text: string): string[] {
  return [...text.matchAll(FIELD)].map((match) => match[1] ?? "");
}

/** A file in the built release: Vite entries at the root, everything else from public/. */
function inRelease(file: string): boolean {
  return existsSync(resolve(root, file)) || existsSync(resolve(root, "public", file));
}

const rules = JSON.parse(readFileSync(resolve(root, "public/custd-app.json"), "utf8")) as RoutingRules;
const template = (file: string) => readFileSync(resolve(root, "public", file), "utf8");

describe("custd-app.json routing rules", () => {
  it("names files the release contains and keeps fallbacks scoped so unknown paths get a real 404", () => {
    for (const file of [rules.indexFile, rules.notFoundPage, ...rules.spaFallbacks.map((fallback) => fallback.file)]) {
      expect(inRelease(file), file).toBe(true);
    }
    for (const { prefix, file } of rules.spaFallbacks) {
      expect(prefix).toMatch(/^(\/[a-z]+)+\/$/);
      // index.html carries the prerendered home page, which must not appear under any other route.
      expect(file, prefix).toBe("app.html");
    }
    expect(rules.cache).toEqual([{ match: "assets/**", mode: "immutable" }]);
  });

  it("keeps the app's own screens out of search, and the public pages in it", () => {
    const noindex = rules.headers
      .filter((rule) => rule.headers.some(({ name, value }) => name === "X-Robots-Tag" && value === "noindex"))
      .map(({ route }) => route);
    expect(noindex).toEqual(expect.arrayContaining(["/new/**", "/mine/**", "/meet/**", "/api/**"]));
    for (const { path } of PUBLIC_ROUTES) {
      expect(noindex.some((route) => `${path}/`.startsWith(route.replace("**", ""))), path).toBe(false);
    }
  });

  it("shares only the read-only routes, each with its item kind and a card", () => {
    expect(rules.shareableRoutes.map(({ route, kind }) => [route, kind])).toEqual([
      ["/c/*", "measurement_project"],
      ["/p/*", "measurement_project"],
      ["/m/*", "uncertainty_model"],
      ["/d/*", "link_collection"],
    ]);
    for (const card of [...rules.shareableRoutes, rules.siteCard]) {
      expect(card.title.trim()).not.toBe("");
      expect(inRelease(card.cardTemplate), card.cardTemplate).toBe(true);
    }
  });

  it("uses only fields the previews fill", () => {
    for (const route of rules.shareableRoutes) {
      for (const field of fieldsOf(`${route.title} ${route.description ?? ""} ${template(route.cardTemplate)}`)) {
        expect(ITEM_FIELDS, `${route.route}: ${field}`).toContain(field);
      }
    }
    for (const field of fieldsOf(template(rules.siteCard.cardTemplate))) {
      expect(SITE_FIELDS, `site card: ${field}`).toContain(field);
    }
  });
});

describe("share card templates", () => {
  it("has a 1200×630 template for each item kind and the site", () => {
    const cards = readdirSync(resolve(root, "public/share-cards")).sort();
    expect(cards).toEqual(["counter.svg", "dashboard.svg", "model.svg", "project.svg", "site.svg"]);
    for (const card of cards) {
      expect(template(`share-cards/${card}`), card).toContain('width="1200" height="630"');
    }
  });

  it("draws the counter's progress as a percentage of a nested bar", () => {
    expect(template("share-cards/counter.svg")).toMatch(/<svg x="80" y="390" width="1040" height="28">[\s\S]*width="\{\{percent\}\}%"/);
  });
});

describe("public routes, sitemap and prerender", () => {
  afterEach(() => {
    cleanup();
  });

  it("defines the seven public routes with distinct titles, descriptions and output files", () => {
    assertValidPublicRoutes(PUBLIC_ROUTES);
    expect(PUBLIC_ROUTES.map(({ path, outputFile }) => [path, outputFile])).toEqual([
      ["/", "index.html"],
      ["/examples/plan", "examples/plan/index.html"],
      ["/examples/meeting", "examples/meeting/index.html"],
      ["/examples/dashboard", "examples/dashboard/index.html"],
      ["/examples/project", "examples/project/index.html"],
      ["/examples/model", "examples/model/index.html"],
      ["/help/forecasting", "help/forecasting/index.html"],
    ]);
    expect(new Set(PUBLIC_ROUTES.map((route) => route.title)).size).toBe(7);
    expect(new Set(PUBLIC_ROUTES.map((route) => route.description)).size).toBe(7);
  });

  it("matches public routes (including trailing slashes) and excludes private, form and share routes", () => {
    for (const route of PUBLIC_ROUTES) {
      expect(publicRouteFor(route.path)).toEqual(route);
      if (route.path !== "/") {
        expect(publicRouteFor(`${route.path}/`)).toEqual(route);
      }
    }
    for (const nonPublic of ["/mine", "/new/counter", "/new/plan", "/api", "/edit/c", "/c/abc", "/p/abc", "/m/abc", "/meet/abc", "/d/abc", "/plan/abc", "/embed/model/abc", "/auth/callback"]) {
      expect(publicRouteFor(nonPublic), nonPublic).toBeUndefined();
    }
  });

  it("generates sitemap.xml from the public route list and names it in robots.txt", () => {
    const sitemap = buildSitemapXml(PUBLIC_ROUTES, PUBLIC_ORIGIN);
    const locs = [...sitemap.matchAll(/<loc>([^<]+)<\/loc>/g)].map((match) => match[1]);
    expect(locs).toEqual([
      "https://done-when.custd.dev/",
      "https://done-when.custd.dev/examples/plan",
      "https://done-when.custd.dev/examples/meeting",
      "https://done-when.custd.dev/examples/dashboard",
      "https://done-when.custd.dev/examples/project",
      "https://done-when.custd.dev/examples/model",
      "https://done-when.custd.dev/help/forecasting",
    ]);
    expect(template("robots.txt")).toContain(`Sitemap: ${PUBLIC_ORIGIN}/sitemap.xml`);
  });

  it("injects title, description and body into the shell and rejects missing <h1> or Loading placeholders", () => {
    const shell = readFileSync(resolve(root, "index.html"), "utf8");
    const route = PUBLIC_ROUTES[1];
    expect(route).toBeDefined();
    if (!route) return;

    const built = injectPrerenderedRoute(shell, route, "<h1>Launch the new site</h1><p>Cost $350 &amp; $650.</p>");
    expect(built).toContain(`<title>${route.title}</title>`);
    expect(built).toContain(`<meta name="description" content="${route.description}" />`);
    expect(built).toContain("<h1>Launch the new site</h1><p>Cost $350 &amp; $650.</p>");

    expect(() => { assertRenderedPublicHtml("/examples/plan", "<p>No heading</p>"); }).toThrow(/<h1>/);
    expect(() => { assertRenderedPublicHtml("/examples/plan", "<h1>Plan</h1><p>Loading example…</p>"); }).toThrow(/Loading/);
  });

  it("syncs document.title and meta description on route navigation", () => {
    let meta = document.querySelector<HTMLMetaElement>('meta[name="description"]');
    if (!meta) {
      meta = document.createElement("meta");
      meta.name = "description";
      document.head.appendChild(meta);
    }

    const renderAt = (path: string) => render(
      createElement(
        QueryClientProvider,
        { client: new QueryClient() },
        createElement(
          MemoryRouter,
          { initialEntries: [path] },
          createElement(CustdHostedAppProvider, null, createElement(App)),
        ),
      ),
    );

    const planRoute = publicRouteFor("/examples/plan");
    expect(planRoute).toBeDefined();
    renderAt("/examples/plan");
    expect(document.title).toBe(planRoute?.title);
    expect(meta.content).toBe(planRoute?.description);

    cleanup();
    renderAt("/mine");
    expect(document.title).toBe(DEFAULT_TITLE);
    expect(meta.content).toBe(DEFAULT_DESCRIPTION);
  });

  it("verifies built dist outputs when dist/ exists", () => {
    const distDir = resolve(root, "dist");
    if (!existsSync(resolve(distDir, "index.html"))) return;

    expect(readFileSync(resolve(distDir, "app.html"), "utf8")).toContain('<div id="root"></div>');
    expect(readFileSync(resolve(distDir, "sitemap.xml"), "utf8")).toBe(buildSitemapXml(PUBLIC_ROUTES, PUBLIC_ORIGIN));
    expect(readFileSync(resolve(distDir, "robots.txt"), "utf8")).toContain(`Sitemap: ${PUBLIC_ORIGIN}/sitemap.xml`);

    const titles = new Set<string>();
    const descriptions = new Set<string>();
    for (const route of PUBLIC_ROUTES) {
      const html = readFileSync(resolve(distDir, route.outputFile), "utf8");
      const head = /<head>([\s\S]*?)<\/head>/.exec(html)?.[1] ?? "";
      const title = /<title>([^<]*)<\/title>/.exec(head)?.[1];
      const description = /<meta\s+name="description"\s+content="([^"]*)"\s*\/?>/.exec(head)?.[1];
      expect(title, route.outputFile).toBe(route.title);
      expect(description, route.outputFile).toBe(route.description);
      expect(html, route.outputFile).toMatch(/<h1(?:\s|>)/i);
      expect(html, route.outputFile).not.toContain("Loading");
      if (title) titles.add(title);
      if (description) descriptions.add(description);
    }
    expect(titles.size).toBe(7);
    expect(descriptions.size).toBe(7);
  });
});
