// Section-level search over the docs, the blog and the changelog. The
// server builds one record per section (a page's intro, then each h2 / h3
// with the text under it; ui/server/site_docs_seo.go searchRecords) and one
// per changelog entry (ui/server/site_search.go), and serves them as JSON;
// this indexes them with MiniSearch on first use, so a hit links to its
// heading. MiniSearch is a lazy chunk, loaded with the index when the
// search first opens.
import type MiniSearch from "minisearch";

/** A record's kind, in the order the results group them. */
export type SearchSource = "docs" | "blog" | "changelog";
export const SEARCH_SOURCES: SearchSource[] = ["docs", "blog", "changelog"];

/** A filter chip: every kind, or one. */
export type SearchKind = "all" | SearchSource;

/** One indexed section or changelog entry, as the server serves it. */
export interface SearchRecord {
  id: string;
  /** "docs/<slug>", "blog/<slug>" or "changelog". */
  path: string;
  /** The section's heading id, or the entry's anchor; "" for a page's intro. */
  hash: string;
  pageTitle: string;
  sectionTitle: string;
  body: string;
  source: SearchSource;
  /** A post's or changelog entry's date, YYYY-MM-DD. */
  date?: string;
  /** The gs release a changelog entry ships in. */
  gsVersion?: string;
}

export interface SearchHit {
  path: string;
  hash: string;
  pageTitle: string;
  sectionTitle: string;
  snippet: string;
  source: SearchSource;
  date: string;
  gsVersion: string;
}

export interface SearchIndex {
  /** Every hit for query, best first. */
  search(query: string): SearchHit[];
}

/**
 * How many hits a search keeps of each kind. Per kind, so a query that
 * matches every docs section still leaves room for the blog and changelog.
 */
export const MAX_HITS = 200;

/** Index records for search with MiniSearch (the module's default export). */
export function buildIndex(
  MiniSearchClass: typeof MiniSearch,
  records: SearchRecord[],
): SearchIndex {
  const byId = new Map(records.map((r) => [r.id, r]));
  const mini = new MiniSearchClass<SearchRecord>({
    fields: ["pageTitle", "sectionTitle", "body"],
    searchOptions: {
      boost: { sectionTitle: 4, pageTitle: 3 },
      prefix: true,
      fuzzy: 0.2,
    },
  });
  mini.addAll(records);
  return {
    search(query: string): SearchHit[] {
      if (!query.trim()) return [];
      const terms = query.trim().split(/\s+/);
      const seen = new Set<string>();
      const kept = new Map<SearchSource, number>();
      const hits: SearchHit[] = [];
      for (const r of mini.search(query)) {
        const rec = byId.get(String(r.id));
        if (!rec) continue;
        const key = `${rec.path}#${rec.hash}`;
        if (seen.has(key)) continue;
        seen.add(key);
        const n = kept.get(rec.source) ?? 0;
        if (n === MAX_HITS) continue;
        kept.set(rec.source, n + 1);
        hits.push({
          path: rec.path,
          hash: rec.hash,
          pageTitle: rec.pageTitle,
          sectionTitle: rec.sectionTitle,
          snippet: snippet(withoutHeading(rec), terms),
          source: rec.source,
          date: rec.date ?? "",
          gsVersion: rec.gsVersion ?? "",
        });
      }
      return hits;
    },
  };
}

/** One kind's results: the hits shown, and how many more there are. */
export interface SearchGroup {
  source: SearchSource;
  hits: SearchHit[];
  more: number;
}

/** How many hits each group shows under the All chip. */
export const GROUP_CAP = 5;

/**
 * Group hits by kind, docs then blog then changelog, each in rank order.
 * Under All a group shows its first GROUP_CAP hits and counts the rest
 * (the "N more" row switches to that kind's chip); one kind's chip shows
 * only that group, every hit the search kept, with nothing more to count.
 */
export function groupHits(hits: SearchHit[], kind: SearchKind): SearchGroup[] {
  const groups: SearchGroup[] = [];
  for (const source of SEARCH_SOURCES) {
    if (kind !== "all" && kind !== source) continue;
    const all = hits.filter((h) => h.source === source);
    if (all.length === 0) continue;
    if (kind !== "all") {
      groups.push({ source, hits: all, more: 0 });
      continue;
    }
    groups.push({
      source,
      hits: all.slice(0, GROUP_CAP),
      more: Math.max(0, all.length - GROUP_CAP),
    });
  }
  return groups;
}

/** The page a hit opens, deep-linked to its heading. */
export function hitURL(hit: SearchHit): string {
  return hit.hash ? `/${hit.path}#${hit.hash}` : `/${hit.path}`;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/**
 * What a row shows on its right: a post's date, a changelog entry's gs
 * release (or its date, for a web-only entry); nothing for docs. Dates read
 * "Jul 29", with the year when it is not this one.
 */
export function hitMeta(hit: SearchHit, now = new Date()): string {
  if (hit.source === "docs") return "";
  if (hit.source === "changelog" && hit.gsVersion) return `gs ${hit.gsVersion}`;
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(hit.date);
  if (!m) return "";
  const day = `${MONTHS[Number(m[2]) - 1]} ${Number(m[3])}`;
  return Number(m[1]) === now.getFullYear() ? day : `${day}, ${m[1]}`;
}

let loading: Promise<SearchIndex> | null = null;

/** Forget the loaded index, so the next search fetches it again (tests). */
export function resetIndex() {
  loading = null;
}

/** Fetch and index the records at url, once per page load. */
export function loadIndex(url: string): Promise<SearchIndex> {
  if (!loading) {
    const records = fetch(url, { credentials: "same-origin" }).then((res) => {
      if (!res.ok) throw new Error(`search index ${res.status}`);
      return res.json() as Promise<SearchRecord[]>;
    });
    loading = Promise.all([import("minisearch"), records])
      .then(([mod, recs]) => buildIndex(mod.default, recs))
      .catch((err) => {
        // Let the next search try again.
        loading = null;
        throw err;
      });
  }
  return loading;
}

/**
 * A record's body without its first line when that is the heading the row
 * already shows (a section's body opens with its heading, an intro's with
 * the page title).
 */
export function withoutHeading(rec: SearchRecord): string {
  const nl = rec.body.indexOf("\n");
  const first = (nl === -1 ? rec.body : rec.body.slice(0, nl)).trim().toLowerCase();
  const titles = [rec.sectionTitle, rec.pageTitle].map((t) => t.trim().toLowerCase());
  if (!first || !titles.includes(first)) return rec.body;
  return nl === -1 ? "" : rec.body.slice(nl + 1);
}

/**
 * The part of body around the earliest match of any term: about 40
 * characters before it (starting on a whole word) and 80 after, with "..."
 * where it was cut. With no match, the first 120 characters.
 */
export function snippet(body: string, terms: string[]): string {
  // Search body itself, case-insensitively, rather than a lowercased copy
  // (which can differ in length), so the match index points into body.
  const words = terms.filter((t) => t !== "").map(escapeRegExp);
  const best = words.length ? body.search(new RegExp(words.join("|"), "i")) : -1;
  if (best === -1) {
    const end = wholeEnd(body, 120);
    return body.slice(0, end) + (end < body.length ? "..." : "");
  }
  let start = Math.max(0, best - 40);
  if (start > 0) {
    const ws = body.slice(start, best).search(/\s/);
    if (ws !== -1) start += ws + 1;
    else if (isLowSurrogate(body.charCodeAt(start))) start++;
  }
  const end = wholeEnd(body, best + 80);
  let out = body.slice(start, end).replace(/\s+/g, " ").trim();
  if (start > 0) out = "..." + out;
  if (end < body.length) out = out + "...";
  return out;
}

// wholeEnd is min(at, body.length), moved back off the middle of a
// surrogate pair so a cut never splits an emoji or other astral character.
function wholeEnd(body: string, at: number): number {
  const end = Math.min(body.length, at);
  return end < body.length && isLowSurrogate(body.charCodeAt(end)) ? end - 1 : end;
}

function isLowSurrogate(code: number): boolean {
  return code >= 0xdc00 && code <= 0xdfff;
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Split text into runs, marking the ones that match a query term. */
export function markTerms(text: string, query: string): { text: string; match: boolean }[] {
  const terms = query
    .trim()
    .split(/\s+/)
    .filter((w) => w.length > 1);
  if (terms.length === 0) return [{ text, match: false }];
  const escaped = terms.map(escapeRegExp).join("|");
  const split = new RegExp(`(${escaped})`, "gi");
  const whole = new RegExp(`^(?:${escaped})$`, "i");
  return text
    .split(split)
    .filter((part) => part !== "")
    .map((part) => ({ text: part, match: whole.test(part) }));
}
