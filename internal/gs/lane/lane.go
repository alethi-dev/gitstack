// Package lane is where a local branch's stack lives on the server: an owner
// branch (refs/heads/<branch>) or a contributor's lane
// (refs/lanes/<ulid>/<branch>, manifest at
// refs/gitstack/lanes/<ulid>/<branch>/manifest), shown as @handle/branch.
//
// The local branch keeps its plain name either way; only the server side
// differs. Two git config settings say which a branch is:
//
//   - gitstack.lane = <my ulid>: a contributor's clone (no write on the
//     repo). Every branch but the repo's default branch is a stack in
//     the contributor's own lane. gs clone sets it, and so does gs
//     submit the first time the server says the caller can only push
//     lanes.
//   - branch.<name>.gitstacklane = <ulid>: this branch is that user's
//     lane, checked out by a maintainer (gs checkout @handle/branch).
//
// Each also adds a fetch refspec, so the lane's tip tracks under
// refs/remotes/<remote>/lanes/<ulid>/<branch> and plain fetches keep it
// current.
package lane

import (
	"context"
	"os/exec"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/stackref"
)

const (
	// RepoKey marks a contributor's clone: the value is their ULID.
	RepoKey = "gitstack.lane"
	// branchKeySuffix is the per-branch setting a maintainer's checkout of
	// a lane writes (branch.<name>.gitstacklane).
	branchKeySuffix = ".gitstacklane"
)

// Target is where one local branch's stack lives on the server: its key,
// tip ref and manifest ref are stackref.Stack's, the same names the
// server reads.
type Target struct {
	stackref.Stack
}

// Tracking is the local remote-tracking ref of the stack's tip.
func (t Target) Tracking(remote string) string {
	if t.IsLane() {
		return "refs/remotes/" + remote + "/lanes/" + t.Lane + "/" + t.Branch
	}
	return "refs/remotes/" + remote + "/" + t.Branch
}

// Upstream is Tracking in the short form git branch --set-upstream-to
// takes.
func (t Target) Upstream(remote string) string {
	return strings.TrimPrefix(t.Tracking(remote), "refs/remotes/")
}

// FetchRefspec is the refspec that keeps Tracking current.
func (t Target) FetchRefspec(remote string) string {
	return "+" + t.TipRef() + ":" + t.Tracking(remote)
}

// LeaseRef is where gs keeps the lane manifest blob it last fetched or
// pushed: the lease of every lane push (Lane pushes always force-with-lease
// on the manifest). It is fetched only when gs adopts the server's
// manifest (sync, checkout, hydrate), never by a plain git fetch, so the
// lease cannot move under a local manifest that has not seen the change.
func (t Target) LeaseRef() string {
	return "refs/gitstack/lease/lanes/" + t.Lane + "/" + t.Branch + "/manifest"
}

// Lease is the lane manifest blob a push must find on the server, "" for
// none (the push then expects the lane to have no manifest yet).
func Lease(ctx context.Context, wd string, t Target) string {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", t.LeaseRef()).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// SetLease records blob as the lane manifest the server holds.
func SetLease(ctx context.Context, wd string, t Target, blob string) error {
	if blob == "" {
		return git(ctx, wd, "update-ref", "-d", t.LeaseRef())
	}
	return git(ctx, wd, "update-ref", t.LeaseRef(), blob)
}

// FetchLease fetches the lane's manifest ref from remote into its lease:
// what gs is adopting is what the next push leases on. A lane with no
// manifest on the server clears the lease. A no-op for owner branches.
func FetchLease(ctx context.Context, wd, remote string, t Target) error {
	if !t.IsLane() {
		return nil
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "ls-remote", remote, t.ManifestRef()).Output()
	if err != nil {
		return err
	}
	sha, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if sha == "" {
		return SetLease(ctx, wd, t, "")
	}
	if err := git(ctx, wd, "fetch", "--no-tags", remote, "+"+t.ManifestRef()+":"+t.LeaseRef()); err != nil {
		return err
	}
	return nil
}

// LaneFetchRefspec is a contributor's fetch refspec for their whole lane.
func LaneFetchRefspec(remote, ulid string) string {
	return "+" + stackref.LaneRefPrefix + ulid + "/*:refs/remotes/" + remote + "/lanes/" + ulid + "/*"
}

// For reads where branch's stack lives in the repo at wd.
func For(ctx context.Context, wd, branch string) Target {
	if branch == "" {
		return Target{}
	}
	if owner := gitConfig(ctx, wd, "branch."+branch+branchKeySuffix); owner != "" {
		return Target{stackref.Lane(owner, branch)}
	}
	// In a contributor's clone every branch is theirs but the repo's own:
	// the default branch, and any branch the remote has.
	if me := gitConfig(ctx, wd, RepoKey); me != "" && branch != DefaultBranch(ctx, wd, "origin") &&
		!refExists(ctx, wd, "refs/remotes/origin/"+branch) {
		return Target{stackref.Lane(me, branch)}
	}
	return Target{stackref.Owner(branch)}
}

// Contributor is the ULID of the clone's contributor (RepoKey), "" for a
// clone that pushes owner branches.
func Contributor(ctx context.Context, wd string) string {
	return gitConfig(ctx, wd, RepoKey)
}

// SetContributor marks the clone at wd as ulid's contributor clone and
// adds the fetch refspec for their lane on remote.
func SetContributor(ctx context.Context, wd, remote, ulid string) error {
	if err := git(ctx, wd, "config", RepoKey, ulid); err != nil {
		return err
	}
	return addFetchRefspec(ctx, wd, remote, LaneFetchRefspec(remote, ulid))
}

// SetBranchLane records that the local branch is ulid's lane (a
// maintainer's checkout) and adds the fetch refspec for it.
func SetBranchLane(ctx context.Context, wd, remote, branch, ulid string) error {
	if err := git(ctx, wd, "config", "branch."+branch+branchKeySuffix, ulid); err != nil {
		return err
	}
	return addFetchRefspec(ctx, wd, remote, Target{stackref.Lane(ulid, branch)}.FetchRefspec(remote))
}

// Pin records branch's lane (branch.<name>.gitstacklane) when nothing has
// yet, after a push into it: from then on the branch is that lane
// whatever the remote grows, such as a same-named owner branch, which
// would otherwise read it as the repo's (For).
func Pin(ctx context.Context, wd string, t Target) error {
	if !t.IsLane() || gitConfig(ctx, wd, "branch."+t.Branch+branchKeySuffix) != "" {
		return nil
	}
	return git(ctx, wd, "config", "branch."+t.Branch+branchKeySuffix, t.Lane)
}

// Leave turns the contributor's clone at wd back into a writer's: every
// local branch whose stack is in the contributor's lane stays there
// (pinned by SetBranchLane), and new branches push as owner branches. It
// returns the branches it pinned.
func Leave(ctx context.Context, wd, remote string) ([]string, error) {
	me := Contributor(ctx, wd)
	if me == "" {
		return nil, nil
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "for-each-ref", "--format=%(refname:short)", "refs/heads/").Output()
	if err != nil {
		return nil, err
	}
	var pinned []string
	for line := range strings.Lines(string(out)) {
		branch := strings.TrimSpace(line)
		t := For(ctx, wd, branch)
		if branch == "" || t.Lane != me {
			continue
		}
		// A branch a push pinned (Pin) still needs its own fetch refspec
		// once the lane-wide one goes.
		if BranchLane(ctx, wd, branch) == "" && !refExists(ctx, wd, t.Tracking(remote)) && Lease(ctx, wd, t) == "" {
			continue // never pushed: it can start over as an owner branch
		}
		if err := SetBranchLane(ctx, wd, remote, branch, me); err != nil {
			return pinned, err
		}
		pinned = append(pinned, branch)
	}
	if err := git(ctx, wd, "config", "--unset", RepoKey); err != nil {
		return pinned, err
	}
	spec := LaneFetchRefspec(remote, me)
	if err := git(ctx, wd, "config", "--fixed-value", "--unset", "remote."+remote+".fetch", spec); err != nil {
		return pinned, err
	}
	return pinned, nil
}

// addFetchRefspec adds spec to remote's fetch refspecs unless it is there.
func addFetchRefspec(ctx context.Context, wd, remote, spec string) error {
	out, _ := exec.CommandContext(ctx, "git", "-C", wd, "config", "--get-all", "remote."+remote+".fetch").Output()
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == spec {
			return nil
		}
	}
	return git(ctx, wd, "config", "--add", "remote."+remote+".fetch", spec)
}

// defaultBranch is the repo's default branch as the clone saw it
// (refs/remotes/origin/HEAD), "main" when unknown.
// DefaultBranch is remote's default branch as the clone at wd knows it:
// what refs/remotes/<remote>/HEAD names, else main or master when either
// exists, else main. trunk.DefaultBranch is this; it lives here so lane
// detection, which trunk depends on, can use it too.
func DefaultBranch(ctx context.Context, wd, remote string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "--short", "refs/remotes/"+remote+"/HEAD").Output()
	if err == nil {
		// The server names origin's HEAD; gs passes the branch to git, so a
		// name that is not a branch name falls through to the defaults.
		if branch, ok := strings.CutPrefix(strings.TrimSpace(string(out)), remote+"/"); ok && stackref.ValidBranchName(branch) == nil {
			return branch
		}
	}
	for _, b := range []string{"main", "master"} {
		if refExists(ctx, wd, "refs/remotes/"+remote+"/"+b) || refExists(ctx, wd, "refs/heads/"+b) {
			return b
		}
	}
	return "main"
}

func refExists(ctx context.Context, wd, ref string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() == nil
}

func gitConfig(ctx context.Context, wd, key string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "config", "--get", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func git(ctx context.Context, wd string, args ...string) error {
	return exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Run()
}

// The workdir gs runs in, for the API calls that name a stack by branch
// (Key): they run deep in the client with no workdir of their own, and a
// gs invocation works on one repo.
var current struct {
	mu sync.Mutex
	wd string
}

// SetWorkdir names the repo the process works in, so Key can read its
// lanes. cmd/gs calls it once at start.
func SetWorkdir(wd string) {
	current.mu.Lock()
	defer current.mu.Unlock()
	current.wd = wd
}

// Key is the server's name for the stack on branch in the process's repo
// (SetWorkdir): the branch itself unless it is a lane. A name that already
// is a lane key passes through.
func Key(ctx context.Context, branch string) string {
	if branch == "" || stackref.IsLaneKey(branch) {
		return branch
	}
	current.mu.Lock()
	wd := current.wd
	current.mu.Unlock()
	if wd == "" {
		return branch
	}
	return For(ctx, wd, branch).Key()
}

// BranchLane is the lane owner recorded for branch by a maintainer's
// checkout (SetBranchLane), "" when none.
func BranchLane(ctx context.Context, wd, branch string) string {
	return gitConfig(ctx, wd, "branch."+branch+branchKeySuffix)
}
