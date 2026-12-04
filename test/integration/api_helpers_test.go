//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"
)

// apiPost POSTs JSON to /api/v1/<path> with the given bearer token, decoding
// the response into out (which may be nil). Fails the test on transport
// error or non-2xx status. Returns the parsed response body for inspection.
func apiPost(t *testing.T, token, path string, body, out any) string {
	t.Helper()
	return apiCall(t, "POST", token, path, body, out)
}

// apiGet GETs /api/v1/<path>?<query> with the given bearer token.
func apiGet(t *testing.T, token, path string, query url.Values, out any) string {
	t.Helper()
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return apiCall(t, "GET", token, path, nil, out)
}

func apiCall(t *testing.T, method, token, path string, body, out any) string {
	t.Helper()
	return apiAt(t, apiRoot, method, token, path, body, out)
}

// apiCallRaw returns (status, body) without failing the test. Use it for
// negative-path tests that expect a 4xx.
func apiCallRaw(t *testing.T, method, token, path string, body any) (int, string) {
	t.Helper()
	return apiRawAt(t, apiRoot, method, token, path, body)
}

// apiRawAt sends method base+path with token and a JSON body (nil for
// none), and returns (status, body) without checking the status.
func apiRawAt(t *testing.T, base, method, token, path string, body any) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("api %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// apiAt is apiRawAt that fails the test on a status >= 400 and decodes
// the answer into out (which may be nil). Returns the body.
func apiAt(t *testing.T, base, method, token, path string, body, out any) string {
	t.Helper()
	status, raw := apiRawAt(t, base, method, token, path, body)
	if status >= 400 {
		t.Fatalf("api %s %s: %d %s", method, path, status, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			t.Fatalf("decode %s: %v\n%s", path, err, raw)
		}
	}
	return raw
}

// repoBase returns the namespaced API base for a repo, e.g.
// "/repos/alice/itest1".
func repoBase(repo string) string {
	return "/repos/" + repo
}

// lgtmAs records a "lgtm" verdict on review reviewID as the given user.
func lgtmAs(t *testing.T, token, repo, reviewID string) {
	t.Helper()
	apiPost(t, token, repoBase(repo)+"/reviews/"+reviewID+"/submit",
		map[string]any{"verdict": "lgtm"}, nil)
}

// activeLGTMCount returns the number of non-withdrawn LGTMs on reviewID.
func activeLGTMCount(t *testing.T, repo, reviewID string) int {
	t.Helper()
	var out struct {
		LGTMs []struct {
			Withdrawn bool `json:"withdrawn"`
		} `json:"lgtms"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	n := 0
	for _, l := range out.LGTMs {
		if !l.Withdrawn {
			n++
		}
	}
	return n
}

type serverPatchset struct {
	Num      int    `json:"num"`
	Kind     string `json:"kind"`
	PushedBy struct {
		ULID string `json:"ulid"`
	} `json:"pushed_by"`
}

func serverPatchsets(t *testing.T, repo, reviewID string) []serverPatchset {
	t.Helper()
	var out struct {
		Patchsets []serverPatchset `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.Patchsets
}

// reviewStatus returns the server-side status string (open / landed /
// abandoned) for reviewID.
func reviewStatus(t *testing.T, repo, reviewID string) string {
	t.Helper()
	var out struct {
		Status string `json:"status"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.Status
}

func reviewTitle(t *testing.T, repo, reviewID string) string {
	t.Helper()
	var out struct {
		Title string `json:"title"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.Title
}

// reviewPosition returns the server-side position_in_stack for reviewID. After
// a mid-stack land the upper reviews are restacked and their positions are
// decremented, so this is how a test observes the new ordering.
func reviewPosition(t *testing.T, repo, reviewID string) int {
	t.Helper()
	var out struct {
		PositionInStack int `json:"position_in_stack"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.PositionInStack
}

// landedMergeKind returns the recorded merge kind for a submitted review.
func landedMergeKind(t *testing.T, repo, reviewID string) string {
	t.Helper()
	var out struct {
		LandedMergeKind string `json:"landed_merge_kind"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.LandedMergeKind
}

// mustSubmitFail runs gs submit and returns output; fails the test
// if submit succeeds.
func mustSubmitFail(t *testing.T, clone, reviewID string, extra ...string) string {
	t.Helper()
	args := append([]string{"submit", reviewID}, extra...)
	out, err := runGS(clone, args...)
	if err == nil {
		t.Fatalf("expected submit %s to fail; got success\n%s", reviewID, out)
	}
	return out
}

func mustSubmitFailAs(t *testing.T, user, clone, reviewID string, extra ...string) string {
	t.Helper()
	args := append([]string{"submit", reviewID}, extra...)
	out, err := runGSAs(t, user, clone, args...)
	if err == nil {
		t.Fatalf("expected submit %s as %s to fail; got success\n%s", reviewID, user, out)
	}
	return out
}

// serverReviewTip reads the server's authoritative tip SHA for reviewID
// (i.e. the tip on the latest patchset) via the projection endpoint, with
// no dependency on what any local clone's manifest happens to say.
func serverReviewTip(t *testing.T, repo, reviewID string) string {
	t.Helper()
	var out struct {
		Patchsets []struct {
			TipSHA string `json:"tip_sha"`
		} `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	if len(out.Patchsets) == 0 {
		t.Fatalf("server review %s has no patchsets", reviewID)
	}
	return out.Patchsets[len(out.Patchsets)-1].TipSHA
}
