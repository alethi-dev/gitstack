//go:build integration

package integration_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// arCheckID numbers the check runs these tests report: a re-run is a new
// run with a new id, which is how the watcher tells it from the original.
var arCheckID atomic.Int64

func init() { arCheckID.Store(770000) }

func arCheckRun(name, sha, conclusion string, repoID int64) []byte {
	return mustJSON(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": arCheckID.Add(1), "name": name, "head_sha": sha,
			"status": "completed", "conclusion": conclusion,
			"html_url":     "https://ci.example/run/" + sha[:8],
			"completed_at": time.Now().UTC().Format(time.RFC3339),
			// The land's CI runs on the base branch after it lands.
			"check_suite": map[string]any{"id": arCheckID.Load(), "head_branch": "main", "pull_requests": []any{}},
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	})
}

// arRepo is one mirrored repo on the shared auto-revert server, with a
// local stand-in for its GitHub side.
type arRepo struct {
	t      *testing.T
	srv    *prSyncServer
	secret string
	name   string
	clone  string
	ghBare string
	repoID int64
	n      int
}

func newARRepo(t *testing.T, srv *prSyncServer, secret, name, policy string) *arRepo {
	t.Helper()
	const ns, ghOwner = "prsync", "octo"
	r := &arRepo{t: t, srv: srv, secret: secret, name: name, repoID: localRepoIDLike(ghOwner, name)}
	apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": ns, "name": name}, nil)
	r.clone = t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+ns+"/"+name+".git", r.clone)
	mustRun(t, r.clone, "git", "config", "user.email", "prsync@gitstack.test")
	mustRun(t, r.clone, "git", "config", "user.name", "prsync")
	writeFile(t, r.clone, "README.md", "# "+name+"\n")
	// policy is policy.toml's body, then from "def review(" on policy.star's.
	toml, script := policy, ""
	if i := strings.Index(policy, "def review("); i >= 0 {
		toml, script = policy[:i], policy[i:]
	}
	writeFile(t, r.clone, ".gitstack/policy.toml", toml)
	if script != "" {
		writeFile(t, r.clone, ".gitstack/policy.star", script)
	}
	mustRun(t, r.clone, "git", "add", "README.md", ".gitstack")
	mustRun(t, r.clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, r.clone)
	base := strings.TrimSpace(mustRun(t, r.clone, "git", "rev-parse", "HEAD"))
	r.ghBare = filepath.Join(srv.ghRoot, ghOwner, name+".git")
	if err := os.MkdirAll(filepath.Dir(r.ghBare), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "", "git", "init", "-q", "--bare", r.ghBare)
	mustRun(t, "", "git", "--git-dir", r.ghBare, "fetch", "-q", r.clone, base)
	mustRun(t, "", "git", "--git-dir", r.ghBare, "update-ref", "refs/heads/main", base)
	setGitHubLink(t, srv, ns, name, registry.GitHubLink{
		Owner: ghOwner, Repo: name, RepoID: r.repoID, InstallationID: 1, MirrorEnabled: true,
	})
	return r
}

func (r *arRepo) gs(args ...string) string {
	r.t.Helper()
	out, err := runGSHome(r.srv.home, r.clone, args...)
	if err != nil {
		r.t.Fatalf("gs %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (r *arRepo) ghRef(ref string) string {
	out, err := exec.Command("git", "--git-dir", r.ghBare, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// mainTip is GitStack's main.
func (r *arRepo) mainTip() string {
	out := mustRunHome(r.t, r.srv.home, r.clone, "git", "ls-remote", "origin", "refs/heads/main")
	if f := strings.Fields(out); len(f) > 0 {
		return f[0]
	}
	return ""
}

func (r *arRepo) report(sha, conclusion string) {
	r.t.Helper()
	postWebhook(r.t, r.srv, r.secret, "check_run", arCheckRun("build", sha, conclusion, r.repoID), http.StatusOK)
}

var arCreated = regexp.MustCompile(`created (R\d+)`)

// land lands one single-review stack that adds file and returns the review
// and the commit the land made on main. The review's tip passes CI first,
// as the land gate requires.
func (r *arRepo) land(file, title string) (reviewID, landed string) {
	r.t.Helper()
	r.n++
	branch := "feat-" + strings.ReplaceAll(file, ".", "-")
	mustRunHome(r.t, r.srv.home, r.clone, "git", "fetch", "-q", "origin")
	mustRunHome(r.t, r.srv.home, r.clone, "git", "checkout", "-q", "-b", branch, "origin/main")
	writeFile(r.t, r.clone, file, title+"\n")
	r.gs("add", file)
	m := arCreated.FindStringSubmatch(r.gs("commit", "-m", title, "--review", "-t", title))
	if m == nil {
		r.t.Fatalf("gs commit --review printed no review id")
	}
	reviewID = m[1]
	r.report(reviewTip(r.t, r.clone, reviewID), "success")
	if out := r.gs("submit", reviewID); !strings.Contains(out, "submitted "+reviewID) {
		r.t.Fatalf("gs submit %s:\n%s", reviewID, out)
	}
	landed = r.mainTip()
	waitForCondition(r.t, 20*time.Second, "land mirrored", func() bool { return r.ghRef("refs/heads/main") == landed })
	return reviewID, landed
}

// landRebase lands one review of one commit per file by rebase and
// returns the review and main's new tip.
func (r *arRepo) landRebase(title string, files ...string) (reviewID, landed string) {
	r.t.Helper()
	r.n++
	branch := "feat-rebase-" + strconv.Itoa(r.n)
	mustRunHome(r.t, r.srv.home, r.clone, "git", "fetch", "-q", "origin")
	mustRunHome(r.t, r.srv.home, r.clone, "git", "checkout", "-q", "-b", branch, "origin/main")
	for _, f := range files {
		writeFile(r.t, r.clone, f, title+"\n")
		r.gs("add", f)
		r.gs("commit", "-m", title+": "+f)
	}
	m := arCreated.FindStringSubmatch(r.gs("review", "create", "-t", title))
	if m == nil {
		r.t.Fatalf("gs review create printed no review id")
	}
	reviewID = m[1]
	r.report(reviewTip(r.t, r.clone, reviewID), "success")
	if out := r.gs("submit", reviewID, "--rebase"); !strings.Contains(out, "submitted "+reviewID) {
		r.t.Fatalf("gs submit %s --rebase:\n%s", reviewID, out)
	}
	landed = r.mainTip()
	waitForCondition(r.t, 20*time.Second, "land mirrored", func() bool { return r.ghRef("refs/heads/main") == landed })
	return reviewID, landed
}

func (r *arRepo) comments(reviewID string) string {
	out, _ := runGSHome(r.srv.home, r.clone, "review", "comments", reviewID)
	return out
}

// reportStatus records a commit status (the older statuses API another CI
// uses) for sha: no GitHub Actions job, so nothing can re-run it.
func (r *arRepo) reportStatus(sha, state string) {
	r.t.Helper()
	body := mustJSON(map[string]any{
		"id": arCheckID.Add(1), "sha": sha, "context": "build", "state": state,
		"target_url": "https://ci.example/status/" + sha[:8], "updated_at": time.Now().UTC().Format(time.RFC3339),
		"repository":   map[string]any{"id": r.repoID},
		"installation": map[string]any{"id": 1},
	})
	postWebhook(r.t, r.srv, r.secret, "status", body, http.StatusOK)
}

// actionsDir is the local GitHub provider's stand-in for the repo's
// Actions: its re-run log, and the files that make a check third-party or
// the installation lack the permission.
func (r *arRepo) actionsDir() string { return filepath.Join(r.srv.ghRoot, "octo", r.name+".actions") }

// reruns are the workflow runs the server asked Actions to re-run.
func (r *arRepo) reruns() []string {
	b, _ := os.ReadFile(filepath.Join(r.actionsDir(), "reruns"))
	return strings.Fields(strings.ReplaceAll(string(b), " ", ":"))
}

func (r *arRepo) waitReruns(n int) {
	r.t.Helper()
	waitForCondition(r.t, 20*time.Second, "Actions re-run asked", func() bool { return len(r.reruns()) >= n })
}

// stays checks for a few seconds that main does not move from tip.
func (r *arRepo) stays(tip string) {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.mainTip(); got != tip {
			r.t.Fatalf("main moved to %s; want it to stay at %s", got, tip)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestAutorevert drives the post-land watcher end to end on mirrored repos
// whose CI is a fake checks source and whose GitHub Actions is the local
// provider's stand-in: a green land stays; a land that turns main red,
// with a green commit before it, has its failed jobs re-run once and is
// then reverted by the server, which lands the revert itself; a red that
// passes on the re-run stays; a failing push(p) check without on_fail =
// "revert" only reports; a revert that goes red is never reverted; a red
// that can't be re-run (no Actions permission, or a check from another
// CI) only comments; and a base branch whose push(p) is broken never
// reverts.
func TestAutorevert(t *testing.T) {
	const secret = "autorevert-secret"
	srv := bootPRSyncServer(t, secret)
	checks := starOf(`check("build")`) + "\ndef push(p):\n    if p.kind == \"base\":\n        return [check(\"build\", on_fail = \"revert\")]\n    return []\n"

	t.Run("green land stays, red land with green parent is reverted, red revert is not", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-revert", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")

		// main goes red: the watcher re-runs the failed jobs once.
		r.report(badSHA, "failure")
		r.waitReruns(1)
		if got := r.reruns(); len(got) != 1 || !strings.HasSuffix(got[0], ":failed") {
			t.Fatalf("reruns = %v; want one rerun-failed-jobs", got)
		}
		if tip := r.mainTip(); tip != badSHA {
			t.Fatalf("main moved before the failure was confirmed: %s", tip)
		}

		// The re-run fails too, and the commit before it passed: revert.
		r.report(badSHA, "failure")
		waitForCondition(t, 30*time.Second, "revert landed", func() bool { return r.mainTip() != badSHA })
		revertSHA := r.mainTip()
		mustRunHome(t, srv.home, r.clone, "git", "fetch", "-q", "origin")
		subject := strings.TrimSpace(mustRunHome(t, srv.home, r.clone, "git", "log", "-1", "--format=%s", revertSHA))
		if !strings.HasPrefix(subject, "Revert") {
			t.Fatalf("main's new tip is %q; want the revert", subject)
		}
		if err := exec.Command("git", "-C", r.clone, "cat-file", "-e", revertSHA+":bad.txt").Run(); err == nil {
			t.Fatal("bad.txt survived the revert")
		}
		waitForCondition(t, 20*time.Second, "author told", func() bool {
			return strings.Contains(r.comments(bad), "Reverted automatically")
		})
		if c := r.comments(bad); !strings.Contains(c, "[build](https://ci.example/run/"+badSHA[:8]+")") {
			t.Fatalf("the comment does not link the failing run:\n%s", c)
		}
		if heads := mustRunHome(t, srv.home, r.clone, "git", "ls-remote", "origin", "refs/heads/autorevert-*"); strings.TrimSpace(heads) != "" {
			t.Fatalf("the revert branch outlived its land:\n%s", heads)
		}

		// The revert itself goes red: tell people, never revert or re-run it.
		var revertReview string
		if m := regexp.MustCompile(`(R\d+)[^\n]*Revert: autorevert: breaks main`).FindStringSubmatch(r.gs("review", "list", "--all")); m != nil {
			revertReview = m[1]
		} else {
			t.Fatalf("no revert review listed:\n%s", r.gs("review", "list", "--all"))
		}
		r.report(revertSHA, "failure")
		waitForCondition(t, 20*time.Second, "red revert reported", func() bool {
			return strings.Contains(r.comments(revertReview), "Nothing was reverted")
		})
		if tip := r.mainTip(); tip != revertSHA {
			t.Fatalf("a red revert was reverted: main is %s", tip)
		}
		if got := r.reruns(); len(got) != 1 {
			t.Fatalf("a red revert was re-run: %v", got)
		}
	})

	t.Run("a red rebase land is reverted as one commit", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-rebase", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		bad, badSHA := r.landRebase("autorevert: breaks main in two commits", "bad1.txt", "bad2.txt")
		r.report(badSHA, "failure")
		r.waitReruns(1)
		r.report(badSHA, "failure")
		waitForCondition(t, 30*time.Second, "revert landed", func() bool { return r.mainTip() != badSHA })
		revertSHA := r.mainTip()
		mustRunHome(t, srv.home, r.clone, "git", "fetch", "-q", "origin")
		if p := strings.TrimSpace(mustRunHome(t, srv.home, r.clone, "git", "rev-parse", revertSHA+"^")); p != badSHA {
			t.Fatalf("the revert is not one commit on the red land: its parent is %s, want %s", p, badSHA)
		}
		for _, f := range []string{"bad1.txt", "bad2.txt"} {
			if err := exec.Command("git", "-C", r.clone, "cat-file", "-e", revertSHA+":"+f).Run(); err == nil {
				t.Fatalf("%s survived the revert", f)
			}
		}
		if err := exec.Command("git", "-C", r.clone, "cat-file", "-e", revertSHA+":good.txt").Run(); err != nil {
			t.Fatal("the revert took good.txt too")
		}
		waitForCondition(t, 20*time.Second, "author told", func() bool {
			return strings.Contains(r.comments(bad), "Reverted automatically")
		})
	})

	t.Run("a flake that passes on the re-run stays", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-flake", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		flaky, flakySHA := r.land("flaky.txt", "autorevert: flaky test")
		r.report(flakySHA, "failure")
		r.waitReruns(1)
		r.report(flakySHA, "success")
		r.stays(flakySHA)
		if c := r.comments(flaky); strings.Contains(c, "auto-revert") || strings.Contains(c, "Reverted") {
			t.Fatalf("a flake was reported:\n%s", c)
		}
	})

	t.Run("a push check without on_fail only reports", func(t *testing.T) {
		plain := starOf(`check("build")`) + "\ndef push(p):\n    return [check(\"build\")]\n"
		r := newARRepo(t, srv, secret, "ar-plain", plain)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")
		r.report(badSHA, "failure")
		r.stays(badSHA)
		if got := r.reruns(); len(got) != 0 {
			t.Fatalf("a check without on_fail = revert was re-run: %v", got)
		}
		if c := r.comments(bad); strings.Contains(c, "auto-revert") || strings.Contains(c, "Nothing was reverted") {
			t.Fatalf("a check without on_fail = revert was reported as a red:\n%s", c)
		}
	})

	t.Run("a broken push(p) never reverts", func(t *testing.T) {
		broken := starOf(`check("build")`) + "\ndef push(p):\n    return [check(\"build\", on_fail = \"revert\")] + None\n"
		r := newARRepo(t, srv, secret, "ar-broken", broken)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		_, badSHA := r.land("bad.txt", "autorevert: breaks main")
		r.report(badSHA, "failure")
		r.stays(badSHA)
		if got := r.reruns(); len(got) != 0 {
			t.Fatalf("a land under a broken push(p) was re-run: %v", got)
		}
	})

	t.Run("without the Actions permission it only comments", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-noperm", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		if err := os.MkdirAll(r.actionsDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.actionsDir(), "forbidden"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")
		r.report(badSHA, "failure")
		waitForCondition(t, 20*time.Second, "author told", func() bool {
			c := r.comments(bad)
			return strings.Contains(c, "could not be run again") && strings.Contains(c, "Actions read and write permission")
		})
		r.stays(badSHA)
		if got := r.reruns(); len(got) != 0 {
			t.Fatalf("re-ran without the permission: %v", got)
		}
	})

	t.Run("a check from another CI only comments", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-status", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.report(good, "success")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")
		r.reportStatus(badSHA, "failure")
		waitForCondition(t, 20*time.Second, "author told", func() bool {
			c := r.comments(bad)
			return strings.Contains(c, "could not be run again") && strings.Contains(c, "is a commit status")
		})
		r.stays(badSHA)
	})
}
