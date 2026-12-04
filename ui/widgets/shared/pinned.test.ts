import { beforeAll, beforeEach, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/pinned.js), not
// a module: load its source and run it once against jsdom.
import src from "../../static/pinned.js?raw";

// row renders one checklist row the way pinned.templ does.
function row(name: string, order: number, pinned: boolean, disabled = false): string {
  return `<li data-pin-row data-pin-name="${name}" data-pin-order="${order}" draggable="${pinned}">
    <label><input type="checkbox" name="repo" value="id-${name}" ${pinned ? "checked" : ""} ${disabled ? "disabled" : ""}/>${name}</label>
  </li>`;
}

function picker(rows: string): string {
  return `<details data-popover data-pin-picker open>
    <summary>Customize</summary>
    <div role="dialog">
      <form data-pin-form data-pin-max="3">
        <input type="search" data-pin-filter />
        <ul data-pin-list>${rows}<li class="hidden" data-pin-nomatch>No matching repositories</li></ul>
        <span data-pin-count>2 of 3</span>
        <button type="button" data-pin-cancel>Cancel</button>
        <button type="submit">Save</button>
      </form>
    </div>
  </details>`;
}

const $ = (sel: string) => document.querySelector(sel) as HTMLElement;
const box = (name: string) => $(`[data-pin-name="${name}"] input`) as HTMLInputElement;
const names = () =>
  Array.from(document.querySelectorAll("[data-pin-row]")).map(
    (r) => (r.querySelector("input")!.checked ? "*" : "") + r.getAttribute("data-pin-name"),
  );
const count = () => $("[data-pin-count]").textContent;

function toggle(name: string) {
  const b = box(name);
  b.checked = !b.checked;
  b.dispatchEvent(new Event("change", { bubbles: true }));
}

function key(target: Element, init: KeyboardEventInit): KeyboardEvent {
  const evt = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(evt);
  return evt;
}

describe("pinned.js", () => {
  beforeAll(() => {
    new Function(src)();
  });

  beforeEach(() => {
    document.body.innerHTML = picker(
      row("web", 0, true) +
        row("api", 1, true) +
        `<li data-pin-divider></li>` +
        row("blog", 2, false) +
        row("cli", 3, false) +
        row("docs", 4, false),
    );
  });

  it("moves a checked row to the end of the pins and caps the list", () => {
    toggle("cli");
    expect(names()).toEqual(["*web", "*api", "*cli", "blog", "docs"]);
    expect(count()).toBe("3 of 3");
    expect(box("blog").disabled).toBe(true);
    expect(box("docs").disabled).toBe(true);
    expect($('[data-pin-name="cli"]').getAttribute("draggable")).toBe("true");

    toggle("web");
    expect(names()).toEqual(["*api", "*cli", "web", "blog", "docs"]);
    expect(count()).toBe("2 of 3");
    expect(box("blog").disabled).toBe(false);
  });

  it("filters rows by name", () => {
    const filter = $("[data-pin-filter]") as HTMLInputElement;
    filter.value = "LO";
    filter.dispatchEvent(new Event("input", { bubbles: true }));
    const shown = Array.from(document.querySelectorAll<HTMLElement>("[data-pin-row]"))
      .filter((r) => !r.hidden)
      .map((r) => r.getAttribute("data-pin-name"));
    expect(shown).toEqual(["blog"]);
    expect($("[data-pin-nomatch]").classList.contains("hidden")).toBe(true);

    filter.value = "zzz";
    filter.dispatchEvent(new Event("input", { bubbles: true }));
    expect($("[data-pin-nomatch]").classList.contains("hidden")).toBe(false);
    expect(key(filter, { key: "Enter" }).defaultPrevented).toBe(true);
  });

  it("reorders pins with Alt+Arrow keys, keeping focus", () => {
    box("api").focus();
    expect(key(box("api"), { key: "ArrowUp", altKey: true }).defaultPrevented).toBe(true);
    expect(names()).toEqual(["*api", "*web", "blog", "cli", "docs"]);
    expect(document.activeElement).toBe(box("api"));
    // The top pin goes no higher, and unpinned rows do not move.
    key(box("api"), { key: "ArrowUp", altKey: true });
    key(box("cli"), { key: "ArrowUp", altKey: true });
    expect(names()).toEqual(["*api", "*web", "blog", "cli", "docs"]);
    key(box("api"), { key: "ArrowDown", altKey: true });
    expect(names()).toEqual(["*web", "*api", "blog", "cli", "docs"]);
  });

  it("Cancel puts the saved list back and closes", () => {
    toggle("web");
    toggle("docs");
    key(box("docs"), { key: "ArrowUp", altKey: true });
    ($("[data-pin-cancel]") as HTMLButtonElement).click();
    expect(names()).toEqual(["*web", "*api", "blog", "cli", "docs"]);
    expect(count()).toBe("2 of 3");
    expect($("[data-pin-picker]").hasAttribute("open")).toBe(false);
  });

  it("Escape closes the open popover and returns focus to its button", () => {
    toggle("blog");
    box("blog").focus();
    const evt = key(box("blog"), { key: "Escape" });
    expect(evt.defaultPrevented).toBe(true);
    expect($("[data-pin-picker]").hasAttribute("open")).toBe(false);
    expect(document.activeElement).toBe($("summary"));
    expect(names()).toEqual(["*web", "*api", "blog", "cli", "docs"]);
    // With nothing open, Escape is left alone.
    expect(key(document.body, { key: "Escape" }).defaultPrevented).toBe(false);
  });
});
