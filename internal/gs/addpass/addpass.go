// Package addpass implements `gs add`, `gs rm` and `gs mv` as passthroughs
// to `git add`, `git rm` and `git mv`. No manifest interaction, no extra
// output. The user's stdin/stdout/stderr are wired straight through so
// `git add -p` etc. work unchanged.
//
// Two additions over plain git. Paths naming repo config in .gitstack/
// (policy.toml, checks.toml) are staged with -f: gs ignores the
// bookkeeping beside them, and older clones (or a repo .gitignore listing
// /.gitstack/) ignore the whole directory, so plain `git add` would refuse
// the file and send people reaching for raw `git add -f`. And a path naming
// that bookkeeping (.gitstack/branch-reviews.json and the files beside it)
// is refused, so no verb here can stage, delete or move the manifest; only
// gs rm --cached, which leaves the file on disk, may untrack one a repo
// committed.
package addpass

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func Run(ctx context.Context, workdir string, args []string) error {
	flags, paths := splitArgs(args)
	resolve := resolver(ctx, workdir)
	if err := refuseBookkeeping(resolve, paths); err != nil {
		return err
	}
	config, rest := splitConfig(resolve, paths)
	if len(config) == 0 {
		return gitVerb(ctx, workdir, "add", args)
	}
	forced := append(append(append([]string{}, flags...), "-f", "--"), config...)
	if err := gitVerb(ctx, workdir, "add", forced); err != nil {
		return err
	}
	if len(rest) == 0 {
		return nil
	}
	return gitVerb(ctx, workdir, "add", append(append(append([]string{}, flags...), "--"), rest...))
}

// Remove implements `gs rm`: git rm, refusing any path that names gs's
// bookkeeping in .gitstack/. With --cached git only drops the path from the
// index and leaves the file on disk, which is how a repo that committed a
// file at a bookkeeping path stops tracking it (gs ignores such a file), so
// that form is passed through.
func Remove(ctx context.Context, workdir string, args []string) error {
	flags, paths := splitArgs(args)
	if !slices.Contains(flags, "--cached") {
		if err := refuseBookkeeping(resolver(ctx, workdir), paths); err != nil {
			return err
		}
	}
	return gitVerb(ctx, workdir, "rm", args)
}

// Move implements `gs mv`: git mv, refusing a source or destination that
// names gs's bookkeeping in .gitstack/. Moving the .gitstack directory
// itself is refused too: git renames the directory on disk, and the
// manifest beside the config would go with it.
func Move(ctx context.Context, workdir string, args []string) error {
	_, paths := splitArgs(args)
	if len(paths) >= 2 {
		resolve := resolver(ctx, workdir)
		srcs, dst := paths[:len(paths)-1], paths[len(paths)-1]
		for _, s := range srcs {
			if p, ok := resolve(s); ok && p == manifest.Dir {
				return refusal(s)
			}
		}
		if err := refuseBookkeeping(resolve, srcs); err != nil {
			return err
		}
		if p, ok := resolve(dst); ok {
			if p == manifest.Dir {
				// Moving into .gitstack/: each source lands under its own name.
				for _, s := range srcs {
					if isBookkeeping(manifest.Dir + "/" + path.Base(filepath.ToSlash(s))) {
						return refusal(dst + "/" + filepath.Base(s))
					}
				}
			} else if isBookkeeping(p) {
				return refusal(dst)
			}
		}
	}
	return gitVerb(ctx, workdir, "mv", args)
}

func gitVerb(ctx context.Context, workdir, verb string, args []string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workdir, verb}, args...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w", verb, err)
	}
	return nil
}

// splitArgs separates a git verb's options from its pathspecs: everything
// after "--", and every argument that is not an option.
func splitArgs(args []string) (flags, paths []string) {
	for i, a := range args {
		if a == "--" {
			paths = append(paths, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			continue
		}
		paths = append(paths, a)
	}
	return flags, paths
}

// splitConfig pulls out the literal pathspecs that name repo config.
// config is nil when there is nothing to force, in which case the
// arguments go to git untouched.
func splitConfig(resolve func(string) (string, bool), paths []string) (config, rest []string) {
	for _, p := range paths {
		if rp, ok := resolve(p); ok && manifest.IsConfigPath(rp) {
			config = append(config, p)
			continue
		}
		rest = append(rest, p)
	}
	if len(config) == 0 {
		return nil, nil
	}
	return config, rest
}

// refuseBookkeeping returns an error naming the first literal pathspec in
// paths that names gs's bookkeeping in .gitstack/.
func refuseBookkeeping(resolve func(string) (string, bool), paths []string) error {
	for _, p := range paths {
		if rp, ok := resolve(p); ok && isBookkeeping(rp) {
			return refusal(p)
		}
	}
	return nil
}

func refusal(p string) error {
	return fmt.Errorf("%s is gs's own bookkeeping (.gitstack/branch-reviews.json and the files beside it); gs never stages, deletes or moves it. Only the .toml config files, policy.star and issue_templates/ in .gitstack/ are committed", p)
}

// isBookkeeping reports whether the repo-relative path p is a file gs keeps
// in .gitstack/ for itself: anything there but the committed config.
func isBookkeeping(p string) bool {
	name, ok := strings.CutPrefix(p, manifest.Dir+"/")
	return ok && name != "" && !manifest.IsConfigPath(p)
}

// resolver returns a function that resolves a literal pathspec to a clean
// path relative to the repo root. It reports false for pathspec magic
// (":(glob)..."), a path outside the repo, or a workdir git cannot place.
// git is asked where the workdir sits once, on first use.
func resolver(ctx context.Context, workdir string) func(string) (string, bool) {
	var prefix, top string
	var placed, failed bool
	place := func() bool {
		if !placed {
			placed = true
			out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--show-toplevel", "--show-prefix").Output()
			lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
			if err != nil || len(lines) == 0 {
				failed = true
				return false
			}
			top = lines[0]
			if len(lines) > 1 {
				prefix = lines[1]
			}
		}
		return !failed
	}
	return func(p string) (string, bool) {
		if strings.HasPrefix(p, ":") || !place() {
			return "", false
		}
		if filepath.IsAbs(p) {
			// git prints the top with symlinks resolved (macOS /var is
			// /private/var); resolve p's folder the same way.
			if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
				p = filepath.Join(dir, filepath.Base(p))
			}
			rel, err := filepath.Rel(top, p)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", false
			}
			return path.Clean(filepath.ToSlash(rel)), true
		}
		return path.Clean(prefix + filepath.ToSlash(p)), true
	}
}
