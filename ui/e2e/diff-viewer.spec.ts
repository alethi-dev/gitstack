import { expect, test } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Happy-path E2E for the DiffViewer widget. Shares the seeded instance the Go
// harness (e2e_test.go) boots: review R1 patchset 1 diffs a.go (modified),
// b.go (added), and new.go (renamed from old.go).

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

test.describe("DiffViewer", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("mounts the widget and renders per-file hunks", async ({ page }) => {
    // The diff response is fetched client-side; wait for it before asserting.
    const diffResponse = page.waitForResponse(
      (r) => r.url().includes("/reviews/" + REVIEW + "/diff?") && r.request().method() === "GET",
    );
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);

    await expect(page.getByTestId("diff-viewer")).toBeVisible();
    expect((await diffResponse).status()).toBe(200);

    // a.go is a modification — its section renders added line rows.
    const aSection = page.locator('.diff-file-slot[data-path="a.go"]');
    await expect(aSection).toBeVisible();
    await expect(aSection.locator('.diff-row[data-kind="add"]').first()).toBeVisible();
  });

  test("renders a section for the renamed file", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
    await expect(page.locator('.diff-file-slot[data-path="new.go"]')).toBeVisible();
  });
});
