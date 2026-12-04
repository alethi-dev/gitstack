// github-cards.js — auth/install popup orchestration for the GitHub Create
// and Import cards on the namespace page (ui/views/repos_github.templ).
//
// Served same-origin (CSP script-src 'self'), referenced with a plain
// <script src> from inside each card. htmx re-inserts and re-executes the
// tag whenever a card is swapped in — on a boosted navigation to the page
// or on the card's own hx-post outerHTML swap — so each swap re-runs the
// per-card sync below against the freshly rendered form state. The
// document/window listeners bind once per flow (state.bound), exactly like
// the inline predecessors of this file; being external, the script needs no
// CSP nonce and no htmx nonce re-stamping.
//
// Each <script> tag says which card it belongs to via data-gs-github-card
// ("create" or "import"), read from document.currentScript, so a create
// swap never re-syncs the import flow and vice versa.
(function () {
  // writeCheckingTab paints the just-opened placeholder tab while the
  // server decides whether GitHub needs authorization. The popup must be
  // opened synchronously in the submit's event turn (popup blockers), so
  // it briefly shows this stub instead of a blank page.
  function writeCheckingTab(authTab, title, heading, message) {
    if (!authTab || !authTab.document) return;
    var doc = authTab.document;
    doc.open();
    doc.write(
      '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" type="image/svg+xml" href="/favicon.svg"><title>' +
        title +
        ' · gitstack</title><style>@font-face{font-family:IBMPlexSans;src:url("/static/fonts/IBMPlexSans-Regular.woff2") format("woff2");font-weight:400}@font-face{font-family:IBMPlexSans;src:url("/static/fonts/IBMPlexSans-SemiBold.woff2") format("woff2");font-weight:600}@font-face{font-family:IBMPlexMono;src:url("/static/fonts/IBMPlexMono-Regular.woff2") format("woff2");font-weight:400}*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;padding:28px 16px;background:linear-gradient(90deg,rgba(255,255,255,.035) 1px,transparent 1px),linear-gradient(0deg,rgba(255,255,255,.027) 1px,transparent 1px),#0b0f14;background-size:34px 34px;color:#e6edf3;font:14px IBMPlexSans,system-ui,sans-serif}main{width:min(100%,420px);padding:30px;border:1px solid #303a49;border-radius:6px;background:rgba(22,26,33,.95);box-shadow:inset 0 1px 0 rgba(255,255,255,.035),0 22px 80px rgba(0,0,0,.42);text-align:center}.mark{display:grid;place-items:center;width:66px;height:66px;margin:0 auto 20px;border:1px solid rgba(88,166,255,.34);border-radius:5px;background:rgba(88,166,255,.12)}.mark img{width:42px;height:42px}.spinner{width:16px;height:16px;margin:18px auto 0;border:2px solid rgba(88,166,255,.24);border-top-color:#58a6ff;border-radius:999px;animation:spin .72s linear infinite}.kicker{display:block;margin-bottom:8px;color:#9fb4cc;font:11px IBMPlexMono,monospace;letter-spacing:.16em;text-transform:uppercase}h1{margin:0;color:#f0f6fc;font-size:24px;line-height:1.2}p{margin:14px 0 0;color:#9fb4cc;line-height:1.55}@keyframes spin{to{transform:rotate(360deg)}}</style></head><body><main><div class="mark"><img src="/favicon.svg" alt=""></div><span class="kicker">gitstack</span><h1>' +
        heading +
        "</h1><p>" +
        message +
        '</p><div class="spinner" aria-hidden="true"></div></main></body></html>',
    );
    doc.close();
  }

  // retryForm resends a card's form once GitHub reports back. It always
  // goes through htmx, which carries the CSRF header (shell.js) and swaps
  // the card: a native submit has no header, so the server refuses it and
  // the browser leaves the page. Without htmx it does nothing.
  function retryForm(form) {
    if (!window.htmx) return;
    window.htmx.ajax("POST", form.getAttribute("hx-post") || form.getAttribute("action"), {
      source: form,
      target: form.getAttribute("hx-target"),
      swap: form.getAttribute("hx-swap") || "outerHTML",
    });
  }

  function closeAuthTab(state) {
    if (!state.authTab || state.authTab.closed) return;
    try {
      state.authTab.postMessage({ type: "gitstack:github-import-complete" }, "*");
    } catch (_) {}
    try {
      state.authTab.close();
    } catch (_) {}
    state.authTab = null;
    state.authTabNavigated = false;
  }

  // --- Create card -----------------------------------------------------
  function syncCreate() {
    window.gitstackCreate = window.gitstackCreate || {};
    var state = window.gitstackCreate;
    if (!state.bound) {
      state.bound = true;
      document.addEventListener("htmx:beforeRequest", function (evt) {
        var elt = evt.detail && evt.detail.elt ? evt.detail.elt : evt.target;
        // The GitStack-only create never goes to GitHub.
        if (elt && elt.hasAttribute && elt.hasAttribute("data-gs-plain-create")) return;
        var form = elt && elt.id === "github-create-form" ? elt : null;
        if (!form && elt && elt.closest) {
          form = elt.closest("#github-create-form");
        }
        if (
          !form ||
          form.getAttribute("data-waiting-auth") === "true" ||
          form.getAttribute("data-waiting-install") === "true"
        )
          return;
        try {
          state.authTab = window.open("", "gitstack-github-create");
          state.authTabNavigated = false;
          if (state.authTab && state.authTab.document) {
            writeCheckingTab(
              state.authTab,
              "Preparing GitHub",
              "Preparing GitHub",
              "GitStack is checking whether GitHub needs authorization.",
            );
          }
        } catch (_) {}
      });
      window.addEventListener("message", function (event) {
        var trusted =
          event.origin === window.location.origin ||
          (state.authTab && event.source === state.authTab);
        if (!trusted) return;
        if (!event.data) return;
        var form = document.getElementById("github-create-form");
        if (!form || !window.htmx) return;
        if (
          event.data.type === "gitstack:github-app-user-authorized" &&
          form.getAttribute("data-waiting-auth") === "true"
        ) {
          retryForm(form);
        }
        if (
          event.data.type === "gitstack:github-app-installed" &&
          form.getAttribute("data-waiting-install") === "true"
        ) {
          retryForm(form);
        }
      });
    }
    var form = document.getElementById("github-create-form");
    if (!form) return;
    if (form.getAttribute("data-created") === "true") {
      closeAuthTab(state);
      return;
    }
    var nextURL = "";
    if (
      form.getAttribute("data-waiting-auth") === "true" &&
      form.getAttribute("data-open-auth") === "true"
    ) {
      nextURL = form.getAttribute("data-auth-url") || "";
    }
    if (
      form.getAttribute("data-waiting-install") === "true" &&
      form.getAttribute("data-open-install") === "true"
    ) {
      nextURL = form.getAttribute("data-install-url") || "";
    }
    if (nextURL) {
      try {
        if (state.authTab && !state.authTab.closed) {
          state.authTab.location = nextURL;
        } else {
          state.authTab = window.open(nextURL, "gitstack-github-create");
        }
        state.authTabNavigated = true;
      } catch (_) {}
    } else if (state.authTab && !state.authTab.closed && !state.authTabNavigated) {
      try {
        state.authTab.close();
      } catch (_) {}
    }
  }

  // --- Import card -----------------------------------------------------
  function syncImport() {
    window.gitstackImport = window.gitstackImport || {};
    var state = window.gitstackImport;
    if (!state.bound) {
      state.bound = true;
      document.addEventListener("htmx:beforeRequest", function (evt) {
        var elt = evt.detail && evt.detail.elt ? evt.detail.elt : evt.target;
        var form = elt && elt.id === "github-import-form" ? elt : null;
        if (!form && elt && elt.closest) {
          form = elt.closest("#github-import-form");
        }
        if (!form || form.getAttribute("data-waiting-install") === "true") return;
        try {
          state.authTab = window.open("", "gitstack-github-install");
          state.authTabNavigated = false;
          if (state.authTab && state.authTab.document) {
            writeCheckingTab(
              state.authTab,
              "Checking authorization",
              "Checking authorization",
              "GitStack is checking whether this repository is already authorized.",
            );
          }
        } catch (_) {}
      });
      window.addEventListener("message", function (event) {
        var trusted =
          event.origin === window.location.origin ||
          (state.authTab && event.source === state.authTab);
        if (!trusted) return;
        if (!event.data || event.data.type !== "gitstack:github-app-installed") return;
        var form = document.getElementById("github-import-form");
        if (!form || form.getAttribute("data-waiting-install") !== "true") return;
        if (!window.htmx) return;
        retryForm(form);
      });
    }
    var form = document.getElementById("github-import-form");
    if (!form) return;
    if (form.getAttribute("data-imported") === "true") {
      closeAuthTab(state);
      return;
    }
    if (form.getAttribute("data-waiting-install") !== "true") {
      if (state.authTab && !state.authTab.closed && !state.authTabNavigated) {
        try {
          state.authTab.close();
        } catch (_) {}
      }
      return;
    }
    var installURL = form.getAttribute("data-install-url") || "";
    if (form.getAttribute("data-open-install") === "true" && installURL) {
      try {
        if (state.authTab && !state.authTab.closed) {
          state.authTab.location = installURL;
        } else {
          state.authTab = window.open(installURL, "gitstack-github-install");
        }
        state.authTabNavigated = true;
      } catch (_) {}
    }
  }

  var card =
    document.currentScript && document.currentScript.getAttribute("data-gs-github-card");
  if (card === "create" || !card) {
    syncCreate();
  }
  if (card === "import" || !card) {
    syncImport();
  }
})();
