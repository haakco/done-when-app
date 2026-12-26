import { accessSync, constants as fsConstants, createReadStream, existsSync, readFileSync, statSync } from "node:fs";
import http from "node:http";
import https from "node:https";
import { extname, resolve, sep } from "node:path";
import { pipeline } from "node:stream";
import { pathToFileURL } from "node:url";

export const SSR_DATA_ELEMENT_ID = "__DONE_WHEN_SSR_DATA__";
export const OWNER_TOKEN_HEADER = "x-donewhen-owner-token";
export const OWNER_TOKEN_COOKIE = "done_when_owner_token";
export const DEFAULT_API_TIMEOUT_MS = 2000;
export const DEFAULT_API_PROXY_IDLE_TIMEOUT_MS = 30_000;
export const DEFAULT_CANONICAL_ORIGIN = "https://done-when.custd.dev";

const EMPTY_ROOT = '<div id="root"></div>';
const TITLE_TAG = /<title>[^<]*<\/title>/;
const DESCRIPTION_TAG = /<meta\s+name="description"\s+content="[^"]*"\s*\/?>/;
const CANONICAL_TAG = /<link\s+[^>]*rel=["']canonical["'][^>]*\/?>/i;
const HEAD_CLOSE_TAG = /<\/head>/i;
const BODY_CLOSE_TAG = /<\/body>/i;

const PRERENDERED_PUBLIC_FILES = new Map([
  ["/", "index.html"],
  ["/examples/plan", "examples/plan/index.html"],
  ["/examples/meeting", "examples/meeting/index.html"],
  ["/examples/dashboard", "examples/dashboard/index.html"],
  ["/examples/project", "examples/project/index.html"],
  ["/examples/model", "examples/model/index.html"],
  ["/help/forecasting", "help/forecasting/index.html"],
]);

const DYNAMIC_PREFIXES = [
  "/meet/",
  "/edit/",
  "/new/",
  "/c/",
  "/p/",
  "/m/",
  "/d/",
  "/plan/",
  "/embed/model/",
];

const DYNAMIC_EXACT = new Set(["/mine", "/meet", "/api", "/auth/callback"]);

const NOINDEX_EXACT = new Set(["/mine", "/meet", "/api", "/auth/callback"]);
const NOINDEX_PREFIXES = [
  "/mine/",
  "/meet/",
  "/edit/",
  "/new/",
  "/api/",
  "/embed/model/",
];

const NO_REFERRER_PREFIXES = [
  "/c/",
  "/p/",
  "/m/",
  "/d/",
  "/plan/",
  "/meet/share/",
  "/edit/",
  "/embed/model/",
];

const EMBED_PREFIX = "/embed/model/";

const HOP_BY_HOP_HEADERS = new Set([
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "te",
  "trailers",
  "transfer-encoding",
  "upgrade",
]);

const CONTENT_TYPES = new Map([
  [".html", "text/html; charset=utf-8"],
  [".js", "application/javascript; charset=utf-8"],
  [".mjs", "application/javascript; charset=utf-8"],
  [".css", "text/css; charset=utf-8"],
  [".json", "application/json; charset=utf-8"],
  [".svg", "image/svg+xml"],
  [".png", "image/png"],
  [".jpg", "image/jpeg"],
  [".jpeg", "image/jpeg"],
  [".webp", "image/webp"],
  [".ico", "image/x-icon"],
  [".woff2", "font/woff2"],
  [".xml", "application/xml; charset=utf-8"],
  [".txt", "text/plain; charset=utf-8"],
  [".map", "application/json; charset=utf-8"],
  [".webmanifest", "application/manifest+json; charset=utf-8"],
]);

function normalizePath(pathname) {
  if (pathname.length > 1 && pathname.endsWith("/")) {
    return pathname.slice(0, -1);
  }
  return pathname;
}

function escapeHtmlText(value) {
  return String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

function escapeHtmlAttribute(value) {
  return escapeHtmlText(value).replaceAll('"', "&quot;");
}

function parseCookieHeader(cookieHeader, targetName) {
  if (!cookieHeader) return undefined;
  for (const part of cookieHeader.split(";")) {
    const eqIndex = part.indexOf("=");
    if (eqIndex <= 0) continue;
    const key = part.slice(0, eqIndex).trim();
    if (key !== targetName) continue;
    const rawVal = part.slice(eqIndex + 1).trim();
    try {
      const decoded = decodeURIComponent(rawVal);
      return decoded.length > 0 ? decoded : undefined;
    } catch {
      return rawVal.length > 0 ? rawVal : undefined;
    }
  }
  return undefined;
}

function isDynamicAppRoute(pathname) {
  if (DYNAMIC_EXACT.has(pathname)) return true;
  return DYNAMIC_PREFIXES.some((prefix) => pathname.startsWith(prefix));
}

function isNoIndexRoute(pathname) {
  if (NOINDEX_EXACT.has(pathname)) return true;
  return NOINDEX_PREFIXES.some((prefix) => pathname.startsWith(prefix));
}

function isNoReferrerRoute(pathname) {
  return NO_REFERRER_PREFIXES.some((prefix) => pathname.startsWith(prefix));
}

function securityHeadersFor(pathname, forceNoIndex = false) {
  const headers = {
    "X-Content-Type-Options": "nosniff",
  };
  if (!pathname.startsWith(EMBED_PREFIX)) {
    headers["X-Frame-Options"] = "DENY";
  }
  if (forceNoIndex || isNoIndexRoute(pathname)) {
    headers["X-Robots-Tag"] = "noindex";
  }
  if (isNoReferrerRoute(pathname)) {
    headers["Referrer-Policy"] = "no-referrer";
  }
  return headers;
}

function isLoopbackHost(host) {
  const cleaned = host.trim().toLowerCase();
  if (cleaned.startsWith("[")) {
    const end = cleaned.indexOf("]");
    const bare = end > 0 ? cleaned.slice(1, end) : cleaned;
    return bare === "::1";
  }
  const colonIdx = cleaned.indexOf(":");
  const hostname = colonIdx >= 0 ? cleaned.slice(0, colonIdx) : cleaned;
  return hostname === "127.0.0.1" || hostname === "localhost" || hostname === "::1";
}

function resolveRequestHost(req) {
  const rawPublic = req.headers["x-donewhen-public-host"];
  const publicValue = Array.isArray(rawPublic) ? rawPublic[0] : rawPublic;
  if (typeof publicValue === "string" && publicValue.trim().length > 0) {
    const first = publicValue.split(",")[0]?.trim().toLowerCase() ?? "";
    if (first.length > 0) return { host: first, forwarded: true };
  }
  const rawForwarded = req.headers["x-forwarded-host"];
  const forwardedValue = Array.isArray(rawForwarded) ? rawForwarded[0] : rawForwarded;
  if (typeof forwardedValue === "string" && forwardedValue.trim().length > 0) {
    const first = forwardedValue.split(",")[0]?.trim().toLowerCase() ?? "";
    if (first.length > 0) return { host: first, forwarded: true };
  }
  const rawHost = req.headers.host;
  const hostValue = typeof rawHost === "string" ? rawHost.trim().toLowerCase() : "";
  return { host: hostValue, forwarded: false };
}

function isNonCanonicalHostRequest(req, canonicalHost) {
  const { host, forwarded } = resolveRequestHost(req);
  if (!host) return false;
  if (!forwarded && isLoopbackHost(host) && !isLoopbackHost(canonicalHost)) {
    return false;
  }
  return host !== canonicalHost;
}

function extractHeadTagContent(html, pattern, fallback) {
  const match = html.match(pattern);
  const raw = match?.[1]?.trim();
  return raw && raw.length > 0 ? raw : fallback;
}

function injectCanonicalShareMeta(html, canonicalOriginClean, normalizedPath) {
  if (/<meta\s+[^>]*property=["']og:image["']/i.test(html)) {
    return html;
  }
  const title = extractHeadTagContent(html, /<title>([^<]*)<\/title>/i, "Done When?");
  const description = extractHeadTagContent(
    html,
    /<meta\s+name=["']description["']\s+content=["']([^"']*)["']/i,
    "Count your progress, get an honest forecast, share one link.",
  );
  const ogPath = PRERENDERED_PUBLIC_FILES.has(normalizedPath) ? normalizedPath : "/";
  const pageUrl = `${canonicalOriginClean}${ogPath}`;
  const imageUrl = `${canonicalOriginClean}/.well-known/custd-card/site.png`;
  const tags = [
    `<meta property="og:title" content="${escapeHtmlAttribute(title)}" />`,
    `<meta property="og:description" content="${escapeHtmlAttribute(description)}" />`,
    `<meta property="og:image" content="${escapeHtmlAttribute(imageUrl)}" />`,
    `<meta property="og:image:width" content="1200" />`,
    `<meta property="og:image:height" content="630" />`,
    `<meta property="og:url" content="${escapeHtmlAttribute(pageUrl)}" />`,
    `<meta property="og:type" content="website" />`,
    `<meta property="og:site_name" content="Done When?" />`,
    `<meta name="twitter:card" content="summary_large_image" />`,
    `<meta name="twitter:title" content="${escapeHtmlAttribute(title)}" />`,
    `<meta name="twitter:description" content="${escapeHtmlAttribute(description)}" />`,
    `<meta name="twitter:image" content="${escapeHtmlAttribute(imageUrl)}" />`,
  ].join("\n  ");
  if (HEAD_CLOSE_TAG.test(html)) {
    return html.replace(HEAD_CLOSE_TAG, (match) => `  ${tags}\n${match}`);
  }
  return `${tags}\n${html}`;
}

function injectCanonicalLink(html, canonicalUrl) {
  const canonicalTag = `<link rel="canonical" href="${escapeHtmlAttribute(canonicalUrl)}" />`;
  if (CANONICAL_TAG.test(html)) {
    return html.replace(CANONICAL_TAG, () => canonicalTag);
  }
  if (HEAD_CLOSE_TAG.test(html)) {
    return html.replace(HEAD_CLOSE_TAG, (match) => `  ${canonicalTag}\n${match}`);
  }
  return `${canonicalTag}\n${html}`;
}

function createTimeoutFetch(timeoutMs) {
  return (input, init) => {
    const timeoutSignal = AbortSignal.timeout(timeoutMs);
    const signal = init?.signal
      ? AbortSignal.any([init.signal, timeoutSignal])
      : timeoutSignal;
    return globalThis.fetch(input, { ...init, signal });
  };
}

function isReadableFile(filePath) {
  try {
    accessSync(filePath, fsConstants.R_OK);
    return statSync(filePath).isFile();
  } catch {
    return false;
  }
}

function safeResolveUnder(rootDir, relativePath) {
  const cleaned = relativePath.replace(/^\/+/, "");
  const resolvedRoot = resolve(rootDir);
  const candidate = resolve(resolvedRoot, cleaned);
  if (candidate !== resolvedRoot && !candidate.startsWith(resolvedRoot + sep)) {
    return null;
  }
  return candidate;
}

function serveFile(
  res,
  filePath,
  statusCode = 200,
  cacheControl = "public, max-age=60",
  extraHeaders = {},
  isHead = false,
) {
  const ext = extname(filePath).toLowerCase();
  const contentType = CONTENT_TYPES.get(ext) ?? "application/octet-stream";
  res.writeHead(statusCode, {
    "Content-Type": contentType,
    "Cache-Control": cacheControl,
    ...extraHeaders,
  });
  if (isHead) {
    res.end();
    return;
  }
  createReadStream(filePath).pipe(res);
}

function sendNotFound(res, distDir, normalizedPath = "/404", isHead = false, forceNoIndex = false) {
  const headers = securityHeadersFor(normalizedPath, forceNoIndex);
  const notFoundFile = safeResolveUnder(distDir, "404.html");
  if (notFoundFile && existsSync(notFoundFile) && statSync(notFoundFile).isFile()) {
    serveFile(res, notFoundFile, 404, "no-store", headers, isHead);
    return;
  }
  res.writeHead(404, {
    "Content-Type": "text/html; charset=utf-8",
    "Cache-Control": "no-store",
    ...headers,
  });
  res.end(isHead ? undefined : "<!doctype html><html><body><h1>Not found</h1></body></html>");
}

function filterRequestHeaders(headers, targetHost) {
  const out = {};
  for (const [key, value] of Object.entries(headers)) {
    if (value === undefined) continue;
    const lower = key.toLowerCase();
    if (HOP_BY_HOP_HEADERS.has(lower) || lower === "host") continue;
    out[key] = value;
  }
  out.host = targetHost;
  return out;
}

function filterResponseHeaders(headers) {
  const out = {};
  for (const [key, value] of Object.entries(headers)) {
    if (value === undefined) continue;
    if (HOP_BY_HOP_HEADERS.has(key.toLowerCase())) continue;
    out[key] = value;
  }
  return out;
}

function proxyApiRequest(req, res, apiOriginUrl, idleTimeoutMs) {
  const requestUrl = req.url ?? "/";
  const transport = apiOriginUrl.protocol === "https:" ? https : http;
  const upstreamReq = transport.request(
    {
      protocol: apiOriginUrl.protocol,
      hostname: apiOriginUrl.hostname,
      port: apiOriginUrl.port || (apiOriginUrl.protocol === "https:" ? 443 : 80),
      path: requestUrl,
      method: req.method,
      headers: filterRequestHeaders(req.headers, apiOriginUrl.host),
    },
    (upstreamRes) => {
      res.writeHead(upstreamRes.statusCode ?? 502, filterResponseHeaders(upstreamRes.headers));
      // An answer cut short closes the browser's connection too, so nothing waits for the rest of it.
      pipeline(upstreamRes, res, () => undefined);
    },
  );

  // An idle limit, not a total one: a slow but moving download still finishes.
  upstreamReq.setTimeout(idleTimeoutMs, () => {
    upstreamReq.destroy(new Error(`API upstream sent nothing for ${idleTimeoutMs}ms`));
  });
  res.on("close", () => {
    if (!res.writableFinished) upstreamReq.destroy();
  });
  upstreamReq.on("error", (err) => {
    if (res.destroyed) return;
    if (res.headersSent) {
      res.destroy(err);
      return;
    }
    res.writeHead(502, {
      "Content-Type": "application/json; charset=utf-8",
      "X-Content-Type-Options": "nosniff",
    });
    res.end(
      JSON.stringify({
        error: "upstream_unavailable",
        message: "API upstream is unavailable.",
      }),
    );
  });

  req.pipe(upstreamReq);
}

function injectSsrDocument(shell, result, canonicalOriginClean, normalizedPath, canonicalUrl = null) {
  const safeJson = String(result.dehydratedStateJson ?? "{}").replace(/</g, "\\u003c");
  const titleTag = `<title>${escapeHtmlText(result.title)}</title>`;
  const descriptionTag = `<meta name="description" content="${escapeHtmlAttribute(result.description)}" />`;
  const dataScript = `<script id="${SSR_DATA_ELEMENT_ID}" type="application/json">${safeJson}</script>`;

  let html = shell;
  if (TITLE_TAG.test(html)) {
    html = html.replace(TITLE_TAG, () => titleTag);
  }
  if (DESCRIPTION_TAG.test(html)) {
    html = html.replace(DESCRIPTION_TAG, () => descriptionTag);
  }
  html = injectCanonicalShareMeta(html, canonicalOriginClean, normalizedPath);
  if (canonicalUrl) {
    html = injectCanonicalLink(html, canonicalUrl);
  }
  if (!html.includes(EMPTY_ROOT)) {
    throw new Error(`app.html is missing ${EMPTY_ROOT}`);
  }
  html = html.replace(EMPTY_ROOT, () => `<div id="root">${result.html}</div>`);
  if (BODY_CLOSE_TAG.test(html)) {
    html = html.replace(BODY_CLOSE_TAG, (match) => `${dataScript}${match}`);
  } else {
    html = `${html}${dataScript}`;
  }
  return html;
}

async function loadRenderer(entryPath) {
  const mod = await import(pathToFileURL(entryPath).href);
  if (typeof mod.renderApp !== "function") {
    throw new Error(`SSR entry module ${entryPath} does not export renderApp()`);
  }
  return mod.renderApp;
}

export function createSsrServer({
  distDir = resolve("dist"),
  apiOrigin = "http://127.0.0.1:8080",
  entryServerPath,
  renderApp,
  apiTimeoutMs = DEFAULT_API_TIMEOUT_MS,
  apiProxyIdleTimeoutMs,
  proxyIdleTimeoutMs,
  canonicalOrigin = process.env.CANONICAL_ORIGIN ?? DEFAULT_CANONICAL_ORIGIN,
} = {}) {
  const resolvedDistDir = resolve(distDir);
  const apiOriginUrl = new URL(apiOrigin);
  const canonicalUrlObj = new URL(canonicalOrigin);
  const canonicalOriginClean = canonicalUrlObj.origin;
  const canonicalHost = canonicalUrlObj.host.toLowerCase();
  const ssrFetchImpl = createTimeoutFetch(apiTimeoutMs);
  let cachedAppShell = null;
  let cachedRenderApp = renderApp ?? null;

  function resolveEntryServerPath() {
    return entryServerPath
      ? resolve(entryServerPath)
      : resolve(resolvedDistDir, "ssr/entry-server.js");
  }

  function checkBuildHealth() {
    const missing = [];
    const appShellPath = resolve(resolvedDistDir, "app.html");
    const clientNestedIndex = resolve(resolvedDistDir, "client/index.html");
    const rootIndex = resolve(resolvedDistDir, "index.html");
    const htmlTemplatePath = existsSync(clientNestedIndex) ? clientNestedIndex : rootIndex;

    if (!isReadableFile(appShellPath)) {
      missing.push("app.html");
    }
    if (!isReadableFile(htmlTemplatePath)) {
      missing.push("index.html");
    }
    if (!renderApp && !isReadableFile(resolveEntryServerPath())) {
      missing.push("ssr/entry-server.js");
    }
    return missing;
  }

  async function loadRenderApp() {
    cachedRenderApp ??= await loadRenderer(resolveEntryServerPath());
    return cachedRenderApp;
  }

  function loadAppShell() {
    if (cachedAppShell !== null) return cachedAppShell;
    cachedAppShell = readFileSync(resolve(resolvedDistDir, "app.html"), "utf8");
    return cachedAppShell;
  }

  return http.createServer((req, res) => {
    void (async () => {
      const rawUrl = req.url ?? "/";
      const isHead = req.method === "HEAD";
      const nonCanonical = isNonCanonicalHostRequest(req, canonicalHost);
      let parsedUrl;
      try {
        parsedUrl = new URL(rawUrl, "http://localhost");
      } catch {
        sendNotFound(res, resolvedDistDir, "/404", isHead, nonCanonical);
        return;
      }

      if (parsedUrl.pathname === "/api/v1" || parsedUrl.pathname.startsWith("/api/v1/")) {
        proxyApiRequest(
          req,
          res,
          apiOriginUrl,
          apiProxyIdleTimeoutMs ?? proxyIdleTimeoutMs ?? DEFAULT_API_PROXY_IDLE_TIMEOUT_MS,
        );
        return;
      }

      const normalized = normalizePath(parsedUrl.pathname);

      if (normalized === "/healthz" && (req.method === "GET" || isHead)) {
        const missing = checkBuildHealth();
        const rendererFailed =
          missing.length === 0 &&
          (await loadRenderApp().then(
            () => false,
            (err) => {
              console.error("SSR renderer cannot load:", err);
              return true;
            },
          ));
        if (missing.length > 0 || rendererFailed) {
          res.writeHead(503, {
            "Content-Type": "application/json; charset=utf-8",
            "Cache-Control": "no-store",
            ...securityHeadersFor(normalized, nonCanonical),
          });
          res.end(isHead ? undefined : JSON.stringify({ status: "unhealthy", missing, rendererFailed }));
          return;
        }
        res.writeHead(200, {
          "Content-Type": "application/json; charset=utf-8",
          "Cache-Control": "no-store",
          ...securityHeadersFor(normalized, nonCanonical),
        });
        res.end(isHead ? undefined : JSON.stringify({ status: "ok" }));
        return;
      }

      const secHeaders = securityHeadersFor(normalized, nonCanonical);
      const canonicalUrl = nonCanonical ? `${canonicalOriginClean}${normalized}` : null;

      if (req.method === "GET" || isHead) {
        const prerenderedFile = PRERENDERED_PUBLIC_FILES.get(normalized);
        if (prerenderedFile) {
          const target = safeResolveUnder(resolvedDistDir, prerenderedFile);
          if (target && existsSync(target) && statSync(target).isFile()) {
            let html = injectCanonicalShareMeta(
              readFileSync(target, "utf8"),
              canonicalOriginClean,
              normalized,
            );
            if (nonCanonical && canonicalUrl) {
              html = injectCanonicalLink(html, canonicalUrl);
            }
            res.writeHead(200, {
              "Content-Type": "text/html; charset=utf-8",
              "Cache-Control": "public, max-age=60",
              ...secHeaders,
            });
            res.end(isHead ? undefined : html);
            return;
          }
        }

        if (normalized !== "/") {
          let decodedPath;
          try {
            decodedPath = decodeURIComponent(parsedUrl.pathname);
          } catch {
            sendNotFound(res, resolvedDistDir, normalized, isHead, nonCanonical);
            return;
          }
          if (decodedPath.includes("..") || decodedPath.includes("\0")) {
            sendNotFound(res, resolvedDistDir, normalized, isHead, nonCanonical);
            return;
          }
          const assetFile = safeResolveUnder(resolvedDistDir, decodedPath);
          if (assetFile && existsSync(assetFile) && statSync(assetFile).isFile()) {
            const cacheHeader = decodedPath.startsWith("/assets/")
              ? "public, max-age=31536000, immutable"
              : "public, max-age=60";
            serveFile(res, assetFile, 200, cacheHeader, secHeaders, isHead);
            return;
          }
        }
      }

      if (isDynamicAppRoute(normalized)) {
        try {
          const renderer = await loadRenderApp();
          const shell = loadAppShell();
          const rawAuth = req.headers.authorization;
          const authHeader = typeof rawAuth === "string" ? rawAuth : undefined;
          const rawOwner = req.headers[OWNER_TOKEN_HEADER];
          const headerOwner =
            typeof rawOwner === "string" && rawOwner.trim().length > 0
              ? rawOwner.trim()
              : undefined;
          const cookieOwner = parseCookieHeader(req.headers.cookie, OWNER_TOKEN_COOKIE);
          const ownerToken = headerOwner ?? cookieOwner;

          const result = await renderer(rawUrl, {
            apiBaseUrl: apiOrigin,
            authHeader,
            ownerToken,
            fetchImpl: ssrFetchImpl,
          });
          const html = injectSsrDocument(shell, result, canonicalOriginClean, normalized, canonicalUrl);
          res.writeHead(result.status ?? 200, {
            "Content-Type": "text/html; charset=utf-8",
            "Cache-Control": "no-store",
            ...secHeaders,
          });
          res.end(isHead ? undefined : html);
        } catch (err) {
          console.error("SSR render failed:", err);
          res.writeHead(500, {
            "Content-Type": "text/html; charset=utf-8",
            "Cache-Control": "no-store",
            ...secHeaders,
          });
          res.end(isHead ? undefined : "<!doctype html><html><body><h1>Server error</h1></body></html>");
        }
        return;
      }

      sendNotFound(res, resolvedDistDir, normalized, isHead, nonCanonical);
    })();
  });
}

function isDirectCliRun() {
  const entry = process.argv[1];
  if (!entry) return false;
  return import.meta.url === pathToFileURL(resolve(entry)).href;
}

if (isDirectCliRun()) {
  const port = Number.parseInt(process.env.PORT ?? "4174", 10);
  const distDir = process.env.DIST_DIR ?? "dist";
  const apiOrigin = process.env.DONE_WHEN_API_ORIGIN ?? "http://127.0.0.1:8080";

  // A renderer that cannot load fails the start, so a bad build never takes over from a good one.
  const renderApp = await loadRenderer(resolve(distDir, "ssr/entry-server.js"));
  const server = createSsrServer({ distDir, apiOrigin, renderApp });
  server.listen(port, () => {
    console.log(`SSR server listening on http://127.0.0.1:${port} (apiOrigin=${apiOrigin}, distDir=${distDir})`);
  });

  const shutdown = () => {
    server.close(() => {
      process.exit(0);
    });
  };
  process.on("SIGINT", shutdown);
  process.on("SIGTERM", shutdown);
}
