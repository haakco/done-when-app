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

      expect(diag.pageErrors, `page errors: ${diag.pageErrors.join(" | ")}`).toEqual([]);
      expect(diag.serverErrors, `server errors: ${diag.serverErrors.join(" | ")}`).toEqual([]);
    } finally {
      await context.close();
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

      // Finish run and verify the summary page renders the persisted title & note.
      await page.getByRole("button", { name: /Done — export meeting summary/ }).click();
      await expect(page).toHaveURL(new RegExp(`/meet/summary/${runId}$`));
      await expect(page.getByRole("heading", { level: 1, name: /Finished/ })).toBeVisible();

      await page.locator("#markdown-preview-heading").click();
      const markdownPre = page.locator("pre.meeting-markdown");
      await expect(markdownPre).toContainText(meetingTitle);
      await expect(markdownPre).toContainText(noteText);

      expect(diag.pageErrors, `page errors: ${diag.pageErrors.join(" | ")}`).toEqual([]);
      expect(diag.serverErrors, `server errors: ${diag.serverErrors.join(" | ")}`).toEqual([]);
    } finally {
      await context.close();
    }
  });
});
