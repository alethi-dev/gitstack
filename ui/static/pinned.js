// pinned.js: the dashboard's Customize popover for pinned repositories
// ([data-pin-picker], pinned.templ). The popover is a native <details>; its
// form lists every pinnable repo as a checkbox row, pinned ones first in pin
// order. This script keeps that list honest while the owner edits it:
//
//   - checking a row moves it to the end of the pinned rows, unchecking
//     returns it to its place among the rest;
//   - once the cap is reached, unchecked rows are disabled;
//   - the filter box hides rows whose name does not match;
//   - checked rows reorder by dragging, or with Alt+ArrowUp/Down on a
//     focused row's checkbox;
//   - Cancel, Escape, or closing the popover any other way (an outside
//     click, the button again) puts the saved list back.
//
// Save submits the checked ids in list order (htmx swaps the section).
// Served same-origin (CSP script-src 'self'); listeners are delegated from
// the document so a swapped-in section works with no rebinding, and the
// guard makes a second load (a boosted visit) a no-op.
(function () {
  if (window.gitstackPinned) return;
  window.gitstackPinned = true;

  var dragging = null;

  function closestIn(el, sel) {
    return el instanceof Element ? el.closest(sel) : null;
  }

  function rowsOf(form) {
    return Array.prototype.slice.call(form.querySelectorAll("[data-pin-row]"));
  }

  function boxOf(row) {
    return row.querySelector('input[type="checkbox"]');
  }

  function orderOf(row) {
    return parseInt(row.getAttribute("data-pin-order"), 10) || 0;
  }

  function capOf(form) {
    return parseInt(form.getAttribute("data-pin-max"), 10) || 6;
  }

  function divider(list) {
    var d = list.querySelector("[data-pin-divider]");
    if (!d) {
      d = document.createElement("li");
      d.className = "my-1 border-t border-console-line";
      d.setAttribute("role", "separator");
      d.setAttribute("data-pin-divider", "");
    }
    return d;
  }

  // update syncs everything derived from the checkboxes and the filter:
  // the count, the cap, which rows drag, which rows show.
  function update(form) {
    var rows = rowsOf(form);
    var on = 0;
    rows.forEach(function (r) {
      if (boxOf(r).checked) on++;
    });
    var cap = capOf(form);
    var filter = form.querySelector("[data-pin-filter]");
    var q = filter ? filter.value.trim().toLowerCase() : "";
    var shown = 0;
    rows.forEach(function (r) {
      var box = boxOf(r);
      box.disabled = !box.checked && on >= cap;
      r.setAttribute("draggable", box.checked ? "true" : "false");
      var match = !q || (r.getAttribute("data-pin-name") || "").toLowerCase().indexOf(q) !== -1;
      r.hidden = !match;
      if (match) shown++;
    });
    var list = form.querySelector("[data-pin-list]");
    var d = list && list.querySelector("[data-pin-divider]");
    if (d) d.hidden = !!q || on === 0 || on === rows.length;
    var none = form.querySelector("[data-pin-nomatch]");
    if (none) none.classList.toggle("hidden", shown > 0);
    var count = form.querySelector("[data-pin-count]");
    if (count) count.textContent = on + " of " + cap;
  }

  // arrange puts the checked rows first, in their current order, then the
  // divider, then the unchecked rows in their saved order.
  function arrange(form) {
    var list = form.querySelector("[data-pin-list]");
    if (!list) return;
    var end = list.querySelector("[data-pin-nomatch]");
    var rows = rowsOf(form);
    var on = rows.filter(function (r) {
      return boxOf(r).checked;
    });
    var off = rows
      .filter(function (r) {
        return !boxOf(r).checked;
      })
      .sort(function (a, b) {
        return orderOf(a) - orderOf(b);
      });
    var focused = document.activeElement;
    on.forEach(function (r) {
      list.insertBefore(r, end);
    });
    list.insertBefore(divider(list), end);
    off.forEach(function (r) {
      list.insertBefore(r, end);
    });
    if (focused instanceof HTMLElement && list.contains(focused) && document.activeElement !== focused) {
      focused.focus();
    }
    update(form);
  }

  // reset puts the saved list back: the checked state the page rendered,
  // the saved order, and an empty filter.
  function reset(form) {
    form.reset();
    var list = form.querySelector("[data-pin-list]");
    var end = list && list.querySelector("[data-pin-nomatch]");
    if (list) {
      rowsOf(form)
        .sort(function (a, b) {
          return orderOf(a) - orderOf(b);
        })
        .forEach(function (r) {
          list.insertBefore(r, end);
        });
    }
    arrange(form);
  }

  // close closes picker, discarding unsaved edits; focus returns to its
  // button when it was inside.
  function close(picker) {
    var hadFocus = picker.contains(document.activeElement);
    picker.removeAttribute("open");
    var form = picker.querySelector("[data-pin-form]");
    if (form) reset(form);
    var summary = picker.querySelector("summary");
    if (hadFocus && summary) summary.focus();
  }

  document.addEventListener("change", function (evt) {
    var form = closestIn(evt.target, "[data-pin-form]");
    if (form && evt.target.matches('input[type="checkbox"]')) arrange(form);
  });

  document.addEventListener("input", function (evt) {
    var form = closestIn(evt.target, "[data-pin-form]");
    if (form && evt.target.matches("[data-pin-filter]")) update(form);
  });

  document.addEventListener("click", function (evt) {
    var cancel = closestIn(evt.target, "[data-pin-cancel]");
    var picker = cancel && cancel.closest("[data-pin-picker]");
    if (picker) {
      evt.preventDefault();
      close(picker);
    }
  });

  // Opening focuses the filter; any close that did not go through close()
  // (an outside click, the button again) still discards the edits.
  document.addEventListener(
    "toggle",
    function (evt) {
      var picker = evt.target;
      if (!(picker instanceof Element) || !picker.matches("[data-pin-picker]")) return;
      var form = picker.querySelector("[data-pin-form]");
      if (!form) return;
      if (picker.open) {
        update(form);
        var filter = form.querySelector("[data-pin-filter]");
        if (filter) filter.focus();
      } else {
        reset(form);
      }
    },
    true,
  );

  // Escape closes the popover (capture phase, and only while one is open,
  // so page-level Escape handlers see every other Escape). Enter in the
  // filter must not submit the form. Alt+ArrowUp/Down moves a pinned row.
  document.addEventListener(
    "keydown",
    function (evt) {
      if (evt.key === "Escape") {
        var open = document.querySelector("[data-pin-picker][open]");
        if (!open) return;
        evt.preventDefault();
        evt.stopPropagation();
        close(open);
        return;
      }
      var form = closestIn(evt.target, "[data-pin-form]");
      if (!form) return;
      if (evt.key === "Enter" && evt.target.matches("[data-pin-filter]")) {
        evt.preventDefault();
        return;
      }
      if (!evt.altKey || (evt.key !== "ArrowUp" && evt.key !== "ArrowDown")) return;
      var row = closestIn(evt.target, "[data-pin-row]");
      if (!row || !boxOf(row).checked) return;
      evt.preventDefault();
      var pinned = rowsOf(form).filter(function (r) {
        return boxOf(r).checked;
      });
      var i = pinned.indexOf(row);
      var j = evt.key === "ArrowUp" ? i - 1 : i + 1;
      if (j < 0 || j >= pinned.length) return;
      var other = pinned[j];
      other.parentNode.insertBefore(row, evt.key === "ArrowUp" ? other : other.nextSibling);
      boxOf(row).focus();
      update(form);
    },
    true,
  );

  document.addEventListener("dragstart", function (evt) {
    var row = closestIn(evt.target, "[data-pin-row]");
    if (!row || row.getAttribute("draggable") !== "true") return;
    dragging = row;
    row.setAttribute("data-dragging", "");
    if (evt.dataTransfer) {
      evt.dataTransfer.effectAllowed = "move";
      evt.dataTransfer.setData("text/plain", row.getAttribute("data-pin-name") || "");
    }
  });

  document.addEventListener("dragover", function (evt) {
    if (!dragging) return;
    var row = closestIn(evt.target, "[data-pin-row]");
    if (!row || row.parentNode !== dragging.parentNode) return;
    evt.preventDefault();
    if (row === dragging || !boxOf(row).checked) return;
    var box = row.getBoundingClientRect();
    var after = evt.clientY > box.top + box.height / 2;
    row.parentNode.insertBefore(dragging, after ? row.nextSibling : row);
  });

  document.addEventListener("drop", function (evt) {
    if (dragging) evt.preventDefault();
  });

  document.addEventListener("dragend", function () {
    if (!dragging) return;
    var form = dragging.closest("[data-pin-form]");
    dragging.removeAttribute("data-dragging");
    dragging = null;
    if (form) update(form);
  });
})();
