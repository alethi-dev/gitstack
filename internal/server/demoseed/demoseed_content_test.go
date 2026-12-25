package demoseed_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// TestSeedContentGolden pins what the demo seed writes into every demo
// repo, in terms that do not depend on where the review data lives
// (testdata/demo_content.golden): the git refs that stay in git (branches,
// manifests, patchset pins, the PR's base) with their objects, every review
// record, stack description and op log as the store reads them back, and
// the next review number. It also checks that every manifest the seed
// wrote is recorded, so no branch owes a catch-up.
//
// Op, comment and thread ids are minted on every seed; each is named by
// its first appearance. The PR materializer stamps the PR's review and its
// manifest with the clock; their times and the manifest's blob are masked.
// Regenerate with -update only for an intended change.
func TestSeedContentGolden(t *testing.T) {
	got := seedContent(t)
	path := filepath.Join("testdata", "demo_content.golden")
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if !bytes.Equal(got, want) {
		out := filepath.Join(t.TempDir(), "demo_content.golden")
		_ = os.WriteFile(out, got, 0o644)
		t.Errorf("demo content differs from the golden; got written to %s", out)
	}
}

// seedContent seeds the demo, with its GitHub side, and returns every demo
// repo's content (see TestSeedContentGolden).
func seedContent(t *testing.T) []byte {
	t.Helper()
	core := onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	root := t.TempDir()
	rs := registry.NewPostgresStore(sqlDB)
	d := gitDeps(root, demoseed.Deps{Users: users.NewPostgresStore(sqlDB), Repos: rs, DB: sqlDB})
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	recs, err := rs.ListByNamespace(ctx, demoseed.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(recs, func(a, b registry.Repo) int { return strings.Compare(a.Name, b.Name) })
	var b strings.Builder
	for _, rec := range recs {
		bare := core.Dir(t, rec.ID)
		fmt.Fprintf(&b, "repo %s/%s\n", rec.Namespace, rec.Name)
		repoContent(t, &b, bare)
	}
	return []byte(b.String())
}

var (
	contentTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	contentID   = regexp.MustCompile(`"(op_id|comment_id|thread_id|parent_id)":"([0-9A-Z]{26})"`)
)

// repoContent writes the content of the demo repo at bare to b.
func repoContent(t *testing.T, b *strings.Builder, bare string) {
	t.Helper()
	ctx := context.Background()
	h := storetest.MustOpen(t, bare)
	// The seed pins every patchset as a push does, so a demo repo has
	// nothing for the review audit either: no unpinned patchset, no drift.
	audit, err := store.AuditReviews(ctx, h, bare)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Invalid) > 0 || len(audit.Drift) > 0 {
		t.Errorf("%s: the review audit finds invalid %+v, drift %+v", bare, audit.Invalid, audit.Drift)
	}

	head, err := exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString("HEAD -> " + string(head))
	out, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "--format=%(objectname) %(refname)").Output()
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]string{}
	for line := range strings.Lines(string(out)) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if storetest.IsReviewDataRef(ref) {
			continue
		}
		if branch, ok := strings.CutSuffix(strings.TrimPrefix(ref, "refs/gitstack/branches/"), "/manifest"); ok && strings.HasPrefix(ref, "refs/gitstack/branches/") {
			manifests[branch] = sha
			if strings.HasPrefix(branch, "gh-pr/") {
				sha = "<clock>"
			}
		}
		b.WriteString(sha + " " + ref + "\n")
	}

	ids := map[string]string{}
	name := func(s string) string {
		return contentID.ReplaceAllStringFunc(s, func(m string) string {
			sub := contentID.FindStringSubmatch(m)
			n, ok := ids[sub[2]]
			if !ok {
				n = fmt.Sprintf("<id%d>", len(ids)+1)
				ids[sub[2]] = n
			}
			return `"` + sub[1] + `":"` + n + `"`
		})
	}
	reviewIDs, err := h.ListReviewIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(reviewIDs, func(a, b string) int { return cmpReviewIDs(a, b) })
	for _, id := range reviewIDs {
		rev, _, err := h.LoadReview(ctx, id)
		if err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		body, err := json.Marshal(rev)
		if err != nil {
			t.Fatal(err)
		}
		line := string(body)
		if rev.Origin == "github-pr" {
			line = contentTime.ReplaceAllString(line, "<clock>")
		}
		b.WriteString("record " + id + " " + line + "\n")
		authors, err := h.ReviewOps(ctx, id)
		if err != nil {
			t.Fatalf("ops of %s: %v", id, err)
		}
		for _, a := range authors {
			b.WriteString("  ops by " + a.AuthorULID + "\n")
			for _, op := range a.Ops {
				// jsonb keeps neither key order nor spacing: compare the
				// op's fields.
				var fields map[string]any
				if err := json.Unmarshal(op, &fields); err != nil {
					t.Fatalf("op of %s: %v", id, err)
				}
				norm, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				b.WriteString("    " + name(string(norm)) + "\n")
			}
		}
	}

	descs, err := h.BranchDescriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range slices.Sorted(maps.Keys(descs)) {
		d := descs[branch]
		fmt.Fprintf(b, "description %s by %s at %s: %q\n", branch, d.UpdatedBy, d.UpdatedAt, d.Description)
	}
	next, err := h.NextReviewID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(b, "next review R%d\n", next)

	// The seed's manifest writes recorded themselves (the server's rule 7):
	// nothing is owed.
	for branch, blob := range manifests {
		rb, err := h.RecordedBranch(ctx, branch)
		if err != nil {
			t.Fatal(err)
		}
		if rb.Manifest != blob {
			t.Errorf("%s: %s's recorded manifest is %q; want its manifest ref's %s", bare, branch, rb.Manifest, blob)
		}
	}
}

// cmpReviewIDs orders R<n> ids by number.
func cmpReviewIDs(a, b string) int {
	var x, y int
	_, _ = fmt.Sscanf(a, "R%d", &x)
	_, _ = fmt.Sscanf(b, "R%d", &y)
	return x - y
}
