package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestLastPathCommit(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 3)
	ctx := context.Background()
	for _, tc := range []struct {
		path, want string
		found      bool
	}{
		{"", shas[2], true},          // repo root: the tip
		{"file2.txt", shas[2], true}, // removed by the newest commit
		{"file1.txt", shas[1], true},
		{"file*.txt", "", false},  // literal, not a glob
		{"--output=x", "", false}, // not a clean path
		{"nope/missing.go", "", false},
	} {
		bc, found, err := lastPathCommit(ctx, testLocal(t, bare), testRepo(t, bare), shas[2], tc.path)
		if err != nil || found != tc.found || bc.SHA != tc.want {
			t.Errorf("lastPathCommit(%q) = %q, %v, %v; want %q, %v", tc.path, bc.SHA, found, err, tc.want, tc.found)
		}
	}
}

func TestCodeHistoryURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ rev, path, want string }{
		{"main", "", "/dev/sandbox/history/commits"},
		{"main", "ui/views/history.templ", "/dev/sandbox/history/commits?path=ui%2Fviews%2Fhistory.templ"},
		{"feature", "docs", "/dev/sandbox/history/commits?branch=feature&path=docs"},
		{"0123456789abcdef0123456789abcdef01234567", "a.go", "/dev/sandbox/history/commits?path=a.go"},
	} {
		if got := codeHistoryURL("dev", "sandbox", tc.rev, "main", tc.path); got != tc.want {
			t.Errorf("codeHistoryURL(%q, %q) = %q, want %q", tc.rev, tc.path, got, tc.want)
		}
	}
}
