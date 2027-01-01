package syncop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
)

// An owner can rewrite the repo's landed history to remove something
// (gs repo rewrite-history). A clone from before still has the old commits,
// and the newest one it shares with the new base is the last from before
// the change: everything above would look like the user's own work. The
// server knows which commit became which, so it says where that work starts.

const (
	// replacedAsk is how many commits one request asks about: more would not
	// fit in the length of URL every proxy takes.
	replacedAsk = 50
	// replacedMost bounds the search. The first commit asked about that the
	// rewrite replaced ends it, so only a stack this long goes past it.
	replacedMost = 1000
	// whyMoved opens every message about a rewrite: nobody told the user of
	// an old clone that there was one.
	whyMoved = "an owner removed something from this repo's history, so its commits have new ids"
)

// replacedFunc is, by old id, the commits a history rewrite gave each of
// shas that it replaced.
type replacedFunc func(ctx context.Context, shas []string) (map[string]string, error)

func serverReplaced(client *reviewclient.Client, repo string) replacedFunc {
	return func(ctx context.Context, shas []string) (map[string]string, error) {
		var out struct {
			Commits map[string]string `json:"commits"`
		}
		err := client.Do(ctx, http.MethodGet, "/repos/"+repo+"/rewritten-commits?"+url.Values{"sha": shas}.Encode(), nil, &out)
		return out.Commits, err
	}
}

// newestReplaced finds the newest commit of HEAD that a rewrite replaced,
// and the commit it is now; "" for none. A server that cannot say has none:
// one too old to rewrite history does not know the question.
func newestReplaced(ctx context.Context, workdir, baseRef string, replaced replacedFunc) (old, now string) {
	out, err := gitexec.Output(ctx, workdir, "rev-list", "--topo-order", fmt.Sprintf("--max-count=%d", replacedMost), "HEAD", "^"+baseRef)
	if err != nil {
		return "", ""
	}
	shas := strings.Fields(out)
	// A rewrite from the first commit on leaves none that both have.
	if fork, err := trunk.ForkPoint(ctx, workdir, "HEAD", baseRef); err == nil {
		shas = append(shas, fork)
	}
	for len(shas) > 0 {
		ask := shas[:min(len(shas), replacedAsk)]
		shas = shas[len(ask):]
		commits, err := replaced(ctx, ask)
		if err != nil {
			return "", ""
		}
		for _, sha := range ask {
			if commits[sha] != "" {
				return sha, commits[sha]
			}
		}
	}
	return "", ""
}

// moveOver brings the current branch from replaced commits to the ones they
// are now, with the user's own commits on top, and says so on w. The sync
// that follows then finds an ordinary branch.
func moveOver(ctx context.Context, workdir, branch string, w io.Writer, opts Opts) error {
	if opts.replaced == nil || opts.ManifestOnly {
		return nil
	}
	const remote = "origin"
	base := stackbase.Resolve(ctx, workdir, remote, branch)
	baseRef := "refs/remotes/" + remote + "/" + base
	if !gitexec.RefExists(ctx, workdir, baseRef) {
		return nil
	}
	old, now := newestReplaced(ctx, workdir, baseRef, opts.replaced)
	if old == "" {
		return nil
	}
	if dirty, err := isDirty(ctx, workdir); err != nil || dirty {
		return repostate.RecoveryErr(whyMoved+", and you have uncommitted changes", "commit or stash, then gs sync")
	}
	if err := trunk.Fetch(ctx, workdir, remote, base); err != nil {
		return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	if branch == base {
		if !trunk.StackChangesLanded(ctx, workdir, branch, baseRef, old) {
			// Commits of the user's own: the trunk sync says what to do with them.
			_, err := fmt.Fprintln(w, whyMoved)
			return err
		}
		if err := resetHard(ctx, workdir, baseRef); err != nil {
			return fmt.Errorf("move %s to %s/%s: %w", branch, remote, base, err)
		}
	} else {
		if !objectExists(ctx, workdir, now) {
			if err := gitFetchRef(ctx, workdir, now); err != nil {
				return fmt.Errorf("fetch %s, which %s is after the rewrite: %w", shortSHA(now), shortSHA(old), err)
			}
		}
		if _, err := commitop.MoveOnto(ctx, workdir, old, now); errors.Is(err, commitop.ErrRebaseConflict) {
			return repostate.RecoveryErr(whyMoved+". Your commits change the same lines",
				"resolve without putting back what was removed, gs add <files>, then gs sync --continue   (or 'gs sync --abort' to put the branch back as it was)")
		} else if err != nil {
			return err
		}
		moveBase(ctx, workdir, base, opts.replaced)
	}
	if _, err := fmt.Fprintf(w, "%s\nmoved %s to the new history, with any commits of your own on top\n", whyMoved, branch); err != nil {
		return err
	}
	left, err := stillOld(ctx, workdir, branch, old, opts.replaced)
	if err != nil {
		_, err := fmt.Fprintln(w, "next: gs sync on this clone's other branches too")
		return err
	}
	if len(left) > 0 {
		_, err := fmt.Fprintf(w, "next: gs sync on each branch still on the old history: %s\n", strings.Join(left, ", "))
		return err
	}
	_, err = fmt.Fprintln(w, "every branch here is moved. The old commits, with what was removed, stay on this disk: to be rid of them, push your work, clone again and delete this clone")
	return err
}

// stillOld is the other local branches that sit on commits the rewrite
// replaced. old is a commit from before it: where a branch leaves old's
// history is a replaced commit, unless it left before the change.
func stillOld(ctx context.Context, workdir, branch, old string, replaced replacedFunc) ([]string, error) {
	out, err := gitexec.Output(ctx, workdir, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	forks := map[string]string{} // by branch
	var ask []string
	for _, name := range strings.Fields(out) {
		if name == branch {
			continue
		}
		fork, err := trunk.ForkPoint(ctx, workdir, "refs/heads/"+name, old)
		if err != nil || fork == "" {
			continue
		}
		if forks[name] = fork; !slices.Contains(ask, fork) {
			ask = append(ask, fork)
		}
	}
	gone := map[string]string{}
	for some := range slices.Chunk(ask, replacedAsk) {
		commits, err := replaced(ctx, some)
		if err != nil {
			return nil, err
		}
		maps.Copy(gone, commits)
	}
	var left []string
	for name, fork := range forks {
		if gone[fork] != "" {
			left = append(left, name)
		}
	}
	slices.Sort(left)
	return left, nil
}

// moveBase brings the local base branch along when a stack moves, so that a
// later gs cleanup can return to it. One with commits of the user's own, or
// checked out in another worktree, stays for a gs sync there.
func moveBase(ctx context.Context, workdir, base string, replaced replacedFunc) {
	tip, err := gitexec.Output(ctx, workdir, "rev-parse", "--verify", "--quiet", "refs/heads/"+base)
	if err != nil {
		return
	}
	commits, err := replaced(ctx, []string{tip})
	if err != nil || commits[tip] == "" || !objectExists(ctx, workdir, commits[tip]) {
		return
	}
	_, _ = gitexec.Output(ctx, workdir, "branch", "--force", "--no-track", base, commits[tip]) // git refuses one that is checked out
}
