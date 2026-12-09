package review

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestBuildCommentAnchorLineSpecs pins the anchor kind the CLI sends for each
// --line form. The server takes "line" only when start_line equals end_line
// and "range" only when end_line is greater (ops.Anchor.Validate), so a
// "line" vs "range" mismatch fails here rather than as an invalid_anchor from
// the server.
func TestBuildCommentAnchorLineSpecs(t *testing.T) {
	_, head := gitRepoFixture(t)
	tests := []struct {
		line      string
		wantKind  string
		wantStart int
		wantEnd   int
	}{
		{line: "7", wantKind: "line", wantStart: 7, wantEnd: 7},
		{line: "7:7", wantKind: "line", wantStart: 7, wantEnd: 7},
		{line: "3:9", wantKind: "range", wantStart: 3, wantEnd: 9},
		{line: "3:4", wantKind: "range", wantStart: 3, wantEnd: 4},
	}
	for _, tc := range tests {
		t.Run(tc.line, func(t *testing.T) {
			got, _, err := buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: tc.line, AnchorCommit: "HEAD"})
			if err != nil {
				t.Fatalf("buildCommentAnchor(%q): %v", tc.line, err)
			}
			if got["kind"] != tc.wantKind || got["start_line"] != tc.wantStart || got["end_line"] != tc.wantEnd {
				t.Fatalf("anchor = %v; want kind=%s start=%d end=%d", got, tc.wantKind, tc.wantStart, tc.wantEnd)
			}
			if got["commit_sha"] != head || got["file"] != "a.go" {
				t.Fatalf("anchor = %v; want commit_sha=%s file=a.go", got, head)
			}
		})
	}
}

const (
	anchorBase = "0123456789abcdef0123456789abcdef01234567"
	anchorTip1 = "1111111111111111111111111111111111111111"
	anchorTip2 = "2222222222222222222222222222222222222222"
)

// anchorStub serves R2 of demo/web with two patchsets: a.go has 3 lines at
// patchset 1's tip, 5 at patchset 2's, and 4 at the base the review page
// draws patchset 2's diff against. It records what a comment submits.
func anchorStub(t *testing.T) (*client, *map[string]any) {
	t.Helper()
	files := map[string]string{
		anchorTip1 + "/a.go": "one\ntwo\nthree\n",
		anchorTip2 + "/a.go": "1\n2\n3\n4\n5",
		anchorBase + "/a.go": "w\nx\ny\nz\n",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/web/reviews/R2", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"review_id": "R2", "base_branch": "main",
			"patchsets": []map[string]any{
				{"num": 1, "kind": "initial", "base_sha": anchorBase, "tip_sha": anchorTip1},
				{"num": 2, "kind": "revised", "base_sha": anchorBase, "tip_sha": anchorTip2},
			},
		})
	})
	mux.HandleFunc("/api/v1/repos/demo/web/reviews/R2/diff", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("file") != "a.go" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"file_not_in_diff","message":"file is not part of this patchset diff"}}`))
			return
		}
		tip := map[string]string{"1": anchorTip1, "2": anchorTip2}[r.URL.Query().Get("patchset")]
		_ = json.NewEncoder(w).Encode(map[string]any{"path": "a.go", "base_sha": anchorBase, "tip_sha": tip})
	})
	mux.HandleFunc("/api/v1/repos/demo/web/blob/", func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/api/v1/repos/demo/web/blob/")]
		if !ok || r.URL.Query().Get("raw") != "1" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"path_not_found","message":"path not found"}}`))
			return
		}
		_, _ = w.Write([]byte(body))
	})
	var submitted map[string]any
	mux.HandleFunc("/api/v1/repos/demo/web/reviews/R2/submit", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&submitted)
		_, _ = w.Write([]byte(`{}`))
	})
	cfg, _ := newStub(t, mux)
	return &client{cfg: cfg}, &submitted
}

// A line comment anchors to the review's patchset, never to the local
// checkout: it works from a folder that is no clone, names the latest
// patchset's tip (or --patchset's) as the review page does, and views that
// patchset.
func TestCommentAnchorsToThePatchsetTip(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		patchset int
		line     string
		wantTip  string
		wantView float64
	}{
		{0, "5", anchorTip2, 2},
		{2, "2:4", anchorTip2, 2},
		{1, "3", anchorTip1, 1},
	} {
		c, submitted := anchorStub(t)
		var out strings.Builder
		err := runComment(context.Background(), c, Options{RepoName: "demo/web", ReviewID: "R2", Patchset: tc.patchset,
			Message: "hi", AnchorFile: "a.go", AnchorLine: tc.line, Stdout: &out})
		if err != nil {
			t.Fatalf("patchset %d line %s: %v", tc.patchset, tc.line, err)
		}
		op := (*submitted)["ops"].([]any)[0].(map[string]any)
		anchor := op["anchor"].(map[string]any)
		if anchor["commit_sha"] != tc.wantTip || anchor["file"] != "a.go" || anchor["side"] != nil {
			t.Errorf("patchset %d: anchor %v; want a new-side anchor at %s", tc.patchset, anchor, tc.wantTip)
		}
		if (*submitted)["view_patchset"] != tc.wantView {
			t.Errorf("patchset %d: view_patchset %v; want %v", tc.patchset, (*submitted)["view_patchset"], tc.wantView)
		}
	}

	// A file anchor names the tip too.
	got, ps, err := buildCommentAnchor(context.Background(), func() *client { c, _ := anchorStub(t); return c }(),
		Options{RepoName: "demo/web", ReviewID: "R2", AnchorFile: "a.go"})
	if err != nil || got["kind"] != "file" || got["commit_sha"] != anchorTip2 || ps != 2 {
		t.Fatalf("file anchor = %v, patchset %d, err %v; want a file anchor at patchset 2's tip", got, ps, err)
	}
}

// A line the file does not have at the patchset, or a file the patchset
// does not have, is refused before anything is posted.
func TestCommentRefusesALineThePatchsetLacks(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		opts    Options
		wantErr string
	}{
		{Options{AnchorFile: "a.go", AnchorLine: "6"}, "--line 6: a.go has 5 lines in R2 patchset 2"},
		{Options{AnchorFile: "a.go", AnchorLine: "4:6"}, "--line 4:6: a.go has 5 lines in R2 patchset 2"},
		{Options{AnchorFile: "a.go", AnchorLine: "4", Patchset: 1}, "--line 4: a.go has 3 lines in R2 patchset 1"},
		{Options{AnchorFile: "b.go", AnchorLine: "1"}, "--file b.go: R2 patchset 2 has no such file"},
		{Options{AnchorFile: "a.go", AnchorLine: "5", AnchorSide: "old"}, "--line 5: a.go has 4 lines in the base of R2 patchset 2's diff (--side old)"},
		{Options{AnchorFile: "b.go", AnchorLine: "1", AnchorSide: "old"}, "--side old: R2 patchset 2 does not change b.go, so its diff has no old side for it"},
	} {
		c, submitted := anchorStub(t)
		tc.opts.RepoName, tc.opts.ReviewID, tc.opts.Message = "demo/web", "R2", "hi"
		err := runComment(context.Background(), c, tc.opts)
		if err == nil || err.Error() != tc.wantErr {
			t.Errorf("%+v: err = %v; want %q", tc.opts, err, tc.wantErr)
		}
		if *submitted != nil {
			t.Errorf("%+v: posted %v; want nothing posted", tc.opts, *submitted)
		}
	}
}

func TestParseLineSpecRejects(t *testing.T) {
	tests := []struct {
		line    string
		wantErr string
	}{
		{line: "", wantErr: "empty"},
		{line: "9:3", wantErr: "end line 3 is before start line 9"},
		{line: "0", wantErr: "want positive integer"},
		{line: "-2", wantErr: "want positive integer"},
		{line: "0:4", wantErr: "want positive N:M"},
		{line: "abc", wantErr: `--line "abc"`},
		{line: "3:", wantErr: "end"},
		{line: ":3", wantErr: "start"},
		{line: "1:2:3", wantErr: "end"},
		{line: "1-3", wantErr: `--line "1-3"`},
	}
	for _, tc := range tests {
		t.Run(tc.line, func(t *testing.T) {
			_, _, err := parseLineSpec(tc.line)
			if err == nil {
				t.Fatalf("parseLineSpec(%q) = nil error; want %q", tc.line, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parseLineSpec(%q) error = %q; want it to contain %q", tc.line, err, tc.wantErr)
			}
		})
	}
}

func TestBuildCommentAnchorLineWithoutFile(t *testing.T) {
	_, _, err := buildCommentAnchor(context.Background(), nil, Options{AnchorLine: "3:5"})
	if err == nil || !strings.Contains(err.Error(), "--line requires --file") {
		t.Fatalf("err = %v; want --line requires --file", err)
	}
}

// --side old marks the line as a line of the diff's base. Without --commit
// it sends the base the review page draws the patchset's diff against;
// with --commit the named base rides along as sent.
func TestBuildCommentAnchorOldSide(t *testing.T) {
	_, head := gitRepoFixture(t)
	c, _ := anchorStub(t)
	got, ps, err := buildCommentAnchor(context.Background(), c,
		Options{RepoName: "demo/web", ReviewID: "R2", AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if got["commit_sha"] != anchorBase || got["side"] != "old" || got["kind"] != "line" || got["start_line"] != 4 || ps != 2 {
		t.Fatalf("anchor = %v, patchset %d; want an old-side line 4 at the diff base %s of patchset 2", got, ps, anchorBase)
	}

	got, _, err = buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: "2:3", AnchorSide: "old", AnchorCommit: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if got["commit_sha"] != head || got["side"] != "old" || got["kind"] != "range" || got["start_line"] != 2 || got["end_line"] != 3 {
		t.Fatalf("anchor = %v; want an old-side range 2:3 at %s", got, head)
	}

	if got, _, err := buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "new", AnchorCommit: "HEAD"}); err != nil || got["side"] != nil {
		t.Fatalf("--side new: anchor %v, err %v; want a plain new-side anchor", got, err)
	}
	for _, tc := range []struct {
		opts    Options
		wantErr string
	}{
		{Options{AnchorFile: "a.go", AnchorSide: "old"}, "--side old needs --line"},
		{Options{AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "left"}, `--side "left"`},
	} {
		if _, _, err := buildCommentAnchor(context.Background(), nil, tc.opts); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%+v: err = %v; want %q", tc.opts, err, tc.wantErr)
		}
	}
}

// An LGTM refused for an agent token prints the server's next step; any
// other refusal is left as it is.
func TestAgentLGTMNext(t *testing.T) {
	body := `{"error":{"code":"person_lgtm","message":"carol approved R1 with a person's token, and an agent token can't replace that LGTM","details":{"review_id":"R1","required_action":"leave carol's LGTM, or ask carol to change it in the browser or with their own gs profile"}}}`
	got := agentLGTMNext(apiError(403, []byte(body))).Error()
	want := "R1: carol approved R1 with a person's token, and an agent token can't replace that LGTM (person_lgtm)\nnext: leave carol's LGTM, or ask carol to change it in the browser or with their own gs profile"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	other := apiError(409, []byte(`{"error":{"code":"lgtm_outdated","message":"old","details":{"required_action":"x"}}}`))
	if agentLGTMNext(other) != other {
		t.Errorf("lgtm_outdated was changed: %v", agentLGTMNext(other))
	}
}
