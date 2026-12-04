import { expect, test, type Page } from "@playwright/test";
import { requireServer } from "./harness";

// The homepage hero's review replica (ui/views/site_home.templ,
// ui/widgets/home-review). Every page shares app.css, so another
// component's global class can restyle it without touching homepage
// code: the contribution chart's bare `.cc` card once boxed every diff
// line and set it in the sans font. The style checks pin what a diff
// line must look like; the screenshot catches any other leak. Runs
// against the in-process server from e2e_test.go; /marketing serves the
// homepage signed in or not.

const BASE = process.env.BASE_URL ?? "";

test.beforeAll(async ({ request }) => {
  await requireServer(request, BASE, "BASE_URL");
});

async function gotoHero(page: Page) {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${BASE}/marketing`);
  await expect(page.locator('[data-widget="home-review"][data-widget-mounted]')).toBeAttached();
  await page.evaluate(() => document.fonts.ready);
}

// Each diff cell in the hero, as the styles that make it a code line,
// and whether it is a split diff's left side (its grid's second cell).
async function cellStyles(page: Page) {
  return page.locator(".hm-rp .hm-code .cc").evaluateAll((cells) =>
    cells.map((c) => {
      const s = getComputedStyle(c);
      return {
        left: c.matches(":nth-child(2)"),
        style: {
          border: [
            s.borderTopWidth,
            s.borderRightWidth,
            s.borderBottomWidth,
            s.borderLeftWidth,
          ].join(" "),
          radius: s.borderRadius,
          mono: s.fontFamily.includes("Mono"),
        },
      };
    }),
  );
}

test.describe("homepage hero review", () => {
  for (const layout of ["unified", "split"] as const) {
    test(`${layout} diff lines are plain mono rows`, async ({ page }) => {
      await gotoHero(page);
      if (layout === "split") {
        await page.locator(".hm-rp").getByRole("button", { name: "Side-by-side diff" }).click();
        await expect(page.locator(".hm-rp .hm-code.is-split")).toBeVisible();
      }
      const cells = await cellStyles(page);
      expect(cells.length).toBeGreaterThan(10);
      for (const [i, { left, style }] of cells.entries()) {
        // A split diff's left side carries the rule between the two sides.
        const right = layout === "split" && left ? "1px" : "0px";
        expect(style, `diff cell ${i}`).toEqual({
          border: `0px ${right} 0px 0px`,
          radius: "0px",
          mono: true,
        });
      }
    });
  }

  // Font rendering differs by OS, so the saved image is a macOS capture
  // and only macOS compares against it (`mage ui e2e` before landing; CI
  // runs on Linux and keeps the style checks above). After an intended
  // change to the hero, delete
  // site-home.spec.ts-snapshots/home-hero-review-chromium-darwin.png and
  // rerun `mage ui e2e`: Playwright writes a missing baseline (failing that
  // one run), and the next run compares against it.
  test("matches its screenshot", async ({ page }) => {
    test.skip(process.platform !== "darwin", "baseline is a macOS capture");
    await gotoHero(page);
    await expect(page.locator(".hm-rp")).toHaveScreenshot("home-hero-review.png", {
      maxDiffPixelRatio: 0.01,
    });
  });
});
