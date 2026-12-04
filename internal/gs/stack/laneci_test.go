package stack

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// laneView is eve's lane @eve/fix with one review, R7, whose checks have
// not run, as ci says.
func laneView(ci *reviewclient.ReviewCI) view {
	v := view{Branch: "fix", Lane: "@eve/fix", HeadReviewID: "R7", Reviews: []reviewRow{{
		ID: "R7", Title: "fix: the bug", Tag: "review", Patch: 2, ChecksState: "missing",
		LGTMCount: fetched(0), OpenThreads: fetched(0),
	}}}
	applyLaneCI(&v.Reviews[0], ci)
	v.NextHint = computeNextHint(v.Reviews, false, true)
	if hint := laneCIHint(v.Reviews, v.Lane != "", false); hint != "" {
		v.NextHint = hint
	}
	return v
}

func laneReview(caps reviewclient.CICapabilities) *reviewclient.ReviewCI {
	return &reviewclient.ReviewCI{
		ReviewID: "R7", BranchName: "@01EVE/fix", Status: "open", Capabilities: caps,
		Patchsets: []reviewclient.Patchset{{Num: 1, TipSHA: "aaa1111"}, {Num: 2, TipSHA: "bbb2222"}},
		Checks: &struct {
			State string `json:"state"`
		}{"missing"},
		Manifest: &manifest.Manifest{Reviews: []manifest.ManifestRow{{ReviewID: "R7"}}},
	}
}

func TestStackShowsLaneCIApproval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ci       *reviewclient.ReviewCI
		metric   string
		nextHint string
	}{
		{"maintainer", laneReview(reviewclient.CICapabilities{CanWrite: true, CanApproveCI: true}),
			"needs CI approval", "next: gs review ci R7"},
		{"contributor", laneReview(reviewclient.CICapabilities{}),
			"needs CI approval", "next: wait for a maintainer to approve CI"},
		{"approved", laneReview(reviewclient.CICapabilities{CIApproval: &reviewclient.CIApproval{By: "bob", Tip: "bbb2222", Patchset: 2}}),
			"CI approved by bob", "next: wait for checks"},
		// A failed read leaves the row as the manifest says, and still
		// points at gs review ci, since the server refuses gs checks run on
		// a lane.
		{"no read", nil, "checks missing", "next: gs review ci R7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := renderStack(plain(), laneView(tc.ci))
			if !strings.Contains(out, tc.metric) {
				t.Errorf("row does not say %q:\n%s", tc.metric, out)
			}
			if tc.nextHint != "" && !strings.Contains(out, tc.nextHint+"\n") {
				t.Errorf("want %q:\n%s", tc.nextHint, out)
			}
			if tc.metric != "checks missing" && strings.Contains(out, "checks missing") {
				t.Errorf("row still says checks missing:\n%s", out)
			}
		})
	}
}

// A push to make comes before any CI approval.
func TestLaneCIHintYieldsToAPush(t *testing.T) {
	v := laneView(laneReview(reviewclient.CICapabilities{CanWrite: true, CanApproveCI: true}))
	if hint := laneCIHint(v.Reviews, true, true); hint != "" {
		t.Errorf("hint = %q with a push pending; want none", hint)
	}
}

// A native stack whose checks are missing keeps gs checks run.
func TestLaneCIHintLeavesNativeStacks(t *testing.T) {
	v := laneView(nil)
	v.Lane = ""
	v.NextHint = computeNextHint(v.Reviews, false, true)
	if hint := laneCIHint(v.Reviews, v.Lane != "", false); hint != "" {
		t.Errorf("hint = %q on a native stack; want none", hint)
	}
	if out := renderStack(plain(), v); !strings.Contains(out, "next: gs checks run R7\n") {
		t.Errorf("want next: gs checks run R7:\n%s", out)
	}
}

func TestStackJSONCarriesLaneCI(t *testing.T) {
	var buf bytes.Buffer
	v := laneView(laneReview(reviewclient.CICapabilities{CIApproval: &reviewclient.CIApproval{By: "bob", Tip: "aaa1111", Patchset: 1}}))
	if err := emit(render.New(&buf, render.Options{JSON: true}), v); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Reviews []struct {
			CI         string                   `json:"ci"`
			CIApproval *reviewclient.CIApproval `json:"ci_approval"`
		} `json:"reviews"`
		Next string `json:"next"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 1 || got.Reviews[0].CI != "waiting_on_maintainer" || got.Reviews[0].CIApproval == nil ||
		got.Reviews[0].CIApproval.Patchset != 1 || got.Next != "wait for a maintainer to approve CI" {
		t.Errorf("JSON = %s", buf.String())
	}
}
