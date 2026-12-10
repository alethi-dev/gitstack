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

const RESET = `${API}/reviewer-overrides`;

// The meta row's picker as review_header.templ renders it, reduced to what
// the script reads: dana requested (locked by lock), rosa requested but
// unable to approve, and, when scoped, the "This review | Whole stack"
// switch, inside the header the live refresh swaps. extra adds rows
// (a "not here" one, say).
function render(opts: {
  lock?: string;
  draft?: boolean;
  scoped?: boolean;
  needs?: string[];
  ownerNeeded?: boolean;
  extra?: string;
}) {
  document.head.innerHTML = `<meta name="csrf-token" content="tok-1">`;
  const lock = opts.lock ?? "";
  const dis = lock ? 'aria-disabled="true"' : "";
  const boxDis = lock ? "disabled" : "";
  const scope = opts.scoped
    ? `<span data-rv-reviewers-scope>
        <span hidden data-rv-reviewers-changes><span data-rv-reviewers-changes-text></span><button type="button" data-rv-reviewers-reset>Reset</button></span>
        <span role="radiogroup">
          <label><input type="radio" name="rv-reviewers-scope" value="review" data-rv-reviewers-scope-input></label>
          <label><input type="radio" name="rv-reviewers-scope" value="stack" checked data-rv-reviewers-scope-input></label>
        </span>
      </span>`
    : "";
  document.body.innerHTML = `
    <header id="rv-header">
      <span data-testid="review-reviewers">
        <span class="c__rv-reviewers-pick" data-rv-reviewers data-api="${API}" data-candidates="${CANDIDATES}"
          data-reset="${RESET}" data-me="/api/v1/me" data-scope-api="/api/v1/me/reviewer-scope"
          data-author="${AUTHOR}" data-review-id="R4" data-remove-lock="${lock}" data-scope="stack"
          data-needs='${JSON.stringify(opts.needs ?? [])}'
          ${opts.ownerNeeded ? "data-owner-needed" : ""} ${opts.draft ? "data-draft" : ""} ${opts.scoped ? "data-scoped" : ""}>
          <button type="button" aria-expanded="false" aria-controls="rv-reviewers-panel" data-rv-reviewers-toggle>edit</button>
          <span id="rv-reviewers-panel" hidden data-rv-reviewers-panel>
            <span hidden data-rv-reviewers-group><button type="button" data-rv-reviewers-back>Back</button><span data-rv-group-name></span><span data-rv-group-size></span></span>
            <span hidden data-rv-reviewers-search><input data-rv-reviewers-filter></span>
            <span id="rv-reviewers-list" role="listbox" tabindex="0" data-rv-reviewers-list>
              <label id="rv-rp-opt-${DANA}" role="option" aria-selected="true" ${dis} data-rv-key="${DANA}"
                data-rv-handle="dana" data-rv-name="Dana Okafor" data-rv-state="lgtm" data-rv-word="approved"
                data-rv-detail="LGTM on patch 3" data-rv-lock="${lock}">
                <input class="gs-check" type="checkbox" value="${DANA}" checked ${boxDis}>
              </label>
              <label id="rv-rp-opt-${ROSA}" role="option" aria-selected="true" ${dis} data-rv-key="${ROSA}"
                data-rv-handle="rosa" data-rv-state="none" data-rv-word="can't approve" data-rv-detail="Can't approve this review"
                data-rv-cant data-rv-lock="${lock}">
                <input class="gs-check" type="checkbox" value="${ROSA}" checked ${boxDis}>
              </label>
              ${opts.extra ?? ""}
            </span>
            <span hidden data-rv-reviewers-foot><span data-rv-reviewers-said></span><button type="button" data-rv-reviewers-undo>Undo</button></span>
            ${scope}
            <span data-rv-reviewers-live></span>
          </span>
        </span>
      </span>
    </header>
    <button id="outside">elsewhere</button>
    <button id="status-edit" data-rv-reviewers-open>Edit</button>
    <button id="request-owners" data-rv-reviewers-request="owners">Request owners</button>`;
}

const $ = (sel: string) => document.querySelector(sel) as HTMLElement;
const panel = () => $("[data-rv-reviewers-panel]");
const toggle = () => $("[data-rv-reviewers-toggle]");
const list = () => $("[data-rv-reviewers-list]");
const filter = () => $("[data-rv-reviewers-filter]") as HTMLInputElement;
const opt = (key: string) =>
  document.getElementById(`rv-rp-opt-${key.replace(/[^A-Za-z0-9]/g, "-")}`) as HTMLElement;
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

type Person = {
  ulid: string;
  handle: string;
  name: string;
  avatar_url: string;
  reason?: { kind: string; text: string };
};
type Group = { key: string; name: string; size: number; members?: string[] };

const few: Person[] = [
  { ulid: DANA, handle: "dana", name: "Dana Okafor", avatar_url: "" },
  { ulid: KAI, handle: "kai", name: "Kai", avatar_url: "https://avatars.example/kai.png" },
  { ulid: SAM, handle: "sam", name: "Sam", avatar_url: "" },
];

// many is a repo past eight people: dana, kai (suggested), sam and
// p01..p09.
const many: Person[] = [
  few[0],
  { ...few[1], reason: { kind: "author_reviewer", text: "approved 3 of ana's last 10 reviews" } },
  few[2],
  ...Array.from({ length: 9 }, (_, i) => ({
    ulid: `01HPP${String(i + 1).padStart(21, "0")}`,
    handle: `p${String(i + 1).padStart(2, "0")}`,
    name: "",
    avatar_url: "",
  })),
];

const security: Group = { key: "policy:security", name: "security", size: 2, members: [KAI, SAM] };
const platform: Group = {
  key: "policy:platform",
  name: "platform",
  size: 9,
  members: many.slice(3).map((p) => p.ulid),
};

let fetchMock: ReturnType<typeof vi.fn>;
let candidates: Person[] = few;
let groups: Group[] = [];
let editReply: unknown = { ok: true, changed: ["R4"], skipped: [] };
function json(status: number, body: unknown) {
  return Promise.resolve(new Response(JSON.stringify(body), { status }));
}

// serve answers GET .../reviewer-candidates as the server does: q
// filters, group lists members, limit and offset page.
function serve(url: string) {
  const u = new URL(url, "https://x");
  const text = (u.searchParams.get("q") ?? "").toLowerCase();
  const limit = Number(u.searchParams.get("limit") ?? 8);
  const offset = Number(u.searchParams.get("offset") ?? 0);
  const key = u.searchParams.get("group");
  let pool = candidates;
  if (key)
    pool = candidates.filter((p) => groups.find((g) => g.key === key)?.members?.includes(p.ulid));
  const people = pool.filter((p) => !text || (p.handle + p.name).toLowerCase().includes(text));
  return json(200, {
    total: people.length,
    groups: key
      ? []
      : groups
          .filter((g) => !text || g.name.includes(text))
          .map(({ key, name, size }) => ({ key, name, size })),
    people: people.slice(offset, offset + limit),
  });
}

beforeAll(() => {
  new Function(src)();
  Element.prototype.scrollIntoView = () => {};
});

beforeEach(() => {
  candidates = few;
  groups = [];
  editReply = { ok: true, changed: ["R4"], skipped: [] };
  fetchMock = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith(CANDIDATES)) return serve(url);
    if (url === "/api/v1/me") return json(200, { reviewer_scope: "stack" });
    return json(200, editReply);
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
  it("lists everyone in a small repo with no search box, the server's words kept", async () => {
    render({});
    click(toggle());
    expect(panel().hidden).toBe(false);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(list());
    await vi.waitFor(() =>
      expect(rows()).toEqual(["# Requested", "dana", "rosa", "---", "kai", "sam"]),
    );
    expect(fetchMock.mock.calls[0][0]).toBe(`${CANDIDATES}?review=R4&limit=8`);
    expect($("[data-rv-reviewers-search]").hidden).toBe(true);
    expect(box(KAI).checked).toBe(false);
    expect(opt(KAI).querySelector("img")?.getAttribute("src")).toBe(
      "https://avatars.example/kai.png",
    );
    expect(word(ROSA)).toBe("can't approve");
    expect(opt(ROSA).querySelector(".handle")?.classList.contains("is-struck")).toBe(true);
    expect(opt(DANA).getAttribute("aria-label")).toBe(
      "dana, Dana Okafor, approved, LGTM on patch 3",
    );
    expect(opt(DANA).title).toBe("LGTM on patch 3");
  });

  it("past eight people, searches the server and suggests whom it ranks with a reason", async () => {
    candidates = many;
    render({});
    click(toggle());
    await vi.waitFor(() => expect($("[data-rv-reviewers-search]").hidden).toBe(false));
    expect(filter().placeholder).toBe("Search 12 people");
    expect(document.activeElement).toBe(filter());
    expect(rows()).toEqual(["# Requested", "dana", "rosa", "---", "# Suggested", "kai"]);
    expect(opt(KAI).title).toBe("approved 3 of ana's last 10 reviews");

    type("p0");
    await vi.waitFor(() =>
      expect(rows()).toEqual([
        "p01",
        "p02",
        "p03",
        "p04",
        "p05",
        "p06",
        "p07",
        "p08",
        "Show 1 more",
      ]),
    );
    expect(opt(many[4].ulid).querySelector(".handle b")?.textContent).toBe("p0");
    key("Enter", filter());
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(box(many[3].ulid).checked).toBe(true);
    click($("#rv-rp-more"));
    await vi.waitFor(() => expect(rows().at(-1)).toBe("p09"));
    expect(rows()).toHaveLength(9);
  });

  it("saves each toggle at once with its scope and announces it", async () => {
    render({});
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(SAM, true);
    expect(box(SAM).checked).toBe(true);
    expect(opt(SAM).getAttribute("aria-selected")).toBe("true");
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]).toEqual([
      "POST",
      `${API}/reviewers`,
      JSON.stringify({ reviewer: SAM, scope: "stack" }),
      "tok-1",
    ]);
    expect(word(SAM)).toBe("waiting");
    await vi.waitFor(() => expect($("[data-rv-reviewers-live]").textContent).toBe("sam requested"));
  });

  it("asks someone on a draft as queued", async () => {
    render({ draft: true });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    check(KAI, true);
    expect(word(KAI)).toBe("queued");
    expect(opt(KAI).title).toBe("Notified when R4 is ready");
  });

  it("removes with an Undo line, and Undo asks them again in the same scope", async () => {
    render({});
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(ROSA, false);
    await vi.waitFor(() => expect($("[data-rv-reviewers-foot]").hidden).toBe(false));
    expect($("[data-rv-reviewers-said]").textContent).toBe("Removed rosa.");
    expect(writes()).toEqual([["DELETE", `${API}/reviewers/${ROSA}?scope=stack`, null, "tok-1"]]);
    click($("[data-rv-reviewers-undo]"));
    await vi.waitFor(() => expect($("[data-rv-reviewers-foot]").hidden).toBe(true));
    expect(writes()[1]).toEqual([
      "POST",
      `${API}/reviewers`,
      JSON.stringify({ reviewer: ROSA, scope: "stack" }),
      "tok-1",
    ]);
    expect(box(ROSA).checked).toBe(true);
  });

  it("names the reviews a stack-wide removal skipped", async () => {
    editReply = {
      ok: true,
      changed: ["R4"],
      skipped: [{ review_id: "R5", reviewer: ROSA, reason: "reviewers_policy" }],
    };
    render({});
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(ROSA, false);
    await vi.waitFor(() =>
      expect($("[data-rv-reviewers-said]").textContent).toBe("Removed rosa; kept on R5."),
    );
  });

  it("keeps a reviewer this review refuses to drop as its own", async () => {
    editReply = {
      ok: true,
      changed: [],
      skipped: [{ review_id: "R4", reviewer: ROSA, reason: "reviewers_policy" }],
    };
    render({});
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    check(ROSA, false);
    await vi.waitFor(() =>
      expect($("[data-rv-reviewers-said]").textContent).toBe("Kept rosa on R4."),
    );
    expect(box(ROSA).checked).toBe(true);
    expect(opt(ROSA).querySelector(".rv-tag")?.textContent).toBe("only here");
  });

  it("with This review, tags its own changes, counts them and resets them", async () => {
    render({
      scoped: true,
      extra: `<label id="rv-rp-opt-policy-security" role="option" aria-selected="false" data-rv-key="policy:security"
        data-rv-group data-rv-size="2" data-rv-handle="security" data-rv-state="none" data-rv-tag="not here">
        <input class="gs-check" type="checkbox" value="policy:security"></label>`,
    });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("sam"));
    expect(rows().slice(0, 4)).toEqual(["# Requested", "dana", "rosa", "security"]);
    expect($("[data-rv-reviewers-changes]").hidden).toBe(false);
    expect($("[data-rv-reviewers-changes-text]").textContent).toBe("1 change on R4 only");
    expect(opt("policy:security").querySelector(".avatar.is-group svg")).not.toBeNull();

    const review = document.querySelector<HTMLInputElement>(
      '[data-rv-reviewers-scope-input][value="review"]',
    )!;
    review.checked = true;
    review.dispatchEvent(new Event("change", { bubbles: true }));
    check(SAM, true);
    await vi.waitFor(() => expect(writes()).toHaveLength(2));
    expect(writes()[0]).toEqual([
      "PUT",
      "/api/v1/me/reviewer-scope",
      JSON.stringify({ scope: "review" }),
      "tok-1",
    ]);
    expect(writes()[1][2]).toBe(JSON.stringify({ reviewer: SAM, scope: "review" }));
    expect(opt(SAM).querySelector(".rv-tag")?.textContent).toBe("only here");
    expect($("[data-rv-reviewers-changes-text]").textContent).toBe("2 changes on R4 only");

    // Checking a "not here" row puts it back on this review.
    check("policy:security", true);
    await vi.waitFor(() => expect(writes()).toHaveLength(3));
    expect(writes()[2][2]).toBe(JSON.stringify({ reviewer: "policy:security", scope: "review" }));
    expect(opt("policy:security").querySelector<HTMLElement>(".rv-tag")?.hidden).toBe(true);

    click($("[data-rv-reviewers-reset]"));
    await vi.waitFor(() => expect(writes()).toHaveLength(4));
    expect(writes()[3]).toEqual(["DELETE", RESET, null, "tok-1"]);
    await vi.waitFor(() => expect($("[data-rv-reviewers-changes]").hidden).toBe(true));
    expect(box(SAM).checked).toBe(false);
  });

  it("offers the groups, those a policy need names first, and a big group's members", async () => {
    groups = [platform, security];
    candidates = many;
    render({ needs: ["needs an LGTM (security)"] });
    click(toggle());
    await vi.waitFor(() =>
      expect(rows()).toEqual([
        "# Requested",
        "dana",
        "rosa",
        "---",
        "# Needed by policy",
        "security",
        "---",
        "# Groups",
        "platform",
        "---",
        "# Suggested",
        "kai",
      ]),
    );
    expect(filter().placeholder).toBe("Search 12 people or groups");
    expect(opt("policy:security").title).toBe("needs an LGTM (security)");
    expect(opt("policy:security").querySelector("[data-rv-members]")).toBeNull();
    const slot = opt("policy:platform").querySelector("[data-rv-members]")!;
    expect(slot.getAttribute("aria-label")).toBe("Show members of platform");

    click(slot);
    await vi.waitFor(() => expect(rows()).toContain("p01"));
    expect($("[data-rv-reviewers-group]").hidden).toBe(false);
    expect($("[data-rv-group-name]").textContent).toBe("platform");
    expect(filter().placeholder).toBe("Search 9 in platform");
    expect(rows().slice(0, 3)).toEqual(["platform", "---", "# Members"]);
    expect(word("policy:platform")).toBe("any 1");
    expect(list().querySelector(".rv-rp-sec .n")?.textContent).toBe("8 of 9");
    expect(rows().at(-1)).toBe("Show 1 more");

    check("policy:platform", true);
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0][2]).toBe(JSON.stringify({ reviewer: "policy:platform", scope: "stack" }));

    click($("[data-rv-reviewers-back]"));
    expect($("[data-rv-reviewers-group]").hidden).toBe(true);
    // Asked for, platform moved up to Requested.
    expect(rows().slice(0, 5)).toEqual(["# Requested", "dana", "rosa", "platform", "---"]);
    expect(list().querySelector(".rv-rp-sec .n")?.textContent).toBe("3");
  });

  it("marks a reviewer GitHub requested and locks it", async () => {
    render({
      extra: `<label id="rv-rp-opt-${SAM}" role="option" aria-selected="true" aria-disabled="true" data-rv-key="${SAM}"
        data-rv-handle="sam" data-rv-state="none" data-rv-word="waiting" data-rv-github data-rv-lock="Requested on GitHub; remove it there">
        <input class="gs-check" type="checkbox" value="${SAM}" checked disabled></label>`,
    });
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    expect(opt(SAM).querySelector(".rv-gh svg")).not.toBeNull();
    expect(box(SAM).disabled).toBe(true);
    expect(opt(SAM).querySelector(".rv-lock")?.getAttribute("title")).toBe(
      "Requested on GitHub; remove it there",
    );
  });

  it("moves with the arrow keys and toggles with Space; Escape closes back to the toggle", async () => {
    render({});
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
    render({ lock: "Only a repo admin can remove a reviewer" });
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
    render({});
    fetchMock.mockImplementation((url: string) => {
      if (url.startsWith(CANDIDATES)) return serve(url);
      return json(403, { error: { code: "reviewers_policy", message: "the policy needs dana" } });
    });
    const toast = vi.fn();
    (window as unknown as { gsShowToast: (m: string) => void }).gsShowToast = toast;
    click(toggle());
    await vi.waitFor(() => expect(rows()).toContain("kai"));
    check(KAI, true);
    await vi.waitFor(() => expect(toast).toHaveBeenCalledWith("the policy needs dana"));
    expect(box(KAI).checked).toBe(false);
    expect(word(KAI)).toBe("");
  });

  it("opens from the status popover's Edit", () => {
    render({});
    click($("#status-edit"));
    expect(panel().hidden).toBe(false);
  });

  it("requests the owners from the status popover without opening the panel", async () => {
    render({});
    const refreshed = vi.fn();
    document.body.addEventListener("gs-review-page-changed", refreshed);
    click($("#request-owners"));
    await vi.waitFor(() => expect(refreshed).toHaveBeenCalled());
    expect(writes()).toEqual([
      ["POST", `${API}/reviewers`, JSON.stringify({ reviewer: "owners", scope: "stack" }), "tok-1"],
    ]);
    expect(panel().hidden).toBe(true);
    document.body.removeEventListener("gs-review-page-changed", refreshed);
  });

  it("holds the header's live refresh while the picker is open and catches up on close", () => {
    render({});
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
    render({});
    toggle().focus();
    const header = $("#rv-header");
    const swap = (name: string, target: Element) =>
      target.dispatchEvent(
        new CustomEvent(name, {
          bubbles: true,
          cancelable: true,
          detail: { target, shouldSwap: true },
        }),
      );
    // Another swap the same change sets off, before and after the
    // header's, neither clears nor takes the hand-off.
    const other = document.createElement("span");
    document.body.appendChild(other);
    swap("htmx:beforeSwap", header);
    swap("htmx:beforeSwap", other);
    const old = toggle();
    render({});
    expect(toggle()).not.toBe(old);
    swap("htmx:afterSettle", other);
    expect(document.activeElement).not.toBe(toggle());
    // htmx settles an outerHTML swap on the element it replaced, which is
    // gone from the page, so the event goes out from <body>.
    document.body.dispatchEvent(
      new CustomEvent("htmx:afterSettle", { bubbles: true, detail: { target: header } }),
    );
    expect(document.activeElement).toBe(toggle());
  });
});
