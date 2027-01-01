import { describe, expect, it } from "vitest";
import { createSignal, onMount } from "solid-js";
import { fireEvent, render } from "@solidjs/testing-library";
import {
  FileDiffBody,
  blobImageURL,
  inSpan,
  isImagePath,
  isMarkdownPath,
  markdownPreviewURL,
  nameParts,
  pairSplitRows,
  prevNewNums,
} from "./renderer";
import { lineKey, spanMarks } from "./comments";
import type { DiffLine, FileDiff } from "./types";

const ip = (n: number) => n;

function modified(): FileDiff {
  return {
    path: "foo.go",
    old_path: null,
    status: "modified",
    binary: false,
    too_large: false,
    tip_sha: "t",
    base_sha: "b",
    base_tree_sha: "bt",
    hunks: [
      {
        old_start: 1,
        old_lines: 2,
        new_start: 1,
        new_lines: 3,
        lines: [
          { kind: "context", content: "package foo", old_num: ip(1), new_num: ip(1) },
          { kind: "del", content: "old line", old_num: ip(2), new_num: null },
          { kind: "add", content: "new line", old_num: null, new_num: ip(2) },
          { kind: "add", content: "extra", old_num: null, new_num: ip(3) },
        ],
      },
    ],
  };
}

// A hunk that only removes lines: every split row has a null right side, so
// no row can carry a new-side anchor.
function deletionOnly(): FileDiff {
  return {
    ...modified(),
    hunks: [
      {
        old_start: 1,
        old_lines: 1,
        new_start: 1,
        new_lines: 0,
        lines: [{ kind: "del", content: "gone", old_num: ip(1), new_num: null }],
      },
    ],
  };
}

// A hunk that only adds lines: in the "old" projection every rendered line is
// unchanged context, which is the case that reads as "no delta" without a note.
function additionOnly(): FileDiff {
  return {
    ...modified(),
    hunks: [
      {
        old_start: 1,
        old_lines: 1,
        new_start: 1,
        new_lines: 3,
        lines: [
          { kind: "context", content: "package foo", old_num: ip(1), new_num: ip(1) },
          { kind: "add", content: "one", old_num: null, new_num: ip(2) },
          { kind: "add", content: "two", old_num: null, new_num: ip(3) },
        ],
      },
    ],
  };
}

describe("pairSplitRows", () => {
  it("aligns context on both sides and zips del/add runs", () => {
    const lines: DiffLine[] = modified().hunks![0].lines;
    const rows = pairSplitRows(lines);
    // context row, then del↔add pair, then (null↔add) for the extra add.
    expect(rows).toHaveLength(3);
    expect(rows[0].left?.kind).toBe("context");
    expect(rows[0].right?.kind).toBe("context");
    expect(rows[1].left?.kind).toBe("del");
    expect(rows[1].right?.kind).toBe("add");
    expect(rows[2].left).toBeNull();
    expect(rows[2].right?.content).toBe("extra");
  });
});

describe("FileDiffBody unified", () => {
  it("renders one row per line with data-kind and line numbers", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="unified" />);
    const rows = container.querySelectorAll(".diff-row");
    expect(rows).toHaveLength(4);
    const add = container.querySelector('.diff-row[data-kind="add"]')!;
    expect(add.querySelector(".diff-ln-old")!.textContent).toBe(""); // add has no old line
    expect(add.querySelector(".diff-content")!.textContent).toBe("new line");
    const del = container.querySelector('.diff-row[data-kind="del"]')!;
    expect(del.querySelector(".diff-ln-new")!.textContent).toBe(""); // del has no new line
  });

  it("does not pre-color: content carries only data-kind, no color styles", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="unified" />);
    const content = container.querySelector('.diff-content[data-kind="add"]') as HTMLElement;
    expect(content.getAttribute("style")).toBeNull();
  });

  it("keeps the compose trigger separate from the line number text", () => {
    const { container, getByTestId } = render(() => (
      <FileDiffBody diff={modified()} view="unified" onCompose={() => {}} />
    ));
    const trigger = getByTestId("compose-open-foo.go-2");
    const number = trigger.closest(".diff-ln-new")!.querySelector(".diff-ln-text")!;
    expect(number.textContent).toBe("2");
    expect(trigger.textContent).toBe("+");
    expect(container.querySelector(".diff-ln-wrap")).toBeTruthy();
  });

  it("highlights HTML diff lines from the file path", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "templates/card.html",
      hunks: [
        {
          old_start: 1,
          old_lines: 0,
          new_start: 1,
          new_lines: 1,
          lines: [
            { kind: "add", content: `<div class="card">Hello</div>`, old_num: null, new_num: 1 },
          ],
        },
      ],
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" />);
    expect(container.querySelector(".diff-syntax-tag")!.textContent).toBe("div");
    expect(container.querySelector(".diff-syntax-attr")!.textContent).toBe("class");
    expect(container.querySelector(".diff-syntax-string")!.textContent).toBe(`"card"`);
  });

  it("highlights TypeScript diff lines from the file path", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "widgets/app.ts",
      hunks: [
        {
          old_start: 1,
          old_lines: 0,
          new_start: 1,
          new_lines: 1,
          lines: [
            {
              kind: "add",
              content: `export const answer: number = 42;`,
              old_num: null,
              new_num: 1,
            },
          ],
        },
      ],
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" />);
    expect(container.querySelector(".diff-syntax-keyword")!.textContent).toBe("export");
    expect(container.querySelector(".diff-syntax-number")!.textContent).toBe("42");
  });

  it("prefers server-provided html over the client tokenizer", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "main.go",
      hunks: [
        {
          old_start: 1,
          old_lines: 0,
          new_start: 1,
          new_lines: 1,
          lines: [
            {
              kind: "add",
              content: "func main() {}",
              old_num: null,
              new_num: 1,
              html: `<span class="ts-keyword">func</span> main() {}`,
            },
          ],
        },
      ],
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" />);
    // The server's tree-sitter span is injected verbatim...
    expect(container.querySelector(".ts-keyword")!.textContent).toBe("func");
    // ...and the client tokenizer (diff-syntax-*) is not used for that line.
    expect(container.querySelector(".diff-syntax-keyword")).toBeNull();
  });
});

describe("FileDiffBody split", () => {
  it("renders 4-column split rows with per-side data-kind", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="split" />);
    const rows = container.querySelectorAll(".diff-row-split");
    expect(rows).toHaveLength(3);
    const oldSides = container.querySelectorAll(".diff-side-old");
    const newSides = container.querySelectorAll(".diff-side-new");
    expect(oldSides).toHaveLength(3);
    expect(newSides).toHaveLength(3);
  });

  it("pins gutter columns with a colgroup (split only)", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="split" />);
    const cols = container.querySelectorAll("colgroup col");
    expect(cols).toHaveLength(4);
    expect(cols[0]!.className).toBe("diff-col-ln-old");
    expect(cols[2]!.className).toBe("diff-col-ln-new");
    const unified = render(() => <FileDiffBody diff={modified()} view="unified" />);
    expect(unified.container.querySelector("colgroup")).toBeNull();
  });

  it("puts the compose trigger in the new-side gutter, not the old one", () => {
    const { container, getByTestId } = render(() => (
      <FileDiffBody diff={modified()} view="split" onCompose={() => {}} />
    ));
    const trigger = getByTestId("compose-open-foo.go-2");
    expect(trigger.closest(".diff-ln-new")).toBeTruthy();
    expect(container.querySelector(".diff-ln-old .diff-compose-trigger")).toBeNull();
  });

  it("omits the compose trigger on a pure-deletion row (no new-side line)", () => {
    const { container } = render(() => (
      <FileDiffBody diff={deletionOnly()} view="split" onCompose={() => {}} />
    ));
    expect(container.querySelector(".diff-compose-trigger")).toBeNull();
  });

  it("reports the new-side line number when a split trigger is clicked", () => {
    const seen: Array<[string, number]> = [];
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="split"
        onCompose={(file, newNum) => seen.push([file, newNum])}
      />
    ));
    fireEvent.click(getByTestId("compose-open-foo.go-3"));
    expect(seen).toEqual([["foo.go", 3]]);
  });

  it("renders a full-width overlay row beneath the matching new-side line", () => {
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="split"
        overlay={(newNum) => (newNum === 2 ? <span class="ov" data-ov={newNum} /> : null)}
      />
    ));
    const overlays = container.querySelectorAll(".diff-overlay-row");
    expect(overlays).toHaveLength(1);
    const cell = overlays[0].querySelector(".diff-overlay-cell")!;
    // colspan 4 spans both gutters and both code columns: half a pane is too
    // narrow for thread prose, replies, and the composer's action row.
    expect(cell.getAttribute("colspan")).toBe("4");
    expect(cell.querySelector(".diff-overlay-inner .ov")!.getAttribute("data-ov")).toBe("2");
  });

  it("renders the focus-mode marker in the split new gutter", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="split"
        marker={(newNum) =>
          newNum === 2 ? { count: 3, expanded: false, onToggle: () => {} } : null
        }
      />
    ));
    const marker = getByTestId("comment-marker-foo.go-2");
    expect(marker.closest(".diff-ln-new")).toBeTruthy();
    expect(marker.textContent).toContain("3");
  });
});

describe("FileDiffBody new/old projections", () => {
  it("new view drops del lines and keeps context + adds numbered by the new file", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="new" />);
    const rows = container.querySelectorAll(".diff-row");
    expect(rows).toHaveLength(3); // context + 2 adds, del dropped
    expect(container.querySelector('.diff-row[data-kind="del"]')).toBeNull();
    // single-column, not split
    expect(container.querySelector(".diff-row-split")).toBeNull();
    const newNums = [...container.querySelectorAll(".diff-ln-new .diff-ln-text")].map(
      (n) => n.textContent,
    );
    expect(newNums).toEqual(["1", "2", "3"]);
  });

  it("old view drops add lines and keeps context + dels numbered by the old file", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="old" />);
    const rows = container.querySelectorAll(".diff-row");
    expect(rows).toHaveLength(2); // context + del, adds dropped
    expect(container.querySelector('.diff-row[data-kind="add"]')).toBeNull();
    const oldNums = [...container.querySelectorAll(".diff-ln-old")].map((n) => n.textContent);
    expect(oldNums).toEqual(["1", "2"]);
  });

  it("blanks the opposite gutter on context lines in single-side projections", () => {
    // "new" shows only new-file numbers (context's old number is blanked, adds
    // have none); "old" shows only old-file numbers.
    const nv = render(() => <FileDiffBody diff={modified()} view="new" />);
    expect(
      [...nv.container.querySelectorAll(".diff-ln-old")].every((n) => n.textContent === ""),
    ).toBe(true);
    const ov = render(() => <FileDiffBody diff={modified()} view="old" />);
    expect(
      [...ov.container.querySelectorAll(".diff-ln-new .diff-ln-text")].every(
        (n) => n.textContent === "",
      ),
    ).toBe(true);
  });

  it("old view carries no new-side overlay or compose affordance", () => {
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="old"
        onCompose={() => {}}
        overlay={() => <span class="ov" />}
        marker={() => ({ count: 1, expanded: false, onToggle: () => {} })}
      />
    ));
    expect(container.querySelector(".diff-overlay-row")).toBeNull();
    expect(container.querySelector(".diff-compose-trigger")).toBeNull();
    expect(container.querySelector(".diff-comment-marker")).toBeNull();
  });
});

describe("FileDiffBody old-side affordances", () => {
  const oldTriggers = (view: "unified" | "split" | "new" | "old") => {
    const composed: number[] = [];
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view={view}
        onCompose={() => {}}
        onComposeOld={(_f, n) => composed.push(n)}
        oldOverlay={(n) => (n === 2 ? <span class="ov-old" /> : null)}
      />
    ));
    const triggers = [...container.querySelectorAll('[data-testid^="compose-open-old-"]')];
    return { container, triggers, composed };
  };

  for (const view of ["unified", "split", "old"] as const) {
    it(`${view}: only the removed line takes an old-side comment, and its threads sit under it`, () => {
      const { container, triggers, composed } = oldTriggers(view);
      expect(triggers.map((t) => t.getAttribute("data-testid"))).toEqual([
        "compose-open-old-foo.go-2",
      ]);
      fireEvent.click(triggers[0]);
      expect(composed).toEqual([2]);
      const overlay = container.querySelector(".ov-old")!.closest("tr")!;
      const above = overlay.previousElementSibling!;
      expect(above.textContent).toContain("old line");
    });
  }

  it("new view drops the old side's affordances with its lines", () => {
    const { container, triggers } = oldTriggers("new");
    expect(triggers).toEqual([]);
    expect(container.querySelector(".ov-old")).toBeNull();
  });

  it("split view keeps the plain old gutter when the old side has no affordances", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="split" />);
    expect(container.querySelector(".diff-ln-old-split")).toBeNull();
  });
});

describe("hunk header projection", () => {
  const header = (view: "unified" | "split" | "new" | "old") =>
    render(() => <FileDiffBody diff={modified()} view={view} />).container.querySelector(
      ".diff-hunk-header td",
    )!.textContent!;

  it("quotes both sides only where both are rendered", () => {
    expect(header("unified")).toContain("@@ -1,2 +1,3 @@");
    expect(header("split")).toContain("@@ -1,2 +1,3 @@");
  });

  it("quotes just the projected side in new/old, never the filtered one", () => {
    // The old projection drops adds, so a "+1,3" here would advertise lines the
    // body refuses to render — the bug this describe block guards.
    const old = header("old");
    expect(old).toContain("@@ -1,2 @@");
    expect(old).not.toContain("+1,3");
    const nv = header("new");
    expect(nv).toContain("@@ +1,3 @@");
    expect(nv).not.toContain("-1,2");
  });

  it("names what the projection filtered out, and pluralizes", () => {
    // modified() has 2 adds and 1 del.
    expect(header("old")).toContain("2 added lines hidden in this layout");
    expect(header("new")).toContain("1 removed line hidden in this layout");
  });

  it("adds no note where nothing is filtered", () => {
    expect(header("unified")).not.toContain("hidden in this layout");
    expect(header("split")).not.toContain("hidden in this layout");
    // Nothing to hide: an addition-only hunk viewed as "new".
    const { queryByTestId } = render(() => <FileDiffBody diff={additionOnly()} view="new" />);
    expect(queryByTestId("hunk-hidden-note")).toBeNull();
  });

  it("annotates an addition-only hunk whose old-view body is pure context", () => {
    // The reported case: every rendered line is unchanged, so without the note
    // the hunk reads as "no delta here" rather than "delta not shown here".
    const { container, getByTestId } = render(() => (
      <FileDiffBody diff={additionOnly()} view="old" />
    ));
    expect(container.querySelectorAll('.diff-row[data-kind="add"]')).toHaveLength(0);
    expect(getByTestId("hunk-hidden-note").textContent).toContain(
      "2 added lines hidden in this layout",
    );
  });
});

describe("FileDiffBody comment marker", () => {
  it("renders a marker badge on a commented line and toggles on click", () => {
    let toggles = 0;
    const { getByTestId, container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        marker={(newNum) =>
          newNum === 2 ? { count: 3, expanded: false, onToggle: () => (toggles += 1) } : null
        }
      />
    ));
    const marker = getByTestId("comment-marker-foo.go-2");
    expect(marker.textContent).toContain("3");
    // Only the commented line gets a marker.
    expect(container.querySelectorAll(".diff-comment-marker")).toHaveLength(1);
    fireEvent.click(marker);
    expect(toggles).toBe(1);
  });

  it("reflects the expanded state on the marker", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        marker={(newNum) =>
          newNum === 2 ? { count: 1, expanded: true, onToggle: () => {} } : null
        }
      />
    ));
    expect(getByTestId("comment-marker-foo.go-2").classList.contains("is-expanded")).toBe(true);
  });

  it("reactively updates the marker when the expanded signal changes", () => {
    const [expanded, setExpanded] = createSignal(false);
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        marker={(newNum) =>
          newNum === 2
            ? { count: 1, expanded: expanded(), onToggle: () => setExpanded((v) => !v) }
            : null
        }
      />
    ));
    const marker = getByTestId("comment-marker-foo.go-2");
    expect(marker.classList.contains("is-expanded")).toBe(false);
    fireEvent.click(marker);
    expect(marker.classList.contains("is-expanded")).toBe(true);
  });

  it("keeps the marker and compose affordances in the new projection", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="new"
        onCompose={() => {}}
        marker={(newNum) =>
          newNum === 2 ? { count: 1, expanded: false, onToggle: () => {} } : null
        }
      />
    ));
    expect(getByTestId("comment-marker-foo.go-2")).toBeTruthy();
    expect(getByTestId("compose-open-foo.go-2")).toBeTruthy();
  });
});

describe("FileDiffBody header + special cases", () => {
  it("shows the path and status", () => {
    const { container } = render(() => <FileDiffBody diff={modified()} view="unified" />);
    const file = container.querySelector(".diff-file")!;
    expect(file.getAttribute("data-path")).toBe("foo.go");
    expect(file.getAttribute("data-status")).toBe("modified");
  });

  it("shows summary counts and auto-collapse reason in the header", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        summary={{
          added_lines: 2,
          modified_lines: 1,
          removed_lines: 0,
          auto_collapse_reason: "large diff",
        }}
      />
    ));
    const header = getByTestId("diff-file-header");
    expect(header.textContent).toContain("+2");
    expect(header.textContent).toContain("~1");
    // Zero parts are left out, like the review page's size line.
    expect(header.textContent).not.toContain("-0");
    expect(header.textContent).toContain("large diff");
  });

  it("shows old → new for a rename", () => {
    const fd: FileDiff = {
      ...modified(),
      status: "renamed",
      old_path: "old.go",
      path: "new.go",
      hunks: [],
    };
    const { getByTestId } = render(() => <FileDiffBody diff={fd} view="unified" />);
    expect(getByTestId("diff-file-header").textContent).toContain("old.go");
    expect(getByTestId("diff-file-header").textContent).toContain("new.go");
  });

  it("splits a long path so the folders clip first and the name keeps its end", () => {
    const path = "internal/server/handlers/some_extremely_long_file_name_handler_test.go";
    const fd: FileDiff = { ...modified(), path, hunks: [] };
    const { getByTestId } = render(() => <FileDiffBody diff={fd} view="unified" />);
    const header = getByTestId("diff-file-header");
    const label = header.querySelector(".diff-path")!;
    // The text still reads as the plain path, which is also the tooltip.
    expect(label.textContent).toBe(path);
    expect(label.getAttribute("title")).toBe(path);
    expect(header.querySelector(".diff-path-dir")!.textContent).toBe("internal/server/handlers/");
    expect(header.querySelector(".diff-path-tail")!.textContent).toBe("dler_test.go");
  });

  it("renders a binary stub instead of rows", () => {
    const fd: FileDiff = { ...modified(), binary: true, hunks: null };
    const { container, getByTestId } = render(() => <FileDiffBody diff={fd} view="unified" />);
    expect(getByTestId("diff-binary")).toBeTruthy();
    expect(container.querySelectorAll(".diff-row")).toHaveLength(0);
  });

  it("renders a too-large stub instead of rows", () => {
    const fd: FileDiff = { ...modified(), too_large: true, hunks: null };
    const { container, getByTestId } = render(() => <FileDiffBody diff={fd} view="unified" />);
    expect(getByTestId("diff-too-large")).toBeTruthy();
    expect(container.querySelectorAll(".diff-row")).toHaveLength(0);
  });
});

describe("FileDiffBody image preview", () => {
  const repo = "acme/site";
  const srcs = (root: HTMLElement) =>
    Array.from(root.querySelectorAll<HTMLImageElement>(".diff-image-frame img")).map((img) => ({
      side: img.closest(".diff-image-side")!.getAttribute("data-side"),
      src: img.getAttribute("src"),
    }));

  it("blobImageURL escapes segments and flags svg for inline serving", () => {
    expect(blobImageURL(repo, "abc", "docs/img/a b.png")).toBe(
      "/api/v1/repos/acme/site/blob/abc/docs/img/a%20b.png?raw=1",
    );
    expect(blobImageURL(repo, "abc", "logo.SVG")).toBe(
      "/api/v1/repos/acme/site/blob/abc/logo.SVG?raw=1&inline_image=1",
    );
  });

  it("added png: new side only from tip_sha, no binary stub", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "assets/logo.png",
      status: "added",
      binary: true,
      image: true,
      hunks: null,
    };
    const { container, queryByTestId } = render(() => (
      <FileDiffBody diff={fd} view="unified" repo={repo} />
    ));
    expect(srcs(container)).toEqual([
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/assets/logo.png?raw=1" },
    ]);
    expect(queryByTestId("diff-binary")).toBeNull();
    expect(container.querySelector(".diff-image-label")).toBeNull();
  });

  it("deleted svg: old side only from base_sha, hunks still rendered", () => {
    const fd: FileDiff = { ...modified(), path: "icon.svg", status: "deleted", image: true };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" repo={repo} />);
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/icon.svg?raw=1&inline_image=1" },
    ]);
    expect(container.querySelectorAll(".diff-row").length).toBeGreaterThan(0);
  });

  it("svg with switch state: Preview shows the image alone, Diff the markup alone", () => {
    const fd: FileDiff = { ...modified(), path: "icon.svg", image: true };
    const [preview, setPreview] = createSignal(true);
    const { container, getByTestId } = render(() => (
      <FileDiffBody
        diff={fd}
        view="unified"
        repo={repo}
        preview={preview()}
        onPreviewChange={setPreview}
      />
    ));
    expect(srcs(container)).toHaveLength(2);
    expect(container.querySelectorAll(".diff-row")).toHaveLength(0);
    expect(getByTestId("diff-md-preview-tab").getAttribute("aria-pressed")).toBe("true");
    expect(container.querySelector('[role="group"]')?.getAttribute("aria-label")).toBe("SVG view");
    fireEvent.click(getByTestId("diff-md-diff-tab"));
    expect(srcs(container)).toHaveLength(0);
    expect(container.querySelectorAll(".diff-row").length).toBeGreaterThan(0);
  });

  it("png gets no switch even with switch state", () => {
    const fd: FileDiff = { ...modified(), path: "a.png", binary: true, image: true, hunks: null };
    const { container, queryByTestId } = render(() => (
      <FileDiffBody diff={fd} view="unified" repo={repo} preview onPreviewChange={() => {}} />
    ));
    expect(queryByTestId("diff-md-preview-tab")).toBeNull();
    expect(srcs(container)).toHaveLength(2);
  });

  it("modified jpg: labeled old and new sides", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "photo.jpg",
      binary: true,
      image: true,
      hunks: null,
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" repo={repo} />);
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/photo.jpg?raw=1" },
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/photo.jpg?raw=1" },
    ]);
    const labels = Array.from(container.querySelectorAll(".diff-image-label")).map(
      (l) => l.textContent,
    );
    expect(labels).toEqual(["old", "new"]);
  });

  it("renamed: old side loads old_path at base_sha", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "img/new.png",
      old_path: "img/old.png",
      status: "renamed",
      binary: true,
      image: true,
      hunks: null,
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" repo={repo} />);
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/img/old.png?raw=1" },
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/img/new.png?raw=1" },
    ]);
  });

  it("a failed image load degrades to a note instead of a broken image", () => {
    const fd: FileDiff = {
      ...modified(),
      path: "gone.png",
      binary: true,
      image: true,
      hunks: null,
    };
    const { container, getByTestId } = render(() => (
      <FileDiffBody diff={fd} view="unified" repo={repo} />
    ));
    const oldImg = container.querySelector('.diff-image-side[data-side="old"] img')!;
    fireEvent.error(oldImg);
    expect(getByTestId("diff-image-old").querySelector("img")).toBeNull();
    expect(getByTestId("diff-image-old").textContent).toContain("image not available");
    expect(getByTestId("diff-image-new").querySelector("img")).toBeTruthy();
  });

  it("non-image binary keeps the stub; image without repo falls back to it", () => {
    const bin: FileDiff = { ...modified(), path: "blob.bin", binary: true, hunks: null };
    const a = render(() => <FileDiffBody diff={bin} view="unified" repo={repo} />);
    expect(a.getByTestId("diff-binary")).toBeTruthy();
    expect(a.queryByTestId("diff-image-panel")).toBeNull();

    const png: FileDiff = { ...bin, path: "x.png", image: true };
    const b = render(() => <FileDiffBody diff={png} view="unified" />);
    expect(b.getByTestId("diff-binary")).toBeTruthy();
    expect(b.queryByTestId("diff-image-panel")).toBeNull();
  });

  const modifiedPng = (): FileDiff => ({
    ...modified(),
    path: "photo.png",
    binary: true,
    image: true,
    hunks: null,
  });

  it('view "old" projects a modified png to the old side only', () => {
    const { container } = render(() => (
      <FileDiffBody diff={modifiedPng()} view="old" repo={repo} />
    ));
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/photo.png?raw=1" },
    ]);
    expect(container.querySelector(".diff-image-label")).toBeNull();
  });

  it('view "new" projects a modified png to the new side only', () => {
    const { container } = render(() => (
      <FileDiffBody diff={modifiedPng()} view="new" repo={repo} />
    ));
    expect(srcs(container)).toEqual([
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/photo.png?raw=1" },
    ]);
    expect(container.querySelector(".diff-image-label")).toBeNull();
  });

  it('added png under view "old" renders no panel and no binary stub', () => {
    const fd: FileDiff = { ...modifiedPng(), status: "added" };
    const { queryByTestId } = render(() => <FileDiffBody diff={fd} view="old" repo={repo} />);
    expect(queryByTestId("diff-image-panel")).toBeNull();
    expect(queryByTestId("diff-binary")).toBeNull();
  });

  it('view "split" keeps both labeled sides', () => {
    const { container } = render(() => (
      <FileDiffBody diff={modifiedPng()} view="split" repo={repo} />
    ));
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/photo.png?raw=1" },
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/photo.png?raw=1" },
    ]);
    const labels = Array.from(container.querySelectorAll(".diff-image-label")).map(
      (l) => l.textContent,
    );
    expect(labels).toEqual(["old", "new"]);
  });

  it("rename away from an image shows only the old side", () => {
    const fd: FileDiff = {
      ...modifiedPng(),
      path: "foo.txt",
      old_path: "foo.png",
      status: "renamed",
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" repo={repo} />);
    expect(srcs(container)).toEqual([
      { side: "old", src: "/api/v1/repos/acme/site/blob/b/foo.png?raw=1" },
    ]);
    expect(container.querySelector(".diff-image-label")).toBeNull();
  });

  it("rename into an image shows only the new side", () => {
    const fd: FileDiff = {
      ...modifiedPng(),
      path: "foo.png",
      old_path: "foo.txt",
      status: "renamed",
    };
    const { container } = render(() => <FileDiffBody diff={fd} view="unified" repo={repo} />);
    expect(srcs(container)).toEqual([
      { side: "new", src: "/api/v1/repos/acme/site/blob/t/foo.png?raw=1" },
    ]);
    expect(container.querySelector(".diff-image-label")).toBeNull();
  });

  it("isImagePath matches the server's extension set case-insensitively", () => {
    for (const p of ["logo.PNG", "a.jpeg", "b.webp", "c.svg"]) {
      expect(isImagePath(p), p).toBe(true);
    }
    for (const p of ["d.txt", "e.bin"]) {
      expect(isImagePath(p), p).toBe(false);
    }
  });

  it("an image the client cannot preview keeps the binary stub", () => {
    const fd: FileDiff = { ...modifiedPng(), path: "blob.avif" };
    const { getByTestId, queryByTestId } = render(() => (
      <FileDiffBody diff={fd} view="unified" repo={repo} />
    ));
    expect(getByTestId("diff-binary")).toBeTruthy();
    expect(queryByTestId("diff-image-panel")).toBeNull();
  });
});

describe("FileDiffBody overlay slot", () => {
  it("renders an overlay row beneath the matching new-side line", () => {
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        overlay={(newNum) => (newNum === 2 ? <span class="ov" data-ov={newNum} /> : null)}
      />
    ));
    const overlays = container.querySelectorAll(".diff-overlay-row");
    expect(overlays).toHaveLength(1);
    expect(overlays[0].querySelector(".ov")!.getAttribute("data-ov")).toBe("2");
  });

  it("wraps overlay content in the pane-width inner wrapper", () => {
    // .diff-overlay-inner carries the sticky/pane-width CSS that keeps comment
    // threads wrapped at the visible pane even when the code table scrolls.
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        overlay={(newNum) => (newNum === 2 ? <span class="ov" /> : null)}
      />
    ));
    const inner = container.querySelector(".diff-overlay-cell > .diff-overlay-inner");
    expect(inner).toBeTruthy();
    expect(inner!.querySelector(".ov")).toBeTruthy();
  });

  // The overlay factory builds a fresh tree per call. Reading it once to decide
  // the row exists and again to fill it built every comment thread twice and
  // inserted only the second copy; the first still mounted and ran its effects
  // before being dropped. Both views go through the same accessor now.
  it.each(["unified", "split"] as const)("builds each line overlay once (%s)", (view) => {
    const built: number[] = [];
    let mounted = 0;
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view={view}
        overlay={(newNum) => {
          built.push(newNum);
          if (newNum !== 2) return null;
          onMount(() => {
            mounted += 1;
          });
          return <span class="ov" />;
        }}
      />
    ));
    expect(container.querySelectorAll(".diff-overlay-inner .ov")).toHaveLength(1);
    expect(built.filter((n) => n === 2)).toHaveLength(1);
    expect(mounted).toBe(1);
  });
});

describe("FileDiffBody gap expanders", () => {
  // 40-line file, hunks at new 4-7 and 20-22 → gaps 1-3 (top), 8-19 (middle),
  // 23-40 (bottom).
  function gappy(): FileDiff {
    return {
      ...modified(),
      new_blob_lines: 40,
      hunks: [
        {
          old_start: 4,
          old_lines: 3,
          new_start: 4,
          new_lines: 4,
          lines: [{ kind: "context", content: "a", old_num: ip(4), new_num: ip(4) }],
        },
        {
          old_start: 19,
          old_lines: 3,
          new_start: 20,
          new_lines: 3,
          lines: [{ kind: "context", content: "b", old_num: ip(19), new_num: ip(20) }],
        },
      ],
    };
  }

  it("renders an expander row in every gap: top, middle, bottom", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="unified" onExpandGap={() => {}} />
    ));
    getByTestId("diff-gap-1");
    getByTestId("diff-gap-8");
    getByTestId("diff-gap-23");
  });

  it("offers only sensible directions per gap position", () => {
    const { queryByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="unified" onExpandGap={() => {}} />
    ));
    // top gap (3 lines < step): only "all"
    expect(queryByTestId("gap-expand-all-1")).toBeTruthy();
    expect(queryByTestId("gap-expand-up-1")).toBeNull();
    expect(queryByTestId("gap-expand-down-1")).toBeNull();
    // middle gap (12 lines): both directions + all
    expect(queryByTestId("gap-expand-up-8")).toBeTruthy();
    expect(queryByTestId("gap-expand-down-8")).toBeTruthy();
    expect(queryByTestId("gap-expand-all-8")).toBeTruthy();
    // bottom gap: no hunk below → no "up"
    expect(queryByTestId("gap-expand-up-23")).toBeNull();
    expect(queryByTestId("gap-expand-down-23")).toBeTruthy();
  });

  it("reports the clicked gap and kind", () => {
    const calls: Array<[number, number, string]> = [];
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={gappy()}
        view="unified"
        onExpandGap={(gap, kind) => calls.push([gap.start, gap.end, kind])}
      />
    ));
    fireEvent.click(getByTestId("gap-expand-down-8"));
    fireEvent.click(getByTestId("gap-expand-all-23"));
    expect(calls).toEqual([
      [8, 19, "down"],
      [23, 40, "all"],
    ]);
  });

  it("disables the controls while an expansion is in flight", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="unified" onExpandGap={() => {}} expandBusy={true} />
    ));
    expect((getByTestId("gap-expand-all-8") as HTMLButtonElement).disabled).toBe(true);
  });

  it("renders no expanders without onExpandGap or for deleted files", () => {
    const plain = render(() => <FileDiffBody diff={gappy()} view="unified" />);
    expect(plain.container.querySelector(".diff-gap-row")).toBeNull();
    const del = render(() => (
      <FileDiffBody
        diff={{ ...gappy(), status: "deleted" }}
        view="unified"
        onExpandGap={() => {}}
      />
    ));
    expect(del.container.querySelector(".diff-gap-row")).toBeNull();
  });

  it("folds a gap above a hunk into that hunk's header row", () => {
    const { container, getByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="unified" onExpandGap={() => {}} />
    ));
    // Two hunks, both with a gap above: no standalone header rows remain.
    expect(container.querySelectorAll("tr.diff-hunk-header:not(.diff-gap-row)")).toHaveLength(0);
    expect(getByTestId("diff-gap-8").classList.contains("diff-hunk-header")).toBe(true);
    expect(getByTestId("diff-gap-8").textContent).toContain("@@");
    expect(getByTestId("diff-gap-8").textContent).toContain("12 hidden lines");
    // The bottom gap has no hunk below, so it is not a header.
    expect(getByTestId("diff-gap-23").classList.contains("diff-hunk-header")).toBe(false);
  });

  it("spans the split view's four columns", () => {
    const { getByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="split" onExpandGap={() => {}} />
    ));
    const td = getByTestId("diff-gap-8").querySelector("td")!;
    expect(td.getAttribute("colspan")).toBe("4");
  });
});

describe("FileDiffBody block expander", () => {
  function gappy(): FileDiff {
    return {
      ...modified(),
      new_blob_lines: 40,
      hunks: [
        {
          old_start: 4,
          old_lines: 3,
          new_start: 4,
          new_lines: 4,
          lines: [{ kind: "context", content: "a", old_num: ip(4), new_num: ip(4) }],
        },
        {
          old_start: 19,
          old_lines: 3,
          new_start: 20,
          new_lines: 3,
          lines: [{ kind: "context", content: "b", old_num: ip(19), new_num: ip(20) }],
        },
      ],
    };
  }

  it("offers block expansion on steppable gaps and reports the kind", () => {
    const calls: string[] = [];
    const { getByTestId, queryByTestId } = render(() => (
      <FileDiffBody diff={gappy()} view="unified" onExpandGap={(_gap, kind) => calls.push(kind)} />
    ));
    // tiny top gap: no block button; steppable middle/bottom gaps: block button
    expect(queryByTestId("gap-expand-block-1")).toBeNull();
    expect(queryByTestId("gap-expand-block-8")).toBeTruthy();
    expect(queryByTestId("gap-expand-block-23")).toBeTruthy();
    fireEvent.click(getByTestId("gap-expand-block-8"));
    expect(calls).toEqual(["block"]);
  });
});

describe("nameParts", () => {
  it("keeps a short name whole and splits a long one before its last characters", () => {
    expect(nameParts("main.go")).toEqual({ head: "main.go", tail: "" });
    expect(nameParts("some_extremely_long_file_name_handler_test.go")).toEqual({
      head: "some_extremely_long_file_name_han",
      tail: "dler_test.go",
    });
    // Code points, not UTF-16 units: an astral character is never split.
    const { head, tail } = nameParts("emoji_file_name_padding_\u{1F600}_x.go");
    expect(head + tail).toBe("emoji_file_name_padding_\u{1F600}_x.go");
    expect(tail.startsWith("\uDE00")).toBe(false);
  });
});

describe("FileDiffBody markdown preview", () => {
  const md = (over: Partial<FileDiff> = {}): FileDiff => ({
    ...modified(),
    path: "docs/README.md",
    ...over,
  });
  const flush = () => new Promise((r) => setTimeout(r, 0));

  it("builds the render URL and recognizes markdown paths", () => {
    expect(markdownPreviewURL("acme/site", "abc", "docs/a b.md")).toBe(
      "/api/v1/repos/acme/site/blob/abc/docs/a%20b.md?render=markdown",
    );
    expect(isMarkdownPath("README.MD")).toBe(true);
    expect(isMarkdownPath("notes.markdown")).toBe(true);
    expect(isMarkdownPath("foo.go")).toBe(false);
  });

  it("offers the switch only on markdown files with a loader", () => {
    const load = async () => "";
    const a = render(() => <FileDiffBody diff={modified()} view="unified" loadPreview={load} />);
    expect(a.queryByTestId("diff-md-preview-tab")).toBeNull();
    const b = render(() => <FileDiffBody diff={md()} view="unified" />);
    expect(b.queryByTestId("diff-md-preview-tab")).toBeNull();
    const c = render(() => <FileDiffBody diff={md()} view="unified" loadPreview={load} />);
    expect(c.getByTestId("diff-md-preview-tab")).toBeTruthy();
    expect(c.getByTestId("diff-md-diff-tab").getAttribute("aria-pressed")).toBe("true");
    const d = render(() => (
      <FileDiffBody diff={md({ tip_sha: "" })} view="unified" loadPreview={load} />
    ));
    expect(d.queryByTestId("diff-md-preview-tab")).toBeNull();
  });

  it("swaps the diff for the rendered new version, and back", async () => {
    const calls: string[] = [];
    const load = async (sha: string, path: string) => {
      calls.push(`${sha}:${path}`);
      return "<h1>Hello</h1>";
    };
    const [preview, setPreview] = createSignal(false);
    const { container, getByTestId, queryByTestId } = render(() => (
      <FileDiffBody
        diff={md()}
        view="unified"
        loadPreview={load}
        preview={preview()}
        onPreviewChange={setPreview}
      />
    ));
    expect(container.querySelector(".diff-table")).toBeTruthy();
    fireEvent.click(getByTestId("diff-md-preview-tab"));
    await flush();
    expect(calls).toEqual(["t:docs/README.md"]);
    expect(container.querySelector(".diff-table")).toBeNull();
    expect(getByTestId("diff-md-preview").querySelector("article h1")?.textContent).toBe("Hello");
    const article = getByTestId("diff-md-preview").querySelector("article")!;
    expect(article.getAttribute("hx-boost")).toBe("false");
    expect(article.hasAttribute("hx-disable")).toBe(true);
    expect(getByTestId("diff-md-preview-tab").getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(getByTestId("diff-md-diff-tab"));
    expect(queryByTestId("diff-md-preview")).toBeNull();
    expect(container.querySelector(".diff-table")).toBeTruthy();
  });

  it("previews a deleted file at its base and degrades on a failed render", async () => {
    const calls: string[] = [];
    const load = async (sha: string, path: string) => {
      calls.push(`${sha}:${path}`);
      throw new Error("boom");
    };
    const { getByTestId } = render(() => (
      <FileDiffBody diff={md({ status: "deleted" })} view="unified" loadPreview={load} preview />
    ));
    await flush();
    expect(calls).toEqual(["b:docs/README.md"]);
    expect(getByTestId("diff-md-preview").textContent).toContain("Preview not available");
  });

  it("hides the switch and the preview while collapsed", () => {
    const load = async () => "<p>x</p>";
    const { queryByTestId } = render(() => (
      <FileDiffBody diff={md()} view="unified" loadPreview={load} preview collapsed />
    ));
    expect(queryByTestId("diff-md-preview-tab")).toBeNull();
    expect(queryByTestId("diff-md-preview")).toBeNull();
  });
});

describe("line spans", () => {
  // Marks for spans in foo.go, the shape the viewer hands the renderer.
  const marks = (...spans: [number, number][]) => {
    const m = spanMarks(spans.map(([start, end]) => ({ file: "foo.go", start, end })));
    return (n: number) => m.get(lineKey("foo.go", n));
  };
  const rowState = (container: HTMLElement, sel: string) =>
    [...container.querySelectorAll<HTMLElement>(sel)].map((tr) => ({
      n: tr.getAttribute("data-new-num"),
      selected: tr.classList.contains("is-line-selected"),
      thread: tr.classList.contains("in-thread-span"),
    }));

  it("maps each line without a new-side number to the new line above it", () => {
    const h = modified().hunks![0]!;
    const prev = prevNewNums(h);
    expect([...prev.values()]).toEqual([1]);
    expect(prev.get(h.lines[1]!)).toBe(1);
  });

  it("puts a deleted line inside a span only when the span continues past it", () => {
    const m = marks([1, 2]);
    expect(inSpan(m, null, () => 1)).toBe(true); // 1 is inner: 2 follows
    expect(inSpan(m, null, () => 2)).toBe(false); // 2 ends the span
    expect(inSpan(m, 2, () => undefined)).toBe(true);
    expect(inSpan(undefined, 2, () => 1)).toBe(false);
  });

  it("tags unified rows with their new line and paints selection and thread spans", () => {
    const { container } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        spans={{ selected: marks([1, 2]), thread: marks([2, 3]) }}
      />
    ));
    expect(rowState(container, "tr.diff-row")).toEqual([
      { n: "1", selected: true, thread: false },
      { n: null, selected: true, thread: false }, // the deletion between 1 and 2
      { n: "2", selected: true, thread: true },
      { n: "3", selected: false, thread: true },
    ]);
  });

  it("repaints as the selection grows", () => {
    const [sel, setSel] = createSignal<[number, number]>([2, 2]);
    const { container } = render(() => (
      <FileDiffBody diff={modified()} view="unified" spans={{ selected: (n) => marks(sel())(n) }} />
    ));
    const selected = () =>
      rowState(container, "tr.diff-row")
        .filter((r) => r.selected)
        .map((r) => r.n);
    expect(selected()).toEqual(["2"]);
    setSel([2, 3]);
    expect(selected()).toEqual(["2", "3"]);
  });

  it("marks split rows by the new side, a pure-deletion row by the line above", () => {
    const diff: FileDiff = {
      ...modified(),
      hunks: [
        {
          old_start: 1,
          old_lines: 4,
          new_start: 1,
          new_lines: 3,
          lines: [
            { kind: "context", content: "package foo", old_num: ip(1), new_num: ip(1) },
            { kind: "del", content: "a", old_num: ip(2), new_num: null },
            { kind: "del", content: "b", old_num: ip(3), new_num: null },
            { kind: "add", content: "two", old_num: null, new_num: ip(2) },
            { kind: "context", content: "three", old_num: ip(4), new_num: ip(3) },
          ],
        },
      ],
    };
    const { container } = render(() => (
      <FileDiffBody diff={diff} view="split" spans={{ selected: marks([2, 3]) }} />
    ));
    expect(rowState(container, "tr.diff-row-split")).toEqual([
      { n: "1", selected: false, thread: false },
      { n: "2", selected: true, thread: false },
      { n: null, selected: true, thread: false }, // "b" with no right side, inside 2..3
      { n: "3", selected: true, thread: false },
    ]);
  });

  it("hands the pointerdown to onSelectStart with the trigger's line", () => {
    const seen: Array<[string, number]> = [];
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        onCompose={() => {}}
        onSelectStart={(file, n) => seen.push([file, n])}
      />
    ));
    fireEvent.pointerDown(getByTestId("compose-open-foo.go-3"));
    expect(seen).toEqual([["foo.go", 3]]);
  });

  it("passes the click event to onCompose so modifiers can be read", () => {
    let shift: boolean | undefined;
    const { getByTestId } = render(() => (
      <FileDiffBody
        diff={modified()}
        view="unified"
        onCompose={(_f, _n, e) => (shift = e?.shiftKey)}
      />
    ));
    fireEvent.click(getByTestId("compose-open-foo.go-2"), { shiftKey: true });
    expect(shift).toBe(true);
  });
});
