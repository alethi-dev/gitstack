package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

func TestDiffContext_Range(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)

	url := fmt.Sprintf("%s/api/v1/repos/tester/demo/diff-context?path=multi_hunk.go&sha=%s&start=6&end=8",
		ts.URL, fx.Patchset2TipSHA)
	res := authedGet(t, url)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	if res.Header.Get("ETag") == "" {
		t.Fatal("missing ETag")
	}
	var cl uiserver.ContextLines
	if err := json.NewDecoder(res.Body).Decode(&cl); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cl.Start != 6 || cl.End != 8 || len(cl.Lines) != 3 {
		t.Fatalf("unexpected payload: %+v", cl)
	}
	if cl.Lines[0].Content != "// spacer 1" {
		t.Fatalf("line content %q", cl.Lines[0].Content)
	}
}

func TestDiffContext_ETag304(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	url := fmt.Sprintf("%s/api/v1/repos/tester/demo/diff-context?path=multi_hunk.go&sha=%s&start=6&end=8",
		ts.URL, fx.Patchset2TipSHA)

	first := authedGet(t, url)
	first.Body.Close()
	etag := first.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("If-None-Match", etag)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("status %d, want 304", res.StatusCode)
	}
}

func TestDiffContext_BadParams(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	for _, qs := range []string{
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA,                    // no range
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA + "&start=0&end=5", // start < 1
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA + "&start=9&end=5", // end < start
		"path=multi_hunk.go&sha=main&start=1&end=5",                       // ref, not a sha
		"sha=" + fx.Patchset2TipSHA + "&start=1&end=5",                    // no path
		fmt.Sprintf("path=multi_hunk.go&sha=%s&start=1&end=%d", fx.Patchset2TipSHA, uiserver.MaxContextRequestLines+1),
	} {
		res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/diff-context?"+qs)
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", qs, res.StatusCode)
		}
	}
}

func TestDiffContext_FileNotFound(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	url := fmt.Sprintf("%s/api/v1/repos/tester/demo/diff-context?path=nope.go&sha=%s&start=1&end=5",
		ts.URL, fx.Patchset2TipSHA)
	res := authedGet(t, url)
	defer res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("status %d, want 404", res.StatusCode)
	}
}

func TestDiffContext_Binary(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	url := fmt.Sprintf("%s/api/v1/repos/tester/demo/diff-context?path=logo.png&sha=%s&start=1&end=5",
		ts.URL, fx.Patchset2TipSHA)
	res := authedGet(t, url)
	defer res.Body.Close()
	if res.StatusCode != 422 {
		t.Fatalf("status %d, want 422", res.StatusCode)
	}
}

func TestDiffContext_BlockMode(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	// Anchor on `func One() int { return 1 }` (line 3, a single-line block):
	// the block does not reach into the requested range 1-2 and the gap holds
	// no block of its own (package clause + blank line), so block mode
	// degrades to the full requested reveal with block=false — never an empty
	// no-op (issue #129).
	url := fmt.Sprintf("%s/api/v1/repos/tester/demo/diff-context?path=multi_hunk.go&sha=%s&start=1&end=2&mode=block&anchor=3",
		ts.URL, fx.Patchset2TipSHA)
	res := authedGet(t, url)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	var cl uiserver.ContextLines
	if err := json.NewDecoder(res.Body).Decode(&cl); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cl.Block || cl.Start != 1 || cl.End != 2 || len(cl.Lines) != 2 {
		t.Fatalf("expected full-range fallback reveal 1..2 with block=false, got %+v", cl)
	}
}

func TestDiffContext_BlockModeValidation(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := seedDiffReview(t, srv)
	for _, qs := range []string{
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA + "&start=1&end=2&mode=block",          // no anchor
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA + "&start=1&end=2&mode=block&anchor=0", // bad anchor
		"path=multi_hunk.go&sha=" + fx.Patchset2TipSHA + "&start=1&end=2&mode=frobnicate",     // unknown mode
	} {
		res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/diff-context?"+qs)
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", qs, res.StatusCode)
		}
	}
}
