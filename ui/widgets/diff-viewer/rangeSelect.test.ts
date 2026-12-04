import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createRangeDrag, hitLine, orderedSpan, type LineSpan } from "./rangeSelect";

// jsdom has no PointerEvent; a MouseEvent carrying a pointerId is all the
// drag reads.
class FakePointerEvent extends MouseEvent {
  pointerId: number;
  constructor(type: string, init: MouseEventInit & { pointerId?: number } = {}) {
    super(type, { bubbles: true, cancelable: true, ...init });
    this.pointerId = init.pointerId ?? 1;
  }
}

// A file table: rows for new lines 1..5 with a deleted line (no number)
// between 2 and 3 and a thread row after 4. Each row reports a 20px band.
function buildFile(): { fileEl: HTMLElement; rows: Map<number, HTMLElement>; del: HTMLElement } {
  document.body.innerHTML = `
    <div class="diff-file" data-path="a.go"><table><tbody>
      <tr class="diff-row" data-new-num="1"><td><button class="t1">+</button></td></tr>
      <tr class="diff-row" data-new-num="2"><td></td></tr>
      <tr class="diff-row" data-kind="del"><td></td></tr>
      <tr class="diff-row" data-new-num="3"><td></td></tr>
      <tr class="diff-row" data-new-num="4"><td></td></tr>
      <tr class="diff-overlay-row"><td></td></tr>
      <tr class="diff-row" data-new-num="5"><td></td></tr>
    </tbody></table></div>
    <div class="diff-file" data-path="b.go"><table><tbody>
      <tr class="diff-row" data-new-num="9"><td></td></tr>
    </tbody></table></div>`;
  const fileEl = document.querySelector<HTMLElement>('.diff-file[data-path="a.go"]')!;
  const trs = [...fileEl.querySelectorAll("tr")];
  trs.forEach((tr, i) => {
    tr.getBoundingClientRect = () =>
      ({
        top: 100 + i * 20,
        bottom: 120 + i * 20,
        left: 0,
        right: 500,
        width: 500,
        height: 20,
      }) as DOMRect;
  });
  const rows = new Map<number, HTMLElement>();
  for (const tr of trs) {
    const n = tr.getAttribute("data-new-num");
    if (n) rows.set(Number(n), tr);
  }
  return { fileEl, rows, del: trs[2]! };
}

// elementFromPoint stand-in: the row whose band holds y, searched across the
// whole document (so a point over the other file is found too).
function pointAt(all: () => HTMLElement[]) {
  return (_x: number, y: number) =>
    all().find((tr) => {
      const r = tr.getBoundingClientRect();
      return y >= r.top && y < r.bottom;
    }) ?? null;
}

let fromPoint: ReturnType<typeof vi.fn>;
beforeEach(() => {
  vi.stubGlobal("PointerEvent", FakePointerEvent);
  fromPoint = vi.fn();
  (document as unknown as { elementFromPoint: unknown }).elementFromPoint = fromPoint;
});
afterEach(() => {
  vi.unstubAllGlobals();
  delete (document as unknown as { elementFromPoint?: unknown }).elementFromPoint;
  document.body.innerHTML = "";
  document.documentElement.classList.remove("diff-range-dragging");
});

describe("orderedSpan", () => {
  it("orders the two ends whichever way the drag went", () => {
    expect(orderedSpan("a.go", 7, 3)).toEqual({ file: "a.go", start: 3, end: 7 });
    expect(orderedSpan("a.go", 3, 7)).toEqual({ file: "a.go", start: 3, end: 7 });
    expect(orderedSpan("a.go", 4, 4)).toEqual({ file: "a.go", start: 4, end: 4 });
  });
});

describe("hitLine", () => {
  it("reads the new-side line of the row under the point", () => {
    const { fileEl } = buildFile();
    fromPoint.mockImplementation(pointAt(() => [...document.querySelectorAll<HTMLElement>("tr")]));
    expect(hitLine(fileEl, 10, 165)).toBe(3);
  });

  it("returns null over rows that carry no new-side line", () => {
    const { fileEl, del } = buildFile();
    fromPoint.mockReturnValue(del.firstElementChild);
    expect(hitLine(fileEl, 10, 150)).toBeNull();
  });

  it("clamps above the first row and below the last", () => {
    const { fileEl } = buildFile();
    fromPoint.mockReturnValue(null);
    expect(hitLine(fileEl, 10, 20)).toBe(1);
    expect(hitLine(fileEl, 10, 900)).toBe(5);
  });

  it("ignores rows of another file", () => {
    const { fileEl } = buildFile();
    const other = document.querySelector('.diff-file[data-path="b.go"] tr')!;
    fromPoint.mockReturnValue(other);
    // Between the file's first and last rows, so no clamp applies either.
    expect(hitLine(fileEl, 10, 150)).toBeNull();
  });
});

describe("createRangeDrag", () => {
  function setup() {
    const file = buildFile();
    fromPoint.mockImplementation(pointAt(() => [...document.querySelectorAll<HTMLElement>("tr")]));
    const changes: (LineSpan | null)[] = [];
    const commits: { span: LineSpan; anchor: number }[] = [];
    const drag = createRangeDrag({
      onChange: (s) => changes.push(s),
      onCommit: (span, anchor) => commits.push({ span, anchor }),
    });
    const trigger = file.rows.get(1)!.querySelector("button")!;
    // The trigger element only locates the file; the pressed line is passed
    // explicitly, as the renderer does.
    const press = (line: number, init: MouseEventInit = {}) => {
      const e = new FakePointerEvent("pointerdown", { button: 0, clientY: 130, ...init });
      Object.defineProperty(e, "currentTarget", { value: trigger });
      drag.start("a.go", line, e as unknown as PointerEvent);
      return e;
    };
    const move = (y: number) =>
      window.dispatchEvent(new FakePointerEvent("pointermove", { clientY: y }));
    const up = () => window.dispatchEvent(new FakePointerEvent("pointerup"));
    return { drag, changes, commits, press, move, up };
  }

  it("tracks the span while dragging and commits it on release", () => {
    const { drag, changes, commits, press, move, up } = setup();
    const e = press(2);
    expect(e.defaultPrevented).toBe(true);
    expect(drag.active()).toBe(true);
    expect(document.documentElement.classList.contains("diff-range-dragging")).toBe(true);
    move(165); // line 3
    move(150); // the deleted line: keeps 3
    move(185); // line 4
    up();
    expect(changes).toEqual([
      { file: "a.go", start: 2, end: 2 },
      { file: "a.go", start: 2, end: 3 },
      { file: "a.go", start: 2, end: 4 },
    ]);
    expect(commits).toEqual([{ span: { file: "a.go", start: 2, end: 4 }, anchor: 2 }]);
    expect(drag.active()).toBe(false);
    expect(document.documentElement.classList.contains("diff-range-dragging")).toBe(false);
    // The click that ends the press is swallowed, once.
    expect(drag.takeClick()).toBe(true);
    expect(drag.takeClick()).toBe(false);
  });

  it("orders an upward drag and clamps past the file's edge", () => {
    const { commits, press, move, up } = setup();
    press(4);
    move(10); // above the table: pins to line 1
    up();
    expect(commits).toEqual([{ span: { file: "a.go", start: 1, end: 4 }, anchor: 4 }]);
  });

  it("leaves a press that never left its line to the click", () => {
    const { drag, changes, commits, press, up } = setup();
    press(2);
    up();
    expect(commits).toEqual([]);
    expect(changes.at(-1)).toBeNull();
    expect(drag.takeClick()).toBe(false);
  });

  it("drops the selection on Escape without committing", () => {
    const { drag, changes, commits, press, move, up } = setup();
    press(2);
    move(185);
    const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    const pageEsc = vi.fn();
    window.addEventListener("keydown", pageEsc);
    document.body.dispatchEvent(esc);
    window.removeEventListener("keydown", pageEsc);
    expect(esc.defaultPrevented).toBe(true);
    expect(pageEsc).not.toHaveBeenCalled();
    expect(drag.active()).toBe(false);
    expect(changes.at(-1)).toBeNull();
    up();
    expect(commits).toEqual([]);
    // The release still to come must not open a single-line composer.
    expect(drag.takeClick()).toBe(true);
  });

  it("ignores a shift-press (that is a shift-click) and non-primary buttons", () => {
    const { drag, press } = setup();
    press(2, { shiftKey: true });
    expect(drag.active()).toBe(false);
    press(2, { button: 2 });
    expect(drag.active()).toBe(false);
  });
});
