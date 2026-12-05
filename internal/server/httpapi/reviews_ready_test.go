package httpapi

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestReviewsReadyMovesTheLine drives POST .../reviews/{id}/ready over a
// two-review stack and reads the line back from the branch manifest:
// nothing ready at first, ready R1 then R2, draft R2 then R1, then the
// undo that puts both back and notifies no one.
func TestReviewsReadyMovesTheLine(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	blob := manifest.Manifest{Branch: "feat", BranchTip: c2, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2},
	}}
	blobBytes, err := manifest.MarshalBlob(&blob)
	if err != nil {
		t.Fatal(err)
	}
	hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blobBytes))
	blobOut, err := hc.Output()
	if err != nil {
		t.Fatal(err)
	}
	must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(blobOut))))
	storetest.RecordManifest(t, bare, "feat")
	tips := []string{c1, c2}
	reviewers := [][]string{nil, {"tester"}}
	for i, id := range []string{"R1", "R2"} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: i + 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ", ReviewerULIDs: reviewers[i],
			Title: id, Status: store.StatusOpen,
			CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: tips[i]}},
		})
	}

	readLine := func() (through string, ready map[string]bool) {
		t.Helper()
		res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest")
		var out struct {
			ReadyThrough *string `json:"ready_through"`
			Reviews      []struct {
				ReviewID string `json:"review_id"`
				Ready    *bool  `json:"ready"`
			} `json:"reviews"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if out.ReadyThrough == nil {
			t.Fatal("manifest has no ready_through")
		}
		ready = map[string]bool{}
		for _, r := range out.Reviews {
			if r.Ready == nil {
				t.Fatalf("%s has no ready flag", r.ReviewID)
			}
			ready[r.ReviewID] = *r.Ready
		}
		return *out.ReadyThrough, ready
	}
	move := func(id string, ready bool) map[string]any {
		t.Helper()
		body := `{"ready":false}`
		if ready {
			body = `{"ready":true}`
		}
		res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/"+id+"/ready", body)
		if res.StatusCode != 200 {
			b, _ := io.ReadAll(res.Body)
			t.Fatalf("ready %s=%v: %d %s", id, ready, res.StatusCode, b)
		}
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return out
	}

	// notified flattens a move's notified field: "R2:a,b R3:c".
	notified := func(out map[string]any) string {
		t.Helper()
		list, ok := out["notified"].([]any)
		if !ok {
			t.Fatalf("no notified list in %v", out)
		}
		var parts []string
		for _, n := range list {
			m, _ := n.(map[string]any)
			var who []string
			rs, _ := m["reviewers"].([]any)
			for _, h := range rs {
				who = append(who, h.(string))
			}
			parts = append(parts, m["review_id"].(string)+":"+strings.Join(who, ","))
		}
		return strings.Join(parts, " ")
	}

	if through, ready := readLine(); through != "" || ready["R1"] || ready["R2"] {
		t.Fatalf("new stack: ready_through %q, ready %v; want nothing ready", through, ready)
	}
	if out := move("R1", true); out["ready_through"] != "R1" || out["ready_before"] != "" {
		t.Errorf("ready R1 = %v", out)
	} else if got := notified(out); got != "R1:" {
		t.Errorf("ready R1 notified = %q, want R1 with no reviewers", got)
	}
	if through, ready := readLine(); through != "R1" || !ready["R1"] || ready["R2"] {
		t.Errorf("after ready R1: %q %v", through, ready)
	}
	out := move("R2", true)
	if newly, _ := out["newly_ready"].([]any); len(newly) != 1 || newly[0] != "R2" {
		t.Errorf("ready R2 newly_ready = %v, want [R2]", out["newly_ready"])
	}
	if got := notified(out); got != "R2:tester" {
		t.Errorf("ready R2 notified = %q, want R2:tester", got)
	}
	if out := move("R2", false); out["ready_through"] != "R1" {
		t.Errorf("draft R2 = %v, want ready_through R1", out)
	} else if lowered, _ := out["no_longer_ready"].([]any); len(lowered) != 1 || lowered[0] != "R2" {
		t.Errorf("draft R2 no_longer_ready = %v, want [R2]", out["no_longer_ready"])
	}
	if out := move("R1", false); out["ready_through"] != "" {
		t.Errorf("draft R1 = %v, want nothing ready", out)
	}
	if through, _ := readLine(); through != "" {
		t.Errorf("after draft R1: ready_through %q", through)
	}
	// Putting the line back at once undoes the draft: R1 and R2 were ready
	// moments ago, so no one hears of them again.
	out = move("R2", true)
	if restored, _ := out["restored"].([]any); len(restored) != 2 || restored[0] != "R1" || restored[1] != "R2" {
		t.Errorf("undo restored = %v, want [R1 R2]", out["restored"])
	}
	if got := notified(out); got != "" {
		t.Errorf("undo notified = %q, want no one", got)
	}

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R9/ready", `{"ready":true}`)
	if res.StatusCode != 404 {
		t.Errorf("ready R9 = %d, want 404", res.StatusCode)
	}
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ready", `{}`)
	if res.StatusCode != 400 {
		t.Errorf("ready with no field = %d, want 400", res.StatusCode)
	}
}
