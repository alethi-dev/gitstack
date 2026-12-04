// Secrets never ride an analytics event. Elements that show one carry
// ph-no-capture (no autocapture, blocked in recordings), and the init
// config ignores the copy buttons' data-copy-text attribute; this
// before_send hook is the backstop for what those miss: a secret query
// parameter or invite path in any URL an event carries ($current_url,
// $referrer, a clicked link's href, a heatmap's URL keys), including one
// nested inside another parameter (/login?next=...%3Ftoken%3D...), and a
// data-copy-text attribute in a dead click's element list.
import type { CaptureResult } from "posthog-js";

export const MASKED = "<masked>";

// A parameter is secret when its name ends in "token" (token, setup_token,
// access_token) or is one of these.
const names = "[a-z_]*token|code|secret|password|signature|sig|otp";

// name=value in a query or fragment, plain and percent-encoded (a URL
// carried inside another parameter's value).
const plainParam = new RegExp(`([?&#](?:${names})=)[^&#;"'\\s]*`, "gi");
const encodedParam = new RegExp(`((?:%3F|%26|%23)(?:${names})%3D)(?:(?!%26|%23)[^&#"'\\s])*`, "gi");
// Invite links carry the token as a path segment (/invite/{token}).
const invitePath = /((?:\/|%2F)invite(?:\/|%2F))[^/?#&"'\s%]+/gi;
const copyAttr = /attr__data-copy-text="(?:[^"\\]|\\.)*"/g;

// scrubString masks every secret parameter and invite token in s, and
// returns s unchanged when it holds none.
export function scrubString(s: string): string {
  if (!/[=%]|\/invite/i.test(s)) return s;
  return s
    .replace(plainParam, `$1${MASKED}`)
    .replace(encodedParam, `$1${MASKED}`)
    .replace(invitePath, `$1${MASKED}`)
    .replace(copyAttr, "");
}

function scrubValue(v: unknown, depth: number): unknown {
  if (typeof v === "string") return scrubString(v);
  if (depth <= 0 || v === null || typeof v !== "object") return v;
  if (Array.isArray(v)) {
    for (let i = 0; i < v.length; i++) v[i] = scrubValue(v[i], depth - 1);
    return v;
  }
  const o = v as Record<string, unknown>;
  for (const key of Object.keys(o)) {
    if (key === "attr__data-copy-text") {
      delete o[key];
      continue;
    }
    const value = scrubValue(o[key], depth - 1);
    const clean = scrubString(key);
    if (clean !== key) delete o[key];
    o[clean] = value;
  }
  return o;
}

// rrweb's meta event (type 4) names the page a recording is on.
const rrwebMeta = 4;

// scrubEvent is the before_send hook. A recording batch's DOM data is not
// walked (it is large, and secret elements are blocked from it by
// ph-no-capture); only the page URLs its meta events carry are scrubbed.
export function scrubEvent(event: CaptureResult | null): CaptureResult | null {
  if (!event) return event;
  const props = event.properties as Record<string, unknown>;
  for (const key of Object.keys(props)) {
    if (key === "$snapshot_data") {
      const data = props[key];
      if (Array.isArray(data)) {
        for (const e of data as { type?: number; data?: { href?: unknown } }[]) {
          if (e?.type === rrwebMeta && typeof e.data?.href === "string") {
            e.data.href = scrubString(e.data.href);
          }
        }
      }
      continue;
    }
    props[key] = scrubValue(props[key], 6);
  }
  for (const set of ["$set", "$set_once"] as const) {
    const v = (event as unknown as Record<string, unknown>)[set];
    if (v && typeof v === "object") scrubValue(v, 3);
  }
  return event;
}
