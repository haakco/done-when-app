import { createReadStream, existsSync, readFileSync, statSync } from "node:fs";
import http from "node:http";
import https from "node:https";
import { extname, resolve, sep } from "node:path";
import { pathToFileURL } from "node:url";

export const SSR_DATA_ELEMENT_ID = "__DONE_WHEN_SSR_DATA__";
export const OWNER_TOKEN_HEADER = "x-donewhen-owner-token";
export const OWNER_TOKEN_COOKIE = "done_when_owner_token";

const EMPTY_ROOT = '<div id="root"></div>';
const TITLE_TAG = /<title>[^<]*<\/title>/;
const DESCRIPTION_TAG = /<meta\s+name="description"\s+content="[^"]*"\s*\/?>/;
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

function securityHeadersFor(pathname) {
  const headers = {
    "X-Content-Type-Options": "nosniff",
  };
  if (!pathname.startsWith(EMBED_PREFIX)) {
    headers["X-Frame-Options"] = "DENY";
  }
  if (isNoIndexRoute(pathname)) {
    headers["X-Robots-Tag"] = "noindex";
  }
  if (isNoReferrerRoute(pathname)) {
    headers["Referrer-Policy"] = "no-referrer";
  }
  return headers;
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

function sendNotFound(res, distDir, normalizedPath = "/404", isHead = false) {
  const headers = securityHeadersFor(normalizedPath);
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

function proxyApiRequest(req, res, apiOriginUrl) {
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
      upstreamRes.pipe(res);
    },
  );

  upstreamReq.on("error", (err) => {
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

function injectSsrDocument(shell, result) {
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

export function createSsrServer({
  distDir = resolve("dist"),
  apiOrigin = "http://127.0.0.1:8080",
  entryServerPath,
  renderApp,
} = {}) {
  const resolvedDistDir = resolve(distDir);
  const apiOriginUrl = new URL(apiOrigin);
  let cachedAppShell = null;
  let cachedRenderApp = renderApp ?? null;

  async function loadRenderApp() {
    if (cachedRenderApp) return cachedRenderApp;
    const targetPath = entryServerPath
      ? resolve(entryServerPath)
      : resolve(resolvedDistDir, "ssr/entry-server.js");
    const mod = await import(pathToFileURL(targetPath).href);
    if (typeof mod.renderApp !== "function") {
      throw new Error(`SSR entry module ${targetPath} does not export renderApp()`);
    }
    cachedRenderApp = mod.renderApp;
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
      let parsedUrl;
      try {
        parsedUrl = new URL(rawUrl, "http://localhost");
      } catch {
        sendNotFound(res, resolvedDistDir, "/404", isHead);
        return;
      }

      if (parsedUrl.pathname === "/api/v1" || parsedUrl.pathname.startsWith("/api/v1/")) {
        proxyApiRequest(req, res, apiOriginUrl);
        return;
      }

      const normalized = normalizePath(parsedUrl.pathname);

      if (normalized === "/healthz" && (req.method === "GET" || isHead)) {
        res.writeHead(200, {
          "Content-Type": "application/json; charset=utf-8",
          "Cache-Control": "no-store",
          ...securityHeadersFor(normalized),
        });
        res.end(isHead ? undefined : JSON.stringify({ status: "ok" }));
        return;
      }

      const secHeaders = securityHeadersFor(normalized);

      if (req.method === "GET" || isHead) {
        const prerenderedFile = PRERENDERED_PUBLIC_FILES.get(normalized);
        if (prerenderedFile) {
          const target = safeResolveUnder(resolvedDistDir, prerenderedFile);
          if (target && existsSync(target) && statSync(target).isFile()) {
            serveFile(res, target, 200, "public, max-age=60", secHeaders, isHead);
            return;
          }
        }

        if (normalized !== "/") {
          let decodedPath;
          try {
            decodedPath = decodeURIComponent(parsedUrl.pathname);
          } catch {
            sendNotFound(res, resolvedDistDir, normalized, isHead);
            return;
          }
          if (decodedPath.includes("..") || decodedPath.includes("\0")) {
            sendNotFound(res, resolvedDistDir, normalized, isHead);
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
          });
          const html = injectSsrDocument(shell, result);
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

      sendNotFound(res, resolvedDistDir, normalized, isHead);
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

  const server = createSsrServer({ distDir, apiOrigin });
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
