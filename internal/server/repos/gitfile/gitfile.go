// Package gitfile reads small config files (the landing policy) out of a bare repository's commits, on the request path.
//
// Every read resolves the ref fresh, from the repository's ref storage on
// disk, and only then consults a cache keyed by the commit it found. A
// file's content at a given commit never changes, so the cache needs no
// invalidation: when a push, a land, a revert, or anything else moves a
// branch, the next read resolves the new commit and misses. Nothing is keyed
// by a branch name, so nothing can go stale when one moves.
//
// The fast path reads refs itself instead of starting git, and only ever
// answers with a commit id it read from a loose ref or from packed-refs.
// Anything else (reftable storage, a missing or unborn ref, an unusual ref
// name or file) falls back to git exactly as before, uncached.
package gitfile

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// cacheEntries bounds the cache: one entry per (repo, commit, path). The
// files it holds are a few hundred bytes, so this is well under a megabyte
// in practice.
const cacheEntries = 4096

// maxCachedBody is the largest file the cache keeps. A bigger one is still
// read and returned, just every time, so an oversized config file cannot
// make the cache hold megabytes per entry.
const maxCachedBody = 16 << 10

// maxSymrefDepth bounds how many symbolic refs one lookup follows, as git
// does, so a cycle cannot loop.
const maxSymrefDepth = 5

type cacheKey struct {
	bare, commit, path string
}

type cacheEntry struct {
	body  []byte
	found bool
}

var files = mustNewCache()

func mustNewCache() *lru.Cache[cacheKey, cacheEntry] {
	c, err := lru.New[cacheKey, cacheEntry](cacheEntries)
	if err != nil {
		panic("gitfile: cache: " + err.Error())
	}
	gitcaches.Register(c.Purge)
	return c
}

// ReadAt reads each path at rev in the bare repository and returns their
// bodies in order. rev is a full ref name ("refs/heads/main"), a full commit
// id, or any other revision git resolves. A path absent from rev, or a rev
// that does not exist (an unborn branch), yields a nil body; a path that is
// not a regular file is an error. The returned slices are the caller's own.
//
// When rev is a commit id or a ref the fast path can read, bodies come from
// the cache keyed by that commit, and a miss costs one git process for all
// the missing paths. Otherwise ReadAt runs git as it always did.
func ReadAt(ctx context.Context, bare, rev string, paths ...string) ([][]byte, error) {
	commit, ok := resolve(bare, rev)
	if !ok {
		return readUncached(ctx, bare, rev, paths)
	}
	bodies := make([][]byte, len(paths))
	var missing []int
	for i, p := range paths {
		if e, hit := files.Get(cacheKey{bare, commit, p}); hit {
			if e.found {
				bodies[i] = bytes.Clone(e.body)
			}
			continue
		}
		missing = append(missing, i)
	}
	if len(missing) == 0 {
		return bodies, nil
	}
	want := make([]string, len(missing))
	for j, i := range missing {
		want[j] = paths[i]
	}
	got, exists, err := readBatch(ctx, bare, commit, want)
	if err != nil {
		return nil, err
	}
	for j, i := range missing {
		bodies[i] = got[j]
		// A commit this repository does not have (yet) reads as absent,
		// and so does every path in it. That answer can change once the
		// commit is pushed, so it is never cached.
		if exists && len(got[j]) <= maxCachedBody {
			files.Add(cacheKey{bare, commit, paths[i]}, cacheEntry{body: bytes.Clone(got[j]), found: got[j] != nil})
		}
	}
	return bodies, nil
}

// HeadBranch returns the branch the repository's HEAD names ("main" for
// refs/heads/main). ok is false when HEAD is detached or names something
// other than a branch.
func HeadBranch(ctx context.Context, bare string) (string, bool) {
	if usesFilesBackend(bare) {
		if body, err := os.ReadFile(filepath.Join(bare, "HEAD")); err == nil {
			line := strings.TrimSuffix(string(body), "\n")
			if target, isSym := strings.CutPrefix(line, "ref: "); isSym {
				if branch, isBranch := strings.CutPrefix(target, "refs/heads/"); isBranch && validRefName(target) {
					return branch, true
				}
			} else if isCommitID(line) {
				return "", false // detached
			}
		}
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return "", false
	}
	branch := strings.TrimSpace(string(out))
	return branch, branch != ""
}

// resolve returns the commit id rev names when it can do so without git:
// rev is already a full commit id, or a full ref name whose loose ref file
// or packed-refs entry holds one. ok=false sends the caller to git.
func resolve(bare, rev string) (string, bool) {
	if isCommitID(rev) {
		return rev, true
	}
	if !strings.HasPrefix(rev, "refs/") || !usesFilesBackend(bare) {
		return "", false
	}
	return resolveRef(bare, rev, 0)
}

func resolveRef(bare, ref string, depth int) (string, bool) {
	if depth > maxSymrefDepth || !validRefName(ref) {
		return "", false
	}
	body, err := os.ReadFile(filepath.Join(bare, filepath.FromSlash(ref)))
	switch {
	case err == nil:
		line := strings.TrimSuffix(string(body), "\n")
		if isCommitID(line) {
			return line, true
		}
		if target, isSym := strings.CutPrefix(line, "ref: "); isSym {
			return resolveRef(bare, target, depth+1)
		}
		return "", false
	case errors.Is(err, fs.ErrNotExist):
		// Not loose; git keeps it in packed-refs, or it does not exist.
		return packedRef(bare, ref)
	default:
		// A directory (refs/heads/a when refs/heads/a/b exists), a
		// permission problem: let git decide.
		return "", false
	}
}

// packedRef looks ref up in packed-refs. git writes that file whole under a
// lock and renames it into place, and packs a loose ref before pruning it,
// so a reader that finds no loose ref and then reads packed-refs sees any
// ref that exists, the same way git's own reader does.
func packedRef(bare, ref string) (string, bool) {
	f, err := os.Open(filepath.Join(bare, "packed-refs"))
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		id, name, ok := strings.Cut(line, " ")
		if !ok || name != ref {
			continue
		}
		if isCommitID(id) {
			return id, true
		}
		return "", false
	}
	return "", false
}

// usesFilesBackend reports whether the repository keeps refs as files. A
// reftable repository (git 2.45+) has a reftable directory, and its HEAD and
// refs/heads are placeholders that must not be read as refs.
func usesFilesBackend(bare string) bool {
	_, err := os.Stat(filepath.Join(bare, "reftable"))
	return errors.Is(err, fs.ErrNotExist)
}

// validRefName is a conservative subset of git check-ref-format: every name
// the server reads through the fast path passes, and anything that could
// step outside the repository directory (or that git would reject) goes to
// git instead.
func validRefName(ref string) bool {
	if !strings.HasPrefix(ref, "refs/") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") {
		return false
	}
	if strings.ContainsAny(ref, "\\\x00 ~^:?*[") || strings.Contains(ref, "@{") {
		return false
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// isCommitID reports whether s is a full lowercase object id (SHA-1 or
// SHA-256).
func isCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// readBatch reads paths at commit with one cat-file --batch. The first
// request is the commit itself, so exists reports whether the repository
// has it; the path bodies follow in order.
func readBatch(ctx context.Context, bare, commit string, paths []string) (bodies [][]byte, exists bool, err error) {
	objs, err := batch(ctx, bare, append([]string{commit}, prefixed(commit, paths)...))
	if err != nil {
		return nil, false, err
	}
	bodies, err = blobs(objs[1:], paths)
	return bodies, objs[0].found, err
}

// readUncached reads each path at rev with one cat-file --batch, as the
// callers did before the cache existed.
func readUncached(ctx context.Context, bare, rev string, paths []string) ([][]byte, error) {
	objs, err := batch(ctx, bare, prefixed(rev, paths))
	if err != nil {
		return nil, err
	}
	return blobs(objs, paths)
}

func prefixed(rev string, paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = rev + ":" + p
	}
	return out
}

// blobs returns the bodies of objs, which were read for paths: nil for an
// absent path, an error for one that is not a regular file.
func blobs(objs []object, paths []string) ([][]byte, error) {
	out := make([][]byte, len(objs))
	for i, o := range objs {
		if !o.found {
			continue
		}
		if o.typ != "blob" {
			return nil, fmt.Errorf("read %s: is a %s, not a file", paths[i], o.typ)
		}
		out[i] = o.body
	}
	return out, nil
}

type object struct {
	found bool
	typ   string
	body  []byte
}

// MaxBody bounds what a read holds of one file: a file over it reads as
// its first MaxBody+1 bytes, so a caller can tell it is over without the
// server holding the rest. The files read here are config, a few KiB;
// anyone who can push a review chooses what its tip holds, and a few MiB
// of pack can carry a file of gigabytes.
const MaxBody = 1 << 20

// batch asks one git cat-file --batch for each object name and returns the
// objects in order; one git cannot find has found=false. It streams git's
// output, and at a body over MaxBody it keeps MaxBody+1 bytes, stops git
// and asks a new one for the names after it.
func batch(ctx context.Context, bare string, names []string) ([]object, error) {
	objs := make([]object, len(names))
	for done := 0; done < len(names); {
		n, err := batchFrom(ctx, bare, names[done:], objs[done:])
		if err != nil {
			return nil, err
		}
		done += n
	}
	return objs, nil
}

// batchFrom reads names into objs with one git, and returns how many it
// read: all of them, or up to and including the first body over MaxBody.
func batchFrom(ctx context.Context, bare string, names []string, objs []object) (int, error) {
	var in strings.Builder
	for _, n := range names {
		in.WriteString(n + "\n")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(in.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("read files: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("read files: %w", err)
	}
	read, cut, rerr := readObjects(bufio.NewReader(stdout), names, objs)
	if cut {
		// git is still writing the oversized body: stop it.
		cancel()
		_ = cmd.Wait()
		return read, rerr
	}
	if werr := cmd.Wait(); werr != nil {
		return 0, fmt.Errorf("read files: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return read, rerr
}

// readObjects reads cat-file --batch output for names into objs. cut
// reports that it stopped after a body over MaxBody, unread past
// MaxBody+1 bytes.
func readObjects(br *bufio.Reader, names []string, objs []object) (read int, cut bool, err error) {
	for i, n := range names {
		header, err := br.ReadString('\n')
		if err != nil {
			return i, false, fmt.Errorf("read %s: cat-file header: %w", n, err)
		}
		fields := strings.Fields(header)
		if len(fields) == 2 && (fields[1] == "missing" || fields[1] == "ambiguous") {
			continue
		}
		if len(fields) != 3 {
			return i, false, fmt.Errorf("read %s: unexpected cat-file header %q", n, strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return i, false, fmt.Errorf("read %s: cat-file size %q: %w", n, fields[2], err)
		}
		if size > MaxBody {
			body := make([]byte, MaxBody+1)
			if _, err := io.ReadFull(br, body); err != nil {
				return i, true, fmt.Errorf("read %s: %w", n, err)
			}
			objs[i] = object{found: true, typ: fields[1], body: body}
			return i + 1, true, nil
		}
		body := make([]byte, size+1) // trailing newline
		if _, err := io.ReadFull(br, body); err != nil {
			return i, false, fmt.Errorf("read %s: %w", n, err)
		}
		objs[i] = object{found: true, typ: fields[1], body: body[:size]}
	}
	return len(names), false, nil
}
