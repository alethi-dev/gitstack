//go:build mage

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// ui dispatches the UI/asset pipeline subcommands (space-separated, mirroring
// the old Makefile `ui-*` targets: `make ui-build` → `mage ui build`).
func ui(ctx context.Context) error {
	sub, _ := GetConfig(ctx).sub()
	switch sub {
	case "-h", "--help", "help":
		return helpFor("ui")
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "build", "":
		return uiBuild(ctx, root)
	case "gen":
		return templGenerate(ctx, root)
	case "vite":
		return uiVite(ctx, root)
	case "bundle-check", "bundlecheck":
		return uiBundleCheck(ctx, root)
	case "dev":
		return uiDev(ctx, root)
	case "test", "e2e":
		release, err := acquireTestSlot(ctx, root, "mage ui "+sub)
		if err != nil {
			return err
		}
		defer release()
		if sub == "test" {
			return uiTest(ctx, root)
		}
		return uiE2E(ctx, root)
	default:
		return unknownSub("ui", sub)
	}
}

// uiTest runs the UI Go handler tests plus vitest, capped as `mage test`
// is (testProcs): at most procs packages and parallel tests at once, and
// as many vitest workers.
func uiTest(ctx context.Context, root string) error {
	procs, err := testProcs()
	if err != nil {
		return err
	}
	if err := templGenerate(ctx, root); err != nil {
		return err
	}
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	n := strconv.Itoa(procs)
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...),
		cmd.WithCMD("go", "test", "-p", n, "-parallel", n, "./ui/...")); err != nil {
		return err
	}
	return cmd.Run(ctx, cmd.WithDir(filepath.Join(root, "ui")), cmd.WithCMD("bun", "run", "test", "--maxWorkers="+n))
}

// uiE2E runs the browser end-to-end tests (build-tagged; needs built
// assets), with the same cap as `mage test` (testProcs).
func uiE2E(ctx context.Context, root string) error {
	procs, err := testProcs()
	if err != nil {
		return err
	}
	if err := templGenerate(ctx, root); err != nil {
		return err
	}
	if err := uiVite(ctx, root); err != nil {
		return err
	}
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	n := strconv.Itoa(procs)
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...),
		cmd.WithCMD("go", "test", "-tags", "e2e", "-p", n, "-parallel", n, "./ui/e2e/..."))
}

// uiDev runs the parallel watch loop: templ --watch + vite dev server +
// tailwind --watch + air (Go reload). Ctrl-C tears the whole group down.
// Ports the Makefile `ui-dev` target (sessions persist in the database, so no
// GS_SESSIONS_FILE is needed).
func uiDev(ctx context.Context, root string) error {
	uiDir := filepath.Join(root, "ui")
	specs := []struct {
		dir  string
		env  []string
		name string
		args []string
	}{
		{root, nil, "go", []string{"tool", "templ", "generate", "--watch"}},
		{uiDir, nil, "npm", []string{"run", "dev"}},
		{uiDir, nil, "bun", []string{"run", "watch:css"}},
		{uiDir, nil, "bun", []string{"run", "watch:review-css"}},
		{uiDir, nil, "bun", []string{"run", "watch:site-css"}},
		{root, []string{"GS_UI_DEV_DIST=http://localhost:5173"}, "air", nil},
	}

	sctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var procs []*exec.Cmd
	teardown := func() {
		for _, c := range procs {
			if c.Process != nil {
				_ = syscall.Kill(-c.Process.Pid, syscall.SIGTERM) // whole process group
			}
		}
	}
	for _, s := range specs {
		c := exec.Command(s.name, s.args...)
		c.Dir = s.dir
		c.Env = append(os.Environ(), s.env...)
		c.Stdout, c.Stderr, c.Stdin = os.Stdout, os.Stderr, os.Stdin
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			teardown()
			return errors.Wrapf(err, "start %s", s.name)
		}
		procs = append(procs, c)
	}

	// Wait until interrupted or any child exits, then tear the group down.
	exited := make(chan struct{}, len(procs))
	for _, c := range procs {
		go func(c *exec.Cmd) { _ = c.Wait(); exited <- struct{}{} }(c)
	}
	select {
	case <-sctx.Done():
	case <-exited:
	}
	teardown()
	return nil
}

// Fmt formats Go and TS in place.
func Fmt(ctx context.Context) error {
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("golangci-lint", "fmt", "./...")); err != nil {
		return err
	}
	return cmd.Run(ctx, cmd.WithDir(filepath.Join(root, "ui")), cmd.WithCMD("bun", "run", "format"))
}

// --- shared build steps (also used by buildBinaries in server.go) ---

func templGenerate(ctx context.Context, root string) error {
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("go", "tool", "templ", "generate"))
}

// uiVite builds the product bundle. Vite's emptyOutDir wipes ui/static/dist,
// deleting the tracked .gitkeep that holds the dir open for `//go:embed`; we
// recreate it so `git status` stays clean.
func uiVite(ctx context.Context, root string) error {
	uiDir := filepath.Join(root, "ui")
	if err := cmd.Run(ctx, cmd.WithDir(uiDir), cmd.WithCMD("bun", "install", "--frozen-lockfile")); err != nil {
		return errors.Wrap(err, "bun install (ui)")
	}
	if err := cmd.Run(ctx, cmd.WithDir(uiDir), cmd.WithCMD("bun", "run", "build")); err != nil {
		return errors.Wrap(err, "vite build (ui)")
	}
	// build:css (chained in `bun run build`) writes the embedded base,
	// review, and site stylesheets. If any is missing or empty the server
	// would serve an unstyled UI, so fail the build loudly here rather than
	// shipping it.
	for _, name := range []string{"app.css", "review.css", "site.css"} {
		css := filepath.Join(uiDir, "static", "css", name)
		if info, err := os.Stat(css); err != nil || info.Size() == 0 {
			return errors.Errorf("ui build: %s missing or empty after `bun run build` (did build:css run?)", css)
		}
	}
	return touchGitkeep(filepath.Join(uiDir, "static", "dist", ".gitkeep"))
}

func uiBundleCheck(ctx context.Context, root string) error {
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("./ui/scripts/check-bundle-budgets.sh"))
}

// uiBuild is the full UI build: templ gen + vite + budget check + go build.
// Shared by `mage ui build` and buildBinaries.
func uiBuild(ctx context.Context, root string) error {
	if err := templGenerate(ctx, root); err != nil {
		return err
	}
	if err := uiVite(ctx, root); err != nil {
		return err
	}
	if err := uiBundleCheck(ctx, root); err != nil {
		return err
	}
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("go", "build", "./..."))
}

// touchGitkeep ensures an (empty) .gitkeep exists at path, recreating it after
// a bundler wipes its parent directory.
func touchGitkeep(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE, 0o644)
	if err != nil {
		return errors.Wrapf(err, "touch %s", path)
	}
	return f.Close()
}
