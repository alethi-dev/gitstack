import { describe, it, expect } from "vitest";
import { createSignal } from "solid-js";
import { fireEvent, render } from "@solidjs/testing-library";
import type { AggregateReview, Capabilities, PolicyNeed, PolicySource } from "../shared/api-types";
import type { SignalPerson } from "./people";
import { reviewStatus } from "./status";
import { SourceLine, StatusButton } from "./StatusButton";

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
    render(() => <StatusButton status={status(cla)} people={[]} busy={false} />).container;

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

  it("with no CI, a failing CLA is the checks' row, never None", () => {
    const pop = show(
      { state: "disabled", required: [], optional: [] },
      { agreed: false, waiting: true, state: "failing", detail: "d" },
    );
    const row = pop.querySelector('[data-testid="gate-checks"]');
    expect(row?.querySelector(".rv-sp-name")?.textContent).toBe("Check failed");
    expect(row?.querySelector(".rv-sp-key")?.textContent).toBe("CLA");
    expect(row?.querySelector('[data-check="CLA"]')).not.toBeNull();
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
    const pop = render(() => <StatusButton status={status} people={[]} busy={false} />).container;
    const row = pop.querySelector('[data-check="webhook:test"]');
    const summary = row?.querySelector(".summary");
    expect(summary?.textContent).toBe("<b>12 failed</b> of 340");
    expect(summary?.querySelector("b")).toBeNull();
    expect(summary?.getAttribute("title")).toBe("<b>12 failed</b> of 340");
    expect(pop.querySelector('[data-check="webhook:lint"] .summary')).toBeNull();
  });
});

describe("StatusButton, a landed check carried from the land's top tip", () => {
  it("names the review and tip the result ran on, and nothing on its own result", () => {
    const status = reviewStatus(
      {
        review_id: "R7",
        status: "landed",
        checks: {
          state: "success",
          required: [
            {
              name: "test",
              state: "passing",
              builder: "ci",
              carried_from: "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b",
              carried_review: "R8",
            },
            { name: "lint", state: "passing", builder: "ci" },
          ],
          optional: [],
        },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R7",
    );
    const pop = render(() => <StatusButton status={status} people={[]} busy={false} />).container;
    expect(pop.querySelector('[data-testid="gate-checks"] .n')?.textContent).toBe("2 of 2 passing");
    // Every check passed, yet the rows show, since one ran elsewhere.
    const row = pop.querySelector('[data-check="test"]');
    expect(row?.querySelector(".state")?.textContent).toBe("passing");
    expect(row?.querySelector(".carried")?.textContent).toBe("ran on R8 tip 1a2b3c4");
    expect(pop.querySelector('[data-check="lint"] .carried')).toBeNull();
  });
});

describe("StatusButton, the landing policy's rows", () => {
  const blocked = (needs: PolicyNeed[]) => ({
    approval: {
      approved: false,
      lgtms: 0,
      lgtms_needed: 1,
      waiting_on: [],
      owner_lgtm_needed: false,
      summary: needs.map((n) => n.text).join("; "),
      policy_blocked: true,
      needs,
    },
  });
  const blockedCaps = { can_land: false, land_blocked_by: "policy_blocked" };
  const statusOf = (over: Record<string, unknown>, caps: Record<string, unknown> = {}) =>
    reviewStatus(
      {
        review_id: "R5",
        status: "open",
        checks: { state: "disabled", required: [], optional: [] },
        ...over,
      } as unknown as AggregateReview,
      caps as unknown as Capabilities,
      "R5",
    );
  const show = (
    over: Record<string, unknown>,
    caps: Record<string, unknown> = {},
    people: SignalPerson[] = [],
    editReviewers = false,
    requestOwners = false,
  ) =>
    render(() => (
      <StatusButton
        status={statusOf(over, caps)}
        people={people}
        sourceURL={(src) => `/o/r/blob/main/${src.path}#L${src.line}`}
        busy={false}
        editReviewers={editReviewers}
        requestOwners={requestOwners}
      />
    )).container;
  const rows = (pop: Element) => [...pop.querySelectorAll('[data-testid="policy-needs"] > li')];
  const line = (li: Element) => [
    li.querySelector(".rv-sp-name")?.textContent,
    li.querySelector(".rv-sp-key")?.textContent ?? "",
  ];

  const key: PolicyNeed = {
    text: "Key material committed: deploy.pem",
    name: "Key material committed",
    key: "deploy.pem",
    detail: "A private key block starts on line 1.",
    block: true,
  };
  const lgtm: PolicyNeed = { text: "needs an LGTM", name: "Needs an LGTM", key: "0 of 1" };

  it("leads with the verdict, then one line per need, name and key, blocks first", () => {
    const pop = show(blocked([key, lgtm]), blockedCaps);
    expect(pop.querySelector('[data-testid="status-verdict"]')?.textContent).toBe(
      "Blocked by policy",
    );
    expect(rows(pop).map(line)).toEqual([
      ["Key material committed", "deploy.pem"],
      ["Needs an LGTM", "0 of 1"],
    ]);
    expect(rows(pop)[0].matches('[data-testid="policy-blocked"]')).toBe(true);
    expect(rows(pop)[1].matches('[data-testid="policy-blocked"]')).toBe(false);
  });

  it("keeps a row collapsed until it is opened, then shows its detail", () => {
    const pop = show(blocked([key]), blockedCaps);
    const li = rows(pop)[0];
    const toggle = li.querySelector<HTMLButtonElement>("button.rv-sp-row")!;
    const detail = li.querySelector<HTMLElement>(".rv-sp-detail")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(detail.hidden).toBe(true);
    expect(detail.textContent).toBe("A private key block starts on line 1.");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(detail.hidden).toBe(false);
    fireEvent.click(toggle);
    expect(detail.hidden).toBe(true);
  });

  it("gives a row with nothing more to say no caret and no toggle", () => {
    const pop = show(blocked([{ text: "Big diff", name: "Big diff", block: true }]), blockedCaps);
    const li = rows(pop)[0];
    expect(li.querySelector("button")).toBeNull();
    expect(li.querySelector(".rv-sp-caret")).toBeNull();
    expect(li.querySelector(".rv-sp-row.is-static")?.textContent).toBe("Big diff");
  });

  it("names a need with text alone by its text", () => {
    const pop = show(blocked([{ text: "schema queries changed", block: true }]), blockedCaps);
    expect(line(rows(pop)[0])).toEqual(["Schema queries changed", ""]);
  });

  it("opens a script error to its message, its source line marked at the column, and a link", () => {
    const src: PolicySource = {
      path: ".gitstack/policy.star",
      line: 15,
      col: 28,
      text: '    if not review.trailers["Ticket"]:',
      base: true,
    };
    const pop = show(
      {
        approval: {
          approved: false,
          lgtms: 0,
          lgtms_needed: 0,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "s",
        },
      },
      {
        can_land: false,
        land_blocked_by: "policy_invalid",
        land_approval: {
          review_id: "R5",
          lgtms: 0,
          lgtms_needed: 0,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "s",
          needs: [
            {
              text: "the landing policy fails: …",
              name: "Landing policy broken",
              key: ".gitstack/policy.star:15:28",
              detail: 'key "Ticket" not in dict',
              source: src,
            },
          ],
        },
      },
    );
    const li = rows(pop)[0];
    expect(line(li)).toEqual(["Landing policy broken", "…/policy.star:15:28"]);
    expect(li.querySelector(".rv-sp-key")?.getAttribute("title")).toBe(
      ".gitstack/policy.star:15:28",
    );
    expect(li.querySelector(".rv-sp-text")?.textContent).toBe('key "Ticket" not in dict');
    const source = li.querySelector('[data-testid="policy-source"]')!;
    expect(source.querySelector(".rv-sp-ln")?.textContent).toBe("15");
    expect(source.querySelector(".rv-sp-code")?.textContent).toBe(
      'if not review.trailers["Ticket"]:',
    );
    expect(source.querySelector("mark")?.textContent).toBe('"Ticket"');
    const link = li.querySelector('[data-testid="policy-source-link"]');
    expect(link?.textContent).toBe("policy.star:15");
    expect(link?.getAttribute("href")).toBe("/o/r/blob/main/.gitstack/policy.star#L15");
  });

  it("marks the name called when the error sits at a call's paren", () => {
    const src: PolicySource = { path: "p.star", line: 2, col: 9, text: '    fail("boom")' };
    const pop = render(() => <SourceLine source={src} />).container;
    expect(pop.querySelector("mark")?.textContent).toBe("fail");
    expect(pop.querySelector(".rv-sp-code")?.textContent).toBe('fail("boom")');
  });

  it("reads the server's N more line as a bare row, a block when blocks are among the rest", () => {
    const more: PolicyNeed = { text: "and 8 more", name: "8 more", block: true };
    const pop = show(blocked([key, more, { text: "and 3 more" }]), blockedCaps);
    const [, blocks, rest] = rows(pop);
    expect(blocks.getAttribute("data-testid")).toBe("policy-blocked");
    expect(line(blocks)).toEqual(["8 more", ""]);
    expect(blocks.querySelector("button")).toBeNull();
    expect(rest.classList.contains("is-more")).toBe(true);
    expect(line(rest)).toEqual(["3 more", ""]);
  });

  it("puts the people who can LGTM under the LGTM need, once", () => {
    const dev3: SignalPerson = {
      key: "U3",
      label: "dev3",
      initial: "D",
      avatarUrl: "",
      group: false,
      state: "none",
      stateLabel: "waiting",
      detail: "No LGTM yet",
      requested: true,
      struck: false,
      groups: [],
    };
    const pop = show(blocked([key, lgtm]), blockedCaps, [dev3]);
    expect(pop.querySelectorAll(".rv-person")).toHaveLength(1);
    const need = rows(pop)[1];
    expect(need.querySelector(".rv-person .handle")?.textContent).toBe("dev3");
    expect(need.querySelector("button.rv-sp-row")).not.toBeNull();
  });

  it("offers Edit on the LGTM need, else Edit reviewers after the list", () => {
    const dev3: SignalPerson = {
      key: "U3",
      label: "dev3",
      initial: "D",
      avatarUrl: "",
      group: false,
      state: "none",
      stateLabel: "waiting",
      detail: "No LGTM yet",
      requested: true,
      struck: false,
      groups: [],
    };
    let pop = show(blocked([key, lgtm]), blockedCaps, [dev3], true);
    const edits = pop.querySelectorAll('[data-testid="edit-reviewers"]');
    expect(edits).toHaveLength(1);
    expect(rows(pop)[1]).toContainElement(edits[0] as HTMLElement);
    expect(edits[0].textContent).toBe("Edit");
    expect(edits[0].hasAttribute("data-rv-reviewers-open")).toBe(true);

    pop = show({}, {}, [dev3], true);
    const quiet = pop.querySelector('.rv-sp-people [data-testid="edit-reviewers"]');
    expect(quiet?.textContent).toBe("Edit reviewers");
    expect(quiet?.querySelector("svg.rv-quiet-ico")).not.toBeNull();
    expect(
      show({}, {}, [], true).querySelector('[data-testid="edit-reviewers"]')?.textContent,
    ).toBe("Add reviewers");
    expect(show({}, {}, [dev3]).querySelector('[data-testid="edit-reviewers"]')).toBeNull();
  });

  it("draws a group with the group glyph and offers Request owners", () => {
    const sec: SignalPerson = {
      key: "policy:security",
      label: "security",
      initial: "S",
      avatarUrl: "",
      group: true,
      state: "none",
      stateLabel: "waiting",
      detail: "Any 1 of 3 people in security",
      requested: true,
      struck: false,
      groups: [],
    };
    const pop = show(blocked([key, lgtm]), blockedCaps, [sec], true, true);
    const av = pop.querySelector(".rv-person .avatar.is-group");
    expect(av?.querySelector("svg")).not.toBeNull();
    expect(av?.textContent).toBe("");
    const req = pop.querySelector('[data-testid="request-owners"]');
    expect(req?.textContent).toBe("Request owners");
    expect(req?.getAttribute("data-rv-reviewers-request")).toBe("owners");
    expect(rows(pop)[1]).toContainElement(req as HTMLElement);
    expect(
      show(blocked([key, lgtm]), blockedCaps, [sec], true).querySelector(
        '[data-testid="request-owners"]',
      ),
    ).toBeNull();
  });

  it("lists under a group's LGTM need only who can meet it", () => {
    const person = (label: string, groups: string[], group = false): SignalPerson => ({
      key: group ? `policy:${label}` : label,
      label,
      initial: label.slice(0, 1).toUpperCase(),
      avatarUrl: "",
      group,
      state: "none",
      stateLabel: "waiting",
      detail: "",
      requested: true,
      struck: false,
      groups,
    });
    const people = [
      person("dev2", []),
      person("eve", ["platform", "security"]),
      person("security", ["security"], true),
    ];
    const handles = (el: Element | null | undefined) =>
      [...(el?.querySelectorAll(".rv-person .handle") ?? [])].map((h) => h.textContent);
    const sec: PolicyNeed = {
      text: "needs an LGTM (security)",
      name: "Needs an LGTM",
      key: "security",
      groups: ["security"],
    };
    const waiting: PolicyNeed = {
      text: "waiting on dev2",
      name: "Waiting on reviewers",
      key: "dev2",
    };

    // A group need and a need anyone meets: each lists its own people.
    let pop = show(blocked([sec, waiting]), blockedCaps, people, true);
    expect(handles(rows(pop)[0])).toEqual(["eve", "security"]);
    expect(handles(rows(pop)[1])).toEqual(["dev2"]);
    expect(pop.querySelectorAll('[data-testid="edit-reviewers"]')).toHaveLength(1);
    expect(rows(pop)[1].querySelector('[data-testid="edit-reviewers"]')).not.toBeNull();

    // The group need alone: everyone else lists above the fine line.
    pop = show(blocked([sec]), blockedCaps, people, true);
    expect(handles(rows(pop)[0])).toEqual(["eve", "security"]);
    expect(handles(pop.querySelector(".rv-sp-people"))).toEqual(["dev2"]);
    expect(rows(pop)[0].querySelector('[data-testid="edit-reviewers"]')).not.toBeNull();
    expect(pop.querySelectorAll('[data-testid="edit-reviewers"]')).toHaveLength(1);
  });

  it("lists each warning as a row with a warning icon", () => {
    const pop = show({
      policy_warnings: [
        { text: "TODO added: cmd/x.go", name: "TODO added", key: "cmd/x.go" },
        { text: "big diff" },
      ],
    });
    const list = pop.querySelector('[data-testid="policy-warnings"]');
    const items = [...(list?.querySelectorAll(":scope > li") ?? [])];
    expect(items.map(line)).toEqual([
      ["TODO added", "cmd/x.go"],
      ["Big diff", ""],
    ]);
    expect(items.every((r) => r.querySelector("svg.rv-warn-ico") !== null)).toBe(true);
    expect(pop.querySelector('[data-testid="policy-blocked"]')).toBeNull();
  });

  it("shows no warnings list without warnings", () => {
    const pop = show({});
    expect(pop.querySelector('[data-testid="policy-warnings"]')).toBeNull();
    expect(pop.querySelector('[data-testid="status-warn-count"]')).toBeNull();
  });

  it("counts the warnings on the bar, beside the headline", () => {
    const pop = show({
      policy_warnings: [{ text: "touches the auth code" }, { text: "big diff" }],
    });
    const count = pop.querySelector(
      '[data-testid="status-trigger"] [data-testid="status-warn-count"]',
    );
    expect(count?.textContent).toBe("2");
    expect(pop.querySelector('[data-testid="status-trigger"]')?.getAttribute("aria-label")).toMatch(
      /2 policy warnings$/,
    );
  });

  it("keeps a row open across a live update", () => {
    const [status, setStatus] = createSignal(statusOf(blocked([key, lgtm]), blockedCaps));
    const pop = render(() => <StatusButton status={status()} people={[]} busy={false} />).container;
    fireEvent.click(rows(pop)[0].querySelector("button.rv-sp-row")!);
    const before = rows(pop)[0];
    // The LGTM arrives: the need goes, the block stays open in place.
    setStatus(statusOf(blocked([key]), blockedCaps));
    expect(rows(pop)).toHaveLength(1);
    expect(rows(pop)[0]).toBe(before);
    expect(rows(pop)[0].querySelector(".rv-sp-detail")?.hasAttribute("hidden")).toBe(false);
  });

  it("opens the fine line to every gate", () => {
    const pop = show({ policy_warnings: [{ text: "big diff" }] });
    const fine = pop.querySelector<HTMLButtonElement>('[data-testid="status-fine"]')!;
    expect(fine.textContent).toContain("Checks none required");
    const gates = pop.querySelector<HTMLElement>(".rv-sp-fine .rv-gates")!;
    expect(gates.hidden).toBe(true);
    fireEvent.click(fine);
    expect(gates.hidden).toBe(false);
    expect(gates.querySelector('[data-testid="gate-checks"]')).not.toBeNull();
  });
});

describe("StatusButton, the ready line", () => {
  const status = (ready: boolean) =>
    reviewStatus(
      {
        review_id: "R14",
        status: "open",
        ready,
        ready_through: "R13",
        checks: { state: "missing", required: [{ name: "lint", state: "missing" }], optional: [] },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R14",
    );
  const show = (ready: boolean, move: boolean) =>
    render(() => (
      <StatusButton
        status={status(ready)}
        people={[]}
        readyMove={move ? { repo: "acme/api", reviewId: "R14" } : null}
        busy={false}
      />
    )).container;

  it("a draft offers to move the line through it", () => {
    const pop = show(false, true);
    const row = pop.querySelector('[data-testid="ready-line-row"]');
    expect(row?.querySelector(".rv-sp-name")?.textContent).toBe("Draft");
    expect(row?.querySelector(".rv-sp-key")?.textContent).toBe("ready through R13");
    const btn = row?.querySelector<HTMLButtonElement>("[data-ready-move]");
    expect(btn?.textContent).toBe("Ready through R14");
    expect(btn?.dataset.ready).toBe("true");
    expect(btn?.dataset.readyRepo).toBe("acme/api");
    expect(pop.querySelector('[data-testid="gate-checks"] .rv-sp-name')?.textContent).toBe(
      "1 check starts when ready",
    );
  });

  it("a ready review offers Back to draft", () => {
    const btn = show(true, true).querySelector<HTMLButtonElement>("[data-ready-move]");
    expect(btn?.textContent).toBe("Back to draft");
    expect(btn?.dataset.ready).toBe("false");
  });

  it("without the right to move the line, a draft still says so and a ready review says nothing", () => {
    const draft = show(false, false);
    expect(draft.querySelector('[data-testid="ready-line-row"]')).not.toBeNull();
    expect(draft.querySelector("[data-ready-move]")).toBeNull();
    expect(show(true, false).querySelector('[data-testid="ready-line-row"]')).toBeNull();
  });
});

describe("StatusButton under policy.star's checks", () => {
  const show = (over: Record<string, unknown>, props: Record<string, unknown> = {}) =>
    render(() => (
      <StatusButton
        status={reviewStatus(
          {
            review_id: "R14",
            status: "open",
            checks: { state: "success", required: [], optional: [] },
            ...over,
          } as unknown as AggregateReview,
          {} as Capabilities,
          "R14",
        )}
        people={[]}
        busy={false}
        {...props}
      />
    )).container;

  it("gives each errored check Rerun, with its builder named", () => {
    const reran: string[] = [];
    const pop = show(
      {
        checks: {
          state: "failure",
          errored: 1,
          required: [
            { name: "triage", state: "errored", builder: "triage-bot" },
            { name: "build", state: "passing", builder: "gha" },
          ],
          optional: [],
        },
      },
      {
        rerun: (c: { name: string; state: string }) =>
          c.state === "errored"
            ? { label: "Rerun", action: "rerun-check", run: () => reran.push(c.name) }
            : null,
        checksAction: { label: "Rerun all", action: "rerun-all", run: () => reran.push("*") },
      },
    );
    const row = pop.querySelector('[data-check="triage"]')!;
    expect(row.querySelector(".rv-builder")?.textContent).toBe("triage-bot");
    fireEvent.click(pop.querySelector('[data-action="rerun-check"]')!);
    fireEvent.click(pop.querySelector('[data-action="rerun-all"]')!);
    expect(reran).toEqual(["triage", "*"]);
  });

  it("links an owner to the builders settings when a check names no builder", () => {
    const pop = show(
      {
        checks: {
          state: "missing",
          policy_broken: true,
          required: [{ name: "triage", state: "missing", reason: "no builder named triage-bot" }],
          optional: [],
        },
      },
      { addBuilderURL: "/acme/api/settings?section=builders" },
    );
    expect(pop.querySelector('[data-testid="status-headline"]')?.textContent).toBe("Policy broken");
    const row = pop.querySelector('[data-testid="row-broken"]')!;
    expect(row.querySelector(".rv-sp-name")?.textContent).toBe("No builder named triage-bot");
    expect(row.querySelector('[data-testid="add-builder"]')?.getAttribute("href")).toBe(
      "/acme/api/settings?section=builders",
    );
  });

  it("leads a provisional verdict with Needs now, an always need tagged", () => {
    const pop = show({
      provisional: true,
      verdict: "Waiting on triage",
      approval: {
        approved: false,
        lgtms: 0,
        lgtms_needed: 1,
        waiting_on: [],
        owner_lgtm_needed: false,
        summary: "",
        pending: ["triage"],
        needs: [{ text: "auth or schema", name: "Needs a person's LGTM", always: true }],
      },
    });
    expect(pop.querySelector('[data-testid="status-verdict"]')?.textContent).toBe(
      "Waiting on triage",
    );
    expect(pop.querySelector('[data-testid="needs-now"]')).not.toBeNull();
    expect(pop.querySelector('[data-testid="policy-needs"] .rv-tag')?.textContent).toBe("always");
  });

  it("colors a failing advisory check amber under its own label", () => {
    const pop = show({
      checks: {
        state: "success",
        required: [],
        optional: [],
        advisory: [{ name: "secrets-scan", state: "failing", advisory: true, builder: "gha" }],
      },
    });
    const group = pop.querySelector('[data-testid="advisory-checks"]')!;
    expect(group.querySelector(".rv-sp-label")?.textContent).toBe("From this review's policy.star");
    expect(group.querySelector('[data-check="secrets-scan"]')?.classList.contains("is-wait")).toBe(
      true,
    );
  });

  it("lists the findings it has, then the rest in the diff", () => {
    const pop = show({
      findings: {
        total: 6,
        top: [
          {
            check: "triage",
            key: "k",
            severity: "high",
            path: "db/query.go",
            line: 42,
            message: "Query built from user input",
            detail: "fmt.Sprintf builds the WHERE clause",
          },
        ],
      },
    });
    const list = pop.querySelector('[data-testid="status-findings"]')!;
    expect(list.querySelector(".rv-sev.is-high")).not.toBeNull();
    expect(list.querySelector(".rv-sp-link")?.getAttribute("href")).toBe("#file-db/query.go");
    expect(pop.querySelector('[data-testid="findings-more"]')?.textContent).toBe(
      "5 more in the diff",
    );
  });
});

describe("StatusButton, runs GitStack never requested", () => {
  it("lists them under Not requested in neutral ink, apart from the gates", () => {
    const status = reviewStatus(
      {
        review_id: "R4",
        status: "open",
        checks: {
          state: "success",
          required: [{ name: "lint", state: "passing" }],
          optional: [
            { name: "nightly", state: "failing", url: "https://ci.example.com/1" },
            { name: "preview", state: "passing" },
          ],
        },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R4",
    );
    const pop = render(() => <StatusButton status={status} people={[]} busy={false} />).container;
    expect(pop.querySelector('[data-testid="status-fine"]')?.textContent).not.toContain("nightly");
    expect(pop.querySelector('[data-testid="gate-optional"]')).toBeNull();
    const box = pop.querySelector<HTMLElement>('[data-testid="checks-unrequested"]')!;
    expect(box.querySelector("button")?.textContent).toContain("Not requested 2 runs");
    // A neutral icon, never the green check, and no tally of verdicts.
    expect(box.querySelector(".rv-none-ico")).not.toBeNull();
    expect(box.textContent).not.toMatch(/failing,|passing,/);
    fireEvent.click(box.querySelector("button")!);
    const rows = box.querySelectorAll<HTMLElement>(".rv-check-row");
    expect([...rows].map((r) => r.dataset.check)).toEqual(["nightly", "preview"]);
    expect([...rows].every((r) => r.classList.contains("is-muted"))).toBe(true);
    expect(rows[0].getAttribute("href")).toBe("https://ci.example.com/1");
    expect(rows[0].querySelector(".state")?.textContent).toBe("failing");
  });
});

describe("StatusButton, a finding's detail", () => {
  it("renders a multi-line detail as text, markup and all", () => {
    const detail = "line one\n\t<b>bold?</b>";
    const status = reviewStatus(
      {
        review_id: "R4",
        status: "open",
        checks: { state: "success", required: [], optional: [] },
        findings: {
          total: 1,
          top: [
            {
              check: "triage",
              key: "k",
              severity: "high",
              path: "a.go",
              line: 3,
              message: "m",
              detail,
            },
          ],
        },
      } as unknown as AggregateReview,
      {} as Capabilities,
      "R4",
    );
    const pop = render(() => <StatusButton status={status} people={[]} busy={false} />).container;
    const row = pop.querySelector<HTMLElement>(
      '[data-testid="status-findings"] [data-testid="row-finding"]',
    )!;
    fireEvent.click(row.querySelector("button")!);
    const text = row.querySelector(".rv-sp-text")!;
    expect(text.textContent).toBe(detail);
    expect(text.querySelector("b")).toBeNull();
  });
});
