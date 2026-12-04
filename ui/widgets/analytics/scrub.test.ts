import { describe, expect, it } from "vitest";
import type { CaptureResult } from "posthog-js";

import { MASKED, scrubEvent, scrubString } from "./scrub";

const event = (properties: Record<string, unknown>, extra: Record<string, unknown> = {}) =>
  ({ uuid: "u", event: "$autocapture", properties, ...extra }) as unknown as CaptureResult;

describe("scrubString", () => {
  it("masks secret query and fragment parameters", () => {
    expect(scrubString("https://gitstack.sh/settings/contact-email/confirm?token=abc123")).toBe(
      `https://gitstack.sh/settings/contact-email/confirm?token=${MASKED}`,
    );
    expect(scrubString("/auth/github/callback?code=xyz&state=s1")).toBe(
      `/auth/github/callback?code=${MASKED}&state=s1`,
    );
    expect(scrubString("/x?a=1&setup_token=t&b=2#access_token=q")).toBe(
      `/x?a=1&setup_token=${MASKED}&b=2#access_token=${MASKED}`,
    );
    expect(scrubString("/x?TOKEN=abc")).toBe(`/x?TOKEN=${MASKED}`);
  });

  it("masks a secret inside another parameter's encoded URL", () => {
    const next = encodeURIComponent("/settings/contact-email/confirm?token=abc&x=1");
    expect(scrubString(`/login?next=${next}`)).toBe(
      `/login?next=${encodeURIComponent("/settings/contact-email/confirm?token=")}${MASKED}${encodeURIComponent("&x=1")}`,
    );
  });

  it("masks the token segment of an invite link", () => {
    expect(scrubString("https://gitstack.sh/invite/inv_secret123")).toBe(
      `https://gitstack.sh/invite/${MASKED}`,
    );
    expect(scrubString(`/signup?next=${encodeURIComponent("/invite/inv_secret123")}`)).toBe(
      `/signup?next=%2Finvite%2F${MASKED}`,
    );
  });

  it("drops a copy button's text from an elements chain", () => {
    const chain =
      'button.gs-btn:attr__aria-label="Copy Signing secret"attr__data-copy-text="whsec_\\"x"nth-child="1";div:nth-child="2"';
    expect(scrubString(chain)).toBe(
      'button.gs-btn:attr__aria-label="Copy Signing secret"nth-child="1";div:nth-child="2"',
    );
  });

  it("leaves ordinary values alone", () => {
    for (const s of [
      "/alethi/gitstack/reviews/R12?tab=files",
      "/alethi/gitstack/issues?state=open&q=codex",
      "https://gitstack.sh/blog/introducing-gitstack?utm_source=x",
      "Copy",
      "",
    ]) {
      expect(scrubString(s)).toBe(s);
    }
  });
});

describe("scrubEvent", () => {
  it("scrubs URLs, element attributes and heatmap keys anywhere in the properties", () => {
    const e = event({
      $current_url: "https://gitstack.sh/x?token=a",
      $referrer: "https://gitstack.sh/invite/inv_1",
      $pathname: "/x",
      $elements: [
        { tag_name: "button", "attr__data-copy-text": "gsft_secret", attr__class: "gs-btn" },
      ],
      $heatmap_data: { "https://gitstack.sh/x?code=c": [{ x: 1 }] },
    });
    const p = scrubEvent(e)!.properties;
    expect(p.$current_url).toBe(`https://gitstack.sh/x?token=${MASKED}`);
    expect(p.$referrer).toBe(`https://gitstack.sh/invite/${MASKED}`);
    expect(p.$pathname).toBe("/x");
    expect(p.$elements).toEqual([{ tag_name: "button", attr__class: "gs-btn" }]);
    expect(Object.keys(p.$heatmap_data as object)).toEqual([
      `https://gitstack.sh/x?code=${MASKED}`,
    ]);
  });

  it("scrubs person properties set with the event", () => {
    const e = event(
      {},
      {
        $set: { $current_url: "/x?token=a" },
        $set_once: { $initial_current_url: "/y?token=b" },
      },
    ) as unknown as { $set: Record<string, string>; $set_once: Record<string, string> };
    scrubEvent(e as unknown as CaptureResult);
    expect(e.$set.$current_url).toBe(`/x?token=${MASKED}`);
    expect(e.$set_once.$initial_current_url).toBe(`/y?token=${MASKED}`);
  });

  it("scrubs a recording's page URL without walking its DOM", () => {
    const snapshot = {
      type: 2,
      data: { node: { attributes: { "data-copy-text": "left to ph-no-capture" } } },
    };
    const e = event({
      $snapshot_data: [{ type: 4, data: { href: "https://gitstack.sh/x?token=a" } }, snapshot],
    });
    const data = scrubEvent(e)!.properties.$snapshot_data as { data: { href?: string } }[];
    expect(data[0].data.href).toBe(`https://gitstack.sh/x?token=${MASKED}`);
    expect(data[1]).toBe(snapshot);
  });

  it("passes a dropped event through", () => {
    expect(scrubEvent(null)).toBeNull();
  });
});
