package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// ErrIntegrity is returned when a repo rebuilt from the truth fails its
// check: a ref points at an object no pack holds, or an object it reaches
// is missing.
var ErrIntegrity = errors.New("repocache: integrity check failed")

// ErrNotChecked is a check that could not run to an answer: Postgres or
// the bucket could not be read (an outage), or the check's own work in
// the scratch failed. It says nothing about the repo, so it is neither a
// pass nor a failure: nothing is recorded, the mismatch alarm does not
// count it, and the next pass checks the repo again. A repo that can
// never be checked shows as checks_stale after 48 hours.
var ErrNotChecked = errors.New("repocache: the check could not run")

// IntegrityReport describes one passed check.
type IntegrityReport struct {
	Version int64
	Refs    int
	Packs   int
	// Basis is what the check's snapshot saw: the repo's compaction swap
	// count (every pack replaced by then was checked through the pack that
	// replaced it) and its check generation, which a pass is recorded
	// against.
	Basis refstore.CheckBasis
	// Reused counts the live packs the check took from the packs an
	// earlier connectivity check of the repo downloaded and verified
	// (kept.go), not from the bucket.
	Reused int
	// Unrecorded lists the repo's pack files in the bucket with neither a
	// pack row nor an upload record. They fail nothing, but nothing may
	// delete them either: the orphan sweep needs an upload record. A count
	// above zero means files got there some other way (a database restored
	// to before them, another environment), worth a look.
	Unrecorded []string
}

// CheckIntegrity rebuilds repo from the bucket and Postgres alone, never
// from a cache (design: "Integrity checks"), in a throwaway bare repo
// under scratch: every live pack, checked as it downloads, then every live
// ref. It then runs git fsck --connectivity-only, which walks everything
// the refs reach, and fails on any unresolved ref anomaly the commit step
// recorded. A failed check wraps ErrIntegrity (and ErrDamagedPack
// for a pack whose bytes are damaged, objstore.ErrNotFound for a pack
// file the bucket does not have); other errors are the check's own, such
// as a bucket or Postgres that could not be read, and say nothing about
// the repo.
//
// This is the 15-minute check, downloading every pack; the Checker's
// 15-minute pass runs it over the packs it kept (kept.go), and
// CheckIntegrityFull is the daily one. Checker schedules both.
func CheckIntegrity(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID, scratch string) (IntegrityReport, error) {
	return checkIntegrity(ctx, refs, objs, repoID, scratch, false, "")
}

// CheckIntegrityFull is CheckIntegrity with a full git fsck in place of
// the connectivity walk: every object is read and checked, not only
// found, so it also catches a malformed object a ref reaches.
func CheckIntegrityFull(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID, scratch string) (IntegrityReport, error) {
	return checkIntegrity(ctx, refs, objs, repoID, scratch, true, "")
}

// checkIntegrity is both checks. kept, when set, is the repo's folder of
// kept packs (kept.go), which the rebuild takes its packs from where it
// can; a failure (ErrIntegrity) empties it, so the next check of the repo
// downloads every pack again.
func checkIntegrity(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID, scratch string, full bool, kept string) (rep IntegrityReport, err error) {
	if kept != "" {
		defer func() {
			if errors.Is(err, ErrIntegrity) {
				os.RemoveAll(kept)
			}
		}()
	}
	dir, err := os.MkdirTemp(scratch, "integrity-*.git")
	if err != nil {
		return IntegrityReport{}, fmt.Errorf("repocache: integrity: %w", err)
	}
	defer os.RemoveAll(dir)
	rep, _, err = rebuildInto(ctx, refs, objs, repoID, dir, kept)
	if err != nil {
		return IntegrityReport{}, err
	}
	if err := fsckRebuilt(ctx, dir, repoID, full); err != nil {
		return IntegrityReport{}, err
	}
	// Ref changes the commit step saw go wrong (a delete the truth took
	// while git kept the ref) fail the check until an operator resolves
	// them; each names the value to restore.
	anomalies, err := refs.Anomalies(ctx, repoID)
	if err != nil {
		return IntegrityReport{}, err
	}
	if len(anomalies) > 0 {
		var lines []string
		for _, a := range anomalies {
			lines = append(lines, fmt.Sprintf("%s %s (was %s, seen %s)", a.Kind, a.Name, a.Old, a.Seen.Format(time.RFC3339)))
		}
		return IntegrityReport{}, fmt.Errorf("%w: %s: unresolved ref anomalies: %s", ErrIntegrity, repoID, strings.Join(lines, "; "))
	}
	return rep, nil
}

// rebuildInto fills the empty folder dir with a bare repo built from the
// bucket and Postgres alone: every live pack, checked as it downloads,
// then every live ref, from one snapshot. It returns the report and the
// snapshot's default branch. A ref whose object no pack holds fails with
// ErrIntegrity, naming each one.
//
// kept, when set, is a folder of packs this repo's earlier checks
// downloaded and verified (kept.go): a live pack found there, whose two
// files the bucket's listing shows at the sizes its row records, is
// linked in instead of downloaded, and every pack downloaded is kept
// there for the next check. Whatever the listing does not show as
// recorded (a file gone, or at another size, or uploaded after the
// listing) is downloaded, so a lost file still fails the check.
func rebuildInto(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID, dir, kept string) (IntegrityReport, string, error) {
	if err := initBare(ctx, dir); err != nil {
		return IntegrityReport{}, "", fmt.Errorf("integrity: %w", err)
	}

	// The bucket is listed before the snapshot is taken: an upload records
	// itself before its first byte, so every file listed is accounted for
	// by then, unless it is unrecorded.
	var keys []string
	sizes := map[string]int64{}
	if err := objs.List(ctx, "repos/"+repoID+"/packs/", func(o objstore.Object) error {
		keys = append(keys, o.Key)
		sizes[o.Key] = o.Size
		return nil
	}); err != nil {
		return IntegrityReport{}, "", fmt.Errorf("repocache: integrity: %w", err)
	}

	sn, err := refs.Snapshot(ctx, repoID)
	if err != nil {
		return IntegrityReport{}, "", err
	}
	packs, err := sn.LivePacks(ctx)
	var (
		live    []refstore.Ref
		basis   refstore.CheckBasis
		rows    []refstore.PackFile
		uploads []string
	)
	if err == nil {
		live, err = sn.LiveRefs(ctx)
	}
	if err == nil {
		basis, err = sn.CheckBasis(ctx)
	}
	if err == nil {
		rows, err = sn.AllPacks(ctx)
	}
	if err == nil {
		uploads, err = sn.UploadsOf(ctx)
	}
	rep := IntegrityReport{Version: sn.State.Version, Refs: len(live), Packs: len(packs), Basis: basis}
	branch := sn.State.DefaultBranch
	sn.Close(ctx)
	if err != nil {
		return IntegrityReport{}, "", err
	}
	known := map[string]bool{}
	for _, p := range rows {
		known[p.File] = true
	}
	for _, u := range uploads {
		known[u] = true
	}
	for _, k := range keys {
		if _, file, ok := parsePackKey(k); !ok || !known[file] {
			rep.Unrecorded = append(rep.Unrecorded, k)
		}
	}

	packDir := filepath.Join(dir, "objects", "pack")
	if kept != "" {
		if err := openKept(kept); err != nil {
			kept = "" // the check downloads everything, as without it
		}
	}
	for _, p := range packs {
		if kept != "" && listed(sizes, repoID, p) && takeKept(kept, packDir, p.File) {
			rep.Reused++
			continue
		}
		if err := fetchPack(ctx, objs, repoID, p.File, p.Bytes, packDir); err != nil {
			// A pack the bucket lacks, or whose bytes are damaged, is the
			// repo's failure; one the bucket could not serve (a timeout,
			// a 5xx, a dropped connection) says nothing about it.
			if errors.Is(err, objstore.ErrNotFound) || errors.Is(err, ErrDamagedPack) || errors.Is(err, errBadPackName) {
				return IntegrityReport{}, "", fmt.Errorf("%w: %s: %w", ErrIntegrity, repoID, err)
			}
			return IntegrityReport{}, "", fmt.Errorf("repocache: integrity: %s: %w", repoID, err)
		}
		if kept != "" {
			keep(packDir, kept, p.File)
		}
	}
	if kept != "" {
		pruneKept(kept, packs)
	}

	// Every ref's target must be in a pack. cat-file reports each missing
	// one by name, where update-ref would stop at the first.
	var in bytes.Buffer
	for _, r := range live {
		in.WriteString(r.Target + "\n")
	}
	out, err := git(ctx, dir, &in, "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return IntegrityReport{}, "", fmt.Errorf("%w: %s: %w", ErrIntegrity, repoID, err)
	}
	var missing []string
	for i, l := range strings.Split(out, "\n") {
		if strings.HasSuffix(l, " missing") && i < len(live) {
			missing = append(missing, live[i].Name+" -> "+live[i].Target)
		}
	}
	if len(missing) > 0 {
		return IntegrityReport{}, "", fmt.Errorf("%w: %s: refs point at objects no pack holds: %s", ErrIntegrity, repoID, strings.Join(missing, ", "))
	}

	lines := make([]string, len(live))
	for i, r := range live {
		lines[i] = r.Name + " " + r.Target
	}
	if err := updateRefs(ctx, dir, "update", lines); err != nil {
		return IntegrityReport{}, "", fmt.Errorf("%w: %s: %w", ErrIntegrity, repoID, err)
	}
	return rep, branch, nil
}

// fsckRebuilt walks a rebuilt repo: git fsck --connectivity-only, which
// finds every object the refs reach, or with full a git fsck --full,
// which also reads and checks each one, with the downgrades a push or
// fetch gets.
func fsckRebuilt(ctx context.Context, dir, repoID string, full bool) error {
	fsck := []string{"fsck", "--connectivity-only", "--no-dangling", "--no-progress"}
	if full {
		fsck = append(gitcmd.LocalFsckConfig(), "fsck", "--full", "--no-dangling", "--no-progress")
	}
	if _, err := git(ctx, dir, nil, fsck...); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrIntegrity, repoID, err)
	}
	return nil
}

func orAbsent(s string) string {
	if s == "" {
		return "absent"
	}
	return s
}
