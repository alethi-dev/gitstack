import { beforeAll, beforeEach, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/changelog.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/changelog.js?raw";

type Entry = { slug: string; web?: boolean; cli?: boolean };

// page renders /changelog's day cards and days list the way
// ui/views/site_changelog.templ does.
function page(days: Record<string, Entry[]>): string {
  const ids = Object.keys(days);
  const entry = (e: Entry) =>
    `<article id="${e.slug}" data-slug="${e.slug}"${e.web ? " data-web" : ""}${e.cli ? " data-cli" : ""}></article>`;
  return `<div data-changelog>
    ${["all", "web", "cli"].map((f) => `<button data-changelog-filter="${f}" aria-checked="${f === "all"}">${f}</button>`).join("")}
    <p data-changelog-empty hidden>Nothing here yet.</p>
    ${ids
      .map(
        (id) =>
          `<section id="${id}" data-changelog-day><span data-changelog-count>${days[id].length} changes</span>${days[id].map(entry).join("")}</section>`,
      )
      .join("")}
    <nav>${ids.map((id) => `<a href="#${id}" data-changelog-toc="${id}"></a>`).join("")}</nav>
  </div>`;
}

const days: Record<string, Entry[]> = {
  "day-2026-10-04": [
    { slug: "a", web: true, cli: true },
    { slug: "b", cli: true },
  ],
  "day-2026-10-03": [{ slug: "c", web: true }],
  "day-2026-10-02": [{ slug: "d", cli: true }],
};

const click = (filter: string) =>
  document.querySelector<HTMLElement>(`[data-changelog-filter="${filter}"]`)!.click();

const visible = (sel: string, attr: string) =>
  [...document.querySelectorAll<HTMLElement>(sel)]
    .filter((el) => !el.hidden)
    .map((el) => el.getAttribute(attr));

describe("changelog.js", () => {
  beforeAll(() => {
    new Function(src)();
  });

  beforeEach(() => {
    document.body.innerHTML = page(days);
  });

  it("hides the entries a filter leaves out, and the days left empty", () => {
    click("web");
    expect(visible("[data-slug]", "data-slug")).toEqual(["a", "c"]);
    expect(visible("[data-changelog-day]", "id")).toEqual(["day-2026-10-04", "day-2026-10-03"]);
    expect(visible("[data-changelog-toc]", "data-changelog-toc")).toEqual([
      "day-2026-10-04",
      "day-2026-10-03",
    ]);
    click("cli");
    expect(visible("[data-slug]", "data-slug")).toEqual(["a", "b", "d"]);
    expect(visible("[data-changelog-day]", "id")).toEqual(["day-2026-10-04", "day-2026-10-02"]);
    click("all");
    expect(visible("[data-slug]", "data-slug")).toEqual(["a", "b", "c", "d"]);
  });

  it("recounts each day's changes", () => {
    const count = () =>
      document.querySelector('[id="day-2026-10-04"] [data-changelog-count]')!.textContent;
    click("web");
    expect(count()).toBe("1 change");
    click("all");
    expect(count()).toBe("2 changes");
  });

  it("shows the empty note when nothing matches", () => {
    document.body.innerHTML = page({ "day-2026-10-03": [{ slug: "c", web: true }] });
    const empty = () => document.querySelector<HTMLElement>("[data-changelog-empty]")!.hidden;
    click("cli");
    expect(empty()).toBe(false);
    click("all");
    expect(empty()).toBe(true);
  });

  it("marks the picked filter checked", () => {
    click("web");
    const checked = [...document.querySelectorAll('[aria-checked="true"]')].map((el) =>
      el.getAttribute("data-changelog-filter"),
    );
    expect(checked).toEqual(["web"]);
  });
});
