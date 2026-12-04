package issues_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// fakeTracker is a tracker whose keys are numbers (kind "num") or
// "ENG-<n>" (kind "eng"), and which records its closes. closeErr, when
// set, answers each close until it returns nil.
type fakeTracker struct {
	kind string
	mu   sync.Mutex
	// closed is the keys closed, in order, with their back-reference.
	closed   []string
	closeErr func(key string) error
}

func (f *fakeTracker) Kind() string           { return f.kind }
func (f *fakeTracker) Label() string          { return strings.ToUpper(f.kind) }
func (f *fakeTracker) Setup() []connect.Field { return nil }
func (f *fakeTracker) Validate(context.Context, map[string]string, map[string]string) (connect.Validated, error) {
	return connect.Validated{}, connect.ErrUnsupported
}
func (f *fakeTracker) ValidKey(_ connect.Integration, key string) bool {
	n, err := strconv.Atoi(key)
	return err == nil && n > 0 && strconv.Itoa(n) == key
}
func (f *fakeTracker) List(context.Context, connect.Integration, connect.IssueQuery) (connect.IssuePage, error) {
	return connect.IssuePage{}, nil
}
func (f *fakeTracker) Lookup(context.Context, connect.Integration, []string) (map[string]connect.Issue, error) {
	return nil, nil
}
func (f *fakeTracker) Link(context.Context, connect.Integration, string, connect.Stack) error {
	return nil
}
func (f *fakeTracker) Close(_ context.Context, _ connect.Integration, key string, d connect.Done) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closeErr != nil {
		if err := f.closeErr(key); err != nil {
			return err
		}
	}
	f.closed = append(f.closed, key+": "+d.BackReference())
	return nil
}

func (f *fakeTracker) closes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.closed)
}

type fixture struct {
	svc   *issues.Service
	ints  *integrations.Store
	q     *db.Queries
	sqlDB *sql.DB
	rec   registry.Repo
	gh    *fakeTracker
	eng   *fakeTracker
}

// newFixture is acme/site with no trackers, and a service that runs the
// kinds "num" and "eng".
func newFixture(t *testing.T) *fixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", DefaultBranch: "main"}
	if err := q.InsertRepo(context.Background(), db.InsertRepoParams{
		ID: rec.ID, Namespace: "acme", Name: "site", OwnerULID: "01OWNER", CreatedAt: "t", Visibility: "private", DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	ints := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	f := &fixture{ints: ints, q: q, sqlDB: sqlDB, rec: rec, gh: &fakeTracker{kind: "num"}, eng: &fakeTracker{kind: "eng"}}
	f.svc = issues.New(sqlDB, sqlDB, ints, connect.Trackers{"num": f.gh, "eng": f.eng})
	return f
}

// addTracker adds a tracker row of kind answering to prefixes.
func (f *fixture) addTracker(t *testing.T, kind, prefixes string) integrations.Integration {
	t.Helper()
	in, err := f.ints.Create(context.Background(), integrations.Integration{
		RepoID: f.rec.ID, Kind: kind, Job: integrations.JobIssues, RemoteID: kind,
		Settings: map[string]string{issues.SettingPrefixes: prefixes},
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestResolve(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gh := f.addTracker(t, "num", "#")
	eng := f.addTracker(t, "eng", "ENG- E-")
	// A CI row and a tracker of a kind the server does not run name no
	// prefix.
	if _, err := f.ints.Create(ctx, integrations.Integration{RepoID: f.rec.ID, Kind: "num", Job: integrations.JobCI, RemoteID: "ci",
		Settings: map[string]string{issues.SettingPrefixes: "CI"}}); err != nil {
		t.Fatal(err)
	}
	f.addTracker(t, "linear", "LIN-")
	m, err := f.svc.Map(ctx, f.rec)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Prefixes(); !slices.Equal(got, []string{"#", "E-", "ENG-"}) {
		t.Fatalf("prefixes = %v", got)
	}
	for ref, want := range map[string]issues.Ref{
		"#12":    {IntegrationID: gh.ID, Kind: "num", Key: "12"},
		"ENG-7":  {IntegrationID: eng.ID, Kind: "eng", Key: "7"},
		"E-7":    {IntegrationID: eng.ID, Kind: "eng", Key: "7"},
		"ENG-07": {},
		"LIN-3":  {},
		"CI3":    {},
		"12":     {},
	} {
		got, err := m.Resolve(ref)
		if want == (issues.Ref{}) {
			if err == nil {
				t.Errorf("Resolve(%q) = %+v, want an error", ref, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("Resolve(%q) = %+v, %v; want %+v", ref, got, err, want)
		}
	}
	var unknown *issues.UnknownPrefixError
	if _, err := m.Resolve("LIN-3"); !errors.As(err, &unknown) || !strings.Contains(err.Error(), "#, E-, ENG-") {
		t.Errorf("unknown prefix error = %v", err)
	}
	var bad *issues.BadKeyError
	if _, err := m.Resolve("#x"); !errors.As(err, &bad) {
		t.Errorf("bad key error = %v", err)
	}
	if got, ok := m.Canonical(eng.ID, "7"); !ok || got != "ENG-7" {
		t.Errorf("Canonical = %q, %v", got, ok)
	}
	for prefix, ok := range map[string]bool{"#": false, "ENG-": true, "R": false, "r": false, "": false, "A B": false, "GL#": true} {
		if err := m.Check(eng.ID, prefix); (err == nil) != ok {
			t.Errorf("Check(eng, %q) = %v, want ok %v", prefix, err, ok)
		}
	}
}

func TestLinkFixes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// No tracker answers to "#": nothing to link.
	f.svc.LinkFixes(ctx, f.rec, "fix-login", []string{"#12"}, issues.Pusher{})
	if links, err := f.svc.RepoLinks(ctx, f.rec.ID); err != nil || len(links) != 0 {
		t.Fatalf("links without a tracker = %+v, %v", links, err)
	}
	gh := f.addTracker(t, "num", "#")
	f.svc.LinkFixes(ctx, f.rec, "fix-login", []string{"#12", "#13"}, issues.Pusher{})
	f.svc.LinkFixes(ctx, f.rec, "fix-login", []string{"#12"}, issues.Pusher{}) // a later push names it again
	f.svc.LinkFixes(ctx, f.rec, "other", []string{"#12"}, issues.Pusher{})
	links, err := f.svc.RepoLinks(ctx, f.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range links {
		if l.IntegrationID != gh.ID || l.Kind != "num" || l.CreatedAt == "" || l.ClosedAt != "" {
			t.Errorf("link = %+v", l)
		}
		got = append(got, l.Branch+":"+l.Key)
	}
	slices.Sort(got)
	if want := []string{"fix-login:12", "fix-login:13", "other:12"}; !slices.Equal(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
}

// CheckRefs refuses the first reference the repo can't resolve, and
// BranchRefs spells a stack's links with each tracker's prefix as it is
// now.
func TestCheckRefsAndBranchRefs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gh := f.addTracker(t, "num", "#")
	f.addTracker(t, "eng", "ENG-")
	if err := f.svc.CheckRefs(ctx, f.rec, []string{"#1", "ENG-2"}); err != nil {
		t.Fatalf("good refs = %v", err)
	}
	var unknown *issues.UnknownPrefixError
	if err := f.svc.CheckRefs(ctx, f.rec, []string{"#1", "I3"}); !errors.As(err, &unknown) || unknown.Ref != "I3" {
		t.Fatalf("unknown prefix = %v", err)
	}
	var bad *issues.BadKeyError
	if err := f.svc.CheckRefs(ctx, f.rec, []string{"#x"}); !errors.As(err, &bad) {
		t.Fatalf("bad key = %v", err)
	}
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"#4", "ENG-5"}, issues.Pusher{})
	if err := f.ints.SetSettings(ctx, gh.ID, map[string]string{issues.SettingPrefixes: "gh# #"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.BranchRefs(ctx, f.rec, "feat")
	if err != nil || !slices.Equal(got, []string{"gh#4", "ENG-5"}) {
		t.Fatalf("branch refs after a rename = %v, %v", got, err)
	}
}

// A reference a push took out drops its stack's open link and the closes
// it owes; an alias still named keeps it, a closed link stays as history,
// and a reference that resolves to nothing is skipped.
func TestUnlinkRefs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gh := f.addTracker(t, "num", "# GH-")
	f.addTracker(t, "eng", "ENG-")
	if err := f.svc.LinkRefs(ctx, f.rec, "feat", []string{"#1", "#2", "ENG-3", "#4"}, issues.Pusher{}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.MarkIssueLinkClosed(ctx, db.MarkIssueLinkClosedParams{RepoID: f.rec.ID, Branch: "feat", IntegrationID: gh.ID, IssueKey: "4", ClosedAt: "2026-11-24T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.UnlinkRefs(ctx, f.rec, "feat", []string{"#1", "#2", "ENG-3", "#4", "X-9"}, []string{"GH-2"}, issues.Pusher{}); err != nil {
		t.Fatal(err)
	}
	refs, err := f.svc.BranchRefs(ctx, f.rec, "feat")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(refs)
	if want := []string{"#2", "#4"}; !slices.Equal(refs, want) {
		t.Fatalf("links after unlink = %v, want %v (the alias keeps #2, closed #4 stays)", refs, want)
	}
}

// A push that newly links an issue, or drops its link, records it on the
// issue's timeline with who pushed and the stack's top review; naming it
// again records nothing.
func TestLinkEvents(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gh := f.addTracker(t, "num", "#")
	by := issues.Pusher{ULID: "01HAAAAAAAAAAAAAAAAAAAAAAA", ReviewID: "R24"}
	f.svc.LinkFixes(ctx, f.rec, "add-auth", []string{"#7"}, by)
	f.svc.LinkFixes(ctx, f.rec, "add-auth", []string{"#7"}, by)
	f.svc.UnlinkFixes(ctx, f.rec, "add-auth", []string{"#7"}, nil, issues.Pusher{ULID: by.ULID, ReviewID: "R25"})
	events, err := f.svc.Events(ctx, gh.ID, "7")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		got = append(got, e.Kind+" "+e.ActorID+" "+e.Data.Branch+" "+e.Data.Review)
	}
	want := []string{
		issueevents.Linked + " " + by.ULID + " add-auth R24",
		issueevents.Unlinked + " " + by.ULID + " add-auth ",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}
