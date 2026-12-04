package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// expectedTipsStack seeds tester/demo with a two-review stack on feat:
// R1 adds a.txt, R2 adds b.txt on top of it. R2 has two patchsets, so
// oldTip2 is the tip a client that read the stack before the second push
// holds, and tip2 the one the land would merge.
type expectedTipsStack struct {
	ts                         *httptest.Server
	bare, main                 string
	tip1, oldTip2, tip2        string
	r1URL, r2URL, landStackURL string
}

func seedExpectedTipsStack(t *testing.T) expectedTipsStack {
	t.Helper()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip1 := commitFile(t, bare, base, "a.txt", "a\n")
	oldTip2 := commitFile(t, bare, tip1, "b.txt", "b\n")
	tip2 := commitFile(t, bare, tip1, "b.txt", "b, pushed again\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip1)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, tip1, oldTip2)
	second := r2.Patchsets[0]
	second.Num, second.Kind, second.TipSHA = 2, "amend", tip2
	second.TipTreeSHA = mustRevParse(t, bare, tip2+"^{tree}")
	second.CommitSHAs = []string{tip2}
	r2.Patchsets = append(r2.Patchsets, second)
	for _, r := range []*store.Review{r1, r2} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip2)
	seedManifestBlob(t, bare, "feat", []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip1}, {ReviewID: "R2", TipSHA: tip2}}, nil)
	api := ts.URL + "/api/v1/repos/tester/demo/reviews/"
	return expectedTipsStack{ts: ts, bare: bare, main: base, tip1: tip1, oldTip2: oldTip2, tip2: tip2,
		r1URL: api + "R1/land", r2URL: api + "R2/land", landStackURL: api + "land_stack"}
}

// postExpectedTips posts body to url and decodes the error envelope.
func postExpectedTips(t *testing.T, url, body string) (status int, code string, details map[string]any) {
	t.Helper()
	res := authedPost(t, url, body)
	defer res.Body.Close()
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if res.StatusCode != 200 {
		if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
			t.Fatalf("decode %d body: %v", res.StatusCode, err)
		}
	}
	return res.StatusCode, env.Error.Code, env.Error.Details
}

func tipsBody(extra string, tips map[string]string) string {
	b, _ := json.Marshal(tips)
	if extra != "" {
		extra += ","
	}
	return "{" + extra + `"expected_tips":` + string(b) + "}"
}

// assertNothingLanded checks a refused land left the stack open and main
// where it was.
func assertNothingLanded(t *testing.T, s expectedTipsStack) {
	t.Helper()
	assertStatus(t, s.bare, "R1", store.StatusOpen)
	assertStatus(t, s.bare, "R2", store.StatusOpen)
	if got := mustRevParse(t, s.bare, "refs/heads/main"); got != s.main {
		t.Errorf("main moved to %s; want %s", got, s.main)
	}
}

// TestLandExpectedTipsRefusesMovedReview: a client that read R2 before its
// second push names the old tip, so the land refuses rather than merge
// commits the client never showed.
func TestLandExpectedTipsRefusesMovedReview(t *testing.T) {
	t.Parallel()
	s := seedExpectedTipsStack(t)
	for _, tc := range []struct{ name, url, extra string }{
		{"land", s.r2URL, ""},
		{"land_stack", s.landStackURL, `"branch":"feat"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, code, details := postExpectedTips(t, tc.url, tipsBody(tc.extra, map[string]string{"R1": s.tip1, "R2": s.oldTip2}))
			if status != 409 || code != "stale_tip" {
				t.Fatalf("got %d %s; want 409 stale_tip", status, code)
			}
			if details["review_id"] != "R2" || details["tip"] != s.tip2 || details["expected_tip"] != s.oldTip2 {
				t.Errorf("details = %v; want review_id R2, tip %s, expected_tip %s", details, s.tip2, s.oldTip2)
			}
			assertNothingLanded(t, s)
		})
	}
}

// TestLandExpectedTipsRefusesUnnamedReview: every review the land merges
// must be named, so a review below the target the client left out (one
// it never saw) refuses the land.
func TestLandExpectedTipsRefusesUnnamedReview(t *testing.T) {
	t.Parallel()
	s := seedExpectedTipsStack(t)
	status, code, details := postExpectedTips(t, s.r2URL, tipsBody("", map[string]string{"R2": s.tip2}))
	if status != 409 || code != "stale_tip" || details["review_id"] != "R1" {
		t.Fatalf("got %d %s %v; want 409 stale_tip naming R1", status, code, details)
	}
	if _, ok := details["expected_tip"]; ok {
		t.Errorf("details carry expected_tip for a review the request did not name: %v", details)
	}
	assertNothingLanded(t, s)
	// An empty map names nothing, which is not the same as no field.
	if status, code, _ := postExpectedTips(t, s.landStackURL, `{"branch":"feat","expected_tips":{}}`); status != 409 || code != "stale_tip" {
		t.Fatalf("empty expected_tips: %d %s; want 409 stale_tip", status, code)
	}
	assertNothingLanded(t, s)
}

// TestLandExpectedTipsCurrentLands: tips that match land, and entries for
// reviews the land does not merge are ignored.
func TestLandExpectedTipsCurrentLands(t *testing.T) {
	t.Parallel()
	s := seedExpectedTipsStack(t)
	// R1's land merges R1 alone; the R2 entry is stale but not merged.
	if status, code, _ := postExpectedTips(t, s.r1URL, tipsBody("", map[string]string{"R1": s.tip1, "R2": s.oldTip2})); status != 200 {
		t.Fatalf("land R1: %d %s; want 200", status, code)
	}
	assertStatus(t, s.bare, "R1", store.StatusLanded)
	assertStatus(t, s.bare, "R2", store.StatusOpen)
}

// TestLandWithoutExpectedTipsLandsAsBefore: no expected_tips (absent or
// null) lands whatever the stack holds, as every land did before the field.
func TestLandWithoutExpectedTipsLandsAsBefore(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"branch":"feat"}`, `{"branch":"feat","expected_tips":null}`} {
		t.Run(body, func(t *testing.T) {
			s := seedExpectedTipsStack(t)
			if status, code, _ := postExpectedTips(t, s.landStackURL, body); status != 200 {
				t.Fatalf("land_stack: %d %s; want 200", status, code)
			}
			assertStatus(t, s.bare, "R1", store.StatusLanded)
			assertStatus(t, s.bare, "R2", store.StatusLanded)
			assertCommittedBlob(t, s.bare, "refs/heads/main", "b.txt", "b, pushed again\n")
		})
	}
}

// TestLandExpectedTipsMalformed: keys must be review ids and values full
// commit ids; a short id is refused rather than matched by prefix.
func TestLandExpectedTipsMalformed(t *testing.T) {
	t.Parallel()
	s := seedExpectedTipsStack(t)
	// A body that does not decode is refused, not landed without the guard.
	if status, code, _ := postExpectedTips(t, s.r2URL, `{"expected_tips":["R1"]}`); status != 400 || code != "bad_request" {
		t.Errorf("expected_tips as a list: got %d %s; want 400 bad_request", status, code)
	}
	for _, tips := range []map[string]string{
		{"R1": s.tip1[:12], "R2": s.tip2},
		{"r1": s.tip1, "R2": s.tip2},
		{"R1": strings.ToUpper(s.tip1), "R2": s.tip2},
	} {
		if status, code, _ := postExpectedTips(t, s.r2URL, tipsBody("", tips)); status != 400 || code != "bad_request" {
			t.Errorf("%v: got %d %s; want 400 bad_request", tips, status, code)
		}
	}
	assertNothingLanded(t, s)
}
