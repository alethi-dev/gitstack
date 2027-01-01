// rewrite.js: the "Rewrite history?" dialog of a history rewrite's page
// (ui/views/repo_rewrite_page.templ). It opens and closes the dialog, and
// enables its button once the repository's name is typed; the server checks
// the name again.
//
// Served same-origin (CSP script-src 'self') and referenced from the page's
// body. Listeners are delegated on the document and the guard makes a second
// load (a boosted visit) a no-op.
(function () {
  if (window.gsRewrite) return;
  window.gsRewrite = true;

  function sync(form) {
    form.querySelector("[data-rewrite-apply]").disabled =
      form.elements.confirm.value.trim() !==
      form.getAttribute("data-rewrite-confirm");
  }

  document.addEventListener("click", function (e) {
    var dialog = document.getElementById("rewrite-dialog");
    if (!dialog || !(e.target instanceof Element)) return;
    if (e.target.closest("[data-rewrite-ask]")) {
      var form = dialog.querySelector("form");
      form.reset();
      document.getElementById("rewrite-error").replaceChildren();
      sync(form);
      dialog.showModal();
    } else if (e.target === dialog || e.target.closest("[data-rewrite-close]")) {
      // The dialog itself is only hit outside its panel, on the backdrop.
      dialog.close();
    }
  });

  document.addEventListener("input", function (e) {
    var form =
      e.target instanceof Element && e.target.closest("[data-rewrite-confirm]");
    if (form) sync(form);
  });
})();
