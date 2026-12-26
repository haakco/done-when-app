import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { createFakeRealtimeChannel } from "@haakco/custd-sdk/testing";
import {
  MeetingApiError,
  MeetingHudApiClient,
  claimStoredOwnerTokenIfSignedIn,
  clearInMemoryOutboxState,
  enqueueOrReplaceNoteOp,
  enqueuePendingOp,
  flushPendingOps,
  listParkedOps,
  listPendingOps,
  meetingQueryKeys,
  noteIdForPath,
  parkPendingOp,
  saveStoredOwnerToken,
  type PendingOp,
  type RunNoteDto,
  type RunRatingDto,
  type RunSnapshotDto,
} from "../../data/meeting-hud-api";
import { MeetingHudPage } from "../../pages/MeetingHudPage";
import { MeetingLibraryPage } from "../../pages/MeetingLibraryPage";
import { MeetingShareHudPage } from "../../pages/MeetingShareHudPage";
import { MeetingTypePage } from "../../pages/MeetingTypePage";
import { MeetingOutboxSync } from "./MeetingOutboxSync";

const NOW = "2026-12-26T09:00:00.000Z";
const RUN_ID = "run-1";
const YAML = `title: Weekly
durationMinutes: 30
participants: [Alex, Blair]
sections:
  - title: Plan
    slug: plan
    weight: 1
    todos:
      - title: First
        slug: first
      - title: Second
        slug: second
      - kind: rating
        title: Mood
        slug: mood
`;

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

/** The meeting API's rules that matter here: a note is taken only at the stored revision plus one. */
class FakeMeetingServer {
  notes = new Map<string, RunNoteDto>();
  ratings: RunRatingDto[] = [];
  activePath = "plan/first";
  changeSeq = 1;
  online = true;
  completedAt: string | undefined;
  linkGone = false;
  authorizations: (string | null)[] = [];
  /** Answers a request before the normal rules do. */
  intercept: ((method: string, path: string, body: unknown) => Response | Promise<Response> | undefined) | undefined;

  readonly fetch: typeof fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const method = init?.method ?? "GET";
    const body: unknown = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
    if (!this.online) throw new TypeError("Offline");
    this.authorizations.push(new Headers(init?.headers).get("Authorization"));
    const early = await this.intercept?.(method, url, body);
    if (early) return early;
    if (url.endsWith("/realtime-grant")) return json({ error: "off", message: "off" }, 503);
    const noteId = /\/notes\/([^/]+)$/.exec(url)?.[1];
    if (method === "PUT" && noteId) return this.putNote(noteId, body as RunNoteDto);
    if (method === "PUT" && url.endsWith("/ratings")) {
      for (const rating of (body as RunSnapshotDto).ratings) {
        this.ratings = this.ratings.filter((entry) => entry.participant !== rating.participant);
        this.ratings.push({ ...rating, runId: RUN_ID, updatedAt: NOW });
      }
      this.changeSeq += 1;
      return json({ ratings: this.ratings, changeSeq: this.changeSeq, serverTime: NOW });
    }
    if (method === "POST" && url.endsWith("/finish")) {
      this.completedAt = NOW;
      return json({ run: this.snapshot().run, didComplete: true, serverTime: NOW });
    }
    if (method === "POST" && url.endsWith("/events")) {
      return json({ events: [], changeSeq: this.changeSeq, serverTime: NOW });
    }
    if (method === "DELETE") return new Response(null, { status: 204 });
    if (this.linkGone) return json({ error: "not_found", message: "Not found" }, 404);
    return json(this.snapshot());
  };

  putNote(id: string, write: Pick<RunNoteDto, "path" | "kind" | "body" | "revision">): Response {
    const { body, revision } = write;
    const current = this.notes.get(id);
    const stored = current ?? { ...write, id, runId: RUN_ID, body: "", revision: 0, createdAt: NOW, updatedAt: NOW };
    if (current?.body !== body) {
      if (revision !== stored.revision + 1) {
        return json({ error: "conflict", message: "Stale revision", note: stored }, 409);
      }
      this.notes.set(id, { ...stored, body, revision });
      this.changeSeq += 1;
    }
    return json({ note: this.notes.get(id), changeSeq: this.changeSeq, serverTime: NOW });
  }

  snapshot(): RunSnapshotDto {
    return {
      run: {
        id: RUN_ID,
        templateId: "t1",
        templateHash: "h1",
        resolvedTemplateYaml: YAML,
        startedAt: NOW,
        durationMinutes: 30,
        activePath: this.activePath,
        ...(this.completedAt ? { completedAt: this.completedAt } : {}),
        changeSeq: this.changeSeq,
        createdAt: NOW,
        updatedAt: NOW,
      },
      events: [],
      notes: [...this.notes.values()],
      ratings: this.ratings,
      serverTime: NOW,
    };
  }
}

const FIRST_NOTE = noteIdForPath("plan/first");
const DIVIDER = "\n\n--- Unsynced local edit ---\n";

function noteOp(opId: string, body: string, revision = 1, owner?: string): PendingOp {
  return {
    opId,
    runId: RUN_ID,
    createdAt: NOW,
    owner,
    op: { type: "note", noteId: FIRST_NOTE, payload: { path: "plan/first", kind: "item", body, revision } },
  };
}

function renderPage(path: string, element: React.ReactElement, route: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path={route} element={element} />
          <Route path="/meet" element={<p>Meetings list</p>} />
          <Route path="/meet/summary/:runId" element={<p>Summary</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return queryClient;
}

async function openHud(server: FakeMeetingServer) {
  const { watchChannel } = createFakeRealtimeChannel({ initialMode: "live" });
  const client = new MeetingHudApiClient({ ownerToken: "o", fetchImpl: server.fetch });
  const queryClient = renderPage(
    `/meet/run/${RUN_ID}`,
    <MeetingHudPage client={client} watchChannel={watchChannel} desktopBridge={null} />,
    "/meet/run/:runId",
  );
  const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: /^Notes/ });
  const sync = () => act(() => queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(RUN_ID) }));
  return { box, sync };
}

const isCurrent = (path: string) =>
  document.querySelector(`[data-leaf-path="${path}"]`)?.getAttribute("aria-current") === "true";

function goOnline(server: FakeMeetingServer) {
  server.online = true;
  act(() => {
    window.dispatchEvent(new Event("online"));
  });
}

async function typeAndPause(box: HTMLTextAreaElement, text: string) {
  fireEvent.change(box, { target: { value: text } });
  await waitFor(() => {
    const queued = listPendingOps(RUN_ID).find((entry) => entry.op.type === "note")?.op;
    expect(queued?.type === "note" ? queued.payload.body : null).toContain(text);
  });
}

beforeEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  clearInMemoryOutboxState();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  clearInMemoryOutboxState();
});

describe("notes edited in two places", () => {
  it("keeps another device's note when this one paused several times while offline", async () => {
    const server = new FakeMeetingServer();
    const { box } = await openHud(server);
    server.online = false;
    await typeAndPause(box, "mine");
    await typeAndPause(box, "mine, longer");
    await typeAndPause(box, "mine, longer still");
    server.putNote(FIRST_NOTE, { path: "plan/first", kind: "item", body: "DEVICE A TEXT", revision: 1 });
    goOnline(server);
    await waitFor(() => {
      expect(server.notes.get(FIRST_NOTE)?.body).toBe(`DEVICE A TEXT${DIVIDER}mine, longer still`);
    });
    await waitFor(() => {
      expect(box.value).toBe(`DEVICE A TEXT${DIVIDER}mine, longer still`);
    });
  });

  it("keeps text two offline tabs typed into the same note", () => {
    enqueueOrReplaceNoteOp(noteOp("tab-1", "from tab one"), "");
    enqueueOrReplaceNoteOp(noteOp("tab-2", "from tab two"), "");
    enqueueOrReplaceNoteOp(noteOp("tab-1b", "from tab one, more"), "from tab one");
    const [queued, ...others] = listPendingOps(RUN_ID);
    expect(others).toEqual([]);
    expect(queued?.op.type === "note" ? queued.op.payload : null).toMatchObject({
      body: `from tab one, more${DIVIDER}from tab two`,
      revision: 1,
    });
  });

  it("does not repeat text when a save landed but its answer was lost", async () => {
    const server = new FakeMeetingServer();
    server.intercept = (method, _path, body) => {
      if (method !== "PUT") return undefined;
      server.intercept = undefined;
      server.putNote(FIRST_NOTE, body as RunNoteDto);
      throw new TypeError("Connection lost");
    };
    const client = new MeetingHudApiClient({ fetchImpl: server.fetch });
    enqueueOrReplaceNoteOp(noteOp("a", "first draft of it"));
    await flushPendingOps(client, RUN_ID);
    enqueueOrReplaceNoteOp(noteOp("b", "rewritten"), "first draft of it");
    await flushPendingOps(client, RUN_ID);
    expect(server.notes.get(FIRST_NOTE)?.body).toBe("rewritten");
  });

  it("adds text typed during a conflicting save once", async () => {
    const server = new FakeMeetingServer();
    const { box } = await openHud(server);
    server.putNote(FIRST_NOTE, { path: "plan/first", kind: "item", body: "OTHER", revision: 1 });
    let release: (() => void) | undefined;
    server.intercept = (method) =>
      method === "PUT"
        ? new Promise((resolve) => {
            release = () => {
              server.intercept = undefined;
              resolve(undefined as unknown as Response);
            };
          })
        : undefined;
    fireEvent.change(box, { target: { value: "first" } });
    await waitFor(() => {
      expect(release).toBeDefined();
    });
    fireEvent.change(box, { target: { value: "first and more" } });
    act(() => release?.());
    await waitFor(() => {
      expect(server.notes.get(FIRST_NOTE)?.body).toBe(`OTHER${DIVIDER}first and more`);
    });
    await waitFor(() => {
      expect(box.value).toBe(`OTHER${DIVIDER}first and more`);
    });
  });
});

describe("the note box", () => {
  it("stays on its item while someone types and another device moves on", async () => {
    const server = new FakeMeetingServer();
    const { box, sync } = await openHud(server);
    act(() => {
      box.focus();
    });
    fireEvent.change(box, { target: { value: "abc" } });
    server.activePath = "plan/second";
    server.changeSeq += 1;
    await sync();
    await waitFor(() => {
      expect(isCurrent("plan/second")).toBe(true);
    });
    expect(screen.getByRole("textbox", { name: "Notes · First" })).toBe(box);
    fireEvent.change(box, { target: { value: "abcdef" } });
    await waitFor(() => {
      expect(server.notes.get(FIRST_NOTE)?.body).toBe("abcdef");
    });
    act(() => {
      box.blur();
    });
    expect(screen.getByRole("textbox", { name: "Notes · Second" })).toBe(box);
    expect(box.value).toBe("");
  });
});

describe("sending changes", () => {
  it("keeps a change queued, and sends nothing unsigned, while sign-in cannot be renewed", async () => {
    const server = new FakeMeetingServer();
    let signInWorks = false;
    const client = new MeetingHudApiClient({
      bearerTokenProvider: () => (signInWorks ? Promise.resolve("t") : Promise.reject(new Error("503"))),
      fetchImpl: server.fetch,
    });
    enqueuePendingOp(noteOp("a", "keep me"));
    expect(await flushPendingOps(client, RUN_ID)).toEqual({ flushed: 0, remaining: 1, parked: 0 });
    expect(server.authorizations).toEqual([]);
    signInWorks = true;
    expect(await flushPendingOps(client, RUN_ID)).toEqual({ flushed: 1, remaining: 0, parked: 0 });
  });

  it("gives up on a request that never answers and keeps the change", async () => {
    vi.spyOn(AbortSignal, "timeout").mockImplementation(() => {
      const abort = new AbortController();
      setTimeout(() => {
        abort.abort(new DOMException("Timed out", "TimeoutError"));
      }, 10);
      return abort.signal;
    });
    const client = new MeetingHudApiClient({
      fetchImpl: (_input, init) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () => {
            reject(init.signal?.reason as Error);
          });
        }),
    });
    enqueuePendingOp(noteOp("a", "keep me"));
    expect(await flushPendingOps(client, RUN_ID)).toEqual({ flushed: 0, remaining: 1, parked: 0 });
  });

  it("holds changes made before signing in until their meeting has joined the account", async () => {
    const server = new FakeMeetingServer();
    saveStoredOwnerToken("anon");
    let claimWorks = false;
    server.intercept = (_method, path) =>
      path.endsWith("/claim")
        ? claimWorks
          ? json({ result: {}, serverTime: NOW })
          : json({ error: "down", message: "down" }, 503)
        : undefined;
    const client = new MeetingHudApiClient({ bearerToken: "t", accountKey: "me", fetchImpl: server.fetch });
    enqueuePendingOp(noteOp("a", "keep me", 1, "link"));
    await expect(claimStoredOwnerTokenIfSignedIn(client)).rejects.toThrow();
    expect((await flushPendingOps(client, RUN_ID)).flushed).toBe(0);
    expect(listParkedOps()).toEqual([]);
    claimWorks = true;
    await claimStoredOwnerTokenIfSignedIn(client);
    expect((await flushPendingOps(client, RUN_ID)).flushed).toBe(1);
  });

  it("offers to copy or dismiss changes that can never be sent", async () => {
    const server = new FakeMeetingServer();
    parkPendingOp(noteOp("a", "words of a deleted meeting"), new MeetingApiError(404, "not_found", "Not found"));
    enqueuePendingOp({ ...noteOp("b", "someone else's words", 1, "other-account"), runId: "run-2" });
    const client = new MeetingHudApiClient({ bearerToken: "t", accountKey: "me", fetchImpl: server.fetch });
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <MeetingOutboxSync client={client} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getByRole("alert").textContent).toContain("1 failed, 1 from another account");
    expect(screen.queryByRole("link", { name: "Open meeting" })).toBeNull();
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { clipboard: { writeText }, onLine: true });
    fireEvent.click(screen.getByRole("button", { name: "Copy text" }));
    vi.unstubAllGlobals();
    expect(writeText).toHaveBeenCalledWith("words of a deleted meeting\n\nsomeone else's words");
    await screen.findByText("Copied.");
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(screen.queryByRole("alert")).toBeNull();
    expect([...listPendingOps(), ...listParkedOps()]).toEqual([]);
  });
});

describe("finishing and deleting", () => {
  it("names unsaved notes and offers to save them first", async () => {
    const server = new FakeMeetingServer();
    server.intercept = (method, path) =>
      method === "PUT" && path.includes("/notes/") ? json({ error: "forbidden", message: "No" }, 403) : undefined;
    const { box } = await openHud(server);
    fireEvent.change(box, { target: { value: "important" } });
    await screen.findByText(/^Not saved: No/);
    server.intercept = undefined;
    fireEvent.click(screen.getByRole("button", { name: /Done — export/ }));
    const dialog = screen.getByRole("alertdialog", { name: "Confirm finish meeting" });
    expect(dialog.textContent).toContain("Not saved: note on First");
    const retry = within(dialog).getByRole("button", { name: "Retry saving" });
    expect(document.activeElement).toBe(retry);
    fireEvent.click(retry);
    await waitFor(() => {
      expect(server.notes.get(FIRST_NOTE)?.body).toBe("important");
    });
    expect(dialog.textContent).not.toContain("Not saved");
  });

  it("saves a typed spin-off on finish", async () => {
    const server = new FakeMeetingServer();
    await openHud(server);
    fireEvent.change(screen.getByLabelText("Capture spin-off"), { target: { value: "Call Sam" } });
    fireEvent.click(screen.getByRole("button", { name: /Done — export/ }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm finish" }));
    await screen.findByText("Summary");
    expect([...server.notes.values()]).toMatchObject([{ kind: "spin-off", body: "Call Sam", path: "plan/first" }]);
  });

  it("returns focus and the active item after Keep going", async () => {
    const { box } = await openHud(new FakeMeetingServer());
    const done = () => screen.getByRole("button", { name: /Done — export/ });
    fireEvent.click(done());
    expect(screen.getByRole("alertdialog").contains(document.activeElement)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Keep going" }));
    expect(document.activeElement).toBe(done());
    expect(box.disabled).toBe(false);

    // Reached with the keyboard, the Done row gives the item back too.
    for (let step = 0; step < 4; step += 1) fireEvent.keyDown(window, { key: "j" });
    expect(box.disabled).toBe(true);
    fireEvent.keyDown(window, { key: "Enter" });
    fireEvent.keyDown(window, { key: "Escape" });
    expect(box.disabled).toBe(false);
  });

  it("locks editing while a delete waits, and leaves once it is done", async () => {
    const server = new FakeMeetingServer();
    server.intercept = (method) => (method === "DELETE" ? json({ error: "down", message: "down" }, 503) : undefined);
    const { box } = await openHud(server);
    fireEvent.click(screen.getByRole("button", { name: "Delete run" }));
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await screen.findByText("Delete waiting to send");
    expect(box.disabled).toBe(true);
    server.intercept = undefined;
    goOnline(server);
    await screen.findByText("Meetings list");
    expect(listPendingOps()).toEqual([]);
  });
});

describe("ratings", () => {
  it("saves when the box is left, and then shows other devices' scores", async () => {
    const server = new FakeMeetingServer();
    const { sync } = await openHud(server);
    const alex = screen.getByLabelText<HTMLInputElement>("Alex");
    fireEvent.change(alex, { target: { value: "1" } });
    fireEvent.change(alex, { target: { value: "11" } });
    fireEvent.blur(alex);
    expect(screen.getByText("Enter a whole number from 1 to 10.")).toBeTruthy();
    expect(server.ratings).toEqual([]);
    fireEvent.change(alex, { target: { value: "5" } });
    fireEvent.blur(alex);
    await waitFor(() => {
      expect(server.ratings).toMatchObject([{ participant: "Alex", score: 5 }]);
    });
    server.ratings = [{ runId: RUN_ID, path: "plan/mood", participant: "Alex", score: 9, updatedAt: NOW }];
    server.changeSeq += 1;
    await sync();
    await waitFor(() => {
      expect(alex.value).toBe("9");
    });
  });
});

describe("share view", () => {
  it("follows the presenter, and says when its link stops working", async () => {
    const server = new FakeMeetingServer();
    const channel = createFakeRealtimeChannel({ initialMode: "live" });
    const client = new MeetingHudApiClient({
      fetchImpl: (input, init) => {
        const url = typeof input === "string" ? input : "";
        return url.endsWith("/realtime-grant")
          ? Promise.resolve(json({ channel: `run.${RUN_ID}`, token: "g", expiresAt: "2099-01-01T00:00:00Z", serverTime: NOW }))
          : server.fetch(input, init);
      },
    });
    renderPage("/meet/share/tok", <MeetingShareHudPage client={client} watchChannel={channel.watchChannel} />, "/meet/share/:token");
    await screen.findByRole("heading", { name: "Weekly" });
    expect(isCurrent("plan/first")).toBe(true);
    server.activePath = "plan/second";
    await act(() => channel.emitChange(`run.${RUN_ID}`, 2));
    await waitFor(() => {
      expect(isCurrent("plan/second")).toBe(true);
    });
    server.linkGone = true;
    await act(() => channel.emitChange(`run.${RUN_ID}`, 3).catch(() => undefined));
    await screen.findByRole("heading", { name: "This link no longer works" });
  });
});

describe("meetings list and types", () => {
  it("does not offer a finished meeting as the current run", async () => {
    const summary = { id: RUN_ID, templateId: "t1", templateHash: "h", startedAt: NOW, durationMinutes: 30, changeSeq: 1, completedAt: NOW };
    const client = new MeetingHudApiClient({
      ownerToken: "o",
      fetchImpl: () => Promise.resolve(json({ current: summary, unfinished: [], completed: [summary], types: [], serverTime: NOW })),
    });
    renderPage("/list", <MeetingLibraryPage client={client} desktopBridge={null} />, "/list");
    await screen.findByRole("heading", { name: "Completed runs" });
    expect(screen.queryByRole("heading", { name: "Current run" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Open HUD" })).toBeNull();
  });

  it("keeps unsaved agenda edits when leaving the page and coming back", async () => {
    const type = { id: "t1", title: "Weekly", yamlContent: YAML, contentHash: "h", version: 1, createdAt: NOW, updatedAt: NOW };
    const client = new MeetingHudApiClient({
      ownerToken: "o",
      fetchImpl: () => Promise.resolve(json({ type, serverTime: NOW })),
    });
    const open = () => {
      renderPage("/meet/types/t1", <MeetingTypePage client={client} />, "/meet/types/:typeId");
      return screen.findByLabelText<HTMLTextAreaElement>("YAML definition");
    };
    fireEvent.change(await open(), { target: { value: YAML.replace("Second", "Edited") } });
    cleanup();
    expect((await open()).value).toContain("Edited");
    fireEvent.change(screen.getByLabelText("YAML definition"), { target: { value: YAML } });
    cleanup();
    expect((await open()).value).toBe(YAML);
  });
});
