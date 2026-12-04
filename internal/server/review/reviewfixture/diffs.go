package reviewfixture

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// DiffsRepo is what BuildDiffs made.
type DiffsRepo struct {
	Bare string
	Rec  registry.Repo
	// Commits by name:
	//   m0  root commit on main: Go source, two files to rename, one to
	//       delete, a non-ASCII name, a PNG
	//   m1  main's tip: README edited (the drift under R1's patchset 2)
	//   a1  R1 patchset 1 on m0: Go edits, renames (one to a non-ASCII
	//       name), delete, binary edits, a new file with a space in its name
	//   a2  R1 patchset 2 on m1: a1's change plus a revision
	//   b1  R2 on a2: a file whose diff is over the render cap
	//   u1  uncovered on feat: a file over the context-expansion cap
	//   p1  R3, a GitHub PR synced while main was at m1, branched at m0
	//   s1  R4 on solo2, recorded with the bottom-of-stack empty base
	//   r0, r1  R5 on rec (position 2, its parent gone): r1 on r0
	//   x1, x2  R6 on clash: patchsets whose drift overlaps (no replay)
	//   d1, d2  delta: commits no review covers, for a branch-delta preview
	//   g1  a merge of p1 into m1 (merged), for the commit page
	Commits map[string]string
}

// DiffsName is the fixture's repo name; BuildDiffs takes the namespace,
// so tests that measure cold caches each get their own repo id.
const DiffsName = "diffs"

// GoSource is main.go at m0: enough functions for highlighting, block
// scopes, references and collapsed context between hunks.
const GoSource = `package demo

import "strings"

// Greeter says hello.
type Greeter struct {
	name  string
	count int
}

// NewGreeter builds a Greeter.
func NewGreeter(name string) *Greeter {
	return &Greeter{name: name}
}

// Greet greets once.
func (g *Greeter) Greet() string {
	g.count++
	msg := "hello, " + g.name
	return strings.ToUpper(msg)
}

// Count is how many times g greeted.
func (g *Greeter) Count() int {
	return g.count
}

func helper(n int) int {
	total := 0
	for i := 0; i < n; i++ {
		total += i
	}
	return total
}

func useHelper() int {
	total := helper(3)
	return total + helper(4)
}

// Table is a lookup table.
var Table = map[string]int{
	"one":   1,
	"two":   2,
	"three": 3,
	"four":  4,
	"five":  5,
	"six":   6,
	"seven": 7,
	"eight": 8,
	"nine":  9,
	"ten":   10,
}

func lookup(key string) (int, bool) {
	v, ok := Table[key]
	return v, ok
}

func main() {
	g := NewGreeter("world")
	_ = g.Greet()
	_ = useHelper()
	_, _ = lookup("two")
}
`

// diffsCommit is one commit of the fixture's fast-import stream.
type diffsCommit struct {
	name    string
	ref     string
	parent  string // a commit name, "" for a root
	merge   string // a second parent's name
	msg     string
	files   map[string]string
	deletes []string
}

// BuildDiffs creates the diffs fixture repo under root as ns/diffs. Like
// Build it pins every patchset and records every manifest it writes.
func BuildDiffs(t testing.TB, root, ns string) DiffsRepo {
	t.Helper()
	if err := repotest.Create(root, ns, DiffsName); err != nil {
		t.Fatalf("reviewfixture: create diffs repo: %v", err)
	}
	bare := repotest.Path(root, ns, DiffsName)
	edited := strings.Replace(GoSource, `msg := "hello, " + g.name`, `msg := "hi there, " + g.name`, 1)
	edited += "\n// Farewell says goodbye.\nfunc (g *Greeter) Farewell() string {\n\treturn \"bye, \" + g.name\n}\n"
	revised := strings.Replace(edited, "total += i", "total += i * 2", 1)
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00"
	renamed := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
	draft := "alpha\nbeta\ngamma\ndelta\nepsilon\nzeta\n"
	var big strings.Builder
	for i := 0; big.Len() <= 600*1024; i++ {
		fmt.Fprintf(&big, "line %06d of a file whose diff is over the render cap\n", i)
	}
	var huge strings.Builder
	for i := 0; huge.Len() <= 2*1024*1024+1024; i++ {
		fmt.Fprintf(&huge, "row %07d of a file over the context-expansion cap\n", i)
	}
	commits := []diffsCommit{
		{name: "m0", ref: "refs/heads/main", msg: "initial", files: map[string]string{
			"main.go":      GoSource,
			"README.md":    "# demo\n\nhello\n",
			"old_name.txt": renamed,
			"gone.txt":     "bye\n",
			"café.txt":     "cafe\n",
			"draft.txt":    draft,
			"logo.png":     png,
			"big.txt":      "small for now\n",
		}},
		{name: "m1", ref: "refs/heads/main", parent: "m0", msg: "readme: say more", files: map[string]string{
			"README.md": "# demo\n\nhello world\n",
		}},
		{name: "a1", parent: "m0", msg: "greeter: farewell, rename and tidy\n\nThe body explains the change\nover two lines.", files: map[string]string{
			"main.go":      edited,
			"new_name.txt": strings.Replace(renamed, "five", "FIVE", 1),
			"café.txt":     "café\n",
			"naïve.txt":    draft + "eta\n",
			"my notes.txt": "notes\n",
			"logo.png":     png + "\x01\x02",
			"data.bin":     "\x00\x01\x02\x03binary\x00",
		}, deletes: []string{"old_name.txt", "gone.txt", "draft.txt"}},
		{name: "a2", parent: "m1", msg: "greeter: farewell, rename and tidy", files: map[string]string{
			"main.go":      revised,
			"new_name.txt": strings.Replace(renamed, "five", "FIVE", 1),
			"café.txt":     "café\n",
			"naïve.txt":    draft + "eta\n",
			"my notes.txt": "notes\n",
			"logo.png":     png + "\x01\x02",
			"data.bin":     "\x00\x01\x02\x03binary\x00",
		}, deletes: []string{"old_name.txt", "gone.txt", "draft.txt"}},
		{name: "b1", parent: "a2", msg: "big: fill", files: map[string]string{
			"big.txt": big.String(),
			"main.go": strings.Replace(revised, `"ten":   10,`, `"ten":   10,
	"eleven": 11,`, 1),
		}},
		{name: "u1", ref: "refs/heads/feat", parent: "b1", msg: "huge: add", files: map[string]string{
			"huge.txt":  huge.String(),
			"notes.txt": "uncovered\n",
		}},
		{name: "p1", ref: "refs/heads/pr", parent: "m0", msg: "pr: add", files: map[string]string{
			"pr.txt": "from a pull request\n",
		}},
		{name: "s1", ref: "refs/heads/solo2", parent: "m1", msg: "solo2: add", files: map[string]string{
			"solo2.txt": "solo two\n",
		}},
		{name: "r0", parent: "m1", msg: "rec: parent", files: map[string]string{
			"rec.txt": "parent\n",
		}},
		{name: "r1", ref: "refs/heads/rec", parent: "r0", msg: "rec: child", files: map[string]string{
			"rec.txt": "parent\nchild\n",
		}},
		{name: "x1", parent: "m0", msg: "clash: readme", files: map[string]string{
			"README.md": "# demo\n\nhello clash\n",
		}},
		{name: "x2", ref: "refs/heads/clash", parent: "m1", msg: "clash: readme again", files: map[string]string{
			"README.md": "# demo\n\nhello world clash\n",
		}},
		{name: "d1", parent: "m1", msg: "delta: add", files: map[string]string{
			"delta.txt": "one\n",
		}},
		{name: "d2", ref: "refs/heads/delta", parent: "d1", msg: "delta: grow", files: map[string]string{
			"delta.txt": "one\ntwo\n",
			"main.go":   GoSource + "\n// delta\n",
		}},
		{name: "g1", ref: "refs/heads/merged", parent: "m1", merge: "p1", msg: "merge pr", files: map[string]string{
			"pr.txt": "from a pull request\n",
		}},
	}
	ids := writeDiffsCommits(t, bare, commits)
	c := map[string]string{}
	for i, dc := range commits {
		c[dc.name] = ids[i]
	}
	tree := func(sha string) string { return gitOut(t, bare, "rev-parse", sha+"^{tree}") }
	ps := func(num int, kind, base, tip string, min int) store.Patchset {
		p := store.Patchset{
			Num: num, Kind: kind, TipSHA: tip, TipTreeSHA: tree(tip),
			BaseSHA: base, CommitSHAs: []string{tip},
			BranchPushID: "push-" + tip[:7], CreatedAt: stamp(min), PushedByULID: Owner,
		}
		if base != "" {
			p.BaseTreeSHA = tree(base)
		}
		return p
	}
	repoQual := ns + "/" + DiffsName
	reviews := []*store.Review{
		{ReviewID: "R1", BranchName: "feat", PositionInStack: 1, Title: "greeter: farewell",
			Patchsets: []store.Patchset{
				ps(1, store.PatchsetKindInitial, c["m0"], c["a1"], 1),
				ps(2, store.PatchsetKindForcePush, c["m1"], c["a2"], 2),
			}},
		{ReviewID: "R2", BranchName: "feat", PositionInStack: 2, Title: "big: fill",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["a2"], c["b1"], 3)}},
		{ReviewID: "R3", BranchName: "pr", PositionInStack: 1, Title: "pr: add", Origin: "github-pr",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["m1"], c["p1"], 4)}},
		{ReviewID: "R4", BranchName: "solo2", PositionInStack: 1, Title: "solo2: add",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, "", c["s1"], 5)}},
		{ReviewID: "R5", BranchName: "rec", PositionInStack: 2, Title: "rec: child",
			Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial, c["r0"], c["r1"], 6)}},
		{ReviewID: "R6", BranchName: "clash", PositionInStack: 1, Title: "clash: readme",
			Patchsets: []store.Patchset{
				ps(1, store.PatchsetKindInitial, c["m0"], c["x1"], 7),
				ps(2, store.PatchsetKindForcePush, c["m1"], c["x2"], 8),
			}},
	}
	ctx := context.Background()
	for _, r := range reviews {
		r.Repo = repoQual
		r.BaseBranch = "main"
		r.AuthorULID = Owner
		r.Status = store.StatusOpen
		r.CreatedAt = stamp(1)
		r.DefaultMergeKind = store.MergeKindSquash
		if _, err := storetest.SaveReview(ctx, bare, r, ""); err != nil {
			t.Fatalf("reviewfixture: save %s: %v", r.ReviewID, err)
		}
	}
	writeManifest(t, bare, "feat", c["b1"], []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: c["a2"]}, {ReviewID: "R2", TipSHA: c["b1"]},
	})
	writeManifest(t, bare, "pr", c["p1"], []manifest.ManifestRow{{ReviewID: "R3", TipSHA: c["p1"]}})
	writeManifest(t, bare, "solo2", c["s1"], []manifest.ManifestRow{{ReviewID: "R4", TipSHA: c["s1"]}})
	writeManifest(t, bare, "rec", c["r1"], []manifest.ManifestRow{{ReviewID: "R5", TipSHA: c["r1"]}})
	writeManifest(t, bare, "clash", c["x2"], []manifest.ManifestRow{{ReviewID: "R6", TipSHA: c["x2"]}})
	recordPushes(t, bare, reviews, "feat", "pr", "solo2", "rec", "clash")
	if _, err := storetest.SaveBranchDescription(ctx, bare, &store.BranchDescription{
		Branch: "feat", Description: "Greeter farewell, then **fill** big.", UpdatedAt: stamp(10), UpdatedBy: Owner,
	}, ""); err != nil {
		t.Fatalf("reviewfixture: description: %v", err)
	}
	return DiffsRepo{
		Bare:    bare,
		Commits: c,
		Rec: registry.Repo{
			ID:        repotest.ID(ns, DiffsName),
			Namespace: ns, Name: DiffsName, OwnerULID: Owner, DefaultBranch: "main",
			CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPrivate,
			WriteCollabs: []string{Writer, Reviewer},
		},
	}
}

// writeDiffsCommits writes commits with one fast-import, as
// gittest.WriteCommits does, plus deletions and merges, which it lacks.
func writeDiffsCommits(t testing.TB, bare string, commits []diffsCommit) []string {
	t.Helper()
	const ident = "Fixture <fixture@example.com>"
	const scratch = "refs/gittest/scratch"
	mark := map[string]int{}
	var in strings.Builder
	for i, c := range commits {
		ref := c.ref
		if ref == "" {
			ref = scratch
		}
		mark[c.name] = i + 1
		when := at.Add(time.Duration(i) * time.Minute)
		date := fmt.Sprintf("%d %s", when.Unix(), when.Format("-0700"))
		msg := c.msg + "\n"
		fmt.Fprintf(&in, "reset %s\ncommit %s\nmark :%d\nauthor %s %s\ncommitter %s %s\ndata %d\n%s",
			ref, ref, i+1, ident, date, ident, date, len(msg), msg)
		if c.parent != "" {
			fmt.Fprintf(&in, "from :%d\n", mark[c.parent])
		}
		if c.merge != "" {
			fmt.Fprintf(&in, "merge :%d\n", mark[c.merge])
		}
		for _, p := range c.deletes {
			fmt.Fprintf(&in, "D %s\n", p)
		}
		for _, p := range slices.Sorted(maps.Keys(c.files)) {
			body := c.files[p]
			fmt.Fprintf(&in, "M 100644 inline %q\ndata %d\n%s\n", p, len(body), body)
		}
		fmt.Fprintf(&in, "\nget-mark :%d\n", i+1)
	}
	fmt.Fprintf(&in, "reset %s\n\n", scratch)
	ids := strings.Fields(gittest.FastImport(t, bare, in.String()))
	if len(ids) != len(commits) {
		t.Fatalf("reviewfixture: fast-import returned %d ids for %d commits", len(ids), len(commits))
	}
	return ids
}
