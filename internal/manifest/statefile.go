package manifest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// gs keeps its state in Dir, inside the working tree, so a repo can commit
// files or symlinks at the same paths. Every read, write and removal of
// that state goes through the helpers here, which hold two rules:
//
//   - A symlink is never followed. Dir and the history folder in it must be
//     real directories, and a state file that is a symlink is not read. A
//     write renames a new file into place and a removal unlinks, so neither
//     reaches through a symlinked file to its target.
//   - A state file git tracks belongs to the repo, not to this clone. Reads
//     treat it as absent (with a warning), writes refuse, and removals leave
//     it in place. A tracked path counts when it is the same file gs opens,
//     however git spells it (see trackedAs).

// UnsafeStateError reports a path in Dir gs will not use as its state.
type UnsafeStateError struct {
	Path   string // repo-relative, slash-separated
	Reason string // "is a symlink", "is committed to this repo", ...
}

func (e *UnsafeStateError) Error() string {
	return fmt.Sprintf("%s %s, so gs will not use it for its own state; remove it (if the repo commits it: gs rm --cached %s, then commit)",
		e.Path, e.Reason, e.Path)
}

// SaveState writes body to name in workdir's state folder, with the same
// checks as gs's own sidecars. For state kept by other packages, such as
// autostack's record of its fixes.
func SaveState(workdir, name string, body []byte) error {
	root, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return err
	}
	return writeState(root, name, body)
}

// stateDir returns root's state folder after checking it is a real
// directory. With create a missing folder is made; without, a missing
// folder is an error wrapping os.ErrNotExist.
func stateDir(root string, create bool) (string, error) {
	dir := filepath.Join(root, Dir)
	err := realDir(dir, Dir)
	if err == nil || !create || !errors.Is(err, os.ErrNotExist) {
		return dir, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return dir, realDir(dir, Dir)
}

// realDir refuses path (rel names it in errors) unless it is a directory
// and not a symlink.
func realDir(path, rel string) error {
	fi, err := os.Lstat(path)
	switch {
	case err != nil:
		return err
	case fi.Mode()&os.ModeSymlink != 0:
		return &UnsafeStateError{Path: rel, Reason: "is a symlink"}
	case !fi.IsDir():
		return &UnsafeStateError{Path: rel, Reason: "is not a directory"}
	}
	return nil
}

// readState reads name from root's state folder. A missing file, or one
// the repo commits, returns an error wrapping os.ErrNotExist.
func readState(root, name string) ([]byte, error) {
	dir, err := stateDir(root, false)
	if err != nil {
		return nil, err
	}
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	rel := Dir + "/" + name
	tracked, err := trackedAs(root, rel)
	if err != nil {
		return nil, err
	}
	if tracked != "" {
		warnCommitted(tracked)
		return nil, fmt.Errorf("%s is committed to this repo: %w", tracked, os.ErrNotExist)
	}
	if !fi.Mode().IsRegular() {
		reason := "is not a regular file"
		if fi.Mode()&os.ModeSymlink != 0 {
			reason = "is a symlink"
		}
		return nil, &UnsafeStateError{Path: rel, Reason: reason}
	}
	return os.ReadFile(p)
}

// writeState atomically replaces name in root's state folder with body,
// creating the folder if needed. It refuses a file the repo commits.
func writeState(root, name string, body []byte) error {
	dir, err := stateDir(root, true)
	if err != nil {
		return err
	}
	if err := refuseCommitted(root, dir, name); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, name), body, 0o600)
}

// removeState removes name from root's state folder. Absent is not an
// error, and a file the repo commits is left in place.
func removeState(root, name string) error {
	dir, err := stateDir(root, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var unsafe *UnsafeStateError
	if err := refuseCommitted(root, dir, name); errors.As(err, &unsafe) {
		return nil
	} else if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// refuseCommitted returns an UnsafeStateError when name exists in dir and
// the repo commits it. Git is asked only when the file exists.
func refuseCommitted(root, dir, name string) error {
	if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	rel := Dir + "/" + name
	tracked, err := trackedAs(root, rel)
	if err != nil {
		return err
	}
	if tracked != "" {
		return &UnsafeStateError{Path: tracked, Reason: "is committed to this repo"}
	}
	return nil
}

// trackedAs returns the path git tracks in root's index that is the same
// file as root/rel (rel is repo-relative and starts with Dir), or "" when
// none is. It matches by file identity, not by spelling: on macOS a file
// committed as .GITSTACK/pending-force.json, or with U+212A KELVIN SIGN
// for the k, is the file gs opens as .gitstack/pending-force.json, and
// os.SameFile leaves the folding to the filesystem itself. The listing
// covers tracked paths under top-level dot folders only, so a spelling
// that HFS+ folds by ignoring a code point before the dot (U+200C
// .gitstack) is not seen; closing that would mean listing the whole index.
func trackedAs(root, rel string) (string, error) {
	fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	dirFI, err := os.Lstat(filepath.Join(root, Dir))
	if err != nil {
		return "", err
	}
	tracked, err := trackedDotPaths(root)
	if err != nil {
		return "", err
	}
	sameDir := map[string]bool{}
	for _, p := range tracked {
		seg, _, ok := strings.Cut(p, "/")
		if !ok {
			continue
		}
		same, seen := sameDir[seg]
		if !seen {
			segFI, err := os.Lstat(filepath.Join(root, seg))
			same = err == nil && os.SameFile(segFI, dirFI)
			sameDir[seg] = same
		}
		if !same {
			continue
		}
		if pFI, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil && os.SameFile(pFI, fi) {
			return p, nil
		}
	}
	return "", nil
}

// trackedCache remembers, per worktree, the paths git tracks under
// top-level dot folders, keyed by the index file's size and modification
// time: one git ls-files per command, however many state files it checks,
// and a fresh answer once anything changes the index.
var trackedCache = struct {
	sync.Mutex
	m map[string]trackedEntry
}{m: map[string]trackedEntry{}}

type trackedEntry struct {
	size    int64
	modTime time.Time
	paths   []string
}

// trackedDotPaths returns the paths git tracks in root's index under
// top-level dot folders (slash-separated, repo-relative, as git spells
// them). A root that is not a git worktree tracks nothing.
func trackedDotPaths(root string) ([]string, error) {
	gitDir, _, ok := gitDirs(root)
	if !ok {
		return nil, nil
	}
	var index os.FileInfo
	if _, set := os.LookupEnv("GIT_INDEX_FILE"); !set {
		index, _ = os.Stat(filepath.Join(gitDir, "index"))
	}
	if index != nil {
		trackedCache.Lock()
		e, hit := trackedCache.m[root]
		trackedCache.Unlock()
		if hit && e.size == index.Size() && e.modTime.Equal(index.ModTime()) {
			return e.paths, nil
		}
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", ":(glob).*/**").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	if index != nil {
		trackedCache.Lock()
		trackedCache.m[root] = trackedEntry{size: index.Size(), modTime: index.ModTime(), paths: paths}
		trackedCache.Unlock()
	}
	return paths, nil
}

var warnedCommitted sync.Map

// warnCommitted tells the user, once per path per command, that a state
// file the repo commits is being ignored. tracked is the path as git
// spells it, so the suggested gs rm --cached matches it.
func warnCommitted(tracked string) {
	if _, seen := warnedCommitted.LoadOrStore(tracked, true); seen {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "warning: %s is committed to this repo; gs ignores it, since it keeps its own state there (remove it from the repo: gs rm --cached %s, then commit)\n", tracked, tracked)
}
