// Time zone capture: the server buckets contributions by the owner's local
// day, so the owner's own page reports the browser's zone when it differs
// from the stored one. Fire and forget; a failure just leaves the stored
// zone for the next visit to correct.
import { getToken } from "../shared/csrf";
import type { ContributionChartProps } from "./model";

// browserTimeZone is the browser's IANA zone. Naming the locale skips the
// default-locale lookup, about half the cost of a first Intl call; the zone
// does not depend on it.
export function browserTimeZone(): string {
  try {
    return new Intl.DateTimeFormat("en-US").resolvedOptions().timeZone ?? "";
  } catch {
    return "";
  }
}

// The browser remembers the UTC offset and zone it last matched the
// stored zone at, so a later visit at that offset skips Intl entirely (the
// first Intl call loads ICU data). A new offset, a DST change or travel,
// checks again.
const CHECKED = "gs_tz_checked";

function remembered(): string | null {
  try {
    return localStorage.getItem(CHECKED);
  } catch {
    return null;
  }
}

function remember(v: string) {
  try {
    localStorage.setItem(CHECKED, v);
  } catch {
    // Storage off: the next visit checks again.
  }
}

// syncTimeZone reports the browser's zone for the owner. Other viewers
// return before Intl is touched.
export function syncTimeZone(
  p: Pick<ContributionChartProps, "self" | "timeZone" | "timeZoneURL">,
  zone?: string,
  post: typeof fetch = fetch,
): boolean {
  if (!p.self || !p.timeZoneURL) return false;
  const offset = new Date().getTimezoneOffset();
  if (zone === undefined && p.timeZone && remembered() === `${offset} ${p.timeZone}`) return false;
  zone ??= browserTimeZone();
  if (zone) remember(`${offset} ${zone}`);
  if (!zone || zone === p.timeZone) return false;
  try {
    post(p.timeZoneURL, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": getToken() },
      body: JSON.stringify({ timeZone: zone }),
      credentials: "same-origin",
    }).catch(() => {});
  } catch {
    // Ignored: the next visit tries again.
  }
  return true;
}
