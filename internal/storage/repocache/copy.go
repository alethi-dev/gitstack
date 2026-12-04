package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Copy brings a bare repo folder into the truth: the import of a repo
// (Locker.Import) and the tests' fixtures (repocachetest), which build
// their repos with plain git in a folder. It reads the folder's refs
// (ReadFolder), uploads the objects those refs reach that the rows do
// not, and makes the rows match in one Commit.
//
// Copy is its own way into the truth, not the commit step: no git
// command in the folder runs a hook. It still writes through
// refstore.Commit (rule 3) under the repo's write lease (rule 5), with
// objects stored before any row names them (rule 2).
//
// A copy reads the folder's current state, whatever happened before, so
// copies are idempotent and converge: a copy that failed, ran twice, or
// ran out of order is fixed by the next one.

// Folder is a bare repo folder's refs at one moment: what a copy makes
// the rows match.
type Folder struct {
	// Refs maps every ref the truth stores (Stored) to its object id.
	Refs map[string]string
	// Head is the branch HEAD names; "" when HEAD names no branch.
	Head string
}

// ReadFolder reads the refs and HEAD of the bare repo at dir. The caller
// holds the repo's lock, so no writer is halfway through: a ref packed
// and pruned by a gc at the same moment would otherwise be missed, and
// the copy would delete its row.
func ReadFolder(ctx context.Context, dir string) (Folder, error) {
	all, err := localRefs(ctx, dir)
	if err != nil {
		return Folder{}, err
	}
	v := Folder{Refs: make(map[string]string, len(all))}
	for name, oid := range all {
		if Stored(name) {
			v.Refs[name] = oid
		}
	}
	if head, err := git(ctx, dir, nil, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		v.Head = strings.TrimPrefix(head, "refs/heads/")
		if v.Head == head {
			v.Head = ""
		}
	}
	return v, nil
}

// DefaultCopyPackBytes bounds each pack a copy uploads (git
// pack-objects --max-pack-size): a big copy goes up as several packs,
// each recorded as it lands, so a copy the bucket fails part way keeps
// what it stored and its retry uploads only the rest.
const DefaultCopyPackBytes = 64 << 20

// CopyOptions configures one Copy.
type CopyOptions struct {
	// AfterUpload, when set, runs once each of the copy's packs is in the
	// bucket and before the transaction that records it. An error stops
	// the copy there, as a server dying at that moment would; tests use
	// it.
	AfterUpload func(ctx context.Context) error
	// PackBytes bounds each pack; zero is DefaultCopyPackBytes. git
	// raises a bound under 1 MiB to 1 MiB, and a single object bigger
	// than the bound gets a pack of its own.
	PackBytes int64
}

// CopyResult says what a copy did.
type CopyResult struct {
	// Version is the repo's version afterwards.
	Version int64
	// Created is true when the copy made the repo's row: its first copy.
	Created bool
	// Updates is the number of ref rows the copy changed; zero when the
	// rows already matched.
	Updates int
	// HeadMoved is true when the copy changed the default branch.
	HeadMoved bool
	// Changes are the ref changes the copy committed, from the rows it
	// found to the folder's values: every ref the folder moved since the
	// copy before.
	Changes []refstore.Update
	// Pack is the last file the copy uploaded, Packs how many it
	// uploaded, and Objects and Bytes their total; Pack is "" when the
	// bucket already held every object.
	Pack    string
	Packs   int
	Objects int
	Bytes   int64
	// Resumed counts the objects an earlier attempt of the copy had
	// already stored (packs it recorded before its refs could commit),
	// which this one did not upload again.
	Resumed int
}

// copyAttempts bounds how often a copy rereads the rows after a refusal
// it can retry (a ref moved, or the sweep claimed its upload).
const copyAttempts = 3

// Copy makes the truth hold the bare repo at dir as v saw it: it
// creates the repo's row on its first copy, takes the repo's write lease,
// uploads the objects v's refs reach and the rows' targets do not, and
// commits every ref that differs, deletes included, in one transaction.
// "Lacks" is decided against the rows, never the folder, so an upload
// that failed last time is retried this time.
//
// The upload goes up as packs of at most opts.PackBytes, each recorded
// before its first byte (BeginUpload, as every upload is) and registered
// by refstore.AddPacks as soon as both its files are stored, before the
// refs commit. So a copy that fails part way (the bucket failing a put, a
// lost lease, Postgres refusing the ref commit) keeps every pack it
// stored, and the next attempt leaves out the objects those packs hold
// (refstore.PacksAheadOfRefs): a retry uploads only what is still
// missing, however many writes came in between. A registered pack has a
// row, so the orphan sweep never deletes it, and compaction copies its
// objects whether a ref reaches them or not. Rule 2 holds: every object
// the committed refs reach is in a pack with a row.
//
// A repo marked deleted in the truth is refused: Copy never brings one
// back.
func (m *Manager) Copy(ctx context.Context, repoID, dir string, v Folder, opts CopyOptions) (CopyResult, error) {
	var res CopyResult
	if !repoIDRe.MatchString(repoID) {
		return res, fmt.Errorf("repocache: bad repo id %q", repoID)
	}
	st, err := m.opts.Refs.State(ctx, repoID)
	if errors.Is(err, refstore.ErrRepoNotFound) {
		branch := v.Head
		if branch == "" {
			branch = "main"
		}
		err = m.opts.Refs.CreateRepo(ctx, repoID, branch)
		if errors.Is(err, refstore.ErrRepoExists) {
			err = nil
		} else if err == nil {
			res.Created = true
		}
		if err == nil {
			st, err = m.opts.Refs.State(ctx, repoID)
		}
	}
	if err != nil {
		return res, err
	}
	if st.Deleted {
		return res, fmt.Errorf("repocache: copy %s: the truth marks the repo deleted: %w", repoID, refstore.ErrRepoDeleted)
	}

	h, err := m.takeLease(ctx, repoID)
	if err != nil {
		return res, err
	}
	defer h.release(ctx)

	for attempt := 1; ; attempt++ {
		rows, state, err := m.opts.Refs.LiveRefs(ctx, repoID)
		if err != nil {
			return res, err
		}
		res.Version = state.Version
		have := make(map[string]string, len(rows))
		for _, r := range rows {
			have[r.Name] = r.Target
		}
		updates := refUpdates(have, v.Refs)
		if len(updates) == 0 {
			break
		}
		up, err := m.uploadFolder(ctx, h.lease, dir, updates, have, opts)
		res.Resumed += up.resumed
		for _, p := range up.packs {
			res.Pack, res.Packs, res.Objects, res.Bytes = p.File, res.Packs+1, res.Objects+p.Objects, res.Bytes+p.Bytes
		}
		if errors.Is(err, refstore.ErrPackSwept) && attempt < copyAttempts {
			continue
		}
		if err != nil {
			return res, err
		}
		// The packs are recorded already (AddPacks): the commit moves
		// only the refs.
		cres, err := m.opts.Refs.Commit(ctx, refstore.CommitRequest{Lease: h.lease, Updates: updates})
		if errors.Is(err, refstore.ErrRefMoved) && attempt < copyAttempts {
			continue
		}
		if err != nil {
			return res, fmt.Errorf("repocache: copy %s: %w", repoID, err)
		}
		res.Version, res.Updates, res.Changes = cres.Version, len(updates), updates
		break
	}
	if v.Head != "" && v.Head != st.DefaultBranch {
		ver, err := m.opts.Refs.SetDefaultBranch(ctx, h.lease, v.Head)
		if err != nil {
			return res, fmt.Errorf("repocache: copy %s: default branch: %w", repoID, err)
		}
		res.Version, res.HeadMoved = ver, true
	}
	return res, nil
}

// refUpdates is every change that makes rows have want, sorted by name:
// creates and updates for refs want holds, deletes for refs it lacks.
func refUpdates(have, want map[string]string) []refstore.Update {
	var out []refstore.Update
	for name, oid := range want {
		if have[name] != oid {
			out = append(out, refstore.Update{Name: name, Old: have[name], New: oid})
		}
	}
	for name, oid := range have {
		if _, ok := want[name]; !ok {
			out = append(out, refstore.Update{Name: name, Old: oid})
		}
	}
	slices.SortFunc(out, func(a, b refstore.Update) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// uploaded is what one attempt's upload did: the packs it stored and
// recorded, and the objects it left out because an earlier attempt's
// packs hold them.
type uploaded struct {
	packs   []refstore.Pack
	resumed int
}

// uploadFolder packs the objects the updates' new targets reach and the
// rows' targets do not, from the bare repo at dir, leaving out those a
// pack recorded ahead of the refs already holds (an earlier attempt's),
// and uploads them as packs of at most opts.PackBytes. Each pack is
// recorded before its first byte and registered (AddPacks) once both its
// files are stored, so what it returns survives a failure after it: on an
// error, the packs it registered before the failure are returned too. A
// row's target the folder no longer has (gc pruned it after its ref went)
// cannot be excluded and is left out of the exclusions: that only
// uploads more.
func (m *Manager) uploadFolder(ctx context.Context, l refstore.Lease, dir string, updates []refstore.Update, rows map[string]string, opts CopyOptions) (uploaded, error) {
	var up uploaded
	var in bytes.Buffer
	seen := map[string]bool{}
	for _, u := range updates {
		if u.New != "" && !seen[u.New] {
			seen[u.New] = true
			in.WriteString(u.New + "\n")
		}
	}
	if in.Len() == 0 {
		return up, nil
	}
	stored, err := presentIn(ctx, dir, rows)
	if err != nil {
		return up, err
	}
	for _, t := range stored {
		in.WriteString("^" + t + "\n")
	}
	objects, err := git(ctx, dir, &in, "rev-list", "--objects", "--stdin")
	if err != nil {
		return up, fmt.Errorf("repocache: copy %s: the folder is missing objects its refs reach: %w", l.RepoID, err)
	}
	if objects == "" {
		return up, nil
	}
	work, err := os.MkdirTemp(m.opts.Root, workPrefix+"copy-")
	if err != nil {
		return up, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	defer os.RemoveAll(work)
	objects, up.resumed, err = m.leaveOutStored(ctx, l.RepoID, work, objects)
	if err != nil {
		return up, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	if objects == "" {
		return up, nil
	}
	env, err := readOnlyObjects(dir, work)
	if err != nil {
		return up, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	limit := opts.PackBytes
	if limit <= 0 {
		limit = DefaultCopyPackBytes
	}
	out, err := gitEnv(ctx, dir, env, bytes.NewBufferString(objects+"\n"), "pack-objects", "-q",
		"--max-pack-size="+strconv.FormatInt(limit, 10), filepath.Join(work, "pack"))
	if err != nil {
		return up, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	for _, sum := range strings.Fields(out) {
		p, err := m.uploadPack(ctx, l, filepath.Join(work, "pack-"+sum), sum, opts)
		if err != nil {
			return up, err
		}
		up.packs = append(up.packs, p)
	}
	return up, nil
}

// uploadPack uploads one pack pack-objects wrote at base (.pack and
// .idx) under a fresh name, recorded before its first byte, and registers
// it once both files are stored.
func (m *Manager) uploadPack(ctx context.Context, l refstore.Lease, base, sum string, opts CopyOptions) (refstore.Pack, error) {
	count, err := indexCount(base + ".idx")
	if err != nil {
		return refstore.Pack{}, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	file := NewPackFile(sum)
	if err := m.opts.Refs.BeginUpload(ctx, l.RepoID, file); err != nil {
		return refstore.Pack{}, fmt.Errorf("repocache: copy %s: %w", l.RepoID, err)
	}
	size, err := putFile(ctx, m.opts.Objects, PackKey(l.RepoID, file, ".pack"), base+".pack")
	if err != nil {
		return refstore.Pack{}, fmt.Errorf("repocache: copy %s: upload: %w", l.RepoID, err)
	}
	if _, err := putFile(ctx, m.opts.Objects, PackKey(l.RepoID, file, ".idx"), base+".idx"); err != nil {
		return refstore.Pack{}, fmt.Errorf("repocache: copy %s: upload: %w", l.RepoID, err)
	}
	if opts.AfterUpload != nil {
		if err := opts.AfterUpload(ctx); err != nil {
			return refstore.Pack{}, err
		}
	}
	p := refstore.Pack{File: file, Bytes: size, Objects: count}
	if _, err := m.opts.Refs.AddPacks(ctx, l, []refstore.Pack{p}); err != nil {
		return refstore.Pack{}, fmt.Errorf("repocache: copy %s: record the pack: %w", l.RepoID, err)
	}
	return p, nil
}

// leaveOutStored drops from objects (rev-list --objects lines) every
// object a pack recorded ahead of the repo's refs holds: an earlier
// attempt of this copy stored it. It reads each such pack's index from
// the bucket, checked, into work. An index the bucket does not have, or
// one that fails its check, is passed over (its objects go up again, and
// the integrity check reports the pack); any other failure to read it is
// an error, since the upload would most likely fail the same way. It
// returns the objects left and how many it dropped.
func (m *Manager) leaveOutStored(ctx context.Context, repoID, work, objects string) (string, int, error) {
	ahead, err := m.opts.Refs.PacksAheadOfRefs(ctx, repoID)
	if err != nil || len(ahead) == 0 {
		return objects, 0, err
	}
	have := map[string]bool{}
	for _, p := range ahead {
		sum, err := packChecksum(p.File)
		if err != nil {
			return "", 0, err
		}
		tmp, _, err := download(ctx, m.opts.Objects, PackKey(repoID, p.File, ".idx"), work, nil)
		if err == nil {
			err = verifyIndex(tmp, sum)
		}
		var names []string
		if err == nil {
			names, err = indexObjects(tmp)
		}
		if tmp != "" {
			os.Remove(tmp)
		}
		switch {
		case errors.Is(err, objstore.ErrNotFound) || errors.Is(err, ErrDamagedPack):
			m.opts.Logger.Warn("repocache: copy: a pack an earlier attempt stored cannot be read; its objects go up again",
				"repo", repoID, "file", p.File, "err", err)
			continue
		case err != nil:
			return "", 0, err
		}
		for _, n := range names {
			have[n] = true
		}
	}
	var (
		keep    strings.Builder
		dropped int
	)
	for _, line := range strings.Split(objects, "\n") {
		oid, _, _ := strings.Cut(line, " ")
		if have[oid] {
			dropped++
			continue
		}
		if keep.Len() > 0 {
			keep.WriteByte('\n')
		}
		keep.WriteString(line)
	}
	return keep.String(), dropped, nil
}

// readOnlyObjects is the environment that keeps a git command's writes
// out of the bare repo at dir: an empty object folder in work as the
// command's own, with the repo's objects read as an alternate.
//
// git pack-objects writes its pack, index and reverse index under
// temporary names in its object folder's pack directory, then renames
// them to the base name it was given. Run on the repo as is, that
// folder is on the repo's disk and the base name in the scratch, which
// may be another disk: the rename fails with EXDEV, and git dies
// leaving the full-size temporary pack and index behind in the repo. With this environment both ends are in work. The pack is the
// same: pack-objects reads an alternate's packs and loose objects as its
// own and reuses their deltas, so this costs no extra CPU or I/O, unlike
// writing the pack with --stdout and indexing it again.
func readOnlyObjects(dir, work string) ([]string, error) {
	vol, err := filepath.Abs(filepath.Join(dir, "objects"))
	if err != nil {
		return nil, err
	}
	own, err := filepath.Abs(filepath.Join(work, "objects"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(own, "pack"), 0o755); err != nil {
		return nil, err
	}
	return []string{"GIT_OBJECT_DIRECTORY=" + own, gitcmd.AlternatesEnv(vol)}, nil
}

// presentIn returns the distinct row targets the repo at dir has.
func presentIn(ctx context.Context, dir string, rows map[string]string) ([]string, error) {
	var targets []string
	seen := map[string]bool{}
	for _, t := range rows {
		if !seen[t] {
			seen[t] = true
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	slices.Sort(targets)
	var in bytes.Buffer
	for _, t := range targets {
		in.WriteString(t + "\n")
	}
	out, err := git(ctx, dir, &in, "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}
	var have []string
	for _, l := range strings.Split(out, "\n") {
		if l != "" && !strings.HasSuffix(l, " missing") {
			have = append(have, l)
		}
	}
	return have, nil
}

// RebuildReport says what Rebuild built.
type RebuildReport struct {
	IntegrityReport
	// Head is the branch the rebuilt repo's HEAD names.
	Head string
}

// Rebuild builds a fresh bare repo at dir from the bucket and Postgres
// alone, never from a cache: every live pack, checked as it
// downloads, every live ref, and HEAD on the default branch. It then runs
// a full git fsck on it. dir must not exist or be empty; on a failure it
// is left for a look.
func Rebuild(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID, dir string) (RebuildReport, error) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return RebuildReport{}, fmt.Errorf("repocache: rebuild into %s: the folder is not empty", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return RebuildReport{}, fmt.Errorf("repocache: rebuild: %w", err)
	}
	rep, branch, err := rebuildInto(ctx, refs, objs, repoID, dir, "")
	if err != nil {
		return RebuildReport{}, err
	}
	if _, err := git(ctx, dir, nil, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return RebuildReport{}, err
	}
	if err := fsckRebuilt(ctx, dir, repoID, true); err != nil {
		return RebuildReport{}, err
	}
	return RebuildReport{IntegrityReport: rep, Head: branch}, nil
}

// DiffRefs lists, sorted, every ref whose value differs between a and b,
// as "<ref>: <aName> <oid or absent>, <bName> <oid or absent>".
func DiffRefs(a, b map[string]string, aName, bName string) []string {
	var out []string
	for name, av := range a {
		if bv := b[name]; bv != av {
			out = append(out, fmt.Sprintf("%s: %s %s, %s %s", name, aName, orAbsent(av), bName, orAbsent(bv)))
		}
	}
	for name, bv := range b {
		if _, ok := a[name]; !ok {
			out = append(out, fmt.Sprintf("%s: %s absent, %s %s", name, aName, bName, bv))
		}
	}
	slices.Sort(out)
	return out
}
