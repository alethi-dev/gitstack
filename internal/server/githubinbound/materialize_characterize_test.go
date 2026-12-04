package githubinbound_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// PR materialize and eject are pinned here before they move behind
// gitserver.PullRequests: for each scenario, every error, every projection
// write and fetch admission call in order, and afterwards the repo's git
// refs that stay in git (branches, manifests, pins, the PR's base), its
// review records as the store reads them and the PR pointer. The scenarios
// must match testdata/pr_materialize.json byte for byte after normalizing
// SHAs, ULIDs and timestamps, and leave no review data ref in git.
// Regenerate with -update only for an intended change.

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// recordingStore logs the projection writes materialize makes.
type recordingStore struct {
	*fakeStore
	mu  sync.Mutex
	log *[]string
}

func (r *recordingStore) SetPullRequestReviewID(ctx context.Context, ns, name string, number int, reviewID string) error {
	r.mu.Lock()
	*r.log = append(*r.log, fmt.Sprintf("set pr %s/%s#%d review %q", ns, name, number, reviewID))
	r.mu.Unlock()
	return r.fakeStore.SetPullRequestReviewID(ctx, ns, name, number, reviewID)
}

// charPR is one scenario: a prFixture whose projection writes and fetch
// admission calls are logged.
type charPR struct {
	prFix
	log []string
}

func newCharPR(t *testing.T, number int) *charPR {
	t.Helper()
	c := &charPR{}
	c.prFix = prFixtureWith(t, number, func(st *fakeStore) githubinbound.Store {
		return &recordingStore{fakeStore: st, log: &c.log}
	})
	c.m.cb.SetFetchGate(func(_ context.Context, ns, name string) error {
		c.log = append(c.log, "admit fetch "+ns+"/"+name)
		return nil
	})
	c.m.cb.SetFetchDone(func(string, string) { c.log = append(c.log, "fetch done") })
	return c
}

func (c *charPR) materialize(t *testing.T, number int) {
	t.Helper()
	err := c.m.Materialize(context.Background(), "acme", "app", number)
	c.log = append(c.log, fmt.Sprintf("materialize #%d: %v", number, err))
}

func (c *charPR) eject(t *testing.T, reviewID string) {
	t.Helper()
	err := c.m.Eject(context.Background(), "acme", "app", reviewID)
	c.log = append(c.log, fmt.Sprintf("eject %s: %v", reviewID, err))
}

func (c *charPR) pointer(t *testing.T, number int) string {
	t.Helper()
	pr, _, _ := c.st.GetPullRequest(context.Background(), "acme", "app", number)
	return pr.ReviewID
}

// state is the repo's git refs, but for review data refs (see
// storetest.IsReviewDataRef), its review records and the PR pointers.
func (c *charPR) state(t *testing.T, numbers ...int) map[string]any {
	t.Helper()
	out := mustGitDir(t, c.bare, "for-each-ref", "--format=%(refname) %(objectname)")
	var refLines []string
	for _, line := range strings.Split(out, "\n") {
		if ref, _, _ := strings.Cut(line, " "); line != "" && !storetest.IsReviewDataRef(ref) {
			refLines = append(refLines, line)
		}
	}
	all, err := storetest.ListReviews(context.Background(), c.bare, store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	ptrs := map[string]string{}
	for _, n := range numbers {
		ptrs[fmt.Sprint(n)] = c.pointer(t, n)
	}
	return map[string]any{"refs": refLines, "reviews": all, "pointers": ptrs}
}

// reviewRefs lists the review data refs in the repo by name, which a
// scenario must leave none of.
func (c *charPR) reviewRefs(t *testing.T) []string {
	t.Helper()
	out := mustGitDir(t, c.bare, "for-each-ref", "--format=%(refname)")
	var names []string
	for _, ref := range strings.Fields(out) {
		if storetest.IsReviewDataRef(ref) {
			names = append(names, ref)
		}
	}
	return names
}

func (c *charPR) result(t *testing.T, numbers ...int) any {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"log": c.log, "state": c.state(t, numbers...)})
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal([]byte(normalizePRIDs(string(raw))), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

var (
	prSHA  = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	prULID = regexp.MustCompile(`\b[0-9A-HJKMNP-TV-Z]{26}\b`)
	prTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

func normalizePRIDs(s string) string {
	s = prTime.ReplaceAllString(s, "<time>")
	for _, re := range []struct {
		re     *regexp.Regexp
		prefix string
	}{{prSHA, "sha"}, {prULID, "ulid"}} {
		names := map[string]string{}
		s = re.re.ReplaceAllStringFunc(s, func(m string) string {
			if n, ok := names[m]; ok {
				return n
			}
			n := fmt.Sprintf("<%s%d>", re.prefix, len(names)+1)
			names[m] = n
			return n
		})
	}
	return s
}

func TestCharacterizePRMaterialize(t *testing.T) {
	results := characterizePRMaterialize(t, func(name string, c *charPR) {
		if refs := c.reviewRefs(t); len(refs) > 0 {
			t.Errorf("%s: review data in git: %v", name, refs)
		}
	})
	if t.Failed() {
		t.Fatal("the scenarios did not all finish; nothing to compare or write")
	}
	checkPRGolden(t, "pr_materialize.json", results, *updateGolden)
}

// characterizePRMaterialize runs every scenario and returns its result by
// name; after each it hands the scenario to after.
func characterizePRMaterialize(t *testing.T, after func(name string, c *charPR)) map[string]any {
	results := map[string]any{}
	run := func(name string, number int, f func(t *testing.T, c *charPR)) {
		t.Run(name, func(t *testing.T) {
			c := newCharPR(t, number)
			f(t, c)
			results[name] = c.result(t, number)
			after(name, c)
		})
	}

	run("create", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
	})
	run("unchanged", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		c.materialize(t, 7)
	})
	run("fast_forward", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		head := commitInBare(t, c.source, "refs/pull/7/head", "f2.txt", "two\n", c.head)
		c.st.setPRHead("acme", "app", 7, head)
		c.materialize(t, 7)
	})
	run("force_push", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		head := commitInBare(t, c.source, "refs/pull/7/head", "other.txt", "other\n", c.base)
		c.st.setPRHead("acme", "app", 7, head)
		c.materialize(t, 7)
	})
	run("closed_then_reopened", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		c.st.setPRState("acme", "app", 7, "closed", false)
		c.materialize(t, 7)
		c.materialize(t, 7)
		c.st.setPRState("acme", "app", 7, "open", false)
		c.materialize(t, 7)
	})
	run("reopened_with_new_head", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		c.st.setPRState("acme", "app", 7, "closed", false)
		c.materialize(t, 7)
		head := commitInBare(t, c.source, "refs/pull/7/head", "f2.txt", "two\n", c.head)
		c.st.setPRHead("acme", "app", 7, head)
		c.st.setPRState("acme", "app", 7, "open", false)
		c.materialize(t, 7)
	})
	run("merged", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		c.st.setPRState("acme", "app", 7, "closed", true)
		for i := range c.st.pullRequests {
			c.st.pullRequests[i].MergedAt = "2026-06-14T00:00:00Z"
		}
		c.materialize(t, 7)
	})
	run("merged_without_merged_at", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		c.st.setPRState("acme", "app", 7, "closed", true)
		c.materialize(t, 7)
	})
	run("closed_before_first_sync", 7, func(t *testing.T, c *charPR) {
		c.st.setPRState("acme", "app", 7, "closed", false)
		c.materialize(t, 7)
	})
	run("review_deleted_under_pointer", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		if err := storetest.DeleteReview(context.Background(), c.bare, c.pointer(t, 7)); err != nil {
			t.Fatal(err)
		}
		c.materialize(t, 7)
	})
	run("dedupe_unset_pointer", 7, func(t *testing.T, c *charPR) {
		// Two reviews for one PR and no pointer: a create that failed before
		// it set the pointer, raced by another.
		for i, at := range []string{"2026-06-13T02:00:00Z", "2026-06-13T01:00:00Z"} {
			num, err := storetest.AllocateReviewID(context.Background(), c.bare)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := storetest.SaveReview(context.Background(), c.bare, &store.Review{
				ReviewID: fmt.Sprintf("R%d", num), Repo: "acme/app", BranchName: "gh-pr/7", BaseBranch: "main",
				PositionInStack: 1, AuthorULID: "00000000000000000000SYSTEM",
				Title: fmt.Sprintf("dup %d", i), Status: store.StatusOpen, CreatedAt: at,
				Origin: "github-pr", OriginRef: "7",
				Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: c.head}},
			}, ""); err != nil {
				t.Fatal(err)
			}
		}
		c.materialize(t, 7)
	})
	run("eject", 7, func(t *testing.T, c *charPR) {
		c.materialize(t, 7)
		id := c.pointer(t, 7)
		c.eject(t, id)
		c.eject(t, id)
		c.eject(t, "R99")
		c.materialize(t, 7)
	})
	run("refusals", 7, func(t *testing.T, c *charPR) {
		err := c.m.Materialize(context.Background(), "bad ns", "app", 7)
		c.log = append(c.log, fmt.Sprintf("materialize bad repo: %v", err))
		err = c.m.Eject(context.Background(), "bad ns", "app", "R1")
		c.log = append(c.log, fmt.Sprintf("eject bad repo: %v", err))
		c.materialize(t, 99)
		c.m.cb.SetFetchGate(func(context.Context, string, string) error {
			c.log = append(c.log, "admit fetch refused")
			return errors.New("repository at its size cap")
		})
		c.materialize(t, 7)
	})

	return results
}

// checkPRGolden compares v, indented, with testdata/name, or writes it
// there when update is set.
func checkPRGolden(t *testing.T, name string, v any, update bool) {
	t.Helper()
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("testdata", name)
	if update {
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
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if string(want) != string(body) {
		got := filepath.Join(t.TempDir(), strings.TrimSuffix(name, ".json")+".got.json")
		_ = os.WriteFile(got, body, 0o644)
		t.Errorf("%s differs from the golden; got written to %s", name, got)
	}
}
