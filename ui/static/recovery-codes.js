// recovery-codes.js — a new set of recovery codes, /settings/recovery-codes
// (ui/views/recovery_codes.templ; the server side is
// ui/server/handlers_recovery_codes.go).
//
// Download saves the codes as a .txt file; Continue stays disabled until "I
// saved these codes" is ticked. Copy is shell.js's data-copy-text.
// Served same-origin (CSP script-src 'self') with listeners delegated from
// the document, so it needs no inline script.
(function () {
  if (window.gitstackRecoveryCodes) return;
  window.gitstackRecoveryCodes = true;

  function codes(list) {
    return Array.prototype.map.call(list.querySelectorAll("[data-recovery-code]"), function (li) {
      return li.textContent.trim();
    });
  }

  function fileText(list) {
    return [list.getAttribute("data-recovery-codes-title") || "GitStack recovery codes", ""]
      .concat(codes(list))
      .concat([""])
      .join("\n");
  }

  document.addEventListener("click", function (evt) {
    var target = evt.target && evt.target.closest ? evt.target : null;
    if (!target) return;
    var download = target.closest("[data-recovery-codes-download]");
    if (!download) return;
    var form = download.closest("form") || document;
    var list = form.querySelector("[data-recovery-codes]");
    if (!list) return;
    var blob = new Blob([fileText(list)], { type: "text/plain" });
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = list.getAttribute("data-recovery-codes-file") || "gitstack-recovery-codes.txt";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(function () {
      URL.revokeObjectURL(url);
    }, 1000);
  });

  document.addEventListener("change", function (evt) {
    var box = evt.target;
    if (!box || !box.matches || !box.matches("[data-recovery-codes-saved]")) return;
    var form = box.closest("form");
    var btn = form && form.querySelector("[data-recovery-codes-continue]");
    if (btn) btn.disabled = !box.checked;
  });
})();
