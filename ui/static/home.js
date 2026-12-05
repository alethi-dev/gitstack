// home.js: the homepage's motion and small behaviors (views.HomePage in
// ui/views/site_home.templ). The server renders every block in its final
// frame; this script only animates on top of it, so without it (or with
// reduced motion) the page reads complete.
//
//   - The bar ([data-site-nav-reveal]) slides in once the hero scrolls away.
//   - Reveal: blocks marked [data-home-reveal] that start below the fold are
//     armed (data-anim="armed", their animated parts hidden) and play once
//     they scroll into view; a [data-home-replay] button plays its block
//     again.
//   - Typewriter: a [data-home-type] section types its terminals' [data-ln]
//     lines out a character at a time while it plays.
//     [data-home-mid] (Edit mid-stack) steps its rail with the lines.
//   - [data-home-fit] boxes scale a fixed-width replica down to their column
//     (never up), with the height collapsed to match.
//   - The floating index tracks the section being read.
//   - The live demo loads into an iframe once it nears the viewport, behind
//     a shield that keeps wheel and touch scrolling on this page. Its tour
//     plays by itself while the frame is on screen, with a chapter strip
//     under it, and stops when the visitor takes the demo over. A theme
//     switch on this page switches the frame's too.
//   - The pricing comparison <details> animates open and closed; the
//     install field copies its command.
//
// Served same-origin (CSP script-src 'self') and referenced from the page's
// body, so a boosted visit loads it again: the guard makes that a no-op,
// listeners are delegated on the document, and per-page state (observers,
// timers) is rebuilt on each homepage visit and dropped when the page goes.
(function () {
  if (window.gsHomeLoaded) {
    return;
  }
  window.gsHomeLoaded = true;

  function reducedMotion() {
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }
  function phoneWidth() {
    return window.matchMedia("(max-width: 767px)").matches;
  }
  function plainClick(evt) {
    return !(evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.altKey || evt.button !== 0);
  }

  // --- Per-page state -------------------------------------------------
  // page is the homepage being shown: its root and the cleanups for what
  // init started. A boosted navigation away runs them.
  var page = null;
  function onCleanup(fn) {
    page.cleanups.push(fn);
  }
  function init() {
    var root = document.querySelector("[data-home]");
    if (page && page.root === root) {
      return;
    }
    if (page) {
      page.cleanups.forEach(function (fn) {
        fn();
      });
      page = null;
    }
    if (!root) {
      return;
    }
    page = { root: root, cleanups: [] };
    initNavReveal(root);
    initFit(root);
    initReveal(root);
    initIndex(root);
    initDemo(root);
  }

  // --- Bar ------------------------------------------------------------
  // The homepage's bar ([data-site-nav-reveal]) stays hidden while the
  // hero's call to action is on screen or below it, and slides in once the
  // visitor scrolls past it (site-home.css). Without the observer, or the
  // call to action, it simply shows.
  function initNavReveal(root) {
    var nav = root.querySelector("[data-site-nav-reveal]");
    if (!nav) {
      return;
    }
    var mark = root.querySelector(".hs-cta");
    if (!mark || typeof IntersectionObserver === "undefined") {
      nav.classList.add("is-shown");
      return;
    }
    var io = new IntersectionObserver(function (entries) {
      var e = entries[entries.length - 1];
      nav.classList.toggle("is-shown", !e.isIntersecting && e.boundingClientRect.top < 0);
    });
    io.observe(mark);
    onCleanup(function () {
      io.disconnect();
    });
  }

  // --- Reveal ---------------------------------------------------------
  // Blocks already on screen at load stay static: they show their final
  // frame and never animate.
  function initReveal(root) {
    if (reducedMotion() || typeof IntersectionObserver === "undefined") {
      return;
    }
    root.querySelectorAll("[data-home-reveal]").forEach(function (el) {
      var r = el.getBoundingClientRect();
      if (r.top < window.innerHeight && r.bottom > 0) {
        return;
      }
      setPhase(el, "armed");
      var io = new IntersectionObserver(
        function (entries) {
          if (
            entries.some(function (e) {
              return e.isIntersecting;
            })
          ) {
            io.disconnect();
            setPhase(el, "play");
          }
        },
        { rootMargin: el.getAttribute("data-reveal-margin") || "0px 0px -18% 0px", threshold: 0 },
      );
      io.observe(el);
      onCleanup(function () {
        io.disconnect();
        stopBlock(el);
      });
    });
  }

  function replay(el) {
    if (reducedMotion()) {
      return;
    }
    setPhase(el, "armed");
    // Two frames, so the armed styles apply before the animation restarts.
    requestAnimationFrame(function () {
      requestAnimationFrame(function () {
        setPhase(el, "play");
      });
    });
  }

  // setPhase moves a block to static, armed or play and starts or resets
  // whatever plays inside it.
  function setPhase(el, phase) {
    el.setAttribute("data-anim", phase);
    stopBlock(el);
    if (el.hasAttribute("data-home-type")) {
      typeBlock(el, phase);
    }
  }

  // stopBlock cancels a block's pending timers.
  function stopBlock(el) {
    clearTimeout(el.gsHomeType);
  }

  // --- Typewriter -----------------------------------------------------
  // The typed position is (i, c): lines before i are fully shown, line i
  // is typed up to c characters. A cmd line being typed shows its caret;
  // once a line finishes, the next cmd line shows empty with the caret
  // through the pause.
  function typeBlock(sec, phase) {
    var lines = Array.prototype.slice.call(sec.querySelectorAll("[data-ln]"));
    lines.sort(function (a, b) {
      return Number(a.getAttribute("data-ln")) - Number(b.getAttribute("data-ln"));
    });
    var n = lines.length;
    if (phase === "static") {
      renderType(sec, lines, n, 0, false);
      return;
    }
    renderType(sec, lines, 0, 0, false);
    if (phase !== "play") {
      return;
    }
    var i = 0;
    var c = 0;
    function charDelay() {
      return 34 + Math.random() * 46;
    }
    function step() {
      if (i >= n) {
        renderType(sec, lines, n, 0, false);
        return;
      }
      var ln = lines[i];
      var cmd = ln.getAttribute("data-cmd");
      if (cmd && c < cmd.length) {
        c += 1;
        renderType(sec, lines, i, c, true);
        sec.gsHomeType = setTimeout(step, charDelay());
        return;
      }
      i += 1;
      c = 0;
      renderType(sec, lines, i, c, true);
      var pause = Number(ln.getAttribute("data-pause")) || (cmd ? 420 : 160);
      sec.gsHomeType = setTimeout(step, pause);
    }
    sec.gsHomeType = setTimeout(step, 500);
  }

  function renderType(sec, lines, i, c, typing) {
    lines.forEach(function (ln, j) {
      var cmd = ln.getAttribute("data-cmd");
      var full = j < i;
      var typingThis = j === i && !!cmd && typing;
      ln.classList.toggle("is-hidden", !(full || typingThis));
      var text = ln.querySelector("[data-ln-text]");
      if (!text) {
        return;
      }
      text.textContent = typingThis ? cmd.slice(0, c) : cmd;
      var caret = ln.querySelector(".hm-caret");
      if (typingThis && !caret) {
        caret = document.createElement("span");
        caret.className = "hm-caret";
        caret.setAttribute("aria-hidden", "true");
        ln.appendChild(caret);
      } else if (!typingThis && caret) {
        caret.remove();
      }
    });
    if (sec.hasAttribute("data-home-mid")) {
      midStep(sec, i, sec.getAttribute("data-anim"));
    }
  }

  // --- Edit mid-stack: the rail beside the terminal -------------------
  // i is the number of finished script lines; the HTML is the frame for
  // all of them. R2 stays current through the amend and the push; only
  // gs top moves back up to R3.
  function midStep(sec, i, phase) {
    var r2 = sec.querySelector("[data-mid-r2]");
    var r3 = sec.querySelector("[data-mid-r3]");
    if (!r2 || !r3) {
      return;
    }
    var onR2 = i >= 2 && i < 8;
    r2.classList.toggle("is-approved", i < 6);
    r2.classList.toggle("is-current", onR2);
    r2.classList.toggle("is-flash", i === 6);
    r2.querySelector(".lgtm").classList.toggle("is-lost", i >= 6);
    var thread = r2.querySelector("[data-mid-thread]");
    thread.hidden = i < 1;
    thread.textContent = i >= 5 ? "resolved" : "1 thread";
    thread.style.color = i >= 5 ? "var(--c-add)" : "var(--c-amber)";
    r2.querySelector("[data-mid-revised]").hidden = i < 6;
    r3.classList.toggle("is-current", !onR2);
    r3.classList.toggle("node-pulse", i === 4 || i === 7);
    r3.querySelector("[data-mid-rebased]").hidden = i < 7;
    var caption = sec.querySelector("[data-mid-caption]");
    var narration = JSON.parse(caption.getAttribute("data-mid-caption"));
    caption.textContent = narration[Math.min(i, narration.length - 1)];
    var live = phase !== "static";
    sec.querySelector('[data-mid-lit="amber"]').classList.toggle("lit-amber", live && i >= 6);
    sec.querySelector('[data-mid-lit="green"]').classList.toggle("lit-green", live && i >= 7);
  }

  // --- FitScale -------------------------------------------------------
  // The inner box keeps its design width (its CSS width); below that the
  // box scales down uniformly to the column, no further than data-fit-min,
  // past which the right side crops so text stays legible.
  function initFit(root) {
    if (typeof ResizeObserver === "undefined") {
      return;
    }
    root.querySelectorAll("[data-home-fit]").forEach(function (outer) {
      var inner = outer.firstElementChild;
      if (!inner) {
        return;
      }
      var min = Number(outer.getAttribute("data-fit-min")) || 0;
      function update() {
        var width = inner.offsetWidth;
        if (!width) {
          return;
        }
        var s = Math.min(1, Math.max(min, outer.clientWidth / width));
        inner.style.transform = s < 1 ? "scale(" + s + ")" : "";
        outer.style.height = inner.offsetHeight * s + "px";
      }
      update();
      // update() sets outer's height, which outer's own observer sees. Run it
      // a frame later, outside the observer callback, or the browser reports
      // "ResizeObserver loop completed with undelivered notifications".
      var frame = 0;
      var ro = new ResizeObserver(function () {
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(update);
      });
      ro.observe(outer);
      ro.observe(inner);
      onCleanup(function () {
        cancelAnimationFrame(frame);
        ro.disconnect();
      });
    });
  }

  // --- The floating index ---------------------------------------------
  // Sections scrolled past get LGTM, the one being read is current, and
  // the footer names what is next. It shows once the hero scrolls away and
  // hides again before the closing CTA reaches its bottom edge.
  function initIndex(root) {
    var nav = root.querySelector("[data-home-index]");
    if (!nav) {
      return;
    }
    var items = Array.prototype.slice.call(nav.querySelectorAll("[data-home-index-item]"));
    var progress = nav.querySelector(".hm-index-progress > div");
    var next = nav.querySelector("[data-home-index-next]");
    var n = items.length;
    var frame = 0;
    function measure() {
      frame = 0;
      var line = window.innerHeight * 0.4;
      var cur = -1;
      items.forEach(function (a, i) {
        var el = document.getElementById(a.getAttribute("data-home-index-item"));
        if (el && el.getBoundingClientRect().top <= line) {
          cur = i;
        }
      });
      var hero = document.getElementById("top");
      var pastHero = hero ? hero.getBoundingClientRect().bottom < window.innerHeight * 0.55 : true;
      var cta = document.getElementById("try");
      var bottom = nav.getBoundingClientRect().top + nav.scrollHeight;
      var beforeCta = cta ? cta.getBoundingClientRect().top > bottom + 24 : true;
      nav.setAttribute("data-show", pastHero && beforeCta ? "true" : "false");
      items.forEach(function (a, i) {
        var lgtm = a.querySelector(".lgtm");
        a.classList.toggle("is-approved", i < cur);
        a.classList.toggle("is-current", i === cur);
        if (lgtm) {
          lgtm.hidden = i >= cur;
        }
        if (i === cur) {
          a.setAttribute("aria-current", "location");
        } else {
          a.removeAttribute("aria-current");
        }
      });
      progress.style.width = Math.round((Math.max(0, cur) / (n - 1)) * 100) + "%";
      var done = cur >= n - 1;
      var to = items[Math.min(cur + 1, n - 1)];
      next.setAttribute("href", done ? "#try" : "#" + to.getAttribute("data-home-index-item"));
      next.textContent = "next: " + (done ? "sign up" : to.querySelector(".title").textContent);
    }
    function queue() {
      if (!frame) {
        frame = requestAnimationFrame(measure);
      }
    }
    measure();
    window.addEventListener("scroll", queue, { passive: true });
    window.addEventListener("resize", queue);
    onCleanup(function () {
      window.removeEventListener("scroll", queue);
      window.removeEventListener("resize", queue);
      if (frame) {
        cancelAnimationFrame(frame);
      }
    });
  }

  // scrollToY is a quick eased scroll (capped, so far targets still feel
  // snappy); reduced motion jumps.
  function scrollToY(y, then) {
    if (reducedMotion()) {
      window.scrollTo(0, y);
      then();
      return;
    }
    var startY = window.scrollY;
    var dist = y - startY;
    var start = 0;
    function ease(t) {
      return t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2;
    }
    function step(ts) {
      if (!start) {
        start = ts;
      }
      var p = Math.min(1, (ts - start) / 520);
      window.scrollTo(0, startY + dist * ease(p));
      if (p < 1) {
        requestAnimationFrame(step);
      } else {
        then();
      }
    }
    requestAnimationFrame(step);
  }
  // scrollToSection scrolls to a section, offset for the sticky nav.
  function scrollToSection(id) {
    var el = document.getElementById(id);
    if (!el) {
      return;
    }
    scrollToY(el.getBoundingClientRect().top + window.scrollY - 72, function () {
      history.replaceState(history.state, "", "#" + id);
    });
  }

  // --- The live demo --------------------------------------------------
  function initDemo(root) {
    var demo = root.querySelector("[data-home-demo]");
    if (!demo || typeof IntersectionObserver === "undefined") {
      return;
    }
    var io = new IntersectionObserver(
      function (entries) {
        if (
          entries.some(function (e) {
            return e.isIntersecting;
          })
        ) {
          io.disconnect();
          loadDemo(demo);
        }
      },
      { rootMargin: "600px 0px" },
    );
    io.observe(demo);
    onCleanup(function () {
      io.disconnect();
    });
    if (reducedMotion()) {
      return;
    }
    // The tour plays while at least a third of the frame is on screen.
    demo.querySelector("[data-home-demo-chapters]").hidden = false;
    demo.querySelector("[data-home-demo-caption]").hidden = false;
    var seen = new IntersectionObserver(
      function (entries) {
        tourState(demo).inView = entries.some(function (e) {
          return e.isIntersecting;
        });
        postTour(demo);
      },
      { threshold: 0.35 },
    );
    seen.observe(demo.querySelector("[data-home-demo-frame]"));
    onCleanup(function () {
      seen.disconnect();
    });
  }

  // --- The live demo's tour ----------------------------------------------
  // The frame plays the "home" autoplay tour (ui/widgets/ui-tour
  // autoplay.ts and tours.ts). The tour asks this page what to do each
  // time a page of it loads ("ready") and reports each step's chapter; this
  // page answers play while the frame is on screen, pause when it scrolls
  // away or the visitor presses Pause, and stop once the visitor takes the
  // demo over. A hidden tab pauses it too. The strip under the frame
  // follows the chapters.
  var TOUR_MESSAGE = "gs-tour";

  function tourState(demo) {
    if (!demo.gsTour) {
      demo.gsTour = { inView: false, paused: false, handedOver: false, chapter: 0 };
    }
    return demo.gsTour;
  }
  function tourCommand(demo) {
    var st = tourState(demo);
    if (st.handedOver) {
      return "stop";
    }
    return st.inView && !st.paused && !document.hidden ? "play" : "pause";
  }
  function demoIframe(demo) {
    return demo.querySelector("[data-home-demo-frame] iframe");
  }
  // postTour tells the tour in the frame what to do now.
  function postTour(demo) {
    var iframe = demoIframe(demo);
    if (iframe && iframe.contentWindow) {
      iframe.contentWindow.postMessage(
        { type: TOUR_MESSAGE, cmd: tourCommand(demo) },
        window.location.origin,
      );
    }
    syncStrip(demo);
  }
  // restartTour reloads the frame at the start of chapter, playing.
  function restartTour(demo, chapter) {
    var st = tourState(demo);
    st.handedOver = false;
    st.paused = false;
    setDemoLive(demo, false);
    var frame = demo.querySelector("[data-home-demo-frame]");
    var url = frame.getAttribute("data-src") + "&chapter=" + chapter;
    var iframe = demoIframe(demo);
    if (iframe) {
      navigateDemo(iframe, url);
    } else {
      loadDemo(demo, url);
    }
    setChapter(demo, chapter, 0, 0);
  }

  // setChapter marks the chapter playing and restarts its bar, which fills
  // over ms from at ms in (the tour's estimate).
  function setChapter(demo, chapter, ms, at) {
    tourState(demo).chapter = chapter;
    var chapters = demo.querySelectorAll("[data-home-demo-chapter]");
    chapters.forEach(function (btn, i) {
      btn.classList.toggle("is-on", i === chapter);
      btn.classList.toggle("is-done", i < chapter);
      if (i === chapter) {
        btn.setAttribute("aria-current", "step");
      } else {
        btn.removeAttribute("aria-current");
      }
      var old = btn.querySelector(".fill");
      if (old) {
        old.remove();
      }
      if (i === chapter && ms > 0) {
        var fill = document.createElement("span");
        fill.className = "fill";
        fill.style.animationDuration = ms + "ms";
        fill.style.animationDelay = -Math.min(at, ms) + "ms";
        btn.querySelector(".bar").appendChild(fill);
      }
    });
    var caption = demo.querySelector("[data-home-demo-caption]");
    if (chapters[chapter]) {
      caption.querySelector("[data-n]").textContent = String(chapter + 1);
      caption.querySelector("[data-label]").textContent =
        chapters[chapter].querySelector(".label").textContent;
    }
    syncStrip(demo);
  }

  // syncStrip shows whether the tour is playing: the bar runs or holds, and
  // the button offers the other.
  function syncStrip(demo) {
    var playing = tourCommand(demo) === "play";
    // A phone's "Tap to open" hint gives way while the tour plays.
    demo.toggleAttribute("data-playing", playing);
    demo.querySelectorAll("[data-home-demo-chapters] .fill").forEach(function (fill) {
      fill.style.animationPlayState = playing ? "running" : "paused";
    });
    var btn = demo.querySelector("[data-home-demo-play]");
    var resting = tourState(demo).paused || tourState(demo).handedOver;
    btn.querySelector(".glyph").textContent = resting ? "▶" : "❚❚";
    btn.querySelector(".word").textContent = resting ? "Play" : "Pause";
    btn.setAttribute("aria-label", resting ? "Play" : "Pause");
  }

  // The demo frame is a console page on this origin, themed from the
  // gs_theme cookie when it loads. A theme switch here (theme.js) writes
  // the cookie and this page's data-theme; copying the attribute into the
  // frame switches a demo already loaded as well. On other pages, after a
  // boosted visit, there is no frame and this does nothing.
  new MutationObserver(function () {
    var iframe = document.querySelector("[data-home-demo-frame] iframe");
    var theme = document.documentElement.getAttribute("data-theme");
    var doc = null;
    try {
      doc = iframe && iframe.contentDocument;
    } catch (err) {
      return;
    }
    if (doc && doc.documentElement && theme) {
      doc.documentElement.setAttribute("data-theme", theme);
    }
  }).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });

  // A hidden tab pauses the tour; showing it again resumes it, if the frame
  // is still on screen.
  document.addEventListener("visibilitychange", function () {
    var demo = document.querySelector("[data-home-demo]");
    if (demo && demo.gsTour) {
      postTour(demo);
    }
  });

  window.addEventListener("message", function (evt) {
    var data = evt.data;
    if (evt.origin !== window.location.origin || !data || data.type !== TOUR_MESSAGE) {
      return;
    }
    var demo = document.querySelector("[data-home-demo]");
    var iframe = demo && demoIframe(demo);
    if (!iframe || evt.source !== iframe.contentWindow) {
      return;
    }
    if (data.event === "ready") {
      postTour(demo);
      setChapter(demo, data.chapter || 0, 0, 0);
    } else if (data.event === "step") {
      setChapter(demo, data.chapter || 0, data.chapterMs || 0, data.chapterAt || 0);
    }
  });

  // loadDemo puts the demo in its frame, at url if given. It stays out of the tab order
  // until a click hands it the pointer.
  function loadDemo(demo, url) {
    var frame = demo.querySelector("[data-home-demo-frame]");
    var existing = frame.querySelector("iframe");
    if (existing) {
      return existing;
    }
    var iframe = document.createElement("iframe");
    iframe.title = "GitStack live demo";
    iframe.tabIndex = -1;
    // With reduced motion the frame shows the demo without its tour.
    iframe.src = url || frame.getAttribute(reducedMotion() ? "data-still" : "data-src");
    iframe.addEventListener("load", function () {
      frame.setAttribute("data-loaded", "");
      if (guardDemo(iframe, frame.getAttribute("data-repo"))) {
        iframe.gsHomeReset = false;
      } else if (!iframe.gsHomeReset) {
        // The frame ended up on a page that is not the demo's (a redirect,
        // or a navigation the guard below could not see), which the
        // server refuses to frame: start the demo over, once, instead of
        // leaving the browser's error page up.
        iframe.gsHomeReset = true;
        navigateDemo(iframe, frame.getAttribute("data-src"));
      }
    });
    frame.insertBefore(iframe, frame.firstChild);
    return iframe;
  }

  // navigateDemo points a loaded frame at url without a history entry: a
  // frame's src change or link adds one to this page's history, and Back
  // would then step the demo instead of leaving the page. Only creating
  // the frame sets its src.
  function navigateDemo(iframe, url) {
    try {
      iframe.contentWindow.location.replace(url);
    } catch (e) {
      iframe.src = url;
    }
  }

  // demoFramePath reports whether path is a page of the demo repo the
  // server lets this page frame (demoFrameable in ui/server): the repo's
  // home, its files, and its reviews and stacks.
  function demoFramePath(path, repo) {
    return (
      path === repo ||
      ["/tree/", "/blob/", "/reviews/", "/branches/"].some(function (seg) {
        return path.indexOf(repo + seg) === 0;
      })
    );
  }

  // guardDemo keeps the frame on the demo: a link anywhere else (sign in,
  // docs, the namespace page, another site) opens in this tab instead,
  // since those pages refuse to be framed. Links that are not http(s)
  // (mailto:, javascript:) are left to the demo page. It reports whether
  // the frame shows a demo page at all.
  function guardDemo(iframe, repo) {
    var doc;
    try {
      doc = iframe.contentDocument;
    } catch (e) {
      return false;
    }
    if (!doc || !demoFramePath(doc.location.pathname, repo)) {
      return false;
    }
    doc.addEventListener(
      "click",
      function (evt) {
        var a = evt.target instanceof doc.defaultView.Element && evt.target.closest("a[href]");
        if (!a || !plainClick(evt)) {
          return;
        }
        var url = new URL(a.href, doc.baseURI);
        if (url.protocol !== "http:" && url.protocol !== "https:") {
          return;
        }
        if (url.origin === window.location.origin && demoFramePath(url.pathname, repo)) {
          return;
        }
        evt.preventDefault();
        evt.stopPropagation();
        window.location.assign(url.href);
      },
      true,
    );
    return true;
  }

  function setDemoLive(demo, live) {
    var iframe = demo.querySelector("[data-home-demo-frame] iframe");
    if (live) {
      demo.setAttribute("data-live", "");
    } else {
      demo.removeAttribute("data-live");
    }
    if (iframe) {
      iframe.tabIndex = live ? 0 : -1;
    }
  }

  // Leaving the frame puts the shield back, so the wheel scrolls the page
  // again; focus may stay in the demo. While the pointer is over the demo
  // its events go to the demo's document, so the first one this document
  // sees outside the frame means it left.
  document.addEventListener("pointerover", function (evt) {
    var demo = document.querySelector("[data-home-demo][data-live]");
    if (!demo || !(evt.target instanceof Node)) {
      return;
    }
    if (!demo.querySelector("[data-home-demo-frame]").contains(evt.target)) {
      setDemoLive(demo, false);
    }
  });

  // --- Delegated clicks -----------------------------------------------
  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    var t = evt.target;

    var rep = t.closest("[data-home-replay]");
    if (rep) {
      var block = rep.closest("[data-anim]");
      if (block) {
        replay(block);
      }
      return;
    }

    var shield = t.closest("[data-home-demo-shield]");
    if (shield) {
      // On a phone the shield is a link to the demo, full page.
      if (phoneWidth() || !plainClick(evt)) {
        return;
      }
      evt.preventDefault();
      var demo = shield.closest("[data-home-demo]");
      var iframe = loadDemo(demo);
      setDemoLive(demo, true);
      // The visitor drives from here: the tour stops for good.
      tourState(demo).handedOver = true;
      postTour(demo);
      // A keyboard activation moves focus into the demo; a pointer one
      // leaves it, the next click lands in the demo anyway.
      if (evt.detail === 0) {
        iframe.focus({ preventScroll: true });
      }
      return;
    }

    var chapter = t.closest("[data-home-demo-chapter]");
    if (chapter) {
      restartTour(
        chapter.closest("[data-home-demo]"),
        Number(chapter.getAttribute("data-home-demo-chapter")),
      );
      return;
    }
    var playBtn = t.closest("[data-home-demo-play]");
    if (playBtn) {
      var playDemo = playBtn.closest("[data-home-demo]");
      var st = tourState(playDemo);
      if (st.handedOver) {
        restartTour(playDemo, st.chapter);
      } else {
        st.paused = !st.paused;
        postTour(playDemo);
      }
      return;
    }

    var toggle = t.closest("[data-home-index-toggle]");
    if (toggle) {
      var open = toggle.getAttribute("aria-expanded") !== "true";
      toggle.setAttribute("aria-expanded", open ? "true" : "false");
      toggle.setAttribute("aria-label", open ? "Collapse the page index" : "Expand the page index");
      toggle.textContent = open ? "-" : "+";
      toggle.closest("[data-home-index]").querySelector("[data-home-index-body]").hidden = !open;
      return;
    }

    var top = t.closest("[data-home-index-top]");
    if (top && plainClick(evt)) {
      evt.preventDefault();
      scrollToY(0, function () {});
      return;
    }
    var jump = t.closest("[data-home-index-item], [data-home-index-next]");
    if (jump && plainClick(evt)) {
      evt.preventDefault();
      scrollToSection(jump.getAttribute("href").slice(1));
      return;
    }

    var summary = t.closest("[data-home-cmp] > summary, [data-home-faq] > summary");
    if (summary) {
      evt.preventDefault();
      toggleFold(summary.parentElement);
      return;
    }

    var copy = t.closest("[data-home-copy]");
    if (copy) {
      copyInstall(copy);
    }
  });

  // toggleFold opens or closes a folding <details> (the comparison, a
  // pricing question), animating its wrap's rows. The open state holds
  // until a close has finished, which takes the wrap's transition time.
  function toggleFold(details) {
    var wrap = details.querySelector(".hm-cmp-wrap, .hm-faq-wrap");
    clearTimeout(details.gsHomeClose);
    if (!details.open || details.hasAttribute("data-closing")) {
      details.removeAttribute("data-closing");
      if (!details.open) {
        // Snap shut with transitions off: otherwise the rows start a
        // closing transition here that the next frame reverses, and the
        // fold never visibly opens.
        wrap.setAttribute("data-snap", "");
        wrap.setAttribute("data-open", "false");
        details.open = true;
        void wrap.offsetHeight;
        wrap.removeAttribute("data-snap");
      }
      requestAnimationFrame(function () {
        requestAnimationFrame(function () {
          wrap.setAttribute("data-open", "true");
        });
      });
      return;
    }
    wrap.setAttribute("data-open", "false");
    if (reducedMotion()) {
      details.open = false;
      return;
    }
    details.setAttribute("data-closing", "");
    details.gsHomeClose = setTimeout(function () {
      details.removeAttribute("data-closing");
      details.open = false;
    }, parseFloat(getComputedStyle(wrap).transitionDuration) * 1000 || 0);
  }

  // copyInstall copies the install command; the icon turns into a green
  // check for a moment.
  function copyInstall(btn) {
    var field = btn.closest(".hm-install");
    var live = field.querySelector(".hm-sr");
    if (!navigator.clipboard || !navigator.clipboard.writeText) {
      return;
    }
    navigator.clipboard
      .writeText(btn.getAttribute("data-home-copy"))
      .then(function () {
        field.setAttribute("data-copied", "true");
        live.textContent = "Copied";
        clearTimeout(field.gsHomeCopied);
        field.gsHomeCopied = setTimeout(function () {
          field.setAttribute("data-copied", "false");
          live.textContent = "";
        }, 1600);
      })
      .catch(function () {});
  }

  // --- Page lifecycle -------------------------------------------------
  document.addEventListener("htmx:afterSettle", init);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init, { once: true });
  } else {
    init();
  }
})();
