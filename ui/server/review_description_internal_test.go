package server

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

func TestReviewDescriptionText(t *testing.T) {
	t.Parallel()
	msg := func(body string) gitserver.CommitMessage { return gitserver.CommitMessage{Subject: "s", Body: body} }
	for _, tc := range []struct {
		name string
		msgs []gitserver.CommitMessage
		want string
	}{
		{"no commits", nil, ""},
		{"subjects only", []gitserver.CommitMessage{msg(""), msg("  \n")}, ""},
		{"one body", []gitserver.CommitMessage{msg("Why it changes.\n\nHow it works.")}, "Why it changes.\n\nHow it works."},
		{
			"bodies in commit order, blank ones left out",
			[]gitserver.CommitMessage{msg("First."), msg(""), msg("Second.")},
			"First.\n\nSecond.",
		},
		{
			"trailer block dropped",
			[]gitserver.CommitMessage{msg("Fixes the clamp.\n\nSigned-off-by: A <a@x>\nCo-authored-by: B <b@x>")},
			"Fixes the clamp.",
		},
		{
			"trailers alone leave nothing",
			[]gitserver.CommitMessage{msg("Reviewed-on: https://gitstack.sh/a/b/reviews/R1"), msg("Body.")},
			"Body.",
		},
		{
			"cherry-pick line is a trailer",
			[]gitserver.CommitMessage{msg("Body.\n\n(cherry picked from commit 0123abc)")},
			"Body.",
		},
		{
			"a last paragraph with prose stays",
			[]gitserver.CommitMessage{msg("Body.\n\nNote: this is prose\nthat wraps onto a second line.")},
			"Body.\n\nNote: this is prose\nthat wraps onto a second line.",
		},
		{
			"a trailer-looking line mid-body stays",
			[]gitserver.CommitMessage{msg("See: the design doc.\n\nMore text.")},
			"See: the design doc.\n\nMore text.",
		},
		{"CRLF bodies", []gitserver.CommitMessage{msg("Body.\r\n\r\nSigned-off-by: A <a@x>\r\n")}, "Body."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reviewDescriptionText(tc.msgs); got != tc.want {
				t.Errorf("reviewDescriptionText = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStackDescriptionHeadline(t *testing.T) {
	t.Parallel()
	long := "When you fix a review low in a stack, the reviews above it get moved on top of your fix, and their approvals used to reset."
	for _, tc := range []struct {
		name, raw, head, rest string
	}{
		{"title line then a paragraph", "Approve CI on a lane\n\nA lane runs no CI until a writer approves it.", "Approve CI on a lane", "A lane runs no CI until a writer approves it."},
		{"markdown heading", "## Lane CI\nBody.", "Lane CI", "Body."},
		{"one paragraph has no heading", long, "", long},
		{"a long first line is a paragraph", long + "\n\nMore.", "", long + "\n\nMore."},
		{"a single short line has no heading", "Billing.", "", "Billing."},
		{"a list is not a heading", "- one\n- two", "", "- one\n- two"},
		{"a code fence is not a heading", "```\ncode\n```", "", "```\ncode\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, rest := stackDescriptionHeadline(tc.raw)
			if head != tc.head || rest != tc.rest {
				t.Errorf("stackDescriptionHeadline = %q, %q; want %q, %q", head, rest, tc.head, tc.rest)
			}
		})
	}
}

func TestReviewDescriptionNeedsClamp(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 70)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"one short paragraph", "Why it changes.", false},
		{"a second block", "Why it changes.\n\n- one\n- two", true},
		{"a first paragraph past three lines", long, true},
	} {
		if got := reviewDescriptionNeedsClamp(tc.text); got != tc.want {
			t.Errorf("%s: reviewDescriptionNeedsClamp = %v, want %v", tc.name, got, tc.want)
		}
	}
}
