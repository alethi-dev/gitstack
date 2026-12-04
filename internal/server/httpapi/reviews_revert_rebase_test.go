package httpapi

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// rebaseLand is one review of rebaseLandedStack: its own commits (the
// patchset) and what the land put on main for them.
type rebaseLand struct {
	id, title string
	own       []string // the patchset's commits, oldest first
	base, top string   // landed range on main: base..top
}

// rebaseLandedStack lands, by rebase in one land, a stack whose reviews
// each add files (one commit per file, in order) onto a main that moved
// after the stack was pushed, so every landed commit is a rewrite. With
// recordBase the records carry landed_base_sha, as lands do now; without,
// they look like lands from before it was recorded. It returns main's tip
// before the land and the reviews, bottom first.
func (f *approvalFixture) rebaseLandedStack(t *testing.T, recordBase bool, files ...[]string) (string, []rebaseLand) {
	t.Helper()
	moved := commitFile(t, f.bare, f.base, "moved.txt", "main moved\n")
	ownTip, landTip := f.base, moved
	var lands []rebaseLand
	for i, fs := range files {
		l := rebaseLand{id: "R" + string(rune('1'+i)), title: "add " + strings.Join(fs, " "), base: landTip}
		ownBase := ownTip
		for _, name := range fs {
			ownTip = commitFile(t, f.bare, ownTip, name, name+"\n")
			l.own = append(l.own, ownTip)
			landTip = landedCommit(t, f.bare, landTip, name, l.id)
		}
		l.top = landTip
		r := openReviewWithPatchsetTree(t, f.bare, l.id, "feat", i+1, ownBase, ownTip)
		r.Patchsets[0].CommitSHAs = l.own
		r.Repo, r.Title, r.AuthorULID = "alice/demo", l.title, f.bob.ULID
		r.Status, r.LandedMergeKind, r.LandedCommitSHA = store.StatusLanded, store.MergeKindRebase, l.top
		r.LandedAt, r.LandID = "2026-10-16T10:00:00Z", "L1"
		if recordBase {
			r.LandedBaseSHA = l.base
		}
		if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		lands = append(lands, l)
	}
	mustUpdateRef(t, f.bare, "refs/heads/main", landTip)
	f.reviewSeq = len(files)
	return moved, lands
}

type revertResponse struct {
	Branch    string   `json:"branch"`
	ReviewIDs []string `json:"review_ids"`
	Error     struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// landedCommit is a commit a rebase land rewrote for reviewID: it adds
// file on parent and carries the review's Reviewed-on trailer.
func landedCommit(t *testing.T, bare, parent, file, reviewID string) string {
	t.Helper()
	return gittest.WriteCommits(t, bare, gittest.Commit{Parent: parent, Files: map[string]string{file: file + "\n"},
		Message: "add " + file + "\n\nReviewed-on: https://gs.example/alice/demo/reviews/" + reviewID})[0]
}

// lsTree is the file names in rev's tree.
func lsTree(t *testing.T, bare, rev string) []string {
	t.Helper()
	out, err := newGitCmd(bare, "ls-tree", "--name-only", rev).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))
}

// checkRangeReverts checks that the revert branch holds one commit per
// reverted land, newest land first, each worded as RangeMessage, and
// returns the branch tip.
func checkRangeReverts(t *testing.T, f *approvalFixture, got revertResponse, reverted ...rebaseLand) string {
	t.Helper()
	m := readServerManifest(t, f.bare, got.Branch)
	if len(m.Reviews) != len(reverted) || len(got.ReviewIDs) != len(reverted) {
		t.Fatalf("manifest %+v, reviews %v; want %d reviews", m, got.ReviewIDs, len(reverted))
	}
	parent := mustRevParse(t, f.bare, "refs/heads/main")
	for i, l := range reverted {
		row := m.Reviews[i]
		rev, _, err := storetest.LoadReview(context.Background(), f.bare, row.ReviewID)
		if err != nil {
			t.Fatal(err)
		}
		if rev.Title != revertplan.ReviewTitle(l.title) || rev.Status != store.StatusOpen {
			t.Errorf("%s = %q (%s); want %q open", row.ReviewID, rev.Title, rev.Status, revertplan.ReviewTitle(l.title))
		}
		if p := mustRevParse(t, f.bare, row.TipSHA+"^"); p != parent {
			t.Errorf("%s's revert commit sits on %s; want %s (one commit per land)", row.ReviewID, p, parent)
		}
		msg, err := newGitCmd(f.bare, "log", "-1", "--format=%B", row.TipSHA).Output()
		if err != nil {
			t.Fatal(err)
		}
		want := revertplan.RangeMessage(revertplan.Target{Title: l.title, LandedBaseSHA: l.base, LandedSHA: l.top})
		if strings.TrimSpace(string(msg)) != strings.TrimSpace(want) {
			t.Errorf("%s's message = %q; want %q", row.ReviewID, msg, want)
		}
		parent = row.TipSHA
	}
	return parent
}

// TestRevertRebaseLands reverts rebase lands on the server: one review's
// range comes off as one commit, a batch land reverts newest first, and a
// land recorded before its base was derives it, on both review stores.
func TestRevertRebaseLands(t *testing.T) {
	t.Parallel()
	t.Run("postgres", func(t *testing.T) {
		t.Run("one commit", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			moved, lands := f.rebaseLandedStack(t, true, []string{"a.txt"})
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":""}`, &got); code != 200 {
				t.Fatalf("status %d: %+v", code, got.Error)
			}
			tip := checkRangeReverts(t, f, got, lands[0])
			if a, b := mustRevParse(t, f.bare, tip+"^{tree}"), mustRevParse(t, f.bare, moved+"^{tree}"); a != b {
				t.Fatalf("revert tip tree %s, want main's from before the land %s", a, b)
			}
		})

		t.Run("several commits", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			moved, lands := f.rebaseLandedStack(t, true, []string{"a.txt", "b.txt", "c.txt"})
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo"}`, &got); code != 200 {
				t.Fatalf("status %d: %+v", code, got.Error)
			}
			tip := checkRangeReverts(t, f, got, lands[0])
			if a, b := mustRevParse(t, f.bare, tip+"^{tree}"), mustRevParse(t, f.bare, moved+"^{tree}"); a != b {
				t.Fatalf("revert tip tree %s, want %s", a, b)
			}
		})

		for _, recorded := range []bool{true, false} {
			name := map[bool]string{true: "batch land", false: "batch land recorded before its base was"}[recorded]
			t.Run(name+", reverted together", func(t *testing.T) {
				f := newApprovalFixture(t, "")
				moved, lands := f.rebaseLandedStack(t, recorded, []string{"a.txt", "b.txt"}, []string{"c.txt"})
				var got revertResponse
				if code := f.do(t, "POST", "/reviews/R2/revert", aliceToken, `{"branch":""}`, &got); code != 200 {
					t.Fatalf("status %d: %+v", code, got.Error)
				}
				if got.Branch != "revert-r1-r2" {
					t.Fatalf("branch %q", got.Branch)
				}
				tip := checkRangeReverts(t, f, got, lands[1], lands[0])
				if a, b := mustRevParse(t, f.bare, tip+"^{tree}"), mustRevParse(t, f.bare, moved+"^{tree}"); a != b {
					t.Fatalf("revert tip tree %s, want %s", a, b)
				}
			})
			t.Run(name+", lower review alone", func(t *testing.T) {
				f := newApprovalFixture(t, "")
				_, lands := f.rebaseLandedStack(t, recorded, []string{"a.txt", "b.txt"}, []string{"c.txt"})
				var got revertResponse
				if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo-r1"}`, &got); code != 200 {
					t.Fatalf("status %d: %+v", code, got.Error)
				}
				tip := checkRangeReverts(t, f, got, lands[0])
				want := []string{"base.txt", "c.txt", "moved.txt"}
				if files := lsTree(t, f.bare, tip); !reflect.DeepEqual(files, want) {
					t.Fatalf("files after reverting R1 = %v; want %v", files, want)
				}
			})
		}

		t.Run("page offers revert with the derived base", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			_, lands := f.rebaseLandedStack(t, false, []string{"a.txt", "b.txt"}, []string{"c.txt"})
			for _, l := range lands {
				var agg struct {
					LandedBaseSHA string `json:"landed_base_sha"`
					Capabilities  struct {
						CanRevert bool `json:"can_revert"`
					} `json:"capabilities"`
				}
				if code := f.do(t, "GET", "/reviews/"+l.id, aliceToken, "", &agg); code != 200 {
					t.Fatalf("GET %s: status %d", l.id, code)
				}
				if agg.LandedBaseSHA != l.base || !agg.Capabilities.CanRevert {
					t.Errorf("%s: landed_base_sha %q can_revert %v; want %q true", l.id, agg.LandedBaseSHA, agg.Capabilities.CanRevert, l.base)
				}
			}
		})

		t.Run("the reviews list carries a recorded base", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			_, lands := f.rebaseLandedStack(t, true, []string{"a.txt", "b.txt"}, []string{"c.txt"})
			var list struct {
				Reviews []struct {
					ReviewID      string `json:"review_id"`
					LandedBaseSHA string `json:"landed_base_sha"`
				} `json:"reviews"`
			}
			if code := f.do(t, "GET", "/reviews?branch=feat&status=landed", aliceToken, "", &list); code != 200 || len(list.Reviews) != 2 {
				t.Fatalf("list: status %d, %+v", code, list)
			}
			for i, r := range list.Reviews {
				if r.ReviewID != lands[i].id || r.LandedBaseSHA != lands[i].base {
					t.Errorf("list entry %d = %+v; want %s on %s", i, r, lands[i].id, lands[i].base)
				}
			}
		})

		t.Run("underivable base refuses", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			_, lands := f.rebaseLandedStack(t, false, []string{"a.txt"})
			// The record says two commits, but only one landed (the
			// other emptied and was dropped): the commits below the top
			// are not the review's own.
			extra := commitFile(t, f.bare, lands[0].own[0], "gone.txt", "gone\n")
			if err := storetest.Mutate(context.Background(), f.bare, "R1", func(r *store.Review) error {
				r.Patchsets[0].CommitSHAs = []string{lands[0].own[0], extra}
				r.Patchsets[0].TipSHA = extra
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var agg struct {
				LandedBaseSHA string `json:"landed_base_sha"`
				Capabilities  struct {
					CanRevert bool `json:"can_revert"`
				} `json:"capabilities"`
			}
			if code := f.do(t, "GET", "/reviews/R1", aliceToken, "", &agg); code != 200 || agg.LandedBaseSHA != "" || agg.Capabilities.CanRevert {
				t.Fatalf("GET R1: status %d, %+v; want no base and can_revert false", code, agg)
			}
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo"}`, &got); code != 409 || got.Error.Code != "rebase_base_unknown" {
				t.Fatalf("status %d %+v; want 409 rebase_base_unknown", code, got.Error)
			}
			if !strings.Contains(got.Error.Message, "R1 landed via rebase") {
				t.Errorf("message %q", got.Error.Message)
			}
			if _, err := newGitCmd(f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/undo").Output(); err == nil {
				t.Fatal("a refused revert created its branch")
			}
		})

		t.Run("a dropped commit's twin landed by another review refuses", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			// R1 lands X; R2's first commit is X's twin, dropped when R2
			// rebased onto X, so only its second commit landed.
			x := commitFile(t, f.bare, f.base, "p.txt", "p\n")
			twin := gittest.WriteCommits(t, f.bare, gittest.Commit{Parent: f.base, Files: map[string]string{"p.txt": "p\n"}, Message: "p again"})[0]
			own := commitFile(t, f.bare, twin, "q.txt", "q.txt\n")
			top := landedCommit(t, f.bare, x, "q.txt", "R2")
			mustUpdateRef(t, f.bare, "refs/heads/main", top)
			for i, l := range []struct{ base, tip, landed, kind string }{
				{f.base, x, x, store.MergeKindSquash},
				{f.base, own, top, store.MergeKindRebase},
			} {
				id := []string{"R1", "R2"}[i]
				r := openReviewWithPatchsetTree(t, f.bare, id, "feat-"+id, 1, l.base, l.tip)
				if id == "R2" {
					r.Patchsets[0].CommitSHAs = []string{twin, own}
				}
				r.Repo, r.Title, r.AuthorULID = "alice/demo", "change "+id, f.bob.ULID
				r.Status, r.LandedMergeKind, r.LandedCommitSHA, r.LandedAt = store.StatusLanded, l.kind, l.landed, "2026-10-16T10:00:00Z"
				if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
					t.Fatal(err)
				}
			}
			f.reviewSeq = 2
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R2/revert", aliceToken, `{"branch":"undo"}`, &got); code != 409 || got.Error.Code != "rebase_base_unknown" {
				t.Fatalf("status %d %+v; want 409 rebase_base_unknown (reverting would undo R1's X)", code, got.Error)
			}
		})

		t.Run("conflict refuses", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			f.rebaseLandedStack(t, true, []string{"a.txt", "b.txt"})
			tip := mustRevParse(t, f.bare, "refs/heads/main")
			mustUpdateRef(t, f.bare, "refs/heads/main", commitFile(t, f.bare, tip, "a.txt", "changed\n"))
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo"}`, &got); code != 409 || got.Error.Code != "revert_conflict" {
				t.Fatalf("status %d %+v; want 409 revert_conflict", code, got.Error)
			}
		})

		t.Run("an undone change has nothing to revert", func(t *testing.T) {
			f := newApprovalFixture(t, "")
			moved, _ := f.rebaseLandedStack(t, true, []string{"a.txt", "b.txt"})
			// Main takes the whole change back by hand.
			mustUpdateRef(t, f.bare, "refs/heads/main", commitTree(t, f.bare, moved, mustRevParse(t, f.bare, "refs/heads/main")))
			var got revertResponse
			if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo"}`, &got); code != 409 || got.Error.Code != "nothing_to_revert" {
				t.Fatalf("status %d %+v; want 409 nothing_to_revert", code, got.Error)
			}
		})
	})
}

// commitTree commits treeOf's tree on parent.
func commitTree(t *testing.T, bare, treeOf, parent string) string {
	t.Helper()
	out, err := newGitCmd(bare, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", "-p", parent, "-m", "undo", treeOf+"^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
