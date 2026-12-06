// subscribe.js: the email list's signup forms, the /login page's waitlist
// (ui/views/login.templ) and the box at the end of every blog post
// (ui/views/site_blog.templ). Each is a <form data-subscribe> whose action
// is /api/subscribe; it POSTs JSON {email, list, source, website,
// elapsed}: list is the form's hidden "list" field ("waitlist",
// "subscribers"), source its hidden "source" field ("login",
// "blog:<slug>") when it has one, website its honeypot, and elapsed how
// long the page has been open, in milliseconds.
//
// Inside the form, or tied to it by the form's id:
//   - [data-subscribe-submit] is the submit button. It shows its
//     data-busy-label while the request runs and hides once the address is
//     on the list. A button outside the form names it with form="<id>".
//   - [data-subscribe-status] shows the error, if any.
//   - [data-subscribe-done] (hidden) is shown on success; outside the form
//     it carries the form's id as its value.
// On success the address stays in its input, read-only, and the form gets
// data-success="true".
//
// Served same-origin (CSP script-src 'self') and referenced with a plain
// <script src> from the pages. A boosted visit swaps the body in and runs
// it again, so the listener is document-level and bound once.
(function () {
  if (window.gsSubscribeBound) return;
  window.gsSubscribeBound = true;

  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-subscribe")) return;
    ev.preventDefault();
    subscribe(form);
  });

  // part finds the form's element marked attr: inside the form, else (for
  // a form with an id) the one that names the form.
  function part(form, attr, outside) {
    var el = form.querySelector("[" + attr + "]");
    if (el || !form.id) return el;
    return document.querySelector(outside.replace("%s", CSS.escape(form.id)));
  }

  function subscribe(form) {
    var input = form.querySelector('input[type="email"]');
    var button = part(form, "data-subscribe-submit", '[data-subscribe-submit][form="%s"]');
    var status = part(form, "data-subscribe-status", '[data-subscribe-status="%s"]');
    var done = part(form, "data-subscribe-done", '[data-subscribe-done="%s"]');
    if (!input || !button || button.disabled) return;
    var label = button.getAttribute("data-label") || button.textContent;
    button.setAttribute("data-label", label);
    if (status) status.textContent = "";
    button.disabled = true;
    button.textContent = button.getAttribute("data-busy-label") || label;
    var body = { email: input.value.trim() };
    var list = form.elements.namedItem("list");
    if (list && list.value) body.list = list.value;
    var source = form.elements.namedItem("source");
    if (source && source.value) body.source = source.value;
    // The bot checks: the honeypot people never see, and how long the page
    // has been open (performance.now counts from navigation start).
    var website = form.elements.namedItem("website");
    body.website = website ? website.value : "";
    body.elapsed = Math.round(performance.now());
    fetch(form.getAttribute("action"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    })
      .then(function (res) {
        return res
          .json()
          .catch(function () {
            return {};
          })
          .then(function (out) {
            if (!res.ok) {
              var e = new Error(
                (out && out.error) || "Email signup is temporarily unavailable. Try again later.",
              );
              e.fromServer = true;
              throw e;
            }
            input.readOnly = true;
            button.hidden = true;
            if (done) done.hidden = false;
            form.setAttribute("data-success", "true");
            // For the site funnel (ui/widgets/analytics/track.ts); the
            // address itself never goes to analytics.
            (window.gsEvents = window.gsEvents || []).push([
              "email_subscribed",
              { list: body.list || "", source: body.source || "" },
            ]);
          });
      })
      .catch(function (err) {
        // A refusal shows the server's words; a failed fetch has none.
        if (status) {
          status.textContent = err && err.fromServer ? err.message : "Network error. Try again.";
        }
        button.disabled = false;
        button.textContent = label;
      });
  }
})();
