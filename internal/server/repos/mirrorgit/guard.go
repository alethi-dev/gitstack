package mirrorgit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Fetch runs one git fetch from GitHub in bare: options, then the remote,
// then refspecs. Every fetch into a repo goes through it.
//
// A repo whose history was rewritten takes no object back that the rewrite
// removed, and GitHub may still have them all. There the fetch goes to a
// scratch repo first, which borrows bare's objects, so only new ones come.
// Those are checked, and bare then fetches from the scratch repo what it
// would have fetched from GitHub. A refusal is a *store.RemovedError, and
// bare has none of the objects.
//
// Whether the repo was rewritten is read off ctx, which carries the
// repo's write.
func Fetch(ctx context.Context, bare string, args ...string) error {
	repoID := repolock.MovedRepo(ctx)
	if repoID == "" {
		_, err := gitNetOut(ctx, bare, append([]string{"fetch"}, args...)...)
		return err
	}
	at := 0
	for at < len(args) && strings.HasPrefix(args[at], "-") {
		at++
	}
	if at == len(args) {
		return fmt.Errorf("fetch: no remote in %d arguments", len(args))
	}
	options, remote, specs := args[:at], args[at], args[at+1:]
	scratch, err := repolock.WorkDir("fetch")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	// The scratch repo is no part of the write: its refs are its own.
	sctx := gitcmd.WithLease(ctx, nil)
	if _, err := gitOut(sctx, scratch, "init", "--quiet", "--bare"); err != nil {
		return err
	}
	from := append([]string{"fetch", "--no-tags", "--no-write-fetch-head", remote}, mirrored(specs)...)
	cmd := netCommand(sctx, scratch, from...)
	objects := filepath.Join(bare, "objects")
	cmd.Env = append(cmd.Env, gitcmd.AlternatesEnv(objects))
	if out, err := cmd.CombinedOutput(); err != nil {
		return netError(from, err, out)
	}
	// Without the alternate, the scratch repo's objects are the new ones.
	ids, err := gitOut(sctx, scratch, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objectname)")
	if err != nil {
		return err
	}
	if err := store.CheckRemoved(ctx, store.Repo{ID: repoID, Bare: bare}, strings.Fields(ids)); err != nil {
		return fmt.Errorf("the fetch from GitHub brings back %w", err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "objects", "info", "alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return err
	}
	if _, err := gitOut(sctx, scratch, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		return err
	}
	_, err = gitNetOut(ctx, bare, append(append([]string{"fetch"}, options...), append([]string{scratch}, specs...)...)...)
	return err
}

// mirrored are specs with each source kept under its own name, so that a
// fetch from the repo they fill reads as one from the remote does. A
// commit fetched by its id gets a ref to hold it.
func mirrored(specs []string) []string {
	out := make([]string, len(specs))
	for i, spec := range specs {
		src, _, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		dst := src
		if !strings.HasPrefix(src, "refs/") {
			dst = "refs/fetched/" + src
		}
		out[i] = "+" + src + ":" + dst
	}
	return out
}
