// login.js: the local dev sign-in form on the /login and /signup pages
// (ui/views/login.templ): POST JSON to /auth/dev/login, then
// /login/continue. The waitlist form is subscribe.js.
//
// Served same-origin (CSP script-src 'self') and referenced with a plain
// <script src> from the page. A boosted visit to /login swaps the body in
// and runs it again, so the listener is document-level and bound once.
(function () {
  if (window.gsLoginBound) return;
  window.gsLoginBound = true;

  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!(form instanceof HTMLFormElement)) return;
    if (form.id === "gs-dev-login-form") {
      ev.preventDefault();
      devLogin(form);
    }
  });

  function devLogin(form) {
    var errEl = document.getElementById("gs-dev-login-err");
    var nextParam = decodeURIComponent(form.getAttribute("data-next") || "%2Fdashboard");
    var cont = form.getAttribute("data-continue");
    errEl.textContent = "";
    var handle = document.getElementById("gs-dev-handle").value.trim();
    if (!handle) return;
    var go = function () {
      window.location.assign(cont + encodeURIComponent(nextParam));
    };
    fetch(form.getAttribute("action"), {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ handle: handle }),
    })
      .then(function (res) {
        if (res.ok) {
          return res
            .json()
            .then(function (body) {
              if (nextParam === "/dashboard" && body && body.handle) {
                nextParam = "/" + encodeURIComponent(body.handle);
              }
              go();
            })
            .catch(go);
        }
        return res
          .json()
          .then(function (body) {
            var msg =
              (body && body.error && body.error.message) || "dev login failed (" + res.status + ")";
            errEl.textContent = msg;
          })
          .catch(function () {
            errEl.textContent = "dev login failed (" + res.status + ")";
          });
      })
      .catch(function () {
        errEl.textContent = "Network error";
      });
  }
})();
