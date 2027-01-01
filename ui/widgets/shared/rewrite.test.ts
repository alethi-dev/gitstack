import { beforeAll, beforeEach, describe, expect, it } from "vitest";
// The page script under test is plain served JS (ui/static/rewrite.js), not
// a module: load its source and run it once against jsdom.
import src from "../../static/rewrite.js?raw";

// The dialog as ui/views/repo_rewrite_page.templ renders it.
const page = `
  <button data-rewrite-ask>Rewrite history</button>
  <dialog id="rewrite-dialog">
    <form data-rewrite-confirm="acme/site">
      <input name="confirm">
      <div id="rewrite-error"></div>
      <button type="button" data-rewrite-close>Cancel</button>
      <button type="submit" disabled data-rewrite-apply><span>Rewrite history</span></button>
    </form>
  </dialog>`;

const el = <T extends Element>(sel: string) => document.querySelector<T>(sel)!;
const dialog = () => el<HTMLDialogElement>("#rewrite-dialog");
const apply = () => el<HTMLButtonElement>("[data-rewrite-apply]");
const type = (text: string) => {
  const input = el<HTMLInputElement>("[name=confirm]");
  input.value = text;
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

describe("rewrite.js", () => {
  beforeAll(() => {
    // jsdom has no modal dialogs.
    HTMLDialogElement.prototype.showModal = function () {
      this.open = true;
    };
    HTMLDialogElement.prototype.close = function () {
      this.open = false;
    };
    new Function(src)();
  });

  beforeEach(() => {
    document.body.innerHTML = page;
    el<HTMLElement>("[data-rewrite-ask]").click();
  });

  it("takes the repository's name, and nothing else", () => {
    expect(dialog().open).toBe(true);
    for (const [text, disabled] of [
      ["site", true],
      ["acme/site", false],
      [" acme/site ", false],
      ["acme/sites", true],
    ] as const) {
      type(text);
      expect(apply().disabled, text).toBe(disabled);
    }
  });

  it("closes on Cancel and on the backdrop, not inside", () => {
    el<HTMLElement>("[name=confirm]").click();
    expect(dialog().open).toBe(true);
    el<HTMLElement>("[data-rewrite-close]").click();
    expect(dialog().open).toBe(false);
    el<HTMLElement>("[data-rewrite-ask]").click();
    dialog().click();
    expect(dialog().open).toBe(false);
  });

  it("opens afresh after a refusal", () => {
    type("acme/site");
    el("#rewrite-error").textContent = "The repo changed.";
    el<HTMLElement>("[data-rewrite-close]").click();
    el<HTMLElement>("[data-rewrite-ask]").click();
    expect(el("#rewrite-error").textContent).toBe("");
    expect(el<HTMLInputElement>("[name=confirm]").value).toBe("");
    expect(apply().disabled).toBe(true);
  });
});
