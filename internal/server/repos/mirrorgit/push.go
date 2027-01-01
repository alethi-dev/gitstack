package mirrorgit

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// zeroSHA is the all-zeros object id: a ref update's pre-image for a
// creation, its target for a deletion, and a lease that expects absence.
const zeroSHA = "0000000000000000000000000000000000000000"

// refUpdate is one ref update pushed to the mirror.
type refUpdate struct {
	New string
	Ref string
}

// isCIBranch reports whether a short branch name is in (or is the root of)
// the CI request namespace (gitserver.CIBranchPrefix).
func isCIBranch(branch string) bool {
	return branch == strings.TrimSuffix(gitserver.CIBranchPrefix, "/") || strings.HasPrefix(branch, gitserver.CIBranchPrefix)
}

// IsStaleInfo reports whether a push error is git's --force-with-lease
// rejection ("[rejected] ... (stale info)").
func IsStaleInfo(err error) bool {
	return err != nil && strings.Contains(err.Error(), "stale info")
}

// PushMirrorMove makes one push attempt of mv from the bare repo to remote:
// the git half of a queued mirror push, run by the git side
// (gitserver.GitHub.MirrorPush). remote is a push URL (credentials
// embedded) or a local path.
//
// A tag move (mv.Tag) is never forced: a tag differing on GitHub is left
// for a person to resolve, never overwritten.
func PushMirrorMove(ctx context.Context, bare, remote string, mv gitserver.MirrorMove) error {
	ref := "refs/heads/" + mv.Branch
	switch {
	case mv.Tag != "":
		if mv.Force {
			return fmt.Errorf("refusing to force tag %s on the mirror", mv.Tag)
		}
		ref = "refs/tags/" + mv.Tag
	case refs.IsLaneKey(mv.Branch):
		// A lane never reaches GitHub (its workflows would run with the
		// repo's secrets); only a land carries lane code there.
		return fmt.Errorf("refusing to mirror lane %s", mv.Branch)
	case gitserver.IsPRBranch(mv.Branch):
		// A pull request's branch is its author's code, often a fork's,
		// fetched here for review. As a branch of the GitHub repo its
		// workflows would run with the repo's secrets. Its deletion is
		// refused too: one GitHub already has is left for a person.
		return fmt.Errorf("refusing to mirror pull request branch %s", mv.Branch)
	}
	update := refUpdate{New: mv.New, Ref: ref}
	lease := mv.Lease
	switch {
	case mv.New == "":
		// A deletion leases on the tip gs last knew GitHub had. With none
		// known, a strict deletion expects the branch to be absent already
		// (a no-op that converges below); any other runs unleased.
		update.New = zeroSHA
		if lease == "" && mv.Strict {
			lease = zeroSHA
		}
	case mv.Force:
		lease = ""
	case lease == "":
		lease = zeroSHA
	}
	err := pushRef(ctx, bare, remote, update, lease)
	switch {
	case err == nil:
	case update.New == zeroSHA && isRemoteRefMissing(err):
		// Deleting a branch the mirror already lacks: converged. Without
		// this, a failed deletion's per-ref row could never clear once the
		// mirror side was gone (git errors on deleting a missing remote
		// ref), leaving a phantom failing branch in every health surface.
		err = nil
	case IsStaleInfo(err):
		// The lease was refused: GitHub is not where gs last knew it was.
		// The only safe recovery is noticing it already has what we were
		// pushing (an earlier push that landed but whose reply was lost, or
		// a deletion that found the branch already gone). Anything else,
		// including GitHub sitting at an ancestor of the new commit, is a
		// change made on GitHub (a rollback looks exactly like that) and is
		// left for a person to resolve with a pull or a forced resync.
		if sha, rerr := remoteRefSHA(ctx, bare, remote, update.Ref); rerr == nil && sha == pushedSHA(update) {
			err = nil
		}
	}
	return err
}

// pushedSHA is what the remote ref reads as once update has landed: its
// target, or "" for a deletion.
func pushedSHA(update refUpdate) string {
	if update.New == zeroSHA {
		return ""
	}
	return update.New
}

// isRemoteRefMissing reports whether a push error is git's refusal to delete
// a ref the remote does not have ("unable to delete '<ref>': remote ref does
// not exist").
func isRemoteRefMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), "remote ref does not exist")
}

// RemoteHeads lists remote's branches as short name to tip SHA, with one
// ls-remote and no object fetch.
func RemoteHeads(ctx context.Context, bare, remote string) (map[string]string, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return nil, err
	}
	out, err := gitNetOut(ctx, bare, "ls-remote", "--heads", remote)
	if err != nil {
		return nil, err
	}
	heads := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if branch, ok := strings.CutPrefix(fields[1], "refs/heads/"); ok && branch != "" {
			heads[branch] = fields[0]
		}
	}
	return heads, nil
}

// RemoteTags lists remote's tags as name to object (the tag object of an
// annotated tag, never its peeled commit), with one ls-remote and no
// object fetch.
func RemoteTags(ctx context.Context, bare, remote string) (map[string]string, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return nil, err
	}
	out, err := gitNetOut(ctx, bare, "ls-remote", "--tags", remote)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasSuffix(fields[1], "^{}") {
			continue
		}
		if name, ok := strings.CutPrefix(fields[1], "refs/tags/"); ok && name != "" {
			tags[name] = fields[0]
		}
	}
	return tags, nil
}

// RemotePulls lists the head commit of every pull request remote has had, by
// number, with one ls-remote and no object fetch.
func RemotePulls(ctx context.Context, bare, remote string) (map[int]string, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return nil, err
	}
	out, err := gitNetOut(ctx, bare, "ls-remote", remote, "refs/pull/*/head")
	if err != nil {
		return nil, err
	}
	pulls := map[int]string{}
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name, isPull := strings.CutPrefix(fields[1], "refs/pull/")
		name, isHead := strings.CutSuffix(name, "/head")
		if n, err := strconv.Atoi(name); err == nil && isPull && isHead {
			pulls[n] = fields[0]
		}
	}
	return pulls, nil
}

// remoteRefSHA resolves what the mirror currently has for ref ("" when the
// ref does not exist there). Only the exact ref counts: a pattern also
// matches longer refs ending in it, and a tag's peeled line (<ref>^{}).
func remoteRefSHA(ctx context.Context, bare, remote, ref string) (string, error) {
	out, err := gitNetOut(ctx, bare, "ls-remote", remote, ref)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == ref {
			return fields[0], nil
		}
	}
	return "", nil
}

// pushRef pushes one ref update to the mirror. The refspec source is the
// exact target SHA — not the ref's current value — so a queued update pushes
// what it recorded and the queue's per-ref lease bookkeeping stays truthful.
// A non-empty lease turns the update into --force-with-lease=<ref>:<lease>:
// refuse — rather than clobber — if the remote ref has moved off lease (e.g.
// commits merged on GitHub out-of-band). A zeroSHA lease expects the ref to
// be absent (`--force-with-lease=<ref>:` — git treats an empty expect as
// "must not exist"), so a branch creation refuses an occupied ref the same
// way. An empty lease with a live target falls back to an unconditional
// force (a CI request branch). A deletion with a lease is refused if the
// remote ref moved off it.
func pushRef(ctx context.Context, bare, remote string, update refUpdate, lease string) error {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return err
	}
	args := []string{"push"}
	switch {
	case update.New == zeroSHA && lease == zeroSHA:
		args = append(args, "--force-with-lease="+update.Ref+":", remote, ":"+update.Ref)
	case update.New == zeroSHA && lease != "":
		args = append(args, "--force-with-lease="+update.Ref+":"+lease, remote, ":"+update.Ref)
	case update.New == zeroSHA:
		// Branch deletion.
		args = append(args, remote, ":"+update.Ref)
	case lease == zeroSHA:
		args = append(args, "--force-with-lease="+update.Ref+":",
			remote, update.New+":"+update.Ref)
	case lease != "":
		// No leading "+" on the refspec: the lease, not an unconditional
		// force, provides the override.
		args = append(args, "--force-with-lease="+update.Ref+":"+lease,
			remote, update.New+":"+update.Ref)
	default:
		args = append(args, remote, "+"+update.New+":"+update.Ref)
	}
	out, err := netCommand(ctx, bare, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git push mirror: %w: %s", err, redact.URLCreds(strings.TrimSpace(string(out))))
	}
	return nil
}

func gitOut(ctx context.Context, bare string, args ...string) (string, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).CombinedOutput()
	if err != nil {
		// args can carry a tokenized remote URL (x-access-token:<token>@…);
		// redact before it reaches a log.
		return "", fmt.Errorf("git %s: %w: %s", redact.URLCreds(strings.Join(args, " ")), err, redact.URLCreds(strings.TrimSpace(string(out))))
	}
	return strings.TrimSpace(string(out)), nil
}

// gitNetOut runs a network git command (fetch / push / ls-remote) with the
// transport protocol allowlist applied. Callers MUST gitcmd.ValidateRemote the
// remote before invoking; this is the defense-in-depth backstop that stops git
// from ever selecting ext/ssh/http/git transports even if a remote slipped
// through validation.
func gitNetOut(ctx context.Context, bare string, args ...string) (string, error) {
	out, err := netCommand(ctx, bare, args...).CombinedOutput()
	if err != nil {
		return "", netError(args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func netError(args []string, err error, out []byte) error {
	return fmt.Errorf("git %s: %w: %s", redact.URLCreds(strings.Join(args, " ")), err, redact.URLCreds(strings.TrimSpace(string(out))))
}

// netCommand builds a network git command, sending the credentials of the
// remote among args with its first request (gitcmd.RemoteAuth).
func netCommand(ctx context.Context, bare string, args ...string) *exec.Cmd {
	args = slices.Clone(args)
	var env []string
	for i, a := range args {
		if remote, auth := gitcmd.RemoteAuth(a); auth != nil {
			args[i], env = remote, auth
		}
	}
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Network: true, Env: env}, args...)
}
