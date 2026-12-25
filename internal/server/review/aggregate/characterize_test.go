package aggregate

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// fixtureDeps registers the fixture's repo and people.
func fixtureDeps(t *testing.T, root string, fx reviewfixture.Repo) Deps {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := us.Add(context.Background(), users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(context.Background(), fx.Rec); err != nil {
		t.Fatal(err)
	}
	return Deps{Repos: rps, Users: us, RepoRoot: root}
}

// TestCharacterizeGetReview pins the review aggregate, field for field, for
// the fixture's reviews across patchsets, filters and callers, plus the
// errors GetReview maps. Regenerate with -update only for an intended
// change to the payload.
func TestCharacterizeGetReview(t *testing.T) {
	resetReviewAggregateCacheForTests()
	root := repocachetest.Root(t)
	fx := reviewfixture.Build(t, root)
	deps := fixtureDeps(t, root, fx)
	ctx := context.Background()
	cases := []struct{ name, id, ps, filter, caller string }{
		{"r1-owner", "R1", "", "all", reviewfixture.Owner},
		{"r1-ps1-reviewer-human", "R1", "1", "human", reviewfixture.Reviewer},
		{"r1-writer-agent", "R1", "", "agent", reviewfixture.Writer},
		{"r2-anonymous", "R2", "", "", ""},
		{"r2-writer", "R2", "", "all", reviewfixture.Writer},
		{"r3-owner", "R3", "", "all", reviewfixture.Owner},
		{"r4-landed-writer", "R4", "", "all", reviewfixture.Writer},
		{"err-unknown-review", "R99", "", "all", reviewfixture.Owner},
		{"err-unknown-review-bad-filter", "R99", "", "bogus", reviewfixture.Owner},
		{"err-bad-filter", "R1", "", "bogus", reviewfixture.Owner},
		{"err-bad-patchset", "R1", "x", "all", reviewfixture.Owner},
		{"err-unknown-patchset", "R1", "7", "all", reviewfixture.Owner},
	}
	got := map[string]any{}
	for _, c := range cases {
		agg, etag, err := GetReview(ctx, deps, reviewfixture.Namespace, reviewfixture.Name, c.id, c.ps, c.filter, c.caller)
		if err != nil {
			got[c.name] = map[string]any{"error": err.Error()}
			continue
		}
		if etag == "" {
			t.Errorf("%s: empty ETag", c.name)
		}
		got[c.name] = agg
	}
	compareGolden(t, "characterize_get_review.json", got)
}

// TestCharacterizeGetReviewGitCost pins how many git processes a review
// aggregate costs: cold, warm (served from the ETag-keyed cache), and for a
// second caller at the same ETag.
func TestCharacterizeGetReviewGitCost(t *testing.T) {
	resetReviewAggregateCacheForTests()
	root := repocachetest.Root(t)
	fx := reviewfixture.Build(t, root)
	deps := fixtureDeps(t, root, fx)
	ctx := context.Background()
	count := gittest.CountGit(t, root)
	load := func(caller string) {
		t.Helper()
		if _, _, err := GetReview(ctx, deps, reviewfixture.Namespace, reviewfixture.Name, "R1", "", "all", caller); err != nil {
			t.Fatal(err)
		}
	}
	load(reviewfixture.Owner)
	cold := count()
	load(reviewfixture.Owner)
	warm := count()
	load(reviewfixture.Writer)
	otherCaller := count()
	for _, c := range []struct {
		name string
		got  []string
		max  int
	}{
		{"cold", cold, 36},
		{"warm", warm, 9},
		{"other caller", otherCaller, 32},
	} {
		if len(c.got) > c.max {
			t.Errorf("%s: %d git processes; want at most %d:\n%s", c.name, len(c.got), c.max, strings.Join(c.got, "\n"))
		}
	}
	t.Logf("git processes: cold %d, warm %d, other caller %d", len(cold), len(warm), len(otherCaller))
}

func compareGolden(t *testing.T, name string, v any) {
	t.Helper()
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if !bytes.Equal(body, want) {
		t.Errorf("%s differs from golden; got:\n%s", name, body)
	}
}
