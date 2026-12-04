// Page refresh: the review page's header (stack ribbon, status chip, title)
// and the left rail's Stack section are server-rendered, while the stack
// they describe changes over SSE: a land or LGTM on any review of the stack,
// a retitle, a new review. The header re-fetches the page and swaps both
// (hx-get, views.ReviewPageChangedEvent) on PAGE_CHANGED_EVENT from <body>;
// this module decides when to fire it. (The review bar's status reads the
// live aggregate instead, so CI results reach it through the store.)
import type { SSEBus, SSEEventName, Topic } from "../shared/sse";

// Mirrors views.ReviewPageChangedEvent.
export const PAGE_CHANGED_EVENT = "gs-review-page-changed";

// Comments and threads change neither; the rail's Comments
// section has its own refresh (railRefresh.ts).
const IGNORED: ReadonlySet<SSEEventName> = new Set<SSEEventName>([
  "comment.created",
  "comment.edited",
  "comment.deleted",
  "thread.resolved",
  "thread.unresolved",
]);

export interface PageRefreshOptions {
  /** Quiet period that folds a burst (a land restacks every review above
   *  it) into one page request. Default 300ms. */
  debounceMs?: number;
  fire?: () => void;
}

// subscribePageRefresh listens on the review's topics and fires the page
// refresh once per burst of stack events. The first hello is the stream
// opening, which the page was just rendered for; a later one is a reconnect
// that may have missed events, so it refreshes too. Returns the unsubscribe.
export function subscribePageRefresh(
  sse: SSEBus,
  repo: string,
  topics: Topic[],
  opts: PageRefreshOptions = {},
): () => void {
  const debounceMs = opts.debounceMs ?? 300;
  const fire =
    opts.fire ?? (() => document.body?.dispatchEvent(new CustomEvent(PAGE_CHANGED_EVENT)));
  let timer: ReturnType<typeof setTimeout> | undefined;
  let connected = false;
  // One handler for every topic: the bus runs it once per event even when
  // the event is tagged with several of them.
  const handler = ({ event }: { event: SSEEventName }) => {
    if (event === "hello") {
      const reconnect = connected;
      connected = true;
      if (!reconnect) return;
    } else if (IGNORED.has(event)) {
      return;
    }
    clearTimeout(timer);
    timer = setTimeout(fire, debounceMs);
  };
  const offs = topics.map((t) => sse.subscribe(repo, t, handler));
  return () => {
    clearTimeout(timer);
    offs.forEach((off) => off());
  };
}
