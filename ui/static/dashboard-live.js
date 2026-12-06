// dashboard-live.js: live rows on the dashboard's Reviews view
// (views.DashboardReviews, ui/views/dashboard_reviews.templ).
//
// The Reviews region names the viewer's own event stream
// (data-dashboard-live: GET /api/v1/me/events, the repo topics of every
// repo on their dashboard) and the row fragment (data-dashboard-rows-url).
// Each row names its stack (data-dashboard-review="ns/name:branch"), its
// reviews (data-dashboard-review-ids) and their tip commits
// (data-dashboard-review-tips). When an event changes a visible row's
// stack, that row is redrawn, and only it:
//
//   - checks.updated matches a row whose tips include one of its
//     commit_shas;
//   - a review event (an LGTM, a push, a land, a reviewer, the ready line)
//     matches a row holding its review_id, or on its branch;
//   - comment and thread events change nothing a row shows, and are
//     ignored.
//
// Matched rows are gathered for DEBOUNCE_MS, so a CI burst costs one
// request, and fetched together; the answer swaps each row out of band by
// its id (views.DashboardReviewRows), card included. The filter chips'
// counts and the Reviews tab's move with each redrawn row
// (data-dashboard-review-in names the filters a row counts under). A row
// the page does not show is not fetched, so its change reaches the counts
// on the next navigation.
//
// While the pointer is in the region, or focus is in a row about to be
// redrawn (its card open from the keyboard), the redraw waits, so an open
// stack card isn't yanked away; it runs once the pointer or focus leaves.
//
// The server says `hello` on every connection, so a hello after the first
// means the stream dropped and reconnected and events may have been
// missed: every visible row is redrawn. A stream the browser gave up on is
// reopened after a pause. Leaving the Reviews view (its region swapped
// away) or the page closes the stream.
//
// Served same-origin (CSP script-src 'self') and referenced from the
// dashboard. Listeners are delegated on the document so they survive htmx
// swaps; the guard makes a second load a no-op.
(function () {
  if (window.gitstackDashboardLive) return;

  // The events that change what a row shows; EventSource has no wildcard
  // listener.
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
    "lgtm.given",
    "lgtm.withdrawn",
    "request_re_review.created",
    "checks.updated",
    "stack.ready_line",
  ];
  var DEBOUNCE_MS = 800;
  var RETRY_MS = 5000;
  // As the server's cap on one request (dashboardCardsMax).
  var MAX_ROWS = 50;
  var NEEDS_YOU = "needs";
  var ROW = "[data-dashboard-review]";

  var source = null;
  var sourceURL = "";
  var timer = 0;
  var pending = false;
  var queued = {};

  function region() {
    return document.querySelector("[data-dashboard-live]");
  }

  function words(el, attr) {
    var v = el.getAttribute(attr) || "";
    return v ? v.split(" ") : [];
  }

  // keyParts splits a row's "ns/name:branch" into its repo and branch.
  function keyParts(key) {
    var i = key.indexOf(":");
    return i < 0 ? { repo: key, branch: "" } : { repo: key.slice(0, i), branch: key.slice(i + 1) };
  }

  // eventRepo is the repo an event of the stream is about, from its topic
  // tag ("repo:ns/name").
  function eventRepo(data) {
    var topics = (data && data.topics) || [];
    for (var i = 0; i < topics.length; i++) {
      if (topics[i].indexOf("repo:") === 0) return topics[i].slice(5);
    }
    return "";
  }

  // matches reports whether event name with payload data changes row.
  function matches(name, data, row) {
    var key = keyParts(row.getAttribute("data-dashboard-review") || "");
    if (!data || eventRepo(data) !== key.repo) return false;
    if (name === "checks.updated") {
      var tips = words(row, "data-dashboard-review-tips");
      return (data.commit_shas || []).some(function (sha) {
        return tips.indexOf(sha) >= 0;
      });
    }
    if (data.branch && data.branch === key.branch) return true;
    var ids = words(row, "data-dashboard-review-ids");
    var named = [data.review_id, data.ready_through, data.ready_before]
      .concat(data.newly_ready || [], data.no_longer_ready || [])
      .filter(Boolean);
    return named.some(function (id) {
      return ids.indexOf(id) >= 0;
    });
  }

  function rows(el) {
    return Array.prototype.slice.call(el.querySelectorAll(ROW + "[id]"));
  }

  function rowFor(el, key) {
    return el.querySelector('[data-dashboard-review="' + CSS.escape(key) + '"][id]');
  }

  function busy(el) {
    if (el.matches(":hover")) return true;
    var active = document.activeElement;
    if (!active || active === document.body || !el.contains(active)) return false;
    var row = active.closest(ROW);
    return !!(row && queued[row.getAttribute("data-dashboard-review")]);
  }

  function queue(row) {
    queued[row.getAttribute("data-dashboard-review")] = true;
  }

  function onEvent(name, e) {
    var el = region();
    if (!el) return;
    var data;
    try {
      data = JSON.parse(e.data);
    } catch (err) {
      return;
    }
    var hit = false;
    rows(el).forEach(function (row) {
      if (matches(name, data, row)) {
        queue(row);
        hit = true;
      }
    });
    if (hit) schedule();
  }

  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(refresh, DEBOUNCE_MS);
  }

  // refresh fetches the queued rows that are still on the page. A failed
  // fetch leaves them as they are; the next event tries again.
  function refresh() {
    var el = region();
    if (!el || !window.htmx) return;
    if (busy(el)) {
      pending = true;
      return;
    }
    pending = false;
    var keys = Object.keys(queued).filter(function (k) {
      return rowFor(el, k);
    });
    queued = {};
    if (!keys.length) return;
    keys = keys.slice(0, MAX_ROWS);
    var before = {};
    keys.forEach(function (k) {
      var row = rowFor(el, k);
      before[row.id] = words(row, "data-dashboard-review-in");
    });
    var params = new URLSearchParams();
    keys.forEach(function (k) {
      params.append("s", k);
    });
    params.set("filter", el.getAttribute("data-dashboard-filter") || "");
    var lead = el.getAttribute("data-dashboard-lead") || "";
    if (lead && keys.indexOf(lead) >= 0) params.set("lead", lead);
    var url = el.getAttribute("data-dashboard-rows-url") + "?" + params.toString();
    window.htmx
      .ajax("GET", url, { source: el, swap: "none" })
      .then(function () {
        moveCounts(before);
      })
      .catch(function () {});
  }

  // moveCounts moves the filter chips' counts, and the Reviews tab's, by
  // what the redrawn rows changed: before maps a row id to the filters it
  // counted under.
  function moveCounts(before) {
    var delta = {};
    Object.keys(before).forEach(function (id) {
      var row = document.getElementById(id);
      if (!row) return;
      before[id].forEach(function (k) {
        delta[k] = (delta[k] || 0) - 1;
      });
      words(row, "data-dashboard-review-in").forEach(function (k) {
        delta[k] = (delta[k] || 0) + 1;
      });
    });
    Object.keys(delta).forEach(function (k) {
      if (!delta[k]) return;
      var chip = document.querySelector('[data-dashboard-review-filter="' + CSS.escape(k) + '"]');
      var n = chip ? bump(chip.lastElementChild, delta[k]) : -1;
      if (k === NEEDS_YOU && n >= 0) needsYouTab(n);
    });
  }

  // bump adds d to the count el shows and returns the new count, or -1.
  function bump(el, d) {
    if (!el) return -1;
    var n = Math.max(0, (parseInt(el.textContent, 10) || 0) + d);
    el.textContent = String(n);
    return n;
  }

  // needsYouTab sets the Reviews tab's count, blue while it is not zero
  // (views.dashViewCountClass).
  function needsYouTab(n) {
    var tab = document.querySelector('[data-dashboard-view-tab="Reviews"]');
    var badge = tab && tab.lastElementChild;
    if (!badge) return;
    badge.textContent = String(n);
    var on = n > 0;
    badge.classList.toggle("bg-console-blue", on);
    badge.classList.toggle("text-console-bg-0", on);
    badge.classList.toggle("bg-console-bg-3", !on);
    badge.classList.toggle("text-console-ink-80", !on);
  }

  function close() {
    if (source) source.close();
    source = null;
    sourceURL = "";
  }

  function connect() {
    var el = region();
    var url = el ? el.getAttribute("data-dashboard-live") || "" : "";
    if (url === sourceURL) return;
    close();
    if (!url || typeof EventSource === "undefined") return;
    sourceURL = url;
    var es = new EventSource(url, { withCredentials: true });
    source = es;
    var connected = false;
    es.addEventListener("hello", function () {
      if (connected) {
        var now = region();
        if (now) rows(now).forEach(queue);
        schedule();
      }
      connected = true;
    });
    EVENTS.forEach(function (name) {
      es.addEventListener(name, function (e) {
        onEvent(name, e);
      });
    });
    es.addEventListener("error", function () {
      if (es.readyState !== EventSource.CLOSED || source !== es) return;
      close();
      setTimeout(connect, RETRY_MS);
    });
  }

  // A redraw deferred while the viewer was in the region runs once they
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

  window.gitstackDashboardLive = {
    matches: matches,
    onEvent: onEvent,
    refresh: refresh,
    moveCounts: moveCounts,
  };
})();
