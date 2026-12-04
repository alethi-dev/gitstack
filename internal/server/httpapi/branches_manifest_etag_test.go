package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// manifestETagGet is one GET of a branch manifest as token's user, sending
// inm as If-None-Match when set. It returns the status, the ETag with any
// W/ the gzip middleware added stripped, and the body.
func manifestETagGet(t *testing.T, url, token, inm string) (int, string, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if cc := res.Header.Get("Cache-Control"); cc != cachePrivate {
		t.Errorf("Cache-Control = %q, want %q", cc, cachePrivate)
	}
	return res.StatusCode, strings.TrimPrefix(res.Header.Get("ETag"), "W/"), body
}

// manifestETagFixture is a two-review stack bob wrote on feat, in a repo
// alice owns where a review needs one LGTM.
type manifestETagFixture struct {
	*approvalFixture
	manifestURL string
	tips        []string
	rows        []manifest.ManifestRow
	saved       int
}

func newManifestETagFixture(t *testing.T) *manifestETagFixture {
	t.Helper()
	f := &manifestETagFixture{approvalFixture: newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\n")}
	f.manifestURL = f.url + "/api/v1/repos/alice/demo/branches/feat/manifest?signals=1"
	f.addReview(t)
	f.addReview(t)
	return f
}

// addReview carves one more review by bob on top of the stack and pushes
// the manifest that lists it.
func (f *manifestETagFixture) addReview(t *testing.T) {
	t.Helper()
	f.saved++
	id := "R" + string(rune('0'+f.saved))
	parent := f.base
	if len(f.tips) > 0 {
		parent = f.tips[len(f.tips)-1]
	}
	tip := commitFile(t, f.bare, parent, "file"+id+".txt", id+"\n")
	r := openReviewWithPatchsetTree(t, f.bare, id, "feat", f.saved, parent, tip)
	r.Repo, r.AuthorULID = "alice/demo", f.bob.ULID
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	f.tips = append(f.tips, tip)
	f.rows = append(f.rows, manifest.ManifestRow{ReviewID: id, TipSHA: tip})
	mustUpdateRef(t, f.bare, "refs/heads/feat", tip)
	writeServerManifest(t, f.bare, &manifest.Manifest{Branch: "feat", BranchTip: tip, Reviews: f.rows})
}

func (f *manifestETagFixture) submit(t *testing.T, token, id, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.url+"/api/v1/repos/alice/demo/reviews/"+id+"/submit", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("submit %s %s = %d: %s", id, body, res.StatusCode, b)
	}
}

// etag is the current ETag as token's user, after checking that the tag
// answers a 304 in both its strong and weak (gzipped) forms.
func (f *manifestETagFixture) etag(t *testing.T, token string) string {
	t.Helper()
	status, etag, body := manifestETagGet(t, f.manifestURL, token, "")
	if status != http.StatusOK || etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("GET = %d, ETag %q: %s", status, etag, body)
	}
	for _, inm := range []string{etag, "W/" + etag} {
		status, again, body := manifestETagGet(t, f.manifestURL, token, inm)
		if status != http.StatusNotModified || len(body) != 0 || again != etag {
			t.Fatalf("If-None-Match %s = %d, ETag %q, body %q; want an empty 304 with the same ETag", inm, status, again, body)
		}
	}
	return etag
}

// TestBranchesManifestGetETag pins the conditional GET clients poll the
// stack with: an unchanged stack answers 304, and every change to what the
// body reports (a thread, an LGTM, a review added or landed) moves the ETag,
// so a 304 never hides one. The tag is per caller where the body is: the
// owner is told they may land past the policy, a writer is not.
func TestBranchesManifestGetETag(t *testing.T) {
	t.Parallel()
	f := newManifestETagFixture(t)

	prev := f.etag(t, bobToken)
	step := func(name string) {
		t.Helper()
		next := f.etag(t, bobToken)
		if next == prev {
			t.Fatalf("%s: ETag unchanged (%s)", name, next)
		}
		if status, _, _ := manifestETagGet(t, f.manifestURL, bobToken, prev); status != http.StatusOK {
			t.Fatalf("%s: the old ETag got %d; want 200 with the new body", name, status)
		}
		prev = next
	}

	owner := f.etag(t, aliceToken)
	if owner == prev {
		t.Fatalf("owner and writer share ETag %s; the owner's body carries owner_bypass", owner)
	}
	if status, _, _ := manifestETagGet(t, f.manifestURL, aliceToken, prev); status != http.StatusOK {
		t.Fatalf("owner revalidating the writer's ETag = %d; want 200", status)
	}

	cid := newOpULID(t)
	f.submit(t, aliceToken, "R1", comment(cid, "question"))
	step("thread opened")
	f.submit(t, bobToken, "R1", `{"ops":[{"op":"thread_resolved","thread_id":"`+cid+`"}]}`)
	step("thread resolved")
	f.submit(t, eveToken, "R1", `{"verdict":"lgtm"}`)
	step("LGTM")
	f.addReview(t)
	step("review added")
	if status, ref := f.land(t, "R1", aliceToken); status != http.StatusOK {
		t.Fatalf("land R1 = %d %+v", status, ref)
	}
	step("review landed")
}

// TestBranchesManifestGetETagFollowsChecks: CI results live outside git
// and the review records, and the body's checks_state reports them, so a
// new check result moves the ETag too.
func TestBranchesManifestGetETagFollowsChecks(t *testing.T) {
	t.Parallel()
	ts, srv, gh, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	requireChecksForRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitChecksPolicy(t, bare, commitFile(t, bare, "", "m.txt", "m\n"), `["ci"]`)
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	if _, err := storetest.SaveReview(context.Background(), bare, openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip), ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	url := ts.URL + "/api/v1/repos/tester/demo/branches/feat/manifest"

	var prev, prevState string
	for _, c := range []struct{ conclusion, at string }{
		{"", ""}, // no check reported yet
		{"failure", "2026-06-14T00:00:00Z"},
		{"success", "2026-06-14T01:00:00Z"},
	} {
		if c.conclusion != "" {
			seedCheck(t, gh, "tester", "demo", tip, c.conclusion, c.at)
		}
		status, etag, body := manifestETagGet(t, url, "test-token", "")
		if status != http.StatusOK {
			t.Fatalf("GET = %d: %s", status, body)
		}
		var out struct {
			Reviews []struct {
				ChecksState string `json:"checks_state"`
			} `json:"reviews"`
		}
		if err := json.Unmarshal(body, &out); err != nil || len(out.Reviews) != 1 {
			t.Fatalf("decode %s: %v", body, err)
		}
		state := out.Reviews[0].ChecksState
		if state == prevState || etag == prev {
			t.Fatalf("after %q: checks_state %q (was %q), ETag %s (was %s); want both to change", c.conclusion, state, prevState, etag, prev)
		}
		if status, _, _ := manifestETagGet(t, url, "test-token", etag); status != http.StatusNotModified {
			t.Fatalf("after %q: revalidating = %d; want 304", c.conclusion, status)
		}
		prev, prevState = etag, state
	}
}
