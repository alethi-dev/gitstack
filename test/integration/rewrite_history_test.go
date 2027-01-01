//go:build integration

package integration_test

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rewriteWithGit takes word out of every file and message of the clone at
// dir with git's own export and import, and leaves the commit map git
// filter-repo would.
func rewriteWithGit(t *testing.T, dir, word string) {
	t.Helper()
	marks := func(name string) map[string]string {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for line := range strings.Lines(string(body)) {
			mark, id, _ := strings.Cut(strings.TrimSpace(line), " ")
			out[mark] = id
		}
		return out
	}
	export := exec.Command("git", "fast-export", "--all", "--signed-tags=strip", "--export-marks=old.marks")
	export.Dir = dir
	stream, err := export.Output()
	if err != nil {
		t.Fatalf("fast-export: %v", err)
	}
	load := exec.Command("git", "fast-import", "--quiet", "--force", "--export-marks=new.marks")
	load.Dir, load.Stdin = dir, strings.NewReader(strings.ReplaceAll(string(stream), word, strings.Repeat("x", len(word))))
	if out, err := load.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v\n%s", err, out)
	}
	now := marks("new.marks")
	commits := "old new\n"
	for mark, id := range marks("old.marks") {
		if strings.TrimSpace(mustGitIn(t, dir, "cat-file", "-t", id)) == "commit" {
			commits += id + " " + now[mark] + "\n"
		}
	}
	writeFile(t, dir, "filter-repo/commit-map", commits)
}

func rewriteWithFilterRepo(t *testing.T, dir, word string) {
	t.Helper()
	text := writeFile(t, t.TempDir(), "text", word+"==>gone\n")
	mustGitIn(t, dir, "filter-repo", "--quiet", "--prune-empty", "never", "--replace-text", text, "--replace-message", text)
}

// asBrowser sends a request with a signed-in browser's cookie.
func asBrowser(t *testing.T, cookie *http.Cookie, csrf, method, at string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, at, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.AddCookie(cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// An owner takes a word out of landed history with gs and a browser: from
// the clone to a repo whose clones, pages and old ids no longer have it.
func TestRewriteHistory(t *testing.T) {
	t.Parallel()
	for _, tool := range []struct {
		name    string
		needs   string
		rewrite func(*testing.T, string, string)
	}{{"git filter-repo", "git-filter-repo", rewriteWithFilterRepo}, {"another tool", "git", rewriteWithGit}} {
		// One after the other: a server checks one upload at a time.
		t.Run(tool.name, func(t *testing.T) {
			if _, err := exec.LookPath(tool.needs); err != nil {
				t.Skip(tool.needs + " is not installed")
			}
			testRewriteHistory(t, tool.rewrite)
		})
	}
	t.Run("gs alone", testRewriteRemove)
	t.Run("text already landed", testRewriteToLanded)
}

func testRewriteHistory(t *testing.T, rewrite func(t *testing.T, dir, word string)) {
	const word = "zqsecretq"
	repo, clone := newSingleReviewClone(t, "partners.md", "one\n"+word+"\n")
	tip := revParse(t, clone, "HEAD")
	mustGS(t, clone, "submit", "R1")
	landed := strings.Fields(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main"))[0]
	mustGitIn(t, clone, "fetch", "-q", "origin")
	partial := filepath.Join(t.TempDir(), "partial")
	mustGS(t, "", "clone", "--partial", repo, partial)
	mustGitIn(t, clone, "checkout", "-q", "-b", "open", "origin/main")
	commitNewFile(t, clone, "open.md", "open\n", "open")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "open")
	mustGS(t, clone, "push")
	text := writeFile(t, t.TempDir(), "text", word+"\n")

	if out, err := runGSAs(t, "dave", t.TempDir(), "repo", "rewrite-history", "prepare", repo); err == nil {
		t.Fatalf("someone else prepared a rewrite:\n%s", out)
	}
	if out, err := runGS(clone, "repo", "rewrite-history", "submit"); err == nil || !strings.Contains(out, "is not a clone made by gs repo rewrite-history prepare") {
		t.Fatalf("submit from an ordinary clone: %v\n%s", err, out)
	}
	work := t.TempDir()
	prepare := func(name string) string {
		t.Helper()
		out := mustGS(t, work, "repo", "rewrite-history", "prepare", repo, name)
		if !strings.Contains(out, "into "+name) || !strings.Contains(out, "git filter-repo --prune-empty never") {
			t.Fatalf("prepare:\n%s", out)
		}
		return filepath.Join(work, name)
	}
	dir := prepare("first.git")
	if out, err := runGS(work, "repo", "rewrite-history", "prepare", repo, "first.git"); err == nil || !strings.Contains(out, "already exists") {
		t.Fatalf("prepare over a folder: %v\n%s", err, out)
	}
	if out, err := runGS(dir, "repo", "rewrite-history", "check", "--text-file", text); err == nil || !strings.Contains(out, "partners.md") || strings.Contains(out, word) {
		t.Fatalf("check before the rewrite: %v\n%s", err, out)
	}
	if out, err := runGS(dir, "repo", "rewrite-history", "submit"); err == nil || !strings.Contains(out, "there is no commit map") {
		t.Fatalf("submit before the rewrite: %v\n%s", err, out)
	}
	rewrite(t, dir, word)
	if out := mustGS(t, dir, "repo", "rewrite-history", "check", "--text-file", text); !strings.Contains(out, "not found in any of") {
		t.Fatalf("check after the rewrite:\n%s", out)
	}

	// The open stack is on commits that change, so nothing can be applied.
	if out, err := runGS(dir, "repo", "rewrite-history", "submit"); err == nil || !strings.Contains(out, "in the way") || !strings.Contains(out, "open") || !strings.Contains(out, "partners.md (in ") {
		t.Fatalf("submit with an open stack: %v\n%s", err, out)
	}
	mustGS(t, clone, "review", "abandon", "R2")
	if out, err := runGS(dir, "repo", "rewrite-history", "submit"); err == nil || !strings.Contains(out, "the repo changed after the rewrite was prepared") || !strings.Contains(out, "next: gs repo rewrite-history prepare "+repo) {
		t.Fatalf("submit of an old clone: %v\n%s", err, out)
	}

	dir = prepare("second.git")
	rewrite(t, dir, word)
	page := regexp.MustCompile(`http\S+/settings/rewrites/\S+`)
	mustGS(t, dir, "repo", "rewrite-history", "submit")
	mustGS(t, dir, "repo", "rewrite-history", "cancel")
	if out := mustGS(t, dir, "repo", "rewrite-history", "status"); !strings.Contains(out, "discarded") {
		t.Fatalf("status after cancel:\n%s", out)
	}
	at := page.FindString(mustGS(t, dir, "repo", "rewrite-history", "submit"))
	if out := mustGS(t, "", "repo", "rewrite-history", "status", repo); !strings.Contains(out, "waiting for an owner to confirm it") || !strings.Contains(out, at) {
		t.Fatalf("status:\n%s", out)
	}

	cookie := peerSignIn(t, serverURL, "alice")
	res, body := asBrowser(t, cookie, "", http.MethodGet, at, nil)
	csrf := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(body)
	if res.StatusCode != http.StatusOK || csrf == nil || !strings.Contains(body, "partners.md") {
		t.Fatalf("GET %s = %d\n%s", at, res.StatusCode, body)
	}
	res, body = asBrowser(t, cookie, csrf[1], http.MethodPost, at+"/apply", url.Values{"confirm": {repo}, "reason": {"it leaked"}})
	if res.StatusCode >= 400 || res.Header.Get("HX-Redirect") == "" {
		t.Fatalf("apply = %d\n%s", res.StatusCode, body)
	}
	if out := mustGS(t, dir, "repo", "rewrite-history", "status"); !strings.Contains(out, "applied") {
		t.Fatalf("status after the switch:\n%s", out)
	}

	// A new clone has the new history, and none of the word.
	fresh := t.TempDir()
	mustGS(t, "", "clone", repo, fresh)
	if log := mustGitIn(t, fresh, "log", "-p", "--all"); strings.Contains(log, word) || !strings.Contains(log, "partners.md") {
		t.Errorf("a new clone's history:\n%s", log)
	}
	for _, old := range []string{landed, tip} {
		if out, err := exec.Command("git", "-C", fresh, "fetch", "-q", "origin", old).CombinedOutput(); err == nil {
			t.Errorf("the server still gives out %s: %s", old, out)
		}
	}
	if out := mustGS(t, fresh, "review", "diff", "R1"); strings.Contains(out, word) || !strings.Contains(out, "partners.md") {
		t.Errorf("the landed review's diff:\n%s", out)
	}

	// Work goes on from it, and the old clone cannot push the word back.
	mustGitIn(t, fresh, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, fresh, "config", "user.name", "alice")
	mustGitIn(t, fresh, "checkout", "-q", "-b", "after")
	commitNewFile(t, fresh, "after.md", "after\n", "after")
	mustGS(t, fresh, "push")
	reviewCreate(t, fresh, "HEAD~1..HEAD", "after")
	mustGS(t, fresh, "push")
	mustGS(t, fresh, "submit", "R3")
	mustGitIn(t, clone, "checkout", "-q", "-b", "stale", landed)
	commitNewFile(t, clone, "stale.md", "stale\n", "stale")
	if out, err := exec.Command("git", "-C", clone, "push", "origin", "stale").CombinedOutput(); err == nil || !strings.Contains(string(out), "gs-history-rewritten") || !strings.Contains(string(out), "next: gs sync") {
		t.Errorf("a push from the old history: %v\n%s", err, out)
	}

	// gs sync moves the old clone over, a branch at a time.
	if out := mustGS(t, clone, "sync"); !strings.Contains(out, "moved stale to the new history") {
		t.Errorf("sync of a branch:\n%s", out)
	}
	if log := mustGitIn(t, clone, "log", "-p", "HEAD"); strings.Contains(log, word) || !strings.Contains(log, "stale.md") {
		t.Errorf("the branch after the sync:\n%s", log)
	}
	mustGS(t, clone, "push")
	mustGitIn(t, clone, "checkout", "-q", "-B", "main", landed)
	mustGS(t, clone, "sync")
	if got, want := revParse(t, clone, "HEAD"), strings.Fields(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/main"))[0]; got != want {
		t.Errorf("main after the sync = %s, want %s", got, want)
	}
	// So does a clone that has not downloaded every file version, with a
	// commit of its own.
	mustGitIn(t, partial, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, partial, "config", "user.name", "alice")
	mustGitIn(t, partial, "checkout", "-q", "-b", "partial")
	commitNewFile(t, partial, "partial.md", "partial\n", "partial")
	mustGS(t, partial, "sync")
	if body, _ := os.ReadFile(filepath.Join(partial, "partners.md")); len(body) == 0 || strings.Contains(string(body), word) {
		t.Errorf("a partial clone after the sync has %q", body)
	}
	mustGS(t, partial, "push")
	// The branch whose review landed before the rewrite is done with.
	mustGitIn(t, clone, "checkout", "-q", "feat")
	mustGS(t, clone, "sync")
	mustGS(t, clone, "cleanup")
	if refExists(clone, "refs/heads/feat") {
		t.Error("cleanup kept the landed branch")
	}
}

var rewritePage = regexp.MustCompile(`http\S+/settings/rewrites/\S+`)

// applyRewrite confirms the rewrite on the page at, as alice, and reports
// whether it was applied and what the page answered.
func applyRewrite(t *testing.T, repo, at string) (bool, string) {
	t.Helper()
	cookie := peerSignIn(t, serverURL, "alice")
	_, body := asBrowser(t, cookie, "", http.MethodGet, at, nil)
	csrf := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(body)
	if csrf == nil {
		t.Fatalf("GET %s:\n%s", at, body)
	}
	res, body := asBrowser(t, cookie, csrf[1], http.MethodPost, at+"/apply", url.Values{"confirm": {repo}})
	return res.Header.Get("HX-Redirect") != "", body
}

// A line was already swapped for a better one in a landed review. Putting
// the better one in the older versions too makes them the file as it is
// now, and leaves that review's commit with nothing to change.
func testRewriteToLanded(t *testing.T) {
	const old, now = `- "it's" **zqoldq** ` + "`a`", `- "it's" **fine** ` + "`a`"
	repo, clone := newSingleReviewClone(t, "notes.md", "# Notes\n"+old+"\nend\n")
	mustGS(t, clone, "submit", "R1")
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mustGitIn(t, clone, "checkout", "-q", "-b", "swap", "origin/main")
	commitNewFile(t, clone, "notes.md", "# Notes\n"+now+"\nend\n", "swap")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "swap")
	mustGS(t, clone, "push")
	mustGS(t, clone, "submit", "R2")

	work := t.TempDir()
	text := writeFile(t, t.TempDir(), "text", old+"==>"+now+"\n")
	out, err := runGS(work, "repo", "rewrite-history", "remove", repo, "copy.git", "--text-file", text)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, out)
	}
	if done, body := applyRewrite(t, repo, rewritePage.FindString(out)); !done {
		t.Fatalf("not applied:\n%s", body)
	}

	fresh := t.TempDir()
	mustGS(t, "", "clone", repo, fresh)
	mustGitIn(t, fresh, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, fresh, "config", "user.name", "alice")
	if log := mustGitIn(t, fresh, "log", "-p", "--all"); strings.Contains(log, "zqoldq") || !strings.Contains(log, "swap") {
		t.Errorf("a new clone's history:\n%s", log)
	}
	if a, b := revParse(t, fresh, "origin/main^{tree}"), revParse(t, fresh, "origin/main~1^{tree}"); a != b {
		t.Errorf("the swap still changes something: %s, %s", a, b)
	}
	cookie := peerSignIn(t, serverURL, "alice")
	for _, at := range []string{"/reviews/R1", "/reviews/R2"} {
		if res, body := asBrowser(t, cookie, "", http.MethodGet, serverURL+"/"+repo+at, nil); res.StatusCode != http.StatusOK || strings.Contains(body, "zqoldq") {
			t.Errorf("GET %s = %d\n%s", at, res.StatusCode, body)
		}
	}
	if out, err := runGS(fresh, "review", "diff", "R2"); err != nil {
		t.Errorf("the diff of a review that changes nothing: %v\n%s", err, out)
	}

	// The current file is in the repo, so it is not one to keep out.
	mustGitIn(t, fresh, "checkout", "-q", "-b", "after", "origin/main")
	commitNewFile(t, fresh, "copy.md", "# Notes\n"+now+"\nend\n", "the same file again")
	mustGS(t, fresh, "push")
	reviewCreate(t, fresh, "HEAD~1..HEAD", "copy")
	mustGS(t, fresh, "push")
	mustGS(t, fresh, "submit", "R3")
	mustGitIn(t, fresh, "checkout", "-q", "-b", "back", "origin/main")
	commitNewFile(t, fresh, "back.md", "# Notes\n"+old+"\nend\n", "the old file")
	if out, err := runGS(fresh, "push"); err == nil || !strings.Contains(out, "back.md") {
		t.Errorf("the old file came back: %v\n%s", err, out)
	}
}

// gs repo rewrite-history remove does it in one command, and whatever stops
// it leaves nothing behind to clean up: not in the repo, and not here.
func testRewriteRemove(t *testing.T) {
	const word = "zqkeyq"
	repo, clone := newSingleReviewClone(t, "early.md", "early\n")
	mustGS(t, clone, "submit", "R1")
	mustGitIn(t, clone, "fetch", "-q", "origin")
	early := revParse(t, clone, "origin/main")
	land := func(name, id string, files map[string]string) {
		t.Helper()
		mustGitIn(t, clone, "checkout", "-q", "-b", name, "origin/main")
		for path, body := range files {
			writeFile(t, clone, path, body)
		}
		mustGitIn(t, clone, "add", "-A", ".")
		mustGitIn(t, clone, "commit", "-q", "-m", name)
		mustGS(t, clone, "push")
		reviewCreate(t, clone, "HEAD~1..HEAD", name)
		mustGS(t, clone, "push")
		if id != "" {
			mustGS(t, clone, "submit", id)
			mustGitIn(t, clone, "fetch", "-q", "origin")
		}
	}
	land("leak", "R2", map[string]string{"config.txt": "key " + word + "\n", "vendor/empty": "", "vendor/list, old.csv": "names\n"})
	land("open", "", map[string]string{"open.md": "open\n"})

	work := t.TempDir()
	text := writeFile(t, t.TempDir(), "text", word+"\n")
	typo := writeFile(t, t.TempDir(), "typo", word+"\n"+word+" typo\n")
	remove := func(args ...string) (string, error) {
		return runGS(work, append([]string{"repo", "rewrite-history", "remove", repo, "copy.git"}, args...)...)
	}
	refused := func(what, want string, args ...string) {
		t.Helper()
		out, err := remove(args...)
		if err == nil || !strings.Contains(out, want) || strings.Contains(out, word) {
			t.Fatalf("%s: %v\n%s", what, err, out)
		}
		if _, err := os.Stat(filepath.Join(work, "copy.git")); !os.IsNotExist(err) {
			t.Fatalf("%s left its folder: %v", what, err)
		}
	}
	refused("nothing named", "say what to remove")
	if out, err := runGSAs(t, "bob", work, "repo", "rewrite-history", "remove", repo, "copy.git", "--text-file", text); err == nil || !strings.Contains(out, "only an owner of "+repo) {
		t.Fatalf("someone who may only write: %v\n%s", err, out)
	}
	refused("a typo", "nowhere in the history: line 2", "--text-file", typo)
	refused("a path that never was", "nowhere in the history: vendor/none", "--path", "vendor/none", "--allow-missing")
	if out, err := remove("--text-file", text, "--path", "vendor/list, old.csv", "--dry-run"); err != nil || !strings.Contains(out, "line 1: in 3 commits") ||
		!strings.Contains(out, "config.txt") || !strings.Contains(out, "vendor/list, old.csv: in ") || !strings.Contains(out, "nothing was uploaded") {
		t.Fatalf("a dry run: %v\n%s", err, out)
	}
	refused("an open stack", "next: land or abandon them, then run this command again", "--text-file", text)
	mustGS(t, clone, "review", "abandon", "R3")
	if out := mustGS(t, "", "repo", "rewrite-history", "status", repo); !strings.Contains(out, "has no history rewrites") {
		t.Fatalf("a refusal left a rewrite:\n%s", out)
	}

	// An interrupt while it copies takes the copy along. It has to come at
	// once: one during the upload, a moment later, keeps the folder.
	cmd := exec.Command(binGS, "repo", "rewrite-history", "remove", repo, "copy.git", "--text-file", text)
	cmd.Dir, cmd.Env = work, append(os.Environ(), "HOME="+homeDir)
	var said strings.Builder
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(filepath.Join(work, "copy.git")); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("no copy was made")
		}
	}
	_ = cmd.Process.Signal(os.Interrupt)
	if err := cmd.Wait(); err == nil || !strings.Contains(said.String(), "stopped; nothing has changed on the server") {
		t.Fatalf("an interrupted remove: %v\n%s", err, said.String())
	}
	if _, err := os.Stat(filepath.Join(work, "copy.git")); !os.IsNotExist(err) {
		t.Fatalf("an interrupt left the folder: %v\n%s", err, said.String())
	}

	page := rewritePage
	apply := func(at string) (bool, string) {
		t.Helper()
		return applyRewrite(t, repo, at)
	}
	full := []string{"--text-file", text, "--path", "vendor"}
	out, err := remove(full...)
	at := page.FindString(out)
	if err != nil || at == "" || !strings.Contains(out, "copy.git/before-rewrite.bundle has the history as it was") {
		t.Fatalf("remove: %v\n%s", err, out)
	}
	if out, err := runGS(work, "repo", "rewrite-history", "remove", repo, "other.git", "--text-file", text); err == nil || !strings.Contains(out, "waits to be confirmed at "+at) ||
		!strings.Contains(out, "gs repo rewrite-history cancel "+repo) {
		t.Fatalf("a second one while the first waits: %v\n%s", err, out)
	}
	// Work that lands before the owner confirms is not lost: the page
	// refuses, and the way on is to drop it and run the command again.
	land("between", "R4", map[string]string{"between.md": "between\n"})
	if done, body := apply(at); done || !strings.Contains(body, "The repo changed after") {
		t.Fatalf("applied over newer work: %v\n%s", done, body)
	}
	mustGS(t, "", "repo", "rewrite-history", "cancel", repo)
	if out, err := remove(full...); err == nil || !strings.Contains(out, "copy.git already exists") {
		t.Fatalf("over the kept folder: %v\n%s", err, out)
	}
	if err := os.RemoveAll(filepath.Join(work, "copy.git")); err != nil {
		t.Fatal(err)
	}
	if out, err = remove(full...); err != nil {
		t.Fatalf("again: %v\n%s", err, out)
	}
	if done, body := apply(page.FindString(out)); !done {
		t.Fatalf("not applied:\n%s", body)
	}

	fresh := t.TempDir()
	mustGS(t, "", "clone", repo, fresh)
	if log := mustGitIn(t, fresh, "log", "-p", "--all"); strings.Contains(log, word) || strings.Contains(log, "vendor") || !strings.Contains(log, "key ***REMOVED***") || !strings.Contains(log, "between.md") {
		t.Errorf("a new clone's history:\n%s", log)
	}
	mustGitIn(t, fresh, "merge-base", "--is-ancestor", early, "origin/main") // the commit from before the key is as it was

	// The folder held the repo's only empty file. Another one is welcome.
	mustGitIn(t, fresh, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, fresh, "config", "user.name", "alice")
	mustGitIn(t, fresh, "checkout", "-q", "-b", "after")
	commitNewFile(t, fresh, "pkg/__init__.py", "", "an empty file")
	mustGS(t, fresh, "push")
	commitNewFile(t, fresh, "back.txt", "names\n", "a removed file")
	if out, err := runGS(fresh, "push"); err == nil || !strings.Contains(out, "back.txt") {
		t.Errorf("a removed file came back: %v\n%s", err, out)
	}

	// Removing something the first commit had changes every commit, so old
	// clones share none with the new history. gs sync still moves them.
	stale := t.TempDir()
	mustGS(t, "", "clone", repo, stale)
	mustGitIn(t, stale, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, stale, "config", "user.name", "alice")
	mustGitIn(t, stale, "checkout", "-q", "-b", "mine")
	commitNewFile(t, stale, "mine.md", "mine\n", "mine")
	root := strings.Fields(mustGitIn(t, stale, "rev-list", "--max-parents=0", "HEAD"))[0]
	first := strings.Fields(mustGitIn(t, stale, "ls-tree", "--name-only", root))[0]
	if out, err = runGS(work, "repo", "rewrite-history", "remove", repo, "second.git", "--path", first); err != nil {
		t.Fatalf("from the first commit: %v\n%s", err, out)
	}
	if done, body := apply(page.FindString(out)); !done {
		t.Fatalf("not applied:\n%s", body)
	}
	if out, err := runGS(stale, "push"); err == nil {
		t.Fatalf("the old commits came back:\n%s", out)
	}
	if out := mustGS(t, stale, "sync"); !strings.Contains(out, "moved mine to the new history") {
		t.Fatalf("sync on a branch:\n%s", out)
	}
	mustGS(t, stale, "push")
	mustGitIn(t, stale, "checkout", "-q", "main")
	mustGS(t, stale, "sync")
	if got, want := revParse(t, stale, "main"), revParse(t, stale, "origin/main"); got != want {
		t.Errorf("main = %s, want %s", got, want)
	}
	if out, err := exec.Command("git", "-C", stale, "merge-base", root, "main").CombinedOutput(); err == nil {
		t.Errorf("the first commit did not change: %s", out)
	}
}
