import { describe, it, expect } from "vitest";
import { render } from "@solidjs/testing-library";
import type { AggregateReview, Capabilities } from "../shared/api-types";
import { reviewStatus } from "./status";
import { StatusButton } from "./StatusButton";

describe("StatusButton, a lane's CLA check", () => {
  const status = (cla: Record<string, unknown>) =>
    reviewStatus(
      {
        review_id: "R5",
        status: "open",
        checks: { state: "disabled", required: [], optional: [] },
        cla: { path: "CLA.md", url: "/x", owner: "eve", agreed: false, ...cla },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R5",
    );
  const show = (cla: Record<string, unknown>) =>
    render(() => (
      <StatusButton status={status(cla)} people={[]} personAction={() => null} busy={false} />
    )).container;

  it("lists the CLA under the required checks with the gate's reason", () => {
    const pop = show({ waiting: true, state: "failing", detail: "@eve hasn't agreed to CLA.md" });
    const row = pop.querySelector('[data-testid="status-popover"] [data-check="CLA"]');
    expect(row?.classList.contains("is-bad")).toBe(true);
    expect(row?.querySelector(".state")?.textContent).toBe("failing");
    expect(row?.querySelector(".detail")?.textContent).toBe("@eve hasn't agreed to CLA.md");
    expect(pop.querySelector('[data-testid="status-headline"]')?.textContent).toBe(
      "Waiting on CLA",
    );
  });

  it("reads passing, with no reason, once the gate would let the land go", () => {
    const row = show({ agreed: true, state: "passing" }).querySelector('[data-check="CLA"]');
    expect(row?.querySelector(".state")?.textContent).toBe("passing");
    expect(row?.querySelector(".detail")).toBeNull();
  });
});

describe("StatusButton, the required checks line with a CLA", () => {
  const show = (checks: Record<string, unknown>, cla: Record<string, unknown>) =>
    render(() => (
      <StatusButton
        status={reviewStatus(
          {
            review_id: "R5",
            status: "open",
            checks,
            cla: { path: "CLA.md", url: "/x", owner: "eve", ...cla },
          } as unknown as AggregateReview,
          {} as Capabilities,
          "R5",
        )}
        people={[]}
        personAction={() => null}
        busy={false}
      />
    )).container;
  const gateCount = (pop: Element) =>
    pop.querySelector('[data-testid="gate-checks"] .n')?.textContent;

  it("counts an agreed CLA, and keeps its row when every check passed", () => {
    const pop = show(
      { state: "success", required: [{ name: "build", state: "passing" }], optional: [] },
      { agreed: true, state: "passing" },
    );
    expect(gateCount(pop)).toBe("2 of 2 passing");
    // The passing CI row folds away; the CLA row stays.
    expect(pop.querySelector('[data-check="build"]')).toBeNull();
    expect(pop.querySelector('[data-check="CLA"]')).not.toBeNull();
  });

  it("with no CI, never reads None beside a CLA row", () => {
    const pop = show(
      { state: "disabled", required: [], optional: [] },
      { agreed: false, waiting: true, state: "failing", detail: "d" },
    );
    expect(gateCount(pop)).toBe("1 failing");
    expect(pop.querySelector('[data-check="CLA"]')).not.toBeNull();
  });
});

describe("StatusButton, a check's summary", () => {
  it("shows the builder's summary as one line of text", () => {
    const status = reviewStatus(
      {
        review_id: "R7",
        status: "open",
        checks: {
          state: "failure",
          required: [
            {
              name: "webhook:test",
              state: "failing",
              url: "https://ci.example.test/runs/9",
              summary: "<b>12 failed</b> of 340",
            },
            { name: "webhook:lint", state: "passing" },
          ],
          optional: [],
        },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R7",
    );
    const pop = render(() => (
      <StatusButton status={status} people={[]} personAction={() => null} busy={false} />
    )).container;
    const row = pop.querySelector('[data-check="webhook:test"]');
    const summary = row?.querySelector(".summary");
    expect(summary?.textContent).toBe("<b>12 failed</b> of 340");
    expect(summary?.querySelector("b")).toBeNull();
    expect(summary?.getAttribute("title")).toBe("<b>12 failed</b> of 340");
    expect(pop.querySelector('[data-check="webhook:lint"] .summary')).toBeNull();
  });
});

describe("StatusButton, the landing policy's block and warnings", () => {
  const show = (over: Record<string, unknown>, caps: Record<string, unknown> = {}) =>
    render(() => (
      <StatusButton
        status={reviewStatus(
          {
            review_id: "R5",
            status: "open",
            checks: { state: "disabled", required: [], optional: [] },
            ...over,
          } as unknown as AggregateReview,
          caps as unknown as Capabilities,
          "R5",
        )}
        people={[]}
        personAction={() => null}
        busy={false}
      />
    )).container;

  it("lists each warning with a warning icon under the approvals", () => {
    const pop = show({ policy_warnings: ["touches the auth code", "big diff"] });
    const list = pop.querySelector(
      '[data-testid="status-popover"] [data-testid="policy-warnings"]',
    );
    const rows = [...(list?.querySelectorAll("li") ?? [])];
    expect(rows.map((r) => r.textContent)).toEqual(["touches the auth code", "big diff"]);
    expect(rows.every((r) => r.querySelector("svg.rv-warn-ico") !== null)).toBe(true);
    expect(pop.querySelector('[data-testid="policy-blocked"]')).toBeNull();
  });

  it("shows no warnings list without warnings", () => {
    const pop = show({});
    expect(pop.querySelector('[data-testid="policy-warnings"]')).toBeNull();
    expect(pop.querySelector('[data-testid="status-warn-count"]')).toBeNull();
  });

  it("counts the warnings on the bar, beside the headline", () => {
    const pop = show({ policy_warnings: ["touches the auth code", "big diff"] });
    const count = pop.querySelector(
      '[data-testid="status-trigger"] [data-testid="status-warn-count"]',
    );
    expect(count?.textContent).toBe("2");
    expect(pop.querySelector('[data-testid="status-trigger"]')?.getAttribute("aria-label")).toMatch(
      /2 policy warnings$/,
    );
  });

  it("lists every need of a blocked review on its own line, blocks first", () => {
    const pop = show(
      {
        approval: {
          approved: false,
          lgtms: 0,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "Key material committed: deploy.pem; needs an LGTM (agent change)",
          policy_blocked: true,
          needs: [
            { text: "Key material committed: deploy.pem", block: true },
            { text: "needs an LGTM (agent change)" },
          ],
        },
      },
      { can_land: false, land_blocked_by: "policy_blocked" },
    );
    const rows = [...pop.querySelectorAll('[data-testid="policy-needs"] li')];
    expect(rows.map((r) => [r.textContent, r.classList.contains("is-block")])).toEqual([
      ["Key material committed: deploy.pem", true],
      ["needs an LGTM (agent change)", false],
    ]);
  });

  it("says what blocks the land", () => {
    const pop = show(
      {
        approval: {
          approved: false,
          lgtms: 0,
          lgtms_needed: 0,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "Schema queries changed without a migration",
          policy_blocked: true,
        },
      },
      { can_land: false, land_blocked_by: "policy_blocked" },
    );
    expect(pop.querySelector('[data-testid="policy-blocked"]')?.textContent).toBe(
      "Schema queries changed without a migration",
    );
    expect(pop.querySelector('[data-testid="status-headline"]')?.textContent).toBe(
      "Blocked by policy",
    );
    expect(
      pop.querySelector('[data-testid="gate-approvals"] .n')?.classList.contains("is-bad"),
    ).toBe(true);
  });
});
