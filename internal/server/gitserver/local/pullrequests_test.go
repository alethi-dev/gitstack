package local

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

func TestMergePRReviewers(t *testing.T) {
	joel := gitserver.PullRequestReviewer{ULID: "01JOEL", Handle: "joel"}
	dev2 := gitserver.PullRequestReviewer{ULID: "01DEV2", Handle: "dev2"}
	reqs := func(r ...gitserver.PullRequestReviewer) []gitserver.PullRequestReviewer { return r }

	for _, tt := range []struct {
		name           string
		current, prev  []string
		requested      []gitserver.PullRequestReviewer
		wantReviewers  []string
		wantFromGitHub []string
	}{
		{
			name:           "first sync adds every requested account",
			requested:      reqs(joel, dev2),
			wantReviewers:  []string{"01JOEL", "01DEV2"},
			wantFromGitHub: []string{"01JOEL", "01DEV2"},
		},
		{
			name:           "a request removed on GitHub removes that reviewer",
			current:        []string{"01JOEL", "01DEV2"},
			prev:           []string{"01JOEL", "01DEV2"},
			requested:      reqs(dev2),
			wantReviewers:  []string{"01DEV2"},
			wantFromGitHub: []string{"01DEV2"},
		},
		{
			name:          "nobody requested any more empties what GitHub supplied",
			current:       []string{"01JOEL"},
			prev:          []string{"01JOEL"},
			wantReviewers: nil,
		},
		{
			name:           "reviewers added in GitStack are kept",
			current:        []string{"carol", "01JOEL"},
			prev:           []string{"01JOEL"},
			requested:      nil,
			wantReviewers:  []string{"carol"},
			wantFromGitHub: nil,
		},
		{
			name:           "someone GitStack listed by handle is not taken over by GitHub",
			current:        []string{"Joel"},
			requested:      reqs(joel),
			wantReviewers:  []string{"Joel"},
			wantFromGitHub: nil,
		},
		{
			name:          "and so survives GitHub dropping the request",
			current:       []string{"Joel"},
			requested:     nil,
			wantReviewers: []string{"Joel"},
		},
		{
			name:           "someone GitStack listed by ULID stays GitStack's",
			current:        []string{"01JOEL"},
			requested:      reqs(joel),
			wantReviewers:  []string{"01JOEL"},
			wantFromGitHub: nil,
		},
		{
			name:           "a GitHub reviewer removed in GitStack comes back while GitHub still requests them",
			current:        nil,
			prev:           []string{"01JOEL"},
			requested:      reqs(joel),
			wantReviewers:  []string{"01JOEL"},
			wantFromGitHub: []string{"01JOEL"},
		},
		{
			name:           "unchanged input is a fixed point",
			current:        []string{"carol", "01JOEL"},
			prev:           []string{"01JOEL"},
			requested:      reqs(joel),
			wantReviewers:  []string{"carol", "01JOEL"},
			wantFromGitHub: []string{"01JOEL"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotReviewers, gotFromGitHub := mergePRReviewers(tt.current, tt.prev, tt.requested)
			if !slices.Equal(gotReviewers, tt.wantReviewers) || !slices.Equal(gotFromGitHub, tt.wantFromGitHub) {
				t.Fatalf("got reviewers %q fromGitHub %q; want %q / %q",
					gotReviewers, gotFromGitHub, tt.wantReviewers, tt.wantFromGitHub)
			}
		})
	}
}
