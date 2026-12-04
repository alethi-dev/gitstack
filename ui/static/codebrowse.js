// codebrowse.js: the code browser's source-view behavior (tree.templ,
// blob.templ): the enclosing-scope bar pinned over the top of the source,
// the outline rail's marker for the section in view, instant line jumps,
// selecting lines (click or drag the line numbers), click-a-name
// references and its hover card, and back/forward over the jump history.
//
// Served same-origin (CSP script-src 'self') and referenced from the
// code-browse shell outside #cb-pane, so it loads once per full page and
// scoped pane swaps never re-run it; the guard makes a second load (a
// boosted full-body swap) a no-op. Everything is a document-level listener
// keyed off data-* hooks, so it keeps working across any number of swaps.
// The page works without this file: the bar, the References tab and the
// back/forward buttons just stay hidden.
(function () {
  if (window.gsCodeBrowseBound) return;
  window.gsCodeBrowseBound = true;

  // Per-scroller state, rebuilt lazily whenever a swap brings a new
  // scroller or a resize invalidates the line metrics.
  var states = new WeakMap();
  var generation = 0;
  var pending = null;

  // parseScopes turns "12-40,15-20" into an innermost-scope index per line:
  // inner[n] is the index into ranges of the smallest block holding line n,
  // or -1. The server sorts ranges by start line, outer first on a tie, so
  // painting them in order leaves each line owned by its innermost block.
  function parseScopes(raw, lineCount) {
    var ranges = [];
    raw.split(",").forEach(function (part) {
      var dash = part.indexOf("-");
      var start = parseInt(part.slice(0, dash), 10);
      var end = parseInt(part.slice(dash + 1), 10);
      if (start > 0 && end > start) {
        ranges.push({ start: start, end: Math.min(end, lineCount) });
      }
    });
    var inner = new Int32Array(lineCount + 2).fill(-1);
    ranges.forEach(function (r, i) {
      for (var n = r.start; n <= r.end; n++) inner[n] = i;
    });
    return { ranges: ranges, inner: inner };
  }

  function stateFor(scroller) {
    var st = states.get(scroller);
    if (st && st.generation === generation) return st;
    var lines = scroller.querySelectorAll(".lntd:last-child .line");
    if (!lines.length) return null;
    var box = scroller.getBoundingClientRect();
    var first = lines[0].getBoundingClientRect();
    var lineH = lines.length > 1 ? lines[1].getBoundingClientRect().top - first.top : first.height;
    if (!(lineH > 0)) return null;
    st = {
      generation: generation,
      lines: lines,
      lineH: lineH,
      // Content y of line 1's top edge, independent of the scroll offset.
      firstTop: first.top - box.top + scroller.scrollTop,
      scopes: null,
      bar: null,
      shown: -1,
    };
    var raw = scroller.getAttribute("data-cb-scopes") || "";
    var bar = scroller.parentElement.querySelector("[data-cb-scope-bar]");
    if (raw && bar) {
      st.scopes = parseScopes(raw, lines.length);
      st.bar = bar;
    }
    var rail = scroller.closest("#cb-pane");
    var outline = rail ? rail.querySelector("[data-cb-outline]") : null;
    if (outline) {
      st.outline = outline;
      st.entries = Array.prototype.slice.call(outline.querySelectorAll("[data-cb-outline-line]"));
      st.entryLines = st.entries.map(function (a) {
        return parseInt(a.getAttribute("data-cb-outline-line"), 10);
      });
      st.active = null;
    }
    states.set(scroller, st);
    return st;
  }

  // lineAt maps a content y offset to its 1-based line, clamped.
  function lineAt(st, y) {
    var n = Math.floor((y - st.firstTop) / st.lineH) + 1;
    return Math.max(1, Math.min(st.lines.length, n));
  }

  // fillBar copies the scope's first line (its highlighted tokens) into the
  // bar, minus the indentation and the line's trailing newline.
  function fillBar(st, range) {
    var code = st.bar.querySelector("[data-cb-scope-code]");
    var src = st.lines[range.start - 1];
    var copy = (src.querySelector(".cl") || src).cloneNode(true);
    var texts = [];
    var walker = document.createTreeWalker(copy, NodeFilter.SHOW_TEXT);
    for (var node = walker.nextNode(); node; node = walker.nextNode()) texts.push(node);
    for (var i = 0; i < texts.length; i++) {
      texts[i].nodeValue = texts[i].nodeValue.replace(/^\s+/, "");
      if (texts[i].nodeValue) break;
    }
    for (var j = texts.length - 1; j >= 0; j--) {
      texts[j].nodeValue = texts[j].nodeValue.replace(/\s+$/, "");
      if (texts[j].nodeValue) break;
    }
    code.replaceChildren.apply(code, Array.prototype.slice.call(copy.childNodes));
    st.bar.querySelector("[data-cb-scope-line]").textContent = "L" + range.start;
    st.bar.setAttribute("href", "#L" + range.start);
    st.bar.setAttribute("title", "Jump to line " + range.start);
  }

  // updateBar shows the innermost scope enclosing the line at the bar's
  // bottom edge, once that scope's own first line has scrolled up under
  // the bar. As the scope's last line reaches the bar, the bar slides up
  // with it rather than covering the next scope's opening lines.
  function updateBar(scroller, st) {
    if (!st.scopes) return;
    var barH = st.bar.offsetHeight || 30;
    var top = scroller.scrollTop;
    var line = lineAt(st, top + barH - 1);
    var idx = st.scopes.inner[line];
    var range = idx >= 0 ? st.scopes.ranges[idx] : null;
    // lineAt clamps to the last line, so in the blank space past the end of
    // the file the scope that holds it still answers: once that scope's
    // last line is above the source's top edge, there is nothing to name
    // (and sliding the bar up after it would carry it out over the header).
    var endBottom = range ? st.firstTop + range.end * st.lineH - top : 0;
    if (!range || range.start >= line || endBottom <= 0) {
      if (st.shown !== -1) {
        st.bar.hidden = true;
        st.shown = -1;
      }
      return;
    }
    if (st.shown !== idx) {
      fillBar(st, range);
      st.shown = idx;
    }
    var shift = Math.min(0, endBottom - barH);
    st.bar.style.transform = shift ? "translateY(" + shift + "px)" : "";
    st.bar.hidden = false;
  }

  // SPY_OFFSET is the reading line for the outline, measured from the
  // scroller's top: just under the scope bar, and inside a line that a
  // #L<n> jump lands at (the line anchors' scroll-margin-top is 44px), so
  // clicking an outline entry marks that same entry.
  var SPY_OFFSET = 50;

  // updateOutline marks the last declaration at or above the reading line
  // as the section in view, and keeps it visible in the rail.
  function updateOutline(scroller, st) {
    if (!st.entries || !st.entries.length) return;
    var line = lineAt(st, scroller.scrollTop + SPY_OFFSET);
    var lo = 0;
    var hi = st.entryLines.length - 1;
    var found = -1;
    while (lo <= hi) {
      var mid = (lo + hi) >> 1;
      if (st.entryLines[mid] <= line) {
        found = mid;
        lo = mid + 1;
      } else {
        hi = mid - 1;
      }
    }
    var next = found >= 0 ? st.entries[found] : null;
    if (next === st.active) return;
    if (st.active) st.active.removeAttribute("aria-current");
    st.active = next;
    if (!next) return;
    next.setAttribute("aria-current", "location");
    // Scroll only the rail (scrollIntoView would also move the page's
    // other scroll containers).
    var box = st.outline.getBoundingClientRect();
    var r = next.getBoundingClientRect();
    if (r.top < box.top) {
      st.outline.scrollTop += r.top - box.top - 8;
    } else if (r.bottom > box.bottom) {
      st.outline.scrollTop += r.bottom - box.bottom + 8;
    }
  }

  function update(scroller) {
    var st = stateFor(scroller);
    if (!st) return;
    updateBar(scroller, st);
    updateOutline(scroller, st);
  }

  function schedule(scroller) {
    if (pending) return;
    pending = scroller;
    requestAnimationFrame(function () {
      var s = pending;
      pending = null;
      if (s.isConnected) update(s);
    });
  }

  function currentScroller() {
    return document.querySelector("#cb-pane [data-cb-scroll]");
  }

  // Element scroll events do not bubble, so listen in the capture phase.
  document.addEventListener(
    "scroll",
    function (evt) {
      var t = evt.target;
      if (t instanceof Element && t.hasAttribute("data-cb-scroll")) schedule(t);
    },
    true,
  );
  window.addEventListener("resize", function () {
    generation++;
    var s = currentScroller();
    if (s) schedule(s);
  });
  // Outline entries, the scope bar and same-file references jump straight
  // to their line. The hash still changes (history entry, :target tint),
  // but the scroll is set here, instantly, so no browser animates a long
  // file's worth of scrolling or leaves the line short of the top.
  var JUMP_MARGIN = 44; // the #L<n> anchors' scroll-margin-top (repo.css)
  function jumpToLine(line) {
    var scroller = currentScroller();
    if (!scroller || !document.getElementById("L" + line)) return false;
    var hash = lineLink(scroller, line, line);
    if (window.location.hash !== hash) {
      rememberScroll();
      // The new entry is stamped by the popstate the hash change fires.
      window.location.hash = hash;
    }
    return scrollToLine(scroller, line);
  }
  // scrollToLine puts a line at the top of the source, under the scope bar.
  function scrollToLine(scroller, line) {
    var target = document.getElementById("L" + line);
    if (!target) return false;
    var top = target.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
    scroller.scrollTo({ top: scroller.scrollTop + top - JUMP_MARGIN, behavior: "instant" });
    return true;
  }
  function plainClick(evt) {
    return (
      !evt.defaultPrevented &&
      evt.button === 0 &&
      !evt.metaKey &&
      !evt.ctrlKey &&
      !evt.shiftKey &&
      !evt.altKey
    );
  }
  document.addEventListener("click", function (evt) {
    if (!plainClick(evt)) return;
    var link =
      evt.target instanceof Element
        ? evt.target.closest("[data-cb-outline-line], [data-cb-scope-bar], [data-cb-ref-line]")
        : null;
    if (!link) return;
    var m = /^#L(\d+)$/.exec(link.getAttribute("href") || "");
    if (!m) return;
    if (jumpToLine(parseInt(m[1], 10))) evt.preventDefault();
  });

  // ---- Line selection --------------------------------------------------
  // #L<n> selects one line and #L<a>-L<b> a range (GitHub's form, so the
  // same links work in both places). A selected line carries is-line-sel on
  // its number and on its code: the two are cells of separate columns, so
  // one band across the row needs both (CSS :target reaches only one).
  // Pressing a line number selects that line, dragging up or down the
  // source from there selects a range, and shift-click extends from the
  // line first pressed. Clicking the one selected line again, or Escape,
  // clears the selection. Every change replaces the URL's hash in place (no
  // history entry, no scroll), so the address bar and the header's
  // permalink button always link to exactly what is marked.
  //
  // On a page reached by branch, the hash also names the commit its line
  // numbers count on (#L10-L14@<commit>), so the link survives the branch
  // moving on: opened on another commit, the page asks the line map
  // endpoint (handlers_linemap.go) where those lines are now and selects
  // them there, or keeps the link's own numbers if they changed. The link
  // holds line numbers and a commit id only, never anything of the file.
  var LINE_HASH = /^#L(\d+)(?:-L?(\d+))?(?:@([0-9a-f]{7,40}))?$/;
  var LINK_COMMIT = 12; // how much of the commit id a link carries
  var MAP_TIMEOUT = 4000; // ms to wait for the line map before giving up
  var mapping = null; // the hash a line map request is answering
  var NUM_SEL = ".c__blob-source .lntd:first-child .lnt";
  var EDGE = 32; // how close to the scroller's edge a drag starts scrolling
  var sel = null; // {scroller, start, end, anchor}
  var drag = null; // {scroller, y, y0, moved, clear, raf}
  var dragged = false; // a press just made the selection; its click is spent
  var lineCells = new WeakMap();

  function parseLineHash(hash) {
    var m = LINE_HASH.exec(hash || "");
    if (!m) return null;
    var a = parseInt(m[1], 10);
    var b = m[2] ? parseInt(m[2], 10) : a;
    if (!(a > 0 && b > 0)) return null;
    return { start: Math.min(a, b), end: Math.max(a, b), commit: m[3] || "" };
  }

  // lineLink is the hash for start..end on scroller's page: the commit it
  // shows rides along unless the page's address already pins that commit.
  function lineLink(scroller, start, end) {
    var hash = "#L" + start + (end > start ? "-L" + end : "");
    var sha = scroller.getAttribute("data-cb-line-sha") || "";
    if (sha && window.location.pathname.indexOf("/" + sha + "/") < 0) {
      hash += "@" + sha.slice(0, LINK_COMMIT);
    }
    return hash;
  }

  function cellsFor(scroller) {
    var c = lineCells.get(scroller);
    if (!c) {
      c = {
        nums: scroller.querySelectorAll(NUM_SEL),
        code: scroller.querySelectorAll(".c__blob-source .lntd:last-child .line"),
      };
      lineCells.set(scroller, c);
    }
    return c;
  }

  function markRange(s, on) {
    var c = cellsFor(s.scroller);
    for (var i = s.start - 1; i < s.end; i++) {
      if (c.nums[i]) c.nums[i].classList.toggle("is-line-sel", on);
      if (c.code[i]) c.code[i].classList.toggle("is-line-sel", on);
    }
  }

  // selectLines marks start..end (clamped to the file) on scroller, or
  // clears the selection when start is 0.
  function selectLines(scroller, start, end, anchor) {
    var count = scroller ? cellsFor(scroller).nums.length : 0;
    if (start > count) start = 0;
    end = Math.min(end, count);
    if (sel && sel.scroller === scroller && sel.start === start && sel.end === end) {
      sel.anchor = anchor;
      return;
    }
    if (sel && sel.scroller.isConnected) markRange(sel, false);
    showStale(null);
    sel = start > 0 ? { scroller: scroller, start: start, end: end, anchor: anchor } : null;
    if (sel) markRange(sel, true);
    labelPermalink();
  }

  function selectionHash() {
    return sel ? lineLink(sel.scroller, sel.start, sel.end) : "";
  }

  function commitSelection() {
    var hash = selectionHash();
    if (window.location.hash === hash) return;
    try {
      history.replaceState(
        history.state,
        "",
        window.location.pathname + window.location.search + hash,
      );
    } catch (e) {
      // A state object the browser cannot clone: leave the URL alone.
    }
  }

  // labelPermalink names the selection in the header permalink button's
  // title and label (the link it copies carries the page's line hash). Its
  // size stays put: a wider button can wrap the header onto another row
  // and shift the source under a pointer that is selecting lines.
  function labelPermalink() {
    var btn = document.querySelector("#cb-pane [data-cb-permalink]");
    if (!btn) return;
    if (!btn.hasAttribute("data-cb-title")) btn.setAttribute("data-cb-title", btn.title);
    var s = sel && sel.scroller.isConnected ? sel : null;
    var what = !s ? "" : s.end > s.start ? "lines " + s.start + "-" + s.end : "line " + s.start;
    btn.title = s
      ? "Copy permalink to " + what + " (pinned to this commit)"
      : btn.getAttribute("data-cb-title");
    btn.setAttribute("aria-label", s ? "Copy permalink to " + what : "Copy permalink");
    // The lines the copied link selects: these, which a changed link's
    // address does not name.
    btn.setAttribute("data-copy-hash", s ? "#L" + s.start + (s.end > s.start ? "-L" + s.end : "") : "");
  }

  // applyLineHash marks what the URL's hash selects on the current page.
  // A plain #L<n> has an element the browser scrolls to itself; a range or
  // a commit-carrying hash does not, so scroll brings its first line up
  // here. A hash made on another commit is first mapped to this one.
  function applyLineHash(scroll) {
    var scroller = currentScroller();
    var hash = window.location.hash;
    var r = parseLineHash(hash);
    if (!scroller) {
      sel = null;
      return;
    }
    var sha = scroller.getAttribute("data-cb-line-sha") || "";
    var url = scroller.getAttribute("data-cb-line-map");
    if (r && r.commit && sha && url && sha.indexOf(r.commit) !== 0) {
      if (mapping === hash) return;
      mapping = hash;
      selectLines(scroller, 0, 0, 0);
      mapLines(scroller, url, sha, r, function (found) {
        // A newer lookup, selection or page has taken over meanwhile.
        if (mapping !== hash) return;
        mapping = null;
        if (window.location.hash !== hash || !scroller.isConnected) return;
        var to = found || r;
        selectLines(scroller, to.start, to.end, to.start);
        // Found: the address now names the lines on this commit. Changed:
        // the page selects where their code is now, if anywhere, while the
        // address keeps the link as it was shared, and the notice marks
        // what changed and offers the lines on the link's commit.
        if (found && !found.changed) commitSelection();
        else if (found !== null) showStale(scroller, r, found || null);
        scrollToLine(scroller, to.start);
      });
      return;
    }
    mapping = null;
    selectLines(scroller, r ? r.start : 0, r ? r.end : 0, r ? r.start : 0);
    if (scroll && sel && (sel.end > sel.start || r.commit)) scrollToLine(scroller, sel.start);
    // A plain #L link (a reference or search result) gains this page's
    // commit, so the address bar links to lines that follow.
    if (sel && !r.commit) commitSelection();
  }

  var changedMarks = []; // the line cells showStale marked changed

  // showStale shows the stale-link notice for r's lines, linked to them on
  // r.commit. When the page found where their code is now (at, selected),
  // it marks at.changed, the lines there that are not r's lines unchanged,
  // and counts them. A null scroller hides the notice and the marks.
  function showStale(scroller, r, at) {
    for (var i = 0; i < changedMarks.length; i++) changedMarks[i].classList.remove("is-line-changed");
    changedMarks = [];
    var note = document.querySelector("#cb-pane [data-cb-line-stale]");
    if (!note) return;
    var link = note.querySelector("[data-cb-line-stale-link]");
    var text = note.querySelector("[data-cb-line-stale-text]");
    var base = scroller ? scroller.getAttribute("data-cb-line-blob") : "";
    var path = scroller ? scroller.getAttribute("data-cb-line-path") || "" : "";
    if (!scroller || !base || !link || !text) {
      note.hidden = true;
      return;
    }
    link.setAttribute(
      "href",
      base +
        r.commit +
        "/" +
        path.split("/").map(encodeURIComponent).join("/") +
        "#L" +
        r.start +
        (r.end > r.start ? "-L" + r.end : ""),
    );
    var changed = (at && at.changed) || [];
    var c = cellsFor(scroller);
    for (var k = 0; k < changed.length; k++) {
      var cells = [c.nums[changed[k] - 1], c.code[changed[k] - 1]];
      for (var m = 0; m < cells.length; m++) {
        if (!cells[m]) continue;
        cells[m].classList.add("is-line-changed");
        changedMarks.push(cells[m]);
      }
    }
    var size = at ? at.end - at.start + 1 : 0;
    text.textContent =
      changed.length && size > 1
        ? changed.length + " of " + size + " lines changed since this link was made."
        : size === 1
          ? "This line changed since this link was made."
          : "These lines changed since this link was made.";
    note.hidden = false;
  }

  document.addEventListener("click", function (evt) {
    var close = evt.target instanceof Element && evt.target.closest("[data-cb-line-stale-close]");
    if (close) showStale(null);
  });

  // mapLines asks where r's lines, counted on r.commit, are on sha, and
  // calls done with {start, end} when they are there unchanged; {start,
  // end, changed} when their code is there edited, changed listing the new
  // lines; false when they are gone; or null when the answer does not come.
  function mapLines(scroller, url, sha, r, done) {
    var path = scroller.getAttribute("data-cb-line-path") || "";
    var ctl = typeof AbortController === "function" ? new AbortController() : null;
    var timer = setTimeout(function () {
      if (ctl) ctl.abort();
    }, MAP_TIMEOUT);
    fetch(
      url +
        "?rev=" +
        encodeURIComponent(sha) +
        "&from=" +
        encodeURIComponent(r.commit) +
        "&path=" +
        encodeURIComponent(path) +
        "&start=" +
        r.start +
        "&end=" +
        r.end,
      { credentials: "same-origin", signal: ctl ? ctl.signal : undefined },
    )
      .then(function (res) {
        return res.ok ? res.json() : null;
      })
      .then(function (body) {
        if (!body) return done(null);
        if (!(body.start > 0 && body.end >= body.start)) return done(false);
        var at = { start: body.start, end: body.end };
        if (!body.found) at.changed = Array.isArray(body.changed) ? body.changed : [];
        done(at);
      })
      .catch(function () {
        done(null);
      })
      .finally(function () {
        clearTimeout(timer);
      });
  }

  // lineAtY is the line under a viewport y, clamped to the file.
  function lineAtY(scroller, y) {
    var nums = cellsFor(scroller).nums;
    var first = nums[0].getBoundingClientRect();
    var h = nums.length > 1 ? nums[1].getBoundingClientRect().top - first.top : first.height;
    if (!(h > 0)) return 1;
    return Math.max(1, Math.min(nums.length, Math.floor((y - first.top) / h) + 1));
  }

  function dragTo() {
    var line = lineAtY(drag.scroller, drag.y);
    var a = sel ? sel.anchor : line;
    selectLines(drag.scroller, Math.min(a, line), Math.max(a, line), a);
  }

  // dragScroll scrolls the source while the pointer is held past its top
  // (below the scope bar) or bottom edge, faster the further past it is.
  // Only once the pointer has moved: pressing a line near an edge (or the
  // page shifting under a still pointer) must not scroll on its own.
  function dragScroll() {
    if (!drag) return;
    if (!drag.moved) {
      drag.raf = requestAnimationFrame(dragScroll);
      return;
    }
    var box = drag.scroller.getBoundingClientRect();
    var top = box.top + JUMP_MARGIN;
    var step = 0;
    if (drag.y < top) step = -Math.min(40, (top - drag.y) / 3 + 2);
    else if (drag.y > box.bottom - EDGE) step = Math.min(40, (drag.y - box.bottom + EDGE) / 3 + 2);
    if (step) {
      drag.scroller.scrollTop += step;
      dragTo();
    }
    drag.raf = requestAnimationFrame(dragScroll);
  }

  // isOnlyLine says whether line is the whole of the current selection.
  function isOnlyLine(scroller, line) {
    return !!sel && sel.scroller === scroller && sel.start === line && sel.end === line;
  }

  function endDrag() {
    if (!drag) return;
    cancelAnimationFrame(drag.raf);
    document.documentElement.classList.remove("c__cb-line-dragging");
    // A press on the one selected line that never moved clears it.
    if (drag.clear && !drag.moved) selectLines(drag.scroller, 0, 0, 0);
    drag = null;
    dragged = true;
    commitSelection();
  }

  document.addEventListener("pointerdown", function (evt) {
    // A tap selects through the click below, and a touch drag scrolls.
    if (evt.button !== 0 || evt.metaKey || evt.ctrlKey || evt.altKey) return;
    dragged = false;
    if (evt.pointerType === "touch") return;
    var num = evt.target instanceof Element ? evt.target.closest(NUM_SEL) : null;
    var scroller = num ? num.closest("#cb-pane [data-cb-scroll]") : null;
    if (!scroller) return;
    // No text selection and no focus ring on the number's link.
    evt.preventDefault();
    var line = lineAtY(scroller, evt.clientY);
    var clear = !evt.shiftKey && isOnlyLine(scroller, line);
    if (!(evt.shiftKey && sel && sel.scroller === scroller))
      selectLines(scroller, line, line, line);
    drag = {
      scroller: scroller,
      y: evt.clientY,
      y0: evt.clientY,
      moved: false,
      clear: clear,
      raf: 0,
    };
    dragTo();
    document.documentElement.classList.add("c__cb-line-dragging");
    drag.raf = requestAnimationFrame(dragScroll);
  });
  document.addEventListener("pointermove", function (evt) {
    if (!drag) return;
    drag.y = evt.clientY;
    if (Math.abs(drag.y - drag.y0) > 3) drag.moved = true;
    if (drag.moved) dragTo();
  });
  document.addEventListener("pointerup", endDrag);
  document.addEventListener("pointercancel", endDrag);

  // The number's own link would jump to its line; the press already
  // selected it. A tap, or Enter on a focused number, selects here.
  document.addEventListener("click", function (evt) {
    var num = evt.target instanceof Element ? evt.target.closest(NUM_SEL) : null;
    var scroller = num ? num.closest("#cb-pane [data-cb-scroll]") : null;
    if (!scroller || evt.button !== 0 || evt.metaKey || evt.ctrlKey || evt.altKey) {
      dragged = false;
      return;
    }
    evt.preventDefault();
    if (dragged) {
      dragged = false;
      return;
    }
    var line = Array.prototype.indexOf.call(cellsFor(scroller).nums, num) + 1;
    if (line < 1) return;
    if (!evt.shiftKey && isOnlyLine(scroller, line)) {
      selectLines(scroller, 0, 0, 0);
    } else {
      var a = evt.shiftKey && sel && sel.scroller === scroller ? sel.anchor : line;
      selectLines(scroller, Math.min(a, line), Math.max(a, line), a);
    }
    commitSelection();
  });

  // Escape clears the selection, unless it has something nearer to close
  // first: a field being typed in, an open menu, or the References panel
  // (its own Escape handler below).
  document.addEventListener("keydown", function (evt) {
    if (evt.key !== "Escape" || !sel || current) return;
    var t = evt.target;
    if (t instanceof Element && t.closest("input, textarea, select, [contenteditable]")) return;
    if (document.querySelector("details[data-console-menu][open], dialog[open]")) return;
    if (!sel.scroller.isConnected) return;
    selectLines(sel.scroller, 0, 0, 0);
    commitSelection();
  });

  window.addEventListener("hashchange", function () {
    applyLineHash(true);
  });
  document.addEventListener("htmx:afterSettle", function (evt) {
    if (evt.detail.target && evt.detail.target.id === "cb-pane") applyLineHash(true);
  });
  document.addEventListener("htmx:historyRestore", function () {
    applyLineHash(false);
  });
  requestAnimationFrame(function () {
    applyLineHash(true);
  });

  // ---- References ------------------------------------------------------
  // Clicking a name in the source opens the rail's References tab: the
  // name's definitions and uses across the repo at the page's commit, from
  // GET /{ns}/{repo}/-/references (a whole-word name match, not semantic
  // analysis, which the panel's footer says). Cmd/Ctrl-click jumps straight
  // to the first definition. Only identifier-like text is clickable: the
  // word under the pointer comes from the text node itself, and a word
  // inside a keyword, string, comment, number, operator or punctuation
  // token (tree-sitter ts-* or Chroma classes) is skipped. Everything the
  // panel shows from a file is set as text, never parsed as markup.

  var WORD_CHAR = /[\p{L}\p{N}_]/u;
  var IDENT = /^[\p{L}_][\p{L}\p{N}_]*$/u;
  var NOT_A_NAME =
    /(^|\s)(ts-(keyword|string|comment|number|operator|punctuation)|k[cdnprt]?|s[12abcdehirsx]?|dl|c[hms1p]?|cpf|m[bfhio]?|il|ow?|p)(\s|$)/;
  var MAX_MARKS = 5000;
  var CAN_HIGHLIGHT =
    typeof CSS !== "undefined" && !!CSS.highlights && typeof window.Highlight === "function";
  var IS_MAC = /mac|iphone|ipad/i.test(
    (navigator.userAgentData && navigator.userAgentData.platform) || navigator.platform || "",
  );

  // refsFor reads the lookup context off the current page's scroller;
  // null on pages without the rail (directories, prose, images).
  function refsFor(scroller) {
    if (!scroller || !scroller.hasAttribute("data-cb-refs-url")) return null;
    var pane = scroller.closest("#cb-pane");
    var rail = pane ? pane.querySelector("[data-cb-rail]") : null;
    if (!rail) return null;
    return {
      scroller: scroller,
      rail: rail,
      url: scroller.getAttribute("data-cb-refs-url"),
      sha: scroller.getAttribute("data-cb-sha") || "",
      path: scroller.getAttribute("data-cb-path") || "",
      blobHref: scroller.getAttribute("data-cb-blob-href") || "",
    };
  }

  function caretAt(x, y) {
    if (document.caretPositionFromPoint) {
      var p = document.caretPositionFromPoint(x, y);
      return p ? { node: p.offsetNode, offset: p.offset } : null;
    }
    if (document.caretRangeFromPoint) {
      var r = document.caretRangeFromPoint(x, y);
      return r ? { node: r.startContainer, offset: r.startOffset } : null;
    }
    return null;
  }

  // wordAt returns the name under the pointer, {name, range, node, lineEl},
  // or null when the pointer is not over an identifier in the source
  // column. Where and how it sits in its line (line, how) come from
  // siteOf, which only a hover that settles or a click needs.
  function wordAt(evt) {
    var t = evt.target;
    if (!(t instanceof Element)) return null;
    var lineEl = t.closest(".lntd:last-child .line");
    if (!lineEl || !lineEl.closest("#cb-pane [data-cb-scroll][data-cb-refs-url]")) return null;
    var c = caretAt(evt.clientX, evt.clientY);
    if (!c || !c.node || c.node.nodeType !== 3 || !lineEl.contains(c.node)) return null;
    var text = c.node.nodeValue;
    var s = c.offset;
    var e = c.offset;
    while (s > 0 && WORD_CHAR.test(text[s - 1])) s--;
    while (e < text.length && WORD_CHAR.test(text[e])) e++;
    if (s === e) return null;
    var name = text.slice(s, e);
    if (!IDENT.test(name)) return null;
    var range = document.createRange();
    range.setStart(c.node, s);
    range.setEnd(c.node, e);
    // The caret snaps to the nearest offset, so a pointer in the blank
    // space past a line's end still lands on its last word: require the
    // pointer to be over the word itself.
    var box = range.getBoundingClientRect();
    if (
      evt.clientX < box.left ||
      evt.clientX > box.right ||
      evt.clientY < box.top ||
      evt.clientY > box.bottom
    ) {
      return null;
    }
    for (var el = c.node.parentElement; el && el !== lineEl; el = el.parentElement) {
      if (NOT_A_NAME.test(el.className)) return null;
    }
    return { name: name, range: range, node: c.node, start: s, end: e, lineEl: lineEl };
  }

  // sameWord reports whether two wordAt results are the same spot.
  function sameWord(a, b) {
    return !!a && !!b && a.node === b.node && a.start === b.start && a.end === b.end;
  }

  // siteOf says where w sits (its 1-based line) and how it is used
  // ({member, call, qual}), computed once per word.
  function siteOf(w) {
    if (w.site) return w.site;
    var lineEl = w.lineEl;
    var line = Array.prototype.indexOf.call(lineEl.parentElement.children, lineEl) + 1;
    // A member access (x.name, x->name, X::name, x?.name) resolves to a
    // field or method rather than a local.
    var before = document.createRange();
    before.setStart(lineEl, 0);
    before.setEnd(w.node, w.start);
    var lead = before.toString();
    var member = /(?:\.|->|::)\s*$/.test(lead);
    // The value or package before the dot (x in x.name), and whether the
    // name is called: the server matches the definition's shape to both.
    var q = member ? /([\p{L}_$][\p{L}\p{N}_$]*)\s*(?:\?\.|\.|->|::)\s*$/u.exec(lead) : null;
    var after = document.createRange();
    after.setStart(w.node, w.end);
    after.setEndAfter(lineEl.lastChild || lineEl);
    var call = /^\s*(?:<[^<>()]*>)?\s*\(/.test(after.toString());
    w.site = { line: line, how: { member: member, call: call, qual: q ? q[1] : "" } };
    return w.site;
  }

  function setHighlight(key, ranges) {
    if (!CAN_HIGHLIGHT) return;
    if (!ranges || !ranges.length) {
      CSS.highlights.delete(key);
      return;
    }
    var hl = new window.Highlight();
    ranges.forEach(function (r) {
      hl.add(r);
    });
    CSS.highlights.set(key, hl);
  }

  // markName highlights every whole-word occurrence of name in the source,
  // plus the clicked one more strongly.
  function markName(scroller, name, clicked) {
    if (!CAN_HIGHLIGHT) return;
    var code = scroller.querySelector(".lntd:last-child code");
    var ranges = [];
    if (code && name) {
      var re = new RegExp("(?<![\\p{L}\\p{N}_])" + name + "(?![\\p{L}\\p{N}_])", "gu");
      var walker = document.createTreeWalker(code, NodeFilter.SHOW_TEXT);
      for (var n = walker.nextNode(); n && ranges.length < MAX_MARKS; n = walker.nextNode()) {
        if (n.nodeValue.indexOf(name) === -1) continue;
        re.lastIndex = 0;
        for (var m = re.exec(n.nodeValue); m; m = re.exec(n.nodeValue)) {
          var r = document.createRange();
          r.setStart(n, m.index);
          r.setEnd(n, m.index + name.length);
          ranges.push(r);
        }
      }
    }
    setHighlight("cb-ref", ranges);
    setHighlight("cb-ref-sel", clicked ? [clicked] : null);
  }

  function clearMarks() {
    setHighlight("cb-ref", null);
    setHighlight("cb-ref-sel", null);
  }

  // The pointer over a name gets an underline and a pointer cursor. A
  // frame whose word is the one already underlined changes nothing.
  var hot = null;
  var hotFrame = 0;
  var lastMove = null;
  function updateHot() {
    hotFrame = 0;
    var evt = lastMove;
    var w = evt ? wordAt(evt) : null;
    if (w ? sameWord(w, hot) : !hot) return;
    var scroller = currentScroller();
    if (scroller) scroller.toggleAttribute("data-cb-hot", !!w);
    setHighlight("cb-ref-hover", w ? [w.range] : null);
    hot = w;
    onHover(w);
  }
  document.addEventListener("mousemove", function (evt) {
    // Off the source, with nothing underlined, there is nothing to do:
    // the common case on every page but a file's.
    if (!hot && !(evt.target instanceof Element && evt.target.closest("[data-cb-scroll]"))) return;
    lastMove = evt;
    if (!hotFrame) hotFrame = requestAnimationFrame(updateHot);
  });

  // Lookups cache per (commit, name, path, site), the REFS_CACHE_MAX most
  // recently used; failures are not cached. The line stays in the key: the
  // server resolves a name at its line (a local there, or the enclosing
  // function's parameter), so the same name on another line can answer
  // differently.
  var REFS_CACHE_MAX = 64;
  var refsCache = new Map();

  function cachedRefs(key) {
    var entry = refsCache.get(key);
    if (!entry) return null;
    refsCache.delete(key);
    refsCache.set(key, entry);
    return entry;
  }

  function dropRefs(entry) {
    if (refsCache.get(entry.key) === entry) refsCache.delete(entry.key);
  }

  // abortRefs cancels a hover's lookup that nothing else waits on.
  function abortRefs(entry) {
    if (entry.pinned || entry.done) return;
    dropRefs(entry);
    entry.ctl.abort();
  }

  // line and how ({member, call, qual}) say where and how the name was
  // clicked, so the server resolves it there (a local, a field or method,
  // a package-qualified name) and splits the best match from the other
  // same-named definitions; line 0 asks for the plain name match.
  // defsOnly (the hover card) asks for syntax tokens on the definitions
  // alone, which is cheaper on a first lookup; a panel reuses a finished
  // full answer, and a card reuses either.
  function fetchRefs(ctx, name, line, how, defsOnly) {
    return fetchRefsEntry(ctx, name, line, how, defsOnly, false).p;
  }

  // fetchRefsEntry is fetchRefs' cache entry: {key, p, ctl, done, pinned}.
  // A lookup only a hover asked for (fromHover) stays abortable until
  // another caller waits on it too.
  function fetchRefsEntry(ctx, name, line, how, defsOnly, fromHover) {
    how = how || {};
    var base = [
      ctx.sha,
      name,
      ctx.path,
      line || 0,
      how.member ? 1 : 0,
      how.call ? 1 : 0,
      how.qual || "",
    ].join("\n");
    var key = defsOnly ? base + "\ndefs" : base;
    var hit = (defsOnly && cachedRefs(base)) || cachedRefs(key);
    if (hit) {
      if (!fromHover) hit.pinned = true;
      return hit;
    }
    var url =
      ctx.url +
      "?rev=" +
      encodeURIComponent(ctx.sha) +
      "&name=" +
      encodeURIComponent(name) +
      "&path=" +
      encodeURIComponent(ctx.path) +
      (defsOnly ? "&tokens=defs" : "&tokens=1") +
      (line ? "&line=" + line : "") +
      (how.member ? "&member=1" : "") +
      (how.call ? "&call=1" : "") +
      (how.qual ? "&qual=" + encodeURIComponent(how.qual) : "");
    var entry = { key: key, p: null, ctl: new AbortController(), done: false, pinned: !fromHover };
    entry.p = fetch(url, {
      headers: { Accept: "application/json" },
      credentials: "same-origin",
      signal: entry.ctl.signal,
    })
      .then(function (res) {
        if (res.ok) {
          return res.json().then(function (data) {
            return { ok: true, data: data };
          });
        }
        dropRefs(entry);
        return { ok: false, status: res.status };
      })
      .catch(function () {
        dropRefs(entry);
        return { ok: false, status: 0 };
      })
      .then(function (res) {
        entry.done = true;
        return res;
      });
    refsCache.set(key, entry);
    if (refsCache.size > REFS_CACHE_MAX) refsCache.delete(refsCache.keys().next().value);
    return entry;
  }

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  function plural(n, one, many) {
    return n + " " + (n === 1 ? one : many);
  }

  // usesLabel counts the uses, "1000+ uses" when the search stopped at
  // its cap.
  function usesLabel(d) {
    var uses = d.truncated ? d.useCount + "+ uses" : plural(d.useCount, "use", "uses");
    return uses + " in " + plural(d.fileCount, "file", "files");
  }

  // charIndex converts a UTF-8 byte offset into text to a string index.
  function charIndex(text, byteOff) {
    var bytes = 0;
    for (var i = 0; i < text.length; i++) {
      if (bytes >= byteOff) return i;
      var c = text.charCodeAt(i);
      if (c < 0x80) bytes += 1;
      else if (c < 0x800) bytes += 2;
      else if (c >= 0xd800 && c <= 0xdbff) {
        bytes += 4;
        i++;
      } else bytes += 3;
    }
    return text.length;
  }

  // codeText renders a result line: the text with its leading indentation
  // dropped, colored by its syntax tokens (the server's [class, text]
  // runs; a class outside the highlighter's names is dropped), and each
  // match marked on top. Everything is text nodes. The line is a flex row
  // (c__cb-line) whose text sits in a rest span that ellipsizes on the
  // right. When the first match sits far along, the text up to just before
  // it goes in a lead span ahead of the rest, which gives up its width
  // first and ellipsizes on the left, so the match stays in a narrow rail
  // and the whole line shows again once the rail is wide enough.
  var LEAD_ROOM = 24;
  var TOKEN_CLASS = /^(ts-[a-z-]+|[a-z]{1,3}[0-9]?)$/;
  function codeText(cls, m) {
    var text = m.text || "";
    var marks = (m.ranges || []).map(function (r) {
      return [charIndex(text, r[0]), charIndex(text, r[1])];
    });
    // Runs of [class, start, end] over text, in string indexes.
    var runs = [];
    var spelled = 0;
    (m.tokens || []).forEach(function (t) {
      var v = typeof t[1] === "string" ? t[1] : "";
      var c = typeof t[0] === "string" && TOKEN_CLASS.test(t[0]) ? t[0] : "";
      runs.push([c, spelled, spelled + v.length]);
      spelled += v.length;
    });
    if (spelled !== text.length) runs = [["", 0, text.length]];
    var at = text.length - text.replace(/^\s+/, "").length;
    var out = el("span", cls + " c__cb-line chroma");
    var rest = el("span", "c__cb-line-rest");
    // lead holds text before split; split is at when there is no lead.
    var lead = null;
    var split = at;
    if (marks.length && marks[0][0] - at > LEAD_ROOM) {
      split = marks[0][0] - Math.floor(LEAD_ROOM / 2);
      var box = el("span", "c__cb-line-lead");
      lead = el("span", "c__cb-line-lead-text");
      box.appendChild(lead);
      out.appendChild(box);
    }
    out.appendChild(rest);
    // Cut points: every run and mark edge past at, and the split.
    var cuts = [at, split, text.length];
    runs.forEach(function (r) {
      cuts.push(r[1], r[2]);
    });
    marks.forEach(function (r) {
      cuts.push(r[0], r[1]);
    });
    cuts = cuts
      .filter(function (x) {
        return x >= at && x <= text.length;
      })
      .sort(function (x, y) {
        return x - y;
      });
    var mark = null;
    var markEnd = -1;
    for (var i = 0; i + 1 < cuts.length; i++) {
      var s0 = cuts[i];
      var e0 = cuts[i + 1];
      if (e0 <= s0) continue;
      var run = runs.find(function (r) {
        return r[1] <= s0 && s0 < r[2];
      });
      var inMark = marks.some(function (r) {
        return r[0] <= s0 && s0 < r[1];
      });
      var piece =
        run && run[0]
          ? el("span", run[0], text.slice(s0, e0))
          : document.createTextNode(text.slice(s0, e0));
      // The split sits before the first match, so no mark spans it.
      var into = s0 < split ? lead : rest;
      if (inMark) {
        if (!mark || markEnd !== s0) {
          mark = el("span", "c__cb-refs-hit");
          into.appendChild(mark);
        }
        mark.appendChild(piece);
        markEnd = e0;
      } else {
        mark = null;
        into.appendChild(piece);
      }
    }
    return out;
  }

  function lineHref(ctx, path, line) {
    return ctx.blobHref + path.split("/").map(encodeURIComponent).join("/") + "#L" + line;
  }

  // resultLink builds a result anchor. Same-file results carry
  // data-cb-ref-line and jump in place; others are real links that htmx
  // boosts into the usual scoped pane swap (htmx.process below).
  function resultLink(ctx, path, line, cls) {
    var a = el("a", cls);
    if (path === ctx.path) {
      a.setAttribute("href", "#L" + line);
      a.setAttribute("data-cb-ref-line", String(line));
    } else {
      a.setAttribute("href", lineHref(ctx, path, line));
      a.setAttribute("data-cb-ref-away", "");
    }
    return a;
  }

  // scopeName names the declaration enclosing a line of the current file:
  // the innermost scope-bar block around it whose first line is an outline
  // entry (a closure's block has none, so its function's name shows). ""
  // when there is none, or for other files, whose blocks are not loaded.
  function scopeName(ctx, line) {
    var st = stateFor(ctx.scroller);
    if (!st || !st.scopes) return "";
    var name = "";
    st.scopes.ranges.forEach(function (r) {
      if (r.start >= line || r.end < line) return;
      var entry = ctx.rail.querySelector('[data-cb-outline-line="' + r.start + '"]');
      if (entry) name = entry.getAttribute("data-cb-outline-name") || "";
    });
    return name;
  }

  function railParts(rail) {
    return {
      outlineTab: rail.querySelector('[data-cb-rail-tab="outline"]'),
      refsTab: rail.querySelector('[data-cb-rail-tab="refs"]'),
      outline: rail.querySelector("[data-cb-outline]"),
      refs: rail.querySelector("[data-cb-refs]"),
    };
  }

  function showTab(rail, which) {
    var p = railParts(rail);
    if (!p.refs || !p.refsTab) return;
    var refs = which === "refs";
    p.outlineTab.setAttribute("aria-selected", refs ? "false" : "true");
    p.refsTab.setAttribute("aria-selected", refs ? "true" : "false");
    p.outline.hidden = refs;
    p.refs.hidden = !refs;
    rail.toggleAttribute("data-cb-refs-open", refs);
    // Showing a tab unfolds a folded panel.
    if (refs && railSize.state.mode === "min") railSize.set({ mode: "" });
  }

  // openRefs shows the References tab for name and fills it.
  var current = null; // {name, line, member} of the shown lookup
  function openRefs(ctx, name, line, member) {
    current = { name: name, line: line, member: member };
    var p = railParts(ctx.rail);
    if (!p.refs) return;
    showTab(ctx.rail, "refs");
    p.refs.removeAttribute("data-cb-refs-idle");
    p.refs.querySelector("[data-cb-refs-name]").textContent = name;
    p.refs.querySelector("[data-cb-refs-sha]").textContent = ctx.sha.slice(0, 7);
    var summary = p.refs.querySelector("[data-cb-refs-summary]");
    var body = p.refs.querySelector("[data-cb-refs-body]");
    summary.textContent = "Searching…";
    body.replaceChildren();
    fetchRefs(ctx, name, line, member).then(function (res) {
      if (!current || current.name !== name || !ctx.rail.isConnected) return;
      renderRefs(ctx, name, line, member, res, summary, body);
    });
  }

  // pathLabels gives each displayed path its file name and the shortest
  // directory suffix (one segment at least, when it has one) that tells it
  // apart from every other displayed path: config.go server/config.
  function pathLabels(paths) {
    var uniq = Array.from(new Set(paths));
    var segs = uniq.map(function (p) {
      return p.split("/");
    });
    var tail = function (ss, n) {
      return ss.slice(Math.max(0, ss.length - n)).join("/");
    };
    var out = {};
    uniq.forEach(function (p, i) {
      var ss = segs[i];
      var dirs = ss.length - 1;
      var k = Math.min(1, dirs);
      var clash = function (n) {
        return segs.some(function (o, j) {
          return j !== i && tail(o, n + 1) === tail(ss, n + 1);
        });
      };
      while (k < dirs && clash(k)) k++;
      out[p] = { base: ss[ss.length - 1], dir: ss.slice(dirs - k, dirs).join("/") };
    });
    return out;
  }

  // pathEl renders a path label: the file name, then its dimmed directory,
  // which CSS cuts from the left with an ellipsis when it runs out of
  // room (c__cb-path-cut); the full path is the tooltip.
  function pathEl(cls, path, labels, suffix) {
    var l = (labels && labels[path]) || pathLabels([path])[path];
    var out = el("span", "c__cb-path " + cls);
    out.setAttribute("title", path);
    out.appendChild(el("span", "c__cb-path-base", l.base + (suffix || "")));
    if (l.dir) {
      var dir = el("span", "c__cb-path-dir c__cb-path-cut");
      dir.appendChild(el("span", "", l.dir));
      out.appendChild(dir);
    }
    return out;
  }

  // defCard is one definition: where it is, and its line.
  function defCard(ctx, def, labels) {
    var a = resultLink(ctx, def.path, def.line, "c__cb-refs-def");
    var head = el("div", "c__cb-refs-def-head");
    head.appendChild(pathEl("", def.path, labels));
    if (def.kind === "local" || def.kind === "field") {
      head.appendChild(el("span", "c__cb-refs-kind", def.kind));
    }
    head.appendChild(el("span", "", String(def.line)));
    a.appendChild(head);
    a.appendChild(codeText("c__cb-refs-code", def));
    a.setAttribute("title", "Go to " + def.path + ":" + def.line);
    return a;
  }

  // noDefinitionText says why a lookup has no best definition.
  function noDefinitionText(d) {
    if (d.external && d.externalLikely) {
      return "Defined outside this repo, most likely in " + d.external;
    }
    if (d.external) return "Defined outside this repo (" + d.external + ")";
    if (d.externalLikely) return "Not defined in this repo; most likely in an imported package";
    return "No definition found in this repo";
  }

  function renderRefs(ctx, name, line, member, res, summary, body) {
    body.replaceChildren();
    if (!res.ok) {
      summary.textContent = "";
      var busy = res.status === 503;
      body.appendChild(
        el(
          "p",
          "c__cb-refs-note",
          busy
            ? "Search is busy right now. Try again in a moment."
            : "Could not load references. Try again.",
        ),
      );
      var retry = el("button", "c__cb-refs-retry", "Try again");
      retry.type = "button";
      retry.addEventListener("click", function () {
        openRefs(ctx, name, line, member);
      });
      body.appendChild(retry);
      return;
    }
    var d = res.data;
    summary.textContent = d.definitionCount
      ? plural(d.definitionCount, "definition", "definitions") + ", " + usesLabel(d)
      : usesLabel(d);
    var others = d.otherDefinitions || [];
    if (!d.definitions.length && !others.length && !d.files.length) {
      body.appendChild(el("p", "c__cb-refs-note", "No other mentions of " + name + " found."));
      return;
    }
    // Paths are labeled against everything the panel shows.
    var labels = pathLabels(
      d.definitions
        .concat(others)
        .map(function (x) {
          return x.path;
        })
        .concat(
          d.files.map(function (f) {
            return f.path;
          }),
        ),
    );
    // The best match (usually one); the other same-named definitions fold
    // away under it.
    var defs = el("section", "c__cb-refs-section");
    defs.appendChild(
      el("span", "c__cb-refs-kick", d.definitions.length > 1 ? "Definitions" : "Definition"),
    );
    if (d.definitions.length) {
      d.definitions.forEach(function (def) {
        defs.appendChild(defCard(ctx, def, labels));
      });
    } else {
      defs.appendChild(el("p", "c__cb-refs-note", noDefinitionText(d)));
    }
    if (others.length) {
      var more = el("details", "c__cb-refs-others");
      more.appendChild(
        el(
          "summary",
          "",
          plural(others.length, "other definition", "other definitions") + " named " + name,
        ),
      );
      others.forEach(function (def) {
        more.appendChild(defCard(ctx, def, labels));
      });
      defs.appendChild(more);
    }
    body.appendChild(defs);
    if (d.files.length) {
      var uses = el("section", "c__cb-refs-section");
      uses.appendChild(el("span", "c__cb-refs-kick", "Uses · " + d.useCount));
      d.files.forEach(function (f) {
        var fileHead = el("div", "c__cb-refs-file");
        fileHead.appendChild(pathEl("", f.path, labels));
        uses.appendChild(fileHead);
        f.uses.forEach(function (u) {
          var row = resultLink(ctx, f.path, u.line, "c__cb-refs-row");
          if (f.path === ctx.path && u.line === line) row.setAttribute("aria-current", "true");
          row.appendChild(el("span", "c__cb-refs-ln", String(u.line)));
          row.appendChild(codeText("c__cb-refs-text", u));
          uses.appendChild(row);
          var fn = f.path === ctx.path ? scopeName(ctx, u.line) : "";
          if (fn || row.hasAttribute("aria-current")) {
            var note = el("div", "c__cb-refs-in");
            if (fn) {
              note.appendChild(document.createTextNode("in "));
              note.appendChild(el("span", "", fn));
            }
            if (row.hasAttribute("aria-current")) {
              note.appendChild(document.createTextNode(fn ? " · here" : "here"));
            }
            uses.appendChild(note);
          }
        });
      });
      body.appendChild(uses);
    }
    if (d.truncated || d.timedOut) {
      body.appendChild(
        el(
          "p",
          "c__cb-refs-note",
          d.timedOut
            ? "The search ran out of time, so some files may be missing."
            : "There are more matches than shown here.",
        ),
      );
    }
    if (window.htmx) window.htmx.process(body);
  }

  function closeRefs(rail) {
    current = null;
    carry = null;
    clearMarks();
    if (rail) showTab(rail, "outline");
  }

  // goToDefinition jumps to name's best definition when there is exactly
  // one; otherwise it opens the panel instead.
  function goToDefinition(ctx, name, line, member) {
    fetchRefs(ctx, name, line, member, true).then(function (res) {
      // Only a clear winner is jumped to; none, or several equally good
      // ones, open the panel, which lists them.
      var def = res.ok && res.data.definitions.length === 1 ? res.data.definitions[0] : null;
      if (!def) {
        openRefs(ctx, name, line, member);
        return;
      }
      if (def.path === ctx.path) {
        jumpToLine(def.line);
        return;
      }
      navigateAway(ctx, lineHref(ctx, def.path, def.line), null);
    });
  }

  // navigateAway opens another file through the same boosted, scoped pane
  // swap a tree click uses (a throwaway anchor inside #cb-pane inherits its
  // hx-target/select attributes). carryRefs, when set, reopens the
  // References panel on the new page with the same results.
  var carry = null;
  function navigateAway(ctx, href, carryRefs) {
    carry = carryRefs;
    var a = el("a", "");
    a.setAttribute("href", href);
    a.hidden = true;
    ctx.rail.appendChild(a);
    if (window.htmx) window.htmx.process(a);
    // The anchor must stay where it is: htmx reads its target, select and
    // select-oob from the ancestors (#cb-pane) when the request is issued,
    // and a detached anchor falls back to a full-body swap into the pane.
    // The swap replaces the rail, taking the anchor with it.
    a.click();
  }

  document.addEventListener("click", function (evt) {
    if (evt.defaultPrevented || evt.button !== 0 || evt.shiftKey || evt.altKey) return;
    var t = evt.target instanceof Element ? evt.target : null;
    if (!t) return;
    // Tabs and the close button.
    var tab = t.closest("[data-cb-rail-tab]");
    if (tab) {
      var rail = tab.closest("[data-cb-rail]");
      if (tab.getAttribute("data-cb-rail-tab") === "outline") closeRefs(rail);
      else showTab(rail, "refs");
      return;
    }
    if (t.closest("[data-cb-refs-close]")) {
      closeRefs(t.closest("[data-cb-rail]"));
      return;
    }
    // A name in the source.
    if (!t.closest(".lntd:last-child")) return;
    var sel = window.getSelection();
    if (sel && !sel.isCollapsed) return; // finishing a text selection
    var w = wordAt(evt);
    var ctx = w ? refsFor(currentScroller()) : null;
    if (!ctx) return;
    evt.preventDefault();
    var site = siteOf(w);
    if (evt.metaKey || evt.ctrlKey) {
      goToDefinition(ctx, w.name, site.line, site.how);
      return;
    }
    markName(ctx.scroller, w.name, w.range);
    openRefs(ctx, w.name, site.line, site.how);
  });

  // A result in another file is a boosted link, and htmx handles (and
  // prevents) its click before a bubbling listener sees it, so remember the
  // panel in the capture phase: the next page reopens it.
  document.addEventListener(
    "click",
    function (evt) {
      if (!plainClick(evt) || !current) return;
      var t = evt.target instanceof Element ? evt.target : null;
      if (t && t.closest("[data-cb-ref-away]")) carry = { name: current.name };
    },
    true,
  );

  document.addEventListener("keydown", function (evt) {
    if (evt.key !== "Escape" || !current) return;
    var t = evt.target;
    if (t instanceof Element && t.closest("input, textarea, select, [contenteditable]")) return;
    if (document.querySelector("details[data-console-menu][open]")) return;
    var ctx = refsFor(currentScroller());
    closeRefs(ctx ? ctx.rail : null);
  });

  var settledPanes = new WeakSet();
  // After a scoped swap: a result click carried the panel over, so reopen
  // it on the new file (and mark the name there); otherwise any marks from
  // the old page are stale.
  document.addEventListener("htmx:afterSettle", function (evt) {
    if (!evt.detail.target || evt.detail.target.id !== "cb-pane") return;
    // One scoped swap settles once per swapped region (the pane plus its
    // out-of-band parts), each reporting the pane: act on a new pane once.
    var pane = document.getElementById("cb-pane");
    if (!pane || settledPanes.has(pane)) return;
    settledPanes.add(pane);
    var pending = carry;
    carry = null;
    current = null;
    clearMarks();
    var ctx = refsFor(currentScroller());
    if (pending && ctx) {
      markName(ctx.scroller, pending.name, null);
      openRefs(ctx, pending.name, 0, null);
    }
    // htmx scrolls a boosted link's #L<n> target flush to the top after
    // the swap; land it where every other jump does, below the scope bar.
    var m = /^#L(\d+)$/.exec(window.location.hash);
    if (m) {
      requestAnimationFrame(function () {
        jumpToLine(parseInt(m[1], 10));
      });
    }
  });

  // ---- Hover card ------------------------------------------------------
  // Resting the pointer on a name for HOVER_MS shows a small card with its
  // definition line, where it is, how widely it is used, and what a click
  // does, or says no definition was found. It reads the same references
  // lookup a click at that spot makes (so hovering first makes the click
  // instant), and a pointer that moves on before the answer comes cancels
  // it. The card is decoration: it takes no pointer events and hides on
  // any move off the name, a scroll, a click or a key.
  var HOVER_MS = 400;
  var hoverTimer = 0;
  var hoverWord = null; // the word the card is for, while armed or shown
  var hoverFetch = null; // the lookup the resting pointer started
  var card = null;

  function hideCard() {
    clearTimeout(hoverTimer);
    hoverTimer = 0;
    hoverWord = null;
    if (card) card.hidden = true;
  }

  function cardEl() {
    if (card && card.isConnected) return card;
    card = el("div", "c__cb-hover");
    card.setAttribute("role", "tooltip");
    card.hidden = true;
    document.body.appendChild(card);
    return card;
  }

  // onHover runs when the word under the pointer changes (w is null off
  // any name). The lookup the last word started is dropped unless a click
  // has come to wait on it too.
  function onHover(w) {
    hideCard();
    if (hoverFetch) {
      abortRefs(hoverFetch);
      hoverFetch = null;
    }
    if (!w) return;
    var ctx = refsFor(currentScroller());
    if (!ctx) return;
    hoverWord = w;
    hoverTimer = setTimeout(function () {
      var site = siteOf(w);
      var entry = fetchRefsEntry(ctx, w.name, site.line, site.how, true, true);
      if (!entry.done) hoverFetch = entry;
      entry.p.then(function (res) {
        if (hoverFetch === entry) hoverFetch = null;
        if (hoverWord !== w || !res.ok) return;
        showCard(ctx, w.name, res.data, w.range);
      });
    }, HOVER_MS);
  }

  // showCard fills the card: the definition line and where it is, or, when
  // nothing in the repo declares the name, just the name and that fact.
  function showCard(ctx, name, d, range) {
    var def = d.definitions[0];
    var alsoBest = d.definitions.length - 1;
    var c = cardEl();
    c.replaceChildren();
    var foot = el("div", "c__cb-hover-foot");
    if (def) {
      c.appendChild(codeText("c__cb-hover-code", def));
      var note = "";
      if (def.kind === "local" || def.kind === "field") note += " \u00b7 " + def.kind;
      if (alsoBest > 0) note += " \u00b7 " + alsoBest + " more";
      var where = pathEl("c__cb-hover-where", def.path, null, ":" + def.line);
      if (note) where.appendChild(el("span", "c__cb-path-dir", note.slice(3)));
      foot.appendChild(where);
    } else {
      var head = el("div", "c__cb-hover-code c__cb-hover-none");
      head.appendChild(el("span", "c__cb-hover-name", name));
      head.appendChild(document.createTextNode("  " + noDefinitionText(d)));
      c.appendChild(head);
    }
    var uses = d.useCount === 0 ? "no other uses" : usesLabel(d);
    foot.appendChild(el("span", "c__cb-hover-uses", uses));
    var keys = el("span", "c__cb-hover-keys");
    keys.appendChild(el("kbd", "c__cb-kbd", "click"));
    keys.appendChild(document.createTextNode(" references "));
    keys.appendChild(el("kbd", "c__cb-kbd", (IS_MAC ? "⌘" : "Ctrl") + " click"));
    keys.appendChild(document.createTextNode(" definition"));
    foot.appendChild(keys);
    c.appendChild(foot);
    c.hidden = false;
    // Under the name, kept inside the viewport; above it if there is no
    // room below.
    var r = range.getBoundingClientRect();
    var w = c.offsetWidth;
    var h = c.offsetHeight;
    var left = Math.max(8, Math.min(r.left - 12, window.innerWidth - w - 8));
    var top = r.bottom + 6;
    if (top + h > window.innerHeight - 8) top = Math.max(8, r.top - h - 6);
    c.style.left = left + "px";
    c.style.top = top + "px";
  }

  document.addEventListener(
    "scroll",
    function () {
      if (hoverWord) hideCard();
    },
    true,
  );
  document.addEventListener("mousedown", hideCard, true);
  document.addEventListener("keydown", hideCard, true);
  // A swap hides the card only when it replaces the name the card is for
  // (a navigation). The page's own late loads, like the last-change bar
  // and the navbar's queue count, swap elsewhere and must not cancel a
  // card that is armed or showing: the pointer is still on the name, so
  // nothing would arm it again until it moved off.
  document.addEventListener("htmx:beforeSwap", function (evt) {
    var target = evt.detail && evt.detail.target;
    if (hoverWord && (!target || target.contains(hoverWord.node))) hideCard();
  });

  // ---- Back and forward ------------------------------------------------
  // Every jump (outline, scope bar, reference, definition) is a history
  // entry: a same-file jump sets the #L<n> hash, another file comes
  // through htmx's boosted navigation. Each entry the code browser visits
  // is stamped with its position in this visit's walk (cbPos) and, as the
  // reader scrolls, where the source was scrolled to (cbScroll), merged
  // into whatever state htmx keeps there. Going back or forward, by the
  // header's buttons or the browser's, restores that scroll offset; the
  // buttons stay disabled while there is nowhere to go. Positions live in
  // memory, so a full reload starts a fresh walk.
  //
  // htmx overwrites an entry's state with its own ({htmx: true}) whenever
  // it snapshots the page: the entry a boosted navigation leaves, and the
  // one back/forward returns to. Both are stamped again once it is done.
  var pos = 0;
  var ahead = 0;
  var restoring = null; // the state htmx is about to wipe on back/forward

  function mergeState(extra) {
    try {
      history.replaceState(Object.assign({}, history.state, extra), "");
    } catch (e) {
      // A state object the browser cannot clone: leave history alone.
    }
  }

  function rememberScroll() {
    var sc = currentScroller();
    mergeState(sc ? { cbScroll: sc.scrollTop, cbPos: pos } : { cbPos: pos });
  }

  function historyPushed() {
    pos++;
    ahead = 0;
    mergeState({ cbPos: pos });
    updateHistoryButtons();
  }

  function updateHistoryButtons() {
    var box = document.querySelector("#cb-pane [data-cb-history]");
    if (!box) return;
    box.hidden = false;
    box.querySelector("[data-cb-back]").disabled = pos <= 0;
    box.querySelector("[data-cb-forward]").disabled = ahead <= 0;
  }

  var saveTimer = 0;
  document.addEventListener(
    "scroll",
    function (evt) {
      var t = evt.target;
      if (!(t instanceof Element) || !t.hasAttribute("data-cb-scroll")) return;
      clearTimeout(saveTimer);
      saveTimer = setTimeout(rememberScroll, 250);
    },
    true,
  );

  // A boosted navigation: the entry it leaves keeps its position and
  // scroll offset (htmx has just snapshotted it, and not yet pushed the
  // new one), and the new entry is the next step.
  document.addEventListener("htmx:beforeHistoryUpdate", function () {
    clearTimeout(saveTimer);
    rememberScroll();
  });
  document.addEventListener("htmx:pushedIntoHistory", historyPushed);
  document.addEventListener("htmx:replacedInHistory", function () {
    mergeState({ cbPos: pos });
  });

  // restoreScroll puts the source back where the current entry left it, or
  // failing that at its #L<n> (or range's first) line, once settled.
  function restoreScroll() {
    requestAnimationFrame(function () {
      var sc = currentScroller();
      if (!sc) return;
      var state = history.state;
      if (state && typeof state.cbScroll === "number") {
        sc.scrollTo({ top: state.cbScroll, behavior: "instant" });
      } else {
        var r = parseLineHash(window.location.hash);
        if (r) scrollToLine(sc, r.start);
      }
      schedule(sc);
    });
  }

  window.addEventListener("popstate", function (evt) {
    hideCard();
    // Setting the hash (a jump, or a #L<n> link) fires popstate too, for a
    // new entry with no state at all: a step forward in the walk, not a
    // return to its start.
    if (evt.state === null) {
      historyPushed();
      restoreScroll();
      return;
    }
    var st = evt.state || {};
    var to = typeof st.cbPos === "number" ? st.cbPos : 0;
    if (to < pos) ahead += pos - to;
    else if (to > pos) ahead = Math.max(0, ahead - (to - pos));
    pos = to;
    updateHistoryButtons();
    // htmx restores its own entries (another file) after this, wiping
    // their state as it goes, and fires htmx:historyRestore when done:
    // the position and scroll offset go back on then. A hash entry is
    // ours to scroll.
    if (st.htmx) {
      restoring = { cbPos: to };
      if (typeof st.cbScroll === "number") restoring.cbScroll = st.cbScroll;
    } else {
      restoring = null;
      restoreScroll();
    }
  });
  document.addEventListener("htmx:historyRestore", function () {
    if (restoring) mergeState(restoring);
    restoring = null;
    current = null;
    carry = null;
    clearMarks();
    updateHistoryButtons();
    restoreScroll();
  });
  document.addEventListener("htmx:afterSettle", updateHistoryButtons);

  document.addEventListener("click", function (evt) {
    var t = evt.target instanceof Element ? evt.target : null;
    if (!t) return;
    if (t.closest("[data-cb-back]")) history.back();
    else if (t.closest("[data-cb-forward]")) history.forward();
  });

  // ---- Panel sizes -----------------------------------------------------
  // Two panels resize the same way: the side panel (the rail, the pane
  // grid's second track) and the file tree (the page grid's first). Each
  // width is a custom property set on the root element (which no swap
  // replaces) from {w, mode}: a dragged width (at least min, at most 70% of
  // its grid, which min() enforces in CSS as the window changes), "max"
  // (all but room of the grid), or "min" (folded to a strip, via minAttr).
  // It is remembered in a cookie ("<w>", "<w>-max" or "<w>-min"), which the
  // server reads to stamp the same width on <html> before this script runs
  // (views.CodeRailCookie, ui/views/codebrowse_panels.go, which mirrors
  // def/min/strip/room below).
  //
  // o: cookie, def/min/strip/room (px), cssVar, minAttr, side
  // ("left" when the handle sits on the panel's left edge, so the width is
  // the grid's right edge minus the pointer), panel() (the panel, or null
  // on pages without it), grid(panel) (the grid it is a track of),
  // columns(w) (that grid's template for a dragged width), the handle /
  // max / fold selectors, and noun (the controls' labels).
  var PANEL_STEP = 16;
  function panelSizer(o) {
    var state = (function () {
      var m = document.cookie.match(
        new RegExp("(?:^|; )" + o.cookie + "=(\\d+)(?:-(max|min))?(?:;|$)"),
      );
      return m ? { w: Number(m[1]), mode: m[2] || "" } : { w: o.def, mode: "" };
    })();

    function most(panel) {
      var grid = panel ? o.grid(panel) : null;
      var w = grid ? grid.getBoundingClientRect().width : window.innerWidth;
      return Math.max(o.min, Math.floor(w * 0.7));
    }

    // apply sets the width and the controls' state. Pages without the
    // panel have nothing to size: the next one that has it applies the
    // width when it settles.
    function apply() {
      var panel = o.panel();
      if (!panel) return;
      var root = document.documentElement;
      var w = Math.max(o.min, Math.round(state.w));
      var v =
        state.mode === "min"
          ? o.strip + "px"
          : state.mode === "max"
            ? "calc(100% - " + o.room + "px)"
            : "min(" + w + "px, 70%)";
      root.style.setProperty(o.cssVar, v);
      root.toggleAttribute(o.minAttr, state.mode === "min");
      var max = panel.querySelector(o.maxSel);
      if (max) {
        var on = state.mode === "max";
        var label = (on ? "Restore " : "Maximize ") + o.noun;
        max.setAttribute("aria-pressed", on ? "true" : "false");
        max.setAttribute("aria-label", label);
        max.setAttribute("title", label);
      }
      var handle = panel.querySelector(o.handleSel);
      if (handle) {
        var hi = most(panel);
        handle.setAttribute("aria-valuemin", String(o.min));
        handle.setAttribute("aria-valuemax", String(hi));
        handle.setAttribute("aria-valuenow", String(Math.min(w, hi)));
      }
      // The source column changed width: line metrics are measured again.
      generation++;
      var sc = currentScroller();
      if (sc) schedule(sc);
    }

    function set(next, persist) {
      if (next.w != null) state.w = next.w;
      if (next.mode != null) state.mode = next.mode;
      apply();
      if (persist !== false) {
        var v = Math.round(state.w) + (state.mode ? "-" + state.mode : "");
        var secure = location.protocol === "https:" ? "; Secure" : "";
        document.cookie = o.cookie + "=" + v + "; Path=/; Max-Age=31536000; SameSite=Lax" + secure;
      }
    }

    // Dragging the handle: the width follows the pointer, saved when the
    // drag ends. The grid is measured once, at pointerdown, and each
    // animation frame sets only that grid's own column widths: a custom
    // property changed on the root restyles every element below it, tens
    // of thousands of spans in a long file, where the one grid just lays
    // its columns out again. The root's property, the source's line
    // metrics, the controls and the stored size catch up once, when the
    // drag ends.
    var drag = null;
    document.addEventListener("pointerdown", function (evt) {
      var handle = evt.target instanceof Element ? evt.target.closest(o.handleSel) : null;
      if (!handle || evt.button !== 0) return;
      var panel = o.panel();
      var grid = panel && panel.contains(handle) ? o.grid(panel) : null;
      if (!grid) return;
      evt.preventDefault();
      var box = grid.getBoundingClientRect();
      drag = {
        grid: grid,
        handle: handle,
        edge: o.side === "left" ? box.right : box.left,
        max: Math.max(o.min, Math.floor(box.width * 0.7)),
        id: evt.pointerId,
        x: evt.clientX,
        frame: 0,
      };
      handle.setPointerCapture(evt.pointerId);
      handle.setAttribute("data-dragging", "");
      document.documentElement.setAttribute("data-cb-panel-dragging", "");
    });
    function dragFrame() {
      if (!drag) return;
      drag.frame = 0;
      var w = o.side === "left" ? drag.edge - drag.x : drag.x - drag.edge;
      state.w = Math.min(drag.max, Math.max(o.min, Math.round(w)));
      state.mode = "";
      drag.grid.style.gridTemplateColumns = o.columns(state.w);
    }
    document.addEventListener("pointermove", function (evt) {
      if (!drag || evt.pointerId !== drag.id) return;
      drag.x = evt.clientX;
      if (!drag.frame) drag.frame = requestAnimationFrame(dragFrame);
    });
    function endDrag(evt) {
      if (!drag || evt.pointerId !== drag.id) return;
      if (drag.frame) {
        cancelAnimationFrame(drag.frame);
        dragFrame();
      }
      drag.grid.style.gridTemplateColumns = "";
      drag.handle.removeAttribute("data-dragging");
      drag = null;
      document.documentElement.removeAttribute("data-cb-panel-dragging");
      set({});
    }
    document.addEventListener("pointerup", endDrag);
    document.addEventListener("pointercancel", endDrag);
    document.addEventListener("dblclick", function (evt) {
      if (evt.target instanceof Element && evt.target.closest(o.handleSel)) {
        set({ w: o.def, mode: "" });
      }
    });
    // The handle is a focusable separator: the arrow key pointing away
    // from the panel widens it, Home and End jump to the limits.
    var wider = o.side === "left" ? "ArrowLeft" : "ArrowRight";
    var narrower = o.side === "left" ? "ArrowRight" : "ArrowLeft";
    document.addEventListener("keydown", function (evt) {
      var t = evt.target;
      if (!(t instanceof Element) || !t.matches(o.handleSel)) return;
      var w = state.mode === "" ? state.w : o.def;
      var next = null;
      if (evt.key === wider) next = w + PANEL_STEP;
      else if (evt.key === narrower) next = w - PANEL_STEP;
      else if (evt.key === "Home") next = o.min;
      else if (evt.key === "End") next = most(o.panel());
      if (next == null) return;
      evt.preventDefault();
      set({ w: Math.min(most(o.panel()), Math.max(o.min, Math.round(next))), mode: "" });
    });
    document.addEventListener("click", function (evt) {
      var t = evt.target instanceof Element ? evt.target : null;
      if (!t) return;
      if (t.closest(o.maxSel)) set({ mode: state.mode === "max" ? "" : "max" });
      else if (t.closest(o.foldSel)) set({ mode: "min" });
    });
    document.addEventListener("htmx:afterSettle", apply);
    document.addEventListener("htmx:historyRestore", apply);
    apply();
    return { state: state, set: set };
  }

  // The side panel: up to 70% of the pane, or all of it but 320px of code.
  var railSize = panelSizer({
    cookie: "gs_cb_rail",
    def: 280,
    min: 240,
    strip: 36,
    room: 320,
    cssVar: "--cb-rail-w",
    minAttr: "data-cb-rail-min",
    side: "left",
    panel: function () {
      return document.querySelector("#cb-pane [data-cb-rail]");
    },
    grid: function (panel) {
      return panel.closest("#cb-pane");
    },
    columns: function (w) {
      return "minmax(0,1fr) " + w + "px";
    },
    handleSel: "[data-cb-rail-handle]",
    maxSel: "[data-cb-rail-max]",
    foldSel: "[data-cb-rail-fold]",
    noun: "side panel",
  });
  document.addEventListener("click", function (evt) {
    var open = evt.target instanceof Element ? evt.target.closest("[data-cb-rail-open]") : null;
    if (!open) return;
    var panel = open.closest("[data-cb-rail]");
    railSize.set({ mode: "" });
    if (open.getAttribute("data-cb-rail-open") === "refs") showTab(panel, "refs");
    else closeRefs(panel);
  });

  // The file tree: up to 70% of the page, or all of it but 600px for the
  // pane, which leaves the source room beside a docked side panel.
  var treeSize = panelSizer({
    cookie: "gs_cb_tree",
    def: 272,
    min: 200,
    strip: 36,
    room: 600,
    cssVar: "--cb-tree-w",
    minAttr: "data-cb-tree-min",
    side: "right",
    panel: function () {
      return document.querySelector("[data-cb-main] [data-cb-tree-panel]");
    },
    grid: function (panel) {
      return panel.closest("[data-cb-main]");
    },
    columns: function (w) {
      return w + "px minmax(0,1fr)";
    },
    handleSel: "[data-cb-tree-handle]",
    maxSel: "[data-cb-tree-max]",
    foldSel: "[data-cb-tree-fold]",
    noun: "file tree",
  });
  document.addEventListener("click", function (evt) {
    if (evt.target instanceof Element && evt.target.closest("[data-cb-tree-open]")) {
      treeSize.set({ mode: "" });
    }
  });

  // ---- Path crumbs ------------------------------------------------------
  // The header's path folds crumbs into the "…" menu, the folders
  // outermost first and then the repo, until what is left fits without
  // truncating any name (tree.templ, cbCrumbs). It refits whenever the
  // path's box changes width (the window, either panel's size) and on
  // every new page. The box's width never depends on what it shows
  // (flex-basis, min-width 0), so refitting cannot feed back into the
  // observer.
  function crumbsCramped(nav) {
    if (nav.scrollWidth > nav.clientWidth + 1) return true;
    var labels = nav.querySelectorAll("[data-cb-crumb-label]");
    for (var i = 0; i < labels.length; i++) {
      var l = labels[i];
      if (l.getClientRects().length && l.scrollWidth > l.clientWidth + 1) return true;
    }
    return false;
  }

  // fitCrumbs folds pairs of [crumb, its menu item] in order until the
  // path fits. The repo comes last, and folding it drops the separator
  // before the "…", which then leads the path.
  function fitCrumbs(nav) {
    var more = nav.querySelector("[data-cb-crumb-more]");
    if (!more) return;
    var folders = nav.querySelectorAll("[data-cb-crumb]");
    var items = more.querySelectorAll("[data-cb-crumb-item]");
    var pairs = [];
    for (var i = 0; i < folders.length; i++) pairs.push([folders[i], items[i]]);
    pairs.push([
      nav.querySelector("[data-cb-crumb-root]"),
      more.querySelector("[data-cb-crumb-root-item]"),
    ]);
    var sep = more.querySelector("[data-cb-crumb-sep]");
    more.hidden = true;
    sep.hidden = false;
    pairs.forEach(function (p) {
      p[0].hidden = false;
      p[1].hidden = true;
    });
    for (var k = 0; k < pairs.length && crumbsCramped(nav); k++) {
      pairs[k][0].hidden = true;
      pairs[k][1].hidden = false;
      more.hidden = false;
    }
    sep.hidden = pairs[pairs.length - 1][0].hidden;
  }

  var crumbsObserver =
    typeof ResizeObserver === "function"
      ? new ResizeObserver(function (entries) {
          entries.forEach(function (e) {
            if (e.target.isConnected) fitCrumbs(e.target);
          });
        })
      : null;
  var crumbsWatched = null;
  function watchCrumbs() {
    var nav = document.querySelector("#cb-pane [data-cb-crumbs]");
    if (nav === crumbsWatched) return;
    if (crumbsObserver && crumbsWatched) crumbsObserver.unobserve(crumbsWatched);
    crumbsWatched = nav;
    if (!nav) return;
    if (crumbsObserver) crumbsObserver.observe(nav);
    else fitCrumbs(nav);
  }
  document.addEventListener("htmx:afterSettle", watchCrumbs);
  document.addEventListener("htmx:historyRestore", watchCrumbs);
  if (!crumbsObserver) {
    window.addEventListener("resize", function () {
      if (crumbsWatched) fitCrumbs(crumbsWatched);
    });
  }
  watchCrumbs();
  // The names are measured in the page's web font, which can arrive after
  // the first fit and change their widths without resizing the box.
  if (document.fonts && document.fonts.ready) {
    document.fonts.ready.then(function () {
      if (crumbsWatched && crumbsWatched.isConnected) fitCrumbs(crumbsWatched);
    });
  }

  mergeState({ cbPos: pos });
  updateHistoryButtons();

  // A new page (scoped swap, boosted body swap, back/forward) may open
  // already scrolled, e.g. at a #L<n> anchor.
  function refresh() {
    var s = currentScroller();
    if (s) schedule(s);
  }
  document.addEventListener("htmx:afterSettle", refresh);
  document.addEventListener("htmx:historyRestore", refresh);
  window.addEventListener("hashchange", refresh);
  refresh();
})();
