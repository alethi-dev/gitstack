// login-link.js — the recovery link's page, /login/link
// (docs/design/2026-11-01-sign-in.md, "Recovery login link"; the server
// side is internal/server/httpapi/recovery.go).
//
// The link's token is the URL's fragment, which the browser never sends,
// so it stays out of access logs, Referer headers and error reports. This
// script moves it into the form's token field and clears it from the
// address bar and history; Continue posts the form. A link scanner that
// only fetches the page spends nothing.
(function () {
  var form = document.querySelector("form[data-login-link]");
  var token = window.location.hash.replace(/^#/, "");
  if (token) {
    history.replaceState(null, "", window.location.pathname + window.location.search);
  }
  if (!form) return;
  var field = form.querySelector('input[name="token"]');
  if (field) field.value = token;
})();
