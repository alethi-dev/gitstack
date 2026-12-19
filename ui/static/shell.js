// shell.js — page-shell behavior shared by every SSR page: htmx CSRF wiring,
// body-class sync across hx-boost swaps, console transitions, feedback FAB.
// The theme and palette switches live in theme.js, which the public site
// pages load too.
// Loaded with defer after htmx (order matters: the htmx:configRequest
// listener must attach before any htmx request fires).
//
// No CSP-nonce plumbing lives here anymore: boosted swaps never carry
// executable inline scripts (per-page script is either an external
// same-origin file or confined to full-document-load pages like login), so
// htmx has nothing to re-stamp.
function syncBodyClassFromMarker() {
  var marker = document.querySelector("[data-body-class]");
  if (!marker) {
    return;
  }
  setBodyClass(marker.getAttribute("data-body-class") || "");
}
function bodyClassFromResponse(text) {
  var head = (text || "").slice(0, 131072);
  var body = head.match(/<body\b([^>]*)>/i);
  if (!body) {
    return null;
  }
  var cls = body[1].match(/\bclass=(["'])(.*?)\1/i);
  return cls ? cls[2] : "";
}
function setBodyClass(cls) {
  if (cls === "") {
    document.body.removeAttribute("class");
  } else {
    document.body.setAttribute("class", cls);
  }
}
function isConsoleBodyClass(cls) {
  return (" " + (cls || "") + " ").indexOf(" page-console ") !== -1;
}
var gsTransitionBodyClass = "";
function applyBodyClassPreservingHtmxState(cls) {
  var states = [];
  if (document.body.classList.contains("htmx-swapping")) {
    states.push("htmx-swapping");
  }
  if (document.body.classList.contains("htmx-settling")) {
    states.push("htmx-settling");
  }
  setBodyClass([cls].concat(states).filter(Boolean).join(" "));
}
function beginConsoleTransition(cls) {
  if (!isConsoleBodyClass(cls)) {
    return;
  }
  gsTransitionBodyClass = cls;
  document.documentElement.classList.add("gs-console-transition");
  applyBodyClassPreservingHtmxState(cls);
}
function preserveConsoleTransitionBodyClass() {
  if (gsTransitionBodyClass === "") {
    return;
  }
  applyBodyClassPreservingHtmxState(gsTransitionBodyClass);
}
function finishConsoleTransition() {
  gsTransitionBodyClass = "";
  if (!isConsoleBodyClass(document.body.className)) {
    document.documentElement.classList.remove("gs-console-transition");
  }
}
// htmx history: keep no page snapshots. By default htmx clones <body> and
// JSON-rewrites a 10-entry sessionStorage cache on every pushed URL, which
// stalls navigation away from big pages (a 1 MiB blob, a full review diff),
// and a cache-hit Back restores dead island markup for the widgets to mount
// over. Without a snapshot Back is a cache miss: htmx GETs the URL with
// HX-History-Restore-Request and swaps the server's full page, the same
// path as a boosted link. hx-history="false" makes htmx skip the save
// (clone included) outright; historyCacheSize = 0 is read at save time and
// covers any page without the attribute.
if (typeof htmx !== "undefined") {
  htmx.config.historyCacheSize = 0;
  // In a frame (the homepage's live demo) boosted links push nothing:
  // the frame's entries would join the embedding page's history, and its
  // Back button would step the demo instead of leaving the page.
  try {
    if (window.self !== window.top) {
      htmx.config.historyEnabled = false;
    }
  } catch (e) {
    htmx.config.historyEnabled = false;
  }
}
document.body.setAttribute("hx-history", "false");
// A restore request carries HX-Request, so an expired session answers it
// the htmx way (204 + HX-Redirect to /login), which htmx's restore path
// ignores, leaving a blank page. Follow the redirect ourselves.
document.addEventListener("htmx:historyCacheMissLoad", function (evt) {
  var xhr = evt.detail.xhr;
  var to = xhr && xhr.getResponseHeader("HX-Redirect");
  if (to) {
    window.location.href = to;
  }
});
document.addEventListener("htmx:configRequest", function (evt) {
  var m = document.querySelector('meta[name="csrf-token"]');
  if (m && m.content) {
    evt.detail.headers["X-CSRF-Token"] = m.content;
  }
  var expanded = gsTreeExpandedHeader(evt.detail.target, evt.detail.verb, evt.detail.path);
  if (expanded) {
    evt.detail.headers["X-Cb-Expanded"] = expanded;
  }
  // Every GET names the page's navigation epoch, which a navigation
  // prefetch also sent (see "Navigation prefetch" below).
  if (String(evt.detail.verb || "").toLowerCase() === "get") {
    evt.detail.headers["X-GS-Nav-Epoch"] = gsNavEpoch();
  }
});
// gsTreeExpandedHeader is the X-Cb-Expanded value for a request to path
// that swaps into target, or "" for none. Scoped code-browse navigations
// re-render the sidebar rows out-of-band, and the server only expands the
// active path's ancestor chain by itself. Tell it which other folders the
// user has open (everything remembered expanded, minus explicit
// collapses) so they survive the re-render. Only requests that render
// this repo's sidebar get the header: other htmx traffic on the page
// (global search, the feedback dialog) would just carry it along.
function gsTreeExpandedHeader(target, verb, path) {
  var sidebar = gsTreeSidebar();
  if (!sidebar || !gsRendersTreeSidebar(target, verb, path, sidebar)) {
    return "";
  }
  var repoKey = sidebar.getAttribute("data-cb-repo") || "";
  var collapsed = gsTreeCollapsedSet(repoKey);
  var open = [];
  gsTreeExpandedSet(repoKey).forEach(function (p) {
    if (!collapsed.has(p)) {
      open.push(encodeURIComponent(p));
    }
  });
  return open.join(",");
}
// The console transition spans one whole-body navigation, from its request
// to its afterSettle, which ends it. Requests that swap anything smaller (a
// lazy panel, the last-change bar, a scoped #cb-pane swap) leave the body
// class alone, so they must not start one: nothing would end it, and the
// stale class would then be re-applied over the next page a history
// restore brings in (restores fire no beforeRequest or beforeSwap).
document.addEventListener(
  "htmx:beforeRequest",
  function (evt) {
    if (evt.detail.target === document.body) {
      beginConsoleTransition(document.body.className);
    }
  },
  true,
);
// A whole-body swap's incoming body class is read in beforeSwap but applied
// in afterSwap, which htmx fires in the same task as the DOM swap, so no
// frame paints either page under the other's class. Applying it in
// beforeSwap was too early: a later beforeSwap listener can still cancel
// the swap (the page-version check below turns it into a full page load),
// and the page being left would then sit under the next page's class until
// the load replaced it. Every review layout rule is scoped to .page-review,
// so a review left that way flashed its rail as a bare file list.
var gsPendingBodyClass = null;
document.addEventListener(
  "htmx:beforeSwap",
  function (evt) {
    if (!evt.detail.xhr) {
      return;
    }
    if (evt.detail.target !== document.body) {
      preserveConsoleTransitionBodyClass();
      return;
    }
    gsPendingBodyClass = bodyClassFromResponse(evt.detail.xhr.responseText || "");
  },
  true,
);
document.addEventListener("htmx:beforeCleanupElement", preserveConsoleTransitionBodyClass, true);
document.addEventListener(
  "htmx:afterSwap",
  function (evt) {
    var cls = gsPendingBodyClass;
    if (evt.detail.target !== document.body || cls === null) {
      preserveConsoleTransitionBodyClass();
      return;
    }
    gsPendingBodyClass = null;
    if (isConsoleBodyClass(cls)) {
      beginConsoleTransition(cls);
    } else if (gsTransitionBodyClass !== "") {
      preserveConsoleTransitionBodyClass();
    } else {
      setBodyClass(cls);
    }
  },
  true,
);
// A cancelled swap fires no afterSwap, so its pending class is dropped once
// the request is done; a later swap that saw no beforeSwap of its own (a
// history restore) must not pick it up.
document.addEventListener(
  "htmx:afterRequest",
  function () {
    gsPendingBodyClass = null;
  },
  true,
);
document.addEventListener("htmx:afterSettle", function (evt) {
  if (evt.detail.target === document.body) {
    syncBodyClassFromMarker();
    finishConsoleTransition();
    gsRefreshTreeCollapse();
    gsTreeRevealCurrent("load");
    return;
  }
  // Scoped code-browse navigation (see #cb-pane in ui/views/tree.templ):
  // the swap replaced the content pane and OOB-refreshed the sidebar rows,
  // so the freshly rendered rows need the in-memory collapse state
  // reapplied. The body class is identical across code-browse pages, so
  // only the transition needs finishing. Unchecking #tree-toggle closes
  // the narrow-screen drawer after picking a file — the drawer checkbox
  // survives the scoped swap, unlike under full-body swaps.
  if (evt.detail.target && evt.detail.target.id === "cb-pane") {
    finishConsoleTransition();
    gsRefreshTreeCollapse();
    gsTreeRevealCurrent("nav");
    var drawerToggle = document.getElementById("tree-toggle");
    if (drawerToggle) {
      drawerToggle.checked = false;
    }
  }
});
// Scoped code-browse swaps assume the response is another code-browse page.
// A boosted navigation can land elsewhere — e.g. a followed redirect to a
// page with no #cb-pane — and hx-select would swap an empty fragment into
// the pane, so fall back to a full navigation to wherever the request
// actually landed. Only boosted navs qualify: non-boosted htmx controls
// inside the pane (204/empty responses) must not be hijacked into a
// full-page GET. Error responses are also left alone — htmx already
// declines the swap, and the app-wide htmx:responseError toast handles
// them in place.
document.addEventListener("htmx:beforeSwap", function (evt) {
  var target = evt.detail.target;
  if (!target || target.id !== "cb-pane") {
    return;
  }
  if (!evt.detail.boosted) {
    return;
  }
  if (evt.detail.isError) {
    return;
  }
  var text = evt.detail.serverResponse || "";
  if (text.indexOf('id="cb-pane"') !== -1) {
    return;
  }
  evt.detail.shouldSwap = false;
  var xhr = evt.detail.xhr;
  window.location.href =
    (xhr && xhr.responseURL) ||
    (evt.detail.pathInfo && evt.detail.pathInfo.finalRequestPath) ||
    window.location.href;
});
// A boosted link or form swaps whatever its request answered into the page,
// and htmx never looks at the response's Content-Type. A same-site link to
// a file served as text (a raw blob, say) would have the file's bytes parsed
// as markup here, and any htmx attributes in them would run as the viewer,
// with the CSRF header configRequest adds. So a boosted response is swapped
// only when it is HTML, and a whole-body swap only when it is a GitStack
// page: a <head> that carries gs-page-version (ui.PageVersion, a
// fingerprint of all page assets). Anything else loads in full instead,
// where the browser shows it under its own type.
//
// The same fingerprint covers deploys. A boosted navigation swaps only the
// body, so a tab keeps the scripts and styles it first loaded for as long as
// it stays open; after a deploy that changed them, new markup would meet old
// scripts, and a control whose handler only the new shell.js has would do
// nothing. A boosted GET that brings a different gs-page-version loads in
// full too.
//
// site.js holds the public site's copy of this guard; a change to these
// rules belongs there too.
var gsPageVersionRE = /<meta name="gs-page-version" content="([^"]*)"/;
// gsPageVersionOf is the gs-page-version in a response's <head>, or null
// when the response is not a GitStack page.
function gsPageVersionOf(text) {
  var body = text.search(/<body\b/i);
  if (body === -1) {
    return null;
  }
  var m = gsPageVersionRE.exec(text.slice(0, body));
  return m ? m[1] : null;
}
// gsBoostedSwapOK reports whether a boosted response may be swapped in.
// An empty response carries nothing to swap, whatever its type.
function gsBoostedSwapOK(d, get) {
  var text = d.serverResponse || "";
  var type = (d.xhr && d.xhr.getResponseHeader && d.xhr.getResponseHeader("Content-Type")) || "";
  if (text !== "" && !/^\s*text\/html\s*(;|$)/i.test(type)) {
    return false;
  }
  if (d.target !== document.body) {
    return true;
  }
  var theirs = gsPageVersionOf(text);
  if (theirs === null) {
    return false;
  }
  var mine = document.querySelector('meta[name="gs-page-version"]');
  return !get || !mine || mine.getAttribute("content") === theirs;
}
// gsBoostedFullLoadURL is where a refused boosted request loads in full: for
// a GET, the URL it ended at with the link's #fragment (htmx keeps that
// apart from the request); for a form post, only the URL a redirect moved it
// to, since loading the post's own URL would send a GET it never asked for
// (the fragment is dropped first: htmx keeps it in requestPath and
// responseURL never has one). "" loads nothing.
function gsBoostedFullLoadURL(d, get) {
  var xhr = d.xhr;
  var pathInfo = d.pathInfo || {};
  if (!get) {
    var landed = (xhr && xhr.responseURL) || "";
    var asked = "";
    try {
      var u = new URL(pathInfo.requestPath || "", window.location.href);
      u.hash = "";
      asked = u.href;
    } catch (e) {
      asked = "";
    }
    return landed !== asked ? landed : "";
  }
  var url = (xhr && xhr.responseURL) || pathInfo.finalRequestPath || window.location.href;
  if (pathInfo.anchor && url.indexOf("#") === -1) {
    url += "#" + pathInfo.anchor;
  }
  return url;
}
document.addEventListener("htmx:beforeSwap", function (evt) {
  var d = evt.detail;
  if (!d.boosted || d.isError || !d.shouldSwap) {
    return;
  }
  var get = !d.requestConfig || String(d.requestConfig.verb).toLowerCase() === "get";
  if (gsBoostedSwapOK(d, get)) {
    return;
  }
  d.shouldSwap = false;
  var url = gsBoostedFullLoadURL(d, get);
  if (url) {
    window.location.href = url;
  }
});
// A body navigation that fails (an error response, which htmx does not
// swap) never settles, so it ends its transition here.
document.addEventListener("htmx:afterRequest", function (evt) {
  if (evt.detail.target === document.body && !evt.detail.successful) {
    finishConsoleTransition();
  }
});
// A restore replaces the page outright, so a navigation still in flight
// when Back was pressed no longer owns the body class.
document.addEventListener("htmx:historyRestore", function () {
  setTimeout(function () {
    syncBodyClassFromMarker();
    finishConsoleTransition();
    gsRefreshTreeCollapse();
  }, 0);
});
window.addEventListener("pageshow", syncBodyClassFromMarker);
window.addEventListener("pageshow", gsRefreshTreeCollapse);

// --- Code-browse tree sidebar: folder collapse ------------------------------
// The sidebar is server-rendered rows, nested per expanded folder
// (cbTreeNodes in tree.templ) — a directory's children only appear in the
// response when that directory is on the current path's ancestor chain or
// replayed via X-Cb-Expanded (codeSidebarRows / codeSidebarChildRows in
// handlers_codebrowse.go). So "collapsing" a folder never needs to fetch
// anything; it just hides rows already in the DOM whose data-cb-path is
// nested under the collapsed one. State is an in-memory Set per repo
// (data-cb-repo), reset on a real full-page load — collapsing folders is a
// browsing convenience, not data worth persisting.
//
// The rows live in #cb-sidebar, the <nav> that scoped code-browse
// navigations refresh out-of-band (ui/views/tree.templ); its enclosing
// <aside> scroll container is never swapped, so the sidebar's scroll
// position needs no bookkeeping here.
function gsTreeSidebar() {
  return document.getElementById("cb-sidebar");
}
// gsRendersTreeSidebar reports whether an htmx request (its target, verb
// and path) renders the code browser's sidebar for sidebar's repo: a
// scoped pane swap, or a boosted navigation to one of the repo's tree or
// blob pages (the branch switcher, a search result).
function gsRendersTreeSidebar(target, verb, url, sidebar) {
  if (target && target.id === "cb-pane") {
    return true;
  }
  if (String(verb || "").toLowerCase() !== "get") {
    return false;
  }
  var path;
  try {
    path = new URL(url || "", window.location.href).pathname;
  } catch (e) {
    return false;
  }
  var repo = "/" + (sidebar.getAttribute("data-cb-repo") || "") + "/";
  return path.indexOf(repo + "tree/") === 0 || path.indexOf(repo + "blob/") === 0;
}
var gsTreeCollapsed = Object.create(null);
function gsTreeCollapsedSet(repoKey) {
  if (!gsTreeCollapsed[repoKey]) {
    gsTreeCollapsed[repoKey] = new Set();
  }
  return gsTreeCollapsed[repoKey];
}
// gsTreeExpanded remembers every directory the server has rendered expanded
// (the active path's ancestors, plus previously remembered ones it echoed
// back). htmx:configRequest replays the set — minus explicit collapses — as
// the X-Cb-Expanded header, so folders opened by browsing into them stay
// open when a later navigation re-renders the sidebar with a different
// active path. In-memory like the collapse Set: state resets on a real page
// load. Only the repo in view is kept, and only its gsTreeExpandedMax most
// recently rendered folders (the server reads no more than that).
var gsTreeExpanded = Object.create(null);
var gsTreeExpandedMax = 100;
function gsTreeExpandedSet(repoKey) {
  if (!gsTreeExpanded[repoKey]) {
    gsTreeExpanded = Object.create(null);
    gsTreeExpanded[repoKey] = new Set();
  }
  return gsTreeExpanded[repoKey];
}
function gsRememberTreeExpansion() {
  var sidebar = gsTreeSidebar();
  if (!sidebar) {
    return;
  }
  var expanded = gsTreeExpandedSet(sidebar.getAttribute("data-cb-repo") || "");
  sidebar.querySelectorAll("[data-cb-toggle]").forEach(function (btn) {
    var row = btn.closest("[data-cb-row]");
    var path = row ? row.getAttribute("data-cb-path") || "" : "";
    if (path) {
      // Re-adding moves the path to the end: the Set iterates oldest first.
      expanded.delete(path);
      expanded.add(path);
    }
  });
  var extra = expanded.size - gsTreeExpandedMax;
  expanded.forEach(function (path) {
    if (extra > 0) {
      expanded.delete(path);
      extra--;
    }
  });
}
// gsPruneStaleTreeCollapse drops any collapsed path that is an ancestor of
// (or equal to) the page's active path. It runs only when the active path
// just changed (a real navigation), never from a same-page toggle click —
// otherwise collapsing the very folder the user is standing in would be
// wiped out the instant they clicked it. Without this, a folder collapsed
// while browsing one file could hide the next file navigated into it.
function gsPruneStaleTreeCollapse() {
  var sidebar = gsTreeSidebar();
  if (!sidebar) {
    return;
  }
  var collapsed = gsTreeCollapsedSet(sidebar.getAttribute("data-cb-repo") || "");
  var activePath = sidebar.getAttribute("data-cb-active-path") || "";
  collapsed.forEach(function (path) {
    if (activePath === path || activePath.indexOf(path + "/") === 0) {
      collapsed.delete(path);
    }
  });
}
// gsRefreshTreeCollapse is gsPruneStaleTreeCollapse + gsRememberTreeExpansion
// + gsApplyTreeCollapse, for the navigation call sites (afterSettle/
// historyRestore/pageshow/initial load) where all three need to run together.
function gsRefreshTreeCollapse() {
  gsPruneStaleTreeCollapse();
  gsRememberTreeExpansion();
  gsApplyTreeCollapse();
}
// gsApplyTreeCollapse hides every row nested under a collapsed folder and
// keeps each toggle button's aria-expanded in sync with the Set. The visible
// chevron follows for free: both SVGs are in the button and
// group-aria-expanded CSS (ui/views/tree.templ) shows exactly one.
function gsApplyTreeCollapse() {
  var sidebar = gsTreeSidebar();
  if (!sidebar) {
    return;
  }
  var collapsed = gsTreeCollapsedSet(sidebar.getAttribute("data-cb-repo") || "");
  sidebar.querySelectorAll("[data-cb-row]").forEach(function (row) {
    var path = row.getAttribute("data-cb-path") || "";
    var hidden = false;
    collapsed.forEach(function (c) {
      if (path.indexOf(c + "/") === 0) {
        hidden = true;
      }
    });
    row.hidden = hidden;
  });
  sidebar.querySelectorAll("[data-cb-toggle]").forEach(function (btn) {
    var row = btn.closest("[data-cb-row]");
    var path = row ? row.getAttribute("data-cb-path") || "" : "";
    var expanded = !collapsed.has(path);
    btn.setAttribute("aria-expanded", expanded ? "true" : "false");
  });
}
function gsToggleTreeFolder(btn) {
  var sidebar = gsTreeSidebar();
  var row = btn.closest("[data-cb-row]");
  if (!sidebar || !row) {
    return;
  }
  var path = row.getAttribute("data-cb-path") || "";
  if (!path) {
    return;
  }
  var collapsed = gsTreeCollapsedSet(sidebar.getAttribute("data-cb-repo") || "");
  if (collapsed.has(path)) {
    collapsed.delete(path);
  } else {
    collapsed.add(path);
  }
  gsApplyTreeCollapse();
}
// Clicking an expanded folder's name collapses it, same as the chevron —
// the name is the natural click target for "close this", not just the 12px
// button. Capture phase: the name is a boosted <a> whose own htmx click
// listener would fire first and navigate, so this handler must intercept
// before the event reaches the anchor. Collapsed rows keep their anchor
// behavior in both forms (the plain single-<a> row the server renders, and
// a client-collapsed row with aria-expanded="false"): navigating into a
// folder is what expands it. Modified clicks (new tab etc.) pass through.
document.addEventListener(
  "click",
  function (evt) {
    if (
      evt.defaultPrevented ||
      evt.button !== 0 ||
      evt.metaKey ||
      evt.ctrlKey ||
      evt.shiftKey ||
      evt.altKey
    ) {
      return;
    }
    var link = evt.target.closest ? evt.target.closest("[data-cb-row] a") : null;
    if (!link) {
      return;
    }
    var btn = link.closest("[data-cb-row]").querySelector("[data-cb-toggle]");
    if (!btn || btn.getAttribute("aria-expanded") !== "true") {
      return;
    }
    evt.preventDefault();
    evt.stopPropagation();
    gsToggleTreeFolder(btn);
  },
  true,
);
// gsTreeRevealCurrent scrolls the tree so the current file's row
// ([aria-current="page"]) sits in view below the sticky folder headers
// pinned above it, centering it when it has to move. mode picks how eager
// that is:
//   "load"  a fresh tree (page load, drawer opening): move unless the row
//           is fully clear of the pinned headers.
//   "nav"   a scoped navigation, where the aside and its scrollTop survive
//           on purpose: move only when the row is entirely outside
//           the scroller, i.e. the navigation came from somewhere other
//           than the tree (a crumb, a directory listing, the search).
//   "force" the header's Reveal button: always center.
function gsTreeRevealCurrent(mode) {
  var sidebar = gsTreeSidebar();
  var scroller = sidebar ? sidebar.closest("[data-cb-tree]") : null;
  var row = sidebar ? sidebar.querySelector('[aria-current="page"]') : null;
  if (!scroller || !row || row.getClientRects().length === 0) {
    return;
  }
  var box = scroller.getBoundingClientRect();
  var rect = row.getBoundingClientRect();
  // One pinned header per enclosing folder group, each a row tall.
  var pinned = 0;
  for (var el = row.parentElement; el && el !== sidebar; el = el.parentElement) {
    if (el.getAttribute("role") === "group") {
      pinned += rect.height;
    }
  }
  if (mode === "nav" && rect.bottom > box.top && rect.top < box.bottom) {
    return;
  }
  if (mode === "load" && rect.top >= box.top + pinned && rect.bottom <= box.bottom) {
    return;
  }
  var room = box.height - pinned - rect.height;
  scroller.scrollTop = Math.max(0, scroller.scrollTop + rect.top - box.top - pinned - room / 2);
}
// gsTreeCollapseAll folds every expanded folder, the header's "Collapse
// all folders" button.
function gsTreeCollapseAll() {
  var sidebar = gsTreeSidebar();
  if (!sidebar) {
    return;
  }
  var collapsed = gsTreeCollapsedSet(sidebar.getAttribute("data-cb-repo") || "");
  sidebar.querySelectorAll("[data-cb-toggle]").forEach(function (btn) {
    var row = btn.closest("[data-cb-row]");
    var path = row ? row.getAttribute("data-cb-path") || "" : "";
    if (path) {
      collapsed.add(path);
    }
  });
  gsApplyTreeCollapse();
}
// The Reveal button reopens any collapsed folder on the current path before
// scrolling to the row.
function gsTreeRevealButton() {
  gsPruneStaleTreeCollapse();
  gsApplyTreeCollapse();
  gsTreeRevealCurrent("force");
}
// On narrow screens the tree is a drawer with no layout while closed, so
// the reveal waits until it opens.
document.addEventListener("change", function (evt) {
  if (evt.target && evt.target.id === "tree-toggle" && evt.target.checked) {
    requestAnimationFrame(function () {
      gsTreeRevealCurrent("load");
    });
  }
});
gsRefreshTreeCollapse();
gsTreeRevealCurrent("load");
function gsFeedbackShell() {
  return document.getElementById("gs-feedback-shell");
}
function gsFeedbackClose() {
  var shell = gsFeedbackShell();
  if (shell) {
    shell.innerHTML = "";
  }
}
function gsFeedbackSetStatus(panel, text) {
  var status = panel ? panel.querySelector("[data-feedback-attach-status]") : null;
  if (status) {
    status.textContent = text || "";
  }
}
// gsDataURLSize is the decoded byte size of a base64 data URL.
function gsDataURLSize(dataURL) {
  var comma = dataURL.indexOf(",");
  return Math.floor(((dataURL.length - comma - 1) * 3) / 4);
}
function gsFeedbackFormatSize(bytes) {
  if (bytes < 1024) {
    return bytes + " B";
  }
  if (bytes < 1024 * 1024) {
    return Math.round(bytes / 1024) + " KB";
  }
  return (bytes / (1024 * 1024)).toFixed(1) + " MB";
}
// gsFeedbackResetFile empties the panel's one file input and re-enables it
// (the annotator disables it while a flattened copy stands in for the file).
function gsFeedbackResetFile(panel) {
  var file = panel.querySelector("[data-feedback-file]");
  if (file) {
    file.disabled = false;
    file.value = "";
  }
}
// gsFeedbackSyncFile makes the file input hold exactly the attached file (or
// nothing): picking a new image lands in the input before the user has
// confirmed it in the editor, so the input is put back to the attachment
// right away and only changes when the new image is attached.
function gsFeedbackSyncFile(panel) {
  var input = panel.querySelector("[data-feedback-file]");
  var state = gsShotState(panel);
  if (!input) {
    return;
  }
  if (!state || !state.file) {
    input.disabled = false;
    input.value = "";
    return;
  }
  try {
    var dt = new DataTransfer();
    dt.items.add(state.file);
    input.files = dt.files;
  } catch (err) {
    // No DataTransfer constructor: the input keeps whatever it holds.
  }
  input.disabled = state.rects.length > 0;
}
function gsFeedbackRemoveScreenshot(panel) {
  if (!panel) {
    return;
  }
  gsShotClear(panel);
  gsFeedbackResetFile(panel);
  gsFeedbackSetStatus(panel, "Screenshot removed.");
}
function gsFeedbackCapture(btn) {
  var panel = btn.closest("#gs-feedback-panel");
  var hidden = panel ? panel.querySelector("[data-feedback-screenshot-data]") : null;
  if (!panel || !hidden) {
    return;
  }
  if (!navigator.mediaDevices || !navigator.mediaDevices.getDisplayMedia) {
    gsFeedbackSetStatus(panel, "Screen capture is not available.");
    return;
  }
  // Capture the page under the modal, not the modal itself: hide the
  // backdrop for the duration of the capture, and steer the browser to the
  // current tab (preferCurrentTab is honored by Chromium; elsewhere the
  // picker falls back to a tab/window choice with the modal still hidden).
  var backdrop = panel.closest("[data-feedback-backdrop]");
  btn.disabled = true;
  if (backdrop) {
    backdrop.style.visibility = "hidden";
  }
  gsFeedbackSetStatus(panel, "Approve capturing this tab in the browser prompt.");
  navigator.mediaDevices
    .getDisplayMedia({
      video: { displaySurface: "browser" },
      audio: false,
      preferCurrentTab: true,
      selfBrowserSurface: "include",
    })
    .then(function (stream) {
      return new Promise(function (resolve, reject) {
        var video = document.createElement("video");
        video.muted = true;
        video.srcObject = stream;
        video.onloadedmetadata = function () {
          video
            .play()
            .then(function () {
              window.requestAnimationFrame(function () {
                try {
                  var maxWidth = 1400;
                  var scale = Math.min(1, maxWidth / Math.max(video.videoWidth, 1));
                  var canvas = document.createElement("canvas");
                  canvas.width = Math.max(1, Math.round(video.videoWidth * scale));
                  canvas.height = Math.max(1, Math.round(video.videoHeight * scale));
                  canvas.getContext("2d").drawImage(video, 0, 0, canvas.width, canvas.height);
                  resolve(canvas.toDataURL("image/jpeg", 0.72));
                } catch (err) {
                  reject(err);
                }
              });
            })
            .catch(reject);
        };
      }).finally(function () {
        stream.getTracks().forEach(function (track) {
          track.stop();
        });
      });
    })
    .then(function (dataURL) {
      gsShotPropose(panel, dataURL, "capture.jpg", gsDataURLSize(dataURL), null, btn);
      gsFeedbackSetStatus(panel, "");
    })
    .catch(function () {
      gsFeedbackSetStatus(panel, "Screenshot capture was canceled.");
    })
    .finally(function () {
      if (backdrop) {
        backdrop.style.visibility = "";
      }
      btn.disabled = false;
    });
}
document.addEventListener("click", function (evt) {
  var close = evt.target.closest("[data-feedback-close]");
  if (close) {
    evt.preventDefault();
    gsFeedbackClose();
    return;
  }
  var backdrop = evt.target.closest("[data-feedback-backdrop]");
  if (backdrop && evt.target === backdrop) {
    gsFeedbackClose();
    return;
  }
  var capture = evt.target.closest("[data-feedback-capture]");
  if (capture) {
    evt.preventDefault();
    gsFeedbackCapture(capture);
    return;
  }
  var remove = evt.target.closest("[data-feedback-remove]");
  if (remove) {
    evt.preventDefault();
    gsFeedbackRemoveScreenshot(remove.closest("#gs-feedback-panel"));
    return;
  }
  var annotate = evt.target.closest("[data-feedback-annotate]");
  if (annotate) {
    evt.preventDefault();
    gsShotOpenEditor(annotate.closest("#gs-feedback-panel"), annotate);
    return;
  }
  var replace = evt.target.closest("[data-feedback-replace]");
  if (replace) {
    evt.preventDefault();
    var replaceFile = replace.closest("#gs-feedback-panel").querySelector("[data-feedback-file]");
    if (replaceFile) {
      replaceFile.disabled = false;
      replaceFile.click();
    }
    return;
  }
  var repoDelete = evt.target.closest("[data-repo-delete]");
  if (repoDelete) {
    evt.preventDefault();
    gsRepoDelete(repoDelete);
    return;
  }
  var repoRename = evt.target.closest("[data-repo-rename]");
  if (repoRename) {
    evt.preventDefault();
    gsRepoRename(repoRename);
    return;
  }
  var repoArchive = evt.target.closest("[data-repo-archive]");
  if (repoArchive) {
    evt.preventDefault();
    gsRepoArchive(repoArchive);
    return;
  }
  var repoUnrelatedOff = evt.target.closest("[data-repo-unrelated-off]");
  if (repoUnrelatedOff) {
    evt.preventDefault();
    gsRepoUnrelatedOff(repoUnrelatedOff);
    return;
  }
  var treeToggle = evt.target.closest("[data-cb-toggle]");
  if (treeToggle) {
    evt.preventDefault();
    gsToggleTreeFolder(treeToggle);
  }
  if (evt.target.closest("[data-cb-reveal]")) {
    evt.preventDefault();
    gsTreeRevealButton();
    return;
  }
  if (evt.target.closest("[data-cb-collapse-all]")) {
    evt.preventDefault();
    gsTreeCollapseAll();
  }
});
// gsConfirm renders an in-app confirmation modal (styled .gs-confirm-*) and
// resolves true/false — the CSP-safe, on-brand replacement for window.confirm.
// Exposed on window so Solid islands can await it too. Escape and a backdrop
// click cancel; Tab is trapped between the two buttons; focus is restored to
// the trigger on close. opts: { title, message, confirmLabel, cancelLabel,
// danger }.
var gsConfirmSeq = 0;
function gsConfirm(opts) {
  opts = opts || {};
  return new Promise(function (resolve) {
    var previouslyFocused = document.activeElement;
    var seq = ++gsConfirmSeq;

    var backdrop = document.createElement("div");
    backdrop.className = "gs-confirm-backdrop";
    backdrop.setAttribute("data-gs-confirm-backdrop", "");

    var panel = document.createElement("div");
    panel.className = "gs-confirm-panel";
    panel.setAttribute("role", "alertdialog");
    panel.setAttribute("aria-modal", "true");

    var title = document.createElement("h2");
    title.className = "gs-confirm-title";
    title.id = "gs-confirm-title-" + seq;
    title.textContent = opts.title || "Are you sure?";
    panel.setAttribute("aria-labelledby", title.id);
    panel.appendChild(title);

    if (opts.message) {
      var msg = document.createElement("p");
      msg.className = "gs-confirm-msg";
      msg.id = "gs-confirm-msg-" + seq;
      msg.textContent = opts.message;
      panel.setAttribute("aria-describedby", msg.id);
      panel.appendChild(msg);
    }

    var actions = document.createElement("div");
    actions.className = "gs-confirm-actions";

    var cancelBtn = document.createElement("button");
    cancelBtn.type = "button";
    cancelBtn.className = "gs-btn gs-btn-secondary gs-confirm-cancel";
    cancelBtn.textContent = opts.cancelLabel || "Cancel";

    var goBtn = document.createElement("button");
    goBtn.type = "button";
    goBtn.className =
      "gs-btn gs-confirm-go " +
      (opts.danger ? "gs-btn-danger gs-confirm-danger" : "gs-btn-primary");
    goBtn.textContent = opts.confirmLabel || "Confirm";

    actions.appendChild(cancelBtn);
    actions.appendChild(goBtn);
    panel.appendChild(actions);
    backdrop.appendChild(panel);

    function close(result) {
      document.removeEventListener("keydown", onKey, true);
      backdrop.remove();
      if (previouslyFocused && typeof previouslyFocused.focus === "function") {
        try {
          previouslyFocused.focus();
        } catch (e) {
          /* trigger left the DOM (e.g. an htmx swap) */
        }
      }
      resolve(result);
    }

    function onKey(evt) {
      if (evt.key === "Escape") {
        evt.preventDefault();
        close(false);
        return;
      }
      if (evt.key === "Tab") {
        // Keep focus on the dialog's two buttons.
        var order = [cancelBtn, goBtn];
        var idx = order.indexOf(document.activeElement);
        if (evt.shiftKey && idx <= 0) {
          evt.preventDefault();
          goBtn.focus();
        } else if (!evt.shiftKey && idx === order.length - 1) {
          evt.preventDefault();
          cancelBtn.focus();
        }
      }
    }

    cancelBtn.addEventListener("click", function () {
      close(false);
    });
    goBtn.addEventListener("click", function () {
      close(true);
    });
    backdrop.addEventListener("click", function (evt) {
      if (evt.target === backdrop) {
        close(false);
      }
    });
    document.addEventListener("keydown", onKey, true);

    document.body.appendChild(backdrop);
    goBtn.focus();
  });
}
window.gsConfirm = gsConfirm;

// gsRepoDelete confirms, then DELETEs the repo via the JSON API (owner/admin
// only, server-side) and redirects on success. The CSRF token is attached
// manually because this is a plain fetch, not an htmx request.
function gsRepoDelete(btn) {
  var repo = btn.getAttribute("data-repo");
  if (!repo) {
    return;
  }
  var redirect = btn.getAttribute("data-redirect") || "/";
  gsConfirm({
    title: "Delete repository",
    message: "Delete " + repo + " and all of its reviews? This cannot be undone.",
    confirmLabel: "Delete repository",
    danger: true,
  }).then(function (ok) {
    if (!ok) {
      return;
    }
    var headers = {};
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      headers["X-CSRF-Token"] = meta.content;
    }
    btn.disabled = true;
    fetch("/api/v1/repos/" + repo, { method: "DELETE", headers: headers })
      .then(function (r) {
        if (r.ok) {
          window.location.href = redirect;
        } else {
          btn.disabled = false;
          gsShowToast("Could not delete " + repo + " (" + r.status + ").");
        }
      })
      .catch(function () {
        btn.disabled = false;
        gsShowToast("Network error: could not delete " + repo + ".");
      });
  });
}
// gsRepoPatch sends one change to the repo through the JSON API (PATCH
// /api/v1/repos/{ns}/{name}, repo admins only, checked server-side) and
// resolves to the response, or rejects with the server's error message.
function gsRepoPatch(repo, change) {
  var headers = { "Content-Type": "application/json" };
  var meta = document.querySelector('meta[name="csrf-token"]');
  if (meta && meta.content) {
    headers["X-CSRF-Token"] = meta.content;
  }
  return fetch("/api/v1/repos/" + repo, {
    method: "PATCH",
    headers: headers,
    body: JSON.stringify(change),
  }).then(function (r) {
    if (r.ok) {
      return r.json();
    }
    return r
      .json()
      .catch(function () {
        return {};
      })
      .then(function (body) {
        var msg = body && body.error && body.error.message;
        throw new Error(msg || "the server answered " + r.status);
      });
  });
}

// gsRepoRename confirms, renames the repo, and goes to its settings under
// the new name.
function gsRepoRename(btn) {
  var repo = btn.getAttribute("data-repo");
  var row = btn.closest("[data-repo-rename-row]");
  var input = row && row.querySelector("[data-repo-rename-input]");
  if (!repo || !input) {
    return;
  }
  var name = input.value.trim();
  var ns = repo.split("/")[0];
  if (!name || ns + "/" + name === repo) {
    input.focus();
    return;
  }
  gsConfirm({
    title: "Rename repository",
    message:
      "Rename " +
      repo +
      " to " +
      ns +
      "/" +
      name +
      "? The old name redirects to it until someone creates a repository with that name.",
    confirmLabel: "Rename",
    danger: true,
  }).then(function (ok) {
    if (!ok) {
      return;
    }
    btn.disabled = true;
    gsRepoPatch(repo, { name: name })
      .then(function (out) {
        window.location.href = "/" + (out.qualified_name || ns + "/" + name) + "/settings#danger";
      })
      .catch(function (err) {
        btn.disabled = false;
        gsShowToast("Could not rename " + repo + ": " + err.message);
      });
  });
}

// gsRepoArchive archives or unarchives the repo (data-archived is the
// state asked for), confirming an archive first, then reloads the page.
function gsRepoArchive(btn) {
  var repo = btn.getAttribute("data-repo");
  if (!repo) {
    return;
  }
  var archive = btn.getAttribute("data-archived") === "true";
  var ask = archive
    ? gsConfirm({
        title: "Archive repository",
        message:
          "Archive " +
          repo +
          "? It becomes read-only: no pushes, reviews, comments, issues or CI until it is unarchived. Clones and fetches keep working.",
        confirmLabel: "Archive",
        danger: true,
      })
    : Promise.resolve(true);
  ask.then(function (ok) {
    if (!ok) {
      return;
    }
    btn.disabled = true;
    gsRepoPatch(repo, { archived: archive })
      .then(function () {
        window.location.reload();
      })
      .catch(function (err) {
        btn.disabled = false;
        gsShowToast(
          "Could not " + (archive ? "archive " : "unarchive ") + repo + ": " + err.message,
        );
      });
  });
}

// gsRepoUnrelatedOff confirms, then turns off the unrelated-history check of
// a repo that took over a renamed repo's name.
function gsRepoUnrelatedOff(btn) {
  var repo = btn.getAttribute("data-repo");
  if (!repo) {
    return;
  }
  gsConfirm({
    title: "Turn off the check",
    message:
      "Let " +
      repo +
      " take pushes of history unrelated to its own? A clone of the renamed repository that still points here could then push to it.",
    confirmLabel: "Turn off",
    danger: true,
  }).then(function (ok) {
    if (!ok) {
      return;
    }
    btn.disabled = true;
    gsRepoPatch(repo, { unrelated_history_check: false })
      .then(function () {
        window.location.reload();
      })
      .catch(function (err) {
        btn.disabled = false;
        gsShowToast("Could not turn the check off: " + err.message);
      });
  });
}

// Console page behaviors, delegated via data-* attributes so views carry no
// inline handlers (strict CSP forbids them). Same idiom as the feedback/theme
// delegation above: closest() dispatch, CSRF from the meta tag, gsShowToast
// for failures.

// gsFlashCopied is for icon-only buttons ([data-copy-icon]), whose label is
// an SVG worth keeping: it sets data-copied for a moment and the button's
// own CSS swaps in a check mark.
function gsFlashCopied(btn) {
  btn.setAttribute("data-copied", "");
  setTimeout(function () {
    btn.removeAttribute("data-copied");
  }, 1200);
}
// gsExecCopy copies text through a throwaway textarea and
// document.execCommand("copy"). It is the fallback for a page without
// navigator.clipboard, which browsers only expose on https and localhost: a
// self-hosted server on plain http still gets a working Copy.
function gsExecCopy(text) {
  return new Promise(function (resolve, reject) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.opacity = "0";
    document.body.appendChild(area);
    area.focus();
    area.select();
    var ok = false;
    try {
      ok = document.execCommand("copy");
    } catch (_) {}
    area.remove();
    (ok ? resolve : reject)();
  });
}
// gsWriteClipboard puts text on the clipboard, falling back to gsExecCopy
// when the Clipboard API is missing or refuses.
function gsWriteClipboard(text) {
  if (navigator.clipboard && navigator.clipboard.writeText) {
    return navigator.clipboard.writeText(text).catch(function () {
      return gsExecCopy(text);
    });
  }
  return gsExecCopy(text);
}
// gsCopyToClipboard copies what a [data-copy-*] button names and leaves the
// result on the button: data-copy-state="copied" or "failed" (the button's
// own CSS recolors off it) and the label "Copied" or "Copy failed", written
// to its [data-copy-label] child when it has one. An icon-only button
// ([data-copy-icon]) keeps its SVG: it flashes a check on success and
// toasts on failure.
function gsCopyToClipboard(btn) {
  function show(state) {
    btn.setAttribute("data-copy-state", state);
    if (!btn.hasAttribute("data-copy-icon")) {
      var label = btn.querySelector("[data-copy-label]") || btn;
      label.textContent = state === "copied" ? "Copied" : "Copy failed";
    }
  }
  function done() {
    show("copied");
    if (btn.hasAttribute("data-copy-icon")) {
      gsFlashCopied(btn);
    }
  }
  function failed(message) {
    show("failed");
    if (btn.hasAttribute("data-copy-icon")) {
      gsShowToast(message || "Could not copy.");
    }
  }
  var write = function (text) {
    gsWriteClipboard(text).then(done, function () {
      failed();
    });
  };
  if (btn.hasAttribute("data-copy-text")) {
    write(btn.getAttribute("data-copy-text"));
    return;
  }
  // data-copy-href copies an absolute link: a site path resolved against
  // the page, carrying the page's #L<n> or #L<a>-L<b> line anchor along
  // when it has one (the code browser's permalink). The permalink pins the
  // commit itself, so the anchor's own @<commit> is left off. A button's
  // data-copy-hash (codebrowse.js keeps it on the permalink) names the
  // selected lines when the address does not.
  var href = btn.getAttribute("data-copy-href");
  if (href) {
    var link = new URL(href, window.location.href);
    var lines = /^(#L\d+(?:-L?\d+)?)(?:@[0-9a-f]{7,40})?$/.exec(window.location.hash);
    if (btn.hasAttribute("data-copy-hash")) {
      link.hash = btn.getAttribute("data-copy-hash");
    } else if (lines) {
      link.hash = lines[1];
    }
    write(link.toString());
    return;
  }
  // data-copy-from names an element to copy from: an input's value (which
  // is selected too, so the viewer sees what went) or another element's
  // text.
  var from = btn.getAttribute("data-copy-from");
  if (from) {
    var src = document.querySelector(from);
    if (src) {
      if ("value" in src) {
        if (typeof src.select === "function") {
          src.select();
        }
        write(src.value);
      } else {
        write(src.textContent);
      }
    }
    return;
  }
  // data-copy-url fetches the text when the button is pressed. Handing the
  // clipboard a promise (ClipboardItem) keeps the click's user activation
  // through the fetch, which Safari requires; elsewhere the text is fetched
  // first and written after.
  var url = btn.getAttribute("data-copy-url");
  if (url) {
    var text = fetch(url).then(function (r) {
      if (!r.ok) {
        throw new Error("copy-url " + r.status);
      }
      return r.text();
    });
    if (window.ClipboardItem && navigator.clipboard && navigator.clipboard.write) {
      navigator.clipboard
        .write([
          new ClipboardItem({
            "text/plain": text.then(function (t) {
              return new Blob([t], { type: "text/plain" });
            }),
          }),
        ])
        .then(done, function () {
          failed("Could not copy the file contents.");
        });
    } else {
      text.then(write, function () {
        failed("Could not fetch the file contents.");
      });
    }
  }
}
// gsAPIErrorFromBody is the API's error envelope in body ({code, message,
// details}), or null when body is not one.
function gsAPIErrorFromBody(body) {
  try {
    var e = (JSON.parse(body) || {}).error;
    return e && typeof e === "object" ? e : null;
  } catch (_) {
    return null;
  }
}

// gsFollowGitHubAuth answers the API's github_user_auth_required (posting
// to GitHub as yourself with no usable GitHub authorization): Connect or
// Reconnect GitHub opens in a new tab, which comes back to this page, so
// this page and anything typed into it stay as they are. When the browser
// blocks the tab, the toast carries the link. It reports whether e was
// that answer.
function gsFollowGitHubAuth(e) {
  if (!e || e.code !== "github_user_auth_required" || !e.details || !e.details.auth_url) {
    return false;
  }
  var to = new URL(e.details.auth_url, window.location.origin);
  if (to.origin !== window.location.origin) {
    return false;
  }
  to.searchParams.set("next", window.location.pathname + window.location.search);
  var href = to.pathname + to.search;
  var tab = window.open(href, "_blank");
  gsShowLinkToast(
    e.message || "Connect GitHub to post to GitHub as yourself.",
    tab ? "" : href,
    "Open",
  );
  return true;
}

function gsApiPost(btn) {
  var url = btn.getAttribute("data-api-post");
  if (!url) {
    return;
  }
  // send() holds the POST so the optional confirm can gate it. Buttons opt into
  // the in-app dialog with data-confirm (the message); data-confirm-title,
  // data-confirm-label, and data-confirm-danger tune its presentation.
  function send() {
    var headers = { "Content-Type": "application/json" };
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      headers["X-CSRF-Token"] = meta.content;
    }
    btn.disabled = true;
    fetch(url, { method: "POST", headers: headers, body: "{}" })
      .then(function (r) {
        if (r.ok) {
          window.location.reload();
        } else {
          btn.disabled = false;
          r.text().then(function (t) {
            var e = gsAPIErrorFromBody(t);
            if (gsFollowGitHubAuth(e)) {
              return;
            }
            if (e && e.message) {
              gsShowToast(e.message);
              return;
            }
            gsShowToast("Request failed (" + r.status + "): " + t.slice(0, 200));
          });
        }
      })
      .catch(function () {
        btn.disabled = false;
        gsShowToast("Network error: request not sent.");
      });
  }
  var confirmMsg = btn.getAttribute("data-confirm");
  if (!confirmMsg) {
    send();
    return;
  }
  gsConfirm({
    title: btn.getAttribute("data-confirm-title") || "Are you sure?",
    message: confirmMsg,
    confirmLabel: btn.getAttribute("data-confirm-label") || "Confirm",
    danger: btn.hasAttribute("data-confirm-danger"),
  }).then(function (ok) {
    if (ok) {
      send();
    }
  });
}
// --- The ready line (docs/design/2026-12-05-policy-star-checks.md) --------
// A [data-ready-move] button moves its stack's ready line at one review:
// data-ready="true" makes it and everything below it ready ("Ready through
// here"), "false" leaves only the reviews below it ready ("Back to draft").
// The stack overview's rows, the review page's stack rail and the status
// popover all carry one. A move down takes effect at once and offers Undo,
// which moves the line back up to where it was; within the server's undo
// window that notifies no one again. After any move the page redraws what
// it shows of the stack: the elements marked [data-ready-region] when the
// page has them (the stack overview), and the status bar's island refetches
// (gs-ready-line-moved). The review page's header and rail follow the
// move's stack.ready_line event, as they follow every change to the stack
// (widgets/review-signals/pageRefresh.ts): a second redraw from here would
// only race it.

// gsReadyMove posts the move and resolves to the answer, or rejects with
// the server's message.
function gsReadyMove(repo, review, ready) {
  var headers = { "Content-Type": "application/json" };
  var meta = document.querySelector('meta[name="csrf-token"]');
  if (meta && meta.content) {
    headers["X-CSRF-Token"] = meta.content;
  }
  var url = "/api/v1/repos/" + repo + "/reviews/" + encodeURIComponent(review) + "/ready";
  return fetch(url, {
    method: "POST",
    headers: headers,
    body: JSON.stringify({ ready: ready }),
  }).then(function (r) {
    if (r.ok) {
      return r.json();
    }
    return r.text().then(function (t) {
      var e = gsAPIErrorFromBody(t);
      throw new Error((e && e.message) || "the server answered " + r.status);
    });
  });
}

// gsReadyRedraw shows the line where it is now. A page with
// [data-ready-region] elements (the stack overview's rail and reviews)
// refetches itself and swaps each region, matched by id, then says so
// (gs-ready-regions-swapped) so islands that render into a region can
// find their new elements.
function gsReadyRedraw() {
  var regions = document.querySelectorAll("[data-ready-region][id]");
  if (regions.length > 0) {
    fetch(window.location.pathname + window.location.search, {
      headers: { Accept: "text/html" },
      credentials: "same-origin",
    })
      .then(function (r) {
        return r.ok ? r.text() : Promise.reject(new Error("the server answered " + r.status));
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        regions.forEach(function (old) {
          var fresh = doc.getElementById(old.id);
          if (!fresh || !old.parentNode) {
            return;
          }
          var node = document.importNode(fresh, true);
          old.parentNode.replaceChild(node, old);
          if (window.htmx) {
            window.htmx.process(node);
          }
        });
        document.body.dispatchEvent(new CustomEvent("gs-ready-regions-swapped"));
      })
      .catch(function () {
        window.location.reload();
      });
  }
  document.body.dispatchEvent(new CustomEvent("gs-ready-line-moved"));
}

// gsReadyList names reviews for a toast: "R14", "R14 and R15", "R13, R14
// and R15".
function gsReadyList(ids) {
  if (ids.length <= 1) {
    return ids.join("");
  }
  return ids.slice(0, -1).join(", ") + " and " + ids[ids.length - 1];
}

// gsReadyToast is the toast a move leaves: its message and, for a move
// down, Undo. It stays a little longer than the failure toast, so there
// is time to take the move back.
function gsReadyToast(message, undo) {
  var existing = document.querySelector(".gs-toast");
  if (existing) {
    existing.remove();
  }
  var el = document.createElement("div");
  el.className = "gs-toast is-info";
  el.setAttribute("role", "status");
  el.setAttribute("data-ready-toast", "");
  var text = document.createElement("span");
  text.textContent = message;
  el.appendChild(text);
  if (undo) {
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "gs-btn gs-btn-sm gs-btn-secondary";
    btn.setAttribute("data-ready-undo", "");
    btn.textContent = "Undo";
    btn.addEventListener("click", function () {
      btn.disabled = true;
      undo().then(
        function () {
          el.remove();
        },
        function () {
          btn.disabled = false;
        },
      );
    });
    el.appendChild(btn);
  }
  var close = document.createElement("button");
  close.type = "button";
  close.className = "gs-toast-close";
  close.setAttribute("aria-label", "Dismiss");
  close.innerHTML =
    '<svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8"/></svg>';
  close.addEventListener("click", function () {
    el.remove();
  });
  el.appendChild(close);
  document.body.appendChild(el);
  setTimeout(function () {
    el.remove();
  }, 10000);
}

// gsReadyClick runs a [data-ready-move] button.
function gsReadyClick(btn) {
  var repo = btn.getAttribute("data-ready-repo");
  var review = btn.getAttribute("data-ready-review");
  if (!repo || !review || btn.disabled) {
    return;
  }
  var ready = btn.getAttribute("data-ready") === "true";
  btn.disabled = true;
  gsReadyMove(repo, review, ready)
    .then(function (res) {
      // The popover's island keeps its button across the redraw.
      btn.disabled = false;
      gsReadyRedraw();
      var gone = res.no_longer_ready || [];
      if (!ready && gone.length > 0 && res.ready_before) {
        gsReadyToast(gsReadyList(gone) + " back to draft.", function () {
          return gsReadyMove(repo, res.ready_before, true).then(gsReadyRedraw, function (err) {
            gsShowToast("Could not undo: " + err.message);
            throw err;
          });
        });
        return;
      }
      var told = [];
      (res.notified || []).forEach(function (n) {
        (n.reviewers || []).forEach(function (h) {
          if (told.indexOf(h) < 0) {
            told.push(h);
          }
        });
      });
      if (ready && told.length > 0) {
        gsReadyToast("Ready through " + review + ". Notified " + gsReadyList(told) + ".", null);
      }
    })
    .catch(function (err) {
      btn.disabled = false;
      gsShowToast("Could not move the ready line: " + err.message);
    });
}
document.addEventListener("click", function (evt) {
  var btn = evt.target.closest ? evt.target.closest("[data-ready-move]") : null;
  if (btn) {
    evt.preventDefault();
    evt.stopPropagation();
    gsReadyClick(btn);
  }
});

// Resource error events don't bubble, so this listens in the capture phase:
// a broken avatar (or any [data-remove-on-error] resource) removes itself and
// lets the styled fallback behind it show through.
document.addEventListener(
  "error",
  function (evt) {
    var el = evt.target;
    if (el instanceof Element && el.hasAttribute("data-remove-on-error")) {
      el.remove();
    }
  },
  true,
);
// Tooltips: any [data-tip] element shows its text in a floating box on
// hover and on keyboard focus, at once rather than after the browser's
// title delay. The element carries the same text as its aria-label for
// screen readers, and no title, so the native tooltip doesn't show too.
// One box, fixed-positioned, so a scrolling table, a stretched row link or
// a sticky footer can't clip it.
(function () {
  var tipBox = null;
  function showTip(el) {
    // A boosted navigation replaces the body, box and all; make a new one.
    if (!tipBox || !tipBox.isConnected) {
      tipBox = document.createElement("div");
      tipBox.setAttribute("role", "tooltip");
      tipBox.setAttribute("data-tooltip", "");
      var st = tipBox.style;
      st.position = "fixed";
      st.zIndex = "60";
      st.maxWidth = "280px";
      st.padding = "6px 10px";
      st.border = "1px solid var(--color-console-line-strong)";
      st.borderRadius = "3px";
      st.background = "var(--color-console-bg-2)";
      st.color = "var(--color-console-ink-80)";
      st.font = "11.5px/1.45 var(--font-sans, system-ui, sans-serif)";
      st.boxShadow = "0 6px 20px rgba(0, 0, 0, 0.35)";
      st.pointerEvents = "none";
      document.body.appendChild(tipBox);
    }
    tipBox.textContent = el.getAttribute("data-tip");
    tipBox.hidden = false;
    var r = el.getBoundingClientRect();
    var b = tipBox.getBoundingClientRect();
    var left = Math.min(
      Math.max(8, r.left + r.width / 2 - b.width / 2),
      window.innerWidth - b.width - 8,
    );
    var top = r.top - b.height - 6;
    if (top < 8) top = r.bottom + 6;
    tipBox.style.left = left + "px";
    tipBox.style.top = top + "px";
  }
  function hideTip() {
    if (tipBox) tipBox.hidden = true;
  }
  document.addEventListener("mouseover", function (e) {
    var el = e.target.closest && e.target.closest("[data-tip]");
    if (el) showTip(el);
  });
  document.addEventListener("mouseout", function (e) {
    if (e.target.closest && e.target.closest("[data-tip]")) hideTip();
  });
  document.addEventListener("focusin", function (e) {
    var el = e.target.closest && e.target.closest("[data-tip]");
    if (el) showTip(el);
    else hideTip();
  });
  document.addEventListener("focusout", hideTip);
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") hideTip();
  });
  document.addEventListener("scroll", hideTip, true);
  document.addEventListener("htmx:beforeSwap", hideTip);
})();
// Menus built on native <details> (the console top bar's menus, the
// repo-home branch switcher and clone menu, and the dashboard's header
// popovers) close when a click lands anywhere outside them, so they behave
// like popovers and only one is open at a time.
document.addEventListener("click", function (evt) {
  document
    .querySelectorAll("details[data-console-menu][open], details[data-popover][open]")
    .forEach(function (open) {
      if (!open.contains(evt.target)) {
        open.removeAttribute("open");
      }
    });
});
// --- Console top bar ------------------------------------------------------
// Escape closes an open bar menu and hands focus back to its control. It
// runs in the capture phase and swallows the key only when it closed
// something, so page-level Escape handlers (the review page's focus mode,
// its bar popovers) still get every Escape that had no menu to close.
document.addEventListener(
  "keydown",
  function (evt) {
    if (evt.key !== "Escape") {
      return;
    }
    var open = document.querySelectorAll("details[data-console-menu][open]");
    if (!open.length) {
      return;
    }
    var focusInMenu = null;
    open.forEach(function (menu) {
      if (menu.contains(document.activeElement)) {
        focusInMenu = menu;
      }
      menu.removeAttribute("open");
    });
    var summary = (focusInMenu || open[open.length - 1]).querySelector("summary");
    if (summary) {
      summary.focus();
    }
    evt.preventDefault();
    evt.stopPropagation();
  },
  true,
);
// --- Global search --------------------------------------------------------
// The bar's search ([data-global-search], navbar_search.templ). The trigger
// button (or Cmd/Ctrl+K) opens a text input in the same box with a results
// panel under it; htmx on the input fetches /-/nav/search as the viewer
// types and swaps the rows into [data-global-search-results]. Everything
// else lives here: the highlighted row (aria-selected, moved by the arrow
// keys, Tab, and the pointer), Enter to open it (Cmd/Ctrl+Enter in a new
// tab), Shift+Tab to cycle the filter chips, a group's "N more" row to
// expand it in place, and Escape or an outside click to close. The This
// repo / Everywhere scope switch is pointer-only. A boosted navigation
// renders a fresh bar, so no state outlives a page.
function gsSearchRoot() {
  return document.querySelector("[data-global-search]");
}
function gsSearchIsOpen(root) {
  return !!root && root.hasAttribute("data-open");
}
function gsSearchInput(root) {
  return root.querySelector("[data-global-search-input]");
}
function gsSearchOpen(root) {
  var trigger = root.querySelector("[data-global-search-trigger]");
  if (!trigger || trigger.getClientRects().length === 0) {
    return;
  }
  if (!gsSearchIsOpen(root)) {
    document.querySelectorAll("details[data-console-menu][open]").forEach(function (menu) {
      menu.removeAttribute("open");
    });
    gsAdminNavDismiss();
    root.setAttribute("data-open", "");
    root.querySelector("[data-global-search-popup]").hidden = false;
    trigger.setAttribute("aria-expanded", "true");
    // An empty box asks for the Recent rows, if there are any to show.
    if (gsSearchInput(root).value === "" && gsSearchRecentShown().length) {
      gsSearchRefresh(root);
    }
  }
  var input = gsSearchInput(root);
  input.focus();
  input.select();
}
function gsSearchClose(root, restoreFocus) {
  if (!gsSearchIsOpen(root)) {
    return;
  }
  root.removeAttribute("data-open");
  root.removeAttribute("data-search-enter");
  gsCodeExit(root, false);
  root.querySelector("[data-global-search-popup]").hidden = true;
  var trigger = root.querySelector("[data-global-search-trigger]");
  trigger.setAttribute("aria-expanded", "false");
  if (restoreFocus) {
    trigger.focus();
  }
}
function gsSearchItems(root) {
  return Array.prototype.slice.call(root.querySelectorAll("[data-search-item]"));
}
function gsSearchSelect(root, item, scroll) {
  var input = gsSearchInput(root);
  gsSearchItems(root).forEach(function (it) {
    it.setAttribute("aria-selected", it === item ? "true" : "false");
  });
  if (!item) {
    input.removeAttribute("aria-activedescendant");
    return;
  }
  input.setAttribute("aria-activedescendant", item.id);
  if (scroll) {
    item.scrollIntoView({ block: "nearest" });
  }
}
// gsSearchRefresh re-runs the current query (after a chip or scope change).
// Any expanded group folds back unless expand names one.
function gsSearchRefresh(root, expand) {
  root.querySelector("[data-global-search-expand]").value = expand || "";
  gsSearchInput(root).dispatchEvent(new CustomEvent("search-refresh"));
}
// gsSearchExpand re-runs the query with a group's "N more" row expanded;
// the first row it reveals takes the highlight once the results land.
function gsSearchExpand(root, group) {
  var kind = gsSearchMoreRowKind[group];
  if (!kind) {
    return;
  }
  var shown = root.querySelectorAll('[data-search-item="' + kind + '"]').length;
  root.setAttribute("data-search-reveal", kind + ":" + shown);
  gsSearchRefresh(root, group);
}
// gsSearchMoreRowKind maps an expandable group onto its rows' item kind.
var gsSearchMoreRowKind = { files: "file", symbols: "symbol" };
function gsSearchSetKind(root, kind) {
  root.querySelectorAll("[data-search-kind]").forEach(function (chip) {
    chip.setAttribute(
      "aria-pressed",
      chip.getAttribute("data-search-kind") === kind ? "true" : "false",
    );
  });
  root.querySelector("[data-global-search-kind]").value = kind;
  gsSearchRefresh(root);
}
function gsSearchSetScope(root, scope) {
  var field = root.querySelector("[data-global-search-scope]");
  if (!root.querySelector("[data-search-scope]")) {
    return;
  }
  root.querySelectorAll("[data-search-scope]").forEach(function (opt) {
    opt.setAttribute(
      "aria-checked",
      opt.getAttribute("data-search-scope") === scope ? "true" : "false",
    );
  });
  field.value = scope;
  gsSearchRefresh(root);
}
// gsSearchActivate opens a row as Enter does; mod is Cmd/Ctrl.
function gsSearchActivate(root, pick, mod) {
  if (!pick) {
    return;
  }
  if (pick.hasAttribute("data-search-more")) {
    gsSearchExpand(root, pick.getAttribute("data-search-more"));
    return;
  }
  // With a Code group in the results, Cmd/Ctrl+Enter (or Enter on its
  // last row) opens every code match.
  if (
    pick.hasAttribute("data-search-code-all") ||
    (mod && root.querySelector("[data-search-code-all]"))
  ) {
    gsCodeEnter(root);
    return;
  }
  // Cmd/Ctrl+Enter opens a link row in a new tab; a button row (a Go to
  // theme switch) has nowhere to open, so it just runs.
  if (mod && pick.href) {
    window.open(pick.href, "_blank", "noopener");
    return;
  }
  gsSearchClose(root, false);
  pick.click();
}
// gsSearchAsking names the search the panel's fields ask for now. Each
// quick search records it as sent (data-search-asked), and the rows it
// swaps in as shown (data-search-shown), so a difference means the rows on
// screen answer an older query or filter. Before any search, the rows are
// the server's hint for an empty box.
function gsSearchAsking(root) {
  return [
    gsSearchInput(root).value,
    root.querySelector("[data-global-search-kind]").value,
    root.querySelector("[data-global-search-scope]").value,
    root.querySelector("[data-global-search-expand]").value,
  ].join("\n");
}
function gsSearchStale(root) {
  var shown = root.getAttribute("data-search-shown");
  return shown === null ? gsSearchInput(root).value !== "" : shown !== gsSearchAsking(root);
}
// --- Global search: recent repos and reviews ---
// The browser keeps the repos and reviews the viewer opened lately
// (localStorage, newest first, each "ns/name" or "ns/name/R12") and sends
// them with an empty box's search as ?recent=; the server renders them as
// the Recent group after the same read checks as any result
// (nav_search_recent.go). The page's own repo and review are left out, so
// the first row, which Enter opens, goes somewhere else. Storage can be
// missing or full (private windows), which only costs the list.
var gsSearchRecentKey = "gs-search-recent";
var gsSearchRecentMax = 10;
function gsSearchRecentLoad() {
  try {
    var list = JSON.parse(window.localStorage.getItem(gsSearchRecentKey) || "[]");
    return Array.isArray(list)
      ? list.filter(function (e) {
          return typeof e === "string";
        })
      : [];
  } catch (e) {
    return [];
  }
}
// gsSearchPageEntries names the page's repo and, on a review page, the
// review, newest first; [] off a repo.
function gsSearchPageEntries() {
  var root = gsSearchRoot();
  var field = root && root.querySelector('#global-search-params input[name="repo"]');
  var repo = field ? field.value : "";
  if (!repo) {
    return [];
  }
  var path = window.location.pathname;
  try {
    path = decodeURIComponent(path);
  } catch (e) {
    // A malformed escape leaves the raw path, which just won't match.
  }
  var m = path.slice(repo.length + 1).match(/^\/reviews\/(R\d+)(?:\/|$)/);
  return path.indexOf("/" + repo + "/") === 0 && m ? [repo + "/" + m[1], repo] : [repo];
}
// gsSearchRecordVisit puts the page's repo and review at the top of the list.
function gsSearchRecordVisit() {
  var page = gsSearchPageEntries();
  if (!page.length) {
    return;
  }
  var list = page.concat(
    gsSearchRecentLoad().filter(function (e) {
      return page.indexOf(e) < 0;
    }),
  );
  try {
    window.localStorage.setItem(
      gsSearchRecentKey,
      JSON.stringify(list.slice(0, gsSearchRecentMax)),
    );
  } catch (e) {
    // Storage off or full: nothing to remember into.
  }
}
// gsSearchRecentShown is the list the Recent group asks for: all of it
// but the page's own entries.
function gsSearchRecentShown() {
  var page = gsSearchPageEntries();
  return gsSearchRecentLoad().filter(function (e) {
    return page.indexOf(e) < 0;
  });
}
document.addEventListener("DOMContentLoaded", gsSearchRecordVisit);
// A boosted visit swaps the body, bar included.
document.addEventListener("htmx:afterSettle", function (evt) {
  if (evt.detail.target === document.body) {
    gsSearchRecordVisit();
  }
});
document.addEventListener("htmx:configRequest", function (evt) {
  var elt = evt.detail.elt;
  if (!elt || !elt.hasAttribute || !elt.hasAttribute("data-global-search-input")) {
    return;
  }
  if (elt.value.trim() !== "") {
    return;
  }
  var recent = gsSearchRecentShown();
  if (recent.length) {
    evt.detail.parameters.recent = recent.join(",");
  }
});
function gsSearchCycleKind(root) {
  var chips = Array.prototype.slice.call(root.querySelectorAll("[data-search-kind]"));
  var at = chips.findIndex(function (chip) {
    return chip.getAttribute("aria-pressed") === "true";
  });
  gsSearchSetKind(root, chips[(at + 1) % chips.length].getAttribute("data-search-kind"));
}
document.addEventListener("click", function (evt) {
  var root = gsSearchRoot();
  if (!root || !evt.target.closest) {
    return;
  }
  if (!root.contains(evt.target)) {
    gsSearchClose(root, false);
    return;
  }
  if (evt.target.closest("[data-global-search-trigger]")) {
    evt.preventDefault();
    if (gsSearchIsOpen(root)) {
      gsSearchClose(root, true);
    } else {
      gsSearchOpen(root);
    }
    return;
  }
  var chip = evt.target.closest("[data-search-kind]");
  if (chip) {
    gsSearchSetKind(root, chip.getAttribute("data-search-kind"));
    gsSearchInput(root).focus();
    return;
  }
  var scope = evt.target.closest("[data-search-scope]");
  if (scope) {
    gsSearchSetScope(root, scope.getAttribute("data-search-scope"));
    gsSearchInput(root).focus();
    return;
  }
  if (evt.target.closest("[data-search-code-all]")) {
    gsCodeEnter(root);
    return;
  }
  var more = evt.target.closest("[data-search-more]");
  if (more) {
    gsSearchExpand(root, more.getAttribute("data-search-more"));
    gsSearchInput(root).focus();
    return;
  }
  // A row opened with the pointer: close before the boosted swap so the
  // history snapshot never holds an open panel.
  if (evt.target.closest("[data-search-item]") && !(evt.metaKey || evt.ctrlKey || evt.shiftKey)) {
    gsSearchClose(root, false);
  }
});
// Cmd/Ctrl+K opens the search from anywhere, or reselects the query when it
// is already open.
document.addEventListener("keydown", function (evt) {
  if (!(evt.metaKey || evt.ctrlKey) || evt.altKey || evt.shiftKey) {
    return;
  }
  if (evt.key !== "k" && evt.key !== "K") {
    return;
  }
  var root = gsSearchRoot();
  if (!root) {
    return;
  }
  evt.preventDefault();
  gsSearchOpen(root);
});
// Escape closes the search and hands focus back to the trigger. Capture
// phase, and only while open, like the bar menus' Escape above, so page
// handlers (the review page's focus mode) never see an Escape the search
// consumed.
// gsKeyComposing reports a key that belongs to an IME composition in
// progress (Enter commits the candidate, the arrows pick one, Escape
// cancels it); 229 is the keyCode browsers report for those.
function gsKeyComposing(evt) {
  return evt.isComposing || evt.keyCode === 229;
}
document.addEventListener(
  "keydown",
  function (evt) {
    if (evt.key !== "Escape" || gsKeyComposing(evt)) {
      return;
    }
    var root = gsSearchRoot();
    if (!gsSearchIsOpen(root)) {
      return;
    }
    evt.preventDefault();
    evt.stopPropagation();
    // Escape in the code matches view steps back to the quick list.
    if (gsCodeIsOpen(root)) {
      gsCodeExit(root, true);
      return;
    }
    gsSearchClose(root, true);
  },
  true,
);
document.addEventListener("keydown", function (evt) {
  var input = evt.target.closest ? evt.target.closest("[data-global-search-input]") : null;
  if (!input || gsKeyComposing(evt)) {
    return;
  }
  var root = input.closest("[data-global-search]");
  if (gsCodeIsOpen(root)) {
    gsCodeKeydown(root, evt);
    return;
  }
  // Shift+Tab cycles the filter chips; plain Tab walks the rows like
  // ArrowDown. Either way focus stays in the input.
  if (evt.key === "Tab" && evt.shiftKey) {
    evt.preventDefault();
    gsSearchCycleKind(root);
    return;
  }
  if (
    evt.key !== "ArrowDown" &&
    evt.key !== "ArrowUp" &&
    evt.key !== "Tab" &&
    evt.key !== "Enter"
  ) {
    return;
  }
  var items = gsSearchItems(root);
  var selected = root.querySelector('[data-search-item][aria-selected="true"]');
  var at = items.indexOf(selected);
  if (evt.key === "Enter") {
    evt.preventDefault();
    var mod = evt.metaKey || evt.ctrlKey;
    // Rows still answering an older query (Enter typed before the search
    // caught up) would open the wrong thing, or nothing: plain Enter waits
    // for the rows of what is in the box and opens their first.
    if (!mod && gsSearchStale(root)) {
      root.setAttribute("data-search-enter", "");
      return;
    }
    gsSearchActivate(root, selected || items[0], mod);
    return;
  }
  evt.preventDefault();
  if (!items.length) {
    return;
  }
  var next = evt.key === "ArrowUp" ? at - 1 : at + 1;
  if (next < 0) {
    next = items.length - 1;
  } else if (next >= items.length) {
    next = 0;
  }
  gsSearchSelect(root, items[next], true);
});
// The pointer moves the highlight too, so only one row ever looks active.
document.addEventListener("mousemove", function (evt) {
  var item = evt.target.closest ? evt.target.closest("[data-search-item]") : null;
  if (item && item.getAttribute("aria-selected") !== "true") {
    gsSearchSelect(item.closest("[data-global-search]"), item, false);
  }
});
// Fresh results highlight their first row, which Enter opens.
document.addEventListener("htmx:afterSwap", function (evt) {
  var target = evt.detail.target;
  if (!target || !target.hasAttribute || !target.hasAttribute("data-global-search-results")) {
    return;
  }
  var root = target.closest("[data-global-search]");
  var reveal = (root.getAttribute("data-search-reveal") || "").split(":");
  root.removeAttribute("data-search-reveal");
  var revealed =
    reveal.length === 2
      ? root.querySelectorAll('[data-search-item="' + reveal[0] + '"]')[Number(reveal[1])]
      : null;
  var label = root.querySelector("[data-search-cmdenter-label]");
  if (label) {
    label.textContent = root.querySelector("[data-search-code-all]")
      ? "all code matches"
      : "new tab";
  }
  if (revealed) {
    gsSearchSelect(root, revealed, true);
  } else {
    gsSearchSelect(root, gsSearchItems(root)[0] || null, false);
    target.scrollTop = 0;
  }
  // An Enter that came before the rows opens the highlighted one as soon
  // as they answer what is in the box.
  root.setAttribute("data-search-shown", root.getAttribute("data-search-asked") || "");
  if (root.hasAttribute("data-search-enter") && !gsSearchStale(root)) {
    root.removeAttribute("data-search-enter");
    gsSearchActivate(root, root.querySelector('[data-search-item][aria-selected="true"]'), false);
  }
});
// Each quick search sent records what it asks, for gsSearchStale.
document.addEventListener("htmx:beforeSend", function (evt) {
  var elt = evt.detail.elt;
  if (elt && elt.hasAttribute && elt.hasAttribute("data-global-search-input")) {
    var root = elt.closest("[data-global-search]");
    root.setAttribute("data-search-asked", gsSearchAsking(root));
  }
});
// Typing a new query folds any expanded group back, and drops an Enter
// still waiting for rows: that Enter was for the query before.
document.addEventListener("input", function (evt) {
  var input = evt.target.closest ? evt.target.closest("[data-global-search-input]") : null;
  if (input) {
    var root = input.closest("[data-global-search]");
    root.querySelector("[data-global-search-expand]").value = "";
    root.removeAttribute("data-search-enter");
  }
});
// Opening a row (Enter or a click, quick list or code view) is a boosted
// navigation, and htmx pushes its URL and scrolls to the top only while
// the row is still in the page when the response lands: removing an
// element wipes its htmx state. A search still debouncing or in flight
// would swap the rows out first, leaving the new page under the old URL.
// So once a row opens, the panel's searches stand down: the in-flight
// ones are aborted and any that fire later are canceled.
document.addEventListener("htmx:beforeRequest", function (evt) {
  var elt = evt.detail.elt;
  var root = elt && elt.closest ? elt.closest("[data-global-search]") : null;
  if (!root) {
    return;
  }
  if (evt.detail.boosted) {
    root.setAttribute("data-search-leaving", "");
    root.querySelectorAll("[hx-get]").forEach(function (el) {
      el.dispatchEvent(new CustomEvent("htmx:abort", { bubbles: true, detail: {} }));
    });
    return;
  }
  if (root.hasAttribute("data-search-leaving")) {
    evt.preventDefault();
  }
});
// A navigation that failed hands the panel back. (One that landed swapped
// in a fresh bar.)
document.addEventListener("htmx:afterRequest", function (evt) {
  var elt = evt.detail.elt;
  var root = evt.detail.boosted && elt.closest ? elt.closest("[data-global-search]") : null;
  if (root) {
    root.removeAttribute("data-search-leaving");
  }
});
// --- Global search: code matches -------------------------------------------
// The search panel's "Code matches" view ([data-global-search-code],
// navbar_code.templ), opened from the quick list's "All N code matches"
// row or Cmd/Ctrl+Enter. data-code on the search root swaps the quick list
// for it. While it is open the input re-runs /-/nav/code instead of the
// quick search (the quick request is canceled in htmx:beforeRequest), the
// arrow keys move through the matches and load a preview of the selected
// one, Enter opens it at its line (Cmd/Ctrl+Enter in a new tab), and
// Escape or "All results" goes back to the quick list with the query kept.
function gsCodeIsOpen(root) {
  return !!root && root.hasAttribute("data-code");
}
function gsCodeView(root) {
  return root.querySelector("[data-global-search-code]");
}
function gsCodeRefresh(root) {
  var results = root.querySelector("[data-code-results]");
  if (results) {
    root.setAttribute("data-code-query", gsSearchInput(root).value);
    results.dispatchEvent(new CustomEvent("code-refresh"));
  }
}
function gsCodeEnter(root) {
  if (!gsCodeView(root) || gsCodeIsOpen(root)) {
    return;
  }
  root.setAttribute("data-code", "");
  var input = gsSearchInput(root);
  input.setAttribute("aria-controls", "global-search-code-results");
  input.removeAttribute("aria-activedescendant");
  input.focus();
  gsCodeRefresh(root);
}
// gsCodeExit returns to the quick list; refresh re-runs the quick search,
// since the query may have changed in the code view.
function gsCodeExit(root, refresh) {
  if (!gsCodeIsOpen(root)) {
    return;
  }
  root.removeAttribute("data-code");
  clearTimeout(gsCodePreviewTimer);
  var input = gsSearchInput(root);
  input.setAttribute("aria-controls", "global-search-results");
  input.focus();
  if (refresh) {
    gsSearchRefresh(root);
  }
}
function gsCodeItems(root) {
  return Array.prototype.slice.call(root.querySelectorAll("[data-code-item]"));
}
var gsCodePreviewTimer = 0;
// gsCodeSelect highlights a match and, after a short pause (so holding an
// arrow key does not fetch every preview on the way), loads its preview.
function gsCodeSelect(root, item, scroll) {
  var input = gsSearchInput(root);
  gsCodeItems(root).forEach(function (it, i) {
    it.id = "global-search-code-item-" + i;
    it.setAttribute("aria-selected", it === item ? "true" : "false");
  });
  clearTimeout(gsCodePreviewTimer);
  var preview = root.querySelector("[data-code-preview]");
  if (!item) {
    input.removeAttribute("aria-activedescendant");
    if (preview) {
      preview.innerHTML = "";
    }
    return;
  }
  input.setAttribute("aria-activedescendant", item.id);
  if (scroll) {
    item.scrollIntoView({ block: "nearest" });
  }
  if (!preview || preview.getClientRects().length === 0) {
    return;
  }
  gsCodePreviewTimer = setTimeout(function () {
    root.querySelector("[data-preview-path]").value = item.getAttribute("data-code-path");
    root.querySelector("[data-preview-line]").value = item.getAttribute("data-code-line");
    preview.dispatchEvent(new CustomEvent("preview-refresh"));
  }, 80);
}
function gsCodeKeydown(root, evt) {
  if (evt.key !== "ArrowDown" && evt.key !== "ArrowUp" && evt.key !== "Enter") {
    return;
  }
  evt.preventDefault();
  var items = gsCodeItems(root);
  var selected = root.querySelector('[data-code-item][aria-selected="true"]');
  if (evt.key === "Enter") {
    var pick = selected || items[0];
    if (!pick) {
      return;
    }
    if (evt.metaKey || evt.ctrlKey) {
      window.open(pick.href, "_blank", "noopener");
      return;
    }
    gsSearchClose(root, false);
    pick.click();
    return;
  }
  if (!items.length) {
    return;
  }
  var at = items.indexOf(selected);
  var next = evt.key === "ArrowUp" ? at - 1 : at + 1;
  next = next < 0 ? items.length - 1 : next >= items.length ? 0 : next;
  gsCodeSelect(root, items[next], true);
}
// While the code view is open, the input's own quick search stands down
// and the code search runs instead.
document.addEventListener("htmx:beforeRequest", function (evt) {
  var elt = evt.detail.elt;
  if (!elt || !elt.hasAttribute || !elt.hasAttribute("data-global-search-input")) {
    return;
  }
  var root = elt.closest("[data-global-search]");
  if (gsCodeIsOpen(root)) {
    evt.preventDefault();
    // A quick search typed just before the view opened fires late; the
    // view already searched that query.
    if (elt.value !== root.getAttribute("data-code-query")) {
      gsCodeRefresh(root);
    }
  }
});
// Fresh matches highlight their first row and preview it.
document.addEventListener("htmx:afterSwap", function (evt) {
  var target = evt.detail.target;
  if (!target || !target.hasAttribute || !target.hasAttribute("data-code-results")) {
    return;
  }
  var root = target.closest("[data-global-search]");
  target.scrollTop = 0;
  gsCodeSelect(root, gsCodeItems(root)[0] || null, false);
});
document.addEventListener("click", function (evt) {
  var root = evt.target.closest ? evt.target.closest("[data-global-search]") : null;
  if (!gsCodeIsOpen(root)) {
    return;
  }
  if (evt.target.closest("[data-code-back]")) {
    gsCodeExit(root, true);
    return;
  }
  var toggle = evt.target.closest("[data-code-toggle]");
  if (toggle) {
    var name = toggle.getAttribute("data-code-toggle");
    var on = toggle.getAttribute("aria-pressed") !== "true";
    toggle.setAttribute("aria-pressed", on ? "true" : "false");
    root.querySelector('[data-code-option="' + name + '"]').value = on ? "1" : "";
    gsCodeRefresh(root);
    gsSearchInput(root).focus();
    return;
  }
  // Opening a match (or the preview's Open) leaves the page: close first,
  // as the quick list does, so no history snapshot holds an open panel.
  if (
    (evt.target.closest("[data-code-item]") || evt.target.closest("[data-preview-open]")) &&
    !(evt.metaKey || evt.ctrlKey || evt.shiftKey)
  ) {
    gsSearchClose(root, false);
  }
});
// The pointer moves the highlight (and the preview) too.
document.addEventListener("mousemove", function (evt) {
  var item = evt.target.closest ? evt.target.closest("[data-code-item]") : null;
  if (item && item.getAttribute("aria-selected") !== "true") {
    gsCodeSelect(item.closest("[data-global-search]"), item, false);
  }
});
// The paths filter re-runs the search as the viewer types; the arrow keys
// and Enter work from it as from the query input.
var gsCodePathsTimer = 0;
document.addEventListener("input", function (evt) {
  var paths = evt.target.closest ? evt.target.closest("[data-code-paths]") : null;
  if (!paths) {
    return;
  }
  var root = paths.closest("[data-global-search]");
  clearTimeout(gsCodePathsTimer);
  gsCodePathsTimer = setTimeout(function () {
    gsCodeRefresh(root);
  }, 200);
});
document.addEventListener("keydown", function (evt) {
  var paths = evt.target.closest ? evt.target.closest("[data-code-paths]") : null;
  if (paths) {
    gsCodeKeydown(paths.closest("[data-global-search]"), evt);
  }
});
// The "Your queue" Go to row opens the bar's queue popover in place. Its
// href (the dashboard's Reviews view) stays the target for a modified
// click or Cmd/Ctrl+Enter, and for any page whose bar has no queue button.
// The search's own click handler above has already closed the panel.
document.addEventListener("click", function (evt) {
  var row = evt.target.closest ? evt.target.closest('[data-search-goto="queue"]') : null;
  if (!row || evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.altKey) {
    return;
  }
  var queue = document.querySelector('details[data-nav-menu="queue"]');
  var summary = queue ? queue.querySelector("summary") : null;
  if (!summary || summary.getClientRects().length === 0) {
    return;
  }
  evt.preventDefault();
  gsSearchClose(gsSearchRoot(), false);
  queue.open = true;
  summary.focus();
});
// A boosted navigation snapshots the page for Back; never snapshot an open
// panel.
document.addEventListener("htmx:beforeHistorySave", function () {
  gsSearchClose(gsSearchRoot(), false);
});
// Picking a row in a bar menu closes the menu. Links that navigate replace
// the bar anyway; this matters for rows that act in place, like "Send
// feedback", which opens the feedback panel over the current page.
document.addEventListener("click", function (evt) {
  var item = evt.target.closest
    ? evt.target.closest("details[data-console-menu] a[data-nav-item]")
    : null;
  if (item) {
    item.closest("details[data-console-menu]").removeAttribute("open");
  }
});
// The bar's Admin entry ([data-admin-nav], admin_nav.templ; site admins
// only) shows its status popover on hover or keyboard focus rather than as a
// <details> menu, so it is kept one-at-a-time with the bar's menus here:
// reaching it closes any open menu, a menu opening while it shows dismisses
// the popover, and so does Escape. A dismissed popover (data-dismissed)
// stays hidden until both the pointer and focus have left the entry.
function gsAdminNavActive(entry) {
  return entry.matches(":hover") || entry.contains(document.activeElement);
}
function gsAdminNavReach(evt) {
  var entry = evt.target.closest ? evt.target.closest("[data-admin-nav]") : null;
  if (!entry || (evt.relatedTarget && entry.contains(evt.relatedTarget))) {
    return;
  }
  document.querySelectorAll("details[data-console-menu][open]").forEach(function (menu) {
    menu.removeAttribute("open");
  });
}
document.addEventListener("mouseover", gsAdminNavReach);
document.addEventListener("focusin", gsAdminNavReach);
function gsAdminNavLeave(evt) {
  var entry = evt.target.closest ? evt.target.closest("[data-admin-nav]") : null;
  if (!entry || (evt.relatedTarget && entry.contains(evt.relatedTarget))) {
    return;
  }
  var stillHovered = evt.type === "focusout" && entry.matches(":hover");
  var stillFocused = evt.type === "mouseout" && entry.contains(document.activeElement);
  if (!stillHovered && !stillFocused) {
    entry.removeAttribute("data-dismissed");
  }
}
document.addEventListener("mouseout", gsAdminNavLeave);
document.addEventListener("focusout", gsAdminNavLeave);
function gsAdminNavDismiss() {
  document.querySelectorAll("[data-admin-nav]").forEach(function (entry) {
    if (gsAdminNavActive(entry)) {
      entry.setAttribute("data-dismissed", "");
    }
  });
}
document.addEventListener(
  "keydown",
  function (evt) {
    if (evt.key === "Escape") {
      gsAdminNavDismiss();
    }
  },
  true,
);
document.addEventListener(
  "toggle",
  function (evt) {
    var menu = evt.target;
    if (menu instanceof HTMLDetailsElement && menu.open && menu.hasAttribute("data-console-menu")) {
      gsAdminNavDismiss();
    }
  },
  true,
);
// --- What's new -------------------------------------------------------------
// The help menu's What's new row ([data-whats-new-open], whats_new.templ)
// swaps the menu for the changelog panel in place: the popover's other
// parts hide, it widens (data-view="whats-new"), and its slot loads
// /-/nav/whats-new, fresh on every open. The panel's back button and
// closing the menu put the menu back. The launch card's "See what's new"
// carries the same attribute: it opens the help menu on the panel, or,
// where the bar shows no help menu (narrow screens), follows its
// data-whats-new-href to the full changelog.
function gsWhatsNewPopover(menu) {
  return menu ? menu.querySelector("[data-nav-help-popover]") : null;
}
function gsWhatsNewShow(menu) {
  var popover = gsWhatsNewPopover(menu);
  var slot = popover && popover.querySelector("[data-whats-new-slot]");
  if (!slot) {
    return;
  }
  Array.prototype.forEach.call(popover.children, function (child) {
    if (child !== slot && !child.hidden) {
      child.hidden = true;
      child.setAttribute("data-whats-new-hid", "");
    }
  });
  popover.setAttribute("data-view", "whats-new");
  slot.hidden = false;
  slot.dispatchEvent(new CustomEvent("whats-new-open"));
}
function gsWhatsNewHide(menu, focusRow) {
  var popover = gsWhatsNewPopover(menu);
  if (!popover || popover.getAttribute("data-view") !== "whats-new") {
    return;
  }
  popover.removeAttribute("data-view");
  popover.querySelectorAll("[data-whats-new-hid]").forEach(function (el) {
    el.hidden = false;
    el.removeAttribute("data-whats-new-hid");
  });
  var slot = popover.querySelector("[data-whats-new-slot]");
  if (slot) {
    slot.hidden = true;
  }
  var row = popover.querySelector("[data-whats-new-open]");
  if (focusRow && row) {
    row.focus();
  }
}
// The panel's filter: All / Web / CLI. An entry for both shows under
// either; a group with nothing left hides, and so does the list when empty.
function gsWhatsNewFilter(btn) {
  var panel = btn.closest("[data-whats-new-panel]");
  if (!panel) {
    return;
  }
  var want = btn.getAttribute("data-whats-new-filter");
  panel.querySelectorAll("[data-whats-new-filter]").forEach(function (b) {
    b.setAttribute("aria-checked", b === btn ? "true" : "false");
  });
  var shown = 0;
  panel.querySelectorAll("[data-whats-new-group]").forEach(function (group) {
    var any = false;
    group.querySelectorAll("[data-whats-new-entry]").forEach(function (entry) {
      var surface = entry.getAttribute("data-surface");
      var hit = want === "all" || surface === want || surface === "both";
      entry.hidden = !hit;
      if (hit) {
        any = true;
        shown++;
      }
    });
    group.hidden = !any;
  });
  var empty = panel.querySelector("[data-whats-new-empty]");
  if (empty) {
    empty.hidden = shown !== 0;
  }
}
document.addEventListener("click", function (evt) {
  if (!evt.target.closest) {
    return;
  }
  var open = evt.target.closest("[data-whats-new-open]");
  if (open) {
    var menu = document.querySelector('details[data-nav-menu="help"]');
    var summary = menu && menu.querySelector("summary");
    if (!summary || summary.getClientRects().length === 0) {
      var href = open.getAttribute("data-whats-new-href");
      if (href) {
        window.location.href = href;
      }
      return;
    }
    menu.open = true;
    gsWhatsNewShow(menu);
    return;
  }
  var back = evt.target.closest("[data-whats-new-back]");
  if (back) {
    gsWhatsNewHide(back.closest("details"), true);
    return;
  }
  var filter = evt.target.closest("[data-whats-new-filter]");
  if (filter) {
    gsWhatsNewFilter(filter);
  }
});
// Closing the help menu leaves it on the menu for next time.
document.addEventListener(
  "toggle",
  function (evt) {
    var menu = evt.target;
    if (
      menu instanceof HTMLDetailsElement &&
      !menu.open &&
      menu.getAttribute("data-nav-menu") === "help"
    ) {
      gsWhatsNewHide(menu, false);
    }
  },
  true,
);
// The row that opened the panel is hidden now, so focus moves to the
// panel's back button once it has loaded.
document.addEventListener("htmx:afterSwap", function (evt) {
  var slot = evt.detail.target;
  if (slot && slot.hasAttribute && slot.hasAttribute("data-whats-new-slot") && !slot.hidden) {
    var back = slot.querySelector("[data-whats-new-back]");
    if (back) {
      back.focus();
    }
  }
});
// Switcher menus (namespace, repo): a filter box narrows the rows as the
// viewer types, the arrow keys walk the visible rows, and Enter in the box
// follows the first match. Rows are [data-nav-item] links carrying their
// name in data-nav-name; [data-nav-empty] shows when nothing matches.
function gsNavFilter(input) {
  var body = input.closest("[data-nav-body]");
  if (!body) {
    return;
  }
  var needle = input.value.trim().toLowerCase();
  var shown = 0;
  body.querySelectorAll("[data-nav-item][data-nav-name]").forEach(function (item) {
    var name = (item.getAttribute("data-nav-name") || "").toLowerCase();
    var hit = needle === "" || name.indexOf(needle) !== -1;
    item.hidden = !hit;
    if (hit) {
      shown++;
    }
  });
  body.querySelectorAll("[data-nav-empty]").forEach(function (empty) {
    empty.hidden = shown !== 0;
  });
}
document.addEventListener("input", function (evt) {
  var input = evt.target.closest ? evt.target.closest("[data-nav-filter]") : null;
  if (input) {
    gsNavFilter(input);
  }
});
function gsNavVisibleItems(body) {
  return Array.prototype.filter.call(body.querySelectorAll("[data-nav-item]"), function (item) {
    return !item.hidden && item.getClientRects().length > 0;
  });
}
document.addEventListener("keydown", function (evt) {
  if (evt.key !== "ArrowDown" && evt.key !== "ArrowUp" && evt.key !== "Enter") {
    return;
  }
  var body = evt.target.closest ? evt.target.closest("[data-nav-body]") : null;
  if (!body) {
    return;
  }
  var items = gsNavVisibleItems(body);
  var filter = body.querySelector("[data-nav-filter]");
  if (evt.key === "Enter") {
    if (evt.target === filter && items.length) {
      evt.preventDefault();
      items[0].click();
    }
    return;
  }
  evt.preventDefault();
  var stops = filter ? [filter].concat(items) : items;
  if (!stops.length) {
    return;
  }
  var at = stops.indexOf(document.activeElement);
  var next = evt.key === "ArrowDown" ? at + 1 : at - 1;
  if (next < 0) {
    next = stops.length - 1;
  } else if (next >= stops.length) {
    next = 0;
  }
  stops[next].focus();
});
// Opening a switcher puts the caret in its filter (with a fine pointer only:
// on touch screens that would pop the keyboard over the list). The body may
// still be loading on first open; htmx:afterSwap below covers that case.
function gsNavFocusFilter(menu) {
  if (!menu.open || !window.matchMedia("(pointer: fine)").matches) {
    return;
  }
  var filter = menu.querySelector("[data-nav-filter]");
  if (filter) {
    filter.focus();
  }
}
document.addEventListener(
  "toggle",
  function (evt) {
    var menu = evt.target;
    if (!(menu instanceof HTMLDetailsElement) || !menu.hasAttribute("data-nav-menu")) {
      return;
    }
    gsNavFocusFilter(menu);
    // Menus whose contents go stale (the queue) reload on every open.
    if (menu.open) {
      menu.querySelectorAll("[data-nav-refresh]").forEach(function (body) {
        body.dispatchEvent(new CustomEvent("nav-open"));
      });
    }
  },
  true,
);
document.addEventListener("htmx:afterSwap", function (evt) {
  var body = evt.detail.target;
  if (!body || !body.hasAttribute || !body.hasAttribute("data-nav-body")) {
    return;
  }
  var menu = body.closest("details[data-nav-menu]");
  if (menu) {
    gsNavFocusFilter(menu);
  }
});
// Shortcut hints read Ctrl off Apple platforms: the trigger's Cmd K becomes
// Ctrl K, and a hint with data-nav-shortcut-alt (the search footer's
// new-tab key) takes that text. Re-run after every boosted swap, which
// renders a fresh bar.
function gsNavShortcutHint() {
  var platform =
    (navigator.userAgentData && navigator.userAgentData.platform) || navigator.platform || "";
  if (/mac|iphone|ipad/i.test(platform)) {
    return;
  }
  document.querySelectorAll("[data-nav-shortcut-hint]").forEach(function (hint) {
    hint.textContent = hint.getAttribute("data-nav-shortcut-alt") || "Ctrl K";
  });
}
gsNavShortcutHint();
document.addEventListener("htmx:afterSettle", gsNavShortcutHint);
// A [data-list-filter] box narrows the list its value names (a selector) to
// the [data-filter-item] rows whose data-filter-text contains the query; the
// list's [data-filter-empty] line shows when nothing matches. Enter in the
// box never submits the form around it.
document.addEventListener("input", function (evt) {
  var box = evt.target;
  if (!(box instanceof HTMLInputElement) || !box.hasAttribute("data-list-filter")) {
    return;
  }
  var list = document.querySelector(box.getAttribute("data-list-filter"));
  if (!list) {
    return;
  }
  var query = box.value.trim().toLowerCase();
  var shown = 0;
  list.querySelectorAll("[data-filter-item]").forEach(function (row) {
    var hit = (row.getAttribute("data-filter-text") || "").toLowerCase().indexOf(query) !== -1;
    row.hidden = !hit;
    if (hit) {
      shown++;
    }
  });
  var empty = list.querySelector("[data-filter-empty]");
  if (empty) {
    empty.hidden = shown > 0;
  }
});
document.addEventListener("keydown", function (evt) {
  if (
    evt.key === "Enter" &&
    evt.target instanceof HTMLInputElement &&
    evt.target.hasAttribute("data-list-filter")
  ) {
    evt.preventDefault();
  }
});
// gsIsTyping says el is a field a key goes into, where single-key shortcuts
// must not fire.
function gsIsTyping(el) {
  if (!el || !(el instanceof Element)) {
    return false;
  }
  if (el.isContentEditable) {
    return true;
  }
  var tag = el.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}
// "/" focuses and selects the page's filter box ([data-slash-focus]: the
// dashboard and org home table filters, the admin list search, History's
// filter), unless the viewer is already typing in a field. The box shows
// the key as a hint.
document.addEventListener("keydown", function (evt) {
  if (evt.key !== "/" || evt.defaultPrevented) {
    return;
  }
  if (evt.metaKey || evt.ctrlKey || evt.altKey) {
    return;
  }
  if (gsIsTyping(evt.target) || gsIsTyping(document.activeElement)) {
    return;
  }
  var box = document.querySelector("[data-slash-focus]");
  if (!box) {
    return;
  }
  evt.preventDefault();
  box.focus();
  if (typeof box.select === "function") {
    box.select();
  }
});
document.addEventListener("click", function (evt) {
  var copy = evt.target.closest(
    "[data-copy-text], [data-copy-from], [data-copy-url], [data-copy-href]",
  );
  if (copy) {
    evt.preventDefault();
    gsCopyToClipboard(copy);
    return;
  }
  var api = evt.target.closest("[data-api-post]");
  if (api) {
    evt.preventDefault();
    gsApiPost(api);
    return;
  }
  var toggleForm = evt.target.closest("[data-toggle-section-form]");
  if (toggleForm) {
    evt.preventDefault();
    var form = toggleForm.closest("section").querySelector("form");
    if (form) {
      form.hidden = !form.hidden;
      if (!form.hidden) {
        var area = form.querySelector("textarea");
        if (area) {
          area.focus();
        }
      }
    }
    return;
  }
  var selectAll = evt.target.closest("input[data-select-contents]");
  if (selectAll) {
    selectAll.select();
  }
});
document.addEventListener("change", function (evt) {
  var autoSubmit = evt.target.closest("select[data-submit-on-change]");
  if (autoSubmit && autoSubmit.form) {
    if (autoSubmit.form.requestSubmit) {
      autoSubmit.form.requestSubmit();
    } else {
      autoSubmit.form.submit();
    }
    return;
  }
  var kind = evt.target.closest("#gs-feedback-form input[name='kind']");
  if (kind) {
    gsFeedbackSetKind(kind.closest("#gs-feedback-form"), kind.value);
    return;
  }
  var input = evt.target.closest("[data-feedback-file]");
  if (!input) {
    return;
  }
  var panel = input.closest("#gs-feedback-panel");
  var file = input.files && input.files[0];
  // The pick is only a candidate until it is attached from the editor.
  gsFeedbackSyncFile(panel);
  if (!file) {
    return;
  }
  gsFeedbackSetStatus(panel, "");
  // A data: URL, not URL.createObjectURL: the CSP's img-src allows data:
  // but not blob:, so a blob-backed image would be blocked.
  var reader = new FileReader();
  reader.onload = function () {
    gsShotPropose(panel, String(reader.result), file.name, file.size, file, null);
  };
  reader.onerror = function () {
    gsFeedbackSetStatus(panel, "Could not read that image.");
  };
  reader.readAsDataURL(file);
});
// gsFeedbackSetKind swaps the dialog's kind-specific copy without moving
// anything: [data-feedback-for] text swaps in place, [data-feedback-slot]
// blocks trade visibility inside the grid cell they share (so the cell keeps
// its size), and fields carrying data-placeholder-<kind> take that kind's
// placeholder.
function gsFeedbackSetKind(form, kind) {
  if (!form) {
    return;
  }
  form.setAttribute("data-feedback-kind", kind);
  form.querySelectorAll("[data-feedback-for]").forEach(function (el) {
    el.hidden = el.getAttribute("data-feedback-for") !== kind;
  });
  form.querySelectorAll("[data-feedback-slot]").forEach(function (el) {
    el.classList.toggle("invisible", el.getAttribute("data-feedback-slot") !== kind);
  });
  form.querySelectorAll("[data-placeholder-" + kind + "]").forEach(function (el) {
    el.placeholder = el.getAttribute("data-placeholder-" + kind);
  });
}
// Feedback board replies are clamped to two lines; "more" appears only for
// a reply that actually overflows, and toggles the clamp. Every reply is
// measured before any "more" changes, so the check lays the page out once.
function gsFeedbackClampCheck(root) {
  var checks = [];
  (root || document).querySelectorAll("[data-feedback-clamp]").forEach(function (text) {
    var more = text.parentElement.querySelector("[data-feedback-more]");
    if (more && more.getAttribute("aria-expanded") !== "true") {
      checks.push([text, more]);
    }
  });
  var fits = checks.map(function (c) {
    return c[0].scrollHeight <= c[0].clientHeight + 1;
  });
  checks.forEach(function (c, i) {
    c[1].hidden = fits[i];
  });
}
document.addEventListener("click", function (evt) {
  var more = evt.target.closest("[data-feedback-more]");
  if (!more) {
    return;
  }
  var text = more.parentElement.querySelector("[data-feedback-clamp]");
  var open = more.getAttribute("aria-expanded") !== "true";
  if (text) {
    text.classList.toggle("line-clamp-2", !open);
  }
  more.setAttribute("aria-expanded", open ? "true" : "false");
  more.textContent = open ? "less" : "more";
});
document.addEventListener("DOMContentLoaded", function () {
  gsFeedbackClampCheck();
});
// After a swap (a vote re-renders the list; a boosted visit swaps the body),
// in the swapped content only: htmx fires afterSettle on it.
document.addEventListener("htmx:afterSettle", function (evt) {
  var root = evt.target;
  if (root instanceof Element && root.isConnected) {
    gsFeedbackClampCheck(root);
  }
});
var gsFeedbackClampTimer = 0;
window.addEventListener("resize", function () {
  clearTimeout(gsFeedbackClampTimer);
  gsFeedbackClampTimer = setTimeout(gsFeedbackClampCheck, 150);
});
// Pasting an image anywhere in the open dialog offers it for attaching, like
// Attach image. Pasted text is left alone.
document.addEventListener("paste", function (evt) {
  var panel = document.querySelector("#gs-feedback-panel");
  if (!panel || !panel.querySelector("[data-feedback-shot]") || !evt.clipboardData) {
    return;
  }
  var items = Array.from(evt.clipboardData.items || []);
  var item = items.find(function (it) {
    return it.kind === "file" && /^image\//.test(it.type);
  });
  var blob = item ? item.getAsFile() : null;
  if (!blob) {
    return;
  }
  evt.preventDefault();
  var reader = new FileReader();
  reader.onload = function () {
    // Pasted screenshots are full-resolution PNGs, often past the 2 MB
    // limit: re-encode to a capped JPEG, the same budget as Capture.
    gsShotDownscale(String(reader.result), function (dataURL) {
      gsFeedbackSetStatus(panel, "");
      gsShotPropose(panel, dataURL, "pasted.jpg", gsDataURLSize(dataURL), null, null);
    });
  };
  reader.onerror = function () {
    gsFeedbackSetStatus(panel, "Could not read the pasted image.");
  };
  reader.readAsDataURL(blob);
});
// The feedback dialog's "used / max" counters follow their fields.
document.addEventListener("input", function (evt) {
  var field = evt.target.closest ? evt.target.closest("[data-feedback-counted]") : null;
  if (!field) {
    return;
  }
  var panel = field.closest("#gs-feedback-panel");
  var counter = panel
    ? panel.querySelector(
        '[data-feedback-count="' + field.getAttribute("data-feedback-counted") + '"]',
      )
    : null;
  if (counter) {
    counter.textContent = Array.from(field.value).length + " / " + field.maxLength;
  }
});
document.addEventListener("keydown", function (evt) {
  if (evt.key === "Escape") {
    if (gsShotEditor) {
      gsShotCloseEditor();
      return;
    }
    if (gsFeedbackShell() && gsFeedbackShell().innerHTML !== "") {
      gsFeedbackClose();
    }
    return;
  }
  // Attach image is a <label> for the panel's file input; labels do not
  // activate from the keyboard, so Enter and Space open the picker here.
  if (
    (evt.key === "Enter" || evt.key === " ") &&
    evt.target instanceof Element &&
    evt.target.matches("[data-feedback-attach]")
  ) {
    evt.preventDefault();
    var file = document.getElementById(evt.target.getAttribute("for"));
    if (file) {
      file.disabled = false;
      file.click();
    }
  }
});
document.addEventListener("htmx:afterSwap", function (evt) {
  if (evt.detail.target && evt.detail.target.id === "gs-feedback-shell") {
    var title = document.querySelector("#gs-feedback-panel input[name='title']");
    if (title) {
      title.focus();
    }
  }
});

// --- Screenshot highlight and redact -----------------------------------------
// Every new image (Attach image, Capture screenshot, paste, Replace) opens a
// full-screen editor first, and only becomes the attachment when the user
// presses Attach there; Cancel discards it and leaves any earlier attachment
// as it was. The editor has two rectangle tools: "highlight" dims everything
// outside the drawn rectangles and outlines them in yellow; "redact" fills
// the rectangle with pure black. An attachment shows as a preview in the
// dialog, and "Highlight and redact" (or a click on the preview) reopens the
// editor on it, where Save updates it and Cancel leaves it unchanged. The
// rectangles are kept and flattened over the ORIGINAL image into a JPEG data
// URL in the hidden screenshot_data input, so reopening edits the same set
// rather than drawing over an earlier flattening. With no rectangles, an
// attached file posts as itself (screenshot_file) and a capture or paste
// posts its own data URL; with rectangles, the file input is disabled so the
// request never carries the image twice.
var gsShots = new WeakMap();
var gsShotEditor = null;

function gsShotState(panel) {
  return panel ? gsShots.get(panel) : null;
}

// gsShotDownscale re-encodes an image data URL as a JPEG no wider than 1600px.
function gsShotDownscale(url, done) {
  var img = new Image();
  img.onload = function () {
    var scale = Math.min(1, 1600 / Math.max(img.naturalWidth, 1));
    var canvas = document.createElement("canvas");
    canvas.width = Math.max(1, Math.round(img.naturalWidth * scale));
    canvas.height = Math.max(1, Math.round(img.naturalHeight * scale));
    var ctx = canvas.getContext("2d");
    ctx.fillStyle = "#ffffff";
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
    done(canvas.toDataURL("image/jpeg", 0.85));
  };
  img.onerror = function () {
    done(url);
  };
  img.src = url;
}

// gsShotPropose loads a new image and opens the editor on it. file is the
// File behind it when it came from the file input (it then posts as-is
// until annotated), or null for a capture or paste. opener gets focus back
// when the editor closes.
function gsShotPropose(panel, url, label, size, file, opener) {
  if (!panel || gsShotEditor) {
    return;
  }
  var candidate = {
    img: new Image(),
    url: url,
    label: label || "screenshot",
    size: size || 0,
    file: file,
    rects: [],
  };
  candidate.img.onload = function () {
    gsShotOpenEditor(panel, opener, candidate);
  };
  candidate.img.onerror = function () {
    gsFeedbackSetStatus(panel, "Could not open that image.");
  };
  candidate.img.src = url;
}

// gsShotClear drops the attachment and returns the panel to its empty state.
function gsShotClear(panel) {
  gsShots.delete(panel);
  var hidden = panel.querySelector("[data-feedback-screenshot-data]");
  if (hidden) {
    hidden.value = "";
  }
  var preview = panel.querySelector("[data-feedback-shot-preview]");
  if (preview) {
    preview.removeAttribute("src");
  }
  gsShotShow(panel, false);
}

function gsShotShow(panel, attached) {
  var empty = panel.querySelector("[data-feedback-shot-empty]");
  var view = panel.querySelector("[data-feedback-shot-attached]");
  if (empty) {
    empty.hidden = attached;
  }
  if (view) {
    view.hidden = !attached;
  }
  if (!attached) {
    gsShotMeta(panel, "", 0);
    gsShotNote(panel, []);
  }
}

function gsShotMeta(panel, label, size) {
  var meta = panel.querySelector("[data-feedback-attach-meta]");
  if (meta) {
    meta.textContent = label ? label + (size ? " · " + gsFeedbackFormatSize(size) : "") : "";
  }
}

// gsShotNote summarizes the applied annotations: "1 highlight, 2 redactions."
function gsShotNote(panel, rects) {
  var note = panel.querySelector("[data-feedback-shot-note]");
  if (!note) {
    return;
  }
  var counts = { highlight: 0, redact: 0 };
  rects.forEach(function (r) {
    counts[r.mode]++;
  });
  var parts = [];
  if (counts.highlight) {
    parts.push(counts.highlight + (counts.highlight === 1 ? " highlight" : " highlights"));
  }
  if (counts.redact) {
    parts.push(counts.redact + (counts.redact === 1 ? " redaction" : " redactions"));
  }
  note.textContent = parts.length ? parts.join(", ") + "." : "";
}

// gsShotCommit writes the attachment, with its applied rectangles, into the
// form and refreshes the preview.
function gsShotCommit(panel, state) {
  var hidden = panel.querySelector("[data-feedback-screenshot-data]");
  var preview = panel.querySelector("[data-feedback-shot-preview]");
  var out = state.url;
  var size = state.size;
  if (state.rects.length) {
    var canvas = document.createElement("canvas");
    canvas.width = state.img.naturalWidth || state.img.width;
    canvas.height = state.img.naturalHeight || state.img.height;
    gsShotPaint(canvas, state.img, state.rects);
    out = canvas.toDataURL("image/jpeg", 0.85);
    size = gsDataURLSize(out);
  }
  if (hidden) {
    hidden.value = state.rects.length || !state.file ? out : "";
  }
  gsFeedbackSyncFile(panel);
  if (preview) {
    preview.src = out;
  }
  gsShotMeta(panel, state.label, size);
  gsShotNote(panel, state.rects);
}

// gsShotPaint draws img and its rectangles onto canvas (sized to the image).
function gsShotPaint(canvas, img, rects) {
  var ctx = canvas.getContext("2d");
  ctx.fillStyle = "#ffffff";
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  ctx.drawImage(img, 0, 0);
  var highlights = rects.filter(function (r) {
    return r.mode === "highlight";
  });
  if (highlights.length) {
    ctx.save();
    ctx.fillStyle = "rgba(8, 10, 14, 0.55)";
    ctx.beginPath();
    ctx.rect(0, 0, canvas.width, canvas.height);
    highlights.forEach(function (r) {
      ctx.rect(r.x, r.y, r.w, r.h);
    });
    ctx.fill("evenodd");
    ctx.restore();
    ctx.lineWidth = Math.max(2, Math.round(canvas.width / 480));
    ctx.strokeStyle = "#facc15";
    highlights.forEach(function (r) {
      ctx.strokeRect(r.x, r.y, r.w, r.h);
    });
  }
  ctx.fillStyle = "#000000";
  rects.forEach(function (r) {
    if (r.mode === "redact") {
      ctx.fillRect(r.x, r.y, r.w, r.h);
    }
  });
}

function gsShotButton(label, className) {
  var btn = document.createElement("button");
  btn.type = "button";
  btn.className = "gs-shot-btn" + (className ? " " + className : "");
  btn.textContent = label;
  return btn;
}

function gsShotCloseEditor() {
  if (!gsShotEditor) {
    return;
  }
  var back = gsShotEditor.returnFocus;
  var panel = gsShotEditor.panel;
  gsShotEditor.root.remove();
  gsShotEditor = null;
  // The opener may have been hidden meanwhile (Attach image leaves the empty
  // state): fall back to whichever of the panel's controls is showing.
  if (!back || !back.isConnected || !back.offsetParent) {
    back = panel
      ? panel.querySelector(
          "[data-feedback-shot-attached]:not([hidden]) [data-feedback-annotate]",
        ) || panel.querySelector("[data-feedback-attach]")
      : null;
  }
  if (back && back.offsetParent) {
    back.focus();
  }
}

// gsShotOpenEditor opens the full-screen editor. With a candidate it is a
// new image: Attach makes it the attachment (marks or not) and Cancel drops
// it. Without one it edits the current attachment, starting from the
// rectangles saved so far: Save keeps the session, Cancel discards it.
// Escape is Cancel either way.
function gsShotOpenEditor(panel, opener, candidate) {
  var state = candidate || gsShotState(panel);
  if (gsShotEditor || !state) {
    return;
  }

  var root = document.createElement("div");
  root.className = "gs-shot-backdrop";
  root.setAttribute("role", "dialog");
  root.setAttribute("aria-modal", "true");
  root.setAttribute("aria-label", "Highlight and redact screenshot");

  var toolbar = document.createElement("div");
  toolbar.className = "gs-shot-toolbar";
  var title = document.createElement("span");
  title.className = "gs-shot-title";
  title.textContent = "Highlight and redact";
  var highlightBtn = gsShotButton("Highlight", "gs-shot-tool");
  var redactBtn = gsShotButton("Redact", "gs-shot-tool");
  var hint = document.createElement("span");
  hint.className = "gs-shot-hint";
  hint.textContent = candidate
    ? "Hide anything private before attaching: drag to highlight or redact."
    : "Drag to highlight or redact. Highlight dims the rest; redact blacks it out.";
  var spacer = document.createElement("span");
  spacer.className = "gs-shot-spacer";
  var undoBtn = gsShotButton("Undo");
  var cancelBtn = gsShotButton("Cancel");
  var applyBtn = gsShotButton(candidate ? "Attach" : "Save", "gs-shot-apply");
  toolbar.append(title, highlightBtn, redactBtn, hint, spacer, undoBtn, cancelBtn, applyBtn);

  var stage = document.createElement("div");
  stage.className = "gs-shot-stage";
  var canvas = document.createElement("canvas");
  canvas.className = "gs-shot-canvas";
  canvas.width = state.img.naturalWidth || state.img.width;
  canvas.height = state.img.naturalHeight || state.img.height;
  stage.appendChild(canvas);
  root.append(toolbar, stage);
  document.body.appendChild(root);

  var rects = state.rects.slice();
  var mode = "highlight";
  var drag = null;

  function dragRect() {
    if (!drag) {
      return null;
    }
    return {
      mode: mode,
      x: Math.min(drag.x0, drag.x1),
      y: Math.min(drag.y0, drag.y1),
      w: Math.abs(drag.x1 - drag.x0),
      h: Math.abs(drag.y1 - drag.y0),
    };
  }

  function redraw() {
    var live = rects.slice();
    var pending = dragRect();
    if (pending && pending.w >= 3 && pending.h >= 3) {
      live.push(pending);
    }
    gsShotPaint(canvas, state.img, live);
    undoBtn.disabled = !rects.length;
  }

  function canvasPoint(evt) {
    var rect = canvas.getBoundingClientRect();
    return {
      x: Math.min(
        canvas.width,
        Math.max(0, ((evt.clientX - rect.left) * canvas.width) / rect.width),
      ),
      y: Math.min(
        canvas.height,
        Math.max(0, ((evt.clientY - rect.top) * canvas.height) / rect.height),
      ),
    };
  }

  function setMode(next) {
    mode = next;
    highlightBtn.setAttribute("aria-pressed", mode === "highlight" ? "true" : "false");
    redactBtn.setAttribute("aria-pressed", mode === "redact" ? "true" : "false");
  }

  highlightBtn.addEventListener("click", function () {
    setMode("highlight");
  });
  redactBtn.addEventListener("click", function () {
    setMode("redact");
  });
  undoBtn.addEventListener("click", function () {
    rects.pop();
    redraw();
  });
  cancelBtn.addEventListener("click", gsShotCloseEditor);
  applyBtn.addEventListener("click", function () {
    state.rects = rects;
    if (candidate) {
      gsShots.set(panel, state);
      gsShotShow(panel, true);
    }
    gsShotCommit(panel, state);
    gsFeedbackSetStatus(panel, "");
    gsShotCloseEditor();
  });

  canvas.addEventListener("pointerdown", function (evt) {
    evt.preventDefault();
    try {
      canvas.setPointerCapture(evt.pointerId);
    } catch (err) {
      // Non-active pointer ids (synthetic events) cannot be captured;
      // drawing still works, the drag just loses capture outside the canvas.
    }
    var p = canvasPoint(evt);
    drag = { x0: p.x, y0: p.y, x1: p.x, y1: p.y };
  });
  canvas.addEventListener("pointermove", function (evt) {
    if (!drag) {
      return;
    }
    var p = canvasPoint(evt);
    drag.x1 = p.x;
    drag.y1 = p.y;
    redraw();
  });
  canvas.addEventListener("pointerup", function () {
    if (!drag) {
      return;
    }
    var rect = dragRect();
    drag = null;
    if (rect && rect.w >= 6 && rect.h >= 6) {
      rects.push(rect);
    }
    redraw();
  });

  setMode("highlight");
  redraw();
  gsShotEditor = {
    root: root,
    panel: panel,
    returnFocus: opener || panel.querySelector("[data-feedback-attach]"),
  };
  applyBtn.focus();
}

// --- Global htmx failure feedback -----------------------------------------
// htmx swallows non-2xx responses by default; without this, a failed
// hx-post (feedback form, review actions rendered server-side) is silent.
function gsShowToast(message) {
  var existing = document.querySelector(".gs-toast");
  if (existing) {
    existing.remove();
  }
  var el = document.createElement("div");
  el.className = "gs-toast";
  el.setAttribute("role", "alert");
  var text = document.createElement("span");
  text.textContent = message;
  var close = document.createElement("button");
  close.className = "gs-toast-close";
  close.setAttribute("aria-label", "Dismiss");
  close.textContent = "×";
  close.addEventListener("click", function () {
    el.remove();
  });
  el.appendChild(text);
  el.appendChild(close);
  document.body.appendChild(el);
  setTimeout(function () {
    el.remove();
  }, 8000);
}

// gsShowLinkToast is gsShowToast with a link after the message, opened in
// a new tab; no link when href is empty.
function gsShowLinkToast(message, href, label) {
  gsShowToast(message);
  var el = document.querySelector(".gs-toast");
  if (!el || !href) {
    return;
  }
  var link = document.createElement("a");
  link.href = href;
  link.target = "_blank";
  link.rel = "noopener";
  link.textContent = label;
  link.style.marginLeft = "12px";
  link.style.fontWeight = "600";
  link.style.color = "inherit";
  link.style.textDecoration = "underline";
  link.style.whiteSpace = "nowrap";
  el.insertBefore(link, el.querySelector(".gs-toast-close"));
}

// gsShowUpgradeToast renders a toast for a plan-gated (402 plan_required)
// action, with an inline link so a blocked user can act: the pricing page,
// or for a fair-use ceiling (contact set) an email to us, since buying Pro
// is not what raises it.
function gsShowUpgradeToast(message, url, contact) {
  var existing = document.querySelector(".gs-toast");
  if (existing) {
    existing.remove();
  }
  var el = document.createElement("div");
  el.className = "gs-toast";
  el.setAttribute("role", "alert");
  var text = document.createElement("span");
  text.textContent = message || "This is a Pro feature.";
  el.appendChild(text);
  var link = document.createElement("a");
  if (contact) {
    link.href = "mailto:" + contact;
    link.textContent = "Email us";
  } else {
    link.href = url || "/marketing#pricing";
    link.textContent = "Upgrade to Pro";
  }
  link.style.marginLeft = "12px";
  link.style.fontWeight = "600";
  link.style.color = "inherit";
  link.style.textDecoration = "underline";
  link.style.whiteSpace = "nowrap";
  el.appendChild(link);
  var close = document.createElement("button");
  close.className = "gs-toast-close";
  close.setAttribute("aria-label", "Dismiss");
  close.textContent = "×";
  close.addEventListener("click", function () {
    el.remove();
  });
  el.appendChild(close);
  document.body.appendChild(el);
  // Longer than the generic toast so there's time to click through.
  setTimeout(function () {
    el.remove();
  }, 12000);
}

// gsPlanRequiredFromXHR returns {message, url, contact} when an XHR carries
// a 402 plan_required error envelope, else null.
function gsPlanRequiredFromXHR(status, xhr) {
  if (status !== 402 || !xhr) {
    return null;
  }
  try {
    var env = JSON.parse(xhr.responseText);
    if (env && env.error && env.error.code === "plan_required") {
      var details = env.error.details || {};
      return {
        message: env.error.message || "This is a Pro feature.",
        url: details.upgrade_url || "/marketing#pricing",
        contact: typeof details.contact_email === "string" ? details.contact_email : "",
      };
    }
  } catch (e) {
    /* body was not the JSON error envelope */
  }
  return null;
}

document.addEventListener("htmx:responseError", function (evt) {
  var detail = evt.detail || {};
  var status = detail.xhr ? detail.xhr.status : 0;
  // Plan-gated actions get an upgrade prompt instead of the generic failure.
  var plan = gsPlanRequiredFromXHR(status, detail.xhr);
  if (plan) {
    gsShowUpgradeToast(plan.message, plan.url, plan.contact);
    return;
  }
  var verb =
    detail.requestConfig && detail.requestConfig.verb
      ? String(detail.requestConfig.verb).toLowerCase()
      : "get";
  // A server error names its request (X-Request-Id), the reference a user
  // can send us to find it in the logs.
  var ref = status >= 500 && detail.xhr ? detail.xhr.getResponseHeader("X-Request-Id") : "";
  var refText = ref ? " Ref " + ref + "." : "";
  // hx-boost turns ordinary link clicks (navigation / reads) into GET
  // requests, so a failure there saved nothing — don't claim a lost change.
  // Only mutating verbs get the "not saved" copy.
  if (verb === "get") {
    gsShowToast(
      (status === 404 ? "Page not found (404)." : "Couldn't load that page (" + status + ").") +
        refText,
    );
    return;
  }
  gsShowToast("Request failed (" + status + "). Your change was not saved." + refText);
});

document.addEventListener("htmx:sendError", function () {
  gsShowToast("Network error: could not reach the server.");
});

// SolidJS widgets dispatch gs:plan-required when an API mutation returns a 402
// plan_required envelope, so the upgrade prompt is consistent across htmx forms
// and widget-driven actions.
window.addEventListener("gs:plan-required", function (evt) {
  var d = (evt && evt.detail) || {};
  gsShowUpgradeToast(d.message, d.url, d.contact);
});

// The repo home's "Sync GitHub" button (repoGitHubSyncButton) holds its
// syncing state from the request until the page it redirects to replaces it.
// htmx's own htmx-request class clears the moment the response lands, which
// would flash the idle button while the redirected page loads, so the form
// carries data-syncing instead and only a failed request clears it.
function gsGitHubSyncForm(evt) {
  var elt = evt.detail && evt.detail.elt;
  return elt && elt.matches && elt.matches("form[data-github-sync]") ? elt : null;
}

function gsSetGitHubSyncing(form, syncing) {
  form.setAttribute("data-syncing", syncing ? "true" : "false");
  var btn = form.querySelector("button");
  if (btn) btn.disabled = syncing;
}

document.addEventListener("htmx:beforeRequest", function (evt) {
  var form = gsGitHubSyncForm(evt);
  if (form) gsSetGitHubSyncing(form, true);
});

document.addEventListener("htmx:afterRequest", function (evt) {
  var form = gsGitHubSyncForm(evt);
  var xhr = evt.detail && evt.detail.xhr;
  if (form && !(evt.detail.successful && xhr && xhr.getResponseHeader("HX-Redirect"))) {
    gsSetGitHubSyncing(form, false);
  }
});

// Back navigation can restore the page from the bfcache mid-sync.
window.addEventListener("pageshow", function () {
  document.querySelectorAll("form[data-github-sync]").forEach(function (form) {
    gsSetGitHubSyncing(form, false);
  });
});

// The repo home's manual-sync notice (repoGitHubSyncNotice) comes from the
// ?github_sync= redirect parameter. Drop the parameter from the address bar so
// a reload or a copied link doesn't show it again, fade a success notice out
// after a few seconds, and remove either notice on its close button.
function gsDismissGitHubSyncNotice(notice) {
  notice.style.transition = "opacity 200ms";
  notice.style.opacity = "0";
  setTimeout(function () {
    notice.remove();
  }, 200);
}

document.addEventListener("DOMContentLoaded", function () {
  var notice = document.querySelector("[data-github-sync-notice]");
  if (!notice) return;
  try {
    var url = new URL(window.location.href);
    url.searchParams.delete("github_sync");
    history.replaceState(history.state, "", url.pathname + url.search + url.hash);
  } catch (e) {
    // Address bar cleanup is cosmetic; the notice still works without it.
  }
  if (notice.getAttribute("data-github-sync-notice") === "ok") {
    setTimeout(function () {
      if (notice.isConnected) gsDismissGitHubSyncNotice(notice);
    }, 6000);
  }
});

document.addEventListener("click", function (evt) {
  var btn = evt.target.closest && evt.target.closest("[data-github-sync-notice-close]");
  var notice = btn && btn.closest("[data-github-sync-notice]");
  if (notice) gsDismissGitHubSyncNotice(notice);
});

// --- Navigation prefetch -----------------------------------------------------
// A boosted link's click waits a network round trip for its page. Most of
// that wait can come before the click: when the pointer rests on a link
// (gsPrefetchDwellMs) or presses it, the page is fetched with the headers
// htmx will send for the click plus X-GS-Prefetch. The server answers a
// prefetch of a read-only page (ui/prefetch) with a short private cache
// lifetime and a Vary naming the request headers the page depends on, so
// htmx's own request for the URL on the click is answered by the browser's
// cache, or joins the prefetch while it is still in flight. htmx's swap,
// history and events run as for any click. The server refuses a prefetch
// of any other route with an empty 204; gsPrefetchPage only spares those
// a round trip.
//
// The epoch: a page prefetched before a change made on this page (an
// approval, say) could show the state from before it. Every htmx GET and
// every prefetch name the epoch in X-GS-Nav-Epoch, which a prefetched page
// varies on. A change is any same-origin request other than GET or HEAD,
// from htmx or fetch, except the analytics proxy (/_ingest); it moves the
// epoch before it is sent and again once it is answered, so a click after
// one goes to the server, and so does a click on a page prefetched while it
// was in flight. The random part keeps a page loaded in full from matching
// pages prefetched before the load.
var gsPrefetchDwellMs = 80;
// ui/prefetch MaxAge: a URL is not prefetched again while its last
// prefetch may still be in the cache.
var gsPrefetchFreshMs = 10000;
var gsNavEpochBase = Math.random().toString(36).slice(2, 10);
var gsNavEpochCount = 0;
function gsNavEpoch() {
  return gsNavEpochBase + "." + gsNavEpochCount;
}
function gsNavEpochBump() {
  gsNavEpochCount++;
  gsPrefetched.clear();
}
var gsPrefetchApi = null;
if (typeof htmx !== "undefined" && htmx.defineExtension) {
  // Defined only for its init hook, which hands over htmx's internal API:
  // its getTarget and getHeaders give the target and headers a click on
  // the link would use.
  htmx.defineExtension("gs-prefetch", {
    init: function (api) {
      gsPrefetchApi = api;
    },
  });
}
// The first path segments that name the server's own pages, not a
// namespace (registry reservedNamespaces).
var gsPrefetchReserved = new Set(
  (
    "login logout api assets static health admin dashboard logos settings " +
    "github invite signup buy marketing docs blog changelog terms privacy " +
    "dmca go auth hooks setup og"
  ).split(" "),
);
// The shapes of the paths of ui/prefetch Pages.
var gsPrefetchPageRE = new RegExp(
  "^/[^/_.-][^/]*(?:/[^/_.-][^/]*(?:/(?:" +
    [
      "stacks",
      "issues",
      "issues/(?!(?:new|similar|suggest)$)[^/]+",
      "branches/[^/]+(?:/uncovered)?",
      "history",
      "history/commits",
      "commit/[^/]+",
      "reviews/(?!from-branches$)[^/]+(?:/[^/]+)?",
      "tree/[^/]+/.*",
      "blob/[^/]+/.+",
    ].join("|") +
    "))?)?$",
);
function gsPrefetchPage(pathname) {
  return !gsPrefetchReserved.has(pathname.split("/")[1]) && gsPrefetchPageRE.test(pathname);
}
var gsPrefetched = new Map(); // URL -> when its prefetch started
var gsPrefetchInFlight = null; // { url, ctl: AbortController }
var gsPrefetchPress = null; // { pointerId, flight }
var gsPrefetchTimer = 0;
var gsPrefetchTimerLink = null;
// gsPrefetchURL is the URL a click on link would GET, when that is a
// boosted navigation to another page worth prefetching, else "".
function gsPrefetchURL(link) {
  if (!gsPrefetchApi || !link || link.closest("[data-no-prefetch]")) {
    return "";
  }
  if (link.hasAttribute("download") || (link.target && link.target !== "_self")) {
    return "";
  }
  // htmx marks the links it boosted, which leaves out hx-boost="false"
  // and the links htmx itself would not boost.
  if (!gsPrefetchApi.getInternalData(link).boosted) {
    return "";
  }
  var href = link.getAttribute("href") || "";
  if (href === "" || href.charAt(0) === "#") {
    return "";
  }
  var url, here;
  try {
    url = new URL(href, window.location.href);
    here = new URL(window.location.href);
  } catch (e) {
    return "";
  }
  url.hash = "";
  here.hash = "";
  if (url.origin !== here.origin || url.href === here.href || !gsPrefetchPage(url.pathname)) {
    return "";
  }
  return url.href;
}
function gsPrefetch(link) {
  var url = gsPrefetchURL(link);
  if (!url || (navigator.connection && navigator.connection.saveData)) {
    return null;
  }
  var at = gsPrefetched.get(url);
  if (at !== undefined && Date.now() - at < gsPrefetchFreshMs) {
    return null;
  }
  if (gsPrefetchInFlight) {
    gsPrefetchInFlight.ctl.abort();
  }
  var target = gsPrefetchApi.getTarget(link);
  var asked = gsPrefetchApi.getHeaders(link, target);
  var headers = {};
  Object.keys(asked).forEach(function (k) {
    if (asked[k] !== null && asked[k] !== undefined) {
      headers[k] = String(asked[k]);
    }
  });
  var expanded = gsTreeExpandedHeader(target, "get", url);
  if (expanded) {
    headers["X-Cb-Expanded"] = expanded;
  }
  headers["X-GS-Nav-Epoch"] = gsNavEpoch();
  headers["X-GS-Prefetch"] = "1";
  var flight = { url: url, ctl: new AbortController() };
  gsPrefetchInFlight = flight;
  gsPrefetched.set(url, Date.now());
  fetch(url, { headers: headers, credentials: "same-origin", signal: flight.ctl.signal })
    .then(function (resp) {
      // Read to the end: the cache entry is complete only then.
      return resp.arrayBuffer();
    })
    .catch(function () {
      gsPrefetched.delete(url);
    })
    .then(function () {
      if (gsPrefetchInFlight === flight) {
        gsPrefetchInFlight = null;
      }
    });
  return flight;
}
function gsPrefetchCancelDwell() {
  clearTimeout(gsPrefetchTimer);
  gsPrefetchTimer = 0;
  gsPrefetchTimerLink = null;
}
function gsPrefetchLinkOf(evt) {
  var el = evt.target;
  return el && el.closest ? el.closest("a[href]") : null;
}
document.addEventListener("mouseover", function (evt) {
  var link = gsPrefetchLinkOf(evt);
  if (!link || link === gsPrefetchTimerLink) {
    return;
  }
  gsPrefetchCancelDwell();
  if (!gsPrefetchURL(link)) {
    return;
  }
  gsPrefetchTimerLink = link;
  gsPrefetchTimer = setTimeout(function () {
    gsPrefetchTimer = 0;
    gsPrefetchTimerLink = null;
    gsPrefetch(link);
  }, gsPrefetchDwellMs);
});
document.addEventListener("mouseout", function (evt) {
  var link = gsPrefetchTimerLink;
  if (link && !(evt.relatedTarget && link.contains(evt.relatedTarget))) {
    gsPrefetchCancelDwell();
  }
});
// A press is the click on its way: no dwell. A touch fires it too, and a
// touch that turns into a scroll drops its prefetch.
document.addEventListener(
  "pointerdown",
  function (evt) {
    if (evt.button !== 0 || evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.altKey) {
      return;
    }
    var link = gsPrefetchLinkOf(evt);
    if (link) {
      gsPrefetchCancelDwell();
      var flight = gsPrefetch(link);
      gsPrefetchPress =
        evt.pointerType === "touch" && flight ? { pointerId: evt.pointerId, flight: flight } : null;
    }
  },
  { capture: true, passive: true },
);
document.addEventListener(
  "pointerup",
  function () {
    gsPrefetchPress = null;
  },
  { capture: true, passive: true },
);
document.addEventListener(
  "pointercancel",
  function (evt) {
    var press = gsPrefetchPress;
    if (!press || press.pointerId !== evt.pointerId) {
      return;
    }
    gsPrefetchPress = null;
    // A boosted click has already let go of its flight (see below), so a
    // navigation reading the response is never aborted.
    if (gsPrefetchInFlight === press.flight) {
      press.flight.ctl.abort();
    }
  },
  { capture: true, passive: true },
);
document.addEventListener(
  "htmx:beforeRequest",
  function (evt) {
    var cfg = evt.detail.requestConfig;
    var verb = String((cfg && cfg.verb) || "get").toLowerCase();
    if (verb !== "get") {
      gsNavEpochBump();
    }
    // A navigation may be reading the prefetch in flight through the
    // cache: never abort it now.
    if (evt.detail.boosted) {
      gsPrefetchCancelDwell();
      gsPrefetchInFlight = null;
    }
  },
  true,
);
document.addEventListener("htmx:afterRequest", function (evt) {
  var cfg = evt.detail.requestConfig;
  var verb = String((cfg && cfg.verb) || "get").toLowerCase();
  if (verb !== "get") {
    gsNavEpochBump();
  }
});
// The islands and page scripts make their changes with fetch.
if (typeof window.fetch === "function") {
  (function () {
    var saved = window.fetch;
    window.fetch = function (input, init) {
      var isRequest = typeof Request !== "undefined" && input instanceof Request;
      var method = String(
        (init && init.method) || (isRequest ? input.method : "") || "GET",
      ).toUpperCase();
      var change = false;
      if (method !== "GET" && method !== "HEAD") {
        try {
          var url = new URL(isRequest ? input.url : String(input), window.location.href);
          change =
            url.origin === window.location.origin &&
            url.pathname !== "/_ingest" &&
            url.pathname.indexOf("/_ingest/") !== 0;
        } catch (e) {
          change = false;
        }
      }
      if (!change) {
        return saved.apply(window, arguments);
      }
      gsNavEpochBump();
      var p = saved.apply(window, arguments);
      p.then(gsNavEpochBump, gsNavEpochBump);
      return p;
    };
  })();
}
