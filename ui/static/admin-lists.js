// admin-lists.js: behavior for the admin lists (/admin/users,
// /admin/repos, /admin/feedback).
//
//   - A toolbar select marked data-admin-autosubmit submits its form on
//     change (the Apply button covers a browser without JS), and a toolbar
//     submit drops its empty fields from the URL.
//   - A click anywhere on a data-admin-row row follows the row's
//     data-admin-row-link, so the whole row is a target while the link stays
//     the real, focusable control. Clicks on other links or controls, and
//     clicks that end a text selection, are left alone; a modified or middle
//     click opens a new tab like the link itself would.
//   - On /admin/feedback, Respond opens the reply box under its report
//     (data-feedback-replying on the article, which the template's
//     group-data variants read) and focuses it; Cancel or Escape closes it.
//
// Served same-origin (CSP script-src 'self') and referenced only from those
// pages. Listeners are delegated on the document so they survive htmx
// boosted swaps; the guard makes a second load a no-op.
(function () {
  if (window.gitstackAdminLists) return;
  window.gitstackAdminLists = true;

  document.addEventListener("change", function (evt) {
    var sel = evt.target;
    if (!(sel instanceof HTMLSelectElement) || !sel.hasAttribute("data-admin-autosubmit")) return;
    var form = sel.form;
    if (!form) return;
    if (typeof form.requestSubmit === "function") {
      form.requestSubmit();
    } else {
      form.submit();
    }
  });

  // A toolbar submit leaves empty fields (a cleared search, "Any") out of
  // the URL, so it stays as short as the links the server renders. Capture
  // phase runs before htmx's boosted-form handler reads the values; the
  // fields come back on the next tick.
  document.addEventListener(
    "submit",
    function (evt) {
      var form = evt.target;
      if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-admin-toolbar")) return;
      var emptied = [];
      for (var i = 0; i < form.elements.length; i++) {
        var el = form.elements[i];
        if (el.name && !el.disabled && el.value === "") {
          el.disabled = true;
          emptied.push(el);
        }
      }
      setTimeout(function () {
        emptied.forEach(function (el) {
          el.disabled = false;
        });
      }, 0);
    },
    true,
  );

  // rowLink returns the primary link of the row a click landed on, or null
  // when the click belongs to something else.
  function rowLink(evt) {
    var target = evt.target;
    if (!(target instanceof Element)) return null;
    if (target.closest("a, button, input, select, textarea, label, summary")) return null;
    var row = target.closest("tr[data-admin-row]");
    if (!row) return null;
    var sel = window.getSelection && window.getSelection();
    if (sel && !sel.isCollapsed && row.contains(sel.anchorNode)) return null;
    return row.querySelector("a[data-admin-row-link]");
  }

  document.addEventListener("click", function (evt) {
    if (evt.defaultPrevented || evt.button !== 0) return;
    var link = rowLink(evt);
    if (!link) return;
    if (evt.metaKey || evt.ctrlKey || evt.shiftKey) {
      window.open(link.href, "_blank", "noopener");
      return;
    }
    // Clicking the link itself keeps htmx's boosted navigation.
    link.click();
  });

  document.addEventListener("click", function (evt) {
    var target = evt.target;
    if (!(target instanceof Element)) return;
    var open = target.closest("[data-feedback-reply-open]");
    var cancel = !open && target.closest("[data-feedback-reply-cancel]");
    if (!open && !cancel) return;
    var item = target.closest("[data-feedback-row]");
    if (!item) return;
    if (cancel) {
      closeReply(item);
      return;
    }
    item.setAttribute("data-feedback-replying", "");
    var box = item.querySelector("textarea[data-feedback-response]");
    if (box) {
      box.focus();
      box.setSelectionRange(box.value.length, box.value.length);
    }
  });

  document.addEventListener("keydown", function (evt) {
    if (evt.key !== "Escape") return;
    var box = evt.target;
    if (!(box instanceof HTMLTextAreaElement) || !box.hasAttribute("data-feedback-response")) return;
    var item = box.closest("[data-feedback-row]");
    if (item) closeReply(item);
  });

  // closeReply hides a report's reply box and puts focus back on Respond.
  function closeReply(item) {
    item.removeAttribute("data-feedback-replying");
    var btn = item.querySelector("[data-feedback-reply-open]");
    if (btn) btn.focus();
  }

  document.addEventListener("auxclick", function (evt) {
    if (evt.button !== 1) return;
    var link = rowLink(evt);
    if (link) window.open(link.href, "_blank", "noopener");
  });
})();
