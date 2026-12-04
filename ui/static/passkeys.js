// passkeys.js — the passkey ceremonies on the sign-in, re-authentication,
// signup and settings pages (docs/design/2026-11-01-sign-in.md, "Passkeys";
// the server side is internal/server/httpapi/passkeys.go).
//
// Every ceremony is a begin POST (the options for navigator.credentials,
// and a ceremony cookie), the browser's prompt, and a finish POST of the
// answer as JSON. The controls:
//
//   [data-passkey-signin]   sign in (login page); data-next is where to go
//   [data-passkey-reauth]   re-authenticate (re-auth page); fills the
//                           form's credential field and submits the form
//   [data-passkey-signup]   create an account (signup page; the setup
//                           page names its own data-passkey-begin and
//                           data-passkey-finish), with the
//                           handle field's value
//   form[data-passkey-add]  add a passkey named by its name field
//                           (settings); then reloads the section
//   form[data-passkey-signup-submit]  a signup form with no GitHub, whose
//                           Enter makes the passkey
//   [data-passkey-rename-*] the settings rows' inline rename
//
// Each control's status line is the nearest [data-passkey-status] in its
// [data-passkey-scope]. Served same-origin (CSP script-src 'self'), with
// document-level delegated listeners, so it keeps working across htmx
// swaps and boosted navigations, which run it again (bound once).
(function () {
  if (window.gsPasskeysBound) return;
  window.gsPasskeysBound = true;

  var supported =
    typeof window.PublicKeyCredential === "function" &&
    navigator.credentials &&
    typeof navigator.credentials.create === "function";

  // b64 is base64url without padding, the library's encoding.
  function toB64(buf) {
    var bytes = new Uint8Array(buf);
    var s = "";
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }
  function fromB64(s) {
    s = s.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atob(s);
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }
  function descriptors(list) {
    return (list || []).map(function (c) {
      var d = { type: c.type, id: fromB64(c.id) };
      if (c.transports) d.transports = c.transports;
      return d;
    });
  }

  // creationOptions and requestOptions turn the server's JSON into what
  // navigator.credentials takes: every binary field an ArrayBuffer.
  function creationOptions(opts) {
    var pk = Object.assign({}, opts.publicKey);
    pk.challenge = fromB64(pk.challenge);
    pk.user = Object.assign({}, pk.user, { id: fromB64(pk.user.id) });
    pk.excludeCredentials = descriptors(pk.excludeCredentials);
    return { publicKey: pk };
  }
  function requestOptions(opts) {
    var pk = Object.assign({}, opts.publicKey);
    pk.challenge = fromB64(pk.challenge);
    pk.allowCredentials = descriptors(pk.allowCredentials);
    return { publicKey: pk };
  }

  // credentialJSON is the browser's answer as the server reads it.
  function credentialJSON(cred) {
    var r = cred.response;
    var response = { clientDataJSON: toB64(r.clientDataJSON) };
    if (r.attestationObject) {
      response.attestationObject = toB64(r.attestationObject);
      if (typeof r.getTransports === "function") response.transports = r.getTransports();
    } else {
      response.authenticatorData = toB64(r.authenticatorData);
      response.signature = toB64(r.signature);
      if (r.userHandle) response.userHandle = toB64(r.userHandle);
    }
    var out = {
      id: cred.id,
      rawId: toB64(cred.rawId),
      type: cred.type,
      response: response,
      clientExtensionResults: cred.getClientExtensionResults
        ? cred.getClientExtensionResults()
        : {},
    };
    if (cred.authenticatorAttachment) out.authenticatorAttachment = cred.authenticatorAttachment;
    return out;
  }

  function csrfMeta() {
    var m = document.querySelector('meta[name="csrf-token"]');
    return m ? m.content : "";
  }

  // post sends body as JSON and resolves with the parsed answer; a refusal
  // rejects with {code, message, details}.
  function post(url, body, csrf) {
    var headers = { "Content-Type": "application/json" };
    if (csrf) headers["X-CSRF-Token"] = csrf;
    return fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: JSON.stringify(body || {}),
    }).then(function (res) {
      return res
        .json()
        .catch(function () {
          return {};
        })
        .then(function (data) {
          if (res.ok) return data;
          var e = (data && data.error) || {};
          throw {
            code: e.code || "http_" + res.status,
            message: e.message || "",
            details: e.details,
          };
        });
    });
  }

  // problem is the status line for a failure: the server's message, or the
  // browser's reason the prompt ended.
  function problem(err, creating) {
    if (err && err.code && err.message) return err.message;
    var name = err && err.name;
    if (name === "NotAllowedError" || name === "AbortError")
      return "The passkey prompt was closed.";
    if (name === "InvalidStateError" && creating)
      return "This device already has a passkey for this account.";
    if (name === "SecurityError") return "Passkeys need this site's own address.";
    return "Something went wrong. Try again.";
  }

  function scopeOf(el) {
    return el.closest("[data-passkey-scope]") || el.parentElement;
  }
  function setStatus(el, text) {
    var s = scopeOf(el).querySelector("[data-passkey-status]");
    if (!s) return;
    s.textContent = text || "";
    s.hidden = !text;
  }
  function busy(el, on) {
    el.disabled = on;
    el.setAttribute("aria-busy", on ? "true" : "false");
  }
  function unsupported(el) {
    setStatus(el, "This browser does not support passkeys.");
  }

  function signIn(btn) {
    if (!supported) return unsupported(btn);
    busy(btn, true);
    setStatus(btn, "");
    post("/auth/passkey/signin/begin")
      .then(function (opts) {
        return navigator.credentials.get(requestOptions(opts));
      })
      .then(function (cred) {
        return post("/auth/passkey/signin/finish", {
          credential: credentialJSON(cred),
          next: btn.getAttribute("data-next") || "",
        });
      })
      .then(function (res) {
        window.location.assign(res.redirect);
      })
      .catch(function (err) {
        busy(btn, false);
        setStatus(btn, problem(err, false));
      });
  }

  function reauth(btn) {
    if (!supported) return unsupported(btn);
    var form = btn.closest("form");
    var csrf = form && form.querySelector('input[name="csrf"]');
    var field = form && form.querySelector('input[name="credential"]');
    if (!form || !csrf || !field) return;
    busy(btn, true);
    setStatus(btn, "");
    post("/auth/passkey/reauth/begin", {}, csrf.value)
      .then(function (opts) {
        return navigator.credentials.get(requestOptions(opts));
      })
      .then(function (cred) {
        field.value = JSON.stringify(credentialJSON(cred));
        form.submit();
      })
      .catch(function (err) {
        busy(btn, false);
        setStatus(btn, problem(err, false));
      });
  }

  function signup(btn) {
    if (!supported) return unsupported(btn);
    var input = document.getElementById("gs-signup-handle");
    var handle = input ? input.value.trim() : "";
    if (!handle) {
      setStatus(btn, "Pick a handle first.");
      if (input) input.focus();
      return;
    }
    busy(btn, true);
    setStatus(btn, "");
    // The setup wizard's first account names its own ceremony.
    var begin =
      btn.getAttribute("data-passkey-begin") || "/auth/passkey/signup/begin";
    var finish =
      btn.getAttribute("data-passkey-finish") || "/auth/passkey/signup/finish";
    post(begin, { handle: handle })
      .then(function (opts) {
        return navigator.credentials.create(creationOptions(opts));
      })
      .then(function (cred) {
        return post(finish, {
          credential: credentialJSON(cred),
          next: btn.getAttribute("data-next") || "",
        });
      })
      .then(function (res) {
        window.location.assign(res.redirect);
      })
      .catch(function (err) {
        busy(btn, false);
        setStatus(btn, problem(err, true));
      });
  }

  function add(form) {
    var btn = form.querySelector('button[type="submit"]');
    if (!supported) return unsupported(form);
    var name = form.querySelector('input[name="name"]');
    var label = name ? name.value.trim() : "";
    var back =
      "/settings" + (label ? "?passkey_name=" + encodeURIComponent(label) : "") + "#sign-in";
    if (btn) busy(btn, true);
    setStatus(form, "");
    post("/auth/passkey/register/begin", { return: back }, csrfMeta())
      .then(function (opts) {
        return navigator.credentials.create(creationOptions(opts));
      })
      .then(function (cred) {
        return post(
          "/auth/passkey/register/finish",
          { name: label, credential: credentialJSON(cred), return: back },
          csrfMeta(),
        );
      })
      .then(function () {
        // The section re-renders with the new row: a full load of the
        // settings page at the section.
        if (window.location.pathname === "/settings" && window.location.search === "") {
          window.location.hash = "sign-in";
          window.location.reload();
        } else {
          window.location.assign("/settings#sign-in");
        }
      })
      .catch(function (err) {
        if (err && err.code === "reauth_required" && err.details && err.details.redirect) {
          window.location.assign(err.details.redirect);
          return;
        }
        if (btn) busy(btn, false);
        setStatus(form, problem(err, true));
      });
  }

  // The settings rows' rename: Rename swaps the row's label for a field,
  // Cancel swaps it back. The form posts through htmx.
  function renameToggle(el, open) {
    var scope = el.closest("[data-passkey-rename-scope]");
    if (!scope) return;
    var view = scope.querySelector("[data-passkey-rename-view]");
    var form = scope.querySelector("[data-passkey-rename]");
    if (!view || !form) return;
    var opener = scope.querySelector("[data-passkey-rename-open]");
    view.hidden = open;
    form.hidden = !open;
    if (opener) opener.hidden = open;
    if (open) {
      var input = form.querySelector('input[name="name"]');
      if (input) {
        input.focus();
        input.select();
      }
    } else if (opener) {
      opener.focus();
    }
  }

  document.addEventListener("click", function (ev) {
    var t = ev.target instanceof Element ? ev.target : null;
    if (!t) return;
    var el = t.closest(
      "[data-passkey-signin], [data-passkey-reauth], [data-passkey-signup], [data-passkey-rename-open], [data-passkey-rename-cancel]",
    );
    if (!el || el.disabled) return;
    if (el.hasAttribute("data-passkey-signin")) {
      ev.preventDefault();
      signIn(el);
    } else if (el.hasAttribute("data-passkey-reauth")) {
      ev.preventDefault();
      reauth(el);
    } else if (el.hasAttribute("data-passkey-signup")) {
      ev.preventDefault();
      signup(el);
    } else if (el.hasAttribute("data-passkey-rename-open")) {
      ev.preventDefault();
      renameToggle(el, true);
    } else {
      ev.preventDefault();
      renameToggle(el, false);
    }
  });

  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!(form instanceof HTMLFormElement)) return;
    if (form.hasAttribute("data-passkey-add")) {
      ev.preventDefault();
      add(form);
    } else if (form.hasAttribute("data-passkey-signup-submit")) {
      // A signup page with no GitHub: Enter in the handle field makes the
      // passkey.
      ev.preventDefault();
      var btn = form.querySelector("[data-passkey-signup]");
      if (btn && !btn.disabled) signup(btn);
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape" || !(ev.target instanceof Element)) return;
    var form = ev.target.closest("[data-passkey-rename]");
    if (form && !form.hidden) {
      ev.preventDefault();
      renameToggle(form, false);
    }
  });
})();
