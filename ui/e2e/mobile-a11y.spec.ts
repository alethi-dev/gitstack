import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";
import AxeBuilder from "@axe-core/playwright";

// Mobile overflow and accessibility coverage: core pages must not scroll
// horizontally at phone and tablet widths (horizontal scrolling belongs only
// inside code/diff containers), and axe must not find serious/critical WCAG
// A/AA violations in either theme.
//
// Runs against the in-process daemon from e2e_test.go, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";
const NS = REPO.split("/")[0];

// /login is absent (the harness runs without dev-auth, so that route 404s
// and axe would grade Chrome's synthesized error page instead of ours), and
// so is the namespace page (it needs identity wiring the harness doesn't
// seed and 500s). Both are covered by the ui/views goldens instead.
const PAGES = [
  `/${REPO}`,
  `/${REPO}/branches/feat`,
  `/${REPO}/reviews/${REVIEW}/1`,
  "/_feedback/board",
];

type Page = import("@playwright/test").Page;

// The review page keeps a live-patchset connection open, so "networkidle"
// never fires. "load" is not enough either: Solid islands mount from dynamic
// imports after it, and the diff island then fetches and renders its hunks,
// both of which move layout. Waiting a fixed 250ms covered neither reliably,
// and on an unhydrated page axe grades server markup that no user ever sees.
//
// Gate on the real signals instead: every declared island carries the
// bootstrap's data-widget-mounted once it is live, and the diff island has a
// rendered .diff-table once its first file arrives. Pages with no islands
// settle immediately.
async function open(page: Page, path: string) {
  const resp = await page.goto(BASE + path, { waitUntil: "load" });
  expect(resp?.ok(), `${path} returned ${resp?.status()}`).toBeTruthy();
  await hydrated(page);
}

async function hydrated(page: Page) {
  await page.waitForFunction(() =>
    Array.from(document.querySelectorAll("[data-widget]")).every((el) =>
      el.hasAttribute("data-widget-mounted"),
    ),
  );
  if ((await page.locator('[data-testid="diff-viewer"]').count()) > 0) {
    await expect(page.locator(".diff-table").first()).toBeVisible();
  }
}

// The widest the document gets over a short window after hydration, rather
// than one sample. A single reading can land before the last reflow, and a
// retrying expect is no help for an upper bound: it would accept the first
// sample under the limit and never see a later one that blows past it.
function widestDocument(page: Page): Promise<{ scrollWidth: number; innerWidth: number }> {
  return page.evaluate(
    () =>
      new Promise<{ scrollWidth: number; innerWidth: number }>((resolve) => {
        let worst = 0;
        let frames = 0;
        const sample = () => {
          worst = Math.max(worst, document.documentElement.scrollWidth);
          if (++frames < 12) requestAnimationFrame(sample);
          else resolve({ scrollWidth: worst, innerWidth: window.innerWidth });
        };
        requestAnimationFrame(sample);
      }),
  );
}

test.describe("mobile overflow + axe", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  for (const width of [390, 768]) {
    test(`no document-level horizontal overflow at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 844 });
      for (const path of PAGES) {
        await open(page, path);
        const m = await widestDocument(page);
        expect(
          m.scrollWidth,
          `${path} overflows: ${m.scrollWidth} > ${m.innerWidth}`,
        ).toBeLessThanOrEqual(m.innerWidth);
      }
    });
  }

  for (const theme of ["dark", "light"]) {
    test(`axe finds no serious violations (${theme} theme)`, async ({ page, context }) => {
      await context.addCookies([{ name: "gs_theme", value: theme, url: BASE }]);
      for (const path of PAGES) {
        await open(page, path);
        const results = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa"])
          // Contrast on the dense console palette is a design-token question
          // tracked in the documented exceptions, not a per-page bug.
          .disableRules(["color-contrast"])
          // Documented exception: the repo rail's branch groups nest
          // the branch link inside the <summary> on purpose — the row toggles,
          // the name navigates, and both stay keyboard-reachable. axe flags
          // the nesting as nested-interactive.
          .exclude("details[data-collapsible] > summary")
          .analyze();
        const serious = results.violations.filter(
          (v) => v.impact === "serious" || v.impact === "critical",
        );
        const summary = serious.map((v) => `${v.id}: ${v.nodes[0]?.html?.slice(0, 80)}`).join("\n");
        expect(serious.length, `${path} (${theme}):\n${summary}`).toBe(0);
      }
    });
  }
});
