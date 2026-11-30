import type { CurrentAppProfileField } from "@haakco/custd-sdk";
import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

const PNG = Uint8Array.from(Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "base64"));

function field(fieldKey: string, value: string): CurrentAppProfileField {
  return { fieldKey, value, present: true, initialized: true, required: false, editableBy: "user", editable: true };
}

async function signIn(page: Page): Promise<void> {
  await page.goto("/mine");
  await page.getByRole("banner").getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: /^Account/ })).toBeVisible();
}

test.describe("with Custd's HTTPS API", () => {
  test.use({ fakeOptions: { apiOrigin: "https://custd.test" } });

  test("the account menu shows the uploaded photo and opens to name, sign-in email, settings and sign out", async ({ page, fake }) => {
    fake.setProfile("user-1", {
      fields: [field("display_name", "Ada"), field("given_name", "Augusta")],
      managedPhoto: true,
      photo: PNG,
    });
    await signIn(page);
    const menu = page.getByRole("button", { name: "Account: Ada", exact: true });
    const photo = menu.locator("img");
    await expect(photo).toHaveAttribute("alt", "");
    await expect.poll(() => photo.evaluate((image: HTMLImageElement) => image.naturalWidth)).toBe(1);
    await expect(page.getByRole("button", { name: "Account settings", exact: true })).toBeHidden();
    await menu.click();
    await expect(menu).toHaveAttribute("aria-expanded", "true");
    // The verified sign-in email from the ID token.
    await expect(page.getByText("user-1@example.com", { exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "Account settings", exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "Sign out", exact: true })).toBeVisible();
  });

  test("on a phone, the menu shows initials and works from the keyboard", async ({ page, fake }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    fake.setProfile("user-1", { fields: [field("given_name", "Ada"), field("family_name", "Lovelace")] });
    await signIn(page);
    const menu = page.getByRole("button", { name: "Account: Ada Lovelace", exact: true });
    await expect(menu).toContainText("AL");
    await menu.focus();
    await page.keyboard.press("Enter");
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Account settings", exact: true })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Sign out", exact: true })).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
    await page.keyboard.press("Escape");
    await expect(menu).toBeFocused();
    await expect(page.getByRole("button", { name: "Sign out", exact: true })).toBeHidden();
  });

  test("a profile with no name or photo still offers the account menu", async ({ page, fake }) => {
    await signIn(page);
    await expect.poll(() => fake.requests.some((request) => request.url.endsWith("/api/v1/app/profile"))).toBe(true);
    await page.getByRole("button", { name: "Account", exact: true }).click();
    await expect(page.getByRole("button", { name: "Account settings", exact: true })).toBeVisible();
  });
});
