import { beforeAll, beforeEach, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/theme.js), not a
// module: load its source and run it once against jsdom.
import src from "../../static/theme.js?raw";

// readme renders a README's light/dark pictures the way repository markdown
// does: a <source> per scheme query in front of a fallback <img>.
function readme(...queries: string[]): string {
  return queries
    .map((q) => `<picture><source media="${q}" srcset="x.svg"><img src="y.svg"></picture>`)
    .join("");
}

const medias = () =>
  [...document.querySelectorAll("picture > source")].map((s) => s.getAttribute("media"));

const toggle = () => document.querySelector<HTMLElement>("[data-theme-toggle]")!.click();

describe("theme.js pictures", () => {
  beforeAll(() => {
    // No view transitions in jsdom, so a switch applies at once; theme.js
    // reads reduced motion before it looks for the API.
    window.matchMedia = ((q: string) => ({ matches: false, media: q })) as typeof window.matchMedia;
    document.documentElement.setAttribute("data-theme", "dark");
    document.body.innerHTML =
      `<button data-theme-toggle></button>` + readme("(prefers-color-scheme: dark)");
    new Function(src)();
  });

  beforeEach(() => {
    document.documentElement.setAttribute("data-theme", "dark");
  });

  it("follows the theme on load", () => {
    expect(medias()).toEqual(["all"]);
    expect(document.querySelector("source")!.getAttribute("data-gs-media")).toBe(
      "(prefers-color-scheme: dark)",
    );
  });

  it("swaps on a toggle both ways, working from the saved query", () => {
    document.body.innerHTML =
      `<button data-theme-toggle></button>` +
      readme("(prefers-color-scheme: dark)", "(prefers-color-scheme:LIGHT)");
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap", { bubbles: true }));
    expect(medias()).toEqual(["all", "not all"]);
    toggle();
    expect(document.documentElement.getAttribute("data-theme")).toBe("light");
    expect(medias()).toEqual(["not all", "all"]);
    toggle();
    expect(medias()).toEqual(["all", "not all"]);
  });

  it("syncs markdown an htmx swap brings in", () => {
    document.documentElement.setAttribute("data-theme", "light");
    document.body.innerHTML = readme("(prefers-color-scheme: dark)");
    expect(medias()).toEqual(["(prefers-color-scheme: dark)"]);
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap", { bubbles: true }));
    expect(medias()).toEqual(["not all"]);
  });

  it("switches sources the server rendered for the theme", () => {
    // markdown.ThemePictureSources: each source already answers for the
    // page's theme, its original query in data-gs-media.
    document.body.innerHTML =
      `<button data-theme-toggle></button>` +
      `<picture><source media="all" data-gs-media="(prefers-color-scheme: dark)" srcset="x.svg">` +
      `<source media="not all" data-gs-media="(prefers-color-scheme: light)" srcset="z.svg">` +
      `<img src="y.svg"></picture>`;
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap", { bubbles: true }));
    expect(medias()).toEqual(["all", "not all"]);
    toggle();
    expect(medias()).toEqual(["not all", "all"]);
    toggle();
    expect(medias()).toEqual(["all", "not all"]);
  });

  it("keeps the other conditions of an and-query", () => {
    document.body.innerHTML = readme(
      "(min-width: 600px) and (prefers-color-scheme: dark)",
      "screen and (prefers-color-scheme: light)",
    );
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap", { bubbles: true }));
    expect(medias()).toEqual(["(min-width: 600px)", "not all"]);
  });

  it("leaves lists, not, or and scheme-free queries alone", () => {
    const left = [
      "(prefers-color-scheme: dark), print",
      "not (prefers-color-scheme: dark)",
      "not screen and (prefers-color-scheme: dark)",
      "(min-width: 600px) or (prefers-color-scheme: dark)",
      "(min-width: 600px)",
    ];
    document.body.innerHTML = readme(...left);
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap", { bubbles: true }));
    expect(medias()).toEqual(left);
  });
});
