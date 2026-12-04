// dashboard-cards.js: the stack cards on the dashboard's Reviews rows
// (views.DashboardReviews, ui/views/dashboard_reviews.templ).
//
// A row's card opens next to where the viewer is looking, not beside the
// table:
//
//   - Pointer: resting on a row's stack title or chip for DELAY ms opens the
//     card at the pointer, OFFSET px below and to its right, flipped above
//     or to the left when it would leave the viewport. It stays put after
//     it opens (it does not follow the mouse) and stays open while the
//     pointer is anywhere in the row or on the card, which is the row's
//     child, so its links are clickable; it closes GRACE ms after the
//     pointer leaves both, which lets the pointer cross the gap.
//   - Keyboard: focusing the title (a keyboard focus, :focus-visible) opens
//     it at once under the title link, and it stays open while focus is in
//     the row. The card comes last in the row, so Tab reaches its links
//     after the row's own; a closed card is invisible, so Tab skips it.
//   - Escape closes it until the pointer or focus leaves the row. Scrolling
//     or resizing closes it, since it is fixed to the viewport.
//   - Touch pointers and the one-column layout (where the slot is
//     display:none) never open a card.
//
// The card's content arrives lazily (the region's one stack-cards fetch,
// filled out of band), so an open card is placed again once it lands.
//
// Served same-origin (CSP script-src 'self') and referenced from the
// dashboard and org home pages. Listeners are delegated on the document, so
// they survive htmx swaps of the Reviews region; the guard makes a second
// load (a boosted visit) a no-op.
(function () {
  if (window.gitstackDashboardCards) return;

  var DELAY = 300;
  var OFFSET = 12;
  var FOCUS_GAP = 6;
  var GRACE = 150;
  var MARGIN = 8;
  var ROW = "[data-dashboard-review]";
  var TRIGGER = "[data-dashboard-review-title]";
  var SLOT = '[data-testid="dashboard-stack-card"]';

  // place returns the card's viewport position for a w x h card anchored
  // at the rect a ({left, right, top, bottom}), gap px away: below and to
  // the right of it, flipped to the left or above where the card would
  // cross the viewport's edge (less MARGIN), then clamped inside.
  function place(a, w, h, vw, vh, gapX, gapY) {
    var left = a.right + gapX;
    if (left + w > vw - MARGIN) left = a.left - gapX - w;
    var top = a.bottom + gapY;
    if (top + h > vh - MARGIN) top = a.top - gapY - h;
    left = Math.max(MARGIN, Math.min(left, vw - MARGIN - w));
    top = Math.max(MARGIN, Math.min(top, vh - MARGIN - h));
    return { left: Math.round(left), top: Math.round(top) };
  }

  var open = null; // { row, slot, anchor, gapX, gapY, by: "pointer"|"focus" }
  var pending = null; // { row, trigger, x, y, timer }
  var closeTimer = 0;
  var dismissed = null; // the row Escape closed

  function element(t) {
    return t && t.nodeType === 1 ? t : t && t.parentElement;
  }

  // slotOf is the row's card slot when the card can open: present, laid
  // out (the one-column layout hides it), and the row's own.
  function slotOf(row) {
    var slot = row && row.querySelector(SLOT);
    if (!slot || slot.closest(ROW) !== row) return null;
    if (window.getComputedStyle(slot).display === "none") return null;
    return slot;
  }

  function position() {
    if (!open) return;
    var r = open.slot.getBoundingClientRect();
    var de = document.documentElement;
    var p = place(
      open.anchor,
      r.width,
      r.height,
      de.clientWidth || window.innerWidth,
      de.clientHeight || window.innerHeight,
      open.gapX,
      open.gapY,
    );
    open.slot.style.left = p.left + "px";
    open.slot.style.top = p.top + "px";
  }

  function cancelPending() {
    if (pending) clearTimeout(pending.timer);
    pending = null;
  }

  function cancelClose() {
    clearTimeout(closeTimer);
    closeTimer = 0;
  }

  function hide() {
    cancelClose();
    if (!open) return;
    open.slot.removeAttribute("data-open");
    open = null;
  }

  function show(row, anchor, gapX, gapY, by) {
    cancelPending();
    cancelClose();
    if (open && open.row !== row) hide();
    var slot = slotOf(row);
    if (!slot) return;
    open = { row: row, slot: slot, anchor: anchor, gapX: gapX, gapY: gapY, by: by };
    position();
    slot.setAttribute("data-open", "");
  }

  function scheduleClose() {
    cancelClose();
    closeTimer = setTimeout(hide, GRACE);
  }

  function keyboardFocus(el) {
    try {
      return el.matches(":focus-visible");
    } catch (e) {
      return true;
    }
  }

  document.addEventListener("pointerover", function (e) {
    if (e.pointerType === "touch") return;
    var t = element(e.target);
    if (!t) return;
    if (open && open.row.contains(t)) cancelClose();
    var trigger = t.closest(TRIGGER);
    var row = trigger && trigger.closest(ROW);
    if (!row || row === dismissed || (open && open.row === row)) return;
    if (pending && pending.trigger === trigger) return;
    if (!slotOf(row)) return;
    cancelPending();
    pending = { row: row, trigger: trigger, x: e.clientX, y: e.clientY, timer: 0 };
    var p = pending;
    p.timer = setTimeout(function () {
      if (pending !== p || !p.row.isConnected) return;
      show(p.row, { left: p.x, right: p.x, top: p.y, bottom: p.y }, OFFSET, OFFSET, "pointer");
    }, DELAY);
  });

  // While the open delay runs, the card goes where the pointer is when it
  // opens; after that it stays put.
  document.addEventListener(
    "pointermove",
    function (e) {
      if (pending && pending.trigger.contains(element(e.target))) {
        pending.x = e.clientX;
        pending.y = e.clientY;
      }
    },
    { passive: true },
  );

  document.addEventListener("pointerout", function (e) {
    if (e.pointerType === "touch") return;
    var to = element(e.relatedTarget);
    if (pending && !(to && pending.trigger.contains(to))) cancelPending();
    if (dismissed && !(to && dismissed.contains(to))) dismissed = null;
    if (open && open.by === "pointer" && !(to && open.row.contains(to))) scheduleClose();
  });

  document.addEventListener("focusin", function (e) {
    var t = element(e.target);
    if (!t) return;
    if (open && !open.row.contains(t)) hide();
    if (open) {
      cancelClose();
      return;
    }
    var trigger = t.closest(TRIGGER);
    var row = trigger && trigger.closest(ROW);
    if (!row || row === dismissed || !keyboardFocus(trigger)) return;
    var r = trigger.getBoundingClientRect();
    var x = r.left + Math.min(16, r.width / 2);
    show(row, { left: x, right: x, top: r.top, bottom: r.bottom }, 0, FOCUS_GAP, "focus");
  });

  document.addEventListener("focusout", function (e) {
    var to = element(e.relatedTarget);
    if (dismissed && !(to && dismissed.contains(to))) dismissed = null;
    if (open && open.by === "focus" && !(to && open.row.contains(to))) hide();
  });

  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape" || !open) return;
    dismissed = open.row;
    hide();
  });

  function dismissAll() {
    cancelPending();
    hide();
  }
  window.addEventListener("scroll", dismissAll, { capture: true, passive: true });
  window.addEventListener("resize", dismissAll);

  // The card's content lands after the slot opened (the lazy fetch), or a
  // swap replaced the region: place the card again, or forget it.
  function refresh() {
    if (open && !open.slot.isConnected) open = null;
    if (pending && !pending.row.isConnected) cancelPending();
    position();
  }
  document.addEventListener("htmx:oobAfterSwap", refresh);
  document.addEventListener("htmx:afterSettle", refresh);

  window.gitstackDashboardCards = { place: place };
})();
