// Package instancelock keeps one gitstack-server process on each storage
// core folder (<GITSTACK_STORAGE_SCRATCH>/core, config.StorageConfig.
// CoreFolder). The serve path acquires an exclusive advisory lock (flock)
// on a file inside the folder and holds it for the process lifetime, so a
// second server on the same machine with the same scratch folder fails
// fast at startup instead of sharing the repo caches and the lease holder
// id the folder keeps (storagecore.HolderID): two servers with one holder
// would free each other's leases.
//
// The lock is the flock itself, not the file's existence: the kernel releases
// it automatically when the holding process exits — cleanly or by crash — so
// a stale lock file never blocks a restart and must never be deleted by hand.
// One-shot commands that share the folder (hook subprocesses, `dev
// mint-device-token`) intentionally do not take this lock; it guards
// against a second long-running server. `gitstack-server reviews` takes it,
// since it writes as the folder's holder.
//
// Servers on different machines (a deploy's old and new container) each
// have a folder of their own and never meet here; the repo leases in
// Postgres keep their writes apart.
package instancelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// FileName is the lock file created inside the storage core's folder.
const FileName = "gitstack-server.lock"

// Lock is a held exclusive instance lock. Release it on clean shutdown;
// process exit (including a crash) releases it implicitly.
type Lock struct {
	path string
	file *os.File
}

// Acquire takes the exclusive instance lock for dir, the storage core's
// folder, creating the lock file if needed. It never blocks: if another live process holds the lock,
// it returns an error telling the operator which instance holds it and how
// to get back to the supported single-instance topology.
//
// After locking, Acquire verifies the locked inode is still the one the
// path names and retries if not. Without that check, an unlink between our
// open and flock would let two starters each "win" on different inodes.
// (An operator deleting the file while a server holds it still defeats the
// guard for that server — advisory locks can't survive losing their name —
// which is why the docs say never to delete it.)
func Acquire(dir string) (*Lock, error) {
	path := filepath.Join(dir, FileName)
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open instance lock %s: %w", path, err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			holder := readHolder(f)
			_ = f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, fmt.Errorf("refusing to start: another gitstack-server%s already holds the instance lock %s. "+
					"GitStack runs exactly one active instance per storage folder: stop the other server, "+
					"or give this one a GITSTACK_STORAGE_SCRATCH of its own. "+
					"If the other instance crashed, the kernel already released its lock and retrying will succeed; "+
					"never delete the lock file. See docs/operations/production.md",
					holder, path)
			}
			return nil, fmt.Errorf("lock instance lock %s: %w", path, err)
		}
		if !lockedCurrentFile(f, path) {
			// The file we locked was unlinked (and possibly recreated)
			// between open and flock; lock whatever the path names now.
			_ = f.Close()
			continue
		}
		// Record who holds the lock so the refusal message a second instance
		// prints can name us. Failing to write it means the folder is not
		// usably writable, which is fatal anyway.
		if err := writeHolder(f); err != nil {
			_ = f.Close() // drops the flock
			return nil, fmt.Errorf("write instance lock %s: %w", path, err)
		}
		return &Lock{path: path, file: f}, nil
	}
	return nil, fmt.Errorf("acquire instance lock %s: file kept changing under us after %d attempts", path, maxAttempts)
}

// lockedCurrentFile reports whether the locked descriptor still refers to
// the inode the path names — i.e. nobody unlinked/recreated the lock file
// between our open and flock.
func lockedCurrentFile(f *os.File, path string) bool {
	locked, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	if err != nil {
		return false
	}
	return os.SameFile(locked, current)
}

// Release drops the lock on clean shutdown. The file is left in place:
// unlinking it would let a third process lock a fresh file while a second
// still holds the old inode, silently defeating the guard.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := l.file.Close() // closing the descriptor releases the flock
	l.file = nil
	if err != nil {
		return fmt.Errorf("release instance lock %s: %w", l.path, err)
	}
	return nil
}

func writeHolder(f *os.File) error {
	host, _ := os.Hostname()
	info := fmt.Sprintf("pid=%d host=%s started=%s\n",
		os.Getpid(), host, time.Now().UTC().Format(time.RFC3339))
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(info), 0); err != nil {
		return err
	}
	return f.Sync()
}

// readHolder best-effort reads the holder line the live owner wrote, for the
// refusal message. Returns "" (not an error) when unreadable or empty — the
// flock, not this metadata, is the source of truth.
func readHolder(f *os.File) string {
	buf := make([]byte, 256)
	n, err := f.ReadAt(buf, 0)
	if n == 0 && err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(buf[:n]), "\n", 2)[0])
	if line == "" {
		return ""
	}
	return " (" + line + ")"
}
