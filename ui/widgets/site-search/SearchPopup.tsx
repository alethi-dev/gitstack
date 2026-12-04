import { createMemo, createSignal, For, onCleanup, onMount, Show, type JSX } from "solid-js";
import {
  groupHits,
  hitMeta,
  hitURL,
  loadIndex,
  markTerms,
  type SearchHit,
  type SearchKind,
  type SearchSource,
} from "./search";
import { isTypingTarget } from "../shared/keyboard";

// SearchPopup is the public site's search, shaped like the console's
// global search (ui/views/navbar_search.templ, shell.js): it opens in place
// over the bar's search trigger, a 34px input with the results panel under
// it, and no dimmed page. A click on any [data-site-search-open] button,
// Cmd K / Ctrl K, or "/" outside a field opens it. Keyboard-first, as in
// the console: the arrows and Tab move through the rows, Shift+Tab cycles
// the filter chips, Enter opens a row (Cmd/Ctrl+Enter in a new tab),
// Escape closes. Focus stays in the input the whole time.

export interface SearchPopupProps {
  indexURL: string;
}

const CHIPS: { kind: SearchKind; label: string }[] = [
  { kind: "all", label: "All" },
  { kind: "docs", label: "Docs" },
  { kind: "blog", label: "Blog" },
  { kind: "changelog", label: "Changelog" },
];

const GROUP_LABEL: Record<SearchSource, string> = {
  docs: "Docs",
  blog: "Blog",
  changelog: "Changelog",
};

/**
 * A selectable row: a hit, or a group's "N more" row, which switches to
 * that group's chip.
 */
type Item =
  | { index: number; hit: SearchHit }
  | { index: number; more: SearchSource; count: number };

interface GroupView {
  source: SearchSource;
  items: Item[];
}

const optionID = (i: number) => `site-search-opt-${i}`;

export function SearchPopup(props: SearchPopupProps) {
  const [open, setOpen] = createSignal(false);
  const [query, setQuery] = createSignal("");
  const [kind, setKind] = createSignal<SearchKind>("all");
  const [hits, setHits] = createSignal<SearchHit[]>([]);
  // The query the hits answer; the empty message waits until it is the
  // one in the box.
  const [answered, setAnswered] = createSignal("");
  const [failed, setFailed] = createSignal(false);
  const [selected, setSelected] = createSignal(0);
  let inputEl: HTMLInputElement | undefined;
  let popEl: HTMLDivElement | undefined;
  let resultsEl: HTMLDivElement | undefined;
  // Bumped per keystroke, so a slow first index load can't overwrite the
  // hits of a later query.
  let generation = 0;
  // Enter pressed before the hits caught up opens the first row once they do.
  let pendingEnter = false;
  // The trigger that gets focus back when the search closes.
  let opener: HTMLElement | null = null;

  const view = createMemo(() => {
    const groups: GroupView[] = [];
    const items: Item[] = [];
    for (const g of groupHits(hits(), kind())) {
      const gv: GroupView = { source: g.source, items: [] };
      for (const hit of g.hits) {
        const item = { index: items.length, hit };
        items.push(item);
        gv.items.push(item);
      }
      if (g.more > 0) {
        const item = { index: items.length, more: g.source, count: g.more };
        items.push(item);
        gv.items.push(item);
      }
      groups.push(gv);
    }
    return { groups, items };
  });

  const setTriggersExpanded = (expanded: boolean) => {
    document.querySelectorAll("[data-site-search-open]").forEach((el) => {
      el.setAttribute("aria-expanded", expanded ? "true" : "false");
    });
  };

  const show = (trigger?: HTMLElement) => {
    if (!open()) {
      opener = trigger ?? visibleTrigger();
      setOpen(true);
      setTriggersExpanded(true);
      // Start fetching the index while the visitor types.
      loadIndex(props.indexURL).catch(() => {});
    }
    requestAnimationFrame(() => {
      inputEl?.focus();
      inputEl?.select();
    });
  };

  // close hides the search; restoreFocus hands focus back to the trigger
  // (not when a row navigates away).
  const close = (restoreFocus: boolean) => {
    if (!open()) return;
    setOpen(false);
    setTriggersExpanded(false);
    pendingEnter = false;
    const back = opener;
    opener = null;
    if (restoreFocus && back?.isConnected) back.focus({ preventScroll: true });
    return back;
  };

  const runSearch = (q: string) => {
    const gen = ++generation;
    if (!q.trim()) {
      setHits([]);
      setAnswered(q);
      toTop();
      return;
    }
    loadIndex(props.indexURL).then(
      (index) => {
        if (gen !== generation) return;
        setFailed(false);
        setHits(index.search(q));
        setAnswered(q);
        toTop();
        if (pendingEnter) {
          pendingEnter = false;
          activate(view().items[0], false);
        }
      },
      () => {
        if (gen !== generation) return;
        setFailed(true);
        pendingEnter = false;
      },
    );
  };

  // toTop highlights the first row of fresh results (a new query or chip)
  // and scrolls the list back up to it.
  const toTop = () => {
    setSelected(0);
    if (resultsEl) resultsEl.scrollTop = 0;
  };

  const select = (i: number, scroll: boolean) => {
    setSelected(i);
    if (scroll) document.getElementById(optionID(i))?.scrollIntoView({ block: "nearest" });
  };

  const switchKind = (k: SearchKind) => {
    setKind(k);
    toTop();
    inputEl?.focus();
  };

  const cycleKind = () => {
    const at = CHIPS.findIndex((c) => c.kind === kind());
    switchKind(CHIPS[(at + 1) % CHIPS.length].kind);
  };

  // activate opens a row as Enter does; newTab is Cmd/Ctrl.
  const activate = (item: Item | undefined, newTab: boolean) => {
    if (!item) return;
    if ("more" in item) {
      switchKind(item.more);
      return;
    }
    const url = hitURL(item.hit);
    if (newTab) {
      window.open(url, "_blank", "noopener");
      return;
    }
    close(false);
    navigate(url);
  };

  onMount(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "k") {
        e.preventDefault();
        show();
        return;
      }
      if (
        e.key === "/" &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey &&
        !open() &&
        !isTypingTarget(e.target)
      ) {
        e.preventDefault();
        show();
      }
    };
    // Escape in the capture phase, and only while open, so page handlers
    // (the reader's focus mode) never see an Escape the search consumed.
    const onEscape = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || !open() || composing(e)) return;
      e.preventDefault();
      e.stopPropagation();
      close(true);
    };
    const onClick = (e: MouseEvent) => {
      const trigger =
        e.target instanceof Element
          ? e.target.closest<HTMLElement>("[data-site-search-open]")
          : null;
      if (!trigger) return;
      e.preventDefault();
      if (open()) close(true);
      else show(trigger);
    };
    // A press outside the popup (mouse, pen or touch) closes it. Focus goes
    // where the press put it, or back to the trigger when it landed on
    // nothing focusable.
    const onPointerDown = (e: Event) => {
      if (!open() || !(e.target instanceof Node)) return;
      if (popEl?.contains(e.target)) return;
      if (e.target instanceof Element && e.target.closest("[data-site-search-open]")) return;
      const back = close(false);
      setTimeout(() => {
        const active = document.activeElement;
        if ((!active || active === document.body) && back?.isConnected) {
          back.focus({ preventScroll: true });
        }
      }, 0);
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("keydown", onEscape, true);
    document.addEventListener("click", onClick);
    document.addEventListener("pointerdown", onPointerDown, true);
    onCleanup(() => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("keydown", onEscape, true);
      document.removeEventListener("click", onClick);
      document.removeEventListener("pointerdown", onPointerDown, true);
    });
  });

  const onInputKey = (e: KeyboardEvent) => {
    // Keys typed while an IME composes text (Enter commits the candidate,
    // the arrows pick one) belong to the IME.
    if (composing(e)) return;
    // Shift+Tab cycles the filter chips; plain Tab walks the rows like
    // ArrowDown. Either way focus stays in the input.
    if (e.key === "Tab" && e.shiftKey) {
      e.preventDefault();
      cycleKind();
      return;
    }
    const items = view().items;
    if (e.key === "Enter") {
      e.preventDefault();
      const mod = e.metaKey || e.ctrlKey;
      // Hits still answering an older query would open the wrong page:
      // plain Enter waits for the current query's and opens their first.
      if (!mod && answered() !== query() && query().trim()) {
        pendingEnter = true;
        return;
      }
      activate(items[selected()] ?? items[0], mod);
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Tab") return;
    e.preventDefault();
    if (items.length === 0) return;
    let next = e.key === "ArrowUp" ? selected() - 1 : selected() + 1;
    if (next < 0) next = items.length - 1;
    else if (next >= items.length) next = 0;
    select(next, true);
  };

  const onRowClick = (e: MouseEvent, item: Item) => {
    // A modified or middle click opens the link the browser's way.
    if ("hit" in item && (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0)) {
      return;
    }
    e.preventDefault();
    activate(item, false);
  };

  const isMac = /Mac|iPhone|iPad/.test(navigator.userAgent);
  const empty = () =>
    !!query().trim() && answered() === query() && !failed() && view().items.length === 0;

  return (
    <Show when={open()}>
      <div
        class="ss-pop"
        ref={popEl}
        role="dialog"
        aria-label="Search docs, blog, and changelog"
        data-site-search-popup
        onMouseDown={(e) => {
          // Keep focus in the input: rows and chips act on click.
          if (e.target !== inputEl) e.preventDefault();
        }}
      >
        <label class="ss-q">
          <SearchIcon />
          <input
            ref={inputEl}
            class="ss-input"
            type="text"
            role="combobox"
            aria-label="Search docs, blog, and changelog"
            aria-expanded="true"
            aria-controls="site-search-results"
            aria-autocomplete="list"
            aria-activedescendant={
              view().items.length
                ? optionID(Math.min(selected(), view().items.length - 1))
                : undefined
            }
            placeholder="Search docs, blog, and changelog"
            value={query()}
            spellcheck={false}
            autocomplete="off"
            onInput={(e) => {
              setQuery(e.currentTarget.value);
              runSearch(e.currentTarget.value);
            }}
            onKeyDown={onInputKey}
          />
          <button
            type="button"
            class="ss-kbd ss-close"
            aria-label="Close search"
            tabindex="-1"
            onClick={() => close(true)}
          >
            esc
          </button>
        </label>
        <div class="ss-panel">
          <div class="ss-chips" role="group" aria-label="Show">
            <For each={CHIPS}>
              {(c) => (
                <button
                  type="button"
                  class="ss-chip"
                  aria-pressed={kind() === c.kind ? "true" : "false"}
                  tabindex="-1"
                  data-search-kind={c.kind}
                  onClick={() => switchKind(c.kind)}
                >
                  {c.label}
                </button>
              )}
            </For>
          </div>
          <div class="ss-results" ref={resultsEl}>
            <Show when={!query().trim()}>
              <p class="ss-note" data-search-hint>
                Search the docs, the blog, and the changelog. A command like{" "}
                <span class="ss-code">gs submit</span> finds its reference section, and a word like{" "}
                <span class="ss-code">land</span> finds every page that mentions it.
              </p>
            </Show>
            <Show when={failed() && query().trim()}>
              <p class="ss-note" data-search-error>
                Search could not load. Try again in a moment.
              </p>
            </Show>
            <Show when={empty()}>
              <p class="ss-note" data-search-empty>
                No results for "{query().trim()}"
                {kind() === "all" ? "" : ` in ${GROUP_LABEL[kind() as SearchSource].toLowerCase()}`}
                .
              </p>
            </Show>
            <div id="site-search-results" role="listbox" aria-label="Search results">
              <For each={view().groups}>
                {(g) => (
                  <div role="group" aria-labelledby={`site-search-group-${g.source}`}>
                    <div
                      id={`site-search-group-${g.source}`}
                      class="ss-group"
                      role="presentation"
                      data-search-group={g.source}
                    >
                      {GROUP_LABEL[g.source]}
                    </div>
                    <For each={g.items}>
                      {(item) =>
                        "hit" in item ? (
                          <a
                            id={optionID(item.index)}
                            class="ss-row"
                            href={hitURL(item.hit)}
                            role="option"
                            aria-selected={selected() === item.index ? "true" : "false"}
                            data-search-item={item.hit.source}
                            onMouseMove={() =>
                              selected() !== item.index && select(item.index, false)
                            }
                            onClick={(e) => onRowClick(e, item)}
                          >
                            <HitIcon hit={item.hit} />
                            <span class="ss-text">
                              <span class="ss-title">
                                <Show
                                  when={item.hit.sectionTitle}
                                  fallback={<Marked text={item.hit.pageTitle} query={query()} />}
                                >
                                  <span class="ss-page">{item.hit.pageTitle} › </span>
                                  <Marked text={item.hit.sectionTitle} query={query()} />
                                </Show>
                              </span>
                              <Show when={item.hit.snippet}>
                                <span class="ss-snippet">
                                  <Marked text={item.hit.snippet} query={query()} />
                                </span>
                              </Show>
                            </span>
                            <Show
                              when={hitMeta(item.hit)}
                              fallback={
                                <Show when={selected() === item.index}>
                                  <span class="ss-meta">
                                    <KeyGlyph glyph="↵" />
                                  </span>
                                </Show>
                              }
                            >
                              <span class="ss-meta">{hitMeta(item.hit)}</span>
                            </Show>
                          </a>
                        ) : (
                          <button
                            type="button"
                            id={optionID(item.index)}
                            class="ss-row ss-more"
                            role="option"
                            aria-selected={selected() === item.index ? "true" : "false"}
                            tabindex="-1"
                            data-search-item="more"
                            data-search-more={item.more}
                            onMouseMove={() =>
                              selected() !== item.index && select(item.index, false)
                            }
                            onClick={(e) => onRowClick(e, item)}
                          >
                            {item.count} more in {GROUP_LABEL[item.more].toLowerCase()}
                          </button>
                        )
                      }
                    </For>
                  </div>
                )}
              </For>
            </div>
            <div class="ss-pad" aria-hidden="true" />
          </div>
          <div class="ss-keys" aria-hidden="true" data-search-keyhints>
            <KeyHint keys="↑↓" label="move" />
            <KeyHint keys="↵" label="open" />
            <KeyHint keys={isMac ? "⌘↵" : "Ctrl↵"} label="new tab" />
            <KeyHint keys="tab" label="next" />
            <KeyHint keys="⇧tab" label="type" />
          </div>
        </div>
      </div>
    </Show>
  );
}

function KeyHint(props: { keys: string; label: string }) {
  return (
    <span class="ss-key">
      <span class="ss-key-cap">
        <For each={keySegs(props.keys)}>
          {(seg) => (seg in KEY_GLYPHS ? <KeyGlyph glyph={seg} /> : seg)}
        </For>
      </span>
      {props.label}
    </span>
  );
}

// The key glyphs neither IBM Plex face carries (⌘ ↵ ⇧), drawn as icons:
// as text they fall back to a platform font that sits lower and smaller
// than the mono text beside them, and differently on every OS. The same
// shapes as the console's key hints (navbar_search.templ navKeyGlyph).
const KEY_GLYPHS: Record<string, () => JSX.Element> = {
  "⌘": () => <path d="M15 6v12a3 3 0 1 0 3-3H6a3 3 0 1 0 3 3V6a3 3 0 1 0-3 3h12a3 3 0 1 0-3-3" />,
  "↵": () => <path d="M9 10l-5 5 5 5M20 4v7a4 4 0 0 1-4 4H4" />,
  "⇧": () => <path d="M9 18v-6H5l7-7 7 7h-4v6H9z" />,
};

/** Split a key label into its icon glyphs and the text runs between them. */
export function keySegs(keys: string): string[] {
  return keys.split(/([⌘↵⇧])/).filter((seg) => seg !== "");
}

function KeyGlyph(props: { glyph: string }) {
  return (
    <svg
      class="ss-key-glyph"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2.25"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      {KEY_GLYPHS[props.glyph]()}
    </svg>
  );
}

function Marked(props: { text: string; query: string }) {
  return (
    <For each={markTerms(props.text, props.query)}>
      {(run) => (run.match ? <mark class="ss-mark">{run.text}</mark> : run.text)}
    </For>
  );
}

function Icon(props: { children: JSX.Element }) {
  return (
    <svg
      class="ss-icon"
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      {props.children}
    </svg>
  );
}

// HitIcon marks a row's kind: a section (#), a whole page, a blog post, a
// changelog entry.
function HitIcon(props: { hit: SearchHit }) {
  const kind = () =>
    props.hit.source === "docs" ? (props.hit.hash ? "section" : "page") : props.hit.source;
  return (
    <Icon>
      <Show when={kind() === "section"}>
        <path d="M4 9h16M4 15h16M10 3 8 21M16 3l-2 18" />
      </Show>
      <Show when={kind() === "page"}>
        <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
        <polyline points="14 2 14 8 20 8" />
      </Show>
      <Show when={kind() === "blog"}>
        <path d="M12 20h9" />
        <path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z" />
      </Show>
      <Show when={kind() === "changelog"}>
        <circle cx="12" cy="12" r="9" />
        <path d="M12 7v5l3 2" />
      </Show>
    </Icon>
  );
}

function SearchIcon() {
  return (
    <svg
      class="ss-q-icon"
      width="16"
      height="16"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <circle cx="11" cy="11" r="8" />
      <path d="M21 21l-4.35-4.35" />
    </svg>
  );
}

// visibleTrigger is the search button on screen (the bar may carry one for
// wide screens and one for phones), which gets focus back on close.
function visibleTrigger(): HTMLElement | null {
  for (const el of document.querySelectorAll<HTMLElement>("[data-site-search-open]")) {
    if (el.getClientRects().length > 0) return el;
  }
  const active = document.activeElement;
  return active instanceof HTMLElement && active !== document.body ? active : null;
}

// composing reports a key that belongs to an IME composition in progress
// (229 is the keyCode browsers report for those).
function composing(e: KeyboardEvent): boolean {
  return e.isComposing || e.keyCode === 229;
}

// navigate opens a hit. A heading on this page just scrolls there; another
// page goes through hx-boost like a link click (a body swap between site
// pages), or loads in full where htmx is missing.
export function navigate(url: string) {
  const target = new URL(url, window.location.href);
  if (target.pathname === window.location.pathname) {
    history.replaceState(history.state, "", target.hash || target.pathname);
    if (!target.hash) {
      window.scrollTo({ top: 0, behavior: "smooth" });
      return;
    }
    const id = decodeURIComponent(target.hash.slice(1));
    const scroll = () => {
      const el = document.getElementById(id);
      if (!el || el.getClientRects().length === 0) return false;
      el.scrollIntoView({ behavior: "smooth", block: "start" });
      // site-docs.js flashes the heading once the scroll settles.
      document.dispatchEvent(new CustomEvent("site:arrive", { detail: id }));
      return true;
    };
    if (scroll()) return;
    // The changelog's Web app / gs CLI filter can hide the entry, or drop
    // its anchor: show every entry again, then look once more. Failing
    // that, load the page fresh at the hash.
    const all = document.querySelector<HTMLElement>('[data-changelog-filter="all"]');
    all?.click();
    if (all && scroll()) return;
    requestAnimationFrame(() => {
      if (!scroll()) window.location.reload();
    });
    return;
  }
  const htmx = (window as unknown as { htmx?: { process(el: Element): void } }).htmx;
  if (!htmx) {
    window.location.href = url;
    return;
  }
  // A link inside the boosted body, processed so htmx owns its click.
  const a = document.createElement("a");
  a.href = url;
  a.hidden = true;
  document.body.appendChild(a);
  htmx.process(a);
  a.click();
  a.remove();
}
