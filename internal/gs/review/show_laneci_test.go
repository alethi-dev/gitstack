package review

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// laneAggregate is the open top review R7 of eve's lane at patchset 3,
// its checks missing.
func laneAggregate(caps reviewclient.CICapabilities) *aggregateView {
	return &aggregateView{
		ReviewID: "R7", BranchName: "@01EVE/fix", Status: "open", Capabilities: caps,
		Patchsets: []aggregatePatchset{{Num: 2, TipSHA: "3f9c2a1aaa"}, {Num: 3, TipSHA: "9e8d7c6bbb"}},
		Checks:    &aggregateChecks{State: "missing"},
		Manifest:  &manifest.Manifest{Reviews: []manifest.ManifestRow{{ReviewID: "R7"}}},
	}
}

func TestLaneCILine(t *testing.T) {
	older := &reviewclient.CIApproval{By: "bob", Tip: "3f9c2a1aaa", Patchset: 2}
	for _, tc := range []struct {
		name string
		agg  *aggregateView
		want string
	}{
		{"maintainer, CI files", laneAggregate(reviewclient.CICapabilities{CanWrite: true, CanApproveCI: true,
			CIFiles: []reviewclient.CIFile{{Path: ".github/workflows/ci.yml", Added: 3}}}),
			"ci: needs approval\n  changes the CI it runs:\n    .github/workflows/ci.yml  +3\n"},
		{"approved on an older patchset", laneAggregate(reviewclient.CICapabilities{CanWrite: true, CanApproveCI: true, CIApproval: older}),
			"ci: needs approval; approved by bob on patchset 2 (3f9c2a1), not on patchset 3\n"},
		{"contributor", laneAggregate(reviewclient.CICapabilities{}),
			"ci: waiting for a maintainer to approve it\n"},
		{"approved", laneAggregate(reviewclient.CICapabilities{CIApproval: &reviewclient.CIApproval{By: "bob", Tip: "9e8d7c6bbb", Patchset: 3}}),
			"ci: approved by bob on patchset 3 (9e8d7c6)\n"},
		{"withdrawn after the checks finished", func() *aggregateView {
			a := laneAggregate(reviewclient.CICapabilities{CanWrite: true,
				CIApproval: &reviewclient.CIApproval{By: "bob", Tip: "9e8d7c6bbb", Patchset: 3, CancelledBy: "carol"}})
			a.Checks.State = "failure"
			return a
		}(), "ci: approval by bob on patchset 3 (9e8d7c6) withdrawn by carol\n"},
		{"an owner branch", func() *aggregateView {
			a := laneAggregate(reviewclient.CICapabilities{})
			a.BranchName = "fix"
			return a
		}(), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := laneCILine(tc.agg); got != tc.want {
				t.Errorf("laneCILine:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}
