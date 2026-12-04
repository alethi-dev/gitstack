import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Click a name in the code browser's source for its references: the rail's
// References tab lists the definition and uses (from /-/references), a
// result in another file opens it with the panel carried over, Escape goes
// back to the outline, and Cmd/Ctrl-click jumps straight to the
// definition. Runs against the in-process harness (ui/e2e/e2e_test.go),
// whose seed has src/bar/qux.go calling Baz, declared in src/bar/baz.go,
// and using its own parameter n.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REV = process.env.TEST_TREE_REV ?? "main";

type Page = import("@playwright/test").Page;

// The first whole-word occurrence of word in the source column (or on one
// 1-based line of it), as a point to click.
async function wordPoint(page: Page, word: string, line = 0) {
  const point = await page.evaluate(
    ({ word, line }) => {
      const code = line
        ? document.querySelectorAll(".lntd:last-child .line")[line - 1]
        : document.querySelector(".lntd:last-child code");
      if (!code) return null;
      const walker = document.createTreeWalker(code, NodeFilter.SHOW_TEXT);
      for (let n = walker.nextNode(); n; n = walker.nextNode()) {
        const text = n.nodeValue ?? "";
        const re = new RegExp(`\\b${word}\\b`, "g");
        let m: RegExpExecArray | null;
        while ((m = re.exec(text))) {
          const r = document.createRange();
          r.setStart(n, m.index + 1);
          r.setEnd(n, m.index + 2);
          const b = r.getBoundingClientRect();
          return { x: b.left + b.width / 2, y: b.top + b.height / 2 };
        }
      }
      return null;
    },
    { word, line },
  );
  expect(point, `no "${word}" in the source`).not.toBeNull();
  return point!;
}

test.describe("code browser references", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context, page }) => {
    await signIn(context, BASE);
    // Wide enough that the rail is docked beside the source.
    await page.setViewportSize({ width: 1440, height: 800 });
  });

  test("clicking a name lists its references and follows them", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const refsTab = page.locator('[data-cb-rail-tab="refs"]');
    const panel = page.locator("[data-cb-refs]");
    // The tab is there from the start; before a lookup it holds a hint.
    await expect(refsTab).toHaveAttribute("aria-selected", "false");
    await refsTab.click();
    await expect(page.locator("[data-cb-refs-hint]")).toBeVisible();
    await expect(page.locator("[data-cb-refs-close]")).toBeHidden();

    const p = await wordPoint(page, "Baz");
    await page.mouse.click(p.x, p.y);
    await expect(refsTab).toHaveAttribute("aria-selected", "true");
    await expect(panel).toBeVisible();
    await expect(page.locator("[data-cb-refs-hint]")).toBeHidden();
    await expect(page.locator("[data-cb-refs-name]")).toHaveText("Baz");
    await expect(page.locator("[data-cb-refs-summary]")).toHaveText(
      "1 definition, 1 use in 1 file",
    );
    const def = panel.locator(".c__cb-refs-def");
    await expect(def).toHaveAttribute("href", `/${REPO}/blob/${REV}/src/bar/baz.go#L3`);
    await expect(def.locator(".c__cb-refs-hit")).toHaveText("Baz");
    // The use is this file's own line 3: an in-place jump, marked "here".
    const use = panel.locator("[data-cb-ref-line]");
    await expect(use).toHaveAttribute("href", "#L4");
    await expect(use).toHaveAttribute("aria-current", "true");
    await expect(page.locator("[data-cb-refs-sha]")).toHaveText(/^[0-9a-f]{7}$/);

    // The definition is in another file: a scoped swap to it at its line,
    // with the panel carried over.
    await def.click();
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/src/bar/baz\\.go#L3(@[0-9a-f]{12})?$`));
    await expect(page.locator("#cb-sidebar")).toHaveAttribute(
      "data-cb-active-path",
      "src/bar/baz.go",
    );
    await expect(refsTab).toHaveAttribute("aria-selected", "true");
    await expect(page.locator("[data-cb-refs-name]")).toHaveText("Baz");

    // Escape goes back to the outline.
    await page.keyboard.press("Escape");
    await expect(page.locator('[data-cb-rail-tab="outline"]')).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(panel).toBeHidden();
    await expect(page.locator("[data-cb-outline]")).toBeVisible();
  });

  test("Cmd/Ctrl-click jumps to the definition", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "Baz");
    await page.keyboard.down("ControlOrMeta");
    await page.mouse.click(p.x, p.y);
    await page.keyboard.up("ControlOrMeta");
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/src/bar/baz\\.go#L3(@[0-9a-f]{12})?$`));
    await expect(page.locator('[data-cb-rail-tab="refs"]')).toHaveAttribute(
      "aria-selected",
      "false",
    );
    // A definition in another file opens through the same scoped swap as
    // a tree click: still exactly one file tree and one pane.
    await expect(page.locator("[data-cb-tree]")).toHaveCount(1);
    await expect(page.locator("#cb-pane")).toHaveCount(1);
    await expect(page.locator("#cb-sidebar")).toHaveAttribute(
      "data-cb-active-path",
      "src/bar/baz.go",
    );

    // The jump is history: the header's Back returns to qux.go, and
    // Forward goes to the definition again.
    const back = page.locator("[data-cb-back]");
    const forward = page.locator("[data-cb-forward]");
    await expect(back).toBeEnabled();
    await expect(forward).toBeDisabled();
    await back.click();
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/src/bar/qux\\.go$`));
    await expect(page.locator("[data-cb-forward]")).toBeEnabled();
    await page.locator("[data-cb-forward]").click();
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/src/bar/baz\\.go#L3(@[0-9a-f]{12})?$`));
  });

  test("a parameter resolves to its function's signature", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "n", 4);
    await page.mouse.click(p.x, p.y);
    const def = page.locator("[data-cb-refs] .c__cb-refs-def");
    await expect(def).toHaveCount(1);
    await expect(def).toHaveAttribute("href", "#L3");
    await expect(def.locator(".c__cb-refs-kind")).toHaveText("local");
    // The definition line keeps its syntax colors.
    await expect(def.locator(".c__cb-refs-code .ts-keyword").first()).toHaveText("func");
  });

  test("a result line follows the side panel's width", async ({ page }) => {
    // The method's name sits far along its definition line (a long
    // receiver). In the 280px panel the text before it folds into a
    // left-edge ellipsis so the name stays in view; maximized, the whole
    // line shows.
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/reg/registry.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "Lookup", 8);
    await page.mouse.click(p.x, p.y);
    const code = page.locator("[data-cb-refs] .c__cb-refs-def .c__cb-refs-code");
    await expect(code).toHaveText(
      'func (c *widgetRegistryController) Lookup(key string) bool { return key != "" }',
    );
    const cut = (selector: string) =>
      code.locator(selector).evaluate((el) => el.scrollWidth > el.clientWidth);
    await expect.poll(() => cut(".c__cb-line-lead")).toBe(true);
    await expect(code.locator(".c__cb-refs-hit")).toBeInViewport();
    await page.locator("[data-cb-rail-max]").click();
    await expect.poll(() => cut(".c__cb-line-lead")).toBe(false);
    await expect.poll(() => cut(".c__cb-line-rest")).toBe(false);
  });

  test("resting on a name shows its definition in a card", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "Baz");
    await page.mouse.move(p.x, p.y);
    const card = page.locator(".c__cb-hover");
    await expect(card).toBeVisible();
    await expect(card.locator(".c__cb-hover-code")).toHaveText("func Baz() int { return 42 }");
    await expect(card.locator(".c__cb-hover-where .c__cb-path-base")).toHaveText("baz.go:3");
    await expect(card.locator(".c__cb-hover-where")).toHaveAttribute("title", "src/bar/baz.go");
    await page.mouse.move(5, 5);
    await expect(card).toBeHidden();
  });

  test("a late load elsewhere on the page leaves the card alone", async ({ page }) => {
    // The last-change bar loads after the page; hold it until the pointer
    // rests on a name, so its swap lands while the card is armed.
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    await page.route("**/-/last-change?**", async (route) => {
      await held;
      await route.continue();
    });
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "Baz");
    await page.mouse.move(p.x, p.y);
    const swapped = page.waitForEvent("requestfinished", (r) =>
      r.url().includes("/-/last-change?"),
    );
    release();
    await swapped;
    await expect(page.locator(".c__cb-hover")).toBeVisible();
  });

  test("a busy search engine says so and offers a retry", async ({ page }) => {
    let calls = 0;
    await page.route("**/-/references?**", (route) => {
      calls++;
      return route.fulfill({
        status: 503,
        headers: { "Retry-After": "1", "Content-Type": "application/json" },
        body: '{"error":"search is busy; try again"}',
      });
    });
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "Baz");
    await page.mouse.click(p.x, p.y);
    const panel = page.locator("[data-cb-refs]");
    await expect(panel.locator(".c__cb-refs-note")).toHaveText(
      "Search is busy right now. Try again in a moment.",
    );
    await panel.locator(".c__cb-refs-retry").click();
    await expect.poll(() => calls).toBe(2);
  });

  test("keywords are not names", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const p = await wordPoint(page, "return");
    await page.mouse.click(p.x, p.y);
    await expect(page.locator('[data-cb-rail-tab="refs"]')).toHaveAttribute(
      "aria-selected",
      "false",
    );
  });

  test("the side panel resizes, maximizes and folds, and remembers", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const rail = page.locator("[data-cb-rail]");
    const handle = page.locator("[data-cb-rail-handle]");
    const width = async () => Math.round((await rail.boundingBox())!.width);
    await expect.poll(width).toBe(280);
    // The separator is keyboard-operable: Left widens the panel.
    await handle.focus();
    await page.keyboard.press("ArrowLeft");
    await expect(handle).toHaveAttribute("aria-valuenow", "296");
    await expect.poll(width).toBe(296);
    // Maximize leaves the source a strip; the button becomes Restore.
    const max = page.locator("[data-cb-rail-max]");
    await max.click();
    await expect(max).toHaveAttribute("aria-label", "Restore side panel");
    await expect.poll(width).toBeGreaterThan(700);
    await max.click();
    await expect.poll(width).toBe(296);
    // Folding leaves the tab strip, which survives a reload and reopens.
    await page.locator("[data-cb-rail-fold]").click();
    await expect.poll(width).toBe(36);
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect.poll(width).toBe(36);
    // The server paints it folded from the cookie, before any script runs.
    const html = await (await page.request.get(page.url())).text();
    expect(html).toMatch(/<html[^>]*data-cb-rail-min/);
    await page.locator('[data-cb-rail-open="outline"]').click();
    await expect.poll(width).toBe(296);
    await expect(page.locator("[data-cb-outline]")).toBeVisible();
  });

  test("the file tree resizes, maximizes and folds, and remembers", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    const tree = page.locator("[data-cb-tree-panel]");
    const handle = page.locator("[data-cb-tree-handle]");
    const width = async () => Math.round((await tree.boundingBox())!.width);
    await expect.poll(width).toBe(272);
    // The handle sits on the tree's right edge, so Right widens it.
    await handle.focus();
    await page.keyboard.press("ArrowRight");
    await expect(handle).toHaveAttribute("aria-valuenow", "288");
    await expect.poll(width).toBe(288);
    const max = page.locator("[data-cb-tree-max]");
    await max.click();
    await expect(max).toHaveAttribute("aria-label", "Restore file tree");
    await expect.poll(width).toBeGreaterThan(500);
    await max.click();
    await expect.poll(width).toBe(288);
    // Folding leaves a strip, which survives a reload and reopens.
    await page.locator("[data-cb-tree-fold]").click();
    await expect.poll(width).toBe(36);
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect.poll(width).toBe(36);
    // The server paints it folded from the cookie, before any script runs.
    const html = await (await page.request.get(page.url())).text();
    expect(html).toMatch(/<html[^>]*data-cb-tree-min/);
    await page.locator("[data-cb-tree-open]").click();
    await expect.poll(width).toBe(288);
    await expect(page.locator("#cb-sidebar")).toBeVisible();
  });

  test("a path too long for the header folds its folders into a menu", async ({ page }) => {
    await page.setViewportSize({ width: 1600, height: 700 });
    const crumbs = page.locator("[data-cb-crumbs]");
    const more = crumbs.locator("[data-cb-crumb-more]");
    const current = crumbs.locator('[aria-current="page"]');
    // A short path fits: nothing folds.
    await page.goto(`${BASE}/${REPO}/blob/${REV}/src/bar/qux.go`, {
      waitUntil: "domcontentloaded",
    });
    await expect(current).toHaveText("qux.go");
    await expect(more).toBeHidden();
    // A deep one folds its outer folders into the menu, keeps the nearest
    // ones, and the full path is the tooltip.
    const dir = "deep/one/two/three/four/five/six/seven";
    const file = "crowded_header.txt";
    await page.setViewportSize({ width: 1280, height: 700 });
    await page.goto(`${BASE}/${REPO}/blob/${REV}/${dir}/${file}`, {
      waitUntil: "domcontentloaded",
    });
    await expect(more).toBeVisible();
    await expect(crumbs).toHaveAttribute("title", new RegExp(`/${dir}/${file}$`));
    await expect(crumbs.locator("[data-cb-crumb]").filter({ hasText: "seven" })).toBeVisible();
    await expect(crumbs.locator("[data-cb-crumb]").filter({ hasText: /^\/\s*deep$/ })).toBeHidden();
    // Nothing left in view is truncated, short of the file name itself.
    const cut = await crumbs.evaluate((nav) =>
      Array.from(nav.querySelectorAll("[data-cb-crumb]:not([hidden]) [data-cb-crumb-label]"))
        .filter((l) => l.scrollWidth > l.clientWidth + 1)
        .map((l) => l.textContent),
    );
    expect(cut).toEqual([]);
    // The menu lists what folded, and its links browse within the pane.
    await more.locator("summary").click();
    const deep = more.locator("[data-cb-crumb-item]:not([hidden])").filter({ hasText: /^deep$/ });
    await expect(deep).toBeVisible();
    await deep.click();
    await expect(page).toHaveURL(new RegExp(`/tree/${REV}/deep$`));
    await expect(page.locator("main aside #cb-sidebar")).toHaveCount(1);
  });
});
