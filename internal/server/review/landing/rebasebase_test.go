package landing

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestRebaseBase derives where an older rebase land's commits start, and
// refuses when the commits below its top are not the review's own: their
// changes differ, or a commit's twin from elsewhere (another review's land,
// a direct push) stands in for one the rebase dropped.
func TestRebaseBase(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	// tr is the trailer a land that rewrote a commit gives it for id.
	tr := func(id string) string { return "\n\nReviewed-on: https://gs.example/acme/site/reviews/" + id }
	c := func(parent int, file, content, msg string) gittest.Commit {
		gc := gittest.Commit{Message: msg}
		if parent > 0 {
			gc.Parent = gittest.Mark(parent)
		}
		if file != "" {
			gc.Files = map[string]string{file: content}
		}
		return gc
	}
	cs := gittest.WriteCommits(t, bare,
		c(0, "f.txt", "v0\n", "base"),          // 1
		c(1, "a.txt", "a1\n", "a1"),            // 2 R1's own
		c(2, "a.txt", "a2\n", "a2"),            // 3 R1's own
		c(3, "b.txt", "b\n", "b"),              // 4 R2's own
		c(1, "f.txt", "v1\n", "main"),          // 5 main moved
		c(5, "a.txt", "a1\n", "a1"+tr("R1")),   // 6 R1 landed, rewritten
		c(6, "a.txt", "a2\n", "a2"+tr("R1")),   // 7 R1 landed, rewritten
		c(7, "b.txt", "b\n", "b"+tr("R2")),     // 8 R2 landed, rewritten
		c(1, "x.txt", "x\n", "x"),              // 9 R3's own
		c(9, "y.txt", "y\n", "y"),              // 10 R3's own
		c(8, "y.txt", "y\n", "y"+tr("R3")),     // 11 R3 landed, x dropped
		c(1, "p.txt", "p\n", "p"+tr("R9")),     // 12 X: R9's land of p
		c(1, "p.txt", "p\n", "p again"),        // 13 R4's own: X's twin
		c(13, "q.txt", "q\n", "q"),             // 14 R4's own
		c(12, "q.txt", "q\n", "q"+tr("R4")),    // 15 R4 landed on X, its twin dropped
		c(1, "p.txt", "p\n", "p, pushed"),      // 16 a direct push of p
		c(16, "q.txt", "q\n", "q"+tr("R4")),    // 17 R4 landed on the push, its twin dropped
		c(1, "", "", "empty"),                  // 18 R5's own, changes nothing
		c(18, "r.txt", "r\n", "r"),             // 19 R5's own
		c(5, "a.txt", "a1\n", "a1"+tr("R10")),  // 20 R10's trailer on R1's change
		c(20, "a.txt", "a2\n", "a2"+tr("R10")), // 21
		c(5, "a.txt", "a1\n", "a1"),            // 22 R1 landed without trailers
		c(22, "a.txt", "a2\n", "a2"),           // 23
	)
	at := func(n int) string { return cs[n-1] }

	rebaseLand := func(id, top string, own ...int) *store.Review {
		shas := make([]string, len(own))
		for i, n := range own {
			shas[i] = at(n)
		}
		return &store.Review{
			ReviewID: id, Repo: "acme/site", Status: store.StatusLanded, LandedMergeKind: store.MergeKindRebase, LandedCommitSHA: top,
			Patchsets: []store.Patchset{{Num: 1, TipSHA: shas[len(shas)-1], CommitSHAs: shas}},
		}
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		rev  *store.Review
		want string // "" = ErrBaseUnknown
	}{
		{"rewritten onto a moved base, with its trailer", rebaseLand("R1", at(7), 2, 3), at(5)},
		{"the second review of a batch land", rebaseLand("R2", at(8), 4), at(7)},
		{"fast-forwarded with its own commits", rebaseLand("R1", at(3), 2, 3), at(1)},
		{"a commit dropped when it landed", rebaseLand("R3", at(11), 9, 10), ""},
		{"more commits than history", rebaseLand("R1", at(2), 1, 2, 3), ""},
		// R4's first commit was dropped because X already made it: the two
		// commits below R4's top match R4's patch for patch, but the lower
		// one is not R4's, and reverting it would undo it too.
		{"a dropped commit's twin landed by another review", rebaseLand("R4", at(15), 13, 14), ""},
		{"a dropped commit's twin pushed directly", rebaseLand("R4", at(17), 13, 14), ""},
		{"a commit that changes nothing", rebaseLand("R5", at(19), 18, 19), ""},
		{"a trailer naming another review (R10 for R1)", rebaseLand("R1", at(21), 2, 3), ""},
		{"a rewritten land without trailers", rebaseLand("R1", at(23), 2, 3), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RebaseBase(ctx, bare, tc.rev)
			switch {
			case tc.want == "" && !errors.Is(err, revertplan.ErrBaseUnknown):
				t.Fatalf("RebaseBase = %q, %v; want ErrBaseUnknown", got, err)
			case tc.want != "" && (err != nil || got != tc.want):
				t.Fatalf("RebaseBase = %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	// The trailer must name a review of this repo's namespace, as the land
	// writes it (a rename keeps the namespace, so any name in it matches).
	other := rebaseLand("R1", at(7), 2, 3)
	other.Repo = "other/demo"
	if _, err := RebaseBase(ctx, bare, other); !errors.Is(err, revertplan.ErrBaseUnknown) {
		t.Fatalf("another repo's trailer: err = %v; want ErrBaseUnknown", err)
	}
	// A recorded base wins over derivation, even where derivation fails.
	recorded := rebaseLand("R3", at(11), 9, 10)
	recorded.LandedBaseSHA = at(8)
	if got, err := RebaseBase(ctx, bare, recorded); err != nil || got != at(8) {
		t.Fatalf("recorded base: RebaseBase = %q, %v; want %q", got, err, at(8))
	}
	// Only a rebase land has a range to derive.
	squash := rebaseLand("R1", at(7), 2, 3)
	squash.LandedMergeKind = store.MergeKindSquash
	if _, err := RebaseBase(ctx, bare, squash); !errors.Is(err, revertplan.ErrBaseUnknown) {
		t.Fatalf("squash land: err = %v; want ErrBaseUnknown", err)
	}
}
