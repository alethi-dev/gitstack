import { registerTour } from "./registry";

// The onboarding tour follows one stack through the seeded demo
// (internal/server/demoseed), in place on the real product pages, as the
// demo user: their queue on the dashboard (/demo), the repo's open stacks,
// then the add-auth stack's login endpoint review, its diff, the thread on
// it, and approving and landing it. An opening and a closing card frame
// it. Each step declares the page it lives on; the tour navigates there
// (carrying ?tour=onboarding&step=N) before waiting for its target.
//
// The "Take a tour" launcher starts at the first step whose route matches
// the current page (see index.ts), so the step order here also defines
// those entry points. Copy stays short: a title and one or two sentences
// that move the story along. Every claim must hold for the seed.
const DEMO_HOME = "/demo";
const DEMO_REPO = "/demo/acme-pay";
const DEMO_REVIEW = "/demo/acme-pay/reviews/R23/1";

registerTour({
  id: "onboarding",
  chapters: ["Welcome", "Your queue", "Stacks", "Review", "Land", "Next steps"],
  steps: [
    {
      chapter: 0,
      route: DEMO_HOME,
      target: "",
      title: "Small reviews, landed in order",
      body: "You're viewing GitStack as @demo, an engineer on Acme's payments team. Follow one branch from your queue to landing: about a minute, all sample data.",
    },
    {
      chapter: 1,
      route: DEMO_HOME,
      target: '[data-tour="demo-queue"]',
      title: "Start from your queue",
      body: "Everything waiting on you, across repos, each with one next step. The first row is your login work: two of its three reviews are approved and can land. Let's follow it.",
      placement: "bottom",
    },
    {
      chapter: 1,
      route: DEMO_HOME,
      target: '[data-tour="demo-repos"]',
      title: "Every repo at a glance",
      body: "Repositories lists every repo you work in, each open stack a chip colored by where it stands: in review, CI running, CI failing, or ready to land.",
      placement: "bottom",
    },
    {
      chapter: 2,
      route: DEMO_REPO,
      target: '[data-tour="demo-branches"]',
      title: "A stack is one branch, cut into reviews",
      body: "Each row is one branch, shown by its top review. Your login work is add-auth (R24 here): one branch you split into three reviews, each small enough to finish in one sitting.",
      placement: "left",
    },
    {
      chapter: 2,
      route: DEMO_REVIEW,
      target: '[data-tour="demo-stack-nav"]',
      title: "Reviews build on each other",
      body: "R22 adds the user model, R23 the login endpoint, R24 the form. Each one is reviewed on its own, and they land bottom-up.",
      placement: "right",
    },
    {
      chapter: 3,
      route: DEMO_REVIEW,
      target: '[data-tour="diff"] [data-testid="diff-file-header"]',
      title: "One idea per diff",
      body: "R23 is just the endpoint: one new file, read top to bottom. The model it calls was reviewed in R22, so it isn't repeated here.",
      placement: "bottom",
    },
    {
      chapter: 3,
      route: DEMO_REVIEW,
      target: '[data-tour="thread"]',
      open: '[data-testid="comment-thread-toggle"]',
      title: "Comment on the line",
      body: "Robin flagged a timing leak here. You answered in the thread, fixed it in R22, and resolved it.",
      placement: "left",
    },
    {
      chapter: 4,
      route: DEMO_REVIEW,
      target: '[data-tour="demo-actions"]',
      title: "Approve, then land",
      body: "Robin approved R22 and R23 and CI passed. Landing R23 takes R22 with it; R24 stays open until its thread is done.",
      placement: "top",
    },
    {
      chapter: 5,
      route: DEMO_REVIEW,
      target: "",
      title: "That's the loop",
      body: "Push a branch, split it into reviews, review each one, land them in order. The gs CLI does every step from your terminal, for you and your agents.",
      links: [
        { label: "Get started", href: "/signup", primary: true },
        { label: "Install gs", href: "/docs/getting-started" },
      ],
    },
  ],
});

// The homepage's live demo: the same story the section around the frame
// tells (search, follow a name, a comment on a line, approve, land), played
// by itself on the demo repo with a visible cursor (autoplay.ts), on a
// loop. Its targets are real pages of the seed (internal/server/demoseed):
// CheckPassword is defined in auth/hash.go and used in auth/login.go,
// where R23 carries the reviewer's resolved thread. LGTM and Land are only
// pressed, never clicked: the demo's own are disabled placeholders.
registerTour({
  id: "home",
  autoplay: true,
  chapters: ["Search", "Follow a name", "Comment on a line", "Approve", "Land"],
  steps: [
    // Search: open the bar's search, type, follow the symbol.
    {
      chapter: 0,
      route: "/demo/acme-pay/tree/add-auth/auth",
      target: "[data-global-search-trigger]",
      action: { kind: "click" },
      wait: 900,
    },
    {
      chapter: 0,
      route: "/demo/acme-pay/tree/add-auth/auth",
      target: "[data-global-search-input]",
      action: { kind: "type", text: "checkpass" },
      wait: 300,
    },
    {
      chapter: 0,
      route: "/demo/acme-pay/tree/add-auth/auth",
      target: "[data-search-item]",
      text: "CheckPassword",
      action: { kind: "follow" },
      wait: 1300,
    },
    // Follow a name: click it in the source; the rail lists every use.
    {
      chapter: 1,
      route: "/demo/acme-pay/blob/add-auth/auth/hash.go",
      target: ".lntd:last-child .line",
      text: "func CheckPassword",
      action: { kind: "click", word: "CheckPassword" },
      wait: 1100,
    },
    {
      chapter: 1,
      route: "/demo/acme-pay/blob/add-auth/auth/hash.go",
      target: "[data-cb-refs-body] .c__cb-refs-row",
      text: "req.Password",
      action: { kind: "point" },
      wait: 1600,
    },
    // Comment on a line: the review, and the thread on that use.
    {
      chapter: 2,
      route: DEMO_REVIEW,
      target: '[data-tour="thread"] [data-testid="comment-thread-toggle"]',
      action: { kind: "click" },
      wait: 1600,
    },
    {
      chapter: 2,
      route: DEMO_REVIEW,
      target: '[data-tour="thread"]',
      action: { kind: "point" },
      wait: 1200,
    },
    // Approve and land, pressed only.
    {
      chapter: 3,
      route: DEMO_REVIEW,
      target: '[data-action="lgtm"]',
      action: { kind: "press" },
      wait: 2600,
    },
    {
      chapter: 4,
      route: DEMO_REVIEW,
      target: '[data-action="land"]',
      action: { kind: "press" },
      wait: 1700,
    },
  ],
});
