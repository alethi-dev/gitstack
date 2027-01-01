// Package rewritehistory is the owner's side of `gs repo rewrite-history`:
// a clone made to be rewritten, a search of the result, and its upload
// (docs/design/2026-12-26-rewrite-landed-history.md).
package rewritehistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
)

const (
	stateFile = "gitstack-rewrite.json"
	// BackupFile is the clone's bundle of the history as it was.
	BackupFile = "before-rewrite.bundle"
	// commitMapFile is where git filter-repo leaves its commit map in a
	// bare repo.
	commitMapFile = "filter-repo/commit-map"
	// prepareTries is how often Prepare starts over when a push moves a ref
	// while it clones.
	prepareTries = 3
	// A stopped git can leave a helper that writes for a moment longer, so
	// RemoveFolder tries again for this long.
	removeFor, removeEvery = 5 * time.Second, 50 * time.Millisecond
)

// FolderLeftError is a clone that could not be deleted. It may hold what
// the rewrite was to remove.
type FolderLeftError struct {
	Dir string
	Err error
}

func (e *FolderLeftError) Error() string {
	return fmt.Sprintf("could not delete %s, which may hold what you are removing; delete it yourself: %v", e.Dir, e.Err)
}

func (e *FolderLeftError) Unwrap() error { return e.Err }

// RemoveFolder deletes a clone, also while a git that was just stopped
// still writes into it.
func RemoveFolder(dir string) error {
	for end := time.Now().Add(removeFor); ; time.Sleep(removeEvery) {
		err := os.RemoveAll(dir)
		if err == nil {
			return nil
		}
		if errors.Is(err, fs.ErrPermission) || time.Now().After(end) {
			return &FolderLeftError{Dir: dir, Err: err}
		}
	}
}

// State is what a clone made by Prepare remembers.
type State struct {
	Server string `json:"server"`
	Repo   string `json:"repo"`
	// Refs is every ref of the repo when the clone was made. The server
	// takes the rewrite only while they still stand there.
	Refs map[string]string `json:"refs"`
}

// ErrNotPrepared is a folder Prepare did not make.
var ErrNotPrepared = &clierr.Error{Code: "rewrite_not_prepared", Msg: "this folder is not a clone made by gs repo rewrite-history prepare",
	Hint: "gs repo rewrite-history prepare <ns>/<name>, then run this inside the folder it makes"}

// Load reads the state of the clone at dir.
func Load(dir string) (*State, error) {
	body, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotPrepared
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(body, &st); err != nil {
		return nil, fmt.Errorf("read %s: %w", stateFile, err)
	}
	return &st, nil
}

// rewritten reports whether a rewrite gives ref a new commit. GitStack
// makes its other refs again itself.
func rewritten(ref string) bool {
	return strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/") || strings.HasPrefix(ref, "refs/lanes/") ||
		strings.HasPrefix(ref, "refs/gitstack/reviews/") && strings.Contains(ref, "/patchsets/")
}

// history is the refs of the clone at dir that a rewrite moves.
func history(ctx context.Context, dir string) (map[string]string, error) {
	out, err := gitexec.Output(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, gitErr("for-each-ref", err)
	}
	refs := parseRefs(out)
	maps.DeleteFunc(refs, func(name, _ string) bool { return !rewritten(name) })
	return refs, nil
}

// parseRefs reads lines of an id and a ref name.
func parseRefs(out string) map[string]string {
	refs := map[string]string{}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) == 2 {
			refs[f[1]] = f[0]
		}
	}
	return refs
}

// names is the ref names as git reads them on its standard input.
func names(refs map[string]string) io.Reader {
	return strings.NewReader(strings.Join(slices.Sorted(maps.Keys(refs)), "\n") + "\n")
}

// Counts is what a prepared clone holds.
type Counts struct{ Branches, Tags, Patchsets int }

func count(refs map[string]string) (c Counts) {
	for name := range refs {
		switch {
		case strings.HasPrefix(name, "refs/tags/"):
			c.Tags++
		case strings.HasPrefix(name, "refs/gitstack/"):
			c.Patchsets++
		default:
			c.Branches++
		}
	}
	return c
}

// Prepare clones every branch, tag, lane and patchset of repo at url into
// dir, which must not exist, and saves the history as it is beside them.
// git's progress goes to progress. A clone that fails is removed.
func Prepare(ctx context.Context, server, repo, url, dir string, progress io.Writer) (_ Counts, err error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return Counts{}, err
	}
	// Made here and not by git init, so that from the start it is known to
	// be this call's to delete, also when git is stopped half way.
	if err := os.Mkdir(dir, 0o700); errors.Is(err, fs.ErrExist) {
		return Counts{}, &clierr.Error{Code: "folder_exists", Msg: dir + " already exists", Hint: "remove it, or name another folder: gs repo rewrite-history prepare " + repo + " <dir>"}
	} else if err != nil {
		return Counts{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, RemoveFolder(dir))
		}
	}()
	if err := run(ctx, "", nil, progress, "init", "--quiet", "--bare", "--template=", dir); err != nil {
		return Counts{}, err
	}
	for _, kv := range [][2]string{
		{"remote.origin.url", url},
		// Without this, git filter-repo --sensitive-data-removal fetches
		// every ref again over the ones chosen here.
		{"remote.origin.mirror", "true"},
		// A plain git push would then replace every ref of the repo.
		{"remote.origin.pushurl", "disabled://use-gs-repo-rewrite-history-submit"},
	} {
		if err := run(ctx, dir, nil, progress, "config", kv[0], kv[1]); err != nil {
			return Counts{}, err
		}
	}
	st := &State{Server: server, Repo: repo}
	for try := 1; ; try++ {
		var moved bool
		if moved, err = st.fetch(ctx, dir, progress); err == nil && !moved {
			break
		}
		if try == prepareTries {
			if err == nil {
				err = &clierr.Error{Code: "refs_moved", Msg: "the repo kept changing while it was cloned", Hint: "gs repo archive " + repo + ", then prepare again; an archived repo can still be rewritten"}
			}
			return Counts{}, err
		}
	}
	refs, err := history(ctx, dir)
	if err != nil {
		return Counts{}, err
	}
	if len(refs) == 0 {
		return Counts{}, &clierr.Error{Code: "repo_empty", Msg: repo + " has no history to rewrite"}
	}
	// git filter-repo works on a repo with one pack.
	if err := run(ctx, dir, nil, progress, "repack", "-a", "-d", "--quiet"); err != nil {
		return Counts{}, err
	}
	if err := run(ctx, dir, names(refs), progress, "bundle", "create", "--quiet", BackupFile, "--stdin"); err != nil {
		return Counts{}, err
	}
	body, err := json.Marshal(st)
	if err != nil {
		return Counts{}, err
	}
	return count(refs), os.WriteFile(filepath.Join(dir, stateFile), body, 0o600)
}

// fetch records the repo's refs and fetches the ones a rewrite moves. moved
// is true when one of them moved in between.
func (st *State) fetch(ctx context.Context, dir string, progress io.Writer) (moved bool, err error) {
	var out bytes.Buffer
	if err := runTo(ctx, dir, nil, &out, progress, "ls-remote", "--refs", "origin"); err != nil {
		return false, err
	}
	st.Refs = parseRefs(out.String())
	want := maps.Clone(st.Refs)
	maps.DeleteFunc(want, func(name, _ string) bool { return !rewritten(name) })
	if len(want) == 0 {
		return false, nil
	}
	var specs strings.Builder
	for _, name := range slices.Sorted(maps.Keys(want)) {
		specs.WriteString("+" + name + ":" + name + "\n")
	}
	// Quiet leaves out the line per ref, of which there is one for every
	// patchset. It takes the progress along, so a terminal asks for that.
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune", "--stdin"}
	if f, ok := progress.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		args = append(args, "--progress")
	}
	if err := run(ctx, dir, strings.NewReader(specs.String()), progress, append(args, "origin")...); err != nil {
		return false, err
	}
	out.Reset()
	if err := runTo(ctx, dir, nil, &out, progress, "ls-remote", "--symref", "origin", "HEAD"); err != nil {
		return false, err
	}
	if f := strings.Fields(out.String()); len(f) > 1 && f[0] == "ref:" {
		if err := run(ctx, dir, nil, progress, "symbolic-ref", "HEAD", f[1]); err != nil {
			return false, err
		}
	}
	got, err := history(ctx, dir)
	return !maps.Equal(got, want), err
}

func run(ctx context.Context, dir string, stdin io.Reader, stderr io.Writer, args ...string) error {
	return runTo(ctx, dir, stdin, stderr, stderr, args...)
}

// runTo runs git in dir. Replace refs, which git filter-repo leaves for the
// old ids, are off: every id means the commit it names.
func runTo(ctx context.Context, dir string, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects"}, args...)...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		return gitErr(args[0], err)
	}
	return nil
}

func gitErr(verb string, err error) error { return fmt.Errorf("git %s: %w", verb, err) }
