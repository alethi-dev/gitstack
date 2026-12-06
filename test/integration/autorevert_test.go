//go:build integration

package integration_test

import (
	"fmt"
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
	// hook is the repo's one builder (a webhook builder) and hookToken its
	// token: push(p)'s checks go to it, and its reports through the checks
	// API are the only results a red reads.
	hook, hookToken string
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
	var created struct {
		Builder struct {
			ID string `json:"id"`
		} `json:"builder"`
		Token string `json:"token"`
	}
	apiPostTo(t, srv, srv.token, "/repos/"+ns+"/"+name+"/builders", map[string]any{"name": "hook", "kind": "webhook",
		"settings": map[string]string{"url": "https://ci.example.com/" + name}}, &created)
	r.hook, r.hookToken = created.Builder.ID, created.Token
	return r
}

// arRequested is one row of the commit checks API's requested list.
type arRequested struct {
	Name    string `json:"name"`
	Request string `json:"request"`
	Target  string `json:"target"`
	State   string `json:"state"`
}

// requests are the push(p) requests for build on sha, newest first.
func (r *arRepo) requests(sha string) []arRequested {
	r.t.Helper()
	var got struct {
		Requested []arRequested `json:"requested"`
	}
	apiGetTo(r.t, r.srv, r.srv.token, "/repos/prsync/"+r.name+"/commits/"+sha+"/checks", &got)
	var out []arRequested
	seen := map[string]bool{}
	for _, c := range got.Requested {
		if c.Name == "build" && c.Target == "push" && !seen[c.Request] {
			seen[c.Request] = true
			out = append(out, c)
		}
	}
	return out
}

// waitRequests waits until sha has n push requests for build: the land's
// own, then one per time the watcher asked again.
func (r *arRepo) waitRequests(sha string, n int) {
	r.t.Helper()
	waitForCondition(r.t, 30*time.Second, fmt.Sprintf("%d build requests on %s", n, sha[:8]), func() bool { return len(r.requests(sha)) >= n })
}

// answer reports outcome for build on sha as the hook builder, answering
// sha's newest push request.
func (r *arRepo) answer(sha, outcome string) {
	r.t.Helper()
	r.waitRequests(sha, 1)
	req := r.requests(sha)[0].Request
	apiAt(r.t, r.srv.apiURL, http.MethodPost, r.hookToken, "/repos/prsync/"+r.name+"/commits/"+sha+"/checks",
		map[string]any{"request": req, "name": "build", "outcome": outcome, "url": "https://ci.example/run/" + sha[:8]}, nil)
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

// submitPassing lands reviewID with gs submit (and args) while it answers
// the builder's request for build on the review's tip with a pass: under
// policy.star only a requested result meets check("build"), so the land
// waits on it, whether the ready line or the land asked.
func (r *arRepo) submitPassing(reviewID string, args ...string) string {
	r.t.Helper()
	tip := reviewTip(r.t, r.clone, reviewID)
	type res struct {
		out string
		err error
	}
	done := make(chan res, 1)
	go func() {
		out, err := runGSHome(r.srv.home, r.clone, append([]string{"submit", reviewID}, args...)...)
		done <- res{out, err}
	}()
	// Answer every request for build on the tip, the ready line's and the
	// land's, as each comes.
	answered := map[string]bool{}
	deadline := time.After(2 * time.Minute)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case got := <-done:
			if got.err != nil {
				r.t.Fatalf("gs submit %s: %v\n%s", reviewID, got.err, got.out)
			}
			if len(answered) == 0 {
				r.t.Fatalf("gs submit %s landed with no build request answered", reviewID)
			}
			return got.out
		case <-deadline:
			var dbg, rv map[string]any
			apiGetTo(r.t, r.srv, r.srv.token, "/repos/prsync/"+r.name+"/commits/"+tip+"/checks", &dbg)
			apiGetTo(r.t, r.srv, r.srv.token, "/repos/prsync/"+r.name+"/reviews/"+reviewID, &rv)
			r.t.Fatalf("gs submit %s did not finish; answered %v\ncommit checks %v\nreview checks %v, capabilities %v", reviewID, answered, dbg, rv["checks"], rv["capabilities"])
		case <-tick.C:
			var got struct {
				Requested []arRequested `json:"requested"`
			}
			apiGetTo(r.t, r.srv, r.srv.token, "/repos/prsync/"+r.name+"/commits/"+tip+"/checks", &got)
			for _, c := range got.Requested {
				if c.Name != "build" || c.Target == "push" || answered[c.Request] {
					continue
				}
				answered[c.Request] = true
				apiAt(r.t, r.srv.apiURL, http.MethodPost, r.hookToken, "/repos/prsync/"+r.name+"/commits/"+tip+"/checks",
					map[string]any{"request": c.Request, "name": "build", "outcome": "pass"}, nil)
			}
		}
	}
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
	if out := r.submitPassing(reviewID); !strings.Contains(out, "submitted "+reviewID) {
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
	if out := r.submitPassing(reviewID, "--rebase"); !strings.Contains(out, "submitted "+reviewID) {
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

// actionsDir is the local GitHub provider's stand-in for the repo's
// Actions: its re-run log, and the files that make a check third-party or
// the installation lack the permission.
func (r *arRepo) actionsDir() string { return filepath.Join(r.srv.ghRoot, "octo", r.name+".actions") }

// reruns are the workflow runs the server asked Actions to re-run.
func (r *arRepo) reruns() []string {
	b, _ := os.ReadFile(filepath.Join(r.actionsDir(), "reruns"))
	return strings.Fields(strings.ReplaceAll(string(b), " ", ":"))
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
// whose push(p) asks the repo's webhook builder for build with on_fail =
// "revert", and whose builder reports through the checks API. A green
// land stays; a land that turns main red, with a green commit before it,
// has build asked for again once (a new request) and is then reverted by
// the server, which lands the revert itself; a red that passes when asked
// again stays; a revert that goes red is never reverted; and a failing
// push(p) check without on_fail, a broken push(p), or a failing run no
// request asked for (the GitHub mirror's) never reverts.
func TestAutorevert(t *testing.T) {
	const secret = "autorevert-secret"
	srv := bootPRSyncServer(t, secret)
	checks := starOf(`check("build")`) + "\ndef push(p):\n    if p.kind == \"base\":\n        return [check(\"build\", on_fail = \"revert\")]\n    return []\n"

	t.Run("green land stays, red land with green parent is reverted, red revert is not", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-revert", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.answer(good, "pass")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")

		// main goes red: the watcher asks for build again, once.
		r.answer(badSHA, "fail")
		r.waitRequests(badSHA, 2)
		if tip := r.mainTip(); tip != badSHA {
			t.Fatalf("main moved before the failure was confirmed: %s", tip)
		}

		// It fails again, and the commit before it passed: revert.
		r.answer(badSHA, "fail")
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

		// The revert itself goes red: tell people, never revert or ask again.
		var revertReview string
		if m := regexp.MustCompile(`(R\d+)[^\n]*Revert: autorevert: breaks main`).FindStringSubmatch(r.gs("review", "list", "--all")); m != nil {
			revertReview = m[1]
		} else {
			t.Fatalf("no revert review listed:\n%s", r.gs("review", "list", "--all"))
		}
		r.answer(revertSHA, "fail")
		waitForCondition(t, 20*time.Second, "red revert reported", func() bool {
			return strings.Contains(r.comments(revertReview), "Nothing was reverted")
		})
		if tip := r.mainTip(); tip != revertSHA {
			t.Fatalf("a red revert was reverted: main is %s", tip)
		}
		if got := r.requests(revertSHA); len(got) != 1 {
			t.Fatalf("a red revert was asked for again: %+v", got)
		}
	})

	t.Run("a red rebase land is reverted as one commit", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-rebase", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.answer(good, "pass")
		bad, badSHA := r.landRebase("autorevert: breaks main in two commits", "bad1.txt", "bad2.txt")
		r.answer(badSHA, "fail")
		r.waitRequests(badSHA, 2)
		r.answer(badSHA, "fail")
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

	t.Run("a flake that passes when asked again stays", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-flake", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.answer(good, "pass")
		flaky, flakySHA := r.land("flaky.txt", "autorevert: flaky test")
		r.answer(flakySHA, "fail")
		r.waitRequests(flakySHA, 2)
		r.answer(flakySHA, "pass")
		r.stays(flakySHA)
		if c := r.comments(flaky); strings.Contains(c, "auto-revert") || strings.Contains(c, "Reverted") {
			t.Fatalf("a flake was reported:\n%s", c)
		}
	})

	t.Run("a push check without on_fail only reports", func(t *testing.T) {
		plain := starOf(`check("build")`) + "\ndef push(p):\n    return [check(\"build\")]\n"
		r := newARRepo(t, srv, secret, "ar-plain", plain)
		_, good := r.land("good.txt", "autorevert: good change")
		r.answer(good, "pass")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")
		r.answer(badSHA, "fail")
		r.stays(badSHA)
		if got := r.requests(badSHA); len(got) != 1 {
			t.Fatalf("a check without on_fail = revert was asked for again: %+v", got)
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
		if got := r.requests(badSHA); len(got) != 0 {
			t.Fatalf("a broken push(p) requested %+v", got)
		}
	})

	t.Run("push(p) reads a land's reviews in p.reviews", func(t *testing.T) {
		named := starOf(`check("build")`) + "\ndef push(p):\n    if p.kind == \"base\":\n" +
			"        return [check(\"landed:\" + \",\".join([r.id + \"/\" + r.author.handle + \"/\" + str(r.author.agent) for r in p.reviews]))]\n" +
			"    return []\n"
		r := newARRepo(t, srv, secret, "ar-reviews", named)
		landedName := func(sha string) string {
			t.Helper()
			var got struct {
				Requested []arRequested `json:"requested"`
			}
			waitForCondition(t, 20*time.Second, "push(p) request on "+sha[:8], func() bool {
				apiGetTo(t, srv, srv.token, "/repos/prsync/"+r.name+"/commits/"+sha+"/checks", &got)
				return len(got.Requested) > 0
			})
			return got.Requested[0].Name
		}
		one, oneSHA := r.land("one.txt", "reviews: one")
		if got := landedName(oneSHA); got != "landed:"+one+"/prsync/False" {
			t.Fatalf("squash land's check = %q, want landed:%s/prsync/False", got, one)
		}
		// A rebase land brings two commits of one review: it lists once.
		two, twoSHA := r.landRebase("reviews: two commits", "two-a.txt", "two-b.txt")
		if got := landedName(twoSHA); got != "landed:"+two+"/prsync/False" {
			t.Fatalf("rebase land's check = %q, want landed:%s/prsync/False", got, two)
		}
	})

	t.Run("a failing run no request asked for never reverts", func(t *testing.T) {
		r := newARRepo(t, srv, secret, "ar-unrequested", checks)
		_, good := r.land("good.txt", "autorevert: good change")
		r.answer(good, "pass")
		bad, badSHA := r.land("bad.txt", "autorevert: breaks main")
		// The GitHub mirror reports build failing on the land (a workflow's
		// own push trigger), twice; the requested build still runs.
		r.report(badSHA, "failure")
		r.report(badSHA, "failure")
		r.stays(badSHA)
		if got := r.requests(badSHA); len(got) != 1 || len(r.reruns()) != 0 {
			t.Fatalf("an unrequested run was acted on: requests %+v, reruns %v", got, r.reruns())
		}
		if c := r.comments(bad); strings.Contains(c, "auto-revert") || strings.Contains(c, "Nothing was reverted") {
			t.Fatalf("an unrequested run was reported as a red:\n%s", c)
		}
	})
}
