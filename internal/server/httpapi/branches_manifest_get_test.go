package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestBranchesManifestGetReflectsRestack verifies the manifest endpoint
// regenerates the manifest field from live review records (overlay) and
// exposes needs_rebase/position_in_stack on the reviews[] array after a
// server-side mid-stack land + restack.
func TestBranchesManifestGetReflectsRestack(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	// Real commits: base, c1 (old R2 tip), c2 (new R2 tip after restack).
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)

	// Branch ref must exist; point it at the new tip.
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))

	// Write a STALE manifest blob reflecting the PRE-restack state:
	// R1@c1 (will be landed), R2@c1 (will move to c2). branch_tip = c1.
	blob := manifest.Manifest{
		Branch:    "feat",
		BranchTip: c1,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c1},
		},
		Resolves: []string{"C1"},
	}
	blobBytes, err := manifest.MarshalBlob(&blob)
	if err != nil {
		t.Fatalf("marshal blob: %v", err)
	}
	hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blobBytes))
	blobOut, err := hc.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	blobSHA := strings.TrimSpace(string(blobOut))
	must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", blobSHA))

	// Seed POST-restack RECORDS:
	// R1 landed (must drop out of manifest).
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "lower", Status: store.StatusLanded,
		CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	// R2 open, decremented to position 1, rebased to a new tip c2, needs_rebase.
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "upper", Status: store.StatusOpen,
		CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		NeedsRebase:         true,
		RebaseConflictFiles: []string{"fileB.txt"},
		RebaseOntoSHA:       baseSHA,
		Patchsets: []store.Patchset{
			{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c1},
			{Num: 2, Kind: "rebase", BaseSHA: baseSHA, TipSHA: c2},
		},
	})

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest")
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Manifest *manifest.Manifest `json:"manifest"`
		Reviews  []struct {
			ReviewID            string   `json:"review_id"`
			Status              string   `json:"status"`
			PositionInStack     int      `json:"position_in_stack"`
			NeedsRebase         bool     `json:"needs_rebase"`
			RebaseConflictFiles []string `json:"rebase_conflict_files"`
			RebaseOntoSHA       string   `json:"rebase_onto_sha"`
		} `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Manifest must reflect new state: only R2, at the new tip c2.
	if out.Manifest == nil {
		t.Fatal("manifest is nil")
	}
	if len(out.Manifest.Reviews) != 1 {
		t.Fatalf("manifest.reviews = %+v, want 1 (R1 landed should drop)", out.Manifest.Reviews)
	}
	if out.Manifest.Reviews[0].ReviewID != "R2" {
		t.Errorf("manifest review[0] = %q, want R2", out.Manifest.Reviews[0].ReviewID)
	}
	if out.Manifest.Reviews[0].TipSHA != c2 {
		t.Errorf("manifest R2 tip = %q, want new tip %q", out.Manifest.Reviews[0].TipSHA, c2)
	}
	if out.Manifest.BranchTip != c2 {
		t.Errorf("manifest branch_tip = %q, want %q", out.Manifest.BranchTip, c2)
	}
	// Preserved metadata from the blob.
	if out.Manifest.Branch != "feat" {
		t.Errorf("manifest branch = %q", out.Manifest.Branch)
	}
	// Transient payload is NOT preserved: resolves in the stored blob were
	// consumed by the hook at push time; echoing them back makes clients
	// persist and re-send them (duplicate thread_resolved ops).
	if len(out.Manifest.Resolves) != 0 {
		t.Errorf("manifest resolves = %v, want none (transient)", out.Manifest.Resolves)
	}

	// reviews[] must carry decremented position + needs_rebase for R2.
	var r2 *struct {
		ReviewID            string   `json:"review_id"`
		Status              string   `json:"status"`
		PositionInStack     int      `json:"position_in_stack"`
		NeedsRebase         bool     `json:"needs_rebase"`
		RebaseConflictFiles []string `json:"rebase_conflict_files"`
		RebaseOntoSHA       string   `json:"rebase_onto_sha"`
	}
	for i := range out.Reviews {
		if out.Reviews[i].ReviewID == "R2" {
			r2 = &out.Reviews[i]
		}
	}
	if r2 == nil {
		t.Fatalf("R2 missing from reviews[]: %+v", out.Reviews)
	}
	if r2.PositionInStack != 1 {
		t.Errorf("R2 position_in_stack = %d, want 1", r2.PositionInStack)
	}
	if !r2.NeedsRebase {
		t.Errorf("R2 needs_rebase = false, want true")
	}
	if len(r2.RebaseConflictFiles) != 1 || r2.RebaseConflictFiles[0] != "fileB.txt" {
		t.Errorf("R2 rebase_conflict_files = %v, want [fileB.txt]", r2.RebaseConflictFiles)
	}
	if r2.RebaseOntoSHA != baseSHA {
		t.Errorf("R2 rebase_onto_sha = %q, want %q", r2.RebaseOntoSHA, baseSHA)
	}
}

// TestBranchesManifestGetSignalsAreOptIn pins the signal contract the stack
// view depends on: without ?signals=1 the counts are absent (so a caller can
// tell "not asked" from "none"), and with it they are present and numeric
// even when the answer is zero.
func TestBranchesManifestGetSignalsAreOptIn(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	baseSHA, c1, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c1))

	blob := manifest.Manifest{
		Branch:    "feat",
		BranchTip: c1,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	}
	blobBytes, err := manifest.MarshalBlob(&blob)
	if err != nil {
		t.Fatalf("marshal blob: %v", err)
	}
	hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blobBytes))
	blobOut, err := hc.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(blobOut))))

	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "only", Status: store.StatusOpen,
		CreatedAt: "2026-07-01T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})

	get := func(url string) struct {
		Reviews []struct {
			ReviewID    string `json:"review_id"`
			LGTMCount   *int   `json:"lgtm_count"`
			OpenThreads *int   `json:"open_threads"`
		} `json:"reviews"`
	} {
		t.Helper()
		res := authedGet(t, url)
		if res.StatusCode != 200 {
			b, _ := io.ReadAll(res.Body)
			t.Fatalf("status %d: %s", res.StatusCode, b)
		}
		var out struct {
			Reviews []struct {
				ReviewID    string `json:"review_id"`
				LGTMCount   *int   `json:"lgtm_count"`
				OpenThreads *int   `json:"open_threads"`
			} `json:"reviews"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Reviews) != 1 {
			t.Fatalf("reviews = %+v, want 1", out.Reviews)
		}
		return out
	}

	plain := get(ts.URL + "/api/v1/repos/tester/demo/branches/feat/manifest")
	if plain.Reviews[0].LGTMCount != nil || plain.Reviews[0].OpenThreads != nil {
		t.Errorf("counts present without ?signals=1: %v/%v",
			plain.Reviews[0].LGTMCount, plain.Reviews[0].OpenThreads)
	}

	withSignals := get(ts.URL + "/api/v1/repos/tester/demo/branches/feat/manifest?signals=1")
	if withSignals.Reviews[0].LGTMCount == nil || *withSignals.Reviews[0].LGTMCount != 0 {
		t.Errorf("lgtm_count = %v, want a reported 0", withSignals.Reviews[0].LGTMCount)
	}
	if withSignals.Reviews[0].OpenThreads == nil || *withSignals.Reviews[0].OpenThreads != 0 {
		t.Errorf("open_threads = %v, want a reported 0", withSignals.Reviews[0].OpenThreads)
	}
}

// TestBranchesManifestGetSkipsSignalsForLandedReviews pins that ?signals=1
// only pays for reviews the stack view actually renders counts for: a landed
// review's counts are discarded by the client, so the server must not run a
// projection for it. Absent counts on a landed row are the expected shape.
func TestBranchesManifestGetSkipsSignalsForLandedReviews(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))

	blob := manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	blobBytes, err := manifest.MarshalBlob(&blob)
	if err != nil {
		t.Fatalf("marshal blob: %v", err)
	}
	hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blobBytes))
	blobOut, err := hc.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(blobOut))))

	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "lower", Status: store.StatusLanded,
		CreatedAt: "2026-07-01T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "upper", Status: store.StatusOpen,
		CreatedAt: "2026-07-01T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest?signals=1")
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Reviews []struct {
			ReviewID    string `json:"review_id"`
			LGTMCount   *int   `json:"lgtm_count"`
			OpenThreads *int   `json:"open_threads"`
		} `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]struct {
		LGTMCount   *int
		OpenThreads *int
	}{}
	for _, r := range out.Reviews {
		byID[r.ReviewID] = struct {
			LGTMCount   *int
			OpenThreads *int
		}{r.LGTMCount, r.OpenThreads}
	}
	landed, ok := byID["R1"]
	if !ok {
		t.Fatalf("R1 missing from reviews[]: %+v", out.Reviews)
	}
	if landed.LGTMCount != nil || landed.OpenThreads != nil {
		t.Errorf("landed R1 counts = %v/%v, want both absent",
			landed.LGTMCount, landed.OpenThreads)
	}
	open, ok := byID["R2"]
	if !ok {
		t.Fatalf("R2 missing from reviews[]: %+v", out.Reviews)
	}
	if open.LGTMCount == nil || open.OpenThreads == nil {
		t.Errorf("open R2 counts = %v/%v, want both reported",
			open.LGTMCount, open.OpenThreads)
	}
}

func TestBranchesManifestGetAcceptsSlashBranch(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	_, tip, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feature/flow", tip))

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/"+url.PathEscape("feature/flow")+"/manifest")
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Manifest *manifest.Manifest `json:"manifest"`
		Reviews  []any              `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Manifest != nil {
		t.Fatalf("manifest = %+v, want nil for branch with no reviews", out.Manifest)
	}
	if len(out.Reviews) != 0 {
		t.Fatalf("reviews = %+v, want empty", out.Reviews)
	}
}

// TestBranchesManifestGetFillsStoredBase pins the old-client fallback on the
// read side: a manifest pushed without its base (an older gs drops the field)
// is handed back with the base its reviews carry, so the client restacks onto
// that branch rather than onto the default.
func TestBranchesManifestGetFillsStoredBase(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c1))
	must(t, newGitCmd(bare, "update-ref", "refs/heads/release/1.x", c1))
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}}})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "release/1.x",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "fix", Status: store.StatusOpen,
		CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c1, CommitSHAs: []string{c1}}},
	})

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest")
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Manifest manifest.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Manifest.Base != "release/1.x" {
		t.Errorf("manifest base = %q, want the stored release/1.x", out.Manifest.Base)
	}
}

// TestBranchesManifestGetOmitsDefaultBase: a stack that lands into the repo
// default never gets a base filled in, so older clients (which refuse
// unknown manifest fields) can keep reading it; nor does a stored base whose
// branch is gone.
func TestBranchesManifestGetOmitsDefaultBase(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"main", "gone/1.x"} {
		t.Run(base, func(t *testing.T) {
			ts, srv := newTestServer(t)
			mustCreateRepo(t, srv, "tester", "demo")
			bare := registeredBare(t, srv, "tester", "demo")
			_, c1, _, _ := seedTwoCommits(t, bare)
			must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c1))
			writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c1,
				Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}}})
			seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
				ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: base,
				PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
				Title: "fix", Status: store.StatusOpen,
				CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
				Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c1, CommitSHAs: []string{c1}}},
			})
			res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest")
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != 200 {
				t.Fatalf("status %d: %s", res.StatusCode, body)
			}
			if strings.Contains(string(body), `"base"`) {
				t.Errorf("manifest response carries a base for a %s-based stack: %s", base, body)
			}
		})
	}
}

// TestBranchesManifestGetReportsAutomerge pins the field gs stack reads: the
// branch's automerge flag rides on the manifest response when the server has
// an automerge store, and is absent (unknown, not off) when it has none.
func TestBranchesManifestGetReportsAutomerge(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, srv *Server) {
		t.Helper()
		mustCreateRepo(t, srv, "tester", "demo")
		bare := registeredBare(t, srv, "tester", "demo")
		baseSHA, c1, _, _ := seedTwoCommits(t, bare)
		must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c1))
		blobBytes, err := manifest.MarshalBlob(&manifest.Manifest{
			Branch: "feat", BranchTip: c1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
		})
		if err != nil {
			t.Fatalf("marshal blob: %v", err)
		}
		hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
		hc.Stdin = strings.NewReader(string(blobBytes))
		blobOut, err := hc.Output()
		if err != nil {
			t.Fatalf("hash-object: %v", err)
		}
		must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(blobOut))))
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
			Title: "only", Status: store.StatusOpen,
			CreatedAt: "2026-07-01T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
		})
	}
	automergeField := func(t *testing.T, manifestURL string) *bool {
		t.Helper()
		res := authedGet(t, manifestURL)
		if res.StatusCode != 200 {
			b, _ := io.ReadAll(res.Body)
			t.Fatalf("status %d: %s", res.StatusCode, b)
		}
		var out struct {
			Automerge *bool `json:"automerge"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.Automerge
	}

	t.Run("store wired", func(t *testing.T) {
		ts, srv, _, am := newAutomergeServer(t)
		seed(t, srv)
		manifestURL := ts.URL + "/api/v1/repos/tester/demo/branches/feat/manifest"
		if got := automergeField(t, manifestURL); got == nil || *got {
			t.Fatalf("automerge = %v before enabling, want a reported false", got)
		}
		if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got := automergeField(t, manifestURL); got == nil || !*got {
			t.Fatalf("automerge = %v after enabling, want true", got)
		}
	})

	t.Run("no store", func(t *testing.T) {
		ts, srv := newTestServer(t)
		seed(t, srv)
		if got := automergeField(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest"); got != nil {
			t.Fatalf("automerge = %v without a store, want absent", *got)
		}
	})
}

// A {branch} carrying revision syntax is refused as a branch name before
// git reads anything, on both reads that take one.
func TestBranchReadsRefuseRevisionSyntax(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for _, branch := range []string{"main^{/initial}", "main~1", "main@{0}", ":/initial"} {
		esc := url.PathEscape(branch)
		if code := f.errCode(t, "/api/v1/repos/alice/site/branches/"+esc+"/manifest", 400); code != "invalid_branch" {
			t.Errorf("manifest of %q: code = %q, want invalid_branch", branch, code)
		}
		if code := f.errCode(t, "/api/v1/repos/alice/site/branches/"+esc+"/uncovered/diff?file=README.md", 400); code != "invalid_branch" {
			t.Errorf("uncovered diff of %q: code = %q, want invalid_branch", branch, code)
		}
	}
	// A slash branch still reads.
	f.getJSON(t, "/api/v1/repos/alice/site/branches/"+url.PathEscape("user/topic")+"/manifest", 200, nil)
}

// A name git allows but no stack can use answers 404 branch_not_found, as
// a missing branch does, so gs reads it as "no reviews".
func TestBranchReadsOutsideStackRuleAreNotFound(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for _, branch := range []string{"fix+typo", "dependabot/npm_and_yarn/@types/node-20", "-main"} {
		esc := url.PathEscape(branch)
		if code := f.errCode(t, "/api/v1/repos/alice/site/branches/"+esc+"/manifest", 404); code != "branch_not_found" {
			t.Errorf("manifest of %q: code = %q, want branch_not_found", branch, code)
		}
		if code := f.errCode(t, "/api/v1/repos/alice/site/branches/"+esc+"/uncovered/diff?file=README.md", 404); code != "branch_not_found" {
			t.Errorf("uncovered diff of %q: code = %q, want branch_not_found", branch, code)
		}
	}
}
