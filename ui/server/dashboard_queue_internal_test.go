package server

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/views"
)

const (
	qAlice = "01ALICE000000000000000000A"
	qBob   = "01BOB00000000000000000000B"
	qCarol = "01CAROL000000000000000000C"
)

var queueNow = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// qps builds a patchset: num, kind, and how long before queueNow it was
// pushed. Its tip is a fake SHA derived from review id and num.
func qps(id string, num int, kind string, ago time.Duration) store.Patchset {
	return store.Patchset{
		Num: num, Kind: kind, TipSHA: fmt.Sprintf("%s-tip-%d", id, num),
		CreatedAt: queueNow.Add(-ago).Format(time.RFC3339),
	}
}

func qreview(id, branch string, pos int, author string, pss ...store.Patchset) *store.Review {
	if len(pss) == 0 {
		pss = []store.Patchset{qps(id, 1, store.PatchsetKindInitial, time.Hour)}
	}
	return &store.Review{ReviewID: id, BranchName: branch, PositionInStack: pos, AuthorULID: author, Title: "title " + id, Status: store.StatusOpen, Patchsets: pss}
}

func qactive(ps int) projection.LGTM { return projection.LGTM{Status: "active", GrantedAtPatchset: ps} }

func qhandle(ulid string) string {
	switch ulid {
	case qAlice:
		return "alice"
	case qBob:
		return "bob"
	}
	return "?"
}

// qrepo is alice/site, owned by alice, with bob as a writer.
func qrepo() *registry.Repo {
	return &registry.Repo{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: qAlice, WriteCollabs: []string{qBob}}
}

// qstate is rec's dashboard state under a policy.star asking for
// lgtms(1), so an unreviewed review is not approved: the default policy
// needs no LGTM at all.
func qstate(rec *registry.Repo, stacks ...stackFacts) dashboardRepoState {
	return withPolicy(dashboardRepoState{
		Rec:         rec,
		Facts:       &repoFacts{Stacks: stacks},
		LGTM:        map[string]map[string]projection.LGTM{},
		Checks:      map[string][]checks.Check{},
		ChecksWired: true,
	}, "lgtms(1)", false)
}

func qsuccess(name string) githubinbound.Check {
	return githubinbound.Check{CheckName: name, Status: "completed", Conclusion: "success"}
}

func qfailure(name string) githubinbound.Check {
	return githubinbound.Check{CheckName: name, Status: "completed", Conclusion: "failure"}
}

func qpending(name string) githubinbound.Check {
	return githubinbound.Check{CheckName: name, Status: "in_progress"}
}

// render flattens items for comparison: "reason|title|detail|action|url".
func renderQueue(items []queueItem) []string {
	names := map[queueReason]string{
		reasonLand: "land", reasonFail: "fail", reasonUncovered: "uncovered",
		reasonRequested: "requested", reasonUpdated: "updated", reasonUnreviewed: "unreviewed",
		reasonContribution: "contribution",
	}
	var out []string
	for _, it := range items {
		out = append(out, strings.Join([]string{names[it.Reason], it.Title, it.Detail, it.Action, it.ActionURL}, "|"))
	}
	return out
}

// requestedPass gives st the repo's one builder and its passing result
// for check on tip, a request GitStack sent: under a policy.star only such
// a result meets a check.
func requestedPass(st dashboardRepoState, check, tip string) dashboardRepoState {
	br := checks.BuilderRequests{
		Builders: []checks.Builder{{ID: "b1", Name: "ci", Kind: "webhook", Active: true}},
		Requests: []checks.Requested{{ID: "q1", IntegrationID: "b1", SHA: tip, Target: connect.TargetBatch, Checks: []string{check},
			Results: map[string]checks.Result{check: {RequestID: "q1", CheckName: check, IntegrationID: "b1", CommitSHA: tip, Outcome: checks.OutcomePass}}}},
	}
	st.Requested = func() (checks.BuilderRequests, error) { return br, nil }
	return st
}

func TestEvaluateDashboardRepoQueueReasons(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	bob := &users.User{ULID: qBob, Handle: "bob"}
	// requireBuild is qstate's policy.star asking for the build check too.
	requireBuild := func(st dashboardRepoState) dashboardRepoState {
		return withPolicy(st, `lgtms(1), check("build")`, false)
	}

	for _, tt := range []struct {
		name       string
		viewer     *users.User
		state      func() dashboardRepoState
		wantQueue  []string
		wantStatus []string // chip status per stack, chip order
	}{
		{
			name:   "solo dev stack with no reviewers or CI is ready to land",
			viewer: alice,
			state: func() dashboardRepoState {
				return qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice),
				}})
			},
			wantQueue:  []string{"land|title R1|0 of 2 approved|Land stack|/alice/site/reviews/R2"},
			wantStatus: []string{"ready"},
		},
		{
			name:   "a contributor's lane with no counted LGTM is a writer's contribution to review",
			viewer: bob,
			state: func() dashboardRepoState {
				lane := "@" + qCarol + "/fix"
				st := qstate(qrepo(), stackFacts{Branch: lane, Reviews: []*store.Review{qreview("R1", lane, 1, qCarol)}})
				// carol cannot write, so her own LGTM elsewhere or a
				// non-member's here counts for nothing.
				st.LGTM["R1"] = map[string]projection.LGTM{"01EVE0000000000000000000E": qactive(1)}
				return st
			},
			wantQueue:  []string{"contribution|title R1|from @" + qCarol + " · 0 of 1 approved|Review R1|/alice/site/reviews/R1"},
			wantStatus: []string{"you"},
		},
		{
			name:   "a lane is a contribution to review even when the policy needs no LGTM",
			viewer: bob,
			state: func() dashboardRepoState {
				lane := "@" + qCarol + "/fix"
				st := qstate(qrepo(), stackFacts{Branch: lane, Reviews: []*store.Review{qreview("R1", lane, 1, qCarol)}})
				none := reviewpolicy.DefaultFile()
				st.Facts.Landing = &none
				return st
			},
			wantQueue:  []string{"contribution|title R1|from @" + qCarol + " · 0 of 1 approved|Review R1|/alice/site/reviews/R1"},
			wantStatus: []string{"you"},
		},
		{
			name:   "a lane a writer approved is no longer a contribution waiting",
			viewer: alice,
			state: func() dashboardRepoState {
				lane := "@" + qCarol + "/fix"
				st := qstate(qrepo(), stackFacts{Branch: lane, Reviews: []*store.Review{qreview("R1", lane, 1, qCarol)}})
				st.LGTM["R1"] = map[string]projection.LGTM{qBob: qactive(1)}
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"ready"},
		},
		{
			name:   "stack description titles the card and green required checks are named",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Description: "billing: seats", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st = requireBuild(st)
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qsuccess("build")})
				return requestedPass(st, "build", "R1-tip-1")
			},
			wantQueue:  []string{"land|billing: seats|0 of 1 approved · checks passed|Land stack|/alice/site/reviews/R1"},
			wantStatus: []string{"ready"},
		},
		{
			name:   "required checks missing on the boundary tip block the land",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st = requireBuild(st)
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "enabled policy without check ingestion fails closed",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st = requireBuild(st)
				st.ChecksWired = false
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qsuccess("build")})
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "failing checks on the viewer's stack",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice),
				}})
				st = requireBuild(st)
				st.Checks["R2-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("build")})
				return st
			},
			wantQueue:  []string{"fail|title R1|checks failed on R2|View checks|/alice/site/reviews/R2"},
			wantStatus: []string{"fail"},
		},
		{
			name:   "stale failures on lower review tips do not fail a stack whose top passes",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice), qreview("R3", "feat", 3, qAlice),
				}})
				st = requireBuild(st)
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("build")})
				st.Checks["R2-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("build")})
				st.Checks["R3-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qsuccess("build")})
				return requestedPass(st, "build", "R3-tip-1")
			},
			wantQueue:  []string{"land|title R1|0 of 3 approved · checks passed|Land stack|/alice/site/reviews/R3"},
			wantStatus: []string{"ready"},
		},
		{
			name:   "someone else's stack is not failing for stale lower-tip failures",
			viewer: bob,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "a", Reviews: []*store.Review{
					qreview("R1", "a", 1, qAlice), qreview("R2", "a", 2, qAlice),
				}})
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("lint")})
				st.Checks["R2-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qpending("lint")})
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"pending"},
		},
		{
			name:   "running checks show as pending",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st = requireBuild(st)
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qpending("build")})
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"pending"},
		},
		{
			name:   "a writer needs a writer LGTM on every review to land",
			viewer: bob,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "b", Reviews: []*store.Review{
					qreview("R1", "b", 1, qBob), qreview("R2", "b", 2, qBob),
				}})
				st.LGTM["R1"] = map[string]projection.LGTM{qAlice: qactive(1)}
				return st
			},
			// R1 is approved, so bob can land the bottom of the stack from R1's page.
			wantQueue:  []string{"land|title R1|1 of 2 approved|Land R1|/alice/site/reviews/R1"},
			wantStatus: []string{"review"},
		},
		{
			name:   "a writer without any LGTM has nothing to land",
			viewer: bob,
			state: func() dashboardRepoState {
				return qstate(qrepo(), stackFacts{Branch: "b", Reviews: []*store.Review{qreview("R1", "b", 1, qBob)}})
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "a review needing a rebase blocks the land",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R1", "feat", 1, qAlice)
				rv.NeedsRebase = true
				return qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{rv}})
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "uncovered commits on the viewer's branch, not on others'",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo())
				st.Facts.Uncovered = map[string]uncoveredFacts{
					"mine":   {Segment: views.UncoveredCommitSegment{BranchName: "mine", CommitCount: 3}, TipAt: queueNow.Add(-time.Hour), AuthorULID: qAlice},
					"theirs": {Segment: views.UncoveredCommitSegment{BranchName: "theirs", CommitCount: 1}, TipAt: queueNow, AuthorULID: qBob},
				}
				return st
			},
			wantQueue: []string{"uncovered|3 commits on mine|pushed, not in a review|Create review|/alice/site/branches/mine/uncovered"},
		},
		{
			name:   "one author-side card per branch: land wins over uncovered",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st.Facts.Uncovered = map[string]uncoveredFacts{
					"feat": {Segment: views.UncoveredCommitSegment{BranchName: "feat", CommitCount: 1}, AuthorULID: qAlice},
				}
				return st
			},
			wantQueue:  []string{"land|title R1|0 of 1 approved|Land stack|/alice/site/reviews/R1"},
			wantStatus: []string{"ready"},
		},
		{
			name:   "uncovered commits above a stack still waiting on CI",
			viewer: alice,
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}})
				st = requireBuild(st)
				st.Facts.Uncovered = map[string]uncoveredFacts{
					"feat": {Segment: views.UncoveredCommitSegment{BranchName: "feat", CommitCount: 1}, AuthorULID: qAlice},
				}
				return st
			},
			wantQueue:  []string{"uncovered|1 commit on feat|pushed, not in a review|Create review|/alice/site/branches/feat/uncovered"},
			wantStatus: []string{"review"},
		},
		{
			name:   "review requested from the viewer",
			viewer: alice,
			state: func() dashboardRepoState {
				r1 := qreview("R5", "bobs", 1, qBob)
				r1.ReviewerULIDs = []string{qAlice}
				r2 := qreview("R6", "bobs", 2, qBob)
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{r1, r2}})
				st.LGTM["R6"] = map[string]projection.LGTM{qCarol: qactive(1)}
				return st
			},
			wantQueue:  []string{"requested|title R5|from bob · 0 of 2 approved|Review R5|/alice/site/reviews/R5"},
			wantStatus: []string{"you"},
		},
		{
			name:   "review requested from a group the viewer is in",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R5", "bobs", 1, qBob)
				rv.ReviewerGroups = []string{"owners"}
				return qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
			},
			wantQueue:  []string{"requested|title R5|from bob · 0 of 1 approved|Review R5|/alice/site/reviews/R5"},
			wantStatus: []string{"you"},
		},
		{
			name:   "a group request a member met waits on no one",
			viewer: alice,
			state: func() dashboardRepoState {
				rec := qrepo()
				rec.OwnerCollabs = []string{qCarol}
				rv := qreview("R5", "bobs", 1, qBob)
				rv.ReviewerGroups = []string{"owners"}
				st := qstate(rec, stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
				st.LGTM["R5"] = map[string]projection.LGTM{qCarol: qactive(1)}
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"ready"},
		},
		{
			name:   "a reviewer added by handle (as gs review reviewers stores it)",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R5", "bobs", 1, qBob)
				rv.ReviewerULIDs = []string{"Alice"}
				return qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
			},
			wantQueue:  []string{"requested|title R5|from bob · 0 of 1 approved|Review R5|/alice/site/reviews/R5"},
			wantStatus: []string{"you"},
		},
		{
			name:   "no request once the viewer approved",
			viewer: alice,
			state: func() dashboardRepoState {
				r1 := qreview("R5", "bobs", 1, qBob)
				r1.ReviewerULIDs = []string{qAlice}
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{r1}})
				st.LGTM["R5"] = map[string]projection.LGTM{qAlice: qactive(1)}
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"ready"},
		},
		{
			name:   "revised since the viewer's LGTM (sticky reset)",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R7", "bobs", 1, qBob, qps("R7", 1, store.PatchsetKindInitial, 3*time.Hour), qps("R7", 2, store.PatchsetKindForcePush, time.Hour))
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
				st.LGTM["R7"] = map[string]projection.LGTM{qAlice: {Status: "withdrawn", GrantedAtPatchset: 1, ClientKind: "system"}}
				return st
			},
			wantQueue:  []string{"updated|title R7|patchset 2, you approved 1|Re-review R7|/alice/site/reviews/R7"},
			wantStatus: []string{"you"},
		},
		{
			name:   "rebase-only patchsets keep an LGTM current",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R7", "bobs", 1, qBob, qps("R7", 1, store.PatchsetKindInitial, 3*time.Hour), qps("R7", 2, store.PatchsetKindRebase, time.Hour))
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
				st.LGTM["R7"] = map[string]projection.LGTM{qAlice: qactive(1)}
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"ready"},
		},
		{
			name:   "an LGTM the viewer withdrew themselves is not re-requested",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R7", "bobs", 1, qBob, qps("R7", 1, store.PatchsetKindInitial, 3*time.Hour), qps("R7", 2, store.PatchsetKindForcePush, 2*time.Hour))
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
				st.LGTM["R7"] = map[string]projection.LGTM{qAlice: {Status: "withdrawn", GrantedAtPatchset: 1, ClientKind: "cli"}}
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "unreviewed for a day in a repo the viewer owns",
			viewer: alice,
			state: func() dashboardRepoState {
				old := qreview("R8", "bobs", 1, qBob, qps("R8", 1, store.PatchsetKindInitial, 50*time.Hour))
				fresh := qreview("R9", "bobs", 2, qBob, qps("R9", 1, store.PatchsetKindInitial, 2*time.Hour))
				return qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{old, fresh}})
			},
			wantQueue:  []string{"unreviewed|title R8|by bob · no LGTM in 2d|Review R8|/alice/site/reviews/R8"},
			wantStatus: []string{"you"},
		},
		{
			name:   "no unreviewed nudge when the policy needs no LGTM",
			viewer: alice,
			state: func() dashboardRepoState {
				old := qreview("R8", "bobs", 1, qBob, qps("R8", 1, store.PatchsetKindInitial, 50*time.Hour))
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{old}})
				st.Facts.Landing = nil // the default policy: no LGTM needed
				return st
			},
			wantQueue:  nil,
			wantStatus: []string{"ready"},
		},
		{
			name:   "a writer does not get the owner's unreviewed nudges",
			viewer: bob,
			state: func() dashboardRepoState {
				old := qreview("R8", "carols", 1, qCarol, qps("R8", 1, store.PatchsetKindInitial, 50*time.Hour))
				return qstate(qrepo(), stackFacts{Branch: "carols", Reviews: []*store.Review{old}})
			},
			wantQueue:  nil,
			wantStatus: []string{"review"},
		},
		{
			name:   "a review appears once, under its highest reason",
			viewer: alice,
			state: func() dashboardRepoState {
				rv := qreview("R7", "bobs", 1, qBob, qps("R7", 1, store.PatchsetKindInitial, 72*time.Hour), qps("R7", 2, store.PatchsetKindForcePush, 30*time.Hour))
				rv.ReviewerULIDs = []string{qAlice}
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{rv}})
				st.LGTM["R7"] = map[string]projection.LGTM{qAlice: {Status: "withdrawn", GrantedAtPatchset: 1, ClientKind: "system"}}
				return st
			},
			wantQueue:  []string{"requested|title R7|from bob · 0 of 1 approved|Review R7|/alice/site/reviews/R7"},
			wantStatus: []string{"you"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			items, stacks := evaluateDashboardRepo(tt.viewer, tt.state(), qhandle, queueNow)
			got := renderQueue(items)
			if strings.Join(got, "\n") != strings.Join(tt.wantQueue, "\n") {
				t.Errorf("queue:\n  got  %q\n  want %q", got, tt.wantQueue)
			}
			var statuses []string
			for _, s := range stacks {
				statuses = append(statuses, s.Status)
			}
			if strings.Join(statuses, ",") != strings.Join(tt.wantStatus, ",") {
				t.Errorf("stack statuses = %v; want %v", statuses, tt.wantStatus)
			}
		})
	}
}

// TestDashboardStackLinksOpenFirstReviewNeedingAttention pins that a stack's
// chip and queue card open a review page, never the branch page: the lowest
// review that waits on the viewer, lacks an LGTM, or (top only) fails CI,
// else the bottom review. The rule is the repo home's StackEntryReview.
func TestDashboardStackLinksOpenFirstReviewNeedingAttention(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	for _, tt := range []struct {
		name      string
		state     func() dashboardRepoState
		wantURL   string // the stack chip's link
		wantTitle string // the author-side queue card's title link, "" for none
	}{
		{
			name: "first review without an LGTM",
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice), qreview("R3", "feat", 3, qAlice),
				}})
				st.LGTM["R1"] = map[string]projection.LGTM{qBob: qactive(1)}
				return st
			},
			wantURL:   "/alice/site/reviews/R2",
			wantTitle: "/alice/site/reviews/R2",
		},
		{
			name: "approved stack with a failing top opens the top",
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice),
				}})
				st.LGTM["R1"] = map[string]projection.LGTM{qBob: qactive(1)}
				st.LGTM["R2"] = map[string]projection.LGTM{qBob: qactive(1)}
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("lint")}) // stale: ignored
				st.Checks["R2-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("lint")})
				return st
			},
			wantURL:   "/alice/site/reviews/R2",
			wantTitle: "/alice/site/reviews/R2",
		},
		{
			name: "nothing needs attention: the bottom review",
			state: func() dashboardRepoState {
				st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{
					qreview("R1", "feat", 1, qAlice), qreview("R2", "feat", 2, qAlice),
				}})
				st.LGTM["R1"] = map[string]projection.LGTM{qBob: qactive(1)}
				st.LGTM["R2"] = map[string]projection.LGTM{qBob: qactive(1)}
				st.Checks["R1-tip-1"] = githubinbound.Neutral([]githubinbound.Check{qfailure("lint")}) // stale: ignored
				return st
			},
			wantURL:   "/alice/site/reviews/R1",
			wantTitle: "/alice/site/reviews/R1",
		},
		{
			name: "an approved review changed since the viewer's LGTM needs them",
			state: func() dashboardRepoState {
				r1 := qreview("R1", "bobs", 1, qBob)
				r2 := qreview("R2", "bobs", 2, qBob, qps("R2", 1, store.PatchsetKindInitial, 3*time.Hour), qps("R2", 2, store.PatchsetKindForcePush, time.Hour))
				r3 := qreview("R3", "bobs", 3, qBob)
				st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{r1, r2, r3}})
				st.LGTM["R1"] = map[string]projection.LGTM{qAlice: qactive(1)}
				st.LGTM["R2"] = map[string]projection.LGTM{qAlice: qactive(1)}
				return st
			},
			wantURL: "/alice/site/reviews/R2",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			items, stacks := evaluateDashboardRepo(alice, tt.state(), qhandle, queueNow)
			if len(stacks) != 1 || stacks[0].URL != tt.wantURL {
				t.Fatalf("stacks = %+v; want one opening %s", stacks, tt.wantURL)
			}
			title := ""
			for _, it := range items {
				if it.Reason == reasonLand || it.Reason == reasonFail {
					title = it.TitleURL
				}
			}
			if title != tt.wantTitle {
				t.Errorf("queue card title link = %q; want %q", title, tt.wantTitle)
			}
		})
	}
}

func TestSortQueueByPriorityThenRecency(t *testing.T) {
	t.Parallel()
	rec := qrepo()
	items := []queueItem{
		{Reason: reasonRequested, At: queueNow.Add(-time.Hour), Repo: rec, Title: "req old"},
		{Reason: reasonUncovered, At: queueNow.Add(-5 * time.Hour), Repo: rec, Title: "uncovered"},
		{Reason: reasonRequested, At: queueNow, Repo: rec, Title: "req new"},
		{Reason: reasonLand, At: queueNow.Add(-72 * time.Hour), Repo: rec, Title: "land"},
		{Reason: reasonUnreviewed, At: queueNow, Repo: rec, Title: "unreviewed"},
	}
	sortQueue(items)
	var got []string
	for _, it := range items {
		got = append(got, it.Title)
	}
	if want := "land,uncovered,req new,req old,unreviewed"; strings.Join(got, ",") != want {
		t.Errorf("order = %v; want %s", got, want)
	}
}

// TestDashboardHomeRepos: the viewer works in what they can read in their
// own and their orgs' namespaces plus what grants them a role elsewhere;
// strangers' public repos and private repos with no grant stay out, and a
// site admin's reach does not count.
func TestDashboardHomeRepos(t *testing.T) {
	t.Parallel()
	viewer := &users.User{ULID: qAlice, Handle: "alice", IsAdmin: true, OrgMemberships: map[string]string{"acme": registry.OrgRoleMember}}
	namespaces := []dashboardNamespace{{Handle: "alice", Scope: "mine"}, {Handle: "acme", Scope: "acme"}}
	all := []registry.Repo{
		{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: qBob, Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: qAlice, Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("bob", "granted"), Namespace: "bob", Name: "granted", OwnerULID: qBob, Visibility: registry.VisibilityPrivate, WriteCollabs: []string{qAlice}},
		{ID: repotest.ID("bob", "public"), Namespace: "bob", Name: "public", OwnerULID: qBob, Visibility: registry.VisibilityPublic},
		{ID: repotest.ID("carol", "private"), Namespace: "carol", Name: "private", OwnerULID: qCarol, Visibility: registry.VisibilityPrivate},
	}
	var got []string
	for _, r := range dashboardHomeRepos(all, viewer, namespaces) {
		got = append(got, r.QualifiedName())
	}
	if want := "acme/api,alice/site,bob/granted"; strings.Join(got, ",") != want {
		t.Errorf("home repos = %v; want %s (no strangers' public repos, no admin reach)", got, want)
	}
}

// TestDashboardWorkRepos: the viewer's repo table, pins and event stream
// read one list (dashboardWorkRepos): their namespaces' repos, the ones
// granted to them elsewhere, and the public ones they contribute to; a
// private repo with no grant stays out. So a live Repositories row, a
// granted one included, hears its checks with no list of its own.
func TestDashboardWorkRepos(t *testing.T) {
	t.Parallel()
	viewer := &users.User{ULID: qAlice, Handle: "alice", IsAdmin: true, OrgMemberships: map[string]string{"acme": registry.OrgRoleMember}}
	namespaces := []dashboardNamespace{{Handle: "alice", Scope: "mine"}, {Handle: "acme", Scope: "acme"}}
	all := []registry.Repo{
		{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: qBob, Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: qAlice, Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("bob", "granted"), Namespace: "bob", Name: "granted", OwnerULID: qBob, Visibility: registry.VisibilityPrivate, WriteCollabs: []string{qAlice}},
		{ID: repotest.ID("bob", "lane"), Namespace: "bob", Name: "lane", OwnerULID: qBob, Visibility: registry.VisibilityPublic},
		{ID: repotest.ID("carol", "private"), Namespace: "carol", Name: "private", OwnerULID: qCarol, Visibility: registry.VisibilityPrivate},
	}
	var got []string
	for _, r := range dashboardWorkRepos(all, viewer, namespaces, []registry.Repo{all[3]}) {
		got = append(got, r.QualifiedName())
	}
	if want := "acme/api,alice/site,bob/granted,bob/lane"; strings.Join(got, ",") != want {
		t.Errorf("work repos = %v; want %s", got, want)
	}
}

// TestByLastPushPutsTheTableTopFirst: the stream's cap keeps the head of
// its list, so the list leads with the repos the Repositories table shows
// first by default, newest push first, with unknown push times last.
func TestByLastPushPutsTheTableTopFirst(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repos := []registry.Repo{
		{Namespace: "a", Name: "old"},
		{Namespace: "b", Name: "nofacts"},
		{Namespace: "c", Name: "newest"},
		{Namespace: "d", Name: "never"},
		{Namespace: "e", Name: "mid"},
		{Namespace: "f", Name: "tied"},
	}
	facts := map[string]*repoFacts{
		"a/old":    {LastPush: now.Add(-3 * time.Hour)},
		"c/newest": {LastPush: now.Add(-time.Minute)},
		"d/never":  {},
		"e/mid":    {LastPush: now.Add(-time.Hour)},
		"f/tied":   {LastPush: now.Add(-time.Hour)},
	}
	var got []string
	for _, r := range byLastPush(repos, facts) {
		got = append(got, r.QualifiedName())
	}
	if want := "c/newest,e/mid,f/tied,a/old,b/nofacts,d/never"; strings.Join(got, ",") != want {
		t.Fatalf("order = %s; want %s", strings.Join(got, ","), want)
	}
}

// fakeQueueMutes is a read-only QueueMuteStore: muted repo ids by user.
type fakeQueueMutes map[string][]string

func (f fakeQueueMutes) List(_ context.Context, userULID string) ([]string, error) {
	return f[userULID], nil
}
func (fakeQueueMutes) Mute(context.Context, string, string) error   { return nil }
func (fakeQueueMutes) Unmute(context.Context, string, string) error { return nil }

// TestDashboardEvaluationReadsGit runs the queue over a real bare repo: a
// two-review stack with one commit pushed above it, owned by the viewer.
func TestDashboardEvaluationReadsGit(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "alice", "site")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	const author = "01HX0000000000000000000000" // the fixture's review author
	rec := registry.Repo{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: author, Visibility: registry.VisibilityPrivate}

	s := &Server{opts: Options{RepoRoot: root, Users: users.NewPostgresStore(dbtest.Open(t))}}
	facts, err := s.loadRepoFacts(context.Background(), &rec)
	if err != nil {
		t.Fatalf("loadRepoFacts: %v", err)
	}
	if len(facts.Stacks) != 1 || facts.Stacks[0].Branch != "stack" || len(facts.Stacks[0].Reviews) != 2 || facts.Stacks[0].Reviews[0].ReviewID != "R1" {
		t.Fatalf("stacks = %+v", facts.Stacks)
	}
	u := facts.Uncovered["stack"]
	if u.Segment.CommitCount != 1 || u.AuthorULID != author || u.TipAt.IsZero() {
		t.Fatalf("uncovered = %+v; want 1 commit by the stack author", u)
	}

	viewer := &users.User{ULID: author, Handle: "alice"}
	ev := s.evaluateDashboard(context.Background(), viewer, []registry.Repo{rec})
	// R2 meets the default policy (no LGTM needed) but nobody approved it,
	// so it does not count as approved. R1 records no base and main is
	// unborn, so its policy-file diff fails and reads as touching one, which
	// needs an owner's LGTM (display fails toward blocked).
	if got := renderQueue(ev.Queue); len(got) != 1 || !strings.HasPrefix(got[0], "land|wire greeting package|0 of 2 approved|Land stack|/alice/site/reviews/R2") {
		t.Errorf("queue = %q", got)
	}
	if st := ev.Stacks["alice/site"]; len(st) != 1 || st[0].Status != stackStatusReady {
		t.Errorf("stacks = %+v", st)
	}

	// Muted by the viewer, the repo keeps its stacks and leaves the queue,
	// and its stack is not one of theirs waiting on a review either.
	s.opts.QueueMutes = fakeQueueMutes{author: {rec.ID}}
	ev = s.evaluateDashboard(context.Background(), viewer, []registry.Repo{rec})
	if len(ev.Queue) != 0 || len(ev.Stacks["alice/site"]) != 1 {
		t.Errorf("muted: queue = %q, stacks = %+v; want no queue and the stack", renderQueue(ev.Queue), ev.Stacks)
	}
	for _, e := range dashboardReviewEntries(author, ev.Queue, ev.Stacks, nil, []registry.Repo{rec}) {
		for filter, want := range map[string]bool{
			views.DashboardReviewsNeedsYou: false, views.DashboardReviewsWaiting: false,
			views.DashboardReviewsMine: true, views.DashboardReviewsOpen: true,
		} {
			if got := matchesReviewFilter(e, filter); got != want {
				t.Errorf("muted stack under %q = %v; want %v", filter, got, want)
			}
		}
	}
	other := &users.User{ULID: qBob, Handle: "bob"}
	if got := s.queueMutedRepos(context.Background(), other); len(got) != 0 {
		t.Errorf("another viewer's mutes = %v; want none", got)
	}

	// Archived, the same repo's open stacks are frozen, not outstanding:
	// nothing in the queue and no stack chips.
	rec.ArchivedAt = "2026-12-19T00:00:00Z"
	if ev := s.evaluateDashboard(context.Background(), viewer, []registry.Repo{rec}); len(ev.Queue) != 0 || len(ev.Stacks) != 0 {
		t.Errorf("archived: queue = %q, stacks = %+v; want neither", renderQueue(ev.Queue), ev.Stacks)
	}
}

func TestDashboardStackChips(t *testing.T) {
	t.Parallel()
	stacks := []stackView{
		{Branch: "b1", Title: "billing: seats", URL: "/a/r/reviews/R1", Status: stackStatusNeedsYou, Reviews: 3, Approved: 2, LGTMd: 1},
		{Branch: "b2", Title: "b2", URL: "/a/r/reviews/R4", Status: stackStatusFailing, Reviews: 1},
		{Branch: "b3", Title: "b3", URL: "/a/r/reviews/R6", Status: stackStatusReady, Reviews: 2, Approved: 2},
	}
	list := views.DashboardRepoList{Rows: []views.DashboardRepoRow{
		{Namespace: "a", Name: "r", URL: "/a/r"},
		{Namespace: "a", Name: "quiet", URL: "/a/quiet"},
	}}
	attachDashboardStackChips(context.Background(), &list, dashboardEvaluation{Stacks: map[string][]stackView{"a/r": stacks}})
	row := list.Rows[0]
	if len(row.Stacks) != 2 || row.MoreStacks != 1 || row.MoreURL != "/a/r/stacks" {
		t.Fatalf("row = %+v; want 2 chips and +1 linking to the repo's stacks page", row)
	}
	if got := row.Stacks[0].Branch; got != "b1" {
		t.Errorf("chip label = %q; want the branch name", got)
	}
	if got := row.Stacks[0].Tooltip; got != "billing: seats · needs your review · 1 of 3 approved · b1" {
		t.Errorf("tooltip = %q", got)
	}
	if row.Stacks[1].Status != stackStatusFailing {
		t.Errorf("second chip = %+v", row.Stacks[1])
	}
	if quiet := list.Rows[1]; len(quiet.Stacks) != 0 || quiet.MoreStacks != 0 || quiet.MoreURL != "" {
		t.Errorf("repo without stacks = %+v", quiet)
	}
}

// TestEvaluateDashboardRepoReadyOnly pins the ready line on the dashboard:
// someone else's stack shows only its ready reviews, so a requested
// reviewer's card waits until the review is ready, and the author sees
// their own stack whole.
func TestEvaluateDashboardRepoReadyOnly(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	bob := &users.User{ULID: qBob, Handle: "bob"}
	state := func(line string) dashboardRepoState {
		r1 := qreview("R5", "bobs", 1, qBob)
		r1.ReviewerULIDs = []string{qAlice}
		r2 := qreview("R6", "bobs", 2, qBob)
		r2.ReviewerULIDs = []string{qAlice}
		st := qstate(qrepo(), stackFacts{Branch: "bobs", Reviews: []*store.Review{r1, r2}, ReadyLine: line})
		st.ReadyOnly = true
		return st
	}

	if items, stacks := evaluateDashboardRepo(alice, state(""), qhandle, queueNow); len(items) != 0 || len(stacks) != 0 {
		t.Errorf("nothing ready: alice sees %q and %d stacks; want nothing", renderQueue(items), len(stacks))
	}
	items, stacks := evaluateDashboardRepo(alice, state("R5"), qhandle, queueNow)
	if got := renderQueue(items); len(got) != 1 || !strings.HasPrefix(got[0], "requested|title R5|") {
		t.Errorf("R5 ready: alice's queue = %q; want R5 requested", got)
	}
	if len(stacks) != 1 {
		t.Errorf("R5 ready: alice sees %d stacks; want 1", len(stacks))
	}
	if _, stacks := evaluateDashboardRepo(bob, state(""), qhandle, queueNow); len(stacks) != 1 {
		t.Errorf("bob's own stack with nothing ready: %d stacks; want 1", len(stacks))
	}
	whole := state("")
	whole.ReadyOnly = false
	if items, _ := evaluateDashboardRepo(alice, whole, qhandle, queueNow); len(items) == 0 {
		t.Error("ReadyOnly off: alice's queue is empty; want the stack whole")
	}
}
