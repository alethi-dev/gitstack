package reviewslist

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func renderToString(t *testing.T, rows []row) string {
	t.Helper()
	var buf bytes.Buffer
	r := render.New(&buf, render.Options{Plain: true})
	if err := renderList(r, rows); err != nil {
		t.Fatalf("renderList: %v", err)
	}
	return buf.String()
}

func TestKeepDefaultListsAllOpen(t *testing.T) {
	const me, other = "ULID_ME", "ULID_OTHER"
	mine := reviewclient.ReviewSummary{Author: reviewclient.Identity{ULID: me}}
	theirs := reviewclient.ReviewSummary{Author: reviewclient.Identity{ULID: other}}
	reviewing := reviewclient.ReviewSummary{
		Author:    reviewclient.Identity{ULID: other},
		Reviewers: []reviewclient.Identity{{ULID: me}},
	}

	cases := []struct {
		name string
		r    reviewclient.ReviewSummary
		opts Options
		want bool
	}{
		// Default: every review is listed regardless of who is looking,
		// matching the web UI (this is the behavior change).
		{"default keeps others' review", theirs, Options{Me: me}, true},
		{"default keeps own review", mine, Options{Me: me}, true},
		// --mine / --reviewing still narrow to the caller.
		{"mine drops others", theirs, Options{Me: me, Mine: true}, false},
		{"mine keeps own", mine, Options{Me: me, Mine: true}, true},
		{"reviewing drops non-reviewer", theirs, Options{Me: me, Reviewing: true}, false},
		{"reviewing keeps reviewer", reviewing, Options{Me: me, Reviewing: true}, true},
		// --all and a missing caller ULID disable narrowing.
		{"all keeps everything", theirs, Options{Me: me, All: true}, true},
		{"no caller ULID keeps everything", theirs, Options{Mine: true}, true},
	}
	for _, tc := range cases {
		if got := keep(tc.r, tc.opts); got != tc.want {
			t.Errorf("%s: keep=%v want %v", tc.name, got, tc.want)
		}
	}
}

func TestRenderRows(t *testing.T) {
	got := renderToString(t, []row{
		{ID: "R12", Branch: "add-auth", Title: "login UI", Tag: "open"},
		{ID: "R10", Branch: "add-auth", Title: "user model + hashing", Tag: "merged"},
	})
	for _, want := range []string{"R12", "R10", "add-auth", "merged", "open"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	// plain mode must not contain ANSI color codes.
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("plain output must not contain ANSI: %q", got)
	}
	// one row per line, never wrapped.
	if lines := strings.Split(strings.TrimRight(got, "\n"), "\n"); len(lines) != 2 {
		t.Fatalf("expected 2 single lines, got %d:\n%s", len(lines), got)
	}
}

func TestRenderEmpty(t *testing.T) {
	got := renderToString(t, nil)
	if !strings.Contains(got, "no reviews") {
		t.Fatalf("want 'no reviews' message: %s", got)
	}
}
