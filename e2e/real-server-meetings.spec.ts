import { randomUUID } from "node:crypto";
import { expect, test, type Browser, type BrowserContext, type Page } from "@playwright/test";
import type { NoteResponseDto, RunSnapshotDto } from "../src/data/meeting-hud-api";
import { parseMeetingYaml } from "../src/lib/meeting-hud-core";
import { FakeCustd } from "./fake-custd";
import {
  attachRealServerDiagnostics,
  REAL_SERVER_ISSUER_URL,
  REAL_SERVER_URL,
  resolveRealServerTarget,
  routeSignIn,
  type RealServerTarget,
} from "./real-server-harness";

const YAML = `title: Sync
durationMinutes: 15
sections:
  - slug: alpha
    title: Alpha
    weight: 1
    todos:
      - slug: one
        title: One
      - slug: two
        title: Two
  - slug: beta
    title: Beta
    weight: 1
    todos:
      - slug: three
        title: Three
`;
const ONE = "alpha/one";
const PUT_NOTE = /\/meeting-runs\/[^/]+\/notes\//;

interface Meeting {
  readonly ownerToken: string;
  readonly runId: string;
  readonly typeId: string;
}

let target: RealServerTarget;

/** Calls the server as this owner, past the browser. */
async function api<T>(ownerToken: string, method: string, path: string, body?: object): Promise<T> {
  const response = await fetch(`${target.apiUrl}/api/v1${path}`, {
    method,
    headers: { "X-DoneWhen-Owner-Token": ownerToken, "Content-Type": "application/json" },
    ...(body ? { body: JSON.stringify(body) } : {}),
  });
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${await response.text()}`);
  return (await response.json()) as T;
}

async function startMeeting(): Promise<Meeting> {
  const { ownerToken } = await api<{ ownerToken: string }>("", "POST", "/owner-links");
  const parsed = parseMeetingYaml(YAML);
  if (!parsed.ok) throw new Error("invalid test meeting");
  const typeId = randomUUID();
  const runId = randomUUID();
  const startedAt = new Date().toISOString();
  await api(ownerToken, "PUT", `/meeting-types/${typeId}`, { title: "Sync", yamlContent: YAML });
  await api(ownerToken, "POST", "/meeting-runs", {
    id: runId, templateId: typeId, templateHash: parsed.contentHash, resolvedTemplateYaml: YAML,
    startedAt, durationMinutes: 15, initialEventId: randomUUID(), initialPath: ONE, initialTimestamp: startedAt,
  });
  return { ownerToken, runId, typeId };
}

const run = ({ ownerToken, runId }: Meeting) => api<RunSnapshotDto>(ownerToken, "GET", `/meeting-runs/${runId}`);

async function savedNote(meeting: Meeting): Promise<string> {
  return (await run(meeting)).notes.find((note) => note.kind === "item" && note.path === ONE)?.body ?? "";
}

/** A browser that owns the meeting, with sign-in available but not used. */
async function device(browser: Browser, meeting: Meeting): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext({ reducedMotion: "reduce" });
  await routeSignIn(context, new FakeCustd({ origin: target.appUrl }), target.appUrl);
  const page = await context.newPage();
  await page.goto(`${target.appUrl}/robots.txt`);
  await page.evaluate((token) => { localStorage.setItem("done-when:owner-token", token); }, meeting.ownerToken);
  await openRun(page, meeting);
  return { context, page };
}

async function openRun(page: Page, { runId }: Meeting): Promise<void> {
  await page.goto(`${target.appUrl}/meet/run/${runId}`);
  await expect(noteBox(page)).toBeVisible();
}

const noteBox = (page: Page) => page.locator("textarea.hud-notes-textarea");
const notSaved = (page: Page) => page.getByText(/Not saved|\d failed/);
const doneButton = (page: Page) => page.getByRole("button", { name: /Done — export meeting summary/ });
const finishDialog = (page: Page) => page.getByRole("alertdialog", { name: "Confirm finish meeting" });
const dayFromNow = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString().slice(0, 10);
const words = (text: string): string[] => text.trim().split(/\s+/).sort();

/** Types in bursts, pausing long enough for each one to be saved, without moving the caret. */
async function typeInBursts(page: Page, bursts: readonly string[]): Promise<void> {
  await noteBox(page).focus();
  for (const burst of bursts) {
    await page.keyboard.insertText(burst);
    await page.waitForTimeout(550);
  }
}

async function addSpinOff(page: Page, text: string): Promise<void> {
  await page.getByLabel("Capture spin-off").fill(text);
  await page.getByLabel("Capture spin-off").press("Enter");
}

async function signIn(page: Page): Promise<void> {
  await page.goto(`${target.appUrl}/mine`);
  await page.getByRole("banner").getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: /^Account/ })).toBeVisible();
}

test.describe("meetings on the real server", () => {
  test.skip(!REAL_SERVER_URL, "Set DONE_WHEN_REAL_SERVER_URL to run against done-when-server + Postgres.");
  test.use({ actionTimeout: 10_000 });
  // Two devices, and saves that wait for a retry.
  test.describe.configure({ timeout: 60_000 });

  test.beforeAll(async () => {
    target = await resolveRealServerTarget(REAL_SERVER_URL);
  });
  test.afterEach(async ({ browser }) => {
    await Promise.all(browser.contexts().map((context) => context.close()));
  });
  test.afterAll(async () => {
    await target.close();
  });

  test("text typed offline in several bursts never replaces what someone else saved", async ({ browser }) => {
    const meeting = await startMeeting();
    const mine = await device(browser, meeting);
    const theirs = await device(browser, meeting);
    await mine.context.setOffline(true);
    await typeInBursts(mine.page, ["mine first ", "mine second ", "mine third"]);
    await noteBox(theirs.page).fill("Their decision");
    await expect.poll(() => savedNote(meeting)).toBe("Their decision");
    await mine.context.setOffline(false);
    const both = "Their decision\nmine first mine second mine third";
    await expect.poll(() => savedNote(meeting)).toBe(both);
    await expect(noteBox(mine.page)).toHaveValue(both);
    await expect(noteBox(theirs.page)).toHaveValue(both);
  });

  test("two people typing in one note keep every word exactly once", async ({ browser }) => {
    const meeting = await startMeeting();
    const pages = [(await device(browser, meeting)).page, (await device(browser, meeting)).page];
    for (const page of pages) {
      await page.route(PUT_NOTE, async (route) => {
        await new Promise((done) => setTimeout(done, 150));
        await route.continue();
      });
    }
    const bursts = ["a", "b"].map((who) => ["one", "two", "three", "four"].map((word) => ` ${who}-${word} ${who}-${word}-end`));
    await Promise.all(pages.map((page, index) => typeInBursts(page, bursts[index] ?? [])));
    const everyWord = words(bursts.flat().join(" "));
    await expect.poll(async () => words(await savedNote(meeting))).toEqual(everyWord);
    for (const page of pages) await expect.poll(async () => words(await noteBox(page).inputValue())).toEqual(everyWord);
  });

  test("a save whose answer is lost is not repeated", async ({ browser }) => {
    const meeting = await startMeeting();
    const { page } = await device(browser, meeting);
    let lose = true;
    await page.route(PUT_NOTE, async (route) => {
      const response = await route.fetch();
      if (lose) await route.abort("connectionreset");
      else await route.fulfill({ response });
    });
    await typeInBursts(page, ["half a sen"]);
    lose = false;
    await typeInBursts(page, ["tence"]);
    await expect.poll(() => savedNote(meeting)).toBe("half a sentence");
    await expect(noteBox(page)).toHaveValue("half a sentence");
  });

  test("full browser storage loses no queued change", async ({ browser }) => {
    const meeting = await startMeeting();
    const { page } = await device(browser, meeting);
    let down = true;
    await page.route("**/api/v1/meeting-runs/**", (route) =>
      down && route.request().method() !== "GET" ? route.fulfill({ status: 503, json: {} }) : route.fallback(),
    );
    await noteBox(page).fill("short");
    await addSpinOff(page, "Spin-off before it was full");
    await page.reload();
    await expect(noteBox(page)).toHaveValue("short");
    await page.evaluate(() => {
      for (let text = "x".repeat(1 << 20), index = 0; text !== ""; index += 1) {
        try {
          localStorage.setItem(`fill-${index}`, text);
        } catch {
          text = text.slice(0, Math.floor(text.length / 2));
        }
      }
    });
    const long = "a much longer sentence than the one that was stored before";
    await noteBox(page).fill(long);
    await expect(page.getByText(/Browser storage is full/)).toBeVisible();
    await expect(page.getByText("Spin-off before it was full")).toBeVisible();
    down = false;
    await expect.poll(async () => (await run(meeting)).notes.map((note) => note.body).sort(), { timeout: 30_000 })
      .toEqual([long, "Spin-off before it was full"].sort());
    await expect(page.getByText(/Browser storage is full/)).toHaveCount(0);
  });

  test("a sign-in outage keeps saves queued, and Finish waits for them", async ({ browser }) => {
    const meeting = await startMeeting();
    const { page } = await device(browser, meeting);
    let refused = true;
    await page.route("**/api/v1/meeting-runs/**", (route) =>
      refused && route.request().method() !== "GET"
        ? route.fulfill({ status: 401, json: { error: "unauthorized", message: "no" } })
        : route.fallback(),
    );
    await noteBox(page).fill("written during the outage");
    await page.waitForTimeout(1500);
    await expect(notSaved(page)).toHaveCount(0);
    await doneButton(page).click();
    await expect(finishDialog(page)).toContainText("not saved yet");
    await page.getByRole("button", { name: "Finish when saved" }).click();
    await expect(page.getByText("Finish waiting to send").first()).toBeVisible();
    refused = false;
    await expect(page).toHaveURL(/\/meet\/summary\//, { timeout: 30_000 });
    expect(await savedNote(meeting)).toBe("written during the outage");
    expect((await run(meeting)).run.completedAt).toBeTruthy();
  });

  test("another device moving the meeting does not move the note being written", async ({ browser }) => {
    const meeting = await startMeeting();
    const { page } = await device(browser, meeting);
    await noteBox(page).focus();
    await page.keyboard.type("A sentence that ");
    await api(meeting.ownerToken, "POST", `/meeting-runs/${meeting.runId}/events`, {
      events: [{ id: randomUUID(), path: "beta/three", eventType: "activated", timestamp: new Date().toISOString() }],
    });
    await expect(page.getByText("Meeting moved to Three")).toBeVisible();
    await page.keyboard.type("stays whole");
    await expect.poll(() => savedNote(meeting)).toBe("A sentence that stays whole");
    expect((await run(meeting)).notes).toHaveLength(1);
    await page.getByRole("button", { name: "Go there" }).click();
    await expect(page.getByLabel("Notes · Three")).toHaveValue("");
    await expect(page.getByText("Meeting moved to Three")).toHaveCount(0);
  });

  test("notes written offline are saved after another device finished the meeting", async ({ browser }) => {
    const meeting = await startMeeting();
    const { context, page } = await device(browser, meeting);
    await context.setOffline(true);
    await noteBox(page).fill("late but kept");
    await api(meeting.ownerToken, "POST", `/meeting-runs/${meeting.runId}/finish`, {
      completedAt: new Date().toISOString(),
      summary: { actualDurationSeconds: 1, sectionElapsedSeconds: {}, leafElapsedSeconds: {} },
    });
    await context.setOffline(false);
    await expect.poll(() => savedNote(meeting)).toBe("late but kept");
    await expect(notSaved(page)).toHaveCount(0);
  });

  test("two tabs share one queue: both texts survive and finishing reports no failure", async ({ browser }) => {
    const meeting = await startMeeting();
    const { context, page } = await device(browser, meeting);
    const second = await context.newPage();
    await openRun(second, meeting);
    await context.setOffline(true);
    await noteBox(page).fill("from tab one");
    await expect(noteBox(second)).toHaveValue("from tab one");
    await noteBox(second).press("Control+End");
    await second.keyboard.type(" and tab two");
    await expect(noteBox(page)).toHaveValue("from tab one and tab two");
    await page.getByRole("button", { name: "Mark One complete" }).click();
    await doneButton(page).click();
    await page.getByRole("button", { name: "Finish when saved" }).click();
    await context.setOffline(false);
    await expect.poll(async () => Boolean((await run(meeting)).run.completedAt)).toBe(true);
    expect(await savedNote(meeting)).toBe("from tab one and tab two");
    await expect(page).toHaveURL(/\/meet\/summary\//);
    for (const tab of [page, second]) await expect(notSaved(tab)).toHaveCount(0);
  });

  test("confirmations take focus, close on Escape, and never act on a repeated key", async ({ browser }) => {
    const meeting = await startMeeting();
    const { page } = await device(browser, meeting);
    for (let step = 0; step < 3; step += 1) await page.keyboard.press("j");
    await page.keyboard.press("Space");
    await expect(finishDialog(page)).toBeFocused();
    await page.keyboard.press("Space");
    await page.keyboard.press("Enter");
    await expect(finishDialog(page)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(doneButton(page)).toBeFocused();

    await page.getByRole("button", { name: "Delete run" }).click();
    await expect(page.getByRole("alertdialog", { name: "Confirm delete run" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Delete run" })).toBeFocused();
    expect((await run(meeting)).run.completedAt).toBeFalsy();

    await page.goto(`${target.appUrl}/meet/types/${meeting.typeId}`);
    await page.getByRole("button", { name: "Delete type" }).click();
    await expect(page.getByRole("alertdialog", { name: "Confirm delete meeting type" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Delete type" })).toBeFocused();
  });

  test("a deleted meeting and meeting type are not read again", async ({ browser }) => {
    const meeting = await startMeeting();
    await api(meeting.ownerToken, "POST", `/meeting-runs/${meeting.runId}/finish`, {
      completedAt: new Date().toISOString(),
      summary: { actualDurationSeconds: 1, sectionElapsedSeconds: {}, leafElapsedSeconds: {} },
    });
    const { page } = await device(browser, meeting);
    const missing: string[] = [];
    page.on("response", (response) => {
      if (response.status() === 404) missing.push(new URL(response.url()).pathname);
    });
    for (const [path, button] of [
      [`/meet/summary/${meeting.runId}`, "Delete run"],
      [`/meet/types/${meeting.typeId}`, "Delete type"],
    ] as const) {
      await page.goto(`${target.appUrl}${path}`);
      await page.getByRole("button", { name: button }).click();
      await page.getByRole("button", { name: "Confirm delete" }).click();
      await expect(page).toHaveURL(/\/meet$/);
      await page.waitForTimeout(1500);
    }
    expect(missing).toEqual([]);
  });

  test("a plan names its parts for its owner and for a viewer", async ({ browser }) => {
    const context = await browser.newContext({ reducedMotion: "reduce", permissions: ["clipboard-read", "clipboard-write"] });
    await routeSignIn(context, new FakeCustd({ origin: target.appUrl }), target.appUrl);
    const page = await context.newPage();
    await page.goto(`${target.appUrl}/new/plan`);
    await page.getByLabel("Plan name").fill("Launch");
    await page.getByRole("button", { name: "Create plan" }).click();
    await page.getByLabel("Part name").fill("Write the draft");
    await page.getByLabel("Earliest finish").fill(dayFromNow(3));
    await page.getByLabel("Latest finish").fill(dayFromNow(6));
    await page.getByRole("button", { name: "Create project estimate" }).click();
    await expect(page.getByRole("group", { name: "Write the draft" })).toBeVisible();
    await page.getByRole("button", { name: "Save plan" }).click();
    const parts = (reader: Page) => reader.getByRole("region", { name: "Plan parts" });
    await expect(parts(page).getByText("Write the draft").first()).toBeVisible();
    await page.reload();
    await expect(parts(page).getByText("Write the draft").first()).toBeVisible();
    await page.getByRole("button", { name: "Share view-only link" }).click();
    await expect(page.getByText("View-only link copied.")).toBeVisible();
    const shareUrl = await page.evaluate(() => navigator.clipboard.readText());

    const viewerContext = await browser.newContext();
    await routeSignIn(viewerContext, new FakeCustd({ origin: target.appUrl }), target.appUrl);
    const viewer = await viewerContext.newPage();
    await viewer.goto(shareUrl);
    await expect(parts(viewer).getByText("Write the draft").first()).toBeVisible();
    await expect(viewer.getByText("Unavailable part")).toHaveCount(0);
  });

  test.describe("signed in", () => {
    test.skip(!REAL_SERVER_ISSUER_URL && !process.env.CI, "Set DONE_WHEN_REAL_SERVER_ISSUER_URL to e2e/local-issuer.ts.");

    test("signing in claims the meeting before its queued changes are sent", async ({ browser }) => {
      const meeting = await startMeeting();
      const { context, page } = await device(browser, meeting);
      await context.setOffline(true);
      await noteBox(page).fill("queued before signing in");
      await context.setOffline(false);
      await page.route(PUT_NOTE, (route) =>
        route.request().headers()["authorization"] ? route.fallback() : route.fulfill({ status: 503, json: {} }),
      );
      const saved = page.waitForResponse((response) => PUT_NOTE.test(response.url()) && response.ok());
      await signIn(page);
      const { note } = (await (await saved).json()) as NoteResponseDto;
      expect(note.body).toBe("queued before signing in");
      await expect(page.getByText("Unsent changes")).toHaveCount(0);
      await openRun(page, meeting);
      await expect(noteBox(page)).toHaveValue("queued before signing in");
    });

    test("a meeting made, finished and read back on an account", async ({ browser }) => {
      const context = await browser.newContext({ reducedMotion: "reduce" });
      await routeSignIn(context, new FakeCustd({ origin: target.appUrl }), target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);
      await signIn(page);
      await page.goto(`${target.appUrl}/meet`);
      await page.getByLabel("Meeting title").fill("Signed in sync");
      await page.getByRole("button", { name: /Create meeting \(/ }).click();
      await page.getByRole("button", { name: "Start & open HUD" }).click();
      await noteBox(page).fill("account note");
      await doneButton(page).click();
      await page.getByRole("button", { name: /Confirm finish|Finish when saved/ }).click();
      await expect(page).toHaveURL(/\/meet\/summary\//);
      await page.reload();
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();
      await page.locator("#markdown-preview-heading").click();
      await expect(page.locator("pre.meeting-markdown")).toContainText("account note");
      expect(await page.evaluate(() => localStorage.getItem("done-when:owner-token"))).toBeNull();
      expect(diag.pageErrors).toEqual([]);
      expect(diag.serverErrors).toEqual([]);
    });

    test("a deleted counter leaves My items at once and is not read again", async ({ browser }) => {
      const context = await browser.newContext({ reducedMotion: "reduce" });
      await routeSignIn(context, new FakeCustd({ origin: target.appUrl }), target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);
      const missing: string[] = [];
      page.on("response", (response) => {
        if (response.status() === 404 && response.url().includes("/api/v1/app/")) missing.push(response.url());
      });
      await signIn(page);
      const name = `Delete me ${randomUUID().slice(0, 8)}`;
      const inMyItems = page.locator(".item-list, main").getByText(name);
      await page.goto(`${target.appUrl}/new/counter`);
      await page.getByLabel("What are you counting?").fill(name);
      await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("100");
      await page.getByRole("button", { name: "Create counter" }).click();
      await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
      await page.getByRole("link", { name: "My items" }).first().click();
      await expect(inMyItems.first()).toBeVisible();
      await inMyItems.first().click();
      await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
      expect(diag.consoleErrors).toEqual([]);

      // The list answers slowly, so a name still shown would come from this device.
      await page.route("**/api/v1/app/items", async (route) => {
        await new Promise((done) => setTimeout(done, 2000));
        await route.continue();
      });
      await page.locator("summary", { hasText: "Links, expiry and my items" }).click();
      await page.getByRole("button", { name: "Delete counter" }).click();
      await page.getByRole("button", { name: "Confirm delete" }).click();
      await expect(page).toHaveURL(/\/mine$/);
      await expect(page.getByRole("heading", { level: 1, name: /my items/i })).toBeVisible();
      expect(await inMyItems.count()).toBe(0);
      await page.waitForTimeout(6000);
      expect(await inMyItems.count()).toBe(0);
      expect(missing).toEqual([]);
    });

    test("email alerts use the verified address, and say so when there is none", async ({ browser }) => {
      for (const [prefix, expected] of [
        ["verified", "Alerts are emailed to your verified address."],
        ["unverified", "Email alerts need a verified email address on your account."],
      ] as const) {
        const context = await browser.newContext({ reducedMotion: "reduce" });
        await routeSignIn(context, new FakeCustd({ origin: target.appUrl }), target.appUrl, prefix);
        const page = await context.newPage();
        await signIn(page);
        await page.goto(`${target.appUrl}/new/counter`);
        await page.getByLabel("What are you counting?").fill("Alerts");
        await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("100");
        await page.getByRole("button", { name: "Create counter" }).click();
        await page.locator("summary", { hasText: /alert/i }).click();
        await page.getByRole("button", { name: "Email me" }).click();
        await expect(page.getByText(expected)).toBeVisible();
      }
    });
  });
});
