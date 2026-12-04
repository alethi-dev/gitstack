import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Regression coverage for issue #153 (part 2): the code-browse tree
// sidebar had no client-side expand/collapse state at all — a directory's
// "expanded" glyph was purely derived from whether it was an ancestor of
// the current path, and clicking it just navigated. Fixed by giving
// already-expanded directory rows a real disclosure toggle (separate hit
// area from the name link) in ui/views/tree.templ, backed by an in-memory
// collapsed-paths Set in ui/static/shell.js (gsToggleTreeFolder /
// gsApplyTreeCollapse) that hides/shows already-rendered rows by
// data-cb-path prefix. Since then, clicking an expanded folder's *name*
// also collapses it (a capture-phase handler in shell.js beats the
// boosted anchor); the name only navigates while the folder is collapsed.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, whose seed
// repo carries the nested tree this spec browses (README.md, src/foo.go,
// src/bar/baz.go). It fails when BASE_URL is unreachable, like the other
// specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REV = process.env.TEST_TREE_REV ?? "main";

type Page = import("@playwright/test").Page;

// "The URL did not change" is not evidence that a click did not navigate: a
// boosted navigation is asynchronous, so toHaveURL can simply be reading the
// old value. Count htmx requests instead. htmx fires beforeRequest
// synchronously inside the click dispatch, so a request the capture-phase
// collapse handler was supposed to suppress is already recorded by the time
// click() returns.
async function watchNavigations(page: Page) {
  await page.evaluate(() => {
    const w = window as unknown as { __gsNav?: string[] };
    w.__gsNav = [];
    document.addEventListener("htmx:beforeRequest", (e) => {
      const detail = (e as CustomEvent<{ pathInfo?: { requestPath?: string } }>).detail;
      w.__gsNav!.push(detail?.pathInfo?.requestPath ?? "?");
    });
  });
}

function navigations(page: Page): Promise<string[]> {
  return page.evaluate(() => (window as unknown as { __gsNav?: string[] }).__gsNav ?? []);
}

// A row that is present but hidden. toBeHidden() alone is also satisfied by a
// row that is not in the DOM at all, which is exactly the state the sidebar
// passes through during an out-of-band swap.
async function expectHiddenRow(page: Page, path: string) {
  const row = page.locator(`[data-cb-row][data-cb-path="${path}"]`);
  await expect(row).toHaveCount(1);
  await expect(row).toBeHidden();
}

test.describe("code-browse tree sidebar folder collapse", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("collapsing a folder hides its children without navigating away", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src`, { waitUntil: "domcontentloaded" });

    const toggle = page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]');
    const child = page.locator('[data-cb-row][data-cb-path="src/bar"]');
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(child).toBeVisible();

    await watchNavigations(page);
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expectHiddenRow(page, "src/bar");
    // Collapsing is sidebar-only bookkeeping; the main panel doesn't move.
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/src$`));
    expect(await navigations(page)).toEqual([]);

    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(child).toBeVisible();
  });

  test("clicking an expanded folder's name collapses it instead of navigating", async ({
    page,
  }) => {
    // Only expanded rows split into toggle + name link (a collapsed dir is
    // one plain <a> row), so start deep enough that "src" is expanded.
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src/bar`, { waitUntil: "domcontentloaded" });

    const toggle = page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]');
    const name = page.locator('[data-cb-row][data-cb-path="src"] a');
    await expect(toggle).toHaveAttribute("aria-expanded", "true");

    // Name click behaves like the chevron while the folder is expanded:
    // collapse in place, no navigation.
    await watchNavigations(page);
    await name.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expectHiddenRow(page, "src/bar");
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/src/bar$`));
    expect(await navigations(page)).toEqual([]);

    // Once collapsed, the name is a real link again: clicking navigates
    // into the folder, which re-expands it via the active path.
    await name.click();
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/src$`));
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator('[data-cb-row][data-cb-path="src/bar"]')).toBeVisible();
    // Positive control for the empty-list assertion above: the same watcher is
    // still installed (a scoped swap leaves document listeners alone), and this
    // click is supposed to navigate, so it must show up.
    expect(await navigations(page)).not.toEqual([]);
  });

  test("navigating into a collapsed folder re-expands it so the active row is visible", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src`, { waitUntil: "domcontentloaded" });
    await page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]').click();
    await expectHiddenRow(page, "src/bar");

    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/baz.go`, {
      waitUntil: "domcontentloaded",
    });

    await expect(
      page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]'),
    ).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator('[data-cb-row][data-cb-path="src/bar/baz.go"]')).toBeVisible();
  });

  test("folders stay expanded when navigating elsewhere", async ({ page }) => {
    // Browsing into src/bar expands src and src/bar; shell.js remembers
    // them and replays the set as X-Cb-Expanded on the next scoped
    // navigation, so the re-rendered sidebar keeps both open even though
    // README.md's active-path chain wouldn't expand them by itself.
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src/bar`, { waitUntil: "domcontentloaded" });
    await page.locator('[data-cb-row][data-cb-path="README.md"]').click();
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/README\\.md$`));

    await expect(
      page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]'),
    ).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator('[data-cb-row][data-cb-path="src/bar/baz.go"]')).toBeVisible();
  });

  test("collapse state survives a scoped swap and is pruned when navigating back in", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src`, { waitUntil: "domcontentloaded" });

    const toggle = page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]');
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await toggle.click();
    await expectHiddenRow(page, "src/bar");

    // Boosted sidebar click: a scoped swap (#cb-pane + OOB sidebar refresh),
    // not a full document load, so the in-memory collapsed set survives it.
    await page.locator('[data-cb-row][data-cb-path="README.md"]').click();
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/README\\.md$`));
    // Wait for the out-of-band sidebar swap to land before counting rows.
    // Mid-swap the sidebar is briefly absent, and a sidebar that is not in the
    // DOM satisfies all three counts below by having nothing in it.
    await expect(page.locator("#cb-sidebar")).toHaveAttribute("data-cb-active-path", "README.md");
    // src is off the active path now: one plain unexpanded row, no toggle,
    // children not rendered.
    await expect(page.locator('[data-cb-row][data-cb-path="src"]')).toHaveCount(1);
    await expect(page.locator('[data-cb-row][data-cb-path="src"] [data-cb-toggle]')).toHaveCount(0);
    await expect(page.locator('[data-cb-row][data-cb-path="src/bar"]')).toHaveCount(0);

    // Navigating back into src is another scoped swap; the prune must drop
    // "src" from the collapsed set, or reapplying collapse state would hide
    // the freshly server-rendered children again.
    await page.locator('[data-cb-row][data-cb-path="src"]').click();
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/src$`));
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator('[data-cb-row][data-cb-path="src/bar"]')).toBeVisible();
  });
});
