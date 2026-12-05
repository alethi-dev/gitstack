package policycheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir string, files map[string]string, msg string) string {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, dir, "add", "--", name)
	}
	git(t, dir, "commit", "-q", "-m", msg)
	return git(t, dir, "rev-parse", "HEAD")
}

// stackRepo is a clone whose branch feat holds two reviews and an
// uncovered commit above them:
//
//	R1  add the users query      queries/users.sql
//	R2  add the users migration  migrations/001.sql, then README (Agent trailer)
//	    wip notes                notes.txt (uncovered)
func stackRepo(t *testing.T) string {
	t.Helper()
	bare, wd := t.TempDir(), t.TempDir()
	git(t, bare, "init", "-q", "--bare", "-b", "main")
	git(t, wd, "init", "-q", "-b", "main")
	git(t, wd, "config", "user.email", "dev@example.com")
	git(t, wd, "config", "user.name", "dev")
	git(t, wd, "config", "commit.gpgsign", "false")
	git(t, wd, "remote", "add", "origin", bare)
	commit(t, wd, map[string]string{"README.md": "hello\n"}, "init")
	git(t, wd, "push", "-q", "origin", "main")
	git(t, wd, "checkout", "-q", "-b", "feat")
	r1 := commit(t, wd, map[string]string{"db/queries/users.sql": "SELECT 1;\n"}, "add the users query")
	commit(t, wd, map[string]string{"db/migrations/001.sql": "CREATE TABLE users ();\n"}, "add the users migration")
	r2 := commit(t, wd, map[string]string{"README.md": "hello\nTODO: docs\n"}, "readme\n\nAgent: claude")
	commit(t, wd, map[string]string{"notes.txt": "wip\n"}, "wip notes")
	m := &manifest.Manifest{Branch: "feat", BranchTip: r2, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: r1},
		{ReviewID: "R2", TipSHA: r2},
	}}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	return wd
}

func writePolicy(t *testing.T, wd, src string) {
	t.Helper()
	p := filepath.Join(wd, filepath.FromSlash(policyscript.Path))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, wd string, opts Options, asJSON bool) (string, error) {
	t.Helper()
	var out bytes.Buffer
	opts.Workdir = wd
	err := Run(context.Background(), render.New(&out, render.Options{Plain: true, JSON: asJSON}), opts)
	return out.String(), err
}

const policy = `
def review(r):
    print("%s on %s into %s by %s" % (r.id, r.branch, r.base, r.author.handle))
    reqs = [lgtms(1)]
    if r.touches("**/queries/*.sql") and not r.adds("**/migrations/*.sql"):
        reqs.append(block("Schema queries changed without a migration"))
    if r.stack_touches("**/queries/*.sql"):
        reqs.append(check("build-and-test"))
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS))
    for c in r.commits:
        if "Agent" in c.trailers:
            reqs.append(warn("written with " + c.trailers["Agent"][0]))
    for f in r.files:
        if any(["TODO" in l for l in f.diff().added_lines]):
            reqs.append(warn("TODO added in " + f.path))
    return reqs
`

func TestCheckStack(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, policy)
	out, err := check(t, wd, Options{Handle: "alice"}, false)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	want := `R1  add the users query
  print  R1 on feat into main by alice
  needs  lgtms(1)
  blocks Schema queries changed without a migration
  needs  check("build-and-test")
R2  add the users migration
  print  R2 on feat into main by alice
  needs  lgtms(1)
  needs  check("build-and-test")
  warns  written with claude
  warns  TODO added in README.md
(uncovered)  wip notes
  print   on feat into main by alice
  needs  lgtms(1)
  needs  check("build-and-test")
`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCheckAgent(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, `
def review(r):
    if r.agent and r.author.agent and r.authors[0].agent:
        return [lgtms(1, by = HUMANS)]
`)
	out, err := check(t, wd, Options{Agent: true}, false)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if n := strings.Count(out, "  needs  lgtms(1, by = HUMANS)\n"); n != 3 {
		t.Fatalf("want the agent rule on all 3 reviews, got %d:\n%s", n, out)
	}
	out, err = check(t, wd, Options{}, false)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if strings.Contains(out, "HUMANS") || strings.Count(out, "  needs  nothing\n") != 3 {
		t.Fatalf("without --agent no review needs a human:\n%s", out)
	}
}

func TestCheckCompileError(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, "def review(r):\n    return [lgtms(1)\n")
	out, err := check(t, wd, Options{}, false)
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("err = %v, want ErrFailed", err)
	}
	if !strings.HasPrefix(out, "error  .gitstack/policy.star:3:1: ") || strings.Count(out, "\n") != 1 {
		t.Fatalf("want one error line with the position, got:\n%s", out)
	}
	out, err = check(t, wd, Options{}, true)
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("--json: err = %v, want ErrFailed", err)
	}
	var doc reportJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if !doc.Policy || !strings.HasPrefix(doc.Error, ".gitstack/policy.star:3:1: ") || len(doc.Reviews) != 0 {
		t.Fatalf("--json: %+v", doc)
	}
}

func TestCheckRuntimeErrorOnOneReview(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, `
def review(r):
    if r.id == "R2":
        return [check(r.sizee)]
    return [lgtms(1)]
`)
	out, err := check(t, wd, Options{}, false)
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("err = %v, want ErrFailed\n%s", err, out)
	}
	want := `R1  add the users query
  needs  lgtms(1)
R2  add the users migration
  error  .gitstack/policy.star:4:24: review has no .sizee field or method
         return [check(r.sizee)]
(uncovered)  wip notes
  needs  lgtms(1)
`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCheckJSON(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, policy)
	out, err := check(t, wd, Options{Handle: "alice"}, true)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	var doc struct {
		Policy  bool `json:"policy"`
		Reviews []struct {
			ReviewID     string `json:"review_id"`
			Uncovered    bool   `json:"uncovered"`
			Title        string `json:"title"`
			Requirements []struct {
				Kind    string `json:"kind"`
				N       int    `json:"n"`
				Name    string `json:"name"`
				Message string `json:"message"`
				Text    string `json:"text"`
			} `json:"requirements"`
			Warnings []string `json:"warnings"`
			Prints   []string `json:"prints"`
			Error    *string  `json:"error"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !doc.Policy || len(doc.Reviews) != 3 {
		t.Fatalf("doc: %s", out)
	}
	r1, r2, unc := doc.Reviews[0], doc.Reviews[1], doc.Reviews[2]
	if r1.ReviewID != "R1" || r1.Title != "add the users query" || r1.Uncovered || r1.Error != nil {
		t.Fatalf("R1: %+v", r1)
	}
	if len(r1.Requirements) != 3 || r1.Requirements[0].Kind != "lgtms" || r1.Requirements[0].N != 1 || r1.Requirements[0].Text != "lgtms(1)" ||
		r1.Requirements[1].Kind != "block" || r1.Requirements[1].Message != "Schema queries changed without a migration" ||
		r1.Requirements[2].Name != "build-and-test" || r1.Requirements[2].Text != `check("build-and-test")` {
		t.Fatalf("R1 requirements: %+v", r1.Requirements)
	}
	if len(r1.Warnings) != 0 || len(r1.Prints) != 1 || r1.Prints[0] != "R1 on feat into main by alice" {
		t.Fatalf("R1 warnings/prints: %+v", r1)
	}
	if want := []string{"written with claude", "TODO added in README.md"}; strings.Join(r2.Warnings, "|") != strings.Join(want, "|") || len(r2.Requirements) != 2 {
		t.Fatalf("R2: %+v", r2)
	}
	if unc.ReviewID != "" || !unc.Uncovered || unc.Title != "wip notes" {
		t.Fatalf("uncovered: %+v", unc)
	}
}

func TestCheckMissingPolicy(t *testing.T) {
	wd := stackRepo(t)
	out, err := check(t, wd, Options{}, false)
	if err != nil || out != "no .gitstack/policy.star in the working tree; nothing to check\n" {
		t.Fatalf("err %v, out %q", err, out)
	}
	out, err = check(t, wd, Options{}, true)
	if err != nil || strings.TrimSpace(out) != `{"policy":false,"reviews":[]}` {
		t.Fatalf("--json: err %v, out %q", err, out)
	}
}

func TestCheckFromSubdirWithoutReviews(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, "def review(r):\n    return [warn(str(len(r.stack_files)))]\n")
	if err := manifest.Clear(wd); err != nil {
		t.Fatal(err)
	}
	// With no reviews, the whole branch is uncovered, and the check runs
	// from a subdirectory as from the root.
	out, err := check(t, filepath.Join(wd, "db"), Options{}, false)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	want := "(uncovered)  add the users query\n  warns  4\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCheckNothingAboveBase(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, "def review(r):\n    return []\n")
	if err := manifest.Clear(wd); err != nil {
		t.Fatal(err)
	}
	git(t, wd, "checkout", "-q", "main")
	out, err := check(t, wd, Options{}, false)
	if err != nil || out != "main has no commits above its base; nothing to check\n" {
		t.Fatalf("err %v, out %q", err, out)
	}
}

func TestBaseInputLanes(t *testing.T) {
	wd := stackRepo(t)
	ctx := context.Background()
	in := baseInput(ctx, wd, "feat", "main", Options{Handle: "alice"})
	if in.IsLane || in.Branch != "feat" || in.Author.Handle != "alice" || len(in.Authors) != 1 {
		t.Fatalf("owner branch: %+v", in)
	}
	// A contributor's clone: feat is their own lane.
	git(t, wd, "config", "gitstack.lane", "01JALICE")
	in = baseInput(ctx, wd, "feat", "main", Options{Handle: "alice"})
	if !in.IsLane || in.Branch != "@alice/feat" || in.Author.Handle != "alice" {
		t.Fatalf("own lane: %+v", in)
	}
	// A maintainer's checkout of someone else's lane: the author is unknown.
	git(t, wd, "config", "--unset", "gitstack.lane")
	git(t, wd, "config", "branch.feat.gitstacklane", "01JBOB")
	in = baseInput(ctx, wd, "feat", "main", Options{Handle: "alice", Agent: true})
	if !in.IsLane || in.Branch != "feat" || in.Author.Handle != "" || !in.Agent || !in.Author.Agent {
		t.Fatalf("someone's lane: %+v", in)
	}
}

// always(r)'s lines are marked, and a review whose verdict read a check
// is provisional: locally every check reads as none.
func TestCheckAlwaysAndProvisional(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, `
def always(r):
    return [check("lint")]

def review(r):
    reqs = [check("triage", by = "bot", per = "review", labels = ["docs-only"])]
    if r.id == "R1":
        return reqs
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs
    return reqs + [lgtms(1)]
`)
	out, err := check(t, wd, Options{}, false)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	want := `R1  add the users query
  needs  check("lint")  (always)
  needs  check("triage", by = "bot", per = "review", labels = ["docs-only"])
R2  add the users migration
  needs  check("lint")  (always)
  needs  check("triage", by = "bot", per = "review", labels = ["docs-only"])
  needs  lgtms(1)
  provisional: waits on triage
(uncovered)  wip notes
  needs  check("lint")  (always)
  needs  check("triage", by = "bot", per = "review", labels = ["docs-only"])
  needs  lgtms(1)
  provisional: waits on triage
`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	out, err = check(t, wd, Options{}, true)
	if err != nil {
		t.Fatalf("--json: %v\n%s", err, out)
	}
	var doc struct {
		Reviews []struct {
			Requirements []struct {
				Name   string `json:"name"`
				Always bool   `json:"always"`
				Per    string `json:"per"`
			} `json:"requirements"`
			Pending []string `json:"pending"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r1, r2 := doc.Reviews[0], doc.Reviews[1]
	if !r1.Requirements[0].Always || r1.Requirements[1].Always || r1.Requirements[1].Per != "review" || r1.Pending == nil || len(r1.Pending) != 0 {
		t.Fatalf("R1: %+v", r1)
	}
	if strings.Join(r2.Pending, ",") != "triage" {
		t.Fatalf("R2 pending: %+v", r2)
	}
}

const pushPolicy = `
def review(r):
    return []

def push(p):
    print("%s %s by %s: %s" % (p.kind, p.ref, p.pusher.handle, ",".join([f.path for f in p.files])))
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert"), check("e2e")]
    if p.kind == "tag":
        return [check("release")]
    return []
`

func TestCheckPush(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, pushPolicy)
	start := git(t, wd, "rev-parse", "origin/main")
	r1 := git(t, wd, "rev-parse", "feat~3")
	r2 := git(t, wd, "rev-parse", "feat~1")
	// main moves to R1 locally: pushing it updates the base branch by R1.
	git(t, wd, "update-ref", "refs/heads/main", r1)
	git(t, wd, "tag", "-a", "-m", "v1", "v1", r2)
	for _, tt := range []struct {
		ref, want string
	}{
		{"main", "refs/heads/main  base  " + start[:12] + ".." + r1[:12] + "\n" +
			"  print  base refs/heads/main by alice: db/queries/users.sql\n" +
			"  runs   check(\"build-and-test\", on_fail = \"revert\")\n" +
			"  runs   check(\"e2e\")\n"},
		{"refs/heads/main", "refs/heads/main  base  " + start[:12] + ".." + r1[:12] + "\n" +
			"  print  base refs/heads/main by alice: db/queries/users.sql\n" +
			"  runs   check(\"build-and-test\", on_fail = \"revert\")\n" +
			"  runs   check(\"e2e\")\n"},
		// feat has no remote counterpart: it is new, and its change is
		// what it adds over the default branch.
		{"feat", "refs/heads/feat  branch  " + git(t, wd, "rev-parse", "feat")[:12] + "\n" +
			"  print  branch refs/heads/feat by alice: README.md,db/migrations/001.sql,db/queries/users.sql,notes.txt\n" +
			"  runs   nothing\n"},
		{"v1", "refs/tags/v1  tag  " + r2[:12] + "\n" +
			"  print  tag refs/tags/v1 by alice: README.md,db/migrations/001.sql,db/queries/users.sql\n" +
			"  runs   check(\"release\")\n"},
	} {
		t.Run(tt.ref, func(t *testing.T) {
			out, err := check(t, wd, Options{Handle: "alice", Push: tt.ref}, false)
			if err != nil {
				t.Fatalf("Run: %v\n%s", err, out)
			}
			if out != tt.want {
				t.Fatalf("got:\n%s\nwant:\n%s", out, tt.want)
			}
		})
	}
	out, err := check(t, wd, Options{Push: "main"}, true)
	if err != nil {
		t.Fatalf("--json: %v\n%s", err, out)
	}
	var doc reportJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if p := doc.Push; !doc.Policy || doc.Reviews == nil || p == nil || p.Ref != "refs/heads/main" || p.Kind != "base" || p.Before != start || p.SHA != r1 ||
		len(p.Checks) != 2 || p.Checks[0].OnFail != "revert" || p.Checks[0].Text != `check("build-and-test", on_fail = "revert")` || len(p.Prints) != 1 {
		t.Fatalf("--json: %s", out)
	}
	if _, err := check(t, wd, Options{Push: "nope"}, false); err == nil || err.Error() != "no local branch or tag named nope" {
		t.Errorf("missing ref: %v", err)
	}
}

func TestCheckPushErrors(t *testing.T) {
	wd := stackRepo(t)
	writePolicy(t, wd, "def review(r):\n    return []\n")
	out, err := check(t, wd, Options{Push: "feat"}, false)
	if err != nil || !strings.HasSuffix(out, "  runs   nothing\n") {
		t.Fatalf("no push(p): %v\n%s", err, out)
	}
	writePolicy(t, wd, "def review(r):\n    return []\n\ndef push(p):\n    return [lgtms(1)]\n")
	out, err = check(t, wd, Options{Push: "feat"}, false)
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("err = %v, want ErrFailed\n%s", err, out)
	}
	if !strings.Contains(out, "  error  .gitstack/policy.star:4:1: push(p) returned lgtms at index 0; push(p) returns only checks\n         def push(p):\n") {
		t.Fatalf("got:\n%s", out)
	}
}
