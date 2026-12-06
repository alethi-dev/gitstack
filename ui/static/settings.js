// settings.js — behavior for the single /settings page (ui/views/settings.templ).
//
// Served same-origin (CSP script-src 'self') and referenced with a plain
// <script src> from the full-document page render. The sections' forms swap
// htmx fragments in and out, and those fragments carry no executable script,
// so everything here is a document-level delegated listener that survives
// any number of swaps. The page works without this file: the rail items are
// plain #anchor links.
(function () {
  if (window.gsSettingsBound) return;
  window.gsSettingsBound = true;

  // A section counts as "in view" once its top is within SPY_OFFSET px of
  // the scroller's top edge (the reading line). JUMP_OFFSET is the
  // breathing room left above a section heading after a jump, matching the
  // page's top padding.
  var SPY_OFFSET = 120;
  var JUMP_OFFSET = 32;
  // pin holds the section a jump (rail click, #hash link, back/forward)
  // targeted: {key, top, settled}. top is where the jump scrolls to. The
  // pinned item stays current while the scroller is on its way there and
  // while it sits there, so a short section near the bottom, which cannot
  // scroll up to the reading line, is not overruled by whatever the
  // position alone would pick. The pin lets go the first time the scroller
  // moves away from top after arriving (or after the reader took over a
  // smooth scroll midway).
  var pin = null;
  var spyQueued = false;

  function page() {
    return document.querySelector("[data-settings-page]");
  }
  function scroller() {
    return document.querySelector("[data-settings-scroller]");
  }
  function narrow() {
    return window.matchMedia("(max-width: 819.98px)").matches;
  }
  // stickyOffset is the height of the chip row pinned to the top of the
  // scroller on narrow screens; the wide rail sits beside the content and
  // covers nothing.
  function stickyOffset() {
    var rail = document.querySelector("[data-settings-rail]");
    return rail && narrow() ? rail.offsetHeight : 0;
  }

  function setActive(key) {
    var current = null;
    document.querySelectorAll("[data-settings-rail-item]").forEach(function (a) {
      if (a.getAttribute("data-settings-rail-item") === key) {
        a.setAttribute("aria-current", "location");
        current = a;
      } else {
        a.removeAttribute("aria-current");
      }
    });
    // Keep the active chip visible in the narrow chip row. Only the row's
    // own horizontal scroll moves; scrollIntoView would also scroll the page.
    var rail = document.querySelector("[data-settings-rail]");
    if (current && rail && narrow()) {
      // The sticky rail is the chips' offsetParent, so offsetLeft is
      // already measured from the row's own left edge.
      var left = current.offsetLeft;
      if (
        left < rail.scrollLeft ||
        left + current.offsetWidth > rail.scrollLeft + rail.clientWidth
      ) {
        rail.scrollLeft = Math.max(0, left - 16);
      }
    }
  }

  // holdPin reports whether the pinned jump still decides the current item,
  // dropping the pin once the reader has scrolled away from it.
  function holdPin(sc) {
    if (!pin) return false;
    if (Math.abs(sc.scrollTop - pin.top) <= 2) {
      pin.settled = true;
      return true;
    }
    if (!pin.settled) return true; // a smooth scroll still on its way
    pin = null;
    return false;
  }

  function spy() {
    spyQueued = false;
    var pg = page();
    var sc = scroller();
    if (!pg || !sc) return;
    if (holdPin(sc)) {
      setActive(pin.key);
      return;
    }
    var sections = pg.querySelectorAll("[data-settings-section]");
    if (!sections.length) return;
    var top = sc.getBoundingClientRect().top + stickyOffset();
    // Sections near the end may be too short to ever reach the reading
    // line. Over the last stretch of scrolling, slide the line down so each
    // of them gets a turn in page order, arriving at the last section's
    // heading exactly at the bottom of the page.
    // left is the scroll distance still to go; within a few px of the
    // bottom counts as there.
    var line = SPY_OFFSET;
    var left = Math.max(0, sc.scrollHeight - sc.clientHeight - sc.scrollTop);
    var lastAtBottom = sections[sections.length - 1].getBoundingClientRect().top - top - left;
    if (left <= 4) left = 0;
    var span = lastAtBottom - SPY_OFFSET;
    if (span > 0 && left < span) line += span - left;
    var cur = sections[0].id;
    for (var i = 0; i < sections.length; i++) {
      if (sections[i].getBoundingClientRect().top - top <= line + 1) cur = sections[i].id;
    }
    setActive(cur);
  }
  function queueSpy() {
    if (spyQueued) return;
    spyQueued = true;
    window.requestAnimationFrame(spy);
  }

  // jump scrolls the section keyed key to the top of the scroller (or as
  // far as the page goes) and pins it as the current item. Returns false
  // when the page is not the settings page (the caller then leaves the
  // native anchor navigation alone).
  function jump(key, smooth) {
    var sc = scroller();
    var el = document.getElementById(key);
    if (!sc || !el || !el.hasAttribute("data-settings-section")) return false;
    var y =
      sc.scrollTop +
      el.getBoundingClientRect().top -
      sc.getBoundingClientRect().top -
      stickyOffset() -
      JUMP_OFFSET;
    y = Math.round(Math.min(Math.max(0, y), sc.scrollHeight - sc.clientHeight));
    var reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    pin = { key: key, top: y, settled: false };
    sc.scrollTo({ top: y, behavior: smooth && !reduce ? "smooth" : "auto" });
    setActive(key);
    return true;
  }

  // The reader taking over a smooth scroll midway (wheel, touch, a scroll
  // key, the scrollbar) settles the pin, so the next move releases it
  // instead of waiting for an arrival that will never come.
  function takeOver(evt) {
    if (!pin || pin.settled) return;
    if (evt.target instanceof Element && evt.target.closest("[data-settings-scroller]")) {
      pin.settled = true;
    }
  }
  document.addEventListener("wheel", takeOver, { capture: true, passive: true });
  document.addEventListener("touchstart", takeOver, { capture: true, passive: true });
  document.addEventListener("pointerdown", takeOver, true);
  document.addEventListener(
    "keydown",
    function (evt) {
      if (/^(Arrow(Up|Down)|Page(Up|Down)|Home|End| )$/.test(evt.key)) takeOver(evt);
    },
    true,
  );

  document.addEventListener("click", function (evt) {
    if (evt.defaultPrevented || evt.button !== 0) return;
    if (evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.altKey) return;
    var item = evt.target.closest("[data-settings-rail-item]");
    if (!item) return;
    var key = item.getAttribute("data-settings-rail-item");
    if (jump(key, true)) {
      evt.preventDefault();
      history.replaceState(history.state, "", "#" + key);
    }
  });

  // Scroll events do not bubble; listen in the capture phase so the one
  // listener hears the page's scroller whenever it exists.
  document.addEventListener(
    "scroll",
    function (evt) {
      if (evt.target instanceof Element && evt.target.matches("[data-settings-scroller]"))
        queueSpy();
    },
    true,
  );
  window.addEventListener("resize", queueSpy);
  // A fragment swap can change section heights and re-renders rail items
  // out of band (without aria-current); re-derive the current one.
  document.addEventListener("htmx:afterSettle", queueSpy);

  // --- Post to GitHub as me ---------------------------------------------------
  // The switch's look is CSS off aria-checked. Flip it optimistically, save,
  // and flip it back (with the inline error) if the save does not stick.
  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.content : "";
  }
  function setRailStatus(key, status, tone) {
    var item = document.getElementById("settings-rail-" + key);
    if (!item || !status) return;
    item.setAttribute("title", item.getAttribute("data-settings-rail-label") + ": " + status);
    var text = item.querySelector("[data-settings-rail-text]");
    if (text) text.textContent = status;
    item.querySelectorAll("[data-tone]").forEach(function (dot) {
      dot.setAttribute("data-tone", tone);
    });
  }
  function togglePostAsSelf(sw) {
    if (sw.disabled || sw.getAttribute("aria-busy") === "true") return;
    var err = document.querySelector("[data-post-as-self-error]");
    var enabled = sw.getAttribute("aria-checked") !== "true";
    var revert = function () {
      sw.setAttribute("aria-checked", enabled ? "false" : "true");
      sw.removeAttribute("aria-busy");
      if (err) err.hidden = false;
    };
    if (err) err.hidden = true;
    sw.setAttribute("aria-checked", enabled ? "true" : "false");
    sw.setAttribute("aria-busy", "true");
    fetch("/api/v1/me/post-as-self", {
      method: "PUT",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
      body: JSON.stringify({ enabled: enabled }),
    })
      .then(function (res) {
        if (res.ok) {
          sw.removeAttribute("aria-busy");
          var on = enabled ? "on" : "off";
          setRailStatus(
            "account",
            sw.getAttribute("data-rail-" + on + "-status"),
            sw.getAttribute("data-rail-" + on + "-tone"),
          );
          return;
        }
        return res
          .json()
          .catch(function () {
            return {};
          })
          .then(function (j) {
            var e = j && j.error ? j.error : {};
            // Enabling needs a connected GitHub identity; the API hands back
            // the connect flow to send the browser through.
            if (e.code === "github_user_auth_required" && e.details && e.details.auth_url) {
              window.location = e.details.auth_url;
              return;
            }
            revert();
          });
      })
      .catch(revert);
  }
  // Issue email: the switch puts the setting and keeps its place, or says
  // it couldn't under the row.
  document.addEventListener("click", function (evt) {
    var sw = evt.target.closest("[data-issue-email]");
    if (!sw || sw.getAttribute("aria-busy") === "true") return;
    evt.preventDefault();
    var err = document.querySelector("[data-issue-email-error]");
    var enabled = sw.getAttribute("aria-checked") !== "true";
    if (err) err.hidden = true;
    sw.setAttribute("aria-checked", enabled ? "true" : "false");
    sw.setAttribute("aria-busy", "true");
    var revert = function () {
      sw.setAttribute("aria-checked", enabled ? "false" : "true");
      sw.removeAttribute("aria-busy");
      if (err) err.hidden = false;
    };
    fetch("/api/v1/me/issue-email", {
      method: "PUT",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
      body: JSON.stringify({ enabled: enabled }),
    })
      .then(function (res) {
        if (res.ok) {
          sw.removeAttribute("aria-busy");
        } else {
          revert();
        }
      })
      .catch(revert);
  });
  document.addEventListener("click", function (evt) {
    var sw = evt.target.closest("[data-post-as-self]");
    if (sw) {
      evt.preventDefault();
      togglePostAsSelf(sw);
    }
  });

  // --- Inline confirm ---------------------------------------------------------
  // A destructive button ([data-settings-confirm-open]) never posts. It
  // swaps its strip ([data-settings-confirm-base]) for the confirm strip
  // beside it ([data-settings-confirm]), whose own button posts; Cancel or
  // Escape swaps back. Focus follows the swap so keyboard users land on the
  // choice they are being asked to make.
  function showConfirm(scope, open) {
    var base = scope.querySelector("[data-settings-confirm-base]");
    var panel = scope.querySelector("[data-settings-confirm]");
    if (!base || !panel) return;
    base.hidden = open;
    panel.hidden = !open;
    var focus = open
      ? panel.querySelector("[data-settings-confirm-cancel]")
      : base.querySelector("[data-settings-confirm-open]");
    if (focus) focus.focus();
  }
  document.addEventListener("click", function (evt) {
    var btn = evt.target.closest("[data-settings-confirm-open], [data-settings-confirm-cancel]");
    var scope = btn ? btn.closest("[data-settings-confirm-scope]") : null;
    if (!scope) return;
    evt.preventDefault();
    var open = btn.hasAttribute("data-settings-confirm-open");
    if (open) {
      var err = scope.querySelector("[data-settings-confirm-error]");
      if (err) err.hidden = true;
    }
    showConfirm(scope, open);
  });
  document.addEventListener("keydown", function (evt) {
    if (evt.key !== "Escape" || !(evt.target instanceof Element)) return;
    var panel = evt.target.closest("[data-settings-confirm]");
    if (panel && !panel.hidden) showConfirm(panel.closest("[data-settings-confirm-scope]"), false);
  });
  // A confirmed request that never got an answer (network down, server
  // error) leaves the row in place: put the row back and say so inline, on
  // its [data-settings-confirm-error] line. The shell's global toast still
  // fires as well.
  function revokeFailed(evt) {
    var elt = evt.detail && evt.detail.elt;
    var scope = elt && elt.closest ? elt.closest("[data-settings-confirm-scope]") : null;
    var err = scope ? scope.querySelector("[data-settings-confirm-error]") : null;
    if (!err) return;
    showConfirm(scope, false);
    err.hidden = false;
  }
  document.addEventListener("htmx:responseError", revokeFailed);
  document.addEventListener("htmx:sendError", revokeFailed);

  // --- Instant role save ------------------------------------------------------
  // A role select ([data-role-form]) posts as soon as it changes; the server
  // answers with the whole section, re-rendered with a "Saved" mark or the
  // inline error on that row. A request that never got an answer leaves the
  // old section in place, so put the select back to the role it last saved
  // and say so on the row.
  function roleSaveFailed(evt) {
    var elt = evt.detail && evt.detail.elt;
    var form = elt && elt.closest ? elt.closest("[data-role-form]") : null;
    if (!form) return;
    var select = form.querySelector("select[name=role]");
    if (select && select.hasAttribute("data-saved-role")) {
      select.value = select.getAttribute("data-saved-role");
    }
    var row = form.closest("[data-settings-confirm-scope]") || form.parentNode;
    var status = row ? row.querySelector("[data-role-status]") : null;
    if (status) {
      status.textContent = "Couldn't save. Try again.";
      status.setAttribute("data-state", "error");
    }
  }
  document.addEventListener("htmx:responseError", roleSaveFailed);
  document.addEventListener("htmx:sendError", roleSaveFailed);

  // --- List filter ------------------------------------------------------------
  // A filter field ([data-settings-filter]) narrows the rows of the list it
  // names (data-settings-filter-list, an element id) to those whose
  // data-settings-filter-key contains the typed text. Rows are only hidden,
  // never removed, so nothing a form posts is lost.
  function applyFilter(input) {
    var list = document.getElementById(input.getAttribute("data-settings-filter-list"));
    if (!list) return;
    var q = input.value.trim().toLowerCase().replace(/^@/, "");
    var shown = 0;
    list.querySelectorAll("[data-settings-filter-key]").forEach(function (row) {
      var match = !q || row.getAttribute("data-settings-filter-key").indexOf(q) !== -1;
      row.hidden = !match;
      if (match) shown++;
    });
    var empty = list.querySelector("[data-settings-filter-empty]");
    if (empty) empty.hidden = shown > 0;
  }
  document.addEventListener("input", function (evt) {
    if (evt.target instanceof Element && evt.target.matches("[data-settings-filter]")) {
      applyFilter(evt.target);
    }
  });
  // A section swap re-renders the rows unfiltered; keep the reader's filter.
  document.addEventListener("htmx:afterSettle", function () {
    document.querySelectorAll("[data-settings-filter]").forEach(function (input) {
      if (input.value) applyFilter(input);
    });
  });

  // --- Builders ---------------------------------------------------------------
  // The add form's Kind segments show that kind's fields and timeout and
  // set the others aside (hidden and disabled, so they do not post). The
  // server renders the chosen kind's fields shown, so the form works
  // without this file for the kind it opens on.
  function showBuilderKind(form) {
    var picked = form.querySelector("[data-builder-kind]:checked");
    if (!picked) return;
    form.querySelectorAll("[data-builder-kind-fields]").forEach(function (group) {
      var on = group.getAttribute("data-builder-kind-fields") === picked.value;
      group.hidden = !on;
      group.querySelectorAll("input").forEach(function (input) {
        input.disabled = !on;
      });
    });
  }
  document.addEventListener("change", function (evt) {
    if (!(evt.target instanceof Element) || !evt.target.matches("[data-builder-kind]")) return;
    var form = evt.target.closest("[data-builders-add-form]");
    if (form) showBuilderKind(form);
  });
  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) return;
    // Cancel closes the add form; Done puts away what an add showed once.
    var cancel = evt.target.closest("[data-builders-add-cancel]");
    if (cancel) {
      var add = cancel.closest("[data-builders-add]");
      if (add) add.open = false;
      return;
    }
    var done = evt.target.closest("[data-builder-created-done]");
    if (done) {
      var panel = done.closest("[data-builder-created]");
      if (panel) panel.remove();
      return;
    }
    // Removing a builder main's policy.star asks for asks first, naming
    // those checks; one it does not use goes at once.
    var remove = evt.target.closest("[data-builder-remove]");
    var message = remove ? remove.getAttribute("data-builder-remove-message") : "";
    if (!remove || !message || typeof window.gsConfirm !== "function") return;
    evt.preventDefault();
    window
      .gsConfirm({
        title: "Remove " + remove.getAttribute("data-builder-remove") + "?",
        message: message,
        confirmLabel: "Remove builder",
        danger: true,
      })
      .then(function (ok) {
        var form = remove.closest("form");
        if (ok && form) form.requestSubmit();
      });
  });

  // --- Starting policies ------------------------------------------------------
  // Picking a starting policy shows the script it opens.
  document.addEventListener("change", function (evt) {
    if (!(evt.target instanceof Element) || !evt.target.matches("[data-policy-starter]")) return;
    var form = evt.target.closest("[data-policy-starters]");
    if (!form) return;
    form.querySelectorAll("[data-policy-starter-preview]").forEach(function (preview) {
      preview.hidden = preview.getAttribute("data-policy-starter-preview") !== evt.target.value;
    });
  });

  // --- Commit identity ----------------------------------------------------------
  // The author line and the email's tag follow the form as it changes, and
  // a "Saved" from the last save goes once the form differs from it. An
  // empty name previews the default, the field's placeholder.
  function commitPreview(form) {
    var name = form.querySelector("[data-commit-name]");
    var email = form.querySelector("[data-commit-email]");
    var preview = form.querySelector("[data-commit-preview]");
    if (!name || !email || !preview) return;
    var who = name.value.trim().replace(/\s+/g, " ") || name.placeholder;
    preview.textContent = who + " <" + email.value + ">";
    var opt = email.options[email.selectedIndex];
    var kind = form.querySelector("[data-commit-kind]");
    if (kind && opt) kind.textContent = opt.getAttribute("data-kind") || "";
    var saved = form.querySelector("[data-commit-saved]");
    if (saved) saved.remove();
  }
  ["input", "change"].forEach(function (type) {
    document.addEventListener(type, function (evt) {
      var form = evt.target.closest && evt.target.closest("[data-settings-commit]");
      if (form) commitPreview(form);
    });
  });

  // A #section link followed on this page (the navbar's account menu, the
  // search bar's Go to) and back/forward between such entries change only
  // the hash. Jump there and pin it, as on a fresh load: the browser's own
  // fragment scroll does not reach the settings scroller reliably, and
  // position alone can pick the wrong item for a section near the bottom.
  window.addEventListener("hashchange", function () {
    var key = window.location.hash.slice(1);
    if (key) jump(key, false);
  });

  function init() {
    var key = window.location.hash.slice(1);
    if (!key || !jump(key, false)) spy();
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
  window.addEventListener("pageshow", queueSpy);
})();
