/**
 * Prerenders every public route into dist/ and writes dist/sitemap.xml, so readers that do not
 * run JavaScript receive each page's own heading, content, title and description. Interactive,
 * form, account and share routes stay on the untouched empty app.html shell. Run by `pnpm build`.
 */
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { text } from "node:stream/consumers";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { prerenderToNodeStream } from "react-dom/static";
import { StaticRouter } from "react-router";
import { App } from "../src/App";
import {
  assertValidPublicRoutes,
  buildSitemapXml,
  injectPrerenderedRoute,
  PUBLIC_ORIGIN,
  PUBLIC_ROUTES,
} from "../src/public-routes";

const EMPTY_ROOT = '<div id="root"></div>';

assertValidPublicRoutes(PUBLIC_ROUTES);

const distDir = resolve("dist");
const shellFile = resolve(distDir, "index.html");
const appShellFile = resolve(distDir, "app.html");
const shell = readFileSync(shellFile, "utf8");
const appShell = readFileSync(appShellFile, "utf8");
if (!appShell.includes(EMPTY_ROOT)) {
  throw new Error(`${appShellFile} must stay an empty shell with ${EMPTY_ROOT}`);
}

async function renderRoute(path: string): Promise<string> {
  const errors: unknown[] = [];
  const { prelude } = await prerenderToNodeStream(
    <QueryClientProvider client={new QueryClient()}>
      <StaticRouter location={path}>
        <CustdHostedAppProvider>
          <App />
        </CustdHostedAppProvider>
      </StaticRouter>
    </QueryClientProvider>,
    {
      progressiveChunkSize: Number.POSITIVE_INFINITY,
      onError(error) {
        errors.push(error);
      },
    },
  );
  const html = await text(prelude);
  if (errors.length > 0) {
    const first = errors[0];
    throw first instanceof Error ? first : new Error(`Prerender error on ${path}: ${String(first)}`);
  }
  return html;
}

const renderedTitles = new Set<string>();
const renderedDescriptions = new Set<string>();

for (const route of PUBLIC_ROUTES) {
  const rendered = await renderRoute(route.path);
  const documentHtml = injectPrerenderedRoute(shell, route, rendered);
  const headMatch = /<head>([\s\S]*?)<\/head>/.exec(documentHtml);
  const head = headMatch?.[1] ?? "";
  const titleMatch = /<title>([^<]*)<\/title>/.exec(head);
  const descriptionMatch = /<meta\s+name="description"\s+content="([^"]*)"\s*\/?>/.exec(head);
  if (!titleMatch?.[1] || !descriptionMatch?.[1]) {
    throw new Error(`Missing <title> or <meta name="description"> in <head> for ${route.path}`);
  }
  renderedTitles.add(titleMatch[1]);
  renderedDescriptions.add(descriptionMatch[1]);

  const target = resolve(distDir, route.outputFile);
  mkdirSync(dirname(target), { recursive: true });
  writeFileSync(target, documentHtml);
}

if (renderedTitles.size !== PUBLIC_ROUTES.length) {
  throw new Error(`Expected ${PUBLIC_ROUTES.length} distinct <title> values, got ${renderedTitles.size}`);
}
if (renderedDescriptions.size !== PUBLIC_ROUTES.length) {
  throw new Error(`Expected ${PUBLIC_ROUTES.length} distinct descriptions, got ${renderedDescriptions.size}`);
}

writeFileSync(resolve(distDir, "sitemap.xml"), buildSitemapXml(PUBLIC_ROUTES, PUBLIC_ORIGIN));
