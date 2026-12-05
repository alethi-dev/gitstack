// site-docs.js: the reader frame of the docs, blog and changelog pages
// (ui/views/site_reader.templ and the pages on it).
//
//   - j / k step to the article's next / previous h2 (see below).
//   - Focus mode: f (on a page with an article, outside a field) or a
//     [data-site-focus-toggle] button toggles it, Esc leaves it. It is an
//     attribute on <html>, which boosted swaps keep, so it stays on from
//     page to page until a page without an article clears it; site.css
//     does the rest (rails fold away, the article scales up).
//   - "On this page" ([data-site-toc]): the last heading scrolled past the
//     top marks its entry (the first one before any has); a click
//     smooth-scrolls to the heading and puts its #id in the URL.
//   - On phones a left card's disclosure ([data-site-picker-toggle]) opens
//     and closes its list (data-open on the card's [data-site-picker]);
//     outside clicks and Escape close it.
//   - [data-site-copy-md] buttons copy the markdown their URL serves.
//   - A docs section's label ([data-site-sec-toggle]) folds its page list
//     away. The folded sections are remembered in localStorage and folded
//     again on every docs page, except the one holding the current page.
//   - The blog rail's Contents / Map tabs ([data-blog-rail-tab]).
//   - A heading the reader is taken to flashes blue (see Arrival below).
//   - Images in the article open full size in a lightbox (see below).
//   - Screen-capture videos play while on screen and pause on a click.
//
// The search modal and the blog minimap are Solid islands
// (ui/widgets/site-search, site-minimap), not part of this file.
//
// Served same-origin (CSP script-src 'self') and referenced from the
// pages' bodies, so a boosted visit loads it again; listeners are delegated
// on the document and the guard makes a second load a no-op.
(function () {
  if (window.gsSiteDocsLoaded) {
    return;
  }
  window.gsSiteDocsLoaded = true;

  // A heading counts as current once it reaches this far from the top: 80px,
  // or 16px below a post's card header where it sticks under the bar.
  function scrollOffset() {
    var head = document.querySelector(".rd-article-post > .rd-card-head");
    var cs = head && getComputedStyle(head);
    if (!cs || cs.position !== "sticky") {
      return 80;
    }
    return parseFloat(cs.top) + head.offsetHeight + 16;
  }
  var COPIED_MS = 1400;

  function reducedMotion() {
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }
  function behavior() {
    return reducedMotion() ? "auto" : "smooth";
  }
  function inField(el) {
    return (
      el instanceof HTMLInputElement ||
      el instanceof HTMLTextAreaElement ||
      el instanceof HTMLSelectElement ||
      (el instanceof HTMLElement && el.isContentEditable)
    );
  }
  function searchOpen() {
    return !!document.querySelector("[data-site-search-popup]");
  }

  // --- Focus mode -------------------------------------------------------
  var root = document.documentElement;
  function readerPage() {
    return !!document.querySelector("[data-site-reader]");
  }
  // toggleFocus is setFocus for the reader's own toggles (the buttons, f,
  // Esc). Where the browser has view transitions, the bar's Focus button and
  // the fixed Exit focus button share one view-transition-name
  // (site-docs.css), so the one morphs into the other instead of both
  // showing while the bar slides away.
  function toggleFocus(on) {
    var reduce = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (document.startViewTransition && !reduce) {
      // data-site-focus-switch scopes site-docs.css's "no page cross-fade"
      // to this transition, so a theme switch keeps its fade.
      root.setAttribute("data-site-focus-switch", "");
      document
        .startViewTransition(function () {
          setFocus(on);
        })
        .finished.finally(function () {
          root.removeAttribute("data-site-focus-switch");
        });
      return;
    }
    setFocus(on);
  }
  function setFocus(on) {
    root.toggleAttribute("data-site-focus", on);
    document.querySelectorAll(".sd-focus-btn").forEach(function (btn) {
      btn.setAttribute("aria-label", on ? "Exit focus mode" : "Enter focus mode");
      btn.setAttribute("title", on ? "Exit focus mode (Esc)" : "Focus mode (f)");
    });
  }

  // --- On this page -----------------------------------------------------
  // Tracking pauses while a click's smooth scroll runs, so the marker goes
  // straight to the clicked entry instead of stepping through the ones it
  // passes.
  var trackingPaused = false;
  function markTOC(id) {
    document.querySelectorAll("[data-site-toc]").forEach(function (toc) {
      toc.querySelectorAll("[data-site-toc-link]").forEach(function (a) {
        a.classList.toggle("is-active", a.getAttribute("data-site-toc-link") === id);
      });
    });
  }
  function trackTOC() {
    if (trackingPaused) {
      return;
    }
    var toc = document.querySelector("[data-site-toc]");
    if (!toc) {
      return;
    }
    var current = null;
    var offset = scrollOffset();
    var links = toc.querySelectorAll("[data-site-toc-link]");
    for (var i = 0; i < links.length; i++) {
      var id = links[i].getAttribute("data-site-toc-link");
      var el = document.getElementById(id);
      // A target the changelog filter hid has no place on the page.
      if (!el || el.closest("[hidden]")) {
        continue;
      }
      current = current || id;
      // A pixel of slack: a scroll to a heading can stop a fraction short.
      if (el.getBoundingClientRect().top <= offset + 1) {
        current = id;
      } else {
        break;
      }
    }
    if (current) {
      markTOC(current);
    }
  }
  // cancelResume drops the pending resume of an earlier scrollToEntry, so a
  // second jump made while the first still scrolls (j j) keeps tracking
  // paused until its own scroll ends.
  var cancelResume = null;
  function scrollToEntry(id) {
    trackingPaused = true;
    markTOC(id);
    if (cancelResume) {
      cancelResume();
    }
    var stop = function () {
      clearTimeout(timer);
      window.removeEventListener("scrollend", resume);
      cancelResume = null;
    };
    var resume = function () {
      stop();
      trackingPaused = false;
    };
    cancelResume = stop;
    // scrollend is missing in older Safari; the timer covers it.
    var timer = setTimeout(resume, 1000);
    window.addEventListener("scrollend", resume, { once: true });
    var el = document.getElementById(id);
    if (el) {
      history.replaceState(history.state, "", "#" + id);
      var offset = scrollOffset();
      var top = el.getBoundingClientRect().top + window.scrollY - offset;
      window.scrollTo({ top: Math.max(0, top), behavior: behavior() });
      arrive(el, offset);
    }
  }
  var tocQueued = false;
  window.addEventListener(
    "scroll",
    function () {
      if (!tocQueued) {
        tocQueued = true;
        requestAnimationFrame(function () {
          tocQueued = false;
          trackTOC();
        });
      }
    },
    { passive: true },
  );

  // --- j / k between sections ------------------------------------------
  // j scrolls to the next h2 of the article, k back to the start of the
  // section the reader is in (or the one before, from its start; to the top
  // of the page from the first). They go through scrollToEntry, like a
  // contents click: the hash, the contents marker and the highlight follow.
  // A press while that scroll is still running steps on from where it is
  // headed rather than from where the page is mid-scroll.
  var stepTarget = null;
  function sectionHeadings() {
    return Array.prototype.filter.call(
      document.querySelectorAll("[data-site-article] .site-prose h2[id]"),
      function (h) {
        return h.getClientRects().length > 0;
      },
    );
  }
  function stepSection(dir) {
    var hs = sectionHeadings();
    if (!hs.length) {
      return false;
    }
    var target;
    var from = trackingPaused && stepTarget ? hs.indexOf(stepTarget) : -1;
    if (from >= 0) {
      target = from + dir;
    } else {
      var cur = -1;
      var offset = scrollOffset();
      for (var i = 0; i < hs.length; i++) {
        if (hs[i].getBoundingClientRect().top <= offset + 2) {
          cur = i;
        }
      }
      if (dir > 0) {
        target = cur + 1;
      } else {
        var inside = cur >= 0 && hs[cur].getBoundingClientRect().top < offset - 2;
        target = inside ? cur : cur - 1;
      }
    }
    if (target >= hs.length) {
      return false;
    }
    if (target < 0) {
      stepTarget = null;
      history.replaceState(history.state, "", window.location.pathname + window.location.search);
      window.scrollTo({ top: 0, behavior: behavior() });
      return true;
    }
    stepTarget = hs[target];
    scrollToEntry(stepTarget.id);
    return true;
  }

  // --- Arrival highlight ------------------------------------------------
  // A heading the reader is taken to (the contents list, a #heading link
  // or a page loaded at one, a search hit, j / k) flashes a blue tint once
  // the scroll there settles, so the eye finds where it landed. The CSS
  // fades it out over ARRIVE_MS (a static tint under reduced motion); the
  // class comes off after. Search and the minimap are islands and say so
  // with a "site:arrive" event whose detail is the heading's id.
  var ARRIVE_MS = 1500;
  var arriveToken = null;
  function arrivalTarget(id) {
    var el = id && document.getElementById(id);
    return el && el.matches("[data-site-article] .site-prose :is(h2, h3)") ? el : null;
  }
  function flashHeading(el) {
    el.classList.remove("is-arrived");
    // A reflow between, so a second arrival restarts the fade.
    void el.offsetWidth;
    el.classList.add("is-arrived");
    clearTimeout(el.gsArriveTimer);
    el.gsArriveTimer = setTimeout(function () {
      el.classList.remove("is-arrived");
    }, ARRIVE_MS);
  }
  // arrive flashes el once the page has stopped scrolling for a few frames
  // (or after ARRIVE_MS, whichever comes first). Polling scrollY covers a
  // smooth scroll, an instant jump, and no scroll at all alike.
  //
  // align, when set, is where the scroll meant to put el's top. Images
  // above the target load lazily as a long scroll passes them and push it
  // down, so a scroll can settle short; then arrive scrolls the rest of the
  // way (twice at most) before the flash.
  function arrive(el, align) {
    if (!el) {
      return;
    }
    var token = {};
    arriveToken = token;
    var start = performance.now();
    var lastY = window.scrollY;
    var still = 0;
    var fixes = 0;
    var tick = function () {
      if (arriveToken !== token) {
        return;
      }
      var now = performance.now();
      var y = window.scrollY;
      still = y === lastY ? still + 1 : 0;
      lastY = y;
      var settled = still >= 4 && now - start > 80;
      if (settled && align != null && fixes < 2) {
        var off = el.getBoundingClientRect().top - align;
        var room = document.documentElement.scrollHeight - window.innerHeight - y;
        if (Math.abs(off) > 2 && (off < 0 || room > 2)) {
          fixes++;
          start = now;
          still = 0;
          window.scrollTo({ top: Math.max(0, y + off), behavior: behavior() });
          requestAnimationFrame(tick);
          return;
        }
      }
      if (settled || now - start > ARRIVE_MS) {
        arriveToken = null;
        flashHeading(el);
        return;
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }
  function arriveAtHash() {
    var hash = window.location.hash.slice(1);
    if (hash) {
      try {
        arrive(arrivalTarget(decodeURIComponent(hash)));
      } catch (e) {
        // A malformed escape names no heading.
      }
    }
  }
  window.addEventListener("hashchange", arriveAtHash);
  document.addEventListener("site:arrive", function (evt) {
    arrive(arrivalTarget(evt.detail));
  });

  // --- Phone disclosures -----------------------------------------------
  function setPicker(toggle, open) {
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
    var label = toggle.getAttribute("aria-label") || "";
    toggle.setAttribute("aria-label", label.replace(/^(Show|Hide) /, open ? "Hide " : "Show "));
    var picker = toggle.closest("[data-site-picker]");
    if (picker) {
      picker.toggleAttribute("data-open", open);
    }
  }
  function closePickers(except) {
    document
      .querySelectorAll('[data-site-picker-toggle][aria-expanded="true"]')
      .forEach(function (t) {
        if (t !== except) {
          setPicker(t, false);
        }
      });
  }

  // --- Copy markdown ----------------------------------------------------
  // The markdown is fetched when the button is pressed. Handing the
  // clipboard a promise (ClipboardItem) keeps the click's user activation
  // through the fetch, which Safari requires; elsewhere the text is
  // fetched first and written after.
  function copyMarkdown(btn) {
    var url = btn.getAttribute("data-site-copy-md");
    var text = fetch(url, { credentials: "same-origin" }).then(function (res) {
      if (!res.ok) {
        throw new Error("markdown " + res.status);
      }
      return res.text();
    });
    var write;
    if (window.ClipboardItem && navigator.clipboard && navigator.clipboard.write) {
      write = navigator.clipboard.write([
        new ClipboardItem({
          "text/plain": text.then(function (t) {
            return new Blob([t], { type: "text/plain" });
          }),
        }),
      ]);
    } else if (navigator.clipboard && navigator.clipboard.writeText) {
      write = text.then(function (t) {
        return navigator.clipboard.writeText(t);
      });
    } else {
      return;
    }
    // Only confirm a copy that landed.
    write.then(
      function () {
        var label = btn.getAttribute("aria-label");
        btn.setAttribute("data-copied", "");
        btn.setAttribute("aria-label", "Copied");
        clearTimeout(btn.gsCopiedTimer);
        btn.gsCopiedTimer = setTimeout(function () {
          btn.removeAttribute("data-copied");
          btn.setAttribute("aria-label", label);
        }, COPIED_MS);
      },
      function () {},
    );
  }

  // --- Blog rail tabs ---------------------------------------------------
  function selectTab(rail, value) {
    rail.querySelectorAll("[data-blog-rail-tab]").forEach(function (tab) {
      var on = tab.getAttribute("data-blog-rail-tab") === value;
      tab.setAttribute("aria-selected", on ? "true" : "false");
      tab.setAttribute("tabindex", on ? "0" : "-1");
      if (on) {
        var panel = rail.querySelector('[role="tabpanel"]');
        if (panel) {
          panel.setAttribute("aria-labelledby", tab.id);
        }
      }
    });
    rail.querySelectorAll("[data-blog-rail-view]").forEach(function (view) {
      view.hidden = view.getAttribute("data-blog-rail-view") !== value;
    });
    rail.classList.toggle("is-map", value === "map");
  }

  // --- Image lightbox ---------------------------------------------------
  // An image in the article's prose that the lightbox would show bigger
  // than it shows in the column gets data-site-zoom and button semantics;
  // a click, Enter or Space opens it full size in a modal <dialog> over the
  // dimmed page, and Esc, a click anywhere or the close button closes it,
  // handing focus back to the image. A themed diagram's pair zooms as one,
  // from its frame, showing whichever variant the theme shows.
  //
  // Zoomable is decided by size: a raster opens at most at its natural
  // size, an SVG as large as the window allows, both fitted to the window,
  // and only an image that would grow by ZOOM_GAIN or more is worth it
  // (a phone column is about as wide as the window, so a phone rarely
  // zooms).
  var ZOOM_GAIN = 1.25;
  var lightbox = null;
  var lightboxTrigger = null;
  function zoomTargets() {
    var out = [];
    document.querySelectorAll("[data-site-article] .site-prose img").forEach(function (img) {
      var themed = img.closest(".site-themed");
      if (img.closest("a")) {
        return;
      }
      if (!themed) {
        out.push(img);
      } else if (out.indexOf(themed) < 0) {
        out.push(themed);
      }
    });
    return out;
  }
  // shownImage is the <img> a zoom target shows: itself, or the variant of a
  // themed pair the theme shows.
  function shownImage(target) {
    if (target instanceof HTMLImageElement) {
      return target;
    }
    var imgs = target.querySelectorAll("img");
    for (var i = 0; i < imgs.length; i++) {
      if (imgs[i].getClientRects().length > 0) {
        return imgs[i];
      }
    }
    return null;
  }
  function isSVG(img) {
    return /\.svg(?:[?#]|$)/i.test(img.currentSrc || img.src);
  }
  // lightboxSize is the size img opens at: fitted to the window less a
  // gutter, never past a raster's natural size.
  function lightboxSize(img) {
    var w = img.naturalWidth;
    var h = img.naturalHeight;
    if (!w || !h) {
      return null;
    }
    var pad = window.innerWidth < 820 ? 16 : 48;
    var scale = Math.min((window.innerWidth - 2 * pad) / w, (window.innerHeight - 2 * pad) / h);
    if (!isSVG(img)) {
      scale = Math.min(scale, 1);
    }
    return { w: Math.round(w * scale), h: Math.round(h * scale) };
  }
  function markZoomable() {
    zoomTargets().forEach(function (target) {
      var img = shownImage(target);
      var size = img && img.complete ? lightboxSize(img) : null;
      var width = img ? img.getBoundingClientRect().width : 0;
      var on = !!size && width > 0 && size.w >= width * ZOOM_GAIN;
      if (on === target.hasAttribute("data-site-zoom")) {
        return;
      }
      if (on) {
        target.setAttribute("data-site-zoom", "");
        target.setAttribute("role", "button");
        target.setAttribute("tabindex", "0");
        target.setAttribute("aria-haspopup", "dialog");
        target.setAttribute("aria-label", "Enlarge image: " + (img.getAttribute("alt") || ""));
      } else {
        ["data-site-zoom", "role", "tabindex", "aria-haspopup", "aria-label"].forEach(function (a) {
          target.removeAttribute(a);
        });
      }
    });
  }
  var zoomQueued = false;
  function queueMarkZoomable() {
    if (!zoomQueued) {
      zoomQueued = true;
      requestAnimationFrame(function () {
        zoomQueued = false;
        markZoomable();
      });
    }
  }
  // A dialog a boosted swap took off the page no longer counts as open.
  function lightboxOpen() {
    return !!(lightbox && lightbox.isConnected && lightbox.open);
  }
  // The dialog is built on first use, and again after a boosted swap
  // replaced the body it lived in.
  function ensureLightbox() {
    if (lightbox && lightbox.isConnected) {
      return lightbox;
    }
    lightbox = document.createElement("dialog");
    lightbox.className = "sd-lightbox";
    lightbox.setAttribute("aria-label", "Enlarged image");
    var img = document.createElement("img");
    img.className = "sd-lightbox-img";
    var close = document.createElement("button");
    close.type = "button";
    close.className = "sd-lightbox-close";
    close.setAttribute("aria-label", "Close");
    close.innerHTML =
      '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"></path></svg>';
    lightbox.append(img, close);
    // Any click closes it: the image, the dimmed page around it, the button.
    lightbox.addEventListener("click", function () {
      lightbox.close();
    });
    lightbox.addEventListener("close", function () {
      img.removeAttribute("src");
      if (lightboxTrigger && lightboxTrigger.isConnected) {
        lightboxTrigger.focus({ preventScroll: true });
      }
      lightboxTrigger = null;
    });
    document.body.appendChild(lightbox);
    return lightbox;
  }
  function openLightbox(target) {
    var shown = shownImage(target);
    var size = shown && lightboxSize(shown);
    if (!size) {
      return;
    }
    var dialog = ensureLightbox();
    var img = dialog.querySelector(".sd-lightbox-img");
    img.src = shown.currentSrc || shown.src;
    img.alt = shown.getAttribute("alt") || "";
    img.style.width = size.w + "px";
    img.style.height = size.h + "px";
    lightboxTrigger = target;
    dialog.showModal();
    dialog.querySelector(".sd-lightbox-close").focus({ preventScroll: true });
  }
  // Images load lazily and the column changes width (focus mode, a resize),
  // so zoomability is decided again whenever either happens.
  document.addEventListener(
    "load",
    function (evt) {
      if (evt.target instanceof HTMLImageElement && evt.target.closest("[data-site-article]")) {
        queueMarkZoomable();
      }
    },
    true,
  );
  var articleObserver = window.ResizeObserver ? new ResizeObserver(queueMarkZoomable) : null;
  window.addEventListener("resize", queueMarkZoomable);

  // --- Videos -----------------------------------------------------------
  // The site markdown renders the screen captures in a post, a docs page or
  // a changelog entry as muted, looping videos ([data-site-video] frames)
  // with no autoplay. A video plays while enough of it is on screen and
  // pauses when it leaves, so captures the reader has scrolled past cost
  // nothing. Under reduced motion none starts
  // on its own; the frame shows a play button instead. The button over each
  // video toggles it, and the reader's choice sticks: one they paused stays
  // paused when it scrolls back in, and one they started resumes.
  // data-state on the frame (idle, playing, paused) picks the glyph.
  var VIDEO_VISIBLE = 0.35;
  var VIDEO_FRAMES = "[data-site-article] [data-site-video], [data-changelog] [data-site-video]";
  var videoObserver = null;
  function videoWanted(frame) {
    if (!frame.gsVisible) {
      return false;
    }
    if (frame.gsIntent) {
      return frame.gsIntent === "play";
    }
    return !reducedMotion();
  }
  function syncVideo(frame) {
    var video = frame.querySelector("video");
    if (!video) {
      return;
    }
    if (videoWanted(frame)) {
      var playing = video.play();
      if (playing && playing.catch) {
        playing.catch(function () {});
      }
    } else if (!video.paused) {
      video.pause();
    }
    showVideoState(frame);
  }
  function showVideoState(frame) {
    var video = frame.querySelector("video");
    var toggle = frame.querySelector("[data-site-video-toggle]");
    if (!video || !toggle) {
      return;
    }
    var state = !video.paused ? "playing" : !frame.gsIntent && reducedMotion() ? "idle" : "paused";
    frame.setAttribute("data-state", state);
    toggle.setAttribute("aria-label", state === "playing" ? "Pause animation" : "Play animation");
  }
  function setupVideos() {
    if (videoObserver) {
      videoObserver.disconnect();
      videoObserver = null;
    }
    var frames = document.querySelectorAll(VIDEO_FRAMES);
    if (!frames.length) {
      return;
    }
    if (window.IntersectionObserver) {
      videoObserver = new IntersectionObserver(
        function (entries) {
          entries.forEach(function (entry) {
            entry.target.gsVisible =
              entry.isIntersecting && entry.intersectionRatio >= VIDEO_VISIBLE;
            syncVideo(entry.target);
          });
        },
        { threshold: [0, VIDEO_VISIBLE] },
      );
    }
    frames.forEach(function (frame) {
      showVideoState(frame);
      if (videoObserver) {
        videoObserver.observe(frame);
      }
    });
  }
  function toggleVideo(frame) {
    var video = frame.querySelector("video");
    if (!video) {
      return;
    }
    frame.gsIntent = video.paused ? "play" : "pause";
    // A video the reader starts by hand plays whether or not the observer
    // has reported it yet.
    if (frame.gsIntent === "play") {
      frame.gsVisible = true;
    }
    syncVideo(frame);
  }
  // Media events do not bubble; capture sees every video's play and pause.
  ["play", "pause"].forEach(function (type) {
    document.addEventListener(
      type,
      function (evt) {
        var frame =
          evt.target instanceof HTMLVideoElement && evt.target.closest("[data-site-video]");
        if (frame) {
          showVideoState(frame);
        }
      },
      true,
    );
  });
  if (window.matchMedia) {
    var motionQuery = window.matchMedia("(prefers-reduced-motion: reduce)");
    if (motionQuery.addEventListener) {
      motionQuery.addEventListener("change", function () {
        document.querySelectorAll(VIDEO_FRAMES).forEach(syncVideo);
      });
    }
  }

  // --- Folding docs sections ----------------------------------------------
  // Folded sections are kept by key ([data-site-sec]) in localStorage. The
  // docs card and the focus-mode rail both list the sections, so a fold
  // applies to every copy of the section on the page.
  var FOLDED_KEY = "gs-docs-folded";
  function foldedSections() {
    try {
      var v = JSON.parse(localStorage.getItem(FOLDED_KEY) || "[]");
      return Array.isArray(v) ? v : [];
    } catch (e) {
      return [];
    }
  }
  function saveFolded(keys) {
    try {
      localStorage.setItem(FOLDED_KEY, JSON.stringify(keys));
    } catch (e) {
      // Storage off: the fold lasts until the next page.
    }
  }
  // setFolded folds or unfolds every copy of a section, sliding the list
  // when slide is set (a click) and motion is allowed. The slide starts
  // from the list's height on screen, so a second click mid-slide turns it
  // back from where it is. A fold lands (data-closed) when its slide ends.
  var FOLD_MS = 220;
  var foldMotion = window.matchMedia("(prefers-reduced-motion: reduce)");
  function setFolded(key, folded, slide) {
    document.querySelectorAll('[data-site-sec="' + key + '"]').forEach(function (sec) {
      var btn = sec.querySelector("[data-site-sec-toggle]");
      if (btn) {
        btn.setAttribute("aria-expanded", folded ? "false" : "true");
      }
      var list = sec.querySelector(".rd-list");
      var sub = sec.querySelector(".rd-sub");
      if (!slide || foldMotion.matches || !list || !list.animate) {
        sec.toggleAttribute("data-closed", folded);
        return;
      }
      var from = sec.hasAttribute("data-closed") ? 0 : list.getBoundingClientRect().height;
      list.getAnimations().forEach(function (a) {
        a.cancel();
      });
      sub.getAnimations().forEach(function (a) {
        a.cancel();
      });
      sec.removeAttribute("data-closed");
      var full = list.getBoundingClientRect().height;
      var shut = { height: "0px", paddingTop: "0px", paddingBottom: "0px" };
      var at = from === 0 ? shut : { height: from + "px" };
      var opts = { duration: FOLD_MS * Math.abs((folded ? from : full - from) / (full || 1)), easing: "ease" };
      list.style.overflow = "hidden";
      var anim = list.animate(folded ? [at, shut] : [at, { height: full + "px" }], opts);
      sub.animate(folded ? [{ paddingBottom: "2px" }, { paddingBottom: "10px" }] : [{ paddingBottom: "10px" }, { paddingBottom: "2px" }], opts);
      // A cancelled slide's event arrives after the next slide started, so
      // only the last slide running clears the overflow it set.
      function settle() {
        if (list.getAnimations().length === 0) {
          list.style.overflow = "";
        }
      }
      anim.onfinish = function () {
        if (folded) {
          sec.setAttribute("data-closed", "");
        }
        settle();
      };
      anim.oncancel = settle;
    });
  }
  // applyFolded restores the remembered folds without animating them:
  // data-site-sec-instant turns the transitions off until two frames on,
  // after the folded state has been drawn once.
  function applyFolded() {
    root.setAttribute("data-site-sec-instant", "");
    requestAnimationFrame(function () {
      requestAnimationFrame(function () {
        root.removeAttribute("data-site-sec-instant");
      });
    });
    var keep = {};
    document.querySelectorAll("[data-site-sec] .rd-row.is-active").forEach(function (row) {
      keep[row.closest("[data-site-sec]").getAttribute("data-site-sec")] = true;
    });
    foldedSections().forEach(function (key) {
      if (!keep[key]) {
        setFolded(key, true, false);
      }
    });
  }
  function toggleFolded(btn) {
    var key = btn.closest("[data-site-sec]").getAttribute("data-site-sec");
    var folded = btn.getAttribute("aria-expanded") === "true";
    setFolded(key, folded, true);
    var keys = foldedSections().filter(function (k) {
      return k !== key;
    });
    if (folded) {
      keys.push(key);
    }
    saveFolded(keys);
  }

  // --- Page setup -------------------------------------------------------
  function setup() {
    applyFolded();
    if (!readerPage()) {
      setFocus(false);
    } else {
      setFocus(root.hasAttribute("data-site-focus"));
    }
    trackTOC();
    if (articleObserver) {
      articleObserver.disconnect();
      var article = document.querySelector("[data-site-article]");
      if (article) {
        articleObserver.observe(article);
      }
    }
    markZoomable();
    setupVideos();
    arriveAtHash();
  }
  document.addEventListener("htmx:afterSettle", setup);
  setup();

  document.addEventListener("keydown", function (evt) {
    // The open lightbox owns the keyboard: Esc closes it (the dialog's own
    // cancel), and no page shortcut runs underneath it.
    if (lightboxOpen()) {
      return;
    }
    var zoom = evt.target instanceof Element && evt.target.closest("[data-site-zoom]");
    if (zoom && (evt.key === "Enter" || evt.key === " ")) {
      evt.preventDefault();
      openLightbox(zoom);
      return;
    }
    if (evt.key === "Escape") {
      var picker = document.querySelector('[data-site-picker-toggle][aria-expanded="true"]');
      if (picker) {
        setPicker(picker, false);
        return;
      }
      if (root.hasAttribute("data-site-focus") && !searchOpen()) {
        toggleFocus(false);
      }
      return;
    }
    if (
      evt.key === "f" &&
      !evt.metaKey &&
      !evt.ctrlKey &&
      !evt.altKey &&
      !searchOpen() &&
      readerPage() &&
      !inField(evt.target)
    ) {
      toggleFocus(!root.hasAttribute("data-site-focus"));
      return;
    }
    if (
      (evt.key === "j" || evt.key === "k") &&
      !evt.metaKey &&
      !evt.ctrlKey &&
      !evt.altKey &&
      !searchOpen() &&
      readerPage() &&
      !inField(evt.target) &&
      stepSection(evt.key === "j" ? 1 : -1)
    ) {
      evt.preventDefault();
    }
  });

  document.addEventListener("keydown", function (evt) {
    if (evt.key !== "ArrowLeft" && evt.key !== "ArrowRight") {
      return;
    }
    var tab = evt.target instanceof Element && evt.target.closest("[data-blog-rail-tab]");
    var rail = tab && tab.closest("[data-blog-rail]");
    if (!rail) {
      return;
    }
    evt.preventDefault();
    var tabs = Array.prototype.slice.call(rail.querySelectorAll("[data-blog-rail-tab]"));
    // ArrowRight moves to the next tab, ArrowLeft to the previous, wrapping.
    var step = evt.key === "ArrowRight" ? 1 : tabs.length - 1;
    var next = tabs[(tabs.indexOf(tab) + step) % tabs.length];
    selectTab(rail, next.getAttribute("data-blog-rail-tab"));
    next.focus();
  });

  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    var picker = evt.target.closest("[data-site-picker-toggle]");
    if (!evt.target.closest("[data-site-picker]")) {
      closePickers(null);
    }
    if (picker) {
      setPicker(picker, picker.getAttribute("aria-expanded") !== "true");
      return;
    }

    var fold = evt.target.closest("[data-site-sec-toggle]");
    if (fold) {
      toggleFolded(fold);
      return;
    }

    if (evt.target.closest("[data-site-focus-toggle]")) {
      toggleFocus(!root.hasAttribute("data-site-focus"));
      return;
    }

    var zoom = evt.target.closest("[data-site-zoom]");
    if (zoom) {
      openLightbox(zoom);
      return;
    }

    var videoToggle = evt.target.closest("[data-site-video-toggle]");
    var videoFrame = videoToggle && videoToggle.closest("[data-site-video]");
    if (videoFrame) {
      toggleVideo(videoFrame);
      return;
    }

    var copy = evt.target.closest("[data-site-copy-md]");
    if (copy) {
      copyMarkdown(copy);
      return;
    }

    var tab = evt.target.closest("[data-blog-rail-tab]");
    var rail = tab && tab.closest("[data-blog-rail]");
    if (rail) {
      selectTab(rail, tab.getAttribute("data-blog-rail-tab"));
      return;
    }

    var entry = evt.target.closest("[data-site-toc-link]");
    if (entry) {
      if (evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.button !== 0) {
        return;
      }
      evt.preventDefault();
      scrollToEntry(entry.getAttribute("data-site-toc-link"));
    }
  });
})();
