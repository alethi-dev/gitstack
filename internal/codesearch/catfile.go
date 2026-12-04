package codesearch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// catFile is one long-lived `git cat-file --batch` process for one repo.
// Its stdin only ever receives hex-validated object ids, one per line.
type catFile struct {
	gitDir string
	stdin  io.WriteCloser
	stdout *bufio.Reader
	kill   func()
	// idle fires the idle-timeout reap while the process sits in the pool.
	idle *time.Timer
}

func (e *Engine) startCatFile(gitDir string) (*catFile, error) {
	// The process outlives any one request, so it does not take a
	// request's context; the pool's idle timeout and a request's
	// cancellation (which kills it mid-read) end it instead.
	cmd := e.opts.Command(context.Background(), gitcmd.Options{GitDir: gitDir}, "cat-file", "--batch")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codesearch: cat-file stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codesearch: cat-file stdout: %w", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("codesearch: cat-file start: %w", err)
	}
	var once sync.Once
	p := &catFile{
		gitDir: gitDir,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64<<10),
	}
	p.kill = func() {
		once.Do(func() {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			go func() { _ = cmd.Wait() }()
		})
	}
	return p, nil
}

// errBlobTooLarge marks a cat-file reply larger than the engine reads. The
// listing's sizes keep such blobs out of every request, so hitting it
// means the process is out of step; it is discarded.
var errBlobTooLarge = errors.New("codesearch: blob larger than the read limit")

// request writes one batch of object ids. Every id is re-checked here,
// the last gate before cat-file's stdin.
func (p *catFile) request(oids []string) error {
	var buf bytes.Buffer
	for _, oid := range oids {
		if !ValidSHA(oid) {
			return fmt.Errorf("codesearch: refusing non-hex object id %q", truncateForError([]byte(oid)))
		}
		buf.WriteString(oid)
		buf.WriteByte('\n')
	}
	_, err := p.stdin.Write(buf.Bytes())
	return err
}

// readOne reads the next reply: "<oid> blob <size>\n<content>\n", or
// "<oid> missing\n" (content nil, found false).
func (p *catFile) readOne(want string, maxBytes int64) (content []byte, found bool, err error) {
	header, err := p.stdout.ReadSlice('\n')
	if err != nil {
		return nil, false, fmt.Errorf("codesearch: cat-file header: %w", err)
	}
	fields := bytes.Fields(header)
	if len(fields) == 2 && string(fields[1]) == "missing" {
		return nil, false, nil
	}
	if len(fields) != 3 || string(fields[0]) != want {
		return nil, false, fmt.Errorf("codesearch: unexpected cat-file header %q", truncateForError(header))
	}
	if string(fields[1]) != "blob" {
		return nil, false, fmt.Errorf("codesearch: object %s is a %s, not a blob", want, fields[1])
	}
	size, err := strconv.ParseInt(string(fields[2]), 10, 64)
	if err != nil || size < 0 {
		return nil, false, fmt.Errorf("codesearch: cat-file size %q", fields[2])
	}
	if size > maxBytes {
		return nil, false, errBlobTooLarge
	}
	content = make([]byte, size+1)
	if _, err := io.ReadFull(p.stdout, content); err != nil {
		return nil, false, fmt.Errorf("codesearch: cat-file body: %w", err)
	}
	if content[size] != '\n' {
		return nil, false, errors.New("codesearch: cat-file body not newline-terminated")
	}
	return content[:size], true, nil
}

// procPool holds idle cat-file processes per repo, bounded per repo
// (ProcsPerRepo) and in total (MaxProcs). An idle process is reaped after
// ProcIdleTimeout; one that errors, or whose request is canceled mid-read,
// is killed rather than returned, so the next request starts clean.
type procPool struct {
	opts Options

	mu      sync.Mutex
	idle    map[string][]*catFile
	perRepo map[string]int
	live    int
	// changed is closed (and replaced) whenever a process is released or
	// dies, waking acquirers blocked on a cap.
	changed chan struct{}
}

func newProcPool(opts Options) *procPool {
	return &procPool{
		opts:    opts,
		idle:    map[string][]*catFile{},
		perRepo: map[string]int{},
		changed: make(chan struct{}),
	}
}

// notifyLocked wakes every waiter. Callers hold mu.
func (pp *procPool) notifyLocked() {
	close(pp.changed)
	pp.changed = make(chan struct{})
}

// forgetLocked drops a process from the live counts. Callers hold mu.
func (pp *procPool) forgetLocked(gitDir string) {
	pp.live--
	if pp.perRepo[gitDir]--; pp.perRepo[gitDir] <= 0 {
		delete(pp.perRepo, gitDir)
	}
	pp.notifyLocked()
}

// removeIdleLocked takes p out of its repo's idle list, reporting whether
// it was there. Callers hold mu.
func (pp *procPool) removeIdleLocked(p *catFile) bool {
	list := pp.idle[p.gitDir]
	for i, q := range list {
		if q == p {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(pp.idle, p.gitDir)
			} else {
				pp.idle[p.gitDir] = list
			}
			return true
		}
	}
	return false
}

// acquire returns a process for gitDir: an idle one, a new one when the
// caps allow, or (once the global cap is reached) a new one in place of
// another repo's idle process. Otherwise it waits for a release.
func (pp *procPool) acquire(ctx context.Context, e *Engine, gitDir string) (*catFile, error) {
	for {
		pp.mu.Lock()
		if list := pp.idle[gitDir]; len(list) > 0 {
			p := list[len(list)-1]
			pp.removeIdleLocked(p)
			p.idle.Stop()
			pp.mu.Unlock()
			return p, nil
		}
		if pp.perRepo[gitDir] < pp.opts.ProcsPerRepo {
			var victim *catFile
			if pp.live >= pp.opts.MaxProcs {
				victim = pp.anyIdleLocked()
				if victim != nil {
					pp.removeIdleLocked(victim)
					victim.idle.Stop()
					pp.forgetLocked(victim.gitDir)
				}
			}
			if pp.live < pp.opts.MaxProcs {
				pp.live++
				pp.perRepo[gitDir]++
				pp.mu.Unlock()
				if victim != nil {
					victim.kill()
				}
				p, err := e.startCatFile(gitDir)
				if err != nil {
					pp.mu.Lock()
					pp.forgetLocked(gitDir)
					pp.mu.Unlock()
					return nil, err
				}
				return p, nil
			}
		}
		wake := pp.changed
		pp.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wake:
		}
	}
}

func (pp *procPool) anyIdleLocked() *catFile {
	for _, list := range pp.idle {
		if len(list) > 0 {
			return list[0]
		}
	}
	return nil
}

// release returns p to the pool when healthy, else kills it.
func (pp *procPool) release(p *catFile, healthy bool) {
	if !healthy {
		p.kill()
		pp.mu.Lock()
		pp.forgetLocked(p.gitDir)
		pp.mu.Unlock()
		return
	}
	pp.mu.Lock()
	pp.idle[p.gitDir] = append(pp.idle[p.gitDir], p)
	p.idle = time.AfterFunc(pp.opts.ProcIdleTimeout, func() { pp.reap(p) })
	pp.notifyLocked()
	pp.mu.Unlock()
}

// reap kills p if it is still idle.
func (pp *procPool) reap(p *catFile) {
	pp.mu.Lock()
	if !pp.removeIdleLocked(p) {
		pp.mu.Unlock()
		return
	}
	pp.forgetLocked(p.gitDir)
	pp.mu.Unlock()
	p.kill()
}

// closeIdle kills every idle process.
func (pp *procPool) closeIdle() {
	pp.mu.Lock()
	var all []*catFile
	for _, list := range pp.idle {
		all = append(all, list...)
	}
	for _, p := range all {
		pp.removeIdleLocked(p)
		p.idle.Stop()
		pp.forgetLocked(p.gitDir)
	}
	pp.mu.Unlock()
	for _, p := range all {
		p.kill()
	}
}

// stats reports live and idle process counts.
func (pp *procPool) stats() (live, idle int) {
	pp.mu.Lock()
	defer pp.mu.Unlock()
	for _, list := range pp.idle {
		idle += len(list)
	}
	return pp.live, idle
}

// blob is a cached blob: its content, or just the fact that it is binary.
type blob struct {
	data   []byte
	binary bool
}

type blobKey struct {
	gitDir string
	oid    string
}

// blobBatch is how many object ids one cat-file round trip requests. The
// ids (≤65 bytes each) fit a pipe buffer, so writing a batch before
// reading its replies cannot deadlock.
const blobBatch = 64

// binarySniff is how much of a blob the NUL check looks at, like git's.
const binarySniff = 8 << 10

// IsBinary reports whether b looks binary by git's heuristic: a NUL byte
// in its first 8 KiB.
func IsBinary(b []byte) bool {
	return bytes.IndexByte(b[:min(len(b), binarySniff)], 0) >= 0
}

// readBlobs calls fn, in order, with the content of each of entries (which
// must come from a Listing of gitDir). Blobs are served from the per-repo
// cache or read through a pooled cat-file process in batches; binary
// blobs are passed with binary set and no content. fn returning a non-nil
// error stops the walk after the current batch and readBlobs returns it.
// Entries larger than MaxBlobBytes must be filtered out by the caller.
func (e *Engine) readBlobs(ctx context.Context, gitDir string, entries []Entry, fn func(i int, b blob) error) error {
	var (
		p       *catFile
		healthy = true
	)
	defer func() {
		if p != nil {
			e.procs.release(p, healthy)
		}
	}()
	got := make([]blob, blobBatch)
	var miss []int
	var oids []string
	for start := 0; start < len(entries); start += blobBatch {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := entries[start:min(len(entries), start+blobBatch)]
		miss, oids = miss[:0], oids[:0]
		for i, ent := range batch {
			if b, ok := e.blobs.get(blobKey{gitDir, ent.Blob}); ok {
				got[i] = b
				continue
			}
			miss = append(miss, i)
			oids = append(oids, ent.Blob)
		}
		if len(miss) > 0 {
			if p == nil {
				var err error
				if p, err = e.procs.acquire(ctx, e, gitDir); err != nil {
					return err
				}
			}
			if err := e.fetchBatch(ctx, p, gitDir, miss, oids, got); err != nil {
				healthy = false
				return err
			}
		}
		var stop error
		for i := range batch {
			if stop = fn(start+i, got[i]); stop != nil {
				break
			}
		}
		clear(got)
		if stop != nil {
			return stop
		}
	}
	return nil
}

// fetchBatch reads the missing blobs of one batch into got and the cache.
// A context canceled mid-read kills the process, which unblocks the read;
// a process the cancellation reached is reported unhealthy even when the
// read itself finished first.
func (e *Engine) fetchBatch(ctx context.Context, p *catFile, gitDir string, miss []int, oids []string, got []blob) error {
	stop := context.AfterFunc(ctx, p.kill)
	err := e.fetchBatchOn(p, gitDir, miss, oids, got)
	if !stop() {
		return ctx.Err()
	}
	return err
}

func (e *Engine) fetchBatchOn(p *catFile, gitDir string, miss []int, oids []string, got []blob) error {
	if err := p.request(oids); err != nil {
		return err
	}
	for k, i := range miss {
		data, found, err := p.readOne(oids[k], e.opts.MaxBlobBytes)
		if err != nil {
			return err
		}
		if !found {
			// A listed blob the object store cannot produce (a damaged
			// repo) is skipped like a binary one, and not cached.
			got[i] = blob{binary: true}
			continue
		}
		b := blob{data: data}
		if IsBinary(data) {
			b = blob{binary: true}
		}
		got[i] = b
		e.blobs.put(blobKey{gitDir, oids[k]}, b, int64(len(b.data))+blobEntryOverhead+int64(len(gitDir)))
	}
	return nil
}

// blobEntryOverhead approximates a cache entry's bookkeeping bytes, so
// many tiny (or binary, content-free) entries still count against the
// budget.
const blobEntryOverhead = 160
