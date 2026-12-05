package reviewfixture

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// ManyRepo is what BuildMany made. Review ids are R1..R<3n>: the landed
// reviews first, then the stack's, then one per solo branch.
type ManyRepo struct {
	Bare string
	Rec  registry.Repo
	// Landed are the reviews landed on main, oldest first.
	Landed []string
	// Stack are the open reviews of branch "stack", bottom first.
	Stack []string
	// Solos are the open reviews of branches solo-1..solo-<n>, one each.
	Solos []string
}

// BuildMany creates the repo acme/<name> under root with n of every shape a
// list page walks: n reviews landed on main, a stack of n open reviews on
// branch "stack", and n one-review stacks (solo-1..solo-n). Every review
// has a reviewer's comment and LGTM and the author's reply; the stack's
// reviews also have a resolved thread. Like Build it pins every patchset
// and records every manifest it writes, and it is deterministic, so
// two sizes of it differ only in how many of each there are, which is what
// a test that a page's cost does not grow with the reviews compares.
func BuildMany(t testing.TB, root, name string, n int) ManyRepo {
	t.Helper()
	if err := repotest.Create(root, Namespace, name); err != nil {
		t.Fatalf("reviewfixture: create repo: %v", err)
	}
	bare := repotest.Path(root, Namespace, name)
	const ident = "Fixture <fixture@example.com>"
	when := func(i int) time.Time { return at.Add(time.Duration(i) * time.Minute) }
	commits := []gittest.Commit{{When: at, Ident: ident, Message: "initial",
		Files: map[string]string{
			"README.md":             "hello\n",
			".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n",
		}}}
	// Landed on main: marks 2..n+1, main at the last.
	for i := 1; i <= n; i++ {
		c := gittest.Commit{Parent: gittest.Mark(i), When: when(i), Ident: ident,
			Message: fmt.Sprintf("landed: change %d", i),
			Files:   map[string]string{fmt.Sprintf("landed/%d.txt", i): "landed\n"}}
		if i == n {
			c.Ref = "refs/heads/main"
		}
		commits = append(commits, c)
	}
	if n == 0 {
		commits[0].Ref = "refs/heads/main"
	}
	mainMark := gittest.Mark(n + 1)
	// The stack: marks n+2..2n+1, each on the one below.
	for i := 1; i <= n; i++ {
		parent := mainMark
		if i > 1 {
			parent = gittest.Mark(n + i)
		}
		c := gittest.Commit{Parent: parent, When: when(n + i), Ident: ident,
			Message: fmt.Sprintf("stack: step %d", i),
			Files:   map[string]string{fmt.Sprintf("stack/%d.txt", i): "step\n"}}
		if i == n {
			c.Ref = "refs/heads/stack"
		}
		commits = append(commits, c)
	}
	// The solos: marks 2n+2..3n+1, each on main.
	for i := 1; i <= n; i++ {
		commits = append(commits, gittest.Commit{Ref: fmt.Sprintf("refs/heads/solo-%d", i),
			Parent: mainMark, When: when(2*n + i), Ident: ident,
			Message: fmt.Sprintf("solo: change %d", i),
			Files:   map[string]string{fmt.Sprintf("solo/%d.txt", i): "solo\n"}})
	}
	ids := gittest.WriteCommits(t, bare, commits...)
	trees := strings.Fields(gitOut(t, bare, append([]string{"rev-parse"}, treeSpecs(ids)...)...))
	tree := map[string]string{}
	for i, id := range ids {
		tree[id] = trees[i]
	}
	ps := func(base, tip, pushedBy string, min int) store.Patchset {
		return store.Patchset{
			Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, TipTreeSHA: tree[tip],
			BaseSHA: base, BaseTreeSHA: tree[base], CommitSHAs: []string{tip},
			BranchPushID: "push-" + tip[:7], CreatedAt: stamp(min), PushedByULID: pushedBy,
		}
	}

	out := ManyRepo{Bare: bare}
	var reviews []*store.Review
	num := 0
	next := func() string { num++; return fmt.Sprintf("R%d", num) }
	for i := 1; i <= n; i++ {
		id := next()
		out.Landed = append(out.Landed, id)
		reviews = append(reviews, &store.Review{ReviewID: id, BranchName: fmt.Sprintf("landed-%d", i),
			PositionInStack: 1, AuthorULID: Writer, Title: fmt.Sprintf("landed: change %d", i),
			Status: store.StatusLanded, CreatedAt: stamp(i), LandedAt: stamp(i + 1),
			LandedMergeKind: store.MergeKindSquash, LandedCommitSHA: ids[i], LandedByULID: Owner,
			LandID:    fmt.Sprintf("land-%d", i),
			Patchsets: []store.Patchset{ps(ids[i-1], ids[i], Writer, i)}})
	}
	var stackRows []manifest.ManifestRow
	for i := 1; i <= n; i++ {
		id := next()
		out.Stack = append(out.Stack, id)
		tip := ids[n+i]
		reviews = append(reviews, &store.Review{ReviewID: id, BranchName: "stack",
			PositionInStack: i, AuthorULID: Owner, Title: fmt.Sprintf("stack: step %d", i),
			Status: store.StatusOpen, CreatedAt: stamp(n + i),
			Patchsets: []store.Patchset{ps(ids[n+i-1], tip, Owner, n+i)}})
		stackRows = append(stackRows, manifest.ManifestRow{ReviewID: id, TipSHA: tip})
	}
	for i := 1; i <= n; i++ {
		id := next()
		out.Solos = append(out.Solos, id)
		tip := ids[2*n+i]
		branch := fmt.Sprintf("solo-%d", i)
		reviews = append(reviews, &store.Review{ReviewID: id, BranchName: branch,
			PositionInStack: 1, AuthorULID: Writer, Title: fmt.Sprintf("solo: change %d", i),
			Status: store.StatusOpen, CreatedAt: stamp(2*n + i), ReviewerULIDs: []string{Reviewer},
			Patchsets: []store.Patchset{ps(ids[n], tip, Writer, 2*n+i)}})
		writeManifest(t, bare, branch, tip, []manifest.ManifestRow{{ReviewID: id, TipSHA: tip}})
	}
	if n > 0 {
		writeManifest(t, bare, "stack", ids[2*n], stackRows)
	}

	ctx := context.Background()
	for _, r := range reviews {
		r.Repo = Namespace + "/" + name
		r.BaseBranch = "main"
		r.DefaultMergeKind = store.MergeKindSquash
		if _, err := storetest.SaveReview(ctx, bare, r, ""); err != nil {
			t.Fatalf("reviewfixture: save %s: %v", r.ReviewID, err)
		}
	}
	var branches []string
	if n > 0 {
		branches = append(branches, "stack")
	}
	for i := 1; i <= n; i++ {
		branches = append(branches, fmt.Sprintf("solo-%d", i))
	}
	recordPushes(t, bare, reviews, branches...)
	if n > 0 {
		if _, err := storetest.SaveBranchDescription(ctx, bare, &store.BranchDescription{
			Branch: "stack", Description: "Many steps, one stack.", UpdatedAt: stamp(0), UpdatedBy: Owner,
		}, ""); err != nil {
			t.Fatalf("reviewfixture: description: %v", err)
		}
	}

	for k, r := range reviews {
		thread := fmt.Sprintf("01HZ%022d", 2*k+1)
		reply := fmt.Sprintf("01HZ%022d", 2*k+2)
		opID := func(j int) string { return fmt.Sprintf("01HY%020d%02d", k, j) }
		min := 3*n + k
		appendOps(t, bare, r.ReviewID, Reviewer, min, []map[string]any{
			{"op": "comment_created", "op_id": opID(1), "comment_id": thread,
				"body": "Why this way?", "created_at": stamp(min), "anchor": ops.Anchor{Kind: ops.AnchorReview}},
			{"op": "lgtm_given", "op_id": opID(2), "patchset": 1, "created_at": stamp(min)},
		})
		bundle := []map[string]any{
			{"op": "comment_created", "op_id": opID(3), "comment_id": reply, "parent_id": thread,
				"body": "Because.", "created_at": stamp(min + 1), "anchor": ops.Anchor{Kind: ops.AnchorReview}},
		}
		if r.BranchName == "stack" {
			bundle = append(bundle, map[string]any{"op": "thread_resolved", "op_id": opID(4),
				"thread_id": thread, "created_at": stamp(min + 1)})
		}
		appendOps(t, bare, r.ReviewID, r.AuthorULID, min+1, bundle)
	}

	out.Rec = registry.Repo{
		ID:        repotest.ID(Namespace, name),
		Namespace: Namespace, Name: name, OwnerULID: Owner, DefaultBranch: "main",
		CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPrivate,
		WriteCollabs: []string{Writer, Reviewer},
	}
	return out
}

func treeSpecs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id + "^{tree}"
	}
	return out
}
