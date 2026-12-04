import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The /settings status rail highlights the section in view (the scroll-spy
// in ui/static/settings.js). On a wide viewport the last few sections are
// too short to scroll up to the top: opening /settings#billing scrolled to
// the bottom, and the old "at the bottom, the last section is current" rule
// then highlighted Feedback instead of the section the link targeted.
//
// Covered here: every #section link lands with its own item current (wide
// and narrow), including after a hash change and back/forward; a rail click
// holds its item through the smooth scroll and with reduced motion; and
// manual scrolling tracks every section in page order, the last one only
// once the reader scrolls to the bottom themselves.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, and fails when
// BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";

type Page = import("@playwright/test").Page;

const WIDE = { width: 1440, height: 900 };
const NARROW = { width: 390, height: 844 };

function current(page: Page) {
  return page
    .locator("[data-settings-rail-item][aria-current]")
    .getAttribute("data-settings-rail-item");
}

async function expectCurrent(page: Page, key: string) {
  await expect(page.locator("[data-settings-rail-item][aria-current]")).toHaveAttribute(
    "data-settings-rail-item",
    key,
  );
}

function sectionIds(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    Array.from(document.querySelectorAll("[data-settings-section]")).map((s) => s.id),
  );
}

type ScrollState = { top: number; max: number };
function scrollState(page: Page): Promise<ScrollState> {
  return page.evaluate(() => {
    const sc = document.querySelector("[data-settings-scroller]")!;
    return { top: sc.scrollTop, max: sc.scrollHeight - sc.clientHeight };
  });
}

// settle waits until the scroller has stopped moving and the spy (which
// runs on the next animation frame after a scroll) has caught up.
async function settle(page: Page) {
  await page.evaluate(async () => {
    const sc = document.querySelector("[data-settings-scroller]")!;
    const frame = () => new Promise((r) => requestAnimationFrame(r));
    let last = -1;
    let still = 0;
    while (still < 3) {
      await frame();
      still = sc.scrollTop === last ? still + 1 : 0;
      last = sc.scrollTop;
    }
  });
}

async function open(page: Page, hash = "") {
  await page.goto(`${BASE}/settings${hash}`, { waitUntil: "load" });
  await settle(page);
}

// wheelUntil scrolls the settings column with the mouse wheel in small steps
// until done() says stop, collecting the current rail item after each step
// (consecutive repeats collapsed).
async function wheelUntil(
  page: Page,
  dy: number,
  done: (s: ScrollState) => boolean,
): Promise<string[]> {
  const box = (await page.locator("[data-settings-scroller]").boundingBox())!;
  await page.mouse.move(box.x + box.width - 40, box.y + box.height / 2);
  const seen: string[] = [];
  for (let i = 0; i < 400; i++) {
    const key = await current(page);
    if (key && seen[seen.length - 1] !== key) seen.push(key);
    if (done(await scrollState(page))) break;
    await page.mouse.wheel(0, dy);
    await settle(page);
  }
  return seen;
}

test.describe("settings rail highlight", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  for (const [name, viewport] of [
    ["wide", WIDE],
    ["narrow", NARROW],
  ] as const) {
    test(`a #section link highlights that section (${name})`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await open(page);
      const ids = await sectionIds(page);
      expect(ids.length).toBeGreaterThan(2);
      for (const id of ids) {
        await open(page, `#${id}`);
        await expectCurrent(page, id);
      }
    });
  }

  test("the wide page cannot scroll a section above the last one to the top", async ({ page }) => {
    // The premise of the tests below: at 1440x900 some section other than
    // the last one sits in the unreachable tail, so its jump ends at the
    // bottom of the page, where position alone would pick the last section.
    await page.setViewportSize(WIDE);
    await open(page);
    const ids = await sectionIds(page);
    const stuck: string[] = [];
    for (const id of ids.slice(0, -1)) {
      await open(page, `#${id}`);
      const s = await scrollState(page);
      if (s.max - s.top <= 2) stuck.push(id);
    }
    expect(stuck, "a non-last section whose #link ends at the bottom").not.toEqual([]);
  });

  test("the targeted section stays current until the reader scrolls away", async ({ page }) => {
    await page.setViewportSize(WIDE);
    await open(page);
    const ids = await sectionIds(page);
    const target = ids[ids.length - 2];
    await open(page, `#${target}`);
    await expectCurrent(page, target);

    // Wheeling down at the bottom moves nothing, so nothing changes.
    await page.mouse.move(WIDE.width - 40, WIDE.height / 2);
    await page.mouse.wheel(0, 400);
    await settle(page);
    expect(await current(page)).toBe(target);

    // Scrolling away hands the rail back to the spy: up to the top is the
    // first section, and back down to the bottom by hand is the last one.
    await wheelUntil(page, -200, (s) => s.top <= 0);
    await expectCurrent(page, ids[0]);
    await wheelUntil(page, 200, (s) => s.max - s.top <= 1);
    await expectCurrent(page, ids[ids.length - 1]);
  });

  test("manual scrolling tracks every section in page order", async ({ page }) => {
    for (const viewport of [WIDE, NARROW]) {
      await page.setViewportSize(viewport);
      await open(page);
      const ids = await sectionIds(page);
      const down = await wheelUntil(page, 40, (s) => s.max - s.top <= 1);
      expect(down, `down at ${viewport.width}px`).toEqual(ids);
      const up = await wheelUntil(page, -40, (s) => s.top <= 0);
      expect(up, `up at ${viewport.width}px`).toEqual([...ids].reverse());
    }
  });

  test("a rail click holds its item through the smooth scroll", async ({ page }) => {
    await page.setViewportSize(WIDE);
    await page.emulateMedia({ reducedMotion: "no-preference" });
    await open(page);
    const ids = await sectionIds(page);
    const target = ids[ids.length - 2];
    await page.evaluate(() => {
      const w = window as unknown as { __railSeen: string[] };
      w.__railSeen = [];
      const record = () => {
        const a = document.querySelector("[data-settings-rail-item][aria-current]");
        w.__railSeen.push(a ? a.getAttribute("data-settings-rail-item")! : "");
        if (w.__railSeen.length < 90) requestAnimationFrame(record);
      };
      document.addEventListener("click", () => requestAnimationFrame(record), { once: true });
    });
    await page.locator(`[data-settings-rail-item="${target}"]`).first().click();
    await settle(page);
    const seen = await page.evaluate(
      () => (window as unknown as { __railSeen: string[] }).__railSeen,
    );
    expect(new Set(seen)).toEqual(new Set([target]));
    await expectCurrent(page, target);
    expect(page.url()).toMatch(new RegExp(`#${target}$`));
  });

  test("a rail click with reduced motion jumps and highlights", async ({ page }) => {
    await page.setViewportSize(WIDE);
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page);
    const ids = await sectionIds(page);
    for (const id of [ids[ids.length - 2], ids[1], ids[ids.length - 1], ids[0]]) {
      await page.locator(`[data-settings-rail-item="${id}"]`).first().click();
      await settle(page);
      await expectCurrent(page, id);
    }
  });

  test("hash changes and back/forward highlight the targeted section", async ({ page }) => {
    await page.setViewportSize(WIDE);
    await open(page);
    const ids = await sectionIds(page);
    const low = ids[ids.length - 2];
    const high = ids[1];

    // The navbar account menu links /settings#billing with boost off; on
    // this page that is a same-document hash change.
    await page.evaluate((h) => {
      window.location.hash = h;
    }, low);
    await settle(page);
    await expectCurrent(page, low);
    await page.evaluate((h) => {
      window.location.hash = h;
    }, high);
    await settle(page);
    await expectCurrent(page, high);

    await page.goBack();
    await settle(page);
    expect(page.url()).toMatch(new RegExp(`#${low}$`));
    await expectCurrent(page, low);
    await page.goForward();
    await settle(page);
    expect(page.url()).toMatch(new RegExp(`#${high}$`));
    await expectCurrent(page, high);
  });
});
