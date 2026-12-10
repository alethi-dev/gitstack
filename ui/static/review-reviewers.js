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
//     Requested rows (with who the stack's list names and this review
//     leaves out, "not here") and whoever approved unasked. Each open
//     reads data-candidates?review= once: the groups, then everyone who
//     can approve, ranked by the server with a reason. The groups an unmet
//     policy need names come first ("Needed by policy"), then the other
//     groups; with eight people or fewer everyone is listed, past that a
//     search box and up to three Suggested people.
//   - Typing asks the server for the groups and people matching, eight
//     people at a time with "Show N more", the matched text in bold.
//   - A group of more than eight shows a chevron that lists its members
//     (data-candidates?group=), with Back.
//   - Each toggle saves at once: POST data-api/reviewers {reviewer, scope}
//     asks someone, DELETE data-api/reviewers/{key}?scope= takes them off.
//     With more than one open review in the stack (data-scoped) the
//     footer's "This review | Whole stack" says which, remembered for the
//     viewer (data-scope-api); this review's own changes are tagged "only
//     here" and "not here", counted, and Reset (data-reset) drops them. A
//     removal shows an Undo line; a polite live region announces each
//     save. A refused change puts the box back and says why in a toast.
//   - [data-rv-reviewers-request] (the status popover's Request owners)
//     asks for that reviewer without opening the panel.
//   - Keyboard: the search box (or the list, when there is none) owns the
//     focus and points at the active row with aria-activedescendant. Up,
//     Down, Home and End move it; Enter toggles it, and so does Space
//     unless it would type into the search; Right opens a group's members
//     and Left goes back; Escape closes the panel and returns focus to the
//     button.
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
  // search or a group's members show this many at a time.
  var PAGE = 8;
  // At most this many people are suggested.
  var SUGGEST = 3;
  // How long typing rests before the search asks the server.
  var SEARCH_WAIT = 150;
  // Mirrors ReviewerEntry.Lock for a reviewer GitHub requested.
  var LOCK_GITHUB = "Requested on GitHub; remove it there";
  var ICON_LOCK =
    '<svg class="w-3 h-3" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3.5" y="7" width="9" height="6.5" rx="1.25"></rect><path d="M5.5 7V4.75a2.5 2.5 0 0 1 5 0V7"></path></svg>';
  var ICON_GROUP =
    '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="5.5" r="2.25"></circle><path d="M2 13.25c.4-2.4 2-3.75 4-3.75s3.6 1.35 4 3.75"></path><circle cx="11.25" cy="5" r="1.9"></circle><path d="M11.75 9.4c1.6.25 2.75 1.55 3 3.85"></path></svg>';
  var ICON_PR =
    '<svg class="w-3 h-3" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="4" cy="3.5" r="1.75"></circle><circle cx="4" cy="12.5" r="1.75"></circle><circle cx="12" cy="12.5" r="1.75"></circle><path d="M4 5.25v5.5M12 10.75V6.5A1.5 1.5 0 0 0 10.5 5H8.25M10 3.25 8.25 5 10 6.75"></path></svg>';
  var ICON_MEMBERS =
    '<svg class="w-3 h-3" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 4l4 4-4 4"></path></svg>';
  var heldRefresh = false;
  // The open picker's state (see open), or null.
  var cur = null;
  // The viewer's remembered scope, once read from data-me.
  var savedScope = "";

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

  function getJSON(url) {
    return fetch(url, { headers: { Accept: "application/json" } }).then(function (r) {
      return r.ok ? r.json() : Promise.reject(new Error("Could not load reviewers"));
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

  function people(n) {
    return n === 1 ? "1 person" : n + " people";
  }

  // optionID mirrors views.reviewerOptionID.
  function optionID(key) {
    return "rv-rp-opt-" + String(key).replace(/[^A-Za-z0-9]/g, "-");
  }

  // candidatesURL is data-candidates for this review with params.
  function candidatesURL(st, params) {
    var u = st.candidates + "?review=" + encodeURIComponent(st.reviewId);
    Object.keys(params).forEach(function (k) {
      u += "&" + k + "=" + encodeURIComponent(params[k]);
    });
    return u;
  }

  // item reads a row the server drew into the picker's model.
  function itemFromRow(row) {
    return {
      key: row.getAttribute("data-rv-key"),
      group: row.hasAttribute("data-rv-group"),
      size: parseInt(row.getAttribute("data-rv-size") || "0", 10) || 0,
      handle: row.getAttribute("data-rv-handle") || "",
      name: row.getAttribute("data-rv-name") || "",
      avatar: row.getAttribute("data-rv-avatar") || "",
      state: row.getAttribute("data-rv-state") || "none",
      word: row.getAttribute("data-rv-word") || "",
      detail: row.getAttribute("data-rv-detail") || "",
      tag: row.getAttribute("data-rv-tag") || "",
      lock: row.getAttribute("data-rv-lock") || "",
      github: row.hasAttribute("data-rv-github"),
      cant: row.hasAttribute("data-rv-cant"),
      requested: row.getAttribute("aria-selected") === "true",
      reason: "",
    };
  }

  function blank(key) {
    return {
      key: key,
      group: false,
      size: 0,
      handle: key,
      name: "",
      avatar: "",
      state: "none",
      word: "",
      detail: "",
      tag: "",
      lock: "",
      github: false,
      cant: false,
      requested: false,
      reason: "",
    };
  }

  // learnPerson adds a candidate person to the model, or fills in what
  // the server's row did not know.
  function learnPerson(st, c) {
    var have = st.items[c.ulid];
    if (!have) {
      have = st.items[c.ulid] = blank(c.ulid);
      have.handle = c.handle || c.name || c.ulid;
      have.name = c.name || "";
    }
    have.avatar = have.avatar || c.avatar_url || "";
    have.name = have.name || c.name || "";
    if (c.reason && c.reason.text) {
      have.reason = c.reason.text;
    }
    return c.ulid;
  }

  function learnGroup(st, g) {
    var have = st.items[g.key];
    if (!have) {
      have = st.items[g.key] = blank(g.key);
      have.group = true;
      have.handle = g.name;
    }
    have.size = g.size;
    return g.key;
  }

  // open shows pick's panel. The model starts from the rows the server
  // drew, in their sections; the candidates load once per open.
  function open(pick) {
    var panel = q(pick, "[data-rv-reviewers-panel]");
    var list = q(pick, "[data-rv-reviewers-list]");
    var items = {};
    var requested = [];
    var also = [];
    list.querySelectorAll("[data-rv-key]").forEach(function (row) {
      var it = itemFromRow(row);
      items[it.key] = it;
      (it.requested || it.tag ? requested : also).push(it.key);
    });
    var needs = [];
    try {
      needs = JSON.parse(pick.getAttribute("data-needs") || "[]") || [];
    } catch (_) {
      needs = [];
    }
    cur = {
      pick: pick,
      panel: panel,
      list: list,
      filter: q(pick, "[data-rv-reviewers-filter]"),
      search: q(pick, "[data-rv-reviewers-search]"),
      api: pick.getAttribute("data-api"),
      candidates: pick.getAttribute("data-candidates"),
      author: pick.getAttribute("data-author") || "",
      reviewId: pick.getAttribute("data-review-id") || "",
      draft: pick.hasAttribute("data-draft"),
      removeLock: pick.getAttribute("data-remove-lock") || "",
      scoped: pick.hasAttribute("data-scoped"),
      scope: pick.getAttribute("data-scope") || "stack",
      needs: needs,
      ownerNeeded: pick.hasAttribute("data-owner-needed"),
      items: items,
      requested: requested,
      also: also,
      // From the first read: the groups, the first page of people, and
      // how many people there are.
      groups: null,
      ranked: null,
      total: 0,
      // A search's results, or a group's members: {q, group, groups,
      // keys, total, loading}.
      found: null,
      drill: null,
      active: "",
      changed: false,
      removed: null,
      typed: false,
      timer: 0,
    };
    var toggle = q(pick, "[data-rv-reviewers-toggle]");
    panel.hidden = false;
    toggle.setAttribute("aria-expanded", "true");
    fit(panel);
    if (cur.scoped) {
      readScope(cur);
    }
    render();
    focusOwner();
    load(cur);
  }

  // readScope sets the scope switch from the viewer's remembered scope.
  function readScope(st) {
    var apply = function (scope) {
      if (cur !== st) {
        return;
      }
      st.scope = scope === "review" ? "review" : "stack";
      st.pick.querySelectorAll("[data-rv-reviewers-scope-input]").forEach(function (r) {
        r.checked = r.value === st.scope;
      });
    };
    if (savedScope) {
      apply(savedScope);
      return;
    }
    apply("stack");
    var me = st.pick.getAttribute("data-me");
    if (!me) {
      return;
    }
    getJSON(me)
      .then(function (data) {
        savedScope = (data && data.reviewer_scope) || "stack";
        apply(savedScope);
      })
      .catch(function () {});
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
    clearTimeout(st.timer);
    var toggle = q(st.pick, "[data-rv-reviewers-toggle]");
    st.panel.hidden = true;
    toggle.setAttribute("aria-expanded", "false");
    if (st.filter) {
      st.filter.value = "";
    }
    q(st.pick, "[data-rv-reviewers-group]").hidden = true;
    if (focusToggle) {
      toggle.focus();
    }
    if (st.changed || heldRefresh) {
      refreshHeader();
    }
  }

  // load reads the groups and the ranked people and redraws the list.
  function load(st) {
    getJSON(candidatesURL(st, { limit: PAGE }))
      .then(function (data) {
        if (cur !== st) {
          return;
        }
        st.groups = (data.groups || []).map(function (g) {
          return learnGroup(st, g);
        });
        st.ranked = (data.people || [])
          .filter(function (c) {
            return c.ulid && c.ulid !== st.author;
          })
          .map(function (c) {
            return learnPerson(st, c);
          });
        st.total = data.total || 0;
        if (st.total > PAGE && st.search) {
          st.search.hidden = false;
          setPlaceholder(st);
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

  function setPlaceholder(st) {
    if (!st.filter) {
      return;
    }
    if (st.drill) {
      st.filter.placeholder = "Search " + st.drill.size + " in " + st.drill.handle;
    } else if (st.groups && st.groups.length) {
      st.filter.placeholder = "Search " + people(st.total) + " or groups";
    } else {
      st.filter.placeholder = "Search " + people(st.total);
    }
  }

  // neededBy is the unmet policy need that names group key, or "".
  function neededBy(st, it) {
    if (!it.group) {
      return "";
    }
    if (it.key === "owners") {
      if (!st.ownerNeeded) {
        return "";
      }
      for (var i = 0; i < st.needs.length; i++) {
        if (/owner/i.test(st.needs[i])) {
          return st.needs[i];
        }
      }
      return "Needs an owner's LGTM";
    }
    var name = it.handle.toLowerCase();
    for (var j = 0; j < st.needs.length; j++) {
      var words = st.needs[j].toLowerCase().split(/[^a-z0-9_.-]+/);
      if (words.indexOf(name) >= 0) {
        return st.needs[j];
      }
    }
    return "";
  }

  // sections is what the list shows with no search: Requested, Also
  // approved, Needed by policy, Groups, then everyone else when there are
  // few, else Suggested.
  function sections(st) {
    var out = [];
    var listed = {};
    function keys(list) {
      return list.filter(function (k) {
        if (listed[k] || !st.items[k]) {
          return false;
        }
        listed[k] = true;
        return true;
      });
    }
    var req = keys(st.requested);
    if (req.length) {
      var n = req.filter(function (k) {
        return st.items[k].requested;
      }).length;
      out.push({ title: "Requested", count: String(n), keys: req });
    }
    var also = keys(st.also);
    if (also.length) {
      out.push({ title: "Also approved", keys: also });
    }
    if (!st.groups) {
      return out;
    }
    var needed = keys(
      st.groups.filter(function (k) {
        return !listed[k] && neededBy(st, st.items[k]);
      }),
    );
    if (needed.length) {
      out.push({ title: "Needed by policy", keys: needed });
    }
    var groups = keys(st.groups);
    if (groups.length) {
      out.push({ title: "Groups", keys: groups });
    }
    var rest = keys(st.ranked);
    if (st.total <= PAGE) {
      if (rest.length) {
        out.push({ title: needed.length || groups.length ? "People" : "", keys: rest });
      }
    } else {
      var sug = rest
        .filter(function (k) {
          return !!st.items[k].reason;
        })
        .slice(0, SUGGEST);
      if (sug.length) {
        out.push({ title: "Suggested", keys: sug });
      }
    }
    return out;
  }

  // find asks the server for what matches the search (or, in a group,
  // that group's members), from offset on.
  function find(st, offset) {
    var text = st.filter ? st.filter.value.trim() : "";
    var params = { limit: PAGE, offset: offset };
    if (text) {
      params.q = text;
    }
    if (st.drill) {
      params.group = st.drill.key;
    }
    var want = { q: text, group: st.drill ? st.drill.key : "" };
    if (offset === 0) {
      st.found = { q: want.q, group: want.group, groups: [], keys: [], total: 0, loading: true };
    } else {
      st.found.loading = true;
    }
    return getJSON(candidatesURL(st, params))
      .then(function (data) {
        var f = st.found;
        if (cur !== st || !f || f.q !== want.q || f.group !== want.group) {
          return;
        }
        if (offset === 0 && !st.drill) {
          f.groups = (data.groups || []).map(function (g) {
            return learnGroup(st, g);
          });
        }
        (data.people || []).forEach(function (c) {
          if (c.ulid && c.ulid !== st.author && f.keys.indexOf(c.ulid) < 0) {
            f.keys.push(learnPerson(st, c));
          }
        });
        f.total = data.total || 0;
        f.loading = false;
        render();
      })
      .catch(function (err) {
        if (st.found) {
          st.found.loading = false;
        }
        toast(err.message);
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
    if (st.drill) {
      renderDrill(st, text);
    } else if (text) {
      renderFound(st, text);
    } else {
      var secs = sections(st);
      secs.forEach(function (sec, i) {
        if (i > 0) {
          list.appendChild(hr());
        }
        if (sec.title) {
          list.appendChild(heading(sec.title, sec.count));
        }
        sec.keys.forEach(function (k) {
          list.appendChild(row(st, st.items[k], ""));
        });
      });
      if (!secs.length && st.groups) {
        list.appendChild(empty("No one else can approve"));
      }
    }
    paintFoot(st);
    setActive(st.active && document.getElementById(st.active) ? st.active : "");
  }

  function renderFound(st, text) {
    var f = st.found;
    if (!f || f.q !== text) {
      return;
    }
    f.groups.forEach(function (k) {
      st.list.appendChild(row(st, st.items[k], text));
    });
    // The requested first, in the server's order otherwise.
    var keys = f.keys
      .filter(function (k) {
        return st.items[k].requested;
      })
      .concat(
        f.keys.filter(function (k) {
          return !st.items[k].requested;
        }),
      );
    keys.forEach(function (k) {
      st.list.appendChild(row(st, st.items[k], text));
    });
    if (f.total > f.keys.length) {
      st.list.appendChild(more(Math.min(PAGE, f.total - f.keys.length)));
    }
    if (!f.loading && !f.groups.length && !f.keys.length) {
      st.list.appendChild(empty("No one matches"));
    }
  }

  // renderDrill lists a group: its own row, then its members, a page at
  // a time.
  function renderDrill(st, text) {
    var g = st.items[st.drill.key];
    st.list.appendChild(row(st, g, "", true));
    st.list.appendChild(hr());
    var f = st.found;
    if (!f || f.group !== st.drill.key || f.q !== text) {
      return;
    }
    st.list.appendChild(
      heading(
        text ? "Matching" : "Members",
        f.loading && !f.keys.length ? "" : f.keys.length + " of " + f.total,
      ),
    );
    f.keys.forEach(function (k) {
      st.list.appendChild(row(st, st.items[k], text));
    });
    if (f.total > f.keys.length) {
      st.list.appendChild(more(Math.min(PAGE, f.total - f.keys.length)));
    }
    if (!f.loading && !f.keys.length) {
      st.list.appendChild(empty("No one matches"));
    }
  }

  function hr() {
    var el = document.createElement("span");
    el.className = "rv-pop-hr";
    el.setAttribute("role", "separator");
    return el;
  }

  function heading(title, count) {
    var h = document.createElement("span");
    h.className = "rv-pop-sec rv-rp-sec";
    h.setAttribute("role", "presentation");
    var name = document.createElement("span");
    name.textContent = title;
    h.appendChild(name);
    if (count) {
      var n = document.createElement("span");
      n.className = "n";
      n.textContent = count;
      h.appendChild(n);
    }
    return h;
  }

  function more(n) {
    var el = document.createElement("span");
    el.className = "rv-rp-more";
    el.id = "rv-rp-more";
    el.setAttribute("role", "option");
    el.setAttribute("aria-selected", "false");
    el.setAttribute("data-rv-more", "");
    el.textContent = "Show " + n + " more";
    return el;
  }

  function empty(text) {
    var e = document.createElement("span");
    e.className = "rv-rp-empty";
    e.textContent = text;
    return e;
  }

  // lockReason says why the viewer may not uncheck it, "" when they may.
  function lockReason(st, it) {
    if (!it.requested) {
      return "";
    }
    if (it.github) {
      return LOCK_GITHUB;
    }
    return it.lock || st.removeLock;
  }

  // detailOf is a row's hover title: its state's detail, why it is
  // suggested, or which need or group it is.
  function detailOf(st, it, own) {
    if (it.detail) {
      return it.detail;
    }
    if (it.reason) {
      return it.reason;
    }
    if (it.group) {
      return (
        neededBy(st, it) ||
        (own
          ? "Group " + it.handle + ", " + people(it.size)
          : "Group " + it.handle + ", any 1 of " + people(it.size))
      );
    }
    return "";
  }

  function wordOf(it, own) {
    if (it.word) {
      return it.word;
    }
    return own && it.group ? "any 1" : "";
  }

  function subline(it) {
    if (it.group) {
      return it.size ? people(it.size) : "";
    }
    return it.name && it.name !== it.handle ? it.name : "";
  }

  // labelOf is a row's accessible name: "jonas, Jonas Weber, not
  // requested, Commented on R4".
  function labelOf(st, it, own) {
    var parts = [it.handle];
    var sub = subline(it);
    if (sub) {
      parts.push(sub);
    }
    parts.push(wordOf(it, own) || (it.requested ? "requested" : "not requested"));
    if (it.tag) {
      parts.push(it.tag);
    }
    var d = detailOf(st, it, own);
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

  // row draws it as the server draws a row (reviewerOption). own is a
  // group's own row at the top of its member list.
  function row(st, it, hit, own) {
    var label = document.createElement("label");
    label.className = "iss-pick-row rv-rp-row";
    label.id = optionID(it.key);
    label.setAttribute("role", "option");
    label.setAttribute("data-rv-key", it.key);
    if (own) {
      label.setAttribute("data-rv-own", "");
    }
    var box = document.createElement("input");
    box.type = "checkbox";
    box.className = "gs-check";
    box.tabIndex = -1;
    box.setAttribute("aria-hidden", "true");
    box.value = it.key;
    label.appendChild(box);

    var person = document.createElement("span");
    person.className = "rv-person";
    var av = document.createElement("span");
    av.className = it.group ? "avatar is-group" : "avatar";
    av.setAttribute("aria-hidden", "true");
    if (it.group) {
      av.innerHTML = ICON_GROUP;
    } else {
      av.textContent = (it.handle || "?").charAt(0).toUpperCase();
      if (it.avatar) {
        var img = document.createElement("img");
        img.src = it.avatar;
        img.alt = "";
        img.loading = "lazy";
        img.setAttribute("data-remove-on-error", "");
        av.appendChild(img);
      }
    }
    person.appendChild(av);
    var handle = document.createElement("span");
    handle.className = "handle rv-cut";
    marked(handle, it.handle, hit);
    person.appendChild(handle);
    if (it.github) {
      var gh = document.createElement("span");
      gh.className = "rv-gh";
      gh.title = "Requested on GitHub";
      gh.innerHTML = ICON_PR;
      person.appendChild(gh);
    }
    var name = document.createElement("span");
    name.className = "rv-name rv-cut";
    if (it.group) {
      name.textContent = subline(it);
    } else if (it.name && it.name !== it.handle) {
      marked(name, it.name, hit);
    }
    person.appendChild(name);
    var tag = document.createElement("span");
    tag.className = "rv-tag";
    person.appendChild(tag);
    var state = document.createElement("span");
    state.className = "state";
    var word = document.createElement("span");
    word.setAttribute("data-rv-word-text", "");
    state.appendChild(word);
    var lock = document.createElement("span");
    lock.className = "rv-lock";
    lock.innerHTML = ICON_LOCK;
    var sr = document.createElement("span");
    sr.className = "sr-only";
    lock.appendChild(sr);
    state.appendChild(lock);
    person.appendChild(state);
    label.appendChild(person);
    if (it.group && it.size > PAGE && !own) {
      var slot = document.createElement("button");
      slot.type = "button";
      slot.className = "rv-slot";
      slot.tabIndex = -1;
      slot.setAttribute("aria-label", "Show members of " + it.handle);
      slot.setAttribute("data-rv-members", it.key);
      slot.innerHTML = ICON_MEMBERS;
      label.appendChild(slot);
    }
    paint(st, label, it);
    return label;
  }

  // paint sets a row's checkbox, state, tag, lock and words from it.
  function paint(st, label, it) {
    var own = label.hasAttribute("data-rv-own");
    var why = lockReason(st, it);
    var box = q(label, 'input[type="checkbox"]');
    box.checked = it.requested;
    box.disabled = !!why;
    label.setAttribute("aria-selected", it.requested ? "true" : "false");
    if (why) {
      label.setAttribute("aria-disabled", "true");
    } else {
      label.removeAttribute("aria-disabled");
    }
    label.setAttribute("aria-label", labelOf(st, it, own));
    var d = detailOf(st, it, own);
    if (d) {
      label.title = d;
    } else {
      label.removeAttribute("title");
    }
    q(label, ".rv-person").setAttribute("data-state", it.state);
    q(label, ".handle").classList.toggle("is-struck", it.cant);
    q(label, "[data-rv-word-text]").textContent = wordOf(it, own);
    var tag = q(label, ".rv-tag");
    tag.textContent = it.tag;
    tag.hidden = !it.tag;
    var lock = q(label, ".rv-lock");
    lock.hidden = !why;
    lock.title = why;
    q(lock, ".sr-only").textContent = why;
  }

  function repaint(st, key) {
    var label = document.getElementById(optionID(key));
    if (label && st.list.contains(label)) {
      paint(st, label, st.items[key]);
    }
    paintFoot(st);
  }

  // paintFoot counts this review's own changes beside the scope switch,
  // with Reset when the viewer may take reviewers off.
  function paintFoot(st) {
    var box = q(st.pick, "[data-rv-reviewers-changes]");
    if (!box) {
      return;
    }
    var n = 0;
    Object.keys(st.items).forEach(function (k) {
      if (st.items[k].tag) {
        n++;
      }
    });
    box.hidden = n === 0;
    q(box, "[data-rv-reviewers-changes-text]").textContent =
      (n === 1 ? "1 change on " : n + " changes on ") + st.reviewId + " only";
    q(box, "[data-rv-reviewers-reset]").hidden = !!st.removeLock;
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

  // waitingWord is what a reviewer who was just asked reads while they
  // have no LGTM: queued on a draft, whose reviewers hear of it once it is
  // ready.
  function waitingWord(st, it) {
    if (st.draft) {
      it.word = "queued";
      it.detail = "Notified when " + st.reviewId + " is ready";
    } else if (it.group) {
      it.word = "waiting";
      it.detail = "Any 1 of " + people(it.size) + " in " + it.handle;
    } else {
      it.word = "waiting";
      it.detail = "No LGTM yet";
    }
  }

  // scopeFor is where a toggle of it goes: this review's own change is
  // undone on this review; anything else follows the switch.
  function scopeFor(st, it) {
    return it.tag ? "review" : st.scope;
  }

  // others lists the other reviews a response skipped.
  function others(st, res) {
    var ids = [];
    (res.skipped || []).forEach(function (s) {
      if (s.review_id !== st.reviewId && ids.indexOf(s.review_id) < 0) {
        ids.push(s.review_id);
      }
    });
    return ids;
  }

  function skippedHere(st, res) {
    return (res.skipped || []).some(function (s) {
      return s.review_id === st.reviewId;
    });
  }

  function say(st, text, undo) {
    var foot = q(st.pick, "[data-rv-reviewers-foot]");
    q(st.pick, "[data-rv-reviewers-said]").textContent = text;
    q(st.pick, "[data-rv-reviewers-undo]").hidden = !undo;
    foot.hidden = !text;
  }

  // setRequested asks for key (want) or takes them off, saving at once.
  // The row changes first and goes back if the server refuses.
  function setRequested(key, want, undo) {
    var st = cur;
    var it = st && st.items[key];
    if (!it || it.requested === want) {
      return;
    }
    // A toggle while the last save is in flight, or of a locked row, puts
    // the checkbox back as it was.
    if (it.busy || (!want && lockReason(st, it))) {
      repaint(st, key);
      return;
    }
    var scope = undo ? undo.scope : scopeFor(st, it);
    var before = {
      requested: it.requested,
      word: it.word,
      detail: it.detail,
      tag: it.tag,
      state: it.state,
    };
    it.requested = want;
    it.busy = true;
    if (scope === "review") {
      if (want) {
        it.tag = it.tag === "not here" ? "" : "only here";
      } else {
        it.tag = it.tag === "only here" ? "" : "not here";
      }
    } else {
      it.tag = "";
    }
    if (it.state === "none" && !it.cant) {
      if (want) {
        waitingWord(st, it);
      } else if (it.tag === "not here") {
        // As the server words it (views.ReviewersEdit.NotHere).
        it.word = "";
        it.detail = "On the stack's list, left off " + st.reviewId;
      } else {
        it.word = "removed";
        it.detail = "";
      }
    }
    if (st.requested.indexOf(key) < 0 && (want || it.tag)) {
      st.requested.push(key);
    }
    repaint(st, key);
    var req = want
      ? send("POST", st.api + "/reviewers", { reviewer: key, scope: scope })
      : send(
          "DELETE",
          st.api + "/reviewers/" + encodeURIComponent(key) + "?scope=" + encodeURIComponent(scope),
        );
    req.then(
      function (res) {
        it.busy = false;
        st.changed = true;
        if (skippedHere(st, res)) {
          // This review keeps what it had: a stack-wide removal it
          // refuses leaves the reviewer here as its own addition.
          it.requested = before.requested;
          it.word = before.word;
          it.detail = before.detail;
          it.state = before.state;
          it.tag = want ? before.tag : "only here";
        }
        var kept = others(st, res);
        var name = it.handle;
        if (!want && !skippedHere(st, res)) {
          st.removed = { key: key, scope: scope };
          announce(st, name + " removed");
          say(
            st,
            "Removed " + name + (kept.length ? "; kept on " + kept.join(", ") : "") + ".",
            true,
          );
        } else if (!want) {
          announce(st, name + " kept on " + st.reviewId);
          say(st, "Kept " + name + " on " + st.reviewId + ".", false);
        } else {
          announce(st, name + (skippedHere(st, res) ? " not added here" : " requested"));
          if (kept.length) {
            say(st, "Not added on " + kept.join(", ") + ".", false);
          } else if (undo || (st.removed && st.removed.key === key)) {
            st.removed = null;
            say(st, "", false);
          }
        }
        if (cur === st) {
          repaint(st, key);
        }
      },
      function (err) {
        it.busy = false;
        it.requested = before.requested;
        it.word = before.word;
        it.detail = before.detail;
        it.tag = before.tag;
        it.state = before.state;
        if (cur === st) {
          repaint(st, key);
        }
        toast(err.message);
      },
    );
  }

  // reset drops this review's own changes: it follows its stack's list
  // again.
  function reset(st) {
    var url = st.pick.getAttribute("data-reset");
    if (!url) {
      return;
    }
    send("DELETE", url).then(
      function () {
        st.changed = true;
        Object.keys(st.items).forEach(function (k) {
          var it = st.items[k];
          if (it.tag === "only here") {
            it.requested = false;
            if (it.state === "none" && !it.cant) {
              it.word = "removed";
              it.detail = "";
            }
          } else if (it.tag === "not here") {
            it.requested = true;
            if (it.state === "none" && !it.cant) {
              waitingWord(st, it);
            }
          }
          it.tag = "";
        });
        announce(st, st.reviewId + " follows the stack's reviewers");
        say(st, "", false);
        if (cur === st) {
          render();
        }
      },
      function (err) {
        toast(err.message);
      },
    );
  }

  function setScope(st, scope) {
    st.scope = scope;
    savedScope = scope;
    var url = st.pick.getAttribute("data-scope-api");
    if (url) {
      send("PUT", url, { scope: scope }).catch(function (err) {
        toast(err.message);
      });
    }
  }

  // drill lists group key's members; drill(null) goes back.
  function drill(key) {
    var st = cur;
    var bar = q(st.pick, "[data-rv-reviewers-group]");
    if (st.filter) {
      st.filter.value = "";
    }
    st.active = "";
    st.found = null;
    if (!key) {
      st.drill = null;
      bar.hidden = true;
      setPlaceholder(st);
      render();
      focusOwner();
      return;
    }
    var g = st.items[key];
    st.drill = g;
    bar.hidden = false;
    q(bar, "[data-rv-group-name]").textContent = g.handle;
    q(bar, "[data-rv-group-size]").textContent = people(g.size);
    if (st.search) {
      st.search.hidden = false;
    }
    setPlaceholder(st);
    render();
    find(st, 0);
    focusOwner();
  }

  function activate() {
    var st = cur;
    var el = st.active && document.getElementById(st.active);
    if (!el) {
      return;
    }
    if (el.hasAttribute("data-rv-more")) {
      var before = options(st).length - 1;
      find(st, st.found ? st.found.keys.length : 0).then(function () {
        var opts = options(st);
        if (cur === st && opts[before]) {
          setActive(opts[before].id);
        }
      });
      return;
    }
    var key = el.getAttribute("data-rv-key");
    if (key && st.items[key]) {
      setRequested(key, !st.items[key].requested);
    }
  }

  function pickOf(el) {
    return el && el.closest ? el.closest("[data-rv-reviewers]") : null;
  }

  // requestFromOutside asks for key from a control outside the panel (the
  // status popover's Request owners), in the viewer's scope.
  function requestFromOutside(key) {
    var pick = document.querySelector("[data-rv-reviewers]");
    if (!pick) {
      return;
    }
    var api = pick.getAttribute("data-api");
    var scope = pick.hasAttribute("data-scoped") ? savedScope : "";
    var go = function (s) {
      send("POST", api + "/reviewers", {
        reviewer: key,
        scope: s || pick.getAttribute("data-scope") || "stack",
      }).then(
        function () {
          refreshHeader();
        },
        function (err) {
          toast(err.message);
        },
      );
    };
    if (scope || !pick.hasAttribute("data-scoped") || !pick.getAttribute("data-me")) {
      go(scope);
      return;
    }
    getJSON(pick.getAttribute("data-me")).then(
      function (data) {
        savedScope = (data && data.reviewer_scope) || "stack";
        go(savedScope);
      },
      function () {
        go("stack");
      },
    );
  }

  document.addEventListener("click", function (ev) {
    var t = ev.target;
    if (!t || !t.closest) {
      return;
    }
    var asks = t.closest("[data-rv-reviewers-request]");
    if (asks) {
      requestFromOutside(asks.getAttribute("data-rv-reviewers-request"));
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
        setRequested(cur.removed.key, true, cur.removed);
      }
      return;
    }
    if (t.closest("[data-rv-reviewers-reset]")) {
      reset(cur);
      return;
    }
    if (t.closest("[data-rv-reviewers-back]")) {
      drill(null);
      return;
    }
    var members = t.closest("[data-rv-members]");
    if (members) {
      ev.preventDefault();
      drill(members.getAttribute("data-rv-members"));
      return;
    }
    var moreEl = t.closest("[data-rv-more]");
    if (moreEl) {
      setActive(moreEl.id);
      activate();
      return;
    }
    var opt = t.closest('[role="option"]');
    if (opt) {
      setActive(opt.id);
    }
  });

  // A click on a row's label toggles its box: save what it now says, and
  // hand the focus back to the list so the keyboard keeps working. The
  // scope switch saves the viewer's choice.
  document.addEventListener("change", function (ev) {
    var el = ev.target;
    if (!cur || !el || !el.matches) {
      return;
    }
    if (el.matches("[data-rv-reviewers-scope-input]") && cur.pick.contains(el)) {
      if (el.checked) {
        setScope(cur, el.value);
      }
      return;
    }
    if (!el.matches('[data-rv-reviewers-list] input[type="checkbox"]')) {
      return;
    }
    var want = el.checked;
    var key = el.value;
    el.checked = !want;
    setRequested(key, want);
    if (document.activeElement === el) {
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
    if (
      !inside ||
      (ev.target.closest && ev.target.closest("button")) ||
      (ev.target.matches && ev.target.matches('input[type="radio"]'))
    ) {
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
      case "ArrowRight":
        var act = cur.active && document.getElementById(cur.active);
        var slot = act && act.querySelector("[data-rv-members]");
        if (slot && !typing) {
          ev.preventDefault();
          drill(slot.getAttribute("data-rv-members"));
        }
        break;
      case "ArrowLeft":
        if (cur.drill && !typing) {
          ev.preventDefault();
          drill(null);
        }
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
    if (!cur || ev.target !== cur.filter) {
      return;
    }
    var st = cur;
    st.typed = true;
    st.active = "";
    clearTimeout(st.timer);
    var text = st.filter.value.trim();
    if (!text && !st.drill) {
      st.found = null;
      render();
      return;
    }
    st.timer = setTimeout(function () {
      if (cur !== st) {
        return;
      }
      find(st, 0).then(function () {
        if (cur === st && st.filter.value.trim()) {
          move(0, "first");
        }
      });
    }, SEARCH_WAIT);
  });

  // Tabbing out of the panel closes it.
  document.addEventListener("focusin", function (ev) {
    if (cur && !cur.pick.contains(ev.target)) {
      close(false);
    }
  });

  // The header's live refresh waits while the picker is open in it. A swap
  // that replaces the toggle while it has focus hands focus to the new one
  // once that swap settles; the other swaps the same change sets off (the
  // queue count's, the rail's) settle on their own and leave it be.
  var refocusFrom = null;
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
    if (
      active &&
      active.matches &&
      active.matches("[data-rv-reviewers-toggle]") &&
      target.contains(active)
    ) {
      refocusFrom = target;
    }
  });
  document.addEventListener("htmx:afterSettle", function (ev) {
    if (!refocusFrom || !ev.detail || ev.detail.target !== refocusFrom) {
      return;
    }
    refocusFrom = null;
    var toggle = document.querySelector("[data-rv-reviewers-toggle]");
    if (toggle) {
      toggle.focus();
    }
  });
})();
