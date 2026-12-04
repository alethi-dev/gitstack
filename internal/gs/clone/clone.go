// Package clone wraps `git clone`.
//
// `gs clone <ns>/<name>` is translated to a full server URL; bare `git@`
// or `http(s)://` URLs are passed through unchanged. Either way the clone is
// a full one unless --partial (or --sparse) asks for a partial one. The bare-side
// pre/post-receive stubs are installed at repo-create time, not at clone
// time.
package clone

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// BuildCloneURL turns a server origin like "http://host:8080" and a
// (ns, name) pair into a smart-HTTP clone URL ".../<ns>/<name>.git".
func BuildCloneURL(server, ns, name string) string {
	return strings.TrimRight(server, "/") + "/" + ns + "/" + name + ".git"
}

// IsPassThroughURL reports whether the arg should be passed straight to
// `git clone` without rewriting.
func IsPassThroughURL(arg string) bool {
	return strings.HasPrefix(arg, "http://") ||
		strings.HasPrefix(arg, "https://") ||
		strings.HasPrefix(arg, "git@") ||
		strings.HasPrefix(arg, "ssh://") ||
		strings.HasPrefix(arg, "file://")
}

// PartialFilter is the object filter a partial clone asks for: every commit
// and folder listing, but file contents only for the files checked out. git
// fetches any other version from the server the first time a command reads
// it.
const PartialFilter = "blob:none"

// Options shape a clone of a GitStack-hosted repo.
type Options struct {
	// Partial leaves out file versions the checkout does not need; git
	// fetches each from the server the first time a command reads it. The
	// default is a full clone for now: today's repos are small, and a full
	// clone keeps blame, history search and old checkouts working offline.
	Partial bool
	// Sparse limits the checkout to these folders (git's cone mode). It
	// implies Partial, so files outside the folders are not downloaded
	// either. Empty checks out everything.
	Sparse []string
}

// Args returns the `git clone` flags for opts, placed before the URL.
func (o Options) Args() []string {
	var out []string
	if o.Partial || len(o.Sparse) > 0 {
		out = append(out, "--filter="+PartialFilter)
	}
	if len(o.Sparse) > 0 {
		out = append(out, "--sparse")
	}
	return out
}

// Run executes `git clone <args...>`.
func Run(ctx context.Context, args ...string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: clone <url> [dir]")
	}
	// "--": the URL (a server's clone_url for gs repo create --clone) is
	// never read as an option.
	return git(ctx, append([]string{"clone", "--"}, args...)...)
}

// RunWith clones url into dir (dir may be empty: git picks the name) as
// opts asks, then narrows the checkout to opts.Sparse.
func RunWith(ctx context.Context, opts Options, url, dir string) error {
	args := append([]string{"clone"}, opts.Args()...)
	args = append(args, "--", url)
	if dir != "" {
		args = append(args, dir)
	}
	if err := git(ctx, args...); err != nil {
		return err
	}
	if len(opts.Sparse) == 0 {
		return nil
	}
	workdir := dir
	if workdir == "" {
		workdir = WorkdirForArgs(url)
	}
	return git(ctx, append([]string{"-C", workdir, "sparse-checkout", "set", "--cone", "--"}, opts.Sparse...)...)
}

func git(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

func WorkdirForArgs(args ...string) string {
	if len(args) >= 2 {
		return args[1]
	}
	if len(args) == 0 {
		return ""
	}
	url := strings.TrimSuffix(strings.TrimRight(args[0], "/"), ".git")
	if url == "" {
		return ""
	}
	name := path.Base(url)
	if name == "." || name == "/" {
		return ""
	}
	return filepath.Clean(name)
}
