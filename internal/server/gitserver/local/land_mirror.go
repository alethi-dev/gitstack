package local

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// landFetchTimeout bounds a land's fetch from GitHub. The repo lock is held
// throughout, so a hung transport must give up and let the land go on
// without GitHub rather than stall every write to the repo.
const landFetchTimeout = 30 * time.Second

// landMirror is the GitHub mirror of the branch a land moves, as the land
// found it under the repo lock.
type landMirror struct {
	remote string
	branch string
	// github is GitHub's tip of the branch when the land fetched it: the
	// tip the land's base sits on or descends from, and the lease for
	// pushing the land there.
	github string
	// assumed is set when github was not fetched: it is the tip GitStack
	// last confirmed there, and only the push's lease checks it.
	assumed bool
}

// checkMirror brings a land's base branch level with GitHub before the land
// plans, so a commit made on GitHub directly (a CMS, a web edit) is landed
// on top of rather than beside. The repo's mirror is fetched without taking
// the repo lock again, since the land holds it, and then:
//
//   - GitHub at GitStack's tip: nothing to do.
//   - GitHub strictly ahead: the base fast-forwards to GitHub's tip, as a
//     pull would, and caughtUp is that move for the app (its lease base
//     becomes GitHub's tip). The land then replays the stack on top, and a
//     real conflict is the usual behind_base. On the default branch, GitHub
//     commits that change an owner-controlled .gitstack file are refused
//     instead (mirror_owner_files), as the pull holds them.
//   - GitHub strictly behind: GitStack's own push still pending, or one
//     that failed, when GitHub has the tip GitStack last confirmed there or
//     a later one of GitStack's own; the land goes on and its push carries
//     the pending commits too. Anything older was moved back on GitHub (a
//     rollback looks exactly like a lagging mirror otherwise), and with no
//     tip confirmed the two cannot be told apart: mirror_diverged.
//   - Neither an ancestor of the other: mirror_diverged.
//
// With assume set, a base still at the tip GitStack last confirmed on GitHub
// skips the fetch: GitHub is taken to be there too, and the land's push,
// leased on that tip, is refused if it is not. The caller then asks again
// without assume.
//
// A refusal moves nothing. When GitHub cannot be consulted (no mirror, no
// credentials, the app's fetch gate refuses, GitHub unreachable) mirror is
// nil and the land goes on as it always did, leaving the push to the app's
// queue. A caller that went away aborts the land instead: its failed fetch
// says nothing about GitHub.
func (st *Stacks) checkMirror(ctx context.Context, req gitserver.LandRequest, bare, branch string, assume bool) (mirror *landMirror, caughtUp *gitserver.BranchMove, serr *gitserver.StackError) {
	if st.cb == nil {
		return nil, nil, nil
	}
	repoQual := req.Repo.String()
	lm, err := st.cb.LandMirror(ctx, req.Repo, branch)
	switch {
	case ctx.Err() != nil:
		return nil, nil, canceledErr(ctx)
	case err != nil:
		log.WarnContext(ctx, "land: GitHub mirror unavailable; landing without it", "repo", repoQual, "branch", branch, "err", err)
		return nil, nil, nil
	case lm.FetchRefused != "":
		log.WarnContext(ctx, "land: fetch from GitHub refused; landing without it", "repo", repoQual, "branch", branch, "reason", lm.FetchRefused)
		return nil, nil, nil
	case lm.Remote == "":
		return nil, nil, nil
	}
	if assume && lm.Known != "" {
		local, err := refs.ReadTip(ctx, bare, "refs/heads/"+branch)
		if err != nil {
			return nil, nil, internalErr("mirror_check", err)
		}
		if local == lm.Known {
			return &landMirror{remote: lm.Remote, branch: branch, github: local, assumed: true}, nil, nil
		}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, landFetchTimeout)
	github, err := mirrorgit.FetchBranch(fetchCtx, bare, lm.Remote, branch)
	cancel()
	if err != nil && ctx.Err() != nil {
		return nil, nil, canceledErr(ctx)
	}
	if err != nil {
		log.WarnContext(ctx, "land: fetch from GitHub failed; landing without it", "repo", repoQual, "branch", branch, "err", err)
		return nil, nil, nil
	}
	local, err := refs.ReadTip(ctx, bare, "refs/heads/"+branch)
	if err != nil {
		return nil, nil, internalErr("mirror_check", err)
	}
	mirror = &landMirror{remote: lm.Remote, branch: branch, github: github}
	if github == local {
		return mirror, nil, nil
	}
	ahead, err := isAncestor(ctx, bare, local, github)
	if err != nil {
		return nil, nil, internalErr("mirror_check", err)
	}
	behind, err := isAncestor(ctx, bare, github, local)
	if err != nil {
		return nil, nil, internalErr("mirror_check", err)
	}
	switch {
	case ahead:
		if branch == req.DefaultBranch {
			held, err := mirrorgit.PathsDiffer(ctx, bare, local, github, reviewpolicy.OwnerControlledPaths)
			if err != nil {
				return nil, nil, internalErr("mirror_check", err)
			}
			if held {
				return nil, nil, mirrorOwnerFilesErr(branch, github, local)
			}
		}
		if err := landing.UpdateRefCAS(ctx, bare, "refs/heads/"+branch, github, local); err != nil {
			return nil, nil, internalErr("mirror_catch_up", err)
		}
		log.InfoContext(ctx, "land: caught up with GitHub first", "repo", repoQual, "branch", branch, "from", local, "to", github)
		return mirror, &gitserver.BranchMove{Branch: branch, Old: local, New: github, Lease: github}, nil
	case behind:
		if lm.Known != "" {
			if lm.Known == github {
				return mirror, nil, nil
			}
			// An error (a confirmed tip the repo no longer has) is not a
			// confirmation either.
			if ok, _ := isAncestor(ctx, bare, lm.Known, github); ok {
				return mirror, nil, nil
			}
		}
		return nil, nil, mirrorMovedBackErr(branch, github, local, lm.Known)
	}
	return nil, nil, mirrorDivergedErr(branch, github, local)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// canceledErr aborts a land whose caller went away.
func canceledErr(ctx context.Context) *gitserver.StackError {
	return internalErr("canceled", ctx.Err())
}

func mirrorDivergedErr(branch, github, local string) *gitserver.StackError {
	return stackErr(409, "mirror_diverged", fmt.Sprintf(
		"GitHub's %[1]s (%[2]s) and GitStack's %[1]s (%[3]s) have diverged: each has commits the other lacks, so GitHub would refuse this land. Nothing was landed. "+
			"To keep GitStack's %[1]s, run gs repo resync-github --force %[1]s; it drops the commits only GitHub has, so bring those over as a review first. "+
			"gs repo mirror-status shows both sides.",
		branch, short(github), short(local)),
		map[string]any{"base_branch": branch, "github_sha": github, "gitstack_sha": local})
}

func mirrorMovedBackErr(branch, github, local, known string) *gitserver.StackError {
	why := "GitStack last pushed " + short(known) + " there, so it was moved back on GitHub"
	if known == "" {
		why = "GitStack has no record of what GitHub last had, so it cannot tell a GitHub that is lagging from one moved back"
	}
	return stackErr(409, "mirror_diverged", fmt.Sprintf(
		"GitHub's %[1]s (%[2]s) is behind GitStack's %[1]s (%[3]s), and %[4]s. Nothing was landed. "+
			"To put GitStack's %[1]s back on GitHub, run gs repo resync-github --force %[1]s, then gs revert anything that should not be there. "+
			"gs repo mirror-status shows both sides.",
		branch, short(github), short(local), why),
		map[string]any{"base_branch": branch, "github_sha": github, "gitstack_sha": local, "known_sha": known})
}

func mirrorOwnerFilesErr(branch, github, local string) *gitserver.StackError {
	return stackErr(409, "mirror_owner_files", fmt.Sprintf(
		"GitHub's %[1]s (%[2]s) has commits that change owner-controlled .gitstack files, which GitStack takes only from a repo owner. Nothing was landed. "+
			"A repo owner runs gs repo pull-github --accept-owner-files, then land again.",
		branch, short(github)),
		map[string]any{"base_branch": branch, "github_sha": github, "gitstack_sha": local})
}

// landMirrorAttempts bounds how many times a land starts over because
// GitHub moved between its fetch and its push. Each start over is a fetch
// and a rebuild under the repo lock, and GitHub moving twice in that window
// is already unusual; a third miss is better answered by the user retrying.
// A miss on a tip the land assumed rather than fetched is not counted.
const landMirrorAttempts = 3

// landPushTimeout bounds a land's push to GitHub, under the repo lock like
// the fetch. A push that times out falls back to the app's queue, whose
// lease converges if the push did reach GitHub.
const landPushTimeout = 30 * time.Second

// errMirrorMoved is a land's push refused because GitHub is no longer at the
// tip the land fetched.
var errMirrorMoved = errors.New("GitHub moved since the land fetched it")

// Test hooks around a land's push to GitHub.
var testHookBeforeMirrorPush, testHookAfterMirrorPush func()

// push returns the push CommitLandPushing runs before moving the base:
// newMain to GitHub, leased on the tip the land fetched. On success the
// base's move carries newMain as its lease, so the app's own push of it is a
// no-op that records it. A refused lease abandons the attempt
// (errMirrorMoved). Any other failure (GitHub unreachable, a protection
// rule, a token that cannot write) lands as before: committed here, with the
// push left to the app's queue leased on GitHub's fetched tip, and the
// failure kept in pushErr for the land's caller.
func (m *landMirror) push(bare, newMain string, baseMove *gitserver.BranchMove, pushErr *string) func(context.Context) error {
	return func(ctx context.Context) error {
		if testHookBeforeMirrorPush != nil {
			testHookBeforeMirrorPush()
		}
		pushCtx, cancel := context.WithTimeout(ctx, landPushTimeout)
		err := mirrorgit.PushMirrorMove(pushCtx, bare, m.remote, gitserver.MirrorMove{Branch: m.branch, New: newMain, Lease: m.github})
		cancel()
		switch {
		case err == nil:
			baseMove.Lease = newMain
			if testHookAfterMirrorPush != nil {
				testHookAfterMirrorPush()
			}
		case mirrorgit.IsStaleInfo(err):
			return errMirrorMoved
		default:
			log.WarnContext(ctx, "land: push to GitHub failed; landing on GitStack and leaving the push queued", "branch", m.branch, "err", err)
			baseMove.Lease = m.github
			*pushErr = err.Error()
		}
		return nil
	}
}

func mirrorMovedErr(branch string, attempts int) *gitserver.StackError {
	return stackErr(409, "mirror_moved", fmt.Sprintf(
		"GitHub's %s kept moving while this land pushed to it (%d attempts). Nothing was landed. Run gs submit again.",
		branch, attempts),
		map[string]any{"base_branch": branch})
}
