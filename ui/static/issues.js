// Issues pages: the list's filter menus, the new-issue form and the label
// and assignee pickers. Served at /static/issues.js from the list, the
// new-issue form and the issue page.
// Every listener is delegated from the document, so the page works after
// a boosted navigation and holds no inline script (CSP). A boosted visit
// runs the script again, so the guard keeps one set of listeners: a
// second set would post the form twice (two issues) and open each picker
// only to close it again.
//
//   - [data-issue-form] posts {title, body, tracker, labels, assignees} as
//     JSON to its data-api and opens the new issue.
//   - [data-issue-pick] is a picker: its toggle opens a panel of
//     checkboxes with a filter box, and the shown chips follow the checked
//     boxes. On a page with data-api (an issue), closing the panel saves
//     what changed in it with one patch and redraws the rail. Enter in a
//     label filter that names no label adds it.
//   - [data-issue-state] closes or reopens the issue at its API path (its
//     data-body is the state); text in the comment box posts first as a
//     comment, so closing never drops it. The close menu's Duplicate of
//     ([data-issue-dup]) searches the repo's issues and closes as a
//     duplicate of the one picked, the same way.
//   - [data-issue-menu] is a filter menu over the list (a <details> of
//     links): one is open at a time, a click outside or Escape closes it,
//     and its [data-issue-menu-filter] box narrows the links.
//   - [data-issue-title] edits the issue's title in place, and
//     [data-issue-edit] a card's text (the description, a comment), each
//     saved with one PATCH to its data-api.
//   - [data-issue-md] is a composer with Write / Preview tabs: Preview
//     renders its [data-issue-md-input] through the server's markdown
//     preview (the posted comment's pipeline) into [data-issue-md-preview].
(function () {
  "use strict";
  if (window.gsIssuesLoaded) {
    return;
  }
  window.gsIssuesLoaded = true;

  // pageRepo is the page's repo as "ns/name": every issues page lives
  // under /{ns}/{name}/issues.
  function pageRepo() {
    var parts = window.location.pathname.split("/");
    return parts.length > 3 && parts[3] === "issues"
      ? decodeURIComponent(parts[1]) + "/" + decodeURIComponent(parts[2])
      : "";
  }

  function csrfHeaders() {
    var headers = { "Content-Type": "application/json" };
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      headers["X-CSRF-Token"] = meta.content;
    }
    return headers;
  }

  // send makes one JSON request and resolves with the parsed body, or
  // rejects with the API's error message.
  function send(method, url, body) {
    var init = { method: method, headers: csrfHeaders() };
    if (body !== undefined) {
      init.body = JSON.stringify(body);
    }
    return fetch(url, init).then(function (r) {
      return r.text().then(function (t) {
        var data = null;
        try {
          data = JSON.parse(t);
        } catch (_) {
          data = null;
        }
        if (r.ok) {
          return data || {};
        }
        var e = data && data.error;
        var err = new Error((e && e.message) || "Request failed (" + r.status + ")");
        err.apiError = e || null;
        throw err;
      });
    });
  }

  // The new-issue form.
  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest && ev.target.closest("[data-issue-form]");
    if (!form) {
      return;
    }
    ev.preventDefault();
    var title = form.querySelector("[name=title]").value.trim();
    if (!title || form.hasAttribute("data-issue-sending")) {
      return;
    }
    var tracker =
      form.querySelector("[name=tracker]:checked") ||
      form.querySelector("input[type=hidden][name=tracker]");
    var body = {
      title: title,
      body: form.querySelector("[name=body]").value,
      tracker: tracker ? tracker.value : "",
    };
    var tpl = form.querySelector("[data-issue-template-field]");
    if (tpl && tpl.value) {
      body.template = tpl.value;
    }
    var labels = checked(form, "label");
    if (labels.length) {
      body.labels = labels;
    }
    var assignees = assigns(form) ? checked(form, "assignee") : [];
    if (assignees.length) {
      body.assignees = assignees;
    }
    // One create at a time: a second submit while the first is on its way
    // (a double click, Enter) would file the issue twice.
    var button = form.querySelector("[type=submit]");
    button.disabled = true;
    form.setAttribute("data-issue-sending", "");
    postError(button, null);
    send("POST", form.getAttribute("data-api"), body).then(
      function (made) {
        var to = made.url ? new URL(made.url, window.location.href) : null;
        window.location.href = to ? to.pathname : form.getAttribute("data-api");
      },
      function (err) {
        form.removeAttribute("data-issue-sending");
        button.disabled = false;
        if (gsFollowGitHubAuth(err.apiError)) {
          return;
        }
        postError(button, err);
      },
    );
  });

  function checked(scope, kind) {
    var pick = scope.querySelector('[data-issue-pick="' + kind + '"]');
    if (!pick) {
      return [];
    }
    return Array.prototype.map.call(
      pick.querySelectorAll("[data-issue-pick-box]:checked"),
      function (b) {
        return b.value;
      },
    );
  }

  // assigns reports whether the form's chosen tracker takes assignees.
  function assigns(form) {
    var t =
      form.querySelector("[name=tracker]:checked") ||
      form.querySelector("input[type=hidden][name=tracker]");
    return !t || t.hasAttribute("data-assigns");
  }

  // The assignees section shows only for a tracker that takes them.
  document.addEventListener("change", function (ev) {
    var radio = ev.target.closest && ev.target.closest("[data-issue-tracker]");
    if (!radio) {
      return;
    }
    var form = radio.closest("[data-issue-form]");
    var sec = form && form.querySelector("[data-issue-assign-sec]");
    if (sec) {
      sec.hidden = !assigns(form);
    }
  });
  document.addEventListener("DOMContentLoaded", syncAssignSections);
  document.addEventListener("htmx:afterSettle", syncAssignSections);
  function syncAssignSections() {
    document.querySelectorAll("[data-issue-form]").forEach(function (form) {
      var sec = form.querySelector("[data-issue-assign-sec]");
      if (sec) {
        sec.hidden = !assigns(form);
      }
    });
  }

  // Pickers: open and close.
  document.addEventListener("click", function (ev) {
    var toggle = ev.target.closest && ev.target.closest("[data-issue-pick-toggle]");
    if (toggle) {
      var sec = toggle.closest(".iss-r-sec");
      var panel = sec && sec.querySelector("[data-issue-pick-panel]");
      if (!panel) {
        return;
      }
      closePanels(panel);
      if (!panel.hidden) {
        closePanels(null);
        return;
      }
      panel.hidden = false;
      toggle.setAttribute("aria-expanded", "true");
      opened(panel.closest("[data-issue-pick]"));
      if (!panel.hidden) {
        var input = panel.querySelector("[data-issue-pick-input]");
        if (input) {
          input.focus();
        }
      }
      return;
    }
    if (!(ev.target.closest && ev.target.closest("[data-issue-pick-panel]"))) {
      closePanels(null);
    }
  });
  // Escape closes an open panel; focus inside it goes back to the button
  // that opened it, so the keyboard does not lose its place.
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") {
      return;
    }
    var open = document.querySelector("[data-issue-pick-panel]:not([hidden])");
    var inside = open && open.contains(document.activeElement);
    closePanels(null);
    if (inside) {
      var sec = open.closest(".iss-r-sec");
      var toggle = sec && sec.querySelector("[data-issue-pick-toggle]");
      if (toggle) {
        toggle.focus();
      }
    }
  });

  // closePanels closes every open picker panel but except, saving what
  // changed in each.
  function closePanels(except) {
    document.querySelectorAll("[data-issue-pick-panel]").forEach(function (p) {
      if (p !== except && !p.hidden) {
        p.hidden = true;
        var sec = p.closest(".iss-r-sec");
        var t = sec && sec.querySelector("[data-issue-pick-toggle]");
        if (t) {
          t.setAttribute("aria-expanded", "false");
        }
        save(p.closest("[data-issue-pick]"));
      }
    });
  }

  function checkedValues(pick) {
    return Array.prototype.map.call(
      pick.querySelectorAll("[data-issue-pick-box]:checked"),
      function (b) {
        return b.value;
      },
    );
  }

  // opened notes what a picker held when its panel opened, which closing
  // it compares against.
  function opened(pick) {
    if (pick && pick.hasAttribute("data-api")) {
      pick.setAttribute("data-issue-pick-was", JSON.stringify(checkedValues(pick)));
    }
  }

  // save patches the issue with what changed in pick since its panel
  // opened, in one request, then redraws the rail from the page as the
  // server now renders it. A refused save puts the boxes back.
  function save(pick) {
    if (!pick || !pick.hasAttribute("data-api") || !pick.hasAttribute("data-issue-pick-was")) {
      return;
    }
    var was = JSON.parse(pick.getAttribute("data-issue-pick-was"));
    pick.removeAttribute("data-issue-pick-was");
    var now = checkedValues(pick);
    var add = now.filter(function (v) {
      return was.indexOf(v) < 0;
    });
    var remove = was.filter(function (v) {
      return now.indexOf(v) < 0;
    });
    if (!add.length && !remove.length) {
      return;
    }
    var kind = pick.getAttribute("data-issue-pick") === "label" ? "labels" : "assignees";
    var body = {};
    if (add.length) {
      body["add_" + kind] = add;
    }
    if (remove.length) {
      body["remove_" + kind] = remove;
    }
    pick.setAttribute("aria-busy", "true");
    send("PATCH", pick.getAttribute("data-api-path"), body).then(
      function () {
        redrawRail();
      },
      function (err) {
        pick.removeAttribute("aria-busy");
        pick.querySelectorAll("[data-issue-pick-box]").forEach(function (b) {
          b.checked = was.indexOf(b.value) >= 0;
        });
        changed(pick);
        gsShowToast(err.message);
      },
    );
  }

  // redrawRail swaps in the issue page's rail and its phone summary as the
  // server renders them now: label colors, assignees' pictures, order.
  function redrawRail() {
    fetch(window.location.href, { headers: { Accept: "text/html" } })
      .then(function (r) {
        return r.ok ? r.text() : Promise.reject(new Error("reload"));
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        ["[data-testid=issue-rail]", "[data-testid=issue-fold]"].forEach(function (sel) {
          var now = document.querySelector(sel);
          var next = doc.querySelector(sel);
          if (now && next) {
            if (now.hasAttribute("open")) {
              next.setAttribute("open", "");
            }
            now.replaceWith(next);
          }
        });
      })
      .catch(function () {
        window.location.reload();
      });
  }

  // Pickers: filter, and Enter adds a new label.
  document.addEventListener("input", function (ev) {
    var input = ev.target.closest && ev.target.closest("[data-issue-pick-input]");
    if (!input) {
      return;
    }
    var q = input.value.trim().toLowerCase();
    var pick = input.closest("[data-issue-pick]");
    var exact = false;
    pick.querySelectorAll("[data-issue-pick-name]").forEach(function (row) {
      var name = row.getAttribute("data-issue-pick-name").toLowerCase();
      row.hidden = q !== "" && name.indexOf(q) < 0;
      exact = exact || name === q;
    });
    // A name no label has gets a row that makes it.
    var create = pick.querySelector("[data-issue-pick-create]");
    if (create) {
      create.hidden = q === "" || exact;
      create.querySelector("[data-issue-pick-create-name]").textContent = input.value.trim();
    }
  });
  document.addEventListener("click", function (ev) {
    var create = ev.target.closest && ev.target.closest("[data-issue-pick-create]");
    if (create) {
      var pick = create.closest("[data-issue-pick]");
      pickLabel(pick, pick.querySelector("[data-issue-pick-input]"));
    }
  });
  document.addEventListener("keydown", function (ev) {
    var input = ev.target.closest && ev.target.closest("[data-issue-pick-input]");
    if (!input || ev.key !== "Enter") {
      return;
    }
    ev.preventDefault();
    var pick = input.closest("[data-issue-pick]");
    if (pick.getAttribute("data-issue-pick") === "label") {
      pickLabel(pick, input);
    }
  });

  // pickLabel checks the label the filter box names, adding a row for a
  // name the repo has no label for, and clears the box.
  function pickLabel(pick, input) {
    var name = input.value.trim();
    if (!name) {
      return;
    }
    var box = Array.prototype.find.call(
      pick.querySelectorAll("[data-issue-pick-box]"),
      function (b) {
        return b.value.toLowerCase() === name.toLowerCase();
      },
    );
    if (!box) {
      box = addRow(pick, name);
    }
    if (!box.checked) {
      box.checked = true;
      changed(pick);
    }
    input.value = "";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    input.focus();
  }

  // addRow adds a checkbox for a label the repo does not have yet; it is
  // made, with its color, when the issue first carries it.
  function addRow(pick, name) {
    var row = document.createElement("label");
    row.className = "iss-pick-row";
    row.setAttribute("data-issue-pick-name", name);
    var box = document.createElement("input");
    box.type = "checkbox";
    box.className = "gs-check";
    box.value = name;
    box.setAttribute("data-issue-pick-box", "");
    var chip = document.createElement("span");
    chip.className = "iss-tint";
    chip.textContent = name;
    row.appendChild(box);
    row.appendChild(chip);
    pick.querySelector("[data-issue-pick-list]").appendChild(row);
    return row.querySelector("input");
  }

  document.addEventListener("change", function (ev) {
    var box = ev.target.closest && ev.target.closest("[data-issue-pick-box]");
    if (box) {
      changed(box.closest("[data-issue-pick]"));
    }
  });

  // changed redraws a picker's shown chips from its checked boxes; an
  // issue's picker saves them when its panel closes.
  function changed(pick) {
    var kind = pick.getAttribute("data-issue-pick");
    var shown = pick.querySelector("[data-issue-pick-shown]");
    shown.textContent = "";
    var boxes = pick.querySelectorAll("[data-issue-pick-box]:checked");
    if (!boxes.length) {
      var none = document.createElement("span");
      none.className = "iss-r-sub";
      none.textContent = kind === "label" ? "None yet" : "No one";
      shown.appendChild(none);
      return;
    }
    boxes.forEach(function (b) {
      var item = b.parentNode.querySelector(".iss-tint, .iss-r-person");
      shown.appendChild(item.cloneNode(true));
    });
  }
  // Comment: post the box's text and reload, or say in the card that it
  // couldn't, with the text left in the box.
  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest && ev.target.closest("[data-issue-comment]");
    if (!btn || btn.disabled) {
      return;
    }
    var box = document.getElementById("issue-comment-body");
    var text = box ? box.value.trim() : "";
    if (!text) {
      return;
    }
    btn.disabled = true;
    postError(btn, null);
    send("POST", btn.getAttribute("data-issue-comment") + "/comments", { body: text }).then(
      function () {
        window.location.reload();
      },
      function (err) {
        btn.disabled = false;
        if (gsFollowGitHubAuth(err.apiError)) {
          return;
        }
        postError(btn, err);
      },
    );
  });

  // postError shows (err set) or hides the post error line of the
  // composer around el, with the server's reason when it gave one.
  function postError(el, err) {
    var card = el.closest("[data-issue-md]");
    var line = card && card.querySelector("[data-issue-post-error]");
    if (!line) {
      if (err) {
        gsShowToast(err.message);
      }
      return;
    }
    line.hidden = !err;
    var why = line.querySelector("[data-issue-post-why]");
    why.textContent = err && err.apiError && err.apiError.message ? err.apiError.message : "";
  }

  // Close and reopen, after the comment box's text, if any.
  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest && ev.target.closest("[data-issue-state]");
    if (!btn || btn.disabled) {
      return;
    }
    ev.preventDefault();
    setState(btn, btn.getAttribute("data-issue-state"), JSON.parse(btn.getAttribute("data-body")));
  });

  // setState posts the comment box's text, if any, then the state body to
  // the issue at api, and reloads; btn stays disabled while it goes.
  function setState(btn, api, body) {
    var box = document.getElementById("issue-comment-body");
    var text = box ? box.value.trim() : "";
    btn.disabled = true;
    postError(box || btn, null);
    var first = text
      ? send("POST", api + "/comments", { body: text }).then(
          function () {
            box.value = "";
          },
          function (err) {
            err.comment = true;
            throw err;
          },
        )
      : Promise.resolve();
    first
      .then(function () {
        return send("POST", api + "/state", body);
      })
      .then(
        function () {
          window.location.reload();
        },
        function (err) {
          btn.disabled = false;
          if (gsFollowGitHubAuth(err.apiError)) {
            return;
          }
          if (err.comment) {
            postError(box, err);
            return;
          }
          gsShowToast(err.message);
        },
      );
  }

  // Duplicate of: a search of the repo's issues, newest update first,
  // whose pick closes this issue as a duplicate of it.
  document.addEventListener("click", function (ev) {
    var open = ev.target.closest && ev.target.closest("[data-issue-dup-open]");
    if (open) {
      var dup = open.parentNode.querySelector("[data-issue-dup]");
      dup.hidden = !dup.hidden;
      open.setAttribute("aria-expanded", dup.hidden ? "false" : "true");
      if (!dup.hidden) {
        var input = dup.querySelector("[data-issue-dup-input]");
        input.focus();
        findDuplicates(dup, input.value);
      }
      return;
    }
    var pick = ev.target.closest && ev.target.closest("[data-issue-dup-pick]");
    if (pick && !pick.disabled) {
      var scope = pick.closest("[data-issue-dup]");
      setState(pick, scope.getAttribute("data-state-api"), {
        state: "closed",
        reason: "duplicate",
        duplicate_of: pick.getAttribute("data-issue-dup-pick"),
      });
    }
  });
  var dupTimer = 0;
  document.addEventListener("input", function (ev) {
    var input = ev.target.closest && ev.target.closest("[data-issue-dup-input]");
    if (!input) {
      return;
    }
    clearTimeout(dupTimer);
    dupTimer = setTimeout(function () {
      findDuplicates(input.closest("[data-issue-dup]"), input.value);
    }, 200);
  });
  document.addEventListener("keydown", function (ev) {
    var input = ev.target.closest && ev.target.closest("[data-issue-dup-input]");
    if (!input || ev.key !== "Enter") {
      return;
    }
    ev.preventDefault();
    var first = input.closest("[data-issue-dup]").querySelector("[data-issue-dup-pick]");
    if (first) {
      first.click();
    }
  });

  // findDuplicates lists the issues q finds (the list's search: words of
  // the title, or a reference such as I4 or #4), this issue left out.
  function findDuplicates(scope, q) {
    var list = scope.querySelector("[data-issue-dup-list]");
    var self = scope.getAttribute("data-self");
    var url = scope.getAttribute("data-api") + "?state=all&q=" + encodeURIComponent(q.trim());
    scope.setAttribute("data-issue-dup-want", q);
    fetch(url, { headers: { Accept: "application/json" } })
      .then(function (r) {
        return r.ok ? r.json() : { issues: [] };
      })
      .then(function (res) {
        if (scope.getAttribute("data-issue-dup-want") !== q) {
          return;
        }
        list.textContent = "";
        var shown = 0;
        (res.issues || []).forEach(function (iss) {
          if (iss.ref === self || shown >= 8) {
            return;
          }
          shown++;
          var row = document.createElement("button");
          row.type = "button";
          row.className = "iss-dup-row";
          row.setAttribute("data-issue-dup-pick", iss.ref);
          var dot = document.createElement("i");
          dot.className = iss.state === "open" ? "iss-dup-dot" : "iss-dup-dot is-closed";
          dot.setAttribute("aria-hidden", "true");
          var ref = document.createElement("b");
          ref.textContent = iss.ref;
          var title = document.createElement("span");
          title.textContent = iss.title;
          row.appendChild(dot);
          row.appendChild(ref);
          row.appendChild(title);
          list.appendChild(row);
        });
        if (!shown) {
          var none = document.createElement("p");
          none.className = "iss-dup-none";
          none.textContent = "No issue matches";
          list.appendChild(none);
        }
      });
  }

  // The list's filter menus.
  document.addEventListener(
    "toggle",
    function (ev) {
      var menu = ev.target;
      if (!(menu instanceof Element) || !menu.hasAttribute("data-issue-menu") || !menu.open) {
        return;
      }
      document.querySelectorAll("[data-issue-menu][open]").forEach(function (m) {
        if (m !== menu) {
          m.open = false;
        }
      });
      var find = menu.querySelector("[data-issue-menu-filter]");
      if (find) {
        find.focus();
      }
    },
    true,
  );
  document.addEventListener("click", function (ev) {
    var inside = ev.target.closest && ev.target.closest("[data-issue-menu]");
    document.querySelectorAll("[data-issue-menu][open]").forEach(function (m) {
      if (m !== inside) {
        m.open = false;
      }
    });
  });
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") {
      return;
    }
    var menu = document.querySelector("[data-issue-menu][open]");
    if (!menu) {
      return;
    }
    var inside = menu.contains(document.activeElement);
    menu.open = false;
    if (inside) {
      menu.querySelector("summary").focus();
    }
  });
  document.addEventListener("input", function (ev) {
    var find = ev.target.closest && ev.target.closest("[data-issue-menu-filter]");
    if (!find) {
      return;
    }
    var q = find.value.trim().toLowerCase();
    find
      .closest("[data-issue-menu]")
      .querySelectorAll("[data-issue-menu-name]")
      .forEach(function (row) {
        row.hidden =
          q !== "" && row.getAttribute("data-issue-menu-name").toLowerCase().indexOf(q) < 0;
      });
  });
  // Enter in a menu's filter box opens its first link left.
  document.addEventListener("keydown", function (ev) {
    var find = ev.target.closest && ev.target.closest("[data-issue-menu-filter]");
    if (!find || ev.key !== "Enter") {
      return;
    }
    ev.preventDefault();
    var first = find
      .closest("[data-issue-menu]")
      .querySelector("[data-issue-menu-name]:not([hidden])");
    if (first) {
      first.click();
    }
  });

  // Editing in place: the title, and a card's text (the issue's
  // description, a comment). Save patches the field at the editor's
  // data-api and reloads; a failure keeps the text and says so.
  document.addEventListener("click", function (ev) {
    var t = ev.target.closest && ev.target;
    if (!t) {
      return;
    }
    if (t.closest("[data-issue-edit-title]")) {
      var wrap = t.closest("[data-issue-title]");
      wrap.querySelector("[data-issue-title-view]").hidden = true;
      var form = wrap.querySelector("[data-issue-title-form]");
      form.hidden = false;
      var input = form.querySelector("[name=title]");
      input.focus();
      input.select();
      return;
    }
    if (t.closest("[data-issue-title-cancel]")) {
      closeTitle(t.closest("[data-issue-title]"));
      return;
    }
    var open = t.closest("[data-issue-edit-open]");
    if (open) {
      var card = open.closest(".iss-r-card");
      var ed = card.querySelector("[data-issue-edit]");
      var box = ed.querySelector("[data-issue-edit-input]");
      if (!ed.hasAttribute("data-issue-edit-was")) {
        ed.setAttribute("data-issue-edit-was", box.value);
      }
      card.querySelector("[data-issue-edit-view]").hidden = true;
      ed.hidden = false;
      box.focus();
      return;
    }
    var cancel = t.closest("[data-issue-edit-cancel]");
    if (cancel) {
      closeEditor(cancel.closest("[data-issue-edit]"));
      return;
    }
    var save = t.closest("[data-issue-edit-save]");
    if (save && !save.disabled) {
      var editor = save.closest("[data-issue-edit]");
      var text = editor.querySelector("[data-issue-edit-input]").value;
      var body = {};
      body[editor.getAttribute("data-field")] = text;
      save.disabled = true;
      postError(save, null);
      send("PATCH", editor.getAttribute("data-api"), body).then(
        function () {
          window.location.reload();
        },
        function (err) {
          save.disabled = false;
          postError(save, err);
        },
      );
    }
  });
  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest && ev.target.closest("[data-issue-title-form]");
    if (!form) {
      return;
    }
    ev.preventDefault();
    var title = form.querySelector("[name=title]").value.trim();
    var button = form.querySelector("[type=submit]");
    if (!title || button.disabled) {
      return;
    }
    button.disabled = true;
    send("PATCH", form.getAttribute("data-api"), { title: title }).then(
      function () {
        window.location.reload();
      },
      function (err) {
        button.disabled = false;
        gsShowToast(err.message);
      },
    );
  });
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape" || !ev.target.closest) {
      return;
    }
    var form = ev.target.closest("[data-issue-title-form]");
    if (form) {
      closeTitle(form.closest("[data-issue-title]"));
    }
  });

  function closeTitle(wrap) {
    var form = wrap.querySelector("[data-issue-title-form]");
    var view = wrap.querySelector("[data-issue-title-view]");
    form.hidden = true;
    form.querySelector("[name=title]").value = view.textContent.trim();
    view.hidden = false;
    var edit = view.querySelector("[data-issue-edit-title]");
    if (edit) {
      edit.focus();
    }
  }

  // Delete a comment, once the dialog confirms it.
  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest && ev.target.closest("[data-issue-comment-delete]");
    if (!btn || btn.disabled) {
      return;
    }
    var ask = gsConfirm({
      title: "Delete this comment?",
      message: "It leaves the issue for everyone.",
      confirmLabel: "Delete",
      danger: true,
    });
    ask.then(function (ok) {
      if (!ok) {
        return;
      }
      btn.disabled = true;
      send("DELETE", btn.getAttribute("data-issue-comment-delete")).then(
        function () {
          window.location.reload();
        },
        function (err) {
          btn.disabled = false;
          gsShowToast(err.message);
        },
      );
    });
  });

  // closeEditor puts a card's text back as it was and shows the card.
  function closeEditor(ed) {
    var card = ed.closest(".iss-r-card");
    ed.querySelector("[data-issue-edit-input]").value =
      ed.getAttribute("data-issue-edit-was") || "";
    postError(ed, null);
    var write = ed.querySelector('[data-issue-md-tab="write"]');
    if (write) {
      showTab(write, false);
    }
    ed.hidden = true;
    card.querySelector("[data-issue-edit-view]").hidden = false;
    var open = card.querySelector("[data-issue-edit-open]");
    if (open) {
      open.focus();
    }
  }

  // Composers: Write / Preview.
  document.addEventListener("click", function (ev) {
    var tab = ev.target.closest && ev.target.closest("[data-issue-md-tab]");
    if (tab) {
      showTab(tab, false);
    }
  });
  document.addEventListener("keydown", function (ev) {
    var tab = ev.target.closest && ev.target.closest("[data-issue-md-tab]");
    if (!tab || ["ArrowLeft", "ArrowRight", "Home", "End"].indexOf(ev.key) < 0) {
      return;
    }
    ev.preventDefault();
    var preview =
      ev.key === "End" || (ev.key !== "Home" && tab.getAttribute("data-issue-md-tab") === "write");
    var next = tab.parentNode.querySelector(
      '[data-issue-md-tab="' + (preview ? "preview" : "write") + '"]',
    );
    showTab(next, true);
  });

  // showTab shows a composer's Write or Preview; focusTab keeps the focus
  // on the tab (a key moved it), else Write focuses the text.
  function showTab(tab, focusTab) {
    var scope = tab.closest("[data-issue-md]");
    var input = scope && scope.querySelector("[data-issue-md-input]");
    var out = scope && scope.querySelector("[data-issue-md-preview]");
    if (!input || !out) {
      return;
    }
    var preview = tab.getAttribute("data-issue-md-tab") === "preview";
    tab.parentNode.querySelectorAll("[data-issue-md-tab]").forEach(function (t) {
      var on = t === tab;
      t.classList.toggle("is-active", on);
      t.setAttribute("aria-selected", on ? "true" : "false");
      t.tabIndex = on ? 0 : -1;
    });
    if (focusTab) {
      tab.focus();
    }
    if (!preview) {
      out.hidden = true;
      input.hidden = false;
      if (!focusTab) {
        input.focus();
      }
      return;
    }
    out.style.minHeight = input.offsetHeight + "px";
    input.hidden = true;
    out.hidden = false;
    var body = input.value;
    if (!body.trim()) {
      note(out, "Nothing to preview", false);
      return;
    }
    if (out.getAttribute("data-issue-md-shown") === body) {
      return;
    }
    out.setAttribute("aria-busy", "true");
    out.setAttribute("data-issue-md-want", body);
    send("POST", "/api/v1/markdown/preview", { body: body, repo: pageRepo() }).then(
      function (res) {
        if (out.getAttribute("data-issue-md-want") !== body) {
          return;
        }
        out.removeAttribute("aria-busy");
        // The server's sanitizer made this HTML, as for a posted comment.
        out.innerHTML = res.html || "";
        out.setAttribute("data-issue-md-shown", body);
      },
      function (err) {
        if (out.getAttribute("data-issue-md-want") !== body) {
          return;
        }
        out.removeAttribute("aria-busy");
        out.removeAttribute("data-issue-md-shown");
        note(out, err.message || "Preview failed", true);
      },
    );
  }

  function note(out, text, isError) {
    out.textContent = "";
    out.removeAttribute("data-issue-md-shown");
    var p = document.createElement("p");
    p.className = isError ? "iss-md-note is-error" : "iss-md-note";
    if (isError) {
      p.setAttribute("role", "alert");
    }
    p.textContent = text;
    out.appendChild(p);
  }

  // Reference autocomplete: in a composer's text ([data-issue-md-input]),
  // "#" or "@" at the start of a word, or a prefix and a digit ("I1",
  // "R2", "ENG-4"), opens suggestions under the caret, read from the
  // page's repo (/{ns}/{name}/issues/suggest) as rows of the global
  // search. Arrow keys move, Enter or Tab inserts the reference, Escape
  // closes. The listener is the document's, so it runs once per page.
  var ac = { input: null, start: 0, box: null, timer: 0, want: "" };

  function acToken(input) {
    var pos = input.selectionStart;
    if (pos !== input.selectionEnd) {
      return null;
    }
    var before = input.value.slice(0, pos);
    var m =
      /(^|[\s(\[])([#@])([\w-]*)$/.exec(before) ||
      /(^|[\s(\[])([A-Za-z][A-Za-z-]*#?)(\d+)$/.exec(before);
    if (!m) {
      return null;
    }
    return { start: pos - m[2].length - m[3].length, p: m[2], q: m[3] };
  }

  function acBox() {
    if (!ac.box) {
      ac.box = document.createElement("div");
      ac.box.className = "iss-ac";
      ac.box.id = "issue-ac";
      ac.box.setAttribute("role", "listbox");
      ac.box.setAttribute("aria-label", "Suggestions");
      ac.box.setAttribute("data-testid", "issue-suggest");
      ac.box.hidden = true;
      // A press on a row must not take the focus from the text first.
      ac.box.addEventListener("mousedown", function (ev) {
        ev.preventDefault();
      });
      document.body.appendChild(ac.box);
    }
    return ac.box;
  }

  function acClose() {
    clearTimeout(ac.timer);
    ac.want = "";
    if (ac.box) {
      ac.box.hidden = true;
      ac.box.textContent = "";
    }
    if (ac.input) {
      ac.input.removeAttribute("aria-activedescendant");
      ac.input.setAttribute("aria-expanded", "false");
    }
    ac.input = null;
  }

  document.addEventListener("input", function (ev) {
    var input = ev.target.closest && ev.target.closest("[data-issue-md-input]");
    if (!input) {
      return;
    }
    var tok = acToken(input);
    var repo = pageRepo();
    if (!tok || !repo) {
      acClose();
      return;
    }
    clearTimeout(ac.timer);
    ac.timer = setTimeout(function () {
      acFetch(input, tok, repo);
    }, 120);
  });

  function acFetch(input, tok, repo) {
    var url =
      "/" +
      repo +
      "/issues/suggest?p=" +
      encodeURIComponent(tok.p) +
      "&q=" +
      encodeURIComponent(tok.q);
    ac.want = url;
    fetch(url, { headers: { Accept: "text/html" } })
      .then(function (r) {
        return r.ok ? r.text() : "";
      })
      .then(function (html) {
        if (ac.want !== url) {
          return;
        }
        var box = acBox();
        box.innerHTML = html;
        // The issue being written on is no reference to suggest.
        var self = document.querySelector("[data-issue-self]");
        box.querySelectorAll("[data-issue-ac-insert]").forEach(function (row) {
          if (
            self &&
            row.getAttribute("data-issue-ac-insert") === self.getAttribute("data-issue-self")
          ) {
            row.remove();
          }
        });
        var rows = box.querySelectorAll("[data-issue-ac-insert]");
        if (!rows.length) {
          acClose();
          return;
        }
        rows.forEach(function (row, i) {
          row.id = "issue-ac-opt-" + i;
        });
        ac.input = input;
        ac.start = tok.start;
        input.setAttribute("aria-controls", box.id);
        input.setAttribute("aria-expanded", "true");
        acSelect(rows[0]);
        acPlace(input, tok.start);
        box.hidden = false;
      })
      .catch(acClose);
  }

  // acPlace puts the box under the caret's line: a hidden copy of the text
  // area, its text up to the reference, finds where the line starts.
  function acPlace(input, at) {
    var cs = window.getComputedStyle(input);
    var mirror = document.createElement("div");
    [
      "boxSizing",
      "width",
      "paddingTop",
      "paddingRight",
      "paddingBottom",
      "paddingLeft",
      "borderTopWidth",
      "borderLeftWidth",
      "fontFamily",
      "fontSize",
      "fontWeight",
      "lineHeight",
      "letterSpacing",
      "tabSize",
    ].forEach(function (k) {
      mirror.style[k] = cs[k];
    });
    mirror.style.position = "absolute";
    mirror.style.visibility = "hidden";
    mirror.style.whiteSpace = "pre-wrap";
    mirror.style.overflowWrap = "break-word";
    mirror.style.top = "0";
    mirror.style.left = "-9999px";
    mirror.textContent = input.value.slice(0, at);
    var mark = document.createElement("span");
    mark.textContent = "​";
    mirror.appendChild(mark);
    document.body.appendChild(mirror);
    var lineH = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.4;
    var rect = input.getBoundingClientRect();
    var x = rect.left + mark.offsetLeft - input.scrollLeft;
    var y = rect.top + mark.offsetTop - input.scrollTop + lineH + 4;
    document.body.removeChild(mirror);
    var box = ac.box;
    var w = Math.min(440, window.innerWidth - 24);
    box.style.width = w + "px";
    box.style.left = Math.max(12, Math.min(x - 8, window.innerWidth - w - 12)) + "px";
    box.style.top = Math.min(y, rect.bottom + 4) + "px";
  }

  function acRows() {
    return ac.box
      ? Array.prototype.slice.call(ac.box.querySelectorAll("[data-issue-ac-insert]"))
      : [];
  }

  function acSelect(row) {
    acRows().forEach(function (r) {
      r.setAttribute("aria-selected", r === row ? "true" : "false");
    });
    if (row && ac.input) {
      ac.input.setAttribute("aria-activedescendant", row.id);
      row.scrollIntoView({ block: "nearest" });
    }
  }

  function acInsert(row) {
    var input = ac.input;
    if (!input || !row) {
      return;
    }
    var text = row.getAttribute("data-issue-ac-insert") + " ";
    var pos = input.selectionStart;
    input.value = input.value.slice(0, ac.start) + text + input.value.slice(pos);
    var caret = ac.start + text.length;
    acClose();
    input.focus();
    input.setSelectionRange(caret, caret);
  }

  document.addEventListener(
    "keydown",
    function (ev) {
      if (!ac.input || ev.target !== ac.input || !ac.box || ac.box.hidden) {
        return;
      }
      var rows = acRows();
      var at = rows.findIndex(function (r) {
        return r.getAttribute("aria-selected") === "true";
      });
      if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
        ev.preventDefault();
        var step = ev.key === "ArrowDown" ? 1 : -1;
        acSelect(rows[(at + step + rows.length) % rows.length]);
      } else if (
        (ev.key === "Enter" || ev.key === "Tab") &&
        !ev.metaKey &&
        !ev.ctrlKey &&
        !ev.shiftKey &&
        at >= 0
      ) {
        ev.preventDefault();
        ev.stopPropagation();
        acInsert(rows[at]);
      } else if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        acClose();
      }
    },
    true,
  );

  document.addEventListener("click", function (ev) {
    var row = ev.target.closest && ev.target.closest("[data-issue-ac-insert]");
    if (row && ac.box && ac.box.contains(row)) {
      acInsert(row);
    }
  });
  document.addEventListener("mousemove", function (ev) {
    var row = ev.target.closest && ev.target.closest("[data-issue-ac-insert]");
    if (row && row.getAttribute("aria-selected") !== "true" && ac.box && ac.box.contains(row)) {
      acSelect(row);
    }
  });
  document.addEventListener("focusout", function (ev) {
    if (ac.input && ev.target === ac.input) {
      acClose();
    }
  });
  document.addEventListener("htmx:beforeSwap", acClose);

  // The triage bar over the list, for a writer: check rows (shift-click
  // checks the run from the last one checked), then label, assign or
  // close every checked issue with one request to the bar's data-api, and
  // reload. A Label or Assign choice adds to them all, or takes it off when
  // every one has it already. While a checked row's tracker labels
  // elsewhere (data-taggable missing: GitHub's), Label and Assign are off.
  var lastPick = null;

  function bulkBar() {
    return document.querySelector("[data-issue-bulk]");
  }

  function pickedRows() {
    return Array.prototype.slice.call(document.querySelectorAll("[data-issue-pick-row]:checked"));
  }

  function bulkSync() {
    var bar = bulkBar();
    if (!bar) {
      return;
    }
    var rows = pickedRows();
    var all = document.querySelectorAll("[data-issue-pick-row]");
    bar.hidden = rows.length === 0;
    bar.querySelector("[data-issue-bulk-count]").textContent = rows.length + " selected";
    var head = document.querySelector("[data-issue-pick-all]");
    if (head) {
      head.checked = rows.length > 0 && rows.length === all.length;
      head.indeterminate = rows.length > 0 && rows.length < all.length;
    }
    var tagless = rows.some(function (r) {
      return !r.hasAttribute("data-taggable");
    });
    ["label", "assignee"].forEach(function (key) {
      var menu = bar.querySelector('[data-issue-bulk-menu="' + key + '"]');
      if (!menu) {
        return;
      }
      menu.classList.toggle("is-off", tagless);
      var sum = menu.querySelector("summary");
      sum.setAttribute("aria-disabled", tagless ? "true" : "false");
      if (tagless) {
        sum.setAttribute("data-tip", "GitHub issues are labeled and assigned on GitHub");
        menu.open = false;
      } else {
        sum.removeAttribute("data-tip");
      }
    });
  }

  document.addEventListener("click", function (ev) {
    var box = ev.target.closest && ev.target.closest("[data-issue-pick-row]");
    if (box && ev.shiftKey && lastPick && lastPick !== box) {
      var all = Array.prototype.slice.call(document.querySelectorAll("[data-issue-pick-row]"));
      var a = all.indexOf(lastPick);
      var b = all.indexOf(box);
      all.slice(Math.min(a, b), Math.max(a, b) + 1).forEach(function (r) {
        r.checked = box.checked;
      });
    }
    if (box) {
      lastPick = box;
    }
  });
  document.addEventListener("change", function (ev) {
    var t = ev.target;
    if (!t.closest) {
      return;
    }
    if (t.closest("[data-issue-pick-all]")) {
      document.querySelectorAll("[data-issue-pick-row]").forEach(function (r) {
        r.checked = t.checked;
      });
      lastPick = null;
    }
    if (t.closest("[data-issue-pick-all]") || t.closest("[data-issue-pick-row]")) {
      bulkSync();
    }
  });
  document.addEventListener("DOMContentLoaded", bulkSync);
  document.addEventListener("htmx:afterSettle", bulkSync);

  // A disabled menu does not open.
  document.addEventListener("click", function (ev) {
    var sum = ev.target.closest && ev.target.closest("[data-issue-bulk-menu] > summary");
    if (sum && sum.getAttribute("aria-disabled") === "true") {
      ev.preventDefault();
    }
  });

  // Opening a menu marks the choices every checked issue has.
  document.addEventListener(
    "toggle",
    function (ev) {
      var menu = ev.target;
      if (!(menu instanceof Element) || !menu.hasAttribute("data-issue-bulk-menu") || !menu.open) {
        return;
      }
      var key = menu.getAttribute("data-issue-bulk-menu");
      menu.querySelectorAll("[data-issue-bulk-" + key + "]").forEach(function (row) {
        row.classList.toggle(
          "is-active",
          everyHas(key, row.getAttribute("data-issue-bulk-" + key)),
        );
      });
    },
    true,
  );

  // everyHas reports whether every checked row carries name as a label
  // (key "label") or an assignee.
  function everyHas(key, name) {
    var attr = key === "label" ? "data-labels" : "data-assignees";
    var rows = pickedRows();
    return (
      rows.length > 0 &&
      rows.every(function (r) {
        return (r.getAttribute(attr) || "").split("\n").some(function (n) {
          return n.toLowerCase() === name.toLowerCase();
        });
      })
    );
  }

  document.addEventListener("click", function (ev) {
    var t =
      ev.target.closest &&
      ev.target.closest(
        "[data-issue-bulk-label], [data-issue-bulk-assignee], [data-issue-bulk-close]",
      );
    if (t) {
      var change = {};
      if (t.hasAttribute("data-issue-bulk-close")) {
        change = { state: "closed", reason: t.getAttribute("data-issue-bulk-close") };
      } else {
        var key = t.hasAttribute("data-issue-bulk-label") ? "label" : "assignee";
        var name = t.getAttribute("data-issue-bulk-" + key);
        var field =
          (everyHas(key, name) ? "remove_" : "add_") + (key === "label" ? "labels" : "assignees");
        change[field] = [name];
      }
      bulkSend(change);
      return;
    }
    if (ev.target.closest && ev.target.closest("[data-issue-bulk-clear]")) {
      document
        .querySelectorAll("[data-issue-pick-row], [data-issue-pick-all]")
        .forEach(function (r) {
          r.checked = false;
        });
      lastPick = null;
      bulkSync();
    }
  });

  // Enter in the Label menu's filter box with no label left adds a new
  // label of that name.
  document.addEventListener("keydown", function (ev) {
    var find =
      ev.target.closest &&
      ev.target.closest('[data-issue-bulk-menu="label"] [data-issue-menu-filter]');
    if (!find || ev.key !== "Enter") {
      return;
    }
    var menu = find.closest("[data-issue-bulk-menu]");
    var name = find.value.trim();
    if (name && !menu.querySelector("[data-issue-menu-name]:not([hidden])")) {
      bulkSend({ add_labels: [name] });
    }
  });

  function bulkSend(change) {
    var bar = bulkBar();
    var rows = pickedRows();
    if (!bar || !rows.length || bar.hasAttribute("data-issue-sending")) {
      return;
    }
    change.refs = rows.map(function (r) {
      return r.value;
    });
    bar.setAttribute("data-issue-sending", "");
    bar.setAttribute("aria-busy", "true");
    document.querySelectorAll("[data-issue-bulk-menu][open]").forEach(function (m) {
      m.open = false;
    });
    send("POST", bar.getAttribute("data-api"), change).then(
      function (res) {
        var failed = (res.results || []).filter(function (r) {
          return !r.ok;
        });
        if (failed.length) {
          try {
            window.sessionStorage.setItem(
              "gsIssueBulkNote",
              failed
                .map(function (r) {
                  return r.ref + ": " + (r.error ? r.error.message : "not changed");
                })
                .join("; "),
            );
          } catch (_) {
            // A note that can't be kept is only lost.
          }
        }
        window.location.reload();
      },
      function (err) {
        bar.removeAttribute("data-issue-sending");
        bar.removeAttribute("aria-busy");
        toast(err.message);
      },
    );
  }

  // After a reload, say which issues a bulk change left as they were.
  document.addEventListener("DOMContentLoaded", function () {
    var note = null;
    try {
      note = window.sessionStorage.getItem("gsIssueBulkNote");
      window.sessionStorage.removeItem("gsIssueBulkNote");
    } catch (_) {
      note = null;
    }
    if (note) {
      toast(note);
    }
  });

  // The new-issue form's template tabs: picking one puts its title prefix,
  // its text and its labels in the form, where the draft still holds the
  // last template's (or nothing), and files the issue with it.
  document.addEventListener("click", function (ev) {
    var tab = ev.target.closest && ev.target.closest("[data-issue-template]");
    if (!tab) {
      return;
    }
    var form = tab.closest("[data-issue-form]");
    var was = form.querySelector("[data-issue-template].is-active");
    if (!form || tab === was) {
      return;
    }
    var title = form.querySelector("[name=title]");
    var body = form.querySelector("[name=body]");
    var prev = was ? was.getAttribute("data-title") : "";
    var next = tab.getAttribute("data-title");
    if (title.value === "" || title.value === prev) {
      title.value = next;
    } else if (prev && title.value.indexOf(prev) === 0) {
      title.value = next + title.value.slice(prev.length);
    }
    if (body.value.trim() === "" || body.value === (was ? was.getAttribute("data-body") : "")) {
      body.value = tab.getAttribute("data-body");
    }
    var pick = form.querySelector('[data-issue-pick="label"]');
    if (pick) {
      var names = function (t) {
        var v = t ? t.getAttribute("data-labels") : "";
        return v ? v.split("\n") : [];
      };
      names(was).forEach(function (n) {
        var box = labelBox(pick, n);
        if (box) {
          box.checked = false;
        }
      });
      names(tab).forEach(function (n) {
        var box = labelBox(pick, n);
        if (!box) {
          addRow(pick, n);
          box = labelBox(pick, n);
        }
        if (box) {
          box.checked = true;
        }
      });
      changed(pick);
    }
    form.querySelectorAll("[data-issue-template]").forEach(function (t) {
      t.classList.toggle("is-active", t === tab);
      t.setAttribute("aria-selected", t === tab ? "true" : "false");
    });
    form.querySelector("[data-issue-template-field]").value =
      tab.getAttribute("data-issue-template");
    title.focus();
  });

  function labelBox(pick, name) {
    return Array.prototype.find.call(pick.querySelectorAll("[data-issue-pick-box]"), function (b) {
      return b.value.toLowerCase() === name.toLowerCase();
    });
  }

  // Notifications: Subscribe and Unsubscribe put the viewer's following of
  // the issue, and the button shows where it stands.
  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest && ev.target.closest("[data-issue-subscribe]");
    if (!btn || btn.disabled) {
      return;
    }
    var on = btn.getAttribute("aria-pressed") !== "true";
    btn.disabled = true;
    send("PUT", btn.getAttribute("data-issue-subscribe"), { subscribed: on }).then(
      function (res) {
        btn.disabled = false;
        btn.setAttribute("aria-pressed", res.subscribed ? "true" : "false");
      },
      function (err) {
        btn.disabled = false;
        toast(err.message);
      },
    );
  });
})();
