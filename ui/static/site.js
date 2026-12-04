// site.js: page behavior shared by the public site's pages (SiteLayout in
// ui/views/site_layout.templ). The site pages load it, with htmx and
// theme.js, in place of the console's shell.js.
//
//   - hx-boost: no history snapshots (as in shell.js), and a boosted
//     navigation to a page that is not a site page of this deploy (a console
//     page, a page from before a deploy) loads in full, since
//     a body swap would keep this page's scripts and styles.
//   - The bar's phone menu ([data-site-menu-toggle]) opens and closes;
//     outside clicks, Escape and picking a link close it.
//   - The bar's Docs menu (details[data-site-docs-menu]) closes on an
//     outside click or Escape, and when the phone menu opens.
//   - Opening the search (a [data-site-search-open] click, Cmd/Ctrl K, or
//     "/" outside a field) closes both menus; while the search popup is open
//     its own Escape handling wins, so these leave Escape alone.
//   - [data-site-kbd] shortcut hints read ^K off a Mac.
//   - [data-site-copy] buttons copy their code block; [data-site-heading-anchor]
//     links copy the heading's URL.
//   - [data-site-scroll-top] shows once the page has scrolled and returns
//     to the top; [data-site-scroll-to] links smooth-scroll to a section on
//     the same page.
//
// Served same-origin (CSP script-src 'self') and loaded with defer in
// <head>, after htmx. Listeners are delegated on the document, so they
// survive boosted swaps between site pages; the guard makes a second load a
// no-op.
(function () {
  if (window.gsSiteLoaded) {
    return;
  }
  window.gsSiteLoaded = true;

  function reducedMotion() {
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }
  function scrollToTop() {
    window.scrollTo({ top: 0, behavior: reducedMotion() ? "auto" : "smooth" });
  }
  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(function () {});
    }
  }

  // --- hx-boost --------------------------------------------------------
  // No page snapshots, for the reasons shell.js gives: a cache-miss Back
  // asks the server for the page, the same path as a boosted link.
  if (typeof htmx !== "undefined") {
    htmx.config.historyCacheSize = 0;
  }
  document.body.setAttribute("hx-history", "false");
  // Every site page carries gs-page-version (ui.SitePageVersion). A boosted
  // GET whose response carries a different one, or none, is not a page this
  // document's head can show, so load it in full instead of swapping it in.
  // htmx never checks a response's Content-Type, so only HTML counts as a
  // page: a file served as text that quotes the meta is still loaded in
  // full, never parsed into this page. A boosted form post is swapped only
  // when it answers with a site page, and otherwise loads in full only the
  // URL a redirect moved it to.
  //
  // shell.js holds the console's copy of this guard. They differ on purpose:
  // site pages swap only the whole body and show no user content, so this
  // copy skips shell.js's head-only meta read, its empty-response allowance
  // and its target check. Change the shared rules (HTML only, the post
  // redirect test) in both.
  var pageVersionRE = /<meta name="gs-page-version" content="([^"]*)"/;
  document.addEventListener("htmx:beforeSwap", function (evt) {
    var d = evt.detail;
    if (!d.boosted || d.isError || !d.requestConfig) {
      return;
    }
    var get = String(d.requestConfig.verb).toLowerCase() === "get";
    if (!get && !d.shouldSwap) {
      return;
    }
    var mine = document.querySelector('meta[name="gs-page-version"]');
    var theirs = isHTML(d) ? pageVersionRE.exec(d.serverResponse || "") : null;
    if (theirs && (!get || (mine && mine.getAttribute("content") === theirs[1]))) {
      return;
    }
    d.shouldSwap = false;
    var url = get ? fullLoadURL(d) : redirectedURL(d);
    if (url) {
      window.location.href = url;
    }
  });
  function isHTML(d) {
    var type =
      (d.xhr && d.xhr.getResponseHeader && d.xhr.getResponseHeader("Content-Type")) || "";
    return /^\s*text\/html\s*(;|$)/i.test(type);
  }
  // redirectedURL is where a boosted form post ended up when a redirect
  // moved it, or "" when it answered at its own URL (the fragment is dropped
  // first: htmx keeps it in requestPath and responseURL never has one).
  function redirectedURL(d) {
    var landed = (d.xhr && d.xhr.responseURL) || "";
    var asked = "";
    try {
      var u = new URL((d.pathInfo && d.pathInfo.requestPath) || "", window.location.href);
      u.hash = "";
      asked = u.href;
    } catch (e) {
      asked = "";
    }
    return landed !== asked ? landed : "";
  }
  // fullLoadURL is where a boosted GET loads in full: the URL it ended at,
  // with the link's #fragment, which htmx keeps apart from the request.
  function fullLoadURL(d) {
    var xhr = d.xhr;
    var url =
      (xhr && xhr.responseURL) ||
      (d.pathInfo && d.pathInfo.finalRequestPath) ||
      window.location.href;
    var anchor = d.pathInfo && d.pathInfo.anchor;
    if (anchor && url.indexOf("#") === -1) {
      url += "#" + anchor;
    }
    return url;
  }
  // Exposed for the unit test (ui/widgets/shared/site.test.ts).
  window.gsSiteFullLoadURL = fullLoadURL;

  // --- Scroll-driven chrome --------------------------------------------
  var scrollQueued = false;
  function syncScroll() {
    scrollQueued = false;
    var y = window.scrollY;
    document.querySelectorAll("[data-site-scroll-top]").forEach(function (btn) {
      btn.hidden = y <= 400;
    });
  }
  window.addEventListener(
    "scroll",
    function () {
      if (!scrollQueued) {
        scrollQueued = true;
        requestAnimationFrame(syncScroll);
      }
    },
    { passive: true },
  );
  document.addEventListener("htmx:afterSettle", syncScroll);
  syncScroll();

  // --- Shortcut hints ---------------------------------------------------
  // The search trigger's hint says Cmd K; elsewhere the shortcut is Ctrl K.
  function syncKbd() {
    if (/Mac|iPhone|iPad/.test(navigator.userAgent)) {
      return;
    }
    document.querySelectorAll("[data-site-kbd]").forEach(function (k) {
      k.textContent = "^K";
    });
  }
  document.addEventListener("htmx:afterSettle", syncKbd);
  syncKbd();

  // --- Phone menu ------------------------------------------------------
  function setMenu(toggle, open) {
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
    var menu = toggle.parentElement && toggle.parentElement.querySelector("[data-site-menu]");
    if (menu) {
      menu.hidden = !open;
    }
  }
  function closeMenus(except) {
    document
      .querySelectorAll('[data-site-menu-toggle][aria-expanded="true"]')
      .forEach(function (t) {
        if (t !== except) {
          setMenu(t, false);
        }
      });
  }
  // --- Docs menu -------------------------------------------------------
  // A native <details>: the summary opens and closes it; these close it
  // from outside.
  function closeDocsMenus(except) {
    document.querySelectorAll("details[data-site-docs-menu][open]").forEach(function (d) {
      if (d !== except) {
        d.removeAttribute("open");
      }
    });
  }

  // The search island's popup (site-search), open or not.
  function searchOpen() {
    return !!document.querySelector("[data-site-search-popup]");
  }
  function inField(el) {
    return (
      el instanceof HTMLInputElement ||
      el instanceof HTMLTextAreaElement ||
      el instanceof HTMLSelectElement ||
      (el instanceof HTMLElement && el.isContentEditable)
    );
  }
  // opensSearch reports whether a keydown is one of the search shortcuts
  // the island answers.
  function opensSearch(evt) {
    if ((evt.metaKey || evt.ctrlKey) && (evt.key === "k" || evt.key === "K")) {
      return true;
    }
    return evt.key === "/" && !evt.metaKey && !evt.ctrlKey && !evt.altKey && !inField(evt.target);
  }

  document.addEventListener("keydown", function (evt) {
    if (opensSearch(evt)) {
      closeDocsMenus(null);
      closeMenus(null);
      return;
    }
    if (evt.key !== "Escape" || searchOpen()) {
      return;
    }
    var docs = document.querySelector("details[data-site-docs-menu][open]");
    if (docs) {
      docs.removeAttribute("open");
      var summary = docs.querySelector("summary");
      if (summary) {
        summary.focus();
      }
      return;
    }
    var open = document.querySelector('[data-site-menu-toggle][aria-expanded="true"]');
    if (open) {
      setMenu(open, false);
      open.focus();
    }
  });

  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    // A click inside an open Docs menu's own summary toggles it natively;
    // anywhere else, including a row in it, closes it.
    var docs = evt.target.closest("details[data-site-docs-menu]");
    closeDocsMenus(docs && evt.target.closest("summary") ? docs : null);
    var toggle = evt.target.closest("[data-site-menu-toggle]");
    closeMenus(toggle);
    if (toggle) {
      setMenu(toggle, toggle.getAttribute("aria-expanded") !== "true");
      return;
    }

    var copy = evt.target.closest("[data-site-copy]");
    if (copy) {
      var code = copy.closest(".site-code");
      code = code && code.querySelector(".site-code-body code");
      if (code) {
        copyText(code.textContent.replace(/\n$/, ""));
        copy.setAttribute("data-copied", "");
        copy.setAttribute("aria-label", "Copied");
        clearTimeout(copy.gsCopiedTimer);
        copy.gsCopiedTimer = setTimeout(function () {
          copy.removeAttribute("data-copied");
          copy.setAttribute("aria-label", "Copy code");
        }, 1400);
      }
      return;
    }

    var anchor = evt.target.closest("[data-site-heading-anchor]");
    if (anchor) {
      evt.preventDefault();
      var hash = anchor.getAttribute("href") || "";
      history.replaceState(history.state, "", hash);
      copyText(window.location.origin + window.location.pathname + hash);
      return;
    }

    if (evt.target.closest("[data-site-scroll-top]")) {
      scrollToTop();
      return;
    }

    // Same-page targets only: elsewhere the link's href (e.g. /#pricing)
    // navigates as usual.
    var to = evt.target.closest("[data-site-scroll-to]");
    if (to) {
      var target = document.getElementById(to.getAttribute("data-site-scroll-to"));
      if (target) {
        evt.preventDefault();
        target.scrollIntoView({ behavior: reducedMotion() ? "auto" : "smooth" });
      }
      return;
    }

    // The brand link on the homepage scrolls back to the top; a modified
    // click still opens "/" (new tab, new window).
    var home = evt.target.closest("[data-site-home]");
    if (home && window.location.pathname === "/") {
      if (evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.button !== 0) {
        return;
      }
      evt.preventDefault();
      scrollToTop();
      history.replaceState(history.state, "", "/");
    }
  });
})();
