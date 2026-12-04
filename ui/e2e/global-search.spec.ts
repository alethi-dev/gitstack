import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

test.describe("global search", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    const sid = requireEnv("TEST_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);
  });

  test("Ctrl+K opens the input, an R-id jumps to the review, and Escape closes", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const root = page.locator("[data-global-search]");
    const input = page.locator("[data-global-search-input]");

    await page.keyboard.press("Control+k");
    await expect(root).toHaveAttribute("data-open", "");
    await expect(input).toBeFocused();
    await expect(page.locator("[data-search-hint]")).toBeVisible();

    await input.pressSequentially(REVIEW.toLowerCase());
    const first = page.locator("[data-search-item]").first();
    await expect(first).toHaveAttribute("href", `/${REPO}/reviews/${REVIEW}`);
    await expect(first).toHaveAttribute("data-search-exact", "");
    await expect(first).toHaveAttribute("aria-selected", "true");

    await page.keyboard.press("Escape");
    await expect(root).not.toHaveAttribute("data-open", "");
    await expect(page.locator("[data-global-search-trigger]")).toBeFocused();

    // Reopen and follow the highlighted row with Enter: a boosted
    // navigation that lands on the review with a fresh, closed search.
    await page.keyboard.press("Control+k");
    await expect(first).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/${REPO}/reviews/${REVIEW}(/\\d+)?$`));
    await expect(page.locator("[data-global-search]")).not.toHaveAttribute("data-open", "");
  });

  test("an empty box lists the repos and reviews opened lately", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}`, { waitUntil: "domcontentloaded" });
    await page.goto(`${BASE}/settings`, { waitUntil: "domcontentloaded" });

    await page.keyboard.press("Control+k");
    const recent = page.locator('[data-search-item="recent"]');
    await expect(recent.first()).toHaveAttribute("href", `/${REPO}/reviews/${REVIEW}`);
    await expect(recent.first()).toHaveAttribute("aria-selected", "true");
    await expect(recent.nth(1)).toHaveAttribute("href", `/${REPO}`);

    // Enter opens the newest; on that review its own rows are left out.
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/${REPO}/reviews/${REVIEW}(/\\d+)?$`));
    await page.keyboard.press("Control+k");
    await expect(page.locator("[data-search-hint]")).toBeVisible();
    await expect(recent).toHaveCount(0);
  });

  test("Tab walks the rows like ArrowDown and Shift+Tab cycles the type chips", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const input = page.locator("[data-global-search-input]");
    await page.keyboard.press("Control+k");
    // Search starts in Everywhere, which still lists the page repo's
    // files: "src" matches the fixture's src/foo.go and src/bar/baz.go.
    const fileRow = page.locator('[data-search-item="file"]').first();
    await input.pressSequentially("src");
    await expect(fileRow).toHaveAttribute("href", new RegExp(`^/${REPO}/blob/[^/]+/src/`));
    // This repo (a click, since the scope switch has no key) keeps them.
    await page.locator('[data-search-scope="repo"]').click();
    await expect(fileRow).toBeVisible();
    await input.fill("");
    await expect(page.locator("[data-search-hint]")).toBeVisible();
    await input.focus();
    await input.pressSequentially("src");
    const rows = page.locator("[data-search-item]");
    await expect(rows.nth(1)).toBeVisible();
    await expect(rows.first()).toHaveAttribute("aria-selected", "true");
    const count = await rows.count();

    await page.keyboard.press("Tab");
    await expect(input).toBeFocused();
    await expect(rows.nth(1)).toHaveAttribute("aria-selected", "true");
    await expect(rows.first()).toHaveAttribute("aria-selected", "false");
    await expect(input).toHaveAttribute(
      "aria-activedescendant",
      (await rows.nth(1).getAttribute("id"))!,
    );

    // Tab wraps from the last row back to the first, as ArrowDown does.
    for (let i = 1; i < count; i++) await page.keyboard.press("Tab");
    await expect(rows.first()).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("ArrowUp");
    await expect(rows.nth(count - 1)).toHaveAttribute("aria-selected", "true");

    // Shift+Tab moves the type filter: All, then Reviews, then Commits,
    // and focus stays.
    const chip = (kind: string) => page.locator(`[data-search-kind="${kind}"]`);
    await expect(chip("all")).toHaveAttribute("aria-pressed", "true");
    await page.keyboard.press("Shift+Tab");
    await expect(chip("reviews")).toHaveAttribute("aria-pressed", "true");
    await expect(chip("all")).toHaveAttribute("aria-pressed", "false");
    await expect(input).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(chip("commits")).toHaveAttribute("aria-pressed", "true");

    // Shift+Tab never touches the scope switch, which is pointer-only: it
    // is still on the This repo the test clicked.
    await expect(page.locator('[data-search-scope="repo"]')).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  test("a commit SHA finds the commit, and the Commits chip keeps it", async ({ page }) => {
    const sha = requireEnv("TEST_COMMIT_SHA");
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const input = page.locator("[data-global-search-input]");
    await page.keyboard.press("Control+k");
    await input.pressSequentially(sha.slice(0, 7));
    const commit = page.locator('[data-search-item="commit"]').first();
    await expect(commit).toHaveAttribute("href", `/${REPO}/commit/${sha}`);
    await expect(commit).toHaveAttribute("aria-selected", "true");
    await expect(commit.locator("mark")).toHaveText(sha.slice(0, 7));
    await expect(commit.locator("[data-search-commit-meta]")).toContainText(REPO);

    // The chip re-runs the search; check the rows it brings back, not the
    // All rows still on screen until they land.
    const refreshed = page.waitForResponse(/\/-\/nav\/search\?.*kind=commits/);
    await page.locator('[data-search-kind="commits"]').click();
    await expect(page.locator('[data-search-kind="commits"]')).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await refreshed;
    await expect(commit).toHaveAttribute("href", `/${REPO}/commit/${sha}`);
    await expect(commit).toHaveAttribute("aria-selected", "true");
    await input.focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/${REPO}/commit/${sha}$`));
  });

  test("a row opened while a search is in flight still lands on its URL", async ({ page }) => {
    const sha = requireEnv("TEST_COMMIT_SHA");
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const input = page.locator("[data-global-search-input]");
    await page.keyboard.press("Control+k");
    await input.pressSequentially(sha.slice(0, 7));
    const commit = page.locator('[data-search-item="commit"]').first();
    await expect(commit).toHaveAttribute("aria-selected", "true");

    // Hold the Commits chip's re-search at the network, click the row
    // while it is pending (Enter would wait for the new rows), then answer
    // the search before the commit page. The late rows must not detach
    // the opened one: htmx pushes a boosted link's URL only while the link
    // is still in the page.
    const search = /\/-\/nav\/search\?.*kind=commits/;
    let releaseSearch!: () => void;
    const searchHeld = new Promise<void>((resolve) => (releaseSearch = resolve));
    let searchAnswered!: () => void;
    const searchDone = new Promise<void>((resolve) => (searchAnswered = resolve));
    await page.route(search, async (route) => {
      await searchHeld;
      // The page may have aborted it already; then no one is listening.
      await route.fulfill({ response: await route.fetch() }).catch(() => {});
      searchAnswered();
    });
    await page.route(new RegExp(`/${REPO}/commit/${sha}$`), async (route) => {
      releaseSearch();
      await searchDone;
      await route.continue();
    });
    const pending = page.waitForRequest(search);
    await page.locator('[data-search-kind="commits"]').click();
    await pending;
    await commit.click();
    await expect(page).toHaveURL(new RegExp(`/${REPO}/commit/${sha}$`));
    await expect(page.locator("[data-global-search]")).not.toHaveAttribute("data-open", "");
  });

  test("Enter pressed before the rows catch up opens a match for what was typed", async ({
    page,
  }) => {
    const sha = requireEnv("TEST_COMMIT_SHA");
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const input = page.locator("[data-global-search-input]");
    await page.keyboard.press("Control+k");
    await input.pressSequentially("src");
    await expect(page.locator('[data-search-item="file"]').first()).toHaveAttribute(
      "aria-selected",
      "true",
    );

    // Replace the query and press Enter at once, while the file rows for
    // "src" are still on screen: Enter waits for the SHA's rows.
    await input.selectText();
    await input.pressSequentially(sha.slice(0, 7));
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/${REPO}/commit/${sha}$`));
  });

  test("on a repo page, All adds the repo's symbols and code lines", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const input = page.locator("[data-global-search-input]");
    await page.keyboard.press("Control+k");
    // The fixture's src/foo.go declares `func Foo() string` on line 3.
    await input.pressSequentially("Foo()");
    const symbol = page.locator('[data-search-item="symbol"]');
    await expect(page.locator('[data-search-item="code"]').first()).toBeVisible();
    await expect(page.locator('[data-search-item="code"] mark').first()).toHaveText("Foo()");
    await expect(page.locator("[data-search-code-all]")).toContainText(
      "All 1 code match in 1 file",
    );
    // A symbol query names the declaration itself.
    await input.fill("foo");
    await expect(symbol.first()).toHaveAttribute("href", `/${REPO}/blob/main/src/foo.go#L3`);
    await expect(symbol.first().locator("[data-symbol-kind]")).toHaveText("f");
    // One letter is too short for code search.
    await input.fill("f");
    await expect(page.locator("[data-search-code-all]")).toHaveCount(0);
  });

  test("the code matches view: options, preview, keys, and back", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const root = page.locator("[data-global-search]");
    const input = page.locator("[data-global-search-input]");
    const view = page.locator("[data-global-search-code]");
    const items = page.locator("[data-code-item]");
    const location = page.locator("[data-preview-location]");
    await page.keyboard.press("Control+k");
    await input.pressSequentially("Foo");
    await expect(page.locator("[data-search-code-all]")).toBeVisible();

    // Cmd/Ctrl+Enter from the quick list opens every code match, the
    // first one highlighted and previewed.
    await page.keyboard.press("Control+Enter");
    await expect(root).toHaveAttribute("data-code", "");
    await expect(view).toBeVisible();
    await expect(page.locator("[data-global-search-results]")).toBeHidden();
    await expect(input).toBeFocused();
    await expect(items.first()).toHaveAttribute("aria-selected", "true");
    await expect(items.first()).toHaveAttribute("href", `/${REPO}/blob/main/src/foo.go#L1`);
    await expect(location).toContainText("src/foo.go:1");

    // The arrow keys move the highlight and the preview follows, naming
    // the enclosing declaration.
    await page.keyboard.press("ArrowDown");
    await expect(items.nth(1)).toHaveAttribute("aria-selected", "true");
    await expect(location).toContainText("src/foo.go:3");
    await expect(page.locator("[data-preview-func]")).toContainText("Foo");
    await expect(page.locator("[data-preview-current] mark").first()).toHaveText("Foo");

    // Match case narrows to the declaration line; the count follows.
    await page.locator('[data-code-toggle="case"]').click();
    await expect(page.locator('[data-code-toggle="case"]')).toHaveAttribute("aria-pressed", "true");
    await expect(items).toHaveCount(1);
    await expect(page.locator("#global-search-code-count")).toHaveText("1 match in 1 file");
    await expect(input).toBeFocused();

    // A path filter that excludes the file leaves nothing.
    await page.locator("[data-code-paths]").fill("-src/**");
    await expect(page.locator("[data-code-empty]")).toBeVisible();
    await page.locator("[data-code-paths]").fill("");
    await expect(items).toHaveCount(1);

    // Escape steps back to the quick list, still open, query kept.
    await input.focus();
    await page.keyboard.press("Escape");
    await expect(root).not.toHaveAttribute("data-code", "");
    await expect(root).toHaveAttribute("data-open", "");
    await expect(input).toHaveValue("Foo");
    await expect(page.locator("[data-search-code-all]")).toBeVisible();

    // The "All N code matches" row opens the view again, and Enter opens
    // the highlighted match at its line.
    await page.locator("[data-search-code-all]").click();
    await expect(items.first()).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/${REPO}/blob/main/src/foo\\.go#L3(@[0-9a-f]{12})?$`));
    await expect(root).not.toHaveAttribute("data-open", "");
  });
});
