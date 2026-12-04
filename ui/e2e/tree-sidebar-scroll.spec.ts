import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Regression coverage for issue #153 (part 1): htmx boost used to swap the
// whole document on every navigation, which reset the code-browse tree
// sidebar's scroll position on every click. Since #156, code-browse
// navigation is scoped (hx-target/hx-select="#cb-pane" with an out-of-band
// #cb-sidebar refresh, see ui/views/tree.templ): the <aside> scroll
// container is never replaced, so its scrollTop survives navigation
// natively, with no capture/restore script.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, whose seed
// repo carries the nested tree this spec browses (README.md, src/foo.go,
// src/bar/baz.go, plus pad files so the sidebar overflows a short
// viewport). It fails when BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REV = process.env.TEST_TREE_REV ?? "main";

test.describe("code-browse tree sidebar scroll position", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context, page }) => {
    await signIn(context, BASE);
    // A short viewport reliably overflows the sidebar regardless of how
    // many rows the fixture repo happens to have.
    await page.setViewportSize({ width: 1280, height: 500 });
  });

  test("preserves sidebar scroll position across a boosted navigation", async ({ page }) => {
    // Start inside src/bar so the sidebar renders the src/bar/baz.go row
    // (children only render on the active path's ancestor chain).
    await page.goto(`${BASE}/${REPO}/tree/${REV}/src/bar`, { waitUntil: "domcontentloaded" });
    const aside = page.locator("[data-cb-tree]");
    await expect(aside).toBeVisible();

    // The fixture seeds 24 pad files precisely so this overflows a 500px
    // viewport. It used to be a one-shot read feeding test.skip(), which made
    // the worst outcome a silent pass: read the sidebar a beat before layout
    // settled and the whole regression check vanished from the report. Poll
    // for the overflow, and fail if it never arrives.
    await expect
      .poll(() => aside.evaluate((el) => el.scrollHeight > el.clientHeight), {
        message: "sidebar never overflowed the 500px viewport; the fixture rows are gone",
      })
      .toBe(true);

    // Set the offset and confirm it took: the browser clamps scrollTop to 0
    // while the content is still shorter than the box, and an unnoticed clamp
    // turns the final assertion into "the default is still the default".
    await aside.evaluate((el) => {
      el.scrollTop = 40;
    });
    await expect.poll(() => aside.evaluate((el) => el.scrollTop)).toBe(40);

    // dispatchEvent rather than click(): a real Playwright click scrolls the
    // target into view first, which moves the very scrollTop under test. The
    // boosted anchor's handler only needs a bubbling click event.
    await aside.locator('a[href$="src/bar/baz.go"]').dispatchEvent("click");
    await expect(page).toHaveURL(new RegExp(`/blob/${REV}/src/bar/baz\\.go$`));
    // The scoped swap replaces only #cb-pane, but htmx still lifts the
    // <title> out of the full response — pin that, since a stale title
    // would be the first casualty of hx-select misconfiguration.
    await expect(page).toHaveTitle(/src\/bar\/baz\.go/);
    // And the sidebar rows must have been refreshed out-of-band: the
    // active-path scope lives on #cb-sidebar, which only changes if the
    // hx-select-oob swap actually ran (scrollTop alone can't tell — it
    // would also survive a navigation that silently skipped the OOB).
    await expect(page.locator("#cb-sidebar")).toHaveAttribute(
      "data-cb-active-path",
      "src/bar/baz.go",
    );

    // The exact offset, not just "still scrolled": browser scroll anchoring
    // used to react to the OOB row-list swap by pinning scrollTop to the
    // bottom (max scroll is also > 0, which is why a looser assertion
    // missed it). The aside opts out via [overflow-anchor:none].
    //
    // Sampled across frames rather than polled. Scroll anchoring reacts after
    // the swap settles, and a poll stops at its first satisfying sample, which
    // can be taken before the reflow this test exists to catch. Every frame in
    // the window has to read 40.
    const offsets = await aside.evaluate(
      (el) =>
        new Promise<number[]>((resolve) => {
          const seen: number[] = [];
          const sample = () => {
            seen.push(el.scrollTop);
            if (seen.length < 12) requestAnimationFrame(sample);
            else resolve(seen);
          };
          requestAnimationFrame(sample);
        }),
    );
    expect(offsets, `scrollTop drifted after the swap: ${offsets.join(",")}`).toEqual(
      offsets.map(() => 40),
    );
  });
});
