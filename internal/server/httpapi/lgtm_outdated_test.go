package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// An LGTM on a patchset that a later push replaced with new code is a 409
// lgtm_outdated naming both patchsets: the append checks it in the
// transaction a push's LGTM reset also locks. In the fixture, R1's
// patchset 2 force-pushed over patchset 1.
func TestLGTMOnAnOutdatedPatchset(t *testing.T) {
	t.Parallel()
	lgtm := func(t *testing.T, patchset string) (int, string, string) {
		t.Helper()
		ts, srv := newTestServer(t)
		fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
		rec := fx.Rec
		rec.OwnerULID = testerULID(t, srv)
		if err := srv.repos.Create(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
		res := authedPost(t, ts.URL+"/api/v1/repos/acme/site/reviews/R1/submit",
			`{"view_patchset":`+patchset+`,"verdict":"lgtm","ops":[]}`)
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var env struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &env)
		return res.StatusCode, env.Error.Code, env.Error.Message
	}

	t.Run("postgres", func(t *testing.T) {
		status, code, msg := lgtm(t, "1")
		want := "the LGTM is for an outdated patchset: patchset 2 of R1 changed the code after patchset 1; review the latest patchset and approve again"
		if status != http.StatusConflict || code != "lgtm_outdated" || msg != want {
			t.Errorf("LGTM on patchset 1 = %d %s %q; want 409 lgtm_outdated %q", status, code, msg, want)
		}
		if status, code, _ := lgtm(t, "2"); status != http.StatusOK {
			t.Errorf("LGTM on patchset 2 = %d %s; want 200", status, code)
		}
	})
	// A verdict naming no patchset cannot skip the check.
	for _, ps := range []string{"0", "-1"} {
		status, code, msg := lgtm(t, ps)
		if status != http.StatusBadRequest || code != "invalid_lgtm_op" || msg != "view_patchset must be 1 or more for a verdict" {
			t.Errorf("LGTM on patchset %s = %d %s %q; want 400 invalid_lgtm_op", ps, status, code, msg)
		}
	}
}
