// admin-server.js: Admin > Server (ui/views/admin_server.templ).
//
// Continue on GitHub posts the admin's choice of owner and swaps in the
// form that carries the App's manifest to GitHub's new-app page. This
// submits that form as soon as it arrives, so one click takes the admin
// to GitHub; without the script, the form's own Continue on GitHub button
// does. The Disconnect confirm is settings.js's.
//
// Served same-origin (CSP script-src 'self'). The listener is delegated on
// the document so it survives htmx swaps; the guard makes a second load a
// no-op.
(function () {
  if (window.gitstackAdminServer) return;
  window.gitstackAdminServer = true;

  document.addEventListener("htmx:load", function (evt) {
    var elt = evt.detail && evt.detail.elt;
    if (!elt || !elt.querySelector) return;
    var form = elt.matches("form[data-admin-server-github-continue]")
      ? elt
      : elt.querySelector("form[data-admin-server-github-continue]");
    if (form) form.submit();
  });
})();
