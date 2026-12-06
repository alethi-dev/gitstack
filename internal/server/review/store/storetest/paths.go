package storetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The record functions of package store take an operation's handle. Tests
// and fixtures that hold only a bare repo path read and seed records
// through the shims below instead: each opens the handle the server would
// open for that repo, does one call through it, and closes it.

// Repo is the store.Repo of the bare repo at bare, with the stable id the
// server names a repo's directory for (<id>.git, see gsrepo.Dir), so a
// handle opened on it is keyed as the server's handle on that repo. It
// fails t for a bare repo outside that layout (t.TempDir()/a.git) that no
// UseRepoID named: such a repo has no id, and the store refuses it.
//
// Repo also checks, when t ends, that no review data ref (GitRecordRefs: a
// record, an op log, a description, a counter, a land journal or a CI
// request) is in git: data an operation wrote to git behind the store.
func Repo(t testing.TB, bare string) store.Repo {
	t.Helper()
	r, err := repo(bare)
	if err != nil {
		t.Fatal(err)
	}
	checkNoGitRecords(t, r)
	return r
}

// checked holds the (test, repo) pairs checkNoGitRecords registered.
var checked sync.Map

type checkKey struct {
	t    testing.TB
	path string
}

// checkNoGitRecords registers, once per test and repo, the cleanup that
// fails t when a review data ref is in git. Cleanups run before t's
// temporary directories are removed.
func checkNoGitRecords(t testing.TB, r store.Repo) {
	if r.ID == "" {
		return
	}
	k := checkKey{t, cleanPath(r.Bare)}
	if _, dup := checked.LoadOrStore(k, struct{}{}); dup {
		return
	}
	t.Cleanup(func() {
		defer checked.Delete(k)
		if refs := GitRecordRefs(r.Bare); len(refs) > 0 {
			t.Errorf("storetest: review data reached git in %s, whose review data is in Postgres: %s", r.Bare, strings.Join(refs, " "))
		}
	})
}

// GitRecordRefs lists the review data refs in the bare repo at bare, loose
// or packed, by reading its files (no git process): the refs git kept
// review data in before the cutover (store.OldReviewDataRef). Patchset
// pins and manifests stay in git and are not listed.
func GitRecordRefs(bare string) []string {
	var out []string
	for _, top := range []string{"refs/gitstack", "refs/reviews"} {
		root := filepath.Join(bare, filepath.FromSlash(top))
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(bare, p)
			if err != nil {
				return nil
			}
			if ref := filepath.ToSlash(rel); IsReviewDataRef(ref) {
				out = append(out, ref)
			}
			return nil
		})
	}
	packed, _ := os.ReadFile(filepath.Join(bare, "packed-refs"))
	for line := range strings.Lines(string(packed)) {
		_, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if IsReviewDataRef(ref) {
			out = append(out, ref)
		}
	}
	return out
}

// IsReviewDataRef reports whether ref is where git kept review data that
// moved to Postgres (see GitRecordRefs).
func IsReviewDataRef(ref string) bool {
	return store.OldReviewDataRef(ref) != ""
}

func repo(bare string) (store.Repo, error) {
	if id, ok := repoIDs.Load(cleanPath(bare)); ok {
		return store.Repo{ID: id.(string), Bare: bare}, nil
	}
	id, ok := gsrepo.IDFromDirName(filepath.Base(bare))
	if !ok {
		return store.Repo{}, fmt.Errorf("storetest: %s is not named for a repo id (<id>.git); name it so, or call storetest.UseRepoID", bare)
	}
	return store.Repo{ID: id, Bare: bare}, nil
}

// repoIDs holds the ids tests gave bare repos (UseRepoID), by path.
var repoIDs sync.Map

// UseRepoID names the bare repo at bare, whose directory is not named for a
// repo id, as the repo id: a fixture that serves it under a root of its own
// (by symlink, as the ui fixtures place a repo) opens it with that id, and
// the shims then open it as that repo too. The name ends with t.
func UseRepoID(t testing.TB, bare, id string) {
	t.Helper()
	p := cleanPath(bare)
	repoIDs.Store(p, id)
	t.Cleanup(func() { repoIDs.Delete(p) })
}

func cleanPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

// Open opens the handle on the bare repo at bare (see Repo). Close it.
func Open(ctx context.Context, bare string) (*store.Handle, error) {
	r, err := repo(bare)
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, r)
}

// MustOpen is Open for a test, with Repo's check: it fails t when the
// handle cannot be opened, and closes the handle when t ends.
func MustOpen(t testing.TB, bare string) *store.Handle {
	t.Helper()
	r := Repo(t, bare)
	h, err := store.Open(context.Background(), r)
	if err != nil {
		t.Fatalf("storetest: open review data of %s: %v", bare, err)
	}
	t.Cleanup(h.Close)
	return h
}

// MoveRepo renames the bare repo at from to to, for a fixture built in a
// directory of its own and moved into place, and carries its review
// records along: they are read through the handle on from and saved
// through the one on to, since a Postgres row is keyed by the repo, which
// the move changes. from must be named for a repo id, or named one by
// UseRepoID.
func MoveRepo(t testing.TB, from, to string) {
	t.Helper()
	ctx := context.Background()
	src := MustOpen(t, from)
	recs, err := src.ListReviewRecords(ctx, store.Filter{})
	if err != nil {
		t.Fatalf("storetest: list the records of %s: %v", from, err)
	}
	dropRecords(t, func(fn func(store.Writer) error) error { return store.Apply(ctx, src, fn) }, recs)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("storetest: move %s: %v", from, err)
	}
	dst := MustOpen(t, to)
	for _, r := range recs {
		if _, err := store.SaveReview(ctx, dst, r.Review, ""); err != nil {
			t.Fatalf("storetest: move %s: %v", r.Review.ReviewID, err)
		}
	}
}

// dropRecords deletes recs' records in a unit of work apply runs, leaving
// their pins.
func dropRecords(t testing.TB, apply func(func(store.Writer) error) error, recs []store.Record) {
	t.Helper()
	ctx := context.Background()
	if err := apply(func(w store.Writer) error {
		for _, r := range recs {
			if err := w.DeleteReview(ctx, r.Review.ReviewID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("storetest: drop records: %v", err)
	}
}

// with runs fn on a handle on the repo at bare, then closes it.
func with(ctx context.Context, bare string, fn func(h *store.Handle) error) error {
	h, err := Open(ctx, bare)
	if err != nil {
		return err
	}
	defer h.Close()
	return fn(h)
}

// LoadReview is Handle.LoadReview on the repo at bare.
func LoadReview(ctx context.Context, bare, reviewID string) (rev *store.Review, version string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		rev, version, err = h.LoadReview(ctx, reviewID)
		return err
	})
	return rev, version, err
}

// SaveReview is store.SaveReview on the repo at bare.
func SaveReview(ctx context.Context, bare string, r *store.Review, oldVersion string) (version string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		version, err = store.SaveReview(ctx, h, r, oldVersion)
		return err
	})
	return version, err
}

// MarkReady puts the ready line of branch's stack at reviewID on the repo
// at bare, for a fixture whose stack other people's dashboards should
// list.
func MarkReady(t testing.TB, bare, branch, reviewID string) {
	t.Helper()
	ctx := context.Background()
	if err := with(ctx, bare, func(h *store.Handle) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			return w.SetReadyLine(ctx, branch, reviewID, "")
		})
	}); err != nil {
		t.Fatalf("storetest: mark %s ready on %s: %v", reviewID, branch, err)
	}
}

// Mutate is store.Mutate on the repo at bare.
func Mutate(ctx context.Context, bare, reviewID string, mutate func(*store.Review) error) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.Mutate(ctx, h, reviewID, mutate)
	})
}

// AppendPatchset is store.AppendPatchset on the repo at bare.
func AppendPatchset(ctx context.Context, bare, reviewID string, p store.Patchset) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.AppendPatchset(ctx, h, reviewID, p)
	})
}

// DeleteReview is store.DeleteReview on the repo at bare.
func DeleteReview(ctx context.Context, bare, reviewID string) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.DeleteReview(ctx, h, bare, reviewID)
	})
}

// ListReviews is store.ListReviews on the repo at bare.
func ListReviews(ctx context.Context, bare string, f store.Filter) (revs []*store.Review, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		revs, err = store.ListReviews(ctx, h, f)
		return err
	})
	return revs, err
}

// ListReviewIDs is Handle.ListReviewIDs on the repo at bare.
func ListReviewIDs(ctx context.Context, bare string) (ids []string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		ids, err = h.ListReviewIDs(ctx)
		return err
	})
	return ids, err
}

// LoadBranchDescription is Handle.LoadBranchDescription on the repo at
// bare.
func LoadBranchDescription(ctx context.Context, bare, branch string) (d *store.BranchDescription, version string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		d, version, err = h.LoadBranchDescription(ctx, branch)
		return err
	})
	return d, version, err
}

// SaveBranchDescription is store.SaveBranchDescription on the repo at bare.
func SaveBranchDescription(ctx context.Context, bare string, d *store.BranchDescription, oldVersion string) (version string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		version, err = store.SaveBranchDescription(ctx, h, d, oldVersion)
		return err
	})
	return version, err
}

// SetBranchDescription is store.SetBranchDescription on the repo at bare.
func SetBranchDescription(ctx context.Context, bare, branch, description, updatedByULID string) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.SetBranchDescription(ctx, h, branch, description, updatedByULID)
	})
}

// AllocateReviewID is store.AllocateReviewID on the repo at bare.
func AllocateReviewID(ctx context.Context, bare string) (n int, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		n, err = store.AllocateReviewID(ctx, h)
		return err
	})
	return n, err
}

// HandOut raises the review counter of the repo at bare past each of ids
// (R<n>), as the gs review create calls that carve those reviews would
// have, for a test that pushes a manifest naming reviews it never created:
// the push gate refuses a review number the repo never handed out.
// Malformed ids are skipped.
func HandOut(t testing.TB, bare string, ids ...string) {
	t.Helper()
	ctx := context.Background()
	if err := with(ctx, bare, func(h *store.Handle) error {
		next, err := h.NextReviewID(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var n int
			if _, err := fmt.Sscanf(id, "R%d", &n); err != nil || fmt.Sprintf("R%d", n) != id {
				continue
			}
			for next <= n {
				got, err := store.AllocateReviewID(ctx, h)
				if err != nil {
					return err
				}
				next = got + 1
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("storetest: hand out %v: %v", ids, err)
	}
}

// LandJournals is Handle.LandJournals on the repo at bare.
func LandJournals(ctx context.Context, bare string) (ids []string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		ids, err = h.LandJournals(ctx)
		return err
	})
	return ids, err
}

// CIRequests is Handle.CIRequests on the repo at bare.
func CIRequests(ctx context.Context, bare string) (reqs map[string]string, err error) {
	err = with(ctx, bare, func(h *store.Handle) error {
		reqs, err = h.CIRequests(ctx)
		return err
	})
	return reqs, err
}

// SetCIRequest records a CI request for reviewID at tip on the repo at
// bare, replacing any it has.
func SetCIRequest(ctx context.Context, bare, reviewID, tip string) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			prev, err := w.CIRequest(ctx, reviewID)
			if err != nil {
				return err
			}
			return w.SetCIRequest(ctx, reviewID, tip, prev)
		})
	})
}

// DropCIRequest drops reviewID's CI request on the repo at bare if it is
// still for tip.
func DropCIRequest(ctx context.Context, bare, reviewID, tip string) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			return w.DropCIRequest(ctx, reviewID, tip)
		})
	})
}

// CheckStackBase is store.CheckStackBase on the repo at bare.
func CheckStackBase(ctx context.Context, bare, branch, base string, managed func(branch string) (bool, error)) error {
	return with(ctx, bare, func(h *store.Handle) error {
		return store.CheckStackBase(ctx, h, bare, branch, base, managed)
	})
}

// RecordManifest sets branch's recorded manifest, in the repo at bare, to
// the manifest its manifest ref holds now (none when the ref is gone): the
// state the import leaves every manifest ref in, and the one the server's
// own manifest writes keep (the design's rule 7). It is for a fixture that
// writes a branch's records and its manifest itself, as the server would,
// rather than through a push: without it, the branch's next catch-up
// (every repo-locked operation on it runs one first) would take the
// fixture's manifest for a push nobody recorded.
func RecordManifest(t testing.TB, bare, branch string) {
	t.Helper()
	ctx := context.Background()
	h, err := Open(ctx, bare)
	if err != nil {
		t.Fatalf("storetest: open review data of %s: %v", bare, err)
	}
	defer h.Close()
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatalf("storetest: record the manifest of %s: %v", branch, err)
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		blob, err = "", nil
	}
	if err != nil {
		t.Fatalf("storetest: record the manifest of %s: %v", branch, err)
	}
	var body []byte
	if blob != "" {
		out, err := exec.CommandContext(ctx, "git", "--git-dir", bare, "cat-file", "blob", blob).Output()
		if err != nil {
			t.Fatalf("storetest: read the manifest of %s: %v", branch, err)
		}
		body = out
	}
	rb, err := h.RecordedBranch(ctx, branch)
	if err != nil {
		t.Fatalf("storetest: record the manifest of %s: %v", branch, err)
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.RecordManifest(ctx, branch, rb.Manifest, blob, body)
	}); err != nil {
		t.Fatalf("storetest: record the manifest of %s: %v", branch, err)
	}
}
