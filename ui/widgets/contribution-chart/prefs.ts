// The viewer's collapsed/expanded choice for the contribution chart, kept in
// a cookie the server reads (props.collapsed) so its skeleton renders the
// same state and nothing shifts when the island mounts. The chart starts
// collapsed, so the cookie records the choice both ways: "1" collapsed, "0"
// expanded; without it the server renders the chart collapsed.

export const COLLAPSED_COOKIE = "gs_contrib_collapsed";
const YEAR_SECONDS = 31_536_000;

// collapsedCookie is the Set-Cookie string that keeps the choice for a year.
export function collapsedCookie(collapsed: boolean, secure: boolean): string {
  const attrs = `Path=/; SameSite=Lax${secure ? "; Secure" : ""}`;
  return `${COLLAPSED_COOKIE}=${collapsed ? "1" : "0"}; Max-Age=${YEAR_SECONDS}; ${attrs}`;
}

export function rememberCollapsed(collapsed: boolean): void {
  try {
    document.cookie = collapsedCookie(collapsed, location.protocol === "https:");
  } catch {
    // Cookies off: the choice lasts for this page only.
  }
}

// The mode switch's one-time hint shows the first time the owner sees the
// switch, in this browser. With storage off it never shows, rather than
// on every page view.
const HINT_KEY = "gs_contrib_switch_hint";

export function hintSeen(): boolean {
  try {
    return localStorage.getItem(HINT_KEY) === "1";
  } catch {
    return true;
  }
}

export function markHintSeen(): void {
  try {
    localStorage.setItem(HINT_KEY, "1");
  } catch {
    // Storage off: nothing to remember it in.
  }
}
