package mirrorgit

import (
	"context"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// pullRepos sets up a GitStack bare ("gs") and a GitHub bare ("gh"), both at a
// shared base commit on main, and returns their paths plus the base SHA.
func pullRepos(t *testing.T) (gs, gh, base string) {
	t.Helper()
	root := t.TempDir()
	gs = filepath.Join(root, "gitstack.git")
	gh = filepath.Join(root, "github.git")
	mustGit(t, "", "init", "--bare", "--initial-branch=main", gs)
	mustGit(t, "", "init", "--bare", "--initial-branch=main", gh)
	base = commitEmpty(t, gs, "base")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", base)
	mustGit(t, "", "--git-dir", gs, "push", gh, "refs/heads/main:refs/heads/main")
	return gs, gh, base
}

// commitOnParent writes a commit with the given parent and message in bare and
// returns its SHA. Distinct messages off the same parent yield divergent SHAs.
func commitOnParent(t *testing.T, bare, parent, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(gitCapture(t, bare, "mktree"))
	return strings.TrimSpace(gitCapture(t, bare, "commit-tree", tree, "-p", parent, "-m", msg))
}

func localTip(t *testing.T, bare, branch string) string {
	t.Helper()
	return strings.TrimSpace(gitCapture(t, bare, "rev-parse", "refs/heads/"+branch))
}

func actionFor(rep PullReport, branch string) BranchAction {
	for _, a := range rep.Actions {
		if a.Branch == branch {
			return a
		}
	}
	return BranchAction{Branch: branch, Action: "<absent>"}
}

func TestPullFastForwardsLocalBranch(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghTip := commitOnParent(t, gh, base, "github advance")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ghTip)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullFastForward {
		t.Fatalf("main action = %q; want %q", a.Action, PullFastForward)
	}
	if got := localTip(t, gs, "main"); got != ghTip {
		t.Fatalf("local main = %s; want advanced to %s", got, ghTip)
	}
}

func TestPullSkipsDivergentBranch(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghTip := commitOnParent(t, gh, base, "github side")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ghTip)
	gsTip := commitOnParent(t, gs, base, "gitstack side")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", gsTip)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullDivergent {
		t.Fatalf("main action = %q; want %q", a.Action, PullDivergent)
	}
	if got := localTip(t, gs, "main"); got != gsTip {
		t.Fatalf("local main = %s; want unchanged %s (divergent must not clobber)", got, gsTip)
	}
}

func TestPullForceOverridesDivergent(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghTip := commitOnParent(t, gh, base, "github side")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ghTip)
	gsTip := commitOnParent(t, gs, base, "gitstack side")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", gsTip)

	rep, err := PullFromGitHub(context.Background(), gs, gh,
		PullOptions{Force: map[string]bool{"main": true}})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullForced {
		t.Fatalf("main action = %q; want %q", a.Action, PullForced)
	}
	if got := localTip(t, gs, "main"); got != ghTip {
		t.Fatalf("local main = %s; want forced to %s", got, ghTip)
	}
}

func TestPullCreatesGitHubOnlyBranch(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghFeat := commitOnParent(t, gh, base, "feature")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/feature", ghFeat)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "feature"); a.Action != PullCreated {
		t.Fatalf("feature action = %q; want %q", a.Action, PullCreated)
	}
	if got := localTip(t, gs, "feature"); got != ghFeat {
		t.Fatalf("local feature = %s; want created at %s", got, ghFeat)
	}
}

func TestPullDryRunMutatesNothing(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghTip := commitOnParent(t, gh, base, "github advance")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ghTip)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullFastForward {
		t.Fatalf("main action = %q; want planned %q", a.Action, PullFastForward)
	}
	if got := localTip(t, gs, "main"); got != base {
		t.Fatalf("local main = %s; dry-run must leave it at %s", got, base)
	}
}

func TestPullUpToDate(t *testing.T) {
	gs, gh, _ := pullRepos(t)
	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullUpToDate {
		t.Fatalf("main action = %q; want %q", a.Action, PullUpToDate)
	}
}

func TestPullLeavesLocalOnlyBranch(t *testing.T) {
	gs, gh, base := pullRepos(t)
	gsFeat := commitOnParent(t, gs, base, "local only")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/onlylocal", gsFeat)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "onlylocal"); a.Action != PullLocalOnly {
		t.Fatalf("onlylocal action = %q; want %q", a.Action, PullLocalOnly)
	}
	if got := localTip(t, gs, "onlylocal"); got != gsFeat {
		t.Fatalf("onlylocal = %s; want untouched %s", got, gsFeat)
	}
}

// TestPullRejectsRemoteHelperForm proves the network path validates its remote:
// an ext:: remote-helper (which would run an arbitrary command) is refused
// before git is ever invoked. This guards the wiring, not just ValidateRemote.
func TestPullRejectsRemoteHelperForm(t *testing.T) {
	gs, _, _ := pullRepos(t)
	_, err := PullFromGitHub(context.Background(), gs, "ext::sh -c 'touch /tmp/gitstack-pwned'", PullOptions{})
	if err == nil {
		t.Fatal("PullFromGitHub accepted an ext:: remote-helper form; want rejection")
	}
	if !strings.Contains(err.Error(), "remote") {
		t.Fatalf("unexpected error %v; want a remote-validation error", err)
	}
}

// TestPullAcceptsLocalPathRemote is the positive counterpart: the configured
// local provider's absolute path remains a valid remote through the network
// path. (The other Pull* tests also rely on this; this states it explicitly.)
func TestPullAcceptsLocalPathRemote(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ghTip := commitOnParent(t, gh, base, "advance")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ghTip)
	if _, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{}); err != nil {
		t.Fatalf("local absolute-path remote rejected: %v", err)
	}
}

// Force also takes GitHub's version when GitHub is behind (a rollback done
// on GitHub), which a plain pull leaves as local-ahead.
func TestPullForceTakesRollback(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ahead := commitOnParent(t, gs, base, "shipped")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", ahead)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullLocalAhead || localTip(t, gs, "main") != ahead {
		t.Fatalf("plain pull = %+v; want local-ahead, untouched", a)
	}
	rep, err = PullFromGitHub(context.Background(), gs, gh, PullOptions{Force: map[string]bool{"main": true}})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "main"); a.Action != PullForced || localTip(t, gs, "main") != base {
		t.Fatalf("forced pull = %+v (main at %s); want forced back to %s", a, localTip(t, gs, "main"), base)
	}
}

// commitWithFile writes a commit on parent in bare whose tree is parent's
// plus path holding body, and returns its SHA.
func commitWithFile(t *testing.T, bare, parent, path, body, msg string) string {
	t.Helper()
	index := filepath.Join(t.TempDir(), "index")
	run := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(), append(testGitIdentity, "GIT_INDEX_FILE="+index)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "read-tree", parent)
	blob := run(body, "hash-object", "-w", "--stdin")
	run("", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	return run("", "commit-tree", run("", "write-tree"), "-p", parent, "-m", msg)
}

// The held branch never moves to a GitHub tip that changes a held path,
// whether it would fast-forward or was named in Force; other paths, other
// branches, and a change that ends where it started still move.
func TestPullHoldsBranchWhenHeldPathsChange(t *testing.T) {
	hold := PullOptions{HoldBranch: "main", HoldPaths: []string{".gitstack/policy.toml", ".gitstack/owners.toml"}}
	cases := []struct {
		name  string
		build func(t *testing.T, gh, base string) (main, other string)
		force bool
		want  string
	}{
		{"policy change held", func(t *testing.T, gh, base string) (string, string) {
			return commitWithFile(t, gh, base, ".gitstack/policy.toml", "[issues]\nrequire_fixes = false\n", "weaken"), ""
		}, false, PullHeld},
		{"forced policy change held", func(t *testing.T, gh, base string) (string, string) {
			return commitWithFile(t, gh, base, ".gitstack/owners.toml", "owners = [\"mallory\"]\n", "grant"), ""
		}, true, PullHeld},
		{"other file moves", func(t *testing.T, gh, base string) (string, string) {
			return commitWithFile(t, gh, base, "README.md", "hi\n", "docs"), ""
		}, false, PullFastForward},
		{"changed then restored moves", func(t *testing.T, gh, base string) (string, string) {
			c1 := commitWithFile(t, gh, base, ".gitstack/policy.toml", "x\n", "change")
			// Restore base's tree on top of c1: base has no policy.toml.
			tree := strings.TrimSpace(gitCapture(t, gh, "rev-parse", base+"^{tree}"))
			return strings.TrimSpace(gitCapture(t, gh, "commit-tree", tree, "-p", c1, "-m", "restore")), ""
		}, false, PullFastForward},
		{"other branch moves", func(t *testing.T, gh, base string) (string, string) {
			return "", commitWithFile(t, gh, base, ".gitstack/policy.toml", "x\n", "feature policy")
		}, false, PullUpToDate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gs, gh, base := pullRepos(t)
			mainTip, other := tc.build(t, gh, base)
			if mainTip != "" {
				mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", mainTip)
			}
			if other != "" {
				mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", base)
				mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/feature", other)
			}
			opts := hold
			if tc.force {
				opts.Force = map[string]bool{"main": true}
			}
			rep, err := PullFromGitHub(context.Background(), gs, gh, opts)
			if err != nil {
				t.Fatal(err)
			}
			if a := actionFor(rep, "main"); a.Action != tc.want {
				t.Fatalf("main action = %q; want %q", a.Action, tc.want)
			}
			wantMain := base
			if tc.want == PullFastForward {
				wantMain = mainTip
			}
			if got := localTip(t, gs, "main"); got != wantMain {
				t.Fatalf("local main = %s; want %s", got, wantMain)
			}
			if other != "" {
				if a := actionFor(rep, "feature"); a.Action != PullFastForward {
					t.Fatalf("feature action = %q; want %q", a.Action, PullFastForward)
				}
			}
		})
	}
}

// PullWouldKeep answers for a pull that moves nothing with the pull's own
// report, and leaves every pull that would move a branch, or needs a commit
// the repo lacks, to the pull.
func TestPullWouldKeep(t *testing.T) {
	ctx := context.Background()
	look := func(t *testing.T, gs, gh string, opts PullOptions) (PullReport, bool) {
		t.Helper()
		heads, err := RemoteHeads(ctx, gs, gh)
		if err != nil {
			t.Fatal(err)
		}
		before := gitCapture(t, gs, "for-each-ref")
		rep, ok, err := PullWouldKeep(ctx, gs, heads, opts)
		if err != nil {
			t.Fatal(err)
		}
		if after := gitCapture(t, gs, "for-each-ref"); after != before {
			t.Fatalf("the look moved refs:\n%s\nwas\n%s", after, before)
		}
		return rep, ok
	}
	// Each case sets up main (level) plus a branch "b", and says whether
	// the look can answer.
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, gs, gh, base string)
		opts  PullOptions
		want  string // b's action; "" when the pull must run
	}{
		{"level", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", base)
			mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/b", base)
		}, PullOptions{}, PullUpToDate},
		{"only here", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", base)
		}, PullOptions{}, PullLocalOnly},
		{"ahead here", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", commitOnParent(t, gs, base, "ours"))
			mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/b", base)
		}, PullOptions{}, PullLocalAhead},
		{"ahead here, forced", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", commitOnParent(t, gs, base, "ours"))
			mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/b", base)
		}, PullOptions{Force: map[string]bool{"b": true}}, ""},
		{"only on GitHub", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/b", base)
		}, PullOptions{}, ""},
		{"ahead on GitHub, commit missing here", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", base)
			mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/b", commitOnParent(t, gh, base, "theirs"))
		}, PullOptions{}, ""},
		{"ahead on GitHub, commit already here", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", base)
			next := commitOnParent(t, gs, base, "ours")
			mustGit(t, "", "--git-dir", gs, "push", gh, next+":refs/heads/b")
		}, PullOptions{}, ""},
		{"diverged, both commits here", func(t *testing.T, gs, gh, base string) {
			mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/b", commitOnParent(t, gs, base, "ours"))
			mustGit(t, "", "--git-dir", gs, "push", gh, commitOnParent(t, gs, base, "theirs")+":refs/heads/b")
		}, PullOptions{}, PullDivergent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gs, gh, base := pullRepos(t)
			tc.setup(t, gs, gh, base)
			rep, ok := look(t, gs, gh, tc.opts)
			if ok != (tc.want != "") {
				t.Fatalf("look answered = %v; want %v (%+v)", ok, tc.want != "", rep)
			}
			if !ok {
				return
			}
			if a := actionFor(rep, "b"); a.Action != tc.want {
				t.Fatalf("b = %+v; want %s", a, tc.want)
			}
			pulled, err := PullFromGitHub(ctx, gs, gh, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rep, pulled) {
				t.Fatalf("the look reports %+v; the pull %+v", rep, pulled)
			}
		})
	}
}
