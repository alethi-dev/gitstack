// Reads the CSRF token emitted by ui/views/layout.templ as
// <meta name="csrf-token" content="...">. mutations.ts attaches it as
// the X-CSRF-Token header on every mutating request (double-submit
// against the server cookie set by Plan -1). Cached after first read;
// the token is per-session and does not change within a page load.

let cached: string | null = null;

export function getToken(): string {
  if (cached !== null) return cached;
  const el = document.querySelector<HTMLMetaElement>('meta[name="csrf-token"]');
  cached = el?.content ?? "";
  return cached;
}

// Clears the memoized token. Test-only.
export function _resetForTests(): void {
  cached = null;
}
