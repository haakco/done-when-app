import { text } from "node:stream/consumers";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { dehydrate, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { prerenderToNodeStream } from "react-dom/static";
import { StaticRouter } from "react-router";
import { App } from "./App";
import { MeetingHudApiClient, meetingQueryKeys } from "./data/meeting-hud-api";
import {
  DEFAULT_DESCRIPTION,
  DEFAULT_TITLE,
  normalizePublicPath,
  publicRouteFor,
} from "./public-routes";

export const SSR_DATA_ELEMENT_ID = "__DONE_WHEN_SSR_DATA__";
const DEFAULT_SSR_FETCH_TIMEOUT_MS = 2000;

function createDefaultSsrFetch(): typeof fetch {
  return (input, init) => {
    const timeoutSignal = AbortSignal.timeout(DEFAULT_SSR_FETCH_TIMEOUT_MS);
    const signal = init?.signal
      ? AbortSignal.any([init.signal, timeoutSignal])
      : timeoutSignal;
    return globalThis.fetch(input, { ...init, signal });
  };
}

export interface SsrRenderOptions {
  readonly apiBaseUrl: string;
  readonly authHeader?: string | undefined;
  readonly ownerToken?: string | undefined;
  readonly fetchImpl?: typeof fetch | undefined;
}

export interface SsrRenderResult {
  readonly html: string;
  readonly dehydratedStateJson: string;
  readonly title: string;
  readonly description: string;
  readonly status: number;
}

type RouteMatch =
  | { readonly kind: "library" }
  | { readonly kind: "type"; readonly typeId: string }
  | { readonly kind: "run"; readonly runId: string }
  | { readonly kind: "summary"; readonly runId: string }
  | { readonly kind: "share"; readonly token: string }
  | { readonly kind: "known"; readonly title: string; readonly description: string }
  | { readonly kind: "not-found" };

const KNOWN_SINGLE_SEGMENTS = new Set(["/mine", "/api", "/auth/callback"]);
const KNOWN_ONE_PARAM_PREFIXES = [
  "/new/",
  "/plan/",
  "/c/",
  "/p/",
  "/m/",
  "/d/",
  "/edit/",
  "/meet/",
  "/embed/model/",
];

function decodeSegment(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function matchRoute(pathname: string): RouteMatch {
  const pub = publicRouteFor(pathname);
  if (pub) {
    return { kind: "known", title: pub.title, description: pub.description };
  }
  if (pathname === "/meet") {
    return { kind: "library" };
  }
  const typeMatch = /^\/meet\/types\/([^/]+)$/.exec(pathname);
  if (typeMatch?.[1]) {
    return { kind: "type", typeId: decodeSegment(typeMatch[1]) };
  }
  const runMatch = /^\/meet\/run\/([^/]+)$/.exec(pathname);
  if (runMatch?.[1]) {
    return { kind: "run", runId: decodeSegment(runMatch[1]) };
  }
  const summaryMatch = /^\/meet\/summary\/([^/]+)$/.exec(pathname);
  if (summaryMatch?.[1]) {
    return { kind: "summary", runId: decodeSegment(summaryMatch[1]) };
  }
  const shareMatch = /^\/meet\/share\/([^/]+)$/.exec(pathname);
  if (shareMatch?.[1]) {
    return { kind: "share", token: decodeSegment(shareMatch[1]) };
  }
  if (KNOWN_SINGLE_SEGMENTS.has(pathname)) {
    return { kind: "known", title: DEFAULT_TITLE, description: DEFAULT_DESCRIPTION };
  }
  for (const prefix of KNOWN_ONE_PARAM_PREFIXES) {
    if (pathname.startsWith(prefix)) {
      const rest = pathname.slice(prefix.length);
      if (rest.length > 0 && !rest.includes("/")) {
        return { kind: "known", title: DEFAULT_TITLE, description: DEFAULT_DESCRIPTION };
      }
    }
  }
  return { kind: "not-found" };
}

function metaForMatch(match: RouteMatch): {
  readonly title: string;
  readonly description: string;
  readonly status: number;
} {
  switch (match.kind) {
    case "library":
      return {
        title: "Meetings — Done When",
        description: "Manage timed meeting agendas, open the live HUD, and review past summaries.",
        status: 200,
      };
    case "type":
      return {
        title: "Meeting type — Done When",
        description: "Edit a meeting agenda template, preview sections, and start a timed run.",
        status: 200,
      };
    case "run":
      return {
        title: "Live meeting HUD — Done When",
        description: "Run a timed meeting agenda with live pacing, notes, and spin-offs.",
        status: 200,
      };
    case "summary":
      return {
        title: "Meeting summary — Done When",
        description: "Review planned versus actual meeting duration, notes, ratings, and spin-offs.",
        status: 200,
      };
    case "share":
      return {
        title: "Shared meeting view — Done When",
        description: "Follow a live or finished meeting agenda read-only.",
        status: 200,
      };
    case "known":
      return {
        title: match.title,
        description: match.description,
        status: 200,
      };
    case "not-found":
      return {
        title: `Not found — ${DEFAULT_TITLE}`,
        description: DEFAULT_DESCRIPTION,
        status: 404,
      };
  }
}

function parseBearerToken(authHeader: string | undefined): string | undefined {
  if (!authHeader) return undefined;
  const match = /^Bearer\s+(.+)$/i.exec(authHeader.trim());
  return match?.[1]?.trim() || undefined;
}

function stripQueryAndHash(urlPath: string): string {
  const withoutHash = urlPath.split("#")[0] ?? "/";
  const withoutQuery = withoutHash.split("?")[0] ?? "/";
  const withLeadingSlash = withoutQuery.startsWith("/") ? withoutQuery : `/${withoutQuery}`;
  return normalizePublicPath(withLeadingSlash);
}

async function prefetchRoute(
  queryClient: QueryClient,
  client: MeetingHudApiClient,
  match: RouteMatch,
): Promise<void> {
  try {
    switch (match.kind) {
      case "library":
        await queryClient.query({
          queryKey: meetingQueryKeys.library(),
          queryFn: () => client.getLibrary(),
        });
        return;
      case "type":
        await queryClient.query({
          queryKey: meetingQueryKeys.type(match.typeId),
          queryFn: () => client.getMeetingType(match.typeId),
        });
        return;
      case "run":
      case "summary":
        await queryClient.query({
          queryKey: meetingQueryKeys.run(match.runId),
          queryFn: () => client.getRun(match.runId),
        });
        return;
      case "share":
        await queryClient.query({
          queryKey: meetingQueryKeys.sharedRun(match.token),
          queryFn: () => client.getSharedRun(match.token),
        });
        return;
      case "known":
      case "not-found":
        return;
    }
  } catch {
    // 401, 404, or upstream errors are left uncached so the client renders auth/retry/empty states cleanly.
  }
}

export async function renderApp(
  urlPath: string,
  opts: SsrRenderOptions,
): Promise<SsrRenderResult> {
  const pathname = stripQueryAndHash(urlPath);
  const match = matchRoute(pathname);
  const meta = metaForMatch(match);

  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 30_000 },
    },
  });

  const client = new MeetingHudApiClient({
    baseUrl: opts.apiBaseUrl,
    bearerToken: parseBearerToken(opts.authHeader),
    ownerToken: opts.ownerToken,
    fetchImpl: opts.fetchImpl ?? createDefaultSsrFetch(),
  });

  await prefetchRoute(queryClient, client, match);

  const dehydratedStateJson = JSON.stringify(dehydrate(queryClient)).replace(/</g, "\\u003c");
  const errors: unknown[] = [];

  const { prelude } = await prerenderToNodeStream(
    <QueryClientProvider client={queryClient}>
      <StaticRouter location={urlPath}>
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
    throw first instanceof Error ? first : new Error(`SSR error on ${urlPath}: ${String(first)}`);
  }

  return {
    html,
    dehydratedStateJson,
    title: meta.title,
    description: meta.description,
    status: meta.status,
  };
}
