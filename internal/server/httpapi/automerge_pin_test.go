package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

const pinReviewer = "01HBBBBBBBBBBBBBBBBBBBBBBB"

// seedPinnedStack seeds tester/demo with an approved two-review stack on
// feat under a policy that needs one LGTM, whose LGTMs do not count until
// the test makes their giver a writer (mustAddRepoWriter): the automerge
// arm's own evaluation then cannot land it early. It returns the bare repo
// and each review's tip. withManifest also writes the branch manifest at
// those tips (a test that moves a tip first writes its own, once).
func seedPinnedStack(t *testing.T, srv *Server, withManifest bool) (bare string, tips map[string]string) {
	t.Helper()
	mustCreateRepo(t, srv, "tester", "demo")
	bare = registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	base = commitGitstackFile(t, bare, base, "policy.toml", "[approvals]\nmin_lgtms = 1\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	coverBranch(t, bare, "R2")
	tips = map[string]string{}
	for _, id := range []string{"R1", "R2"} {
		r, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatal(err)
		}
		tips[id] = r.Patchsets[len(r.Patchsets)-1].TipSHA
	}
	if withManifest {
		seedManifestBlob(t, bare, "feat", []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips["R1"]}, {ReviewID: "R2", TipSHA: tips["R2"]}}, nil)
	}
	return bare, tips
}

func armBody(tips map[string]string) string {
	b, _ := json.Marshal(map[string]any{"enabled": true, "expected_tips": tips})
	return string(b)
}

func automergeState(t *testing.T, am *automerge.Store) automerge.State {
	t.Helper()
	st, err := am.State(context.Background(), "tester", "demo", "feat")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Arming with tips that do not match the stack refuses stale_tip and leaves
// the flag off; with the stack's own tips it pins them, and the review
// detail reports the pin.
func TestAutomergeArmChecksExpectedTips(t *testing.T) {
	t.Parallel()
	ts, srv, _, am := newAutomergeServer(t)
	_, tips := seedPinnedStack(t, srv, true)
	url := "/api/v1/repos/tester/demo/reviews/R2/automerge"

	for name, body := range map[string]string{
		"moved":   armBody(map[string]string{"R1": tips["R1"], "R2": tips["R1"]}),
		"missing": armBody(map[string]string{"R1": tips["R1"]}),
	} {
		res := doAuthPOST(t, ts, url, body, "test-token")
		if res.StatusCode != 409 {
			t.Fatalf("%s: status %d, want 409", name, res.StatusCode)
		}
		if code := errCode(t, res); code != "stale_tip" {
			t.Fatalf("%s: code %q, want stale_tip", name, code)
		}
		if st := automergeState(t, am); st.Enabled {
			t.Fatalf("%s: a refused arm turned automerge on", name)
		}
	}
	res := doAuthPOST(t, ts, url, `{"enabled":true,"expected_tips":{"R1":"abc"}}`, "test-token")
	if res.StatusCode != 400 {
		t.Fatalf("short sha: status %d, want 400", res.StatusCode)
	}

	res = doAuthPOST(t, ts, url, armBody(tips), "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("arm: status %d, want 200", res.StatusCode)
	}
	var armed struct {
		Enabled      bool              `json:"enabled"`
		ExpectedTips map[string]string `json:"expected_tips"`
	}
	if err := json.NewDecoder(res.Body).Decode(&armed); err != nil || !armed.Enabled || armed.ExpectedTips["R2"] != tips["R2"] {
		t.Fatalf("arm response = %+v, %v", armed, err)
	}

	res = doAuthGET(t, ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	var detail struct {
		Automerge *automerge.State `json:"automerge"`
	}
	if err := json.NewDecoder(res.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Automerge == nil || !detail.Automerge.Enabled || detail.Automerge.ExpectedTips["R1"] != tips["R1"] ||
		detail.Automerge.ExpectedTips["R2"] != tips["R2"] || detail.Automerge.Disarm != nil {
		t.Fatalf("review detail automerge = %+v", detail.Automerge)
	}
}

// A pinned automerge lands the stack once it is eligible, at the tips it
// named.
func TestPinnedAutomergeLandsNamedTips(t *testing.T) {
	t.Parallel()
	ts, srv, _, am := newAutomergeServer(t)
	bare, tips := seedPinnedStack(t, srv, true)
	if res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/automerge", armBody(tips), "test-token"); res.StatusCode != 200 {
		t.Fatalf("arm: status %d", res.StatusCode)
	}
	mustAddRepoWriter(t, srv, "tester", "demo", pinReviewer)
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")

	assertStatus(t, bare, "R1", store.StatusLanded)
	assertStatus(t, bare, "R2", store.StatusLanded)
	if got, want := mustRevParse(t, bare, "refs/heads/main^{tree}"), mustRevParse(t, bare, tips["R2"]+"^{tree}"); got != want {
		t.Fatalf("main's tree %s, want R2's pinned tip's %s", got, want)
	}
	if st := automergeState(t, am); st.Disarm != nil {
		t.Fatalf("a land at the pinned tips recorded a disarm: %+v", st.Disarm)
	}
}

// A tip that moved without the server hearing of it (no ReviewsChanged
// event reached the flag) is still never landed: the automerge land refuses
// stale_tip under the repo lock, and that turns the flag off with why.
func TestPinnedAutomergeRefusesMovedTipAndDisarms(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	bare, tips := seedPinnedStack(t, srv, false)
	// Armed in the store, so no evaluation of the arm races the push below.
	if err := am.Set(context.Background(), "tester", "demo", "feat", true, tips, time.Now()); err != nil {
		t.Fatal(err)
	}
	// R2 gets a second patchset behind the flag's back.
	r2, version, err := storetest.LoadReview(context.Background(), bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	newTip := commitFile(t, bare, tips["R1"], "f2.txt", "pushed after arming\n")
	second := r2.Patchsets[0]
	second.Num, second.Kind, second.TipSHA = 2, "amend", newTip
	second.TipTreeSHA = mustRevParse(t, bare, newTip+"^{tree}")
	second.CommitSHAs = []string{newTip}
	r2.Patchsets = append(r2.Patchsets, second)
	if _, err := storetest.SaveReview(context.Background(), bare, r2, version); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", newTip)
	seedManifestBlob(t, bare, "feat", []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips["R1"]}, {ReviewID: "R2", TipSHA: newTip}}, nil)

	mustAddRepoWriter(t, srv, "tester", "demo", pinReviewer)
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	assertStatus(t, bare, "R1", store.StatusOpen)
	assertStatus(t, bare, "R2", store.StatusOpen)
	st := automergeState(t, am)
	if st.Enabled || st.Disarm == nil || st.Disarm.Code != automerge.DisarmTipMoved || st.Disarm.ReviewID != "R2" ||
		st.Disarm.ExpectedTip != tips["R2"] || st.Disarm.Tip != newTip || st.Disarm.Cause != "land_refused" {
		t.Fatalf("state = %+v (%+v); want disarmed by R2's move", st, st.Disarm)
	}
	// Off now, so the next pass lands nothing either.
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	assertStatus(t, bare, "R2", store.StatusOpen)
}

// The automerge land re-reads the flag under the repo lock: a pin set again
// after the pass read the old one refuses that pass.
func TestAutomergePinGateRefusesChangedPin(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	_, tips := seedPinnedStack(t, srv, true)
	rec, _ := srv.repos.Get(context.Background(), "tester", "demo")
	if err := am.Set(context.Background(), "tester", "demo", "feat", true, tips, time.Now()); err != nil {
		t.Fatal(err)
	}
	plan := gitserver.LandPlan{Branch: "feat", ExpectedTips: tips}
	if lerr := srv.automergePinGate(context.Background(), rec, nil, plan); lerr != nil {
		t.Fatalf("same pin: %+v", lerr)
	}
	for name, p := range map[string]map[string]string{
		"other pin": {"R1": tips["R1"], "R2": tips["R1"]},
		"no pin":    nil,
	} {
		plan.ExpectedTips = p
		if lerr := srv.automergePinGate(context.Background(), rec, nil, plan); lerr == nil || lerr.Code != "automerge_off" {
			t.Fatalf("%s: %+v, want automerge_off", name, lerr)
		}
	}
}
