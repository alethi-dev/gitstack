package commitop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func setupWT(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	must("init", "-q", "-b", "main")
	must("config", "user.name", "t")
	must("config", "user.email", "t@x")
	must("config", "commit.gpgsign", "false")
	must("commit", "--allow-empty", "-m", "seed")
	return dir
}

func writeFile(t *testing.T, dir, path, body string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCommitAttachedAtBranchTip(t *testing.T) {
	wd := setupWT(t)
	writeFile(t, wd, "a.txt", "hi")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()

	res, err := Commit(context.Background(), Opts{Workdir: wd, Message: "add a"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !res.WasAttached {
		t.Errorf("expected attached")
	}
	out, _ := exec.Command("git", "-C", wd, "log", "--format=%s", "-1").Output()
	if !strings.Contains(string(out), "add a") {
		t.Errorf("commit message = %s", out)
	}
}

func TestCommitCreatesInitialCommitOnUnbornBranch(t *testing.T) {
	wd := t.TempDir()
	must := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	must("init", "-q", "-b", "main")
	must("config", "user.name", "t")
	must("config", "user.email", "t@x")
	writeFile(t, wd, "first.txt", "hello\n")
	must("add", "first.txt")

	res, err := Commit(context.Background(), Opts{Workdir: wd, Message: "initial"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !res.WasAttached || res.BranchName != "main" {
		t.Fatalf("result = %+v; want attached main", res)
	}
	if got := strings.TrimSpace(string(mustOut(t, wd, "rev-list", "--count", "HEAD"))); got != "1" {
		t.Fatalf("commit count = %s; want 1", got)
	}
	if got := strings.TrimSpace(string(mustOut(t, wd, "log", "--format=%P", "-1"))); got != "" {
		t.Fatalf("initial commit parents = %q; want none", got)
	}
}

func TestCommitRespectsLocalSigningConfig(t *testing.T) {
	wd := setupWT(t)
	must := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	must("config", "commit.gpgsign", "true")
	must("config", "gpg.format", "openpgp")
	must("config", "gpg.program", "false")
	writeFile(t, wd, "signed.txt", "hi")
	exec.Command("git", "-C", wd, "add", "signed.txt").Run()

	_, err := Commit(context.Background(), Opts{Workdir: wd, Message: "signed"})
	if err == nil {
		t.Fatal("Commit succeeded; want signing failure from gpg.program=false")
	}
	if !strings.Contains(err.Error(), "gpg failed to sign") {
		t.Fatalf("Commit error = %v; want gpg signing failure", err)
	}
}

func mustOut(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func TestCommitRequiresMessage(t *testing.T) {
	wd := setupWT(t)
	writeFile(t, wd, "a.txt", "hi")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	_, err := Commit(context.Background(), Opts{Workdir: wd})
	if err == nil {
		t.Errorf("missing message accepted")
	}
}

func TestCommitRequiresStagedChanges(t *testing.T) {
	wd := setupWT(t)
	pre, _ := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()

	writeFile(t, wd, "a.txt", "hi")
	_, err := Commit(context.Background(), Opts{Workdir: wd, Message: "add a"})
	if !errors.Is(err, ErrNoStagedChanges) {
		t.Fatalf("Commit err = %v; want ErrNoStagedChanges", err)
	}
	post, _ := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output()
	if string(post) != string(pre) {
		t.Fatalf("HEAD moved without staged changes: %s -> %s", pre, post)
	}
}

func TestAmendNoEdit(t *testing.T) {
	wd := setupWT(t)
	writeFile(t, wd, "a.txt", "hi")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	if _, err := Commit(context.Background(), Opts{Workdir: wd, Message: "v1"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wd, "a.txt", "hi2")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	if _, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true}); err != nil {
		t.Fatalf("Amend: %v", err)
	}
	out, _ := exec.Command("git", "-C", wd, "log", "--format=%s", "-1").Output()
	if !strings.Contains(string(out), "v1") {
		t.Errorf("amend lost message: %s", out)
	}
}

func TestCommitResolvesAppendsSidecar(t *testing.T) {
	wd := setupWT(t)
	writeFile(t, wd, "a.txt", "hi")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	_, err := Commit(context.Background(), Opts{
		Workdir: wd, Message: "x", Resolves: []string{"C1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := manifest.LoadPendingResolves(wd)
	if p == nil || len(p.Resolves) != 1 || p.Resolves[0] != "C1" {
		t.Errorf("resolves = %+v", p)
	}
}

func TestAbortWithoutStateReturnsFriendlyError(t *testing.T) {
	wd := setupWT(t)
	err := Abort(context.Background(), wd)
	if err == nil {
		t.Fatal("expected error; got nil")
	}
	if !strings.Contains(err.Error(), "nothing to abort") {
		t.Errorf("error = %q; want 'nothing to abort' substring", err.Error())
	}
	if strings.Contains(err.Error(), "no such file or directory") {
		t.Errorf("error leaks gsstate path: %q", err.Error())
	}
}

// conflictedMidStackAmend detaches at R1's tip on the buildStack fixture and
// amends it so replaying R2's commit conflicts (both sides create c2.txt with
// different content). Returns the workdir, paused on the rebase conflict.
func conflictedMidStackAmend(t *testing.T, resolves []string) string {
	t.Helper()
	wd, c1, _ := buildStack(t)
	if err := manifest.SaveLastBranch(wd, "feature"); err != nil {
		t.Fatal(err)
	}
	mustOut(t, wd, "checkout", "-q", "--detach", c1)
	writeFile(t, wd, "c2.txt", "amended\n")
	mustOut(t, wd, "add", "c2.txt")
	_, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true, Resolves: resolves})
	if !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("Amend err = %v; want ErrRebaseConflict", err)
	}
	return wd
}

// TestAmendConflictContinueCarriesResolves pins the issue #169 hazard: a
// mid-stack amend that pauses on a rebase conflict must not lose its
// --resolves — Continue appends them to the pending-resolves sidecar so they
// still drain on the next push.
func TestAmendConflictContinueCarriesResolves(t *testing.T) {
	wd := conflictedMidStackAmend(t, []string{"01THREAD"})

	// Not yet in the sidecar: the operation may still be aborted.
	if p, _ := manifest.LoadPendingResolves(wd); p != nil && len(p.Resolves) > 0 {
		t.Fatalf("resolves persisted before the rebase finished: %+v", p)
	}

	writeFile(t, wd, "c2.txt", "resolved\n")
	mustOut(t, wd, "add", "c2.txt")
	if _, err := Continue(context.Background(), wd); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	p, _ := manifest.LoadPendingResolves(wd)
	if p == nil || len(p.Resolves) != 1 || p.Resolves[0] != "01THREAD" {
		t.Errorf("pending-resolves after continue = %+v; want [01THREAD]", p)
	}
}

// TestAmendConflictAbortDropsResolves is the abort counterpart: an aborted
// amend never happened, so its --resolves must not survive into the sidecar
// (they would resolve threads whose fix was discarded).
func TestAmendConflictAbortDropsResolves(t *testing.T) {
	wd := conflictedMidStackAmend(t, []string{"01THREAD"})
	if err := Abort(context.Background(), wd); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if p, _ := manifest.LoadPendingResolves(wd); p != nil && len(p.Resolves) > 0 {
		t.Errorf("aborted amend leaked resolves into the sidecar: %+v", p)
	}
}

func TestAmendRecordsPendingForce(t *testing.T) {
	wd := setupWT(t)
	writeFile(t, wd, "a.txt", "hi")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	if _, err := Commit(context.Background(), Opts{Workdir: wd, Message: "v1"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wd, "a.txt", "hi2")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	if _, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true}); err != nil {
		t.Fatal(err)
	}
	pf, _ := manifest.LoadPendingForce(wd)
	if pf == nil || len(pf.Branches) != 1 || pf.Branches[0] != "main" {
		t.Errorf("pending-force = %+v", pf)
	}
}

// TestCommitHooksOnlyWhenAsked: the zero Opts runs no hooks, so a commit gs
// builds for itself never meets the user's; commithooks.All runs them.
func TestCommitHooksOnlyWhenAsked(t *testing.T) {
	wd := setupWT(t)
	hook := filepath.Join(wd, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wd, "a.txt", "a")
	exec.Command("git", "-C", wd, "add", "a.txt").Run()
	if _, err := Commit(context.Background(), Opts{Workdir: wd, Message: "a", Hooks: commithooks.All}); err == nil ||
		!strings.Contains(err.Error(), "pre-commit hook failed") {
		t.Fatalf("Commit with hooks: err = %v, want the pre-commit failure", err)
	}
	if _, err := Commit(context.Background(), Opts{Workdir: wd, Message: "a"}); err != nil {
		t.Fatalf("Commit without hooks: %v", err)
	}
}
