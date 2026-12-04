// Package scratch owns one question: which entries in a bare repo are git's
// TRANSIENT SCRATCH rather than durable content, and has a given scratch entry
// gone untouched long enough that nothing owns it?
//
// Two callers ask it and have to agree: the account storage meter
// (diskusage), which decides what NOT to charge a user's storage quota
// (#215), and the repo cache's stale-scratch set-aside
// (internal/storage/repocache/cachescratch.go), which decides what to delete.
// If the two ever disagreed we would either charge a user for bytes we then
// deleted, or delete bytes we were charging for. So the classification lives
// here once and both callers read it.
//
// WHAT COUNTS AS SCRATCH:
//
//   - <bare>/objects/tmp_objdir-incoming-* is receive-pack's quarantine on
//     git 2.35 and newer; on git 2.11 through 2.34 the very same directory
//     was named <bare>/objects/incoming-* (git 2.35.0 gave tmp-objdir's
//     mkdtemp template a caller prefix). A push stages its objects there and
//     git migrates them into objects/ on success; a receive-pack killed with
//     SIGKILL never gets to migrate or clean up, and the directory stays
//     forever. Both names classify as scratch here. The modern name also
//     matches the tmp_ rule below, so the sweeper and the quota meter agreed
//     about it even before it had a Kind of its own; the legacy name matches
//     nothing else, which is why that rule stays.
//   - tmp_* under <bare>/objects/ and <bare>/objects/pack/ are git's
//     odb_mkstemp leftovers: tmp_pack_*, tmp_idx_*, tmp_rev_*, tmp_mtimes_*
//     from an interrupted fetch, clone or repack, and tmp_obj_* from an
//     interrupted loose-object write. A killed push does NOT leave anything
//     here: its leftovers are a complete pack/idx/keep triple, or loose
//     objects when the push was under transfer.unpackLimit, and they sit
//     INSIDE the quarantine directory above. The prefix is tmp_, NOT
//     tmp_pack_:
//     matching only tmp_pack_* would leave the index and loose-object
//     leftovers of the very same interrupted operation behind. This mirrors
//     git's own convention (every odb_mkstemp template starts "tmp_") and
//     matches the rule account/storage has always used.
//
// Both rules are anchored to the entry's PARENT inside the bare directory,
// never to the name alone, so a ref or a file elsewhere in the repo that
// merely shares a name shape is never touched.
//
// AGE, NOT ACTIVITY DETECTION. Nothing here can ask git whether a push is in
// flight, and taking a lock does not answer it either (the receive-pack
// subprocess holds no lock for its lifetime). What Entry measures instead is
// the NEWEST modification time anywhere in the entry's subtree, and callers
// refuse to remove anything whose subtree was touched recently. A live
// operation writes into its own scratch continuously, so "nothing in this
// subtree has changed for hours" is the strongest available evidence that
// nothing owns it. See Entry.Stale.
package scratch

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Kind names the shape of scratch an Entry is, for logs and the admin report.
type Kind string

const (
	// KindQuarantine is receive-pack's quarantine: objects/tmp_objdir-incoming-*
	// on git 2.35+, objects/incoming-* on git 2.11 through 2.34.
	KindQuarantine Kind = "quarantine"
	// KindPackTmp is tmp_* under objects/ or objects/pack/.
	KindPackTmp Kind = "pack-tmp"
)

// Entry is one scratch entry found on disk, already measured.
type Entry struct {
	Anchor string // the bare repo the entry's classification is relative to
	Path   string // absolute path to the scratch entry
	Kind   Kind
	Bytes  int64     // apparent size of the entry's contents
	Newest time.Time // newest mtime anywhere in the entry, including itself

	// Whole is false when the measuring walk hit ANY error: an unreadable
	// subdirectory, or an entry that vanished mid-walk. Bytes and Newest are
	// then partial, and Stale always reports false. Refusing to sweep what we
	// could not fully read is the only safe direction, because the part we
	// failed to read is exactly where a fresh write would have shown up.
	Whole bool
}

// Rel is the entry's path relative to its anchor, for display.
func (e Entry) Rel() string {
	rel, err := filepath.Rel(e.Anchor, e.Path)
	if err != nil {
		return e.Path
	}
	return filepath.ToSlash(rel)
}

// Stale reports whether nothing inside e has been modified for at least
// minAge, which is a caller's proxy for "no live operation owns this".
//
// A partially-measured entry (Whole false) is never stale, and neither is one
// whose newest mtime is in the FUTURE relative to now: a clock skew or a
// preserved mtime that reads as "not yet written" must not be rounded down
// into a large positive age.
func (e Entry) Stale(now time.Time, minAge time.Duration) bool {
	if !e.Whole || e.Newest.IsZero() {
		return false
	}
	age := now.Sub(e.Newest)
	return age >= minAge
}

// IsRepoScratch reports whether the entry at absolute path p inside the bare
// repo at bare is transient object-store scratch. isDir must say whether p is
// a directory. This is the predicate account/storage uses to decide what not
// to charge a quota, so the sweeper and the meter can never disagree.
func IsRepoScratch(bare, p string, isDir bool) bool {
	_, ok := classifyRepo(bare, p, isDir)
	return ok
}

// classifyRepo is IsRepoScratch plus the Kind.
func classifyRepo(bare, p string, isDir bool) (Kind, bool) {
	rel, err := filepath.Rel(bare, p)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	parent, name := path.Dir(rel), path.Base(rel)
	if parent == "objects" && strings.HasPrefix(name, "tmp_objdir-") {
		return KindQuarantine, true
	}
	if parent == "objects" && isDir && strings.HasPrefix(name, "incoming-") {
		return KindQuarantine, true
	}
	if (parent == "objects" || parent == "objects/pack") && strings.HasPrefix(name, "tmp_") {
		return KindPackTmp, true
	}
	return "", false
}

// RepoScratch lists the transient object-store scratch inside the bare repo at
// bare, measured. It reads only objects/ and objects/pack/, so the healthy
// case (no scratch at all) costs two directory reads and no walk.
//
// Errors are swallowed: a repo that vanished or is unreadable simply reports
// nothing, which is the direction that deletes less.
func RepoScratch(bare string) []Entry {
	var out []Entry
	for _, sub := range []string{"objects", filepath.Join("objects", "pack")} {
		dir := filepath.Join(bare, sub)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range ents {
			p := filepath.Join(dir, de.Name())
			kind, ok := classifyRepo(bare, p, de.IsDir())
			if !ok {
				continue
			}
			out = append(out, measure(bare, p, kind))
		}
	}
	return out
}

// measure walks the entry at p and records its apparent size and the newest
// mtime anywhere inside it, including p itself. The walk is stat-only; it
// never opens a file.
//
// Symlinks are NOT followed (WalkDir uses Lstat), so a symlink planted inside
// a scratch directory can neither inflate the size nor make the entry look
// fresh from somewhere outside the volume.
func measure(anchor, p string, kind Kind) Entry {
	e := Entry{Anchor: anchor, Path: p, Kind: kind, Whole: true}
	err := filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			// Record the gap and keep walking: a fuller picture of the bytes
			// is still useful to the admin report, and Whole=false already
			// disqualifies the entry from being swept.
			e.Whole = false
			return nil
		}
		info, err := d.Info()
		if err != nil {
			e.Whole = false
			return nil
		}
		if mt := info.ModTime(); mt.After(e.Newest) {
			e.Newest = mt
		}
		if d.Type().IsRegular() {
			e.Bytes += info.Size()
		}
		return nil
	})
	if err != nil {
		e.Whole = false
	}
	return e
}

// RemoveClone removes an aborted import clone's temp directory at path.
//
// THE FIRST ATTEMPT IS SYNCHRONOUS, so the ordinary case (nothing is holding
// the directory) finishes before this returns and a caller that immediately
// re-reads the repo root sees it gone.
//
// A failed first attempt is retried ONCE from a detached goroutine after
// retryAfter. The failure mode is narrow and self-clearing: when an import is
// canceled, gitcmd's WaitDelay force-closes the clone's pipes while a stalled
// git-remote-https or index-pack helper may still be exiting, and an
// os.RemoveAll racing that exit fails partway with ENOTEMPTY (#210). Waiting
// out the same window and trying again clears it.
//
// Nothing is returned, and the retry cannot be waited on: whatever survives it
// is bounded and static, and the repo cache removes leftover work folders when
// it starts (repocache.New), so an error here is something to report rather
// than something a caller could act on. onFail is called from the goroutine
// with the retry's error and may be nil.
func RemoveClone(path string, retryAfter time.Duration, onFail func(error)) {
	if err := os.RemoveAll(path); err == nil {
		return
	}
	go func() {
		if retryAfter > 0 {
			time.Sleep(retryAfter)
		}
		if err := os.RemoveAll(path); err != nil && onFail != nil {
			onFail(err)
		}
	}()
}
