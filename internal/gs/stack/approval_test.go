package stack

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestDeriveTagFollowsServerApproval(t *testing.T) {
	base := signals{ServerStatus: "open", OpenThreads: fetched(0), LGTMs: fetched(1)}
	withApproval := func(a *reviewclient.Approval) signals { s := base; s.Approval = a; return s }
	if got := deriveTag(withApproval(nil)); got != "approved" {
		t.Fatalf("old server, one LGTM = %q; want ready", got)
	}
	if got := deriveTag(withApproval(&reviewclient.Approval{BlockedBy: "no_lgtm", LGTMs: 1, LGTMsNeeded: 2})); got != "review" {
		t.Fatalf("one of two LGTMs = %q; want review", got)
	}
	s := withApproval(&reviewclient.Approval{Approved: true})
	s.LGTMs = fetched(0)
	if got := deriveTag(s); got != "approved" {
		t.Fatalf("min_lgtms 0, approved with no LGTM = %q; want ready", got)
	}
}

func TestApprovalNoteAndMetric(t *testing.T) {
	for _, tt := range []struct {
		name string
		a    *reviewclient.Approval
		want string
	}{
		{"old server", nil, ""},
		{"approved", &reviewclient.Approval{Approved: true, LGTMs: 1, LGTMsNeeded: 1}, ""},
		{"default policy, no LGTM", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1, Summary: "needs an LGTM"}, ""},
		{"a requirement with a reason", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1, Rule: "src", Summary: "needs an LGTM (src)"}, "needs an LGTM (src)"},
		{"policy.star, a second requirement", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1,
			Summary: "needs an LGTM; needs an LGTM (agent change)"}, "needs an LGTM; needs an LGTM (agent change)"},
		{"policy.star, a human's LGTM", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1,
			Summary: "needs an LGTM (humans)"}, "needs an LGTM (humans)"},
		{"one of two", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMs: 1, LGTMsNeeded: 2, Summary: "needs 1 more LGTM (1 of 2)"}, "needs 1 more LGTM (1 of 2)"},
		{"waiting", &reviewclient.Approval{BlockedBy: "reviewers_pending", LGTMs: 1, LGTMsNeeded: 1, WaitingOn: []string{"dev2"}, Summary: "waiting on dev2"}, "waiting on dev2"},
		{"pull request pusher unknown", &reviewclient.Approval{BlockedBy: "no_lgtm", LGTMsNeeded: 1, Unmeetable: true, UnknownPusher: true,
			Summary: "no LGTM counts: GitStack can't tell who pushed to its pull request"}, "no LGTM counts: GitStack can't tell who pushed to its pull request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := approvalNote(tt.a); got != tt.want {
				t.Fatalf("approvalNote = %q; want %q", got, tt.want)
			}
		})
	}
	row := reviewRow{ID: "R3", Title: "t", Tag: "review", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0), Approval: "needs 1 more LGTM (1 of 2)"}
	out := renderStack(plain(), view{Branch: "feat", HeadReviewID: "R3", Reviews: []reviewRow{row}})
	if !strings.Contains(out, "needs 1 more LGTM (1 of 2)") || strings.Contains(out, "LGTM 1") {
		t.Fatalf("stack row does not say what is missing:\n%s", out)
	}
}

// Every viewer reads the same requirement on the row. The owner who wrote a
// review no one else can approve is told how to land it themselves, and so
// is a repo's only owner whose change to its policy no other owner could
// approve; a writer, or an owner whose review someone else could approve,
// is not.
func TestStackOwnerLandsUnmeetableReview(t *testing.T) {
	needs := reviewclient.Approval{BlockedBy: "owners_approval_required", OwnerLGTMNeeded: true, Summary: "needs an owner's LGTM", Unmeetable: true}
	owner := needs
	owner.OwnerBypass = true
	meetable := owner
	meetable.Unmeetable = false
	soleOwner := needs
	soleOwner.SoleOwnerFix = true
	for _, tt := range []struct {
		name   string
		a      reviewclient.Approval
		checks string
		hint   string
	}{
		{"writer", needs, "", ""},
		{"owner, no one else can approve", owner, "", "gs submit R7  (as owner, lands without the approval)"},
		{"owner, checks running", owner, "pending", "wait for checks"},
		{"owner, another owner can approve", meetable, "", ""},
		{"the only owner's policy change", soleOwner, "", "gs submit R7  (as the only owner, lands without another owner's LGTM)"},
		{"the only owner's policy change, checks running", soleOwner, "pending", "wait for checks"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := tt.a
			tag := deriveTag(signals{ServerStatus: "open", OpenThreads: fetched(0), LGTMs: fetched(0), Approval: &a})
			row := reviewRow{ID: "R7", Title: "policy", Tag: tag, Patch: 1, LGTMCount: fetched(0), OpenThreads: fetched(0),
				ChecksState: tt.checks, Approval: approvalNote(&a), OwnerLand: ownerLands(&a), SoleOwnerFix: a.SoleOwnerFix}
			if row.Tag != "review" || row.Approval != "needs an owner's LGTM" {
				t.Fatalf("row = %q %q; want review, needs an owner's LGTM", row.Tag, row.Approval)
			}
			if got := computeNextHint([]reviewRow{row}, false, false); got != tt.hint {
				t.Fatalf("next = %q; want %q", got, tt.hint)
			}
		})
	}
}
