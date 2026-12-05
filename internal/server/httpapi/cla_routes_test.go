package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// claOf reads GET .../cla for R3's land as tok's user.
func (d laneDiscussion) claOf(t *testing.T, tok string) CLA {
	t.Helper()
	res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/cla?review=R3", tok)
	defer res.Body.Close()
	var out CLA
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// setCLA commits a policy.star that asks every review to sign CLA.md, with
// body, onto main.
func (d laneDiscussion) setCLA(t *testing.T, body string) {
	t.Helper()
	gittest.WriteCommits(t, d.fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "cla",
		Files: map[string]string{".gitstack/policy.star": star(`signed("CLA.md")`), "CLA.md": body}})
}

// A repo's CLA through the API: anyone reads it, a signed-in user agrees
// for their own account (so an agent with their token can), and an edit
// to the file asks again. A lane's review carries its owner's standing,
// and only the lane's owner may agree from it.
func TestCLAAgreeAPI(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	// eve pushed R3's patchsets: they are hers, so its land needs her
	// agreement.
	if err := storetest.Mutate(context.Background(), d.fx.Bare, "R3", func(r *store.Review) error {
		for i := range r.Patchsets {
			r.Patchsets[i].PushedByULID = d.eve.ULID
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := d.claOf(t, eveToken); got.Path != "" {
		t.Fatalf("no policy.star: GET = %+v", got)
	}
	if status, code := d.post(t, "/cla/agree", `{"review":"R3"}`, eveToken); status != http.StatusConflict || code != "no_cla" {
		t.Fatalf("agree with no CLA = %d %s; want 409 no_cla", status, code)
	}

	d.setCLA(t, "Version one.\n")
	before := d.claOf(t, eveToken)
	if before.Path != "CLA.md" || before.Blob == "" || before.Agreed || before.URL != "/acme/site/blob/main/CLA.md" {
		t.Fatalf("GET before agreeing = %+v", before)
	}
	lane := func(tok string) map[string]any {
		t.Helper()
		res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/reviews/R3", tok)
		defer res.Body.Close()
		var agg struct {
			CLA map[string]any `json:"cla"`
		}
		if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
			t.Fatal(err)
		}
		return agg.CLA
	}
	// Every viewer reads the CLA check, the land gate's own verdict: R3's
	// commits are authored as fixture@example.com, no one's account email,
	// which the gate refuses before it asks about the agreement. Only the
	// owner and a maintainer see which emails the gate would accept.
	mismatch := "a commit is authored as fixture@example.com, which isn't the contributor's or a maintainer's"
	if c := lane(eveToken); c == nil || c["agreed"] != false || c["can_agree"] != true || c["waiting"] != true ||
		c["state"] != "failing" || c["detail"] != mismatch {
		t.Fatalf("the lane owner's view of R3's CLA = %+v; want can_agree, waiting, the check failing on the author", c)
	}
	if c := lane(aliceToken); c == nil || c["can_agree"] == true || c["state"] != "failing" || c["detail"] != mismatch {
		t.Fatalf("a maintainer's view of R3's CLA = %+v; want no agree control, the check failing on the author", c)
	}
	if caps := d.view(t, "R3", aliceToken).Capabilities; caps.CanLand || caps.LandBlockedBy != "cla_author_mismatch" {
		t.Fatalf("a maintainer's land of R3 = %+v; want blocked by cla_author_mismatch", caps)
	}
	// Once the commits are eve's, what is left is her agreement.
	eve := d.eve
	eve.Email = "fixture@example.com"
	if err := d.srv.users.Update(t.Context(), eve); err != nil {
		t.Fatal(err)
	}
	if c := lane(aliceToken); c["state"] != "failing" || c["detail"] != "@eve hasn't agreed to CLA.md" || c["waiting"] != true {
		t.Fatalf("R3's CLA with eve's commits, before she agreed = %+v", c)
	}
	if caps := d.view(t, "R3", aliceToken).Capabilities; caps.CanLand || caps.LandBlockedBy != "cla_required" {
		t.Fatalf("a maintainer's land of R3 before eve agreed = %+v; want blocked by cla_required", caps)
	}
	if status, code := d.post(t, "/cla/agree", `{"review":"R3","blob":"0000000000000000000000000000000000000000"}`, eveToken); status != http.StatusConflict || code != "cla_changed" {
		t.Fatalf("agree to an old blob = %d %s; want 409 cla_changed", status, code)
	}
	if status, code := d.post(t, "/cla/agree", `{"review":"R3","blob":"`+before.Blob+`"}`, eveToken); status != http.StatusOK {
		t.Fatalf("agree = %d %s", status, code)
	}
	if got := d.claOf(t, eveToken); !got.Agreed {
		t.Fatalf("GET after agreeing = %+v", got)
	}
	if got := d.claOf(t, aliceToken); got.Agreed {
		t.Fatal("eve's agreement counted for alice")
	}
	if c := lane(aliceToken); c["agreed"] != true || c["waiting"] == true || c["state"] != "passing" || c["detail"] != nil {
		t.Fatalf("R3's CLA after eve agreed = %+v; want the check passing", c)
	}
	if caps := d.view(t, "R3", aliceToken).Capabilities; caps.LandBlockedBy == "cla_required" {
		t.Fatalf("R3 still blocked on the CLA after eve agreed: %+v", caps)
	}

	d.setCLA(t, "Version two.\n")
	if got := d.claOf(t, eveToken); got.Agreed || got.Blob == before.Blob {
		t.Fatalf("GET after the CLA changed = %+v; want a new blob, not agreed", got)
	}
	if c := lane(eveToken); c["agreed"] != false || c["can_agree"] != true {
		t.Fatalf("R3's CLA after it changed = %+v; want asked again", c)
	}
}
