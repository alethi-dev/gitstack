import { beforeAll, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/site.js), not a
// module: load its source and run it once against jsdom.
import src from "../../static/site.js?raw";

type Detail = {
  xhr?: { responseURL: string };
  pathInfo?: { finalRequestPath?: string; anchor?: string };
};

const fullLoadURL = (d: Detail): string =>
  (window as unknown as { gsSiteFullLoadURL: (d: Detail) => string }).gsSiteFullLoadURL(d);

describe("site.js full-load fallback", () => {
  beforeAll(() => {
    new Function(src)();
  });

  it("keeps the link's #fragment, which htmx sends apart from the request", () => {
    expect(
      fullLoadURL({
        xhr: { responseURL: "https://gitstack.sh/docs/reviews" },
        pathInfo: { finalRequestPath: "/docs/reviews", anchor: "gs-review-rebase" },
      }),
    ).toBe("https://gitstack.sh/docs/reviews#gs-review-rebase");
  });

  it("falls back to the requested path and adds no empty fragment", () => {
    expect(fullLoadURL({ pathInfo: { finalRequestPath: "/blog" } })).toBe("/blog");
    expect(fullLoadURL({ pathInfo: { finalRequestPath: "/blog#x", anchor: "x" } })).toBe("/blog#x");
  });
});

describe("site.js boosted swap guard", () => {
  type Swap = {
    boosted: boolean;
    isError: boolean;
    shouldSwap: boolean;
    serverResponse: string;
    requestConfig: { verb: string };
    xhr: { responseURL: string; getResponseHeader: (name: string) => string | null };
    pathInfo: { requestPath: string; finalRequestPath: string };
  };
  let n = 0;
  // A hash on this document's own URL: jsdom performs that navigation.
  const fresh = () => `${window.location.href.split("#")[0]}#site-${++n}`;
  const page = `<html><head><meta name="gs-page-version" content="s1"></head><body></body></html>`;
  const swap = (verb: string, body: string, type: string, url: string, asked = url): Swap => {
    const d: Swap = {
      boosted: true,
      isError: false,
      shouldSwap: true,
      serverResponse: body,
      requestConfig: { verb },
      xhr: {
        responseURL: url,
        getResponseHeader: (name) => (name.toLowerCase() === "content-type" ? type : null),
      },
      pathInfo: { requestPath: asked, finalRequestPath: asked },
    };
    document.body.dispatchEvent(new CustomEvent("htmx:beforeSwap", { bubbles: true, detail: d }));
    return d;
  };

  beforeAll(() => {
    if (!(window as unknown as { gsSiteLoaded?: boolean }).gsSiteLoaded) {
      new Function(src)();
    }
  });

  it("swaps a site page of this deploy and loads text in full, even quoting the meta", () => {
    document.head.innerHTML = `<meta name="gs-page-version" content="s1">`;
    expect(swap("get", page, "text/html; charset=utf-8", fresh()).shouldSwap).toBe(true);
    const url = fresh();
    expect(swap("get", page, "text/plain; charset=utf-8", url).shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });

  it("swaps a form post's site page, and loads only a redirect's URL otherwise", () => {
    document.head.innerHTML = `<meta name="gs-page-version" content="s1">`;
    expect(swap("post", page, "text/html", fresh()).shouldSwap).toBe(true);
    const before = window.location.href;
    const own = swap("post", "ok", "text/plain", before);
    expect(own.shouldSwap).toBe(false);
    expect(window.location.href).toBe(before);
    const url = fresh();
    expect(swap("post", "ok", "text/plain", url, "/api/subscribe").shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });
});

describe("site.js Docs menu", () => {
  const bar = `
    <details data-site-docs-menu>
      <summary aria-label="Docs menu"></summary>
      <nav><a href="/docs/reviews">Reviews</a></nav>
    </details>
    <p id="outside">page</p>`;
  const menu = () => document.querySelector<HTMLDetailsElement>("[data-site-docs-menu]")!;

  beforeAll(() => {
    if (!(window as unknown as { gsSiteLoaded?: boolean }).gsSiteLoaded) {
      new Function(src)();
    }
  });

  it("closes on an outside click and on Escape", () => {
    document.body.innerHTML = bar;
    menu().open = true;
    document.getElementById("outside")!.click();
    expect(menu().open).toBe(false);

    menu().open = true;
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    expect(menu().open).toBe(false);
  });

  it("closes when a row is picked", () => {
    document.body.innerHTML = bar;
    menu().open = true;
    const row = menu().querySelector("a")!;
    row.addEventListener("click", (e) => e.preventDefault());
    row.click();
    expect(menu().open).toBe(false);
  });
});

describe("site.js menus and the search", () => {
  const bar = `
    <details data-site-docs-menu open>
      <summary aria-label="Docs menu"></summary>
      <nav><a href="/docs/reviews">Reviews</a></nav>
    </details>
    <div><button data-site-menu-toggle aria-expanded="true"></button><div data-site-menu></div></div>
    <button data-site-search-open>Search</button>`;
  const docsOpen = () => document.querySelector<HTMLDetailsElement>("[data-site-docs-menu]")!.open;
  const phoneOpen = () =>
    document.querySelector("[data-site-menu-toggle]")!.getAttribute("aria-expanded") === "true";
  const key = (init: KeyboardEventInit) =>
    document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, ...init }));

  beforeAll(() => {
    if (!(window as unknown as { gsSiteLoaded?: boolean }).gsSiteLoaded) {
      new Function(src)();
    }
  });

  it("closes both menus when the search opens", () => {
    for (const open of [
      () => document.querySelector<HTMLElement>("[data-site-search-open]")!.click(),
      () => key({ key: "k", metaKey: true }),
      () => key({ key: "k", ctrlKey: true }),
      () => key({ key: "/" }),
    ]) {
      document.body.innerHTML = bar;
      open();
      expect(docsOpen()).toBe(false);
      expect(phoneOpen()).toBe(false);
    }
  });

  it("leaves Escape to the search popup while it is open", () => {
    document.body.innerHTML = bar + `<div data-site-search-popup></div>`;
    key({ key: "Escape" });
    expect(docsOpen()).toBe(true);
    expect(phoneOpen()).toBe(true);
  });
});
