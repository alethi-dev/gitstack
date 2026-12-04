import { beforeAll, beforeEach, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/site-docs.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/site-docs.js?raw";

// page is a docs page's reader frame the way ui/views/site_reader.templ
// and site_docs.templ render it, cut down to what site-docs.js reads.
const page = `
  <button class="sd-focus-btn" data-site-focus-toggle aria-label="Enter focus mode">Focus</button>
  <div data-site-reader>
    <nav data-site-picker>
      <button data-site-picker-toggle aria-expanded="false" aria-label="Show docs list">Reviews</button>
      <div data-site-picker-panel><a href="/docs/limits">Limits</a></div>
    </nav>
    <article data-site-article>
      <div class="site-prose"><h2 id="one">One</h2><h2 id="two">Two</h2></div>
    </article>
    <div data-site-toc>
      <a href="#one" data-site-toc-link="one">One</a>
      <a href="#two" data-site-toc-link="two">Two</a>
    </div>
    <div data-blog-rail>
      <button id="blog-rail-tab-toc" data-blog-rail-tab="toc" aria-selected="true">Contents</button>
      <button id="blog-rail-tab-map" data-blog-rail-tab="map" aria-selected="false">Map</button>
      <div role="tabpanel" aria-labelledby="blog-rail-tab-toc">
        <div data-blog-rail-view="toc"></div>
        <div data-blog-rail-view="map" hidden></div>
      </div>
    </div>
  </div>`;

const $ = <T extends HTMLElement = HTMLElement>(sel: string) => document.querySelector<T>(sel)!;
const key = (k: string) =>
  document.body.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true }));
const focused = () => document.documentElement.hasAttribute("data-site-focus");

describe("site-docs.js", () => {
  beforeAll(() => {
    document.body.innerHTML = page;
    window.scrollTo = () => {};
    window.matchMedia = ((q: string) => ({
      matches: false,
      media: q,
    })) as unknown as typeof window.matchMedia;
    // jsdom has no modal dialogs.
    HTMLDialogElement.prototype.showModal = function (this: HTMLDialogElement) {
      this.open = true;
    };
    HTMLDialogElement.prototype.close = function (this: HTMLDialogElement) {
      this.open = false;
      this.dispatchEvent(new Event("close"));
    };
    new Function(src)();
  });
  beforeEach(() => {
    document.body.innerHTML = page;
    document.documentElement.removeAttribute("data-site-focus");
  });

  it("toggles focus mode with f and the button, and leaves it with Escape", () => {
    key("f");
    expect(focused()).toBe(true);
    key("Escape");
    expect(focused()).toBe(false);
    $("[data-site-focus-toggle]").click();
    expect(focused()).toBe(true);
    expect($(".sd-focus-btn").getAttribute("aria-label")).toBe("Exit focus mode");
  });

  it("ignores f typed into a field, and off a reader page", () => {
    const input = document.createElement("input");
    document.body.appendChild(input);
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "f", bubbles: true }));
    expect(focused()).toBe(false);
    $("[data-site-reader]").remove();
    key("f");
    expect(focused()).toBe(false);
  });

  it("marks a clicked contents entry and puts its id in the URL", () => {
    $('[data-site-toc-link="two"]').click();
    expect($('[data-site-toc-link="two"]').classList.contains("is-active")).toBe(true);
    expect($('[data-site-toc-link="one"]').classList.contains("is-active")).toBe(false);
    expect(window.location.hash).toBe("#two");
  });

  it("marks the first contents entry before any heading is passed", async () => {
    // jsdom lays nothing out, so every heading reads as at the top; push
    // them below the fold. scrollend ends any earlier click's pause.
    document.querySelectorAll("h2").forEach((h) => {
      h.getBoundingClientRect = () => ({ top: 500 }) as DOMRect;
    });
    window.dispatchEvent(new Event("scrollend"));
    window.dispatchEvent(new Event("scroll"));
    await new Promise((done) => requestAnimationFrame(done));
    expect($('[data-site-toc-link="one"]').classList.contains("is-active")).toBe(true);
    expect($('[data-site-toc-link="two"]').classList.contains("is-active")).toBe(false);
  });

  it("opens a left card's disclosure and closes it on an outside click or Escape", () => {
    const open = () => $("[data-site-picker]").hasAttribute("data-open");
    $("[data-site-picker-toggle]").click();
    expect(open()).toBe(true);
    expect($("[data-site-picker-toggle]").getAttribute("aria-label")).toBe("Hide docs list");
    document.body.click();
    expect(open()).toBe(false);
    expect($("[data-site-picker-toggle]").getAttribute("aria-label")).toBe("Show docs list");
    $("[data-site-picker-toggle]").click();
    key("Escape");
    expect(open()).toBe(false);
  });

  it("switches the blog rail's tabs", () => {
    $("#blog-rail-tab-map").click();
    expect($("#blog-rail-tab-map").getAttribute("aria-selected")).toBe("true");
    expect($('[data-blog-rail-view="map"]').hidden).toBe(false);
    expect($('[data-blog-rail-view="toc"]').hidden).toBe(true);
    expect($('[role="tabpanel"]').getAttribute("aria-labelledby")).toBe("blog-rail-tab-map");
    const arrow = (k: string) =>
      document.activeElement!.dispatchEvent(
        new KeyboardEvent("keydown", { key: k, bubbles: true }),
      );
    $("#blog-rail-tab-map").focus();
    arrow("ArrowLeft");
    expect($("#blog-rail-tab-toc").getAttribute("aria-selected")).toBe("true");
    expect(document.activeElement!.id).toBe("blog-rail-tab-toc");
    arrow("ArrowRight");
    expect($("#blog-rail-tab-map").getAttribute("aria-selected")).toBe("true");
    arrow("ArrowRight");
    expect($("#blog-rail-tab-toc").getAttribute("aria-selected")).toBe("true");
  });

  it("opens an image that would show bigger in the lightbox, and hands focus back", () => {
    // jsdom loads and lays out nothing: give each image its natural and
    // shown sizes. The window is 1024 x 768, so the lightbox fits 928 x 672.
    const image = (src: string, natural: number, shown: number) => {
      const img = document.createElement("img");
      img.src = src;
      img.alt = "A diagram";
      Object.defineProperties(img, {
        naturalWidth: { value: natural },
        naturalHeight: { value: natural / 2 },
        complete: { value: true },
      });
      img.getBoundingClientRect = () => ({ width: shown }) as DOMRect;
      $(".site-prose").append(img);
      return img;
    };
    const big = image("/big.png", 2000, 400);
    const small = image("/small.png", 440, 400);
    document.dispatchEvent(new Event("htmx:afterSettle"));
    expect(big.getAttribute("role")).toBe("button");
    expect(big.getAttribute("tabindex")).toBe("0");
    expect(big.getAttribute("aria-label")).toBe("Enlarge image: A diagram");
    expect(small.hasAttribute("data-site-zoom")).toBe(false);

    big.focus();
    big.click();
    const dialog = $<HTMLDialogElement>(".sd-lightbox");
    const shown = dialog.querySelector("img")!;
    expect(dialog.open).toBe(true);
    expect(shown.src).toMatch(/\/big\.png$/);
    expect(shown.style.width).toBe("928px");
    // Shortcuts are off while it is open; Escape is the dialog's own.
    key("f");
    expect(focused()).toBe(false);
    dialog.click();
    expect(dialog.open).toBe(false);
    expect(document.activeElement).toBe(big);

    big.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    expect(dialog.open).toBe(true);
  });

  it("plays and pauses a video from its button", () => {
    // The markup site markdown renders for ![alt](x.mp4), and a stand-in
    // for the playback jsdom lacks.
    $(".site-prose").insertAdjacentHTML(
      "beforeend",
      `<span class="site-video" data-site-video><video src="/x.mp4" muted loop playsinline></video>` +
        `<button type="button" class="site-video-toggle" aria-label="Play animation" data-site-video-toggle></button></span>`,
    );
    const video = $<HTMLVideoElement>("video");
    let paused = true;
    Object.defineProperty(video, "paused", { get: () => paused });
    video.play = () => {
      paused = false;
      video.dispatchEvent(new Event("play"));
      return Promise.resolve();
    };
    video.pause = () => {
      paused = true;
      video.dispatchEvent(new Event("pause"));
    };
    document.dispatchEvent(new Event("htmx:afterSettle"));
    const frame = $("[data-site-video]");
    const toggle = $("[data-site-video-toggle]");
    expect(frame.getAttribute("data-state")).toBe("paused");

    toggle.click();
    expect(paused).toBe(false);
    expect(frame.getAttribute("data-state")).toBe("playing");
    expect(toggle.getAttribute("aria-label")).toBe("Pause animation");
    toggle.click();
    expect(paused).toBe(true);
    expect(frame.getAttribute("data-state")).toBe("paused");
    expect(toggle.getAttribute("aria-label")).toBe("Play animation");
  });

  it("runs the videos in changelog entries too", () => {
    // The /changelog page has no [data-site-article]; its entries sit in
    // [data-changelog].
    document.body.insertAdjacentHTML(
      "beforeend",
      `<div data-changelog><article class="rd-ent"><div class="site-prose">` +
        `<span class="site-video" data-site-video id="cl-video"><video src="/y.mp4" muted loop playsinline></video>` +
        `<button type="button" class="site-video-toggle" aria-label="Play animation" data-site-video-toggle></button></span>` +
        `</div></article></div>`,
    );
    document.dispatchEvent(new Event("htmx:afterSettle"));
    expect($("#cl-video").getAttribute("data-state")).toBe("paused");
    document.querySelector("[data-changelog]")!.remove();
  });

  it("flashes the heading a reader arrives at, once the page stops scrolling", async () => {
    const settle = () => new Promise((done) => setTimeout(done, 200));
    const arrived = (id: string) => $("#" + id).classList.contains("is-arrived");
    // From an island (search, the minimap).
    document.dispatchEvent(new CustomEvent("site:arrive", { detail: "two" }));
    expect(arrived("two")).toBe(false);
    await settle();
    expect(arrived("two")).toBe(true);
    // From a #heading link.
    window.location.hash = "#one";
    await settle();
    expect(arrived("one")).toBe(true);
    // Only headings in the article flash.
    $("[data-site-reader]").insertAdjacentHTML("beforeend", `<h2 id="elsewhere">Elsewhere</h2>`);
    document.dispatchEvent(new CustomEvent("site:arrive", { detail: "elsewhere" }));
    await settle();
    expect(arrived("elsewhere")).toBe(false);
  });

  it("steps between sections with j and k", () => {
    // Both headings below the reading line, so the reader is above the first.
    // jsdom never scrolls, so each step goes on from the last one's target.
    document.querySelectorAll("h2").forEach((h, i) => {
      h.getBoundingClientRect = () => ({ top: 400 + i * 600 }) as DOMRect;
      h.getClientRects = () => [h.getBoundingClientRect()] as unknown as DOMRectList;
    });
    window.dispatchEvent(new Event("scrollend"));
    history.replaceState(null, "", window.location.pathname);
    key("j");
    expect(window.location.hash).toBe("#one");
    expect($('[data-site-toc-link="one"]').classList.contains("is-active")).toBe(true);
    key("j");
    expect(window.location.hash).toBe("#two");
    // Past the last section, j does nothing.
    key("j");
    expect(window.location.hash).toBe("#two");
    key("k");
    expect(window.location.hash).toBe("#one");
    // Before the first section, k goes back to the top of the page.
    key("k");
    expect(window.location.hash).toBe("");

    const input = document.createElement("input");
    document.body.appendChild(input);
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "j", bubbles: true }));
    expect(window.location.hash).toBe("");
  });
});
