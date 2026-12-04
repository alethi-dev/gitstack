package socket

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// unrelatedBranches are the branches req moves to a commit that shares no
// history with base's tip, or, for base itself, with its old tip: what a
// push from a clone of a renamed repo looks like to the repo that took
// its name (gitserver.RepoPolicy.UnrelatedHistoryCheck). One merge-base a
// branch, run where the pushed objects are (req.GitEnv). A branch whose
// history cannot be judged (no base yet, a failed read) is not named.
func unrelatedBranches(ctx context.Context, req Request, base string) []string {
	baseTip, _ := readRefTip(ctx, req.RepoPath, "refs/heads/"+base)
	var out []string
	for _, u := range req.Updates {
		branch, ok := strings.CutPrefix(u.Ref, "refs/heads/")
		if !ok || u.New == zeroSHA {
			continue
		}
		against := baseTip
		if branch == base {
			against = u.Old
		}
		if against == "" || against == zeroSHA {
			continue
		}
		cmd := gitCmd(ctx, req.RepoPath, req.GitEnv, "merge-base", u.New, against)
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			out = append(out, branch)
		}
	}
	return out
}
