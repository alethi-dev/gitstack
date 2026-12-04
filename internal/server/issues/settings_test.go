package issues_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
)

// builtinTracker is fakeTracker as every repo has it, filing issues.
type builtinTracker struct{ fakeTracker }

func (*builtinTracker) DefaultPrefixes() []string { return []string{"I"} }
func (*builtinTracker) Create(context.Context, connect.Integration, connect.NewIssue, connect.Actor) (connect.Issue, error) {
	return connect.Issue{}, nil
}

// Prefixes are renamed and aliased with collisions and R refused, one
// tracker is the default at a time, and the built-in tracker turns off and
// back on with its row, settings and links kept.
func TestConfigureAndTurnOff(t *testing.T) {
	f := newFixture(t)
	own := &builtinTracker{fakeTracker{kind: "own"}}
	f.svc = issues.New(f.sqlDB, f.sqlDB, f.ints, connect.Trackers{"num": f.gh, "own": own})
	ctx := context.Background()
	gh := f.addTracker(t, "num", "#")
	mine := f.addTracker(t, "own", "I")

	var cfgErr *issues.ConfigError
	for _, bad := range [][]string{{"#"}, {"R"}, {""}, {"G S"}} {
		if err := f.svc.Configure(ctx, f.rec, mine.ID, issues.Config{Prefixes: bad}); !errors.As(err, &cfgErr) {
			t.Errorf("prefixes %q = %v, want a refusal", bad, err)
		}
	}
	if err := f.svc.Configure(ctx, f.rec, mine.ID, issues.Config{Prefixes: []string{"GS", "I", "GS"}, Public: "false", Default: true}); err != nil {
		t.Fatal(err)
	}
	m, _ := f.svc.Map(ctx, f.rec)
	if got := m.Prefixes(); !slices.Equal(got, []string{"#", "GS", "I"}) {
		t.Fatalf("prefixes = %v", got)
	}
	if ref, _ := m.Canonical(mine.ID, "3"); ref != "GS3" {
		t.Fatalf("canonical = %q, want GS3", ref)
	}
	srcs, _ := f.svc.Sources(ctx, f.rec)
	if srcs[1].In.Settings[issues.SettingPublic] != "false" || srcs[1].In.Settings[issues.SettingDefault] != "true" {
		t.Fatalf("settings = %+v", srcs[1].In.Settings)
	}
	if err := f.svc.Configure(ctx, f.rec, gh.ID, issues.Config{Prefixes: []string{"#"}, Default: true}); !errors.As(err, &cfgErr) {
		t.Fatalf("default to a tracker that files nothing = %v", err)
	}

	if err := f.svc.TurnOff(ctx, f.rec, gh.ID); !errors.Is(err, issues.ErrNotBuiltin) {
		t.Fatalf("turn off GitHub's = %v", err)
	}
	// A stack links I3 before the tracker is turned off.
	if err := f.svc.LinkRefs(ctx, f.rec, "feat", []string{"I3"}, issues.Pusher{}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.TurnOff(ctx, f.rec, mine.ID); err != nil {
		t.Fatal(err)
	}
	if srcs, _ := f.svc.Sources(ctx, f.rec); len(srcs) != 1 {
		t.Fatalf("sources after turning off = %d", len(srcs))
	}
	if cs, _ := f.svc.Creators(ctx, f.rec); len(cs) != 0 {
		t.Fatalf("creators after turning off = %d, want none", len(cs))
	}
	// Off refuses its references as an unknown prefix, but keeps the row
	// and the stack's link: off is a state, not a delete.
	var unknown *issues.UnknownPrefixError
	if err := f.svc.CheckRefs(ctx, f.rec, []string{"I4"}); !errors.As(err, &unknown) {
		t.Fatalf("I4 while off = %v, want an unknown prefix", err)
	}
	if in, ok, err := f.ints.Get(ctx, mine.ID); err != nil || !ok || in.Status != integrations.StatusOff {
		t.Fatalf("row after turning off = %+v %v %v, want kept with status off", in, ok, err)
	}
	if refs, err := f.svc.BranchRefs(ctx, f.rec, "feat"); err != nil || !slices.Equal(refs, []string{"GS3"}) {
		t.Fatalf("links while off = %v %v, want [GS3]", refs, err)
	}
	if err := f.svc.TurnOn(ctx, f.rec, "own", "01OWNER"); err != nil {
		t.Fatal(err)
	}
	// On again restores the row as it was: its prefixes, its default and
	// its links.
	if m, _ := f.svc.Map(ctx, f.rec); !slices.Equal(m.Prefixes(), []string{"#", "GS", "I"}) {
		t.Fatalf("prefixes after turning on = %v", m.Prefixes())
	}
	if cs, _ := f.svc.Creators(ctx, f.rec); len(cs) != 1 || cs[0].In.ID != mine.ID {
		t.Fatalf("creators after turning on = %+v, want the same row", cs)
	}
	if refs, _ := f.svc.BranchRefs(ctx, f.rec, "feat"); !slices.Equal(refs, []string{"GS3"}) {
		t.Fatalf("links after turning on = %v, want [GS3]", refs)
	}
	if err := f.svc.CheckRefs(ctx, f.rec, []string{"I4"}); err != nil {
		t.Fatalf("I4 after turning on = %v", err)
	}
	// A prefix another tracker took while it was off refuses the turn on.
	if err := f.svc.TurnOff(ctx, f.rec, mine.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Configure(ctx, f.rec, gh.ID, issues.Config{Prefixes: []string{"#", "GS"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.TurnOn(ctx, f.rec, "own", "01OWNER"); !errors.As(err, &cfgErr) {
		t.Fatalf("turn on over a taken prefix = %v, want a refusal", err)
	}
	if got := f.svc.Builtins(); len(got) != 1 || got["own"] == "" {
		t.Fatalf("builtins = %v", got)
	}
}
