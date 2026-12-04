package reviewclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// laneTop is the open top review R2 of eve's lane at tip "t2", its required
// checks missing.
func laneTop(caps CICapabilities) *ReviewCI {
	return &ReviewCI{
		ReviewID: "R2", BranchName: "@01EVE/fix", Status: "open", Capabilities: caps,
		Patchsets: []Patchset{{Num: 1, TipSHA: "t1"}, {Num: 2, TipSHA: "t2"}},
		Checks: &struct {
			State string `json:"state"`
		}{"missing"},
		Manifest: &manifest.Manifest{Reviews: []manifest.ManifestRow{{ReviewID: "R1"}, {ReviewID: "R2"}}},
	}
}

func TestLaneCI(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ci    func() *ReviewCI
		state LaneCIState
	}{
		{"maintainer may approve", func() *ReviewCI { return laneTop(CICapabilities{CanWrite: true, CanApproveCI: true}) }, LaneCINeedsApproval},
		{"contributor waits", func() *ReviewCI { return laneTop(CICapabilities{}) }, LaneCIWaiting},
		{"approved on the latest tip", func() *ReviewCI {
			return laneTop(CICapabilities{CIApproval: &CIApproval{By: "bob", Tip: "t2", Patchset: 2}})
		}, LaneCIApproved},
		{"approved on an older patchset", func() *ReviewCI {
			return laneTop(CICapabilities{CIApproval: &CIApproval{By: "bob", Tip: "t1", Patchset: 1}})
		}, LaneCIWaiting},
		{"approval withdrawn", func() *ReviewCI {
			return laneTop(CICapabilities{CIApproval: &CIApproval{By: "bob", Tip: "t2", Patchset: 2, CancelledBy: "carol"}})
		}, LaneCIWaiting},
		{"checks ran", func() *ReviewCI {
			ci := laneTop(CICapabilities{})
			ci.Checks.State = "success"
			return ci
		}, LaneCINone},
		{"a maintainer on a repo with no CI to run", func() *ReviewCI { return laneTop(CICapabilities{CanWrite: true}) }, LaneCINone},
		{"not the top", func() *ReviewCI {
			ci := laneTop(CICapabilities{})
			ci.ReviewID = "R1"
			return ci
		}, LaneCINone},
		{"an owner branch", func() *ReviewCI {
			ci := laneTop(CICapabilities{})
			ci.BranchName = "fix"
			return ci
		}, LaneCINone},
		{"landed", func() *ReviewCI {
			ci := laneTop(CICapabilities{})
			ci.Status = "landed"
			return ci
		}, LaneCINone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ci().LaneCI(); got != tc.state {
				t.Errorf("LaneCI = %q; want %q", got, tc.state)
			}
		})
	}
}

func TestFetchReviewCI(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/ns/repo/reviews/R2" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"review_id":"R2","branch_name":"@01EVE/fix","status":"open",
			"patchsets":[{"num":1,"tip_sha":"t1"}],"checks":{"state":"missing"},
			"manifest":{"branch":"fix","reviews":[{"review_id":"R2","tip_sha":"t1"}]},
			"capabilities":{"can_write":true,"can_approve_ci":true,
				"ci_files":[{"path":".github/workflows/ci.yml","added":3,"removed":0}]}}`))
	}))
	defer ts.Close()
	ci, err := FetchReviewCI(context.Background(), New(&config.Config{Server: ts.URL}), "ns/repo", "R2")
	if err != nil {
		t.Fatal(err)
	}
	if ci.LaneCI() != LaneCINeedsApproval || len(ci.Capabilities.CIFiles) != 1 || ci.Capabilities.CIFiles[0].Added != 3 {
		t.Errorf("ReviewCI = %+v", ci)
	}
}
