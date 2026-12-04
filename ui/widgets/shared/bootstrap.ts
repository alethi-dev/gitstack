// Widget runtime entry. Loaded once per page; scans the DOM for
//
//	<div data-widget="<name>" data-widget-id="<id>" data-widget-src="<url>"></div>
//	<script type="application/json" id="props-<id>">…</script>
//
// dynamic-imports the chunk at data-widget-src (resolved server-side via
// Server.widgetSrc → vite manifest), reads the sibling props script, and
// calls the chunk's exported mount(rootEl, props). mount returns a dispose
// function (Solid's render() return), collected in `mounted`.

import { sse } from "./runtime";

export type WidgetDispose = () => void;

// Hydration markers. Islands mount asynchronously (each chunk is a dynamic
// import), so "the document loaded" says nothing about whether a widget is
// live yet — and until it is, the server-rendered fallback markup is inert:
// its buttons carry the pre-hydration attribute values and swallow clicks.
// The driver stamps each mount element as its widget goes live, so anything
// that needs to wait for a real island (browser tests, page scripts) has
// something to observe instead of a timeout.
export const MOUNTED_ATTR = "data-widget-mounted";

export interface WidgetModule<Props = unknown> {
  mount(rootEl: HTMLElement, props: Props): WidgetDispose;
}

export interface BootstrapOptions {
  /** Hook for tests: replace the dynamic import. */
  importChunk?(url: string): Promise<WidgetModule>;
  /** Skip an element (e.g. one already mounted on a prior pass). */
  skip?(el: HTMLElement): boolean;
  /** Called after a widget mounts, with its element and disposer. */
  onMounted?(el: HTMLElement, dispose: WidgetDispose): void;
}

export interface BootstrapResult {
  mounted: WidgetDispose[];
  failed: Array<{ id: string; reason: string }>;
}

const defaultImport = (url: string) => import(/* @vite-ignore */ url) as Promise<WidgetModule>;

/** Scan the document, mount every widget found, return disposers + failures. */
export async function bootstrap(
  root: ParentNode = document,
  opts: BootstrapOptions = {},
): Promise<BootstrapResult> {
  const importChunk = opts.importChunk ?? defaultImport;
  const mounts = Array.from(root.querySelectorAll<HTMLElement>("[data-widget]"));
  const mounted: WidgetDispose[] = [];
  const failed: BootstrapResult["failed"] = [];

  await Promise.all(
    mounts.map(async (el) => {
      if (opts.skip?.(el)) return;
      const name = el.getAttribute("data-widget") ?? "";
      const id = el.getAttribute("data-widget-id") ?? "";
      if (!name || !id) {
        failed.push({ id, reason: "missing data-widget or data-widget-id" });
        return;
      }
      const src = el.dataset.widgetSrc;
      if (!src) {
        failed.push({ id, reason: "missing data-widget-src" });
        return;
      }
      const propsEl = root.querySelector(`script[id="props-${id}"]`);
      if (!propsEl) {
        failed.push({ id, reason: `props script #props-${id} not found` });
        return;
      }
      let props: unknown;
      try {
        props = JSON.parse(propsEl.textContent ?? "null");
      } catch (e) {
        failed.push({ id, reason: `props parse: ${String(e)}` });
        return;
      }
      try {
        const mod = await importChunk(src);
        const dispose = mod.mount(el, props);
        mounted.push(dispose);
        opts.onMounted?.(el, dispose);
      } catch (e) {
        failed.push({ id, reason: `mount: ${String(e)}` });
      }
    }),
  );

  return { mounted, failed };
}

// A driver tracks live mounts across re-scans. htmx navigations swap content
// without re-evaluating this already-loaded module, so the one-shot auto-run
// below never fires again — leaving the incoming page's widgets unmounted
// until a hard reload. The driver re-scans on each swap: it disposes widgets
// whose mount element left the DOM (the outgoing page) and mounts any new
// [data-widget] not already live. Runs are serialized so concurrent
// swap/settle events can't double-mount the same element.
//
// This is the widget mount contract under ANY swap regime, not a
// compensation for full-body swaps specifically (#156): widgets are page
// content, so a scoped swap (e.g. the code browser's #cb-pane) orphans and
// introduces mounts exactly like a body swap does, and hx-preserve is no
// substitute — it would keep an old island alive with stale props. Scoping
// the re-scan to the swapped subtree was considered and rejected: OOB swaps
// settle outside the target, and a whole-document querySelectorAll on
// [data-widget] is cheap.
export interface DriverOptions extends BootstrapOptions {
  /** Held from the moment a run is requested until it settles; returns the
   *  release. The page wires the SSE bus here so the islands a run mounts
   *  share one stream opened after they all subscribe (#273). */
  hold?(): () => void;
}

export function createBootstrapDriver(opts: DriverOptions = {}) {
  const live = new Map<HTMLElement, WidgetDispose>();
  let chain: Promise<unknown> = Promise.resolve();

  const sync = async () => {
    for (const [el, dispose] of live) {
      if (!el.isConnected) {
        try {
          dispose();
        } catch {
          /* a widget's teardown threw; drop it anyway */
        }
        live.delete(el);
      }
    }
    await bootstrap(document, {
      ...opts,
      skip: (el) => live.has(el),
      onMounted: (el, dispose) => {
        live.set(el, dispose);
        el.setAttribute(MOUNTED_ATTR, "");
      },
    });
  };

  return {
    /** Re-scan the document; serialized against in-flight runs. */
    run() {
      const release = opts.hold?.();
      chain = chain.then(sync, sync);
      if (release) void chain.finally(release);
      return chain;
    },
    live,
  };
}

// Auto-run as the page entry chunk (skipped under vitest, where tests
// invoke bootstrap()/createBootstrapDriver() explicitly with an injected
// importer).
if (typeof document !== "undefined" && import.meta.env?.MODE !== "test") {
  const driver = createBootstrapDriver({ hold: () => sse.hold() });
  const run = () => {
    void driver.run();
  };
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", run, { once: true });
  } else {
    run();
  }
  // hx-boost replaces <body> on client-side navigation without re-running this
  // module; re-sync widgets against the swapped-in content.
  document.addEventListener("htmx:afterSwap", run);
}
