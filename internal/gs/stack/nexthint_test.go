package stack

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// Submitting a review lands every review below it, so the hint never
// suggests a submit above a review that is not approved: it names the
// review that needs the LGTM instead.
func TestNextHintStopsAtFirstUnapprovedReview(t *testing.T) {
	needsLGTM := approveHint("R4", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1, Summary: "needs an LGTM"})
	rows := []reviewRow{
		{ID: "R6", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		{ID: "R5", Tag: "review", ChecksState: "success", LGTMCount: fetched(0), OpenThreads: fetched(0)},
		{ID: "R4", Tag: "review", ChecksState: "success", LGTMCount: fetched(0), OpenThreads: fetched(0), ApproveHint: needsLGTM},
	}
	want := "ask a writer or owner to run gs review approve R4"
	if got := computeNextHint(rows, false, false); got != want {
		t.Fatalf("next = %q; want %q", got, want)
	}
}

// An approved review with open threads shows as draft, but it is approved
// and does not stop a land through it.
func TestNextHintLandsThroughApprovedReviewWithThreads(t *testing.T) {
	rows := []reviewRow{
		{ID: "R2", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		{ID: "R1", Tag: "draft", Approved: true, ChecksState: "missing", LGTMCount: fetched(1), OpenThreads: fetched(2)},
	}
	if got := computeNextHint(rows, false, false); got != "gs submit R2" {
		t.Fatalf("next = %q; want gs submit R2", got)
	}
}

// A review the viewer may not land (a writer looking at someone else's
// stack) is never suggested, nor is any review above it.
func TestNextHintSkipsReviewsTheViewerMayNotLand(t *testing.T) {
	no, yes := false, true
	for _, tt := range []struct {
		name string
		rows []reviewRow
		want string
	}{
		{"someone else's review", []reviewRow{
			{ID: "R1", Tag: "approved", MayLand: &no, ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}, ""},
		{"above someone else's review", []reviewRow{
			{ID: "R2", Tag: "approved", MayLand: &yes, ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
			{ID: "R1", Tag: "approved", MayLand: &no, ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}, ""},
		{"own review", []reviewRow{
			{ID: "R1", Tag: "approved", MayLand: &yes, ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}, "gs submit R1"},
		{"server too old to say", []reviewRow{
			{ID: "R1", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}, "gs submit R1"},
		{"checks missing, land would start them", []reviewRow{
			{ID: "R1", Tag: "approved", MayLand: &no, ChecksState: "missing", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}, "gs checks run R1"},
	} {
		dispatch := tt.rows[0].ChecksState == "missing"
		if got := computeNextHint(tt.rows, false, dispatch); got != tt.want {
			t.Errorf("%s: next = %q; want %q", tt.name, got, tt.want)
		}
	}
}

// approveHint says who can give what an unapproved review lacks, in the
// words a refused gs submit uses; nothing when no LGTM would approve it.
func TestApproveHint(t *testing.T) {
	for _, tt := range []struct {
		name string
		a    *reviewclient.Approval
		want string
	}{
		{"server without a verdict", nil, "ask a writer or owner to run gs review approve R3"},
		{"approved", &reviewclient.Approval{Approved: true}, ""},
		{"needs an LGTM", &reviewclient.Approval{BlockedBy: "no_lgtm"}, "ask a writer or owner to run gs review approve R3"},
		{"requested reviewers", &reviewclient.Approval{BlockedBy: "reviewers_pending", WaitingOn: []string{"dev2", "dev4"}}, "ask dev2, dev4 to run gs review approve R3"},
		{"owner's LGTM", &reviewclient.Approval{BlockedBy: "owners_approval_required"}, "ask a repo owner to run gs review approve R3"},
		{"no one else can approve it", &reviewclient.Approval{BlockedBy: "owners_approval_required", Unmeetable: true}, ""},
		{"the only owner's policy change", &reviewclient.Approval{BlockedBy: "owners_approval_required", SoleOwnerFix: true}, ""},
		{"blocked by policy", &reviewclient.Approval{BlockedBy: "policy_blocked"}, ""},
		{"pusher unknown", &reviewclient.Approval{BlockedBy: "no_lgtm", UnknownPusher: true}, ""},
	} {
		if got := approveHint("R3", tt.a); got != tt.want {
			t.Errorf("%s: approveHint = %q; want %q", tt.name, got, tt.want)
		}
	}
}

// CI runs on the branch head, so the lower reviews' own tips report no
// checks. Their "missing" must not hide what the head's checks say: a
// failure is the next thing to look at, and running checks are waited on,
// never started again.
func TestNextHintHeadChecksOutrankLowerMissing(t *testing.T) {
	rows := func(head string) []reviewRow {
		return []reviewRow{
			{ID: "R3", Tag: "approved", ChecksState: head, LGTMCount: fetched(1), OpenThreads: fetched(0)},
			{ID: "R2", Tag: "approved", ChecksState: "missing", LGTMCount: fetched(1), OpenThreads: fetched(0)},
			{ID: "R1", Tag: "approved", ChecksState: "missing", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		}
	}
	failed := "gs checks R3  (see what failed; fix and push, or gs checks rerun R3 if flaky)"
	for _, tt := range []struct {
		name     string
		head     string
		dispatch bool
		want     string
	}{
		{"failed, dispatch", "failure", true, failed},
		{"failed, no dispatch", "failure", false, failed},
		{"running, dispatch", "pending", true, "wait for checks"},
		{"running, no dispatch", "pending", false, "wait for checks"},
		{"not started, dispatch", "missing", true, "gs submit R3  (starts the checks, then lands)"},
	} {
		if got := computeNextHint(rows(tt.head), false, tt.dispatch); got != tt.want {
			t.Errorf("%s: next = %q; want %q", tt.name, got, tt.want)
		}
	}
}

// The only owner's change to the policy is theirs to land: once its checks
// pass the hint lands it, as it does an owner's land of a review no one
// else can approve, and it never asks for an LGTM no other owner could
// give.
func TestNextHintSoleOwnerLandsPolicyChange(t *testing.T) {
	sole := func(checks string) reviewRow {
		return reviewRow{ID: "R1", Tag: "review", SoleOwnerFix: true, ChecksState: checks, LGTMCount: fetched(0), OpenThreads: fetched(0)}
	}
	for _, tt := range []struct {
		name string
		rows []reviewRow
		want string
	}{
		{"checks pass", []reviewRow{sole("success")}, "gs submit R1  (as the only owner, lands without another owner's LGTM)"},
		{"under an approved review", []reviewRow{
			{ID: "R2", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)}, sole("success"),
		}, "gs submit R1  (as the only owner, lands without another owner's LGTM)"},
		{"checks running", []reviewRow{sole("pending")}, "wait for checks"},
	} {
		if got := computeNextHint(tt.rows, false, false); got != tt.want {
			t.Errorf("%s: next = %q; want %q", tt.name, got, tt.want)
		}
	}
}
