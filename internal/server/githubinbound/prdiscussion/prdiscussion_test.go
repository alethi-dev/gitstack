package prdiscussion

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

type fakeSource struct {
	reviews      []githubinbound.PRReview
	comments     []githubinbound.IssueComment
	inline       []githubinbound.PRReviewComment
	reviewsErr   error
	commentsErr  error
	inlineErr    error
	gotNS, gotNm string
	gotNumber    int
}

func (f *fakeSource) ListPRReviews(_ context.Context, ns, name string, number int) ([]githubinbound.PRReview, error) {
	f.gotNS, f.gotNm, f.gotNumber = ns, name, number
	return f.reviews, f.reviewsErr
}

func (f *fakeSource) ListComments(_ context.Context, _, _ string, _ int) ([]githubinbound.IssueComment, error) {
	return f.comments, f.commentsErr
}

func (f *fakeSource) ListPRReviewComments(_ context.Context, _, _ string, _ int) ([]githubinbound.PRReviewComment, error) {
	return f.inline, f.inlineErr
}

func TestBuildInterleavesTheDiscussionInTimeOrder(t *testing.T) {
	t.Parallel()
	src := &fakeSource{
		reviews: []githubinbound.PRReview{
			{GitHubID: 7, State: "changes_requested", Body: "please fix", AuthorLogin: "rev", SubmittedAt: "2026-12-18T10:03:00Z"},
			{GitHubID: 8, State: "commented", Body: "", SubmittedAt: "2026-12-18T10:00:30Z"},
		},
		comments: []githubinbound.IssueComment{
			{GitHubID: 11, Body: "summary", AuthorLogin: "greptile", CreatedAt: "2026-12-18T10:00:00Z"},
			{GitHubID: 12, Body: "gone", Deleted: true, CreatedAt: "2026-12-18T10:00:10Z"},
		},
		inline: []githubinbound.PRReviewComment{
			{GitHubID: 21, Body: "P2", AuthorLogin: "greptile", Path: ".gitignore", Line: 3, Side: "RIGHT", CreatedAt: "2026-12-18T10:01:00Z"},
			{GitHubID: 22, InReplyToID: 21, Body: "fixed", AuthorLogin: "contrib", Path: ".gitignore", Line: 3, Side: "RIGHT", CreatedAt: "2026-12-18T10:02:00Z"},
			{GitHubID: 23, Body: "removed line", Path: "a.go", Line: 9, Side: "LEFT", CreatedAt: "2026-12-18T10:04:00Z"},
		},
	}
	d := Build(context.Background(), src, "grind", "tui", 180)
	if src.gotNS != "grind" || src.gotNm != "tui" || src.gotNumber != 180 {
		t.Fatalf("read %s/%s #%d", src.gotNS, src.gotNm, src.gotNumber)
	}
	var ids []string
	for _, e := range d.Entries {
		ids = append(ids, e.Comment.CommentID)
	}
	want := []string{"gh-conv-11", "gh-rc-21", "gh-rc-22", "gh-rev-7", "gh-rc-23"}
	if len(ids) != len(want) {
		t.Fatalf("ids = %v; want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids = %v; want %v", ids, want)
		}
	}
	// One conversation comment and two inline thread roots; the reply and
	// the formal review start no thread.
	if d.Threads != 3 {
		t.Errorf("Threads = %d; want 3", d.Threads)
	}

	byID := map[string]Entry{}
	for _, e := range d.Entries {
		byID[e.Comment.CommentID] = e
	}
	if e := byID["gh-rev-7"]; e.ReviewState != "changes_requested" || e.Comment.Body != "please fix" || e.Comment.Anchor.Kind != ops.AnchorReview {
		t.Errorf("formal review = %+v", e)
	}
	root := byID["gh-rc-21"].Comment
	if root.Anchor.Kind != ops.AnchorLine || root.Anchor.File != ".gitignore" || root.Anchor.StartLine != 3 || root.Display == nil {
		t.Errorf("inline root = %+v", root)
	}
	if reply := byID["gh-rc-22"].Comment; reply.ParentID != "gh-rc-21" {
		t.Errorf("reply parent = %q", reply.ParentID)
	}
	if old := byID["gh-rc-23"].Comment; old.Anchor.Side != ops.SideOld || old.Display.Side != string(ops.SideOld) {
		t.Errorf("LEFT side comment = %+v", old)
	}
	if a := byID["gh-conv-11"].Comment.Author; a.Handle != "greptile" || a.Name != "greptile" {
		t.Errorf("author = %+v", a)
	}
}

func TestBuildKeepsWhatItCouldRead(t *testing.T) {
	t.Parallel()
	src := &fakeSource{
		reviewsErr: errors.New("boom"),
		comments:   []githubinbound.IssueComment{{GitHubID: 1, Body: "hi", CreatedAt: "2026-12-18T10:00:00Z"}},
		inlineErr:  errors.New("boom"),
	}
	d := Build(context.Background(), src, "a", "b", 1)
	if len(d.Entries) != 1 || d.Entries[0].Comment.CommentID != "gh-conv-1" || d.Threads != 1 {
		t.Fatalf("got %+v", d)
	}
}

func TestReviewIsNoise(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rv   githubinbound.PRReview
		want bool
	}{
		{"empty commented wrapper", githubinbound.PRReview{State: "commented", Body: ""}, true},
		{"whitespace commented wrapper", githubinbound.PRReview{State: "commented", Body: "  \n\t"}, true},
		{"commented with overview body", githubinbound.PRReview{State: "commented", Body: "overview"}, false},
		{"bare approval", githubinbound.PRReview{State: "approved", Body: ""}, false},
		{"bare changes requested", githubinbound.PRReview{State: "changes_requested", Body: ""}, false},
		{"bare dismissed", githubinbound.PRReview{State: "dismissed", Body: ""}, false},
		{"deleted", githubinbound.PRReview{State: "approved", Deleted: true}, true},
		{"no state", githubinbound.PRReview{State: "", Body: "x"}, true},
	}
	for _, tc := range cases {
		if got := reviewIsNoise(tc.rv); got != tc.want {
			t.Errorf("%s: reviewIsNoise = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in     string
		prefix string
		id     int64
		ok     bool
	}{
		{"gh-rc-42", InlinePrefix, 42, true},
		{"gh-conv-7", ConversationPrefix, 7, true},
		{"gh-rev-9", ReviewPrefix, 9, true},
		{"gh-rc-0", "", 0, false},
		{"gh-rc-x", "", 0, false},
		{"01HZY3J5Q4Z0000000000000000", "", 0, false},
	}
	for _, c := range cases {
		prefix, id, ok := ParseID(c.in)
		if prefix != c.prefix || id != c.id || ok != c.ok {
			t.Errorf("ParseID(%q) = (%q, %d, %v); want (%q, %d, %v)", c.in, prefix, id, ok, c.prefix, c.id, c.ok)
		}
	}
}
