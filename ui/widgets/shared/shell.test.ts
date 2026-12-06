import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/shell.js), not a
// module: load its source and run it once against jsdom.
import src from "../../static/shell.js?raw";

function stubClipboard(writeText: (text: string) => Promise<void>) {
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
}

function click(el: Element) {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
}

// One load for the whole file: every listener shell.js binds is delegated
// on the document, and a second load would bind them twice.
beforeAll(() => {
  new Function(src)();
});

describe("shell.js data-copy-*", () => {
  afterEach(() => {
    document.body.innerHTML = "";
    Reflect.deleteProperty(navigator, "clipboard");
    Reflect.deleteProperty(document, "execCommand");
  });

  it("copies data-copy-text and leaves Copied on the button", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    document.body.innerHTML = `<button data-copy-text="ref 1 · build 2">Copy</button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("copied"));
    expect(writeText).toHaveBeenCalledWith("ref 1 · build 2");
    expect(btn.textContent).toBe("Copied");
  });

  it("copies an input's value through data-copy-from and selects it", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    document.body.innerHTML = `<input id="link" readonly value="https://x.test/invite/abc"><button data-copy-from="#link">Copy</button>`;
    const input = document.querySelector("input")!;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("copied"));
    expect(writeText).toHaveBeenCalledWith("https://x.test/invite/abc");
    expect([input.selectionStart, input.selectionEnd]).toEqual([0, input.value.length]);
  });

  it("copies another element's text through data-copy-from", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    document.body.innerHTML = `<code id="cmd">git clone --mirror x</code><button data-copy-from="#cmd">Copy</button>`;
    click(document.querySelector("button")!);
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith("git clone --mirror x"));
  });

  it("writes the label into a [data-copy-label] child, keeping the icon", async () => {
    stubClipboard(() => Promise.resolve());
    document.body.innerHTML = `<button data-copy-text="a"><svg></svg><span data-copy-label>Copy</span></button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() =>
      expect(btn.querySelector("[data-copy-label]")!.textContent).toBe("Copied"),
    );
    expect(btn.querySelector("svg")).not.toBeNull();
  });

  it("falls back to execCommand without the Clipboard API", async () => {
    const exec = vi.fn(() => true);
    Object.defineProperty(document, "execCommand", { value: exec, configurable: true });
    document.body.innerHTML = `<button data-copy-text="plain http">Copy</button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("copied"));
    expect(exec).toHaveBeenCalledWith("copy");
    expect(document.querySelector("textarea")).toBeNull();
  });

  it("falls back to execCommand when the Clipboard API refuses", async () => {
    stubClipboard(() => Promise.reject(new Error("denied")));
    const exec = vi.fn(() => true);
    Object.defineProperty(document, "execCommand", { value: exec, configurable: true });
    document.body.innerHTML = `<button data-copy-text="x">Copy</button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("copied"));
    expect(exec).toHaveBeenCalledWith("copy");
  });

  it("says Copy failed when neither path copies", async () => {
    stubClipboard(() => Promise.reject(new Error("denied")));
    Object.defineProperty(document, "execCommand", { value: () => false, configurable: true });
    document.body.innerHTML = `<button data-copy-text="x">Copy</button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("failed"));
    expect(btn.textContent).toBe("Copy failed");
  });

  it("keeps an icon button's SVG and flashes data-copied", async () => {
    stubClipboard(() => Promise.resolve());
    document.body.innerHTML = `<button data-copy-text="abc123" data-copy-icon aria-label="Copy SHA"><svg></svg></button>`;
    const btn = document.querySelector("button")!;
    click(btn);
    await vi.waitFor(() => expect(btn.hasAttribute("data-copied")).toBe(true));
    expect(btn.querySelector("svg")).not.toBeNull();
    expect(btn.textContent).toBe("");
  });
});

type SwapDetail = {
  boosted: boolean;
  isError: boolean;
  shouldSwap: boolean;
  target: Element;
  serverResponse: string;
  requestConfig: { verb: string };
  xhr: { responseURL: string; getResponseHeader: (name: string) => string | null };
  pathInfo: { requestPath: string; finalRequestPath: string; anchor?: string };
};

// beforeSwap fires htmx:beforeSwap the way htmx does, on the swap target
// with the detail object listeners may change, and returns that detail.
function beforeSwap(over: Partial<SwapDetail> & { type?: string; url?: string }): SwapDetail {
  const url = over.url ?? window.location.href;
  const type = over.type ?? "text/html; charset=utf-8";
  const d: SwapDetail = {
    boosted: true,
    isError: false,
    shouldSwap: true,
    target: document.body,
    serverResponse: "",
    requestConfig: { verb: "get" },
    xhr: {
      responseURL: url,
      getResponseHeader: (name) => (name.toLowerCase() === "content-type" ? type : null),
    },
    pathInfo: { requestPath: url, finalRequestPath: url },
    ...over,
  };
  d.target.dispatchEvent(
    new CustomEvent("htmx:beforeSwap", { bubbles: true, cancelable: true, detail: d }),
  );
  return d;
}

const page = (version: string) =>
  `<!DOCTYPE html><html><head><meta name="gs-page-version" content="${version}"/></head><body class="page-console"><main>next</main></body></html>`;

describe("shell.js boosted swap guard", () => {
  let n = 0;
  // A hash on this document's own URL: jsdom performs that navigation, so
  // a test can see where the guard sent the tab.
  const here = () => window.location.href.split("#")[0];
  const fresh = () => `${here()}#nav-${++n}`;

  beforeEach(() => {
    document.head.innerHTML = `<meta name="gs-page-version" content="v1">`;
    document.body.innerHTML = `<div id="slot"></div>`;
  });

  it("swaps a GitStack page of this deploy", () => {
    const before = window.location.href;
    const d = beforeSwap({ serverResponse: page("v1") });
    expect(d.shouldSwap).toBe(true);
    expect(window.location.href).toBe(before);
  });

  it("loads a file served as text in full, even when it quotes the page meta", () => {
    for (const body of ["<div hx-post='/x' hx-trigger='load'></div>", page("v1")]) {
      const url = fresh();
      const d = beforeSwap({ serverResponse: body, type: "text/plain; charset=utf-8", url });
      expect(d.shouldSwap).toBe(false);
      expect(window.location.href).toBe(url);
    }
  });

  it("loads in full an image, JSON, or a response with no type", () => {
    for (const type of ["image/png", "application/json", "", "text/htmlx"]) {
      const url = fresh();
      const d = beforeSwap({ serverResponse: "<b>x</b>", type, url });
      expect(d.shouldSwap, type).toBe(false);
      expect(window.location.href).toBe(url);
    }
  });

  it("loads in full HTML that is not a GitStack page, for a whole-body swap", () => {
    const url = fresh();
    const d = beforeSwap({ serverResponse: "<div>fragment</div>", url });
    expect(d.shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });

  it("loads in full a page of another deploy", () => {
    const url = fresh();
    const d = beforeSwap({ serverResponse: page("v2"), url });
    expect(d.shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });

  it("swaps an HTML fragment into a narrower target, but no other type", () => {
    const slot = document.getElementById("slot")!;
    expect(beforeSwap({ target: slot, serverResponse: "<p>rows</p>" }).shouldSwap).toBe(true);
    expect(beforeSwap({ target: slot, serverResponse: "", type: "" }).shouldSwap).toBe(true);
    const url = fresh();
    const d = beforeSwap({ target: slot, serverResponse: "<p>rows</p>", type: "text/plain", url });
    expect(d.shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });

  it("leaves requests that are not boosted, errors, and no-swap answers alone", () => {
    const before = window.location.href;
    const text = { serverResponse: "plain", type: "text/plain", url: fresh() };
    expect(beforeSwap({ ...text, boosted: false }).shouldSwap).toBe(true);
    expect(beforeSwap({ ...text, isError: true }).shouldSwap).toBe(true);
    expect(beforeSwap({ ...text, shouldSwap: false }).shouldSwap).toBe(false);
    expect(window.location.href).toBe(before);
  });

  it("swaps a form post's page of any deploy, and refuses its other answers", () => {
    const before = window.location.href;
    const post = { requestConfig: { verb: "post" } };
    expect(beforeSwap({ ...post, serverResponse: page("v2") }).shouldSwap).toBe(true);

    // Answered at its own URL: nothing to load by GET, so nothing happens.
    const d = beforeSwap({ ...post, serverResponse: "plain", type: "text/plain" });
    expect(d.shouldSwap).toBe(false);
    expect(window.location.href).toBe(before);

    // Redirected elsewhere: that URL loads in full.
    const url = fresh();
    const r = beforeSwap({
      ...post,
      serverResponse: "plain",
      type: "text/plain",
      url,
      pathInfo: { requestPath: "/form", finalRequestPath: "/form" },
    });
    expect(r.shouldSwap).toBe(false);
    expect(window.location.href).toBe(url);
  });
});

function press(target: Element, init: KeyboardEventInit = {}): KeyboardEvent {
  const evt = new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(evt);
  return evt;
}

describe('shell.js "/" to [data-slash-focus]', () => {
  beforeEach(() => {
    document.body.innerHTML = `
      <a id="row" href="/alice/web">web</a>
      <textarea id="note"></textarea>
      <input id="filter" type="search" value="web" data-slash-focus />`;
    (document.activeElement as HTMLElement | null)?.blur();
  });

  it("focuses and selects the filter", () => {
    const evt = press(document.getElementById("row")!);
    const box = document.getElementById("filter") as HTMLInputElement;
    expect(evt.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(box);
    expect([box.selectionStart, box.selectionEnd]).toEqual([0, 3]);
  });

  it("leaves a key typed into a field alone", () => {
    const note = document.getElementById("note")!;
    note.focus();
    expect(press(note).defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(note);
  });

  it("ignores modified keys and pages without a filter", () => {
    expect(press(document.body, { ctrlKey: true }).defaultPrevented).toBe(false);
    document.getElementById("filter")!.remove();
    expect(press(document.body).defaultPrevented).toBe(false);
  });
});

describe("shell.js [data-ready-move]", () => {
  afterEach(() => {
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
  });

  const button = (ready: string) => {
    document.body.innerHTML = `<button data-ready-move data-ready-repo="acme/api" data-ready-review="R13" data-ready="${ready}">Move</button>`;
    return document.querySelector("button")!;
  };
  const answer = (body: Record<string, unknown>) =>
    Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));

  it("moves the line down at once and Undo moves it back up to where it was", async () => {
    const fetchMock = vi
      .fn()
      .mockReturnValueOnce(
        answer({ ready_through: "R12", ready_before: "R14", no_longer_ready: ["R13", "R14"] }),
      )
      .mockReturnValueOnce(answer({ ready_through: "R14", restored: ["R13", "R14"] }));
    vi.stubGlobal("fetch", fetchMock);
    const moved = vi.fn();
    document.body.addEventListener("gs-ready-line-moved", moved);
    click(button("false"));
    const toast = await vi.waitFor(() => {
      const t = document.querySelector("[data-ready-toast]");
      expect(t).not.toBeNull();
      return t!;
    });
    expect(fetchMock.mock.calls[0][0]).toBe("/api/v1/repos/acme/api/reviews/R13/ready");
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ ready: false });
    expect(toast.textContent).toContain("R13 and R14 back to draft.");
    expect(moved).toHaveBeenCalledTimes(1);
    click(toast.querySelector("[data-ready-undo]")!);
    await vi.waitFor(() => expect(document.querySelector("[data-ready-toast]")).toBeNull());
    expect(fetchMock.mock.calls[1][0]).toBe("/api/v1/repos/acme/api/reviews/R14/ready");
    expect(JSON.parse(fetchMock.mock.calls[1][1].body)).toEqual({ ready: true });
    expect(moved).toHaveBeenCalledTimes(2);
    document.body.removeEventListener("gs-ready-line-moved", moved);
  });

  it("moving the line up offers no Undo, and names whom it notified", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() =>
        answer({
          ready_through: "R13",
          newly_ready: ["R13"],
          notified: [{ review_id: "R13", reviewers: ["priya"] }],
        }),
      ),
    );
    click(button("true"));
    const toast = await vi.waitFor(() => {
      const t = document.querySelector("[data-ready-toast]");
      expect(t).not.toBeNull();
      return t!;
    });
    expect(toast.textContent).toContain("Ready through R13. Notified priya.");
    expect(toast.querySelector("[data-ready-undo]")).toBeNull();
  });
});
