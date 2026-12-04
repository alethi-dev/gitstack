package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Compaction (docs/design/2026-10-17-cloud-storage.md, "Compaction"):
// every write adds a small pack, and compaction merges a repo's older
// packs. It copies, it does not collect garbage: a merged pack holds
// exactly the union of the packs it replaces, unreachable objects
// included, and those become tombstones whose files stay in the bucket
// until the tombstone cleanup deletes them MinDeleteAge later.
//
// It is tiered, so the bucket does not hold a fresh copy of the whole
// repo every hour. The biggest live pack is the base. The other packs
// fall into size tiers (each TierWidth times the one below, from
// TierBase); TierWidth packs in one tier merge into one pack of a higher
// tier. Only once the packs beside the base add up to FoldFraction of it
// are they folded into it. So a byte pushed is rewritten about once per
// tier before the fold, and the base about once per FoldFraction of its
// size pushed.

const (
	// DefaultCompactMinAge is how old a pack must be before compaction
	// merges it.
	DefaultCompactMinAge = time.Hour
	// DefaultTierBase is the top of the smallest size tier.
	DefaultTierBase = 256 << 10
	// DefaultTierWidth is how many packs of one tier merge, and how much
	// bigger each tier is than the one below.
	DefaultTierWidth = 4
	// DefaultFoldFraction is how big, as a share of the base pack, the
	// packs beside it grow before they are folded into it.
	DefaultFoldFraction = 0.5
)

// ErrCompactVerify is returned when the merged pack fails its check: git
// index-pack, run on it in an empty repo, refused it or listed other
// objects than the union of the packs it replaces. Nothing was uploaded.
var ErrCompactVerify = errors.New("repocache: merged pack failed verification")

// Crash points of a compaction, for the fault-injection tests.
const (
	// CrashCompactFetched fires once every old pack is downloaded and
	// checked, before anything is built.
	CrashCompactFetched CrashPoint = "compact-fetched"
	// CrashCompactPackUploaded fires once the merged .pack is in the
	// bucket, before its .idx.
	CrashCompactPackUploaded CrashPoint = "compact-pack-uploaded"
	// CrashCompactUploaded fires once both files are in the bucket, before
	// the swap transaction.
	CrashCompactUploaded CrashPoint = "compact-uploaded"
	// CrashCompactSwapped fires once the swap committed.
	CrashCompactSwapped CrashPoint = "compact-swapped"
)

// CompactOptions configures one compaction; zero values are the defaults.
type CompactOptions struct {
	// MinAge is how long ago a pack must have been added to be merged.
	MinAge time.Duration
	// TierBase, TierWidth and FoldFraction shape the tiers (see the
	// package's compaction notes).
	TierBase     int64
	TierWidth    int
	FoldFraction float64

	// crash is the tests' crash-point hook.
	crash func(CrashPoint) error
}

func (o *CompactOptions) defaults() {
	if o.MinAge <= 0 {
		o.MinAge = DefaultCompactMinAge
	}
	if o.TierBase <= 0 {
		o.TierBase = DefaultTierBase
	}
	if o.TierWidth < 2 {
		o.TierWidth = DefaultTierWidth
	}
	if o.FoldFraction <= 0 {
		o.FoldFraction = DefaultFoldFraction
	}
}

// CompactResult says what a compaction did. File is "" when it merged
// nothing.
type CompactResult struct {
	// Replaced are the packs the new one replaced.
	Replaced []string
	// Fold is true when the merge took in the base pack.
	Fold bool
	// File, Bytes and Objects describe the new pack.
	File    string
	Bytes   int64
	Objects int
	// Seq is the new pack's seq: the highest of the packs it replaced.
	Seq int64
	// Raced is true when another compaction replaced one of the packs
	// first: this one's upload was left for the orphan sweep.
	Raced bool
}

// planCompaction picks the packs one compaction merges, or none: the fold
// when the old packs beside the base reach FoldFraction of it, otherwise
// the lowest size tier holding TierWidth old packs.
func planCompaction(live []refstore.AgedPack, o CompactOptions) (merge []refstore.PackFile, fold bool) {
	if len(live) < 2 {
		return nil, false
	}
	base := live[0]
	for _, p := range live[1:] {
		if p.Bytes > base.Bytes {
			base = p
		}
	}
	var others []refstore.PackFile
	var total int64
	for _, p := range live {
		if p.Old && p.File != base.File {
			others = append(others, p.PackFile)
			total += p.Bytes
		}
	}
	if base.Old && len(others) > 0 && float64(total) >= o.FoldFraction*float64(base.Bytes) {
		return append(others, base.PackFile), true
	}
	tiers := map[int][]refstore.PackFile{}
	for _, p := range others {
		t := 0
		for limit := o.TierBase; p.Bytes >= limit && t < 62; limit *= int64(o.TierWidth) {
			t++
		}
		tiers[t] = append(tiers[t], p)
	}
	for _, t := range slices.Sorted(maps.Keys(tiers)) {
		if len(tiers[t]) >= o.TierWidth {
			return tiers[t], false
		}
	}
	return nil, false
}

// Compact runs one compaction of repo, following the design's steps:
//
//  1. Plan from the live packs (planCompaction), with no lock: it only
//     reads, and the swap rechecks.
//  2. Download the chosen packs into a scratch repo (never a cache),
//     checked as sync checks every download, list every object in their
//     indexes with git show-index, and feed the union to git pack-objects.
//  3. Run git index-pack on the new pack in an empty repo, which decodes
//     and hashes every object, and check that it lists exactly the union.
//  4. Upload it under a fresh file name, then take the repo's write lease
//     for the swap alone (refstore.ReplacePacks), which refuses unless
//     every chosen pack is still live: its row goes in, and the old rows
//     name it in replaced_by.
//
// Writers wait only for the swap. Two compactions of one repo can both do
// the work; one swap wins and the other's upload is left for the orphan
// sweep (Raced). A crash before the swap leaves the truth as it was, plus
// files no row lists; the next run uploads under a new name.
func (m *Manager) Compact(ctx context.Context, repoID string, opts CompactOptions) (CompactResult, error) {
	if !repoIDRe.MatchString(repoID) {
		return CompactResult{}, fmt.Errorf("repocache: bad repo id %q", repoID)
	}
	opts.defaults()
	crash := opts.crash
	if crash == nil {
		crash = func(CrashPoint) error { return nil }
	}

	live, err := m.opts.Refs.LivePacksAged(ctx, repoID, opts.MinAge)
	if err != nil {
		return CompactResult{}, err
	}
	packs, fold := planCompaction(live, opts)
	if len(packs) == 0 {
		return CompactResult{}, nil
	}

	work, err := os.MkdirTemp(m.opts.Root, workPrefix+"compact-")
	if err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
	}
	defer os.RemoveAll(work)

	// Step 2: the old packs, checked, and the union of their objects.
	src := filepath.Join(work, "src.git")
	if err := initBare(ctx, src); err != nil {
		return CompactResult{}, err
	}
	srcPacks := filepath.Join(src, "objects", "pack")
	union := map[string]bool{}
	old := make([]string, len(packs))
	for i, p := range packs {
		old[i] = p.File
		if err := fetchPack(ctx, m.opts.Objects, repoID, p.File, p.Bytes, srcPacks); err != nil {
			return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
		}
		sum, _ := packChecksum(p.File) // fetchPack checked the name
		ids, err := showIndex(ctx, src, filepath.Join(srcPacks, "pack-"+sum+".idx"))
		if err != nil {
			return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
		}
		for _, id := range ids {
			union[id] = true
		}
	}
	if err := crash(CrashCompactFetched); err != nil {
		return CompactResult{}, err
	}
	want := slices.Sorted(maps.Keys(union))
	out := filepath.Join(work, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
	}
	sum, err := git(ctx, src, bytes.NewBufferString(strings.Join(want, "\n")+"\n"), "pack-objects", "-q", filepath.Join(out, "pack"))
	if err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
	}

	// Step 3: the new pack, decoded on its own.
	pack, idx, err := verifyMerged(ctx, work, filepath.Join(out, "pack-"+sum+".pack"), sum, want)
	if err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: %w", repoID, err)
	}

	// Step 4: upload under a fresh name, then the swap under the lease.
	file := NewPackFile(sum)
	if err := m.opts.Refs.BeginUpload(ctx, repoID, file); err != nil {
		return CompactResult{}, err
	}
	size, err := putFile(ctx, m.opts.Objects, PackKey(repoID, file, ".pack"), pack)
	if err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: upload: %w", repoID, err)
	}
	if err := crash(CrashCompactPackUploaded); err != nil {
		return CompactResult{}, err
	}
	if _, err := putFile(ctx, m.opts.Objects, PackKey(repoID, file, ".idx"), idx); err != nil {
		return CompactResult{}, fmt.Errorf("repocache: compact %s: upload: %w", repoID, err)
	}
	if err := crash(CrashCompactUploaded); err != nil {
		return CompactResult{}, err
	}
	h, err := m.takeLease(ctx, repoID)
	if err != nil {
		return CompactResult{}, err
	}
	seq, err := m.opts.Refs.ReplacePacks(context.WithoutCancel(ctx), h.Lease(), old,
		refstore.Pack{File: file, Bytes: size, Objects: len(want)})
	h.release(ctx)
	if errors.Is(err, refstore.ErrPacksChanged) {
		return CompactResult{Raced: true}, nil
	}
	if err != nil {
		return CompactResult{}, err
	}
	res := CompactResult{Replaced: old, Fold: fold, File: file, Bytes: size, Objects: len(want), Seq: seq}
	if err := crash(CrashCompactSwapped); err != nil {
		return res, err
	}
	return res, nil
}

// verifyMerged is compaction's step 3. It moves the merged pack into a
// fresh, empty repo and runs git index-pack on it there, so no object can
// resolve against anything but the pack itself: index-pack decodes every
// object and hashes it, which proves the bytes, not only the names. The
// index it writes must list exactly want. It returns the pack and the
// index index-pack wrote, the one that is uploaded.
func verifyMerged(ctx context.Context, work, pack, sum string, want []string) (string, string, error) {
	check := filepath.Join(work, "check.git")
	if err := initBare(ctx, check); err != nil {
		return "", "", err
	}
	dir := filepath.Join(work, "check")
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", "", err
	}
	moved := filepath.Join(dir, "pack-"+sum+".pack")
	if err := os.Rename(pack, moved); err != nil {
		return "", "", err
	}
	idx := filepath.Join(dir, "pack-"+sum+".idx")
	got, err := git(ctx, check, nil, "index-pack", "-o", idx, moved)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrCompactVerify, err)
	}
	if strings.TrimPrefix(got, "pack\t") != sum {
		return "", "", fmt.Errorf("%w: index-pack names the pack %q, pack-objects %s", ErrCompactVerify, got, sum)
	}
	ids, err := showIndex(ctx, check, idx)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrCompactVerify, err)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		return "", "", fmt.Errorf("%w: it holds %d objects, the packs it replaces %d", ErrCompactVerify, len(ids), len(want))
	}
	return moved, idx, nil
}

// showIndex lists the object ids a pack index holds, with git show-index.
func showIndex(ctx context.Context, gitDir, idx string) ([]string, error) {
	b, err := os.ReadFile(idx)
	if err != nil {
		return nil, err
	}
	out, err := git(ctx, gitDir, bytes.NewBuffer(b), "show-index")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range strings.Split(out, "\n") {
		// "<offset> <oid> (<crc>)" for a version 2 index.
		f := strings.Fields(l)
		if len(f) < 2 || !refstore.ValidOID(f[1]) {
			return nil, fmt.Errorf("repocache: show-index %s: bad line %q", idx, l)
		}
		ids = append(ids, f[1])
	}
	return ids, nil
}

// WorkDir makes a new folder under the cache root for an operation's big
// temporary files (an import's mirror clone), on the server's own disk
// beside the caches. The caller removes it; New removes what a dead
// process left, and eviction never counts it as a cache.
func (m *Manager) WorkDir(kind string) (string, error) {
	dir, err := os.MkdirTemp(m.opts.Root, workPrefix+kind+"-")
	if err != nil {
		return "", fmt.Errorf("repocache: work folder: %w", err)
	}
	return dir, nil
}

// workPrefix names the scratch folders storage jobs make under the cache
// root. New deletes any a dead process left.
const workPrefix = ".work-"

// initBare makes an empty bare repo at dir, hooks off.
func initBare(ctx context.Context, dir string) error {
	cmd := gitcmd.Command(ctx, gitcmd.Options{Hooks: gitcmd.HooksOff}, "init", "--quiet", "--bare", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("repocache: git init %s: %v\n%s", dir, err, out)
	}
	return nil
}
