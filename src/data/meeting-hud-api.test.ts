import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  MeetingApiError,
  MeetingHudApiClient,
  OWNER_TOKEN_HEADER,
  claimStoredOwnerTokenIfSignedIn,
  clearNoteDraft,
  dismissParkedOp,
  enqueuePendingOp,
  flushPendingOps,
  getOrMintOwnerToken,
  listParkedOps,
  listPendingOps,
  loadNoteDrafts,
  loadStoredOwnerToken,
  meetingQueryKeys,
  mergeConflictingNoteBodies,
  retryParkedOp,
  saveNoteDraft,
  saveStoredOwnerToken,
  type PendingOp,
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
      isRunFinished: true,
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

describe("device storage and offline draft/op queue", () => {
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

  it("persists note drafts and clears them cleanly", () => {
    saveNoteDraft({
      runId: "r1",
      noteId: "n1",
      path: "s/a",
      kind: "item",
      body: "draft body",
      revision: 2,
      updatedAt: "2026-10-30T09:01:00.000Z",
    });
    expect(loadNoteDrafts("r1")).toHaveLength(1);
    expect(loadNoteDrafts("r1")[0]?.body).toBe("draft body");
    expect(loadNoteDrafts("r2")).toEqual([]);
    clearNoteDraft("r1", "n1");
    expect(loadNoteDrafts("r1")).toEqual([]);
  });

  it("flushes pending ops FIFO and retains remaining ops on network failure", async () => {
    const op1: PendingOp = {
      opId: "op-1",
      runId: "r1",
      createdAt: "2026-10-30T09:00:01.000Z",
      op: {
        type: "events",
        events: [
          {
            id: "e1",
            path: "s/a",
            eventType: "activated",
            timestamp: "2026-10-30T09:00:01.000Z",
          },
        ],
      },
    };
    const op2: PendingOp = {
      opId: "op-2",
      runId: "r1",
      createdAt: "2026-10-30T09:00:02.000Z",
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "hello", revision: 1 },
      },
    };
    enqueuePendingOp(op1);
    enqueuePendingOp(op2);

    const seenUrls: string[] = [];
    let attempt = 0;
    const flakyFetch: typeof fetch = (input) => {
      attempt += 1;
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      seenUrls.push(url);
      if (attempt === 2) {
        return Promise.reject(new TypeError("Offline"));
      }
      return Promise.resolve(
        jsonResponse({
          events: [],
          note: {
            id: "n1",
            runId: "r1",
            path: "s/a",
            kind: "item",
            body: "hello",
            revision: 1,
            createdAt: "2026-10-30T09:00:02.000Z",
            updatedAt: "2026-10-30T09:00:02.000Z",
          },
          changeSeq: attempt,
          serverTime: "2026-10-30T09:00:03.000Z",
        }),
      );
    };

    const client = new MeetingHudApiClient({ fetchImpl: flakyFetch });
    const firstPass = await flushPendingOps(client, "r1");
    expect(firstPass).toEqual({ flushed: 1, remaining: 1, parked: 0 });
    expect(seenUrls[0]).toBe("/api/v1/meeting-runs/r1/events");
    expect(listPendingOps("r1").map((entry) => entry.opId)).toEqual(["op-2"]);

    const secondPass = await flushPendingOps(client, "r1");
    expect(secondPass).toEqual({ flushed: 1, remaining: 0, parked: 0 });
    expect(listPendingOps("r1")).toEqual([]);
  });

  it("parks permanently refused 4xx ops without blocking subsequent FIFO ops and supports retry/dismiss", async () => {
    enqueuePendingOp({
      opId: "op-bad",
      runId: "r1",
      createdAt: "2026-10-30T09:00:01.000Z",
      op: {
        type: "events",
        events: [
          {
            id: "e-bad",
            path: "s/a",
            eventType: "activated",
            timestamp: "2026-10-30T09:00:01.000Z",
          },
        ],
      },
    });
    enqueuePendingOp({
      opId: "op-good",
      runId: "r1",
      createdAt: "2026-10-30T09:00:02.000Z",
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "keeps flowing", revision: 1 },
      },
    });

    const seenUrls: string[] = [];
    const mockFetch: typeof fetch = (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      seenUrls.push(url);
      if (url.endsWith("/events")) {
        return Promise.resolve(
          jsonResponse({ error: "forbidden", message: "Not allowed to modify events" }, 403),
        );
      }
      return Promise.resolve(
        jsonResponse({
          note: {
            id: "n1",
            runId: "r1",
            path: "s/a",
            kind: "item",
            body: "keeps flowing",
            revision: 1,
            createdAt: "2026-10-30T09:00:02.000Z",
            updatedAt: "2026-10-30T09:00:02.000Z",
          },
          changeSeq: 2,
          serverTime: "2026-10-30T09:00:03.000Z",
        }),
      );
    };

    const client = new MeetingHudApiClient({ fetchImpl: mockFetch });
    const result = await flushPendingOps(client, "r1");
    expect(result).toEqual({ flushed: 1, remaining: 0, parked: 1 });
    expect(seenUrls).toEqual(["/api/v1/meeting-runs/r1/events", "/api/v1/meeting-runs/r1/notes/n1"]);
    expect(listPendingOps("r1")).toEqual([]);
    expect(listParkedOps("r1")).toHaveLength(1);
    expect(listParkedOps("r1")[0]?.message).toBe("Not allowed to modify events");

    const retried = retryParkedOp("op-bad");
    expect(retried?.opId).toBe("op-bad");
    expect(listParkedOps("r1")).toEqual([]);
    expect(listPendingOps("r1").map((entry) => entry.opId)).toEqual(["op-bad"]);

    // Park again then dismiss
    await flushPendingOps(client, "r1");
    expect(listParkedOps("r1")).toHaveLength(1);
    dismissParkedOp("op-bad");
    expect(listParkedOps("r1")).toEqual([]);
  });

  it("retains ops in queue on transient 429 and 503 responses", async () => {
    enqueuePendingOp({
      opId: "op-transient",
      runId: "r1",
      createdAt: "2026-10-30T09:00:01.000Z",
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "wait", revision: 1 },
      },
    });
    const client = new MeetingHudApiClient({
      fetchImpl: () => Promise.resolve(jsonResponse({ error: "rate_limited", message: "Slow down" }, 429)),
    });
    const result = await flushPendingOps(client, "r1");
    expect(result).toEqual({ flushed: 0, remaining: 1, parked: 0 });
    expect(listParkedOps("r1")).toEqual([]);
    expect(listPendingOps("r1")).toHaveLength(1);
  });

  it("resolves stale note 409 conflict by preserving both remote and local text", async () => {
    expect(mergeConflictingNoteBodies("Remote text", "Local text")).toContain("Remote text");
    expect(mergeConflictingNoteBodies("Remote text", "Local text")).toContain("Local text");

    enqueuePendingOp({
      opId: "op-note-conflict",
      runId: "r1",
      createdAt: "2026-10-30T09:00:02.000Z",
      op: {
        type: "note",
        noteId: "n1",
        payload: { path: "s/a", kind: "item", body: "Device 1 text", revision: 2 },
      },
    });

    const savedBodies: Array<{ body: string; revision: number }> = [];
    let notePutCount = 0;
    const conflictFetch: typeof fetch = (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (url.endsWith("/notes/n1") && init?.method === "PUT") {
        notePutCount += 1;
        const parsed = JSON.parse(typeof init.body === "string" ? init.body : "{}") as { body: string; revision: number };
        savedBodies.push(parsed);
        if (notePutCount === 1) {
          return Promise.resolve(jsonResponse({ error: "conflict", message: "Stale revision" }, 409));
        }
        return Promise.resolve(
          jsonResponse({
            note: {
              id: "n1",
              runId: "r1",
              path: "s/a",
              kind: "item",
              body: parsed.body,
              revision: parsed.revision,
              createdAt: "2026-10-30T09:00:00.000Z",
              updatedAt: "2026-10-30T09:00:05.000Z",
            },
            changeSeq: 5,
            serverTime: "2026-10-30T09:00:05.000Z",
          }),
        );
      }
      return Promise.resolve(
        jsonResponse({
          run: {
            id: "r1",
            templateId: "t1",
            templateHash: "h1",
            resolvedTemplateYaml: "title: T\n",
            startedAt: "2026-10-30T09:00:00.000Z",
            durationMinutes: 15,
            changeSeq: 4,
            createdAt: "2026-10-30T09:00:00.000Z",
            updatedAt: "2026-10-30T09:00:04.000Z",
          },
          events: [],
          notes: [
            {
              id: "n1",
              runId: "r1",
              path: "s/a",
              kind: "item",
              body: "Device 2 text",
              revision: 3,
              createdAt: "2026-10-30T09:00:00.000Z",
              updatedAt: "2026-10-30T09:00:04.000Z",
            },
          ],
          ratings: [],
          serverTime: "2026-10-30T09:00:04.000Z",
        }),
      );
    };

    const client = new MeetingHudApiClient({ fetchImpl: conflictFetch });
    const result = await flushPendingOps(client, "r1");
    expect(result).toEqual({ flushed: 1, remaining: 0, parked: 0 });
    expect(savedBodies).toHaveLength(2);
    expect(savedBodies[1]?.revision).toBe(4);
    expect(savedBodies[1]?.body).toContain("Device 2 text");
    expect(savedBodies[1]?.body).toContain("Device 1 text");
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
});
