package reviewdbtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// pgChooser serves all of a repo's review data from Postgres, as the
// server's Chooser does. A handle opened without the repo's ID is refused,
// as the server refuses it: its ID keys its rows.
//
// Tests reuse repo ids (repotest derives one from the repo's name) in a
// fresh directory each, so the Postgres rows are keyed by the id and the
// bare path together, and each test's repo starts empty, as its git refs
// do.
//
// The Chooser also watches for review data reaching git (leaks): any
// review data ref (storetest.GitRecordRefs: a record, an op log, a
// description, a counter, a land journal or a CI request) in a repo it
// serves, looked for on every open as files, with no git process. Run
// fails the package when it saw one.
func pgChooser(db *reviewdb.DB) store.Chooser {
	return func(_ context.Context, repo store.Repo) (store.Backend, error) {
		if repo.ID == "" {
			return nil, fmt.Errorf("%w: the repo has no id, which keys its review data", store.ErrUnavailable)
		}
		if refs := storetest.GitRecordRefs(repo.Bare); len(refs) > 0 {
			leaks.note(repo.Bare, "review data refs in git: "+strings.Join(refs, " "))
		}
		key, err := rowKey(repo)
		if err != nil {
			return nil, err
		}
		pg, err := db.Backend(key)
		if err != nil {
			return nil, err
		}
		return lazyPG{Backend: pg, key: key}, nil
	}
}

// rowKey is the key repo's rows have in the tests' database: its id and
// its bare path together. Spellings of one path (relative, through a
// symlink such as macOS's /var) name one repo. Under KeyByID it is the
// id alone, as in production.
func rowKey(repo store.Repo) (string, error) {
	if keyByID.Load() && repo.ID != "" {
		return repo.ID, nil
	}
	dir, err := filepath.Abs(repo.Bare)
	if err != nil {
		return "", err
	}
	dir = resolveExisting(dir)
	if other, ok := folders.of(dir); ok {
		dir = other
	}
	sum := sha256.Sum256([]byte(dir))
	return repo.ID + "@" + hex.EncodeToString(sum[:8]), nil
}

// folders holds the SameRepo mappings in use.
var folders folderMap

// folderMap is the SameRepo mappings, each until its test ends.
type folderMap struct {
	mu   sync.Mutex
	maps []*func(dir string) (string, bool)
}

// of is the folder dir's rows are keyed by under a mapping, resolved as
// rowKey resolves its own; ok is false when no mapping takes dir.
func (f *folderMap) of(dir string) (string, bool) {
	f.mu.Lock()
	maps := slices.Clone(f.maps)
	f.mu.Unlock()
	for _, m := range maps {
		if other, ok := (*m)(dir); ok {
			abs, err := filepath.Abs(other)
			if err != nil {
				return "", false
			}
			return resolveExisting(abs), true
		}
	}
	return "", false
}

// SameRepo keys the review data of every folder same maps (its path,
// symlinks resolved) to another folder by that other folder for the rest
// of t: one repo, read and written in two folders. A test's storage core
// runs the repo's operations in its cache while the test's fixtures write
// the repo's review data by its folder under the test's repo root
// (repocachetest.Root), and both must find the same rows. A folder same
// does not take (ok false) keeps its own key.
func SameRepo(t testing.TB, same func(dir string) (other string, ok bool)) {
	t.Helper()
	folders.mu.Lock()
	folders.maps = append(folders.maps, &same)
	folders.mu.Unlock()
	t.Cleanup(func() {
		folders.mu.Lock()
		defer folders.mu.Unlock()
		folders.maps = slices.DeleteFunc(folders.maps, func(m *func(string) (string, bool)) bool { return m == &same })
	})
}

// resolveExisting resolves the symlinks of dir's longest prefix that
// exists, so a repo's key is the same before its directory is made, while
// it exists and after it is deleted (a repo delete deletes its rows after
// its directory).
func resolveExisting(dir string) string {
	var rest []string
	for p := dir; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		if filepath.Dir(p) == p {
			return dir
		}
		rest = append([]string{filepath.Base(p)}, rest...)
	}
}

// leakLog collects the leaks the Chooser saw, by repo, and the nested
// handle opens nestingWatch saw, by where they were opened.
type leakLog struct {
	mu     sync.Mutex
	seen   map[string]string
	nested map[string]bool
}

var leaks leakLog

func (l *leakLog) note(bare, what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]string{}
	}
	if _, ok := l.seen[bare]; !ok {
		l.seen[bare] = what
	}
}

func (l *leakLog) noteNested(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.nested == nil {
		l.nested = map[string]bool{}
	}
	l.nested[what] = true
}

// reset forgets every leak, for a new run.
func (l *leakLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = nil
	l.nested = nil
}

// report writes every leak to stderr and reports whether there were any.
func (l *leakLog) report() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for bare, what := range l.seen {
		fmt.Fprintf(os.Stderr, "reviewdbtest: review data reached git in %s: %s\n", bare, what)
	}
	for what := range l.nested {
		fmt.Fprintf(os.Stderr, "reviewdbtest: %s\n", what)
	}
	return len(l.seen) > 0 || len(l.nested) > 0
}

// lazyPG is a repo's Postgres backend whose units of work begin their
// transaction at their first read or write through the Writer, not
// before: a unit that touches no review data holds no transaction, and git
// work a unit does before its first review data runs outside one (design
// rule 2).
type lazyPG struct {
	store.Backend
	// key is the repo's key in the test rows. It leads RecordsVersion:
	// records_version counts per row key, and the app caches fingerprints by
	// repo ID, which the tests reuse.
	key string
}

// RecordsVersion is the rows' records version, led by the repo's key.
func (b lazyPG) RecordsVersion(ctx context.Context) (string, error) {
	return keyedVersion(ctx, b.key, b.Backend)
}

func keyedVersion(ctx context.Context, key string, r store.Reader) (string, error) {
	v, err := r.RecordsVersion(ctx)
	if err != nil {
		return "", err
	}
	return key + ":" + v, nil
}

// Apply runs fn with a Writer whose Postgres transaction begins at fn's
// first read or write through it, and commits when fn returns nil.
//
// When fn does not return (a panic, or t.FailNow's runtime.Goexit), the
// transaction is rolled back on the way out, so it never holds its
// connection for the rest of the package.
func (b lazyPG) Apply(ctx context.Context, fn func(w store.Writer) error) error {
	lr := &lazyRecords{ctx: ctx, b: b.Backend}
	returned := false
	defer func() {
		if !returned {
			_ = lr.finish(errAborted)
		}
	}()
	err := fn(lazyWriter{key: b.key, records: lr})
	returned = true
	return lr.finish(err)
}

// errAborted rolls back a unit whose function did not return.
var errAborted = errors.New("reviewdbtest: the unit of work did not return")

// lazyRecords is the Postgres unit of work, begun on first use. Backend.Apply
// runs its unit inside a callback, so the transaction runs on a goroutine of
// its own: the callback hands its Writer over and waits for fn's result,
// which commits or rolls the transaction back. fn uses the Writer from its
// own goroutine, one call at a time.
type lazyRecords struct {
	ctx    context.Context
	b      store.Backend
	w      store.Writer
	done   chan error // fn's result, to the transaction's goroutine
	result chan error // the transaction's outcome
}

// writer is the unit's Writer, beginning the transaction on first use.
func (l *lazyRecords) writer() (store.Writer, error) {
	if l.w != nil {
		return l.w, nil
	}
	ready := make(chan store.Writer, 1)
	done, result := make(chan error, 1), make(chan error, 1)
	go func() {
		result <- l.b.Apply(l.ctx, func(w store.Writer) error {
			ready <- w
			select {
			case err := <-done:
				return err
			case <-l.ctx.Done():
				return l.ctx.Err()
			}
		})
	}()
	select {
	case w := <-ready:
		l.w, l.done, l.result = w, done, result
		return w, nil
	case err := <-result:
		return nil, err
	}
}

// finish ends the unit with fn's result err: it commits the transaction
// when err is nil and rolls it back otherwise, and returns the backend's
// outcome: err as the backend reports it, or the commit's failure. It
// ends the unit once; a second call returns err.
func (l *lazyRecords) finish(err error) error {
	if l.done == nil {
		return err
	}
	done := l.done
	l.done = nil
	done <- err
	// The transaction's outcome is fn's error as the backend returns it
	// (with what it adds, such as store.ErrUnitDeadline for a unit past
	// its deadline), or the commit's failure.
	if cerr := <-l.result; cerr != nil {
		return cerr
	}
	return err
}

// lazyWriter is lazyPG's Writer: every read and write goes to the unit's
// transaction, begun on first use.
type lazyWriter struct {
	key     string
	records *lazyRecords
}

func (w lazyWriter) RecordsVersion(ctx context.Context) (string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", err
	}
	return keyedVersion(ctx, w.key, rw)
}

func (w lazyWriter) LoadReview(ctx context.Context, reviewID string) (*store.Review, string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, "", err
	}
	return rw.LoadReview(ctx, reviewID)
}

func (w lazyWriter) ListReviewRecords(ctx context.Context, f store.Filter) ([]store.Record, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ListReviewRecords(ctx, f)
}

func (w lazyWriter) ListReviewIDs(ctx context.Context) ([]string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ListReviewIDs(ctx)
}

func (w lazyWriter) ReviewVersions(ctx context.Context, reviewIDs []string) (map[string]string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReviewVersions(ctx, reviewIDs)
}

func (w lazyWriter) ScanReviewRecords(ctx context.Context, fn func(store.Record)) (store.RecordScan, error) {
	rw, err := w.records.writer()
	if err != nil {
		return store.RecordScan{}, err
	}
	return rw.ScanReviewRecords(ctx, fn)
}

func (w lazyWriter) NextReviewID(ctx context.Context) (int, error) {
	rw, err := w.records.writer()
	if err != nil {
		return 0, err
	}
	return rw.NextReviewID(ctx)
}

func (w lazyWriter) DeleteReviewOps(ctx context.Context, reviewID string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.DeleteReviewOps(ctx, reviewID)
}

func (w lazyWriter) ReviewOps(ctx context.Context, reviewID string) ([]store.AuthorOps, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReviewOps(ctx, reviewID)
}

func (w lazyWriter) UserOps(ctx context.Context, reviewID, authorULID string) ([]json.RawMessage, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.UserOps(ctx, reviewID, authorULID)
}

func (w lazyWriter) ReviewsOps(ctx context.Context, reviewIDs []string, f store.OpFilter) (map[string][]store.AuthorOps, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReviewsOps(ctx, reviewIDs, f)
}

func (w lazyWriter) OpVersions(ctx context.Context, reviewIDs []string) (map[string]string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.OpVersions(ctx, reviewIDs)
}

func (w lazyWriter) PatchsetTips(ctx context.Context) ([]store.PatchsetTip, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.PatchsetTips(ctx)
}

func (w lazyWriter) ReviewSummaries(ctx context.Context, reviewIDs []string) (map[string]store.Summary, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReviewSummaries(ctx, reviewIDs)
}

func (w lazyWriter) CommentOps(ctx context.Context, reviewID, commentID string) ([]store.AuthorOps, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.CommentOps(ctx, reviewID, commentID)
}

func (w lazyWriter) ReviewsActivity(ctx context.Context, reviewIDs []string) (map[string]store.OpActivity, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReviewsActivity(ctx, reviewIDs)
}

func (w lazyWriter) CommentReview(ctx context.Context, commentID string) (string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", err
	}
	return rw.CommentReview(ctx, commentID)
}

func (w lazyWriter) LoadBranchDescription(ctx context.Context, branch string) (*store.BranchDescription, string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, "", err
	}
	return rw.LoadBranchDescription(ctx, branch)
}

func (w lazyWriter) BranchDescriptions(ctx context.Context) (map[string]*store.BranchDescription, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.BranchDescriptions(ctx)
}

func (w lazyWriter) ReadyLine(ctx context.Context, branch string) (string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", err
	}
	return rw.ReadyLine(ctx, branch)
}

func (w lazyWriter) ReadyLineLowered(ctx context.Context, branch string) (string, time.Time, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", time.Time{}, err
	}
	return rw.ReadyLineLowered(ctx, branch)
}

func (w lazyWriter) NoteReadyLineLowered(ctx context.Context, branch, from string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.NoteReadyLineLowered(ctx, branch, from)
}

func (w lazyWriter) ReadyLines(ctx context.Context) (map[string]string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.ReadyLines(ctx)
}

func (w lazyWriter) LandJournals(ctx context.Context) ([]string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.LandJournals(ctx)
}

func (w lazyWriter) LandJournal(ctx context.Context, id string) ([]byte, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.LandJournal(ctx, id)
}

func (w lazyWriter) SaveReview(ctx context.Context, r *store.Review, oldVersion string) (string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", err
	}
	if f := saveFault.Load(); f != nil {
		if err := (*f)(r); err != nil {
			return "", err
		}
	}
	return rw.SaveReview(ctx, r, oldVersion)
}

func (w lazyWriter) DeleteReview(ctx context.Context, reviewID string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.DeleteReview(ctx, reviewID)
}

func (w lazyWriter) Flush(ctx context.Context) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.Flush(ctx)
}

func (w lazyWriter) AppendOps(ctx context.Context, b store.OpBundle) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.AppendOps(ctx, b)
}

func (w lazyWriter) SaveBranchDescription(ctx context.Context, d *store.BranchDescription, oldVersion string) (string, error) {
	rw, err := w.records.writer()
	if err != nil {
		return "", err
	}
	return rw.SaveBranchDescription(ctx, d, oldVersion)
}

func (w lazyWriter) DeleteBranchDescription(ctx context.Context, branch string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.DeleteBranchDescription(ctx, branch)
}

func (w lazyWriter) SetReadyLine(ctx context.Context, branch, reviewID, byULID string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.SetReadyLine(ctx, branch, reviewID, byULID)
}

func (w lazyWriter) AllocateReviewID(ctx context.Context) (int, error) {
	rw, err := w.records.writer()
	if err != nil {
		return 0, err
	}
	return rw.AllocateReviewID(ctx)
}

func (w lazyWriter) AllocatePushID(ctx context.Context) (int, error) {
	rw, err := w.records.writer()
	if err != nil {
		return 0, err
	}
	return rw.AllocatePushID(ctx)
}

func (w lazyWriter) WriteLandJournal(ctx context.Context, id string, body []byte) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.WriteLandJournal(ctx, id, body)
}

func (w lazyWriter) DeleteLandJournal(ctx context.Context, id string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.DeleteLandJournal(ctx, id)
}

func (w lazyWriter) RecordedBranch(ctx context.Context, branch string) (store.RecordedBranch, error) {
	rw, err := w.records.writer()
	if err != nil {
		return store.RecordedBranch{}, err
	}
	return rw.RecordedBranch(ctx, branch)
}

func (w lazyWriter) RecordedBranches(ctx context.Context) (map[string]store.RecordedBranch, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.RecordedBranches(ctx)
}

func (w lazyWriter) Push(ctx context.Context, id string) (*store.Push, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.Push(ctx, id)
}

func (w lazyWriter) NewestPush(ctx context.Context, branch, blob string) (*store.Push, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.NewestPush(ctx, branch, blob)
}

func (w lazyWriter) RecordPush(ctx context.Context, p store.Push) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.RecordPush(ctx, p)
}

func (w lazyWriter) RecordManifest(ctx context.Context, branch, oldBlob, blob string, body []byte) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.RecordManifest(ctx, branch, oldBlob, blob, body)
}

func (w lazyWriter) SetPushOutput(ctx context.Context, branch, blob, output string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.SetPushOutput(ctx, branch, blob, output)
}

func (w lazyWriter) NoteCatchupFailure(ctx context.Context, branch, msg string) (int, error) {
	rw, err := w.records.writer()
	if err != nil {
		return 0, err
	}
	return rw.NoteCatchupFailure(ctx, branch, msg)
}

func (w lazyWriter) ClearCatchupFailures(ctx context.Context, branch string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.ClearCatchupFailures(ctx, branch)
}

func (w lazyWriter) PrunePushes(ctx context.Context, now time.Time, current map[string]string) (int, error) {
	rw, err := w.records.writer()
	if err != nil {
		return 0, err
	}
	return rw.PrunePushes(ctx, now, current)
}

func (w lazyWriter) StackReviewers(ctx context.Context, branch string) ([]store.StackReviewer, error) {
	rw, err := w.records.writer()
	if err != nil {
		return nil, err
	}
	return rw.StackReviewers(ctx, branch)
}

func (w lazyWriter) FrequentReviewers(ctx context.Context, authorULID string, n int) (store.FrequentReviewers, error) {
	rw, err := w.records.writer()
	if err != nil {
		return store.FrequentReviewers{}, err
	}
	return rw.FrequentReviewers(ctx, authorULID, n)
}

func (w lazyWriter) AddStackReviewer(ctx context.Context, branch, key, byULID string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.AddStackReviewer(ctx, branch, key, byULID)
}

func (w lazyWriter) RemoveStackReviewer(ctx context.Context, branch, key string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.RemoveStackReviewer(ctx, branch, key)
}

func (w lazyWriter) DeleteStackReviewers(ctx context.Context, branch string) error {
	rw, err := w.records.writer()
	if err != nil {
		return err
	}
	return rw.DeleteStackReviewers(ctx, branch)
}
