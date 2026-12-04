// changelog.js: the /changelog page's All / Web app / gs CLI filter.
//
// The server renders one card per day ([data-changelog-day]), each holding
// its entries (ui/views/site_changelog.templ). Picking a filter hides the
// entries it leaves out, hides the days left empty (and their rows in "On
// this page", [data-changelog-toc]), recounts each day's changes, and shows
// the empty note when nothing matches.
//
// Served same-origin (CSP script-src 'self') and referenced from the page's
// body, so a boosted visit loads it again; the listener is delegated on the
// document and the guard makes a second load a no-op.
(function () {
  if (window.gsChangelogLoaded) {
    return;
  }
  window.gsChangelogLoaded = true;

  function matches(el, filter) {
    if (filter === "web") {
      return el.hasAttribute("data-web");
    }
    if (filter === "cli") {
      return el.hasAttribute("data-cli");
    }
    return true;
  }

  function apply(root, filter) {
    root.querySelectorAll("[data-changelog-filter]").forEach(function (btn) {
      btn.setAttribute(
        "aria-checked",
        btn.getAttribute("data-changelog-filter") === filter ? "true" : "false",
      );
    });
    var total = 0;
    root.querySelectorAll("[data-changelog-day]").forEach(function (day) {
      var shown = 0;
      day.querySelectorAll("[data-slug]").forEach(function (el) {
        el.hidden = !matches(el, filter);
        if (!el.hidden) {
          shown++;
        }
      });
      day.hidden = shown === 0;
      total += shown;
      var count = day.querySelector("[data-changelog-count]");
      if (count) {
        count.textContent = shown + (shown === 1 ? " change" : " changes");
      }
      root.querySelectorAll("[data-changelog-toc]").forEach(function (row) {
        if (row.getAttribute("data-changelog-toc") === day.id) {
          row.hidden = day.hidden;
        }
      });
    });
    var empty = root.querySelector("[data-changelog-empty]");
    if (empty) {
      empty.hidden = total > 0;
    }
  }

  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    var btn = evt.target.closest("[data-changelog-filter]");
    var root = btn && btn.closest("[data-changelog]");
    if (root) {
      apply(root, btn.getAttribute("data-changelog-filter"));
    }
  });
})();
