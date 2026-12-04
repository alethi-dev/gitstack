import { afterEach, describe, expect, it } from "vitest";
import { installVouchStrip } from "./vouchStrip";

const markup = `
  <div data-vouch-strip>
    <a href="?vouch=vouch" data-vouch-open="vouch">Vouch</a>
    <a href="?vouch=denounce" data-vouch-open="denounce">Denounce</a>
    <form data-vouch-form="vouch"><input name="reason"><a href="?" data-vouch-cancel>Cancel</a></form>
    <form data-vouch-form="denounce"><input name="reason"></form>
  </div>`;

describe("installVouchStrip", () => {
  let dispose = () => {};
  afterEach(() => {
    dispose();
    document.body.innerHTML = "";
  });

  it("opens a form in the strip and closes it again", () => {
    document.body.innerHTML = markup;
    dispose = installVouchStrip();
    const strip = document.querySelector<HTMLElement>("[data-vouch-strip]")!;
    const open = document.querySelector<HTMLElement>('[data-vouch-open="denounce"]')!;
    const ev = new MouseEvent("click", { bubbles: true, cancelable: true });
    open.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(strip.dataset.open).toBe("denounce");

    document.querySelector<HTMLElement>("[data-vouch-cancel]")!.click();
    expect(strip.dataset.open).toBeUndefined();

    document.querySelector<HTMLElement>('[data-vouch-open="vouch"]')!.click();
    expect(strip.dataset.open).toBe("vouch");
    const input = document.querySelector<HTMLInputElement>('[data-vouch-form="vouch"] input')!;
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    expect(strip.dataset.open).toBeUndefined();
  });
});
