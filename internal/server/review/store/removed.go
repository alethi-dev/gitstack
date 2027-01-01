package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RemovedError refuses objects that a history rewrite took out of a repo:
// an old clone or branch brings the commits back, and the same change
// rebased onto the new history brings the files.
type RemovedError struct {
	// Commits and Files are the ids of the ones found, sorted.
	Commits, Files []string
	// At is when the newest rewrite was applied.
	At time.Time
}

func (e *RemovedError) Error() string {
	what := "a file"
	ids := e.Files
	if len(e.Commits) > 0 {
		what, ids = "commits", e.Commits
	}
	return fmt.Sprintf("%s the owner removed from this repo's history on %s (%s)", what, e.At.UTC().Format("2 Jan 2006"), short(ids))
}

func short(ids []string) string {
	const most = 3
	out := make([]string, 0, most)
	for _, id := range ids[:min(len(ids), most)] {
		out = append(out, id[:min(len(id), 12)])
	}
	s := strings.Join(out, ", ")
	if n := len(ids) - most; n > 0 {
		s += fmt.Sprintf(" and %d more", n)
	}
	return s
}

// removedChunk is how many ids CheckRemoved asks for at once.
const removedChunk = 20_000

// CheckRemoved returns a *RemovedError when any of the objects ids is a
// commit or file that a rewrite of repo's history removed and nobody let
// back in. Every way objects can enter a repo asks it.
func CheckRemoved(ctx context.Context, repo Repo, ids []string) error {
	admin := Rewrites()
	if admin == nil {
		return nil
	}
	found := &RemovedError{}
	for chunk := range slices.Chunk(ids, removedChunk) {
		commits, err := admin.RewrittenCommits(ctx, repo, chunk)
		if err != nil {
			return err
		}
		for sha := range commits {
			found.Commits = append(found.Commits, sha)
		}
		files, err := admin.RemovedBlobs(ctx, repo, chunk)
		if err != nil {
			return err
		}
		found.Files = append(found.Files, files...)
	}
	if len(found.Commits)+len(found.Files) == 0 {
		return nil
	}
	slices.Sort(found.Commits)
	slices.Sort(found.Files)
	all, err := admin.Rewrites(ctx, repo)
	if err != nil {
		return err
	}
	for _, rw := range all {
		if (rw.State == RewriteSwitched || rw.State == RewriteDone) && rw.AppliedAt.After(found.At) {
			found.At = rw.AppliedAt
		}
	}
	return found
}
