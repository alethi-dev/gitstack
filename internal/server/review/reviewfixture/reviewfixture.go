// Package reviewfixture builds one deterministic repo with review state in
// every shape the read paths serve: an open stack with comments, LGTMs and
// a revised patchset, a second open stack waiting on a requested reviewer,
// a stack whose reviews all landed with commits pushed above it, a landed
// review on the base branch, stack descriptions, and a landing policy. The
// same ids, times and commits come out on every run, so tests can compare
// whole pages and payloads. Only test code imports this package.
package reviewfixture

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// The fixture's people. Owner owns the repo; Writer and Reviewer are
// write collaborators.
const (
	Owner    = "01HX0000000000000000000001"
	Writer   = "01HX0000000000000000000002"
	Reviewer = "01HX0000000000000000000003"

	OwnerHandle    = "olive"
	WriterHandle   = "wren"
	ReviewerHandle = "rhea"
)

// Namespace and Name place the repo.
const (
	Namespace = "acme"
	Name      = "site"
)

// Comment ids the tests can point at.
const (
	// LineComment is Reviewer's comment on R1, anchored to a line of
	// patchset 1 (so the page maps it onto patchset 2).
	LineComment = "01HZ0000000000000000000C01"
	// Reply is Owner's reply to LineComment.
	Reply = "01HZ0000000000000000000C02"
	// AgentComment is Owner's review-level agent comment on R1, resolved.
	AgentComment = "01HZ0000000000000000000C03"
	// SiblingComment is Writer's open thread on R2.
	SiblingComment = "01HZ0000000000000000000C04"
)

// Repo is what Build made.
type Repo struct {
	Bare string
	Rec  registry.Repo
	// Commits by name: main, c0 (R1 patchset 1), c1 (R1 patchset 2), c2
	// (R2), c3 (uncovered on stack), c4 (R3 on solo), c5 (R4, landed) and c6
	// (uncovered on landed-top).
	Commits map[string]string
}

var at = time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)

func stamp(min int) string { return at.Add(time.Duration(min) * time.Minute).Format(time.RFC3339) }

// Build creates the repo acme/site under root, at its test id's path
// (repotest). It writes the review data through the store, so it builds
// the same repo on Postgres and on git, and leaves it as the pushes that
// made its reviews would have: every patchset pinned, every manifest
// recorded.
func Build(t testing.TB, root string) Repo {
	t.Helper()
	if err := repotest.Create(root, Namespace, Name); err != nil {
		t.Fatalf("reviewfixture: create repo: %v", err)
	}
	bare := repotest.Path(root, Namespace, Name)
	const ident = "Fixture <fixture@example.com>"
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", When: at, Ident: ident, Message: "initial",
			Files: map[string]string{
				"README.md":             "hello\n",
				"app.txt":               "line1\nline2\nline3\nline4\n",
				".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n",
			}},
		gittest.Commit{Parent: gittest.Mark(1), When: at.Add(time.Minute), Ident: ident, Message: "app: shout line two (first try)",
			Files: map[string]string{"app.txt": "line1\nline2!\nline3\nline4\n"}},
		gittest.Commit{Parent: gittest.Mark(1), When: at.Add(2 * time.Minute), Ident: ident, Message: "app: shout line two",
			Files: map[string]string{"app.txt": "line1\nLINE2\nline3\nline4\n"}},
		gittest.Commit{Parent: gittest.Mark(3), When: at.Add(3 * time.Minute), Ident: ident, Message: "lib: add",
			Files: map[string]string{"lib.txt": "lib\n"}},
		gittest.Commit{Ref: "refs/heads/stack", Parent: gittest.Mark(4), When: at.Add(4 * time.Minute), Ident: ident, Message: "notes: wip",
			Files: map[string]string{"notes.txt": "wip\n"}},
		gittest.Commit{Ref: "refs/heads/solo", Parent: gittest.Mark(1), When: at.Add(5 * time.Minute), Ident: ident, Message: "solo: add",
			Files: map[string]string{"solo.txt": "solo\n"}},
		gittest.Commit{Parent: gittest.Mark(1), When: at.Add(6 * time.Minute), Ident: ident, Message: "top: landed",
			Files: map[string]string{"top.txt": "top\n"}},
		gittest.Commit{Ref: "refs/heads/landed-top", Parent: gittest.Mark(7), When: at.Add(7 * time.Minute), Ident: ident, Message: "top: after land",
			Files: map[string]string{"top.txt": "top 2\n"}},
	)
	c := map[string]string{
		"main": ids[0], "c0": ids[1], "c1": ids[2], "c2": ids[3], "c3": ids[4],
		"c4": ids[5], "c5": ids[6], "c6": ids[7],
	}
	tree := func(sha string) string { return gitOut(t, bare, "rev-parse", sha+"^{tree}") }

	ps := func(num int, kind, base, tip string, pushedBy string, min int) store.Patchset {
		return store.Patchset{
			Num: num, Kind: kind, TipSHA: tip, TipTreeSHA: tree(tip),
			BaseSHA: base, BaseTreeSHA: tree(base), CommitSHAs: []string{tip},
			BranchPushID: "push-" + tip[:7], CreatedAt: stamp(min), PushedByULID: pushedBy,
		}
	}
	reviews := []*store.Review{
		{ReviewID: "R1", BranchName: "stack", PositionInStack: 1, AuthorULID: Owner,
			Title: "app: shout line two", Status: store.StatusOpen, CreatedAt: stamp(1),
			Patchsets: []store.Patchset{
				ps(1, store.PatchsetKindInitial, c["main"], c["c0"], Owner, 1),
				ps(2, store.PatchsetKindForcePush, c["main"], c["c1"], Owner, 2),
			}},
		{ReviewID: "R2", BranchName: "stack", PositionInStack: 2, AuthorULID: Owner,
			Title: "lib: add", Status: store.StatusOpen, CreatedAt: stamp(3),
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["c1"], c["c2"], Owner, 3)}},
		{ReviewID: "R3", BranchName: "solo", PositionInStack: 1, AuthorULID: Writer,
			Title: "solo: add", Status: store.StatusOpen, CreatedAt: stamp(5),
			ReviewerULIDs: []string{Owner},
			Patchsets:     []store.Patchset{ps(1, store.PatchsetKindInitial, c["main"], c["c4"], Writer, 5)}},
		{ReviewID: "R4", BranchName: "landed-top", PositionInStack: 1, AuthorULID: Reviewer,
			Title: "top: landed", Status: store.StatusLanded, CreatedAt: stamp(6),
			LandedAt: stamp(8), LandedMergeKind: store.MergeKindSquash, LandedCommitSHA: c["main"],
			LandedByULID: Owner, LandID: "land-1",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["main"], c["c5"], Reviewer, 6)}},
		{ReviewID: "R5", BranchName: "old", PositionInStack: 1, AuthorULID: Writer,
			Title: "readme: hello", Status: store.StatusLanded, CreatedAt: stamp(0),
			LandedAt: stamp(9), LandedMergeKind: store.MergeKindSquash, LandedCommitSHA: c["c4"],
			LandedByULID: Owner, LandID: "land-2",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["main"], c["c4"], Writer, 0)}},
	}
	ctx := context.Background()
	for _, r := range reviews {
		r.Repo = Namespace + "/" + Name
		r.BaseBranch = "main"
		r.DefaultMergeKind = store.MergeKindSquash
		if _, err := storetest.SaveReview(ctx, bare, r, ""); err != nil {
			t.Fatalf("reviewfixture: save %s: %v", r.ReviewID, err)
		}
	}
	writeManifest(t, bare, "stack", c["c2"], []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: c["c1"]}, {ReviewID: "R2", TipSHA: c["c2"]},
	})
	writeManifest(t, bare, "solo", c["c4"], []manifest.ManifestRow{{ReviewID: "R3", TipSHA: c["c4"]}})
	writeManifest(t, bare, "landed-top", c["c5"], []manifest.ManifestRow{{ReviewID: "R4", TipSHA: c["c5"]}})
	recordPushes(t, bare, reviews, "stack", "solo", "landed-top")

	for branch, text := range map[string]string{
		"stack":      "Shout line two, then add the lib.\n\nThe second paragraph is detail.",
		"landed-top": "Top file, landed already.",
	} {
		if _, err := storetest.SaveBranchDescription(ctx, bare, &store.BranchDescription{
			Branch: branch, Description: text, UpdatedAt: stamp(10), UpdatedBy: Owner,
		}, ""); err != nil {
			t.Fatalf("reviewfixture: description %s: %v", branch, err)
		}
	}

	appendOps(t, bare, "R1", Reviewer, 11, []map[string]any{
		{"op": "comment_created", "op_id": "01HY0000000000000000000P01", "comment_id": LineComment,
			"body": "Why **shout**?", "created_at": stamp(11),
			"anchor": ops.Anchor{Kind: ops.AnchorLine, CommitSHA: c["c0"], File: "app.txt", StartLine: 2, EndLine: 2}},
		{"op": "lgtm_given", "op_id": "01HY0000000000000000000P02", "patchset": 2, "created_at": stamp(14)},
	})
	appendOps(t, bare, "R1", Owner, 12, []map[string]any{
		{"op": "comment_created", "op_id": "01HY0000000000000000000P03", "comment_id": Reply, "parent_id": LineComment,
			"body": "Emphasis.", "created_at": stamp(12), "anchor": ops.Anchor{Kind: ops.AnchorReview}},
		{"op": "comment_created", "op_id": "01HY0000000000000000000P04", "comment_id": AgentComment,
			"body": "Checked the tests.", "created_at": stamp(13), "client_kind": "agent", "tool_name": "claude",
			"anchor": ops.Anchor{Kind: ops.AnchorReview}},
		{"op": "thread_resolved", "op_id": "01HY0000000000000000000P05", "thread_id": AgentComment, "created_at": stamp(13)},
	})
	appendOps(t, bare, "R2", Writer, 15, []map[string]any{
		{"op": "comment_created", "op_id": "01HY0000000000000000000P06", "comment_id": SiblingComment,
			"body": "Needs a test.", "created_at": stamp(15), "anchor": ops.Anchor{Kind: ops.AnchorReview}},
	})

	return Repo{
		Bare:    bare,
		Commits: c,
		Rec: registry.Repo{
			ID:        repotest.ID(Namespace, Name),
			Namespace: Namespace, Name: Name, OwnerULID: Owner, DefaultBranch: "main",
			CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPrivate,
			WriteCollabs: []string{Writer, Reviewer},
		},
	}
}

// recordPushes leaves the repo at bare as the pushes that made its reviews
// would have: a pin at every patchset's tip, and each of branches'
// manifests recorded (storetest.RecordManifest, a no-op on git). The
// fixtures write their records and manifests themselves rather than
// through a push, so without it a repo whose records are not git refs would
// owe each branch a catch-up and pin nothing, which the next repo-locked
// operation and the review audit would take for an unrecorded push and
// unpinned patchsets.
func recordPushes(t testing.TB, bare string, recs []*store.Review, branches ...string) {
	t.Helper()
	ctx := context.Background()
	for _, rec := range recs {
		for _, ps := range rec.Patchsets {
			if err := store.WritePatchsetPin(ctx, bare, rec.ReviewID, ps.Num, ps.TipSHA); err != nil {
				t.Fatalf("reviewfixture: pin %s/%d: %v", rec.ReviewID, ps.Num, err)
			}
		}
	}
	for _, branch := range branches {
		storetest.RecordManifest(t, bare, branch)
	}
}

func writeManifest(t testing.TB, bare, branch, tip string, rows []manifest.ManifestRow) {
	t.Helper()
	body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: branch, BranchTip: tip, Reviews: rows})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := refs.HashObject(context.Background(), bare, body)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatal(err)
	}
	gitOut(t, bare, "update-ref", ref, blob)
}

func appendOps(t testing.TB, bare, reviewID, author string, min int, rows []map[string]any) {
	t.Helper()
	raw := make([]json.RawMessage, 0, len(rows))
	for _, o := range rows {
		o["author"] = author
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, b)
	}
	ctx := context.Background()
	h, err := storetest.Open(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID:   reviewID,
			AuthorULID: author,
			Ops:        raw,
			At:         at.Add(time.Duration(min) * time.Minute),
			Message:    "fixture ops",
		})
	}); err != nil {
		t.Fatalf("reviewfixture: append ops %s by %s: %v", reviewID, author, err)
	}
}

func gitOut(t testing.TB, bare string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).Output()
	if err != nil {
		t.Fatalf("reviewfixture: git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
