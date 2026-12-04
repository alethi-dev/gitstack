import { test, expect, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// A boosted click on a same-site link to a raw file must load the file in
// full, never swap its bytes into the page: htmx parses whatever a boosted
// request answers as markup, and any htmx attributes in a file would then
// run as the viewer. The server sends an htmx request for a raw file to a
// full load (HX-Redirect), and shell.js refuses a boosted answer that is
// not a GitStack page even when a server hands one back.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, and fails
// when BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const RAW = `/api/v1/repos/${REPO}/blob/main/README.md?raw=1`;

// clickBoosted puts a same-site link to href in the page, has htmx boost
// it as it boosts every link under the console body, and clicks it.
async function clickBoosted(page: Page, href: string) {
  await page.evaluate((to) => {
    const a = document.createElement("a");
    a.href = to;
    a.id = "e2e-raw-link";
    a.textContent = "raw";
    document.querySelector("main")!.appendChild(a);
    (window as unknown as { htmx: { process: (el: Element) => void } }).htmx.process(a);
  }, href);
  await page.locator("#e2e-raw-link").click();
}

test.describe("boosted links to raw files", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("a raw file loads in full", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    await clickBoosted(page, RAW);
    await expect(page).toHaveURL(`${BASE}${RAW}`);
    expect(await page.evaluate(() => document.contentType)).toBe("text/plain");
    await expect(page.locator("body")).toContainText("# demo fixture");
  });

  test("a text answer to a boosted click is never swapped in", async ({ page }) => {
    // Stand in for a server that answers the htmx request with the file
    // itself: markup whose htmx attributes would post as soon as htmx
    // processed it.
    let posts = 0;
    await page.route(
      (url) => url.pathname === "/e2e-hx-probe",
      (route) => {
        posts++;
        return route.fulfill({ status: 200, body: "" });
      },
    );
    await page.route(
      (url) => url.pathname.endsWith("/blob/main/README.md") && url.searchParams.get("raw") === "1",
      (route) =>
        route.fulfill({
          status: 200,
          contentType: "text/plain; charset=utf-8",
          body: `<div id="e2e-swapped" hx-post="/e2e-hx-probe" hx-trigger="load">swapped</div>`,
        }),
    );
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    await clickBoosted(page, RAW);
    await expect(page).toHaveURL(`${BASE}${RAW}`);
    expect(await page.evaluate(() => document.contentType)).toBe("text/plain");
    await expect(page.locator("#e2e-swapped")).toHaveCount(0);
    expect(posts).toBe(0);
  });
});
