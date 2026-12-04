package repocache

import (
	"os"
	"path/filepath"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Kept packs: the 15-minute check keeps the packs it downloaded, per
// repo, so its next check of the repo downloads only the packs written
// since. Without them every check rebuilt each written repo from nothing,
// a repo's every pack fetched again four times an hour, which was most
// of the server's reads from the bucket.
//
// What they hold is the bucket's bytes and nothing else: a pack is kept
// only after its download passed the checks a fresh rebuild makes (its
// checksum, its index), and a pack's file name carries its checksum, so a
// kept pack is the bytes the bucket served under that name. They never
// come from a cache, which the check exists to be independent of.
//
// What a kept pack does not see is the bucket's copy changing after it
// was downloaded. The check still lists the bucket each time and takes a
// kept pack only when the listing shows both its files at the sizes its
// row records, so a file deleted or replaced at another size is
// downloaded, and fails the check, on the next pass as before. Bytes
// damaged in place at the same size wait for the daily full check, which
// downloads every pack and reads every object.
//
// A failed check empties the repo's kept packs, so the check after it
// downloads everything again. The packs of a repo the check has not used
// for keptIdleAge are deleted (PruneIdleKept), and the folder is on the
// server's own disk, so a new server starts with none.
const (
	// keptFolder is the folder under the checks' scratch holding one
	// folder of kept packs per repo.
	keptFolder = "kept"
	// keptIdleAge is how long a repo's kept packs stay unused before
	// PruneIdleKept deletes them.
	keptIdleAge = 24 * time.Hour
)

// keptDir is repoID's folder of kept packs under scratch, or "" for an id
// that is not a folder name.
func keptDir(scratch, repoID string) string {
	if !repoIDRe.MatchString(repoID) {
		return ""
	}
	return filepath.Join(scratch, keptFolder, repoID)
}

// openKept makes kept if it is missing and marks it used now, for
// PruneIdleKept.
func openKept(kept string) error {
	if err := os.MkdirAll(kept, 0o700); err != nil {
		return err
	}
	now := time.Now()
	return os.Chtimes(kept, now, now)
}

// listed reports whether the bucket listing (key to size) shows p's two
// files, its .pack at the size its row records.
func listed(sizes map[string]int64, repoID string, p refstore.PackFile) bool {
	n, ok := sizes[PackKey(repoID, p.File, ".pack")]
	if !ok || (p.Bytes > 0 && n != p.Bytes) {
		return false
	}
	n, ok = sizes[PackKey(repoID, p.File, ".idx")]
	return ok && n > 0
}

// takeKept links the kept pack file names into packDir, its .pack before
// its .idx as fetchPack places them, and reports whether it did. A pack
// not kept, or one a link fails for, is left to download.
func takeKept(kept, packDir, file string) bool {
	sum, err := packChecksum(file)
	if err != nil || !packPlaced(kept, sum) {
		return false
	}
	if packPlaced(packDir, sum) {
		return true
	}
	for _, ext := range []string{".pack", ".idx"} {
		name := "pack-" + sum + ext
		if err := os.Link(filepath.Join(kept, name), filepath.Join(packDir, name)); err != nil && !os.IsExist(err) {
			os.Remove(filepath.Join(packDir, "pack-"+sum+".pack"))
			return false
		}
	}
	return true
}

// keep links a pack fetchPack placed in packDir into kept, .pack first.
// It is best effort: a pack not kept is downloaded again next time.
func keep(packDir, kept, file string) {
	sum, err := packChecksum(file)
	if err != nil {
		return
	}
	for _, ext := range []string{".pack", ".idx"} {
		name := "pack-" + sum + ext
		if err := os.Link(filepath.Join(packDir, name), filepath.Join(kept, name)); err != nil && !os.IsExist(err) {
			os.Remove(filepath.Join(kept, "pack-"+sum+".pack"))
			return
		}
	}
}

// pruneKept deletes from kept every file that is not one of the live
// packs': the packs compaction replaced, and anything else.
func pruneKept(kept string, live []refstore.PackFile) {
	want := map[string]bool{}
	for _, p := range live {
		if sum, err := packChecksum(p.File); err == nil {
			want["pack-"+sum+".pack"] = true
			want["pack-"+sum+".idx"] = true
		}
	}
	entries, err := os.ReadDir(kept)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !want[e.Name()] {
			os.RemoveAll(filepath.Join(kept, e.Name()))
		}
	}
}

// PruneIdleKept deletes the kept packs of every repo the check has not
// used for at least age, as of now, and reports how many repos' packs it
// deleted.
func PruneIdleKept(scratch string, now time.Time, age time.Duration) int {
	root := filepath.Join(scratch, keptFolder)
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < age {
			continue
		}
		if os.RemoveAll(filepath.Join(root, e.Name())) == nil {
			n++
		}
	}
	return n
}
