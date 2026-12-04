package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/rangeparse"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestEnsureNoUserChangesForPushPropagatesBookkeepingRootError(t *testing.T) {
	wd := bookkeepingRootFailureDir(t)
	if err := ensureNoUserChangesForPush(context.Background(), wd); err == nil {
		t.Fatal("ensureNoUserChangesForPush() = nil; want the state-root error")
	}
}

func bookkeepingRootFailureDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	wd := filepath.Join(root, "nested")
	if err := os.Mkdir(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *\" status \"*) echo '?? .gitstack/test'; exit 0;;\nesac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return wd
}

func plainRenderer(buf *bytes.Buffer) *render.Renderer {
	return render.New(buf, render.Options{Plain: true})
}

// TestExtendedReviewNote covers the hint printed after a plain `gs commit`
// that joined the topmost review.
func TestExtendedReviewNote(t *testing.T) {
	const want = `extended R31; use 'gs commit --review -t "<title>"' to start a new review on top instead`
	cases := []struct {
		name string
		res  *commitop.Result
		want string
	}{
		{"attached into a top review", &commitop.Result{WasAttached: true, ReviewID: "R31"}, want},
		{"attached but in the uncovered region", &commitop.Result{WasAttached: true, ReviewID: ""}, ""},
		{"mid-stack insert (detached)", &commitop.Result{WasAttached: false, ReviewID: "R31"}, ""},
		{"no result", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := extendedReviewNote(c.res); got != c.want {
				t.Errorf("extendedReviewNote() = %q; want %q", got, c.want)
			}
		})
	}
}

// TestCarveFailedErr covers the recovery hint wrapped around a `gs commit
// --review` carve failure: the commit exists, so the hint must point at the
// bare `gs review create` recovery. Errors that already carry a next: hint
// pass through by identity.
func TestCarveFailedErr(t *testing.T) {
	const sha = "abcdef1234567890"

	got := carveFailedErr(sha, "R1 first", nil, "", errors.New("no such branch on server (branch_not_found)"))
	msg := got.Error()
	for _, want := range []string{
		"abcdef123456",
		"branch_not_found",
		"commit",
		`next: gs review create -t "R1 first"`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("wrapped error missing %q; got %q", want, msg)
		}
	}

	// Declared --fixes ride along in the recovery hint so following it keeps
	// the issue link.
	got = carveFailedErr(sha, "R1 first", []string{"#121", "I122"}, "", errors.New("boom"))
	if msg := got.Error(); !strings.Contains(msg, `gs review create -t "R1 first" --fixes '#121' --fixes I122`) {
		t.Errorf("recovery hint should carry --fixes flags; got %q", msg)
	}

	// So does --automerge, so following the hint still turns it on.
	got = carveFailedErr(sha, "R1 first", []string{"#121"}, " --automerge", errors.New("boom"))
	if msg := got.Error(); !strings.Contains(msg, `gs review create -t "R1 first" --fixes '#121' --automerge`) {
		t.Errorf("recovery hint should carry --automerge; got %q", msg)
	}

	// A recovery error with its own hint is not double-wrapped.
	rec := repostate.RecoveryErr("push rejected", "gs sync")
	if got := carveFailedErr(sha, "T", nil, "", rec); got != rec {
		t.Errorf("recovery error was re-wrapped: %v", got)
	}

	// An archived repo refuses the carve until it is unarchived, so the
	// hint unarchives first and keeps the code.
	archived := &reviewclient.APIError{Status: 403, Code: reviewclient.CodeRepoArchived, Message: "o/r is archived, so it is read-only"}
	got = carveFailedErr(sha, "T", nil, "", archived)
	if msg := got.Error(); !strings.Contains(msg, `next: gs repo unarchive   (repo owners; the commit is safe), then gs review create -t "T"`) {
		t.Errorf("archived refusal should hint unarchive first; got %q", msg)
	}
	if code := clierr.Code(got); code != reviewclient.CodeRepoArchived {
		t.Errorf("archived refusal code = %q, want %q", code, reviewclient.CodeRepoArchived)
	}

	// A recovery error without a hint still gains the carve hint.
	bare := repostate.RecoveryErr("something broke", "")
	if got := carveFailedErr(sha, "T", nil, "", bare); got == bare || !strings.Contains(got.Error(), "next: gs review create") {
		t.Errorf("hintless recovery error should gain the carve hint; got %v", got)
	}
}

// TestPostCarvePushErr covers the wrapper for a failed post-carve push shared
// by `gs commit --review` and bare `gs review create`. The carve already
// succeeded, so the recovery must be `gs push` (never a re-carve), and the
// message must not claim the carve failed. A recovery error that already
// carries its own hint keeps its code and hint, so it never gains a second,
// contradictory next: line, but its message still says the review exists.
// Every result carries the created review for the --json envelope.
func TestPostCarvePushErr(t *testing.T) {
	created := &createdReviewJSON{ReviewID: "R1", URL: "https://gs.example/reviews/R1", Position: 1, PushDeferred: true}
	got := postCarvePushErr("R1 first", created, errors.New("connection refused"))
	msg := got.Error()
	for _, want := range []string{"R1 first", "pushing it failed", "next: gs push"} {
		if !strings.Contains(msg, want) {
			t.Errorf("wrapped error missing %q; got %q", want, msg)
		}
	}
	if strings.Contains(msg, "carving") {
		t.Errorf("a post-carve push failure must not claim the carve failed; got %q", msg)
	}
	var wr *clierr.WithReview
	if !errors.As(got, &wr) {
		t.Fatalf("error does not carry the created review: %#v", got)
	}
	if r, ok := wr.Review.(*createdReviewJSON); !ok || *r != (createdReviewJSON{ReviewID: "R1", URL: "https://gs.example/reviews/R1", Position: 1}) {
		t.Errorf("review = %#v; want only review_id, url and position", wr.Review)
	}

	// A recovery error with its own hint keeps its code and hint: the
	// uncommitted-changes gate keeps its own recovery instead of gaining a
	// bogus `gs push`, and its message says the review was created.
	rec := repostate.CodedRecoveryErr("uncommitted_changes", "uncommitted changes are not pushed", "gs add <files> && gs commit")
	got = postCarvePushErr("x", created, rec)
	d := clierr.Describe(got)
	if d.Code != "uncommitted_changes" || d.Hint != "gs add <files> && gs commit" {
		t.Errorf("Describe = %+v; want code uncommitted_changes and the gate's hint", d)
	}
	if !strings.HasPrefix(d.Message, `the review "x" was created`) {
		t.Errorf("message = %q", d.Message)
	}
}

// TestTranslateCreateRangeErr covers the empty-uncovered error rewrite.
func TestTranslateCreateRangeErr(t *testing.T) {
	// Generic errors pass through by identity.
	generic := errors.New("boom")
	if got := translateCreateRangeErr(generic); got != generic {
		t.Errorf("generic error was altered: %v", got)
	}

	// The empty-uncovered sentinel becomes an explanation that points at --review.
	got := translateCreateRangeErr(rangeparse.ErrNoUncoveredCommits)
	if got == nil {
		t.Fatal("want a translated error; got nil")
	}
	msg := got.Error()
	for _, want := range []string{"already covered", "--review", "next:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("translated message missing %q; got %q", want, msg)
		}
	}
}

func TestPrintPushResult_Patchsets(t *testing.T) {
	var buf bytes.Buffer
	printPushResult(plainRenderer(&buf), &push.Result{
		Patchsets: []push.Patchset{{ReviewID: "R29", Num: 2, Kind: "force_push", PushID: "P39"}},
	}, false)
	if got, want := buf.String(), "R29 patchset 2 (revised) P39\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPrintPushResult_PushedBranch(t *testing.T) {
	var buf bytes.Buffer
	printPushResult(plainRenderer(&buf), &push.Result{Branch: "feat", NoManifest: true}, false)
	if got, want := buf.String(), "pushed branch feat\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// A push the server committed but could not record yet (its review storage
// was down) says so; it used to print nothing and exit 0.
func TestPrintPushResult_SavedButUnrecorded(t *testing.T) {
	var buf bytes.Buffer
	printPushResult(plainRenderer(&buf), &push.Result{Branch: "feat",
		RecordNotices: []string{"the push is saved; its review records will be written shortly"}}, false)
	if got, want := buf.String(), "warning: the push is saved; its review records will be written shortly\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPrintWriteConfirm(t *testing.T) {
	var buf bytes.Buffer
	r := plainRenderer(&buf)

	printWriteConfirm(r, "committed", "abcdef1234567", "add the thing")
	if got, want := buf.String(), "committed abcdef1  add the thing\n"; got != want {
		t.Fatalf("with subject: got %q want %q", got, want)
	}

	buf.Reset()
	printWriteConfirm(r, "amended", "abcdef1234567", "")
	if got, want := buf.String(), "amended abcdef1\n"; got != want {
		t.Fatalf("no subject: got %q want %q", got, want)
	}
}
