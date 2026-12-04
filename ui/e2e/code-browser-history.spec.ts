import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Back and forward into the code browser must restore its layout. The
// layout hangs off the body's page-tree class (the tree column only
// displays under .page-tree, see ui/styles/repo.css), which htmx's history
// restore leaves alone, so shell.js re-reads it from the page's marker.
// It used to be overwritten again: any small htmx request on the page you
// left (a lazy panel, the last-change bar) started a body-class
// "transition" that nothing ended, and the restore's own later swaps
// re-applied that page's stale class. The tree then rendered as a bare
// list above a squeezed pane.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, and fails
// when BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REV = process.env.TEST_TREE_REV ?? "main";

test.describe("code browser back and forward", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("restores the page-tree layout after leaving through a boosted link", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src`, { waitUntil: "domcontentloaded" });
    await expect(page.locator("body")).toHaveClass(/\bpage-tree\b/);

    // Leave through a boosted link outside the pane: a whole-body swap.
    const repoHome = `/${REPO}`;
    await page.locator(`a[href="${repoHome}"]`).first().click();
    await expect(page).toHaveURL(`${BASE}${repoHome}`);
    await expect(page.locator("body")).not.toHaveClass(/\bpage-tree\b/);

    // A small htmx request on the page being left, like its lazy panels
    // make; swap:none keeps the page itself unchanged.
    await page.evaluate(
      () =>
        new Promise<void>((resolve) => {
          const w = window as unknown as {
            htmx: { ajax: (verb: string, url: string, ctx: object) => Promise<void> };
          };
          const box = document.createElement("div");
          box.id = "e2e-lazy-target";
          document.body.appendChild(box);
          w.htmx
            .ajax("GET", location.pathname, { target: "#e2e-lazy-target", swap: "none" })
            .then(() => resolve());
        }),
    );

    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/src$`));
    const tree = page.locator("aside [data-cb-tree]");
    await expect(tree).toBeVisible();
    // The restored page's own lazy load (the last-change bar) swapping in
    // is what used to put the stale class back, so wait for it first.
    await expect(page.locator("[data-cb-last-change-loader]")).toHaveCount(0);
    await expect(page.locator("body")).toHaveClass(/\bpage-tree\b/);
    // The tree is the left column, beside the pane rather than above it.
    const treeBox = await tree.boundingBox();
    const paneBox = await page.locator("#cb-pane").boundingBox();
    expect(treeBox && paneBox && paneBox.x >= treeBox.x + treeBox.width - 1).toBe(true);
  });
});
