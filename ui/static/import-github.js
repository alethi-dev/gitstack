// import-github.js: behavior for the Import from GitHub page
// (/-/import/github, ui/views/import_github.templ).
//
// Choose: the filter box, the All / Selected / Blocked tabs, "Show N more",
// each account's tri-state select box, and everything that follows from the selection:
// each account's plan line, repository meter and over-limit warning, the
// footer's counts, and whether "Review import" is enabled. The server
// rendered every row with its size (data-size) and whether it is blocked,
// and each account card with its destination's plan numbers (data-max-repos,
// data-used-repos, data-pool, data-used-bytes; 0 means unlimited). The
// Review step checks everything again on the server.
//
// Review: the "How to allow it" disclosure under a blocked branch rule.
//
// Connect (first run): "Install GitHub App" opens GitHub in a new window and
// flips the card to its waiting state; when the install's completion page
// posts gitstack:github-app-installed back to this tab, the page reloads its
// account list.
//
// Served same-origin (CSP script-src 'self') and referenced from the page's
// body. Listeners are delegated on the document and the guard makes a second
// load (a boosted visit) a no-op; init runs again after every swap.
(function () {
  if (window.gsImportGitHub) return;
  window.gsImportGitHub = true;

  var KB = 1024;
  var MB = 1024 * KB;
  var GB = 1024 * MB;

  // bytes formats like importBytes in ui/server/github_import_page.go.
  function bytes(n) {
    if (n <= 0) return "0 MB";
    if (n < MB) return Math.max(1, Math.round(n / KB)) + " KB";
    if (n < GB) return Math.round(n / MB) + " MB";
    return (n / GB).toFixed(1).replace(/\.0$/, "") + " GB";
  }

  function count(n, one, many) {
    return n + " " + (n === 1 ? one : many);
  }

  function num(el, attr) {
    var v = parseInt(el.getAttribute(attr) || "0", 10);
    return isNaN(v) ? 0 : v;
  }

  function chooseForm() {
    return document.querySelector("[data-import-choose]");
  }

  var view = "all";

  // update recomputes every derived piece of the Choose step from the
  // checkboxes.
  function update() {
    var form = chooseForm();
    if (!form) return;
    var q = (form.querySelector("[data-import-filter]") || {}).value || "";
    q = q.trim().toLowerCase();
    var totalCount = 0;
    var totalBytes = 0;
    var anyOver = false;
    var dest = [];
    var anyVisible = false;

    form.querySelectorAll("[data-import-group]").forEach(function (g) {
      var max = num(g, "data-max-repos");
      var used = num(g, "data-used-repos");
      var pool = num(g, "data-pool");
      var usedBytes = num(g, "data-used-bytes");
      var remaining = max > 0 ? Math.max(0, max - used) : Infinity;
      var selCount = 0;
      var selBytes = 0;
      var over = 0;
      var selectable = 0;
      var groupVisible = 0;

      g.querySelectorAll("[data-import-row]").forEach(function (row) {
        var cb = row.querySelector("[data-import-check]");
        var blocked = row.getAttribute("data-blocked") === "true";
        var selected = !!(cb && cb.checked && !blocked);
        var size = num(row, "data-size");
        var overChip = row.querySelector("[data-import-over-chip]");
        var isOver = false;
        if (!blocked) selectable++;
        if (selected) {
          selCount++;
          selBytes += size;
          if (selCount > remaining) {
            over++;
            isOver = true;
          }
        }
        if (overChip) overChip.classList.toggle("hidden", !isOver);

        var name = (row.getAttribute("data-name") || "").toLowerCase();
        var match = !q || name.indexOf(q) >= 0;
        if (view === "selected") match = match && selected;
        if (view === "blocked") match = match && blocked;
        var later = row.hasAttribute("data-import-later");
        var show = match && (!later || q !== "" || view !== "all");
        row.classList.toggle("hidden", !show);
        if (show) groupVisible++;
      });

      var more = g.querySelector("[data-import-more-row]");
      if (more)
        more.classList.toggle(
          "hidden",
          q !== "" || view !== "all" || !g.querySelector("[data-import-later]"),
        );
      g.classList.toggle("hidden", groupVisible === 0);
      if (groupVisible > 0) anyVisible = true;

      var poolOver = pool > 0 && usedBytes + selBytes > pool;
      var groupOver = over > 0 || poolOver;
      if (groupOver) anyOver = true;
      totalCount += selCount;
      totalBytes += selBytes;
      if (selCount > 0) dest.push(g.getAttribute("data-owner") + " " + selCount);

      var plan = g.getAttribute("data-plan") || "";
      var owner = g.getAttribute("data-ns") || "";
      var storage =
        bytes(usedBytes + selBytes) +
        (pool > 0 ? " of " + bytes(pool) + " storage" : " stored") +
        " after import";
      var line = g.querySelector("[data-import-plan-line]");
      if (line) line.textContent = (g.getAttribute("data-role-line") || "") + " · " + storage;

      var after = used + selCount;
      var meterText = g.querySelector("[data-import-meter-text]");
      if (meterText) meterText.textContent = after + " of " + max + " repositories";
      var bar = g.querySelector("[data-import-meter-bar]");
      if (bar && max > 0) {
        bar.style.width = Math.min(100, Math.round((after / max) * 100)) + "%";
        bar.setAttribute("data-over", groupOver ? "true" : "false");
      }

      var box = g.querySelector("[data-import-over-box]");
      var text = g.querySelector("[data-import-over-text]");
      if (box && text) {
        var msg = "";
        if (over > 0) {
          var exist =
            used === 0 ? "none exist yet" : count(used, "already exists", "already exist");
          if (g.getAttribute("data-new-org") === "true") {
            msg =
              plan +
              " allows " +
              max +
              " repositories in a new organization. Deselect " +
              over +
              ".";
          } else {
            msg =
              plan +
              " allows " +
              max +
              " repositories in " +
              owner +
              ", and " +
              exist +
              ". Deselect " +
              over +
              ", or email us to raise the limit.";
          }
        } else if (poolOver) {
          msg =
            "These would take " +
            owner +
            " to " +
            bytes(usedBytes + selBytes) +
            ", over its " +
            bytes(pool) +
            " of storage on " +
            plan +
            ". Deselect some, or email us to raise the limit.";
        }
        text.textContent = msg;
        box.classList.toggle("hidden", msg === "");
        box.classList.toggle("flex", msg !== "");
      }

      // The header's tri-state box: empty, minus while some of what the
      // plan has room for is picked, check once all of it is.
      var all = g.querySelector("[data-import-select-all]");
      if (all) {
        var room = Math.min(selectable, remaining);
        var state = selCount === 0 ? "none" : selCount >= room ? "all" : "some";
        all.setAttribute("data-state", state);
        all.checked = state === "all";
        all.indeterminate = state === "some";
        all.disabled = selCount === 0 && room === 0;
        // What a click does, as the box's tooltip.
        var tip = "Select all";
        if (selCount > 0) tip = "Clear";
        else if (selectable > 0 && remaining === 0) tip = "Plan is full";
        else if (remaining !== Infinity && remaining < selectable)
          tip = "Select up to " + remaining;
        all.setAttribute("data-tip", tip);
      }
    });

    var none = form.querySelector("[data-import-no-match]");
    if (none) none.classList.toggle("hidden", anyVisible);

    var c = document.querySelector("[data-import-foot-count]");
    if (c)
      c.textContent =
        count(totalCount, "repository", "repositories") +
        (totalCount ? " · " + bytes(totalBytes) : "");
    var d = document.querySelector("[data-import-foot-dest]");
    if (d) d.textContent = dest.length ? "into " + dest.join(", ") : "Nothing selected";
    var o = document.querySelector("[data-import-foot-over]");
    if (o) o.classList.toggle("hidden", !anyOver);
    var go = document.querySelector("[data-import-continue]");
    if (go) go.disabled = totalCount === 0 || anyOver;
    var tab = document.querySelector('[data-import-view-count="selected"]');
    if (tab) tab.textContent = String(totalCount);

    var rail = document.querySelector('[data-import-rail="choose"]');
    if (rail) {
      var status = rail.querySelector("[data-import-rail-status]");
      if (status) status.textContent = anyOver ? "Over a plan limit" : totalCount + " selected";
      var dot = rail.querySelector("[data-tone]");
      if (dot) dot.setAttribute("data-tone", anyOver ? "amber" : "blue");
    }
  }

  var refetchOnReturn = false;
  function refetchAccounts() {
    if (!refetchOnReturn || document.visibilityState !== "visible") return;
    refetchOnReturn = false;
    var page = document.querySelector('[data-import-page="connect"]');
    if (!page || !window.htmx) return;
    window.htmx.ajax("GET", "/-/import/github?refresh=1", {
      target: '[data-import-page="connect"]',
      select: '[data-import-page="connect"]',
      swap: "outerHTML",
    });
  }
  document.addEventListener("visibilitychange", refetchAccounts);
  window.addEventListener("focus", refetchAccounts);

  // clearGroup unchecks every row of a group.
  function clearGroup(g) {
    g.querySelectorAll("[data-import-check]").forEach(function (cb) {
      cb.checked = false;
    });
  }

  // selectAll checks every selectable row of a group, up to what its plan
  // has room for, and unchecks the rest.
  function selectAll(g) {
    var max = num(g, "data-max-repos");
    var used = num(g, "data-used-repos");
    var remaining = max > 0 ? Math.max(0, max - used) : Infinity;
    var n = 0;
    g.querySelectorAll("[data-import-row]").forEach(function (row) {
      var cb = row.querySelector("[data-import-check]");
      if (!cb || cb.disabled) return;
      cb.checked = n < remaining;
      if (cb.checked) n++;
    });
  }

  document.addEventListener("input", function (e) {
    if (e.target.closest && e.target.closest("[data-import-filter]")) update();
  });
  document.addEventListener("change", function (e) {
    if (e.target.closest && e.target.closest("[data-import-check]")) update();
  });
  // Space on a focused header box toggles it like a click does, so the
  // click handler below covers the keyboard too.
  document.addEventListener("click", function (e) {
    var t = e.target.closest ? e.target : null;
    if (!t) return;
    var tab = t.closest("[data-import-view]");
    if (tab) {
      view = tab.getAttribute("data-import-view");
      document.querySelectorAll("[data-import-view]").forEach(function (b) {
        b.setAttribute("aria-selected", b === tab ? "true" : "false");
      });
      update();
      return;
    }
    var all = t.closest("[data-import-select-all]");
    if (all) {
      // The click already toggled the box; its state before the click
      // decides: empty selects, minus or check clears.
      var g0 = all.closest("[data-import-group]");
      if (all.getAttribute("data-state") === "none") {
        selectAll(g0);
      } else {
        clearGroup(g0);
      }
      update();
      return;
    }
    var disclosure = t.closest("[data-import-disclosure]");
    if (disclosure) {
      // Review's "How to allow it": the region animates its row height
      // from 0fr to 1fr (CSS), and is inert while closed so its links
      // can't be tabbed to.
      var region = document.getElementById(disclosure.getAttribute("aria-controls"));
      var open = disclosure.getAttribute("aria-expanded") !== "true";
      disclosure.setAttribute("aria-expanded", open ? "true" : "false");
      if (region) {
        region.setAttribute("data-open", open ? "true" : "false");
        if (open) region.removeAttribute("inert");
        else region.setAttribute("inert", "");
      }
      return;
    }
    if (t.closest("[data-import-refetch-on-return]")) {
      // The app install opens in a new tab; when the viewer comes back
      // here, reload the account list so the new account shows up.
      refetchOnReturn = true;
    }
    var more = t.closest("[data-import-more]");
    if (more) {
      var g = more.closest("[data-import-group]");
      g.querySelectorAll("[data-import-later]").forEach(function (row) {
        row.removeAttribute("data-import-later");
      });
      update();
      return;
    }
    var install = t.closest("[data-import-install]");
    if (install) {
      // A window GitHub's completion page can post back to; rel=noopener
      // on the link would sever that, so open it here.
      var w = window.open(install.getAttribute("href"), "gitstack-github-install");
      if (w) {
        e.preventDefault();
        waiting(true);
      }
      return;
    }
    if (t.closest("[data-import-install-cancel]")) {
      waiting(false);
    }
  });

  function waiting(on) {
    var start = document.querySelector("[data-import-install-start]");
    var wait = document.querySelector("[data-import-install-wait]");
    if (start) {
      start.classList.toggle("hidden", on);
      start.classList.toggle("flex", !on);
    }
    if (wait) {
      wait.classList.toggle("hidden", !on);
      wait.classList.toggle("flex", on);
    }
    var rail = document.querySelector('[data-import-rail="connect"] [data-import-rail-status]');
    if (rail) rail.textContent = on ? "Waiting for GitHub" : "Not connected";
  }

  window.addEventListener("message", function (e) {
    if (e.origin !== window.location.origin || !e.data) return;
    if (e.data.type !== "gitstack:github-app-installed") return;
    var card = document.querySelector("[data-import-first-run]");
    if (!card) return;
    // Close the GitHub window: its completion page waits for this.
    try {
      if (e.source)
        e.source.postMessage({ type: "gitstack:github-import-complete" }, window.location.origin);
    } catch (_) {}
    window.location.assign(card.getAttribute("data-refresh-url") || "/-/import/github?refresh=1");
  });

  // Review's branch-rule checks load after the page (hx-trigger=load on
  // [data-import-landing-loader]). If that request fails, or never
  // answers, the cells still waiting show Can't check, as a slow GitHub
  // does server-side.
  function landingFailed() {
    var tpl = document.getElementById("import-check-failed");
    if (!tpl) return;
    document.querySelectorAll("[data-import-landing-pending]").forEach(function (el) {
      el.replaceWith(tpl.content.cloneNode(true));
    });
  }
  document.addEventListener("htmx:afterRequest", function (e) {
    var elt = e.detail && e.detail.elt;
    if (
      elt &&
      elt.hasAttribute &&
      elt.hasAttribute("data-import-landing-loader") &&
      !e.detail.successful
    ) {
      landingFailed();
    }
    // A step button whose request failed can be pressed again.
    if (elt && !e.detail.successful && elt.closest) {
      var form = elt.closest("form");
      if (form) form.querySelectorAll("[data-import-busy]").forEach(clearBusy);
    }
  });
  var landingTimer = 0;
  function watchLanding() {
    clearTimeout(landingTimer);
    if (document.querySelector("[data-import-landing-loader]")) {
      landingTimer = setTimeout(landingFailed, 20000);
    }
  }

  // Step buttons (Choose repositories, Review import, Import N
  // repositories) show a spinner and stop taking clicks the moment they are
  // pressed, so a slow next page reads as working and a double click can't
  // submit twice.
  function setBusy(el) {
    el.setAttribute("aria-busy", "true");
    if (el.tagName === "BUTTON") {
      // After the submit handlers ran, so the form still submits.
      setTimeout(function () {
        el.disabled = true;
      }, 0);
    } else {
      el.setAttribute("aria-disabled", "true");
      el.style.pointerEvents = "none";
    }
  }
  function clearBusy(el) {
    el.removeAttribute("aria-busy");
    if (el.tagName === "BUTTON") el.disabled = false;
    else {
      el.removeAttribute("aria-disabled");
      el.style.pointerEvents = "";
    }
  }
  document.addEventListener("submit", function (e) {
    var btn = e.submitter && e.submitter.closest && e.submitter.closest("[data-import-busy]");
    if (!btn) btn = e.target.querySelector && e.target.querySelector("[data-import-busy]");
    if (!btn && e.target.id)
      btn = document.querySelector('[form="' + e.target.id + '"][data-import-busy]');
    if (btn) setBusy(btn);
  });
  document.addEventListener("click", function (e) {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var link = e.target.closest && e.target.closest("a[data-import-busy]");
    if (link) setBusy(link);
  });
  // Back/forward restores the page from the cache with the busy state on.
  window.addEventListener("pageshow", function () {
    document.querySelectorAll("[data-import-busy][aria-busy]").forEach(clearBusy);
  });

  function init() {
    watchLanding();
    view = "all";
    update();
  }
  document.addEventListener("htmx:afterSettle", init);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
