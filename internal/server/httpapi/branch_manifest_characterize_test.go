package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestCharacterizeBranchManifestGET pins GET /branches/{branch}/manifest,
// the endpoint gs sync and gs stack read, over the review fixture plus a few
// branches in the shapes it refuses or repairs: every status and body byte
// for byte (testdata/branch_manifest.json), and how many git processes each
// request costs (testdata/branch_manifest_git.json, upper bounds). Pinned
// before its reads move behind gitserver; regenerate with -update only for
// an intended change.
func TestCharacterizeBranchManifestGET(t *testing.T) {
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := fx.Commits
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--git-dir", fx.Bare}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	setManifest := func(branch string, body []byte) {
		t.Helper()
		blob, err := refs.HashObject(ctx, fx.Bare, body)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := refs.ManifestRef(branch)
		if err != nil {
			t.Fatal(err)
		}
		git("update-ref", ref, blob)
	}
	marshal := func(m *manifest.Manifest) []byte {
		t.Helper()
		body, err := manifest.MarshalBlob(m)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	// stray: a manifest row with no review record.
	git("update-ref", "refs/heads/stray", c["c4"])
	setManifest("stray", marshal(&manifest.Manifest{Branch: "stray", BranchTip: c["c4"],
		Reviews: []manifest.ManifestRow{{ReviewID: "R99", TipSHA: c["c4"]}}}))
	// garbled: a manifest blob that is not JSON.
	git("update-ref", "refs/heads/garbled", c["c4"])
	setManifest("garbled", []byte("not json"))
	// based: a stack whose manifest dropped its base (an older gs), while its
	// review still lands into solo.
	git("update-ref", "refs/heads/based", c["c4"])
	based := &store.Review{ReviewID: "R6", Repo: "acme/site", BranchName: "based", BaseBranch: "solo",
		PositionInStack: 1, AuthorULID: reviewfixture.Writer, Title: "based: add", Status: store.StatusOpen,
		CreatedAt: "2026-05-20T11:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: c["c4"],
			TipTreeSHA: git("rev-parse", c["c4"]+"^{tree}"), BaseSHA: c["main"],
			BaseTreeSHA: git("rev-parse", c["main"]+"^{tree}"), CommitSHAs: []string{c["c4"]},
			BranchPushID: "push-based", CreatedAt: "2026-05-20T11:00:00Z", PushedByULID: reviewfixture.Writer}}}
	if _, err := storetest.SaveReview(ctx, fx.Bare, based, ""); err != nil {
		t.Fatal(err)
	}
	setManifest("based", marshal(&manifest.Manifest{Branch: "based", BranchTip: c["c4"],
		Reviews: []manifest.ManifestRow{{ReviewID: "R6", TipSHA: c["c4"]}}}))

	reqs := []struct{ name, path string }{
		{"stack", "stack/manifest"},
		{"stack-signals", "stack/manifest?signals=1"},
		{"solo-signals", "solo/manifest?signals=1"},
		{"landed-top", "landed-top/manifest"},
		{"main-no-manifest", "main/manifest"},
		{"missing-branch", "old/manifest"},
		{"stray", "stray/manifest"},
		{"garbled", "garbled/manifest"},
		{"based", "based/manifest"},
	}
	results := map[string]any{}
	gitCounts := map[string]int{}
	count := repolocktest.CountGit(t, repolock.Repo{ID: rec.ID, Bare: fx.Bare})
	for _, r := range reqs {
		count()
		res := authedGet(t, ts.URL+"/api/v1/repos/acme/site/branches/"+r.path)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		gitCounts[r.name] = len(count())
		var parsed any
		if json.Unmarshal(body, &parsed) != nil {
			parsed = string(body)
		}
		// A 5xx envelope carries the request's random ID (covered by
		// TestErrorEnvelopeRequestIDOn5xxOnly); keep the golden stable.
		if m, ok := parsed.(map[string]any); ok {
			if e, ok := m["error"].(map[string]any); ok {
				delete(e, "request_id")
			}
		}
		results[r.name] = map[string]any{"status": res.StatusCode, "body": parsed}
	}
	checkGolden(t, "branch_manifest.json", results, func(want, got []byte) bool { return string(want) == string(got) })
	checkGitCounts(t, "branch_manifest_git.json", gitCounts)
}
