// stacks.js: live refresh for the pages that show a repo's stacks: the
// stacks page (/{ns}/{name}/stacks), the repo home and a stack's overview.
//
// The [data-stacks-live] element names the event stream it follows
// (data-stacks-events: the repo's for the stacks page and the repo home, the
// stack's branch for its overview). Any event on the stream (a push, an
// LGTM, a comment, a land, a CI result) reloads the page's live regions,
// debounced so a burst costs one request:
//
//   - with data-stacks-url (the stacks page), that view is loaded into the
//     element itself;
//   - otherwise the page is fetched again and every [data-stacks-region][id]
//     element is swapped for its fresh copy, matched by id. A <details>
//     the viewer opened or closed stays so. gs-ready-regions-swapped then
//     tells islands that render into a region (the overview's status cards)
//     to find their new elements, as after a move of the ready line.
//
// While the pointer is inside a region the reload waits, so an open stack
// card isn't yanked away; it runs once it leaves. On the stacks page focus
// inside the table holds it too; on the other pages only typing does, and
// focus moves to the same place in the fresh region.
//
// The server says `hello` on every connection, so a hello after the first
// means the stream dropped and reconnected, and events may have been missed:
// that reloads too. A stream the browser gave up on is reopened after a
// pause. Leaving the page (a boosted navigation swaps the region away)
// closes the stream.
//
// Served same-origin (CSP script-src 'self') and referenced from those three
// pages. Listeners are delegated on the document so they survive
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

  // regions are the elements a reload replaces.
  function regions(el) {
    if (el.hasAttribute("data-stacks-url")) return [el];
    return Array.prototype.slice.call(document.querySelectorAll("[data-stacks-region][id]"));
  }

  function busy(el) {
    var active = document.activeElement;
    return el.matches(":hover") || (active && active !== document.body && el.contains(active));
  }

  // busyRegion is busy for a region a page reload swaps: the pointer on
  // it, or the viewer typing in it. Focus elsewhere in it moves to the
  // same place in the fresh copy (keepFocus), so a checks list opened
  // from the keyboard still follows the checks.
  function busyRegion(el) {
    var active = document.activeElement;
    return (
      el.matches(":hover") ||
      (active &&
        el.contains(active) &&
        active.matches("input, textarea, select, [contenteditable]"))
    );
  }

  function anyBusy(el) {
    return el.hasAttribute("data-stacks-url") ? busy(el) : regions(el).some(busyRegion);
  }

  function refresh() {
    var el = region();
    if (!el || !window.htmx) return;
    if (anyBusy(el)) {
      pending = true;
      return;
    }
    pending = false;
    var url = el.getAttribute("data-stacks-url");
    if (url) {
      window.htmx.ajax("GET", url, { target: "#" + el.id, swap: "outerHTML" });
      return;
    }
    reloadRegions();
  }

  // reloadRegions fetches the page again and swaps each region for its
  // fresh copy. A failed fetch leaves the page as it is; the next event
  // tries again.
  function reloadRegions() {
    var path = window.location.pathname + window.location.search;
    fetch(path, { headers: { Accept: "text/html" }, credentials: "same-origin" })
      .then(function (r) {
        return r.ok ? r.text() : Promise.reject(new Error("the server answered " + r.status));
      })
      .then(function (html) {
        // The viewer navigated away while it loaded.
        if (window.location.pathname + window.location.search !== path) return;
        var doc = new DOMParser().parseFromString(html, "text/html");
        document.querySelectorAll("[data-stacks-region][id]").forEach(function (old) {
          var fresh = doc.getElementById(old.id);
          if (!fresh || !old.parentNode) return;
          var node = document.importNode(fresh, true);
          keepOpen(old, node);
          var focused = focusPath(old);
          old.parentNode.replaceChild(node, old);
          window.htmx.process(node);
          keepFocus(node, focused);
        });
        document.body.dispatchEvent(new CustomEvent("gs-ready-regions-swapped"));
      })
      .catch(function () {});
  }

  // focusPath is where focus is in region, as child indexes from it, or
  // null when it is elsewhere.
  function focusPath(region) {
    var node = document.activeElement;
    if (!node || node === document.body || !region.contains(node)) return null;
    var path = [];
    while (node !== region) {
      path.unshift(Array.prototype.indexOf.call(node.parentNode.children, node));
      node = node.parentNode;
    }
    return { path: path, tag: document.activeElement.tagName };
  }

  // keepFocus focuses the element at focused's place in region, when it is
  // the same kind of element.
  function keepFocus(region, focused) {
    if (!focused) return;
    var node = region;
    for (var i = 0; i < focused.path.length && node; i++) node = node.children[focused.path[i]];
    if (node && node.tagName === focused.tag && typeof node.focus === "function") {
      node.focus({ preventScroll: true });
    }
  }

  // keepOpen leaves the <details> in fresh open or closed as the viewer
  // left them in old: the region itself, and those inside it that have an
  // id.
  function keepOpen(old, fresh) {
    if (old.tagName === "DETAILS" && fresh.tagName === "DETAILS") fresh.open = old.open;
    old.querySelectorAll("details[id]").forEach(function (d) {
      var f = fresh.querySelector("#" + CSS.escape(d.id));
      if (f && f.tagName === "DETAILS") f.open = d.open;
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
    if (el && !anyBusy(el)) schedule();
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
