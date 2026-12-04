package repocache

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
	"golang.org/x/sync/errgroup"
)

// ErrDamagedPack is returned when a downloaded pack or index fails its
// checksum (rule 9): its bytes are refused, never placed in a cache.
var ErrDamagedPack = errors.New("repocache: damaged pack")

// packFileRe is an upload's file name, <pack checksum>-<ulid>. The
// checksum is the pack's own trailer (git names local packs by it); the
// ULID makes every upload's name unique, even for identical bytes.
var packFileRe = regexp.MustCompile(`^([0-9a-f]{40})-([0-9A-Z]{26})$`)

// PackKey is where an upload lives in the bucket:
// repos/<repo_id>/packs/<file>.pack or .idx.
func PackKey(repoID, file, ext string) string {
	return "repos/" + repoID + "/packs/" + file + ext
}

// parsePackKey splits repos/<repo_id>/packs/<file>.pack or .idx.
func parsePackKey(key string) (repo, file string, ok bool) {
	rest, ok := strings.CutPrefix(key, "repos/")
	if !ok {
		return "", "", false
	}
	repo, rest, ok = strings.Cut(rest, "/packs/")
	if !ok || !repoIDRe.MatchString(repo) {
		return "", "", false
	}
	file, ok = strings.CutSuffix(rest, ".pack")
	if !ok {
		file, ok = strings.CutSuffix(rest, ".idx")
	}
	if !ok || !packFileRe.MatchString(file) {
		return "", "", false
	}
	return repo, file, true
}

// NewPackFile names a fresh upload of the pack with this checksum.
func NewPackFile(checksum string) string { return checksum + "-" + ulid.Make().String() }

// errBadPackName is a pack row whose file name is not an upload's.
var errBadPackName = errors.New("repocache: bad pack file name")

// packChecksum is the pack checksum a file name carries.
func packChecksum(file string) (string, error) {
	m := packFileRe.FindStringSubmatch(file)
	if m == nil {
		return "", fmt.Errorf("%w %q", errBadPackName, file)
	}
	return m[1], nil
}

// errShortDownload is a downloaded .pack shorter than its row says, with
// no read error, while the bucket reports the file at the row's size (or
// cannot say): a cut transfer (a provider that ends a body early), not a
// damaged file. It is no answer about the pack; the next read tries
// again.
var errShortDownload = errors.New("repocache: download ended short")

// shortPack tells why a download of key came back with got of the want
// bytes its row records, by asking the bucket for the file's stored size
// (First on the key itself, the store's one-file probe). A file stored at
// another size, or gone, is the pack's own damage (ErrDamagedPack,
// objstore.ErrNotFound), which the checks count as a mismatch; a file
// stored at the row's size means the transfer was cut, and a probe that
// fails gives no answer: both are errShortDownload.
func shortPack(ctx context.Context, objs objstore.Store, key string, got, want int64) error {
	o, found, err := objs.First(ctx, key)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %s: %d of %d bytes, and the bucket's size for it is unknown: %w", errShortDownload, key, got, want, err)
	case !found || o.Key != key:
		return fmt.Errorf("%w: %s: a download ended at %d of %d bytes and the bucket no longer lists it", objstore.ErrNotFound, key, got, want)
	case o.Size != want:
		return fmt.Errorf("%w: %s: the bucket holds %d bytes, its row records %d", ErrDamagedPack, key, o.Size, want)
	}
	return fmt.Errorf("%w: %s: %d of %d bytes, though the bucket holds all %d", errShortDownload, key, got, want, want)
}

// fetchPack downloads one uploaded pack into a repo's objects/pack folder
// (sync step 3): both files go to temporary names first, each is checked
// against its checksum, and then the .pack is moved into place before its
// .idx, since git ignores a pack until its index is there. The two files
// download at once, so a pack waits one round trip to the bucket, not
// two, and the pack is hashed as it arrives, so its bytes are read once.
// A pack already present under its checksum's name is skipped. size is
// the .pack's length its row records: a download shorter than that is
// settled by the bucket's stored size before the checksum is looked at
// (shortPack), so a cut transfer never reads as damaged bytes while a
// truly truncated file still does (zero skips the comparison).
func fetchPack(ctx context.Context, objs objstore.Store, repoID, file string, size int64, packDir string) error {
	sum, err := packChecksum(file)
	if err != nil {
		return err
	}
	base := filepath.Join(packDir, "pack-"+sum)
	if packPlaced(packDir, sum) {
		return nil
	}
	// A .pack that fails stops the .idx; a .idx that fails lets the .pack
	// finish, so when both fail the .pack's error is the answer, as when
	// the .idx came second: a cut transfer reads as errShortDownload, not
	// as an index damaged by the same cut.
	idxCtx, stopIdx := context.WithCancel(ctx)
	defer stopIdx()
	var (
		tmpPack, tmpIdx string
		packErr, idxErr error
		wg              sync.WaitGroup
	)
	wg.Go(func() {
		defer func() {
			if packErr != nil {
				stopIdx()
			}
		}()
		key := PackKey(repoID, file, ".pack")
		ph := newPackHash()
		var n int64
		if tmpPack, n, packErr = download(ctx, objs, key, packDir, ph); packErr != nil {
			return
		}
		if size > 0 && n < size {
			packErr = shortPack(ctx, objs, key, n, size)
		} else if err := ph.check(sum); err != nil {
			packErr = fmt.Errorf("%s: %w", file, err)
		}
	})
	wg.Go(func() {
		if tmpIdx, _, idxErr = download(idxCtx, objs, PackKey(repoID, file, ".idx"), packDir, nil); idxErr != nil {
			return
		}
		if err := verifyIndex(tmpIdx, sum); err != nil {
			idxErr = fmt.Errorf("%s: %w", file, err)
		}
	})
	wg.Wait()
	for _, tmp := range []string{tmpPack, tmpIdx} {
		if tmp != "" {
			defer os.Remove(tmp)
		}
	}
	if packErr != nil {
		return packErr
	}
	if idxErr != nil {
		return idxErr
	}
	if err := os.Rename(tmpPack, base+".pack"); err != nil {
		return fmt.Errorf("repocache: place %s: %w", file, err)
	}
	if err := os.Rename(tmpIdx, base+".idx"); err != nil {
		return fmt.Errorf("repocache: place %s: %w", file, err)
	}
	return nil
}

// fillParallel is how many packs a sync downloads at once. A fill is two
// bucket calls a pack, made together, each a round trip to the bucket
// before its bytes, so one pack at a time a cold cache of 50 packs waited
// about 50 round trips (the performance doc, "The core against the
// budgets").
const fillParallel = 8

// fetchPacks is fetchPack for each of packs, fillParallel at a time. Each
// pack lands under its own temporary names and is placed on its own, so
// the order they land in does not matter; the sync moves no ref until
// every one is placed. The first failure stops the rest and is returned.
func fetchPacks(ctx context.Context, objs objstore.Store, repoID string, packs []refstore.PackFile, packDir string) error {
	if len(packs) == 1 {
		return fetchPack(ctx, objs, repoID, packs[0].File, packs[0].Bytes, packDir)
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fillParallel)
	for _, p := range packs {
		g.Go(func() error { return fetchPack(gctx, objs, repoID, p.File, p.Bytes, packDir) })
	}
	return g.Wait()
}

// packPlaced reports whether the pack named by sum is in packDir, both
// its files: git cannot read a pack whose .pack or .idx is gone.
func packPlaced(packDir, sum string) bool {
	base := filepath.Join(packDir, "pack-"+sum)
	for _, ext := range []string{".pack", ".idx"} {
		if _, err := os.Stat(base + ext); err != nil {
			return false
		}
	}
	return true
}

// download copies key into a temporary file in dir and returns its path
// and length. The name starts with tmp_, which git skips when it lists
// packs. also, when set, sees every byte as it is written.
func download(ctx context.Context, objs objstore.Store, key, dir string, also io.Writer) (string, int64, error) {
	rc, err := objs.Get(ctx, key)
	if err != nil {
		return "", 0, fmt.Errorf("repocache: download %s: %w", key, err)
	}
	defer rc.Close()
	f, err := os.CreateTemp(dir, "tmp_fetch_*")
	if err != nil {
		return "", 0, fmt.Errorf("repocache: download %s: %w", key, err)
	}
	var w io.Writer = f
	if also != nil {
		w = io.MultiWriter(f, also)
	}
	n, err := io.Copy(w, rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", 0, fmt.Errorf("repocache: download %s: %w", key, err)
	}
	return f.Name(), n, nil
}

// packHash checks a pack's bytes as they stream past: its header, and
// that its trailer, the last 20 bytes, is the SHA-1 of everything before
// it. It holds the last 20 bytes back from the hash until more arrive.
type packHash struct {
	h    hash.Hash
	head [4]byte
	n    int64
	tail []byte
}

func newPackHash() *packHash {
	return &packHash{h: sha1.New(), tail: make([]byte, 0, 2*sha1.Size)}
}

func (p *packHash) Write(b []byte) (int, error) {
	if p.n < int64(len(p.head)) {
		copy(p.head[p.n:], b)
	}
	p.n += int64(len(b))
	if len(b) >= sha1.Size {
		p.h.Write(p.tail)
		p.h.Write(b[:len(b)-sha1.Size])
		p.tail = append(p.tail[:0], b[len(b)-sha1.Size:]...)
		return len(b), nil
	}
	p.tail = append(p.tail, b...)
	if over := len(p.tail) - sha1.Size; over > 0 {
		p.h.Write(p.tail[:over])
		p.tail = append(p.tail[:0], p.tail[over:]...)
	}
	return len(b), nil
}

// check reports whether the bytes written were a pack whose trailer is
// the hash of its contents and equals the checksum its name promises.
func (p *packHash) check(sum string) error {
	if p.n < int64(len(p.head)) || string(p.head[:]) != "PACK" {
		return fmt.Errorf("%w: not a pack file", ErrDamagedPack)
	}
	if p.n < int64(len(p.head)+sha1.Size) {
		return fmt.Errorf("%w: pack too short", ErrDamagedPack)
	}
	computed := p.h.Sum(nil)
	if !bytes.Equal(p.tail, computed) {
		return fmt.Errorf("%w: pack trailer %x, contents hash %x", ErrDamagedPack, p.tail, computed)
	}
	if hex.EncodeToString(p.tail) != sum {
		return fmt.Errorf("%w: pack checksum %x, its name says %s", ErrDamagedPack, p.tail, sum)
	}
	return nil
}

// verifyPack is packHash's check over a pack already on disk.
func verifyPack(path, sum string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	ph := newPackHash()
	if _, err := io.Copy(ph, f); err != nil {
		return err
	}
	return ph.check(sum)
}

// verifyIndex checks a version 2 pack index: its own trailing checksum,
// and the pack checksum it records, which must be the pack's.
func verifyIndex(path, sum string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(body) < 8+256*4+40 || !bytes.Equal(body[:8], []byte{0xff, 't', 'O', 'c', 0, 0, 0, 2}) {
		return fmt.Errorf("%w: not a version 2 pack index", ErrDamagedPack)
	}
	n := len(body)
	got := sha1.Sum(body[:n-20])
	if !bytes.Equal(got[:], body[n-20:]) {
		return fmt.Errorf("%w: index checksum %x, contents hash %x", ErrDamagedPack, body[n-20:], got)
	}
	if hex.EncodeToString(body[n-40:n-20]) != sum {
		return fmt.Errorf("%w: index is for pack %x, not %s", ErrDamagedPack, body[n-40:n-20], sum)
	}
	return nil
}

// indexCount is the number of objects a version 2 pack index lists: the
// last entry of its fan-out table.
func indexCount(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var b [4]byte
	if _, err := f.ReadAt(b[:], 8+255*4); err != nil {
		return 0, fmt.Errorf("%w: %s: no fan-out table: %v", ErrDamagedPack, filepath.Base(path), err)
	}
	return int(binary.BigEndian.Uint32(b[:])), nil
}

// indexObjects lists the object ids a version 2 pack index names. The
// caller has checked the index (verifyIndex).
func indexObjects(path string) ([]string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	const names = 8 + 256*4
	if len(body) < names {
		return nil, fmt.Errorf("%w: %s: index too short", ErrDamagedPack, filepath.Base(path))
	}
	n := int(binary.BigEndian.Uint32(body[names-4 : names]))
	if len(body) < names+n*sha1.Size {
		return nil, fmt.Errorf("%w: %s: index lists %d objects it does not hold", ErrDamagedPack, filepath.Base(path), n)
	}
	out := make([]string, n)
	for i := range n {
		out[i] = hex.EncodeToString(body[names+i*sha1.Size : names+(i+1)*sha1.Size])
	}
	return out, nil
}

// putFile uploads a local file under key with its SHA-256, so the bucket
// refuses bytes damaged on the way.
func putFile(ctx context.Context, objs objstore.Store, key, path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return 0, err
	}
	var sum objstore.Sum
	h.Sum(sum[:0])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if err := objs.Put(ctx, key, f, size, sum); err != nil {
		return 0, err
	}
	return size, nil
}

// removeTempPacks deletes leftover tmp_fetch_ files, from a sync that died
// mid-download.
func removeTempPacks(packDir string) {
	entries, err := os.ReadDir(packDir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "tmp_fetch_") {
			os.Remove(filepath.Join(packDir, e.Name()))
		}
	}
}
