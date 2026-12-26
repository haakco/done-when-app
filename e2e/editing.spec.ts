import type { Page } from "@playwright/test";
import { createCounter, expect, routeToFake, test } from "./fixtures";

/** Opens the same owner link in a second tab, as a second device would. */
async function secondDevice(page: Page): Promise<Page> {
  const other = await page.context().newPage();
  await other.goto(page.url());
  return other;
}

test("a model save elsewhere keeps the quantities being typed here", async ({ page }) => {
  await page.goto("/new/model");
  await page.getByLabel("What are you working out?").fill("Launch cost");
  await page.getByRole("button", { name: "Create model" }).click();
  await page.getByRole("button", { name: "Add quantity" }).click();
  await page.getByLabel("Name", { exact: true }).fill("hours");
  await page.getByLabel("Value", { exact: true }).fill("5 to 10");
  await page.getByRole("button", { name: "Save version" }).click();
  await expect(page.getByText("Version 1", { exact: true })).toBeVisible();

  const other = await secondDevice(page);
  await page.getByText("Edit quantities", { exact: true }).click();
  await page.getByLabel("Value", { exact: true }).fill("1 to 2");
  await other.getByText("Edit quantities", { exact: true }).click();
  await other.getByLabel("Value", { exact: true }).fill("300 to 500");
  await other.getByRole("button", { name: "Save version" }).click();
  await expect(other.getByText("Version 2", { exact: true })).toBeVisible();

  await expect(page.getByText(/This model changed elsewhere/)).toBeVisible();
  await expect(page.getByLabel("Value", { exact: true })).toHaveValue("1 to 2");
  await page.getByRole("button", { name: "Save version" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "Your edits are still here" })).toBeVisible();
  await page.getByRole("button", { name: "Load latest" }).click();
  await expect(page.getByLabel("Value", { exact: true })).toHaveValue(/300 to 500/);
});

test("removing a plan part survives a save elsewhere, and a new expiry shows at once", async ({ page }) => {
  await createCounter(page, "Pages edited", "20");
  await createCounter(page, "Checks passed", "10");
  await page.goto("/new/plan");
  await page.getByLabel("Plan name").fill("Launch");
  await page.getByRole("button", { name: "Create plan" }).click();
  await page.getByLabel("Add recent work").selectOption({ label: "Pages edited" });
  await page.getByLabel("Add recent work").selectOption({ label: "Checks passed" });
  await page.getByRole("button", { name: "Save plan" }).click();
  await expect(page.getByText("0 of 2 required parts complete")).toBeVisible();

  await page.getByText("Links, expiry and my items").click();
  const deleted = page.getByText(/Deleted on/);
  const before = await deleted.textContent();
  await page.getByLabel(/Delete after/).selectOption({ index: 0 });
  await page.getByRole("button", { name: /Save expiry/ }).click();
  await expect(deleted).not.toHaveText(before ?? "");

  const other = await secondDevice(page);
  await page.getByRole("group", { name: "Checks passed" }).getByRole("button", { name: "Remove part" }).click();
  await other.getByLabel("Deadline").fill("2027-03-01");
  await other.getByRole("button", { name: "Save plan" }).click();
  await expect(page.getByText(/This plan changed elsewhere/)).toBeVisible();
  await expect(page.getByRole("group", { name: "Checks passed" })).toHaveCount(0);
});

test("a counter made after the sign-in token ran out still joins the account", async ({ page }) => {
  await page.goto("/mine");
  await page.getByRole("main").getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByText(/No items in your account yet/)).toBeVisible();
  await page.getByRole("link", { name: "New counter" }).first().click();
  await page.getByLabel("What are you counting?").fill("Late pages");
  await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("10");
  await page.evaluate(() => {
    for (const [key, value] of Object.entries(window.localStorage) as [string, string][]) {
      if (value.includes("expiresAtMs")) {
        window.localStorage.setItem(key, JSON.stringify({ ...(JSON.parse(value) as object), expiresAtMs: Date.now() - 1000 }));
      }
    }
  });
  await page.getByRole("button", { name: "Create counter" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Late pages" })).toBeVisible();
  await page.goto("/mine");
  await expect(page.getByRole("link", { name: /Late pages/ }).first()).toBeVisible();
  await expect(page.getByText(/No items in your account yet/)).toHaveCount(0);
});

test("a counter whose past numbers failed is opened, not created twice", async ({ page, fake }) => {
  await page.route("**/item/measurements", (route) => route.fulfill({ status: 503, body: "{}" }));
  await page.goto("/new/counter");
  await page.getByLabel("What are you counting?").fill("Pages");
  await page.getByRole("spinbutton", { name: "Target", exact: true }).fill("100");
  await page.getByLabel("Past numbers (optional)").fill("2026-11-01T00:00:00Z,10");
  await page.getByRole("button", { name: "Create counter" }).click();
  await expect(page.getByRole("link", { name: "Open created counter" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Create counter" })).toHaveCount(0);
  expect(fake.requests.filter(({ method, url }) => method === "POST" && url.endsWith("/app/items"))).toHaveLength(1);
});

test("a revoked part link stops opening that part from the plan", async ({ page, browser, fake }) => {
  await createCounter(page, "Pages edited", "20");
  const counterUrl = page.url();
  await page.goto("/new/plan");
  await page.getByLabel("Plan name").fill("Launch");
  await page.getByRole("button", { name: "Create plan" }).click();
  await page.getByLabel("Add recent work").selectOption({ label: "Pages edited" });
  await page.getByRole("button", { name: "Save plan" }).click();
  await expect(page.getByText("0 of 1 required parts complete")).toBeVisible();
  const planUrl = page.url();
  const token = new URL(counterUrl).hash.slice(1);
  const call = (method: string, path: string) =>
    fake.handle({ method, url: `${new URL(planUrl).origin}/api/v1/app/item${path}`, headers: { authorization: `Bearer ${token}` }, body: null });
  const links = (JSON.parse(call("GET", "").body as string) as { links: { linkUuid: string; role: string }[] }).links;
  call("POST", `/links/${links.find(({ role }) => role === "share")?.linkUuid ?? ""}/rotate`);

  const viewer = await browser.newContext();
  try {
    await routeToFake(viewer, fake);
    const other = await viewer.newPage();
    await other.goto(planUrl);
    await expect(other.getByRole("group", { name: "Part whose link was replaced or removed" })).toBeVisible();
  } finally {
    await viewer.close();
  }
});
