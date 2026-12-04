import { onCleanup, onMount } from "solid-js";

// Text editors in the diff viewer (reply, comment edit, composer) are rebuilt
// from scratch whenever the review aggregate notifies, because the whole
// per-line overlay is a reactive insert (see overlayFor in view.tsx: it returns
// a fresh JSX fragment on every read). Their text is preserved by the state
// hoisted in threadState.ts and by the draft store, but the <textarea> is still
// a new DOM node, so the browser drops focus and the caret. Mid-sentence, that
// is the same interruption as losing the text: you look down and your cursor is
// gone.
//
// CaretMemory carries focus across that teardown. The rule is deliberately
// narrow: a caret is remembered only if the node being destroyed actually held
// focus, and it is consumed by the first editor that comes back under the same
// id. Anything else (the user clicked elsewhere, a different editor mounted,
// the editor closed for good) leaves focus exactly where the browser put it.
export interface CaretMemory {
  // Call on teardown. No-op unless this node owns focus right now.
  remember(id: string, el: HTMLTextAreaElement): void;
  // Call once the replacement node is in the document. Restores focus and the
  // selection range if this id is the one that was torn down mid-focus.
  restore(id: string, el: HTMLTextAreaElement): void;
}

export function createCaretMemory(): CaretMemory {
  let saved: { id: string; start: number; end: number } | null = null;
  return {
    remember(id, el) {
      // The teardown of an editor the user had already left must not resurrect
      // focus later, so ownership is checked at the moment of destruction
      // rather than tracked through focus/blur events. A blur fired by node
      // removal is indistinguishable from a real one at the point it arrives.
      if (document.activeElement !== el) return;
      saved = { id, start: el.selectionStart, end: el.selectionEnd };
    },
    restore(id, el) {
      // renderer.tsx reads the line overlay twice per row (`<Show when={ov()}>`
      // and `{ov()}` are separate reactive reads of a function that builds a
      // fresh tree each call), so every editor is constructed twice and only
      // one of the two is ever inserted. The phantom mounts first. Without this
      // guard it consumes the remembered caret and focuses a detached node,
      // leaving the real editor to restore nothing.
      if (!el.isConnected) return;
      if (saved === null || saved.id !== id) return;
      const { start, end } = saved;
      // Consume it: a remembered caret is good for exactly one remount, so a
      // later unrelated mount of the same editor does not steal focus.
      saved = null;
      // Deferred one microtask because the editor's text arrives after mount:
      // Reply seeds itself from the draft store in its own onMount, and
      // assigning a textarea's value drops the caret at the end of it. Setting
      // the range first just gets overwritten. A microtask still resolves
      // before paint, so nothing flickers.
      queueMicrotask(() => {
        if (!el.isConnected) return;
        el.focus();
        el.setSelectionRange(start, end);
      });
    },
  };
}

// useCaret wires a textarea to the memory. Returns a ref setter; the caller
// only has to spread it onto the element:
//
//   const caretRef = useCaret(() => props.caret, () => `reply:${props.rootCommentId}`);
//   <textarea ref={caretRef} ... />
//
// The id identifies the logical editor (which thread, which comment), never the
// DOM node, which is the whole point: the node is what changes.
export function useCaret(
  memory: () => CaretMemory | undefined,
  id: () => string,
): (el: HTMLTextAreaElement) => void {
  let node: HTMLTextAreaElement | undefined;
  let bound: { memory: CaretMemory; id: string } | undefined;
  onMount(() => {
    // Resolve the reactive inputs once, here, and hold the result. Both are
    // props reads, and reading a prop from onCleanup re-enters a reactive graph
    // that is already being torn down: Solid's disposal walks node.owned and
    // nulls it as it goes, so a memo evaluated from inside that walk crashes it
    // ("Cannot read properties of null"). Safe to freeze because an editor's
    // identity is fixed for the life of its component instance: a Reply is
    // always for one thread root, an edit for one comment, a Composer for one
    // anchor. The DOM node is the only thing that changes underneath.
    const m = memory();
    if (m !== undefined) bound = { memory: m, id: id() };
    if (bound !== undefined && node !== undefined) bound.memory.restore(bound.id, node);
  });
  onCleanup(() => {
    if (bound !== undefined && node !== undefined) bound.memory.remember(bound.id, node);
  });
  return (el) => {
    node = el;
  };
}

// focusEditor puts the caret in an editor the reader just opened, at the end
// of any draft it brought back. A plain focus(): the editor opens right under
// what was clicked, and the browser scrolls only when it is not already in
// view, so the page stays put in the usual case.
export function focusEditor(el: HTMLTextAreaElement | null | undefined) {
  if (!el?.isConnected) return;
  el.focus();
  const end = el.value.length;
  el.setSelectionRange(end, end);
}

// openedNow focuses an editor that the current update is about to render.
// Deferred one microtask so the editor is in the document with its draft
// text (see restore above). Only an open the reader just asked for calls it,
// never the remounts an aggregate notification forces, which CaretMemory
// handles.
export function openedNow(find: () => HTMLTextAreaElement | null | undefined) {
  queueMicrotask(() => focusEditor(find()));
}

// focusSoon is openedNow for an editor that replaces the field that opened
// it, unless focus has already gone somewhere else in the meantime (the
// field is gone, so focus normally falls back to the body).
export function focusSoon(find: () => HTMLTextAreaElement | null | undefined) {
  queueMicrotask(() => {
    const active = document.activeElement;
    if (active && active !== document.body && active.isConnected) return;
    focusEditor(find());
  });
}
