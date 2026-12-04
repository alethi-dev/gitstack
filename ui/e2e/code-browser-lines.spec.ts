import { test, expect } from "@playwright/test";
import { requireEnv, requireServer, signIn } from "./harness";

// Selecting lines in the code browser (codebrowse.js): a #L<a>-L<b> link
// marks its range on load, clicking a line number selects that line,
// shift-click extends from it, and dragging down the numbers selects a
// range. Each selection rewrites the URL's hash in place, with the commit
// its lines count on (#L3@<commit>), and names itself on the header's
// permalink button. A link made on another commit is mapped to the page's,
// or, when its lines changed since, keeps them and says so.
// Runs against the in-process harness (ui/e2e/e2e_test.go), whose main has
// two commits: TEST_COMMIT_SHA, then a tip that edits a.go and leaves the
// 9-line src/reg/registry.go as it was.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REV = process.env.TEST_TREE_REV ?? "main";
const FILE = `${BASE}/${REPO}/blob/${REV}/src/reg/registry.go`;

// at matches the page's address ending in hash plus a commit.
const at = (hash: string, end = "$") => new RegExp(`${hash}@[0-9a-f]{12}${end}`);

type Page = import("@playwright/test").Page;

const num = (page: Page, n: number) =>
  page.locator(".c__blob-source .lntd:first-child .lnt").nth(n - 1);

// The selected line numbers, and how many code lines carry the band.
async function marked(page: Page) {
  return page.evaluate(() => ({
    nums: [...document.querySelectorAll(".lnt.is-line-sel")].map((e) =>
      Number(e.textContent?.trim()),
    ),
    code: document.querySelectorAll(".lntd:last-child .line.is-line-sel").length,
  }));
}

test.describe("code browser line selection", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("a range link marks the number and code of every line in it", async ({ page }) => {
    await page.goto(`${FILE}#L3-L5`, { waitUntil: "domcontentloaded" });
    await expect.poll(() => marked(page)).toEqual({ nums: [3, 4, 5], code: 3 });
    await expect(page.locator("[data-cb-permalink]")).toHaveAttribute(
      "aria-label",
      "Copy permalink to lines 3-5",
    );
  });

  test("click, shift-click and drag select lines and rewrite the hash", async ({ page }) => {
    await page.goto(FILE, { waitUntil: "domcontentloaded" });
    await expect(num(page, 1)).toBeVisible();
    const entries = await page.evaluate(() => history.length);

    await num(page, 3).click();
    await expect(page).toHaveURL(at("#L3"));
    expect(await marked(page)).toEqual({ nums: [3], code: 1 });

    await num(page, 5).click({ modifiers: ["Shift"] });
    await expect(page).toHaveURL(at("#L3-L5"));
    expect((await marked(page)).nums).toEqual([3, 4, 5]);

    // Drag from line 7 to line 9, ending over the code column.
    const from = (await num(page, 7).boundingBox())!;
    const to = (await num(page, 9).boundingBox())!;
    await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
    await page.mouse.down();
    await page.mouse.move(from.x + 300, to.y + to.height / 2, { steps: 6 });
    await page.mouse.up();
    await expect(page).toHaveURL(at("#L7-L9"));
    expect(await marked(page)).toEqual({ nums: [7, 8, 9], code: 3 });
    await expect(page.locator("[data-cb-permalink]")).toHaveAttribute(
      "aria-label",
      "Copy permalink to lines 7-9",
    );
    // The drag selects lines, not text.
    expect(await page.evaluate(() => String(window.getSelection()))).toBe("");

    // Selecting replaces the URL in place: Back still leaves the file.
    expect(await page.evaluate(() => history.length)).toBe(entries);
  });

  test("a link made on an older commit follows its lines to this one", async ({ page }) => {
    const old = requireEnv("TEST_COMMIT_SHA").slice(0, 12);
    // registry.go is the same on both commits: the lines map, and the
    // address now counts them on the page's commit.
    await page.goto(`${FILE}#L5-L7@${old}`, { waitUntil: "domcontentloaded" });
    await expect.poll(() => marked(page)).toEqual({ nums: [5, 6, 7], code: 3 });
    await expect(page).toHaveURL(at("#L5-L7"));
    expect(page.url()).not.toContain(old);
    const stale = page.locator("[data-cb-line-stale]");
    await expect(stale).toBeHidden();

    // a.go's line 3 was edited on the tip: the link keeps its own line
    // and commit, the line is marked changed, and the notice links to it
    // on the link's commit.
    const aGo = `${BASE}/${REPO}/blob/${REV}/a.go#L3@${old}`;
    await page.goto(aGo, { waitUntil: "domcontentloaded" });
    await expect.poll(() => marked(page)).toEqual({ nums: [3], code: 1 });
    expect(page.url()).toMatch(new RegExp(`#L3@${old}$`));
    await expect(stale).toBeVisible();
    await expect(stale).toContainText("This line changed since this link was made.");
    await expect(page.locator(".lnt.is-line-changed")).toHaveText(["3"]);
    await expect(page.locator(".lntd:last-child .line.is-line-changed")).toHaveCount(1);
    const original = stale.locator("[data-cb-line-stale-link]");
    await expect(original).toHaveAttribute("href", `/${REPO}/blob/${old}/a.go#L3`);
    // A range: the edited line is one of the two it lands on.
    await page.goto("about:blank");
    await page.goto(`${BASE}/${REPO}/blob/${REV}/a.go#L2-L3@${old}`, {
      waitUntil: "domcontentloaded",
    });
    await expect(stale).toContainText("1 of 2 lines changed since this link was made.");
    await expect.poll(() => marked(page)).toEqual({ nums: [2, 3], code: 2 });
    await expect(page.locator(".lnt.is-line-changed")).toHaveText(["3"]);
    await page.goto("about:blank");
    await page.goto(aGo, { waitUntil: "domcontentloaded" });

    // Dismissing it, or selecting other lines, puts it away.
    await stale.locator("[data-cb-line-stale-close]").click();
    await expect(stale).toBeHidden();
    await expect(page.locator(".is-line-changed")).toHaveCount(0);
    await page.goto("about:blank");
    await page.goto(aGo, { waitUntil: "domcontentloaded" });
    await expect(stale).toBeVisible();
    await num(page, 1).click();
    await expect(stale).toBeHidden();

    // View original opens the link's commit, its line selected.
    await page.goto("about:blank");
    await page.goto(aGo, { waitUntil: "domcontentloaded" });
    await original.click();
    await expect(page).toHaveURL(new RegExp(`/blob/${old}/a\\.go#L3`));
    await expect.poll(() => marked(page)).toEqual({ nums: [3], code: 1 });
    await expect(stale).toBeHidden();
  });

  test("a plain line link gains the page's commit", async ({ page }) => {
    await page.goto(`${FILE}#L4`, { waitUntil: "domcontentloaded" });
    await expect.poll(() => marked(page)).toEqual({ nums: [4], code: 1 });
    await expect(page).toHaveURL(at("#L4"));
  });

  test("clicking the one selected line, or Escape, clears the selection", async ({ page }) => {
    await page.goto(`${FILE}#L2-L4`, { waitUntil: "domcontentloaded" });
    await expect.poll(() => marked(page)).toEqual({ nums: [2, 3, 4], code: 3 });

    // A click inside a range narrows it to that line; a second clears it.
    await num(page, 3).click();
    await expect(page).toHaveURL(at("#L3"));
    await num(page, 3).click();
    await expect(page).toHaveURL(/registry\.go$/);
    expect(await marked(page)).toEqual({ nums: [], code: 0 });
    await expect(page.locator("[data-cb-permalink]")).toHaveAttribute(
      "aria-label",
      "Copy permalink",
    );

    await num(page, 6).click();
    await expect(page).toHaveURL(at("#L6"));
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(/registry\.go$/);
    expect(await marked(page)).toEqual({ nums: [], code: 0 });
  });
});
