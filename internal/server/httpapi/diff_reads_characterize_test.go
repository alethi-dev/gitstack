package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// TestCharacterizeDiffEndpoints pins the per-file diff endpoints (review,
// commit, uncovered) and the context-expansion endpoint on the diffs
// fixture, status, ETag and body byte for byte, and (in
// testdata/diff_reads_git.json) how many git processes each request costs,
// cold and then warm, before their reads move behind gitserver. Regenerate
// with -update only for an intended change.
//
// The counts are the git run in the repo's cache (repolocktest.CountGit),
// upper bounds. The fixture's commits are the same in every run, and the
// git side's diff caches are the process's, keyed by commit, so a second
// run in one process (-count) finds them filled: most cold reads cost
// less, and a file not in the diff one more (a full diff from the cache
// lists no files, so the miss lists them). The pins are the larger of
// the first run and a later one.
func TestCharacterizeDiffEndpoints(t *testing.T) {
	ts, srv := newTestServer(t)
	fx := reviewfixture.BuildDiffs(t, srv.cfg.RepoRoot, "tester")
	rec := fx.Rec
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	c := fx.Commits
	api := ts.URL + "/api/v1/repos/tester/diffs"
	q := func(v url.Values) string { return "?" + v.Encode() }
	reqs := []struct{ name, path string }{
		{"review/r1-main", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"2"}})},
		{"review/r1-main-patchset1", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"2"}, "base": {"patchset:1"}})},
		{"review/r1-rename", "/reviews/R1/diff" + q(url.Values{"file": {"new_name.txt"}, "patchset": {"2"}})},
		{"review/r1-deleted", "/reviews/R1/diff" + q(url.Values{"file": {"gone.txt"}, "patchset": {"2"}})},
		{"review/r1-binary", "/reviews/R1/diff" + q(url.Values{"file": {"logo.png"}, "patchset": {"2"}})},
		{"review/r1-ps1", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"1"}})},
		{"review/r1-not-in-diff", "/reviews/R1/diff" + q(url.Values{"file": {"nope.txt"}, "patchset": {"2"}})},
		{"review/r1-bad-base", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"2"}, "base": {"nope"}})},
		{"review/r1-unknown-patchset", "/reviews/R1/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"9"}})},
		{"review/r2-too-large", "/reviews/R2/diff" + q(url.Values{"file": {"big.txt"}, "patchset": {"1"}})},
		{"review/r2-parent", "/reviews/R2/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"1"}})},
		{"review/r3-pr", "/reviews/R3/diff" + q(url.Values{"file": {"pr.txt"}, "patchset": {"1"}})},
		{"review/r4-empty-base", "/reviews/R4/diff" + q(url.Values{"file": {"solo2.txt"}, "patchset": {"1"}})},
		{"review/r6-clash", "/reviews/R6/diff" + q(url.Values{"file": {"README.md"}, "patchset": {"2"}, "base": {"patchset:1"}})},
		{"review/r99", "/reviews/R99/diff" + q(url.Values{"file": {"main.go"}, "patchset": {"1"}})},
		{"commit/a1-main", "/commit/" + c["a1"] + "/diff" + q(url.Values{"file": {"main.go"}})},
		{"commit/root-readme", "/commit/" + c["m0"] + "/diff" + q(url.Values{"file": {"README.md"}})},
		{"commit/merge", "/commit/" + c["g1"] + "/diff" + q(url.Values{"file": {"README.md"}})},
		{"commit/branch-name", "/commit/main/diff" + q(url.Values{"file": {"README.md"}})},
		{"commit/bogus", "/commit/bogus/diff" + q(url.Values{"file": {"README.md"}})},
		{"commit/not-in-diff", "/commit/" + c["a1"] + "/diff" + q(url.Values{"file": {"nope"}})},
		{"uncovered/notes", "/branches/feat/uncovered/diff" + q(url.Values{"file": {"notes.txt"}})},
		{"uncovered/huge", "/branches/feat/uncovered/diff" + q(url.Values{"file": {"huge.txt"}})},
		{"uncovered/not-in-diff", "/branches/feat/uncovered/diff" + q(url.Values{"file": {"main.go"}})},
		{"uncovered/none", "/branches/pr/uncovered/diff" + q(url.Values{"file": {"pr.txt"}})},
		{"context/plain", "/diff-context" + q(url.Values{"path": {"main.go"}, "sha": {c["a2"]}, "start": {"1"}, "end": {"10"}})},
		{"context/block", "/diff-context" + q(url.Values{"path": {"main.go"}, "sha": {c["a2"]}, "start": {"30"}, "end": {"45"}, "mode": {"block"}, "anchor": {"29"}})},
		{"context/too-large", "/diff-context" + q(url.Values{"path": {"huge.txt"}, "sha": {c["u1"]}, "start": {"1"}, "end": {"3"}})},
		{"context/binary", "/diff-context" + q(url.Values{"path": {"logo.png"}, "sha": {c["a1"]}, "start": {"1"}, "end": {"3"}})},
		{"context/missing", "/diff-context" + q(url.Values{"path": {"nope"}, "sha": {c["a1"]}, "start": {"1"}, "end": {"3"}})},
		{"context/leading-slash", "/diff-context" + q(url.Values{"path": {"/main.go"}, "sha": {c["a2"]}, "start": {"1"}, "end": {"3"}})},
	}
	results := map[string]any{}
	gitCounts := map[string]int{}
	count := repolocktest.CountGit(t, repolock.Repo{ID: rec.ID, Bare: fx.Bare})
	for _, pass := range []string{"cold", "warm"} {
		for _, r := range reqs {
			count()
			res := authedGet(t, api+r.path)
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			gitCounts[r.name+"/"+pass] = len(count())
			var parsed any
			if json.Unmarshal(body, &parsed) != nil {
				parsed = string(body)
			}
			entry := map[string]any{"status": res.StatusCode, "etag": res.Header.Get("ETag"), "body": parsed}
			if pass == "cold" {
				results[r.name] = entry
			} else if prev, _ := json.Marshal(results[r.name]); !bytes.Equal(prev, mustJSON(t, entry)) {
				t.Errorf("%s: warm answer differs from cold", r.name)
			}
		}
	}
	checkGolden(t, "diff_reads.json", diffETagsRedacted(results), func(want, got []byte) bool { return bytes.Equal(want, got) })
	checkGolden(t, "diff_reads_git.json", gitCounts, func(want, got []byte) bool {
		var w, g map[string]int
		if json.Unmarshal(want, &w) != nil || json.Unmarshal(got, &g) != nil {
			return false
		}
		ok := len(w) == len(g)
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range g {
				if !yield(k) {
					return
				}
			}
		}) {
			if g[k] > w[k] {
				t.Errorf("%s: %d git processes, more than the %d pinned", k, g[k], w[k])
				ok = false
			}
		}
		return ok
	})
}

// diffETagsRedacted is results with each per-file diff ETag replaced by a
// stand-in. Those ETags hash the build's render version, which is random
// per process in a test build, so the golden can pin only whether one was
// sent (and whether it was weak); TestDiffETag pins their identity, and the
// warm pass above still checks each is stable within the process.
func diffETagsRedacted(results map[string]any) map[string]any {
	out := make(map[string]any, len(results))
	for name, v := range results {
		entry, _ := v.(map[string]any)
		etag, _ := entry["etag"].(string)
		if strings.HasPrefix(name, "context/") || etag == "" {
			out[name] = v
			continue
		}
		redacted := maps.Clone(entry)
		redacted["etag"] = strings.TrimSuffix(etag, strings.TrimPrefix(etag, "W/")) + `"render-versioned"`
		out[name] = redacted
	}
	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
