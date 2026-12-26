import { buffer } from "node:stream/consumers";
import { test as base, type BrowserContext, type Download, type Page } from "@playwright/test";
import { FAKE_API_PATH, FakeCustd, type FakeCustdOptions } from "./fake-custd";

export const ORIGIN = `http://127.0.0.1:${process.env.E2E_PORT ?? "4173"}`;

/** Lets the page call the fake when its API is on another origin, as Custd's is. */
function corsHeaders(requestHeaders: Record<string, string>): Record<string, string> {
  return {
    "access-control-allow-origin": ORIGIN,
    "access-control-allow-methods": "GET, POST, PATCH, PUT, DELETE",
    "access-control-allow-headers": requestHeaders["access-control-request-headers"] ?? "*",
    "access-control-expose-headers": "etag",
  };
}

/** Sends the discovery file, Custd API and sign-in requests of a context to the fake. */
export async function routeToFake(context: BrowserContext, fake: FakeCustd): Promise<void> {
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: ORIGIN });
  for (const pattern of ["**/.well-known/custd.json", `**${FAKE_API_PATH}/**`, "**/api/v1/app/**", "**/__auth/**"]) {
    await context.route(pattern, async (route) => {
      const request = route.request();
      const headers = await request.allHeaders();
      const answer = fake.handle({ method: request.method(), url: request.url(), headers, body: request.postData() });
      await route.fulfill({ status: answer.status, headers: { ...corsHeaders(headers), ...answer.headers }, ...(answer.body === undefined ? {} : { body: typeof answer.body === "string" ? answer.body : Buffer.from(answer.body) }) });
    });
  }
}

type Fixtures = { fake: FakeCustd; fakeOptions: Partial<FakeCustdOptions> };

export const test = base.extend<Fixtures>({
  fakeOptions: [{}, { option: true }],
  fake: [
    async ({ context, fakeOptions }, provide) => {
      const fake = new FakeCustd({ origin: ORIGIN, ...fakeOptions });
      await routeToFake(context, fake);
      await provide(fake);
    },
    { auto: true },
  ],
});

export { expect } from "@playwright/test";

/** Creates a counter from the home page and returns on its owner page. */
export async function createCounter(page: Page, name: string, target: string, history?: string): Promise<void> {
  await page.goto("/");
  await page.getByLabel("What are you counting?").fill(name);
  await page.getByRole("spinbutton", { name: "Target", exact: true }).fill(target);
  if (history !== undefined) {
    await page.getByText("More options: unit, start value, past numbers, deadline").click();
    await page.getByLabel("Past numbers (optional)").fill(history);
  }
  await page.getByRole("button", { name: "Create counter" }).click();
  await page.getByRole("heading", { level: 1, name }).waitFor();
}

/** Presses the Share button beside the title and returns the view-only link it copied. */
export async function copyShareUrl(page: Page): Promise<string> {
  await page.getByRole("button", { name: "Share view-only link", exact: true }).click();
  await page.getByText("View-only link copied.").waitFor();
  return page.evaluate(() => navigator.clipboard.readText());
}

/** The bytes of a downloaded file; unlike its path, these also reach a test whose browser runs elsewhere. */
export async function downloadedBytes(download: Download): Promise<Buffer> {
  return buffer(await download.createReadStream());
}
