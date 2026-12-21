export interface PublicRoute {
  path: string;
  title: string;
  description: string;
  outputFile: string;
}

export const PUBLIC_ORIGIN = "https://done-when.custd.dev";
export const DEFAULT_TITLE = "Done When";
export const DEFAULT_DESCRIPTION = "Track progress, get an honest forecast, and share a link.";

export const PUBLIC_ROUTES: readonly PublicRoute[] = [
  {
    path: "/",
    title: "Done When — Plan projects, forecast progress and run meetings",
    description: "Plan projects, forecast progress and run meetings. Share the whole picture from one dashboard.",
    outputFile: "index.html",
  },
  {
    path: "/examples/plan",
    title: "Launch plan example — Done When",
    description: "See how a dependency plan connects tasks and simulates when the whole launch could finish.",
    outputFile: "examples/plan/index.html",
  },
  {
    path: "/examples/meeting",
    title: "Sample meeting example — Done When",
    description: "Step through a timed 15-minute launch review in the Meeting HUD, capture notes and spin-offs, and review the summary.",
    outputFile: "examples/meeting/index.html",
  },
  {
    path: "/examples/dashboard",
    title: "Sample dashboard — Done When",
    description: "See a launch plan forecast, meeting review, project estimate and cost model together on one live dashboard.",
    outputFile: "examples/dashboard/index.html",
  },
  {
    path: "/examples/project",
    title: "Project estimate example — Done When",
    description: "Track a single finish-date range for a project and narrow the estimate as dates become certain.",
    outputFile: "examples/project/index.html",
  },
  {
    path: "/examples/model",
    title: "Cost model example — Done When",
    description: "Combine uncertain printing and delivery cost ranges in a model to see what to budget.",
    outputFile: "examples/model/index.html",
  },
  {
    path: "/help/forecasting",
    title: "Forecasting guide — Done When",
    description: "Read forecast medians, 90% ranges and deadline probabilities, and choose inputs that match how your work gets done.",
    outputFile: "help/forecasting/index.html",
  },
];

export function normalizePublicPath(pathname: string): string {
  if (pathname.length > 1 && pathname.endsWith("/")) {
    return pathname.slice(0, -1);
  }
  return pathname;
}

export function publicRouteFor(pathname: string): PublicRoute | undefined {
  const normalized = normalizePublicPath(pathname);
  return PUBLIC_ROUTES.find((route) => route.path === normalized);
}

function escapeXml(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&apos;");
}

function escapeHtmlText(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

function escapeHtmlAttribute(value: string): string {
  return escapeHtmlText(value).replaceAll('"', "&quot;");
}

export function assertValidPublicRoutes(routes: readonly PublicRoute[] = PUBLIC_ROUTES): void {
  if (routes.length === 0) {
    throw new Error("PUBLIC_ROUTES must not be empty");
  }
  const paths = new Set<string>();
  const titles = new Set<string>();
  const descriptions = new Set<string>();
  const outputFiles = new Set<string>();
  for (const route of routes) {
    if (!route.path.startsWith("/")) {
      throw new Error(`Public route path must start with "/": ${route.path}`);
    }
    if (!route.title.trim()) {
      throw new Error(`Public route ${route.path} has an empty title`);
    }
    if (!route.description.trim()) {
      throw new Error(`Public route ${route.path} has an empty description`);
    }
    if (!route.outputFile.endsWith(".html")) {
      throw new Error(`Public route ${route.path} outputFile must end with .html: ${route.outputFile}`);
    }
    if (paths.has(route.path)) {
      throw new Error(`Duplicate public route path: ${route.path}`);
    }
    if (titles.has(route.title)) {
      throw new Error(`Duplicate public route title: ${route.title}`);
    }
    if (descriptions.has(route.description)) {
      throw new Error(`Duplicate public route description: ${route.description}`);
    }
    if (outputFiles.has(route.outputFile)) {
      throw new Error(`Duplicate public route outputFile: ${route.outputFile}`);
    }
    paths.add(route.path);
    titles.add(route.title);
    descriptions.add(route.description);
    outputFiles.add(route.outputFile);
  }
}

export function buildSitemapXml(routes: readonly PublicRoute[] = PUBLIC_ROUTES, origin: string = PUBLIC_ORIGIN): string {
  const base = origin.replace(/\/+$/, "");
  const entries = routes
    .map((route) => `  <url><loc>${escapeXml(`${base}${route.path}`)}</loc></url>`)
    .join("\n");
  return `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${entries}\n</urlset>\n`;
}

const EMPTY_ROOT = '<div id="root"></div>';
const TITLE_TAG = /<title>[^<]*<\/title>/;
const DESCRIPTION_TAG = /<meta\s+name="description"\s+content="[^"]*"\s*\/?>/;
const HEADING_TAG = /<h1(?:\s|>)/i;

export function assertRenderedPublicHtml(path: string, renderedHtml: string): void {
  if (!HEADING_TAG.test(renderedHtml)) {
    throw new Error(`Prerendered public route ${path} does not contain an <h1> heading`);
  }
  const loadingIndex = renderedHtml.indexOf("Loading");
  if (loadingIndex !== -1) {
    const snippet = renderedHtml.slice(Math.max(0, loadingIndex - 60), loadingIndex + 80);
    throw new Error(`Prerendered public route ${path} still contains "Loading" near: ${snippet}`);
  }
}

export function injectPrerenderedRoute(shell: string, route: PublicRoute, renderedHtml: string): string {
  if (!shell.includes(EMPTY_ROOT)) {
    throw new Error(`Template shell has no ${EMPTY_ROOT} to fill`);
  }
  if (!TITLE_TAG.test(shell)) {
    throw new Error("Template shell has no <title> tag to replace");
  }
  if (!DESCRIPTION_TAG.test(shell)) {
    throw new Error('Template shell has no <meta name="description"> tag to replace');
  }
  assertRenderedPublicHtml(route.path, renderedHtml);

  const nextTitle = `<title>${escapeHtmlText(route.title)}</title>`;
  const nextDescription = `<meta name="description" content="${escapeHtmlAttribute(route.description)}" />`;
  return shell
    .replace(TITLE_TAG, () => nextTitle)
    .replace(DESCRIPTION_TAG, () => nextDescription)
    .replace(EMPTY_ROOT, () => `<div id="root">${renderedHtml}</div>`);
}
