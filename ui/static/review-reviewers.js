// Review page: the reviewer picker in the header's meta row
// (review_header.templ, reviewersPicker), served at
// /static/review-reviewers.js to a viewer who may change the reviewers.
// Every listener is delegated from the document, so the picker works after
// the header's live refresh swaps it and after a boosted navigation; the
// guard keeps one set of listeners when a boosted visit runs the script
// again.
//
//   - [data-rv-reviewers-toggle] opens the panel; so does the status
//     popover's Edit ([data-rv-reviewers-open]). The server drew the
//     Requested rows and the people who approved unasked. The first open
//     loads everyone who can approve (data-candidates) and adds them, the
//     review's author left out: all of them when there are eight or fewer;
//     past that, a search box and up to three Suggested people
//     (data-suggested: who commented on this review or its stack).
//   - Typing replaces the sections with the people whose handle or name
//     holds the text, requested first, eight at a time with "Show N more",
//     the matched text in bold.
//   - Each toggle saves at once: POST data-api/reviewers to ask someone,
//     DELETE data-api/reviewers/{ulid} to remove them. A removal shows an
//     Undo line; a polite live region announces each save. A refused
//     change puts the box back and says why in a toast.
//   - Keyboard: the search box (or the list, when there is none) owns the
//     focus and points at the active row with aria-activedescendant. Up,
//     Down, Home and End move it; Enter toggles it, and so does Space
//     unless it would type into the search; Escape closes the panel and
//     returns focus to the button.
//   - While the panel is open the header's live refresh waits, so a swap
//     never closes it under the pointer; closing it catches up.
(function () {
  "use strict";
  if (window.gsReviewReviewersLoaded) {
    return;
  }
  window.gsReviewReviewersLoaded = true;

  // Mirrors views.ReviewPageChangedEvent: the header re-fetches on it.
  var PAGE_CHANGED = "gs-review-page-changed";
  // At most this many people are listed without a search box, and a
  // search shows this many at a time.
  var PAGE = 8;
  // At most this many people are suggested.
  var SUGGEST = 3;
  var heldRefresh = false;
  // The open picker's state (see open), or null.
  var cur = null;

  function csrfHeaders() {
    var headers = { "Content-Type": "application/json" };
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      headers["X-CSRF-Token"] = meta.content;
    }
    return headers;
  }

  // send makes one request and resolves with the parsed body, or rejects
  // with the API's error message.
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
        throw new Error((e && e.message) || "Request failed (" + r.status + ")");
      });
    });
  }

  function toast(message) {
    if (typeof window.gsShowToast === "function") {
      window.gsShowToast(message);
    }
  }

  function refreshHeader() {
    heldRefresh = false;
    document.body.dispatchEvent(new CustomEvent(PAGE_CHANGED));
  }

  function q(root, sel) {
    return root.querySelector(sel);
  }

  // person reads a row the server drew into the picker's model.
  function personFromRow(row) {
    return {
      key: row.getAttribute("data-rv-key"),
      handle: row.getAttribute("data-rv-handle") || "",
      name: row.getAttribute("data-rv-name") || "",
      avatar: row.getAttribute("data-rv-avatar") || "",
      state: row.getAttribute("data-rv-state") || "none",
      word: row.getAttribute("data-rv-word") || "",
      detail: row.getAttribute("data-rv-detail") || "",
      cant: row.hasAttribute("data-rv-cant"),
      requested: row.getAttribute("aria-selected") === "true",
      reason: "",
    };
  }

  function personFromCandidate(c) {
    return {
      key: c.ulid,
      handle: c.handle || c.name || c.ulid,
      name: c.name || "",
      avatar: c.avatar_url || "",
      state: "none",
      word: "",
      detail: "",
      cant: false,
      requested: false,
      reason: "",
    };
  }

  // open shows pick's panel. The model starts from the rows the server
  // drew, in their sections; the candidates load once per open.
  function open(pick) {
    var panel = q(pick, "[data-rv-reviewers-panel]");
    var list = q(pick, "[data-rv-reviewers-list]");
    var people = {};
    var requested = [];
    var also = [];
    list.querySelectorAll("[data-rv-key]").forEach(function (row) {
      var p = personFromRow(row);
      people[p.key] = p;
      (p.requested ? requested : also).push(p.key);
    });
    var suggested = [];
    try {
      suggested = JSON.parse(pick.getAttribute("data-suggested") || "[]") || [];
    } catch (_) {
      suggested = [];
    }
    cur = {
      pick: pick,
      panel: panel,
      list: list,
      filter: q(pick, "[data-rv-reviewers-filter]"),
      search: q(pick, "[data-rv-reviewers-search]"),
      api: pick.getAttribute("data-api"),
      author: pick.getAttribute("data-author") || "",
      reviewId: pick.getAttribute("data-review-id") || "",
      draft: pick.hasAttribute("data-draft"),
      canRemove: pick.hasAttribute("data-can-remove"),
      people: people,
      requested: requested,
      also: also,
      suggested: suggested,
      candidates: null,
      shown: PAGE,
      active: "",
      changed: false,
      removed: "",
      typed: false,
    };
    var toggle = q(pick, "[data-rv-reviewers-toggle]");
    panel.hidden = false;
    toggle.setAttribute("aria-expanded", "true");
    fit(panel);
    render();
    focusOwner();
    load(cur);
  }

  // fit moves the panel left by as much as it would run past the
  // viewport's right edge (a toggle near the edge). On a phone the panel
  // is a fixed sheet and CSS keeps it at the left edge.
  function fit(panel) {
    panel.style.left = "";
    var over = panel.getBoundingClientRect().right - (document.documentElement.clientWidth - 8);
    if (over > 0) {
      panel.style.left = -over + "px";
    }
  }

  // close hides the panel; focusToggle puts the keyboard back on the
  // button that opened it. A change made while it was open redraws the
  // header from the server.
  function close(focusToggle) {
    if (!cur) {
      return;
    }
    var st = cur;
    cur = null;
    var toggle = q(st.pick, "[data-rv-reviewers-toggle]");
    st.panel.hidden = true;
    toggle.setAttribute("aria-expanded", "false");
    if (st.filter) {
      st.filter.value = "";
    }
    if (focusToggle) {
      toggle.focus();
    }
    if (st.changed || heldRefresh) {
      refreshHeader();
    }
  }

  // load fetches everyone who can approve and redraws the list with them.
  function load(st) {
    fetch(st.pick.getAttribute("data-candidates"), { headers: { Accept: "application/json" } })
      .then(function (r) {
        return r.ok ? r.json() : Promise.reject(new Error("Could not load people"));
      })
      .then(function (list) {
        if (cur !== st) {
          return;
        }
        var cands = [];
        var can = {};
        (list || []).forEach(function (c) {
          if (!c.ulid || c.ulid === st.author) {
            return;
          }
          can[c.ulid] = true;
          cands.push(c.ulid);
          var have = st.people[c.ulid];
          if (have) {
            // The server's row knows the state; the candidate list may
            // know a newer avatar or name.
            have.name = have.name || c.name || "";
            have.avatar = have.avatar || c.avatar_url || "";
          } else {
            st.people[c.ulid] = personFromCandidate(c);
          }
        });
        // A requested reviewer who is not among the people who can approve
        // cannot approve this review.
        st.requested.forEach(function (k) {
          var p = st.people[k];
          if (p && !can[k] && !p.cant && p.state !== "lgtm") {
            p.cant = true;
            p.word = "can't approve";
            p.detail = "Can't approve this review";
          }
        });
        st.suggested.forEach(function (s) {
          if (st.people[s.ulid]) {
            st.people[s.ulid].reason = s.reason;
          }
        });
        st.candidates = cands;
        if (cands.length > PAGE && st.search) {
          st.search.hidden = false;
          st.filter.placeholder = "Search " + cands.length + " people";
          if (!st.typed && document.activeElement === st.list) {
            st.filter.focus();
          }
        }
        render();
      })
      .catch(function (err) {
        toast(err.message);
      });
  }

  function byHandle(a, b) {
    return a.handle.localeCompare(b.handle);
  }

  // sections is what the list shows with no search: Requested, Also
  // approved, then everyone else when there are few, else Suggested.
  function sections(st) {
    var out = [];
    var listed = {};
    function keys(list) {
      return list.filter(function (k) {
        listed[k] = true;
        return !!st.people[k];
      });
    }
    var req = keys(st.requested);
    if (req.length) {
      out.push({ title: "Requested", count: req.length, keys: req });
    }
    var also = keys(st.also);
    if (also.length) {
      out.push({ title: "Also approved", keys: also });
    }
    if (st.candidates) {
      var rest = st.candidates.filter(function (k) {
        return !listed[k];
      });
      if (st.candidates.length <= PAGE) {
        var all = rest
          .map(function (k) {
            return st.people[k];
          })
          .sort(byHandle)
          .map(function (p) {
            return p.key;
          });
        if (all.length) {
          out.push({ title: "", keys: all });
        }
      } else {
        var sug = st.suggested
          .map(function (s) {
            return s.ulid;
          })
          .filter(function (k) {
            return rest.indexOf(k) >= 0;
          })
          .slice(0, SUGGEST);
        if (sug.length) {
          out.push({ title: "Suggested", keys: sug });
        }
      }
    }
    return out;
  }

  // matches is the people whose handle or name holds text: requested
  // first, then the suggested, then by handle.
  function matches(st, text) {
    var t = text.toLowerCase();
    var sug = {};
    st.suggested.forEach(function (s, i) {
      sug[s.ulid] = i + 1;
    });
    var rank = function (p) {
      return p.requested ? 0 : sug[p.key] ? 1 : 2;
    };
    return Object.keys(st.people)
      .map(function (k) {
        return st.people[k];
      })
      .filter(function (p) {
        return (p.handle + "\n" + p.name).toLowerCase().indexOf(t) >= 0;
      })
      .sort(function (a, b) {
        return rank(a) - rank(b) || (sug[a.key] || 0) - (sug[b.key] || 0) || byHandle(a, b);
      });
  }

  // render redraws the list from the model.
  function render() {
    var st = cur;
    if (!st) {
      return;
    }
    var list = st.list;
    while (list.firstChild) {
      list.removeChild(list.firstChild);
    }
    var text = st.filter ? st.filter.value.trim() : "";
    if (text) {
      var found = matches(st, text);
      found.slice(0, st.shown).forEach(function (p) {
        list.appendChild(row(st, p, text));
      });
      if (found.length > st.shown) {
        var more = document.createElement("span");
        more.className = "rv-rp-more";
        more.id = "rv-rp-more";
        more.setAttribute("role", "option");
        more.setAttribute("aria-selected", "false");
        more.setAttribute("data-rv-more", "");
        more.textContent = "Show " + Math.min(PAGE, found.length - st.shown) + " more";
        list.appendChild(more);
      }
      if (!found.length) {
        list.appendChild(empty("No one matches"));
      }
    } else {
      var secs = sections(st);
      secs.forEach(function (sec, i) {
        if (i > 0) {
          var hr = document.createElement("span");
          hr.className = "rv-pop-hr";
          hr.setAttribute("role", "separator");
          list.appendChild(hr);
        }
        if (sec.title) {
          var h = document.createElement("span");
          h.className = "rv-pop-sec rv-rp-sec";
          h.setAttribute("role", "presentation");
          var name = document.createElement("span");
          name.textContent = sec.title;
          h.appendChild(name);
          if (sec.count) {
            var n = document.createElement("span");
            n.className = "n";
            n.textContent = String(sec.count);
            h.appendChild(n);
          }
          list.appendChild(h);
        }
        sec.keys.forEach(function (k) {
          list.appendChild(row(st, st.people[k], ""));
        });
      });
      if (!secs.length && st.candidates) {
        list.appendChild(empty("No one else can approve"));
      }
    }
    setActive(st.active && document.getElementById(st.active) ? st.active : "");
  }

  function empty(text) {
    var e = document.createElement("span");
    e.className = "rv-rp-empty";
    e.textContent = text;
    return e;
  }

  // lockReason says why the viewer may not uncheck p, "" when they may.
  function lockReason(st, p) {
    if (p.requested && !st.canRemove) {
      return "Only a repo admin can remove a reviewer";
    }
    return "";
  }

  // detailOf is a row's hover title: its state's detail, or why it is
  // suggested.
  function detailOf(p) {
    return p.detail || p.reason || "";
  }

  // labelOf is a row's accessible name: "jonas, Jonas Weber, not
  // requested, Commented on R4".
  function labelOf(p) {
    var parts = [p.handle];
    if (p.name && p.name !== p.handle) {
      parts.push(p.name);
    }
    parts.push(p.word || (p.requested ? "requested" : "not requested"));
    var d = detailOf(p);
    if (d) {
      parts.push(d);
    }
    return parts.join(", ");
  }

  // marked appends text to el with every case-insensitive match of hit in
  // bold.
  function marked(el, text, hit) {
    if (!hit) {
      el.textContent = text;
      return;
    }
    var lower = text.toLowerCase();
    var h = hit.toLowerCase();
    var at = 0;
    for (;;) {
      var i = lower.indexOf(h, at);
      if (i < 0) {
        break;
      }
      el.appendChild(document.createTextNode(text.slice(at, i)));
      var b = document.createElement("b");
      b.textContent = text.slice(i, i + h.length);
      el.appendChild(b);
      at = i + h.length;
    }
    el.appendChild(document.createTextNode(text.slice(at)));
  }

  // row draws p as the server draws a row (reviewerOption).
  function row(st, p, hit) {
    var label = document.createElement("label");
    label.className = "iss-pick-row rv-rp-row";
    label.id = "rv-rp-opt-" + p.key;
    label.setAttribute("role", "option");
    label.setAttribute("data-rv-key", p.key);
    var why = lockReason(st, p);
    var box = document.createElement("input");
    box.type = "checkbox";
    box.className = "gs-check";
    box.tabIndex = -1;
    box.setAttribute("aria-hidden", "true");
    box.value = p.key;
    label.appendChild(box);

    var person = document.createElement("span");
    person.className = "rv-person";
    var av = document.createElement("span");
    av.className = "avatar";
    av.setAttribute("aria-hidden", "true");
    av.textContent = (p.handle || "?").charAt(0).toUpperCase();
    if (p.avatar) {
      var img = document.createElement("img");
      img.src = p.avatar;
      img.alt = "";
      img.loading = "lazy";
      img.setAttribute("data-remove-on-error", "");
      av.appendChild(img);
    }
    person.appendChild(av);
    var handle = document.createElement("span");
    handle.className = "handle rv-cut";
    marked(handle, p.handle, hit);
    person.appendChild(handle);
    var name = document.createElement("span");
    name.className = "rv-name rv-cut";
    if (p.name && p.name !== p.handle) {
      marked(name, p.name, hit);
    }
    person.appendChild(name);
    var state = document.createElement("span");
    state.className = "state";
    var word = document.createElement("span");
    word.setAttribute("data-rv-word-text", "");
    state.appendChild(word);
    person.appendChild(state);
    label.appendChild(person);
    paint(st, label, p);
    if (why) {
      var lock = document.createElement("span");
      lock.className = "rv-lock";
      lock.title = why;
      lock.innerHTML =
        '<svg class="w-3 h-3" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3.5" y="7" width="9" height="6.5" rx="1.25"></rect><path d="M5.5 7V4.75a2.5 2.5 0 0 1 5 0V7"></path></svg>';
      var sr = document.createElement("span");
      sr.className = "sr-only";
      sr.textContent = why;
      lock.appendChild(sr);
      state.appendChild(lock);
    }
    return label;
  }

  // paint sets a row's checkbox, state and words from p.
  function paint(st, label, p) {
    var why = lockReason(st, p);
    var box = q(label, 'input[type="checkbox"]');
    box.checked = p.requested;
    box.disabled = !!why;
    label.setAttribute("aria-selected", p.requested ? "true" : "false");
    if (why) {
      label.setAttribute("aria-disabled", "true");
    } else {
      label.removeAttribute("aria-disabled");
    }
    label.setAttribute("aria-label", labelOf(p));
    var d = detailOf(p);
    if (d) {
      label.title = d;
    } else {
      label.removeAttribute("title");
    }
    var person = q(label, ".rv-person");
    person.setAttribute("data-state", p.state);
    q(label, ".handle").classList.toggle("is-struck", p.cant);
    q(label, "[data-rv-word-text]").textContent = p.word;
  }

  function repaint(st, key) {
    var label = document.getElementById("rv-rp-opt-" + key);
    if (label && st.list.contains(label)) {
      paint(st, label, st.people[key]);
    }
  }

  function owner(st) {
    return st.search && !st.search.hidden ? st.filter : st.list;
  }

  function focusOwner() {
    if (cur) {
      owner(cur).focus();
    }
  }

  function options(st) {
    return Array.prototype.slice.call(st.list.querySelectorAll('[role="option"]'));
  }

  // setActive marks the option with id active and points the focus owner
  // at it.
  function setActive(id) {
    var st = cur;
    if (!st) {
      return;
    }
    st.active = id;
    options(st).forEach(function (o) {
      o.classList.toggle("is-active", o.id === id);
    });
    [st.filter, st.list].forEach(function (el) {
      if (!el) {
        return;
      }
      if (id) {
        el.setAttribute("aria-activedescendant", id);
      } else {
        el.removeAttribute("aria-activedescendant");
      }
    });
    var el = id && document.getElementById(id);
    if (el && el.scrollIntoView) {
      el.scrollIntoView({ block: "nearest" });
    }
  }

  function move(delta, to) {
    var st = cur;
    var opts = options(st);
    if (!opts.length) {
      return;
    }
    var at = -1;
    opts.forEach(function (o, i) {
      if (o.id === st.active) {
        at = i;
      }
    });
    var next;
    if (to === "first") {
      next = 0;
    } else if (to === "last") {
      next = opts.length - 1;
    } else if (at < 0) {
      next = delta > 0 ? 0 : opts.length - 1;
    } else {
      next = Math.min(opts.length - 1, Math.max(0, at + delta));
    }
    setActive(opts[next].id);
  }

  function announce(st, text) {
    var live = q(st.pick, "[data-rv-reviewers-live]");
    if (!live) {
      return;
    }
    live.textContent = "";
    setTimeout(function () {
      live.textContent = text;
    }, 30);
  }

  // waitingWord is what a person who was just asked reads while they have
  // no LGTM: queued on a draft, whose reviewers hear of it once it is
  // ready.
  function waitingWord(st, p) {
    if (st.draft) {
      p.word = "queued";
      p.detail = "Notified when " + st.reviewId + " is ready";
    } else {
      p.word = "waiting";
      p.detail = "No LGTM yet";
    }
  }

  // setRequested asks key to review (want) or removes them, saving at
  // once. The row changes first and goes back if the server refuses.
  function setRequested(key, want, fromUndo) {
    var st = cur;
    var p = st && st.people[key];
    if (!p || p.requested === want) {
      return;
    }
    // A toggle while the last save is in flight, or of a locked row, puts
    // the checkbox back as it was.
    if (p.busy || (!want && lockReason(st, p))) {
      repaint(st, key);
      return;
    }
    var before = { requested: p.requested, word: p.word, detail: p.detail };
    p.requested = want;
    p.busy = true;
    if (p.state === "none" && !p.cant) {
      if (want) {
        waitingWord(st, p);
      } else {
        p.word = "removed";
        p.detail = "";
      }
    }
    repaint(st, key);
    var req = want
      ? send("POST", st.api + "/reviewers", { reviewer_ulid: key })
      : send("DELETE", st.api + "/reviewers/" + encodeURIComponent(key));
    req.then(
      function () {
        p.busy = false;
        st.changed = true;
        announce(st, p.handle + (want ? " requested" : " removed"));
        var foot = q(st.pick, "[data-rv-reviewers-foot]");
        if (!want) {
          st.removed = key;
          q(st.pick, "[data-rv-reviewers-said]").textContent = "Removed " + p.handle + ".";
          foot.hidden = false;
        } else if (fromUndo || st.removed === key) {
          st.removed = "";
          foot.hidden = true;
        }
        if (cur === st) {
          repaint(st, key);
        }
      },
      function (err) {
        p.busy = false;
        p.requested = before.requested;
        p.word = before.word;
        p.detail = before.detail;
        if (cur === st) {
          repaint(st, key);
        }
        toast(err.message);
      },
    );
  }

  function activate() {
    var st = cur;
    var el = st.active && document.getElementById(st.active);
    if (!el) {
      return;
    }
    if (el.hasAttribute("data-rv-more")) {
      st.shown += PAGE;
      var before = options(st).length - 1;
      render();
      var opts = options(st);
      if (opts[before]) {
        setActive(opts[before].id);
      }
      return;
    }
    var key = el.getAttribute("data-rv-key");
    if (key && st.people[key]) {
      setRequested(key, !st.people[key].requested);
    }
  }

  function pickOf(el) {
    return el && el.closest ? el.closest("[data-rv-reviewers]") : null;
  }

  document.addEventListener("click", function (ev) {
    var t = ev.target;
    if (!t || !t.closest) {
      return;
    }
    var opener = t.closest("[data-rv-reviewers-open]");
    if (opener) {
      var target = document.querySelector("[data-rv-reviewers]");
      if (target && !cur) {
        var tg = q(target, "[data-rv-reviewers-toggle]");
        if (tg && tg.scrollIntoView) {
          tg.scrollIntoView({ block: "nearest" });
        }
        open(target);
      }
      return;
    }
    var toggle = t.closest("[data-rv-reviewers-toggle]");
    if (toggle) {
      var pick = pickOf(toggle);
      if (cur && cur.pick === pick) {
        close(false);
      } else {
        close(false);
        open(pick);
      }
      return;
    }
    if (!cur) {
      return;
    }
    if (!cur.panel.contains(t)) {
      close(false);
      return;
    }
    if (t.closest("[data-rv-reviewers-done]")) {
      close(true);
      return;
    }
    if (t.closest("[data-rv-reviewers-undo]")) {
      if (cur.removed) {
        setRequested(cur.removed, true, true);
      }
      return;
    }
    var more = t.closest("[data-rv-more]");
    if (more) {
      setActive(more.id);
      activate();
      return;
    }
    var opt = t.closest('[role="option"]');
    if (opt) {
      setActive(opt.id);
    }
  });

  // A click on a row's label toggles its box: save what it now says, and
  // hand the focus back to the list so the keyboard keeps working.
  document.addEventListener("change", function (ev) {
    var box = ev.target;
    if (
      !cur ||
      !box ||
      !box.matches ||
      !box.matches('[data-rv-reviewers-list] input[type="checkbox"]')
    ) {
      return;
    }
    var want = box.checked;
    var key = box.value;
    box.checked = !want;
    setRequested(key, want);
    if (document.activeElement === box) {
      cur.list.focus();
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (!cur) {
      return;
    }
    var inside = cur.panel.contains(ev.target);
    if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      close(inside || cur.pick.contains(document.activeElement));
      return;
    }
    if (!inside || (ev.target.closest && ev.target.closest("button"))) {
      return;
    }
    var typing = ev.target === cur.filter && cur.filter.value !== "";
    switch (ev.key) {
      case "ArrowDown":
        ev.preventDefault();
        move(1);
        break;
      case "ArrowUp":
        ev.preventDefault();
        move(-1);
        break;
      case "Home":
        if (!typing) {
          ev.preventDefault();
          move(0, "first");
        }
        break;
      case "End":
        if (!typing) {
          ev.preventDefault();
          move(0, "last");
        }
        break;
      case "Enter":
        ev.preventDefault();
        if (!cur.active) {
          move(1);
        }
        activate();
        break;
      case " ":
        if (!typing) {
          ev.preventDefault();
          activate();
        }
        break;
    }
  });

  document.addEventListener("input", function (ev) {
    if (cur && ev.target === cur.filter) {
      cur.typed = true;
      cur.shown = PAGE;
      cur.active = "";
      render();
      if (cur.filter.value.trim()) {
        move(0, "first");
      }
    }
  });

  // Tabbing out of the panel closes it.
  document.addEventListener("focusin", function (ev) {
    if (cur && !cur.pick.contains(ev.target)) {
      close(false);
    }
  });

  // The header's live refresh waits while the picker is open in it. A swap
  // that replaces the toggle while it has focus hands focus to the new one.
  var refocus = false;
  document.addEventListener("htmx:beforeSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || !target.contains) {
      return;
    }
    if (cur && target.contains(cur.pick)) {
      ev.detail.shouldSwap = false;
      heldRefresh = true;
      return;
    }
    var active = document.activeElement;
    refocus = !!(
      active &&
      active.matches &&
      active.matches("[data-rv-reviewers-toggle]") &&
      target.contains(active)
    );
  });
  document.addEventListener("htmx:afterSettle", function () {
    if (!refocus) {
      return;
    }
    refocus = false;
    var toggle = document.querySelector("[data-rv-reviewers-toggle]");
    if (toggle) {
      toggle.focus();
    }
  });
})();
