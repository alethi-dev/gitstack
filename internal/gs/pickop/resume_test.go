package pickop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// A conflicting pick pauses with the pick in progress; --continue records
// the resolution with the picked author and goes on, --abort puts the
// branch and manifest back.
func TestPickConflictContinueAndAbort(t *testing.T) {
	for _, mode := range []string{"continue", "abort"} {
		t.Run(mode, func(t *testing.T) {
			wd, _, r2, _, _ := stack(t)
			gittest.Git(t, wd, "checkout", "-q", "other")
			gittest.Git(t, wd, "config", "user.name", "Other Author")
			c1 := commit(t, wd, "shared.txt", "theirs\n", "other: shared")
			c2 := commit(t, wd, "o3.txt", "o3\n", "other: three")
			gittest.Git(t, wd, "config", "user.name", "me")
			gittest.Git(t, wd, "checkout", "-q", "feature")
			commit(t, wd, "shared.txt", "ours\n", "r2 edits shared")
			top := gittest.Git(t, wd, "rev-parse", "HEAD")
			m := loadTips(t, wd)
			m.Reviews[1].TipSHA, m.BranchTip = top, top
			if err := manifest.Save(wd, m); err != nil {
				t.Fatal(err)
			}
			_ = r2

			_, err := Start(context.Background(), Opts{Workdir: wd, Revs: []string{c1, c2}, Stdout: io.Discard})
			if err == nil || !strings.Contains(err.Error(), "gs pick --continue") {
				t.Fatalf("Start: %v; want a conflict pointing at gs pick --continue", err)
			}
			rs, derr := repostate.Detect(context.Background(), repostate.Opts{Workdir: wd, SkipServer: true})
			if derr != nil {
				t.Fatal(derr)
			}
			if rerr := rs.MustBeClean(); rerr == nil || !strings.Contains(rerr.Error(), "pick in progress") || !strings.Contains(rerr.Error(), "gs pick --continue") {
				t.Fatalf("banner = %v; want pick in progress", rerr)
			}
			if _, err := os.Stat(filepath.Join(wd, ".git", "CHERRY_PICK_HEAD")); err == nil {
				t.Fatal("git's own cherry-pick state left behind")
			}

			if mode == "abort" {
				if err := Abort(context.Background(), wd, io.Discard); err != nil {
					t.Fatalf("Abort: %v", err)
				}
				if gittest.Git(t, wd, "rev-parse", "HEAD") != top || gittest.Git(t, wd, "symbolic-ref", "--short", "HEAD") != "feature" {
					t.Fatal("abort did not return to feature's old tip")
				}
				if gittest.Git(t, wd, "status", "--porcelain", "--untracked-files=no") != "" {
					t.Fatal("abort left changes")
				}
				if got := loadTips(t, wd); got.BranchTip != top {
					t.Fatalf("manifest after abort = %+v", got)
				}
				return
			}

			if _, err := Continue(context.Background(), wd, io.Discard); err == nil || !strings.Contains(err.Error(), "not staged") {
				t.Fatalf("Continue before resolving: %v; want a not-staged refusal", err)
			}
			write(t, wd, "shared.txt", "merged\n")
			gittest.Git(t, wd, "add", "shared.txt")
			res, err := Continue(context.Background(), wd, io.Discard)
			if err != nil {
				t.Fatalf("Continue: %v", err)
			}
			if len(res.Picked) != 2 || res.Last == nil || res.Last.ReviewID != "R2" {
				t.Fatalf("result = %+v; want both picks extending R2", res)
			}
			if got := gittest.Git(t, wd, "log", "-1", "--format=%an %s", res.Picked[0].SHA); got != "Other Author other: shared" {
				t.Fatalf("resolved pick = %q", got)
			}
			if got := loadTips(t, wd); got.BranchTip != gittest.Git(t, wd, "rev-parse", "HEAD") {
				t.Fatalf("manifest after continue = %+v", got)
			}
		})
	}
}

// Mid-stack, a pick can apply cleanly at R1 and then conflict in the
// restack of R2 above it. The pause is the pick's: gs pick --continue
// finishes the restack and then the remaining picks, still mid-stack.
func TestPickMidStackRestackConflictContinues(t *testing.T) {
	wd, r1, _, _, o2 := stack(t)
	ctx := context.Background()
	gittest.Git(t, wd, "checkout", "-q", "other")
	c1 := commit(t, wd, "shared.txt", "theirs\n", "other: shared")
	gittest.Git(t, wd, "checkout", "-q", "feature")
	top := commit(t, wd, "shared.txt", "ours\n", "r2 edits shared")
	m := loadTips(t, wd)
	m.Reviews[1].TipSHA, m.BranchTip = top, top
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "checkout", "-q", "--detach", r1)
	if err := manifest.SaveLastBranch(wd, "feature"); err != nil {
		t.Fatal(err)
	}

	_, err := Start(ctx, Opts{Workdir: wd, Revs: []string{c1, o2}, Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "gs pick --continue") {
		t.Fatalf("Start: %v; want the restack conflict pointing at gs pick --continue", err)
	}
	st, err := gsstate.Read(wd)
	if err != nil || st.Pick == nil || st.Operation != gsstate.OpCommitInsert {
		t.Fatalf("state = %+v, %v; want commitop's restack carrying the pick", st, err)
	}
	if _, err := Continue(ctx, wd, io.Discard); err == nil || !strings.Contains(err.Error(), "gs pick --continue") {
		t.Fatalf("Continue before resolving: %v; want the pick's own hint", err)
	}
	write(t, wd, "shared.txt", "merged\n")
	gittest.Git(t, wd, "add", "shared.txt")
	res, err := Continue(ctx, wd, io.Discard)
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if len(res.Picked) != 2 {
		t.Fatalf("picked = %+v; want both", res.Picked)
	}
	second := res.Picked[1].SHA
	if gittest.Git(t, wd, "rev-parse", "HEAD") != second || gittest.Git(t, wd, "rev-parse", second+"^") != res.Picked[0].SHA || gittest.Git(t, wd, "rev-parse", res.Picked[0].SHA+"^") != r1 {
		t.Fatal("want R1 + pick 1 + pick 2 with HEAD detached at pick 2")
	}
	m = loadTips(t, wd)
	branchTip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if m.Reviews[0].TipSHA != second || m.Reviews[1].TipSHA != branchTip || gittest.Git(t, wd, "rev-parse", branchTip+"~2") != second {
		t.Fatalf("manifest = %+v; want R1 at pick 2 and R2's two commits restacked above it", m)
	}
	if _, err := gsstate.Read(wd); !os.IsNotExist(err) {
		t.Fatalf("gs-state left behind: %v", err)
	}
}
