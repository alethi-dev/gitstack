// stacks.js: live refresh for the repo's stacks page (/{ns}/{name}/stacks).
//
// The table region ([data-stacks-live]) names the repo-wide event stream
// (data-stacks-events) and the view it shows (data-stacks-url). Any event on
// the stream (a push, an LGTM, a comment, a land, a CI result) reloads that
// view into the region, debounced so a burst costs one request. While the
// pointer or focus is inside the table the reload waits, so an open stack
// card or a focused link isn't yanked away; it runs once they leave.
//
// The server says `hello` on every connection, so a hello after the first
// means the stream dropped and reconnected, and events may have been missed:
// that reloads too. A stream the browser gave up on is reopened after a
// pause. Leaving the page (a boosted navigation swaps the region away)
// closes the stream.
//
// Served same-origin (CSP script-src 'self') and referenced only from the
// stacks page. Listeners are delegated on the document so they survive
// htmx swaps; the guard makes a second load a no-op.
(function () {
  if (window.gitstackStacks) return;
  window.gitstackStacks = true;

  // Every event the server publishes (ui/widgets/shared/sse.ts
  // KNOWN_EVENTS); EventSource has no wildcard listener. A Go test keeps
  // the two lists in step.
  var EVENTS = [
    "review.updated",
    "review.landed",
    "review.abandoned",
    "review.restacked",
    "review.needs_rebase",
    "review.stack_changed",
    "review.retitled",
    "review.ci_requested",
    "reviewer.added",
    "reviewer.removed",
    "automerge.changed",
    "comment.created",
    "comment.edited",
    "comment.deleted",
    "thread.resolved",
    "thread.unresolved",
    "lgtm.given",
    "lgtm.withdrawn",
    "request_re_review.created",
    "checks.updated",
    "stack.ready_line",
  ];
  var DEBOUNCE_MS = 800;
  var RETRY_MS = 5000;

  var source = null;
  var sourceURL = "";
  var timer = 0;
  var pending = false;

  function region() {
    return document.querySelector("[data-stacks-live]");
  }

  function busy(el) {
    var active = document.activeElement;
    return el.matches(":hover") || (active && active !== document.body && el.contains(active));
  }

  function refresh() {
    var el = region();
    if (!el || !window.htmx) return;
    if (busy(el)) {
      pending = true;
      return;
    }
    pending = false;
    window.htmx.ajax("GET", el.getAttribute("data-stacks-url"), {
      target: "#" + el.id,
      swap: "outerHTML",
    });
  }

  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(refresh, DEBOUNCE_MS);
  }

  function close() {
    if (source) source.close();
    source = null;
    sourceURL = "";
  }

  function connect() {
    var el = region();
    var url = el ? el.getAttribute("data-stacks-events") || "" : "";
    if (url === sourceURL) return;
    close();
    if (!url || typeof EventSource === "undefined") return;
    sourceURL = url;
    var es = new EventSource(url, { withCredentials: true });
    source = es;
    var connected = false;
    es.addEventListener("hello", function () {
      if (connected) schedule();
      connected = true;
    });
    EVENTS.forEach(function (name) {
      es.addEventListener(name, schedule);
    });
    es.addEventListener("error", function () {
      if (es.readyState !== EventSource.CLOSED || source !== es) return;
      close();
      setTimeout(connect, RETRY_MS);
    });
  }

  // A reload deferred while the viewer was in the table runs once they
  // leave it.
  function maybeFlush() {
    if (!pending) return;
    var el = region();
    if (el && !busy(el)) schedule();
  }
  document.addEventListener("mouseout", maybeFlush);
  document.addEventListener("focusout", function () {
    setTimeout(maybeFlush, 0);
  });

  document.addEventListener("htmx:afterSettle", connect);
  window.addEventListener("pagehide", close);
  window.addEventListener("pageshow", connect);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", connect);
  } else {
    connect();
  }
})();
