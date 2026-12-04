package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// postRestoreMain posts sha to the restore-main endpoint and returns the
// status and decoded body.
func postRestoreMain(t *testing.T, url, sha string) (int, map[string]any) {
	t.Helper()
	res := authedPost(t, url+"/api/v1/repos/tester/demo/restore/main", `{"sha":"`+sha+`"}`)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return res.StatusCode, body
}

// mainTip reads refs/heads/main in bare.
func mainTip(t *testing.T, bare string) string {
	t.Helper()
	out, err := newGitCmd(bare, "rev-parse", "refs/heads/main").Output()
	if err != nil {
		t.Fatalf("rev-parse main: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func restoreErrCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// TestRepoRestoreMainMovesBase: restoring main to an ancestor of every open
// review's tip moves the branch and reports both tips; repeating it is a
// no-op that reports the same tip twice.
func TestRepoRestoreMainMovesBase(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/main", c1))
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: base, TipSHA: c2}},
	})

	code, body := postRestoreMain(t, ts.URL, base)
	if code != 200 || body["old"] != c1 || body["new"] != base {
		t.Fatalf("restore = %d %v; want 200 old=%s new=%s", code, body, c1, base)
	}
	if got := mainTip(t, bare); got != base {
		t.Fatalf("main = %s; want %s", got, base)
	}
	code, body = postRestoreMain(t, ts.URL, base)
	if code != 200 || body["old"] != base || body["new"] != base {
		t.Fatalf("repeat restore = %d %v; want 200 old=new=%s", code, body, base)
	}
}

// TestRepoRestoreMainRefusals pins each refusal's status and code.
func TestRepoRestoreMainRefusals(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/main", c2))

	if code, body := postRestoreMain(t, ts.URL, "abc"); code != 400 || restoreErrCode(body) != "invalid_sha" {
		t.Errorf("short sha = %d %v; want 400 invalid_sha", code, body)
	}
	if code, body := postRestoreMain(t, ts.URL, strings.Repeat("e", 40)); code != 400 || restoreErrCode(body) != "unknown_commit" {
		t.Errorf("missing commit = %d %v; want 400 unknown_commit", code, body)
	}

	// An open review whose tip does not descend from the target.
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: base, TipSHA: c1}},
	})
	code, body := postRestoreMain(t, ts.URL, c2)
	if code != 409 || restoreErrCode(body) != "base_not_ancestor" {
		t.Errorf("non-ancestor = %d %v; want 409 base_not_ancestor", code, body)
	}

	// Any landed review refuses the restore outright.
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "other", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusLanded, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: base, TipSHA: c1}},
	})
	if code, body := postRestoreMain(t, ts.URL, base); code != 409 || restoreErrCode(body) != "landed_history_exists" {
		t.Errorf("landed history = %d %v; want 409 landed_history_exists", code, body)
	}
	if got := mainTip(t, bare); got != c2 {
		t.Fatalf("main = %s after refusals; want it untouched at %s", got, c2)
	}
}

// A restore's review_floor raises the repo's review counter, so the
// restoring clone's stack can be pushed into a repo made again; a floor
// out of range is refused before anything moves.
func TestRepoRestoreMainRaisesTheReviewCounter(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/main", c1))

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/restore/main", `{"sha":"`+base+`","review_floor":-1}`)
	res.Body.Close()
	if res.StatusCode != 400 || mainTip(t, bare) != c1 {
		t.Fatalf("a negative floor = %d (main %s); want 400 with main unmoved", res.StatusCode, mainTip(t, bare))
	}
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/restore/main", `{"sha":"`+base+`","review_floor":7}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("restore with a floor = %d", res.StatusCode)
	}
	n, err := storetest.AllocateReviewID(context.Background(), bare)
	if err != nil || n != 8 {
		t.Fatalf("next review number after a floor of 7 = %d, %v; want 8", n, err)
	}
}
