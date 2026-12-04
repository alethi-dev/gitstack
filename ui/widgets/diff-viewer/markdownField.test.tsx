import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";
import { createSignal } from "solid-js";

import { MarkdownField, forgetMarkdownField, type PreviewFetcher } from "./markdownField";

afterEach(() => cleanup());

function Field(props: { initial?: string; preview: PreviewFetcher }) {
  const [body, setBody] = createSignal(props.initial ?? "");
  return (
    <MarkdownField
      testid="body"
      value={body()}
      onInput={(e) => setBody(e.currentTarget.value)}
      preview={props.preview}
    />
  );
}

const writeTab = () => screen.getByTestId("md-tab-write");
const previewTab = () => screen.getByTestId("md-tab-preview");
const textarea = () => screen.getByTestId("body") as HTMLTextAreaElement;

describe("MarkdownField", () => {
  it("renders real tabs with Write selected", () => {
    render(() => <Field preview={vi.fn()} />);
    expect(screen.getByRole("tablist")).toBeInTheDocument();
    expect(writeTab()).toHaveAttribute("role", "tab");
    expect(writeTab()).toHaveAttribute("aria-selected", "true");
    expect(previewTab()).toHaveAttribute("aria-selected", "false");
    expect(screen.getByRole("tabpanel")).toContainElement(textarea());
    expect(textarea()).toBeVisible();
  });

  it("previews the draft as rendered HTML and keeps the draft and its textarea on the way back", async () => {
    const preview = vi.fn(async (b: string) => `<ul><li>${b.slice(2)}</li></ul>`);
    render(() => <Field preview={preview} />);
    const ta = textarea();
    fireEvent.input(ta, { target: { value: "- item" } });
    ta.setSelectionRange(3, 3);

    fireEvent.click(previewTab());
    expect(previewTab()).toHaveAttribute("aria-selected", "true");
    expect(preview).toHaveBeenCalledWith("- item");
    await waitFor(() =>
      expect(screen.getByTestId("md-preview").querySelector(".comment-body li")).toHaveTextContent(
        "item",
      ),
    );
    expect(ta.hidden).toBe(true);
    const shown = screen.getByTestId("md-preview").querySelector(".comment-body")!;
    expect(shown.getAttribute("hx-boost")).toBe("false");
    expect(shown.hasAttribute("hx-disable")).toBe(true);

    fireEvent.click(writeTab());
    expect(textarea()).toBe(ta); // the same element: text and caret survive
    expect(ta.hidden).toBe(false);
    expect(ta.value).toBe("- item");
    expect(ta.selectionStart).toBe(3);
    expect(screen.queryByTestId("md-preview")).toBeNull();

    // Previewing unchanged text again reuses the render.
    fireEvent.click(previewTab());
    expect(preview).toHaveBeenCalledTimes(1);
  });

  it("shows Nothing to preview for an empty draft, without a request", () => {
    const preview = vi.fn();
    render(() => <Field initial="   " preview={preview} />);
    fireEvent.click(previewTab());
    expect(screen.getByTestId("md-preview")).toHaveTextContent("Nothing to preview");
    expect(preview).not.toHaveBeenCalled();
  });

  it("shows Rendering... while the first render loads", async () => {
    let finish: (html: string) => void = () => {};
    const preview = vi.fn(() => new Promise<string>((r) => (finish = r)));
    render(() => <Field initial="hi" preview={preview} />);
    fireEvent.click(previewTab());
    expect(screen.getByTestId("md-preview")).toHaveTextContent("Rendering...");
    finish("<p>hi</p>");
    await waitFor(() => expect(screen.getByTestId("md-preview")).toHaveTextContent("hi"));
  });

  it("shows a short error inline and lets the user go back to the untouched draft", async () => {
    const preview = vi.fn(async () => {
      throw new Error("Preview failed. Switch back to Write to keep editing.");
    });
    render(() => <Field initial="**draft**" preview={preview} />);
    fireEvent.click(previewTab());
    await waitFor(() =>
      expect(screen.getByTestId("md-preview-error")).toHaveTextContent("Preview failed."),
    );
    fireEvent.click(writeTab());
    expect(textarea().value).toBe("**draft**");
  });

  it("moves between the tabs with the arrow keys", () => {
    render(() => <Field initial="x" preview={vi.fn(async () => "<p>x</p>")} />);
    writeTab().focus();
    fireEvent.keyDown(writeTab(), { key: "ArrowRight" });
    expect(previewTab()).toHaveAttribute("aria-selected", "true");
    expect(document.activeElement).toBe(previewTab());
    expect(previewTab()).toHaveAttribute("tabindex", "0");
    expect(writeTab()).toHaveAttribute("tabindex", "-1");
    fireEvent.keyDown(previewTab(), { key: "ArrowLeft" });
    expect(writeTab()).toHaveAttribute("aria-selected", "true");
    expect(document.activeElement).toBe(writeTab());
  });

  it("keeps Preview across a remount of the same editor, until it is forgotten", async () => {
    const preview = vi.fn(async () => "<p>kept</p>");
    const mount = () =>
      render(() => (
        <MarkdownField
          testid="body"
          stateKey="reply:R1:root"
          value="kept"
          onInput={() => {}}
          preview={preview}
        />
      ));
    const first = mount();
    fireEvent.click(previewTab());
    await waitFor(() => expect(screen.getByTestId("md-preview")).toHaveTextContent("kept"));
    first.unmount();

    const second = mount(); // what an aggregate notification does to the thread
    expect(previewTab()).toHaveAttribute("aria-selected", "true");
    expect(screen.getByTestId("md-preview")).toHaveTextContent("kept");
    expect(preview).toHaveBeenCalledTimes(1);
    second.unmount();

    forgetMarkdownField("reply:R1:root");
    mount();
    expect(writeTab()).toHaveAttribute("aria-selected", "true");
  });
});
