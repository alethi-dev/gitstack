package objstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Dir is a Store in a folder on local disk: a self-host's object store on
// one machine (compose.yaml), and the sandbox's and tests'. Files live
// under <root>/files/<key>; a Put writes a temporary file under <root>/tmp
// and links it into place, so a reader never sees a partial file and a
// second Put of a key never replaces it. A Put that returns has synced the
// file and the folders it was linked into, so it survives a crash of the
// machine: the storage core commits a pack's row to Postgres right after.
type Dir struct {
	files string
	tmp   string
	// beforeStored, when set, runs between a link's EEXIST and the look
	// at the file that is there; synced runs after each folder a Put
	// syncs (the tests' hooks).
	beforeStored func(path string)
	synced       func(dir string)
}

var _ Store = (*Dir)(nil)

// NewDir opens (creating if needed) a folder store at root.
func NewDir(root string) (*Dir, error) {
	d := &Dir{files: filepath.Join(root, "files"), tmp: filepath.Join(root, "tmp")}
	for _, dir := range []string{d.files, d.tmp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("objstore: %w", err)
		}
	}
	return d, nil
}

func (d *Dir) path(key string) string { return filepath.Join(d.files, filepath.FromSlash(key)) }

// Put implements Store.
func (d *Dir) Put(ctx context.Context, key string, body io.Reader, size int64, sum Sum) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(d.tmp, "put-*")
	if err != nil {
		return fmt.Errorf("objstore: put %s: %w", key, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, size+1))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("objstore: put %s: %w", key, err)
	}
	var got Sum
	h.Sum(got[:0])
	if n != size || got != sum {
		return fmt.Errorf("%w: put %s: got %d bytes %s, want %d bytes %s", ErrChecksum, key, n, got, size, sum)
	}
	final := d.path(key)
	for attempt := 0; ; attempt++ {
		// A Delete removes the folders it empties, so a folder this Put
		// makes can vanish before the link lands, or while MkdirAll is
		// still making its parents. Either shows up as ENOENT, as EEXIST
		// from MkdirAll's own check-then-make, or (macOS, a link into a
		// folder being removed) as EINVAL: make the folders again.
		err := os.MkdirAll(filepath.Dir(final), 0o755)
		if err == nil {
			// A hard link never replaces an existing file, which is what
			// makes a key write-once.
			err = os.Link(tmp, final)
			if errors.Is(err, fs.ErrExist) {
				// A Delete can remove the file between the link's EEXIST
				// and the look: then the key is free again, so link again.
				if d.beforeStored != nil {
					d.beforeStored(final)
				}
				if err = d.stored(key, final, size, sum); !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
		switch {
		case err == nil:
			// Also when the key was there already: the Put that linked
			// it may not have synced yet.
			return d.syncFolders(final)
		case attempt < 20 && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.EINVAL)):
			continue
		default:
			return fmt.Errorf("objstore: put %s: %w", key, err)
		}
	}
}

// syncFolders makes a link into final's folder durable: it syncs that
// folder and each one above it up to the files root, since the Put's
// MkdirAll may have just made them and a folder's new entry is on disk
// only once the folder holding it is synced. A folder gone meanwhile (a
// Delete of the key that emptied it) needs no sync.
func (d *Dir) syncFolders(final string) error {
	for dir := filepath.Dir(final); ; dir = filepath.Dir(dir) {
		if err := syncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("objstore: sync %s: %w", dir, err)
		}
		if d.synced != nil {
			d.synced(dir)
		}
		if len(dir) <= len(d.files) {
			return nil
		}
	}
}

// syncDir fsyncs the folder dir.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// stored answers a Put of a key that already has a file: success when
// the file is the same bytes, as on S3, else ErrExists. A file gone by
// the time it looks is an error matching fs.ErrNotExist, for Put to link
// again.
func (d *Dir) stored(key, path string, size int64, sum Sum) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("objstore: put %s: %w", key, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return fmt.Errorf("objstore: put %s: %w", key, err)
	}
	var got Sum
	h.Sum(got[:0])
	if n != size || got != sum {
		return fmt.Errorf("%w: %s holds other bytes", ErrExists, key)
	}
	return nil
}

// Get implements Store.
func (d *Dir) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(d.path(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if err != nil {
		return nil, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	return f, nil
}

// GetRange implements Store. A range that runs past the end of the file
// returns the bytes up to the end, as S3 does.
func (d *Dir) GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error) {
	if offset < 0 || n < 0 {
		return nil, fmt.Errorf("objstore: get %s: bad range %d+%d", key, offset, n)
	}
	rc, err := d.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	f := rc.(*os.File)
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	if offset > st.Size() {
		f.Close()
		return nil, fmt.Errorf("objstore: get %s: range starts at %d past the end (%d bytes)", key, offset, st.Size())
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, offset, n), f}, nil
}

// List implements Store.
// First implements Store.
func (d *Dir) First(ctx context.Context, prefix string) (Object, bool, error) {
	var first Object
	found := false
	err := d.List(ctx, prefix, func(o Object) error {
		first, found = o, true
		return errStopProbe
	})
	if err != nil && !errors.Is(err, errStopProbe) {
		return Object{}, false, err
	}
	return first, found, nil
}

var errStopProbe = errors.New("objstore: stop")

func (d *Dir) List(ctx context.Context, prefix string, fn func(Object) error) error {
	// Walk from the deepest folder the prefix names in full.
	start := d.files
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		start = d.path(prefix[:i])
	}
	var objs []Object
	err := filepath.WalkDir(start, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if e.IsDir() {
			return ctx.Err()
		}
		rel, err := filepath.Rel(d.files, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		objs = append(objs, Object{Key: key, Size: info.Size(), Modified: info.ModTime()})
		return nil
	})
	if err != nil {
		return fmt.Errorf("objstore: list %s: %w", prefix, err)
	}
	slices.SortFunc(objs, func(a, b Object) int { return strings.Compare(a.Key, b.Key) })
	for _, o := range objs {
		if err := fn(o); err != nil {
			return err
		}
	}
	return nil
}

// Delete implements Store. Folders the delete leaves empty are removed.
func (d *Dir) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(d.path(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("objstore: delete %s: %w", key, err)
	}
	for dir := path.Dir(key); dir != "."; dir = path.Dir(dir) {
		if os.Remove(d.path(dir)) != nil {
			break // not empty, or already gone
		}
	}
	return nil
}
