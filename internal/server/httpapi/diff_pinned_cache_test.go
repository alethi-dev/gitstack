package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// newPinnedDiffServer serves the diffs fixture (reviewfixture.BuildDiffs)
// as tester/diffs and returns its API root.
func newPinnedDiffServer(t *testing.T) (string, map[string]string) {
	t.Helper()
	ts, srv := newTestServer(t)
	fx := reviewfixture.BuildDiffs(t, srv.cfg.RepoRoot, "tester")
	rec := fx.Rec
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return ts.URL + "/api/v1/repos/tester/diffs", fx.Commits
}

// getDiff fetches a per-file diff (as tester when token is set) and returns
// the response, its decoded body (nil unless a 200), and its Cache-Control.
func getDiff(t *testing.T, rawURL, token, ifNoneMatch string) (*http.Response, *uiserver.FileDiff) {
	t.Helper()
	req, _ := http.NewRequest("GET", rawURL, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res, nil
	}
	var fd uiserver.FileDiff
	if err := json.Unmarshal(body, &fd); err != nil {
		t.Fatalf("decode %s: %v", rawURL, err)
	}
	return res, &fd
}

func withQuery(rawURL string, set url.Values) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		panic(err)
	}
	q := u.Query()
	for k, v := range set {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// TestDiffPinnedURLsCacheForGood: a per-file diff whose URL names the
// commits the server resolves, and this build's render version, is
// cacheable for good (still private); any other request keeps the
// revalidated default.
func TestDiffPinnedURLsCacheForGood(t *testing.T) {
	t.Parallel()
	api, c := newPinnedDiffServer(t)
	rv := uiserver.DiffRenderVersion()
	q := func(v url.Values) string { return "?" + v.Encode() }

	for _, tc := range []struct{ name, path string }{
		{"review bottom", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"2"}})},
		{"review mid-stack parent base", "/reviews/R2/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"1"}})},
		{"review earlier patchset base", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"2"}, "base": {"patchset:1"}})},
		{"review replayed patchset base", "/reviews/R6/diff" + q(url.Values{"file": {"README.md"}, "patchset": {"2"}, "base": {"patchset:1"}})},
		{"uncovered", "/branches/feat/uncovered/diff" + q(url.Values{"file": {"notes.txt"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, fd := getDiff(t, api+tc.path, "test-token", "")
			if fd == nil {
				t.Fatalf("unpinned status %d", res.StatusCode)
			}
			if cc := res.Header.Get("Cache-Control"); cc != cachePrivate {
				t.Fatalf("unpinned Cache-Control %q, want %q", cc, cachePrivate)
			}
			pin := url.Values{"tip": {fd.TipSHA}, "base_sha": {fd.BaseSHA}, "rv": {rv}}
			pinned := api + tc.path + "&" + pin.Encode()
			res, got := getDiff(t, pinned, "test-token", "")
			if got == nil {
				t.Fatalf("pinned status %d", res.StatusCode)
			}
			if cc := res.Header.Get("Cache-Control"); cc != cachePinnedDiff {
				t.Fatalf("pinned Cache-Control %q, want %q", cc, cachePinnedDiff)
			}
			if got.TipSHA != fd.TipSHA || got.BaseSHA != fd.BaseSHA || len(got.Hunks) != len(fd.Hunks) {
				t.Fatalf("pinned body differs: %+v vs %+v", got, fd)
			}
			// A revalidation of the pinned URL keeps it cacheable for good.
			res, _ = getDiff(t, pinned, "test-token", res.Header.Get("ETag"))
			if res.StatusCode != http.StatusNotModified || res.Header.Get("Cache-Control") != cachePinnedDiff {
				t.Fatalf("pinned 304: status %d Cache-Control %q", res.StatusCode, res.Header.Get("Cache-Control"))
			}

			// Anything that does not match what the server resolves is
			// served (from the server's own resolution) but revalidated.
			for name, set := range map[string]url.Values{
				"stale tip":       {"tip": {strings.Repeat("1", 40)}},
				"moved base":      {"base_sha": {strings.Repeat("2", 40)}},
				"other render":    {"rv": {"000000000000"}},
				"no render":       {"rv": {""}},
				"short tip":       {"tip": {fd.TipSHA[:12]}},
				"no base":         {"base_sha": {""}},
				"tip and base up": {"tip": {fd.BaseSHA}, "base_sha": {fd.TipSHA}},
			} {
				res, got := getDiff(t, withQuery(pinned, set), "test-token", "")
				if got == nil {
					t.Fatalf("%s: status %d", name, res.StatusCode)
				}
				if cc := res.Header.Get("Cache-Control"); cc != cachePrivate {
					t.Errorf("%s: Cache-Control %q, want %q", name, cc, cachePrivate)
				}
				if got.TipSHA != fd.TipSHA || got.BaseSHA != fd.BaseSHA {
					t.Errorf("%s: served %s..%s; the URL's SHAs must never pick the content", name, got.BaseSHA, got.TipSHA)
				}
			}
		})
	}

	t.Run("commit", func(t *testing.T) {
		path := "/commit/" + c["a1"] + "/diff?file=main.go"
		res, fd := getDiff(t, api+path, "test-token", "")
		if fd == nil || res.Header.Get("Cache-Control") != cachePrivate {
			t.Fatalf("unpinned: status %d Cache-Control %q", res.StatusCode, res.Header.Get("Cache-Control"))
		}
		res, _ = getDiff(t, api+path+"&rv="+rv, "test-token", "")
		if cc := res.Header.Get("Cache-Control"); res.StatusCode != 200 || cc != cachePinnedDiff {
			t.Fatalf("pinned: status %d Cache-Control %q", res.StatusCode, cc)
		}
		for name, p := range map[string]string{
			"other render": path + "&rv=000000000000",
			"short id":     "/commit/" + c["a1"][:12] + "/diff?file=main.go&rv=" + rv,
			"ref name":     "/commit/main/diff?file=README.md&rv=" + rv,
		} {
			res, _ := getDiff(t, api+p, "test-token", "")
			if cc := res.Header.Get("Cache-Control"); res.StatusCode != 200 || cc != cachePrivate {
				t.Errorf("%s: status %d Cache-Control %q, want 200 %q", name, res.StatusCode, cc, cachePrivate)
			}
		}
	})

	t.Run("errors are never pinned", func(t *testing.T) {
		res, fd := getDiff(t, api+"/reviews/R1/diff?file=main.go&patchset=2", "test-token", "")
		if fd == nil {
			t.Fatalf("status %d", res.StatusCode)
		}
		pin := url.Values{"tip": {fd.TipSHA}, "base_sha": {fd.BaseSHA}, "rv": {rv}}
		for name, p := range map[string]string{
			"review file not in diff": "/reviews/R1/diff?file=nope.txt&patchset=2&" + pin.Encode(),
			"commit file not in diff": "/commit/" + c["a1"] + "/diff?file=nope&rv=" + rv,
		} {
			res, _ := getDiff(t, api+p, "test-token", "")
			if res.StatusCode == 200 || strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
				t.Errorf("%s: status %d Cache-Control %q", name, res.StatusCode, res.Header.Get("Cache-Control"))
			}
		}
	})

	t.Run("authorization unchanged", func(t *testing.T) {
		res, fd := getDiff(t, api+"/reviews/R1/diff?file=main.go&patchset=2", "test-token", "")
		if fd == nil {
			t.Fatalf("status %d", res.StatusCode)
		}
		pin := url.Values{"tip": {fd.TipSHA}, "base_sha": {fd.BaseSHA}, "rv": {rv}}
		for _, p := range []string{
			"/reviews/R1/diff?file=main.go&patchset=2",
			"/commit/" + c["a1"] + "/diff?file=main.go",
		} {
			plain, _ := getDiff(t, api+p, "", "")
			pinned, _ := getDiff(t, api+p+"&"+pin.Encode(), "", "")
			if plain.StatusCode == 200 || pinned.StatusCode != plain.StatusCode {
				t.Errorf("%s signed out: unpinned %d, pinned %d; want the same refusal", p, plain.StatusCode, pinned.StatusCode)
			}
			if strings.Contains(pinned.Header.Get("Cache-Control"), "immutable") {
				t.Errorf("%s signed out: refusal is cacheable for good", p)
			}
		}
	})
}

// flakyBlobDiffs is a gitserver.Diffs whose DiffBlob fails while failing
// is set. Toggling the flag, not srv.diffs, keeps the swap race-free while
// the server runs.
type flakyBlobDiffs struct {
	gitserver.Diffs
	failing *atomic.Bool
}

func (d flakyBlobDiffs) DiffBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	if d.failing.Load() {
		return gitserver.BlobInfo{}, nil, errors.New("transient")
	}
	return d.Diffs.DiffBlob(ctx, req)
}

// TestDiffIncompleteIsNeverPinned: a diff whose blob reads failed goes out
// with no ETag and no-store, even under a pinned URL, so no later 304 can
// vouch for it; once the reads succeed the same URL is pinned and
// highlighted.
func TestDiffIncompleteIsNeverPinned(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	failing := &atomic.Bool{}
	failing.Store(true)
	srv.diffs = flakyBlobDiffs{Diffs: srv.diffs, failing: failing}
	// Its own namespace, so its repo id (and so its diff cache keys) is
	// not the one the other tests on this fixture fill.
	fx := reviewfixture.BuildDiffs(t, srv.cfg.RepoRoot, "root")
	rec := fx.Rec
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	api := ts.URL + "/api/v1/repos/root/diffs"
	path := "/reviews/R1/diff?file=main.go&patchset=2"

	// The unpinned request learns the commits; it is incomplete too.
	res, fd := getDiff(t, api+path, "test-token", "")
	if fd == nil {
		t.Fatalf("status %d", res.StatusCode)
	}
	pin := url.Values{"tip": {fd.TipSHA}, "base_sha": {fd.BaseSHA}, "rv": {uiserver.DiffRenderVersion()}}
	pinned := api + path + "&" + pin.Encode()

	res, got := getDiff(t, pinned, "test-token", "")
	if got == nil {
		t.Fatalf("incomplete pinned: status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag != "" {
		t.Errorf("incomplete pinned: ETag %q, want none", etag)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "private, no-store" {
		t.Errorf("incomplete pinned: Cache-Control %q, want %q", cc, "private, no-store")
	}

	failing.Store(false)
	res, got = getDiff(t, pinned, "test-token", "")
	if got == nil {
		t.Fatalf("complete pinned: status %d", res.StatusCode)
	}
	if cc := res.Header.Get("Cache-Control"); cc != cachePinnedDiff {
		t.Errorf("complete pinned: Cache-Control %q, want %q", cc, cachePinnedDiff)
	}
	if res.Header.Get("ETag") == "" {
		t.Error("complete pinned: no ETag")
	}
	highlighted := false
	for _, h := range got.Hunks {
		for _, ln := range h.Lines {
			highlighted = highlighted || ln.HTML != ""
		}
	}
	if !highlighted {
		t.Error("complete pinned: no highlighted line")
	}
}

// TestDiffRenderVersion: the render version is a stable 12-hex fingerprint
// for the process (an unstamped test build gets one per process).
func TestDiffRenderVersion(t *testing.T) {
	t.Parallel()
	v := uiserver.DiffRenderVersion()
	if len(v) != 12 || strings.Trim(v, "0123456789abcdef") != "" {
		t.Fatalf("DiffRenderVersion = %q; want 12 hex digits", v)
	}
	if again := uiserver.DiffRenderVersion(); again != v {
		t.Fatalf("DiffRenderVersion not stable: %q then %q", v, again)
	}
}
