import { afterEach, describe, expect, it } from "vitest";
import { createCaretMemory } from "./caretMemory";

// A textarea attached to the document, so isConnected and focus behave.
function textarea(value: string): HTMLTextAreaElement {
  const el = document.createElement("textarea");
  el.value = value;
  document.body.appendChild(el);
  return el;
}

const microtask = () => new Promise((r) => queueMicrotask(() => r(null)));

afterEach(() => {
  document.body.innerHTML = "";
});

describe("caretMemory", () => {
  it("carries focus and the selection range to the replacement node", async () => {
    const m = createCaretMemory();
    const before = textarea("half typed");
    before.focus();
    before.setSelectionRange(4, 4);

    m.remember("reply:c1", before);
    before.remove();

    const after = textarea("half typed");
    m.restore("reply:c1", after);
    await microtask();

    expect(document.activeElement).toBe(after);
    expect(after.selectionStart).toBe(4);
    expect(after.selectionEnd).toBe(4);
  });

  it("remembers nothing from a node that did not have focus", async () => {
    const m = createCaretMemory();
    const before = textarea("half typed");
    before.setSelectionRange(4, 4); // never focused

    m.remember("reply:c1", before);
    before.remove();

    const after = textarea("half typed");
    m.restore("reply:c1", after);
    await microtask();

    expect(document.activeElement).not.toBe(after);
  });

  it("does not restore into a different editor", async () => {
    const m = createCaretMemory();
    const before = textarea("half typed");
    before.focus();
    before.setSelectionRange(4, 4);
    m.remember("reply:c1", before);
    before.remove();

    const other = textarea("");
    m.restore("reply:c2", other);
    await microtask();

    expect(document.activeElement).not.toBe(other);
  });

  it("spends a remembered caret on one remount only", async () => {
    const m = createCaretMemory();
    const before = textarea("half typed");
    before.focus();
    before.setSelectionRange(4, 4);
    m.remember("reply:c1", before);
    before.remove();

    const first = textarea("half typed");
    m.restore("reply:c1", first);
    await microtask();
    expect(document.activeElement).toBe(first);

    // A later mount of the same editor (the reader opened it again by hand)
    // must not inherit the old caret and steal focus.
    document.body.focus();
    const second = textarea("half typed");
    m.restore("reply:c1", second);
    await microtask();
    expect(document.activeElement).not.toBe(second);
  });

  it("ignores a node that was never inserted", async () => {
    // renderer.tsx evaluates the line overlay twice per row, so a phantom copy
    // of every editor is built and thrown away. It must not consume the caret.
    const m = createCaretMemory();
    const before = textarea("half typed");
    before.focus();
    before.setSelectionRange(4, 4);
    m.remember("reply:c1", before);
    before.remove();

    const phantom = document.createElement("textarea"); // never appended
    phantom.value = "half typed";
    m.restore("reply:c1", phantom);

    const real = textarea("half typed");
    m.restore("reply:c1", real);
    await microtask();

    expect(document.activeElement).toBe(real);
    expect(real.selectionStart).toBe(4);
  });
});
