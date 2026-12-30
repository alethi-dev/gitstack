// home-factory.js: the software factory homepage's motion and controls
// (views.HomeFactoryPage in ui/views/site_home_factory.templ). The server
// renders every scene finished and every control in its first state, so
// without this script, or with reduced motion, the page reads complete.
//
//   - The bar ([data-site-nav-reveal]) slides in once the hero's actions
//     scroll away.
//   - Scenes: a [data-hf-scene] below the fold is armed (its moving parts
//     at their start) and plays once, on its own clock, when it scrolls
//     into view. How fast the visitor scrolls changes nothing. Scenes with
//     a data-hf-turn, the seconds they take, play one after another.
//   - Loops: a [data-hf-loop] pauses while it is off screen.
//   - The agent count (1, 10, 25) changes the repo scene and its numbers.
//   - The pricing stepper moves the people and picks the plan they need.
//   - The install button copies its command.
//
// Served same-origin (CSP script-src 'self') and referenced from the page's
// body, so a boosted visit loads it again: the guard makes that a no-op,
// listeners are delegated on the document, and the observers are rebuilt on
// each visit and dropped when the page goes.
(function () {
  if (window.gsHomeFactoryLoaded) {
    return;
  }
  window.gsHomeFactoryLoaded = true;

  // --- Per-page state -------------------------------------------------
  // page is the homepage being shown: its root and its observers.
  var page = null;
  function init() {
    var root = document.querySelector("[data-home-factory]");
    if (page && page.root === root) {
      return;
    }
    if (page) {
      page.observers.forEach(function (io) {
        io.disconnect();
      });
      page = null;
    }
    if (!root) {
      return;
    }
    page = { root: root, observers: [] };
    initNavReveal(root);
    initScenes(root);
    initLoops(root);
  }

  // watch calls fn with el's latest entry each time it crosses the window
  // shrunk by margin.
  function watch(el, margin, fn) {
    var io = new IntersectionObserver(
      function (entries) {
        fn(entries[entries.length - 1], io);
      },
      { rootMargin: margin },
    );
    io.observe(el);
    page.observers.push(io);
  }

  function initNavReveal(root) {
    var nav = root.querySelector("[data-site-nav-reveal]");
    var mark = root.querySelector('[data-hf-actions="hero"]');
    if (!nav) {
      return;
    }
    if (!mark || typeof IntersectionObserver === "undefined") {
      nav.classList.add("is-shown");
      return;
    }
    watch(mark, "0px", function (e) {
      nav.classList.toggle("is-shown", !e.isIntersecting && e.boundingClientRect.top < 0);
    });
  }

  // --- Scenes ---------------------------------------------------------
  // A scene on screen or above it at load stays finished. One below plays
  // when its top is 30% of the window up from the bottom; one jumped past
  // (End, a link further down) plays when the visitor scrolls back to it.
  function initScenes(root) {
    if (
      window.matchMedia("(prefers-reduced-motion: reduce)").matches ||
      typeof IntersectionObserver === "undefined"
    ) {
      return;
    }
    var turns = []; // the armed scenes that take turns, first to last
    var free = 0; // when the last one started is done
    // takeTurns starts every scene up to el, each after the one before it.
    function takeTurns(el) {
      turns.splice(0, turns.indexOf(el) + 1).forEach(function (scene) {
        var now = performance.now();
        var at = Math.max(now, free);
        free = at + Number(scene.getAttribute("data-hf-turn")) * 1000;
        setTimeout(function () {
          scene.setAttribute("data-hf-scene", "play");
        }, at - now);
      });
    }
    root.querySelectorAll("[data-hf-scene]").forEach(function (el) {
      if (el.getBoundingClientRect().top < window.innerHeight) {
        return;
      }
      el.setAttribute("data-hf-scene", "armed");
      var turn = el.hasAttribute("data-hf-turn");
      if (turn) {
        turns.push(el);
      }
      watch(el, "0px 0px -30% 0px", function (e, io) {
        if (e.isIntersecting) {
          io.disconnect();
          if (turn) {
            takeTurns(el);
          } else {
            el.setAttribute("data-hf-scene", "play");
          }
        }
      });
    });
  }

  function initLoops(root) {
    if (typeof IntersectionObserver === "undefined") {
      return;
    }
    root.querySelectorAll("[data-hf-loop]").forEach(function (el) {
      watch(el, "0px", function (e) {
        el.setAttribute("data-hf-loop", e.isIntersecting ? "on" : "off");
      });
    });
  }

  // --- Agents ---------------------------------------------------------
  function pickAgents(btn) {
    var n = btn.getAttribute("data-hf-agents");
    btn.closest(".hf-run").setAttribute("data-hf-agents", n);
    var scale = btn.closest(".hf-scale");
    scale.querySelectorAll("button").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b === btn));
    });
    scale.querySelector("[data-hf-agents-word]").textContent = n === "1" ? "agent" : "agents";
    scale.querySelector("[data-hf-files]").textContent = btn.getAttribute("data-files");
    scale.querySelector("[data-hf-cloned]").textContent = btn.getAttribute("data-cloned");
  }

  // --- Pricing --------------------------------------------------------
  // The caps and prices come from the section's data attributes; the words
  // match hfPrice.people and hfPrice.proCost (site_home_factory.go).
  function stepPeople(btn) {
    var sec = btn.closest("[data-hf-plan]");
    function num(name) {
      return Number(sec.getAttribute(name));
    }
    var least = num("data-least");
    var free = num("data-free-up-to");
    var pro = num("data-pro-max");
    var n = num("data-hf-people") + Number(btn.getAttribute("data-hf-step"));
    n = Math.min(pro + 1, Math.max(least, n));
    var plan = n <= free ? 0 : n <= pro ? 1 : 2;
    sec.setAttribute("data-hf-people", String(n));
    sec.setAttribute("data-hf-plan", String(plan));

    var label = n + " people on private repos";
    if (n === 0) {
      label = "Public repos only";
    } else if (n === 1) {
      label = "1 person on private repos";
    } else if (n > pro) {
      label = "Over " + pro + " people on private repos";
    }
    sec.querySelector("[data-hf-people-label]").textContent = label;

    var annual = num("data-annual");
    sec.querySelector("[data-hf-pro-cost]").textContent =
      n > 1 && plan === 1
        ? "Per person a month. " +
          n +
          " people cost $" +
          n * num("data-monthly") +
          ", or $" +
          n * annual +
          " billed annually."
        : "Per person a month, or $" + annual + " billed annually. Up to " + pro + " people.";

    sec.querySelectorAll("[data-hf-plate]").forEach(function (plate) {
      var shown = Number(plate.getAttribute("data-hf-plate")) === plan;
      plate.querySelectorAll("[data-hf-person]").forEach(function (p) {
        p.classList.toggle("is-in", shown && Number(p.getAttribute("data-hf-person")) <= n);
      });
    });
  }

  // --- Install --------------------------------------------------------
  function copyInstall(btn) {
    var status = btn.parentElement.querySelector("[data-hf-copy-status]");
    if (!navigator.clipboard || !navigator.clipboard.writeText) {
      return;
    }
    navigator.clipboard
      .writeText(btn.getAttribute("data-hf-copy"))
      .then(function () {
        btn.setAttribute("data-copied", "");
        status.textContent = "Copied";
        clearTimeout(btn.gsCopiedTimer);
        btn.gsCopiedTimer = setTimeout(function () {
          btn.removeAttribute("data-copied");
          status.textContent = "";
        }, 1600);
      })
      .catch(function () {});
  }

  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    var btn = evt.target.closest("button[data-hf-agents], [data-hf-step], [data-hf-copy]");
    if (!btn) {
      return;
    }
    if (btn.hasAttribute("data-hf-agents")) {
      pickAgents(btn);
    } else if (btn.hasAttribute("data-hf-step")) {
      stepPeople(btn);
    } else {
      copyInstall(btn);
    }
  });

  // --- Page lifecycle -------------------------------------------------
  document.addEventListener("htmx:afterSettle", init);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init, { once: true });
  } else {
    init();
  }
})();
