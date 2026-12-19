import { test, expect, type CDPSession, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Resting the pointer on a link to a console page prefetches the page
// (shell.js, "Navigation prefetch"), and the click that follows is
// answered from the browser's cache: htmx's boosted request reuses the
// prefetch's response (ui/prefetch). A change made on the page in between
// sends the click to the server instead, and links to anything but a
// read-only page are never prefetched.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, and fails
// when BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";

// addBoostedLink puts a link to href in the page and has htmx boost it,
// as it boosts every link under the console body.
async function addBoostedLink(
  page: Page,
  href: string,
  id: string,
  attrs: Record<string, string> = {},
) {
  await page.evaluate(
    ([to, linkId, extra]) => {
      const a = document.createElement("a");
      a.href = to;
      a.id = linkId;
      a.textContent = linkId;
      for (const [k, v] of Object.entries(extra)) a.setAttribute(k, v);
      document.querySelector("main")!.appendChild(a);
      (window as unknown as { htmx: { process: (el: Element) => void } }).htmx.process(a);
    },
    [href, id, attrs] as const,
  );
}

type Sent = { url: string; type: string; prefetch: boolean; fromCache: boolean };

// watchNetwork records every request the page sends, and whether the
// browser answered it from its cache, through the DevTools protocol.
async function watchNetwork(page: Page): Promise<{ cdp: CDPSession; sent: Map<string, Sent> }> {
  const cdp = await page.context().newCDPSession(page);
  const sent = new Map<string, Sent>();
  cdp.on("Network.requestWillBeSent", (e) => {
    sent.set(e.requestId, {
      url: e.request.url,
      type: e.type ?? "",
      prefetch: Object.keys(e.request.headers).some((k) => k.toLowerCase() === "x-gs-prefetch"),
      fromCache: false,
    });
  });
  cdp.on("Network.requestServedFromCache", (e) => {
    const s = sent.get(e.requestId);
    if (s) s.fromCache = true;
  });
  cdp.on("Network.responseReceived", (e) => {
    const s = sent.get(e.requestId);
    if (s && e.response.fromDiskCache) s.fromCache = true;
  });
  await cdp.send("Network.enable");
  return { cdp, sent };
}

const requestsTo = (sent: Map<string, Sent>, url: string) =>
  [...sent.values()].filter((s) => s.url === url);

// hoverPrefetch rests the pointer on the link and waits until the
// prefetch of target has been read to the end.
async function hoverPrefetch(page: Page, linkId: string, target: string) {
  const prefetched = page.waitForResponse(
    (r) => r.url() === target && r.request().headers()["x-gs-prefetch"] === "1",
  );
  await page.locator(`#${linkId}`).hover();
  await (await prefetched).finished();
}

// clickXHRs clicks the link and returns the boosted requests for target.
async function clickXHRs(page: Page, sent: Map<string, Sent>, linkId: string, target: string) {
  await page.locator(`#${linkId}`).click();
  await expect(page).toHaveURL(target);
  return requestsTo(sent, target).filter((s) => !s.prefetch && s.type === "XHR");
}

type ChangeWindow = Window & {
  htmx: { ajax: (verb: string, path: string, opts: object) => Promise<void> };
  e2eChange?: Promise<unknown>;
};

// fakeChanges answers the page's POSTs to /e2e-prefetch-change (204, once
// hold settles) and to the analytics proxy (200) through the DevTools
// protocol. page.route would do, but it turns the browser's cache off,
// and these tests are about what the cache answers.
async function fakeChanges(
  cdp: CDPSession,
  hold: Promise<void> = Promise.resolve(),
  onChange: () => void = () => {},
) {
  cdp.on("Fetch.requestPaused", async (e) => {
    const ingest = new URL(e.request.url).pathname.startsWith("/_ingest/");
    if (!ingest) {
      onChange();
      await hold;
    }
    await cdp
      .send("Fetch.fulfillRequest", { requestId: e.requestId, responseCode: ingest ? 200 : 204 })
      .catch(() => {});
  });
  await cdp.send("Fetch.enable", {
    patterns: [{ urlPattern: "*/e2e-prefetch-change" }, { urlPattern: "*/_ingest/*" }],
  });
}

test.describe("navigation prefetch", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("a hovered link's click is answered from the cache", async ({ page }) => {
    const target = `${BASE}/${REPO}/history`;
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const { sent } = await watchNetwork(page);
    await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");

    const prefetched = page.waitForResponse(
      (r) => r.url() === target && r.request().headers()["x-gs-prefetch"] === "1",
    );
    await page.locator("#e2e-prefetch-link").hover();
    const resp = await prefetched;
    expect(resp.status()).toBe(200);
    expect(resp.headers()["cache-control"]).toBe("private, max-age=10");
    await resp.finished();

    await page.locator("#e2e-prefetch-link").click();
    await expect(page).toHaveURL(target);
    await expect(page.locator("#e2e-prefetch-link")).toHaveCount(0);

    const xhrs = requestsTo(sent, target).filter((s) => !s.prefetch);
    expect(xhrs).toHaveLength(1);
    expect(xhrs[0].type).toBe("XHR");
    expect(xhrs[0].fromCache).toBe(true);
    expect(requestsTo(sent, target).filter((s) => s.prefetch)).toHaveLength(1);
  });

  test("a click after a change on the page goes to the server", async ({ page }) => {
    const target = `${BASE}/${REPO}/history`;
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const { cdp, sent } = await watchNetwork(page);
    await fakeChanges(cdp);
    await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");

    const prefetched = page.waitForResponse(
      (r) => r.url() === target && r.request().headers()["x-gs-prefetch"] === "1",
    );
    await page.locator("#e2e-prefetch-link").hover();
    await (await prefetched).finished();

    // Any htmx request that is not a GET counts as a change.
    await page.evaluate(() =>
      (
        window as unknown as {
          htmx: { ajax: (verb: string, path: string, opts: object) => Promise<void> };
        }
      ).htmx.ajax("POST", "/e2e-prefetch-change", { swap: "none" }),
    );

    await page.locator("#e2e-prefetch-link").click();
    await expect(page).toHaveURL(target);
    const xhrs = requestsTo(sent, target).filter((s) => !s.prefetch && s.type === "XHR");
    expect(xhrs).toHaveLength(1);
    expect(xhrs[0].fromCache).toBe(false);
  });

  test("a click after a change made with fetch goes to the server", async ({ page }) => {
    const target = `${BASE}/${REPO}/history`;
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const { cdp, sent } = await watchNetwork(page);
    await fakeChanges(cdp);
    await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");
    await hoverPrefetch(page, "e2e-prefetch-link", target);

    // The islands make their changes with fetch.
    await page.evaluate(async () => {
      await fetch("/e2e-prefetch-change", { method: "POST" });
    });

    const xhrs = await clickXHRs(page, sent, "e2e-prefetch-link", target);
    expect(xhrs).toHaveLength(1);
    expect(xhrs[0].fromCache).toBe(false);
  });

  test("an analytics post is not a change", async ({ page }) => {
    const target = `${BASE}/${REPO}/history`;
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const { cdp, sent } = await watchNetwork(page);
    await fakeChanges(cdp);
    await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");
    await hoverPrefetch(page, "e2e-prefetch-link", target);

    await page.evaluate(async () => {
      await fetch("/_ingest/e/", { method: "POST", body: "{}" });
    });

    const xhrs = await clickXHRs(page, sent, "e2e-prefetch-link", target);
    expect(xhrs).toHaveLength(1);
    expect(xhrs[0].fromCache).toBe(true);
  });

  // A page prefetched while a change is in flight carries the epoch the
  // change already moved, but may show the state from before it: the
  // epoch moves again once the change is answered.
  for (const via of ["fetch", "htmx"] as const) {
    test(`a page prefetched during a change is not reused (${via})`, async ({ page }) => {
      const target = `${BASE}/${REPO}/history`;
      let release!: () => void;
      const held = new Promise<void>((resolve) => (release = resolve));
      let changeSent!: () => void;
      const sentChange = new Promise<void>((resolve) => (changeSent = resolve));
      await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
      const { cdp, sent } = await watchNetwork(page);
      await fakeChanges(cdp, held, changeSent);
      await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");

      await page.evaluate((how) => {
        const w = window as unknown as ChangeWindow;
        w.e2eChange =
          how === "fetch"
            ? fetch("/e2e-prefetch-change", { method: "POST" })
            : w.htmx.ajax("POST", "/e2e-prefetch-change", { swap: "none" });
      }, via);
      await sentChange;

      await hoverPrefetch(page, "e2e-prefetch-link", target);
      release();
      await page.evaluate(async () => {
        await (window as unknown as ChangeWindow).e2eChange;
      });

      const xhrs = await clickXHRs(page, sent, "e2e-prefetch-link", target);
      expect(xhrs).toHaveLength(1);
      expect(xhrs[0].fromCache).toBe(false);
    });
  }

  test("a touch that turns into a scroll aborts its prefetch", async ({ page }) => {
    const target = `${BASE}/${REPO}/history`;
    let release!: () => void;
    const held = new Promise<void>((resolve) => (release = resolve));
    await page.route(
      (url) => url.href === target,
      async (route) => {
        await held;
        await route.continue().catch(() => {});
      },
    );
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    await addBoostedLink(page, `/${REPO}/history`, "e2e-prefetch-link");
    const link = page.locator("#e2e-prefetch-link");
    const touch = { pointerType: "touch", pointerId: 7, button: 0, isPrimary: true, bubbles: true };

    const prefetch = page.waitForRequest(
      (r) => r.url() === target && r.headers()["x-gs-prefetch"] === "1",
    );
    const failed = page.waitForEvent("requestfailed", (r) => r.url() === target);
    await link.dispatchEvent("pointerdown", touch);
    await prefetch;
    await link.dispatchEvent("pointercancel", touch);

    const req = await failed;
    expect(req.failure()?.errorText).toContain("ERR_ABORTED");
    release();
  });

  test("links that are not read-only pages are never prefetched", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    const { sent } = await watchNetwork(page);
    await addBoostedLink(page, "/settings", "e2e-settings-link");
    await addBoostedLink(page, `/${REPO}/settings`, "e2e-repo-settings-link");
    await addBoostedLink(page, `/${REPO}/history`, "e2e-opted-out-link", {
      "data-no-prefetch": "",
    });
    await addBoostedLink(page, `/${REPO}/history`, "e2e-unboosted-link", { "hx-boost": "false" });
    for (const id of [
      "e2e-settings-link",
      "e2e-repo-settings-link",
      "e2e-opted-out-link",
      "e2e-unboosted-link",
    ]) {
      await page.locator(`#${id}`).hover();
      await page.waitForTimeout(250);
    }
    // The hover over the last link is long past its dwell.
    expect([...sent.values()].filter((s) => s.prefetch)).toEqual([]);
  });
});
