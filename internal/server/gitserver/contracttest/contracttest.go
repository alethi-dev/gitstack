// Package contracttest checks the behavior any implementation of the
// gitserver contract must have, so a second implementation (the cloud
// storage backend of docs/design/2026-10-17-cloud-storage.md) can be held
// to what the app relies on today. An implementation's tests call Run with
// a factory; gitserver/local's run, under the storage core, is
// TestLocalUnderTheStorageCore in core_test.go.
//
// The suite reaches repos only through the contract: it builds its
// fixtures with Lifecycle.CreateRepo and Lifecycle.SeedRepo, pushes and
// clones with a real git client over a smart-HTTP bridge to Transport, and
// reads every result back through the operations under test. It never
// names a path, so it runs unchanged against a backend with no repo on
// disk.
package contracttest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Impl is one implementation of the contract, wired to the Callbacks the
// suite passed its factory.
type Impl struct {
	Reads     gitserver.Reads
	History   gitserver.History
	Diffs     gitserver.Diffs
	Reviews   gitserver.Reviews
	Stacks    gitserver.Stacks
	Transport gitserver.Transport
	Lifecycle gitserver.Lifecycle
}

// Factory builds a fresh implementation with no repos, answering its app
// questions through cb.
type Factory func(t *testing.T, cb gitserver.Callbacks) Impl

// Run runs the whole suite against the implementations newImpl builds.
func Run(t *testing.T, newImpl Factory) {
	t.Run("Lifecycle", func(t *testing.T) { runLifecycle(t, newImpl) })
	t.Run("Reads", func(t *testing.T) { runReads(t, newSeeded(t, newImpl)) })
	t.Run("History", func(t *testing.T) { runHistory(t, newSeeded(t, newImpl)) })
	t.Run("Diffs", func(t *testing.T) { runDiffs(t, newSeeded(t, newImpl)) })
	t.Run("ReviewReads", func(t *testing.T) { runReviewReads(t, newSeeded(t, newImpl)) })
	t.Run("ReviewWrites", func(t *testing.T) { runReviewWrites(t, newImpl) })
	t.Run("Transport", func(t *testing.T) { runTransport(t, newImpl) })
	t.Run("Land", func(t *testing.T) { runLand(t, newImpl) })
	t.Run("CommitFiles", func(t *testing.T) { runCommitFiles(t, newImpl) })
}

// Fixed identities and times, so commit ids are the same on every run.
const (
	authorULID = "01HAAAAAAAAAAAAAAAAAAAAAAA"
	landerULID = "01HBBBBBBBBBBBBBBBBBBBBBBB"
	pusherULID = "01HCCCCCCCCCCCCCCCCCCCCCCC"
	createdAt  = "2026-09-01T12:00:00Z"
	stackDesc  = "Two reviews on feature."
)

// seeded is one implementation holding the suite's fixture repo, one
// commit an hour from createdAt:
//
//	c0  initial            README.md, src/foo.go, src/bar/baz.go
//	c1  add guide          src/foo.go changed, docs/guide.md added  <- main
//	c2  readme             README.md changed            (R1, feature)
//	c3  new file           src/new.go added             (R2, feature tip)
//	c4  topic              topic.txt added, on c1       <- topic
//
// feature is an open stack of R1 (c2) and R2 (c3) over main, with a
// description. topic is a plain branch with no reviews.
type seeded struct {
	impl    Impl
	cb      *Callbacks
	repo    gitserver.RepoID
	c       []string // commit ids, c0..c4
	trees   []string
	reviews []string // R1, R2's ids
}

var fixtureFiles = []map[string]string{
	{"README.md": "# widgets\n", "src/foo.go": "package foo\n", "src/bar/baz.go": "package bar\n"},
	{"README.md": "# widgets\n", "src/foo.go": "package foo\n\nfunc Foo() {}\n", "src/bar/baz.go": "package bar\n", "docs/guide.md": "read me first\n"},
	{"README.md": "# widgets\n\nstack one\n", "src/foo.go": "package foo\n\nfunc Foo() {}\n", "src/bar/baz.go": "package bar\n", "docs/guide.md": "read me first\n"},
	{"README.md": "# widgets\n\nstack one\n", "src/foo.go": "package foo\n\nfunc Foo() {}\n", "src/bar/baz.go": "package bar\n", "docs/guide.md": "read me first\n", "src/new.go": "package src\n"},
	{"README.md": "# widgets\n", "src/foo.go": "package foo\n\nfunc Foo() {}\n", "src/bar/baz.go": "package bar\n", "docs/guide.md": "read me first\n", "topic.txt": "one\ntwo\n"},
}

// fixtureParents is each fixture commit's parent index (-1 for the root).
var fixtureParents = []int{-1, 0, 1, 2, 1}

// fixtureBranches names the branch each fixture commit creates, if any.
var fixtureBranches = []string{"", "main", "", "", "topic"}

var fixtureMessages = []string{"initial", "add guide\n\nWith a body.", "readme", "new file", "topic"}

// commitTime is fixture commit i's author and committer time.
func commitTime(i int) time.Time {
	t, _ := time.Parse(time.RFC3339, createdAt)
	return t.Add(time.Duration(i) * time.Hour)
}

// newSeeded builds an implementation and seeds the fixture repo into it.
func newSeeded(t *testing.T, newImpl Factory) *seeded {
	t.Helper()
	cb := NewCallbacks()
	impl := newImpl(t, cb)
	repo := newRepoID(t, "acme", "widgets")
	ctx := context.Background()
	if err := impl.Lifecycle.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, DefaultBranch: "main"}); err != nil {
		t.Fatalf("CreateRepo: %v", err)
	}
	req := gitserver.SeedRepoRequest{Repo: repo}
	for i, files := range fixtureFiles {
		when := commitTime(i).Format(time.RFC3339)
		req.Commits = append(req.Commits, gitserver.SeedCommit{
			Files: files, Parent: fixtureParents[i], Message: fixtureMessages[i], Branch: fixtureBranches[i],
			AuthorName: "Ada", AuthorEmail: "ada@example.com", AuthorWhen: when,
			CommitterName: "Ada", CommitterEmail: "ada@example.com", CommitterWhen: when,
		})
	}
	req.Stacks = []gitserver.SeedStack{{
		Branch: "feature", BaseBranch: "main", Base: 1, CreatedAt: createdAt, AuthorULID: authorULID,
		Description: stackDesc,
		Reviews: []gitserver.SeedReview{
			{Title: "readme", Commit: 2, PushID: "01HDDDDDDDDDDDDDDDDDDDDDD1"},
			{Title: "new file", Commit: 3, PushID: "01HDDDDDDDDDDDDDDDDDDDDDD1"},
		},
	}}
	res, err := impl.Lifecycle.SeedRepo(ctx, req)
	if err != nil {
		t.Fatalf("SeedRepo: %v", err)
	}
	if len(res.Commits) != len(fixtureFiles) || len(res.ReviewIDs) != 1 || len(res.ReviewIDs[0]) != 2 {
		t.Fatalf("SeedRepo result = %+v", res)
	}
	return &seeded{impl: impl, cb: cb, repo: repo, c: res.Commits, trees: res.Trees, reviews: res.ReviewIDs[0]}
}

// newRepoID mints a RepoID with a fresh stable id.
func newRepoID(t *testing.T, ns, name string) gitserver.RepoID {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return gitserver.RepoIDFor(id, ns, name)
}

// Callbacks answers the git side's app questions the permissive way and
// records what it was asked. Set RefusePush to refuse every push.
type Callbacks struct {
	mu         sync.Mutex
	refusePush bool
	pushes     []gitserver.PushAuthorization
	plans      []gitserver.LandPlan
	events     []gitserver.Event
}

var _ gitserver.Callbacks = (*Callbacks)(nil)

// NewCallbacks returns callbacks that allow everything.
func NewCallbacks() *Callbacks { return &Callbacks{} }

// SetRefusePush makes AuthorizePush refuse (true) or allow (false).
func (c *Callbacks) SetRefusePush(refuse bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refusePush = refuse
}

// Pushes is every push the git side asked about, in order.
func (c *Callbacks) Pushes() []gitserver.PushAuthorization {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pushes)
}

// Plans is every land plan the git side asked about, in order.
func (c *Callbacks) Plans() []gitserver.LandPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.plans)
}

// Events is every event published, in order.
func (c *Callbacks) Events() []gitserver.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func (c *Callbacks) AuthorizePush(_ context.Context, req gitserver.PushAuthorization) (gitserver.Verdict, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pushes = append(c.pushes, req)
	if c.refusePush {
		return gitserver.Verdict{Code: "contract_refused", Message: "refused by the contract suite", Status: 403}, nil
	}
	return gitserver.Verdict{Allow: true}, nil
}

func (c *Callbacks) AuthorizeStack(context.Context, gitserver.RepoID, string, string) (gitserver.Verdict, error) {
	return gitserver.Verdict{Allow: true}, nil
}

func (c *Callbacks) RepoPolicy(context.Context, gitserver.RepoID) (gitserver.RepoPolicy, error) {
	return gitserver.RepoPolicy{BaseBranch: "main"}, nil
}

func (c *Callbacks) ApproveLand(_ context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.plans = append(c.plans, plan)
	return gitserver.Verdict{Allow: true}, nil
}

func (c *Callbacks) ResolveIdentity(context.Context, string) (gitserver.Identity, error) {
	return gitserver.Identity{Handle: "ada", Name: "Ada", Email: "ada@example.com"}, nil
}

func (c *Callbacks) MirrorCredentials(context.Context, gitserver.RepoID) (gitserver.Remote, error) {
	return gitserver.Remote{}, nil
}

func (c *Callbacks) LandMirror(context.Context, gitserver.RepoID, string) (gitserver.LandMirror, error) {
	return gitserver.LandMirror{}, nil
}

func (c *Callbacks) MirrorFailures(context.Context, gitserver.RepoID) ([]gitserver.MirrorFailure, error) {
	return nil, nil
}

func (c *Callbacks) Publish(_ context.Context, ev gitserver.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return nil
}

// wantErr fails unless err matches target.
func wantErr(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%s: err = %v, want %v", what, err, target)
	}
}
