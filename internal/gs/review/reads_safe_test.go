package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// gs review comments prints comment bodies and display names escaped: a
// body with an ESC sequence cannot recolor or clear the reader's terminal.
func TestRunCommentsEscapesControlCharacters(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"review_id": "R1", "title": "t\x1b]0;owned\x07",
			"comments": []map[string]any{{"comment_id": "01HV0000000000000000000CMT", "body": "hi\x1b[2J\rthere\u009b",
				"author": map[string]any{"name": "Eve\x1b[31m"}}},
		})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", ReviewID: "R1", Comments: true, Stdout: &buf}); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if strings.ContainsAny(got, "\x1b\r\u009b") {
		t.Fatalf("raw control characters in %q", got)
	}
	for _, want := range []string{`hi\x1b[2J\rthere\u009b`, `Eve\x1b[31m`} {
		if !strings.Contains(got, want) {
			t.Errorf("comments %q do not show %q", got, want)
		}
	}
}

// gs review comments says where each anchored thread sits, and which side
// of the diff its lines count on.
func TestCommentWhere(t *testing.T) {
	line := func(file string, start, end int, side string) commentAnchor {
		return commentAnchor{Kind: "line", File: file, StartLine: start, EndLine: end, Side: side}
	}
	active := func(a commentAnchor) *commentAnchor {
		a.Status = "active"
		return &a
	}
	for _, tc := range []struct {
		name string
		cm   aggregateComment
		want string
	}{
		{"review-wide", aggregateComment{Anchor: commentAnchor{Kind: "review"}}, ""},
		{"file", aggregateComment{Anchor: commentAnchor{Kind: "file", File: "a.go"}, Display: &commentAnchor{Status: "active", File: "a.go"}}, "a.go"},
		{"moved line", aggregateComment{Anchor: line("a.go", 3, 3, ""), Display: active(line("a.go", 7, 7, ""))}, "a.go:7"},
		{"range", aggregateComment{Anchor: line("a.go", 3, 5, ""), Display: active(line("a.go", 3, 5, ""))}, "a.go:3-5"},
		{"removed line", aggregateComment{Anchor: line("a.go", 4, 4, "old"), Display: active(line("a.go", 4, 4, "old"))}, "a.go:4 (old)"},
		{"outdated", aggregateComment{Anchor: line("a.go", 4, 4, "old"), Display: &commentAnchor{Status: "outdated", File: "a.go", StartLine: 9}}, "a.go:4 (old) (outdated)"},
		{"no display", aggregateComment{Anchor: line("a.go", 2, 2, "")}, "a.go:2"},
	} {
		if got := commentWhere(tc.cm); got != tc.want {
			t.Errorf("%s: commentWhere = %q; want %q", tc.name, got, tc.want)
		}
	}
}

// Every thread root prints five tab-separated fields (id, state, author,
// location, body): a review-wide root has an empty location, so a script
// splitting on tabs finds the body in the same field for every root.
func TestRunCommentsRootRowsHaveFiveFields(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"review_id": "R1",
			"comments": []map[string]any{
				{"comment_id": "01HV0000000000000000000AAA", "body": "review-wide", "anchor": map[string]any{"kind": "review"}},
				{"comment_id": "01HV0000000000000000000BBB", "body": "on a line",
					"anchor":  map[string]any{"kind": "line", "file": "a.go", "start_line": 3, "end_line": 3},
					"display": map[string]any{"status": "active", "file": "a.go", "start_line": 3, "end_line": 3}},
			},
		})
	})
	cfg, _ := newStub(t, mux)
	var buf bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", ReviewID: "R1", Comments: true, Stdout: &buf}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines %q; want 2 roots", len(lines), buf.String())
	}
	for i, want := range []struct{ where, body string }{{"", "review-wide"}, {"a.go:3", "on a line"}} {
		f := strings.Split(lines[i], "\t")
		if len(f) != 5 || f[3] != want.where || f[4] != want.body {
			t.Errorf("row %q: fields %q; want 5 fields with location %q and body %q", lines[i], f, want.where, want.body)
		}
	}
}
