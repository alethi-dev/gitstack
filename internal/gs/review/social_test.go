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
// "line" vs "range" mismatch (issue #272) fails here rather than as an
// invalid_anchor from the server.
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
			got, err := buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: tc.line})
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
	_, err := buildCommentAnchor(context.Background(), nil, Options{AnchorLine: "3:5"})
	if err == nil || !strings.Contains(err.Error(), "--line requires --file") {
		t.Fatalf("err = %v; want --line requires --file", err)
	}
}

// --side old marks the line as a line of the diff's base. Without --commit
// it sends the base `gs review diff` draws the patchset's diff against (the
// patchset's recorded base_sha); with --commit the named base rides along
// as sent.
func TestBuildCommentAnchorOldSide(t *testing.T) {
	wd, head := gitRepoFixture(t)
	const base = "0123456789abcdef0123456789abcdef01234567"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R2", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"review_id": "R2", "base_branch": "main",
			"patchsets": []map[string]any{{"num": 1, "kind": "initial", "base_sha": base, "tip_sha": head}},
		})
	})
	cfg, _ := newStub(t, mux)
	got, err := buildCommentAnchor(context.Background(), &client{cfg: cfg},
		Options{RepoName: "demo", ReviewID: "R2", Workdir: wd, AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if got["commit_sha"] != base || got["side"] != "old" || got["kind"] != "line" || got["start_line"] != 4 {
		t.Fatalf("anchor = %v; want an old-side line 4 at the patchset base %s", got, base)
	}

	got, err = buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: "2:3", AnchorSide: "old", AnchorCommit: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if got["commit_sha"] != head || got["side"] != "old" || got["kind"] != "range" || got["start_line"] != 2 || got["end_line"] != 3 {
		t.Fatalf("anchor = %v; want an old-side range 2:3 at %s", got, head)
	}

	if got, err := buildCommentAnchor(context.Background(), nil, Options{AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "new"}); err != nil || got["side"] != nil {
		t.Fatalf("--side new: anchor %v, err %v; want a plain new-side anchor", got, err)
	}
	for _, tc := range []struct {
		opts    Options
		wantErr string
	}{
		{Options{AnchorFile: "a.go", AnchorSide: "old"}, "--side old needs --line"},
		{Options{AnchorFile: "a.go", AnchorLine: "4", AnchorSide: "left"}, `--side "left"`},
	} {
		if _, err := buildCommentAnchor(context.Background(), nil, tc.opts); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%+v: err = %v; want %q", tc.opts, err, tc.wantErr)
		}
	}
}
