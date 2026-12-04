// debug-info.js: the "Copy debug info" buttons ([data-copy-debug-info]) in
// the help menu footer and the What's new panel.
//
// A click copies a short plain-text blob a user can paste into a bug report
// or a chat: the server build, the page, the browser, the gs version, the
// account, and the time. The server-rendered facts come from pageHead's
// gs-debug-* meta tags (signed-in pages only; ui/views/layout.templ); the
// rest is read from the browser at click time.
//
// Served same-origin (CSP script-src 'self') and referenced from pageHead.
// One document-level delegated listener serves every button, including the
// ones that arrive later in htmx fragments, which carry no scripts at all.
(function () {
  if (window.gitstackDebugInfo) return;

  function meta(name) {
    var el = document.querySelector('meta[name="' + name + '"]');
    return (el && el.getAttribute("content")) || "";
  }

  // browserName is a best-effort "<browser> <major> on <os>" from the user
  // agent string. Order matters: Edge and Opera also claim Chrome, and
  // Chrome also claims Safari.
  function browserName(ua) {
    var rules = [
      [/Edg(?:e|A|iOS)?\/(\d+)/, "Edge"],
      [/OPR\/(\d+)/, "Opera"],
      [/Firefox\/(\d+)/, "Firefox"],
      [/FxiOS\/(\d+)/, "Firefox"],
      [/CriOS\/(\d+)/, "Chrome"],
      [/Chrome\/(\d+)/, "Chrome"],
      [/Version\/(\d+(?:\.\d+)?).*Safari/, "Safari"],
    ];
    var name = "Unknown browser";
    for (var i = 0; i < rules.length; i++) {
      var m = ua.match(rules[i][0]);
      if (m) {
        name = rules[i][1] + " " + m[1];
        break;
      }
    }
    var systems = [
      [/Windows NT/, "Windows"],
      [/iPhone|iPad|iPod/, "iOS"],
      [/Mac OS X|Macintosh/, "macOS"],
      [/Android/, "Android"],
      [/CrOS/, "ChromeOS"],
      [/Linux/, "Linux"],
    ];
    for (var j = 0; j < systems.length; j++) {
      if (systems[j][0].test(ua)) return name + " on " + systems[j][1];
    }
    return name;
  }

  function pad(n) {
    return n < 10 ? "0" + n : String(n);
  }

  function utcTime(d) {
    return (
      d.getUTCFullYear() +
      "-" +
      pad(d.getUTCMonth() + 1) +
      "-" +
      pad(d.getUTCDate()) +
      " " +
      pad(d.getUTCHours()) +
      ":" +
      pad(d.getUTCMinutes()) +
      " UTC"
    );
  }

  // text builds the blob. Labels pad to one column so it reads as a table
  // in any monospace paste target.
  function text() {
    var rows = [
      ["GitStack", meta("gs-debug-build") || "unknown"],
      ["Page", location.pathname],
      [
        "Browser",
        browserName(navigator.userAgent || "") +
          " · " +
          window.innerWidth +
          "x" +
          window.innerHeight,
      ],
    ];
    var gs = meta("gs-debug-gs");
    if (gs) rows.push(["gs", gs]);
    var account = meta("gs-debug-account");
    if (account) rows.push(["Account", account]);
    rows.push(["Time", utcTime(new Date())]);
    return rows
      .map(function (r) {
        return (r[0] + "          ").slice(0, 10) + r[1];
      })
      .join("\n");
  }

  function copy(value) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(value).catch(function () {
        return legacyCopy(value);
      });
    }
    return legacyCopy(value);
  }

  function legacyCopy(value) {
    return new Promise(function (resolve, reject) {
      var area = document.createElement("textarea");
      area.value = value;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      var ok = false;
      try {
        ok = document.execCommand("copy");
      } catch (_) {}
      area.remove();
      (ok ? resolve : reject)();
    });
  }

  // flash shows the result on the button for a moment: the check icon (or
  // the label alone on failure) and the matching label. Both icons are in
  // the markup, so nothing changes size.
  function flash(btn, state, label) {
    var idle = btn.getAttribute("data-copy-label") || "Copy debug info";
    btn.setAttribute("data-copy-label", idle);
    btn.setAttribute("data-copy-state", state);
    btn.setAttribute("aria-label", label);
    btn.setAttribute("title", label);
    var copyIcon = btn.querySelector("[data-copy-icon=idle]");
    var doneIcon = btn.querySelector("[data-copy-icon=done]");
    if (copyIcon && doneIcon) {
      copyIcon.hidden = state === "copied";
      doneIcon.hidden = state !== "copied";
    }
    clearTimeout(btn._gsCopyTimer);
    btn._gsCopyTimer = setTimeout(function () {
      btn.removeAttribute("data-copy-state");
      btn.setAttribute("aria-label", idle);
      btn.setAttribute("title", idle);
      if (copyIcon && doneIcon) {
        copyIcon.hidden = false;
        doneIcon.hidden = true;
      }
    }, 1500);
  }

  document.addEventListener("click", function (evt) {
    var btn =
      evt.target && evt.target.closest
        ? evt.target.closest("[data-copy-debug-info]")
        : null;
    if (!btn) return;
    evt.preventDefault();
    copy(text()).then(
      function () {
        flash(btn, "copied", "Copied");
      },
      function () {
        flash(btn, "failed", "Copy failed");
      },
    );
  });

  window.gitstackDebugInfo = { text: text, browserName: browserName };
})();
