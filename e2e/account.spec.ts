import type { CurrentAppProfileField } from "@haakco/custd-sdk";
import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

const PNG = Uint8Array.from(Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "base64"));

function field(fieldKey: string, value: string): CurrentAppProfileField {
  return { fieldKey, value, present: true, initialized: true, required: false, editableBy: "user", editable: true };
}

async function signIn(page: Page): Promise<void> {
  await page.goto("/mine");
  await page.getByRole("navigation", { name: "Main" }).getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: "Sign out", exact: true })).toBeVisible();
}

test.describe("with Custd's HTTPS API", () => {
  test.use({ fakeOptions: { apiOrigin: "https://custd.test" } });

  test("the header shows the signed-in display name and uploaded photo", async ({ page, fake }) => {
    fake.setProfile("user-1", { fields: [field("display_name", "Ada"), field("given_name", "Augusta")], managedPhoto: true, photo: PNG });
    await signIn(page);
    const nav = page.getByRole("navigation", { name: "Main" });
    await expect(nav.getByText("Signed in as Ada", { exact: true })).toBeVisible();
    const photo = nav.locator("img.avatar");
    await expect(photo).toHaveAttribute("alt", "");
    await expect.poll(() => photo.evaluate((image: HTMLImageElement) => image.naturalWidth)).toBe(1);
    await expect(nav.getByRole("button", { name: "Account settings", exact: true })).toBeVisible();
  });

  test("on a phone, given and family name show with initials beside the account controls", async ({ page, fake }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    fake.setProfile("user-1", { fields: [field("given_name", "Ada"), field("family_name", "Lovelace")] });
    await signIn(page);
    const nav = page.getByRole("navigation", { name: "Main" });
    await expect(nav.getByText("Signed in as Ada Lovelace", { exact: true })).toBeVisible();
    await expect(nav.locator(".avatar")).toHaveText("AL");
    await expect(nav.locator(".avatar")).toHaveAttribute("aria-hidden", "true");
    await nav.getByRole("button", { name: "Account settings", exact: true }).focus();
    await page.keyboard.press("Tab");
    await expect(nav.getByRole("button", { name: "Sign out", exact: true })).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  });

  test("a profile with no name or photo leaves the header as it was", async ({ page, fake }) => {
    await signIn(page);
    await expect.poll(() => fake.requests.some((request) => request.url.endsWith("/api/v1/app/profile"))).toBe(true);
    await expect(page.getByText(/Signed in as/)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Account settings", exact: true })).toBeVisible();
  });
});
