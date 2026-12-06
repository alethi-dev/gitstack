import { describe, it, expect, afterEach, vi } from "vitest";
import { render, screen, fireEvent, cleanup } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import {
  ReviewPane,
  chipState,
  landPlan,
  hunkHeader,
  splitRows,
  type DiffLine,
  type HomeReview,
} from "./ReviewPane";

const line = (kind: DiffLine["kind"], old: number, nw: number): DiffLine => ({
  kind,
  old,
  new: nw,
  html: "",
});

function review(id: string, title: string): HomeReview {
  return {
    id,
    title,
    path: "billing/x.go",
    status: "modified",
    adds: 10,
    dels: 1,
    patch: 1,
    lines: [line("ctx", 1, 1), line("del", 2, 0), line("add", 0, 2), line("add", 0, 3)],
  };
}
const reviews = ["R1", "R2", "R3", "R4"].map((id) => review(id, `billing: ${id.toLowerCase()}`));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

describe("landPlan", () => {
  const ids = ["R1", "R2", "R3"];
  it("lands approved reviews bottom-up through the shown one", () => {
    const s = { current: "R2", approved: { R1: true, R2: true, R3: true }, landed: {} };
    expect(landPlan(ids, s)).toEqual({ ids: ["R1", "R2"], blocker: null });
  });
  it("stops at the first review without an LGTM and skips landed ones", () => {
    const s = { current: "R3", approved: { R1: true, R2: false, R3: true }, landed: { R1: true } };
    expect(landPlan(ids, s)).toEqual({ ids: [], blocker: "R2" });
  });
});

describe("chipState", () => {
  const ids = ["R1", "R2", "R3"];
  it("names the header chip as the review page does", () => {
    const at = (current: string, approved: Record<string, boolean>, landed = {}) =>
      chipState(ids, { current, approved, landed });
    expect(at("R2", { R1: true })).toBe("need");
    expect(at("R2", { R1: true, R2: true })).toBe("ready");
    // A review below without its LGTM holds the land, so the chip waits.
    expect(at("R2", { R2: true })).toBe("need");
    expect(at("R1", { R1: true }, { R1: true })).toBe("landed");
  });
});

describe("hunkHeader", () => {
  const lines = reviews[0].lines;
  it("projects the header onto the layout and says what it hid", () => {
    expect(hunkHeader(lines, "unified")).toEqual({ text: "@@ -1,2 +1,3 @@", hidden: "" });
    expect(hunkHeader(lines, "new")).toEqual({
      text: "@@ +1,3 @@",
      hidden: "1 removed line hidden in this layout",
    });
    expect(hunkHeader(lines, "old")).toEqual({
      text: "@@ -1,2 @@",
      hidden: "2 added lines hidden in this layout",
    });
  });
});

describe("splitRows", () => {
  it("pairs a run of removals with the additions after it", () => {
    const rows = splitRows(reviews[0].lines);
    expect(rows.map(([l, r]) => [l?.kind ?? null, r?.kind ?? null])).toEqual([
      ["ctx", "ctx"],
      ["del", "add"],
      [null, "add"],
    ]);
  });
});

describe("ReviewPane", () => {
  it("gives R2 its LGTM on the beat unless the visitor is driving", () => {
    vi.useFakeTimers();
    const { container } = render(() => <ReviewPane reviews={reviews} beatMs={100} />);
    expect(container.querySelector(".hm-rp")).not.toHaveClass("has-lgtm");
    vi.advanceTimersByTime(100);
    expect(container.querySelector(".hm-rp")).toHaveClass("has-lgtm");
    expect(screen.getByRole("button", { name: "Land 2 reviews" })).toBeEnabled();
  });

  it("moves the header's chip and ribbon with LGTM, land and picks", () => {
    vi.useFakeTimers();
    const { container } = render(() => <ReviewPane reviews={reviews} beatMs={60_000} />);
    const chip = () => container.querySelector(".hm-rp-chip")!;
    const segs = () =>
      [...container.querySelectorAll(".hm-rp-ribsegs button")].map((b) => b.className);
    expect(chip()).toHaveAttribute("data-state", "need");
    expect(chip()).toHaveTextContent("Needs LGTM");
    // The id sits before the title; no LGTM yet, so the meta row names none.
    expect(container.querySelector(".hm-rp-title .hm-rp-tid")).toHaveTextContent("R2");
    expect(container.querySelector(".hm-rp-lgtm")).toBeNull();
    expect(segs()).toEqual([
      "hm-rp-ribseg is-ok",
      "hm-rp-ribseg is-need is-current",
      "hm-rp-ribseg is-need",
      "hm-rp-ribseg is-need",
    ]);
    expect(container.querySelector(".hm-rp-pos")).toHaveTextContent("2 of 4");
    fireEvent.click(screen.getByRole("button", { name: "LGTM" }));
    expect(chip()).toHaveAttribute("data-state", "ready");
    expect(chip()).toHaveTextContent("Approved");
    expect(container.querySelector(".hm-rp-lgtm")).toHaveTextContent("LGTM");
    fireEvent.click(screen.getByRole("button", { name: "Land 2 reviews" }));
    vi.advanceTimersByTime(2000);
    expect(chip()).toHaveAttribute("data-state", "landed");
    // A landed review says so in a notice row.
    expect(container.querySelector(".hm-rp-notice")).toHaveTextContent(
      "Landed just now by acme · with the review below it",
    );
    expect(segs().slice(0, 2)).toEqual([
      "hm-rp-ribseg is-landed",
      "hm-rp-ribseg is-landed is-current",
    ]);
    // A segment picks its review, like a rail row.
    fireEvent.click(screen.getByRole("button", { name: /^R4 .*needs an LGTM$/ }));
    expect(container.querySelector(".hm-rp-tid")).toHaveTextContent("R4");
    expect(container.querySelector(".hm-rp-pos")).toHaveTextContent("4 of 4");
  });

  it("lands the stack in order through the shown review", () => {
    vi.useFakeTimers();
    const { container } = render(() => <ReviewPane reviews={reviews} beatMs={60_000} />);
    fireEvent.click(screen.getByRole("button", { name: "LGTM" }));
    fireEvent.click(screen.getByRole("button", { name: "Land 2 reviews" }));
    expect(screen.getByRole("button", { name: "Landing…" })).toBeDisabled();
    vi.advanceTimersByTime(2000);
    expect(screen.getByRole("status")).toHaveTextContent("Landed in main");
    const rows = [...container.querySelectorAll(".hm-rp-stack button")];
    expect(rows.map((r) => r.classList.contains("is-landed"))).toEqual([true, true, false, false]);
    // The beat never fires once the visitor has acted.
    vi.advanceTimersByTime(60_000);
    fireEvent.click(rows[2]);
    expect(container.querySelector(".hm-rp")).not.toHaveClass("has-lgtm");
  });

  it("closes the ··· menu on Escape and returns focus to its button", () => {
    render(() => <ReviewPane reviews={reviews} beatMs={60_000} />);
    const more = screen.getByRole("button", { name: "More actions" });
    fireEvent.click(more);
    expect(screen.getByRole("menu")).toBeInTheDocument();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  });

  it("returns focus to the ··· button after Reset demo", () => {
    render(() => <ReviewPane reviews={reviews} beatMs={60_000} />);
    const more = screen.getByRole("button", { name: "More actions" });
    fireEvent.click(more);
    fireEvent.click(screen.getByRole("menuitem", { name: "Reset demo" }));
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("button", { name: "More actions" })).toHaveFocus();
  });
});
