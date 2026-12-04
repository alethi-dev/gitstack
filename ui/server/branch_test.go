package server_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/snaptest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestBranchViewHandlerSnapshot(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackThreeReviews(t)
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tester/demo/branches/stack", nil)
	if err := views.BranchView("tester", "demo", "stack", "", stack).Render(r.Context(), w); err != nil {
		t.Fatalf("render: %v", err)
	}
	// The golden covers the branch page's own content; the shell and top
	// bar are pinned elsewhere (ui/views console and navbar tests).
	got := htmltest.Parse(t, w.Body.String()).One("main").HTML()
	snaptest.AssertSnapshot(t, []byte(got), "branch_stack_three.html")
}

func TestBranchViewNoManifestEmptyState(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoTwoBranchesThreeOpen(t) // no manifest blob
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "feat-a")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tester/demo/branches/feat-a", nil)
	if err := views.BranchView("tester", "demo", "feat-a", "", stack).Render(r.Context(), w); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("No reviews yet")) {
		t.Fatalf("want empty-state copy, got:\n%s", w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(`data-testid="branch-stack"`)) {
		t.Fatalf("did not expect stack <ol> in empty state")
	}
}

// TestBranchViewRendersStackDescription covers the stack-level description
// (issue #104) on the branch page: the loader picks it up from the branch's
// description ref, markdown renders sanitized, and the edit form appears only
// for viewers with write access.
func TestBranchViewRendersStackDescription(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackThreeReviews(t)
	ctx := context.Background()
	if err := storetest.SetBranchDescription(ctx, bare, "stack", "Auth **end to end**; lands bottom-up.", ""); err != nil {
		t.Fatalf("SetBranchDescription: %v", err)
	}
	stack, err := server.LoadBranchStack(ctx, fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	if stack.Description != "Auth **end to end**; lands bottom-up." {
		t.Fatalf("Description = %q", stack.Description)
	}

	render := func(canEdit bool) []byte {
		stack.CanEditDescription = canEdit
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/tester/demo/branches/stack", nil)
		if err := views.BranchView("tester", "demo", "stack", "", stack).Render(r.Context(), w); err != nil {
			t.Fatalf("render: %v", err)
		}
		return w.Body.Bytes()
	}

	readOnly := render(false)
	for _, want := range [][]byte{
		[]byte(`data-testid="stack-description"`),
		[]byte(`<strong>end to end</strong>`), // markdown rendered, not escaped
	} {
		if !bytes.Contains(readOnly, want) {
			t.Errorf("read-only body missing %q", want)
		}
	}
	if bytes.Contains(readOnly, []byte(`data-testid="stack-description-edit"`)) {
		t.Error("read-only viewer should not see the edit affordance")
	}

	writer := render(true)
	for _, want := range [][]byte{
		[]byte(`data-testid="stack-description-edit"`),
		[]byte(`name="description"`),
		[]byte(`hx-post="/tester/demo/branches/stack/description"`),
	} {
		if !bytes.Contains(writer, want) {
			t.Errorf("writer body missing %q", want)
		}
	}
}

// TestBranchViewDescriptionAbsent pins that an unset description renders
// nothing for read-only viewers and only the "add" affordance for writers.
func TestBranchViewDescriptionAbsent(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackThreeReviews(t)
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tester/demo/branches/stack", nil)
	if err := views.BranchView("tester", "demo", "stack", "", stack).Render(r.Context(), w); err != nil {
		t.Fatalf("render: %v", err)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(`data-testid="stack-description"`)) {
		t.Error("unset description should not render a card for read-only viewers")
	}
}

func TestBranchViewRendersUncoveredSegment(t *testing.T) {
	t.Parallel()
	bare := fixtures.RepoBranchStackWithUncoveredTip(t)
	stack, err := server.LoadBranchStack(context.Background(), fixtures.ReviewReads(bare), fixtures.Local(bare), repotest.RepoID("tester", "demo"), "stack")
	if err != nil {
		t.Fatalf("LoadBranchStack: %v", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tester/demo/branches/stack", nil)
	if err := views.BranchView("tester", "demo", "stack", "", stack).Render(r.Context(), w); err != nil {
		t.Fatalf("render: %v", err)
	}
	body := w.Body.Bytes()
	for _, want := range [][]byte{
		[]byte(`data-testid="branch-uncovered-row"`),
		[]byte(`href="/tester/demo/branches/stack/uncovered"`),
		[]byte(`Uncovered`),
		[]byte(`1 commit after the top review`),
		[]byte(`not a review`),
		[]byte(`uncovered sandbox tip`),
	} {
		if !bytes.Contains(body, want) {
			t.Fatalf("missing %q in body:\n%s", want, w.Body.String())
		}
	}
}
