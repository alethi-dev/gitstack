import { afterEach, describe, expect, it, vi } from "vitest";
import { createRoot } from "solid-js";
import { fireEvent, render, waitFor } from "@solidjs/testing-library";
import type { ReviewFinding } from "../shared/api-types";
import { createFindings, type Findings } from "./findings";
import type { FileDiff } from "./types";

const sqli: ReviewFinding = {
  check: "triage",
  builder: "triage-bot",
  key: "sqli:db/query.go:9f2c",
  severity: "high",
  path: "db/query.go",
  line: 41,
  message: "Query built from user input",
  detail: "q is joined into the WHERE clause.",
};
const cols: ReviewFinding = {
  check: "triage",
  builder: "triage-bot",
  key: "cols",
  severity: "low",
  path: "db/query.go",
  line: 9,
  message: "Selects a column the caller drops",
};
const docs: ReviewFinding = {
  check: "triage",
  builder: "triage-bot",
  key: "docs",
  severity: "medium",
  path: "docs/api.md",
  line: 3,
  message: "Docs name the old flag",
  dismissed: true,
  dismissed_by: "dana",
  dismissed_as: "accepted_risk",
  dismissed_reason: "the old flag still works",
};

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

function setup(opts: { canWrite?: boolean } = {}) {
  const changed = vi.fn();
  let fx!: Findings;
  createRoot(() => {
    fx = createFindings({
      repo: "acme/api",
      reviewId: "R14",
      canWrite: () => opts.canWrite ?? true,
      changed,
    });
  });
  return { fx, changed };
}

const diff = (lines: number[]): FileDiff =>
  ({
    path: "db/query.go",
    hunks: [
      {
        lines: lines.map((n) => ({ kind: "context", content: "", old_num: n, new_num: n })),
      },
    ],
  }) as unknown as FileDiff;

afterEach(() => vi.unstubAllGlobals());

describe("findings on the diff", () => {
  it("puts each finding under its line, the blocking one open", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(json({ findings: [{ ...sqli, blocking: true }, cols, docs] })),
    );
    const { fx } = setup();
    await fx.load();
    expect(fx.has("db/query.go", 41)).toBe(true);
    expect(fx.has("db/query.go", 42)).toBe(false);
    const { container } = render(() => fx.at("db/query.go", 41));
    const row = container.querySelector('[data-testid="finding"]')!;
    expect(row.classList.contains("is-high")).toBe(true);
    expect(row.querySelector(".df-sev")?.textContent).toBe("high");
    expect(row.querySelector(".df-check")?.textContent).toBe("triage");
    // Blocking: open, with its detail and builder; Dismiss on the row.
    expect(row.querySelector(".df-detail")?.textContent).toBe("q is joined into the WHERE clause.");
    expect(row.querySelector(".df-meta")?.textContent).toBe("triage-bot · triage · db/query.go:41");
    expect(row.querySelector('[data-testid="finding-dismiss"]')).not.toBeNull();
  });

  it("renders a multi-line detail as text, markup and all", async () => {
    const detail = "line one\n\t<b>bold?</b>\nline three";
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(json({ findings: [{ ...sqli, detail, blocking: true }] })),
    );
    const { fx } = setup();
    await fx.load();
    const { container } = render(() => fx.at("db/query.go", 41));
    const p = container.querySelector(".df-detail")!;
    expect(p.textContent).toBe(detail);
    expect(p.querySelector("b")).toBeNull();
  });

  it("keeps a finding that does not block to one line, Dismiss still on it", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ findings: [sqli] })));
    const { fx } = setup();
    await fx.load();
    const { container } = render(() => fx.at("db/query.go", 41));
    expect(container.querySelector(".df-detail")).toBeNull();
    expect(container.querySelector('[data-testid="finding-dismiss"]')).not.toBeNull();
    fireEvent.click(container.querySelector(".df-toggle")!);
    expect(container.querySelector(".df-detail")).not.toBeNull();
  });

  it("dismisses in place with a required preset and optional text", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(json({ findings: [sqli] }))
      .mockResolvedValueOnce(json({ dismissal: {} }))
      .mockResolvedValueOnce(
        json({
          findings: [
            { ...sqli, dismissed: true, dismissed_by: "joel", dismissed_as: "false_positive" },
          ],
        }),
      );
    vi.stubGlobal("fetch", fetchMock);
    const { fx, changed } = setup();
    await fx.load();
    const { container } = render(() => fx.at("db/query.go", 41));
    fireEvent.click(container.querySelector('[data-testid="finding-dismiss"]')!);
    const submit = container.querySelector<HTMLButtonElement>(
      '[data-testid="finding-dismiss-submit"]',
    )!;
    expect(submit.disabled).toBe(true);
    fireEvent.click(container.querySelector('[data-preset="false_positive"]')!);
    const reason = container.querySelector<HTMLInputElement>(".df-reason")!;
    reason.value = "q is validated";
    fireEvent.submit(container.querySelector("form")!);
    await waitFor(() => expect(changed).toHaveBeenCalled());
    const [url, init] = fetchMock.mock.calls[1];
    expect(url).toBe("/api/v1/repos/acme/api/reviews/R14/findings/dismiss");
    expect(JSON.parse(init.body)).toEqual({
      builder: "triage-bot",
      check: "triage",
      key: sqli.key,
      as: "false_positive",
      reason: "q is validated",
    });
    await waitFor(() =>
      expect(container.querySelector('[data-testid="finding-dismissed"]')?.textContent).toBe(
        "joel: False positive",
      ),
    );
    expect(container.querySelector('[data-testid="finding-dismiss-form"]')).toBeNull();
  });

  it("keeps a Dismiss being filled in across a reload of the same list", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(() => Promise.resolve(json({ findings: [sqli] }))),
    );
    const { fx } = setup();
    await fx.load();
    const { container } = render(() => fx.at("db/query.go", 41));
    fireEvent.click(container.querySelector('[data-testid="finding-dismiss"]')!);
    fireEvent.click(container.querySelector('[data-preset="false_positive"]')!);
    await fx.load();
    const submit = container.querySelector<HTMLButtonElement>(
      '[data-testid="finding-dismiss-submit"]',
    );
    expect(submit?.disabled).toBe(false);
  });

  it("shows the server's refusal in place", async () => {
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockResolvedValueOnce(json({ findings: [sqli] }))
        .mockResolvedValueOnce(
          json(
            {
              error: {
                code: "finding_gone",
                message: "the latest report of triage no longer has this finding",
              },
            },
            409,
          ),
        ),
    );
    const { fx, changed } = setup();
    await fx.load();
    const { container } = render(() => fx.at("db/query.go", 41));
    fireEvent.click(container.querySelector('[data-testid="finding-dismiss"]')!);
    fireEvent.click(container.querySelector('[data-preset="accepted_risk"]')!);
    fireEvent.submit(container.querySelector("form")!);
    await waitFor(() =>
      expect(container.querySelector('[data-testid="finding-error"]')?.textContent).toBe(
        "the latest report of triage no longer has this finding",
      ),
    );
    expect(changed).not.toHaveBeenCalled();
    expect(container.querySelector('[data-testid="finding-dismiss-form"]')).not.toBeNull();
  });

  it("dims a dismissed finding with who and why, and restores it", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(json({ findings: [docs] }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
      .mockResolvedValueOnce(json({ findings: [] }));
    vi.stubGlobal("fetch", fetchMock);
    const { fx } = setup();
    await fx.load();
    const { container } = render(() => fx.notInDiff(["db/query.go"]));
    const row = container.querySelector('[data-testid="finding"]')!;
    expect(row.classList.contains("is-dismissed")).toBe(true);
    expect(row.querySelector('[data-testid="finding-dismiss"]')).toBeNull();
    expect(row.querySelector('[data-testid="finding-dismissed"]')?.textContent).toBe(
      "dana: Accepted risk",
    );
    fireEvent.click(row.querySelector(".df-toggle")!);
    expect(row.querySelector(".df-dismissed span")?.textContent).toBe(
      "Dismissed by dana as accepted risk: the old flag still works",
    );
    fireEvent.click(row.querySelector('[data-testid="finding-restore"]')!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    expect(fetchMock.mock.calls[1][0]).toBe(
      "/api/v1/repos/acme/api/reviews/R14/findings/undismiss",
    );
  });

  it("lists a file's findings outside the diff at its head, and other files under Not in diff", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ findings: [sqli, cols, docs] })));
    const { fx } = setup({ canWrite: false });
    await fx.load();
    const head = render(() => fx.head("db/query.go", diff([40, 41, 42]))).container;
    const rows = head.querySelectorAll('[data-testid="findings-head"] [data-testid="finding"]');
    expect([...rows].map((r) => r.getAttribute("data-finding"))).toEqual(["cols"]);
    expect(head.querySelector(".df-at")?.textContent).toBe("9");
    expect(head.querySelector('[data-testid="finding-dismiss"]')).toBeNull();
    expect(fx.head("db/query.go", diff([9, 41]))).toBeNull();
    const out = render(() => fx.notInDiff(["db/query.go"])).container;
    expect(out.querySelector(".df-outside-head")?.textContent).toBe("Not in diff");
    expect(out.querySelector(".df-file")?.id).toBe("file-docs/api.md");
  });
});
