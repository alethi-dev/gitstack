package activity

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var commitRepo = repotest.RepoID("acme", "widgets")

// commitFixture is an index over a fresh repo acme/widgets, whose main
// holds one commit by alice, and users alice (New York) and bob (UTC).
type commitFixture struct {
	ix   *CommitIndex
	rec  *Recorder
	db   *sql.DB
	bare string
	t    *testing.T
}

func newCommitFixture(t *testing.T) *commitFixture {
	t.Helper()
	r, sqlDB := newTestRecorder(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle, email, github_id, github_login, time_zone) VALUES
		('A', 'alice', 'alice@example.com', 101, 'alice', 'America/New_York'),
		('B', 'bob', 'bob@example.com', 0, '', '')`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bare := repotest.Path(root, "acme", "widgets")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	storeOnCore(t, bare)
	gitSide := local.New(root)
	f := &commitFixture{ix: NewCommitIndex(r, gitSide, gitSide), rec: r, db: sqlDB, bare: bare, t: t}
	f.commit("main", "", "Alice <alice@example.com>", "2026-10-01T12:00:00Z")
	return f
}

// commit writes one commit onto branch (parent "" = the branch's tip, or
// a root commit on a new branch), sends it on to the core, and returns
// its id.
func (f *commitFixture) commit(branch, parent, ident, when string) string {
	f.t.Helper()
	if parent == "" {
		parent = f.tip(branch)
	}
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		f.t.Fatal(err)
	}
	gittest.WriteCommits(f.t, f.bare, gittest.Commit{
		Ref: "refs/heads/" + branch, Parent: parent, Message: "c " + when, Ident: ident, When: at,
		Files: map[string]string{"f": ident + when},
	})
	sendToCore(f.t, f.bare, "refs/heads/"+branch)
	return f.tip(branch)
}

// tip is branch's tip, "" when it does not exist.
func (f *commitFixture) tip(branch string) string {
	out, err := exec.Command("git", "--git-dir", f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (f *commitFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", f.bare}, args...)...)
	// CI has no git identity; the merge commits need one.
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *commitFixture) index(branch string, rebuild bool) IndexResult {
	f.t.Helper()
	res, err := f.ix.Index(context.Background(), CommitTarget{Repo: commitRepo, Branch: branch}, rebuild)
	if err != nil {
		f.t.Fatalf("Index: %v", err)
	}
	return res
}

// commits is user's commit count per day in the fixture repo.
func (f *commitFixture) commits(user string) map[string]int {
	f.t.Helper()
	rows, err := f.rec.Days(context.Background(), user, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range rows {
		if r.RepoID == commitRepo.ID && r.Commits > 0 {
			out[r.Day] = int(r.Commits)
		}
	}
	return out
}

func (f *commitFixture) want(user string, want map[string]int) {
	f.t.Helper()
	got := f.commits(user)
	if len(got) != len(want) {
		f.t.Fatalf("%s commits = %v, want %v", user, got, want)
	}
	for d, n := range want {
		if got[d] != n {
			f.t.Fatalf("%s commits = %v, want %v", user, got, want)
		}
	}
}

func (f *commitFixture) storedTip() string {
	f.t.Helper()
	st, err := db.New(f.db).GetRepoCommitIndex(context.Background(), commitRepo.ID)
	if err != nil {
		return ""
	}
	return st.Tip
}

func TestCommitIndexFastForward(t *testing.T) {
	f := newCommitFixture(t)
	res := f.index("main", false)
	if !res.Rebuilt || res.Commits != 1 || res.Matched != 1 {
		t.Fatalf("first run = %+v, want one matched commit, a whole-history walk", res)
	}
	f.want("A", map[string]int{"2026-10-01": 1})

	// alice by her noreply email, 02:30 UTC on the 13th: the 12th in New
	// York. bob in UTC. A stranger counts for nobody.
	f.commit("main", "", "Alice <101+alice@users.noreply.github.com>", "2026-10-13T02:30:00Z")
	f.commit("main", "", "Bob <BOB@example.com>", "2026-10-13T02:30:00Z")
	f.commit("main", "", "Mallory <m@example.com>", "2026-10-13T02:30:00Z")
	res = f.index("main", false)
	if res.Rebuilt || res.Commits != 3 || res.Matched != 2 || res.Tip != f.tip("main") {
		t.Fatalf("fast-forward run = %+v, want 3 new commits, 2 matched", res)
	}
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-12": 1})
	f.want("B", map[string]int{"2026-10-13": 1})

	// Caught up: a rerun changes nothing.
	if res := f.index("main", false); res.Commits != 0 || res.Rows != 0 {
		t.Fatalf("caught-up run = %+v, want nothing walked", res)
	}
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-12": 1})
	if f.storedTip() != f.tip("main") {
		t.Fatalf("stored tip %s, want main's %s", f.storedTip(), f.tip("main"))
	}
}

func TestCommitIndexSkipsMerges(t *testing.T) {
	f := newCommitFixture(t)
	f.index("main", false)
	base := f.tip("main")
	side := f.commit("side", base, "Alice <alice@example.com>", "2026-10-02T12:00:00Z")
	head := f.commit("main", "", "Alice <alice@example.com>", "2026-10-03T12:00:00Z")
	merge := f.git("commit-tree", "-p", head, "-p", side, "-m", "merge side", head+"^{tree}")
	f.git("update-ref", "refs/heads/main", merge)
	sendToCore(t, f.bare, "refs/heads/main")
	res := f.index("main", false)
	if res.Commits != 2 {
		t.Fatalf("run = %+v, want the two non-merge commits", res)
	}
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-02": 1, "2026-10-03": 1})
}

func TestCommitIndexRebuildsAfterARewrite(t *testing.T) {
	f := newCommitFixture(t)
	f.commit("main", "", "Alice <alice@example.com>", "2026-10-02T12:00:00Z")
	f.index("main", false)
	// A push on a day the rewrite drops: its row stays, with no commits.
	f.rec.RecordPush(context.Background(), "A", commitRepo.ID, time.Date(2026, 10, 2, 16, 0, 0, 0, time.UTC))

	// Rewrite main: a new root by bob replaces alice's history.
	gittest.WriteCommits(t, f.bare, gittest.Commit{
		Ref: "refs/heads/main", Message: "rewritten", Ident: "Bob <bob@example.com>",
		When: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC), Files: map[string]string{"g": "1"},
	})
	sendToCore(t, f.bare, "refs/heads/main")
	res := f.index("main", false)
	if !res.Rebuilt || res.Commits != 1 {
		t.Fatalf("run = %+v, want a rebuild of the one commit", res)
	}
	f.want("A", map[string]int{})
	f.want("B", map[string]int{"2026-10-05": 1})
	if got := days(t, f.rec, "A"); got["2026-10-02 "+commitRepo.ID] != (Counts{Pushes: 1}) || len(got) != 1 {
		t.Fatalf("alice's rows = %v, want only the push", got)
	}
}

func TestCommitIndexRebuildIsIdempotentAndFollowsZones(t *testing.T) {
	f := newCommitFixture(t)
	f.commit("main", "", "Alice <alice@example.com>", "2026-10-13T02:30:00Z")
	f.index("main", false)
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-12": 1})
	// A rebuild after alice moves to UTC re-buckets her commits.
	if _, err := f.db.Exec(`UPDATE users SET time_zone = '' WHERE ulid = 'A'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if res := f.index("main", true); !res.Rebuilt || res.Commits != 2 {
			t.Fatalf("rebuild = %+v, want both commits rewalked", res)
		}
		f.want("A", map[string]int{"2026-10-01": 1, "2026-10-13": 1})
	}
}

func TestCommitIndexInBatches(t *testing.T) {
	f := newCommitFixture(t)
	f.ix.batch = 2
	for i := range 5 {
		f.commit("main", "", "Alice <alice@example.com>", time.Date(2026, 10, 2+i, 12, 0, 0, 0, time.UTC).Format(time.RFC3339))
	}
	res := f.index("main", false)
	if res.Rows != 6 {
		t.Fatalf("run = %+v, want 6 rows over three transactions", res)
	}
	want := map[string]int{}
	for i := range 6 {
		want[time.Date(2026, 10, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)] = 1
	}
	f.want("A", want)
	if f.storedTip() != f.tip("main") {
		t.Fatalf("stored tip %q, want main's", f.storedTip())
	}
}

func TestCommitIndexBranchChangesAndDeletes(t *testing.T) {
	f := newCommitFixture(t)
	f.index("main", false)
	// The default branch becomes trunk, which holds only bob's commit.
	f.commit("trunk", "", "Bob <bob@example.com>", "2026-10-07T12:00:00Z")
	if res := f.index("trunk", false); !res.Rebuilt {
		t.Fatalf("run = %+v, want a rebuild for the new branch", res)
	}
	f.want("A", map[string]int{})
	f.want("B", map[string]int{"2026-10-07": 1})
	// A default branch that does not exist counts nothing.
	if res := f.index("gone", false); res.Tip != "" {
		t.Fatalf("run = %+v, want no tip", res)
	}
	f.want("B", map[string]int{})
	if f.storedTip() != "" {
		t.Fatalf("stored tip %q, want none", f.storedTip())
	}
}

func TestCommitIndexKicksCoalesce(t *testing.T) {
	f := newCommitFixture(t)
	target := CommitTarget{Repo: commitRepo, Branch: "main"}
	f.ix.Kick(target)
	f.ix.Kick(target)
	f.ix.Drain(context.Background())
	f.want("A", map[string]int{"2026-10-01": 1})
	if len(f.ix.pending) != 0 {
		t.Fatalf("pending = %v after a drain", f.ix.pending)
	}
	var nilIndex *CommitIndex
	nilIndex.Kick(target) // a nil index is inert
	nilIndex.Drain(context.Background())
}

// fakeLands is a land-record source: the reviews it lists, and how many
// times it was asked.
type fakeLands struct {
	reviews []gitserver.ReviewRecord
	calls   int
}

func (f *fakeLands) ListReviews(_ context.Context, _ gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	f.calls++
	if filter.Status != store.StatusLanded {
		return nil, nil
	}
	return f.reviews, nil
}

func landed(id, author, sha, kind string, commits int) gitserver.ReviewRecord {
	return gitserver.ReviewRecord{Review: store.Review{
		ReviewID: id, AuthorULID: author, Status: store.StatusLanded,
		LandedCommitSHA: sha, LandedMergeKind: kind,
		Patchsets: []store.Patchset{{Num: 1, CommitSHAs: make([]string, commits)}},
	}}
}

// A commit a land record names is credited to the review's author, on
// its author date in their zone, whoever git says wrote it; every other
// commit goes by email.
func TestCommitIndexCreditsLandsToTheReviewAuthor(t *testing.T) {
	f := newCommitFixture(t)
	lands := &fakeLands{}
	f.ix.reviews = lands
	f.index("main", false) // alice's first commit, by email
	if lands.calls != 1 {
		t.Fatalf("land records read %d times, want once per walk", lands.calls)
	}
	// bob lands alice's review with post-as-self: the squash commit is his.
	squash := f.commit("main", "", "Bob <bob@example.com>", "2026-10-02T12:00:00Z")
	// A land by a lander who does not post as themself: the server's.
	server := f.commit("main", "", "gitstack-server <server@gitstack>", "2026-10-03T12:00:00Z")
	// A rebase land of three commits, written by the server's rebase: the
	// first keeps a stranger as author, the others the server.
	f.commit("main", "", "Mallory <m@example.com>", "2026-10-04T12:00:00Z")
	f.commit("main", "", "gitstack-server <server@gitstack>", "2026-10-04T12:00:01Z")
	rebaseTip := f.commit("main", "", "gitstack-server <server@gitstack>", "2026-10-05T03:00:00Z") // the 4th in New York
	// Not a land: bob's own commit stays his. A PR merged on GitHub goes
	// by email too.
	f.commit("main", "", "Bob <bob@example.com>", "2026-10-06T12:00:00Z")
	pr := f.commit("main", "", "Bob <bob@example.com>", "2026-10-07T12:00:00Z")
	prRec := landed("R5", "A", pr, store.MergeKindSquash, 1)
	prRec.Review.Origin = "github-pr"
	lands.reviews = []gitserver.ReviewRecord{
		landed("R1", "A", squash, store.MergeKindSquash, 4),
		landed("R2", "A", server, "", 1),
		landed("R3", "A", rebaseTip, store.MergeKindRebase, 3),
		landed("R4", "GONE", f.tip("main")+"x", store.MergeKindSquash, 1), // names no commit
		prRec,
	}
	for _, rebuild := range []bool{false, true} {
		res := f.index("main", rebuild)
		f.want("A", map[string]int{"2026-10-01": 1, "2026-10-02": 1, "2026-10-03": 1, "2026-10-04": 3})
		f.want("B", map[string]int{"2026-10-06": 1, "2026-10-07": 1})
		if rebuild && (res.Commits != 8 || res.Matched != 8) {
			t.Fatalf("rebuild = %+v, want all 8 commits credited", res)
		}
	}
	calls := lands.calls
	f.index("main", false) // nothing new: no land records read
	if lands.calls != calls {
		t.Errorf("a walk with nothing new read the land records")
	}
}

// A rebase land that recorded its base is credited down to that base,
// whatever its patchset's commit count says (a commit the rebase dropped
// leaves fewer on the branch, one it kept more than counted).
func TestCommitIndexCreditsARebaseLandToItsRecordedBase(t *testing.T) {
	f := newCommitFixture(t)
	lands := &fakeLands{}
	f.ix.reviews = lands
	f.index("main", false) // alice's first commit, by email
	base := f.tip("main")
	f.commit("main", "", "Mallory <m@example.com>", "2026-10-04T12:00:00Z")
	f.commit("main", "", "gitstack-server <server@gitstack>", "2026-10-04T12:00:01Z")
	tip := f.commit("main", "", "gitstack-server <server@gitstack>", "2026-10-04T12:00:02Z")
	rec := landed("R1", "A", tip, store.MergeKindRebase, 1)
	rec.Review.LandedBaseSHA = base
	lands.reviews = []gitserver.ReviewRecord{rec}
	f.index("main", true)
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-04": 3})
}

// TestCommitIndexCountsVerifiedEmails: a commit written with one of a
// user's verified emails beyond their account email counts for them,
// unless another user verified the same email.
func TestCommitIndexCountsVerifiedEmails(t *testing.T) {
	f := newCommitFixture(t)
	if _, err := f.db.Exec(`INSERT INTO user_emails (user_ulid, email, source, verified_at) VALUES
		('A', 'alice@work.example', 'github', '2026-10-30T00:00:00Z'),
		('A', 'shared@work.example', 'github', '2026-10-30T00:00:00Z'),
		('B', 'shared@work.example', 'github', '2026-10-30T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	f.commit("main", "", "Alice <Alice@Work.example>", "2026-10-13T16:00:00Z")
	f.commit("main", "", "Someone <shared@work.example>", "2026-10-13T16:00:00Z")
	res := f.index("main", false)
	if res.Commits != 3 || res.Matched != 2 {
		t.Fatalf("run = %+v, want 3 commits, 2 matched (the shared email counts for nobody)", res)
	}
	f.want("A", map[string]int{"2026-10-01": 1, "2026-10-13": 1})
	f.want("B", map[string]int{})
}

// TestCommitIndexCountsGitStackNoreplyOnlyWhenServerWritten: a commit
// authored with a GitStack noreply address counts only when the server
// recorded writing it for that address's user (server_commits). A typed
// one counts for nobody, even one a provider vouched for, and one from
// before a domain change still counts.
func TestCommitIndexCountsGitStackNoreplyOnlyWhenServerWritten(t *testing.T) {
	f := newCommitFixture(t)
	// A provider claims bob's noreply address for alice.
	if _, err := f.db.Exec(`INSERT INTO user_emails (user_ulid, email, source, verified_at) VALUES
		('A', 'bob@users.noreply.gitstack.sh', 'oidc:https://sso.example', '2026-10-30T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	written := f.commit("main", "", "Bob <bob@users.noreply.gitstack.sh>", "2026-10-13T16:00:00Z")
	f.commit("main", "", "Mallory <Bob@Users.Noreply.gitstack.sh>", "2026-10-14T16:00:00Z")
	oldHost := f.commit("main", "", "Bob <bob@users.noreply.old.example>", "2026-10-15T16:00:00Z")
	forBob := f.commit("main", "", "Alice <alice@users.noreply.gitstack.sh>", "2026-10-16T16:00:00Z")
	forAlice := f.commit("main", "", "Bob <bob@users.noreply.gitstack.sh>", "2026-10-17T16:00:00Z")
	f.rec.RecordServerCommits(context.Background(), commitRepo.ID, []ServerCommit{
		{SHA: written, UserULID: "B"}, {SHA: oldHost, UserULID: "B"},
		// Rows that name someone else than the address does count for
		// no one.
		{SHA: forBob, UserULID: "B"}, {SHA: forAlice, UserULID: "A"},
	})
	res := f.index("main", false)
	if res.Commits != 6 || res.Matched != 3 {
		t.Fatalf("run = %+v, want 6 commits, 3 matched (alice's first, bob's two the server wrote)", res)
	}
	f.want("B", map[string]int{"2026-10-13": 1, "2026-10-15": 1})
	f.want("A", map[string]int{"2026-10-01": 1})
}
