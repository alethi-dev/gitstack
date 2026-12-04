// history.js: behavior for the History page (/{ns}/{name}/history and
// /{ns}/{name}/history/commits).
//
//   - Localizes times: the server renders every time in UTC inside
//     <time datetime>; this rewrites them in the viewer's zone and rebuilds
//     the day headers ("Today", "Yesterday", ...) for the viewer's days,
//     counting each day from the list's 15-minute buckets. Runs on load and
//     after every htmx swap (live filter, load more, boosted navigation).
//   - A data-history-more button opens or closes its land group's hidden
//     rows (the group's data-open).
//   - A click outside an open chip or branch menu closes it.
//   - The jump dropdown (a SHA prefix or R-id in the filter box): arrow keys
//     move between matches, Enter opens the commit, Shift+Enter its review,
//     Escape or a click elsewhere closes it; a second Escape clears the
//     query. Plain text never opens it: the server only fills it for a SHA
//     prefix that names a commit, or an R-id.
//   - A `path:dir` token typed in the filter box becomes the path filter
//     once it is finished (a space after it, or Enter): the token leaves the
//     box and the form's hidden path field carries it.
//   - The Path chip's picker: opening it focuses its box, arrow keys move
//     between suggestions, Enter picks, Escape closes.
//
// Served same-origin (CSP script-src 'self'). The History page loads it,
// and so do the pages that link into History with a localized time (the
// review page's landed strip, the commit page's landed-via line, the code
// browser's last-change bar); everything else here keys off History markup
// and is a no-op there. Listeners are delegated on the document so they
// survive htmx swaps; the guard makes a second load a no-op.
(function () {
  if (window.gitstackHistory) return;
  window.gitstackHistory = true;

  function pad(n) {
    return n < 10 ? "0" + n : "" + n;
  }

  function dayKey(d) {
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  }

  function fullStamp(d) {
    try {
      return d.toLocaleString("en-US", {
        weekday: "short",
        month: "short",
        day: "numeric",
        year: "numeric",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
        timeZoneName: "short",
      });
    } catch (e) {
      return d.toString();
    }
  }

  function localizeClocks(root) {
    root.querySelectorAll("time[data-history-clock]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (isNaN(d.getTime())) return;
      el.textContent = pad(d.getHours()) + ":" + pad(d.getMinutes());
      el.title = fullStamp(d);
    });
  }

  // dayLabels names a local day like the server does for UTC days.
  function dayLabels(start, now) {
    var today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    var yesterday = new Date(today.getFullYear(), today.getMonth(), today.getDate() - 1);
    var long = start.toLocaleDateString("en-US", {
      weekday: "long",
      month: "short",
      day: "numeric",
    });
    var weekday = start.toLocaleDateString("en-US", { weekday: "long" });
    if (dayKey(start) === dayKey(today)) return ["Today", long];
    if (dayKey(start) === dayKey(yesterday)) return ["Yesterday", long];
    var opts = { month: "short", day: "numeric" };
    if (start.getFullYear() !== today.getFullYear()) opts.year = "numeric";
    return [start.toLocaleDateString("en-US", opts), weekday];
  }

  function parseBuckets(s) {
    var out = [];
    (s || "").split(",").forEach(function (pair) {
      var kv = pair.split(":");
      if (kv.length === 2) out.push([parseInt(kv[0], 36) * 900000, parseInt(kv[1], 36)]);
    });
    return out;
  }

  function countBetween(buckets, from, to) {
    var n = 0;
    buckets.forEach(function (b) {
      if (b[0] >= from && b[0] < to) n += b[1];
    });
    return n;
  }

  // regroupDays replaces the list's (UTC) day headers with headers for the
  // viewer's days, cloned from the server's header markup.
  function regroupDays(list) {
    var headers = list.querySelectorAll("[data-history-day]");
    if (headers.length > 0) list._gsDayTemplate = headers[0].cloneNode(true);
    var tpl = list._gsDayTemplate;
    if (!tpl) return;
    headers.forEach(function (h) {
      h.remove();
    });
    var buckets = parseBuckets(list.getAttribute("data-history-buckets"));
    var one = list.getAttribute("data-history-noun-one") || "";
    var many = list.getAttribute("data-history-noun-many") || one;
    var now = new Date();
    var prev = "";
    list.querySelectorAll("[data-history-unit]").forEach(function (unit) {
      var at = new Date(unit.getAttribute("data-at"));
      if (isNaN(at.getTime())) return;
      var start = new Date(at.getFullYear(), at.getMonth(), at.getDate());
      var key = dayKey(start);
      if (key === prev) return;
      prev = key;
      var end = new Date(start.getFullYear(), start.getMonth(), start.getDate() + 1);
      var n = countBetween(buckets, start.getTime(), end.getTime());
      var labels = dayLabels(start, now);
      var h = tpl.cloneNode(true);
      h.querySelector("[data-history-day-label]").textContent = labels[0];
      h.querySelector("[data-history-day-date]").textContent = labels[1];
      h.querySelector("[data-history-day-summary]").textContent = n + " " + (n === 1 ? one : many);
      unit.parentNode.insertBefore(h, unit);
    });
  }

  function shortDate(d) {
    return d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  }

  // localizeAgo keeps a relative time's text (it reads the same in every
  // zone) and shows the full timestamp in the viewer's zone on hover.
  function localizeAgo(root) {
    root.querySelectorAll("time[data-history-ago]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (!isNaN(d.getTime())) el.title = fullStamp(d);
    });
  }

  function localizeStamps(root) {
    root.querySelectorAll("time[data-history-stamp]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (isNaN(d.getTime())) return;
      el.textContent = shortDate(d) + " " + pad(d.getHours()) + ":" + pad(d.getMinutes());
      el.title = fullStamp(d);
    });
  }

  function localizeDates(root) {
    root.querySelectorAll("time[data-history-date]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (!isNaN(d.getTime())) el.textContent = shortDate(d);
    });
  }

  // redrawStrip recounts the per-day bars for the viewer's 14 days ending
  // today (or the strip's offset in days before it) and points each bar at
  // its local day (the 24 hours from local midnight).
  function redrawStrip(strip) {
    var bars = strip.querySelectorAll("[data-history-bar]");
    if (bars.length === 0) return;
    var buckets = parseBuckets(strip.getAttribute("data-history-buckets"));
    var base = strip.getAttribute("data-history-strip-url") || "";
    var noun = strip.getAttribute("data-history-strip-noun") || "";
    var sel = Date.parse(strip.getAttribute("data-history-strip-day") || "");
    var offset = parseInt(strip.getAttribute("data-history-strip-offset") || "0", 10) || 0;
    var now = new Date();
    var days = [];
    var peak = 0;
    for (var i = 0; i < bars.length; i++) {
      var start = new Date(
        now.getFullYear(),
        now.getMonth(),
        now.getDate() - offset - (bars.length - 1 - i),
      );
      var end = new Date(start.getFullYear(), start.getMonth(), start.getDate() + 1);
      var n = countBetween(buckets, start.getTime(), end.getTime());
      peak = Math.max(peak, n);
      days.push([start, n]);
    }
    days.forEach(function (d, i) {
      var bar = bars[i];
      var start = d[0];
      var n = d[1];
      var selected = start.getTime() === sel;
      var title = shortDate(start) + " · " + n + " " + noun;
      bar.style.height = (peak > 0 && n > 0 ? Math.max(4, Math.floor((n * 56) / peak)) : 4) + "px";
      bar.title = title;
      var sr = bar.querySelector(".sr-only");
      if (sr) sr.textContent = title;
      bar.href = selected
        ? base
        : base +
          (base.indexOf("?") === -1 ? "?" : "&") +
          "day=" +
          encodeURIComponent(start.toISOString().replace(".000Z", "Z"));
      var state = "day";
      if (selected) state = "sel";
      else if (offset === 0 && i === bars.length - 1 && n > 0) state = "today";
      else if (n === 0) state = "zero";
      bar.setAttribute("data-state", state);
      if (selected) bar.setAttribute("aria-current", "true");
      else bar.removeAttribute("aria-current");
    });
    var from = strip.parentNode.querySelector("[data-history-strip-from]");
    if (from) from.textContent = shortDate(days[0][0]);
    var to = strip.parentNode.querySelector("[data-history-strip-to]");
    if (to && offset > 0) to.textContent = shortDate(days[days.length - 1][0]);
  }

  function localize() {
    localizeClocks(document);
    localizeDates(document);
    localizeStamps(document);
    localizeAgo(document);
    var list = document.getElementById("history-list");
    if (list) regroupDays(list);
    var strip = document.querySelector("[data-history-strip]");
    if (strip) redrawStrip(strip);
  }

  // revealAnchor handles a link to one review's row (#R12, the review
  // page's "See in history"): a row hidden in a collapsed land group opens
  // the group, and the row scrolls into view (:target highlights it).
  function revealAnchor() {
    var id = "";
    try {
      id = decodeURIComponent(window.location.hash.slice(1));
    } catch (e) {
      return;
    }
    var row = id ? document.getElementById(id) : null;
    if (!row || !row.hasAttribute("data-history-review")) return;
    var group = row.closest("[data-history-group]");
    if (group && row.hasAttribute("data-history-extra")) {
      group.setAttribute("data-open", "true");
      var more = group.querySelector("[data-history-more]");
      if (more) more.setAttribute("aria-expanded", "true");
    }
    row.scrollIntoView({ block: "center" });
  }

  localize();
  revealAnchor();
  document.addEventListener("htmx:afterSettle", localize);
  // htmx reads a boosted link's href when it first processes the link, which
  // on a swapped-in page is before redrawStrip points the bar at the
  // viewer's day; send the bar's current href instead.
  document.addEventListener("htmx:configRequest", function (evt) {
    var el = evt.detail && evt.detail.elt;
    if (el instanceof Element && el.hasAttribute("data-history-bar")) {
      evt.detail.path = el.getAttribute("href");
    }
  });

  function closeMenus(except) {
    document
      .querySelectorAll("details[data-history-chip][open], details[data-history-branch][open]")
      .forEach(function (d) {
        if (d !== except) d.removeAttribute("open");
      });
  }

  document.addEventListener("click", function (evt) {
    var target = evt.target;
    if (!(target instanceof Element)) return;
    closeMenus(target.closest("details[data-history-chip], details[data-history-branch]"));
    var more = target.closest("[data-history-more]");
    if (more) {
      evt.preventDefault();
      var group = document.getElementById(more.getAttribute("data-history-more"));
      if (!group) return;
      var open = group.getAttribute("data-open") !== "true";
      group.setAttribute("data-open", open ? "true" : "false");
      more.setAttribute("aria-expanded", open ? "true" : "false");
    }
  });

  // --- path: token in the filter box ---------------------------------------

  var pathTokenRe = /(^|\s)path:("[^"]*"|[^\s"]\S*)/;

  // convertPathToken moves a finished `path:` token out of the box into the
  // form's hidden path field and refreshes the list. force converts a token
  // still at the end of the box (Enter).
  function convertPathToken(input, force) {
    var v = input.value;
    var m = pathTokenRe.exec(v);
    if (!m) return false;
    var end = m.index + m[0].length;
    if (!force && end >= v.length) return false;
    var p = m[2].replace(/^"|"$/g, "").replace(/^\/+|\/+$/g, "");
    if (!p || !input.form) return false;
    input.value = (v.slice(0, m.index) + " " + v.slice(end)).replace(/\s+/g, " ").trim();
    var hidden = input.form.querySelector('input[type="hidden"][name="path"]');
    if (!hidden) {
      hidden = document.createElement("input");
      hidden.type = "hidden";
      hidden.name = "path";
      input.form.appendChild(hidden);
    }
    hidden.value = p;
    input.dispatchEvent(new Event("input", { bubbles: true }));
    return true;
  }

  document.addEventListener("input", function (evt) {
    var input = evt.target;
    if (input instanceof HTMLInputElement && input.hasAttribute("data-history-q")) {
      convertPathToken(input, false);
    }
  });

  // Registered ahead of the jump box's keys: an Enter that finishes a
  // path: token is not a jump.
  document.addEventListener("keydown", function (evt) {
    var input = evt.target;
    if (
      evt.key !== "Enter" ||
      !(input instanceof HTMLInputElement) ||
      !input.hasAttribute("data-history-q")
    )
      return;
    if (convertPathToken(input, true)) {
      evt.preventDefault();
      evt.stopImmediatePropagation();
    }
  });

  // --- Path chip picker ------------------------------------------------------

  document.addEventListener(
    "toggle",
    function (evt) {
      var picker = evt.target;
      if (
        !(picker instanceof HTMLDetailsElement) ||
        !picker.hasAttribute("data-history-path-picker") ||
        !picker.open
      )
        return;
      var input = picker.querySelector("[data-history-path-input]");
      if (input) input.focus();
    },
    true,
  );

  function movePathActive(list, step) {
    var items = Array.prototype.slice.call(list.querySelectorAll("[data-history-path-item]"));
    if (items.length === 0) return;
    var at = items.findIndex(function (el) {
      return el.hasAttribute("data-active");
    });
    var next = Math.min(items.length - 1, Math.max(0, at + step));
    items.forEach(function (el, i) {
      if (i === next) el.setAttribute("data-active", "");
      else el.removeAttribute("data-active");
    });
    items[next].scrollIntoView({ block: "nearest" });
  }

  document.addEventListener("keydown", function (evt) {
    var input = evt.target;
    if (!(input instanceof HTMLInputElement) || !input.hasAttribute("data-history-path-input"))
      return;
    var picker = input.closest("details");
    var list = picker && picker.querySelector("[data-history-path-list]");
    if (!picker || !list) return;
    if (evt.key === "Escape") {
      evt.preventDefault();
      picker.removeAttribute("open");
      var summary = picker.querySelector("summary");
      if (summary) summary.focus();
    } else if (evt.key === "ArrowDown" || evt.key === "ArrowUp") {
      evt.preventDefault();
      movePathActive(list, evt.key === "ArrowDown" ? 1 : -1);
    } else if (evt.key === "Enter") {
      evt.preventDefault();
      var item =
        list.querySelector("[data-history-path-item][data-active]") ||
        list.querySelector("[data-history-path-item]");
      if (item) item.click();
    }
  });

  function jumpBox() {
    var box = document.querySelector("[data-history-jump]");
    if (!box || box.classList.contains("hidden")) return null;
    return box;
  }

  function closeJump() {
    var box = document.querySelector("[data-history-jump]");
    if (box) box.classList.add("hidden");
  }

  function moveJump(box, step) {
    var items = Array.prototype.slice.call(box.querySelectorAll("[data-history-jump-item]"));
    if (items.length === 0) return;
    var at = items.findIndex(function (el) {
      return el.hasAttribute("data-active");
    });
    var next = Math.min(items.length - 1, Math.max(0, at + step));
    items.forEach(function (el, i) {
      if (i === next) {
        el.setAttribute("data-active", "");
        el.setAttribute("aria-selected", "true");
      } else {
        el.removeAttribute("data-active");
        el.setAttribute("aria-selected", "false");
      }
    });
  }

  document.addEventListener("keydown", function (evt) {
    var input = evt.target;
    if (!(input instanceof HTMLInputElement) || !input.hasAttribute("data-history-q")) return;
    var box = jumpBox();
    // Escape closes the dropdown; with it closed, Escape clears the query
    // (the input event refreshes the list).
    if (evt.key === "Escape") {
      evt.preventDefault();
      if (box) {
        closeJump();
      } else if (input.value !== "") {
        input.value = "";
        input.dispatchEvent(new Event("input", { bubbles: true }));
      }
      return;
    }
    if (!box) return;
    if (evt.key === "ArrowDown" || evt.key === "ArrowUp") {
      evt.preventDefault();
      moveJump(box, evt.key === "ArrowDown" ? 1 : -1);
      return;
    }
    if (evt.key !== "Enter") return;
    var item = box.querySelector("[data-history-jump-item][data-active]");
    if (!item) return;
    var link = evt.shiftKey ? item.querySelector("[data-history-jump-review-link]") : null;
    if (!link) link = item.querySelector("[data-history-jump-open]");
    if (!link) return;
    // Keep the form from submitting: Enter goes to the match instead.
    evt.preventDefault();
    link.click();
  });

  document.addEventListener("click", function (evt) {
    var target = evt.target;
    if (!(target instanceof Element)) return;
    if (!target.closest("[data-history-jump], [data-history-q]")) closeJump();
  });
})();
