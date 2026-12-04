// dashboard-fit.js: the dashboard table's page size follows the window
// (views.DashboardFitCookie, ui/views/dashboard_types.go).
//
// The table card is only as tall as its rows. So that a full page reaches
// the bottom of the window instead of stopping at a fixed count, this
// script measures the height the window has for rows (below the column
// headers, above the table footer and the page's bottom padding) and keeps
// it in a cookie; the server divides it by a row's height to size every
// page it renders, within [MIN, MAX].
//
// When the fitted size differs from the page shown and would show other
// rows (a first visit before the cookie existed, or a resize), it reloads
// the table region once at the new size, keeping the first visible row on
// that page. The one-column layout (phones) keeps the server's default.
//
// Served same-origin (CSP script-src 'self') and referenced from the
// dashboard and org home pages. It reruns after every htmx settle, so view
// switches and boosted visits fit too; the guard makes a second load a
// no-op.
(function () {
  if (window.gitstackDashboardFit) return;

  var COOKIE = "gs_dash_fit";
  var MIN = 10;
  var MAX = 50;
  var BOTTOM = 36; // the page's bottom padding, pb-9
  var NARROW = 820; // --breakpoint-console
  var REGION = "[data-dashboard-fit]";

  var reloaded = ""; // the region id this script just reloaded

  // available is the height in px the window has for region's rows.
  function available(region) {
    var main = region.closest("main");
    var head = region.querySelector("[data-dashboard-fit-head]");
    var foot = region.querySelector("[data-dashboard-fit-foot]");
    if (!main || !head || !foot) return 0;
    var top = head.getBoundingClientRect().bottom - main.getBoundingClientRect().top + main.scrollTop;
    // 1px for the card's bottom border.
    return Math.floor(main.clientHeight - top - foot.offsetHeight - 1 - BOTTOM);
  }

  // sizeFor is how many rows rowPx tall fit px, as the server counts it.
  function sizeFor(px, rowPx) {
    return Math.min(Math.max(Math.floor(px / rowPx), MIN), MAX);
  }

  function save(px) {
    var secure = location.protocol === "https:" ? "; Secure" : "";
    document.cookie = COOKIE + "=" + px + "; Path=/; Max-Age=31536000; SameSite=Lax" + secure;
  }

  // fit saves the window's row height and, when reload is set and the page
  // shown is not the size that fits, reloads the region at that size.
  function fit(reload) {
    var region = document.querySelector(REGION);
    if (!region || window.innerWidth < NARROW) return;
    var px = available(region);
    if (px <= 0) return;
    save(px);
    if (!reload || !window.htmx) return;
    var shown = Number(region.getAttribute("data-page-size"));
    var total = Number(region.getAttribute("data-total"));
    var page = Number(region.getAttribute("data-page")) || 1;
    var want = sizeFor(px, Number(region.getAttribute("data-dashboard-fit")));
    // Every row already shows, and still would at the new size.
    if (want === shown || total <= Math.min(want, shown)) return;
    var url = new URL(location.href);
    var next = Math.floor(((page - 1) * shown) / want) + 1;
    if (next > 1) url.searchParams.set("page", String(next));
    else url.searchParams.delete("page");
    var path = url.pathname + url.search;
    if (path !== location.pathname + location.search) {
      history.replaceState(history.state, "", path + url.hash);
    }
    reloaded = region.id;
    window.htmx.ajax("GET", path, { target: "#" + region.id, swap: "outerHTML" });
  }

  var resizeTimer = 0;
  window.addEventListener("resize", function () {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(function () {
      fit(true);
    }, 200);
  });
  document.addEventListener("htmx:afterSettle", function () {
    // The settle of this script's own reload only refreshes the cookie, so
    // a measurement that moved by a pixel cannot start a loop.
    var own = reloaded !== "";
    reloaded = "";
    fit(!own);
  });

  window.gitstackDashboardFit = { sizeFor: sizeFor, available: available, fit: fit };
  fit(true);
})();
