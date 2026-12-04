import { describe, it, expect, vi } from "vitest";
import { bootstrap, createBootstrapDriver, MOUNTED_ATTR, type WidgetModule } from "./bootstrap";

function makeDom(html: string) {
  document.body.innerHTML = html;
  return document.body;
}

describe("bootstrap", () => {
  it("mounts each [data-widget] element with parsed props via data-widget-src", async () => {
    makeDom(`
      <div data-widget="action-panel" data-widget-id="ap-1" data-widget-src="/static/dist/action-panel-abc.js"></div>
      <script type="application/json" id="props-ap-1">{"hi":"there"}</script>
    `);
    const mount = vi.fn((_el: HTMLElement, _props: unknown) => vi.fn());
    const mod: WidgetModule = { mount };
    const importer = vi.fn(async () => mod);
    const result = await bootstrap(document, { importChunk: importer });
    expect(importer).toHaveBeenCalledWith("/static/dist/action-panel-abc.js");
    expect(mount).toHaveBeenCalledTimes(1);
    const [el, props] = mount.mock.calls[0];
    expect(el.getAttribute("data-widget-id")).toBe("ap-1");
    expect(props).toEqual({ hi: "there" });
    expect(result.mounted.length).toBe(1);
    expect(typeof result.mounted[0]).toBe("function");
    expect(result.failed).toEqual([]);
  });

  it("records failure when the props script is missing", async () => {
    makeDom(`<div data-widget="action-panel" data-widget-id="ap-x" data-widget-src="/s.js"></div>`);
    const mod: WidgetModule = { mount: vi.fn(() => vi.fn()) };
    const result = await bootstrap(document, {
      importChunk: async () => mod,
    });
    expect(result.mounted).toEqual([]);
    expect(result.failed[0]).toMatchObject({ id: "ap-x" });
    expect(result.failed[0].reason).toMatch(/props/);
  });

  it("mounts multiple widgets in parallel", async () => {
    makeDom(`
      <div data-widget="action-panel" data-widget-id="ap-1" data-widget-src="/static/dist/action-panel.js"></div>
      <script type="application/json" id="props-ap-1">{}</script>
      <div data-widget="diff-viewer" data-widget-id="dv-1" data-widget-src="/static/dist/diff-viewer.js"></div>
      <script type="application/json" id="props-dv-1">{}</script>
    `);
    const seen: string[] = [];
    const importer = vi.fn(async (url: string) => {
      seen.push(url);
      return { mount: () => () => {} } as WidgetModule;
    });
    const result = await bootstrap(document, { importChunk: importer });
    expect(result.mounted.length).toBe(2);
    expect(seen.sort()).toEqual(["/static/dist/action-panel.js", "/static/dist/diff-viewer.js"]);
  });

  it("fails an element with no data-widget-src without importing anything", async () => {
    makeDom(`
      <div data-widget="action-panel" data-widget-id="ap-2"></div>
      <script type="application/json" id="props-ap-2">{}</script>
    `);
    const importer = vi.fn(async () => ({ mount: () => () => {} }) as WidgetModule);
    const result = await bootstrap(document, { importChunk: importer });
    expect(importer).not.toHaveBeenCalled();
    expect(result.failed).toEqual([
      { id: "ap-2", reason: expect.stringMatching(/data-widget-src/) },
    ]);
  });

  it("skips elements rejected by the skip predicate", async () => {
    makeDom(`
      <div data-widget="diff-viewer" data-widget-id="dv-skip" data-widget-src="/s.js"></div>
      <script type="application/json" id="props-dv-skip">{}</script>
    `);
    const mount = vi.fn(() => vi.fn());
    const result = await bootstrap(document, {
      importChunk: async () => ({ mount }) as WidgetModule,
      skip: () => true,
    });
    expect(mount).not.toHaveBeenCalled();
    expect(result.mounted).toEqual([]);
  });

  it("reports each mount via onMounted with its element and disposer", async () => {
    makeDom(`
      <div data-widget="diff-viewer" data-widget-id="dv-1" data-widget-src="/s.js"></div>
      <script type="application/json" id="props-dv-1">{}</script>
    `);
    const dispose = vi.fn();
    const seen: Array<[string, unknown]> = [];
    await bootstrap(document, {
      importChunk: async () => ({ mount: () => dispose }) as WidgetModule,
      onMounted: (el, d) => seen.push([el.getAttribute("data-widget-id") ?? "", d]),
    });
    expect(seen).toEqual([["dv-1", dispose]]);
  });
});

describe("createBootstrapDriver", () => {
  // Each widget's mount returns a dispose spy keyed by widget id so we can
  // assert per-element mount/dispose across re-scans.
  function trackingImporter() {
    const disposers = new Map<string, ReturnType<typeof vi.fn>>();
    const mountedIds: string[] = [];
    const importChunk = async (): Promise<WidgetModule> => ({
      mount: (el: HTMLElement) => {
        const id = el.getAttribute("data-widget-id") ?? "";
        mountedIds.push(id);
        const d = vi.fn();
        disposers.set(id, d);
        return d;
      },
    });
    return { importChunk, disposers, mountedIds };
  }

  const widget = (id: string) =>
    `<div data-widget="diff-viewer" data-widget-id="${id}" data-widget-src="/s.js"></div>` +
    `<script type="application/json" id="props-${id}">{}</script>`;

  it("mounts the incoming page and disposes the outgoing one across a boosted swap", async () => {
    const { importChunk, disposers, mountedIds } = trackingImporter();
    const driver = createBootstrapDriver({ importChunk });

    // Review A loads.
    document.body.innerHTML = widget("dv-a");
    await driver.run();
    expect(mountedIds).toEqual(["dv-a"]);

    // hx-boost swaps <body> to review B (detaches dv-a's element), then fires
    // htmx:afterSwap -> driver.run().
    document.body.innerHTML = widget("dv-b");
    await driver.run();

    expect(mountedIds).toEqual(["dv-a", "dv-b"]); // B mounted on the second pass
    expect(disposers.get("dv-a")).toHaveBeenCalledTimes(1); // A torn down
    expect(disposers.get("dv-b")).not.toHaveBeenCalled();
  });

  it("does not re-mount a widget that is still live on a re-scan", async () => {
    const { importChunk, disposers, mountedIds } = trackingImporter();
    const driver = createBootstrapDriver({ importChunk });

    document.body.innerHTML = widget("dv-1");
    await driver.run();
    await driver.run(); // re-scan with the same DOM

    expect(mountedIds).toEqual(["dv-1"]); // mounted exactly once
    expect(disposers.get("dv-1")).not.toHaveBeenCalled();
  });

  it("marks a mount element only once its widget is live", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const driver = createBootstrapDriver({
      importChunk: async () => {
        await gate;
        return { mount: () => vi.fn() } as WidgetModule;
      },
    });

    document.body.innerHTML = widget("dv-1");
    const el = document.querySelector("[data-widget]")!;
    const run = driver.run();
    expect(el.hasAttribute(MOUNTED_ATTR)).toBe(false); // chunk still importing

    release();
    await run;
    expect(el.hasAttribute(MOUNTED_ATTR)).toBe(true);
  });

  it("leaves a failed mount unmarked", async () => {
    const driver = createBootstrapDriver({
      importChunk: async () => {
        throw new Error("chunk 404");
      },
    });

    document.body.innerHTML = widget("dv-1");
    await driver.run();
    expect(document.querySelector("[data-widget]")!.hasAttribute(MOUNTED_ATTR)).toBe(false);
  });

  it("holds across a run until its widgets have mounted", async () => {
    const events: string[] = [];
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const driver = createBootstrapDriver({
      importChunk: async () => {
        await gate;
        return {
          mount: () => {
            events.push("mount");
            return vi.fn();
          },
        } as WidgetModule;
      },
      hold: () => {
        events.push("hold");
        return () => events.push("release");
      },
    });

    document.body.innerHTML = widget("dv-1") + widget("dv-2");
    const run = driver.run();
    expect(events).toEqual(["hold"]);
    release();
    await run;
    await Promise.resolve();
    expect(events).toEqual(["hold", "mount", "mount", "release"]);
  });
});
