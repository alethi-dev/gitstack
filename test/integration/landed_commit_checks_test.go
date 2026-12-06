//go:build integration

package integration_test

import (
	"os/exec"
	"sync"
	"testing"
	"time"
)

// landedReviewChecks is the part of a review aggregate these tests read:
// its required checks.
type landedReviewChecks struct {
	Status string `json:"status"`
	Checks struct {
		State    string `json:"state"`
		Required []struct {
			Name          string `json:"name"`
			State         string `json:"state"`
			CarriedFrom   string `json:"carried_from"`
			CarriedReview string `json:"carried_review"`
		} `json:"required"`
	} `json:"checks"`
}

// landedCommitChecks is what the commit checks API answers that these
// tests read.
type landedCommitChecks struct {
	State    string `json:"state"`
	Required []struct {
		Name        string `json:"name"`
		State       string `json:"state"`
		CarriedFrom string `json:"carried_from"`
	} `json:"required"`
	Requested []struct {
		Name    string `json:"name"`
		Target  string `json:"target"`
		State   string `json:"state"`
		Outcome string `json:"outcome"`
	} `json:"requested"`
}

// waitDelivery is the first delivery match takes, waiting for it.
func waitDelivery(t *testing.T, mu *sync.Mutex, got *[]plannerDelivery, match func(plannerDelivery) bool) plannerDelivery {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		mu.Lock()
		for _, d := range *got {
			if match(d) {
				mu.Unlock()
				return d
			}
		}
		mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("no such delivery in %+v\n%s", *got, serverProcess.tail())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// moveMainPastChecks lands a review adding file on main from a second
// clone, as its owner past the repo's required checks (nothing answers
// them here), so a stack's base has moved on.
func moveMainPastChecks(t *testing.T, repo, file string) {
	t.Helper()
	other := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", serverURL+"/"+repo+".git", other).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	mustGitIn(t, other, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, other, "config", "user.name", "alice")
	mustGitIn(t, other, "checkout", "-q", "-b", "mainwork", "origin/main")
	commitNewFile(t, other, file, file+"\n", "main-only "+file)
	mustGS(t, other, "push")
	out := mustGS(t, other, "review", "create", "-t", "main-only "+file)
	m := createdRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no review id in: %s", out)
	}
	if out, err := runGS(other, "submit", m[1], "--squash", "--skip-checks", "--no-wait"); err != nil {
		t.Fatalf("submit %s: %v\n%s", m[1], err, out)
	}
}

// A squash or rebase land makes commits on main that were never checked:
// their required checks carry the land's result from the reviewed tip it
// was checked on, named as carried_from, for the top review's commit and
// the one below it alike. A push(p) check on the landed commit stays its
// own requested row, and its failure changes nothing carried. A
// fast-forward land's commit is the checked tip and carries nothing. On
// the review pages, the lower review of the batch carries the batch check
// from R2's tip, where it ran, and R2 reads its own.
func TestLandedCommitCarriesTheReviewedTipsChecks(t *testing.T) {
	for _, tt := range []struct {
		name, kind string
		moveBase   bool
		ff         bool
	}{
		{name: "squash", kind: "squash"},
		{name: "rebase onto a moved base", kind: "rebase", moveBase: true},
		{name: "fast-forward", kind: "rebase", ff: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			url, mu, deliveries := recordingBuilder(t)
			repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf(`check("test")`) +
				"\ndef push(p):\n    if p.kind == \"base\":\n        return [check(\"test\")]\n    return []\n"})
			var conn struct {
				FetchToken string `json:"fetch_token"`
			}
			apiPost(t, aliceToken, repoBase(repo)+"/integrations", map[string]any{"kind": "webhook", "settings": map[string]string{"url": url}}, &conn)
			mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
			commitNewFile(t, clone, "a.txt", "a\n", "add a")
			commitNewFile(t, clone, "b.txt", "b\n", "add b")
			mustGS(t, clone, "push")
			reviewCreate(t, clone, "HEAD~2..HEAD~1", "add a")
			reviewCreate(t, clone, "HEAD~1..HEAD", "add b")
			mustGS(t, clone, "push")
			r2 := serverReviewTip(t, repo, "R2")

			mustGS(t, clone, "stack", "ready")
			batch := waitDelivery(t, mu, deliveries, func(d plannerDelivery) bool {
				return d.Event == "checks" && d.Target.Kind == "batch" && d.Target.SHA == r2
			})
			if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+r2+"/checks",
				map[string]string{"request": batch.Request, "name": "test", "outcome": "pass"}); status != 201 {
				t.Fatalf("pass on R2's tip = %d %s", status, body)
			}
			if tt.moveBase {
				moveMainPastChecks(t, repo, "other.txt")
			}
			if status, body := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R2/land", map[string]any{"merge_kind": tt.kind}); status != 200 {
				t.Fatalf("land R2 (%s) = %d %s", tt.kind, status, body)
			}
			mustGitIn(t, clone, "fetch", "-q", "origin")
			top, lower := revParse(t, clone, "origin/main"), revParse(t, clone, "origin/main~1")
			if (top == r2) != tt.ff {
				t.Fatalf("main's tip %s against R2's tip %s; want fast-forward %v", top, r2, tt.ff)
			}

			read := func(sha string) landedCommitChecks {
				t.Helper()
				var got landedCommitChecks
				apiGet(t, aliceToken, "/repos/"+repo+"/commits/"+sha+"/checks", nil, &got)
				return got
			}
			wantCarried := r2
			if tt.ff {
				wantCarried = ""
			}
			for _, sha := range []string{top, lower} {
				got := read(sha)
				if got.State != "success" || len(got.Required) != 1 || got.Required[0].Name != "test" || got.Required[0].State != "passing" {
					t.Fatalf("checks on %s = %+v; want test passing", sha, got)
				}
				want := wantCarried
				if tt.ff && sha == lower {
					// A lower review's commit in a fast-forward batch is its
					// own reviewed tip, but the batch check ran on the top.
					want = r2
				}
				if got.Required[0].CarriedFrom != want {
					t.Fatalf("checks on %s carried from %q; want %q", sha, got.Required[0].CarriedFrom, want)
				}
			}

			for _, want := range []struct{ id, from, review string }{{"R1", r2, "R2"}, {"R2", "", ""}} {
				var got landedReviewChecks
				apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+want.id, nil, &got)
				c := got.Checks
				if got.Status != "landed" || c.State != "success" || len(c.Required) != 1 || c.Required[0].Name != "test" || c.Required[0].State != "passing" ||
					c.Required[0].CarriedFrom != want.from || c.Required[0].CarriedReview != want.review {
					t.Fatalf("%s's checks = %+v; want test passing, carried from %q of %q", want.id, got, want.from, want.review)
				}
			}

			// push(p) asks for test on the landed commit; its failure is
			// that commit's own requested row and leaves the carried
			// verdict alone.
			pushReq := waitDelivery(t, mu, deliveries, func(d plannerDelivery) bool {
				return d.Event == "checks" && d.Target.Kind == "push" && d.Target.SHA == top
			})
			if status, body := apiCallRaw(t, "POST", conn.FetchToken, "/repos/"+repo+"/commits/"+top+"/checks",
				map[string]string{"request": pushReq.Request, "name": "test", "outcome": "fail"}); status != 201 {
				t.Fatalf("push(p) fail on the landed commit = %d %s", status, body)
			}
			got := read(top)
			if len(got.Required) != 1 || got.Required[0].State != "passing" || got.Required[0].CarriedFrom != wantCarried {
				t.Fatalf("after push(p) failed, required = %+v; want the land's pass carried from %q", got.Required, wantCarried)
			}
			ownFail := false
			for _, r := range got.Requested {
				if r.Target == "push" && r.Name == "test" && r.State == "done" && r.Outcome == "fail" {
					ownFail = true
				}
			}
			if !ownFail {
				t.Fatalf("requested = %+v; want push(p)'s failing test", got.Requested)
			}
		})
	}
}
