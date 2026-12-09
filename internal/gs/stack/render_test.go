package stack

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func plain() *render.Renderer {
	return render.New(&bytes.Buffer{}, render.Options{Plain: true})
}

func TestRenderHappyPathThreeReviews(t *testing.T) {
	v := view{
		Branch:       "add-auth",
		BaseBranch:   "main",
		BaseSHA:      "a1b2c3d",
		HeadReviewID: "R3",
		Reviews: []reviewRow{
			{ID: "R3", Title: "login UI", Tag: "draft", Patch: 2, LGTMCount: fetched(0), OpenThreads: fetched(1)},
			{ID: "R2", Title: "login endpoint", Tag: "review", Patch: 2, LGTMCount: fetched(1), OpenThreads: fetched(0)},
			{ID: "R1", Title: "user model + hashing", Tag: "approved", Patch: 1, LGTMCount: fetched(2), OpenThreads: fetched(0)},
		},
		NextHint: "gs submit R1",
	}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"> R3  draft     login UI              ps2  1 thread",
		"  R2  review    login endpoint        ps2  LGTM 1",
		"  R1  approved  user model + hashing  ps1  LGTM 2",
		"next: gs submit R1",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

// A policy.star warn() shows as a warning line under its review's row.
func TestRenderPolicyWarnings(t *testing.T) {
	v := view{
		Branch:       "add-auth",
		HeadReviewID: "R2",
		Reviews: []reviewRow{
			{ID: "R2", Title: "login endpoint", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0),
				PolicyWarnings: []string{"adds a TODO", "big diff"}},
			{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0)},
		},
	}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"> R2  review    login endpoint  ps1",
		"    warning: adds a TODO",
		"    warning: big diff",
		"  R1  approved  user model      ps1  LGTM 1",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

// A review that lacks more than one thing, or that a policy.star block
// stops, says what kind on its row and lists each need under it, blocks
// first, before its warnings.
func TestRenderPolicyNeeds(t *testing.T) {
	blocked := &reviewclient.Approval{BlockedBy: "policy_blocked", LGTMsNeeded: 1, Warnings: []string{"adds a TODO"},
		Summary: "Key material committed: deploy.pem; needs an LGTM",
		Needs:   []reviewclient.Need{{Text: "Key material committed: deploy.pem", Block: true}, {Text: "needs an LGTM"}}}
	agent := &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1,
		Summary: "needs an LGTM; needs an LGTM (agent change)",
		Needs:   []reviewclient.Need{{Text: "needs an LGTM"}, {Text: "needs an LGTM (agent change)"}}}
	plainOne := &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1, Summary: "needs an LGTM",
		Needs: []reviewclient.Need{{Text: "needs an LGTM"}}}
	row := func(id, title string, a *reviewclient.Approval) reviewRow {
		return reviewRow{ID: id, Title: title, Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0),
			Approval: approvalNote(a), PolicyNeeds: policyNeeds(a), PolicyWarnings: a.Warnings}
	}
	v := view{Branch: "b", HeadReviewID: "R3", Reviews: []reviewRow{
		row("R3", "deploy key", blocked), row("R2", "agent change", agent), row("R1", "plain", plainOne),
	}}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"> R3  review  deploy key    ps1  blocked by policy",
		"    blocked: Key material committed: deploy.pem",
		"    needs an LGTM",
		"    warning: adds a TODO",
		"  R2  review  agent change  ps1  not approved",
		"    needs an LGTM",
		"    needs an LGTM (agent change)",
		"  R1  review  plain         ps1",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRenderDescriptionPrecedesStack(t *testing.T) {
	v := view{
		Branch:      "add-auth",
		Description: "Auth end to end.\nLands bottom-up: model, endpoint, UI.",
		Reviews: []reviewRow{
			{ID: "R1", Title: "user model", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)},
		},
		HeadReviewID: "R1",
	}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"Auth end to end.",
		"Lands bottom-up: model, endpoint, UI.",
		"",
		"> R1  review  user model  ps1",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestRenderDescriptionShownWithNoReviews(t *testing.T) {
	got := renderStack(plain(), view{Branch: "add-auth", Description: "planned stack", NoReviews: true})
	if !strings.HasPrefix(got, "planned stack\n\n") {
		t.Fatalf("want description before empty-stack text; got %q", got)
	}
	if !strings.Contains(got, "no reviews yet") {
		t.Fatalf("want 'no reviews yet' in output; got %q", got)
	}
}

func TestRenderNoReviews(t *testing.T) {
	got := renderStack(plain(), view{Branch: "add-auth", NoReviews: true})
	if !strings.Contains(got, "no reviews yet") {
		t.Fatalf("want 'no reviews yet' in output; got %q", got)
	}
	if !strings.Contains(got, `gs review create [range] -t "..."`) {
		t.Fatalf("want redesigned review-create hint; got %q", got)
	}
	if strings.Contains(got, "--range") || strings.Contains(got, "--title") {
		t.Fatalf("empty-stack hint still uses old flags: %q", got)
	}
}

func TestRenderNoReviewsBranchMissing(t *testing.T) {
	got := renderStack(plain(), view{Branch: "add-auth", NoReviews: true, BranchMissing: true})
	if !strings.Contains(got, "gs push") {
		t.Fatalf("want branch-missing hint to publish first; got %q", got)
	}
	if !strings.Contains(got, `gs review create [range] -t "..."`) {
		t.Fatalf("want review-create follow-up hint; got %q", got)
	}
}

func TestRenderBannerPrecedesNoReviews(t *testing.T) {
	got := renderStack(plain(), view{
		Branch:    "add-auth",
		Banner:    "! last push was rejected; local and remote are out of sync\n  next: gs sync\n",
		NoReviews: true,
	})
	if !strings.HasPrefix(got, "! last push was rejected") {
		t.Fatalf("want recovery banner first; got %q", got)
	}
	if !strings.Contains(got, "On add-auth") {
		t.Fatalf("want stack state after banner; got %q", got)
	}
}

func TestRenderOmitsMetricWhenNoThreads(t *testing.T) {
	v := view{
		Branch: "x", BaseBranch: "main", BaseSHA: "abcdefg",
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "x", Tag: "approved", Patch: 1, LGTMCount: fetched(2), OpenThreads: fetched(0)},
		},
	}
	out := renderStack(plain(), v)
	if strings.Contains(out, "thread") {
		t.Fatalf("expected zero-thread row to omit the threads phrase: %q", out)
	}
	if !strings.Contains(out, "LGTM 2") {
		t.Fatalf("expected LGTM phrase; got %q", out)
	}
}

func TestRenderNoTrailingWhitespaceWhenMetricEmpty(t *testing.T) {
	v := view{
		Branch: "x", BaseBranch: "main", BaseSHA: "abcdefg",
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "fresh review", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)},
		},
	}
	out := renderStack(plain(), v)
	for _, ln := range strings.Split(out, "\n") {
		if strings.TrimRight(ln, " ") != ln {
			t.Fatalf("line has trailing whitespace: %q\nfull output:\n%q", ln, out)
		}
	}
}

func TestRenderVerboseShowsBase(t *testing.T) {
	r := render.New(&bytes.Buffer{}, render.Options{Plain: true, Verbose: true})
	v := view{
		Branch: "x", BaseBranch: "main", BaseSHA: "abcdefg",
		HeadReviewID: "R1",
		Reviews:      []reviewRow{{ID: "R1", Title: "x", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)}},
	}
	out := renderStack(r, v)
	if !strings.Contains(out, "base main") || !strings.Contains(out, "abcdefg") {
		t.Fatalf("verbose should show the base row; got %q", out)
	}
}

func TestRenderShowsLinkedIssues(t *testing.T) {
	v := view{
		Branch:       "add-auth",
		BaseBranch:   "main",
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)},
		},
		Fixes:    []string{"#121", "I122"},
		NextHint: "gs submit R1",
	}
	got := renderStack(plain(), v)
	if !strings.Contains(got, "fixes #121, I122") {
		t.Fatalf("want linked issues line; got %q", got)
	}
	if !strings.Contains(got, "closes when the whole stack lands") {
		t.Fatalf("want stack-scoped close note; got %q", got)
	}
}

func TestRenderOmitsFixesLineWithoutActiveReviews(t *testing.T) {
	// Post-land (or all-abandoned) but pre-cleanup: the manifest still
	// carries fixes, yet no review rows render. The close note would be
	// false in both terminal states, so the line is suppressed.
	v := view{
		Branch: "add-auth",
		Fixes:  []string{"#121"},
	}
	got := renderStack(plain(), v)
	if strings.Contains(got, "fixes") {
		t.Fatalf("fixes line should be gated on active review rows; got %q", got)
	}
}

func TestRenderOmitsFixesLineWhenNoneDeclared(t *testing.T) {
	v := view{
		Branch:       "add-auth",
		HeadReviewID: "R1",
		Reviews:      []reviewRow{{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)}},
	}
	got := renderStack(plain(), v)
	if strings.Contains(got, "fixes") {
		t.Fatalf("no fixes line expected; got %q", got)
	}
}

func TestRenderShowsCheckBlocker(t *testing.T) {
	v := view{Branch: "feat", HeadReviewID: "R1", Reviews: []reviewRow{{ID: "R1", Title: "change", Tag: "approved", Patch: 1, ChecksState: "pending", LGTMCount: fetched(0), OpenThreads: fetched(0)}}, NextHint: "wait for checks"}
	got := renderStack(plain(), v)
	if !strings.Contains(got, "checks pending") || !strings.Contains(got, "next: wait for checks") {
		t.Fatalf("got %q", got)
	}
}

func TestNextHintUsesGreenBatchBoundary(t *testing.T) {
	rows := []reviewRow{
		{ID: "R2", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		{ID: "R1", Tag: "approved", ChecksState: "missing", LGTMCount: fetched(1), OpenThreads: fetched(0)},
	}
	if got := computeNextHint(rows, false, false); got != "gs submit R2" {
		t.Fatalf("got %q", got)
	}
}

// With [checks] dispatch, a land starts missing checks itself, so the hint
// names the branch head: land it when the stack can land, otherwise start
// the checks. Without dispatch, or from an older server, it stays a push.
func TestNextHintMissingChecksWithDispatch(t *testing.T) {
	row := func(id, tag string, ownerLand bool) reviewRow {
		return reviewRow{ID: id, Tag: tag, OwnerLand: ownerLand, ChecksState: "missing", LGTMCount: fetched(0), OpenThreads: fetched(0)}
	}
	for _, tt := range []struct {
		name     string
		rows     []reviewRow
		dispatch bool
		want     string
	}{
		{"ready stack", []reviewRow{row("R2", "approved", false), row("R1", "approved", false)}, true, "gs submit R2  (starts the checks, then lands)"},
		{"owner land", []reviewRow{row("R3", "review", true)}, true, "gs submit R3  (as owner; starts the checks, then lands)"},
		{"the only owner's policy change", []reviewRow{{ID: "R3", Tag: "review", SoleOwnerFix: true, ChecksState: "missing", LGTMCount: fetched(0), OpenThreads: fetched(0)}}, true,
			"gs submit R3  (as owner; starts the checks, then lands)"},
		{"awaiting approval", []reviewRow{row("R2", "approved", false), row("R1", "review", false)}, true, "gs checks run R2"},
		{"no dispatch", []reviewRow{row("R1", "approved", false)}, false, "gs push, then wait for checks"},
	} {
		if got := computeNextHint(tt.rows, false, tt.dispatch); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRenderNamesAnOffTrunkBase(t *testing.T) {
	row := reviewRow{ID: "R1", Title: "fix", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)}
	v := view{Branch: "hotfix", BaseBranch: "release/1.x", OffTrunk: true, HeadReviewID: "R1", Reviews: []reviewRow{row}}
	if got := renderStack(plain(), v); !strings.Contains(got, "lands into release/1.x") {
		t.Fatalf("want the base line for a stack off trunk; got %q", got)
	}
	v.BaseBranch, v.OffTrunk = "main", false
	if got := renderStack(plain(), v); strings.Contains(got, "lands into") {
		t.Fatalf("a stack on trunk needs no base line; got %q", got)
	}
}

func TestRenderShowsAutomerge(t *testing.T) {
	on, off := true, false
	base := func() view {
		return view{
			Branch: "add-auth", BaseBranch: "main", HeadReviewID: "R1",
			Reviews: []reviewRow{
				{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)},
			},
		}
	}

	v := base()
	v.Automerge = &on
	if got := renderStack(plain(), v); !strings.Contains(got, "automerge on (lands once every review is approved and CI is green)") {
		t.Errorf("automerge on: want the automerge line; got %q", got)
	}

	v = base()
	v.Automerge = &off
	v.AutomergePending = true
	if got := renderStack(plain(), v); !strings.Contains(got, "automerge turns on at the next push") {
		t.Errorf("pending: want the pending line; got %q", got)
	}

	for name, v := range map[string]view{
		"off":     func() view { v := base(); v.Automerge = &off; return v }(),
		"unknown": base(),
	} {
		if got := renderStack(plain(), v); strings.Contains(got, "automerge") {
			t.Errorf("%s: no automerge line expected; got %q", name, got)
		}
	}
}

// Titles and descriptions come from other users: their terminal control
// characters print escaped, so a title cannot clear the screen, recolor
// the rows or set the window title.
func TestRenderEscapesControlCharacters(t *testing.T) {
	v := view{
		Branch:      "add-auth",
		Description: "line one\x1b[2J\n\x1b]0;owned\x07",
		Reviews: []reviewRow{
			{ID: "R1", Title: "evil\x1b[31m title\r\nR12  ready  approved by joel", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)},
		},
		HeadReviewID: "R1",
	}
	got := renderStack(plain(), v)
	if strings.ContainsAny(got, "\x1b\x07\r") {
		t.Fatalf("raw control characters in %q", got)
	}
	if strings.Contains(got, "\nR12") || strings.Contains(got, "\n  R12") {
		t.Errorf("a title with a newline added a row:\n%s", got)
	}
	for _, want := range []string{`line one\x1b[2J`, `\x1b]0;owned\x07`, `evil\x1b[31m title\r\nR12  ready  approved by joel`} {
		if !strings.Contains(got, want) {
			t.Errorf("render %q does not show %q", got, want)
		}
	}
}

// A stack the landing policy needs to name an issue, and that names none,
// says so; once it names one the line goes.
func TestRenderShowsIssueRequired(t *testing.T) {
	v := view{
		Branch:        "add-auth",
		HeadReviewID:  "R1",
		Reviews:       []reviewRow{{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)}},
		IssueRequired: true,
	}
	if got := renderStack(plain(), v); !strings.Contains(got, "needs a linked issue") {
		t.Fatalf("want the issue line; got %q", got)
	}
	v.Fixes = []string{"I3"}
	if got := renderStack(plain(), v); strings.Contains(got, "needs a linked issue") {
		t.Fatalf("issue line with an issue named; got %q", got)
	}
}

// A caller who may land past the policy (the owner bypass) is told so on
// the issue line.
func TestRenderShowsIssueBypass(t *testing.T) {
	v := view{
		Branch:        "add-auth",
		HeadReviewID:  "R1",
		Reviews:       []reviewRow{{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0)}},
		IssueRequired: true,
		IssueBypass:   true,
	}
	if got := renderStack(plain(), v); !strings.Contains(got, "as owner you may land without it") {
		t.Fatalf("want the owner note; got %q", got)
	}
}

// The next step of a stack that must name an issue: name one, or for an
// owner who may land without it, the land, saying what it skips.
func TestIssueHint(t *testing.T) {
	for _, tc := range []struct {
		hint   string
		bypass bool
		want   string
	}{
		{"gs submit R2", false, "gs stack fixes add <ref>  (the landing policy needs a linked issue)"},
		{"", false, "gs stack fixes add <ref>  (the landing policy needs a linked issue)"},
		{"gs push", false, "gs push"},
		{"wait for checks", true, "wait for checks"},
		{"gs submit R2", true, "gs submit R2  (as owner, lands without a linked issue)"},
		{"gs submit R2  (as owner, lands without the approval)", true, "gs submit R2  (as owner, lands without the approval or a linked issue)"},
		{"gs submit R2  (starts the checks, then lands)", true, "gs submit R2  (as owner, without a linked issue; starts the checks, then lands)"},
		{"gs submit R2  (as owner; starts the checks, then lands)", true, "gs submit R2  (as owner, without a linked issue; starts the checks, then lands)"},
		{"", true, ""},
	} {
		if got := issueHint(tc.hint, tc.bypass); got != tc.want {
			t.Errorf("issueHint(%q, %t) = %q, want %q", tc.hint, tc.bypass, got, tc.want)
		}
	}
}

// Server-sent values on the stack view (the approval summary, issue refs,
// the lane's handle, the base branch) print escaped; --json keeps them raw.
func TestRenderEscapesServerFields(t *testing.T) {
	const approval = "waiting on dev2\x1b[1A\r"
	v := view{
		Branch:       "add-auth",
		BaseBranch:   "rel\x1b[2J",
		BaseSHA:      "abc\x1b[2J",
		OffTrunk:     true,
		Lane:         "@dev\x1b[2J/add-auth",
		Fixes:        []string{"I1\x1b]0;t\x07"},
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "x", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0), Approval: approval},
		},
	}
	got := renderStack(render.New(&bytes.Buffer{}, render.Options{Plain: true, Verbose: true}), v)
	if strings.ContainsAny(got, "\x1b\r\x07") {
		t.Fatalf("raw control characters in %q", got)
	}
	for _, want := range []string{`waiting on dev2\x1b[1A\r`, `lands into rel\x1b[2J`, `@dev\x1b[2J/add-auth`, `I1\x1b]0;t\x07`, `abc\x1b[2J`} {
		if !strings.Contains(got, want) {
			t.Errorf("render %q does not show %q", got, want)
		}
	}

	var buf bytes.Buffer
	if err := emit(render.New(&buf, render.Options{JSON: true}), v); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Reviews []struct {
			Approval string `json:"approval"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Reviews) != 1 || out.Reviews[0].Approval != approval {
		t.Errorf("JSON approval = %+v; want the raw %q", out.Reviews, approval)
	}
}

// TestRenderDraftAboveReadyLine pins how gs stack draws the ready line: the
// reviews above it show draft in place of their state, a dashed line
// parts them from the ones at or below it, which show their state, and
// JSON keeps the state with a ready flag.
func TestRenderDraftAboveReadyLine(t *testing.T) {
	yes, no := true, false
	line := "R1"
	v := view{
		Branch:       "add-auth",
		HeadReviewID: "R2",
		ReadyThrough: &line,
		Reviews: []reviewRow{
			{ID: "R2", Title: "login endpoint", Tag: "approved", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0), Ready: &no},
			{ID: "R1", Title: "user model", Tag: "review", Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0), Ready: &yes},
		},
	}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"> R2  draft   login endpoint  ps1  LGTM 1",
		"  " + strings.Repeat("╌", 39),
		"  R1  review  user model      ps1",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	var buf strings.Builder
	if err := emit(render.New(&buf, render.Options{JSON: true}), v); err != nil {
		t.Fatal(err)
	}
	var out struct {
		ReadyThrough *string `json:"ready_through"`
		Reviews      []struct {
			ID    string `json:"id"`
			State string `json:"state"`
			Ready *bool  `json:"ready"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal([]byte(buf.String()), &out); err != nil {
		t.Fatal(err)
	}
	if out.ReadyThrough == nil || *out.ReadyThrough != "R1" || len(out.Reviews) != 2 ||
		out.Reviews[0].State != "approved" || out.Reviews[0].Ready == nil || *out.Reviews[0].Ready ||
		out.Reviews[1].Ready == nil || !*out.Reviews[1].Ready {
		t.Errorf("JSON = %s", buf.String())
	}
}

// A review its author approved as a person, on work their agent pushed,
// says so under its row (lgtms(self = True)).
func TestRenderSelfApproved(t *testing.T) {
	v := view{
		Branch:       "add-auth",
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "user model", Tag: "approved", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0),
				SelfApproved: []string{"dana"}},
		},
	}
	got := renderStack(plain(), v)
	want := strings.Join([]string{
		"> R1  approved  user model  ps1  LGTM 1",
		"    approved by dana (self, agent-written)",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("render mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}
