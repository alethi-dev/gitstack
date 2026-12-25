package pickop

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

// paused reads the paused pick, or refuses with what to run instead.
func paused(wd, verb string) (*gsstate.State, error) {
	st, err := gsstate.Read(wd)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("gsstate: %w", err)
	}
	if st == nil || st.Pick == nil {
		return nil, fmt.Errorf("nothing to %s (no pick in progress)", verb)
	}
	return st, nil
}

// Continue resumes a paused pick: it finishes the step that stopped (the
// restack above a mid-stack insert, or the recording of a resolved pick),
// then picks the rest.
func Continue(ctx context.Context, wd string, w io.Writer) (*Result, error) {
	st, err := paused(wd, "continue")
	if err != nil {
		return nil, err
	}
	snap := st.Pick
	res := &Result{Picked: snap.Picked, Skipped: snap.Skipped}
	if st.Operation != gsstate.OpPick {
		// The restack of the reviews above a recorded pick stopped.
		// commitop finishes it (and drops the state on success).
		cres, err := commitop.Continue(ctx, wd)
		if err != nil {
			return res, err
		}
		res.Last, res.Emptied = cres, appendNew(res.Emptied, cres.Emptied)
		// The finished rebase leaves HEAD on the branch; a mid-stack pick
		// goes on from the commit it inserted, as gs commit leaves it.
		if !st.WasAttached && st.NewSHA != "" {
			if err := gitexec.RunNoHooks(ctx, wd, "checkout", "-q", "--detach", st.NewSHA); err != nil {
				return res, err
			}
		}
		return run(ctx, wd, snap, res, w)
	}
	if snap.Applied {
		paths, err := unmergedPaths(ctx, wd)
		if err != nil {
			return res, err
		}
		if len(paths) > 0 {
			return res, repostate.CodedRecoveryErr("pick_conflict",
				"conflict resolution is not staged: "+strings.Join(paths, ", "),
				"gs add <files> && gs pick --continue   (or 'gs pick --abort' to discard)")
		}
	}
	return run(ctx, wd, snap, res, w)
}

// Abort discards a paused pick: every commit it recorded, whatever it
// applied, and the restack in progress, putting the branch, HEAD and
// manifest back as they were before the first pick.
func Abort(ctx context.Context, wd string, w io.Writer) error {
	st, err := paused(wd, "abort")
	if err != nil {
		return err
	}
	snap := st.Pick
	if err := restore(ctx, wd, snap); err != nil {
		return repostate.RecoveryErr(fmt.Sprintf("aborting the pick failed, so it is still in progress: %v", err),
			"fix what failed, then gs pick --abort again")
	}
	_ = gsstate.Delete(wd)
	where := snap.Branch
	if !snap.OrigAttached {
		where = short(snap.OrigHead) + " on " + snap.Branch
	}
	fmt.Fprintf(w, "aborted the pick; back at %s\n", where)
	return nil
}
