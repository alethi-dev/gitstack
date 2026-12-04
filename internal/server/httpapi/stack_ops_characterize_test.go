package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The stack operations (land, abandon, rebase, split, fold, reorder) are
// pinned here end to end before they move behind gitserver.Stacks: every
// response body and status the CLI and the web UI parse, every live event
// with its topics, in order, and (testdata/stack_ops_git.json) how many git
// processes each land costs. Responses and events must match byte for byte
// after normalizing SHAs, ULIDs and timestamps; git counts are upper bounds.
// Regenerate with -update only for an intended change.

// charRepo is one scenario's server and repo.
type charRepo struct {
	ts    *httptest.Server
	srv   *Server
	bare  string
	alice users.User
	bob   users.User
	db    *sql.DB

	mu     sync.Mutex
	events []map[string]any
	out    []map[string]any
}

func newCharRepo(t *testing.T) *charRepo {
	t.Helper()
	alice, bob := aliceUser(), bobUser()
	sqlDB := dbtest.Open(t)
	st := users.NewSQLiteStore(sqlDB)
	for _, u := range []users.User{alice, bob} {
		if err := st.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}, "legacy-test-token", st,
		registry.NewSQLiteStore(sqlDB), sess, seedDevicesForUsers(t, []users.User{alice, bob}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	c := &charRepo{ts: ts, srv: srv, alice: alice, bob: bob, db: sqlDB,
		bare: registeredBare(t, srv, "alice", "demo")}
	srv.bus.SetForward(func(ev events.Event, topics []string) {
		var payload any
		_ = json.Unmarshal(ev.Payload, &payload)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.events = append(c.events, map[string]any{"name": ev.Name, "payload": payload, "topics": topics})
	})
	return c
}

// post sends body to path (under /api/v1/repos/alice/demo/) as the user
// whose token is tok and records the exchange.
func (c *charRepo) post(t *testing.T, tok, path, body string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", c.ts.URL+"/api/v1/repos/alice/demo/"+path, strings.NewReader(body))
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
	c.out = append(c.out, map[string]any{"request": "POST " + path + " " + body, "status": res.StatusCode, "body": parsed})
	return res.StatusCode
}

// result is the scenario's exchanges and events, normalized.
func (c *charRepo) result(t *testing.T) any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, err := json.Marshal(map[string]any{"exchanges": c.out, "events": c.events})
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal([]byte(normalizeIDs(string(raw))), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

var (
	charSHA  = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	charULID = regexp.MustCompile(`\b[0-9A-HJKMNP-TV-Z]{26}\b`)
	charTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

// normalizeIDs replaces SHAs and ULIDs with stable names in order of first
// appearance, and timestamps with a placeholder.
func normalizeIDs(s string) string {
	s = charTime.ReplaceAllString(s, "<time>")
	for _, re := range []struct {
		re     *regexp.Regexp
		prefix string
	}{{charSHA, "sha"}, {charULID, "ulid"}} {
		names := map[string]string{}
		s = re.re.ReplaceAllStringFunc(s, func(m string) string {
			if n, ok := names[m]; ok {
				return n
			}
			n := fmt.Sprintf("<%s%d>", re.prefix, len(names)+1)
			names[m] = n
			return n
		})
	}
	return s
}

// charStack seeds main and an n-review stack on feat authored by author,
// each review adding its own file, with the manifest and branch ref in
// step. policy, when set, is .gitstack/policy.toml on main. It returns
// main and the review tips.
func (c *charRepo) charStack(t *testing.T, author string, n int, policy string) (string, []string) {
	t.Helper()
	base := commitFile(t, c.bare, "", "m.txt", "m\n")
	if policy != "" {
		base = commitGitstackFile(t, c.bare, base, "policy.toml", policy)
	}
	mustUpdateRef(t, c.bare, "refs/heads/main", base)
	var tips []string
	var rows []manifest.ManifestRow
	parent := base
	for i := 1; i <= n; i++ {
		id := "R" + strconv.Itoa(i)
		tip := commitFile(t, c.bare, parent, "f"+strconv.Itoa(i)+".txt", "v"+strconv.Itoa(i)+"\n")
		r := openReviewWithPatchsetTree(t, c.bare, id, "feat", i, parent, tip)
		r.Repo = "alice/demo"
		r.AuthorULID = author
		r.Title = "review " + id
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, manifest.ManifestRow{ReviewID: id, TipSHA: tip})
		tips = append(tips, tip)
		parent = tip
	}
	mustUpdateRef(t, c.bare, "refs/heads/feat", parent)
	writeServerManifest(t, c.bare, &manifest.Manifest{Branch: "feat", BranchTip: parent, Reviews: rows})
	return base, tips
}

// state records the repo's review records and branch tips, for scenarios
// whose outcome is not in a response (automerge).
func (c *charRepo) state(t *testing.T) {
	t.Helper()
	all, err := storetest.ListReviews(context.Background(), c.bare, store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var revs []map[string]any
	for _, r := range all {
		revs = append(revs, map[string]any{"id": r.ReviewID, "status": r.Status, "position": r.PositionInStack,
			"patchsets": len(r.Patchsets), "needs_rebase": r.NeedsRebase, "landed_by": r.LandedByULID})
	}
	heads := map[string]string{}
	for _, b := range []string{"main", "feat"} {
		if sha, err := newGitCmd(c.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+b).Output(); err == nil {
			heads[b] = strings.TrimSpace(string(sha))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out = append(c.out, map[string]any{"reviews": revs, "heads": heads})
}

func (c *charRepo) mutate(t *testing.T, id string, f func(*store.Review)) {
	t.Helper()
	if err := storetest.Mutate(context.Background(), c.bare, id, func(r *store.Review) error { f(r); return nil }); err != nil {
		t.Fatal(err)
	}
}

// charChecks is a githubinbound.Store that answers only check reads.
type charChecks struct {
	githubinbound.Store
	checks map[string][]githubinbound.Check
}

func (f charChecks) ChecksForCommits(_ context.Context, _, _ string, shas []string) (map[string][]githubinbound.Check, error) {
	out := map[string][]githubinbound.Check{}
	for _, s := range shas {
		if cs, ok := f.checks[s]; ok {
			out[s] = cs
		}
	}
	return out, nil
}

const checksPolicy = "[checks]\nenabled = true\nrequired = [\"build\"]\n"

// TestCharacterizeStackOps cannot be parallel: its counted scenarios put
// a git wrapper on PATH (repolocktest.CountGit). Its other scenarios run in
// parallel with each other, after the counted ones (a parallel subtest
// waits for its parent's function to return), so the goldens are checked
// once every scenario is done, in a cleanup.
func TestCharacterizeStackOps(t *testing.T) {
	var mu sync.Mutex
	results := map[string]any{}
	gitCounts := map[string]int{}
	record := func(name string, v any) {
		mu.Lock()
		defer mu.Unlock()
		results[name] = v
	}
	run := func(name string, f func(t *testing.T, c *charRepo)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCharRepo(t)
			f(t, c)
			record(name, c.result(t))
		})
	}
	// counted runs act with a git process counter over the scenario's repo,
	// where the git side runs its git (its cache, on the core); only the
	// requests act makes after arming it are counted. A land's rebase in a
	// scratch worktree names neither on its command line, so it is not
	// counted, as it was not on the volume.
	counted := func(name string, setup func(t *testing.T, c *charRepo), act func(t *testing.T, c *charRepo)) {
		t.Run(name, func(t *testing.T) {
			c := newCharRepo(t)
			setup(t, c)
			rec, ok := c.srv.repos.Get(context.Background(), "alice", "demo")
			if !ok {
				t.Fatal("alice/demo is not registered")
			}
			count := repolocktest.CountGit(t, repolock.Repo{ID: rec.ID, Bare: c.bare})
			count()
			act(t, c)
			gitCounts[name] = len(count())
			record(name, c.result(t))
		})
	}
	t.Cleanup(func() { checkStackOpsGoldens(t, results, gitCounts) })
	aliceT, bobT := aliceToken, bobToken

	// ---- land ----
	counted("land/owner_mid_stack", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "")
	}, func(t *testing.T, c *charRepo) {
		c.post(t, aliceT, "reviews/R2/land", `{}`)
	})
	counted("land/stack_whole", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "")
	}, func(t *testing.T, c *charRepo) {
		c.post(t, aliceT, "reviews/land_stack", `{"branch":"feat"}`)
	})
	counted("land/writer_approved", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "[approvals]\nmin_lgtms = 1\n")
		seedLGTM(t, c.bare, "R1", c.alice.ULID)
		seedLGTM(t, c.bare, "R2", c.alice.ULID)
	}, func(t *testing.T, c *charRepo) {
		c.post(t, bobT, "reviews/R2/land", `{"message":"ship it"}`)
	})
	counted("land/no_lgtm", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "[approvals]\nmin_lgtms = 1\n")
	}, func(t *testing.T, c *charRepo) {
		c.post(t, bobT, "reviews/R3/land", `{}`)
	})
	counted("land/no_lgtm_upper", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "[approvals]\nmin_lgtms = 1\n")
		seedLGTM(t, c.bare, "R1", c.alice.ULID)
	}, func(t *testing.T, c *charRepo) {
		c.post(t, bobT, "reviews/R3/land", `{}`)
	})
	run("land/reviewers_pending", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 1, "[approvals]\nrequire_requested_reviewers = true\n")
		c.mutate(t, "R1", func(r *store.Review) { r.ReviewerULIDs = []string{"alice"} })
		c.post(t, bobT, "reviews/R1/land", `{}`)
	})
	counted("land/owners_approval_required", func(t *testing.T, c *charRepo) {
		base, _ := c.charStack(t, c.bob.ULID, 0, "")
		tip := commitGitstackFile(t, c.bare, base, "checks.toml", "enabled = false\n")
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo, r.AuthorULID = "alice/demo", c.bob.ULID
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		mustUpdateRef(t, c.bare, "refs/heads/feat", tip)
		writeServerManifest(t, c.bare, &manifest.Manifest{Branch: "feat", BranchTip: tip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	}, func(t *testing.T, c *charRepo) {
		c.post(t, bobT, "reviews/R1/land", `{}`)
	})
	run("land/policy_invalid", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 1, "bogus = 1\n")
		c.post(t, bobT, "reviews/R1/land", `{}`)
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	run("land/writer_not_author", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.alice.ULID, 1, "")
		c.post(t, bobT, "reviews/R1/land", `{}`)
	})
	counted("land/checks_missing_no_ingest", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, checksPolicy)
	}, func(t *testing.T, c *charRepo) {
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	run("land/checks_states", func(t *testing.T, c *charRepo) {
		_, tips := c.charStack(t, c.bob.ULID, 3, checksPolicy)
		c.setGHChecks(charChecks{checks: map[string][]githubinbound.Check{
			tips[0]: {{CheckName: "build", Status: "completed", Conclusion: "failure"}},
			tips[1]: {{CheckName: "build", Status: "in_progress"}},
			tips[2]: {{CheckName: "build", Status: "completed", Conclusion: "success"}},
		}})
		c.post(t, aliceT, "reviews/R1/land", `{}`)
		c.post(t, aliceT, "reviews/R2/land", `{}`)
		c.setGHChecks(charChecks{checks: map[string][]githubinbound.Check{
			tips[2]: {{CheckName: "build", Status: "completed", Conclusion: "success"}},
		}})
		c.post(t, aliceT, "reviews/R1/land", `{}`)
		c.post(t, bobT, "reviews/R1/land", `{"skip_checks":true}`)
		c.post(t, aliceT, "reviews/R1/land", `{"skip_checks":true}`)
	})
	run("land/checks_mirror_stale", func(t *testing.T, c *charRepo) {
		_, tips := c.charStack(t, c.bob.ULID, 2, checksPolicy)
		installTestMirror(t, c.srv, "alice", "demo")
		c.setGHChecks(charChecks{checks: map[string][]githubinbound.Check{}})
		_ = tips
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	run("land/mirrored", func(t *testing.T, c *charRepo) {
		base, tips := c.charStack(t, c.bob.ULID, 2, "")
		target, _ := installTestMirror(t, c.srv, "alice", "demo")
		seedMirrorTarget(t, c.bare, target, "refs/heads/main", base)
		seedMirrorTarget(t, c.bare, target, "refs/heads/feat", tips[1])
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	counted("land/upper_conflict", func(t *testing.T, c *charRepo) {
		base := commitFile(t, c.bare, "", "shared.txt", "orig\n")
		mustUpdateRef(t, c.bare, "refs/heads/main", base)
		seedConflictingUpper(t, c.bare, base)
		for _, id := range []string{"R1", "R2"} {
			c.mutate(t, id, func(r *store.Review) { r.Repo = "alice/demo" })
		}
	}, func(t *testing.T, c *charRepo) {
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	counted("land/behind_base_conflict", func(t *testing.T, c *charRepo) {
		base := commitFile(t, c.bare, "", "shared.txt", "orig\n")
		tip := commitFile(t, c.bare, base, "shared.txt", "FEAT\n")
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo = "alice/demo"
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		mustUpdateRef(t, c.bare, "refs/heads/main", commitFile(t, c.bare, base, "shared.txt", "MAIN\n"))
	}, func(t *testing.T, c *charRepo) {
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	run("land/behind_base_kinds", func(t *testing.T, c *charRepo) {
		base, _ := c.charStack(t, c.bob.ULID, 1, "")
		mustUpdateRef(t, c.bare, "refs/heads/main", commitFile(t, c.bare, base, "other.txt", "o\n"))
		c.post(t, aliceT, "reviews/R1/land", `{"merge_kind":"merge"}`)
		c.post(t, aliceT, "reviews/R1/land", `{"merge_kind":"octopus"}`)
		c.post(t, aliceT, "reviews/R1/land", `{"merge_kind":"rebase"}`)
	})
	run("land/refusals", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "")
		c.mutate(t, "R1", func(r *store.Review) { r.NeedsRebase = true })
		c.post(t, aliceT, "reviews/R2/land", `{}`)
		c.post(t, aliceT, "reviews/R9/land", `{}`)
		c.post(t, aliceT, "reviews/bogus/land", `{}`)
		c.post(t, aliceT, "reviews/land_stack", `{"branch":"nothing"}`)
		c.post(t, aliceT, "reviews/land_stack", `{"branch":""}`)
		c.post(t, aliceT, "reviews/land_stack", `not json`)
		c.mutate(t, "R1", func(r *store.Review) { r.NeedsRebase = false; r.Status = store.StatusAbandoned })
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})
	run("land/not_in_stack", func(t *testing.T, c *charRepo) {
		_, tips := c.charStack(t, c.bob.ULID, 1, "")
		r := openReviewWithPatchsetTree(t, c.bare, "R5", "feat", 2, tips[0], tips[0])
		r.Repo = "alice/demo"
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		c.post(t, aliceT, "reviews/R5/land", `{}`)
	})
	run("land/bad_base", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 1, "")
		c.mutate(t, "R1", func(r *store.Review) { r.BaseBranch = "feat" })
		c.post(t, aliceT, "reviews/R1/land", `{}`)
	})

	// ---- abandon ----
	run("abandon/top", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "")
		c.post(t, bobT, "reviews/R2/abandon", `{"reason":"scrap top"}`)
	})
	run("abandon/non_top", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "")
		seedLGTM(t, c.bare, "R2", c.alice.ULID)
		c.post(t, bobT, "reviews/R1/abandon", `{"reason":"absorb"}`)
	})
	run("abandon/only", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 1, "")
		c.post(t, bobT, "reviews/R1/abandon", `{}`)
	})
	run("abandon/refusals", func(t *testing.T, c *charRepo) {
		_, tips := c.charStack(t, c.alice.ULID, 2, "")
		c.post(t, bobT, "reviews/R1/abandon", `{}`)
		c.post(t, aliceT, "reviews/R9/abandon", `{}`)
		c.post(t, aliceT, "reviews/x9/abandon", `{}`)
		mustUpdateRef(t, c.bare, "refs/heads/feat", commitFile(t, c.bare, tips[1], "x.txt", "x\n"))
		c.post(t, aliceT, "reviews/R2/abandon", `{}`)
		c.mutate(t, "R1", func(r *store.Review) { r.Status = store.StatusLanded })
		c.post(t, aliceT, "reviews/R1/abandon", `{}`)
	})

	// ---- rebase ----
	run("rebase/onto_moved_main", func(t *testing.T, c *charRepo) {
		base, _ := c.charStack(t, c.bob.ULID, 2, "")
		mustUpdateRef(t, c.bare, "refs/heads/main", commitFile(t, c.bare, base, "c.txt", "c\n"))
		c.post(t, bobT, "reviews/R1/rebase", `{"onto":"main"}`)
		c.post(t, bobT, "reviews/R2/rebase", `{"onto":"main"}`)
		c.post(t, bobT, "reviews/R2/rebase", `{"onto":"main"}`)
		c.mutate(t, "R2", func(r *store.Review) { r.NeedsRebase = true })
		c.post(t, bobT, "reviews/R2/rebase", `{"onto":"main"}`)
	})
	run("rebase/conflict", func(t *testing.T, c *charRepo) {
		base := commitFile(t, c.bare, "", "shared.txt", "orig\n")
		mustUpdateRef(t, c.bare, "refs/heads/main", base)
		tip := commitFile(t, c.bare, base, "shared.txt", "SIDE\n")
		mustUpdateRef(t, c.bare, "refs/heads/feat", tip)
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo = "alice/demo"
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		mustUpdateRef(t, c.bare, "refs/heads/main", commitFile(t, c.bare, base, "shared.txt", "MAIN\n"))
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"main"}`)
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"main"}`)
	})
	run("rebase/retarget", func(t *testing.T, c *charRepo) {
		base, tips := c.charStack(t, c.bob.ULID, 2, "")
		mustUpdateRef(t, c.bare, "refs/heads/release/1.x", commitFile(t, c.bare, base, "rel.txt", "rel\n"))
		c.post(t, aliceT, "reviews/R2/rebase", `{"onto":"release/1.x","retarget":true}`)
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"`+tips[0]+`","retarget":true}`)
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"feat","retarget":true}`)
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"release/1.x","retarget":true}`)
		c.post(t, aliceT, "reviews/R2/rebase", `{"onto":"release/1.x"}`)
	})
	run("rebase/retarget_conflict", func(t *testing.T, c *charRepo) {
		base := commitFile(t, c.bare, "", "shared.txt", "orig\n")
		mustUpdateRef(t, c.bare, "refs/heads/main", base)
		mustUpdateRef(t, c.bare, "refs/heads/release/1.x", commitFile(t, c.bare, base, "shared.txt", "REL\n"))
		tip := commitFile(t, c.bare, base, "shared.txt", "SIDE\n")
		mustUpdateRef(t, c.bare, "refs/heads/feat", tip)
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo = "alice/demo"
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		writeServerManifest(t, c.bare, &manifest.Manifest{Branch: "feat", BranchTip: tip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"release/1.x","retarget":true}`)
	})
	run("rebase/refusals", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "")
		c.post(t, aliceT, "reviews/R9/rebase", `{"onto":"main"}`)
		c.post(t, aliceT, "reviews/zz/rebase", `{"onto":"main"}`)
		c.mutate(t, "R2", func(r *store.Review) { r.Origin = "github-pr" })
		c.post(t, aliceT, "reviews/R2/rebase", `{"onto":"main"}`)
		c.mutate(t, "R2", func(r *store.Review) { r.Origin = ""; r.Status = store.StatusAbandoned })
		c.post(t, aliceT, "reviews/R2/rebase", `{"onto":"main"}`)
		c.post(t, aliceT, "reviews/R1/rebase", `{"onto":"-x"}`)
	})

	// ---- split, fold, reorder ----
	run("split", func(t *testing.T, c *charRepo) {
		base := commitFile(t, c.bare, "", "m.txt", "m\n")
		mustUpdateRef(t, c.bare, "refs/heads/main", base)
		c1 := commitFile(t, c.bare, base, "a.txt", "a\n")
		c2 := commitFile(t, c.bare, c1, "b.txt", "b\n")
		c3 := commitFile(t, c.bare, c2, "c.txt", "c\n")
		r1 := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, c2)
		r1.Repo, r1.AuthorULID = "alice/demo", c.bob.ULID
		r1.Patchsets[0].CommitSHAs = []string{c1, c2}
		r2 := openReviewWithPatchsetTree(t, c.bare, "R2", "feat", 2, c2, c3)
		r2.Repo, r2.AuthorULID = "alice/demo", c.bob.ULID
		r3 := &store.Review{ReviewID: "R3", Repo: "alice/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: 3, Status: store.StatusOpen, DefaultMergeKind: "squash", CreatedAt: "2026-05-17T10:00:00Z"}
		for _, r := range []*store.Review{r1, r2, r3} {
			if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
				t.Fatal(err)
			}
		}
		c.post(t, bobT, "reviews/R1/split", `{"at_commit_sha":"`+c2+`"}`)
		c.post(t, bobT, "reviews/R1/split", `{"at_commit_sha":"`+c3+`"}`)
		c.post(t, bobT, "reviews/R1/split", `{"at_commit_sha":""}`)
		c.post(t, bobT, "reviews/R1/split", `nope`)
		c.post(t, bobT, "reviews/R1/split", `{"at_commit_sha":"`+c1+`","new_merge_kind":"merge"}`)
		c.post(t, bobT, "reviews/R9/split", `{"at_commit_sha":"`+c1+`"}`)
		c.post(t, bobT, "reviews/R3/split", `{"at_commit_sha":"`+c1+`"}`)
		c.post(t, bobT, "reviews/R1/split", `{"at_commit_sha":"`+c1+`","new_title":"carved","new_merge_kind":"rebase"}`)
		c.mutate(t, "R2", func(r *store.Review) { r.Origin, r.OriginRef = "github-pr", "7" })
		c.post(t, bobT, "reviews/R2/split", `{"at_commit_sha":"`+c1+`"}`)
	})
	run("fold", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 4, "")
		c.mutate(t, "R2", func(r *store.Review) { r.PositionInStack = 5 })
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R1","upper_review_id":"R3"}`)
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R9","upper_review_id":"R3"}`)
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R1","upper_review_id":"R9"}`)
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R1"}`)
		c.post(t, bobT, "reviews/merge_adjacent", `{`)
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R1","upper_review_id":"R2","new_title":"both"}`)
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R3","upper_review_id":"R4"}`)
		other := openReviewWithPatchset("R6", "other", 1, "", fakeSHA("o"))
		other.Repo = "alice/demo"
		if _, err := storetest.SaveReview(context.Background(), c.bare, other, ""); err != nil {
			t.Fatal(err)
		}
		c.post(t, bobT, "reviews/merge_adjacent", `{"lower_review_id":"R6","upper_review_id":"R4"}`)
	})
	run("reorder", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 3, "")
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat","order":["R2","R1","R3"]}`)
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat","order":["R1","R9"]}`)
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat","order":["R1","nope"]}`)
		c.post(t, bobT, "reviews/reorder", `{"branch":"other","order":["R1"]}`)
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat"}`)
		c.post(t, bobT, "reviews/reorder", `[]`)
		c.mutate(t, "R3", func(r *store.Review) { r.PositionInStack = 1 })
		c.mutate(t, "R1", func(r *store.Review) { r.PositionInStack = 3 })
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat","order":["R1","R2","R3"]}`)
		c.mutate(t, "R1", func(r *store.Review) { r.Patchsets = nil })
		c.post(t, bobT, "reviews/reorder", `{"branch":"feat","order":["R1","R2"]}`)
	})

	// ---- automerge ----
	automergeRun := func(name string, setup func(t *testing.T, c *charRepo)) {
		run(name, func(t *testing.T, c *charRepo) {
			am := automerge.NewStore(c.db)
			c.srv.WithAutomerge(am)
			setup(t, c)
			if err := am.SetEnabled(context.Background(), "alice", "demo", "feat", true, time.Now()); err != nil {
				t.Fatal(err)
			}
			c.srv.evaluateAutomerge(context.Background(), "alice", "demo", "feat")
			c.state(t)
		})
	}
	automergeRun("automerge/lands", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "[approvals]\nmin_lgtms = 1\n")
		seedLGTM(t, c.bare, "R1", c.alice.ULID)
		seedLGTM(t, c.bare, "R2", c.alice.ULID)
	})
	automergeRun("automerge/unapproved", func(t *testing.T, c *charRepo) {
		c.charStack(t, c.bob.ULID, 2, "[approvals]\nmin_lgtms = 1\n")
		seedLGTM(t, c.bare, "R1", c.alice.ULID)
	})
	automergeRun("automerge/uncovered", func(t *testing.T, c *charRepo) {
		_, tips := c.charStack(t, c.bob.ULID, 1, "")
		mustUpdateRef(t, c.bare, "refs/heads/feat", commitFile(t, c.bare, tips[0], "x.txt", "x\n"))
	})
	automergeRun("automerge/owner_file_needs_owner", func(t *testing.T, c *charRepo) {
		base, _ := c.charStack(t, c.alice.ULID, 0, "")
		tip := commitGitstackFile(t, c.bare, base, "policy.toml", "[approvals]\nmin_lgtms = 0\n")
		r := openReviewWithPatchsetTree(t, c.bare, "R1", "feat", 1, base, tip)
		r.Repo, r.AuthorULID = "alice/demo", c.alice.ULID
		if _, err := storetest.SaveReview(context.Background(), c.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		mustUpdateRef(t, c.bare, "refs/heads/feat", tip)
		writeServerManifest(t, c.bare, &manifest.Manifest{Branch: "feat", BranchTip: tip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	})
}

// checkStackOpsGoldens compares TestCharacterizeStackOps's results and git
// counts with their goldens.
func checkStackOpsGoldens(t *testing.T, results map[string]any, gitCounts map[string]int) {
	t.Helper()
	checkGolden(t, "stack_ops.json", results, func(want, got []byte) bool { return bytes.Equal(want, got) })
	checkGolden(t, "stack_ops_git.json", gitCounts, func(want, got []byte) bool {
		var w, g map[string]int
		if json.Unmarshal(want, &w) != nil || json.Unmarshal(got, &g) != nil {
			return false
		}
		keys := slices.Sorted(func(yield func(string) bool) {
			for k := range g {
				if !yield(k) {
					return
				}
			}
		})
		ok := len(w) == len(g)
		for _, k := range keys {
			if g[k] > w[k] {
				t.Errorf("%s: %d git processes, more than the %d pinned", k, g[k], w[k])
				ok = false
			}
		}
		return ok
	})
}

// checkGolden compares v, rendered as indented JSON, against
// testdata/name with same, or rewrites the file under -update.
func checkGolden(t *testing.T, name string, v any, same func(want, got []byte) bool) {
	t.Helper()
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if !same(want, body) {
		got := filepath.Join(t.TempDir(), name)
		_ = os.WriteFile(got, body, 0o644)
		t.Errorf("%s differs from the golden; got written to %s (diff it, or run with -update for an intended change)", name, got)
	}
}
