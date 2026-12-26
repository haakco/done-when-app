import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  MeetingApiError,
  MeetingHudApiClient,
  OWNER_TOKEN_HEADER,
  claimStoredOwnerTokenIfSignedIn,
  getOrMintOwnerToken,
  loadStoredOwnerToken,
  meetingQueryKeys,
  saveStoredOwnerToken,
} from "./meeting-hud-api";

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function getHeader(init: RequestInit | undefined, name: string): string | null {
  return new Headers(init?.headers).get(name);
}

describe("MeetingHudApiClient", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("sends appropriate auth headers for bearer, owner-token, claim, and share requests", async () => {
    const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
    const mockFetch: typeof fetch = (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      calls.push({ url, init });
      return Promise.resolve(
        jsonResponse({
          ownerToken: "tok-new",
          result: {
            movedTypes: 1,
            skippedConflictTypes: 0,
            movedRuns: 2,
            updatedSessionState: true,
          },
          run: {
            id: "r1",
            templateId: "t1",
            templateHash: "h1",
            resolvedTemplateYaml: "title: T\n",
            startedAt: "2026-10-30T09:00:00.000Z",
            durationMinutes: 15,
            changeSeq: 3,
            createdAt: "2026-10-30T09:00:00.000Z",
            updatedAt: "2026-10-30T09:00:00.000Z",
          },
          events: [],
          notes: [],
          ratings: [],
          serverTime: "2026-10-30T09:00:05.000Z",
        }),
      );
    };

    const ownerClient = new MeetingHudApiClient({
      baseUrl: "https://api.example.test",
      ownerToken: "owner-abc",
      fetchImpl: mockFetch,
    });
    await ownerClient.getRun("r1", 4);
    expect(calls[0]?.url).toBe("https://api.example.test/api/v1/meeting-runs/r1?sinceSeq=4");
    expect(getHeader(calls[0]?.init, OWNER_TOKEN_HEADER)).toBe("owner-abc");
    expect(getHeader(calls[0]?.init, "Authorization")).toBeNull();

    await ownerClient.getSharedRun("share-xyz", 2);
    expect(calls[1]?.url).toBe("https://api.example.test/api/v1/share/share-xyz?sinceSeq=2");
    expect(getHeader(calls[1]?.init, OWNER_TOKEN_HEADER)).toBeNull();
    expect(getHeader(calls[1]?.init, "Authorization")).toBeNull();

    const bearerClient = new MeetingHudApiClient({
      baseUrl: "https://api.example.test",
      bearerToken: "jwt-123",
      ownerToken: "owner-should-not-win",
      fetchImpl: mockFetch,
    });
    await bearerClient.getLibrary();
    expect(getHeader(calls[2]?.init, "Authorization")).toBe("Bearer jwt-123");
    expect(getHeader(calls[2]?.init, OWNER_TOKEN_HEADER)).toBeNull();

    await bearerClient.claimOwnerLink("legacy-owner-tok");
    expect(calls[3]?.url).toBe("https://api.example.test/api/v1/owner-links/claim");
    expect(getHeader(calls[3]?.init, "Authorization")).toBe("Bearer jwt-123");
    expect(getHeader(calls[3]?.init, OWNER_TOKEN_HEADER)).toBe("legacy-owner-tok");
  });

  it("tracks serverTimeOffsetMs from responses with serverTime", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-10-30T09:00:00.000Z"));
    const mockFetch: typeof fetch = () =>
      Promise.resolve(
        jsonResponse({
          types: [],
          serverTime: "2026-10-30T09:00:07.500Z",
        }),
      );
    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    await client.listMeetingTypes();
    expect(client.getServerTimeOffsetMs()).toBe(7500);
    expect(client.serverNow().toISOString()).toBe("2026-10-30T09:00:07.500Z");
  });

  it("maps 409 run_finished and network errors into MeetingApiError flags", async () => {
    const finishedFetch: typeof fetch = () =>
      Promise.resolve(
        jsonResponse({ error: "run_finished", message: "run already finished" }, 409),
      );
    const finishedClient = new MeetingHudApiClient({ fetchImpl: finishedFetch });
    await expect(
      finishedClient.appendEvents("r1", [
        {
          id: "e1",
          path: "s/a",
          eventType: "activated",
          timestamp: "2026-10-30T09:00:00.000Z",
        },
      ]),
    ).rejects.toMatchObject({
      name: "MeetingApiError",
      status: 409,
      code: "run_finished",
      isConflict: true,
      isNetwork: false,
    });

    const netFetch: typeof fetch = () => Promise.reject(new TypeError("Failed to fetch"));
    const netClient = new MeetingHudApiClient({ fetchImpl: netFetch });
    try {
      await netClient.getLibrary();
      expect.unreachable("should have thrown");
    } catch (err) {
      expect(err).toBeInstanceOf(MeetingApiError);
      const apiErr = err as MeetingApiError;
      expect(apiErr.isNetwork).toBe(true);
      expect(apiErr.status).toBe(0);
    }
  });

  it("exposes stable TanStack Query keys and exports raw YAML text", async () => {
    const mockFetch: typeof fetch = () =>
      Promise.resolve(
        new Response("title: Standup\ndurationMinutes: 15\n", {
          status: 200,
          headers: { "Content-Type": "text/yaml" },
        }),
      );
    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    expect(await client.exportMeetingType("daily-standup")).toContain("title: Standup");
    expect(meetingQueryKeys.library()).toEqual(["meeting-hud", "library"]);
    expect(meetingQueryKeys.types()).toEqual(["meeting-hud", "types"]);
    expect(meetingQueryKeys.type("t1")).toEqual(["meeting-hud", "types", "t1"]);
    expect(meetingQueryKeys.run("r1")).toEqual(["meeting-hud", "runs", "r1"]);
    expect(meetingQueryKeys.sharedRun("s1")).toEqual(["meeting-hud", "share", "s1"]);
  });
});

describe("owner links", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  it("mints and persists owner token once", async () => {
    let mintCount = 0;
    const mockFetch: typeof fetch = () => {
      mintCount += 1;
      return Promise.resolve(
        jsonResponse({ ownerToken: "minted-1", serverTime: "2026-10-30T09:00:00.000Z" }, 201),
      );
    };
    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    expect(loadStoredOwnerToken()).toBeNull();
    expect(await getOrMintOwnerToken(client)).toBe("minted-1");
    expect(await getOrMintOwnerToken(client)).toBe("minted-1");
    expect(mintCount).toBe(1);
    expect(loadStoredOwnerToken()).toBe("minted-1");
  });

  it("rotates share links via POST /api/v1/meeting-runs/{id}/share-link/rotate", async () => {
    const calls: Array<{ url: string; method: string | undefined }> = [];
    const client = new MeetingHudApiClient({
      baseUrl: "https://api.example.test",
      ownerToken: "owner-1",
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        calls.push({ url, method: init?.method });
        return Promise.resolve(
          jsonResponse({ runId: "r1", shareToken: "rotated-tok", serverTime: "2026-10-30T09:00:00.000Z" }),
        );
      },
    });
    const rotated = await client.rotateShareLink("r1");
    expect(rotated.shareToken).toBe("rotated-tok");
    expect(calls[0]).toEqual({
      url: "https://api.example.test/api/v1/meeting-runs/r1/share-link/rotate",
      method: "POST",
    });
  });

  it("uses bearerTokenProvider for fresh tokens and claims stored anonymous owner token once on sign-in", async () => {
    let tokenSeq = 0;
    const calls: Array<{ url: string; auth: string | null; owner: string | null }> = [];
    let failClaim = true;

    const client = new MeetingHudApiClient({
      baseUrl: "https://api.example.test",
      bearerTokenProvider: () => {
        tokenSeq += 1;
        return Promise.resolve(`fresh-jwt-${tokenSeq}`);
      },
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        calls.push({
          url,
          auth: getHeader(init, "Authorization"),
          owner: getHeader(init, OWNER_TOKEN_HEADER),
        });
        if (url.endsWith("/owner-links/claim") && failClaim) {
          return Promise.resolve(jsonResponse({ error: "unavailable", message: "Try again" }, 503));
        }
        return Promise.resolve(
          jsonResponse({
            result: { movedTypes: 1, skippedConflictTypes: 0, movedRuns: 1, updatedSessionState: true },
            types: [],
            unfinished: [],
            completed: [],
            serverTime: "2026-10-30T09:00:00.000Z",
          }),
        );
      },
    });

    await client.getLibrary();
    expect(calls[0]).toEqual({
      url: "https://api.example.test/api/v1/library",
      auth: "Bearer fresh-jwt-1",
      owner: null,
    });

    saveStoredOwnerToken("anon-owner-99");
    await expect(claimStoredOwnerTokenIfSignedIn(client)).rejects.toThrow(/Try again/);
    // Must NOT clear anonymous owner token when claim fails!
    expect(loadStoredOwnerToken()).toBe("anon-owner-99");

    failClaim = false;
    const claimed = await claimStoredOwnerTokenIfSignedIn(client);
    expect(claimed?.result.movedRuns).toBe(1);
    expect(calls[2]).toEqual({
      url: "https://api.example.test/api/v1/owner-links/claim",
      auth: "Bearer fresh-jwt-3",
      owner: "anon-owner-99",
    });
    expect(loadStoredOwnerToken()).toBeNull();
  });

  it("claims the anonymous link before the first signed-in request", async () => {
    saveStoredOwnerToken("anon-1");
    const urls: string[] = [];
    let claimStatus = 503;
    const client = new MeetingHudApiClient({
      bearerTokenProvider: () => Promise.resolve("jwt"),
      fetchImpl: (input) => {
        const url = input instanceof Request ? input.url : input.toString();
        urls.push(url);
        const status = url.endsWith("/claim") ? claimStatus : 200;
        return Promise.resolve(jsonResponse({ error: "e", message: "m", serverTime: "2026-10-30T09:00:00.000Z" }, status));
      },
    });

    await expect(client.getLibrary()).rejects.toMatchObject({ status: 503 });
    expect(urls).toEqual(["/api/v1/owner-links/claim"]);

    claimStatus = 200;
    await Promise.all([client.getLibrary(), client.getRun("r1")]);
    expect(urls.filter((url) => url.endsWith("/claim"))).toHaveLength(2);
    expect(urls[1]).toBe("/api/v1/owner-links/claim");
    expect(loadStoredOwnerToken()).toBeNull();
  });

  it("carries on when the link can never be claimed, and asks only once", async () => {
    saveStoredOwnerToken("someone-elses");
    const urls: string[] = [];
    const client = new MeetingHudApiClient({
      bearerTokenProvider: () => Promise.resolve("jwt"),
      fetchImpl: (input) => {
        const url = input instanceof Request ? input.url : input.toString();
        urls.push(url);
        return Promise.resolve(jsonResponse({ error: "forbidden", message: "m" }, url.endsWith("/claim") ? 403 : 200));
      },
    });
    await client.getLibrary();
    await client.getLibrary();
    expect(urls).toEqual(["/api/v1/owner-links/claim", "/api/v1/library", "/api/v1/library"]);
  });
});
