import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/review-reviewers.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/review-reviewers.js?raw";

const API = "/api/v1/repos/olive/app/reviews/R4";
const CANDIDATES = "/api/v1/repos/olive/app/reviewer-candidates";
const DANA = "01HPDANA000000000000000000";
const SAM = "01HPSAM0000000000000000000";
const KAI = "01HPKAI0000000000000000000";
const ROSA = "01HPROSA000000000000000000";
const AUTHOR = "01HPAUTH000000000000000000";

// The meta row's picker as review_header.templ renders it, reduced to what
// the script reads: dana requested (locked unless removable), rosa
// requested but not among the people who can approve, inside the header
// the live refresh swaps.
function render(opts: { removable: boolean; draft?: boolean; suggested?: string }) {
  document.head.innerHTML = `<meta name="csrf-token" content="tok-1">`;
  const lock = opts.removable ? "" : 'aria-disabled="true"';
  const dis = opts.removable ? "" : "disabled";
  document.body.innerHTML = `
    <header id="rv-header">
      <span data-testid="review-reviewers">
        <span class="c__rv-reviewers-pick" data-rv-reviewers data-api="${API}" data-candidates="${CANDIDATES}"
          data-author="${AUTHOR}" data-review-id="R4" data-suggested='${opts.suggested ?? "[]"}'
          ${opts.draft ? "data-draft" : ""} ${opts.removable ? "data-can-remove" : ""}>
          <button type="button" aria-expanded="false" aria-controls="rv-reviewers-panel" data-rv-reviewers-toggle>edit</button>
          <span id="rv-reviewers-panel" hidden data-rv-reviewers-panel>
            <span hidden data-rv-reviewers-search><input data-rv-reviewers-filter></span>
            <span id="rv-reviewers-list" role="listbox" tabindex="0" data-rv-reviewers-list>
              <label id="rv-rp-opt-${DANA}" role="option" aria-selected="true" ${lock} data-rv-key="${DANA}"
                data-rv-handle="dana" data-rv-name="Dana Okafor" data-rv-state="lgtm" data-rv-word="approved"
                data-rv-detail="LGTM on patch 3">
                <input class="gs-check" type="checkbox" value="${DANA}" checked ${dis}>
              </label>
              <label id="rv-rp-opt-${ROSA}" role="option" aria-selected="true" ${lock} data-rv-key="${ROSA}"
                data-rv-handle="rosa" data-rv-state="none" data-rv-word="waiting" data-rv-detail="No LGTM yet">
                <input class="gs-check" type="checkbox" value="${ROSA}" checked ${dis}>
              </label>
            </span>
            <span hidden data-rv-reviewers-foot><span data-rv-reviewers-said></span><button type="button" data-rv-reviewers-undo>Undo</button></span>
            <span data-rv-reviewers-live></span>
          </span>
        </span>
      </span>
    </header>
    <button id="outside">elsewhere</button>
    <button id="status-edit" data-rv-reviewers-open>Edit</button>`;
}

const $ = (sel: string) => document.querySelector(sel) as HTMLElement;
const panel = () => $("[data-rv-reviewers-panel]");
const toggle = () => $("[data-rv-reviewers-toggle]");
const list = () => $("[data-rv-reviewers-list]");
const filter = () => $("[data-rv-reviewers-filter]") as HTMLInputElement;
const opt = (ulid: string) => document.getElementById(`rv-rp-opt-${ulid}`) as HTMLElement;
const box = (ulid: string) => opt(ulid).querySelector("input") as HTMLInputElement;
const word = (ulid: string) => opt(ulid).querySelector("[data-rv-word-text]")?.textContent;
// rows reads the list as a person sees it: section headings and handles.
const rows = () =>
  Array.from(list().children).map((el) =>
    el.classList.contains("rv-pop-sec")
      ? `# ${el.firstElementChild?.textContent}`
      : el.classList.contains("rv-pop-hr")
        ? "---"
        : (el.querySelector(".handle")?.textContent ?? el.textContent),
  );
const click = (el: Element) =>
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
const key = (k: string, target: Element = document.activeElement ?? document.body) =>
  target.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
const check = (ulid: string, on: boolean) => {
  box(ulid).checked = on;
  box(ulid).dispatchEvent(new Event("change", { bubbles: true }));
};
const type = (text: string) => {
  filter().value = text;
  filter().dispatchEvent(new Event("input", { bubbles: true }));
};

const few = [
  { ulid: AUTHOR, handle: "ana", name: "Ana", avatar_url: "" },
  { ulid: DANA, handle: "dana", name: "Dana Okafor", avatar_url: "" },
  { ulid: KAI, handle: "kai", name: "Kai", avatar_url: "https://avatars.example/kai.png" },
  { ulid: SAM, handle: "sam", name: "Sam", avatar_url: "" },
];

// many is a repo past eight people: dana, kai, sam and p01..p09.
const many = [
  ...few,
  ...Array.from({ length: 9 }, (_, i) => ({
    ulid: `01HPP${String(i + 1).padStart(21, "0")}`,
    handle: `p${String(i + 1).padStart(2, "0")}`,
    name: "",
    avatar_url: "",
  })),
];

let fetchMock: ReturnType<typeof vi.fn>;
let candidates = few;
function json(status: number, body: unknown) {
  return Promise.resolve(new Response(JSON.stringify(body), { status }));
}

beforeAll(() => {
  new Function(src)();
  Element.prototype.scrollIntoView = () => {};
});

beforeEach(() => {
  candidates = few;
  fetchMock = vi.fn((url: string, init?: RequestInit) => {
    if (url === CANDIDATES && (!init || !init.method || init.method === "GET")) {
      return json(200, candidates);
    }
    return json(200, { ok: true });
  });
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  vi.unstubAllGlobals();
  if (!panel()?.hidden) key("Escape", document.body);
  document.body.innerHTML = "";
});

const writes = () =>
  fetchMock.mock.calls
    .filter(([, init]) => init && init.method && init.method !== "GET")
    .map(([url, init]) => [init.method, url, init.body ?? null, init.headers["X-CSRF-Token"]]);

describe("review-reviewers.js", () => {
  it("lists everyone in a small repo with no search box, the author left out", async () => {
    render({ removable: true });
    click(toggle());
    expect(panel().hidden).toBe(false);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(list());
    await vi.waitFor(() =>
      expect(rows()).toEqual(["# Requested", "dana", "rosa", "---", "kai", "sam"]),
    );
    expect($("[data-rv-reviewers-search]").hidden).toBe(true);
    expect(box(KAI).checked).toBe(false);
    expect(opt(KAI).querySelector("img")?.getAttribute("src")).toBe(
      "https://avatars.example/kai.png",
    );
    // rosa was asked but is not among the people who can approve.
    expect(word(ROSA)).toBe("can't approve");
    expect(opt(ROSA).querySelector(".handle")?.classList.contains("is-struck")).toBe(true);
    expect(opt(DANA).getAttribute("aria-label")).toBe(
      "dana, Dana Okafor, approved, LGTM on patch 3",
    );
    expect(opt(DANA).title).toBe("LGTM on patch 3");
  });

  it("past eight people, searches and suggests up to three", async () => {
    candidates = many;
    render({
      removable: true,
      suggested: JSON.stringify([
        { ulid: KAI, reason: "Commented on R4" },
        { ulid: SAM, reason: "Commented on R3" },
      ]),
    });
    click(toggle());
    await vi.waitFor(() => expect($("[data-rv-reviewers-search]").hidden).toBe(false));
    expect(filter().placeholder).toBe("Search 12 people");
    expect(document.activeElement).toBe(filter());
    expect(rows()).toEqual(["# Requested", "dana", "rosa", "---", "# Suggested", "kai", "sam"]);
    expect(opt(KAI).title).toBe("Commented on R4");

    type("p0");
    expect(rows()).toEqual(["p01", "p02", "p03", "p04", "p05", "p06", "p07", "p08", "Show 1 more"]);
    expect(opt(many[4].ulid).querySelector(".handle b")?.textContent).toBe("p0");
    // Enter toggles the first match; Show 1 more adds the rest.
    key("Enter", filter());
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(box(many[4].ulid).checked).toBe(true);
    click($("#rv-rp-more"));
    expect(rows()).toHaveLength(9);
    expect(rows().at(-1)).toBe("p09");
  });

  it("saves each toggle at once and announces it", async () => {
    render({ removable: true });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(SAM, true);
    expect(box(SAM).checked).toBe(true);
    expect(opt(SAM).getAttribute("aria-selected")).toBe("true");
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]).toEqual([
      "POST",
      `${API}/reviewers`,
      JSON.stringify({ reviewer_ulid: SAM }),
      "tok-1",
    ]);
    expect(word(SAM)).toBe("waiting");
    await vi.waitFor(() => expect($("[data-rv-reviewers-live]").textContent).toBe("sam requested"));
  });

  it("asks someone on a draft as queued", async () => {
    render({ removable: true, draft: true });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    check(KAI, true);
    expect(word(KAI)).toBe("queued");
    expect(opt(KAI).title).toBe("Notified when R4 is ready");
  });

  it("removes with an Undo line, and Undo asks them again", async () => {
    render({ removable: true });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(ROSA, false);
    await vi.waitFor(() => expect($("[data-rv-reviewers-foot]").hidden).toBe(false));
    expect($("[data-rv-reviewers-said]").textContent).toBe("Removed rosa.");
    expect(writes()).toEqual([["DELETE", `${API}/reviewers/${ROSA}`, null, "tok-1"]]);
    click($("[data-rv-reviewers-undo]"));
    await vi.waitFor(() => expect($("[data-rv-reviewers-foot]").hidden).toBe(true));
    expect(writes()[1]).toEqual([
      "POST",
      `${API}/reviewers`,
      JSON.stringify({ reviewer_ulid: ROSA }),
      "tok-1",
    ]);
    expect(box(ROSA).checked).toBe(true);
  });

  it("moves with the arrow keys and toggles with Space; Escape closes back to the toggle", async () => {
    render({ removable: true });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    key("ArrowDown", list());
    expect(list().getAttribute("aria-activedescendant")).toBe(`rv-rp-opt-${DANA}`);
    key("ArrowDown", list());
    key("ArrowDown", list());
    expect(list().getAttribute("aria-activedescendant")).toBe(`rv-rp-opt-${KAI}`);
    expect(opt(KAI).classList.contains("is-active")).toBe(true);
    key(" ", list());
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(box(KAI).checked).toBe(true);
    key("Escape", list());
    expect(panel().hidden).toBe(true);
    expect(document.activeElement).toBe(toggle());
  });

  it("keeps a requested reviewer locked for a viewer who may only add", async () => {
    render({ removable: false });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    expect(box(DANA).disabled).toBe(true);
    expect(opt(DANA).getAttribute("aria-disabled")).toBe("true");
    expect(box(KAI).disabled).toBe(false);
    key("ArrowDown", list());
    key("Enter", list());
    await Promise.resolve();
    expect(writes()).toEqual([]);
    // Once added, the writer may not take it back either.
    check(KAI, true);
    expect(box(KAI).disabled).toBe(true);
  });

  it("puts a refused change back and says why", async () => {
    render({ removable: true });
    fetchMock.mockImplementation((url: string) => {
      if (url === CANDIDATES) return json(200, candidates);
      return json(403, { error: { code: "forbidden", message: "you may not do that" } });
    });
    const toast = vi.fn();
    (window as unknown as { gsShowToast: (m: string) => void }).gsShowToast = toast;
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    check(KAI, true);
    await vi.waitFor(() => expect(toast).toHaveBeenCalledWith("you may not do that"));
    expect(box(KAI).checked).toBe(false);
    expect(word(KAI)).toBe("");
  });

  it("opens from the status popover's Edit", () => {
    render({ removable: true });
    click($("#status-edit"));
    expect(panel().hidden).toBe(false);
  });

  it("holds the header's live refresh while the picker is open and catches up on close", () => {
    render({ removable: true });
    click(toggle());
    const held = new CustomEvent("htmx:beforeSwap", {
      bubbles: true,
      cancelable: true,
      detail: { target: $("#rv-header"), shouldSwap: true },
    });
    $("#rv-header").dispatchEvent(held);
    expect((held.detail as { shouldSwap: boolean }).shouldSwap).toBe(false);

    const refreshed = vi.fn();
    document.body.addEventListener("gs-review-page-changed", refreshed);
    click($("#outside"));
    expect(panel().hidden).toBe(true);
    expect(refreshed).toHaveBeenCalledTimes(1);
    document.body.removeEventListener("gs-review-page-changed", refreshed);
    const passes = new CustomEvent("htmx:beforeSwap", {
      bubbles: true,
      cancelable: true,
      detail: { target: $("#rv-header"), shouldSwap: true },
    });
    $("#rv-header").dispatchEvent(passes);
    expect((passes.detail as { shouldSwap: boolean }).shouldSwap).toBe(true);
  });

  it("puts focus back on the toggle when the header's refresh replaces it", () => {
    render({ removable: true });
    toggle().focus();
    const before = new CustomEvent("htmx:beforeSwap", {
      bubbles: true,
      cancelable: true,
      detail: { target: $("#rv-header"), shouldSwap: true },
    });
    $("#rv-header").dispatchEvent(before);
    const old = toggle();
    render({ removable: true });
    expect(toggle()).not.toBe(old);
    document.body.dispatchEvent(new CustomEvent("htmx:afterSettle", { bubbles: true }));
    expect(document.activeElement).toBe(toggle());
  });
});
