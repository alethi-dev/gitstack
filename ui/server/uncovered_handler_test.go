package server_test

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func TestUncoveredDiffViewRendersDiffOnlyPage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      ownerID,
		Handle:    "tester",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "tester", "demo", ownerID)
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  ownerID,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/tester/demo/branches/stack/uncovered", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET uncovered: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store so Back refetches after Create", got)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`Uncovered commits`,
		`data-state="uncovered"`,
		`docs`,
		`Create review`,
		`hx-post="/tester/demo/branches/stack/uncovered/reviews"`,
		`name="description"`, // the undescribed stack is offered a description
		`"commentsDisabled":true`,
		// Pinned to the segment shown and the render version.
		`"diffUrl":"/api/v1/repos/tester/demo/branches/stack/uncovered/diff?base_sha=`,
		`\u0026rv=` + uiserver.DiffRenderVersion() + `\u0026tip=`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q\nbody:\n%s", want, html)
		}
	}
	// The diff-only view: an "uncovered" status and none of the review
	// layout chrome.
	doc := htmltest.Parse(t, html)
	doc.AssertText(`[data-testid="review-header"] [data-testid="review-chip"][data-state="uncovered"]`, "1 commit")
	doc.AssertNone(`[data-widget="review-layout"]`, `[data-testid="review-rail-maximize"]`)
	for _, notWant := range []string{
		`data-widget="action-panel"`,
		`<span>Comments</span>`,
		`<h2>Patchsets</h2>`,
		`Review comments`,
	} {
		if strings.Contains(html, notWant) {
			t.Errorf("unexpected %q\nbody:\n%s", notWant, html)
		}
	}
}

func TestUncoveredReviewCreatePromotesSegment(t *testing.T) {
	t.Parallel()
	bare, resp := postUncoveredReviewCreate(t, "title=cover+uncovered&description=Why+this+stack+exists.", "")
	after := readManifestForBranch(t, bare, "stack")
	if got := resp.Header.Get("HX-Redirect"); got != "/tester/demo/reviews/R3" {
		t.Fatalf("HX-Redirect = %q, want new review", got)
	}

	rev, _, err := storetest.LoadReview(context.Background(), bare, "R3")
	if err != nil {
		t.Fatalf("LoadReview R3: %v", err)
	}
	if rev.Title != "cover uncovered" || rev.PositionInStack != 3 || rev.Status != store.StatusOpen {
		t.Fatalf("review = %+v", rev)
	}
	if len(rev.Patchsets) != 1 {
		t.Fatalf("patchsets = %+v", rev.Patchsets)
	}
	ps := rev.Patchsets[0]
	if ps.BaseSHA != after.Reviews[1].TipSHA {
		t.Errorf("patchset base = %s, want previous top %s", ps.BaseSHA, after.Reviews[1].TipSHA)
	}
	if len(ps.CommitSHAs) != 1 {
		t.Errorf("commit_shas = %+v, want one uncovered commit", ps.CommitSHAs)
	}
	if ps.TipTreeSHA == "" || ps.BaseTreeSHA == "" {
		t.Errorf("patchset trees missing: %+v", ps)
	}
	if len(after.Reviews) != 3 || after.Reviews[2].ReviewID != "R3" {
		t.Fatalf("manifest reviews = %+v, want R3 appended", after.Reviews)
	}
	if after.BranchTip != ps.TipSHA {
		t.Errorf("manifest branch_tip = %s, want %s", after.BranchTip, ps.TipSHA)
	}
	desc, _, err := storetest.LoadBranchDescription(context.Background(), bare, "stack")
	if err != nil || desc.Description != "Why this stack exists." {
		t.Errorf("stack description = %+v, %v; want the form's description", desc, err)
	}
}

// TestUncoveredReviewCreateKeepsExistingDescription pins that the create
// form's description never overwrites one the stack already has (set from
// the CLI or another tab after the form rendered).
func TestUncoveredReviewCreateKeepsExistingDescription(t *testing.T) {
	t.Parallel()
	bare, _ := postUncoveredReviewCreate(t, "title=cover&description=From+the+form.", "Set from the CLI.")
	desc, _, err := storetest.LoadBranchDescription(context.Background(), bare, "stack")
	if err != nil || desc.Description != "Set from the CLI." {
		t.Errorf("stack description = %+v, %v; want the existing one kept", desc, err)
	}
}

// postUncoveredReviewCreate seeds a two-review stack with one uncovered
// commit, optionally describes the stack, and posts form to the uncovered
// create endpoint as its owner. It fails the test unless the review was
// created and the manifest grew to three reviews.
func postUncoveredReviewCreate(t *testing.T, form, existingDescription string) (string, *http.Response) {
	t.Helper()
	bare, resp, body := postUncoveredForm(t, form, existingDescription)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if after := readManifestForBranch(t, bare, "stack"); len(after.Reviews) != 3 {
		t.Fatalf("manifest reviews = %+v, want the new review appended", after.Reviews)
	}
	return bare, resp
}

// A title or description review data cannot store (a NUL character) is a
// plain 400 naming the field, and no review is created.
func TestUncoveredReviewCreateRefusesUnstorableText(t *testing.T) {
	t.Parallel()
	for form, want := range map[string]string{
		"title=a%00b":                    "title cannot contain a NUL character",
		"title=ok&description=why%00not": "description cannot contain a NUL character",
	} {
		bare, resp, body := postUncoveredForm(t, form, "")
		if resp.StatusCode != http.StatusBadRequest || strings.TrimSpace(body) != want {
			t.Errorf("%s: %d %q; want 400 %q", form, resp.StatusCode, body, want)
		}
		if after := readManifestForBranch(t, bare, "stack"); len(after.Reviews) != 2 {
			t.Errorf("%s: manifest reviews = %+v, want none added", form, after.Reviews)
		}
	}
}

// postUncoveredForm is postUncoveredReviewCreate without its checks: it
// returns the response and its body as they came.
func postUncoveredForm(t *testing.T, form, existingDescription string) (string, *http.Response, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      ownerID,
		Handle:    "tester",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "tester", "demo", ownerID)
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	if before := readManifestForBranch(t, bare, "stack"); len(before.Reviews) != 2 {
		t.Fatalf("precondition reviews = %+v", before.Reviews)
	}
	if existingDescription != "" {
		if err := storetest.SetBranchDescription(context.Background(), bare, "stack", existingDescription, ownerID); err != nil {
			t.Fatalf("SetBranchDescription: %v", err)
		}
	}

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  ownerID,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(
		http.MethodPost,
		hs.URL+"/tester/demo/branches/stack/uncovered/reviews",
		strings.NewReader(form),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST uncovered/reviews: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return bare, resp, string(body)
}

func readManifestForBranch(t *testing.T, bare, branch string) *manifest.Manifest {
	t.Helper()
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatalf("ManifestRef: %v", err)
	}
	blob, err := refs.ReadTip(context.Background(), bare, ref)
	if err != nil {
		t.Fatalf("ReadTip manifest: %v", err)
	}
	body, err := exec.Command("git", "--git-dir", bare, "cat-file", "-p", blob).Output()
	if err != nil {
		t.Fatalf("cat-file manifest: %v", err)
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		t.Fatalf("UnmarshalBlob: %v", err)
	}
	return m
}
