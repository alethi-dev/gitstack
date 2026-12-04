import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { installPopovers } from "./popovers";

function build() {
  document.body.innerHTML = `
    <footer>
      <button id="t1" data-popover-trigger aria-controls="p1" aria-expanded="false">Patch</button>
      <div id="p1" role="menu" hidden>
        <a id="i1" role="menuitem" href="#a">one</a>
        <a id="i2" role="menuitem" href="#b" aria-current="true">two</a>
        <a id="i3" role="menuitem" href="#c">three</a>
        <button id="i4" role="menuitemcheckbox" aria-checked="false">toggle</button>
      </div>
      <button id="t2" data-popover-trigger aria-controls="p2" aria-expanded="false">Checks</button>
      <div id="p2" role="dialog" hidden><input id="field" /></div>
      <button id="outside">elsewhere</button>
    </footer>`;
  const $ = (id: string) => document.getElementById(id)!;
  return { $ };
}

function click(el: Element, detail = 1) {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, detail }));
}

function key(el: Element, k: string) {
  el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
}

describe("review bar popovers", () => {
  let dispose: () => void;
  beforeEach(() => {
    dispose = installPopovers();
  });
  afterEach(() => {
    dispose();
    document.body.innerHTML = "";
  });

  it("toggles a panel from its trigger and keeps only one open", () => {
    const { $ } = build();
    click($("t1"));
    expect($("p1").hidden).toBe(false);
    expect($("t1").getAttribute("aria-expanded")).toBe("true");

    click($("t2"));
    expect($("p1").hidden).toBe(true);
    expect($("t1").getAttribute("aria-expanded")).toBe("false");
    expect($("p2").hidden).toBe(false);

    click($("t2"));
    expect($("p2").hidden).toBe(true);
  });

  it("closes on an outside click but not on a click inside a non-item", () => {
    const { $ } = build();
    click($("t2"));
    click($("field"));
    expect($("p2").hidden).toBe(false);
    click($("outside"));
    expect($("p2").hidden).toBe(true);
  });

  it("closes a menu when an item is activated, but not for a checkbox item", () => {
    const { $ } = build();
    click($("t1"));
    click($("i4"));
    expect($("p1").hidden).toBe(false);
    $("i3").addEventListener("click", (e) => e.preventDefault());
    click($("i3"));
    expect($("p1").hidden).toBe(true);
  });

  it("swallows Escape, closes, and returns focus to the trigger", () => {
    const { $ } = build();
    const windowKeys = vi.fn();
    window.addEventListener("keydown", windowKeys);
    click($("t1"), 0);
    key($("i2"), "Escape");
    expect($("p1").hidden).toBe(true);
    expect(document.activeElement).toBe($("t1"));
    expect(windowKeys).not.toHaveBeenCalled();
    window.removeEventListener("keydown", windowKeys);
  });

  it("focuses the current item when opened from the keyboard and arrows through items", () => {
    const { $ } = build();
    click($("t1"), 0);
    expect(document.activeElement).toBe($("i2"));
    key($("i2"), "ArrowDown");
    expect(document.activeElement).toBe($("i3"));
    key($("i3"), "ArrowDown");
    expect(document.activeElement).toBe($("i4"));
    key($("i4"), "ArrowDown");
    expect(document.activeElement).toBe($("i1"));
    key($("i1"), "ArrowUp");
    expect(document.activeElement).toBe($("i4"));
    key($("i4"), "Home");
    expect(document.activeElement).toBe($("i1"));
  });

  it("leaves focus alone when opened with the mouse", () => {
    const { $ } = build();
    $("t1").focus();
    click($("t1"), 1);
    expect(document.activeElement).toBe($("t1"));
  });

  it("closes when focus moves outside the panel and trigger", () => {
    const { $ } = build();
    click($("t2"));
    $("field").focus();
    expect($("p2").hidden).toBe(false);
    $("outside").focus();
    expect($("p2").hidden).toBe(true);
  });
});
