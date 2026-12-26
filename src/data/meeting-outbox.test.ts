import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  MeetingHudApiClient,
  type BearerTokenProvider,
  type RunNoteDto,
  type RunRollCallDto,
  type RunSnapshotDto,
  type UpsertNoteRequestDto,
  type UpsertRollCallRequestDto,
} from "./meeting-hud-api";
import {
  clearInMemoryOutboxState,
  dismissParkedOp,
  flushPendingOps,
  followSnapshot,
  forgetRun,
  getOutboxStorageWarning,
  getRunOutbox,
  listParkedOps,
  listPendingOps,
  notesWithUnsent,
  queueNote,
  queueOp,
  queueRollCall,
  retryParkedOp,
  rollCallWithUnsent,
} from "./meeting-outbox";

const RUN = "r1";
const AT = "2026-12-26T09:00:00.000Z";
const EVENT = { id: "e1", path: "s/a", eventType: "completed", timestamp: AT } as const;

interface Refusal {
  readonly status: number;
  readonly error: string;
}

type Fault = (request: string) => Refusal | "offline" | "lost answer" | undefined;

const noFault: Fault = () => undefined;

/** Keeps one run the way the Go server does: a save must name the stored revision. */
function meetingServer() {
  const notes = new Map<string, RunNoteDto>();
  const state = {
    rollCall: undefined as RunRollCallDto | undefined,
    requests: [] as string[],
    finished: false,
    /** Answers a request instead of the server, or undefined to let it through. */
    fault: noFault,
  };
  const answer = (status: number, body: object): Response =>
    new Response(JSON.stringify({ message: "refused", ...body, serverTime: AT }), { status });

  const saveNote = (id: string, body: string): void => {
    const revision = (notes.get(id)?.revision ?? 0) + 1;
    notes.set(id, { id, runId: RUN, path: "s/a", kind: "item", body, revision, createdAt: AT, updatedAt: AT });
  };
  const putNote = (id: string, request: UpsertNoteRequestDto): Response => {
    const stored = notes.get(id);
    if (stored && stored.body !== request.body && stored.revision !== request.baseRevision) {
      return answer(409, { error: "conflict", note: stored });
    }
    if (stored?.body !== request.body) saveNote(id, request.body);
    return answer(200, { note: notes.get(id), changeSeq: 1 });
  };
  const putRollCall = (request: UpsertRollCallRequestDto): Response => {
    const stored = state.rollCall;
    if (stored && stored.revision !== request.baseRevision) return answer(409, { error: "conflict", rollCall: stored });
    state.rollCall = { runId: RUN, data: request.data, revision: (stored?.revision ?? 0) + 1, updatedAt: AT };
    return answer(200, { rollCall: state.rollCall, changeSeq: 1 });
  };

  const fetchImpl: typeof fetch = (input, init) => {
    const path = new URL(input instanceof Request ? input.url : input, "http://server").pathname;
    const action = path.split("/").slice(5).join("/") || "run";
    const request = `${init?.method ?? "GET"} ${action}`;
    state.requests.push(request);
    const fault = state.fault(request);
    if (fault === "offline") return Promise.reject(new TypeError("Offline"));
    if (typeof fault === "object") return Promise.resolve(answer(fault.status, { error: fault.error }));
    const body: unknown = JSON.parse(typeof init?.body === "string" ? init.body : "null");
    let response: Response;
    if (action.startsWith("notes/")) response = putNote(action.slice("notes/".length), body as UpsertNoteRequestDto);
    else if (action === "roll-call") response = putRollCall(body as UpsertRollCallRequestDto);
    else {
      if (action === "finish") state.finished = true;
      response = answer(200, {});
    }
    return fault === "lost answer" ? Promise.reject(new TypeError("Connection lost")) : Promise.resolve(response);
  };
  return Object.assign(state, { notes, saveNote, fetchImpl });
}

type Server = ReturnType<typeof meetingServer>;

function clientFor(server: Server, bearerTokenProvider?: BearerTokenProvider): MeetingHudApiClient {
  return new MeetingHudApiClient({ fetchImpl: server.fetchImpl, ownerToken: "owner", bearerTokenProvider });
}

function shownNote(fetched: readonly RunNoteDto[] = [], id = "n1"): string {
  return notesWithUnsent(RUN, fetched, getRunOutbox(RUN)).find((note) => note.id === id)?.body ?? "";
}

function typeNote(body: string, options: { shown?: string; fetched?: RunNoteDto | undefined; id?: string } = {}): void {
  const { fetched, id = "n1" } = options;
  const shown = options.shown ?? shownNote(fetched ? [fetched] : [], id);
  queueNote({ runId: RUN, noteId: id, path: "s/a", kind: "item", shown, body, fetched });
}

function snapshot(server: Server): RunSnapshotDto {
  return {
    run: {
      id: RUN, templateId: "t", templateHash: "h", resolvedTemplateYaml: "", startedAt: AT,
      durationMinutes: 15, changeSeq: 1, createdAt: AT, updatedAt: AT,
    },
    events: [],
    notes: [...server.notes.values()],
    ...(server.rollCall ? { rollCall: server.rollCall } : {}),
    ratings: [],
    serverTime: AT,
  };
}

describe("meeting outbox", () => {
  let server: Server;
  let client: MeetingHudApiClient;

  beforeEach(() => {
    window.localStorage.clear();
    clearInMemoryOutboxState();
    server = meetingServer();
    client = clientFor(server);
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  describe("notes", () => {
    it("keeps another person's saved text however often this device typed offline", async () => {
      server.fault = () => "offline";
      for (const body of ["one", "one two", "one two three"]) {
        typeNote(body);
        await flushPendingOps(client, RUN);
      }
      server.saveNote("n1", "Their note");
      server.fault = () => undefined;

      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 1, remaining: 0, parked: 0 });
      expect(server.notes.get("n1")?.body).toBe("Their note\none two three");
    });

    it("merges a save that arrived while this device was typing, and shows it at once", async () => {
      server.saveNote("n1", "Plan");
      const fetched = server.notes.get("n1");
      typeNote("Plan mine", { fetched });
      server.saveNote("n1", "Plan theirs");
      followSnapshot(RUN, snapshot(server));
      expect(shownNote()).toBe("Plan theirs mine");
      typeNote("Plan theirs mine more");
      await flushPendingOps(client, RUN);
      expect(server.notes.get("n1")?.body).toBe("Plan theirs mine more");
      expect(server.requests).toEqual(["PUT notes/n1"]);
    });

    it("does not repeat text when a save arrived but its answer was lost", async () => {
      server.fault = () => "lost answer";
      typeNote("half a sen");
      await flushPendingOps(client, RUN);
      typeNote("half a sentence");
      server.fault = () => undefined;
      await flushPendingOps(client, RUN);
      expect(server.notes.get("n1")?.body).toBe("half a sentence");
    });

    it("keeps text typed while a save is on its way", async () => {
      let typed = false;
      server.fault = () => {
        if (!typed) typeNote("first second");
        typed = true;
        return undefined;
      };
      typeNote("first");
      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 1, remaining: 1 });
      expect(shownNote()).toBe("first second");
      await flushPendingOps(client, RUN);
      expect(server.notes.get("n1")).toMatchObject({ body: "first second", revision: 2 });
    });

    it("shows confirmed text until the run is fetched again", async () => {
      typeNote("saved");
      await flushPendingOps(client, RUN);
      expect(listPendingOps(RUN)).toEqual([]);
      expect(shownNote([])).toBe("saved");
    });

    it("combines edits from two tabs that each showed older text", () => {
      typeNote("first tab", { shown: "" });
      typeNote("second tab", { shown: "" });
      expect(listPendingOps(RUN)).toHaveLength(1);
      expect(shownNote()).toBe("first tab\nsecond tab");
    });
  });

  it("combines roll calls changed on two devices", async () => {
    const base = { original: ["Alex", "Blair"], present: ["Alex", "Blair"], additional: [] };
    queueRollCall(RUN, base, { ...base, present: ["Blair"] }, undefined);
    server.rollCall = {
      runId: RUN, revision: 1, updatedAt: AT,
      data: { original: ["Alex", "Blair"], present: ["Alex", "Blair", "Gus"], additional: ["Gus"] },
    };
    await flushPendingOps(client, RUN);
    expect(server.rollCall.data.present).toEqual(["Blair", "Gus"]);
    expect(rollCallWithUnsent(RUN, undefined, getRunOutbox(RUN))?.present).toEqual(["Blair", "Gus"]);
  });

  describe("full browser storage", () => {
    it("keeps older stored changes and the one that did not fit", () => {
      typeNote("stored note");
      queueOp(RUN, { type: "events", events: [EVENT] });
      clearInMemoryOutboxState();
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
        throw new DOMException("full", "QuotaExceededError");
      });
      typeNote("longer stored note");
      expect(getOutboxStorageWarning()).toMatch(/storage is full or blocked/i);
      expect(listPendingOps(RUN).map(({ op }) => op.type)).toEqual(["note", "events"]);
      expect(shownNote()).toBe("longer stored note");
    });

    it("stores what did not fit once there is room again, and only then drops the warning", async () => {
      queueOp(RUN, { type: "events", events: [EVENT] });
      const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
        throw new DOMException("full", "QuotaExceededError");
      });
      typeNote("in memory");
      server.fault = (request) => (request.startsWith("PUT") ? "offline" : undefined);
      full.mockRestore();
      await flushPendingOps(client, RUN);
      expect(getOutboxStorageWarning()).toBeNull();
      clearInMemoryOutboxState();
      expect(shownNote()).toBe("in memory");
    });
  });

  describe("refusals and outages", () => {
    it.each([
      ["no connection", "offline" as const],
      ["a sign-in outage", { status: 401, error: "unauthorized" }],
      ["a rate limit", { status: 429, error: "rate_limited" }],
      ["a server fault", { status: 503, error: "unavailable" }],
    ])("keeps everything queued, in order, during %s", async (_name, fault) => {
      queueOp(RUN, { type: "events", events: [EVENT] });
      typeNote("waits");
      server.fault = () => fault;
      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 0, remaining: 2, parked: 0 });
      server.fault = () => undefined;
      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 2, remaining: 0 });
      expect(server.requests.slice(-2)).toEqual(["POST events", "PUT notes/n1"]);
    });

    it("renews an expired sign-in without losing the change", async () => {
      let token = "expired";
      const signedIn = clientFor(server, (options) => {
        if (options?.forceRefresh) token = "renewed";
        return Promise.resolve(token);
      });
      server.fault = () => (token === "expired" ? { status: 401, error: "unauthorized" } : undefined);
      typeNote("saved after renewal");
      expect(await flushPendingOps(signedIn, RUN)).toMatchObject({ flushed: 1, remaining: 0 });
    });

    it.each([
      ["conflict", 409],
      ["run_finished", 409],
      ["forbidden", 403],
    ])("parks refused events (%s) and still sends what follows", async (error, status) => {
      queueOp(RUN, { type: "events", events: [EVENT] });
      typeNote("keeps flowing");
      server.fault = (request) => (request === "POST events" ? { status, error } : undefined);
      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 1, remaining: 0, parked: 1 });
      const [parked] = listParkedOps(RUN);
      expect(parked?.refusal).toMatchObject({ status, code: error });

      retryParkedOp(parked?.opId ?? "");
      expect(listParkedOps(RUN)).toEqual([]);
      server.fault = () => undefined;
      expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 1, remaining: 0 });
    });

    it("shows a refused note until it is dismissed", async () => {
      server.fault = () => ({ status: 400, error: "invalid" });
      typeNote("too odd");
      await flushPendingOps(client, RUN);
      expect(shownNote()).toBe("too odd");
      dismissParkedOp(listParkedOps(RUN)[0]?.opId ?? "");
      expect(shownNote()).toBe("");
    });
  });

  it("sends each change once when two tabs send at the same time", async () => {
    queueOp(RUN, { type: "events", events: [EVENT] });
    queueOp(RUN, { type: "finish", payload: { summary: {} as never } });
    server.fault = (request) =>
      request === "POST events" && server.finished ? { status: 409, error: "run_finished" } : undefined;
    await Promise.all([flushPendingOps(client, RUN), flushPendingOps(clientFor(server), RUN)]);
    expect(server.requests).toEqual(["POST events", "POST finish"]);
    expect(listParkedOps(RUN)).toEqual([]);
  });

  it("deletes a run without sending its other changes, also when it is already gone", async () => {
    typeNote("moot");
    queueOp(RUN, { type: "cancel" });
    server.fault = () => ({ status: 404, error: "not_found" });
    expect(await flushPendingOps(client, RUN)).toMatchObject({ cancelled: true, remaining: 0, parked: 0 });
    expect(server.requests).toEqual(["DELETE run"]);
  });

  it("forgets only the given run", () => {
    typeNote("gone");
    queueOp("r2", { type: "events", events: [EVENT] });
    forgetRun(RUN);
    expect(listPendingOps().map((entry) => entry.runId)).toEqual(["r2"]);
  });

  it("takes over changes queued by the earlier storage format", async () => {
    const note = (opId: string, noteId: string, body: string) => ({
      opId, runId: RUN, createdAt: AT, op: { type: "note", noteId, payload: { path: "s/a", kind: "item", body, revision: 3 } },
    });
    window.localStorage.setItem("done-when:meeting-pending-ops", JSON.stringify([note("a", "n1", "queued")]));
    window.localStorage.setItem("done-when:meeting-parked-ops", JSON.stringify([{ op: note("b", "n2", "parked"), status: 401 }]));
    clearInMemoryOutboxState();
    expect(await flushPendingOps(client, RUN)).toMatchObject({ flushed: 2, remaining: 0 });
    expect(server.notes.get("n1")?.body).toBe("queued");
    expect(server.notes.get("n2")?.body).toBe("parked");
    expect(window.localStorage.getItem("done-when:meeting-pending-ops")).toBeNull();
  });
});
