// theme.js: the light/dark theme and default/vivid palette switches, shared
// by the console (pageHead) and the public site (SiteHead), so the site gets
// them without loading shell.js.
//
//   - [data-theme-toggle] flips the theme: the console's session nav button
//     and the site nav's toggle.
//   - [data-theme-set] and [data-palette-set] are the two-option switches in
//     the top bar's account menu, the settings page, and the search palette.
//   - A toggle carrying data-theme-toggle-label keeps its aria-label and
//     title naming the theme a click switches to (the site nav's toggle).
//   - A theme-color meta carrying data-theme-color-dark and -light (the
//     site's) follows the theme.
//   - A <picture> source whose media names prefers-color-scheme (a README's
//     light/dark image) follows the theme, not the OS, the way GitHub's
//     themed pictures follow its appearance setting. The server already
//     renders each source for the page's theme, keeping the original query
//     in data-gs-media (markdown.ThemePictureSources), so the browser
//     downloads only the image it shows; this keeps them in step when the
//     theme changes after the page loads.
//
// Loaded with defer in <head>. The listener is delegated on the document, so
// it survives hx-boost swaps; the guard makes a second load a no-op.
(function () {
  if (window.gsThemeLoaded) {
    return;
  }
  window.gsThemeLoaded = true;

  // The two appearance axes. Each is an attribute on <html>, a non-HttpOnly
  // cookie the server reads on the next render (ui/theme), and the controls
  // that pick it: the top bar's role="radio" switches (aria-checked) and the
  // settings page's buttons (aria-pressed), which share one [data-*-set]
  // attribute so each reflects a change made from the other. values[0] is the
  // default. The server stamps data-palette only when vivid, so a bare axis
  // drops its attribute for the default instead of writing it.
  var gsAppearance = {
    theme: {
      attr: "data-theme",
      control: "data-theme-set",
      cookie: "gs_theme",
      values: ["dark", "light"],
    },
    palette: {
      attr: "data-palette",
      control: "data-palette-set",
      cookie: "gs_palette",
      values: ["default", "vivid"],
      bare: true,
    },
  };
  // gsAppearanceValue is an axis's value in effect, or the one a running
  // switch is about to apply (a view transition sets the attribute a frame or
  // so after the click).
  function gsAppearanceValue(axis) {
    return axis.next || document.documentElement.getAttribute(axis.attr) || axis.values[0];
  }
  // gsToggleAppearance flips a two-value axis to whichever value isn't in
  // effect.
  function gsToggleAppearance(axis) {
    var cur = gsAppearanceValue(axis);
    gsSetAppearance(axis, axis.values[0] === cur ? axis.values[1] : axis.values[0]);
  }
  // gsLabelThemeToggles names the theme each labeled toggle would switch to.
  function gsLabelThemeToggles(theme) {
    var label = theme === "light" ? "Switch to dark theme" : "Switch to light theme";
    document.querySelectorAll("[data-theme-toggle-label]").forEach(function (btn) {
      btn.setAttribute("aria-label", label);
      btn.setAttribute("title", label);
    });
  }
  // gsSyncThemeColor points the site's theme-color meta, which names its
  // color per theme (SiteHead), at the theme now in effect.
  function gsSyncThemeColor(theme) {
    var meta = document.querySelector('meta[name="theme-color"][data-theme-color-' + theme + "]");
    if (meta) {
      meta.setAttribute("content", meta.getAttribute("data-theme-color-" + theme));
    }
  }
  // gsSchemeMedia rewrites a <source> media query that names a color scheme
  // so it follows GitStack's theme instead of the OS's: the query is false
  // when its scheme isn't the theme, and otherwise keeps its other
  // conditions ("all" when none are left). It understands one query of
  // "and"-joined conditions; a list, "not" or "or" returns null and the
  // source keeps its query.
  var gsSchemeFeature = /^\(\s*prefers-color-scheme\s*:\s*(dark|light)\s*\)$/i;
  function gsSchemeMedia(query, theme) {
    if (/,|\bnot\b|\bor\b/i.test(query)) {
      return null;
    }
    var rest = [];
    var matches = true;
    var parts = query.trim().split(/\s+and\s+/i);
    for (var i = 0; i < parts.length; i++) {
      var m = gsSchemeFeature.exec(parts[i].trim());
      if (m) {
        matches = matches && m[1].toLowerCase() === theme;
      } else if (/prefers-color-scheme/i.test(parts[i])) {
        return null;
      } else {
        rest.push(parts[i].trim());
      }
    }
    if (!matches) {
      return "not all";
    }
    return rest.length ? rest.join(" and ") : "all";
  }
  // gsSyncPictures points every <picture> source that picks an image by
  // color scheme (README light/dark images) at the theme in effect. Each
  // source's original query is in data-gs-media (the server puts it there,
  // or the first sync saves it) and every sync works from it.
  function gsSyncPictures(theme) {
    document.querySelectorAll("picture > source[media]").forEach(function (source) {
      var query = source.getAttribute("data-gs-media");
      if (query === null) {
        query = source.getAttribute("media");
        if (!/prefers-color-scheme/i.test(query)) {
          return;
        }
        source.setAttribute("data-gs-media", query);
      }
      var media = gsSchemeMedia(query, theme);
      if (media !== null && source.getAttribute("media") !== media) {
        source.setAttribute("media", media);
      }
    });
  }
  function gsSetAppearance(axis, next) {
    var el = document.documentElement;
    if (axis.values.indexOf(next) < 0) {
      next = axis.values[0];
    }
    document.querySelectorAll("[" + axis.control + "]").forEach(function (btn) {
      var on = btn.getAttribute(axis.control) === next ? "true" : "false";
      if (btn.getAttribute("role") === "radio") {
        btn.setAttribute("aria-checked", on);
      } else if (btn.hasAttribute("aria-pressed")) {
        btn.setAttribute("aria-pressed", on);
      }
    });
    if (axis === gsAppearance.theme) {
      gsLabelThemeToggles(next);
    }
    if (gsAppearanceValue(axis) === next) {
      return;
    }
    document.cookie = axis.cookie + "=" + next + ";path=/;max-age=31536000;samesite=lax";
    var apply = function () {
      if (axis.bare && next === axis.values[0]) {
        el.removeAttribute(axis.attr);
      } else {
        el.setAttribute(axis.attr, next);
      }
      if (axis === gsAppearance.theme) {
        gsSyncThemeColor(next);
        gsSyncPictures(next);
      }
      if (axis.next === next) {
        axis.next = null;
      }
    };
    // Cross-fade the switch as one page snapshot (View Transitions) instead
    // of transitioning every element's colors. On a large diff, starting a
    // color transition on each of thousands of spans stalled the first frame
    // past the fade's own length, so code text sat on the old color and then
    // snapped. The snapshot's cost doesn't grow with the DOM. Browsers
    // without the API, and reduced-motion users, switch instantly.
    var reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (!document.startViewTransition || reduce) {
      apply();
      return;
    }
    axis.next = next;
    // data-appearance-switch names the running transition as an appearance
    // switch, so base.css gives it its slower fade and no other view
    // transition (the docs' Focus toggle) takes it. Only the latest switch
    // clears it: a rapid second switch skips the first, which finishes
    // while the second still runs.
    el.setAttribute("data-appearance-switch", "");
    var transition = document.startViewTransition(apply);
    gsAppearanceSwitch = transition;
    // A skipped transition rejects its ready promise; apply still runs, so
    // the rejection is expected noise.
    transition.ready.catch(function () {});
    transition.finished.finally(function () {
      if (gsAppearanceSwitch === transition) {
        gsAppearanceSwitch = null;
        el.removeAttribute("data-appearance-switch");
      }
    });
  }
  // gsAppearanceSwitch is the running appearance switch's view transition.
  var gsAppearanceSwitch = null;

  // Pictures follow the theme from the first render (a no-op for markdown
  // the server rendered for this theme), and again whenever an htmx swap (a
  // boosted navigation, a code-browse pane, a history restore) brings in
  // new markdown. The attribute, not a running switch's next
  // value: that switch's apply syncs again when it lands.
  function gsSyncPicturesNow() {
    gsSyncPictures(
      document.documentElement.getAttribute(gsAppearance.theme.attr) ||
        gsAppearance.theme.values[0],
    );
  }
  gsSyncPicturesNow();
  document.addEventListener("htmx:afterSwap", gsSyncPicturesNow);

  document.addEventListener("click", function (evt) {
    if (!(evt.target instanceof Element)) {
      return;
    }
    if (evt.target.closest("[data-theme-toggle]")) {
      evt.preventDefault();
      gsToggleAppearance(gsAppearance.theme);
      return;
    }
    // Each two-option switch is a toggle: pressing either half, including
    // the one already selected, flips to the other value.
    if (evt.target.closest("[data-theme-set]")) {
      evt.preventDefault();
      gsToggleAppearance(gsAppearance.theme);
      return;
    }
    if (evt.target.closest("[data-palette-set]")) {
      evt.preventDefault();
      gsToggleAppearance(gsAppearance.palette);
    }
  });
})();
