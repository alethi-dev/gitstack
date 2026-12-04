// server-error.js: the 500 page's Try again button
// (ui/views/server_error.templ). Its Copy button is shell.js's
// data-copy-text.
//
// Served same-origin (CSP script-src 'self'), referenced with a plain
// <script src> from the full-document 500 page: one document-level delegated
// click listener, bound once.
(function () {
  window.gitstackServerError = window.gitstackServerError || {};
  var state = window.gitstackServerError;
  if (state.bound) return;
  state.bound = true;

  document.addEventListener("click", function (evt) {
    var t = evt.target;
    if (!t || !t.closest) return;
    if (t.closest("[data-server-error-retry]")) {
      window.location.reload();
    }
  });
})();
