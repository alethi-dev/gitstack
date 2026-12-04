import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// The repo settings Danger zone renames and archives a repository
// (docs/design/2026-12-01-repo-rename.md). A rename lands on the settings
// under the new name and the old name redirects there; an archive puts the
// archived banner on every page of the repo, whose Unarchive takes it away.
//
// The harness in ui/e2e/e2e_test.go exports TEST_PLAIN_SESSION (dana).

const BASE = process.env.BASE_URL ?? "";

type Page = import("@playwright/test").Page;

// createRepo creates dana/<name> through the JSON API from a signed-in
// page, as the create card does.
async function createRepo(page: Page, name: string) {
  await page.goto(`${BASE}/dashboard`);
  const status = await page.evaluate(async (repo) => {
    const csrf = document.querySelector<HTMLMetaElement>('meta[name="csrf-token"]')?.content ?? "";
    const r = await fetch("/api/v1/repos", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: JSON.stringify({ namespace: "dana", name: repo, seed: true }),
    });
    return r.status;
  }, name);
  expect(status).toBe(200);
}

test.describe("rename and archive a repository", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("the Danger zone renames, archives and unarchives", async ({ page, context }) => {
    const sid = requireEnv("TEST_PLAIN_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);
    const stamp = Date.now().toString(36);
    const before = `web-${stamp}`;
    const after = `web-${stamp}-archive`;
    await createRepo(page, before);

    await page.goto(`${BASE}/dana/${before}/settings#danger`);
    const danger = page.getByTestId("repo-danger-zone");
    await danger.getByLabel("Rename this repository").fill(after);
    await danger.getByRole("button", { name: "Rename", exact: true }).click();
    await expect(page.locator(".gs-confirm-panel")).toContainText(
      `Rename dana/${before} to dana/${after}?`,
    );
    await page.locator(".gs-confirm-panel button", { hasText: "Rename" }).click();
    await expect(page).toHaveURL(`${BASE}/dana/${after}/settings#danger`);

    // The old name redirects to the repo under its new name.
    await page.goto(`${BASE}/dana/${before}`);
    await expect(page).toHaveURL(`${BASE}/dana/${after}`);
    await expect(page.locator("[data-repo-name]")).toHaveText(after);

    // Archive: confirmed, then every page of the repo says so.
    await page.goto(`${BASE}/dana/${after}/settings#danger`);
    await page
      .getByTestId("repo-danger-zone")
      .getByRole("button", { name: "Archive", exact: true })
      .click();
    await page.locator(".gs-confirm-panel button", { hasText: "Archive" }).click();
    const banner = page.locator("[data-repo-archived-banner]");
    await expect(banner).toContainText("This repository is archived. It is read-only.");
    await expect(page.locator("[data-repo-archived]").first()).toHaveText("archived");
    await page.goto(`${BASE}/dana/${after}`);
    await expect(banner).toBeVisible();
    await expect(page.locator(".c__rp-pill[data-repo-archived]")).toHaveText("archived");

    // Unarchive from the banner takes it away.
    await banner.getByRole("button", { name: "Unarchive" }).click();
    await expect(banner).toHaveCount(0);
    await expect(page.locator("[data-repo-archived]")).toHaveCount(0);
  });
});
