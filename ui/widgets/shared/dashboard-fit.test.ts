import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/dashboard-fit.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/dashboard-fit.js?raw";

type Fit = {
  sizeFor: (px: number, rowPx: number) => number;
  fit: (reload: boolean) => void;
};

const fit = (): Fit => (window as unknown as { gitstackDashboardFit: Fit }).gitstackDashboardFit;
const ajax = vi.fn();

// The table region as dashboard.templ renders it, reduced to what the
// script reads, inside a main whose rows start at y=300 of a scroller
// height px tall. At 900px rows get 900 - 300 - 52 (footer) - 1 (border)
// - 36 (padding) = 511px, 9 rows (the minimum, 10); at 1300px, 911px, 17.
function renderTable(pageSize: number, total: number, page = 1, height = 1300) {
  document.body.innerHTML = `
    <main id="main">
      <div id="dashboard-repos" data-dashboard-fit="52" data-page-size="${pageSize}"
           data-total="${total}" data-page="${page}">
        <div id="head" data-dashboard-fit-head></div>
        <div id="foot" data-dashboard-fit-foot></div>
      </div>
    </main>`;
  const main = document.getElementById("main")!;
  Object.defineProperty(main, "clientHeight", { configurable: true, value: height });
  main.getBoundingClientRect = () => ({ top: 0 }) as DOMRect;
  document.getElementById("head")!.getBoundingClientRect = () => ({ bottom: 300 }) as DOMRect;
  Object.defineProperty(document.getElementById("foot")!, "offsetHeight", {
    configurable: true,
    value: 52,
  });
}

describe("dashboard-fit.js", () => {
  beforeAll(() => {
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 1440 });
    (window as unknown as { htmx: unknown }).htmx = { ajax };
    new Function(src)();
  });

  beforeEach(() => {
    ajax.mockReset();
    document.cookie = "gs_dash_fit=; Max-Age=0; Path=/";
    history.replaceState(null, "", "/alice");
  });

  it("counts rows like the server, within the page size bounds", () => {
    expect(fit().sizeFor(523, 52)).toBe(10);
    expect(fit().sizeFor(923, 52)).toBe(17);
    expect(fit().sizeFor(100, 52)).toBe(10);
    expect(fit().sizeFor(99999, 61)).toBe(50);
  });

  it("saves the height the window has for rows", () => {
    renderTable(10, 3, 1, 900);
    fit().fit(false);
    expect(document.cookie).toContain("gs_dash_fit=511");
  });

  it("leaves a short list alone", () => {
    renderTable(10, 3);
    fit().fit(true);
    expect(ajax).not.toHaveBeenCalled();
  });

  it("reloads a long list at the fitted size", () => {
    renderTable(10, 35);
    fit().fit(true);
    expect(ajax).toHaveBeenCalledWith("GET", "/alice", {
      target: "#dashboard-repos",
      swap: "outerHTML",
    });
  });

  it("keeps the first visible row on the reloaded page", () => {
    // Page 3 of 20 per page starts at row 41; at 10 per page that is page 5.
    renderTable(20, 60, 3, 900);
    fit().fit(true);
    expect(ajax).toHaveBeenCalledWith("GET", "/alice?page=5", expect.anything());
    expect(location.search).toBe("?page=5");
  });

  it("does not reload a page already the fitted size", () => {
    renderTable(17, 35);
    fit().fit(true);
    expect(ajax).not.toHaveBeenCalled();
  });

  it("does not reload again when its own reload settles", () => {
    renderTable(10, 35);
    fit().fit(true);
    expect(ajax).toHaveBeenCalledTimes(1);
    // Say the reload came back a size off (a measurement moved): no loop.
    renderTable(16, 35);
    document.dispatchEvent(new Event("htmx:afterSettle"));
    expect(ajax).toHaveBeenCalledTimes(1);
    // The next settle (a view switch) fits again.
    document.dispatchEvent(new Event("htmx:afterSettle"));
    expect(ajax).toHaveBeenCalledTimes(2);
  });
});
