package commithooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHasHookRun(t *testing.T) {
	cases := map[string]bool{
		"git version 2.39.3 (Apple Git-146)": true,
		"git version 2.36.0":                 true,
		"git version 2.45.1.windows.1":       true,
		"git version 3.0.0":                  true,
		"git version 2.35.8":                 false,
		"git version 2.9.5":                  false,
		"":                                   false,
	}
	for in, want := range cases {
		if got := hasHookRun(in); got != want {
			t.Errorf("hasHookRun(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCleanupWhitespace(t *testing.T) {
	cases := map[string]string{
		"subject\n":                                "subject",
		"\n\nsubject  \n\n\n\nbody\t\n\n":          "subject\n\nbody",
		"subject\n\nChange-Id: I123\n":             "subject\n\nChange-Id: I123",
		"   \n\t\n":                                "",
		"# kept, as git commit -m keeps it\nmsg\n": "# kept, as git commit -m keeps it\nmsg",
	}
	for in, want := range cases {
		if got := CleanupWhitespace(in); got != want {
			t.Errorf("CleanupWhitespace(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoneRunsNothing(t *testing.T) {
	r, err := New(context.Background(), t.TempDir(), None)
	if err != nil || r != nil {
		t.Fatalf("New(None) = %v, %v; want nil, nil", r, err)
	}
	// A nil Runner is safe to call.
	if err := r.PreCommit(context.Background()); err != nil {
		t.Fatal(err)
	}
	msg, err := r.Message(context.Background(), "m", "message", "")
	if err != nil || msg != "m" {
		t.Fatalf("Message = %q, %v", msg, err)
	}
	r.PostCommit(context.Background())
}

// both runs fn once through `git hook run` (when this git has it) and once
// through direct execution.
func both(t *testing.T, fn func(t *testing.T)) {
	t.Run("hook-run", func(t *testing.T) {
		if !useHookRun() {
			t.Skip("git before 2.36 has no git hook run")
		}
		fn(t)
	})
	t.Run("direct", func(t *testing.T) {
		orig := useHookRun
		useHookRun = func() bool { return false }
		t.Cleanup(func() { useHookRun = orig })
		fn(t)
	})
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeHook(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func skipWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hooks")
	}
}

func TestPreCommitFailureNamesTheHook(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		writeHook(t, filepath.Join(wd, ".git", "hooks"), "pre-commit", "echo lint failed; exit 3")
		r, err := New(context.Background(), wd, All)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		r.Out = &out
		err = r.PreCommit(context.Background())
		var he *HookError
		if !errors.As(err, &he) || he.Hook != "pre-commit" {
			t.Fatalf("PreCommit err = %v, want a pre-commit HookError", err)
		}
		if !strings.Contains(err.Error(), "exit status 3") {
			t.Errorf("err = %q, want the exit status", err)
		}
		if !strings.Contains(out.String(), "lint failed") {
			t.Errorf("hook output = %q, want it passed through", out.String())
		}
	})
}

func TestHookWithoutShebangRunsUnderShell(t *testing.T) {
	skipWindows(t)
	orig := useHookRun
	useHookRun = func() bool { return false }
	t.Cleanup(func() { useHookRun = orig })
	wd := initRepo(t)
	hooks := filepath.Join(wd, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("echo noshebang; exit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := New(context.Background(), wd, All)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r.Out = &out
	err = r.PreCommit(context.Background())
	var he *HookError
	if !errors.As(err, &he) || !strings.Contains(err.Error(), "exit status 4") {
		t.Fatalf("PreCommit err = %v, want a HookError with exit status 4", err)
	}
	if !strings.Contains(out.String(), "noshebang") {
		t.Errorf("hook output = %q, want it passed through", out.String())
	}
}

func TestHookEnvironmentMatchesGitCommit(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		sub := filepath.Join(wd, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(t.TempDir(), "log")
		writeHook(t, filepath.Join(wd, ".git", "hooks"), "pre-commit",
			`echo "pwd=$(pwd) idx=$GIT_INDEX_FILE ed=$GIT_EDITOR" > `+log)
		r, err := New(context.Background(), sub, All)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.PreCommit(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(log)
		top := git(t, wd, "rev-parse", "--show-toplevel")
		want := "pwd=" + top + " idx=" + filepath.Join(top, ".git", "index") + " ed=:\n"
		if string(got) != want {
			t.Errorf("hook saw %q, want %q", got, want)
		}
	})
}

func TestNoVerifySkipsPreCommitAndCommitMsg(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		hooks := filepath.Join(wd, ".git", "hooks")
		writeHook(t, hooks, "pre-commit", "exit 1")
		writeHook(t, hooks, "commit-msg", "exit 1")
		writeHook(t, hooks, "prepare-commit-msg", `echo "prepared $2" >> "$1"`)
		r, err := New(context.Background(), wd, NoVerify)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.PreCommit(context.Background()); err != nil {
			t.Fatalf("PreCommit under NoVerify: %v", err)
		}
		msg, err := r.Message(context.Background(), "subject", "message", "")
		if err != nil {
			t.Fatalf("Message under NoVerify: %v", err)
		}
		if msg != "subject\nprepared message" {
			t.Errorf("msg = %q, want prepare-commit-msg's edit", msg)
		}
	})
}

func TestMessageHooks(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		hooks := filepath.Join(wd, ".git", "hooks")
		writeHook(t, hooks, "prepare-commit-msg", `printf '%s %s\n' "$2" "$3" > "$(dirname "$1")/args"`)
		writeHook(t, hooks, "commit-msg", `printf '\n\nSigned-off-by: hook\n\n' >> "$1"`)
		r, err := New(context.Background(), wd, All)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := r.Message(context.Background(), "subject  ", "commit", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		if msg != "subject\n\nSigned-off-by: hook" {
			t.Errorf("msg = %q", msg)
		}
		args, _ := os.ReadFile(filepath.Join(wd, ".git", "args"))
		if string(args) != "commit HEAD\n" {
			t.Errorf("prepare-commit-msg args = %q, want \"commit HEAD\"", args)
		}

		// A hook that empties the message aborts the commit.
		writeHook(t, hooks, "commit-msg", `: > "$1"`)
		if _, err := r.Message(context.Background(), "subject", "message", ""); err == nil {
			t.Fatal("emptied message: want an error")
		}

		// A failing commit-msg names itself.
		writeHook(t, hooks, "commit-msg", "exit 1")
		_, err = r.Message(context.Background(), "subject", "message", "")
		var he *HookError
		if !errors.As(err, &he) || he.Hook != "commit-msg" {
			t.Fatalf("err = %v, want a commit-msg HookError", err)
		}
	})
}

func TestUntouchedMessageKeptExactly(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		writeHook(t, filepath.Join(wd, ".git", "hooks"), "commit-msg", "exit 0")
		r, err := New(context.Background(), wd, All)
		if err != nil {
			t.Fatal(err)
		}
		in := "subject  \n\n\nbody"
		msg, err := r.Message(context.Background(), in, "message", "")
		if err != nil || msg != in {
			t.Fatalf("Message = %q, %v; want the input unchanged", msg, err)
		}
	})
}

func TestHooksPathAndNonExecutable(t *testing.T) {
	skipWindows(t)
	both(t, func(t *testing.T) {
		wd := initRepo(t)
		// A relative core.hooksPath is relative to the worktree root, even
		// when gs runs from a subdirectory.
		git(t, wd, "config", "core.hooksPath", "githooks")
		writeHook(t, filepath.Join(wd, "githooks"), "pre-commit", "exit 1")
		// The default hooks folder is no longer consulted.
		writeHook(t, filepath.Join(wd, ".git", "hooks"), "post-commit", "exit 1")
		sub := filepath.Join(wd, "a", "b")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		r, err := New(context.Background(), sub, All)
		if err != nil {
			t.Fatal(err)
		}
		r.Out = &bytes.Buffer{}
		if err := r.PreCommit(context.Background()); err == nil {
			t.Fatal("pre-commit in core.hooksPath did not run")
		}
		// Not executable: ignored, as git ignores it.
		if err := os.Chmod(filepath.Join(wd, "githooks", "pre-commit"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := r.PreCommit(context.Background()); err != nil {
			t.Fatalf("non-executable hook ran: %v", err)
		}
	})
}

func TestOffArgsDisablesHooks(t *testing.T) {
	skipWindows(t)
	wd := initRepo(t)
	git(t, wd, "config", "user.name", "t")
	git(t, wd, "config", "user.email", "t@x")
	writeHook(t, filepath.Join(wd, ".git", "hooks"), "pre-commit", "exit 1")
	if out, err := exec.Command("git", append(append([]string{"-C", wd}, OffArgs()...), "commit", "--allow-empty", "-qm", "x")...).CombinedOutput(); err != nil {
		t.Fatalf("commit with hooks off: %v\n%s", err, out)
	}
}
