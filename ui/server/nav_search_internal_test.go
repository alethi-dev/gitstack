package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/searchmatch"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// navSearchTestRepo creates <root>/<ns>/<name>.git holding one main commit
// with files, and returns its bare path.
func navSearchTestRepo(t *testing.T, root, ns, name string, files ...string) string {
	t.Helper()
	bare := repotest.Path(root, ns, name)
	work := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	run(root, "init", "--bare", "--initial-branch=main", bare)
	run(work, "init", "--initial-branch=main")
	run(work, "config", "user.name", "Test")
	run(work, "config", "user.email", "test@example.com")
	for _, f := range files {
		p := filepath.Join(work, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(work, "add", ".")
	run(work, "commit", "-m", "seed")
	run(work, "push", bare, "HEAD:refs/heads/main")
	return bare
}

func navSearchTestReview(t *testing.T, bare, id, title, status string) {
	t.Helper()
	rv := &store.Review{
		ReviewID: id, Repo: "alice/app", BranchName: "feature", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01J0000000000000000000000A", Title: title,
		Status: status, CreatedAt: "2026-09-01T00:00:00Z",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: strings.Repeat("2", 40), TipTreeSHA: strings.Repeat("3", 40),
			BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
			CommitSHAs: []string{strings.Repeat("2", 40)}, BranchPushID: "p1",
			CreatedAt: "2026-09-01T00:00:00Z", PushedByULID: "01J0000000000000000000000A",
		}},
	}
	if status == store.StatusLanded {
		rv.LandedAt = "2026-09-02T00:00:00Z"
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatalf("SaveReview %s: %v", id, err)
	}
}

func TestNavSearchFiles_FileNameMatchesRankFirstAndCapAtGroupMax(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	navSearchTestRepo(t, root, "alice", "app",
		"ui/sse/bus.ts",
		"ui/widgets/shared/sse.test.ts",
		"ui/widgets/shared/sse.ts",
		"docs/SSE.md",
		"a/b/c/d/sse-long-name.go",
		"x/sse1.go", "x/sse2.go", "x/sse3.go",
		"README.md",
	)
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	got := navSearchTestFiles(t, s, rec, "SSE")
	var paths []string
	for _, f := range got {
		paths = append(paths, f.Path)
		if f.Rev != "main" || f.Namespace != "alice" || f.RepoName != "app" {
			t.Errorf("file row %+v: want alice/app on main", f)
		}
	}
	want := []string{"x/sse1.go", "x/sse2.go", "x/sse3.go", "docs/SSE.md", "a/b/c/d/sse-long-name.go"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v\nwant    %v", paths, want)
	}
	// A directory-only match still turns up when nothing better fills the
	// group, ahead of a path that only holds the query's words apart.
	got = navSearchTestFiles(t, s, rec, "sse/b")
	if len(got) != 2 || got[0].Path != "ui/sse/bus.ts" || got[1].Path != "a/b/c/d/sse-long-name.go" {
		t.Fatalf("dir match = %+v", got)
	}
	// Separators are one, and words match in any order.
	for _, q := range []string{"sse long name", "name long", "SHARED_sse"} {
		got = navSearchTestFiles(t, s, rec, q)
		if len(got) == 0 {
			t.Errorf("%q found nothing", q)
		}
	}
}

// A query's letters in order find a path, below every literal match, and
// the best-placed letters (word starts, the file name) rank first.
func TestNavSearchFiles_FuzzyMatchesRankLast(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	navSearchTestRepo(t, root, "alice", "app",
		"ui/server/nav_search_handler.go",
		"ui/server/nav_search.go",
		"internal/annoyingly_shaped.go",
		"docs/nsh.md",
	)
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	var paths []string
	for _, f := range navSearchTestFiles(t, s, rec, "nsh") {
		paths = append(paths, f.Path)
	}
	want := []string{"docs/nsh.md", "ui/server/nav_search_handler.go", "ui/server/nav_search.go", "internal/annoyingly_shaped.go"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v\nwant    %v", paths, want)
	}
	// Two letters are too few to match fuzzily.
	if got := navSearchTestFiles(t, s, rec, "ns"); len(got) != 1 || got[0].Path != "docs/nsh.md" {
		t.Fatalf("ns = %+v; want the literal match only", got)
	}
}

func TestNavSearchFiles_EmptyRepoFindsNothing(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "alice", "empty")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	s := &Server{opts: Options{RepoRoot: root}}
	if got := navSearchTestFiles(t, s, &registry.Repo{ID: repotest.ID("alice", "empty"), Namespace: "alice", Name: "empty"}, "a"); len(got) != 0 {
		t.Fatalf("empty repo files = %+v", got)
	}
}

func TestNavSearchFiles_IndexFollowsTheBranchTip(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "one.go")
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	if got := navSearchTestFiles(t, s, rec, "two"); len(got) != 0 {
		t.Fatalf("before push: %+v", got)
	}
	// Push a new tip carrying another file: the cached list must not
	// answer for it.
	work := t.TempDir()
	for _, args := range [][]string{
		{"clone", bare, "."},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if out, err := gitIn(work, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "two.go"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "two"}, {"push", "origin", "HEAD:refs/heads/main"}} {
		if out, err := gitIn(work, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if got := navSearchTestFiles(t, s, rec, "two"); len(got) != 1 {
		t.Fatalf("after push: %+v", got)
	}
}

// navSearchTestFiles runs a file search at rec's default branch, resolved
// the way the handler resolves an empty rev.
func navSearchTestFiles(t *testing.T, s *Server, rec *registry.Repo, query string) []navSearchFile {
	t.Helper()
	rev, sha := s.navSearchRev(context.Background(), rec, "")
	if sha == "" {
		return nil
	}
	rows, _ := s.navSearchFiles(context.Background(), rec, rev, sha, query, navSearchGroupMax)
	return rows
}

func gitIn(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

func TestNavSearchReviews_ExactIDFirstThenPrefixThenTitle(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	navSearchTestReview(t, bare, "R8", "first slice", store.StatusLanded)
	navSearchTestReview(t, bare, "R81", "second slice", store.StatusOpen)
	navSearchTestReview(t, bare, "R82", "third slice", store.StatusAbandoned)
	navSearchTestReview(t, bare, "R90", "mentions r8 in its title", store.StatusOpen)
	navSearchTestReview(t, bare, "R91", "unrelated", store.StatusOpen)
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	p := navSearchParams{Query: "r8", Kind: navSearchKindAll, Repo: rec}

	got := s.navSearchReviews(context.Background(), nil, p)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ReviewID)
	}
	if want := "R8,R81,R82,R90"; strings.Join(ids, ",") != want {
		t.Fatalf("ids = %v; want %s", ids, want)
	}
	if !got[0].Exact || got[1].Exact {
		t.Errorf("only R8 is the exact match: %+v", got)
	}
	if got[0].Status != store.StatusLanded {
		t.Errorf("R8 status = %q", got[0].Status)
	}

	// A title query ranks open reviews first, then the newest.
	got = s.navSearchReviews(context.Background(), nil, navSearchParams{Query: "SLICE", Kind: navSearchKindAll, Repo: rec})
	ids = ids[:0]
	for _, r := range got {
		ids = append(ids, r.ReviewID)
	}
	if want := "R81,R82,R8"; strings.Join(ids, ",") != want {
		t.Fatalf("title ids = %v; want %s", ids, want)
	}
}

// Titles match their words in any order and separators aside, below
// titles holding the query as typed.
func TestNavSearchReviews_TitleWordsMatchInAnyOrder(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	navSearchTestReview(t, bare, "R1", "proration: billing for upgrades", store.StatusOpen)
	navSearchTestReview(t, bare, "R2", "billing proration service", store.StatusOpen)
	navSearchTestReview(t, bare, "R3", "sse-bus: one stream", store.StatusOpen)
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	ids := func(q string) string {
		var out []string
		for _, r := range s.navSearchReviews(context.Background(), nil, navSearchParams{Query: q, Kind: navSearchKindAll, Repo: rec}) {
			out = append(out, r.ReviewID)
		}
		return strings.Join(out, ",")
	}
	if got := ids("billing proration"); got != "R2,R1" {
		t.Errorf("billing proration = %s; want the phrase R2, then R1 by its words", got)
	}
	if got := ids("SSE bus"); got != "R3" {
		t.Errorf("SSE bus = %s; want R3", got)
	}
}

func TestNavSearchReviews_IndexSeesARetitledReview(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	navSearchTestReview(t, bare, "R1", "old words", store.StatusOpen)
	s := &Server{opts: Options{RepoRoot: root}}
	p := navSearchParams{Query: "fresh", Kind: navSearchKindAll, Repo: &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}}
	if got := s.navSearchReviews(context.Background(), nil, p); len(got) != 0 {
		t.Fatalf("before retitle: %+v", got)
	}
	rv, sha, err := storetest.LoadReview(context.Background(), bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	rv.Title = "fresh words"
	if _, err := storetest.SaveReview(context.Background(), bare, rv, sha); err != nil {
		t.Fatal(err)
	}
	if got := s.navSearchReviews(context.Background(), nil, p); len(got) != 1 || got[0].Title != "fresh words" {
		t.Fatalf("after retitle: %+v", got)
	}
}

// A stack description matches every review on its branch, below title
// matches, and the row carries the description around the match.
func TestNavSearchReviews_StackDescriptionMatchesBelowTitles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	navSearchTestReview(t, bare, "R1", "billing model", store.StatusOpen)
	navSearchTestReview(t, bare, "R2", "proration for invoices", store.StatusOpen)
	desc := "Moves invoicing to Stripe.\n\nEach review lands on its own; the proration\n  math is covered by table tests and nothing else changes for existing customers."
	if err := storetest.SetBranchDescription(ctx, bare, "feature", desc, ""); err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}

	got := s.navSearchReviews(ctx, nil, navSearchParams{Query: "proration", Kind: navSearchKindAll, Repo: rec})
	if len(got) != 2 || got[0].ReviewID != "R2" || got[1].ReviewID != "R1" {
		t.Fatalf("got %+v; want the title match R2, then R1 by its description", got)
	}
	if got[0].Snippet != "" {
		t.Errorf("a title match carries no snippet: %q", got[0].Snippet)
	}
	want := "…Each review lands on its own; the proration math is covered by table tests and nothing else changes for existing customers."
	if got[1].Snippet != want {
		t.Errorf("snippet = %q\nwant      %q", got[1].Snippet, want)
	}
}

// Editing a stack description refreshes the cached index even though no
// review meta moved.
func TestNavSearchReviews_IndexSeesAnEditedDescription(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := repocachetest.Root(t)
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	navSearchTestReview(t, bare, "R1", "billing model", store.StatusOpen)
	s := &Server{opts: Options{RepoRoot: root}}
	p := navSearchParams{Query: "quokka", Kind: navSearchKindAll, Repo: &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}}
	if got := s.navSearchReviews(ctx, nil, p); len(got) != 0 {
		t.Fatalf("before the description: %+v", got)
	}
	if err := storetest.SetBranchDescription(ctx, bare, "feature", "the quokka plan", ""); err != nil {
		t.Fatal(err)
	}
	if got := s.navSearchReviews(ctx, nil, p); len(got) != 1 || got[0].Snippet != "the quokka plan" {
		t.Fatalf("after setting it: %+v", got)
	}
	if err := storetest.SetBranchDescription(ctx, bare, "feature", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := s.navSearchReviews(ctx, nil, p); len(got) != 0 {
		t.Fatalf("after clearing it: %+v", got)
	}
}

func TestNavSearchScopedID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		q, repo, id string
		ok          bool
	}{
		{"app R12", "app", "R12", true},
		{"alice/app r12", "alice/app", "R12", true},
		{"app#R12", "app", "R12", true},
		{"  app   R12", "app", "R12", true},
		{"R12", "", "", false},
		{" R12", "", "", false},
		{"my app R12", "", "", false},
		{"app 12", "", "", false},
		{"app R12~1", "", "", false},
	} {
		repo, id, ok := navSearchScopedID(tc.q)
		if repo != tc.repo || id != tc.id || ok != tc.ok {
			t.Errorf("navSearchScopedID(%q) = %q, %q, %v; want %q, %q, %v", tc.q, repo, id, ok, tc.repo, tc.id, tc.ok)
		}
	}
}

func TestNavSearchSnippet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ desc, q, want string }{
		{"short text", "text", "short text"},
		// Both ends cut between words.
		{
			"one two three four five six seven eight nine ten eleven twelve needle thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty twentyone",
			"needle",
			"…six seven eight nine ten eleven twelve needle thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty twentyone",
		},
		// A word longer than the window is dropped rather than cut.
		{strings.Repeat("a", 50) + " needle " + strings.Repeat("b", 100), "needle", "…needle…"},
		// Multi-byte runes at the cut points stay whole.
		{strings.Repeat("é", 30) + "needle", "needle", "…" + strings.Repeat("é", 20) + "needle"},
	} {
		if got := navSearchSnippet(tc.desc, searchmatch.Fold(tc.desc), searchmatch.New(tc.q)); got != tc.want {
			t.Errorf("navSearchSnippet(%q, %q) = %q; want %q", tc.desc, tc.q, got, tc.want)
		}
	}
}

func TestFingerprintCache_MissesOnNewFingerprintAndStaysBounded(t *testing.T) {
	t.Parallel()
	c := newFingerprintCache[int](2)
	c.put("a", "f1", 1)
	if v, ok := c.get("a", "f1"); !ok || v != 1 {
		t.Fatalf("get = %v, %v", v, ok)
	}
	if _, ok := c.get("a", "f2"); ok {
		t.Fatal("a different fingerprint answered")
	}
	c.put("b", "f", 2)
	c.put("c", "f", 3)
	if _, ok := c.get("a", "f1"); ok {
		t.Fatal("oldest entry survived past the cap")
	}
	if len(c.entries) != 2 {
		t.Fatalf("entries = %d; want 2", len(c.entries))
	}
}

func TestNavSearchQueryAndKindParsing(t *testing.T) {
	t.Parallel()
	if got := parseNavSearchKind("files"); got != navSearchKindFiles {
		t.Errorf("files = %q", got)
	}
	if got := parseNavSearchKind("bogus"); got != navSearchKindAll {
		t.Errorf("bogus = %q", got)
	}
	if got := normalizeNavSearchQuery("  sse \n"); got != "sse" {
		t.Errorf("trim = %q", got)
	}
	if got := normalizeNavSearchQuery(strings.Repeat("é", navSearchQueryMax+5)); len([]rune(got)) != navSearchQueryMax {
		t.Errorf("cap = %d runes", len([]rune(got)))
	}
}

func TestNavSearchSHAPrefix(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]string{
		"8cdd":                   "8cdd",
		"8CDD4450":               "8cdd4450",
		strings.Repeat("a", 40):  strings.Repeat("a", 40),
		"8cd":                    "",
		strings.Repeat("a", 41):  "",
		"8cdg":                   "",
		"--output=x":             "",
		"8cdd 4450":              "",
		"HEAD":                   "",
		"8cdd^{tree}":            "",
		"main":                   "",
		"R8cd":                   "",
		"8cdd\n":                 "",
		"abcd.":                  "",
		"ffff" + "\x00":          "",
		"0123456789abcdefABCDEF": "0123456789abcdefabcdef",
	} {
		got, ok := navSearchSHAPrefix(q)
		if ok != (want != "") || got != want {
			t.Errorf("navSearchSHAPrefix(%q) = %q, %v; want %q", q, got, ok, want)
		}
	}
}

// navSearchCommitRepo builds alice/app with two commits on main and
// returns its bare path and the commits' ids, oldest first.
func navSearchCommitRepo(t *testing.T, root string) (string, []string) {
	t.Helper()
	bare := navSearchTestRepo(t, root, "alice", "app", "README.md")
	work := t.TempDir()
	for _, args := range [][]string{
		{"clone", "-q", bare, work},
		{"-C", work, "config", "user.name", "Test"},
		{"-C", work, "config", "user.email", "test@example.com"},
		{"-C", work, "commit", "-q", "--allow-empty", "-m", "second: the subject line", "-m", "body"},
		{"-C", work, "push", "-q", "origin", "HEAD:refs/heads/main"},
	} {
		if out, err := gitIn(root, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	out, err := gitIn(root, "--git-dir", bare, "rev-list", "--reverse", "main")
	if err != nil {
		t.Fatalf("rev-list: %v\n%s", err, out)
	}
	return bare, strings.Fields(string(out))
}

func TestNavSearchCommits_FindsCommitsByIDPrefixWithTheirLandedReview(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare, shas := navSearchCommitRepo(t, root)
	rv := &store.Review{
		ReviewID: "R7", Repo: "alice/app", BranchName: "feature", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01J0000000000000000000000A", Title: "second",
		Status: store.StatusLanded, CreatedAt: "2026-09-01T00:00:00Z", LandedAt: "2026-09-02T00:00:00Z",
		LandedCommitSHA: shas[1],
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: shas[1], TipTreeSHA: strings.Repeat("3", 40),
			BaseSHA: shas[0], BaseTreeSHA: strings.Repeat("5", 40),
			CommitSHAs: []string{shas[1]}, BranchPushID: "p1",
			CreatedAt: "2026-09-01T00:00:00Z", PushedByULID: "01J0000000000000000000000A",
		}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}

	got := s.navSearchCommits(context.Background(), rec, shas[1][:7])
	if len(got) != 1 || got[0].SHA != shas[1] {
		t.Fatalf("prefix of the second commit = %+v; want %s", got, shas[1])
	}
	if got[0].Subject != "second: the subject line" || got[0].ReviewID != "R7" || got[0].When.IsZero() {
		t.Errorf("row = %+v; want its subject, R7, and a date", got[0])
	}
	// The full id works too, in either case; the first commit landed no
	// review.
	got = s.navSearchCommits(context.Background(), rec, strings.ToUpper(shas[0]))
	if len(got) != 1 || got[0].SHA != shas[0] || got[0].ReviewID != "" || got[0].Subject != "seed" {
		t.Fatalf("full id of the first commit = %+v", got)
	}

	// A tree or blob id is not a commit.
	tree, err := gitIn(root, "--git-dir", bare, "rev-parse", shas[0]+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.navSearchCommits(context.Background(), rec, strings.TrimSpace(string(tree))); len(got) != 0 {
		t.Errorf("a tree id found commits: %+v", got)
	}
	// Anything that is not 4 to 40 hex digits never reaches git.
	for _, q := range []string{"--all", "main", shas[0][:3], "HEAD~1"} {
		if got := s.navSearchCommits(context.Background(), rec, q); len(got) != 0 {
			t.Errorf("q=%q found %+v", q, got)
		}
	}

	// The landed review shows under Reviews for its commit's id, marked.
	reviews := s.navSearchReviews(context.Background(), nil, navSearchParams{Query: shas[1][:8], Kind: navSearchKindAll, Repo: rec})
	if len(reviews) != 1 || reviews[0].ReviewID != "R7" || !reviews[0].LandedMatch {
		t.Fatalf("reviews for the landed commit = %+v; want R7 marked landed", reviews)
	}
	if reviews := s.navSearchReviews(context.Background(), nil, navSearchParams{Query: shas[0][:8], Kind: navSearchKindAll, Repo: rec}); len(reviews) != 0 {
		t.Errorf("a commit no review landed found reviews: %+v", reviews)
	}
}
