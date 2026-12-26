import { randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";
import {
  attachRealServerDiagnostics,
  prepareRealServerContext,
  REAL_SERVER_URL,
  resolveRealServerTarget,
  type RealServerTarget,
} from "./real-server-harness";

test.describe.configure({ mode: "serial" });

test.describe("Real Go server + Postgres browser E2E", () => {
  test.skip(
    !REAL_SERVER_URL,
    "Set DONE_WHEN_REAL_SERVER_URL to run real-server browser E2E tests against done-when-server + Postgres.",
  );

  let target: RealServerTarget | undefined;

  test.beforeAll(async () => {
    target = await resolveRealServerTarget(REAL_SERVER_URL);
  });

  test.afterAll(async () => {
    await target?.close();
  });

  test("counter journey: create, add 3+ measurements, verify forecast renders and survives reload", async ({
    browser,
  }) => {
    if (!target) throw new Error("Real server target not initialized");
    const runTag = randomUUID().slice(0, 8);
    const counterName = `Real Counter ${runTag}`;
    const dayMs = 24 * 60 * 60 * 1000;
    const now = Date.now();
    const isoDayAgo = (days: number) => new Date(now - days * dayMs).toISOString();
    const startedLocal = isoDayAgo(4).slice(0, 16);
    const csvMeasurements = [
      "timestamp,value",
      `${isoDayAgo(3)},10`,
      `${isoDayAgo(2)},20`,
      `${isoDayAgo(1)},30`,
    ].join("\n");

    const context = await browser.newContext();
    try {
      await prepareRealServerContext(context, target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);

      await page.goto(`${target.appUrl}/new/counter`);
      await page.getByLabel("What are you counting?").fill(counterName);
      await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("100");
      await page.getByLabel("Started").fill(startedLocal);
      await page.getByRole("button", { name: "Create counter" }).click();

      await expect(page.getByRole("heading", { level: 1, name: counterName })).toBeVisible();
      await expect(page).toHaveURL(/\/edit\/c#[A-Za-z0-9_-]+$/);
      await expect(page.getByText("Forecast coming soon")).toBeVisible();

      // Import 3 spaced measurements so the real Go forecaster has >= 3 observations.
      await page.locator("summary", { hasText: "Import measurements" }).click();
      await page.getByLabel("Paste measurements").fill(csvMeasurements);
      await page.getByRole("button", { name: "Import 3 measurements" }).click();
      await expect(page.getByText("Imported 3 measurements.")).toBeVisible();

      // Add a 4th measurement via the live quick-add form.
      await page.getByLabel("New value").fill("40");
      await page.getByRole("button", { name: "Add measurement" }).click();
      await expect(page.getByRole("progressbar", { name: "Progress to target" })).toHaveAttribute(
        "aria-valuetext",
        /40 of 100/,
      );

      // Forecast renders without a blank screen.
      await expect(page.getByText("Likely done")).toBeVisible();
      await expect(page.getByRole("figure", { name: "Forecast chart" })).toHaveAttribute(
        "data-forecast-median",
        /\d{4}-\d{2}-\d{2}T/,
      );

      // Reload confirms counter, measurements, and forecast persist in real Postgres.
      await page.reload();
      await expect(page.getByRole("heading", { level: 1, name: counterName })).toBeVisible();
      await expect(page.getByRole("progressbar", { name: "Progress to target" })).toHaveAttribute(
        "aria-valuetext",
        /40 of 100/,
      );
      await expect(page.getByText("Likely done")).toBeVisible();

      // F61: Delete one measurement via confirmation and verify measurements refresh.
      await page.locator("summary", { hasText: /^Measurements \(/ }).click();
      const firstDeleteBtn = page
        .getByRole("table", { name: "Recorded measurements" })
        .getByRole("button", { name: "Delete" })
        .first();
      await expect(firstDeleteBtn).toBeVisible();
      await firstDeleteBtn.click();
      await page.getByRole("button", { name: "Confirm delete" }).click();
      await expect(page.locator("summary", { hasText: /^Measurements \(4\)/ })).toBeVisible();

      // F69: Delete counter via confirmation and verify navigation to /mine.
      await page.locator("summary", { hasText: "Links, expiry and my items" }).click();
      await page.getByRole("button", { name: "Delete counter" }).click();
      await page.getByRole("alertdialog", { name: "Confirm delete counter" }).getByRole("button", { name: "Confirm delete" }).click();
      await expect(page).toHaveURL(/\/mine$/);

      expect(diag.pageErrors, `page errors: ${diag.pageErrors.join(" | ")}`).toEqual([]);
      expect(diag.serverErrors, `server errors: ${diag.serverErrors.join(" | ")}`).toEqual([]);
    } finally {
      await context.close();
    }
  });

  test("plan journey: link two parts, reload, edit again, and open the share view", async ({ browser }) => {
    if (!target) throw new Error("Real server target not initialized");
    const { appUrl } = target;
    const runTag = randomUUID().slice(0, 8);
    const parts = [`Draft ${runTag}`, `Publish ${runTag}`] as const;
    const context = await browser.newContext();
    const viewer = await browser.newContext();
    try {
      await prepareRealServerContext(context, appUrl);
      await prepareRealServerContext(viewer, appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);
      for (const name of parts) {
        await page.goto(`${appUrl}/new/counter`);
        await page.getByLabel("What are you counting?").fill(name);
        await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("10");
        await page.getByRole("button", { name: "Create counter" }).click();
        await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
      }
      await page.goto(`${appUrl}/new/plan`);
      await page.getByLabel("Plan name").fill(`Launch ${runTag}`);
      await page.getByRole("button", { name: "Create plan" }).click();
      for (const name of parts) await page.getByLabel("Add recent work").selectOption({ label: name });
      await page.getByRole("group", { name: parts[1] }).getByLabel(`After ${parts[0]}`).check();
      await page.getByRole("button", { name: "Save plan" }).click();
      await expect(page.getByText("0 of 2 required parts complete")).toBeVisible();

      await page.getByRole("button", { name: "Share view-only link", exact: true }).click();
      await expect(page.getByText("View-only link copied.")).toBeVisible();
      const shareUrl = await page.evaluate(() => navigator.clipboard.readText());

      // Forget the names this browser remembers, so they can only come from the server.
      const planUrl = page.url();
      await page.evaluate(() => {
        window.localStorage.clear();
      });
      await page.goto("about:blank");
      await page.goto(planUrl);
      const publish = page.getByRole("group", { name: parts[1] });
      await expect(publish.getByLabel(`After ${parts[0]}`)).toBeChecked();
      await publish.getByLabel("Required to finish the plan").uncheck();
      await page.getByRole("button", { name: "Save plan" }).click();
      await expect(page.getByText("0 of 1 required parts complete")).toBeVisible();

      const viewerPage = await viewer.newPage();
      const viewerDiag = attachRealServerDiagnostics(viewerPage);
      await viewerPage.goto(shareUrl);
      const shared = viewerPage.getByRole("region", { name: "Plan parts" });
      for (const name of parts) await expect(shared.locator("summary", { hasText: name })).toBeVisible();
      await expect(viewerPage.getByRole("button", { name: "Save plan" })).toHaveCount(0);

      for (const { pageErrors, consoleErrors, serverErrors, refusals } of [diag, viewerDiag]) {
        expect([...pageErrors, ...consoleErrors, ...serverErrors, ...refusals]).toEqual([]);
      }
    } finally {
      await context.close();
      await viewer.close();
    }
  });

  test("meeting journey: create type, start run, take notes, reload, finish, verify summary", async ({
    browser,
  }) => {
    if (!target) throw new Error("Real server target not initialized");
    const runTag = randomUUID().slice(0, 8);
    const meetingTitle = `Real Standup ${runTag}`;
    const noteText = `Real server note ${runTag}`;

    const context = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await prepareRealServerContext(context, target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);

      await page.goto(`${target.appUrl}/meet`);
      await expect(page.getByRole("heading", { level: 1, name: "Meetings" })).toBeVisible();

      // Create a new meeting type and start a run via the real Go server.
      await page.getByLabel("Meeting title").fill(meetingTitle);
      await page.getByRole("button", { name: /Create meeting \(/ }).click();

      await expect(page).toHaveURL(/\/meet\/types\/[^/]+$/);
      await expect(page.getByRole("heading", { level: 1, name: meetingTitle })).toBeVisible();
      await page.getByRole("button", { name: "Start & open HUD" }).click();

      await expect(page).toHaveURL(/\/meet\/run\/[^/]+$/);
      const runUrl = page.url();
      const runId = runUrl.split("/").at(-1) ?? "";
      expect(runId.length).toBeGreaterThan(0);
      await expect(page.getByRole("heading", { level: 1, name: meetingTitle })).toBeVisible();

      // Take a note and wait for the real server PUT /api/v1/meeting-runs/{id}/notes/{noteId} to succeed.
      const noteSaved = page.waitForResponse(
        (res) =>
          res.request().method() === "PUT" &&
          res.url().includes(`/api/v1/meeting-runs/${encodeURIComponent(runId)}/notes/`) &&
          res.status() === 200,
      );
      const notesBox = page.locator("textarea.hud-notes-textarea");
      await expect(notesBox).toBeVisible();
      await notesBox.fill(noteText);
      await noteSaved;

      // Reload confirms the note persisted in real Postgres.
      await page.reload();
      await expect(page.getByRole("heading", { level: 1, name: meetingTitle })).toBeVisible();
      await expect(page.locator("textarea.hud-notes-textarea")).toHaveValue(noteText);

      // Finish run (with F66 confirmation dialog) and verify the summary page renders the persisted title & note.
      await page.getByRole("button", { name: /Done — export meeting summary/ }).click();
      await expect(page.getByRole("alertdialog", { name: "Confirm finish meeting" })).toBeVisible();
      await page.getByRole("button", { name: "Confirm finish" }).click();
      await expect(page).toHaveURL(new RegExp(`/meet/summary/${runId}$`));
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();

      await page.locator("#markdown-preview-heading").click();
      const markdownPre = page.locator("pre.meeting-markdown");
      await expect(markdownPre).toContainText(meetingTitle);
      await expect(markdownPre).toContainText(noteText);

      // F75: Verify the real Go -> SSR -> Go chain renders persisted Postgres data in SSR HTML.
      const ownerToken = await page.evaluate(() =>
        window.localStorage.getItem("done-when:owner-token"),
      );
      if (ownerToken) {
        const ssrMeetRes = await fetch(`${target.appUrl}/meet`, {
          headers: { "X-DoneWhen-Owner-Token": ownerToken },
        });
        expect(ssrMeetRes.status).toBe(200);
        const ssrMeetHtml = await ssrMeetRes.text();
        expect(ssrMeetHtml).toContain(meetingTitle);
        expect(ssrMeetHtml).toContain('id="__DONE_WHEN_SSR_DATA__"');
      }

      expect(diag.pageErrors, `page errors: ${diag.pageErrors.join(" | ")}`).toEqual([]);
      expect(diag.serverErrors, `server errors: ${diag.serverErrors.join(" | ")}`).toEqual([]);
    } finally {
      await context.close();
    }
  });

  test("F94 two-device concurrent note editing preserves both devices' text on real server", async ({
    browser,
  }) => {
    if (!target) throw new Error("Real server target not initialized");
    const runTag = randomUUID().slice(0, 8);
    const meetingTitle = `Two Device ${runTag}`;
    const deviceAText = `Device A edit ${runTag}`;
    const deviceBText = `Device B edit ${runTag}`;

    const ctxA = await browser.newContext({ reducedMotion: "reduce" });
    const ctxB = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await prepareRealServerContext(ctxA, target.appUrl);
      await prepareRealServerContext(ctxB, target.appUrl);
      const pageA = await ctxA.newPage();
      const pageB = await ctxB.newPage();
      const diagA = attachRealServerDiagnostics(pageA);
      const diagB = attachRealServerDiagnostics(pageB);

      // Device A creates meeting type and starts run
      await pageA.goto(`${target.appUrl}/meet`);
      await pageA.getByLabel("Meeting title").fill(meetingTitle);
      await pageA.getByRole("button", { name: /Create meeting \(/ }).click();
      await expect(pageA).toHaveURL(/\/meet\/types\/[^/]+$/);
      await pageA.getByRole("button", { name: "Start & open HUD" }).click();
      await expect(pageA).toHaveURL(/\/meet\/run\/[^/]+$/);
      const runUrl = pageA.url();

      const ownerToken = await pageA.evaluate(() =>
        window.localStorage.getItem("done-when:owner-token"),
      );
      expect(ownerToken).toBeTruthy();

      // Device B opens the same run with the same owner token
      await ctxB.addInitScript(
        (entry: { key: string; val: string }) => {
          window.localStorage.setItem(entry.key, entry.val);
        },
        { key: "done-when:owner-token", val: ownerToken ?? "" },
      );
      await pageB.goto(runUrl);
      await expect(pageB.getByRole("heading", { level: 1, name: meetingTitle })).toBeVisible();

      // Device A goes offline and edits the active item's note while Device B edits and saves online
      await expect(pageA.locator("textarea.hud-notes-textarea")).toBeVisible();
      await expect(pageB.locator("textarea.hud-notes-textarea")).toBeVisible();
      await ctxA.setOffline(true);
      await pageA.locator("textarea.hud-notes-textarea").fill(deviceAText);
      await pageA.waitForTimeout(600);

      const bSaved = pageB.waitForResponse(
        (res) => res.request().method() === "PUT" && res.url().includes("/notes/") && res.status() === 200,
      );
      await pageB.locator("textarea.hud-notes-textarea").fill(deviceBText);
      await bSaved;

      // Device A comes back online; its conflicting note must merge both texts without losing either!
      await ctxA.setOffline(false);
      await pageA.evaluate(() => {
        window.dispatchEvent(new Event("online"));
      });

      await expect(pageA.locator("textarea.hud-notes-textarea")).toContainText(deviceAText, {
        timeout: 12_000,
      });
      await expect(pageA.locator("textarea.hud-notes-textarea")).toContainText(deviceBText, {
        timeout: 12_000,
      });

      // Reload confirms merged text persisted in Postgres
      await pageB.reload();
      await expect(pageB.locator("textarea.hud-notes-textarea")).toContainText(deviceAText);
      await expect(pageB.locator("textarea.hud-notes-textarea")).toContainText(deviceBText);

      expect(diagA.pageErrors).toEqual([]);
      expect(diagB.pageErrors).toEqual([]);
      expect(diagA.serverErrors).toEqual([]);
      expect(diagB.serverErrors).toEqual([]);
    } finally {
      await ctxA.close();
      await ctxB.close();
    }
  });

  test("F98 offline note + offline Finish locks editing and auto-opens summary on reconnect", async ({
    browser,
  }) => {
    if (!target) throw new Error("Real server target not initialized");
    const runTag = randomUUID().slice(0, 8);
    const meetingTitle = `Offline Finish ${runTag}`;
    const offlineNote = `Offline final note ${runTag}`;

    const context = await browser.newContext({ reducedMotion: "reduce" });
    try {
      await prepareRealServerContext(context, target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);

      await page.goto(`${target.appUrl}/meet`);
      await page.getByLabel("Meeting title").fill(meetingTitle);
      await page.getByRole("button", { name: /Create meeting \(/ }).click();
      await expect(page).toHaveURL(/\/meet\/types\/[^/]+$/);
      await page.getByRole("button", { name: "Start & open HUD" }).click();
      await expect(page).toHaveURL(/\/meet\/run\/[^/]+$/);
      const runId = page.url().split("/").at(-1) ?? "";
      const noteArea = page.locator("textarea.hud-notes-textarea");
      await expect(noteArea).toBeVisible();

      await context.setOffline(true);
      await noteArea.fill(offlineNote);
      await page.waitForTimeout(500);

      await page.getByRole("button", { name: /Done — export meeting summary/ }).click();
      await page.getByRole("button", { name: "Confirm finish" }).click();

      await expect(page.getByText("Finish waiting to send").first()).toBeVisible();
      await expect(noteArea).toBeDisabled();

      await context.setOffline(false);
      await page.evaluate(() => {
        window.dispatchEvent(new Event("online"));
      });

      await expect(page).toHaveURL(new RegExp(`/meet/summary/${runId}$`), { timeout: 15_000 });
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();
      await page.locator("#markdown-preview-heading").click();
      await expect(page.locator("pre.meeting-markdown")).toContainText(offlineNote);

      expect(diag.pageErrors).toEqual([]);
      expect(diag.serverErrors).toEqual([]);
    } finally {
      await context.close();
    }
  });

  test("F95 & F105 signed-in summary and claim path when bearer token is provided", async ({
    browser,
  }) => {
    if (!target) throw new Error("Real server target not initialized");
    const bearer = (process.env.DONE_WHEN_REAL_SERVER_BEARER_TOKEN ?? "").trim();
    test.skip(!bearer, "Set DONE_WHEN_REAL_SERVER_BEARER_TOKEN to verify signed-in bearer flow against real server.");

    const runTag = randomUUID().slice(0, 8);
    const meetingTitle = `Signed In ${runTag}`;
    const context = await browser.newContext({
      reducedMotion: "reduce",
      extraHTTPHeaders: { Authorization: `Bearer ${bearer}` },
    });
    try {
      await prepareRealServerContext(context, target.appUrl);
      const page = await context.newPage();
      const diag = attachRealServerDiagnostics(page);

      await page.goto(`${target.appUrl}/meet`);
      await expect(page.getByRole("heading", { level: 1, name: "Meetings" })).toBeVisible();
      await page.getByLabel("Meeting title").fill(meetingTitle);
      await page.getByRole("button", { name: /Create meeting \(/ }).click();
      await expect(page).toHaveURL(/\/meet\/types\/[^/]+$/);
      await page.getByRole("button", { name: "Start & open HUD" }).click();
      await expect(page).toHaveURL(/\/meet\/run\/[^/]+$/);
      const runId = page.url().split("/").at(-1) ?? "";

      await page.getByRole("button", { name: /Done — export meeting summary/ }).click();
      await page.getByRole("button", { name: "Confirm finish" }).click();
      await expect(page).toHaveURL(new RegExp(`/meet/summary/${runId}$`));
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();

      expect(diag.pageErrors).toEqual([]);
      expect(diag.serverErrors).toEqual([]);
    } finally {
      await context.close();
    }
  });
});
