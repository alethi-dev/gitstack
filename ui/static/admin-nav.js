// admin-nav.js — the "g a" keyboard shortcut to the site-admin console, and
// the admin rail: on a phone it is a row of chips that scrolls sideways,
// and this keeps the current page's chip in view.
//
// Served same-origin (CSP script-src 'self') and emitted by pageHead only for
// site admins (ui/views/admin_nav.templ adminShortcutScript), so no other
// viewer ever loads it. One document-level listener survives every htmx
// boosted swap; the guard makes a second load a no-op.
(function () {
  if (window.gitstackAdminNav) return;
  window.gitstackAdminNav = true;

  // How long after "g" an "a" still counts as the chord.
  var CHORD_MS = 1200;
  var pendingAt = 0;

  function isTyping(el) {
    if (!el || !(el instanceof Element)) return false;
    if (el.isContentEditable) return true;
    var tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
  }

  document.addEventListener("keydown", function (evt) {
    if (evt.defaultPrevented || evt.repeat) return;
    if (evt.metaKey || evt.ctrlKey || evt.altKey) return;
    if (isTyping(evt.target) || isTyping(document.activeElement)) {
      pendingAt = 0;
      return;
    }
    var now = Date.now();
    if (evt.key === "a" && pendingAt && now - pendingAt <= CHORD_MS) {
      pendingAt = 0;
      evt.preventDefault();
      window.location.assign("/admin");
      return;
    }
    pendingAt = evt.key === "g" ? now : 0;
  });

  // On a phone the admin rail is a row of chips that scrolls sideways.
  // Scroll that row (only the row: scrollIntoView would also move the page)
  // so the current page's chip is in view. Only the admin rail links pages
  // (aria-current="page"); the Settings rails mark a section (location).
  function showCurrentTab() {
    var tab = document.querySelector('[data-settings-rail] [aria-current="page"]');
    var row = tab && tab.closest("[data-settings-rail]");
    if (!row || row.scrollWidth <= row.clientWidth) return;
    var left = tab.getBoundingClientRect().left - row.getBoundingClientRect().left + row.scrollLeft;
    if (left < row.scrollLeft || left + tab.offsetWidth > row.scrollLeft + row.clientWidth) {
      row.scrollLeft = Math.max(0, left - (row.clientWidth - tab.offsetWidth) / 2);
    }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", showCurrentTab);
  } else {
    showCurrentTab();
  }
  document.addEventListener("htmx:afterSettle", showCurrentTab);
})();
