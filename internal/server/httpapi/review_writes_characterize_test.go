package httpapi

import (
	"context"
	"encoding/json"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The review writes (comments, replies, resolves, LGTMs, re-review
// requests, retitles, reviewers, stack descriptions, review create) are
// pinned here end to end before they move behind gitserver.Reviews: every
// response the CLI and the web UI parse, every live event with its topics,
// in order, the ops each write leaves as the store reads them back, and the
// review records and descriptions. The scenarios must match
// testdata/review_writes.json byte for byte after normalizing SHAs, ULIDs
// and timestamps. Regenerate with -update only for an intended change.

// newWriteRepo is newCharRepo with a third writer, eve, who neither
// authored the seeded stack nor owns the repo.
func newWriteRepo(t *testing.T) (*charRepo, users.User) {
	t.Helper()
	alice, bob, eve := aliceUser(), bobUser(), eveUser()
	sqlDB := dbtest.Open(t)
	st := users.NewSQLiteStore(sqlDB)
	for _, u := range []users.User{alice, bob, eve} {
		if err := st.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}, "legacy-test-token", st,
		registry.NewSQLiteStore(sqlDB), sess, seedDevicesForUsers(t, []users.User{alice, bob, eve}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	mustAddRepoWriter(t, srv, "alice", "demo", eve.ULID)
	c := &charRepo{ts: ts, srv: srv, alice: alice, bob: bob, db: sqlDB,
		bare: registeredBare(t, srv, "alice", "demo")}
	srv.bus.SetForward(func(ev events.Event, topics []string) {
		var payload any
		_ = json.Unmarshal(ev.Payload, &payload)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.events = append(c.events, map[string]any{"name": ev.Name, "payload": payload, "topics": topics})
	})
	return c, eve
}

// do sends method path (under /api/v1/repos/alice/demo/) with body as the
// user whose token is tok, records the exchange and returns the parsed
// response body.
func (c *charRepo) do(t *testing.T, tok, method, path, body string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(method, c.ts.URL+"/api/v1/repos/alice/demo/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = string(raw)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out = append(c.out, map[string]any{"request": method + " " + path + " " + body, "status": res.StatusCode, "body": parsed})
	m, _ := parsed.(map[string]any)
	return m
}

// ops records every review's ops as the store reads them back: for each
// review with any, each author's ops in order. On Postgres an op is a jsonb
// row, which keeps neither key order nor spacing, so ops are compared by
// their fields.
func (c *charRepo) ops(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	h := storetest.MustOpen(t, c.bare)
	ids, err := h.ListReviewIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ids, func(a, b string) int {
		x, _ := strconv.Atoi(strings.TrimPrefix(a, "R"))
		y, _ := strconv.Atoi(strings.TrimPrefix(b, "R"))
		return x - y
	})
	var all []map[string]any
	for _, id := range ids {
		authors, err := h.ReviewOps(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var logs []map[string]any
		for _, a := range authors {
			var list []any
			for _, op := range a.Ops {
				var fields any
				if err := json.Unmarshal(op, &fields); err != nil {
					t.Fatal(err)
				}
				list = append(list, fields)
			}
			logs = append(logs, map[string]any{"author": a.AuthorULID, "ops": list})
		}
		if len(logs) > 0 {
			all = append(all, map[string]any{"review": id, "authors": logs})
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out = append(c.out, map[string]any{"ops": all})
}

// records records every review record and the feat stack description.
func (c *charRepo) records(t *testing.T) {
	t.Helper()
	all, err := storetest.ListReviews(context.Background(), c.bare, store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	desc := any(nil)
	if d, _, err := storetest.LoadBranchDescription(context.Background(), c.bare, "feat"); err == nil {
		desc = map[string]any{"description": d.Description, "updated_by": d.UpdatedBy, "updated_at": d.UpdatedAt}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out = append(c.out, map[string]any{"reviews": all, "description": desc})
}

func newOpULID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// comment is a submit body opening a review-wide thread with id cid.
func comment(cid, body string) string {
	return `{"ops":[{"op":"comment_created","comment_id":"` + cid + `","body":"` + body + `","anchor":{"kind":"change"}}]}`
}

func TestCharacterizeReviewWrites(t *testing.T) {
	t.Parallel()
	results := characterizeReviewWrites(t)
	// The scenarios run in parallel; the cleanup runs once they all have.
	t.Cleanup(func() {
		if t.Failed() {
			t.Fatal("the scenarios did not all finish; nothing to compare or write")
		}
		checkGolden(t, "review_writes.json", results, func(want, got []byte) bool { return string(want) == string(got) })
	})
}

// characterizeReviewWrites starts every scenario, each a parallel subtest
// of t, and returns the map each one's result lands in by name once it
// finishes.
func characterizeReviewWrites(t *testing.T) (results map[string]any) {
	results = map[string]any{}
	var mu sync.Mutex
	finish := func(t *testing.T, name string, c *charRepo) {
		c.ops(t)
		c.records(t)
		r := c.result(t)
		mu.Lock()
		defer mu.Unlock()
		results[name] = r
	}
	run := func(name string, f func(t *testing.T, c *charRepo, eve users.User)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, eve := newWriteRepo(t)
			f(t, c, eve)
			finish(t, name, c)
		})
	}
	// counted runs act after setup, as one scenario.
	counted := func(name string, setup, act func(t *testing.T, c *charRepo, eve users.User)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, eve := newWriteRepo(t)
			setup(t, c, eve)
			act(t, c, eve)
			finish(t, name, c)
		})
	}
	aliceT, bobT, eveT := aliceToken, bobToken, eveToken
	stack := func(t *testing.T, c *charRepo, _ users.User) { c.charStack(t, c.bob.ULID, 2, "") }

	// ---- submit ----
	counted("submit/comment", stack, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(newOpULID(t), "first"))
	})
	counted("submit/lgtm_verdict", stack, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[],"verdict":"lgtm"}`)
	})
	run("submit/mixed", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		cid, cid2 := newOpULID(t), newOpULID(t)
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(cid, "thread one"))
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(cid2, "thread two"))
		// Reply, edit, delete, resolve and unresolve ops, a resolves list
		// and a verdict, in one bundle.
		c.do(t, bobT, "POST", "reviews/R1/submit", `{"view_patchset":1,"verdict":"lgtm","resolves":["`+cid+`"],"ops":[`+
			`{"op":"comment_created","parent_id":"`+cid+`","body":"reply","anchor":{"kind":"change"}},`+
			`{"op":"thread_unresolved","thread_id":"`+cid2+`"},`+
			`{"op":"thread_resolved","thread_id":"`+cid2+`"},`+
			`{"op":"lgtm_given","patchset":1},`+
			`{"op":"lgtm_withdrawn"}`+`]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[`+
			`{"op":"comment_edited","comment_id":"`+cid+`","body":"thread one, edited"},`+
			`{"op":"comment_deleted","comment_id":"`+cid2+`"}]}`)
		c.do(t, bobT, "POST", "reviews/R2/submit", `{"ops":[{"op":"request_re_review","addressee":"`+c.alice.ULID+`"}]}`)
	})
	run("submit/client_op_ids", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		// The submit endpoint has never checked op id uniqueness: a retried
		// bundle carrying the same op ids is appended again.
		opID := newOpULID(t)
		body := `{"ops":[{"op":"comment_created","op_id":"` + opID + `","body":"once","anchor":{"kind":"change"},"client_kind":"agent","tool_name":"claude-code"}]}`
		c.do(t, aliceT, "POST", "reviews/R1/submit", body)
		c.do(t, aliceT, "POST", "reviews/R1/submit", body)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"comment_created","op_id":"`+opID+`","body":"a","anchor":{"kind":"change"}},{"op":"comment_created","op_id":"`+opID+`","body":"b","anchor":{"kind":"change"}}]}`)
	})
	run("submit/refusals", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"bogus"}]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"comment_created","body":"","anchor":{"kind":"change"}}]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"comment_created","body":"x","anchor":{"kind":"nope"}}]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"comment_created","op_id":"bad","body":"x","anchor":{"kind":"change"}}]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"ops":[{"op":"lgtm_given"}]}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm","bogus":1}`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `not json`)
		c.do(t, aliceT, "POST", "reviews/R9/submit", comment(newOpULID(t), "x"))
		c.do(t, aliceT, "POST", "reviews/x9/submit", comment(newOpULID(t), "x"))
	})
	run("submit/owners_file_lgtm", func(t *testing.T, c *charRepo, eve users.User) {
		base, _ := c.charStack(t, c.bob.ULID, 0, "")
		tip := commitGitstackFile(t, c.bare, base, "policy.toml", "[approvals]\nmin_lgtms = 0\n")
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo, r.AuthorULID = "alice/demo", c.bob.ULID
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		mustUpdateRef(t, c.bare, "refs/heads/feat", tip)
		writeServerManifest(t, c.bare, &manifest.Manifest{Branch: "feat", BranchTip: tip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
		// A writer's LGTM (verdict or op) is refused before any op is
		// validated; a comment is not an LGTM; the owner's LGTM lands.
		c.do(t, eveT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
		c.do(t, eveT, "POST", "reviews/R1/submit", `{"ops":[{"op":"lgtm_given","patchset":1},{"op":"bogus"}]}`)
		c.do(t, eveT, "POST", "reviews/R1/submit", comment(newOpULID(t), "comment only"))
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
	})

	// ---- threads ----
	counted("threads/reply", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment("01K00000000000000000000001", "root"))
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "threads/01K00000000000000000000001/reply?review_id=R1", `{"body":"on it"}`)
	})
	counted("threads/resolve", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment("01K00000000000000000000001", "root"))
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "threads/01K00000000000000000000001/resolve?review_id=R1", ``)
	})
	run("threads/flow", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		root := "01K00000000000000000000001"
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(root, "root"))
		reply := c.do(t, bobT, "POST", "threads/"+root+"/reply?review_id=R1",
			`{"body":"anchored","anchor":{"kind":"change"}}`)
		_ = reply
		c.do(t, aliceT, "POST", "threads/"+root+"/resolve?review_id=R1", ``)
		c.do(t, bobT, "POST", "threads/"+root+"/unresolve?review_id=R1", ``)
		c.do(t, eveT, "POST", "threads/"+root+"/resolve?review_id=R1", ``)
		c.do(t, eveT, "POST", "threads/"+root+"/reply?review_id=R1", `{"body":"me too"}`)
		// The reply's id, found in the op log, is not a thread root.
		c.do(t, bobT, "POST", "threads/01K00000000000000000000009/reply?review_id=R1", `{"body":"x"}`)
		c.do(t, bobT, "POST", "threads/01K00000000000000000000009/resolve?review_id=R1", ``)
		c.do(t, bobT, "POST", "threads/bogus/reply?review_id=R1", `{"body":"x"}`)
		c.do(t, bobT, "POST", "threads/"+root+"/reply", `{"body":"x"}`)
		c.do(t, bobT, "POST", "threads/"+root+"/reply?review_id=R1", `not json`)
		c.do(t, bobT, "POST", "threads/"+root+"/reply?review_id=R1", `{"body":""}`)
		c.do(t, bobT, "POST", "threads/"+root+"/reply?review_id=R9", `{"body":"x"}`)
	})
	run("threads/reply_to_reply", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		root, child := "01K00000000000000000000001", "01K00000000000000000000002"
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(root, "root"))
		c.do(t, bobT, "POST", "reviews/R1/submit", `{"ops":[{"op":"comment_created","comment_id":"`+child+`","parent_id":"`+root+`","body":"child","anchor":{"kind":"change"}}]}`)
		c.do(t, aliceT, "POST", "threads/"+child+"/reply?review_id=R1", `{"body":"x"}`)
		c.do(t, aliceT, "POST", "threads/"+child+"/resolve?review_id=R1", ``)
		c.do(t, aliceT, "POST", "threads/"+child+"/unresolve?review_id=R1", ``)
	})

	// ---- comments ----
	counted("comments/edit", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment("01K00000000000000000000001", "root"))
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, aliceT, "POST", "comments/01K00000000000000000000001/edit?review_id=R1", `{"body":"edited"}`)
	})
	run("comments/flow", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		root := "01K00000000000000000000001"
		c.do(t, aliceT, "POST", "reviews/R1/submit", comment(root, "root"))
		c.do(t, bobT, "POST", "comments/"+root+"/edit?review_id=R1", `{"body":"hijack"}`)
		c.do(t, bobT, "POST", "comments/"+root+"/delete?review_id=R1", ``)
		c.do(t, aliceT, "POST", "comments/"+root+"/edit?review_id=R1", `{"body":""}`)
		c.do(t, aliceT, "POST", "comments/"+root+"/edit?review_id=R1", `nope`)
		c.do(t, aliceT, "POST", "comments/bogus/edit?review_id=R1", `{"body":"x"}`)
		c.do(t, aliceT, "POST", "comments/"+root+"/edit", `{"body":"x"}`)
		c.do(t, aliceT, "POST", "comments/"+root+"/edit?review_id=R1", `{"body":"edited once"}`)
		c.do(t, aliceT, "POST", "comments/"+root+"/delete?review_id=R1", ``)
		c.do(t, aliceT, "POST", "comments/"+root+"/delete?review_id=R1", ``)
		c.do(t, aliceT, "POST", "comments/"+root+"/delete?review_id=R9", ``)
	})

	// ---- lgtms ----
	counted("lgtms/withdraw", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, aliceT, "POST", "lgtms/withdraw", `{"repo":"alice/demo","review_id":"R1"}`)
	})
	run("lgtms/withdraw_refusals", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "lgtms/withdraw", `{"review_id":"R1"}`)
		c.do(t, aliceT, "POST", "lgtms/withdraw", `{"review_id":"nope"}`)
		c.do(t, aliceT, "POST", "lgtms/withdraw", `{`)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
		c.do(t, aliceT, "POST", "lgtms/withdraw", `{"review_id":"R1"}`)
	})
	counted("lgtms/re_review", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R1","addressee":"`+c.alice.ULID+`","message":"look again"}`)
	})
	run("lgtms/re_review_flow", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, aliceT, "POST", "reviews/R1/submit", `{"verdict":"lgtm"}`)
		c.do(t, aliceT, "POST", "lgtms/request_re_review", `{"review_id":"R1"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R1","addressee":"`+eve.ULID+`"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R1","addressee":"not-a-ulid"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R1","message":"`+strings.Repeat("m", 70000)+`"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R9"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"zz"}`)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `[`)
	})

	// A request with no addressee asks every reviewer (its own scenario:
	// two requests in one second list in no fixed order).
	run("lgtms/re_review_anyone", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, bobT, "POST", "lgtms/request_re_review", `{"review_id":"R1"}`)
	})

	// ---- record edits ----
	counted("retitle", stack, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "reviews/R1/retitle", `{"new_title":"better title"}`)
	})
	run("retitle/refusals", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, bobT, "POST", "reviews/R1/retitle", `{"new_title":""}`)
		c.do(t, bobT, "POST", "reviews/R1/retitle", `{`)
		c.do(t, bobT, "POST", "reviews/R9/retitle", `{"new_title":"x"}`)
		c.do(t, bobT, "POST", "reviews/z1/retitle", `{"new_title":"x"}`)
	})
	counted("reviewers/add", stack, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"eve"}`)
	})
	run("reviewers/flow", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"eve"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"eve"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"EVE"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"`+eve.ULID+`"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"bob"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":"ghost"}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{"reviewer_ulid":""}`)
		c.do(t, bobT, "POST", "reviews/R1/reviewers", `{`)
		c.do(t, bobT, "POST", "reviews/R9/reviewers", `{"reviewer_ulid":"eve"}`)
		c.records(t)
		// Removing a user drops every spelling of them.
		c.do(t, aliceT, "DELETE", "reviews/R1/reviewers/"+eve.ULID, ``)
		c.records(t)
		c.do(t, aliceT, "DELETE", "reviews/R1/reviewers/Bob", ``)
		c.do(t, aliceT, "DELETE", "reviews/R1/reviewers/ghost", ``)
		c.do(t, aliceT, "DELETE", "reviews/R1/reviewers/nobody", ``)
		c.do(t, aliceT, "DELETE", "reviews/R9/reviewers/eve", ``)
		c.do(t, bobT, "DELETE", "reviews/R1/reviewers/eve", ``)
	})

	// ---- stack description ----
	counted("description/set", stack, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "branches/feat/description", `{"description":"  why this stack  "}`)
	})
	run("description/flow", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
		c.do(t, bobT, "POST", "branches/feat/description", `{"description":"first"}`)
		c.records(t)
		c.do(t, eveT, "POST", "branches/feat/description", `{"description":"second"}`)
		c.records(t)
		c.do(t, bobT, "POST", "branches/feat/description", `{"description":"   "}`)
		c.records(t)
		c.do(t, bobT, "POST", "branches/feat/description", `{"description":""}`)
		c.do(t, bobT, "POST", "branches/nope/description", `{"description":"x"}`)
		c.do(t, bobT, "POST", "branches/feat/description", `{"description":"`+strings.Repeat("d", store.MaxDescriptionBytes+1)+`"}`)
		c.do(t, bobT, "POST", "branches/feat/description", `{`)
	})

	// ---- API review create ----
	counted("create", func(t *testing.T, c *charRepo, eve users.User) {
		stack(t, c, eve)
	}, func(t *testing.T, c *charRepo, _ users.User) {
		c.do(t, bobT, "POST", "reviews", `{"branch":"feat","title":"third"}`)
	})
	run("create/flow", func(t *testing.T, c *charRepo, eve users.User) {
		base, _ := c.charStack(t, c.bob.ULID, 2, "")
		mustUpdateRef(t, c.bare, "refs/heads/release/1.x", commitFile(t, c.bare, base, "rel.txt", "rel\n"))
		mustUpdateRef(t, c.bare, "refs/heads/solo", commitFile(t, c.bare, base, "solo.txt", "solo\n"))
		mustUpdateRef(t, c.bare, "refs/heads/solo2", commitFile(t, c.bare, base, "solo2.txt", "solo2\n"))
		c.do(t, bobT, "POST", "reviews", `{"branch":"feat","title":"merged","merge_kind":"merge"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"feat","title":"third","merge_kind":"rebase"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"feat","title":"x","base":"release/1.x"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"feat","title":"x","base":"main"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"solo","title":"based","base":"release/1.x"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"solo","title":"again"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"other","title":"x","base":"nope"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"solo2","title":"x","base":"nope"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"main","title":"x","base":"feat"}`)
		c.do(t, bobT, "POST", "reviews", `{"branch":"nope","title":"x"}`)
		c.do(t, bobT, "POST", "reviews", `{"title":"x"}`)
		c.do(t, bobT, "POST", "reviews", `{`)
	})

	return results
}

// checkGitCounts compares per-scenario git process counts against the
// golden as upper bounds, or rewrites it under -update.
func checkGitCounts(t *testing.T, name string, counts map[string]int) {
	t.Helper()
	checkGolden(t, name, counts, func(want, got []byte) bool {
		var w, g map[string]int
		if json.Unmarshal(want, &w) != nil || json.Unmarshal(got, &g) != nil {
			return false
		}
		ok := len(w) == len(g)
		for k, n := range g {
			if n > w[k] {
				t.Errorf("%s: %d git processes, more than the %d pinned", k, n, w[k])
				ok = false
			}
		}
		return ok
	})
}
