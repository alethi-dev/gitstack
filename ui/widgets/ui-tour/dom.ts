// waitForTarget waits for a CSS selector to appear in root, resolving with
// the element when found or rejecting after timeoutMs if never present.
export function waitForTarget(
  root: ParentNode,
  selector: string,
  timeoutMs: number,
): Promise<Element> {
  const existing = root.querySelector(selector);
  if (existing) return Promise.resolve(existing);
  return new Promise((resolve, reject) => {
    const obs = new MutationObserver(() => {
      const el = root.querySelector(selector);
      if (el) {
        obs.disconnect();
        clearTimeout(t);
        resolve(el);
      }
    });
    obs.observe(root as Node, { childList: true, subtree: true });
    const t = setTimeout(() => {
      obs.disconnect();
      reject(new Error("waitForTarget timeout: " + selector));
    }, timeoutMs);
  });
}

// inFrame reports whether the page runs inside another page's frame (the
// homepage's live demo embeds /demo with its tour).
export function inFrame(win: Window = window): boolean {
  try {
    return win.self !== win.top;
  } catch {
    return true;
  }
}

// centerInScroller scrolls el's nearest scrolling ancestor, or the page,
// so el sits in the middle of it. Unlike el.scrollIntoView, it never moves
// anything outside el's own document: inside a frame, scrollIntoView also
// scrolls the embedding page to bring the frame's target into its view.
export function centerInScroller(el: Element, behavior: ScrollBehavior = "smooth"): void {
  const doc = el.ownerDocument;
  const win = doc.defaultView;
  if (!win) return;
  const r = el.getBoundingClientRect();
  let node = el.parentElement;
  while (node && node !== doc.body && node !== doc.documentElement) {
    const oy = win.getComputedStyle(node).overflowY;
    if ((oy === "auto" || oy === "scroll") && node.scrollHeight > node.clientHeight) {
      const box = node.getBoundingClientRect();
      const delta = r.top + r.height / 2 - (box.top + node.clientHeight / 2);
      node.scrollBy({ top: delta, behavior });
      return;
    }
    node = node.parentElement;
  }
  win.scrollBy({ top: r.top + r.height / 2 - win.innerHeight / 2, behavior });
}
